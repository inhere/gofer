package worker

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/inhere/gofer/internal/delivery"
	"github.com/inhere/gofer/internal/wsproto"
)

// busyJobs is a job service stand-in that names one live job in a worktree.
type busyJobs struct {
	Jobs
	users []string
}

func (b busyJobs) WorktreeUsers(string) []string { return b.users }

// planStdin is a delivery plan as the hub pipes it into the internal delivery job.
func planStdin(t *testing.T, p delivery.Plan) string {
	t.Helper()
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// The worker fills the jobs still working in the plan's worktree into a delivery
// dispatch, so `gofer tool deliver` refuses it there — the hub cannot see them.
func TestDeliveryStdinNamesBusyWorktree(t *testing.T) {
	cl := &Client{jobs: busyJobs{users: []string{"cont-live (running)"}}}
	in := planStdin(t, delivery.Plan{Mode: delivery.ModeMerge, JobID: "job-1", Worktree: "/tmp/wt"})
	got := cl.deliveryStdin(wsproto.Dispatch{Cmd: []string{"gofer", "tool", "deliver"}, Stdin: in})
	var plan delivery.Plan
	if err := json.Unmarshal([]byte(got), &plan); err != nil {
		t.Fatalf("stdin = %q: %v", got, err)
	}
	if len(plan.BusyWith) != 1 || plan.BusyWith[0] != "cont-live (running)" {
		t.Fatalf("plan = %+v, want the live job", plan)
	}
}

// Any other dispatch, and a free worktree, keep their stdin byte for byte.
func TestDeliveryStdinUntouched(t *testing.T) {
	cl := &Client{jobs: busyJobs{}}
	in := planStdin(t, delivery.Plan{Mode: delivery.ModeMerge, JobID: "job-1", Worktree: "/tmp/wt"})
	if got := cl.deliveryStdin(wsproto.Dispatch{Cmd: []string{"gofer", "tool", "deliver"}, Stdin: in}); got != in {
		t.Fatalf("free worktree stdin = %q, want it unchanged", got)
	}
	if got := cl.deliveryStdin(wsproto.Dispatch{Cmd: []string{"go", "version"}, Stdin: "out"}); got != "out" {
		t.Fatalf("other dispatch stdin = %q, want it unchanged", got)
	}
}

// A dispatch whose service cannot name worktree users (an old implementation) is left
// alone instead of failing.
func TestDeliveryStdinWithoutLister(t *testing.T) {
	cl := &Client{}
	in := planStdin(t, delivery.Plan{Mode: delivery.ModeMerge, Worktree: "/tmp/wt"})
	if got := cl.deliveryStdin(wsproto.Dispatch{Cmd: []string{"gofer", "tool", "deliver"}, Stdin: in}); got != in {
		t.Fatalf("stdin = %q, want it unchanged", got)
	}
	if !strings.Contains(in, "worktree") {
		t.Fatalf("plan stdin = %q, want the worktree", in)
	}
}
