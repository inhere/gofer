package httpapi

import (
	"net/http"
	"testing"
	"time"

	"github.com/inhere/gofer/internal/job"
)

// TestWorkerViewShowsLastReplaced: GET /v1/workers/{id} carries the newest
// worker.replaced observation, and nothing for a worker that was never replaced.
func TestWorkerViewShowsLastReplaced(t *testing.T) {
	t.Parallel()
	s, _, _ := newUpgradeServer(t, map[string]WorkerStatus{"w1": connectedWorker("linux", "amd64", 16)})
	var view struct {
		LastReplaced *workerReplacedView `json:"last_replaced"`
	}
	decode(t, do(t, s, http.MethodGet, "/v1/workers/w1", testToken, nil), &view)
	if view.LastReplaced != nil {
		t.Fatalf("never-replaced worker shows %+v", view.LastReplaced)
	}

	// An event without the conflict flag (recorded before handovers were told
	// apart) is not shown.
	s.jobs.RecordScopedEvent(job.WorkerEventScope("w1"), job.EventWorkerReplaced, "", map[string]any{
		"old_instance": "inst-x", "new_instance": "inst-y",
	})
	decode(t, do(t, s, http.MethodGet, "/v1/workers/w1", testToken, nil), &view)
	if view.LastReplaced != nil {
		t.Fatalf("unflagged event shows %+v", view.LastReplaced)
	}

	s.jobs.RecordScopedEvent(job.WorkerEventScope("w1"), job.EventWorkerReplaced, "", map[string]any{
		"old_instance": "inst-a", "new_instance": "inst-b", "old_remote": "10.0.0.1:1", "new_remote": "10.0.0.2:2",
		"conflict": true,
	})
	s.jobs.RecordScopedEvent(job.WorkerEventScope("w2"), job.EventWorkerReplaced, "", map[string]any{"new_instance": "other", "conflict": true})
	view.LastReplaced = nil
	decode(t, do(t, s, http.MethodGet, "/v1/workers/w1", testToken, nil), &view)
	got := view.LastReplaced
	if got == nil || got.OldInstance != "inst-a" || got.NewInstance != "inst-b" || got.NewRemote != "10.0.0.2:2" || got.At == 0 {
		t.Fatalf("last_replaced = %+v", got)
	}
}

// TestReplacedWarningAgesOut: a two-processes warning is shown for a day after its
// last event; an older one (the duplicate process is gone) is not shown any more.
func TestReplacedWarningAgesOut(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_800_000_000, 0)
	if !replacedIsRecent(now.Add(-time.Hour).Unix(), now) {
		t.Fatal("an hour-old conflict must still be shown")
	}
	if replacedIsRecent(now.Add(-11*24*time.Hour).Unix(), now) {
		t.Fatal("an eleven-day-old conflict must not be shown")
	}
}
