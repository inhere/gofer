package job

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/delivery"
)

// A merge delivery waits for the other jobs working in the same worktree: with one
// live the main branch stays untouched and the result names that job; once it has ended
// the same delivery merges.
func TestDeliverMergeRefusedWhileOtherJobLive(t *testing.T) {
	t.Parallel()
	s, repo, j := mergeFixture(t)
	// The setup job's own terminal hooks (auto delivery reads the project config) must be
	// done before the config is changed under them.
	s.WaitTerminalHooks(10 * time.Second)
	s.cfg.Load().Projects["repo"] = func(p config.ProjectConfig) config.ProjectConfig {
		p.Delivery = &config.DeliveryConfig{Mode: "merge"}
		return p
	}(s.cfg.Load().Projects["repo"])
	cont := liveJobIn(t, s, j, "cont-live", StatusRunning)

	res, err := s.Deliver(j.ID, DeliverOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if res.State != delivery.StateFailed || !strings.Contains(res.Error, "cont-live") {
		t.Fatalf("delivery = %+v, want failed naming cont-live", res)
	}
	if _, serr := os.Stat(filepath.Join(repo, "guard.txt")); serr == nil {
		t.Fatal("the refused delivery changed the main checkout")
	}

	cont.Status = StatusDone
	if err := s.Meta().UpsertJob(cont); err != nil {
		t.Fatal(err)
	}
	res, err = s.Deliver(j.ID, DeliverOptions{})
	if err != nil || res.State != delivery.StateMerged {
		t.Fatalf("delivery after it ended: %+v err=%v", res, err)
	}
	if _, serr := os.Stat(filepath.Join(repo, "guard.txt")); serr != nil {
		t.Fatal("the delivery did not reach main")
	}
}
