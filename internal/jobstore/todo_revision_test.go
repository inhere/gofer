package jobstore

import (
	"errors"
	"testing"

	"github.com/gookit/goutil/x/assert"
)

// seedRevisionPlan inserts plan "plan-rev" with the given todos (Sort follows the order).
func seedRevisionPlan(t *testing.T, s *Store, todos ...PlanTodo) {
	t.Helper()
	assert.NoErr(t, s.InsertPlan(Plan{PlanID: "plan-rev", Status: PlanOpen, CreatedAt: 1, UpdatedAt: 1}))
	for i, td := range todos {
		td.PlanID = "plan-rev"
		td.Sort = (i + 1) * 10
		td.Auto = true
		td.CreatedAt, td.UpdatedAt = 1, 1
		assert.NoErr(t, s.InsertTodo(td))
	}
}

func revTodo(id, status string, after ...string) PlanTodo {
	return PlanTodo{TodoID: id, Title: id, Status: status, After: after, Assignee: "ag", Model: "m1", Cwd: "sub"}
}

func mustTodo(t *testing.T, s *Store, id string) PlanTodo {
	t.Helper()
	got, ok, err := s.GetTodo(id)
	assert.NoErr(t, err)
	assert.True(t, ok)
	return got
}

func TestRevisionIsAValidTerminalStatus(t *testing.T) {
	s := openTest(t)
	assert.True(t, ValidTodoStatus(TodoRevision))
	seedRevisionPlan(t, s, revTodo("t-done", TodoDone))

	_, err := s.ReviseTodo(ReviseTodoInput{TodoID: "t-done", Reason: "bad", New: []RevisedTodo{{TodoID: "t-new", Title: "again"}}})
	assert.NoErr(t, err)
	got := mustTodo(t, s, "t-done")
	assert.Eq(t, TodoRevision, got.Status)
	assert.False(t, got.Done)

	// No write path takes it out of revision, and none writes revision itself.
	for _, st := range []string{TodoPending, TodoReady, TodoDoing, TodoDone, TodoSkipped} {
		_, err := s.UpdateTodoStatus("t-done", st, nil)
		assert.True(t, errors.Is(err, ErrTodoRevisionTerminal))
	}
	_, err = s.SetTodoDone("t-done", true)
	assert.True(t, errors.Is(err, ErrTodoRevisionTerminal))
	_, err = s.UpdateTodoStatus("t-new", TodoRevision, nil)
	assert.True(t, errors.Is(err, ErrTodoRevisionInput))
	assert.Eq(t, TodoRevision, mustTodo(t, s, "t-done").Status)

	// A note-only update is not a status write.
	note := "later remark"
	ok, err := s.UpdateTodoStatus("t-done", "", &note)
	assert.NoErr(t, err)
	assert.True(t, ok)

	// A second send-back is refused as terminal.
	_, err = s.ReviseTodo(ReviseTodoInput{TodoID: "t-done", Reason: "x", New: []RevisedTodo{{TodoID: "t-new2", Title: "z"}}})
	assert.True(t, errors.Is(err, ErrTodoRevisionTerminal))
}

func TestReviseTodoRewritesChainInOneTransaction(t *testing.T) {
	s := openTest(t)
	seedRevisionPlan(t, s,
		revTodo("p", TodoDone),
		revTodo("t", TodoDone, "p"),
		revTodo("s1", TodoPending, "t"),
		revTodo("s2", TodoPending, "t", "p"),
	)
	res, err := s.ReviseTodo(ReviseTodoInput{
		TodoID: "t", Reason: "no tests", OriginalNote: "sent back",
		New: []RevisedTodo{
			{TodoID: "a", Title: "fix a", Note: "n-a"},
			{TodoID: "b", Title: "fix b", Assignee: "other", Model: "m2"},
		},
	})
	assert.NoErr(t, err)
	assert.Eq(t, []string{"a", "b"}, res.NewIDs)
	assert.Eq(t, []string{"s1", "s2"}, res.Successors)

	t0 := mustTodo(t, s, "t")
	assert.Eq(t, TodoRevision, t0.Status)
	assert.Eq(t, "sent back", t0.Note)

	a, b := mustTodo(t, s, "a"), mustTodo(t, s, "b")
	assert.Eq(t, []string{"p"}, a.After)
	assert.Eq(t, []string{"a"}, b.After)
	assert.Eq(t, TodoPending, a.Status)
	assert.Eq(t, "t", a.Revises)
	assert.Eq(t, "no tests", a.ReviseReason)
	assert.Eq(t, "n-a", a.Note)
	// Dispatch fields are copied, the overrides win, the job link is not.
	assert.Eq(t, "ag", a.Assignee)
	assert.Eq(t, "m1", a.Model)
	assert.Eq(t, "sub", a.Cwd)
	assert.Eq(t, "other", b.Assignee)
	assert.Eq(t, "m2", b.Model)
	assert.Eq(t, "", a.JobID)

	assert.Eq(t, []string{"b"}, mustTodo(t, s, "s1").After)
	assert.Eq(t, []string{"b", "p"}, mustTodo(t, s, "s2").After)

	counts, err := s.PlanTodoCountsByPlan([]string{"plan-rev"})
	assert.NoErr(t, err)
	c := counts["plan-rev"]
	assert.Eq(t, 1, c.Revision)
	assert.Eq(t, 5, c.Total) // p, a, b, s1, s2: the sent-back item is history, not work
}

func TestReviseTodoRefusesStartedSuccessor(t *testing.T) {
	s := openTest(t)
	seedRevisionPlan(t, s,
		revTodo("t", TodoDone),
		revTodo("mid", TodoPending, "t"),
		revTodo("far", TodoDoing, "mid"), // an indirect successor already started
	)
	_, err := s.ReviseTodo(ReviseTodoInput{TodoID: "t", Reason: "r", New: []RevisedTodo{{TodoID: "n", Title: "n"}}})
	assert.True(t, errors.Is(err, ErrTodoRevisionStarted))
	assert.StrContains(t, err.Error(), "far (doing)")
	assert.Eq(t, TodoDone, mustTodo(t, s, "t").Status)
	_, ok, _ := s.GetTodo("n")
	assert.False(t, ok)
	assert.Eq(t, []string{"far (doing)"}, StartedSuccessors(mustList(t, s), "t"))
}

func mustList(t *testing.T, s *Store) []PlanTodo {
	t.Helper()
	l, err := s.ListTodosByPlan("plan-rev")
	assert.NoErr(t, err)
	return l
}

func TestReviseTodoStatusAndInputRules(t *testing.T) {
	s := openTest(t)
	seedRevisionPlan(t, s, revTodo("pend", TodoPending), revTodo("ok", TodoDoing))
	_, err := s.ReviseTodo(ReviseTodoInput{TodoID: "pend", Reason: "r", New: []RevisedTodo{{TodoID: "n", Title: "n"}}})
	assert.True(t, errors.Is(err, ErrTodoRevisionStatus))
	_, err = s.ReviseTodo(ReviseTodoInput{TodoID: "ok", Reason: "r"})
	assert.True(t, errors.Is(err, ErrTodoRevisionInput))
	_, err = s.ReviseTodo(ReviseTodoInput{TodoID: "ok", Reason: "r", New: []RevisedTodo{{TodoID: "pend", Title: "dup"}}})
	assert.True(t, errors.Is(err, ErrTodoRevisionInput))
	_, err = s.ReviseTodo(ReviseTodoInput{TodoID: "ok", Reason: "r", New: []RevisedTodo{{TodoID: "n", Title: " "}}})
	assert.True(t, errors.Is(err, ErrTodoRevisionInput))
	// A doing item can be sent back.
	_, err = s.ReviseTodo(ReviseTodoInput{TodoID: "ok", Reason: "r", New: []RevisedTodo{{TodoID: "n", Title: "n"}}})
	assert.NoErr(t, err)
	assert.Eq(t, TodoRevision, mustTodo(t, s, "ok").Status)
}

// A rewrite that leaves the plan with a cycle rolls back as a whole: nothing was inserted and
// the original is untouched.
func TestReviseTodoRollsBackOnCycle(t *testing.T) {
	s := openTest(t)
	// t waits for p, p waits for s, s waits for t: the plan is already cyclic, so any rewrite
	// of it ends in a cycle and must be undone.
	seedRevisionPlan(t, s,
		revTodo("t", TodoDone, "p"),
		revTodo("p", TodoPending, "s"),
		revTodo("s", TodoPending, "t"),
	)
	_, err := s.ReviseTodo(ReviseTodoInput{TodoID: "t", Reason: "r", OriginalNote: "note",
		New: []RevisedTodo{{TodoID: "n1", Title: "n1"}, {TodoID: "n2", Title: "n2"}}})
	assert.True(t, errors.Is(err, ErrTodoRevisionCycle))
	for _, id := range []string{"n1", "n2"} {
		_, ok, _ := s.GetTodo(id)
		assert.False(t, ok)
	}
	got := mustTodo(t, s, "t")
	assert.Eq(t, TodoDone, got.Status)
	assert.Eq(t, "", got.Note)
	assert.Eq(t, []string{"t"}, mustTodo(t, s, "s").After)
}

func TestTodoGraphCyclic(t *testing.T) {
	assert.False(t, todoGraphCyclic([]PlanTodo{{TodoID: "a"}, {TodoID: "b", After: []string{"a", "gone"}}}))
	assert.True(t, todoGraphCyclic([]PlanTodo{{TodoID: "a", After: []string{"b"}}, {TodoID: "b", After: []string{"a"}}}))
}

func TestJobReviewFingerprintCoversTheResult(t *testing.T) {
	base := JobRecord{ID: "j", Status: "needs_review", UpdatedAt: 5, WorktreeBranch: "gofer/j",
		CommitsJSON: `[{"sha":"aaa","subject":"x"}]`, ResultDecision: "pass", ResultReason: "done"}
	fp := JobReviewFingerprint(base)
	assert.Eq(t, fp, JobReviewFingerprint(base))
	for name, mut := range map[string]func(r *JobRecord){
		"head":     func(r *JobRecord) { r.CommitsJSON = `[{"sha":"bbb","subject":"x"}]` },
		"branch":   func(r *JobRecord) { r.WorktreeBranch = "gofer/other" },
		"decision": func(r *JobRecord) { r.ResultDecision = "rework" },
		"reason":   func(r *JobRecord) { r.ResultReason = "other words" },
	} {
		r := base
		mut(&r)
		assert.NotEq(t, fp, JobReviewFingerprint(r), name)
		// The plain job fingerprint (held-job cards) is unchanged by the result.
		assert.Eq(t, JobFingerprint(base), JobFingerprint(r), name)
	}
}
