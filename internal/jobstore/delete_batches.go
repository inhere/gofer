package jobstore

import (
	"database/sql"
	"errors"
	"fmt"
)

// deleteBatchSize bounds how many rows one cleanup DELETE removes while holding writeMu. A var
// only so tests can lower it.
var deleteBatchSize = 500

// deleteInBatches deletes the rows of table matching where (with args) in LIMIT-ed batches,
// taking and releasing writeMu per batch so other writers get in between. It probes without the
// lock first, so a sweep with nothing to delete never queues behind writers. table and where are
// trusted constants of the caller. It returns how many rows it deleted in total.
func (s *Store) deleteInBatches(table, where string, args ...any) (int64, error) {
	var one int
	probe := fmt.Sprintf(`SELECT 1 FROM %s WHERE %s LIMIT 1`, table, where)
	switch err := s.db.QueryRow(probe, args...).Scan(&one); {
	case errors.Is(err, sql.ErrNoRows):
		return 0, nil
	case err != nil:
		return 0, err
	}
	var total int64
	stmt := fmt.Sprintf(`DELETE FROM %s WHERE rowid IN (SELECT rowid FROM %s WHERE %s LIMIT %d)`,
		table, table, where, deleteBatchSize)
	for {
		n, err := s.deleteBatch(stmt, args)
		total += n
		if err != nil {
			return total, err
		}
		if n < int64(deleteBatchSize) {
			return total, nil
		}
	}
}

func (s *Store) deleteBatch(stmt string, args []any) (int64, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	res, err := s.db.Exec(stmt, args...)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}
