package jobstore

import "fmt"

// migratePerfIndexes creates targeted secondary indexes identified from production
// slow-query telemetry (gofer-9bhs):
//   - idx_tracker_issues_issue_id: FindTrackerIssues / AllLinkedIssuesClosed look up by
//     issue_id across trackers; the primary key is (tracker_id, issue_id), which forced a
//     full table scan of tracker_issues on every stage.Waiting() poll.
//   - idx_work_journal_at: ListRecentWorkJournal filters by at >= ?; without an index on
//     at, every /v1/today status build scanned the entire work_journal table.
func (s *Store) migratePerfIndexes() error {
	for _, stmt := range []string{
		`CREATE INDEX IF NOT EXISTS idx_tracker_issues_issue_id ON tracker_issues(issue_id)`,
		`CREATE INDEX IF NOT EXISTS idx_work_journal_at ON work_journal(at DESC, id DESC)`,
	} {
		if _, err := s.db.Exec(stmt); err != nil {
			return fmt.Errorf("jobstore: migrate perf index: %w", err)
		}
	}
	return nil
}

// ListOpenDoingPlanIDs returns the distinct plan IDs of open plans that currently have at
// least one doing todo with a bound job_id, ordered by plan update time descending. Used
// by today card builders (awaiting_merge / self_reports) to avoid scanning all open plans
// and their todo lists when none have active doing jobs.
func (s *Store) ListOpenDoingPlanIDs(limit int) ([]string, error) {
	if limit <= 0 || limit > PlanListMaxLimit {
		limit = PlanListMaxLimit
	}
	rows, err := s.db.Query(`SELECT p.plan_id
FROM plans p
WHERE p.status = ?
  AND EXISTS (
    SELECT 1 FROM plan_todos t
    WHERE t.plan_id = p.plan_id AND t.status = ? AND COALESCE(t.job_id,'') <> ''
  )
ORDER BY p.updated_at DESC, p.rowid DESC
LIMIT ?`, PlanOpen, TodoDoing, limit)
	if err != nil {
		return nil, fmt.Errorf("jobstore: list open doing plan ids: %w", err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("jobstore: scan open doing plan id: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("jobstore: list open doing plan ids rows: %w", err)
	}
	return ids, nil
}
