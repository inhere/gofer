package job

import (
	"testing"
)

// A pre-run check cut off by the server stopping is a skipped tick, not a lost one: the
// run_skipped event says why, and neither the failure streak nor the run count moves.
func TestPrecheckAbortedByShutdownIsSkipped(t *testing.T) {
	t.Parallel()
	s := newTestService(t, t.TempDir())
	precheckSchedule(t, s, "sch-stop", []string{"go", "version"}, SchedulePrecheck{Argv: []string{"sleep", "30"}}, nil)
	before := getSchedule(t, s, "sch-stop")
	fireChecked(t, s, "sch-stop")

	// The server stops while the check is running (what shutdown does to the check's ctx).
	s.bg.close()
	waitScheduleEvent(t, s, "sch-stop", EventScheduleRunSkipped, 1)
	if got := skippedReasons(t, s, "sch-stop"); len(got) != 1 || got[0] != ScheduleSkipServerStopped {
		t.Fatalf("skip reasons = %v, want [%s]", got, ScheduleSkipServerStopped)
	}
	if n := len(scheduleJobs(t, s, "sch-stop")); n != 0 {
		t.Fatalf("the aborted check started %d job(s)", n)
	}
	after := getSchedule(t, s, "sch-stop")
	if after.ConsecutiveFailures != before.ConsecutiveFailures || after.RunCount != before.RunCount {
		t.Fatalf("counters moved: failures %d -> %d, runs %d -> %d",
			before.ConsecutiveFailures, after.ConsecutiveFailures, before.RunCount, after.RunCount)
	}
}
