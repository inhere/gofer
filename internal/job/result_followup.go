package job

import (
	"log/slog"

	"github.com/inhere/gofer/internal/i18n/prompts"
)

// result_followup.go: a job that carries a plan todo ends normally without stating its
// outcome gets ONE more round, asking only for gofer_submit_result. The chain's decisions
// (selfresult_plan.go, the plan driver's rules) read that statement, and a session that
// could have given it but did not would otherwise be judged as "reported nothing".

// EventJobResultFollowup is recorded on the original job when its result follow-up round
// was submitted: {job_id}. It is the once-per-job marker, so a restart never asks twice.
const EventJobResultFollowup = "job.result_followup"

// ResultFollowupJobTag marks the follow-up round, so its ending can be told from a run of
// the work itself the moment it finishes (the event above lands after the round started).
const ResultFollowupJobTag = "result-followup"

// isResultFollowupRound reports whether snap is a follow-up round.
func isResultFollowupRound(snap JobResult) bool {
	for _, t := range snap.Tags {
		if t == ResultFollowupJobTag {
			return true
		}
	}
	return false
}

// followupRoundFailed reports whether snap is a follow-up round that did not end well. The
// work it asked about had ended done, so such a round never fails the todo or blocks the
// plan: the todo is judged as the original job ended.
func followupRoundFailed(snap JobResult) bool {
	if !isResultFollowupRound(snap) {
		return false
	}
	switch snap.Status {
	case StatusFailed, StatusTimeout, StatusCancelled, StatusRejected:
		return true
	}
	return false
}

// resultFollowupApplies reports whether snap (a job that just ended done) is owed a
// follow-up round: it carries a todo of this store's plan, reported nothing, was told how to
// report (any result hint but the steward's, which has no way to), is not a workflow step or
// an exec job, can continue its session, is not itself a follow-up round, and has not been asked before.
func (s *Service) resultFollowupApplies(snap JobResult) bool {
	if snap.Status != StatusDone || snap.TodoID == "" || snap.TodoForeign || snap.WorkflowID != "" {
		return false
	}
	if snap.ResultDecision != "" || snap.SessionID == "" || isExecCarrier(snap) {
		return false
	}
	if selfResultHintKey(requestOfJob(snap)) == "" {
		return false
	}
	if _, ok, err := s.meta.GetTodo(snap.TodoID); err != nil || !ok {
		return false
	}
	if s.hasJobEvent(snap.ID, EventJobResultFollowup) {
		return false
	}
	// The session must be continuable (an agent without a resume form is skipped).
	if _, err := s.checkResume(snap.ID, snap.Runner, ResumeOptions{Internal: true}); err != nil {
		return false
	}
	// Only an original job is asked: a continuation (the round itself, a person's resume, a
	// takeover) ends the work its source started and is judged as it ends.
	if snap.ResumedFrom != "" {
		return false
	}
	return true
}

func (s *Service) hasJobEvent(jobID, eventType string) bool {
	evs, err := s.meta.ListJobEvents(jobID, 0)
	if err != nil {
		return false
	}
	for _, ev := range evs {
		if ev.Type == eventType {
			return true
		}
	}
	return false
}

// resultFollowup submits the follow-up round as a continuation of snap's session, the way
// the uncommitted-work guard continues a job (same todo and plan, one-shot). It reports
// whether the round was submitted; on false the caller judges the job as it ended.
func (s *Service) resultFollowup(snap JobResult) bool {
	res, err := s.resumeJob(snap.ID, s.resultFollowupPrompt(snap),
		snap.Runner, snap.CallerID, snap.AutoResumeAttempt+1, []string{ResultFollowupJobTag}, ResumeOptions{Internal: true})
	if err != nil {
		slog.Warn("result follow-up skipped", "job_id", snap.ID, "err", err)
		return false
	}
	snap.AutoResumedBy = res.ID
	_ = s.persist(snap)
	s.retargetChildWakes(snap.ID, res.ID)
	s.recordEvent(snap.ID, EventJobResultFollowup, map[string]any{"job_id": res.ID})
	return true
}

// resultFollowupPrompt is the follow-up prompt in the job's language: the tool alone where
// the job was told only the tool, tool or CLI otherwise (the same split as the hint).
func (s *Service) resultFollowupPrompt(snap JobResult) string {
	name := prompts.NameResultFollowupBoth
	if selfResultHintKey(requestOfJob(snap)) == selfResultHintMCP {
		name = prompts.NameResultFollowup
	}
	return prompts.MustRender(jobPromptLanguage(s.config(), snap), name, struct{}{})
}
