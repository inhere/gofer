package stage

import (
	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/stage/note"
)

// BriefOf summarises a flow for a session view. It never evaluates a gate (that may run git),
// so it is safe on every heartbeat.
func BriefOf(v View) stagenote.Brief {
	b := stagenote.Brief{
		WorkItemID: v.WorkItemID, Step: v.Step, StepNo: v.StepIndex + 1, StepTotal: len(v.Steps), Status: v.Status,
	}
	if v.Status == "blocked" {
		b.Reason = v.BlockedReason
	}
	return b.Fit()
}

// BriefOfFlow is BriefOf plus what only the service knows: whether the flow's verify step may be
// finished by the agent itself (a small flow of a project with stage.small_self_verify on), which
// the per-turn reminder tells the session about.
func (s *Service) BriefOfFlow(v View) stagenote.Brief {
	b := BriefOf(v)
	b.SelfVerify = v.Step == StepVerify && v.Template == TemplateSmall && s.SmallSelfVerify(v.ProjectKey)
	return b.Fit()
}

// SmallSelfVerify reports whether a small flow of the project may finish its verify step itself
// (projects.<key>.stage.small_self_verify, default on).
func (s *Service) SmallSelfVerify(projectKey string) bool {
	if c := s.config(); c != nil {
		return c.StageSmallSelfVerifyFor(projectKey)
	}
	return true
}

// BriefForSession returns the `stage` object of a session's view: the flow of the work item
// the session is on, or — with none in progress — an Enabled-only object when the project
// has the flow on (projectKey "" has no project to opt out of, so it gets nothing). nil when
// there is nothing to say or the lookup failed (a view never fails over its stage).
func (s *Service) BriefForSession(sid, projectKey string) *stagenote.Brief {
	v, ok, err := s.ForSession(sid, false)
	if err != nil {
		return nil
	}
	if ok {
		b := s.BriefOfFlow(v)
		return &b
	}
	if projectKey != "" && s.Enabled(projectKey) {
		return &stagenote.Brief{Enabled: true}
	}
	return nil
}

// BriefForTurn is BriefForSession for the answer a session's HOOK reads (the one it injects in
// front of the next turn; cwd is where the session runs). With no flow in progress the object
// may also carry the one hint a document of the session's repository gives (dochint.go): it
// names an issue whose flow nobody started, and this session has not been told about it yet.
// The hint is recorded here, so a web page reading the session does not use it up.
//
// A session that has just lost its work item (the item ended) is told that once, and the marker
// the item's final write left is consumed here (nowork.go) — reading the session on the web uses
// it up no more than the document hint.
func (s *Service) BriefForTurn(sid, projectKey, cwd string) *stagenote.Brief {
	v, ok, err := s.ForSession(sid, false)
	if err != nil {
		return nil
	}
	if ok {
		b := s.BriefOfFlow(v)
		return &b
	}
	noWork := s.takeNoWork(sid)
	if projectKey == "" || !s.Enabled(projectKey) {
		if !noWork {
			return nil
		}
		return &stagenote.Brief{NoWork: true}
	}
	b := stagenote.Brief{Enabled: true, NoWork: noWork}
	if b.DocHint = s.docHintFor(sid, projectKey, cwd); b.DocHint != nil {
		b = b.Fit()
	}
	return &b
}

// TurnNote is the per-turn reminder line of a session that has a flow in progress (ACP
// sessions take it in front of every turn); "" when it has none. A resident session is known
// by more than one id (its job id, the agent's own session id): the first that is on a flow
// wins. It reads the stored flow only, never a gate.
func (s *Service) TurnNote(lang i18n.Lang, sids ...string) string {
	for _, sid := range sids {
		if sid == "" {
			continue
		}
		v, ok, err := s.ForSession(sid, false)
		if err != nil || !ok {
			continue
		}
		return stagenote.Line(lang, s.BriefOfFlow(v))
	}
	return ""
}
