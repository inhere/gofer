package worker

import (
	"context"
	"testing"
	"time"

	"github.com/inhere/gofer/internal/runner"
	"github.com/inhere/gofer/internal/testutil/wait"
	"github.com/inhere/gofer/internal/wsproto"
)

// TestDispatchAllowDetachProtocolGate: a worker below v34 would drop allow_detach and end
// the job's descendants with the job, so the dispatch is refused naming the field, never
// downgraded; a job that does not allow detach is never refused.
func TestDispatchAllowDetachProtocolGate(t *testing.T) {
	f := &runner.Forward{AllowDetach: true}
	if got := unsupportedDispatchFields(wsproto.AllowDetachMinProtocolVersion-1, f); len(got) != 1 || got[0] != "allow_detach" {
		t.Fatalf("lacks = %v, want [allow_detach] for an older worker", got)
	}
	if got := unsupportedDispatchFields(wsproto.AllowDetachMinProtocolVersion, f); len(got) != 0 {
		t.Fatalf("lacks = %v, want none at v%d", got, wsproto.AllowDetachMinProtocolVersion)
	}
	if got := unsupportedDispatchFields(wsproto.AllowDetachMinProtocolVersion-1, &runner.Forward{}); len(got) != 0 {
		t.Fatalf("lacks = %v, want none for a job that does not allow detach", got)
	}
}

// TestDispatchFrameCarriesAllowDetach: the flag rides the Dispatch frame (and a plain job's
// frame stays without it).
func TestDispatchFrameCarriesAllowDetach(t *testing.T) {
	for _, detach := range []bool{true, false} {
		h := &fakeHub{instanceID: "inst-1", workerProto: wsproto.CurrentProtocolVersion}
		r := newRunnerWithHub(h)
		done := make(chan runner.Result, 1)
		go func() {
			done <- r.Run(context.Background(), runner.Request{
				JobID: "j1", Forward: &runner.Forward{WorkerID: "w-selected", AllowDetach: detach},
			})
		}()
		wait.For(t, 5*time.Second, "the job registers its sink", func() (bool, any) { return h.getSink() != nil, nil })
		h.getSink().Finish(wsproto.Result{JobID: "j1", Status: "done", ExitCode: 0})
		select {
		case <-done:
		case <-time.After(wait.Timeout(t, 5*time.Second)):
			t.Fatal("Run did not return after Finish")
		}
		if got := h.dispatchedFrame().AllowDetach; got != detach {
			t.Fatalf("Dispatch.AllowDetach = %v, want %v", got, detach)
		}
	}
}
