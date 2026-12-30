package jobstore

import (
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/inhere/gofer/internal/util"
)

// Decision lifecycle states (decision channel, Part C §C3). A decision starts
// OPEN; a human answer moves it to ANSWERED; a timeout moves it to EXPIRED.
// Expiry is LAZY: nothing sweeps the table; every read/answer path first runs
// expireDueDecisions so a past-deadline OPEN row surfaces as EXPIRED (plan D2).
const (
	DecisionOpen     = "OPEN"
	DecisionAnswered = "ANSWERED"
	DecisionExpired  = "EXPIRED"
)

// Decision timeout bounds (plan D4). The authoritative clamp lives in
// InsertDecision so every entry face (HTTP/CLI/MCP) is covered; entry faces may
// additionally clamp for early failure. DefaultDecisionTimeoutSec applies when
// timeout_sec <= 0 is passed.
const (
	MinDecisionTimeoutSec     = 2
	MaxDecisionTimeoutSec     = 86400
	DefaultDecisionTimeoutSec = 1800
)

// ValidDecisionState reports whether s is one of the decision states.
func ValidDecisionState(s string) bool {
	switch s {
	case DecisionOpen, DecisionAnswered, DecisionExpired:
		return true
	}
	return false
}

// PlanDecision is an agent-raised question waiting for a human answer. PlanID ""
// is a global question (no plan attached); OptionsJSON "" means free-text answer
// (an empty JSON array "[]" is normalised to "" on insert so a zero-option
// choice card can never be projected). Timestamps are unix seconds.
type PlanDecision struct {
	RowID       int64 `json:"-"`
	ID          string
	PlanID      string
	Title       string
	Question    string
	OptionsJSON string
	Answer      string
	State       string
	TimeoutSec  int64
	AskedAt     int64
	AnsweredAt  int64
	AnsweredBy  string
	// SessionID / Kind are the session-relay additive columns (SESS-01 D3): a
	// relay turn is a decision with Kind = DecisionKindRelay owned by an agent
	// session; plain gofer_ask_human decisions leave both empty.
	SessionID string
	Kind      string
	// ReleasedBy is set when the turn was closed WITHOUT an answer (SR-A5:
	// "user_returned" = the hook saw the human come back and released the wait).
	// Empty for answered / timed-out turns.
	ReleasedBy string
	// AckedAt/AckedBy mark an OPEN relay turn as read without answering it. The
	// hook remains blocked and the turn can still be answered later.
	AckedAt int64
	AckedBy string
	// Detail is the JSON audit blob of a delivery that was not a turn (design
	// §9.1 A): path A's tmux injection records {"path":"tmux","job_id":"…"} — the
	// internal job that typed the reply into the terminal. Empty for real turns.
	Detail string
	// NeedsReply is set when the agent marked this relay turn as needing a human
	// reply (the [needs-reply] marker). ReleasedAt is the unix second the turn was
	// closed without an answer (0 = answered or still open).
	NeedsReply bool  `json:"needs_reply,omitempty"`
	ReleasedAt int64 `json:"released_at,omitempty"`
	// AskKey / AskScope / RepeatCount are the repeated-ask columns (see
	// decisions_repeat.go): the agent's own question key, the todo (or job) the
	// ask belongs to, and how many times that question was asked. Empty / 0 when
	// the ask carried no key.
	AskKey      string `json:"ask_key,omitempty"`
	AskScope    string `json:"ask_scope,omitempty"`
	RepeatCount int    `json:"repeat_count,omitempty"`
}

// SessionDecisionPage is a stable newest-first page of decisions. NextBefore is
// an opaque cursor that can be sent back as the before query parameter.
type SessionDecisionPage struct {
	Decisions  []*PlanDecision
	HasMore    bool
	NextBefore string
}

type decisionCursor struct {
	AskedAt int64 `json:"asked_at"`
	RowID   int64 `json:"rowid"`
}

func encodeDecisionCursor(d *PlanDecision) string {
	b, _ := json.Marshal(decisionCursor{AskedAt: d.AskedAt, RowID: d.RowID})
	return base64.RawURLEncoding.EncodeToString(b)
}

func decodeDecisionCursor(raw string) (decisionCursor, error) {
	if raw == "" {
		return decisionCursor{}, nil
	}
	b, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return decisionCursor{}, fmt.Errorf("invalid before cursor: %w", err)
	}
	var c decisionCursor
	if err := json.Unmarshal(b, &c); err != nil || c.RowID <= 0 {
		return decisionCursor{}, errors.New("invalid before cursor")
	}
	return c, nil
}

// DecisionKindRelay marks a decision that is a session-relay turn (the hook
// posted the agent's last message; the human answer is injected back).
const DecisionKindRelay = "relay"

const selectDecisionCols = `SELECT rowid, id, COALESCE(plan_id,''), COALESCE(title,''),
  COALESCE(question,''), COALESCE(options_json,''), COALESCE(answer,''),
  state, COALESCE(timeout_sec,1800), asked_at,
  COALESCE(answered_at,0), COALESCE(answered_by,''),
	COALESCE(session_id,''), COALESCE(kind,''), COALESCE(released_by,''), COALESCE(detail,'')
	, COALESCE(acked_at,0), COALESCE(acked_by,''), COALESCE(needs_reply,0), COALESCE(released_at,0)
	, COALESCE(ask_key,''), COALESCE(ask_scope,''), COALESCE(repeat_count,0)
  FROM plan_decisions`

func scanDecision(sc rowScanner) (PlanDecision, error) {
	var d PlanDecision
	var needsReply int
	err := sc.Scan(&d.RowID, &d.ID, &d.PlanID, &d.Title, &d.Question, &d.OptionsJSON,
		&d.Answer, &d.State, &d.TimeoutSec, &d.AskedAt, &d.AnsweredAt, &d.AnsweredBy,
		&d.SessionID, &d.Kind, &d.ReleasedBy, &d.Detail, &d.AckedAt, &d.AckedBy, &needsReply, &d.ReleasedAt,
		&d.AskKey, &d.AskScope, &d.RepeatCount)
	d.NeedsReply = needsReply != 0
	return d, err
}

// decisionRandomSuffix is the jobstore-local equivalent of job.RandomSuffix
// (jobstore must stay job-import-free to avoid the job -> jobstore -> job
// cycle, see store.go). 8 lowercase hex chars from crypto/rand.
func decisionRandomSuffix() string {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%08x", time.Now().UnixNano()&0xffffffff)
	}
	return hex.EncodeToString(b[:])
}

// InsertDecision persists a new decision. It is the single收口 point for the
// invariants every entry face relies on (plan HIGH-2 + 二审补丁③④):
//   - an empty ID is generated here (util.ShortID("dec-", now)) because the MCP
//     standalone deployment reaches the store directly, bypassing httpapi;
//   - TimeoutSec is clamped to [2, 86400]; <= 0 falls back to the 1800s default;
//   - an empty OptionsJSON array "[]" is normalised to NULL (= free-text) so a
//     zero-option choice card (dead UI) can never be projected;
//   - AskedAt 0 is stamped with now (seconds); State "" defaults to OPEN.
func (s *Store) InsertDecision(d *PlanDecision) error {
	defer s.emit(Change{Kind: ChangeDecision})
	if d.Title == "" {
		return errors.New("jobstore: InsertDecision: empty title")
	}
	if d.Question == "" {
		return errors.New("jobstore: InsertDecision: empty question")
	}
	if d.ID == "" {
		d.ID = util.ShortID("dec-", time.Now())
	}
	switch {
	case d.TimeoutSec <= 0:
		d.TimeoutSec = DefaultDecisionTimeoutSec
	case d.TimeoutSec < MinDecisionTimeoutSec:
		d.TimeoutSec = MinDecisionTimeoutSec
	case d.TimeoutSec > MaxDecisionTimeoutSec:
		d.TimeoutSec = MaxDecisionTimeoutSec
	}
	if d.OptionsJSON == "[]" {
		d.OptionsJSON = ""
	}
	if d.State == "" {
		d.State = DecisionOpen
	}
	if !ValidDecisionState(d.State) {
		return fmt.Errorf("jobstore: InsertDecision: invalid state %q", d.State)
	}
	if d.AskedAt == 0 {
		d.AskedAt = s.unixNow()
	}
	var planID, options, sessionID, kind, detail any
	if d.PlanID != "" {
		planID = d.PlanID
	}
	if d.OptionsJSON != "" {
		options = d.OptionsJSON
	}
	if d.SessionID != "" {
		sessionID = d.SessionID
	}
	if d.Kind != "" {
		kind = d.Kind
	}
	if d.Detail != "" {
		detail = d.Detail
	}
	needsReply := 0
	if d.NeedsReply {
		needsReply = 1
	}
	d.AskKey = NormalizeAskKey(d.AskKey)
	if d.AskKey != "" && d.RepeatCount < 1 {
		d.RepeatCount = 1
	}
	const q = `INSERT INTO plan_decisions
  (id, plan_id, title, question, options_json, answer, state, timeout_sec, asked_at, answered_at, answered_by, session_id, kind, detail, needs_reply, ask_key, ask_scope, repeat_count)
  VALUES (?,?,?,?,?,NULL,?,?,?,NULL,NULL,?,?,?,?,?,?,?)`
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if _, err := s.db.Exec(q, d.ID, planID, d.Title, d.Question, options,
		d.State, d.TimeoutSec, d.AskedAt, sessionID, kind, detail, needsReply,
		d.AskKey, d.AskScope, d.RepeatCount); err != nil {
		return fmt.Errorf("jobstore: insert decision %q: %w", d.ID, err)
	}
	return nil
}

// InsertAnsweredDecision persists a decision that is already answered (a hook
// auto-answer or an allow_permission record), in ONE parameterised INSERT: it
// writes answer, state='ANSWERED', answered_at and answered_by together with
// every other column, so no transient OPEN row ever exists (zero schema change).
// It mirrors InsertDecision for ID generation, timeout clamp, empty OptionsJSON
// normalisation, NULL-able columns and repeated-ask bookkeeping.
func (s *Store) InsertAnsweredDecision(d *PlanDecision) error {
	inserted := false
	defer func() { // after the unlock below
		if inserted {
			s.emit(Change{Kind: ChangeDecision})
		}
	}()
	if d == nil {
		return errors.New("jobstore: InsertAnsweredDecision: nil decision")
	}
	if strings.TrimSpace(d.Title) == "" {
		return errors.New("jobstore: InsertAnsweredDecision: empty title")
	}
	if strings.TrimSpace(d.Question) == "" {
		return errors.New("jobstore: InsertAnsweredDecision: empty question")
	}
	if strings.TrimSpace(d.Answer) == "" {
		return errors.New("jobstore: InsertAnsweredDecision: empty answer")
	}
	if strings.TrimSpace(d.AnsweredBy) == "" {
		return errors.New("jobstore: InsertAnsweredDecision: empty answered_by")
	}
	if strings.TrimSpace(d.ID) == "" {
		d.ID = util.ShortID("dec-", time.Now())
	}
	switch {
	case d.TimeoutSec <= 0:
		d.TimeoutSec = DefaultDecisionTimeoutSec
	case d.TimeoutSec < MinDecisionTimeoutSec:
		d.TimeoutSec = MinDecisionTimeoutSec
	case d.TimeoutSec > MaxDecisionTimeoutSec:
		d.TimeoutSec = MaxDecisionTimeoutSec
	}
	if d.OptionsJSON == "[]" {
		d.OptionsJSON = ""
	}
	d.State = DecisionAnswered
	if d.AskedAt == 0 {
		d.AskedAt = s.unixNow()
	}
	if d.AnsweredAt == 0 {
		d.AnsweredAt = s.unixNow()
	}
	var planID, options, sessionID, kind, detail any
	if d.PlanID != "" {
		planID = d.PlanID
	}
	if d.OptionsJSON != "" {
		options = d.OptionsJSON
	}
	if d.SessionID != "" {
		sessionID = d.SessionID
	}
	if d.Kind != "" {
		kind = d.Kind
	}
	if d.Detail != "" {
		detail = d.Detail
	}
	needsReply := 0
	if d.NeedsReply {
		needsReply = 1
	}
	d.AskKey = NormalizeAskKey(d.AskKey)
	if d.AskKey != "" && d.RepeatCount < 1 {
		d.RepeatCount = 1
	}
	const q = `INSERT INTO plan_decisions
  (id, plan_id, title, question, options_json, answer, state, timeout_sec, asked_at, answered_at, answered_by, session_id, kind, detail, needs_reply, ask_key, ask_scope, repeat_count)
  VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if _, err := s.db.Exec(q, d.ID, planID, d.Title, d.Question, options,
		d.Answer, d.State, d.TimeoutSec, d.AskedAt, d.AnsweredAt, d.AnsweredBy,
		sessionID, kind, detail, needsReply, d.AskKey, d.AskScope, d.RepeatCount); err != nil {
		return fmt.Errorf("jobstore: insert answered decision %q: %w", d.ID, err)
	}
	inserted = true
	return nil
}

// GetDecision returns a decision by id. ok is false with nil error when absent.
// Lazy expiry runs first (plan D2) so a past-deadline row reads back EXPIRED.
//
// 🔒 Lock discipline (plan HIGH-1, SetTodoDone precedent): expireDueDecisions
// takes writeMu itself; callers here must NOT hold writeMu when calling it
// (sync.Mutex is not re-entrant) and take their own lock afterwards if needed.
func (s *Store) GetDecision(id string) (PlanDecision, bool, error) {
	if err := s.expireDueDecisions(); err != nil {
		return PlanDecision{}, false, err
	}
	d, err := scanDecision(s.db.QueryRow(selectDecisionCols+" WHERE id = ?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return PlanDecision{}, false, nil
	}
	if err != nil {
		return PlanDecision{}, false, fmt.Errorf("jobstore: get decision %q: %w", id, err)
	}
	return d, true, nil
}

// ListDecisions returns decisions, optionally filtered by state ("" = all)
// and/or plan id ("" = all plans), oldest-asked first. Lazy expiry runs first
// (plan D2) so the bell never shows an "eternally OPEN" ghost card.
func (s *Store) ListDecisions(state, planID string) ([]*PlanDecision, error) {
	if state != "" && !ValidDecisionState(state) {
		return nil, fmt.Errorf("jobstore: list decisions: invalid state %q", state)
	}
	if err := s.expireDueDecisions(); err != nil {
		return nil, err
	}
	query := selectDecisionCols
	var args []any
	where := ""
	if state != "" {
		where += " state = ?"
		args = append(args, state)
	}
	if planID != "" {
		if where != "" {
			where += " AND"
		}
		where += " plan_id = ?"
		args = append(args, planID)
	}
	if where != "" {
		query += " WHERE" + where
	}
	query += " ORDER BY asked_at ASC, rowid ASC"
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, fmt.Errorf("jobstore: list decisions: %w", err)
	}
	defer rows.Close()
	out := make([]*PlanDecision, 0)
	for rows.Next() {
		d, scanErr := scanDecision(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("jobstore: scan decision row: %w", scanErr)
		}
		dd := d
		out = append(out, &dd)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("jobstore: list decisions rows: %w", err)
	}
	return out, nil
}

// AnswerDecision records a human answer. It first runs lazy expiry (plan M2:
// answering a past-deadline decision must not succeed), then a single
// conditional UPDATE gated on state='OPEN' — a second answer, or a race with
// expiry, affects 0 rows and reports ok=false (plan D3, 验收3).
func (s *Store) AnswerDecision(id, answer, answeredBy string) (bool, error) {
	return s.answerDecision(id, answer, answeredBy, "")
}

// AnswerDecisionIf is AnswerDecision that only answers while the decision still has the
// card fingerprint expect ("" = no condition); otherwise nothing is written and the error is
// ErrStaleCard. The check and the write happen under the same write lock.
func (s *Store) AnswerDecisionIf(id, answer, answeredBy, expect string) (bool, error) {
	return s.answerDecision(id, answer, answeredBy, expect)
}

func (s *Store) answerDecision(id, answer, answeredBy, expect string) (bool, error) {
	defer s.emit(Change{Kind: ChangeDecision})
	noted := false
	defer func() { // after the unlock below (defers run last-in first-out)
		if noted {
			s.emit(Change{Kind: ChangeWork})
		}
	}()
	releaseScope := ""
	defer func() { s.releaseRepeatBlock(releaseScope) }() // after the unlock below
	if err := s.expireDueDecisions(); err != nil {
		return false, err
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if expect != "" {
		cur, err := scanDecision(s.db.QueryRow(selectDecisionCols+" WHERE id = ?", id))
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return false, nil
			}
			return false, fmt.Errorf("jobstore: read decision %q: %w", id, err)
		}
		if DecisionFingerprint(cur) != expect {
			return false, ErrStaleCard
		}
	}
	const q = `UPDATE plan_decisions
  SET state='ANSWERED', answer=?, answered_at=?, answered_by=?
  WHERE id=? AND state='OPEN'`
	res, err := s.db.Exec(q, answer, s.unixNow(), answeredBy, id)
	if err != nil {
		return false, fmt.Errorf("jobstore: answer decision %q: %w", id, err)
	}
	n, _ := res.RowsAffected()
	if n == 1 {
		noted = s.noteDecisionAnsweredLocked(id, answer, answeredBy)
		releaseScope = s.repeatBlockScopeLocked(id)
	}
	return n == 1, nil
}

// AckDecision marks an OPEN decision as read without changing its lifecycle.
// Repeating the operation is idempotent; non-OPEN decisions are not ackable.
func (s *Store) AckDecision(id, ackedBy string) (bool, error) {
	return s.ackDecision(id, ackedBy, "")
}

// AckDecisionIf is AckDecision that only acks while the decision still has the card
// fingerprint expect ("" = no condition); otherwise nothing is written and the error is
// ErrStaleCard. The check and the write happen under the same write lock.
func (s *Store) AckDecisionIf(id, ackedBy, expect string) (bool, error) {
	return s.ackDecision(id, ackedBy, expect)
}

func (s *Store) ackDecision(id, ackedBy, expect string) (bool, error) {
	defer s.emit(Change{Kind: ChangeDecision})
	if id == "" {
		return false, errors.New("jobstore: ack decision: empty id")
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if expect != "" {
		cur, err := scanDecision(s.db.QueryRow(selectDecisionCols+" WHERE id = ?", id))
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return false, nil
			}
			return false, fmt.Errorf("jobstore: read decision %q: %w", id, err)
		}
		if DecisionFingerprint(cur) != expect {
			return false, ErrStaleCard
		}
	}
	const q = `UPDATE plan_decisions
  SET acked_at=COALESCE(acked_at,?), acked_by=COALESCE(NULLIF(acked_by,''),?)
  WHERE id=? AND state='OPEN'`
	res, err := s.db.Exec(q, s.unixNow(), ackedBy, id)
	if err != nil {
		return false, fmt.Errorf("jobstore: ack decision %q: %w", id, err)
	}
	n, _ := res.RowsAffected()
	if n == 1 {
		return true, nil
	}
	var state string
	if err := s.db.QueryRow(`SELECT state FROM plan_decisions WHERE id=?`, id).Scan(&state); errors.Is(err, sql.ErrNoRows) {
		return false, nil
	} else if err != nil {
		return false, fmt.Errorf("jobstore: check ack decision %q: %w", id, err)
	}
	return false, nil
}

// UnackDecision clears the read marker on an OPEN decision. It is idempotent
// and never changes a settled decision.
func (s *Store) UnackDecision(id string) (bool, error) {
	defer s.emit(Change{Kind: ChangeDecision})
	if id == "" {
		return false, errors.New("jobstore: unack decision: empty id")
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	res, err := s.db.Exec(`UPDATE plan_decisions SET acked_at=NULL, acked_by=NULL WHERE id=? AND state='OPEN'`, id)
	if err != nil {
		return false, fmt.Errorf("jobstore: unack decision %q: %w", id, err)
	}
	n, _ := res.RowsAffected()
	if n == 1 {
		return true, nil
	}
	return false, nil
}

// expireDueDecisions lazily moves past-deadline OPEN decisions to EXPIRED
// (plan D2; the only author of EXPIRED — there is no active ExpireDecision, H1).
// asked_at + timeout_sec is in SECONDS (B1: never multiply by 1000).
//
// 🔒 It takes writeMu ITSELF; callers must not hold writeMu when calling it
// (plan HIGH-1: sync.Mutex is not re-entrant).
func (s *Store) expireDueDecisions() error {
	n, err := s.expireDueLocked()
	if n > 0 {
		s.emit(Change{Kind: ChangeDecision}) // after the write lock is released
	}
	return err
}

func (s *Store) expireDueLocked() (int64, error) {
	// Read-only probe first: this runs on every read path, and taking writeMu just to find
	// nothing due made every reader queue behind the writers.
	var one int
	switch err := s.db.QueryRow(`SELECT 1 FROM plan_decisions WHERE state='OPEN' AND asked_at + timeout_sec <= ? LIMIT 1`,
		s.unixNow()).Scan(&one); {
	case errors.Is(err, sql.ErrNoRows):
		return 0, nil
	case err != nil:
		return 0, fmt.Errorf("jobstore: probe due decisions: %w", err)
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	// released_at is the deadline, not the scan time: expiry is lazy, so the scan
	// can run long after the turn actually lapsed.
	const q = `UPDATE plan_decisions SET state='EXPIRED', released_at = asked_at + timeout_sec
  WHERE state='OPEN' AND asked_at + timeout_sec <= ?`
	res, err := s.db.Exec(q, s.unixNow())
	if err != nil {
		return 0, fmt.Errorf("jobstore: expire due decisions: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// ExpireDueDecisions is the exported sweep of the lazy expiry: the serve loop calls it
// on a timer so a decision that ran past its deadline moves to EXPIRED (and notifies
// the browser's pending topic) even when nobody happens to read it.
func (s *Store) ExpireDueDecisions() error { return s.expireDueDecisions() }

// ListSessionDecisions returns the relay turns (and any other decisions) owned
// by an agent session, NEWEST first. before is an opaque cursor returned by a
// previous page; ordering is asked_at DESC, rowid DESC so same-second rows use
// SQLite insertion order. limit <= 0 uses the public default of 10.
func (s *Store) ListSessionDecisions(sessionID, state string, limit int, before string) (SessionDecisionPage, error) {
	if sessionID == "" {
		return SessionDecisionPage{}, errors.New("jobstore: list session decisions: empty session_id")
	}
	if state != "" && !ValidDecisionState(state) {
		return SessionDecisionPage{}, fmt.Errorf("jobstore: list session decisions: invalid state %q", state)
	}
	if err := s.expireDueDecisions(); err != nil {
		return SessionDecisionPage{}, err
	}
	cursor, err := decodeDecisionCursor(before)
	if err != nil {
		return SessionDecisionPage{}, fmt.Errorf("jobstore: list session decisions: %w", err)
	}
	if limit <= 0 {
		limit = 10
	}
	q := selectDecisionCols + " WHERE session_id = ?"
	args := []any{sessionID}
	if state != "" {
		q += " AND state = ?"
		args = append(args, state)
	}
	if before != "" {
		q += " AND (asked_at < ? OR (asked_at = ? AND rowid < ?))"
		args = append(args, cursor.AskedAt, cursor.AskedAt, cursor.RowID)
	}
	q += " ORDER BY asked_at DESC, rowid DESC LIMIT ?"
	args = append(args, limit+1)
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return SessionDecisionPage{}, fmt.Errorf("jobstore: list session decisions: %w", err)
	}
	defer rows.Close()
	out := make([]*PlanDecision, 0)
	for rows.Next() && len(out) <= limit {
		d, scanErr := scanDecision(rows)
		if scanErr != nil {
			return SessionDecisionPage{}, fmt.Errorf("jobstore: scan decision row: %w", scanErr)
		}
		dd := d
		out = append(out, &dd)
	}
	if err := rows.Err(); err != nil {
		return SessionDecisionPage{}, fmt.Errorf("jobstore: list session decisions rows: %w", err)
	}
	page := SessionDecisionPage{}
	if len(out) > limit {
		page.HasMore = true
		out = out[:limit]
	}
	page.Decisions = out
	if len(out) > 0 && page.HasMore {
		page.NextBefore = encodeDecisionCursor(out[len(out)-1])
	}
	return page, nil
}

// ReleaseDecision closes an OPEN decision WITHOUT an answer: state EXPIRED plus
// the released_by tag (SR-A5, "user_returned"). ok is false when the row is
// unknown or no longer OPEN — an answer that beat the release wins.
//
// 🔒 Takes writeMu itself; callers must not hold it.
func (s *Store) ReleaseDecision(id, releasedBy string) (bool, error) {
	defer s.emit(Change{Kind: ChangeDecision})
	if id == "" {
		return false, errors.New("jobstore: release decision: empty id")
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	res, err := s.db.Exec(`UPDATE plan_decisions SET state='EXPIRED', released_by=?, released_at=?
  WHERE id = ? AND state='OPEN'`, releasedBy, s.unixNow(), id)
	if err != nil {
		return false, fmt.Errorf("jobstore: release decision %q: %w", id, err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// ExpireSessionDecisions moves every OPEN decision of a session to EXPIRED
// (relay switched off while a turn was waiting: the hook must stop waiting and
// let the agent stop normally). It returns the number of rows expired.
//
// 🔒 Takes writeMu itself; callers must not hold it.
func (s *Store) ExpireSessionDecisions(sessionID string) (int64, error) {
	defer s.emit(Change{Kind: ChangeDecision})
	if sessionID == "" {
		return 0, errors.New("jobstore: expire session decisions: empty session_id")
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	res, err := s.db.Exec(`UPDATE plan_decisions SET state='EXPIRED', released_at=? WHERE state='OPEN' AND session_id = ?`, s.unixNow(), sessionID)
	if err != nil {
		return 0, fmt.Errorf("jobstore: expire session decisions %q: %w", sessionID, err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}
