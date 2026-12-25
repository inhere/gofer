package jobstore

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"
)

const redactReplacement = "***REDACTED***"

// RedactReport contains only aggregate counts and skipped relative paths. It
// deliberately has no field that can carry a literal or a matched value.
type RedactReport struct {
	DBMatches    int
	FileMatches  int
	SkippedFiles []string
}

func (r RedactReport) String() string {
	return fmt.Sprintf("db_matches=%d file_matches=%d skipped_files=%d", r.DBMatches, r.FileMatches, len(r.SkippedFiles))
}

// RedactJob replaces literals and RE2 patterns in every text column belonging
// to one terminal job, then scans its result directory. DB changes and the
// audit event are committed together; files are rewritten with temp-file swaps.
func (s *Store) RedactJob(jobID string, literals, patterns []string) (RedactReport, error) {
	return s.redactJob(jobID, literals, patterns, true)
}

func (s *Store) redactJob(jobID string, literals, patterns []string, purge bool) (RedactReport, error) {
	var report RedactReport
	if strings.TrimSpace(jobID) == "" {
		return report, errors.New("jobstore: redact: empty job id")
	}
	if len(literals) == 0 && len(patterns) == 0 {
		return report, errors.New("jobstore: redact: at least one literal or pattern is required")
	}
	compiled, err := compileRedactPatterns(literals, patterns)
	if err != nil {
		return report, err
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	var status, resultDir string
	if err := s.db.QueryRow(`SELECT status, COALESCE(result_dir,'') FROM jobs WHERE id = ?`, jobID).Scan(&status, &resultDir); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return report, fmt.Errorf("jobstore: redact: job %q not found", jobID)
		}
		return report, fmt.Errorf("jobstore: redact: read job: %w", err)
	}
	if !isTerminalJobStatus(status) {
		return report, fmt.Errorf("jobstore: redact: job %q is not terminal (status %s)", jobID, status)
	}
	// Rewrite result files before opening the DB transaction so the audit row can
	// record the real file match count. The DB transaction below remains atomic;
	// if it fails, the already-redacted files are safe and contain no original
	// secret.
	if resultDir != "" {
		if err := redactResultDir(resultDir, literals, compiled, &report); err != nil {
			if !os.IsNotExist(err) {
				return report, err
			}
		}
	}
	tx, err := s.db.Begin()
	if err != nil {
		return report, fmt.Errorf("jobstore: redact: begin: %w", err)
	}
	if err := redactJobTables(tx, jobID, literals, compiled, &report); err != nil {
		_ = tx.Rollback()
		return RedactReport{}, err
	}
	// A letter carrying this job's id was already rewritten above (it is one of the job's own
	// text rows); the collection-box summaries that quote such a letter live under the work
	// item, so they are rewritten here, in the same transaction.
	if err := redactMailSummariesOfJob(tx, jobID, literals, compiled, &report); err != nil {
		_ = tx.Rollback()
		return RedactReport{}, err
	}
	detail, _ := json.Marshal(map[string]any{
		"db_matches":         report.DBMatches,
		"file_matches":       report.FileMatches,
		"skipped_file_count": len(report.SkippedFiles),
		"literal_count":      len(literals),
		"pattern_count":      len(patterns),
	})
	if _, err := tx.Exec(`INSERT INTO job_events (job_id, type, detail_json, at) VALUES (?,?,?,strftime('%s','now'))`, jobID, "job.redacted", string(detail)); err != nil {
		_ = tx.Rollback()
		return RedactReport{}, fmt.Errorf("jobstore: redact: audit: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return RedactReport{}, fmt.Errorf("jobstore: redact: commit: %w", err)
	}
	if purge {
		s.purgeWAL()
	}
	sort.Strings(report.SkippedFiles)
	return report, nil
}

// compileRedactPatterns validates the literal / pattern input of a redaction and compiles the
// patterns. It is THE input rule of both redaction surfaces (a job's and a letter's); the error
// wording is the one callers map onto a 400.
func compileRedactPatterns(literals, patterns []string) ([]*regexp.Regexp, error) {
	if len(literals) == 0 && len(patterns) == 0 {
		return nil, errors.New("jobstore: redact: at least one literal or pattern is required")
	}
	for _, literal := range literals {
		if literal == "" {
			return nil, errors.New("jobstore: redact: empty literal")
		}
	}
	compiled := make([]*regexp.Regexp, 0, len(patterns))
	for _, pattern := range patterns {
		if pattern == "" {
			return nil, errors.New("jobstore: redact: empty pattern")
		}
		re, err := regexp.Compile(pattern)
		if err != nil {
			return nil, fmt.Errorf("jobstore: redact: invalid pattern: %w", err)
		}
		compiled = append(compiled, re)
	}
	return compiled, nil
}

func isTerminalJobStatus(status string) bool {
	switch status {
	case "done", "failed", "cancelled", "timeout", "rejected":
		return true
	default:
		return false
	}
}

type tableColumn struct {
	name string
	text bool
}

type textQueryer interface {
	Query(query string, args ...any) (*sql.Rows, error)
}

// forEachJobDBText is the single SQLite text-location enumeration used by both
// scan and redact. The callback may update the current row in a transaction.
func forEachJobDBText(q textQueryer, jobID string, visit func(table, column string, rowID int64, value string) error) error {
	rows, err := q.Query(`SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%'`)
	if err != nil {
		return fmt.Errorf("jobstore: list text tables: %w", err)
	}
	var tables []string
	for rows.Next() {
		var table string
		if err := rows.Scan(&table); err != nil {
			rows.Close()
			return err
		}
		tables = append(tables, table)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, table := range tables {
		if err := forEachJobTableText(q, table, jobID, visit); err != nil {
			return err
		}
	}
	return nil
}

func forEachJobTableText(q textQueryer, table, jobID string, visit func(table, column string, rowID int64, value string) error) error {
	ident := quoteIdent(table)
	info, err := q.Query(`PRAGMA table_info(` + ident + `)`)
	if err != nil {
		return err
	}
	var cols []tableColumn
	for info.Next() {
		var cid, notNull, pk int
		var name, typ string
		var defaultValue any
		if err := info.Scan(&cid, &name, &typ, &notNull, &defaultValue, &pk); err != nil {
			info.Close()
			return err
		}
		cols = append(cols, tableColumn{name: name, text: strings.EqualFold(typ, "TEXT") || typ == ""})
	}
	err = info.Err()
	info.Close()
	if err != nil || len(cols) == 0 {
		return err
	}
	read := `SELECT rowid, * FROM ` + ident
	where, whereArgs, narrowed := jobRowSQLWhere(table, cols, jobID)
	if !narrowed {
		// A table none of whose columns names the job cannot hold a row of it: jobRowSQLWhere
		// carries jobRowBelongs' rules one for one (TestJobRowSQLWhereMatchesGoFilter), and
		// jobRowBelongs rejects every row of such a table. The enumerator used to read the whole
		// table here and filter in Go, once per job — that per-job read of every row of
		// audit_events, rules, settings, tracker and the rest is what made a scan
		// O(jobs × table rows).
		return nil
	}
	// ORDER BY rowid keeps the row order of that table-wide read: a narrowed read may be served
	// from an index (idx_job_events_job and friends) whose order is not the rowid order.
	data, err := q.Query(read+` WHERE `+where+` ORDER BY rowid`, whereArgs...)
	if err != nil {
		return nil // WITHOUT ROWID/system tables do not own job content.
	}
	defer data.Close()
	emit := func(values []any) error {
		// The predicate and this filter are the same rule in two places; keeping the
		// in-Go half on the narrowed read makes a drifted predicate drop the rows it
		// wrongly reached instead of rewriting them (TestJobRowSQLWhereMatchesGoFilter
		// pins the two together).
		if !jobRowBelongs(table, cols, values[1:], jobID) {
			return nil
		}
		rowID, ok := values[0].(int64)
		if !ok {
			return nil
		}
		for i, col := range cols {
			if !col.text {
				continue
			}
			value, ok := values[i+1].(string)
			if ok && value != "" {
				if err := visit(table, col.name, rowID, value); err != nil {
					return err
				}
			}
		}
		return nil
	}
	// The read is drained before the first visit: `where` names TEXT columns this pass
	// rewrites (job_id, scope_id, and the derived jobs.id of a redacted job), and updating a
	// row while a cursor walks the very index that predicate selected is the Halloween
	// problem — the row could move out of the cursor's path, be skipped or be visited twice.
	var buffered [][]any
	for data.Next() {
		values := make([]any, len(cols)+1)
		ptrs := make([]any, len(values))
		for i := range values {
			ptrs[i] = &values[i]
		}
		if err := data.Scan(ptrs...); err != nil {
			return err
		}
		buffered = append(buffered, values)
	}
	if err := data.Err(); err != nil {
		return err
	}
	// Close the cursor before the visits rewrite the rows it selected.
	if err := data.Close(); err != nil {
		return err
	}
	for _, values := range buffered {
		if err := emit(values); err != nil {
			return err
		}
	}
	return nil
}

func redactJobTables(tx *sql.Tx, jobID string, literals []string, patterns []*regexp.Regexp, report *RedactReport) error {
	return forEachJobDBText(tx, jobID, func(table, column string, rowID int64, value string) error {
		replaced, count := redactString(value, literals, patterns)
		if count == 0 {
			return nil
		}
		if _, err := tx.Exec(`UPDATE `+quoteIdent(table)+` SET `+quoteIdent(column)+`=? WHERE rowid=?`, replaced, rowID); err != nil {
			return fmt.Errorf("jobstore: redact: update %s.%s: %w", table, column, err)
		}
		report.DBMatches += count
		return nil
	})
}

// jobRowBelongsColumns are the columns jobRowBelongs matches against the job id
// directly: a row carrying one of them IS the job's row.
var jobRowBelongsColumns = []string{"job_id", "source_job_id", "triggered_job_id", "member_job_id"}

// jobRowSQLWhere is the SQL form of jobRowBelongs: it returns the predicate that
// selects exactly the rows jobRowBelongs accepts for jobID, the args it needs and
// whether such a predicate exists. narrowed is false for a table no column of
// which names the job — jobRowBelongs rejects every row of such a table, so
// there is nothing to read.
func jobRowSQLWhere(table string, cols []tableColumn, jobID string) (string, []any, bool) {
	var clauses []string
	var args []any
	if table == "jobs" {
		for _, col := range cols {
			if col.name == "id" {
				clauses = append(clauses, quoteIdent("id")+`=?`)
				args = append(args, jobID)
				break
			}
		}
	}
	// Walk the columns in declared order, as jobRowBelongs does: a job comment / todo /
	// plan note is named by its scope pair, and the pair only counts when the scope
	// column is read before scope_id (which is how it reads in every table that has one).
	hasScope := false
	for _, col := range cols {
		switch col.name {
		case "scope":
			hasScope = true
		case "scope_id":
			if hasScope {
				clauses = append(clauses, `(`+quoteIdent("scope")+`=? AND `+quoteIdent("scope_id")+`=?)`)
				args = append(args, CommentScopeJob, jobID)
			}
		}
		for _, name := range jobRowBelongsColumns {
			if col.name == name {
				clauses = append(clauses, quoteIdent(name)+`=?`)
				args = append(args, jobID)
				break
			}
		}
	}
	if len(clauses) == 0 {
		return "", nil, false
	}
	return strings.Join(clauses, " OR "), args, true
}

func jobRowBelongs(table string, cols []tableColumn, values []any, jobID string) bool {
	if table == "jobs" {
		for i, col := range cols {
			if col.name == "id" && asString(values[i]) == jobID {
				return true
			}
		}
	}
	hasScope, scopeJob := false, false
	for i, col := range cols {
		value := asString(values[i])
		switch col.name {
		case "job_id", "source_job_id", "triggered_job_id", "member_job_id":
			if value == jobID {
				return true
			}
		case "scope":
			hasScope = true
			scopeJob = value == "job"
		case "scope_id":
			if hasScope && scopeJob && value == jobID {
				return true
			}
		}
	}
	return false
}

func asString(value any) string {
	if text, ok := value.(string); ok {
		return text
	}
	return ""
}

func quoteIdent(name string) string { return `"` + strings.ReplaceAll(name, `"`, `""`) + `"` }

// minFragmentRunes is the shortest head/tail piece of a literal still treated as
// the secret. Auto titles and previews cut text to a fixed width, so they can hold
// most of a value without the whole literal; shorter overlaps are ordinary text.
const minFragmentRunes = 12

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

// runeByteOffsets returns the starting byte offset of each rune in a valid UTF-8
// string, plus len(s) as the trailing sentinel.
func runeByteOffsets(s string) []int {
	offs := make([]int, 0, len(s)+1)
	for i := range s {
		offs = append(offs, i)
	}
	return append(offs, len(s))
}

func fragmentFloor(nRunes int) int {
	floor := nRunes / 2
	if floor < minFragmentRunes {
		return minFragmentRunes
	}
	return floor
}

// literalFragments returns the literal's leading and trailing pieces, longest
// first, from len-1 down to max(minFragmentRunes, len/2) runes. Empty for a
// literal too short to fragment meaningfully.
func literalFragments(literal string) []string {
	if isASCII(literal) {
		n := len(literal)
		floor := fragmentFloor(n)
		if n-1 < floor {
			return nil
		}
		out := make([]string, 0, 2*(n-floor))
		for k := n - 1; k >= floor; k-- {
			out = append(out, literal[:k], literal[n-k:])
		}
		return out
	}
	if utf8.ValidString(literal) {
		offs := runeByteOffsets(literal)
		n := len(offs) - 1
		floor := fragmentFloor(n)
		if n-1 < floor {
			return nil
		}
		out := make([]string, 0, 2*(n-floor))
		for k := n - 1; k >= floor; k-- {
			out = append(out, literal[:offs[k]], literal[offs[n-k]:])
		}
		return out
	}
	rs := []rune(literal)
	floor := fragmentFloor(len(rs))
	var out []string
	for k := len(rs) - 1; k >= floor; k-- {
		out = append(out, string(rs[:k]), string(rs[len(rs)-k:]))
	}
	return out
}

func redactString(text string, literals []string, patterns []*regexp.Regexp) (string, int) {
	count := 0
	for _, literal := range literals {
		if n := strings.Count(text, literal); n > 0 {
			count += n
			text = strings.ReplaceAll(text, literal, redactReplacement)
		}
		// Every prefix fragment starts with the shortest one and every suffix fragment ends
		// with the shortest one, so a fragment can only match while the text holds its side's
		// shortest piece. Slicing the original UTF-8 string avoids allocating O(L²) fragment
		// copies, and checking both floor pieces up front skips the loop entirely on misses.
		if isASCII(literal) {
			nRunes := len(literal)
			floor := fragmentFloor(nRunes)
			if nRunes-1 < floor {
				continue
			}
			preFloor, sufFloor := literal[:floor], literal[nRunes-floor:]
			hasPre, hasSuf := strings.Contains(text, preFloor), strings.Contains(text, sufFloor)
			if !hasPre && !hasSuf {
				continue
			}
			for k := nRunes - 1; k >= floor && (hasPre || hasSuf); k-- {
				if hasPre {
					if n := strings.Count(text, literal[:k]); n > 0 {
						count += n
						text = strings.ReplaceAll(text, literal[:k], redactReplacement)
						hasPre, hasSuf = strings.Contains(text, preFloor), strings.Contains(text, sufFloor)
					}
				}
				if hasSuf {
					if n := strings.Count(text, literal[nRunes-k:]); n > 0 {
						count += n
						text = strings.ReplaceAll(text, literal[nRunes-k:], redactReplacement)
						hasPre, hasSuf = strings.Contains(text, preFloor), strings.Contains(text, sufFloor)
					}
				}
			}
			continue
		}
		frags := literalFragments(literal)
		if len(frags) == 0 {
			continue
		}
		preFloor, sufFloor := frags[len(frags)-2], frags[len(frags)-1]
		hasPre, hasSuf := strings.Contains(text, preFloor), strings.Contains(text, sufFloor)
		for i, frag := range frags {
			if i%2 == 0 {
				if !hasPre {
					continue
				}
			} else if !hasSuf {
				continue
			}
			n := strings.Count(text, frag)
			if n == 0 {
				continue
			}
			count += n
			text = strings.ReplaceAll(text, frag, redactReplacement)
			hasPre, hasSuf = strings.Contains(text, preFloor), strings.Contains(text, sufFloor)
		}
	}
	for _, pattern := range patterns {
		matches := pattern.FindAllStringIndex(text, -1)
		if len(matches) == 0 {
			continue
		}
		count += len(matches)
		text = pattern.ReplaceAllString(text, redactReplacement)
	}
	return text, count
}

func redactResultDir(root string, literals []string, patterns []*regexp.Regexp, report *RedactReport) error {
	return forEachResultText(root, func(path, rel, text string) error {
		replaced, count := redactString(text, literals, patterns)
		if count == 0 {
			return nil
		}
		tmp := path + ".redact-tmp"
		if err := os.WriteFile(tmp, []byte(replaced), 0o600); err != nil {
			return err
		}
		if err := os.Remove(path); err != nil {
			_ = os.Remove(tmp)
			return err
		}
		if err := os.Rename(tmp, path); err != nil {
			_ = os.Remove(tmp)
			return err
		}
		report.FileMatches += count
		return nil
	}, func(rel string) { report.SkippedFiles = append(report.SkippedFiles, rel) })
}

func forEachResultText(root string, visit func(path, rel, text string) error, skipped func(rel string)) error {
	return filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		if strings.HasPrefix(strings.ToUpper(entry.Name()), "CLAUDE") {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if bytesBinary(data) {
			rel, _ := filepath.Rel(root, path)
			if skipped != nil {
				skipped(filepath.ToSlash(rel))
			}
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		return visit(path, filepath.ToSlash(rel), string(data))
	})
}

func bytesBinary(data []byte) bool { return bytesIndexByte(data, 0) >= 0 || !utf8.Valid(data) }

func bytesIndexByte(data []byte, target byte) int {
	for i, b := range data {
		if b == target {
			return i
		}
	}
	return -1
}
