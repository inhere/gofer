package stage

import (
	"fmt"

	"github.com/inhere/gofer/internal/jobstore"
)

// The fingerprint of a flow is what a 「等我」 card (and the flow bar of a work item) carries
// so that an action taken from a view that has gone stale is refused instead of landing on a
// flow that moved on. It is an opaque string to everyone but this package: the current step
// index and the flow's revision counter (work_stages.rev, which every transition and level
// change advances, so a new review round, an approval, a step back or a blocked mark all
// change it; a gate evaluation that changes nothing does not).

// Fingerprint is the fingerprint of the stored flow ws.
func Fingerprint(ws jobstore.WorkStage) string {
	// r<run>.s<step>.r<rev>: the run first, so a card of an earlier run of the flow is stale,
	// and an expect without the run prefix (the form before runs) never matches.
	return fmt.Sprintf("r%d.s%d.r%d", ws.Run, ws.Step, ws.Rev)
}

// StaleError is the refusal of an action whose expected fingerprint is no longer the flow's:
// the card the person acted on is out of date. Current says what the flow is now.
type StaleError struct {
	Fingerprint string
	Step        string
	StepIndex   int
	Status      string
}

func (e *StaleError) Error() string {
	return fmt.Sprintf("stale card: the flow is now at %s (%s), read its status and try again", e.Step, e.Status)
}

func staleOf(ws jobstore.WorkStage) *StaleError {
	return &StaleError{Fingerprint: Fingerprint(ws), Step: ws.StepName(), StepIndex: ws.Step, Status: ws.Status}
}

// checkExpect compares expect with the flow's fingerprint. An empty expect always passes
// (nil revision); otherwise the returned revision is what the write must still find, so the
// check holds until the write itself.
func checkExpect(ws jobstore.WorkStage, expect string) (*int64, error) {
	if expect == "" {
		return nil, nil
	}
	if expect != Fingerprint(ws) {
		return nil, staleOf(ws)
	}
	rev := ws.Rev
	return &rev, nil
}
