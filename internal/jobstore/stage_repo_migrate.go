package jobstore

import "fmt"

// migrateWorkStages adds work_stages.repo (additive: the sub-directory of the independent git
// repository a flow's code lives in; empty for flows written by an older binary) and
// work_stages.start_sha (the code repository's HEAD when the flow started).
func (s *Store) migrateWorkStages() error {
	cols, err := s.tableColumns("work_stages")
	if err != nil {
		return err
	}
	if _, ok := cols["repo"]; !ok {
		if _, e := s.db.Exec("ALTER TABLE work_stages ADD COLUMN repo TEXT NOT NULL DEFAULT ''"); e != nil {
			return fmt.Errorf("jobstore: migrate work_stages add repo: %w", e)
		}
	}
	if _, ok := cols["start_sha"]; !ok {
		if _, e := s.db.Exec("ALTER TABLE work_stages ADD COLUMN start_sha TEXT NOT NULL DEFAULT ''"); e != nil {
			return fmt.Errorf("jobstore: migrate work_stages add start_sha: %w", e)
		}
	}
	// rev is the flow's change counter, the base of a card's fingerprint.
	if _, ok := cols["rev"]; !ok {
		if _, e := s.db.Exec("ALTER TABLE work_stages ADD COLUMN rev INTEGER NOT NULL DEFAULT 0"); e != nil {
			return fmt.Errorf("jobstore: migrate work_stages add rev: %w", e)
		}
	}
	return nil
}
