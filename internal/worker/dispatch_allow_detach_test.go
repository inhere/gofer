package worker

import (
	"context"
	"testing"
	"time"

	"github.com/inhere/gofer/internal/job"
	"github.com/inhere/gofer/internal/wsproto"
)

// TestDispatchAllowDetachReachesLocalSubmit: the dispatch's allow_detach is what lets this
// machine's own Submit (and so its local runner) leave the job's processes running; a
// dispatch without it leaves the flag off.
func TestDispatchAllowDetachReachesLocalSubmit(t *testing.T) {
	for _, detach := range []bool{true, false} {
		jobs := &stubJobs{
			submitID: "local-1", getResult: job.JobResult{Status: job.StatusDone}, getOK: true,
			waitResult: job.JobResult{Status: job.StatusDone}, waitOK: true,
		}
		cl, _, url := dialLiveClient(t, jobs)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		cl.handleDispatch(ctx, url, wsproto.Dispatch{JobID: "d1", AllowDetach: detach})
		cancel()
		jobs.mu.Lock()
		got := jobs.gotAllowDetach
		jobs.mu.Unlock()
		if got != detach {
			t.Fatalf("dispatch allow_detach=%v reached Submit as %v", detach, got)
		}
	}
}
