package job

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/inhere/gofer/internal/agent"
	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/jobstore/jobstoretest"
	"github.com/inhere/gofer/internal/project"
	"github.com/inhere/gofer/internal/runner"
	localrunner "github.com/inhere/gofer/internal/runner/local"
	"github.com/inhere/gofer/internal/testutil/testcmd"
	"github.com/inhere/gofer/internal/testutil/wait"
)

// hookRunner runs the local runner but lets a test act on the Nth run (1-based) first: the
// hook may replace the result (done = true) or just do something and let the run go on.
type hookRunner struct {
	inner runner.Runner
	calls atomic.Int32
	hook  func(n int32, req runner.Request) (runner.Result, bool)
}

func (h *hookRunner) Name() string { return h.inner.Name() }

func (h *hookRunner) Run(ctx context.Context, req runner.Request) runner.Result {
	n := h.calls.Add(1)
	if h.hook != nil {
		if res, done := h.hook(n, req); done {
			return res
		}
	}
	return h.inner.Run(ctx, req)
}

// gitCfgIn runs git in dir for test setup.
func gitCfgIn(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// stalledConfirmFixture is a service whose first run stalls (the watchdog kills it after a
// second of silence) after committing when commit is set; later runs exit 0 at once. onRun
// acts on run 2 and later (the confirmation round, a rework continuation).
type stalledConfirmFixture struct {
	s    *Service
	hook *hookRunner
}

func newStalledConfirmFixture(t *testing.T, commit bool, onRun func(f *stalledConfirmFixture, n int32, req runner.Request) (runner.Result, bool)) *stalledConfirmFixture {
	t.Helper()
	repo, storage := t.TempDir(), t.TempDir()
	gitCfgIn(t, repo, "init", "-q")
	gitCfgIn(t, repo, "commit", "-q", "--allow-empty", "-m", "base")
	cfg := &config.Config{
		Server:  config.ServerConfig{StallTimeoutSec: intPtr(1), Language: string(i18n.ZhCN)},
		Storage: config.StorageConfig{Root: storage},
		Projects: map[string]config.ProjectConfig{"self": {
			HostPath: repo, AllowedAgents: []string{"codex"}, AllowedRunners: []string{"local"},
		}},
		Agents: map[string]config.AgentConfig{"codex": {
			Type: agent.TypeCLIAgent, Command: testcmd.Path(t), Args: []string{"stdout-sleep", "working", "30s"},
			SessionResume: []string{"printf", "resumed {{session_id}}: {{prompt}}"},
		}},
	}
	f := &stalledConfirmFixture{}
	f.hook = &hookRunner{inner: localrunner.New()}
	f.hook.hook = func(n int32, req runner.Request) (runner.Result, bool) {
		if n == 1 && commit {
			gitCfgIn(t, repo, "commit", "-q", "--allow-empty", "-m", "work")
		}
		if n > 1 && onRun != nil {
			return onRun(f, n, req)
		}
		return runner.Result{}, false
	}
	meta, err := jobstoretest.Open(t, jobstoreDBPath(storage))
	if err != nil {
		t.Fatalf("open jobstore: %v", err)
	}
	t.Cleanup(func() { _ = meta.Close() })
	f.s = drainOnClose(t, NewService(cfg, project.NewRegistry(cfg, ""), agent.NewRegistry(cfg),
		map[string]runner.Runner{localrunner.Name: f.hook}, meta, nil))
	f.s.stallTick = 50 * time.Millisecond
	seedPlanTodo(t, f.s, "plan-sc", "todo-sc")
	return f
}

// submitStalled submits the todo job and returns it once it ended stalled.
func (f *stalledConfirmFixture) submitStalled(t *testing.T) JobResult {
	t.Helper()
	src := mustSubmit(t, f.s, JobRequest{ProjectKey: "self", Agent: "codex", Runner: "local", Prompt: "long task", Cwd: ".",
		TimeoutSec: 60, SessionID: "sess-sc", TodoID: "todo-sc"})
	failed := waitStatus(t, f.s, src.ID, 20*time.Second, StatusFailed)
	if !strings.HasPrefix(failed.Error, "stalled: no output for ") {
		t.Fatalf("source error = %q, want a stalled prefix", failed.Error)
	}
	return failed
}

// next waits for src to name its continuation, and for that job to end.
func (f *stalledConfirmFixture) next(t *testing.T, src string) JobResult {
	t.Helper()
	cur := waitAutoResumed(t, f.s, src, true)
	end, ok := f.s.Wait(cur.AutoResumedBy)
	if !ok {
		t.Fatalf("continuation %s vanished", cur.AutoResumedBy)
	}
	f.s.WaitTerminalHooks(10 * time.Second)
	return end
}

func todoJobCount(t *testing.T, s *Service, todo string) int {
	t.Helper()
	jobs, err := s.meta.ListJobsByTodo(todo, 20)
	if err != nil {
		t.Fatal(err)
	}
	return len(jobs)
}

// TestStalledCommittedConfirmPass: a stalled job that committed gets one confirmation round
// instead of the automatic continuation; the round answers pass, so the job stays failed,
// records job.stalled_confirmed, spawns nothing more, and its todo is done.
func TestStalledCommittedConfirmPass(t *testing.T) {
	t.Parallel()
	f := newStalledConfirmFixture(t, true, nil)
	f.hook.hook = wrapDecision(f.hook.hook, f, ResultPass)
	src := f.submitStalled(t)
	round := f.next(t, src.ID)
	if !IsStalledConfirmRound(round) || round.ResumedFrom != src.ID || round.TodoID != "todo-sc" {
		t.Fatalf("round = %+v, want a stalled-confirm round of %s on the todo", round, src.ID)
	}
	if countJobEvents(t, f.s, src.ID, EventJobStalledConfirm) != 1 || countJobEvents(t, f.s, src.ID, "job.auto_resumed") != 0 {
		t.Fatalf("the stalled job must be confirmed, not auto-resumed")
	}
	wait.For(t, 10*time.Second, "todo done by the pass", func() (bool, any) {
		td := getTodo(t, f.s, "todo-sc")
		return td.Status == jobstore.TodoDone, td.Status
	})
	if got, _ := f.s.Get(src.ID); got.Status != StatusFailed {
		t.Fatalf("stalled job status = %s, want it to stay failed", got.Status)
	}
	if countJobEvents(t, f.s, src.ID, EventJobStalledConfirmed) != 1 {
		t.Fatalf("no %s event on the stalled job", EventJobStalledConfirmed)
	}
	if n := todoJobCount(t, f.s, "todo-sc"); n != 2 {
		t.Fatalf("jobs of the todo = %d, want the stalled job and its round", n)
	}
	if p, _, _ := f.s.Meta().GetPlan("plan-sc"); p.Status == jobstore.PlanBlocked {
		t.Fatal("plan blocked although the work was confirmed")
	}
}

// wrapDecision makes run 2 report decision, then falls through to base.
func wrapDecision(base func(int32, runner.Request) (runner.Result, bool), f *stalledConfirmFixture, decision string) func(int32, runner.Request) (runner.Result, bool) {
	return func(n int32, req runner.Request) (runner.Result, bool) {
		if n == 2 && decision != "" {
			if _, err := f.s.SubmitSelfResult(req.JobID, SelfResultInput{Decision: decision, Reason: "stated"}, req.JobID); err != nil {
				return runner.Result{ExitCode: 1, Err: err}, true
			}
		}
		return base(n, req)
	}
}

// TestStalledCommittedConfirmRework: the round answers rework, so the ordinary automatic
// continuation runs once (from the round) and the todo is done when it ends.
func TestStalledCommittedConfirmRework(t *testing.T) {
	t.Parallel()
	f := newStalledConfirmFixture(t, true, nil)
	f.hook.hook = wrapDecision(f.hook.hook, f, ResultRework)
	src := f.submitStalled(t)
	round := f.next(t, src.ID)
	cont := f.next(t, round.ID)
	if cont.ResumedFrom != round.ID || IsStalledConfirmRound(cont) || cont.Status != StatusDone {
		t.Fatalf("continuation = %+v, want a plain done continuation of the round", cont)
	}
	if countJobEvents(t, f.s, round.ID, "job.auto_resumed") != 1 {
		t.Fatal("the rework answer did not start the automatic continuation")
	}
	wait.For(t, 10*time.Second, "todo done after the rework run", func() (bool, any) {
		td := getTodo(t, f.s, "todo-sc")
		return td.Status == jobstore.TodoDone, td.Status
	})
	if n := todoJobCount(t, f.s, "todo-sc"); n != 3 {
		t.Fatalf("jobs of the todo = %d, want 3", n)
	}
}

// TestStalledCommittedConfirmNoConclusion: a round that ends done reporting nothing spawns
// nothing: the todo stays open, the plan is not blocked, and the stalled job records
// job.stalled_unconfirmed (the 「等我」 card is built from the round's row).
func TestStalledCommittedConfirmNoConclusion(t *testing.T) {
	t.Parallel()
	f := newStalledConfirmFixture(t, true, nil)
	src := f.submitStalled(t)
	round := f.next(t, src.ID)
	if round.Status != StatusDone || round.AutoResumedBy != "" {
		t.Fatalf("round = %+v, want done with no continuation", round)
	}
	assertConfirmUnanswered(t, f, src.ID)
}

// TestStalledCommittedConfirmRoundFails: a round that fails (even with a transient-looking
// error) is only recorded: nothing is spawned, the plan is not blocked, the todo stays open.
func TestStalledCommittedConfirmRoundFails(t *testing.T) {
	t.Parallel()
	f := newStalledConfirmFixture(t, true, func(_ *stalledConfirmFixture, n int32, _ runner.Request) (runner.Result, bool) {
		if n == 2 {
			return runner.Result{ExitCode: 1, Err: errors.New("stalled: no output for 9s")}, true
		}
		return runner.Result{}, false
	})
	src := f.submitStalled(t)
	round := f.next(t, src.ID)
	if round.Status != StatusFailed || round.AutoResumedBy != "" || round.FellBackTo != "" {
		t.Fatalf("round = %+v, want failed and not taken over", round)
	}
	assertConfirmUnanswered(t, f, src.ID)
}

func assertConfirmUnanswered(t *testing.T, f *stalledConfirmFixture, srcID string) {
	t.Helper()
	wait.For(t, 10*time.Second, "stalled_unconfirmed recorded", func() (bool, any) {
		return countJobEvents(t, f.s, srcID, EventJobStalledUnconfirmed) == 1, nil
	})
	if td := getTodo(t, f.s, "todo-sc"); td.Status != jobstore.TodoDoing {
		t.Fatalf("todo = %q, want it held open (doing)", td.Status)
	}
	if n := todoJobCount(t, f.s, "todo-sc"); n != 2 {
		t.Fatalf("jobs of the todo = %d, want only the stalled job and its round", n)
	}
	if p, _, _ := f.s.Meta().GetPlan("plan-sc"); p.Status == jobstore.PlanBlocked {
		t.Fatal("plan blocked by an unanswered confirmation round")
	}
}

// TestStalledWithoutCommitsKeepsAutoResume: a stalled job that committed nothing is
// continued the original way, with no confirmation round.
func TestStalledWithoutCommitsKeepsAutoResume(t *testing.T) {
	t.Parallel()
	f := newStalledConfirmFixture(t, false, nil)
	src := f.submitStalled(t)
	cont := f.next(t, src.ID)
	if IsStalledConfirmRound(cont) || cont.ResumedFrom != src.ID || cont.Status != StatusDone {
		t.Fatalf("continuation = %+v, want a plain done auto-resume", cont)
	}
	if countJobEvents(t, f.s, src.ID, "job.auto_resumed") != 1 || countJobEvents(t, f.s, src.ID, EventJobStalledConfirm) != 0 {
		t.Fatal("a stalled job with no commits must be auto-resumed, not confirmed")
	}
}

// TestStalledCommittedConfirmFailBlocksPlan: a round answering fail follows the plan chain's
// self-report rule: the todo stays open and the plan is blocked with the reason.
func TestStalledCommittedConfirmFailBlocksPlan(t *testing.T) {
	t.Parallel()
	f := newStalledConfirmFixture(t, true, nil)
	f.hook.hook = wrapDecision(f.hook.hook, f, ResultFail)
	if err := f.s.Meta().InsertTodo(jobstore.PlanTodo{TodoID: "todo-sc2", PlanID: "plan-sc", Title: "next", After: []string{"todo-sc"}}); err != nil {
		t.Fatal(err)
	}
	src := f.submitStalled(t)
	f.next(t, src.ID)
	wait.For(t, 10*time.Second, "plan blocked by the self-reported failure", func() (bool, any) {
		p, _, _ := f.s.Meta().GetPlan("plan-sc")
		return p.Status == jobstore.PlanBlocked && p.BlockedTodo == "todo-sc", p.Status
	})
	if td := getTodo(t, f.s, "todo-sc"); td.Status == jobstore.TodoDone {
		t.Fatal("todo done despite the fail answer")
	}
}
