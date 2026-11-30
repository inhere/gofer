package jobstore

import "fmt"

// migrateWorkStages adds work_stages.repo (additive: the sub-directory of the independent git
// repository a flow's code lives in; empty for flows written by an older binary).
func (s *Store) migrateWorkStages() error {
	cols, err := s.tableColumns("work_stages")
	if err != nil {
		return err
	}
	if _, ok := cols["repo"]; ok {
		return nil
	}
	if _, e := s.db.Exec("ALTER TABLE work_stages ADD COLUMN repo TEXT NOT NULL DEFAULT ''"); e != nil {
		return fmt.Errorf("jobstore: migrate work_stages add repo: %w", e)
	}
	return nil
}
