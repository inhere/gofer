package jobstore

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Review annotations on a project document (design 2026-12-01-stage-review-and-visibility,
// part 1) and the review rounds of a stage flow. An annotation is located by its quote plus
// the text around it, never by an offset, so it survives edits that leave the quote alone.

// Annotation kinds and states.
const (
	AnnKindComment  = "comment"
	AnnKindChange   = "change"
	AnnKindQuestion = "question"

	AnnOpen     = "open"
	AnnResolved = "resolved"
)

// Bounds of the stored text fields (runes are not counted: they are byte caps on purpose).
const (
	AnnContextMax = 64
	AnnQuoteMax   = 4096
	AnnBodyMax    = 8192
)

// Errors surfaced to the entry layers.
var (
	ErrAnnotationNotFound = errors.New("annotation not found")
	ErrAnnotationInvalid  = errors.New("invalid annotation")
)

// ValidAnnKind reports whether kind is one of the annotation kinds.
func ValidAnnKind(kind string) bool {
	return kind == AnnKindComment || kind == AnnKindChange || kind == AnnKindQuestion
}

// DocAnnotation is one annotation. Path is relative to the project root (slash-separated,
// after the doc reader's base was resolved). WorkItemID / ReviewRound are set when the
// annotation was made in a work item's context.
type DocAnnotation struct {
	ID          string `json:"id"`
	Project     string `json:"project"`
	Path        string `json:"path"`
	DocCommit   string `json:"doc_commit,omitempty"`
	Quote       string `json:"quote"`
	Prefix      string `json:"prefix,omitempty"`
	Suffix      string `json:"suffix,omitempty"`
	Kind        string `json:"kind"`
	Body        string `json:"body,omitempty"`
	Replacement string `json:"replacement,omitempty"`
	Author      string `json:"author,omitempty"`
	WorkItemID  string `json:"work_item_id,omitempty"`
	ReviewRound int    `json:"review_round,omitempty"`
	State       string `json:"state"`
	ResolvedBy  string `json:"resolved_by,omitempty"`
	CreatedAt   int64  `json:"created_at"`
	UpdatedAt   int64  `json:"updated_at"`
	ResolvedAt  int64  `json:"resolved_at,omitempty"`
}

// AnnotationFilter narrows ListDocAnnotations; empty fields do not filter. Round < 0 does
// not filter by round (0 is a valid "no round" value, so it cannot be the zero default).
type AnnotationFilter struct {
	Project    string
	Path       string
	WorkItemID string
	Round      int
	State      string
}

// migrateDocAnnotations creates the annotation and review-round tables. They are new tables,
// so the base schema does not need them and an older database simply gets them here.
func (s *Store) migrateDocAnnotations() error {
	for _, stmt := range []string{
		`CREATE TABLE IF NOT EXISTS doc_annotations (
  id           TEXT PRIMARY KEY,
  project      TEXT NOT NULL,
  path         TEXT NOT NULL,
  doc_commit   TEXT NOT NULL DEFAULT '',
  quote        TEXT NOT NULL DEFAULT '',
  prefix       TEXT NOT NULL DEFAULT '',
  suffix       TEXT NOT NULL DEFAULT '',
  kind         TEXT NOT NULL,
  body         TEXT NOT NULL DEFAULT '',
  replacement  TEXT NOT NULL DEFAULT '',
  author       TEXT NOT NULL DEFAULT '',
  work_item_id TEXT NOT NULL DEFAULT '',
  review_round INTEGER NOT NULL DEFAULT 0,
  state        TEXT NOT NULL DEFAULT 'open',
  resolved_by  TEXT NOT NULL DEFAULT '',
  created_at   INTEGER NOT NULL DEFAULT 0,
  updated_at   INTEGER NOT NULL DEFAULT 0,
  resolved_at  INTEGER NOT NULL DEFAULT 0
)`,
		`CREATE INDEX IF NOT EXISTS idx_doc_annotations_doc ON doc_annotations(project, path, state)`,
		`CREATE INDEX IF NOT EXISTS idx_doc_annotations_item ON doc_annotations(work_item_id, review_round)`,
		`CREATE TABLE IF NOT EXISTS stage_review_rounds (
  work_item_id TEXT NOT NULL,
  round        INTEGER NOT NULL,
  entered_at   INTEGER NOT NULL DEFAULT 0,
  docs_json    TEXT NOT NULL DEFAULT '{}',
  feedback     TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (work_item_id, round)
)`,
	} {
		if _, err := s.db.Exec(stmt); err != nil {
			return fmt.Errorf("jobstore: migrate doc annotations: %w", err)
		}
	}
	return nil
}

func newAnnotationID() string {
	var b [5]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "an-0000000000"
	}
	return "an-" + hex.EncodeToString(b[:])
}

const selectAnnCols = `SELECT id, project, path, doc_commit, quote, prefix, suffix, kind, body, replacement, author,
  work_item_id, review_round, state, resolved_by, created_at, updated_at, resolved_at FROM doc_annotations`

func scanAnnotation(sc rowScanner) (DocAnnotation, error) {
	var a DocAnnotation
	err := sc.Scan(&a.ID, &a.Project, &a.Path, &a.DocCommit, &a.Quote, &a.Prefix, &a.Suffix, &a.Kind, &a.Body,
		&a.Replacement, &a.Author, &a.WorkItemID, &a.ReviewRound, &a.State, &a.ResolvedBy, &a.CreatedAt, &a.UpdatedAt, &a.ResolvedAt)
	return a, err
}

// CreateDocAnnotation stores a new open annotation. Project, Path, Quote and a valid Kind are
// required; a change needs a replacement, a comment or question needs a body. The context
// fields are cut to AnnContextMax bytes (prefix keeps its tail, suffix its head).
func (s *Store) CreateDocAnnotation(in DocAnnotation) (DocAnnotation, error) {
	in.Project, in.Path = strings.TrimSpace(in.Project), strings.TrimSpace(in.Path)
	in.Kind = strings.TrimSpace(in.Kind)
	switch {
	case in.Project == "" || in.Path == "":
		return DocAnnotation{}, fmt.Errorf("%w: project and path are required", ErrAnnotationInvalid)
	case !ValidAnnKind(in.Kind):
		return DocAnnotation{}, fmt.Errorf("%w: kind must be comment, change or question", ErrAnnotationInvalid)
	case strings.TrimSpace(in.Quote) == "":
		return DocAnnotation{}, fmt.Errorf("%w: the quoted text is required", ErrAnnotationInvalid)
	case len(in.Quote) > AnnQuoteMax || len(in.Body) > AnnBodyMax || len(in.Replacement) > AnnBodyMax:
		return DocAnnotation{}, fmt.Errorf("%w: text too long (quote %d, body and replacement %d bytes at most)", ErrAnnotationInvalid, AnnQuoteMax, AnnBodyMax)
	case in.Kind == AnnKindChange && strings.TrimSpace(in.Replacement) == "":
		return DocAnnotation{}, fmt.Errorf("%w: a change needs the replacement text", ErrAnnotationInvalid)
	case in.Kind != AnnKindChange && strings.TrimSpace(in.Body) == "":
		return DocAnnotation{}, fmt.Errorf("%w: a %s needs a body", ErrAnnotationInvalid, in.Kind)
	}
	if len(in.Prefix) > AnnContextMax {
		in.Prefix = tailBytes(in.Prefix, AnnContextMax)
	}
	if len(in.Suffix) > AnnContextMax {
		in.Suffix = headBytes(in.Suffix, AnnContextMax)
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	now := s.unixNow()
	in.ID, in.State, in.CreatedAt, in.UpdatedAt, in.ResolvedAt, in.ResolvedBy = newAnnotationID(), AnnOpen, now, now, 0, ""
	if _, err := s.db.Exec(`INSERT INTO doc_annotations(id, project, path, doc_commit, quote, prefix, suffix, kind, body,
  replacement, author, work_item_id, review_round, state, resolved_by, created_at, updated_at, resolved_at)
  VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		in.ID, in.Project, in.Path, in.DocCommit, in.Quote, in.Prefix, in.Suffix, in.Kind, in.Body, in.Replacement,
		in.Author, in.WorkItemID, in.ReviewRound, in.State, in.ResolvedBy, in.CreatedAt, in.UpdatedAt, in.ResolvedAt); err != nil {
		return DocAnnotation{}, fmt.Errorf("jobstore: create doc annotation: %w", err)
	}
	return in, nil
}

// headBytes keeps at most n bytes of the head of s without cutting a rune.
func headBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !isRuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// tailBytes keeps at most n bytes of the tail of s without cutting a rune.
func tailBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	i := len(s) - n
	for i < len(s) && !isRuneStart(s[i]) {
		i++
	}
	return s[i:]
}

func isRuneStart(b byte) bool { return b&0xC0 != 0x80 }

// GetDocAnnotation reads one annotation; ok=false when it does not exist.
func (s *Store) GetDocAnnotation(id string) (DocAnnotation, bool, error) {
	a, err := scanAnnotation(s.db.QueryRow(selectAnnCols+` WHERE id = ?`, strings.TrimSpace(id)))
	if errors.Is(err, sql.ErrNoRows) {
		return DocAnnotation{}, false, nil
	}
	if err != nil {
		return DocAnnotation{}, false, fmt.Errorf("jobstore: get doc annotation: %w", err)
	}
	return a, true, nil
}

// ListDocAnnotations lists the annotations matching f, oldest first.
func (s *Store) ListDocAnnotations(f AnnotationFilter) ([]DocAnnotation, error) {
	q := selectAnnCols + ` WHERE 1=1`
	var args []any
	add := func(col, v string) {
		if v = strings.TrimSpace(v); v != "" {
			q += ` AND ` + col + ` = ?`
			args = append(args, v)
		}
	}
	add("project", f.Project)
	add("path", f.Path)
	add("work_item_id", f.WorkItemID)
	add("state", f.State)
	if f.Round >= 0 {
		q += ` AND review_round = ?`
		args = append(args, f.Round)
	}
	rows, err := s.db.Query(q+` ORDER BY created_at, id`, args...)
	if err != nil {
		return nil, fmt.Errorf("jobstore: list doc annotations: %w", err)
	}
	defer rows.Close()
	out := make([]DocAnnotation, 0)
	for rows.Next() {
		a, err := scanAnnotation(rows)
		if err != nil {
			return nil, fmt.Errorf("jobstore: scan doc annotation: %w", err)
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// SetDocAnnotationState resolves or reopens an annotation.
func (s *Store) SetDocAnnotationState(id, state, by string) (DocAnnotation, error) {
	if state != AnnOpen && state != AnnResolved {
		return DocAnnotation{}, fmt.Errorf("%w: state must be open or resolved", ErrAnnotationInvalid)
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	now := s.unixNow()
	resolvedAt, resolvedBy := int64(0), ""
	if state == AnnResolved {
		resolvedAt, resolvedBy = now, by
	}
	res, err := s.db.Exec(`UPDATE doc_annotations SET state=?, resolved_by=?, resolved_at=?, updated_at=? WHERE id=?`,
		state, resolvedBy, resolvedAt, now, strings.TrimSpace(id))
	if err != nil {
		return DocAnnotation{}, fmt.Errorf("jobstore: set doc annotation state: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return DocAnnotation{}, ErrAnnotationNotFound
	}
	a, _, err := s.GetDocAnnotation(id)
	return a, err
}

// DeleteDocAnnotation removes one annotation.
func (s *Store) DeleteDocAnnotation(id string) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	res, err := s.db.Exec(`DELETE FROM doc_annotations WHERE id=?`, strings.TrimSpace(id))
	if err != nil {
		return fmt.Errorf("jobstore: delete doc annotation: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrAnnotationNotFound
	}
	return nil
}

// Feedback outcomes of a review round's `back` (stage_review_rounds.feedback): where the
// annotation summary was delivered. FeedbackNone means nobody could take it, which is what
// the waiting card is derived from.
const (
	FeedbackSession = "session"
	FeedbackJob     = "job"
	FeedbackNone    = "none"
)

// ReviewRound is one entry of a flow into its review step: the commit of each linked design /
// plan document (keyed by its project-root-relative path) at that moment.
type ReviewRound struct {
	WorkItemID string            `json:"work_item_id"`
	Round      int               `json:"round"`
	EnteredAt  int64             `json:"entered_at"`
	Docs       map[string]string `json:"docs"`
	// Feedback is how the annotation summary of this round's back was delivered ("" = no
	// back with annotations yet).
	Feedback string `json:"feedback,omitempty"`
	// Run is the run of the flow the round belongs to; Round itself keeps counting up across
	// the runs of a work item, so annotations never meet another run's round.
	Run int `json:"run"`
}

// RecordReviewRound appends the next review round of a flow with the documents' commits.
func (s *Store) RecordReviewRound(id string, docs map[string]string) (ReviewRound, error) {
	id = strings.TrimSpace(id)
	if docs == nil {
		docs = map[string]string{}
	}
	raw, err := json.Marshal(docs)
	if err != nil {
		return ReviewRound{}, fmt.Errorf("jobstore: encode review round: %w", err)
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	var next int
	if err := s.db.QueryRow(`SELECT COALESCE(MAX(round),0)+1 FROM stage_review_rounds WHERE work_item_id=?`, id).Scan(&next); err != nil {
		return ReviewRound{}, fmt.Errorf("jobstore: next review round: %w", err)
	}
	now := s.unixNow()
	run := max(stageRunOn(s.db, id), 1)
	if _, err := s.db.Exec(`INSERT INTO stage_review_rounds(work_item_id, round, entered_at, docs_json, run) VALUES (?,?,?,?,?)`,
		id, next, now, string(raw), run); err != nil {
		return ReviewRound{}, fmt.Errorf("jobstore: record review round: %w", err)
	}
	return ReviewRound{WorkItemID: id, Round: next, EnteredAt: now, Docs: docs, Run: run}, nil
}

// ListReviewRounds returns the rounds of a flow, first round first.
func (s *Store) ListReviewRounds(id string) ([]ReviewRound, error) {
	rows, err := s.db.Query(`SELECT work_item_id, round, entered_at, docs_json, feedback, run FROM stage_review_rounds
  WHERE work_item_id=? ORDER BY round`, strings.TrimSpace(id))
	if err != nil {
		return nil, fmt.Errorf("jobstore: list review rounds: %w", err)
	}
	defer rows.Close()
	out := make([]ReviewRound, 0)
	for rows.Next() {
		var r ReviewRound
		var raw string
		if err := rows.Scan(&r.WorkItemID, &r.Round, &r.EnteredAt, &raw, &r.Feedback, &r.Run); err != nil {
			return nil, fmt.Errorf("jobstore: scan review round: %w", err)
		}
		if json.Unmarshal([]byte(raw), &r.Docs) != nil || r.Docs == nil {
			r.Docs = map[string]string{}
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// LatestReviewRound is the newest round of a flow's current run; ok=false when that run never
// entered review since rounds are recorded. An item without a flow reads all its rounds.
func (s *Store) LatestReviewRound(id string) (ReviewRound, bool, error) {
	list, err := s.ListReviewRounds(id)
	if err != nil {
		return ReviewRound{}, false, err
	}
	if run := stageRunOn(s.db, strings.TrimSpace(id)); run > 0 {
		kept := list[:0]
		for _, r := range list {
			if r.Run == run {
				kept = append(kept, r)
			}
		}
		list = kept
	}
	if len(list) == 0 {
		return ReviewRound{}, false, nil
	}
	return list[len(list)-1], true, nil
}

// SetReviewRoundFeedback records how the annotation summary of a round's back was delivered.
func (s *Store) SetReviewRoundFeedback(id string, round int, feedback string) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if _, err := s.db.Exec(`UPDATE stage_review_rounds SET feedback=? WHERE work_item_id=? AND round=?`,
		feedback, strings.TrimSpace(id), round); err != nil {
		return fmt.Errorf("jobstore: set review round feedback: %w", err)
	}
	return nil
}
