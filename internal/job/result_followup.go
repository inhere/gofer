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

// resultFollowupApplies reports whether snap (a job that just ended done) is owed a
// follow-up round: it carries a todo of this store's plan, reported nothing, got the MCP
// form of the result hint (the tool is there to call), is not a workflow step or an exec
// job, is not itself a follow-up round, and has not been asked before.
func (s *Service) resultFollowupApplies(snap JobResult) bool {
	if snap.Status != StatusDone || snap.TodoID == "" || snap.TodoForeign || snap.WorkflowID != "" {
		return false
	}
	if snap.ResultDecision != "" || snap.SessionID == "" || isExecCarrier(snap) {
		return false
	}
	if selfResultHintKey(requestOfJob(snap)) != selfResultHintMCP {
		return false
	}
	if _, ok, err := s.meta.GetTodo(snap.TodoID); err != nil || !ok {
		return false
	}
	if s.hasJobEvent(snap.ID, EventJobResultFollowup) {
		return false
	}
	// The round itself is a continuation of the job that was asked: it is never asked again.
	if snap.ResumedFrom != "" && s.hasJobEvent(snap.ResumedFrom, EventJobResultFollowup) {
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
	lang := jobPromptLanguage(s.config(), snap)
	res, err := s.resumeJob(snap.ID, prompts.MustRender(lang, prompts.NameResultFollowup, struct{}{}),
		snap.Runner, snap.CallerID, snap.AutoResumeAttempt+1, nil, ResumeOptions{Internal: true})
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
