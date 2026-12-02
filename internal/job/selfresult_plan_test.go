package job

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/runner"
	"github.com/inhere/gofer/internal/testutil/wait"
)

// holdRunner ends a run with exit 0, but only once the test released it, so the test can
// let the agent report its outcome while the job is still running.
type holdRunner struct {
	started chan struct{}
	release chan struct{}
}

func (h *holdRunner) Name() string { return "local" }

func (h *holdRunner) Run(ctx context.Context, _ runner.Request) runner.Result {
	close(h.started)
	select {
	case <-h.release:
	case <-ctx.Done():
	}
	return runner.Result{ExitCode: 0}
}

// runTodoJobReporting runs an exec job for todoID that reports in (nil = reports nothing)
// before it ends, and returns the finished job.
func runTodoJobReporting(t *testing.T, s *Service, h *holdRunner, todoID string, in *SelfResultInput) JobResult {
	t.Helper()
	j, err := s.Submit(JobRequest{ProjectKey: "self", Agent: "exec", Runner: "local", Cmd: []string{"x"}, Cwd: ".", TimeoutSec: 60, TodoID: todoID})
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	<-h.started
	if in != nil {
		if _, err := s.SubmitSelfResult(j.ID, *in, j.ID); err != nil {
			t.Fatalf("SubmitSelfResult: %v", err)
		}
	}
	close(h.release)
	final, ok := s.Wait(j.ID)
	if !ok {
		t.Fatal("job vanished")
	}
	s.WaitTerminalHooks(10 * time.Second)
	return final
}

// TestPlanChainReadsSelfReport: a job that ends done decides its todo by what its agent
// reported — pass or nothing completes it as before; fail leaves it open and blocks the
// plan with the agent's reason; human / rework leave it open (the 「等我」 card reads the
// job row) and block nothing. The job itself stays done in every case.
func TestPlanChainReadsSelfReport(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name        string
		report      *SelfResultInput
		wantTodo    string
		wantBlocked bool
	}{
		{"none", nil, jobstore.TodoDone, false},
		{"pass", &SelfResultInput{Decision: ResultPass, Reason: "all good"}, jobstore.TodoDone, false},
		{"fail", &SelfResultInput{Decision: ResultFail, Reason: "the build is broken"}, jobstore.TodoDoing, true},
		{"human", &SelfResultInput{Decision: ResultHuman, Reason: "need a credential", ActionRequired: "add the token"}, jobstore.TodoDoing, false},
		{"rework", &SelfResultInput{Decision: ResultRework, Reason: "half done"}, jobstore.TodoDoing, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := &holdRunner{started: make(chan struct{}), release: make(chan struct{})}
			s := newTestServiceWithRunner(t, t.TempDir(), h)
			seedPlanTodo(t, s, "plan-s", "todo-s")
			if err := s.Meta().InsertTodo(jobstore.PlanTodo{TodoID: "todo-s2", PlanID: "plan-s", Title: "next", After: []string{"todo-s"}}); err != nil {
				t.Fatal(err)
			}
			final := runTodoJobReporting(t, s, h, "todo-s", tc.report)
			if final.Status != StatusDone {
				t.Fatalf("job status = %s, want done (a report never changes it)", final.Status)
			}
			wait.For(t, 10*time.Second, "todo "+tc.wantTodo, func() (bool, any) {
				td := getTodo(t, s, "todo-s")
				return td.Status == tc.wantTodo, td.Status
			})
			p, _, _ := s.Meta().GetPlan("plan-s")
			if blocked := p.Status == jobstore.PlanBlocked; blocked != tc.wantBlocked {
				t.Fatalf("plan status = %s, want blocked=%v", p.Status, tc.wantBlocked)
			}
			if tc.wantBlocked {
				if p.BlockedTodo != "todo-s" {
					t.Fatalf("blocked todo = %q", p.BlockedTodo)
				}
				found := false
				for _, ev := range planEvents(t, s, "plan-s") {
					if r, _ := ev.Detail["reason"].(string); ev.Type == EventPlanBlocked && strings.Contains(r, "the build is broken") {
						found = true
					}
				}
				if !found {
					t.Fatalf("no plan.blocked event with the agent's reason: %+v", planEvents(t, s, "plan-s"))
				}
			}
			// A held todo never starts what waits for it.
			if next := getTodo(t, s, "todo-s2"); tc.wantTodo == jobstore.TodoDoing && next.Status != jobstore.TodoPending {
				t.Fatalf("next todo = %q, want pending while the first is held", next.Status)
			}
		})
	}
}
