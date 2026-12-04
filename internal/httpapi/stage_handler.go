package httpapi

import (
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/gookit/rux/v2"

	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/stage"
)

// The stage flow routes (plan 2026-11-26-flow-progression-plan.md, F1):
//
//	GET  /v1/work-items/{id}/stage                         the flow with the current gate evaluated
//	POST /v1/work-items/{id}/stage                         start a flow on that work item
//	POST /v1/work-items/stage                              start by issue (the item linked to it, else a new one)
//	POST /v1/work-items/{id}/stage/{done|back|blocked|approve|finish|drop}
//
// The business lives in internal/stage; this file binds requests, applies the caller rules
// and maps errors to statuses. Work items are a person's record, so every route refuses a
// worker token (workNotAWorker); a job credential reaches only the reads (SEC-01 default-denies
// its writes). Approve is a person's alone: not a job, not a worker, and not a request that
// names a registered live session (the CLI inside a terminal session sends the user's token
// plus X-Gofer-Session-Id — that is the agent, not the person).

// stageHolder builds the stage service once, on first use.
type stageHolder struct {
	once sync.Once
	svc  *stage.Service
}

// stages returns the stage service; nil when this server has no metadata store.
func (s *Server) stages() *stage.Service {
	s.stageSvc.once.Do(func() {
		if s.jobs == nil || s.jobs.Meta() == nil {
			return
		}
		s.stageSvc.svc = stage.New(stage.Deps{
			Store:   s.jobs.Meta(),
			Deliver: s.deliverStageRemind,
			Say:     s.jobs.SaySession,
			Config: func() *config.Config {
				if s.projects == nil {
					return nil
				}
				return s.projects.Config()
			},
			Settle: func(workItemID string) {
				if s.work != nil {
					s.work.AutoCloseStageDone(workItemID)
				}
			},
		})
	})
	return s.stageSvc.svc
}

// Stages exposes the stage service to the other entry layers (the session view, the
// reminders); nil without a store.
func (s *Server) Stages() *stage.Service { return s.stages() }

func (s *Server) stageReady(c *rux.Context) (*stage.Service, bool) {
	if !s.workReady(c) || !workNotAWorker(c) {
		return nil, false
	}
	svc := s.stages()
	if svc == nil {
		writeError(c, http.StatusServiceUnavailable, "stage flow unavailable", "no job store wired on this server")
		return nil, false
	}
	return svc, true
}

// stageBy names who acts: the registered live session the request names (an agent in a
// terminal session), else the person / credential as for every work item write.
func (s *Server) stageBy(c *rux.Context) string {
	if w := s.seatWriter(c); strings.HasPrefix(w, jobstore.SeatBySessionPrefix) {
		return w
	}
	return workBy(c)
}

// stageJobProject keeps a job credential inside its own project (F2): a resident agent may
// start and move the flow of a work item in the project its job belongs to, and nothing
// else. Every other caller kind passes untouched.
func (s *Server) stageJobProject(c *rux.Context, projectKey string) bool {
	jc, ok := jobCallerFromCtx(c)
	if !ok {
		return true
	}
	asking, ok := s.jobs.Get(jc.JobID)
	if !ok {
		writeError(c, http.StatusForbidden, "job credential may not move a stage flow",
			"the credential's job "+jc.JobID+" is gone")
		return false
	}
	key := strings.TrimSpace(projectKey)
	if key == "" || key != asking.ProjectKey {
		writeError(c, http.StatusForbidden, "job credential may not move another project's stage flow",
			"the flow belongs to project "+key+", this credential belongs to "+asking.ProjectKey)
		return false
	}
	return true
}

// stageJobItem is stageJobProject for a route that names the work item: the item's project
// is what the credential is checked against.
func (s *Server) stageJobItem(c *rux.Context, workItemID string) bool {
	if _, ok := jobCallerFromCtx(c); !ok {
		return true
	}
	it, found, err := s.work.Store().GetWorkItem(workItemID)
	if err != nil || !found {
		return true // the handler answers the 404 itself
	}
	return s.stageJobProject(c, it.ProjectKey)
}

func (s *Server) writeStageError(c *rux.Context, err error, what string) {
	var stale *stage.StaleError
	if errors.As(err, &stale) {
		s.writeErrorKey(c, http.StatusConflict, what+" failed", "stale_card",
			"fingerprint", stale.Fingerprint, "step", stale.Step, "step_index", stale.StepIndex, "status", stale.Status)
		return
	}
	writeStageError(c, err, what)
}

func writeStageError(c *rux.Context, err error, what string) {
	switch {
	case errors.Is(err, jobstore.ErrStageNotFound), errors.Is(err, jobstore.ErrWorkItemNotFound), errors.Is(err, stage.ErrRunNotFound):
		writeError(c, http.StatusNotFound, what+" failed", err.Error())
	case errors.Is(err, jobstore.ErrStageActive), errors.Is(err, jobstore.ErrStageClosed), errors.Is(err, stage.ErrMoved):
		writeError(c, http.StatusConflict, what+" failed", err.Error())
	default:
		writeWorkError(c, err, what)
	}
}

type stageStartReq struct {
	Issue string `json:"issue"`
	// Template is a built-in template name: feature (default) | small.
	Template  string `json:"template"`
	Project   string `json:"project"`
	Title     string `json:"title"`
	SessionID string `json:"session_id"`
	// Repo is the nested git repository (sub-directory of the project root) of the flow's code.
	Repo string `json:"repo"`
}

// sessionOf is the session a start binds as current: the body's, else the registered live
// session the request itself names.
func (s *Server) stageSession(c *rux.Context, bodySID string) string {
	if sid := strings.TrimSpace(bodySID); sid != "" {
		return sid
	}
	if w := s.seatWriter(c); strings.HasPrefix(w, jobstore.SeatBySessionPrefix) {
		return strings.TrimPrefix(w, jobstore.SeatBySessionPrefix)
	}
	// A resident ACP agent whose environment names no session still has its job: the job id
	// is what the per-turn stage line looks the flow up by (job.stageNoteOf), so binding it
	// keeps the reminder reaching that session.
	if jc, ok := jobCallerFromCtx(c); ok {
		return jc.JobID
	}
	return ""
}

// GET /v1/work-items/stages?project=&status=&q=&limit=&offset=
//
// The flows (status open by default: in progress; done | dropped | all), without gates: a list
// view does not run git once per row. A caller under a project ceiling sees only the flows of
// its projects, with or without ?project=.
func (s *Server) handleListStages(c *rux.Context) {
	svc, ok := s.stageReady(c)
	if !ok {
		return
	}
	project := strings.TrimSpace(c.Query("project"))
	if project != "" && !s.requireProjectScope(c, project) {
		return
	}
	limit, err1 := optionalNonNegInt(c.Query("limit"))
	offset, err2 := optionalNonNegInt(c.Query("offset"))
	if err1 != nil || err2 != nil {
		writeError(c, http.StatusBadRequest, "list stages failed", "limit and offset must be non-negative integers")
		return
	}
	c.Set(ctxCeilingChecked, true)
	var allow func(string) bool
	if s.ceilingActive(c) {
		allow = s.scopeFilter(c)
	}
	list, err := svc.ListFlows(stage.FlowQuery{
		Project: project, Status: c.Query("status"), Query: c.Query("q"), Limit: limit, Offset: offset, Allow: allow,
	})
	if err != nil {
		writeStageError(c, err, "list stages")
		return
	}
	c.JSON(http.StatusOK, list)
}

// optionalNonNegInt reads a query integer: "" is 0, anything else must be a number >= 0.
func optionalNonNegInt(v string) (int, error) {
	if strings.TrimSpace(v) == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err == nil && n < 0 {
		err = errors.New("negative")
	}
	return n, err
}

// stageRunQuery reads ?run= (the run of the flow to read; absent = the current one).
func stageRunQuery(c *rux.Context, what string) (int, bool) {
	run, err := optionalNonNegInt(c.Query("run"))
	if err != nil {
		writeError(c, http.StatusBadRequest, what+" failed", "run must be a non-negative integer")
		return 0, false
	}
	return run, true
}

// GET /v1/work-items/{id}/stage/history?run=
//
// The flow's timeline, oldest first (start, step changes, backs with their reasons,
// approvals, gate failures, blockage, the end), read back from the work item's journal.
func (s *Server) handleStageHistory(c *rux.Context) {
	svc, ok := s.stageReady(c)
	if !ok {
		return
	}
	run, ok := stageRunQuery(c, "stage history")
	if !ok {
		return
	}
	h, err := svc.History(c.Param("id"), run)
	if err != nil {
		writeStageError(c, err, "stage history")
		return
	}
	c.JSON(http.StatusOK, h)
}

// GET /v1/work-items/{id}/stage/brief?step=
//
// The task book of the flow's current step (design 2026-12-03-flows-page-phase2 §6.1): what
// the step delivers, what its gate still needs, the links, the last back reason and the finish
// command. A step that is not the current one is 409 — a task book handed out for a step the
// flow has left would describe work nobody may do any more. The text follows the request
// language; the workflow block of the verify step is what a run has to use to be counted.
func (s *Server) handleStageBrief(c *rux.Context) {
	svc, ok := s.stageReady(c)
	if !ok {
		return
	}
	b, err := svc.Brief(c.Param("id"), c.Query("step"), s.requestLang(c))
	if err != nil {
		if errors.Is(err, stage.ErrNotCurrentStep) {
			writeError(c, http.StatusConflict, "stage brief failed", err.Error())
			return
		}
		writeStageError(c, err, "stage brief")
		return
	}
	c.JSON(http.StatusOK, b)
}

// GET /v1/work-items/{id}/stage?run=
//
// run names an earlier run of the flow: its archived row as a read-only view (no gate).
func (s *Server) handleGetStage(c *rux.Context) {
	svc, ok := s.stageReady(c)
	if !ok {
		return
	}
	run, ok := stageRunQuery(c, "get stage")
	if !ok {
		return
	}
	v, err := svc.StatusRun(c.Param("id"), run)
	if err != nil {
		writeStageError(c, err, "get stage")
		return
	}
	c.JSON(http.StatusOK, v)
}

// POST /v1/work-items/{id}/stage {issue?, template?, session_id?}
func (s *Server) handleStartStage(c *rux.Context) {
	svc, ok := s.stageReady(c)
	if !ok {
		return
	}
	if !s.stageJobItem(c, c.Param("id")) {
		return
	}
	var body stageStartReq
	if err := c.BindJSON(&body); err != nil {
		writeError(c, http.StatusBadRequest, "invalid request body", err.Error())
		return
	}
	sid := s.stageSession(c, body.SessionID)
	if sid != "" && !s.requireResourceScope(c, "session", sid) {
		return
	}
	v, err := svc.Start(stage.StartInput{
		Issue: body.Issue, WorkItemID: c.Param("id"), Template: body.Template, SessionID: sid, By: s.stageBy(c), Repo: body.Repo,
	})
	if err != nil {
		writeStageError(c, err, "start stage")
		return
	}
	c.JSON(http.StatusCreated, v)
}

// POST /v1/work-items/stage {issue, template?, project?, title?, session_id?}
func (s *Server) handleStartStageByIssue(c *rux.Context) {
	svc, ok := s.stageReady(c)
	if !ok {
		return
	}
	var body stageStartReq
	if err := c.BindJSON(&body); err != nil {
		writeError(c, http.StatusBadRequest, "invalid request body", err.Error())
		return
	}
	if !s.requireProjectScope(c, body.Project) {
		return
	}
	if !s.stageJobProject(c, body.Project) {
		return
	}
	if strings.TrimSpace(body.Issue) == "" {
		writeError(c, http.StatusBadRequest, "start stage failed", "issue is required")
		return
	}
	// An item already linked to the issue may belong to another project: it must be inside
	// the caller's scope too, not only the project the body names.
	if linked, err := s.work.Store().WorkItemsLinkedToIssue(strings.TrimSpace(body.Issue)); err == nil && len(linked) > 0 {
		if !s.requireResourceScope(c, "work_item", linked[0].ID) {
			return
		}
	}
	sid := s.stageSession(c, body.SessionID)
	if sid != "" && !s.requireResourceScope(c, "session", sid) {
		return
	}
	v, err := svc.Start(stage.StartInput{
		Issue: body.Issue, Template: body.Template, ProjectKey: body.Project, Title: body.Title, SessionID: sid, By: s.stageBy(c), Repo: body.Repo,
	})
	if err != nil {
		writeStageError(c, err, "start stage")
		return
	}
	c.JSON(http.StatusCreated, v)
}

// POST /v1/work-items/{id}/stage/done {verified?}
//
// With `verified` (a note on what was run and how it went) the agent finishes a small flow's
// verify step itself, when the project keeps stage.small_self_verify on; without it the gate is
// evaluated as before.
func (s *Server) handleStageDone(c *rux.Context) {
	svc, ok := s.stageReady(c)
	if !ok {
		return
	}
	if !s.stageJobItem(c, c.Param("id")) {
		return
	}
	var body stageDoneReq
	if c.Req.ContentLength != 0 {
		if err := c.BindJSON(&body); err != nil {
			writeError(c, http.StatusBadRequest, "invalid request body", err.Error())
			return
		}
	}
	if s.leaderFinishRefused(c, svc, c.Param("id")) {
		return
	}
	var res stage.Result
	var err error
	if strings.TrimSpace(body.Verified) != "" {
		res, err = svc.DoneIf(c.Param("id"), strings.TrimSpace(body.Verified), s.stageBy(c), body.Expect)
	} else {
		res, err = svc.DoneIf(c.Param("id"), "", s.stageBy(c), body.Expect)
	}
	if err != nil {
		s.writeStageError(c, err, "stage done")
		return
	}
	c.JSON(http.StatusOK, res)
}

type stageReasonReq struct {
	Reason string `json:"reason"`
	// Expect is the fingerprint the caller's view had (a card's, the flow bar's); see
	// stage.Fingerprint. Empty = no condition.
	Expect string `json:"expect,omitempty"`
}

// stageDoneReq is the body of `stage done`: only the self verification note is optional.
type stageDoneReq struct {
	// Verified is the agent's own report of the verification it ran (what, and how it went):
	// with it a small flow's verify step passes without a workflow run.
	Verified string `json:"verified"`
	// Expect: see stageReasonReq.
	Expect string `json:"expect,omitempty"`
}

// POST /v1/work-items/{id}/stage/back {reason}
func (s *Server) handleStageBack(c *rux.Context) {
	svc, ok := s.stageReady(c)
	if !ok {
		return
	}
	if !s.stageJobItem(c, c.Param("id")) {
		return
	}
	var body stageReasonReq
	if err := c.BindJSON(&body); err != nil {
		writeError(c, http.StatusBadRequest, "invalid request body", err.Error())
		return
	}
	v, err := svc.BackIf(c.Param("id"), body.Reason, s.stageBy(c), body.Expect)
	if err != nil {
		s.writeStageError(c, err, "stage back")
		return
	}
	c.JSON(http.StatusOK, v)
}

// POST /v1/work-items/{id}/review-feedback
//
// Sends the current review round's unresolved annotations to whoever carries the flow on (the
// current session, else the review job) in the same summary `stage back` sends, without moving
// the flow: the step, the status and the round stay as they are. 409 when the round has no
// unresolved annotation. Permissions follow stage back.
func (s *Server) handleStageFeedback(c *rux.Context) {
	svc, ok := s.stageReady(c)
	if !ok {
		return
	}
	if !s.stageJobItem(c, c.Param("id")) {
		return
	}
	res, err := svc.SendFeedback(c.Param("id"), s.stageBy(c))
	if err != nil {
		if errors.Is(err, stage.ErrNoFeedback) {
			writeError(c, http.StatusConflict, "send review annotations failed", err.Error())
			return
		}
		writeStageError(c, err, "send review annotations")
		return
	}
	c.JSON(http.StatusOK, res)
}

// POST /v1/work-items/{id}/stage/blocked {reason}
func (s *Server) handleStageBlocked(c *rux.Context) {
	svc, ok := s.stageReady(c)
	if !ok {
		return
	}
	if !s.stageJobItem(c, c.Param("id")) {
		return
	}
	var body stageReasonReq
	if err := c.BindJSON(&body); err != nil {
		writeError(c, http.StatusBadRequest, "invalid request body", err.Error())
		return
	}
	v, err := svc.Blocked(c.Param("id"), body.Reason, s.stageBy(c))
	if err != nil {
		writeStageError(c, err, "stage blocked")
		return
	}
	c.JSON(http.StatusOK, v)
}

// POST /v1/work-items/{id}/stage/drop {reason?}
func (s *Server) handleStageDrop(c *rux.Context) {
	svc, ok := s.stageReady(c)
	if !ok {
		return
	}
	var body stageReasonReq
	if c.Req.ContentLength != 0 {
		if err := c.BindJSON(&body); err != nil {
			writeError(c, http.StatusBadRequest, "invalid request body", err.Error())
			return
		}
	}
	v, err := svc.DropIf(c.Param("id"), body.Reason, s.stageBy(c), body.Expect)
	if err != nil {
		s.writeStageError(c, err, "stage drop")
		return
	}
	c.JSON(http.StatusOK, v)
}

// POST /v1/work-items/{id}/stage/approve
//
// A person's approval of the current step: it passes the review gate and waives a gate this
// server cannot judge. Only a person's own credential is accepted.
func (s *Server) handleStageApprove(c *rux.Context) {
	svc, ok := s.stageReady(c)
	if !ok {
		return
	}
	if !s.personOnlyStageAction(c, "approve") {
		return
	}
	var body stageReasonReq
	if c.Req.ContentLength != 0 {
		if err := c.BindJSON(&body); err != nil {
			writeError(c, http.StatusBadRequest, "invalid request body", err.Error())
			return
		}
	}
	res, err := svc.ApproveIf(c.Param("id"), workBy(c), body.Expect)
	if err != nil {
		s.writeStageError(c, err, "stage approve")
		return
	}
	c.JSON(http.StatusOK, res)
}

// POST /v1/work-items/{id}/stage/finish {reason?}
//
// A person ends the flow where it stands, without evaluating the step's gate: the usual case is
// an issue that was closed while the flow was still in the middle (the orphan 「等我」 card's
// "finish now"). The journal keeps the step and the reason. Same caller rule as approve.
func (s *Server) handleStageFinish(c *rux.Context) {
	svc, ok := s.stageReady(c)
	if !ok {
		return
	}
	if !s.personOnlyStageAction(c, "finish") {
		return
	}
	var body stageReasonReq
	if c.Req.ContentLength != 0 {
		if err := c.BindJSON(&body); err != nil {
			writeError(c, http.StatusBadRequest, "invalid request body", err.Error())
			return
		}
	}
	v, err := svc.FinishIf(c.Param("id"), body.Reason, workBy(c), body.Expect)
	if err != nil {
		s.writeStageError(c, err, "stage finish")
		return
	}
	c.JSON(http.StatusOK, v)
}

// personOnlyStageAction applies the caller rule of the flow actions only a person may take: an
// agent can neither approve its own flow nor finish it. The credential must be a person's and the
// request must not name a registered live session (the CLI inside a session sends the user's
// token plus X-Gofer-Session-Id — that caller is the agent, not the person).
func (s *Server) personOnlyStageAction(c *rux.Context, verb string) bool {
	if callerKindFromCtx(c) != callerKindUser {
		writeError(c, http.StatusForbidden, verb+" not permitted for this caller", "only a person's credential can "+verb+" a stage")
		return false
	}
	if !s.callerIsPerson(c) {
		writeError(c, http.StatusForbidden, verb+" not permitted for this caller", "a session cannot "+verb+" its own stage: a person does it from the web console or outside the session")
		return false
	}
	return true
}

// callerIsPerson is the identity rule finish / approve / drop-by-hand share, without writing an
// answer: a user credential (not a job's, not a worker's) that does not name a registered live
// session.
func (s *Server) callerIsPerson(c *rux.Context) bool {
	return callerKindFromCtx(c) == callerKindUser && s.seatWriter(c) == jobstore.SeatByUser
}

// settleFlowWithItem ends the work item's flow in progress when a person has just marked the
// item done (the flow is finished) or dropped (the flow is dropped), by the same service paths
// as `stage finish` / `stage drop`. A session's or a job's status write leaves the flow alone:
// only a person ends a flow. A failure is logged — the item's own status write already stands.
func (s *Server) settleFlowWithItem(c *rux.Context, id, status string) {
	status = strings.TrimSpace(status)
	if status != jobstore.WorkDone && status != jobstore.WorkDropped {
		return
	}
	if !s.callerIsPerson(c) {
		return
	}
	svc := s.stages()
	if svc == nil {
		return
	}
	ws, found, err := s.work.Store().GetWorkStage(id)
	if err != nil || !found || !ws.Open() {
		return
	}
	item, _, _ := s.work.Store().GetWorkItem(id)
	lang := s.textLanguage(item.ProjectKey)
	if status == jobstore.WorkDone {
		_, err = svc.Finish(id, i18n.T(lang, "work.journal.flow_finish_reason"), workBy(c))
	} else {
		_, err = svc.Drop(id, i18n.T(lang, "work.journal.flow_drop_reason"), workBy(c))
	}
	if err != nil {
		slog.Warn("stage.settle_with_item_failed", "event", "stage.settle_with_item_failed", "id", id, "status", status, "err", err)
	}
}

// withLinkRoles fills the role of each link (the plain link listing does not carry it).
func (s *Server) withLinkRoles(id string, links []jobstore.WorkLink) []jobstore.WorkLink {
	roles, err := s.work.Store().ListWorkLinksRole(id, "")
	if err != nil {
		return links
	}
	byKey := make(map[string]string, len(roles))
	for _, r := range roles {
		if r.Role != "" {
			byKey[r.Kind+"\x00"+r.Ref] = r.Role
		}
	}
	for i := range links {
		links[i].Role = byKey[links[i].Kind+"\x00"+links[i].Ref]
	}
	return links
}

// leaderFinishRefused answers 403 when the caller is the session / job sitting in a team's
// leader seat and `done` would move the flow to its final step: only a person completes a work
// item (plan 2026-11-26-team-plan.md §2.4). Leader identity is the server's (the seat table);
// any other caller, and every earlier step, passes untouched.
func (s *Server) leaderFinishRefused(c *rux.Context, svc *stage.Service, workItemID string) bool {
	p := s.leaderProtocol()
	if p == nil {
		return false
	}
	origin, ok := s.leaderOrigin(c)
	if !ok {
		return false
	}
	if _, isLeader, err := p.IsLeader(origin); err != nil || !isLeader {
		return false
	}
	next, err := svc.NextStep(workItemID)
	if err != nil || next != stage.StepDone {
		return false
	}
	writeError(c, http.StatusForbidden, "stage done refused",
		"the team leader cannot finish a work item: only a person completes it. Tell the person the work is ready for the last step")
	return true
}
