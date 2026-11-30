package jobstore

import "fmt"

// ListPlansWatchDue lists the plans whose watch period has ended: still paused, a
// deadline set and already passed (until <= now), and neither done nor archived. Oldest
// deadline first, capped at limit (<=0 means PlanListMaxLimit).
func (s *Store) ListPlansWatchDue(now int64, limit int) ([]Plan, error) {
	if limit <= 0 {
		limit = PlanListMaxLimit
	}
	rows, err := s.db.Query(selectPlanCols+` WHERE paused=1 AND COALESCE(paused_until,0) > 0 AND paused_until <= ?
  AND status NOT IN (?,?) ORDER BY paused_until ASC, rowid ASC LIMIT ?`, now, PlanDone, PlanArchived, limit)
	if err != nil {
		return nil, fmt.Errorf("jobstore: list watch-due plans: %w", err)
	}
	defer rows.Close()
	out := make([]Plan, 0)
	for rows.Next() {
		p, err := scanPlan(rows)
		if err != nil {
			return nil, fmt.Errorf("jobstore: scan watch-due plan: %w", err)
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("jobstore: list watch-due plans rows: %w", err)
	}
	return out, nil
}
