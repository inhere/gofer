package jobstore

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/gookit/goutil/x/assert"
)

func explainPlan(t *testing.T, s *Store, query string, args ...any) string {
	t.Helper()
	rows, err := s.db.Query("EXPLAIN QUERY PLAN "+query, args...)
	assert.Require(t, assert.NoErr(t, err))
	defer rows.Close()
	var lines []string
	for rows.Next() {
		var id, parent, notused int
		var detail string
		assert.Require(t, assert.NoErr(t, rows.Scan(&id, &parent, &notused, &detail)))
		lines = append(lines, detail)
	}
	assert.Require(t, assert.NoErr(t, rows.Err()))
	return strings.Join(lines, "\n")
}

// TestPerfIndexQueryPlans pins the SQLite query plans introduced for gofer-9bhs round 4
// so regressions back to full table scans fail immediately in unit tests.
func TestPerfIndexQueryPlans(t *testing.T) {
	t.Parallel()
	s, err := Open(filepath.Join(t.TempDir(), "perf.db"))
	assert.Require(t, assert.NoErr(t, err))
	t.Cleanup(func() { _ = s.Close() })

	t.Run("FindTrackerIssues uses idx_tracker_issues_issue_id", func(t *testing.T) {
		plan := explainPlan(t, s, `SELECT tracker_id, body_json, rev, updated_at, changed_seq, server_created FROM tracker_issues WHERE issue_id=?`, "iss-1")
		assert.Contains(t, plan, "idx_tracker_issues_issue_id")
		assert.NotContains(t, plan, "SCAN tracker_issues")
	})

	t.Run("ListRecentWorkJournal uses idx_work_journal_at", func(t *testing.T) {
		plan := explainPlan(t, s, `SELECT j.id, j.work_item_id, j.kind, j.text, j.by, j.at, j.origin_item, j.level FROM work_journal j JOIN work_items w ON w.id = j.work_item_id WHERE j.at >= ? AND w.merged_into = '' AND w.status <> 'captured' ORDER BY +j.id DESC LIMIT ?`, int64(100), 200)
		assert.Contains(t, plan, "idx_work_journal_at")
		assert.NotContains(t, plan, "SCAN j")
	})

	t.Run("ListMarkedAwaitingTurns drives from awaiting_input jobs", func(t *testing.T) {
		plan := explainPlan(t, s, `SELECT e.job_id, e.at, COALESCE(e.detail_json,'')
FROM jobs j CROSS JOIN job_events e ON e.job_id = j.id
WHERE j.status = 'awaiting_input' AND COALESCE(j.session_state_json,'') <> ''
  AND e.type = ?
  AND e.seq = (SELECT MAX(x.seq) FROM job_events x WHERE x.job_id = j.id AND x.type = ?)`, evAwaitingInput, evAwaitingInput)
		lines := strings.Split(plan, "\n")
		assert.Require(t, assert.True(t, len(lines) > 0))
		assert.Contains(t, lines[0], "idx_jobs_status_started")
		assert.NotContains(t, plan, "idx_job_events_type")
	})

	t.Run("UsageStats range-scans idx_jobs_started instead of full idx_jobs_agent_started scan", func(t *testing.T) {
		plan := explainPlan(t, s, usageStatsQuery, int64(1000))
		assert.Contains(t, plan, "SEARCH jobs USING INDEX idx_jobs_started")
		assert.NotContains(t, plan, "SCAN jobs")
	})
}

func TestListOpenDoingPlanIDs(t *testing.T) {
	t.Parallel()
	s, err := Open(filepath.Join(t.TempDir(), "plans.db"))
	assert.Require(t, assert.NoErr(t, err))
	t.Cleanup(func() { _ = s.Close() })

	assert.Require(t, assert.NoErr(t, s.InsertPlan(Plan{PlanID: "plan-idle", Title: "idle", Status: PlanOpen, CreatedAt: 10, UpdatedAt: 10})))
	assert.Require(t, assert.NoErr(t, s.InsertPlan(Plan{PlanID: "plan-doing-nojob", Title: "nojob", Status: PlanOpen, CreatedAt: 20, UpdatedAt: 20})))
	assert.Require(t, assert.NoErr(t, s.InsertPlan(Plan{PlanID: "plan-doing-job", Title: "hasjob", Status: PlanOpen, CreatedAt: 30, UpdatedAt: 30})))
	assert.Require(t, assert.NoErr(t, s.InsertPlan(Plan{PlanID: "plan-done", Title: "done", Status: PlanDone, CreatedAt: 40, UpdatedAt: 40})))

	assert.Require(t, assert.NoErr(t, s.InsertTodo(PlanTodo{TodoID: "t1", PlanID: "plan-idle", Title: "t1", Status: TodoPending})))
	assert.Require(t, assert.NoErr(t, s.InsertTodo(PlanTodo{TodoID: "t2", PlanID: "plan-doing-nojob", Title: "t2", Status: TodoDoing})))
	assert.Require(t, assert.NoErr(t, s.InsertTodo(PlanTodo{TodoID: "t3", PlanID: "plan-doing-job", Title: "t3", Status: TodoDoing, JobID: "job-1"})))
	assert.Require(t, assert.NoErr(t, s.InsertTodo(PlanTodo{TodoID: "t4", PlanID: "plan-done", Title: "t4", Status: TodoDoing, JobID: "job-2"})))

	ids, err := s.ListOpenDoingPlanIDs(0)
	assert.Require(t, assert.NoErr(t, err))
	assert.Eq(t, []string{"plan-doing-job"}, ids)
}
