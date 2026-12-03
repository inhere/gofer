package stage

import (
	"errors"
	"fmt"

	"github.com/inhere/gofer/internal/jobstore"
)

// Sending a review round's annotations to the agent without moving the flow (plan 2026-12-02
// batch 25, §0 item 3): the reader's "send the unresolved annotations to the agent" button and
// `gofer stage feedback` use it. It is `back` minus the step change — same summary, same
// delivery order, same journal lines.

// ErrNoFeedback: the flow's newest review round has no unresolved annotation, so there is
// nothing to send.
var ErrNoFeedback = errors.New("the newest review round has no unresolved annotation to send")

// Where a round's annotations went; the answer of SendFeedback.
const (
	// SentToSession: the work item's current session took them.
	SentToSession = "session"
	// SentToJob: no session, but the newest review job could still be spoken to.
	SentToJob = "job"
	// SentToCard: nobody could take them, so the flow waits for a person (the 「等我」 card).
	SentToCard = "card"
)

// FeedbackResult is what sending a round's annotations answers: how many went out and where.
type FeedbackResult struct {
	// Round is the review round whose unresolved annotations were sent.
	Round int `json:"round"`
	// Count is how many annotations the summary covered.
	Count int `json:"count"`
	// SentTo is session / job / card.
	SentTo string `json:"sent_to"`
	// Target is the session label or the job id that took them; empty for card.
	Target string `json:"target,omitempty"`
	// Step and StepIndex are the step the flow sits on: sending never moves it.
	Step      string `json:"step"`
	StepIndex int    `json:"step_index"`
}

// SendFeedback sends the session / review job the unresolved annotations of the flow's newest
// review round, in the same summary `back` sends, and writes a `stage feedback:` journal line
// naming who asked. The flow's step, status and review round do not change.
//
// A flow that is not in progress, and a round without an unresolved annotation, are refused
// (the entry layer answers 409).
func (s *Service) SendFeedback(id, by string) (FeedbackResult, error) {
	ws, item, err := s.load(id)
	if err != nil {
		return FeedbackResult{}, err
	}
	if !ws.Open() {
		return FeedbackResult{}, jobstore.ErrStageClosed
	}
	summary, round := s.reviewFeedback(ws, item)
	if summary == "" {
		return FeedbackResult{}, ErrNoFeedback
	}
	count := 0
	if c := s.annotationCount(ws.WorkItemID); c != nil {
		count = c.Open
	}
	state, target := s.sendFeedback(item, round, ws.StepName(), summary)
	sentTo := SentToCard
	switch state {
	case jobstore.FeedbackSession:
		sentTo = SentToSession
	case jobstore.FeedbackJob:
		sentTo = SentToJob
	}
	line := fmt.Sprintf("stage feedback: round %d unresolved annotations sent to %s", round, sentTo)
	if target != "" {
		line += " " + target
	}
	if err := s.store.AppendStageJournal(ws.WorkItemID, line, by, jobstore.WorkLevelDetail, jobstore.StageEvent{Kind: HistFeedback}); err != nil {
		return FeedbackResult{}, err
	}
	return FeedbackResult{
		Round: round, Count: count, SentTo: sentTo, Target: target,
		Step: ws.StepName(), StepIndex: ws.Step,
	}, nil
}
