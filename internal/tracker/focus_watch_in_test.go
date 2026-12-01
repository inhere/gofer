package tracker

import (
	"testing"
	"time"
)

// TestPlanWatchIn: the ONE watch judgment both focus entrances use — a plain pause and a
// plan that is not paused carry no watch, a deadline or a reason carries one, and a
// deadline at or before now is due.
func TestPlanWatchIn(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.Local)
	future := time.Date(2026, 12, 5, 9, 0, 0, 0, time.Local).Unix()
	past := now.Add(-time.Hour).Unix()

	if _, ok := PlanWatchIn(false, future, "看线上", now); ok {
		t.Fatal("a plan that is not paused must carry no watch")
	}
	if _, ok := PlanWatchIn(true, 0, "", now); ok {
		t.Fatal("a plain pause (no deadline, no reason) must keep the next-todo display")
	}

	w, ok := PlanWatchIn(true, future, "看线上", now)
	if !ok || w.Reason != "看线上" || w.Until != future || w.Due {
		t.Fatalf("watch = %+v ok=%v, want the reason and a deadline still ahead", w, ok)
	}
	if w, _ := PlanWatchIn(true, past, "", now); !w.Due || w.Reason != "" {
		t.Fatalf("an expired watch = %+v, want Due with no reason", w)
	}
	if w, _ := PlanWatchIn(true, now.Unix(), "r", now); !w.Due {
		t.Fatalf("a deadline exactly at now = %+v, want due", w)
	}
}
