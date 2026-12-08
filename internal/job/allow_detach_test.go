package job

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inhere/gofer/internal/agent"
	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/wsproto"
)

// detachRequest is a plain exec request asking for allow_detach; tests then switch on the
// combination under test.
func detachRequest() JobRequest {
	return JobRequest{
		ProjectKey: "self", Agent: "exec", Runner: "local",
		Cmd: []string{"echo", "hi"}, Cwd: ".", TimeoutSec: 30, AllowDetach: true,
	}
}

// allow_detach is for non-interactive commands only: a pty, a session, a worktree (asked
// for, via ref, or the project's default) and a local ACP agent are each refused with a
// 400 naming the reason, never silently ignored.
func TestSubmitAllowDetachRejectsUnsupportedShapes(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	s := newWorkerTestService(t, root, &stubWorkerRunner{})
	wtDefault := newHoldService(t, t.TempDir(), func(c *config.Config) {
		p := c.Projects["self"]
		p.WorktreeDefault = true
		c.Projects["self"] = p
	})

	for _, tc := range []struct {
		name string
		svc  *Service
		mod  func(*JobRequest)
		want string
	}{
		{"interactive", s, func(r *JobRequest) { r.Agent = "term"; r.Interactive = true; r.Cmd = nil; r.Prompt = "hi" }, "non-interactive"},
		{"session", s, func(r *JobRequest) { r.Agent = "acpw"; r.Session = true; r.Cmd = nil; r.Prompt = "hi" }, "non-interactive"},
		{"acp agent", s, func(r *JobRequest) { r.Agent = "acpw"; r.Cmd = nil; r.Prompt = "hi" }, "ACP"},
		{"worktree", s, func(r *JobRequest) { r.Worktree = true }, "worktree"},
		{"ref", s, func(r *JobRequest) { r.Ref = "HEAD" }, "worktree"},
		{"project worktree_default", wtDefault, func(r *JobRequest) {}, "worktree_default"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := detachRequest()
			tc.mod(&req)
			_, err := tc.svc.Submit(req)
			if !errors.Is(err, ErrInvalidRequest) || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "allow_detach") {
				t.Fatalf("err = %v, want ErrInvalidRequest naming allow_detach and %q", err, tc.want)
			}
		})
	}
}

// The same request without allow_detach is not refused by that rule, and a plain exec
// request with it is admitted and reaches the runner with the flag set.
func TestSubmitAllowDetachReachesRunnerAndResult(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	rec := &captureRunner{}
	s := newTestServiceWithRunner(t, root, rec)
	res := submitAndWait(t, s, detachRequest())
	if res.Status != StatusDone {
		t.Fatalf("status = %s (err=%s)", res.Status, res.Error)
	}
	if !rec.request().AllowDetach {
		t.Fatal("runner.Request.AllowDetach not set from the job request")
	}
	if !res.AllowDetach {
		t.Fatal("in-memory result lost allow_detach")
	}

	plain := detachRequest()
	plain.AllowDetach = false
	res = submitAndWait(t, s, plain)
	if res.AllowDetach || rec.request().AllowDetach {
		t.Fatalf("a request without allow_detach ran with it (result=%v runner=%v)", res.AllowDetach, rec.request().AllowDetach)
	}
}

// allow_detach lives in request_json (no column): a Service that never held the job reads
// it back from the stored row.
func TestAllowDetachSurvivesRequestJSONRoundTrip(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dbPath := filepath.Join(root, "gofer.db")
	s := newTestServiceWithDB(t, root, dbPath)
	final := submitAndWait(t, s, detachRequest())
	if final.Status != StatusDone {
		t.Fatalf("setup: status = %s (err=%s)", final.Status, final.Error)
	}
	fresh := newTestServiceWithDB(t, root, dbPath)
	got, ok := fresh.Get(final.ID)
	if !ok {
		t.Fatalf("job %s not readable after restart", final.ID)
	}
	if !got.AllowDetach {
		t.Fatalf("allow_detach lost through request_json: %+v", got)
	}
}

// A worker below protocol v34 is refused at submit (never downgraded to a contained run);
// a newer worker gets the flag on the forward; a job without it is never refused.
func TestAllowDetachWorkerProtocolGate(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		proto   int
		detach  bool
		wantErr bool
	}{
		{"old worker + allow_detach", wsproto.AllowDetachMinProtocolVersion - 1, true, true},
		{"new worker + allow_detach", wsproto.AllowDetachMinProtocolVersion, true, false},
		{"old worker, plain", wsproto.AllowDetachMinProtocolVersion - 1, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stub := &stubWorkerRunner{}
			sel := fakeSelector{cands: []WorkerCandidate{selfCaps(WorkerCandidate{WorkerID: "w1", ProtocolVersion: tc.proto, ProtocolKnown: true})}}
			s := newWorkerTestServiceSel(t, t.TempDir(), stub, map[string]config.WorkerAuthConfig{"w1": {Token: "t"}}, sel)
			req := detachRequest()
			req.Runner, req.AllowDetach = "remote-w1", tc.detach
			res, err := s.Submit(req)
			if tc.wantErr {
				if !errors.Is(err, ErrInvalidRequest) || !strings.Contains(err.Error(), "allow_detach") {
					t.Fatalf("err = %v, want ErrInvalidRequest naming allow_detach (worker too old)", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Submit: %v", err)
			}
			s.Wait(res.ID)
			if stub.gotForward == nil || stub.gotForward.AllowDetach != tc.detach {
				t.Fatalf("forward = %+v, want allow_detach=%v carried", stub.gotForward, tc.detach)
			}
		})
	}
}

// A non-interactive continuation of a detach-allowed job stays detach-allowed; an
// interactive one cannot be (Submit would refuse it on a pty).
func TestResumeCarrierInheritsAllowDetachOnlyNonInteractive(t *testing.T) {
	s := newClaudeInjectService(t, t.TempDir())
	ac, ok := agent.ResolveAgent(s.config(), "claude")
	if !ok {
		t.Fatal("claude agent not configured")
	}
	src := JobResult{ID: "src", ProjectKey: "self", Agent: "claude", Runner: "local", SessionID: "sid-d", AllowDetach: true}

	batch, err := s.cliCarrierRequest(JobRequest{ProjectKey: "self"}, src, ac, "claude", "go on", nil, false, false)
	if err != nil {
		t.Fatalf("batch continuation: %v", err)
	}
	if !batch.AllowDetach {
		t.Fatal("a non-interactive continuation dropped allow_detach")
	}
	inter, err := s.cliCarrierRequest(JobRequest{ProjectKey: "self"}, src, ac, "claude", "", nil, true, false)
	if err != nil {
		t.Fatalf("interactive continuation: %v", err)
	}
	if inter.AllowDetach {
		t.Fatal("an interactive continuation inherited allow_detach")
	}
	plainSrc := src
	plainSrc.AllowDetach = false
	if got, _ := s.cliCarrierRequest(JobRequest{ProjectKey: "self"}, plainSrc, ac, "claude", "go on", nil, false, false); got.AllowDetach {
		t.Fatal("a continuation of a plain job gained allow_detach")
	}
}

// job.submitted carries allow_detach on both paths that record it: a normal submit and a
// job parked for approval; a plain job's event has no such key.
func TestJobSubmittedEventCarriesAllowDetach(t *testing.T) {
	t.Parallel()
	s := newHoldService(t, t.TempDir(), nil)

	res := submitAndWait(t, s, detachRequest())
	ev := jobEventDetails(t, s, res.ID, EventJobSubmitted)
	if len(ev) != 1 || ev[0]["allow_detach"] != true {
		t.Fatalf("job.submitted detail = %v, want allow_detach=true", ev)
	}

	held := detachRequest()
	held.Hold, held.HoldReason = true, "approve the background service"
	parked, err := s.Submit(held)
	if err != nil {
		t.Fatalf("Submit held: %v", err)
	}
	if parked.Status != StatusAwaitingApproval {
		t.Fatalf("held job status = %s, want %s", parked.Status, StatusAwaitingApproval)
	}
	ev = jobEventDetails(t, s, parked.ID, EventJobSubmitted)
	if len(ev) != 1 || ev[0]["allow_detach"] != true {
		t.Fatalf("held job.submitted detail = %v, want allow_detach=true", ev)
	}

	plain := detachRequest()
	plain.AllowDetach = false
	res = submitAndWait(t, s, plain)
	if ev = jobEventDetails(t, s, res.ID, EventJobSubmitted); len(ev) != 1 {
		t.Fatalf("job.submitted events = %v", ev)
	} else if _, has := ev[0]["allow_detach"]; has {
		t.Fatalf("a plain job's job.submitted grew allow_detach: %v", ev[0])
	}
}
