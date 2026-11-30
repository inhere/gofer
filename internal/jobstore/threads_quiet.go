package jobstore

import "fmt"

// ListQuietThreads returns the threads in one of states whose last event is older than
// lastEventBefore (unix seconds) and that have no pending or dispatched event: the
// candidates of the idle / close sweep. Oldest first, at most 500.
func (s *Store) ListQuietThreads(states []string, lastEventBefore int64) ([]Thread, error) {
	if len(states) == 0 {
		return nil, nil
	}
	q := `SELECT ` + threadCols + ` FROM threads t WHERE last_event_at < ? AND state IN (`
	args := []any{lastEventBefore}
	for i, st := range states {
		if i > 0 {
			q += ","
		}
		q += "?"
		args = append(args, st)
	}
	q += `) AND NOT EXISTS (SELECT 1 FROM thread_events e WHERE e.thread_id=t.id AND e.state IN ('pending','dispatched')) ORDER BY last_event_at, id LIMIT 500`
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, fmt.Errorf("jobstore: list quiet threads: %w", err)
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

// ListRecentThreadEvents returns the newest limit events of a thread (any state), oldest
// first. limit <= 0 means 50 (max 500).
func (s *Store) ListRecentThreadEvents(threadID string, limit int) ([]ThreadEvent, error) {
	if limit <= 0 {
		limit = 50
	}
	if limit > 500 {
		limit = 500
	}
	rows, err := s.db.Query(`SELECT `+threadEventCols+` FROM (SELECT `+threadEventCols+` FROM thread_events WHERE thread_id=? ORDER BY seq DESC LIMIT ?) ORDER BY seq`, threadID, limit)
	if err != nil {
		return nil, fmt.Errorf("jobstore: list recent thread events: %w", err)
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
