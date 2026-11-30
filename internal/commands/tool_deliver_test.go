package commands

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/gookit/gcli/v3"

	"github.com/inhere/gofer/internal/delivery"
)

// runToolDeliverStdin runs `gofer tool deliver` with plan on stdin and returns its error.
func runToolDeliverStdin(t *testing.T, plan delivery.Plan) error {
	t.Helper()
	raw, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdin
	os.Stdin = r
	t.Cleanup(func() {
		os.Stdin = old
		_ = r.Close()
	})
	if _, err := w.Write(raw); err != nil {
		t.Fatal(err)
	}
	_ = w.Close()
	return runToolDeliver(gcli.NewCommand("deliver", "", nil), nil)
}

// A plan whose worktree another job still works in is refused, naming that job: the
// delivery runs on the machine that owns the worktree, where the jobs using it are known.
func TestToolDeliverRefusesBusyWorktree(t *testing.T) {
	err := runToolDeliverStdin(t, delivery.Plan{
		Mode: delivery.ModeMerge, JobID: "job-1", Worktree: "/tmp/wt", Branch: "gofer/job-1",
		BusyWith: []string{"cont-live (running)"},
	})
	if err == nil || !strings.Contains(err.Error(), "cont-live") || !strings.Contains(err.Error(), "still used") {
		t.Fatalf("tool deliver error = %v, want the busy worktree naming cont-live", err)
	}
}

// A push delivery does not touch the main checkout, so a busy worktree is not its
// business.
func TestToolDeliverIgnoresBusyWorktreeForPush(t *testing.T) {
	err := runToolDeliverStdin(t, delivery.Plan{
		Mode: delivery.ModePush, JobID: "job-1", Worktree: t.TempDir(), Branch: "gofer/job-1",
		BusyWith: []string{"cont-live (running)"},
	})
	if err == nil || strings.Contains(err.Error(), "cont-live") {
		t.Fatalf("push delivery error = %v, want a failure that is not the worktree check", err)
	}
}
