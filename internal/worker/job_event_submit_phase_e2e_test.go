package worker_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/inhere/gofer/internal/job"
	"github.com/inhere/gofer/internal/testutil/testcmd"
	"github.com/inhere/gofer/internal/worker"
)

// A dispatched job's events recorded by the WORKER's own Submit — before the job entry
// is published and before the client registered its hub-to-local mapping — must reach
// the hub's job timeline: job.rules_skipped {project_file_unreachable} (the worker's
// checkout holds a `.gofer/RULES.md` it cannot read as a file) used to be dropped for
// good, so the hub never learned why the project rules were missing.
func TestWorkerSubmitPhaseEventMirroredToHub(t *testing.T) {
	hub := buildHubSide(t)
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()

	cl, _ := buildWorkerSideJobsOpts(t, hub.ts.URL, workerSideOpts{
		PrepareHost: func(host string) {
			// A directory where the file should be: ReadFile fails with something other
			// than "not exist", which is the unreachable case on every OS.
			if err := os.MkdirAll(filepath.Join(host, ".gofer", "RULES.md"), 0o755); err != nil {
				t.Fatalf("seed unreadable rules file: %v", err)
			}
		},
	})
	clientErr := worker.StartClient(t, ctx, cl)
	waitWorkerOnline(t, hub.hub)

	created := createJob(t, hub.ts, job.JobRequest{
		ProjectKey: "alpha", Agent: "exec", Runner: "remote-w1", WorkerID: e2eWorkerID,
		Cmd: []string{testcmd.Path(t), "exit", "0"}, Cwd: ".", TimeoutSec: 30,
	})
	if _, ok := hub.jobs.Wait(created.ID); !ok {
		t.Fatalf("hub job %s not found", created.ID)
	}

	skipped := waitHubEvent(t, hub.store, created.ID, job.EventJobRulesSkipped, 1, 10*time.Second)
	if len(skipped) != 1 {
		t.Fatalf("hub recorded %d %s events, want exactly 1: %v", len(skipped), job.EventJobRulesSkipped, skipped)
	}
	if skipped[0]["reason"] != "project_file_unreachable" || skipped[0]["origin"] != "worker:"+e2eWorkerID {
		t.Fatalf("mirrored %s detail = %v, want project_file_unreachable from worker:%s",
			job.EventJobRulesSkipped, skipped[0], e2eWorkerID)
	}

	stopWorkerClient(t, cl, cancel, clientErr)
}
