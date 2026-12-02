package util

import (
	"log/slog"
	"time"
)

// SlowPhaseThreshold is the total duration above which a PhaseTimer reports its per-phase
// timings (one WARN line). A var only so tests can lower it instead of sleeping.
var SlowPhaseThreshold = time.Second

// PhaseTimer records how long each named phase of a synchronous path took, so a slow request
// leaves one log line naming the phase that was slow (the pattern of job.submit_slow). Fast
// paths pay a few time.Now calls and one small slice. Not safe for concurrent use.
type PhaseTimer struct {
	start  time.Time
	last   time.Time
	phases []phaseTiming
}

type phaseTiming struct {
	name string
	d    time.Duration
}

// NewPhaseTimer starts a timer now.
func NewPhaseTimer() *PhaseTimer {
	now := time.Now()
	return &PhaseTimer{start: now, last: now}
}

// Mark attributes the time since the previous mark (or the start) to name. Marking an
// already-used name adds to it. A nil timer ignores the call.
func (t *PhaseTimer) Mark(name string) {
	if t == nil {
		return
	}
	now := time.Now()
	d := now.Sub(t.last)
	t.last = now
	for i := range t.phases {
		if t.phases[i].name == name {
			t.phases[i].d += d
			return
		}
	}
	t.phases = append(t.phases, phaseTiming{name: name, d: d})
}

// Report logs one WARN named event when the total reached SlowPhaseThreshold: the attrs, then
// total_ms and one <phase>_ms per phase in first-mark order. A nil timer reports nothing.
func (t *PhaseTimer) Report(event string, attrs ...any) {
	if t == nil {
		return
	}
	total := time.Since(t.start)
	if total < SlowPhaseThreshold {
		return
	}
	args := make([]any, 0, len(attrs)+2*len(t.phases)+4)
	args = append(args, "event", event)
	args = append(args, attrs...)
	args = append(args, "total_ms", total.Milliseconds())
	for _, p := range t.phases {
		args = append(args, p.name+"_ms", p.d.Milliseconds())
	}
	slog.Warn(event, args...)
}
