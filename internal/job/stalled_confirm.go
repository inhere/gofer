package job

import (
	"log/slog"
	"slices"
	"strings"

	"github.com/inhere/gofer/internal/i18n/prompts"
)

// stalled_confirm.go: a job the stall watchdog stopped (TerminationStalled) after it had
// already committed work is not blindly continued. The continuation would redo or undo what
// may be finished, so ONE round of the same session first asks only for the outcome:
//
//   - pass: the work is done. The job stays failed (it was stopped), job.stalled_confirmed
//     is recorded on it, and the todo it carries takes the plan chain's pass path;
//   - rework: the ordinary automatic continuation runs, from the round, within the
//     original's attempt budget;
//   - fail / human: the plan chain's self-report rules (selfresult_plan.go);
//   - nothing / the round failed: nothing is spawned; a todo gets a 「等我」 card
//     (today: todo_self_report, subtype stalled_unconfirmed), a job without a todo only the
//     job.stalled_unconfirmed event.
//
// A stalled job with no commits since it started, or whose start commit is unknown, keeps
// the original automatic continuation.

const (
	// EventJobStalledConfirm is recorded on the stalled job when its confirmation round was
	// submitted: {job_id, commits}. It is the once-per-job marker.
	EventJobStalledConfirm = "job.stalled_confirm"
	// EventJobStalledConfirmed is recorded on the stalled job when the round answered pass:
	// {job_id, reason}. The job's status stays failed; this event is how it reads as done.
	EventJobStalledConfirmed = "job.stalled_confirmed"
	// EventJobStalledUnconfirmed is recorded on the stalled job when the round ended without
	// a conclusion (or failed): {job_id}.
	EventJobStalledUnconfirmed = "job.stalled_unconfirmed"
	// StalledConfirmJobTag marks the confirmation round.
	StalledConfirmJobTag = "stalled-confirm"
)

// IsStalledConfirmRound reports whether snap is a stalled-confirm round.
func IsStalledConfirmRound(snap JobResult) bool {
	for _, t := range snap.Tags {
		if t == StalledConfirmJobTag {
			return true
		}
	}
	return false
}

// isConfirmOrFollowupRound is true for the rounds that only ask a question: they take
// nothing over, retry nothing and are not delivery-checked.
func isConfirmOrFollowupRound(snap JobResult) bool {
	return isResultFollowupRound(snap) || IsStalledConfirmRound(snap)
}

// stalledConfirmNoConclusion reports whether a confirm round ended without an answer: it
// did not end done, or ended done reporting nothing.
func stalledConfirmNoConclusion(snap JobResult) bool {
	if !IsStalledConfirmRound(snap) {
		return false
	}
	switch snap.Status {
	case StatusFailed, StatusTimeout, StatusCancelled, StatusRejected:
		return true
	case StatusDone:
		return snap.ResultDecision == ""
	}
	return false
}

// stalledConfirmApplies reports whether snap (a job that just ended failed, with the
// original automatic continuation decided; status is its decided status, snap still reads running) is owed a confirmation round instead: it was
// stopped as stalled, the repository has commits since the job started (a known start
// commit is the only reliable baseline; without one the original behaviour stays), it is not
// a workflow step or an exec job, was told how to report, is not
// itself a question round and has not been asked before.
func (s *Service) stalledConfirmApplies(snap JobResult, status string, dec failureDecision) bool {
	if status != StatusFailed || !dec.AutoResume || isConfirmOrFollowupRound(snap) {
		return false
	}
	if !strings.HasPrefix(strings.TrimSpace(snap.Error), "stalled:") {
		return false
	}
	if snap.BaseSHA == "" || len(snap.Commits) == 0 {
		return false
	}
	if snap.WorkflowID != "" || snap.SessionID == "" || isExecCarrier(snap) || selfResultHintKey(requestOfJob(snap)) == "" {
		return false
	}
	// dec.AutoResume already says the agent can continue the session; whether the round can
	// really be submitted is known only after the row is durable (see stalledConfirm).
	return !s.hasJobEvent(snap.ID, EventJobStalledConfirm)
}

// stalledConfirm submits the confirmation round. It keeps the original's attempt number, so
// a rework answer spends exactly one automatic continuation of the original budget. false
// means nothing was submitted and the caller continues the original way.
func (s *Service) stalledConfirm(snap JobResult) bool {
	name := prompts.NameStalledConfirmBoth
	if selfResultHintKey(requestOfJob(snap)) == selfResultHintMCP {
		name = prompts.NameStalledConfirm
	}
	prompt := prompts.MustRender(jobPromptLanguage(s.config(), snap), name, struct{}{})
	res, err := s.resumeJob(snap.ID, prompt, snap.Runner, snap.CallerID, snap.AutoResumeAttempt, []string{StalledConfirmJobTag}, ResumeOptions{Internal: true})
	if err != nil {
		slog.Warn("stalled confirm skipped", "job_id", snap.ID, "err", err)
		return false
	}
	snap.AutoResumedBy = res.ID
	_ = s.persist(snap)
	s.retargetChildWakes(snap.ID, res.ID)
	s.recordEvent(snap.ID, EventJobStalledConfirm, map[string]any{"job_id": res.ID, "commits": len(snap.Commits)})
	return true
}

// stalledConfirmEnded acts on the end of a confirm round (its row is durable). pass is
// recorded on the stalled job; rework starts the ordinary continuation and reports whether
// it did; no conclusion is recorded. Everything else is the plan chain's self-report rules,
// applied by linkTodoOutcome.
func (s *Service) stalledConfirmEnded(snap JobResult) (reworked bool) {
	src := snap.ResumedFrom
	switch {
	case stalledConfirmNoConclusion(snap):
		if src != "" {
			s.recordEvent(src, EventJobStalledUnconfirmed, map[string]any{"job_id": snap.ID})
		}
	case snap.ResultDecision == ResultPass:
		if src != "" {
			s.recordEvent(src, EventJobStalledConfirmed, map[string]any{"job_id": snap.ID, "reason": snap.ResultReason})
		}
	case snap.ResultDecision == ResultRework:
		hit := "stalled: confirmed rework"
		if rec, ok, err := s.meta.GetJob(src); err == nil && ok && rec.Error != "" {
			hit = firstRunes(rec.Error, 120)
		}
		return s.autoResume(snap, hit)
	}
	return false
}

// dropRoundTags removes the question-round tags (stalled-confirm, result-followup) from the
// tags a continuation inherits: only the round itself is a question round, the work continued
// after it is not. extra naming a tag (the round being submitted) keeps it.
func dropRoundTags(src, extra []string) []string {
	isRound := func(t string) bool { return t == StalledConfirmJobTag || t == ResultFollowupJobTag }
	has := false
	for _, t := range src {
		has = has || isRound(t)
	}
	if !has {
		return src
	}
	out := make([]string, 0, len(src))
	for _, t := range src {
		if isRound(t) && slices.Contains(extra, t) {
			out = append(out, t)
		} else if !isRound(t) {
			out = append(out, t)
		}
	}
	return out
}
