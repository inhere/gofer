package httpapi

import (
	"errors"
	"net/http"
	"strings"

	"github.com/gookit/rux/v2"

	"github.com/inhere/gofer/internal/authz"
	"github.com/inhere/gofer/internal/job"
	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/stage"
)

// The two destinations of a stage dispatch.
const (
	stageDispatchToJob     = "job"
	stageDispatchToSession = "session"
)

// stageDispatchJob is the job a dispatch to=job submits (the prompt is the request's text, the
// project and the directory come from the flow).
type stageDispatchJob struct {
	Agent      string `json:"agent"`
	Model      string `json:"model,omitempty"`
	Runner     string `json:"runner,omitempty"`
	TimeoutSec int    `json:"timeout_sec,omitempty"`
	// Worktree is honoured on the doing step only: the documents of the other steps have to
	// be committed on the flow's current branch.
	Worktree bool `json:"worktree,omitempty"`
}

type stageDispatchReq struct {
	Step   string `json:"step"`
	Expect string `json:"expect,omitempty"`
	// Text is the task book (usually the one GET .../stage/brief made, edited): the job's
	// prompt, or the letter to the session.
	Text      string           `json:"text"`
	To        string           `json:"to"`
	Job       stageDispatchJob `json:"job"`
	SessionID string           `json:"session_id,omitempty"`
	// Again hands the step out although an earlier dispatch of it is still unfinished.
	Again bool `json:"again,omitempty"`
}

type stageDispatchResp struct {
	Step      string `json:"step"`
	To        string `json:"to"`
	JobID     string `json:"job_id,omitempty"`
	SessionID string `json:"session_id,omitempty"`
	// Delivery says how the session got the text: "delivered" (a letter on its way to the
	// session; see the mail routes for its state).
	Delivery string `json:"delivery,omitempty"`
	MailID   int64  `json:"mail_id,omitempty"`
}

// POST /v1/work-items/{id}/stage/dispatch {step, expect?, text, to: job|session, job?,
// session_id?, again?}
//
// Hands the flow's current step to an agent (design 2026-12-03-flows-page-phase2 §6.2). The
// step must be the flow's current one and expect, when given, its fingerprint (409 otherwise,
// as for every stage action); design / plan / doing go to a job or a session, review to a job
// only (the job is linked as a review round), verify and done are 400. A step that already
// has an unfinished dispatch job is 409 naming it, unless again. to=job submits through the
// same admission as POST /v1/jobs, as the caller; to=session sends the text as a letter like
// the capture box's hand-over. A job credential may not dispatch.
func (s *Server) handleStageDispatch(c *rux.Context) {
	svc, ok := s.stageReady(c)
	if !ok {
		return
	}
	if callerKindFromCtx(c) == callerKindJob {
		writeError(c, http.StatusForbidden, "dispatch not permitted for this caller",
			"a job credential may not hand a flow step to an agent")
		return
	}
	var body stageDispatchReq
	if err := c.BindJSON(&body); err != nil {
		writeError(c, http.StatusBadRequest, "invalid request body", err.Error())
		return
	}
	to := strings.TrimSpace(body.To)
	if to != stageDispatchToJob && to != stageDispatchToSession {
		writeError(c, http.StatusBadRequest, "stage dispatch failed", "to must be job or session")
		return
	}
	text := strings.TrimSpace(body.Text)
	if text == "" {
		writeError(c, http.StatusBadRequest, "stage dispatch failed", "text is required: the task book to hand over")
		return
	}
	sid := strings.TrimSpace(body.SessionID)
	if to == stageDispatchToSession && sid == "" {
		writeError(c, http.StatusBadRequest, "stage dispatch failed", "session_id is required for to=session")
		return
	}
	if !s.can(c, authz.PermJobSubmit) {
		s.denyJobAction(c, authz.PermJobSubmit)
		return
	}
	id := c.Param("id")
	target, err := svc.CheckDispatch(id, body.Step, body.Expect, to == stageDispatchToSession, body.Again)
	if err != nil {
		s.writeStageDispatchError(c, err)
		return
	}
	by := s.stageBy(c)
	resp := stageDispatchResp{Step: target.Step, To: to}
	switch to {
	case stageDispatchToJob:
		req := job.JobRequest{
			ProjectKey: target.ProjectKey, Agent: strings.TrimSpace(body.Job.Agent), Model: strings.TrimSpace(body.Job.Model),
			Runner: strings.TrimSpace(body.Job.Runner), Prompt: text, Cwd: target.CodeRel, TimeoutSec: body.Job.TimeoutSec,
			Worktree: body.Job.Worktree && target.Worktree,
		}
		res, _, ok := s.submitJobRequest(c, req)
		if !ok {
			return
		}
		resp.JobID = res.ID
		if s.afterStageDispatchSubmit != nil {
			s.afterStageDispatchSubmit(id)
		}
		if err := svc.RecordDispatchJobIf(id, target.Role, res.ID, by, body.Expect); err != nil {
			s.undoDispatchJob(c, res.ID, err)
			return
		}
	case stageDispatchToSession:
		res, ok := s.letterToSession(c, sid, text, "", "nothing was sent: ")
		if !ok {
			return
		}
		resp.SessionID, resp.Delivery, resp.MailID = sid, "delivered", res.Mail.ID
		if err := svc.RecordDispatchSession(id, target.Step, sid, by); err != nil {
			writeError(c, http.StatusInternalServerError, "stage dispatch failed",
				"the letter went to session "+sid+" but the session could not be attached to the flow: "+err.Error())
			return
		}
	}
	c.JSON(http.StatusOK, resp)
}

// undoDispatchJob is the one way out when the job a dispatch submitted cannot be tied to the
// flow (the flow moved on after the first check, or the link could not be written): the job is
// cancelled so nothing runs unseen by the flow, and the request fails — 409 when the flow
// moved (stale / closed / another step), 500 otherwise.
func (s *Server) undoDispatchJob(c *rux.Context, jobID string, linkErr error) {
	cancelNote := "the job was cancelled"
	if err := s.jobs.Cancel(jobID); err != nil {
		cancelNote = "cancelling it failed too (" + err.Error() + "): cancel job " + jobID + " yourself"
	}
	var stale *stage.StaleError
	switch {
	case errors.As(linkErr, &stale), errors.Is(linkErr, stage.ErrNotCurrentStep), errors.Is(linkErr, jobstore.ErrStageClosed):
		s.writeStageDispatchError(c, linkErr)
	default:
		writeError(c, http.StatusInternalServerError, "stage dispatch failed",
			"job "+jobID+" was submitted but could not be linked to the flow ("+linkErr.Error()+"); "+cancelNote)
	}
}

// writeStageDispatchError maps the refusals of stage.CheckDispatch: a step the flow is not at
// and an unfinished earlier dispatch are 409 (the latter names the job), a step that is not
// handed to an agent is 400; the rest is the flow's usual mapping (stale 409, closed 409, ...).
func (s *Server) writeStageDispatchError(c *rux.Context, err error) {
	var busy *stage.DispatchBusyError
	switch {
	case errors.As(err, &busy):
		c.JSON(http.StatusConflict, map[string]any{
			"error": "stage dispatch failed", "detail": busy.Error(), "job_id": busy.JobID, "step": busy.Step,
		})
	case errors.Is(err, stage.ErrNotCurrentStep):
		writeError(c, http.StatusConflict, "stage dispatch failed", err.Error())
	case errors.Is(err, stage.ErrNotDispatchable):
		writeError(c, http.StatusBadRequest, "stage dispatch failed", err.Error())
	default:
		s.writeStageError(c, err, "stage dispatch")
	}
}
