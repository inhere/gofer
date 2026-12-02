package job

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/inhere/gofer/internal/acp/acptest"
	"github.com/inhere/gofer/internal/agent"
	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/project"
	"github.com/inhere/gofer/internal/runner"
	acprunner "github.com/inhere/gofer/internal/runner/acp"
	localrunner "github.com/inhere/gofer/internal/runner/local"
	"github.com/inhere/gofer/internal/testutil/testcmd"
	"github.com/inhere/gofer/internal/testutil/wait"
)

// gatedACPRunner runs the real ACP runner, but holds the run number gateAt (1-based) until
// the test releases it, so a test can act while that job is still running.
type gatedACPRunner struct {
	inner   runner.Runner
	gateAt  int32
	calls   atomic.Int32
	started chan struct{}
	release chan struct{}
}

func (g *gatedACPRunner) Name() string { return g.inner.Name() }

func (g *gatedACPRunner) Run(ctx context.Context, req runner.Request) runner.Result {
	if g.calls.Add(1) == g.gateAt {
		close(g.started)
		select {
		case <-g.release:
		case <-ctx.Done():
		}
	}
	return g.inner.Run(ctx, req)
}

// newFollowupService is an ACP service (agent "acpbot") whose run number gateAt is gated.
func newFollowupService(t *testing.T, gateAt int32) (*Service, *gatedACPRunner) {
	t.Helper()
	root := t.TempDir()
	cfg := &config.Config{
		Storage: config.StorageConfig{Root: root},
		Projects: map[string]config.ProjectConfig{"self": {
			HostPath: root, AllowedAgents: []string{"acpbot"}, AllowedRunners: []string{"local"},
		}},
		Agents: map[string]config.AgentConfig{"acpbot": {
			Type: agent.TypeACPAgent, Command: testcmd.Path(t), Args: acptest.CmdArgs(acptest.Options{}),
		}},
	}
	gate := &gatedACPRunner{inner: acprunner.New(), gateAt: gateAt, started: make(chan struct{}), release: make(chan struct{})}
	meta, err := jobstore.Open(jobstoreDBPath(root))
	if err != nil {
		t.Fatalf("open jobstore: %v", err)
	}
	t.Cleanup(func() { _ = meta.Close() })
	s := drainOnClose(t, NewService(cfg, project.NewRegistry(cfg, ""), agent.NewRegistry(cfg),
		map[string]runner.Runner{localrunner.Name: localrunner.New(), acprunner.Name: gate}, meta, nil))
	return s, gate
}

// endTodoSession submits a resident session job carrying todoID, ends it and returns the
// ended job.
func endTodoSession(t *testing.T, s *Service, todoID string) JobResult {
	t.Helper()
	first, err := s.Submit(JobRequest{ProjectKey: "self", Agent: "acpbot", Runner: "local", Cwd: ".",
		Prompt: "work", Session: true, TimeoutSec: 60, IdleTimeoutSec: 30, TodoID: todoID})
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	waitSessionStatus(t, s, first.ID, StatusAwaitingInput, 15*time.Second)
	if err := s.EndSession(first.ID); err != nil {
		t.Fatalf("EndSession: %v", err)
	}
	ended, ok := s.Wait(first.ID)
	if !ok || ended.Status != StatusDone {
		t.Fatalf("session job = %+v, want done", ended)
	}
	return ended
}

// followupJob waits for the follow-up round of src to be submitted and returns it.
func followupJob(t *testing.T, s *Service, srcID string) JobResult {
	t.Helper()
	var next string
	wait.For(t, 15*time.Second, "follow-up of "+srcID+" submitted", func() (bool, any) {
		cur, _ := s.Get(srcID)
		next = cur.AutoResumedBy
		return next != "", cur.Status
	})
	cont, ok := s.Get(next)
	if !ok {
		t.Fatalf("follow-up job %s vanished", next)
	}
	return cont
}

func countJobEvents(t *testing.T, s *Service, jobID, typ string) int {
	t.Helper()
	evs, err := s.ListJobEvents(jobID, 0)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, ev := range evs {
		if ev.Type == typ {
			n++
		}
	}
	return n
}

// TestResultFollowupAskedOnceThenJudgedAsEnded: a plan-todo session job that ends done
// without a report is continued exactly once (the round carries the same todo); while it
// runs the todo is not done, and when that round also reports nothing the todo is judged
// as it ends today (done) with no second round.
func TestResultFollowupAskedOnceThenJudgedAsEnded(t *testing.T) {
	t.Parallel()
	s, gate := newFollowupService(t, 2)
	seedPlanTodo(t, s, "plan-f", "todo-f")
	first := endTodoSession(t, s, "todo-f")
	cont := followupJob(t, s, first.ID)
	if cont.ResumedFrom != first.ID || cont.TodoID != "todo-f" {
		t.Fatalf("follow-up = resumed_from %q todo %q, want %s / todo-f", cont.ResumedFrom, cont.TodoID, first.ID)
	}
	<-gate.started
	if td := getTodo(t, s, "todo-f"); td.Status == jobstore.TodoDone {
		t.Fatalf("todo = %q while the follow-up round runs, want it open", td.Status)
	}
	close(gate.release)
	final, ok := s.Wait(cont.ID)
	if !ok || final.Status != StatusDone {
		t.Fatalf("follow-up = %+v, want done", final)
	}
	s.WaitTerminalHooks(10 * time.Second)
	wait.For(t, 10*time.Second, "todo judged after the follow-up", func() (bool, any) {
		td := getTodo(t, s, "todo-f")
		return td.Status == jobstore.TodoDone, td.Status
	})
	if n := countJobEvents(t, s, first.ID, EventJobResultFollowup); n != 1 {
		t.Fatalf("%s events on the original = %d, want 1", EventJobResultFollowup, n)
	}
	if got, _ := s.Get(final.ID); got.AutoResumedBy != "" || countJobEvents(t, s, final.ID, EventJobResultFollowup) != 0 {
		t.Fatalf("the follow-up round was asked again: %+v", got)
	}
}

// TestResultFollowupFailBlocksPlan: the follow-up round reports fail, so the todo stays
// open and the (chain) plan is blocked with the agent's reason.
func TestResultFollowupFailBlocksPlan(t *testing.T) {
	t.Parallel()
	s, gate := newFollowupService(t, 2)
	seedPlanTodo(t, s, "plan-g", "todo-g")
	if err := s.Meta().InsertTodo(jobstore.PlanTodo{TodoID: "todo-g2", PlanID: "plan-g", Title: "next", After: []string{"todo-g"}}); err != nil {
		t.Fatal(err)
	}
	first := endTodoSession(t, s, "todo-g")
	cont := followupJob(t, s, first.ID)
	<-gate.started
	if _, err := s.SubmitSelfResult(cont.ID, SelfResultInput{Decision: ResultFail, Reason: "tests cannot pass"}, cont.ID); err != nil {
		t.Fatalf("SubmitSelfResult: %v", err)
	}
	close(gate.release)
	if _, ok := s.Wait(cont.ID); !ok {
		t.Fatal("follow-up vanished")
	}
	s.WaitTerminalHooks(10 * time.Second)
	wait.For(t, 10*time.Second, "plan blocked by the self-reported failure", func() (bool, any) {
		p, _, _ := s.Meta().GetPlan("plan-g")
		return p.Status == jobstore.PlanBlocked && p.BlockedTodo == "todo-g", p.Status
	})
	if td := getTodo(t, s, "todo-g"); td.Status == jobstore.TodoDone {
		t.Fatalf("todo = %q, want not done", td.Status)
	}
	found := false
	for _, ev := range planEvents(t, s, "plan-g") {
		if ev.Type == EventPlanBlocked && strings.Contains(ev.Detail["reason"].(string), "tests cannot pass") {
			found = true
		}
	}
	if !found {
		t.Fatalf("no %s event naming the reason: %+v", EventPlanBlocked, planEvents(t, s, "plan-g"))
	}
}

// TestResultFollowupNotForPlainJobs: a todo job that is not handed the MCP hint (an
// ordinary one-shot job) and a session job with no todo are never continued.
func TestResultFollowupNotForPlainJobs(t *testing.T) {
	t.Parallel()
	s, _ := newFollowupService(t, 99)
	seedPlanTodo(t, s, "plan-n", "todo-n")
	plain := submitAndWait(t, s, JobRequest{ProjectKey: "self", Agent: "acpbot", Runner: "local", Cwd: ".",
		Prompt: acpTestPrompt, TimeoutSec: 60, TodoID: "todo-n"})
	s.WaitTerminalHooks(10 * time.Second)
	if got, _ := s.Get(plain.ID); got.AutoResumedBy != "" || countJobEvents(t, s, plain.ID, EventJobResultFollowup) != 0 {
		t.Fatalf("plain job was continued: %+v", got)
	}
	if td := getTodo(t, s, "todo-n"); td.Status != jobstore.TodoDone {
		t.Fatalf("todo = %q, want done as before", td.Status)
	}
	noTodo := endTodoSession(t, s, "")
	s.WaitTerminalHooks(10 * time.Second)
	if got, _ := s.Get(noTodo.ID); got.AutoResumedBy != "" {
		t.Fatalf("a standalone session job was continued: %+v", got)
	}
}
