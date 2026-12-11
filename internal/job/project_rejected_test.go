package job

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/inhere/gofer/internal/config"
)

// rejectedCand builds a worker candidate that reported key as REJECTED by its policy
// projection while STILL advertising it as a capability. That is the shape a POLICY
// worker produces for a project it could not map: it injects its own built-in `default`
// over the rejected `default` key (AGENTS.md G044), so the advertised set says "served"
// even though the real project lives on another machine (gofer-l1kn).
func rejectedCand(id string, projects, agents []string, key, reason string) WorkerCandidate {
	return WorkerCandidate{
		WorkerID: id, HeartbeatAge: time.Second,
		Projects: projects, Agents: agents,
		PolicyRejected: []RejectedProject{{Key: key, Reason: reason}},
	}
}

// TestRejectedProjectRefusedBeforeDispatch is the gofer-l1kn regression: dispatching to a
// worker that reported the project as rejected (path_outside_roots) must be refused AT
// ADMISSION with the worker's own reason, host_path and the fix, instead of being
// dispatched to die there with a misleading `agent "exec" is not allowed in project`
// (the rejection is invisible to the worker-side allowlist check, which sees the injected
// same-named project instead of the rejected one).
//
// Fix-before-fail: before the rejected-first gate in validate, the project is in
// caps.Projects, so this Submit was ADMITTED and handed to the worker runner.
func TestRejectedProjectRefusedBeforeDispatch(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	stub := &stubWorkerRunner{}
	workers := map[string]config.WorkerAuthConfig{"w1": {Token: "tok-w1"}}
	sel := fakeSelector{cands: []WorkerCandidate{
		rejectedCand("w1", []string{"self"}, []string{"exec"}, "self", "path_outside_roots"),
	}}
	s := newWorkerTestServiceSel(t, root, stub, workers, sel)

	_, err := s.Submit(JobRequest{
		ProjectKey: "self", Agent: "exec", Runner: "remote-w1", WorkerID: "w1",
		Cmd: []string{"echo", "hi"}, Cwd: ".",
	})
	if !errors.Is(err, ErrProjectRejectedOnRunner) {
		t.Fatalf("got %v, want ErrProjectRejectedOnRunner", err)
	}
	// The message is localized (en / zh-CN), so only the language-neutral facts are
	// asserted: the project, the worker, the worker's reason and the project's host_path.
	for _, want := range []string{"self", "w1", "path_outside_roots", root} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("refusal must name %q, got %q", want, err.Error())
		}
	}
	if stub.gotForward != nil {
		t.Fatalf("a rejected project must not be dispatched: %+v", stub.gotForward)
	}
}

// TestOtherRejectedProjectDoesNotBlockDispatch is the control: only the REQUESTED project
// being on the worker's rejection list refuses the job. A worker that rejected some other
// project keeps taking jobs for the ones it serves (no availability regression).
func TestOtherRejectedProjectDoesNotBlockDispatch(t *testing.T) {
	t.Parallel()
	stub := &stubWorkerRunner{}
	workers := map[string]config.WorkerAuthConfig{"w1": {Token: "tok-w1"}}
	sel := fakeSelector{cands: []WorkerCandidate{
		rejectedCand("w1", []string{"self"}, []string{"exec"}, "elsewhere", "path_outside_roots"),
	}}
	s := newWorkerTestServiceSel(t, t.TempDir(), stub, workers, sel)

	final := submitAndWait(t, s, JobRequest{
		ProjectKey: "self", Agent: "exec", Runner: "remote-w1", WorkerID: "w1",
		Cmd: []string{"echo", "hi"}, Cwd: ".", TimeoutSec: 30,
	})
	if final.Status != StatusDone {
		t.Fatalf("a served project must still run: status=%s err=%s", final.Status, final.Error)
	}
	if stub.gotForward == nil {
		t.Fatalf("the job must be dispatched to w1")
	}
}
