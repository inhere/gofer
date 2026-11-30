package job

import (
	"errors"
	"testing"
	"time"
)

// TestWatchPlanRecordsAndReleases: a watch records reason and deadline, a past deadline
// is refused, and both resume and run clear the note.
func TestWatchPlanRecordsAndReleases(t *testing.T) {
	t.Parallel()
	s := newChainService(t, t.TempDir())
	seedChain(t, s, "plan-watch", chainTodo("todo-w1", "one", "ok"))

	until := time.Now().Add(48 * time.Hour).Unix()
	p, err := s.WatchPlan("plan-watch", " observe ", until)
	if err != nil {
		t.Fatalf("WatchPlan: %v", err)
	}
	if !p.Paused || p.PausedReason != "observe" || p.PausedUntil != until {
		t.Fatalf("plan = %+v, want paused with the note", p)
	}
	if _, err := s.WatchPlan("plan-watch", "x", time.Now().Add(-time.Hour).Unix()); !errors.Is(err, ErrBadWatch) {
		t.Fatalf("past deadline err = %v, want ErrBadWatch", err)
	}
	if p, _, _ := s.Meta().GetPlan("plan-watch"); p.PausedReason != "observe" {
		t.Fatalf("a refused watch changed the note: %+v", p)
	}

	if p, err = s.ResumePlan("plan-watch", "alice"); err != nil || p.Paused || p.PausedReason != "" || p.PausedUntil != 0 {
		t.Fatalf("resume = %+v err=%v, want the note cleared", p, err)
	}
	if _, err = s.WatchPlan("plan-watch", "again", until); err != nil {
		t.Fatal(err)
	}
	if p, err = s.RunPlan("plan-watch", "alice"); err != nil || p.Paused || p.PausedReason != "" || p.PausedUntil != 0 {
		t.Fatalf("run = %+v err=%v, want the note cleared", p, err)
	}
}
