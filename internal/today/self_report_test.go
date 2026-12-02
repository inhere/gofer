package today

import (
	"testing"

	"github.com/gookit/goutil/x/assert"

	"github.com/inhere/gofer/internal/job"
	"github.com/inhere/gofer/internal/jobstore"
)

// selfReportCard seeds an open plan with one doing todo bound to a done job whose agent
// reported decision (empty = none) and returns the plan's self-report card, if any.
func selfReportCard(t *testing.T, decision, todoStatus string, mut func(*jobstore.JobRecord)) (Card, bool) {
	t.Helper()
	svc, st := newTestService(t)
	assert.NoErr(t, st.InsertPlan(jobstore.Plan{PlanID: "p-sr", Title: "报告计划", Status: jobstore.PlanOpen, ProjectKey: "p1"}))
	assert.NoErr(t, st.InsertTodo(jobstore.PlanTodo{TodoID: "t-sr", PlanID: "p-sr", Title: "后端", Status: todoStatus, JobID: "j-sr"}))
	rec := jobstore.JobRecord{ID: "j-sr", ProjectKey: "p1", Agent: "codex", Status: job.StatusDone, EndedAt: ago(30), PlanID: "p-sr", TodoID: "t-sr"}
	if mut != nil {
		mut(&rec)
	}
	putJob(t, st, rec)
	if decision != "" {
		_, err := st.SetJobSelfResult("j-sr", decision, "需要一个密钥", `{"decision":"`+decision+`","reason":"需要一个密钥","action_required":"补上 token"}`)
		assert.NoErr(t, err)
	}
	cards, err := svc.Decisions(false)
	assert.NoErr(t, err)
	return find(cards, KindTodoSelfReport+":t-sr")
}

// TestSelfReportCard: a doing todo whose job ended done with a human / rework report gets a
// card carrying the decision, reason, required action, job, plan and todo.
func TestSelfReportCard(t *testing.T) {
	for _, decision := range []string{job.ResultHuman, job.ResultRework} {
		c, ok := selfReportCard(t, decision, jobstore.TodoDoing, nil)
		assert.True(t, ok)
		assert.Eq(t, decision, c.Subtype)
		assert.Eq(t, "p-sr", c.Refs.PlanID)
		assert.Eq(t, "t-sr", c.Refs.TodoID)
		assert.Eq(t, "j-sr", c.Refs.JobID)
		assert.StrContains(t, c.Summary, "需要一个密钥")
		assert.StrContains(t, c.Summary, "补上 token")
		assert.Eq(t, []string{"todo_done", "todo_skip", "open"}, actionIDs(c.Actions))
	}
}

// TestSelfReportCardAbsent: no card for a pass / fail / missing report, once the person
// moved the todo, when a later run replaced the job (running) or continues it.
func TestSelfReportCardAbsent(t *testing.T) {
	cases := []struct {
		name       string
		decision   string
		todoStatus string
		mut        func(*jobstore.JobRecord)
	}{
		{"no report", "", jobstore.TodoDoing, nil},
		{"pass", job.ResultPass, jobstore.TodoDoing, nil},
		{"fail is the plan's block, not this card", job.ResultFail, jobstore.TodoDoing, nil},
		{"todo done by hand", job.ResultHuman, jobstore.TodoDone, nil},
		{"todo skipped by hand", job.ResultHuman, jobstore.TodoSkipped, nil},
		{"todo set ready again", job.ResultHuman, jobstore.TodoReady, nil},
		{"job running again", job.ResultHuman, jobstore.TodoDoing, func(r *jobstore.JobRecord) { r.Status = job.StatusRunning }},
		{"continued", job.ResultHuman, jobstore.TodoDoing, func(r *jobstore.JobRecord) { r.AutoResumedBy = "j-next" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, ok := selfReportCard(t, tc.decision, tc.todoStatus, tc.mut)
			assert.False(t, ok)
		})
	}
}
