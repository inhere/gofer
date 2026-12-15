package job

import (
	"strings"
	"testing"

	"github.com/gookit/goutil/x/assert"

	"github.com/inhere/gofer/internal/jobstore"
)

// TestPlanNotifyMakesDispatchedJobsNotifyTheSupervisor: `plan create --notify` /
// `plan set --notify on` is ONE decision that covers every job the plan dispatches —
// each of them tells the plan's supervising session that it ended (gofer-3db4).
func TestPlanNotifyMakesDispatchedJobsNotifyTheSupervisor(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	svc := newTestService(t, root)
	_, err := svc.meta.UpsertAgentSession(jobstore.AgentSession{
		SessionID: "plan-notify-sup", Agent: "claude", ProjectKey: "self",
		Runner: "local", Cwd: root, CallerID: "caller-a",
	})
	assert.NoErr(t, err)
	assert.NoErr(t, svc.meta.InsertPlan(jobstore.Plan{
		PlanID: "plan-notify-dispatch", Owner: "caller-a", ProjectKey: "self",
		SupervisorSessionID: "plan-notify-sup", Notify: jobstore.PlanNotifyOn,
	}))
	assert.NoErr(t, svc.meta.InsertTodo(jobstore.PlanTodo{
		TodoID: "todo-notify-dispatch", PlanID: "plan-notify-dispatch", Title: "build",
		Assignee: "exec", Cmd: []string{"go", "version"}, Runner: "local", Cwd: ".",
	}))

	if _, err := svc.RunPlan("plan-notify-dispatch", "caller-a"); err != nil {
		t.Fatal(err)
	}
	todo, ok, err := svc.meta.GetTodo("todo-notify-dispatch")
	assert.NoErr(t, err)
	assert.True(t, ok)
	if todo.JobID == "" {
		t.Fatalf("todo not dispatched: status=%s error=%q", todo.Status, todo.DispatchError)
	}
	_, ok = svc.Wait(todo.JobID)
	assert.True(t, ok)

	rec, ok, err := svc.meta.GetJob(todo.JobID)
	assert.NoErr(t, err)
	assert.True(t, ok)
	rebuilt := fromRecord(rec)
	assert.True(t, rebuilt.Notify, "the plan's switch must reach the dispatched job")
	assert.Eq(t, "plan-notify-sup", rebuilt.NotifySession)
	// The pending record is the supervisor session's watch — the same row the source
	// claim uses here, so exactly one is registered.
	watches, err := svc.meta.ListSessionJobWatches("plan-notify-sup")
	assert.NoErr(t, err)
	assert.Eq(t, 1, len(watches))
	assert.Eq(t, todo.JobID, watches[0].JobID)
}

// TestPlanNotifyWithAGoneSupervisorSessionStillDispatches: the plan asked its items to
// tell the supervisor session when they end, and that session no longer exists — the
// chain must still run (gofer-3db4). The dispatch drops both the source claim and the
// notification (recording job.notify_dropped) instead of parking the item.
func TestPlanNotifyWithAGoneSupervisorSessionStillDispatches(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	svc := newTestService(t, root)
	assert.NoErr(t, svc.meta.InsertPlan(jobstore.Plan{
		PlanID: "plan-notify-gone", Owner: "caller-a", ProjectKey: "self",
		SupervisorSessionID: "gone-supervisor-session", Notify: jobstore.PlanNotifyOn,
	}))
	assert.NoErr(t, svc.meta.InsertTodo(jobstore.PlanTodo{
		TodoID: "todo-notify-gone", PlanID: "plan-notify-gone", Title: "build",
		Assignee: "exec", Cmd: []string{"go", "version"}, Runner: "local", Cwd: ".",
	}))

	if _, err := svc.RunPlan("plan-notify-gone", "caller-a"); err != nil {
		t.Fatal(err)
	}
	todo, ok, err := svc.meta.GetTodo("todo-notify-gone")
	assert.NoErr(t, err)
	assert.True(t, ok)
	if todo.JobID == "" {
		t.Fatalf("todo not dispatched: status=%s error=%q", todo.Status, todo.DispatchError)
	}
	_, ok = svc.Wait(todo.JobID)
	assert.True(t, ok)

	rec, ok, err := svc.meta.GetJob(todo.JobID)
	assert.NoErr(t, err)
	assert.True(t, ok)
	rebuilt := fromRecord(rec)
	assert.False(t, rebuilt.Notify, "the unusable notification must be dropped from the job")
	assert.Eq(t, "", rebuilt.NotifySession)
	assert.Eq(t, "", rebuilt.SourceSessionID, "the source claim of a session that is gone is dropped too")

	events, err := svc.ListJobEvents(todo.JobID, 0)
	assert.NoErr(t, err)
	found := false
	for _, e := range events {
		if e.Type != EventNotifyDropped {
			continue
		}
		found = true
		assert.True(t, strings.Contains(e.Detail, "gone-supervisor-session"))
		assert.True(t, strings.Contains(e.Detail, "not a registered session"))
	}
	if !found {
		t.Fatalf("no %s event on the dispatched job (%d events)", EventNotifyDropped, len(events))
	}
}

// TestPlanNotifyWithoutSupervisorNotifiesNobody: a plan with the switch on and no
// supervisor session has no address, so its jobs dispatch as usual and notify nobody
// (instead of failing the dispatch over a notification that could not be sent anyway).
func TestPlanNotifyWithoutSupervisorNotifiesNobody(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	svc := newTestService(t, root)
	assert.NoErr(t, svc.meta.InsertPlan(jobstore.Plan{
		PlanID: "plan-notify-unbound", Owner: "caller-a", ProjectKey: "self",
		Notify: jobstore.PlanNotifyOn,
	}))
	assert.NoErr(t, svc.meta.InsertTodo(jobstore.PlanTodo{
		TodoID: "todo-notify-unbound", PlanID: "plan-notify-unbound", Title: "build",
		Assignee: "exec", Cmd: []string{"go", "version"}, Runner: "local", Cwd: ".",
	}))

	if _, err := svc.RunPlan("plan-notify-unbound", "caller-a"); err != nil {
		t.Fatal(err)
	}
	todo, ok, err := svc.meta.GetTodo("todo-notify-unbound")
	assert.NoErr(t, err)
	assert.True(t, ok)
	if todo.JobID == "" {
		t.Fatalf("todo not dispatched: status=%s error=%q", todo.Status, todo.DispatchError)
	}
	_, ok = svc.Wait(todo.JobID)
	assert.True(t, ok)
	rec, ok, err := svc.meta.GetJob(todo.JobID)
	assert.NoErr(t, err)
	assert.True(t, ok)
	rebuilt := fromRecord(rec)
	assert.False(t, rebuilt.Notify)
	assert.Eq(t, "", rebuilt.NotifySession)
}

// TestPlanNotifyReachesAJobSubmittedByHandWithTodo: a supervisor usually hands out plan
// work with `job run --todo` (the plan is resolved from the item), not through the
// plan's own dispatch. Such a job must also tell the supervisor session when it ends —
// before this only dispatched jobs carried the plan's switch, and a hand-submitted one
// ended silently while `plan show` said notify: on.
func TestPlanNotifyReachesAJobSubmittedByHandWithTodo(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	svc := newTestService(t, root)
	_, err := svc.meta.UpsertAgentSession(jobstore.AgentSession{
		SessionID: "plan-notify-hand-sup", Agent: "claude", ProjectKey: "self",
		Runner: "local", Cwd: root, CallerID: "caller-a",
	})
	assert.NoErr(t, err)
	assert.NoErr(t, svc.meta.InsertPlan(jobstore.Plan{
		PlanID: "plan-notify-hand", Owner: "caller-a", ProjectKey: "self",
		SupervisorSessionID: "plan-notify-hand-sup", Notify: jobstore.PlanNotifyOn,
	}))
	assert.NoErr(t, svc.meta.InsertTodo(jobstore.PlanTodo{
		TodoID: "todo-notify-hand", PlanID: "plan-notify-hand", Title: "build",
	}))

	res, err := svc.Submit(JobRequest{
		ProjectKey: "self", Agent: "exec", Runner: "local", Cmd: []string{"go", "version"},
		Cwd: ".", CallerID: "caller-a", TodoID: "todo-notify-hand",
	})
	assert.NoErr(t, err)
	_, ok := svc.Wait(res.ID)
	assert.True(t, ok)
	assert.True(t, res.Notify, "the plan's switch must reach a job submitted with --todo")
	assert.Eq(t, "plan-notify-hand-sup", res.NotifySession)
	watches, err := svc.meta.ListSessionJobWatches("plan-notify-hand-sup")
	assert.NoErr(t, err)
	assert.Eq(t, 1, len(watches))
	assert.Eq(t, res.ID, watches[0].JobID)
}

// TestPlanNotifyInheritedWithAGoneSupervisorStillSubmits: the inherited notification is
// the plan's, not the caller's — an unusable supervisor session drops it (with
// job.notify_dropped) instead of refusing the job.
func TestPlanNotifyInheritedWithAGoneSupervisorStillSubmits(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	svc := newTestService(t, root)
	assert.NoErr(t, svc.meta.InsertPlan(jobstore.Plan{
		PlanID: "plan-notify-hand-gone", Owner: "caller-a", ProjectKey: "self",
		SupervisorSessionID: "gone-hand-supervisor", Notify: jobstore.PlanNotifyOn,
	}))

	res, err := svc.Submit(JobRequest{
		ProjectKey: "self", Agent: "exec", Runner: "local", Cmd: []string{"go", "version"},
		Cwd: ".", CallerID: "caller-a", PlanID: "plan-notify-hand-gone",
	})
	assert.NoErr(t, err)
	_, ok := svc.Wait(res.ID)
	assert.True(t, ok)
	assert.False(t, res.Notify)
	evs, err := svc.meta.ListJobEvents(res.ID, 0)
	assert.NoErr(t, err)
	found := false
	for _, ev := range evs {
		if strings.Contains(ev.Type, "notify_dropped") {
			found = true
		}
	}
	assert.True(t, found, "the dropped plan notification must be on the job's timeline")
}
