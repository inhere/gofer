package job

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/delivery"
	"github.com/inhere/gofer/internal/testutil/wait"
)

// deliveryMergeProject turns on the merge delivery of the fixture project.
func deliveryMergeProject(t *testing.T, s *Service) {
	t.Helper()
	cfg := s.cfg.Load()
	cfg.Projects["repo"] = func(p config.ProjectConfig) config.ProjectConfig {
		p.Delivery = &config.DeliveryConfig{Mode: "merge"}
		return p
	}(cfg.Projects["repo"])
}

// A delivery refused because another job still worked in its worktree is retried by
// itself the moment that job ends.
func TestAutoDeliveryRetriedWhenWorktreeFreesUp(t *testing.T) {
	t.Parallel()
	s, repo, j := mergeFixture(t)
	s.WaitTerminalHooks(10 * time.Second)
	deliveryMergeProject(t, s)
	cont := liveJobIn(t, s, j, "cont-live", StatusRunning)

	res, err := s.deliver(j.ID, DeliverOptions{}, true)
	if err != nil {
		t.Fatal(err)
	}
	if res.State != delivery.StateFailed || !strings.Contains(res.Error, "cont-live") {
		t.Fatalf("delivery = %+v, want failed naming cont-live", res)
	}
	if !s.deliveryRetryPending(j.ID) {
		t.Fatal("the refused automatic delivery is not waiting for a retry")
	}
	if _, serr := os.Stat(filepath.Join(repo, "guard.txt")); serr == nil {
		t.Fatal("the refused delivery changed the main checkout")
	}

	// The occupying job ends: its terminal event delivers the branch after all.
	cont.Status = StatusDone
	if err := s.Meta().UpsertJob(cont); err != nil {
		t.Fatal(err)
	}
	s.notifyTerminalHooks(JobResult{ID: cont.ID, Status: StatusDone})
	wait.Until(t, 10*time.Second, "the retried delivery to merge", func() bool {
		snap, ok := s.Get(j.ID)
		return ok && snap.Delivery != nil && snap.Delivery.State == delivery.StateMerged
	})
	if _, serr := os.Stat(filepath.Join(repo, "guard.txt")); serr != nil {
		t.Fatal("the retried delivery did not reach main")
	}
	// The retry drops its queue entry only after deliver returns, which is after the
	// merged state is visible: wait for the drop instead of reading it at once.
	wait.Until(t, 10*time.Second, "the delivered job leaves the retry queue", func() bool {
		return !s.deliveryRetryPending(j.ID)
	})
}

// The automatic retries stop after deliveryRetryMaxAttempts refusals: the failure stays
// final and names the retries it gave up on.
func TestAutoDeliveryRetriesGiveUpAfterMax(t *testing.T) {
	t.Parallel()
	s, repo, j := mergeFixture(t)
	s.WaitTerminalHooks(10 * time.Second)
	deliveryMergeProject(t, s)
	cont := liveJobIn(t, s, j, "cont-live", StatusRunning)

	var res DeliveryResult
	var err error
	for i := 0; i <= deliveryRetryMaxAttempts; i++ { // the first refusal, then the retries
		if res, err = s.deliver(j.ID, DeliverOptions{}, true); err != nil {
			t.Fatal(err)
		}
		if res.State != delivery.StateFailed || !strings.Contains(res.Error, "cont-live") {
			t.Fatalf("attempt %d = %+v, want failed naming cont-live", i, res)
		}
	}
	if !strings.Contains(res.Error, "gave up") {
		t.Fatalf("last attempt = %q, want the give-up note", res.Error)
	}
	if s.deliveryRetryPending(j.ID) {
		t.Fatal("the delivery is still queued after the retries ran out")
	}

	// The worktree frees up, but nothing retries the delivery any more.
	cont.Status = StatusDone
	if err := s.Meta().UpsertJob(cont); err != nil {
		t.Fatal(err)
	}
	s.retryBusyDeliveries(JobResult{ID: cont.ID, Status: StatusDone})
	if snap, _ := s.Get(j.ID); snap.Delivery == nil || snap.Delivery.State != delivery.StateFailed {
		t.Fatalf("delivery after the give-up = %+v, want the final failure", snap.Delivery)
	}
	if _, serr := os.Stat(filepath.Join(repo, "guard.txt")); serr == nil {
		t.Fatal("a delivery that gave up changed the main checkout")
	}
}
