package httpapi

import (
	"fmt"

	"github.com/inhere/gofer/internal/config"
)

// plan_leader_warning.go is the WRITE side of `leader.wake_on` (gofer-wxz1): turning a
// plan's leader switch on reports what the jobs already in flight will do, and the two
// modes promise different things. `all` wakes a round on every member ending; `exceptions`
// hands a chain's middle items back to the chain and wakes the leader only on an anomaly
// (failed / needs_review) or on the plan's last unfinished item — see the reader,
// job/leader_wakeon.go and maybeWakeLeader in job/leader.go.
//
// The note is built from the SAME resolved setting the wake hook reads
// (cfg.LeaderConfig(), taken from the job service's live config), never from a default of
// its own: a note that promises rounds `exceptions` never starts is the kind of wrong
// warning an operator only discovers after the chain has run to its end.

// leaderWakeWarning renders the "you just turned the leader on" note for n in-flight
// member jobs. A nil leader block (the feature globally off) reads as the `all` wording —
// the note is advisory and must never fail the write it accompanies.
func leaderWakeWarning(leader *config.LeaderConfig, n int) string {
	if leader.WakeOnExceptions() {
		return fmt.Sprintf("%d running job(s) will wake the leader only if they fail, need review, or finish the plan's last open item", n)
	}
	return fmt.Sprintf("%d running job(s) will wake the leader when they finish", n)
}
