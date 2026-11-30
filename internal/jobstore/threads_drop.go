package jobstore

import (
	"fmt"
)

// migrateThreadDrop adds the columns that record a batch the scheduler gave up (the source
// of the thread.dropped card) to a database written before they existed. They are not in
// the base schema, which runs ahead of the migrations.
func (s *Store) migrateThreadDrop() error {
	cols, err := s.tableColumns("threads")
	if err != nil {
		return err
	}
	for _, c := range []struct{ name, ddl string }{
		{"dropped_at", "ALTER TABLE threads ADD COLUMN dropped_at INTEGER NOT NULL DEFAULT 0"},
		{"drop_count", "ALTER TABLE threads ADD COLUMN drop_count INTEGER NOT NULL DEFAULT 0"},
		{"drop_note", "ALTER TABLE threads ADD COLUMN drop_note TEXT NOT NULL DEFAULT ''"},
	} {
		if _, ok := cols[c.name]; !ok {
			if _, e := s.db.Exec(c.ddl); e != nil {
				return fmt.Errorf("jobstore: migrate threads add %s: %w", c.name, e)
			}
		}
	}
	return nil
}

// DropThreadBatch gives up a dispatched batch that could not be sent: its events become
// dropped (never replayed), the day dispatch counter is given back, and the thread records
// when, how many events and why (note), which the 「等我」 card reads. It reports how many
// events were dropped; 0 means the batch was no longer in flight.
func (s *Store) DropThreadBatch(threadID string, batch, now int64, note string) (int, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return 0, fmt.Errorf("jobstore: drop thread batch: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.Exec(`UPDATE thread_events SET state='dropped', done_at=?, dispatch_ref='' WHERE thread_id=? AND batch=? AND state='dispatched'`, now, threadID, batch)
	if err != nil {
		return 0, fmt.Errorf("jobstore: drop thread batch: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return 0, nil
	}
	if _, err := tx.Exec(`UPDATE threads SET dispatch_count=MAX(dispatch_count-1,0), dropped_at=?, drop_count=drop_count+?, drop_note=? WHERE id=?`, now, n, note, threadID); err != nil {
		return 0, fmt.Errorf("jobstore: drop thread batch: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("jobstore: drop thread batch: %w", err)
	}
	return int(n), nil
}

// ListThreadsDropped returns the threads whose batch was given up and that have not
// dispatched since (the source of the 「等我」 card), oldest first.
func (s *Store) ListThreadsDropped() ([]Thread, error) {
	rows, err := s.db.Query(`SELECT ` + threadCols + ` FROM threads WHERE dropped_at > 0 ORDER BY dropped_at, id`)
	if err != nil {
		return nil, fmt.Errorf("jobstore: list dropped threads: %w", err)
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
