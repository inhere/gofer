package jobstore

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Thread states (design 2026-11-30-closed-loop-backbone §4.1).
const (
	ThreadOpen   = "open"
	ThreadIdle   = "idle"
	ThreadClosed = "closed"
)

// Thread event states (§5).
const (
	ThreadEventPending    = "pending"
	ThreadEventDispatched = "dispatched"
	ThreadEventDone       = "done"
	ThreadEventDropped    = "dropped"
)

// ThreadOwnerJob is the owner of a thread whose batches are each sent as a one-off job.
const ThreadOwnerJob = "job"

// ErrThreadNotFound is returned for an unknown thread id.
var ErrThreadNotFound = errors.New("jobstore: thread not found")

// ErrThreadInvalid marks a thread request with a missing or invalid field.
var ErrThreadInvalid = errors.New("jobstore: invalid thread")

// Thread is one external thread (IM conversation, PR, generic event stream).
type Thread struct {
	ID             string `json:"id"`
	Source         string `json:"source"`
	ExternalKey    string `json:"external_key"`
	ProjectKey     string `json:"project_key,omitempty"`
	WorkItemID     string `json:"work_item_id,omitempty"`
	Owner          string `json:"owner"`
	State          string `json:"state"`
	ReplyTarget    string `json:"reply_target,omitempty"`
	Cursor         string `json:"cursor,omitempty"`
	CreatedAt      int64  `json:"created_at"`
	LastEventAt    int64  `json:"last_event_at"`
	LastDispatchAt int64  `json:"last_dispatch_at"`
	DispatchDay    string `json:"dispatch_day,omitempty"`
	DispatchCount  int    `json:"dispatch_count"`
	// LimitedAt is when a claim last stopped at the daily dispatch limit with events
	// pending (0 = not limited now); a later successful claim clears it.
	LimitedAt int64 `json:"limited_at,omitempty"`
	// DroppedAt is when the scheduler gave up a batch it could not build a job for (0 = none
	// outstanding); DropCount is how many events went with it and DropNote the failure
	// reason. A later successful claim clears all three.
	DroppedAt int64  `json:"dropped_at,omitempty"`
	DropCount int    `json:"drop_count,omitempty"`
	DropNote  string `json:"drop_note,omitempty"`
}

// ThreadEvent is one queued event of a thread.
type ThreadEvent struct {
	ThreadID     string `json:"thread_id"`
	Seq          int64  `json:"seq"`
	Kind         string `json:"kind,omitempty"`
	Summary      string `json:"summary,omitempty"`
	Payload      string `json:"payload,omitempty"`
	DedupKey     string `json:"dedup_key,omitempty"`
	State        string `json:"state"`
	Batch        int64  `json:"batch,omitempty"`
	DispatchRef  string `json:"dispatch_ref,omitempty"`
	CreatedAt    int64  `json:"created_at"`
	DispatchedAt int64  `json:"dispatched_at,omitempty"`
	DoneAt       int64  `json:"done_at,omitempty"`
}

// ThreadFilter narrows ListThreads; empty fields match everything.
type ThreadFilter struct {
	Owner      string
	State      string
	ProjectKey string
	Source     string
	Limit      int
}

const threadCols = `id,source,external_key,project_key,work_item_id,owner,state,reply_target,cursor,created_at,last_event_at,last_dispatch_at,dispatch_day,dispatch_count,limited_at,dropped_at,drop_count,drop_note`

const threadEventCols = `thread_id,seq,kind,summary,payload,dedup_key,state,batch,dispatch_ref,created_at,dispatched_at,done_at`

func scanThread(r rowScanner) (Thread, error) {
	var t Thread
	err := r.Scan(&t.ID, &t.Source, &t.ExternalKey, &t.ProjectKey, &t.WorkItemID, &t.Owner, &t.State, &t.ReplyTarget, &t.Cursor, &t.CreatedAt, &t.LastEventAt, &t.LastDispatchAt, &t.DispatchDay, &t.DispatchCount, &t.LimitedAt, &t.DroppedAt, &t.DropCount, &t.DropNote)
	return t, err
}

func scanThreadEvent(r rowScanner) (ThreadEvent, error) {
	var e ThreadEvent
	err := r.Scan(&e.ThreadID, &e.Seq, &e.Kind, &e.Summary, &e.Payload, &e.DedupKey, &e.State, &e.Batch, &e.DispatchRef, &e.CreatedAt, &e.DispatchedAt, &e.DoneAt)
	return e, err
}

func newThreadID() string {
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("th-%012x", time.Now().UnixNano()&0xffffffffffff)
	}
	return "th-" + hex.EncodeToString(b[:])
}

// GetOrCreateThread returns the thread of (source, external_key), creating it from in when
// none exists. created reports whether this call created it. Concurrent callers with the
// same key converge on one row through the unique index: the insert is INSERT OR IGNORE and
// the winner is always re-read, never assumed. An existing thread is returned as stored
// (in's owner / project are not applied to it).
func (s *Store) GetOrCreateThread(in Thread) (t Thread, created bool, err error) {
	in.Source, in.ExternalKey = strings.TrimSpace(in.Source), strings.TrimSpace(in.ExternalKey)
	if in.Source == "" || in.ExternalKey == "" {
		return Thread{}, false, fmt.Errorf("%w: source and external_key are required", ErrThreadInvalid)
	}
	if in.Owner == "" {
		in.Owner = ThreadOwnerJob
	}
	if in.State == "" {
		in.State = ThreadOpen
	}
	now := time.Now().Unix()
	if in.CreatedAt == 0 {
		in.CreatedAt = now
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	res, err := s.db.Exec(`INSERT OR IGNORE INTO threads(id,source,external_key,project_key,work_item_id,owner,state,reply_target,cursor,created_at) VALUES(?,?,?,?,?,?,?,?,?,?)`,
		newThreadID(), in.Source, in.ExternalKey, in.ProjectKey, in.WorkItemID, in.Owner, in.State, in.ReplyTarget, in.Cursor, in.CreatedAt)
	if err != nil {
		return Thread{}, false, fmt.Errorf("jobstore: create thread: %w", err)
	}
	n, _ := res.RowsAffected()
	t, err = scanThread(s.db.QueryRow(`SELECT `+threadCols+` FROM threads WHERE source=? AND external_key=?`, in.Source, in.ExternalKey))
	if err != nil {
		return Thread{}, false, fmt.Errorf("jobstore: read thread: %w", err)
	}
	return t, n == 1, nil
}

// GetThread returns one thread (ok=false when unknown).
func (s *Store) GetThread(id string) (Thread, bool, error) {
	t, err := scanThread(s.db.QueryRow(`SELECT `+threadCols+` FROM threads WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Thread{}, false, nil
	}
	if err != nil {
		return Thread{}, false, fmt.Errorf("jobstore: get thread: %w", err)
	}
	return t, true, nil
}

// GetThreadByKey returns the thread of (source, external_key).
func (s *Store) GetThreadByKey(source, key string) (Thread, bool, error) {
	t, err := scanThread(s.db.QueryRow(`SELECT `+threadCols+` FROM threads WHERE source=? AND external_key=?`, source, key))
	if errors.Is(err, sql.ErrNoRows) {
		return Thread{}, false, nil
	}
	if err != nil {
		return Thread{}, false, fmt.Errorf("jobstore: get thread by key: %w", err)
	}
	return t, true, nil
}

// ListThreads lists threads, newest activity first. limit <= 0 means 100 (max 500).
func (s *Store) ListThreads(f ThreadFilter) ([]Thread, error) {
	q := `SELECT ` + threadCols + ` FROM threads WHERE 1=1`
	var args []any
	if f.Owner != "" {
		q += ` AND owner=?`
		args = append(args, f.Owner)
	}
	if f.State != "" {
		q += ` AND state=?`
		args = append(args, f.State)
	}
	if f.ProjectKey != "" {
		q += ` AND project_key=?`
		args = append(args, f.ProjectKey)
	}
	if f.Source != "" {
		q += ` AND source=?`
		args = append(args, f.Source)
	}
	limit := f.Limit
	if limit <= 0 {
		limit = 100
	}
	if limit > 500 {
		limit = 500
	}
	q += ` ORDER BY last_event_at DESC, created_at DESC, id LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, fmt.Errorf("jobstore: list threads: %w", err)
	}
	defer rows.Close()
	var out []Thread
	for rows.Next() {
		t, err := scanThread(rows)
		if err != nil {
			return nil, fmt.Errorf("jobstore: scan thread: %w", err)
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// ListThreadsWithPending returns the threads that have a pending event and no dispatched
// one (the scheduler's scan), oldest pending first.
func (s *Store) ListThreadsWithPending() ([]Thread, error) {
	rows, err := s.db.Query(`SELECT ` + threadCols + ` FROM threads t WHERE EXISTS (SELECT 1 FROM thread_events e WHERE e.thread_id=t.id AND e.state='pending') AND NOT EXISTS (SELECT 1 FROM thread_events d WHERE d.thread_id=t.id AND d.state='dispatched') ORDER BY (SELECT MIN(created_at) FROM thread_events p WHERE p.thread_id=t.id AND p.state='pending'), id`)
	if err != nil {
		return nil, fmt.Errorf("jobstore: list pending threads: %w", err)
	}
	defer rows.Close()
	var out []Thread
	for rows.Next() {
		t, err := scanThread(rows)
		if err != nil {
			return nil, fmt.Errorf("jobstore: scan thread: %w", err)
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// ListThreadsInflight returns the threads that have a dispatched (in-flight) batch.
func (s *Store) ListThreadsInflight() ([]Thread, error) {
	rows, err := s.db.Query(`SELECT ` + threadCols + ` FROM threads t WHERE EXISTS (SELECT 1 FROM thread_events d WHERE d.thread_id=t.id AND d.state='dispatched') ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("jobstore: list inflight threads: %w", err)
	}
	defer rows.Close()
	var out []Thread
	for rows.Next() {
		t, err := scanThread(rows)
		if err != nil {
			return nil, fmt.Errorf("jobstore: scan thread: %w", err)
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// ListThreadsLimited returns the threads stopped at the daily dispatch limit that still
// have pending events (the source of the 「等我」 card), oldest first.
func (s *Store) ListThreadsLimited() ([]Thread, error) {
	rows, err := s.db.Query(`SELECT ` + threadCols + ` FROM threads t WHERE limited_at > 0 AND EXISTS (SELECT 1 FROM thread_events e WHERE e.thread_id=t.id AND e.state='pending') ORDER BY limited_at, id`)
	if err != nil {
		return nil, fmt.Errorf("jobstore: list limited threads: %w", err)
	}
	defer rows.Close()
	var out []Thread
	for rows.Next() {
		t, err := scanThread(rows)
		if err != nil {
			return nil, fmt.Errorf("jobstore: scan thread: %w", err)
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// ListThreadEvents returns a thread's events in seq order; state filters when non-empty.
func (s *Store) ListThreadEvents(threadID, state string) ([]ThreadEvent, error) {
	q := `SELECT ` + threadEventCols + ` FROM thread_events WHERE thread_id=?`
	args := []any{threadID}
	if state != "" {
		q += ` AND state=?`
		args = append(args, state)
	}
	q += ` ORDER BY seq`
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, fmt.Errorf("jobstore: list thread events: %w", err)
	}
	defer rows.Close()
	var out []ThreadEvent
	for rows.Next() {
		e, err := scanThreadEvent(rows)
		if err != nil {
			return nil, fmt.Errorf("jobstore: scan thread event: %w", err)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// AppendThreadEvent queues an event on a thread with the next seq. A non-empty DedupKey
// already present on the thread is a duplicate: nothing is queued and the existing event is
// returned with duplicate=true. Queuing also stamps the thread's last_event_at.
func (s *Store) AppendThreadEvent(threadID string, ev ThreadEvent) (out ThreadEvent, duplicate bool, err error) {
	now := time.Now().Unix()
	if ev.CreatedAt == 0 {
		ev.CreatedAt = now
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return ThreadEvent{}, false, fmt.Errorf("jobstore: append thread event: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var one int
	if err := tx.QueryRow(`SELECT 1 FROM threads WHERE id=?`, threadID).Scan(&one); errors.Is(err, sql.ErrNoRows) {
		return ThreadEvent{}, false, ErrThreadNotFound
	} else if err != nil {
		return ThreadEvent{}, false, fmt.Errorf("jobstore: append thread event: %w", err)
	}
	res, err := tx.Exec(`INSERT OR IGNORE INTO thread_events(thread_id,seq,kind,summary,payload,dedup_key,state,created_at) SELECT ?, COALESCE(MAX(seq),0)+1, ?,?,?,?, 'pending', ? FROM thread_events WHERE thread_id=?`,
		threadID, ev.Kind, ev.Summary, ev.Payload, ev.DedupKey, ev.CreatedAt, threadID)
	if err != nil {
		return ThreadEvent{}, false, fmt.Errorf("jobstore: append thread event: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		got, err := scanThreadEvent(tx.QueryRow(`SELECT `+threadEventCols+` FROM thread_events WHERE thread_id=? AND dedup_key=?`, threadID, ev.DedupKey))
		if err != nil {
			return ThreadEvent{}, false, fmt.Errorf("jobstore: read duplicate thread event: %w", err)
		}
		return got, true, nil
	}
	got, err := scanThreadEvent(tx.QueryRow(`SELECT `+threadEventCols+` FROM thread_events WHERE thread_id=? AND seq=(SELECT MAX(seq) FROM thread_events WHERE thread_id=?)`, threadID, threadID))
	if err != nil {
		return ThreadEvent{}, false, fmt.Errorf("jobstore: read thread event: %w", err)
	}
	if _, err := tx.Exec(`UPDATE threads SET last_event_at=? WHERE id=?`, ev.CreatedAt, threadID); err != nil {
		return ThreadEvent{}, false, fmt.Errorf("jobstore: stamp thread: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return ThreadEvent{}, false, fmt.Errorf("jobstore: append thread event: %w", err)
	}
	return got, false, nil
}

// ClaimThreadBatch atomically takes every pending event of a thread as one dispatched
// batch. When the thread already has a dispatched event the batch is empty (single in
// flight). When maxPerDay > 0 and the thread already used that many dispatches on day (a
// caller-formatted day key), nothing is claimed and limited=true; the events stay pending.
// A successful claim bumps the day counter and stamps last_dispatch_at.
func (s *Store) ClaimThreadBatch(threadID string, now int64, day string, maxPerDay int) (batch int64, events []ThreadEvent, limited bool, err error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return 0, nil, false, fmt.Errorf("jobstore: claim thread batch: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var curDay string
	var count int
	if err := tx.QueryRow(`SELECT dispatch_day,dispatch_count FROM threads WHERE id=?`, threadID).Scan(&curDay, &count); errors.Is(err, sql.ErrNoRows) {
		return 0, nil, false, ErrThreadNotFound
	} else if err != nil {
		return 0, nil, false, fmt.Errorf("jobstore: claim thread batch: %w", err)
	}
	if curDay != day {
		count = 0
	}
	var pending int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM thread_events WHERE thread_id=? AND state='pending'`, threadID).Scan(&pending); err != nil {
		return 0, nil, false, fmt.Errorf("jobstore: claim thread batch: %w", err)
	}
	if pending == 0 {
		return 0, nil, false, nil
	}
	if maxPerDay > 0 && count >= maxPerDay {
		var inflight int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM thread_events WHERE thread_id=? AND state='dispatched'`, threadID).Scan(&inflight); err != nil {
			return 0, nil, false, fmt.Errorf("jobstore: claim thread batch: %w", err)
		}
		if inflight > 0 {
			return 0, nil, false, nil
		}
		if _, err := tx.Exec(`UPDATE threads SET limited_at=? WHERE id=? AND limited_at=0`, now, threadID); err != nil {
			return 0, nil, false, fmt.Errorf("jobstore: claim thread batch: %w", err)
		}
		if err := tx.Commit(); err != nil {
			return 0, nil, false, fmt.Errorf("jobstore: claim thread batch: %w", err)
		}
		return 0, nil, true, nil
	}
	var maxBatch int64
	if err := tx.QueryRow(`SELECT COALESCE(MAX(batch),0) FROM thread_events WHERE thread_id=?`, threadID).Scan(&maxBatch); err != nil {
		return 0, nil, false, fmt.Errorf("jobstore: claim thread batch: %w", err)
	}
	batch = maxBatch + 1
	res, err := tx.Exec(`UPDATE thread_events SET state='dispatched', batch=?, dispatched_at=? WHERE thread_id=? AND state='pending' AND NOT EXISTS (SELECT 1 FROM thread_events d WHERE d.thread_id=? AND d.state='dispatched')`,
		batch, now, threadID, threadID)
	if err != nil {
		return 0, nil, false, fmt.Errorf("jobstore: claim thread batch: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return 0, nil, false, nil
	}
	if _, err := tx.Exec(`UPDATE threads SET last_dispatch_at=?, dispatch_day=?, dispatch_count=?, limited_at=0, dropped_at=0, drop_count=0, drop_note='' WHERE id=?`, now, day, count+1, threadID); err != nil {
		return 0, nil, false, fmt.Errorf("jobstore: claim thread batch: %w", err)
	}
	rows, err := tx.Query(`SELECT `+threadEventCols+` FROM thread_events WHERE thread_id=? AND state='dispatched' AND batch=? ORDER BY seq`, threadID, batch)
	if err != nil {
		return 0, nil, false, fmt.Errorf("jobstore: claim thread batch: %w", err)
	}
	for rows.Next() {
		e, err := scanThreadEvent(rows)
		if err != nil {
			_ = rows.Close()
			return 0, nil, false, fmt.Errorf("jobstore: scan thread event: %w", err)
		}
		events = append(events, e)
	}
	_ = rows.Close()
	if err := tx.Commit(); err != nil {
		return 0, nil, false, fmt.Errorf("jobstore: claim thread batch: %w", err)
	}
	return batch, events, false, nil
}

// SetThreadBatchRef records what carries a dispatched batch (job id / session id).
func (s *Store) SetThreadBatchRef(threadID string, batch int64, ref string) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, err := s.db.Exec(`UPDATE thread_events SET dispatch_ref=? WHERE thread_id=? AND batch=? AND state='dispatched'`, ref, threadID, batch)
	if err != nil {
		return fmt.Errorf("jobstore: set thread batch ref: %w", err)
	}
	return nil
}

// CompleteThreadBatch marks the dispatched events of a batch done. It reports whether any
// event changed (false when the batch was already settled).
func (s *Store) CompleteThreadBatch(threadID string, batch, now int64) (bool, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	res, err := s.db.Exec(`UPDATE thread_events SET state='done', done_at=? WHERE thread_id=? AND batch=? AND state='dispatched'`, now, threadID, batch)
	if err != nil {
		return false, fmt.Errorf("jobstore: complete thread batch: %w", err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// ReleaseThreadBatch returns a dispatched batch to pending (a failed dispatch is retried).
// The day dispatch counter is given back, since the dispatch never happened.
func (s *Store) ReleaseThreadBatch(threadID string, batch int64) (bool, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return false, fmt.Errorf("jobstore: release thread batch: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.Exec(`UPDATE thread_events SET state='pending', dispatch_ref='', dispatched_at=0 WHERE thread_id=? AND batch=? AND state='dispatched'`, threadID, batch)
	if err != nil {
		return false, fmt.Errorf("jobstore: release thread batch: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return false, nil
	}
	if _, err := tx.Exec(`UPDATE threads SET dispatch_count=MAX(dispatch_count-1,0) WHERE id=?`, threadID); err != nil {
		return false, fmt.Errorf("jobstore: release thread batch: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("jobstore: release thread batch: %w", err)
	}
	return true, nil
}

// DropThreadEvents marks a thread's pending events dropped (never dispatched).
func (s *Store) DropThreadEvents(threadID string, now int64) (int, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	res, err := s.db.Exec(`UPDATE thread_events SET state='dropped', done_at=? WHERE thread_id=? AND state='pending'`, now, threadID)
	if err != nil {
		return 0, fmt.Errorf("jobstore: drop thread events: %w", err)
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// UpdateThreadState sets a thread's state (open / idle / closed).
func (s *Store) UpdateThreadState(id, state string) error {
	switch state {
	case ThreadOpen, ThreadIdle, ThreadClosed:
	default:
		return fmt.Errorf("%w: state %q", ErrThreadInvalid, state)
	}
	return s.updateThread(id, `state=?`, state)
}

// UpdateThreadOwner changes the owner address of a thread.
func (s *Store) UpdateThreadOwner(id, owner string) error {
	if strings.TrimSpace(owner) == "" {
		return fmt.Errorf("%w: owner is required", ErrThreadInvalid)
	}
	return s.updateThread(id, `owner=?`, owner)
}

// UpdateThreadWorkItem binds a thread to its work item.
func (s *Store) UpdateThreadWorkItem(id, workItemID string) error {
	return s.updateThread(id, `work_item_id=?`, workItemID)
}

// UpdateThreadReplyTarget sets the reply address of a thread.
func (s *Store) UpdateThreadReplyTarget(id, target string) error {
	return s.updateThread(id, `reply_target=?`, target)
}

func (s *Store) updateThread(id, set string, arg any) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	res, err := s.db.Exec(`UPDATE threads SET `+set+` WHERE id=?`, arg, id)
	if err != nil {
		return fmt.Errorf("jobstore: update thread: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrThreadNotFound
	}
	return nil
}
