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

// TestStalledUnconfirmedCard: a todo whose stalled job had committed and whose confirmation
// round ended without a conclusion (done and silent, or failed) gets a todo_self_report card
// of subtype stalled_unconfirmed naming the stalled job and its commit count; a round that
// answered (or that was continued) has none.
func TestStalledUnconfirmedCard(t *testing.T) {
	cases := []struct {
		name string
		mut  func(*jobstore.JobRecord)
		want bool
	}{
		{"done and silent", nil, true},
		{"failed", func(r *jobstore.JobRecord) { r.Status = job.StatusFailed }, true},
		{"answered pass", func(r *jobstore.JobRecord) { r.Source = "answered" }, false},
		{"continued", func(r *jobstore.JobRecord) { r.AutoResumedBy = "j-next" }, false},
		{"not a confirm round", func(r *jobstore.JobRecord) { r.TagsJSON = "" }, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, st := newTestService(t)
			assert.NoErr(t, st.InsertPlan(jobstore.Plan{PlanID: "p-sc", Title: "计划", Status: jobstore.PlanOpen, ProjectKey: "p1"}))
			assert.NoErr(t, st.InsertTodo(jobstore.PlanTodo{TodoID: "t-sc", PlanID: "p-sc", Title: "后端", Status: jobstore.TodoDoing, JobID: "j-round"}))
			putJob(t, st, jobstore.JobRecord{ID: "j-stalled", ProjectKey: "p1", Agent: "codex", Status: job.StatusFailed, EndedAt: ago(90),
				PlanID: "p-sc", TodoID: "t-sc", AutoResumedBy: "j-round", CommitsJSON: `[{"sha":"a1","subject":"x"},{"sha":"b2","subject":"y"}]`})
			rec := jobstore.JobRecord{ID: "j-round", ProjectKey: "p1", Agent: "codex", Status: job.StatusDone, EndedAt: ago(30),
				PlanID: "p-sc", TodoID: "t-sc", ResumedFrom: "j-stalled", TagsJSON: `["stalled-confirm"]`}
			if tc.mut != nil {
				tc.mut(&rec)
			}
			putJob(t, st, rec)
			if rec.Source == "answered" {
				_, err := st.SetJobSelfResult("j-round", job.ResultPass, "done", `{"decision":"pass","reason":"done"}`)
				assert.NoErr(t, err)
			}
			cards, err := svc.Decisions(false)
			assert.NoErr(t, err)
			c, ok := find(cards, KindTodoSelfReport+":t-sc")
			assert.Eq(t, tc.want, ok)
			if tc.want {
				assert.Eq(t, SubtypeStalledUnconfirmed, c.Subtype)
				assert.Eq(t, "j-stalled", c.Refs.JobID)
				assert.Eq(t, "t-sc", c.Refs.TodoID)
				assert.StrContains(t, c.Summary, "j-stalled")
				assert.StrContains(t, c.Summary, "2")
			}
		})
	}
}

// TestSelfReportCardCarriesTheTodoFingerprint: the card's fingerprint is the todo's current
// one (status, job, update time), so an action from an old view can be refused.
func TestSelfReportCardCarriesTheTodoFingerprint(t *testing.T) {
	svc, st := newTestService(t)
	assert.NoErr(t, st.InsertPlan(jobstore.Plan{PlanID: "p-sr", Title: "报告计划", Status: jobstore.PlanOpen, ProjectKey: "p1"}))
	assert.NoErr(t, st.InsertTodo(jobstore.PlanTodo{TodoID: "t-sr", PlanID: "p-sr", Title: "后端", Status: jobstore.TodoDoing, JobID: "j-sr"}))
	putJob(t, st, jobstore.JobRecord{ID: "j-sr", ProjectKey: "p1", Agent: "codex", Status: job.StatusDone, EndedAt: ago(30), PlanID: "p-sr", TodoID: "t-sr"})
	_, err := st.SetJobSelfResult("j-sr", job.ResultHuman, "r", `{"decision":"human","reason":"r"}`)
	assert.NoErr(t, err)
	cards, err := svc.Decisions(false)
	assert.NoErr(t, err)
	c, ok := find(cards, KindTodoSelfReport+":t-sr")
	assert.True(t, ok)
	todo, _, err := st.GetTodo("t-sr")
	assert.NoErr(t, err)
	assert.NotEmpty(t, c.Fingerprint)
	assert.Eq(t, jobstore.TodoFingerprint(todo), c.Fingerprint)
	// The todo moves: a new read carries a different fingerprint.
	_, err = st.UpdateTodoStatus("t-sr", jobstore.TodoReady, nil)
	assert.NoErr(t, err)
	moved, _, _ := st.GetTodo("t-sr")
	assert.NotEq(t, c.Fingerprint, jobstore.TodoFingerprint(moved))
}
