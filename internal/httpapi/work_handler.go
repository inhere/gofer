package httpapi

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gookit/rux/v2"

	"github.com/inhere/gofer/internal/authz"
	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/job"
	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/sessionrelay"
	"github.com/inhere/gofer/internal/work"
)

// Work items (W1, design 2026-10-05): REST face of the work service. Handlers only
// bind/validate and translate errors; the rules live in internal/work and jobstore.

// Work returns the work-item service (nil without a job store); serve starts its
// background loop and feeds it config.
func (s *Server) Work() *work.Service { return s.work }

// workJobProbe adapts job.Service to the work service's linked-job lookup.
type workJobProbe struct{ jobs *job.Service }

func (p workJobProbe) JobStates(ids []string) map[string]work.JobState {
	out := make(map[string]work.JobState, len(ids))
	pending := map[string]bool{}
	if inter, err := p.jobs.ListPendingInteractions(); err == nil {
		for _, it := range inter {
			pending[it.JobID] = true
		}
	}
	for _, id := range ids {
		st := work.JobState{PendingInteraction: pending[id]}
		if r, ok := p.jobs.Get(id); ok {
			st.Status, st.PlanID = r.Status, r.PlanID
		}
		out[id] = st
	}
	return out
}

func (s *Server) workReady(c *rux.Context) bool {
	if s.work == nil {
		writeError(c, http.StatusServiceUnavailable, "work items unavailable", "no job store wired on this server")
		return false
	}
	return true
}

// workBy names the journal author for a request: a person (`human:<caller>`), or the job
// whose credential made it.
func workBy(c *rux.Context) string {
	if jc, ok := jobCallerFromCtx(c); ok {
		if jc.isSteward() {
			return work.StewardBy(jc.Agent)
		}
		return "job:" + jc.JobID
	}
	if id := callerFromCtx(c); id != "" {
		return "human:" + id
	}
	return "human"
}

// workNotAWorker refuses worker transport tokens: a work item is a person's record.
func workNotAWorker(c *rux.Context) bool {
	if callerKindFromCtx(c) == callerKindWorker {
		writeError(c, http.StatusForbidden, "work items not permitted for this caller",
			"worker tokens are a transport credential and cannot read or write work items")
		return false
	}
	return true
}

func writeWorkError(c *rux.Context, err error, what string) {
	switch {
	case errors.Is(err, jobstore.ErrWorkItemNotFound):
		writeError(c, http.StatusNotFound, what+" failed", err.Error())
	case errors.Is(err, jobstore.ErrWorkItemConflict):
		writeError(c, http.StatusConflict, what+" failed", err.Error())
	case errors.Is(err, jobstore.ErrWorkInvalid), errors.Is(err, work.ErrEmptyReport):
		writeError(c, http.StatusBadRequest, what+" failed", err.Error())
	default:
		writeError(c, http.StatusInternalServerError, what+" failed", err.Error())
	}
}

// GET /v1/work-items
func (s *Server) handleListWorkItems(c *rux.Context) {
	if !s.workReady(c) || !workNotAWorker(c) {
		return
	}
	o := jobstore.WorkListOpts{
		Project: c.Query("project"), Workspace: c.Query("workspace"), SessionID: c.Query("session"),
		Query: c.Query("q"), IncludeClosed: queryBool(c, "closed"), IncludeMerged: queryBool(c, "merged"),
		Due: queryBool(c, "due"),
	}
	if raw := strings.TrimSpace(c.Query("status")); raw != "" {
		for _, st := range strings.Split(raw, ",") {
			if st = strings.TrimSpace(st); st != "" {
				o.Statuses = append(o.Statuses, st)
			}
		}
	}
	if raw := c.Query("unsorted"); raw != "" {
		v := queryBool(c, "unsorted")
		o.Unsorted = &v
	}
	if raw := c.Query("limit"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			o.Limit = n
		}
	}
	items, err := s.work.ListIn(s.requestLang(c), o)
	if err != nil {
		writeWorkError(c, err, "list work items")
		return
	}
	items = scopeRows(s, c, items, func(it work.ItemView) string { return it.ProjectKey })
	s.fixWorkRunners(items)
	sum, err := s.work.Summarize()
	if err != nil {
		writeWorkError(c, err, "list work items")
		return
	}
	c.JSON(http.StatusOK, map[string]any{"items": items, "summary": sum})
}

// fixWorkRunners shows the same runner spelling the Sessions page does (G043).
func (s *Server) fixWorkRunners(items []work.ItemView) {
	for i := range items {
		for j := range items[i].Sessions {
			items[i].Sessions[j].Runner = s.resolveRunnerName(items[i].Sessions[j].Runner)
		}
	}
}

type workCreateReq struct {
	Title      string   `json:"title"`
	Goal       string   `json:"goal"`
	Status     string   `json:"status"`
	ProjectKey string   `json:"project_key"`
	Workspace  string   `json:"workspace"`
	NextStep   string   `json:"next_step"`
	Priority   int      `json:"priority"`
	SessionIDs []string `json:"session_ids"`
}

// POST /v1/work-items
func (s *Server) handleCreateWorkItem(c *rux.Context) {
	if !s.workReady(c) || !workNotAWorker(c) {
		return
	}
	var body workCreateReq
	if err := c.BindJSON(&body); err != nil {
		writeError(c, http.StatusBadRequest, "invalid request body", err.Error())
		return
	}
	if !s.requireProjectScope(c, body.ProjectKey) {
		return
	}
	if !s.requireResourceScopes(c, "session", body.SessionIDs) {
		return
	}
	w, err := s.work.Store().CreateWorkItem(jobstore.WorkItemInput{
		Title: body.Title, Goal: body.Goal, Status: body.Status, ProjectKey: body.ProjectKey, Workspace: body.Workspace,
		NextStep: body.NextStep, Priority: body.Priority, SessionIDs: body.SessionIDs, Source: jobstore.WorkOriginHuman,
		By: workBy(c),
	})
	if err != nil {
		writeWorkError(c, err, "create work item")
		return
	}
	s.work.SyncItem(w.ID)
	s.respondWorkDetail(c, w.ID, http.StatusOK)
}

type workCaptureReq struct {
	Text      string `json:"text"`
	Kind      string `json:"kind"`
	Project   string `json:"project"`
	Workspace string `json:"workspace"`
}

// POST /v1/work-items/capture {text, kind?, project?, workspace?}: the capture box's quick
// record. The item is `captured` with status_source human; kind is idea|issue|request|note
// (empty = note). The source session is the request's X-Gofer-Session-Id header, the
// source job the credential's job (a job credential may capture; a worker token may not).
func (s *Server) handleCaptureWorkItem(c *rux.Context) {
	if !s.workReady(c) || !workNotAWorker(c) {
		return
	}
	var body workCaptureReq
	if err := c.BindJSON(&body); err != nil {
		writeError(c, http.StatusBadRequest, "invalid request body", err.Error())
		return
	}
	if !s.requireProjectScope(c, body.Project) {
		return
	}
	in := work.CaptureInput{
		Text: body.Text, Kind: body.Kind, Project: body.Project, Workspace: body.Workspace,
		SourceSession: requestSessionID(c), By: workBy(c),
	}
	if jc, ok := jobCallerFromCtx(c); ok {
		in.SourceJob = jc.JobID
	}
	w, err := s.work.Capture(in)
	if err != nil {
		writeWorkError(c, err, "capture work item")
		return
	}
	s.respondWorkDetail(c, w.ID, http.StatusOK)
}

// GET /v1/work-items/{id}/dispatch-targets — the top candidate sessions to hand the item
// to, with why each matched (inferred-topic hits are marked). Others' sessions are
// filtered out by session.read.others BEFORE ranking. A job credential and a worker token
// are refused. An item that is not captured is allowed too.
func (s *Server) handleWorkDispatchTargets(c *rux.Context) {
	if !s.workReady(c) || !workNotAWorker(c) {
		return
	}
	if callerKindFromCtx(c) == callerKindJob {
		writeError(c, http.StatusForbidden, "dispatch targets not permitted for this caller",
			"a job credential may not ask where to hand a work item")
		return
	}
	if !s.relayReady(c) {
		return
	}
	q, err := s.work.TargetQuery(c.Param("id"))
	if err != nil {
		writeWorkError(c, err, "dispatch targets")
		return
	}
	all := s.mayListAllSessions(c)
	caller := callerFromCtx(c)
	res, err := s.relay.Suggest(sessionrelay.SuggestQuery{
		Text: q.Text, Project: q.Project, Limit: sessionrelay.DefaultSuggestLimit,
		Visible: func(a jobstore.AgentSession) bool { return all || a.CallerID == caller },
		Roots:   s.projectRoots,
	})
	if err != nil {
		writeError(c, relayStatus(err), "dispatch targets failed", err.Error())
		return
	}
	out := make([]sessionFindView, 0, len(res))
	seats := s.seatsOfSessions(suggestedSessions(res))
	lang := s.requestLang(c)
	for _, r := range res {
		out = append(out, sessionFindView{sessionView: s.toSessionViewIn(lang, r.Session, seats), Hits: r.Hits, MaybeOffline: r.MaybeOffline})
	}
	c.JSON(http.StatusOK, map[string]any{"targets": out})
}

// suggestedSessions is the session of every dispatch-target suggestion, for the batched seat
// lookup.
func suggestedSessions(res []sessionrelay.SuggestResult) []jobstore.AgentSession {
	out := make([]jobstore.AgentSession, 0, len(res))
	for _, r := range res {
		out = append(out, r.Session)
	}
	return out
}

func (s *Server) respondWorkDetail(c *rux.Context, id string, status int) {
	d, err := s.work.DetailIn(s.requestLang(c), id, 200)
	if err != nil {
		writeWorkError(c, err, "get work item")
		return
	}
	for i := range d.Sessions {
		d.Sessions[i].Runner = s.resolveRunnerName(d.Sessions[i].Runner)
	}
	c.JSON(status, d)
}

// GET /v1/work-items/{id}
func (s *Server) handleGetWorkItem(c *rux.Context) {
	if !s.workReady(c) || !workNotAWorker(c) {
		return
	}
	s.respondWorkDetail(c, c.Param("id"), http.StatusOK)
}

type workPatchReq struct {
	Rev          int64   `json:"rev"`
	Title        *string `json:"title"`
	Goal         *string `json:"goal"`
	Status       *string `json:"status"`
	StatusSource *string `json:"status_source"`
	BlockerKind  *string `json:"blocker_kind"`
	BlockerText  *string `json:"blocker_text"`
	NextStep     *string `json:"next_step"`
	Summary      *string `json:"summary"`
	ProjectKey   *string `json:"project_key"`
	Workspace    *string `json:"workspace"`
	Priority     *int    `json:"priority"`
	ParkUntil    *int64  `json:"park_until"`
	ParkNote     *string `json:"park_note"`
	RemindAt     *int64  `json:"remind_at"`
	Unsorted     *bool   `json:"unsorted"`
}

// PATCH /v1/work-items/{id}
func (s *Server) handlePatchWorkItem(c *rux.Context) {
	if !s.workReady(c) || !workNotAWorker(c) {
		return
	}
	var body workPatchReq
	if err := c.BindJSON(&body); err != nil {
		writeError(c, http.StatusBadRequest, "invalid request body", err.Error())
		return
	}
	if body.ProjectKey != nil && *body.ProjectKey != "" && !s.requireProjectScope(c, *body.ProjectKey) {
		return
	}
	// `status_source` is not a free knob: a person can only hand the status BACK to
	// the automatic mapping ("auto"); `human` is implied by setting a status.
	if body.StatusSource != nil && *body.StatusSource != jobstore.WorkSourceAuto {
		writeError(c, http.StatusBadRequest, "invalid status_source", `only "auto" may be requested; setting a status makes it the human's`)
		return
	}
	id := c.Param("id")
	patch := jobstore.WorkItemPatch{
		Title: body.Title, Goal: body.Goal, Status: body.Status, StatusSource: body.StatusSource,
		BlockerKind: body.BlockerKind, BlockerText: body.BlockerText, NextStep: body.NextStep, Summary: body.Summary,
		ProjectKey: body.ProjectKey, Workspace: body.Workspace, Priority: body.Priority, ParkUntil: body.ParkUntil,
		ParkNote: body.ParkNote, RemindAt: body.RemindAt, Unsorted: body.Unsorted,
	}
	// Capture-box items: a job credential (steward included) cannot change one at all;
	// a person moving one out of captured is archiving it (design 2026-10-16 §3).
	archived := false
	if cur, found, gerr := s.work.Store().GetWorkItem(id); gerr == nil && found && cur.Status == jobstore.WorkCaptured {
		if _, isJob := jobCallerFromCtx(c); isJob {
			writeError(c, http.StatusForbidden, "captured work item is read-only for job credentials",
				"an item in the capture box can only be changed by a person through the capture box")
			return
		}
		if patch.Status != nil && strings.TrimSpace(*patch.Status) != jobstore.WorkCaptured {
			patch.FromCapture = true
			archived = true
		}
	}
	if jc, ok := jobCallerFromCtx(c); ok && jc.isSteward() {
		s.stewardPatchWorkItem(c, id, patch, body.Rev)
		return
	}
	_, err := s.work.Update(id, patch, body.Rev, workBy(c))
	if err != nil {
		if errors.Is(err, jobstore.ErrWorkItemConflict) {
			if d, derr := s.work.Detail(id, 200); derr == nil {
				c.JSON(http.StatusConflict, map[string]any{"error": "update work item failed", "detail": err.Error(), "current": d})
				return
			}
		}
		writeWorkError(c, err, "update work item")
		return
	}
	if body.Status != nil && !archived {
		s.settleFlowWithItem(c, id, *body.Status)
	}
	if archived {
		item, _, _ := s.work.Store().GetWorkItem(id)
		if _, jerr := s.work.Store().AppendWorkJournal(id, jobstore.WorkJournalNote, i18n.T(s.textLanguage(item.ProjectKey), "work.journal.archived_from_capture", "status", strings.TrimSpace(*patch.Status)), workBy(c)); jerr != nil {
			slog.Warn("work.journal_failed", "event", "work.journal_failed", "id", id, "err", jerr)
		}
	}
	s.respondWorkDetail(c, id, http.StatusOK)
}

// GET /v1/work-items/{id}/journal
func (s *Server) handleListWorkJournal(c *rux.Context) {
	if !s.workReady(c) || !workNotAWorker(c) {
		return
	}
	if _, ok, err := s.work.Store().GetWorkItem(c.Param("id")); err != nil {
		writeWorkError(c, err, "list work journal")
		return
	} else if !ok {
		writeWorkError(c, jobstore.ErrWorkItemNotFound, "list work journal")
		return
	}
	limit, _ := strconv.Atoi(c.Query("limit"))
	before, _ := strconv.ParseInt(c.Query("before"), 10, 64)
	level := strings.TrimSpace(c.Query("level"))
	if level != "" && !jobstore.ValidWorkLevel(level) {
		writeError(c, http.StatusBadRequest, "invalid level", "level must be milestone or detail")
		return
	}
	j, err := s.work.Store().ListWorkJournalLevel(c.Param("id"), limit, before, level)
	if err != nil {
		writeWorkError(c, err, "list work journal")
		return
	}
	c.JSON(http.StatusOK, map[string]any{"journal": j})
}

// POST /v1/work-items/{id}/journal — a person's note.
func (s *Server) handleAddWorkJournal(c *rux.Context) {
	if !s.workReady(c) || !workNotAWorker(c) {
		return
	}
	var body struct {
		Text string `json:"text"`
		// Level is optional (WORK-06): milestone | detail; empty = a person's note is a
		// milestone, the steward's a detail.
		Level string `json:"level"`
	}
	if err := c.BindJSON(&body); err != nil {
		writeError(c, http.StatusBadRequest, "invalid request body", err.Error())
		return
	}
	body.Level = strings.TrimSpace(body.Level)
	if body.Level != "" && !jobstore.ValidWorkLevel(body.Level) {
		writeError(c, http.StatusBadRequest, "invalid level", "level must be milestone or detail")
		return
	}
	kind := jobstore.WorkJournalNote
	if jc, ok := jobCallerFromCtx(c); ok && jc.isSteward() {
		kind = jobstore.WorkJournalSteward
	}
	e, err := s.work.Store().AppendWorkJournalLevel(c.Param("id"), kind, body.Text, workBy(c), body.Level)
	if err != nil {
		writeWorkError(c, err, "add work note")
		return
	}
	c.JSON(http.StatusOK, e)
}

// GET /v1/work-items/{id}/sessions
func (s *Server) handleListWorkSessions(c *rux.Context) {
	if !s.workReady(c) || !workNotAWorker(c) {
		return
	}
	d, err := s.work.Detail(c.Param("id"), 1)
	if err != nil {
		writeWorkError(c, err, "list work sessions")
		return
	}
	for i := range d.Sessions {
		d.Sessions[i].Runner = s.resolveRunnerName(d.Sessions[i].Runner)
	}
	c.JSON(http.StatusOK, map[string]any{"sessions": d.Sessions})
}

// POST /v1/work-items/{id}/sessions {session_id}
func (s *Server) handleAttachWorkSession(c *rux.Context) {
	if !s.workReady(c) || !workNotAWorker(c) {
		return
	}
	var body struct {
		SessionID string `json:"session_id"`
	}
	if err := c.BindJSON(&body); err != nil {
		writeError(c, http.StatusBadRequest, "invalid request body", err.Error())
		return
	}
	sid := strings.TrimSpace(body.SessionID)
	if !s.requireResourceScope(c, "session", sid) {
		return
	}
	// A session is a terminal relay session, or the JOB id of an ACP persistent / pty
	// session (the Sessions page's other two card kinds).
	if s.relay != nil && !s.work.IsJobSession(sid) {
		if _, err := s.relay.Session(sid); err != nil {
			writeError(c, relayStatus(err), "attach work session failed", err.Error())
			return
		}
	}
	if err := s.work.Store().AttachWorkSession(c.Param("id"), sid, workBy(c)); err != nil {
		writeWorkError(c, err, "attach work session")
		return
	}
	s.work.SyncItem(c.Param("id"))
	s.respondWorkDetail(c, c.Param("id"), http.StatusOK)
}

// DELETE /v1/work-items/{id}/sessions/{sid}
func (s *Server) handleDetachWorkSession(c *rux.Context) {
	if !s.workReady(c) || !workNotAWorker(c) {
		return
	}
	if err := s.work.Store().DetachWorkSession(c.Param("id"), c.Param("sid"), workBy(c)); err != nil {
		writeWorkError(c, err, "detach work session")
		return
	}
	s.respondWorkDetail(c, c.Param("id"), http.StatusOK)
}

// GET /v1/work-items/{id}/links
func (s *Server) handleListWorkLinks(c *rux.Context) {
	if !s.workReady(c) || !workNotAWorker(c) {
		return
	}
	if _, ok, _ := s.work.Store().GetWorkItem(c.Param("id")); !ok {
		writeWorkError(c, jobstore.ErrWorkItemNotFound, "list work links")
		return
	}
	l, err := s.work.Store().ListWorkLinks(c.Param("id"))
	if err != nil {
		writeWorkError(c, err, "list work links")
		return
	}
	c.JSON(http.StatusOK, map[string]any{"links": s.withLinkRoles(c.Param("id"), l)})
}

// POST /v1/work-items/{id}/links {kind, ref, role?}
func (s *Server) handleAddWorkLink(c *rux.Context) {
	if !s.workReady(c) || !workNotAWorker(c) {
		return
	}
	var body struct {
		Kind string `json:"kind"`
		Ref  string `json:"ref"`
		// Role qualifies a doc link (design | plan) and a job link (review).
		Role string `json:"role"`
	}
	if err := c.BindJSON(&body); err != nil {
		writeError(c, http.StatusBadRequest, "invalid request body", err.Error())
		return
	}
	if _, err := s.work.Store().AddWorkLinkRole(c.Param("id"), body.Kind, body.Ref, body.Role, workBy(c)); err != nil {
		writeWorkError(c, err, "add work link")
		return
	}
	s.work.SyncItem(c.Param("id"))
	s.respondWorkDetail(c, c.Param("id"), http.StatusOK)
}

// DELETE /v1/work-items/{id}/links?kind=&ref=
func (s *Server) handleRemoveWorkLink(c *rux.Context) {
	if !s.workReady(c) || !workNotAWorker(c) {
		return
	}
	if _, err := s.work.Store().RemoveWorkLink(c.Param("id"), c.Query("kind"), c.Query("ref"), workBy(c)); err != nil {
		writeWorkError(c, err, "remove work link")
		return
	}
	s.respondWorkDetail(c, c.Param("id"), http.StatusOK)
}

// POST /v1/work-items/{id}/to-todo {plan_id?, new_plan_title?}: turn the item into a
// plan todo (existing plan, or a new one) and record the link on the item. A second
// conversion is a 409 carrying the todo / plan it already went to.
func (s *Server) handleWorkToTodo(c *rux.Context) {
	if !s.workReady(c) || !workNotAWorker(c) {
		return
	}
	var body struct {
		PlanID       string `json:"plan_id"`
		NewPlanTitle string `json:"new_plan_title"`
	}
	if c.Req.ContentLength != 0 {
		if err := c.BindJSON(&body); err != nil {
			writeError(c, http.StatusBadRequest, "invalid request body", err.Error())
			return
		}
	}
	id := c.Param("id")
	if body.PlanID != "" && !s.requireResourceScope(c, "plan", body.PlanID) {
		return
	}
	// The route's plan.manage.others rule (InHandler(plan.manage.others, deny)): converting an
	// item INTO an existing plan is a write on that plan, so someone else's plan needs the
	// permission. A new plan (no plan_id) is the caller's own. An unknown plan keeps the
	// service's own 404.
	if body.PlanID != "" {
		if p, ok, err := s.jobs.Meta().GetPlan(body.PlanID); err != nil {
			writeError(c, http.StatusInternalServerError, "get plan failed", err.Error())
			return
		} else if ok && !s.mayManagePlan(c, p.Owner) {
			s.denyPlanAction(c, authz.PermPlanManageOthers)
			return
		}
	}
	res, err := s.work.ToTodo(id, work.ToTodoInput{PlanID: body.PlanID, NewPlanTitle: body.NewPlanTitle, By: workBy(c)})
	var dup *work.AlreadyTodoError
	switch {
	case errors.As(err, &dup):
		c.JSON(http.StatusConflict, map[string]any{
			"error": "work item already linked to a todo", "detail": dup.Error(),
			"todo_id": dup.TodoID, "plan_id": dup.PlanID,
		})
		return
	case errors.Is(err, work.ErrPlanNotFound):
		writeError(c, http.StatusNotFound, "convert to todo failed", err.Error())
		return
	case err != nil:
		writeWorkError(c, err, "convert to todo")
		return
	}
	d, err := s.work.Detail(id, 200)
	if err != nil {
		writeWorkError(c, err, "get work item")
		return
	}
	c.JSON(http.StatusOK, map[string]any{
		"todo_id": res.TodoID, "plan_id": res.PlanID, "plan_created": res.PlanCreated, "item": d,
	})
}

// POST /v1/work-items/{id}/merge {sources:[...]}
func (s *Server) handleMergeWorkItems(c *rux.Context) {
	if !s.workReady(c) || !workNotAWorker(c) {
		return
	}
	var body struct {
		Sources []string `json:"sources"`
	}
	if err := c.BindJSON(&body); err != nil {
		writeError(c, http.StatusBadRequest, "invalid request body", err.Error())
		return
	}
	if !s.requireResourceScopes(c, "work_item", body.Sources) {
		return
	}
	if _, err := s.work.Store().MergeWorkItems(c.Param("id"), body.Sources, workBy(c)); err != nil {
		writeWorkError(c, err, "merge work items")
		return
	}
	s.work.SyncItem(c.Param("id"))
	s.respondWorkDetail(c, c.Param("id"), http.StatusOK)
}

// POST /v1/work-items/{id}/split
func (s *Server) handleSplitWorkItem(c *rux.Context) {
	if !s.workReady(c) || !workNotAWorker(c) {
		return
	}
	var body struct {
		Title        string   `json:"title"`
		Goal         string   `json:"goal"`
		SessionIDs   []string `json:"session_ids"`
		KeepSessions bool     `json:"keep_sessions"`
	}
	if err := c.BindJSON(&body); err != nil {
		writeError(c, http.StatusBadRequest, "invalid request body", err.Error())
		return
	}
	if !s.requireResourceScopes(c, "session", body.SessionIDs) {
		return
	}
	src, nw, err := s.work.Store().SplitWorkItem(c.Param("id"), jobstore.SplitWorkItemInput{
		Title: body.Title, Goal: body.Goal, SessionIDs: body.SessionIDs, KeepSessions: body.KeepSessions, By: workBy(c),
	})
	if err != nil {
		writeWorkError(c, err, "split work item")
		return
	}
	s.work.SyncItem(src.ID)
	s.work.SyncItem(nw.ID)
	newDetail, err := s.work.Detail(nw.ID, 200)
	if err != nil {
		writeWorkError(c, err, "split work item")
		return
	}
	srcDetail, err := s.work.Detail(src.ID, 200)
	if err != nil {
		writeWorkError(c, err, "split work item")
		return
	}
	c.JSON(http.StatusOK, map[string]any{"source": srcDetail, "item": newDetail})
}

type workReportReq struct {
	Goal      string `json:"goal"`
	Status    string `json:"status"`
	Blocker   string `json:"blocker"`
	Next      string `json:"next"`
	Summary   string `json:"summary"`
	SessionID string `json:"session_id"`
	// RequestID is the ledger request this report answers (`work report --request`).
	RequestID string `json:"request_id"`
}

// POST /v1/work-items/{id}/report — a session's (or its job's) self-report. Open to a
// job credential: it only appends a report line and fills the descriptive fields.
func (s *Server) handleReportWorkItem(c *rux.Context) {
	if !s.workReady(c) || !workNotAWorker(c) {
		return
	}
	var body workReportReq
	if err := c.BindJSON(&body); err != nil {
		writeError(c, http.StatusBadRequest, "invalid request body", err.Error())
		return
	}
	by := workBy(c)
	if sid := strings.TrimSpace(body.SessionID); sid != "" {
		by = s.work.SessionBy(sid)
	}
	if _, err := s.work.Report(c.Param("id"), work.ReportInput{
		Goal: body.Goal, Status: body.Status, Blocker: body.Blocker, Next: body.Next, Summary: body.Summary, By: by,
		RequestID: body.RequestID,
	}); err != nil {
		writeWorkError(c, err, "report work item")
		return
	}
	s.respondWorkDetail(c, c.Param("id"), http.StatusOK)
}

type workSessionReportReq struct {
	workReportReq
	// Title names the item a session's FIRST report creates (explicit, never the prompt).
	Title string `json:"title"`
}

// POST /v1/work-items/report — `gofer work report` without an item id: the session (the body's
// session_id, else the request's X-Gofer-Session-Id) reports on its own work item, and its first
// report creates that item (201) titled by the report's own title / goal. A person's route:
// a job credential reports through POST /v1/work-items/{id}/report.
func (s *Server) handleReportBySession(c *rux.Context) {
	if !s.workReady(c) || !workNotAWorker(c) {
		return
	}
	var body workSessionReportReq
	if err := c.BindJSON(&body); err != nil {
		writeError(c, http.StatusBadRequest, "invalid request body", err.Error())
		return
	}
	sid := strings.TrimSpace(body.SessionID)
	if sid == "" {
		sid = requestSessionID(c)
	}
	if !s.requireResourceScopes(c, "session", []string{sid}) {
		return
	}
	w, created, err := s.work.ReportBySession(sid, work.SessionReportInput{
		ReportInput: work.ReportInput{
			Goal: body.Goal, Status: body.Status, Blocker: body.Blocker, Next: body.Next, Summary: body.Summary,
			By: s.work.SessionBy(sid), RequestID: body.RequestID,
		},
		Title: body.Title,
	})
	if err != nil {
		if errors.Is(err, work.ErrSessionNotFound) {
			writeError(c, http.StatusNotFound, "report work item failed", err.Error())
			return
		}
		writeWorkError(c, err, "report work item")
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	s.respondWorkDetail(c, w.ID, status)
}

// POST /v1/work-items/archive-auto[?dry_run=1] — the one-shot cleanup of the old auto-generated work
// items: archives every open item with source=auto that no person ever touched, within the
// caller's projects, and answers {archived, ids} (dry_run lists ids and archives nothing). A person only; the permission is the work
// item write rule (every person caller, like the other work writes).
func (s *Server) handleArchiveAutoWorkItems(c *rux.Context) {
	if !s.workReady(c) || !workDeleteAllowed(c) {
		return
	}
	var allow func(string) bool
	if s.ceilingActive(c) {
		allow = s.scopeFilter(c)
	}
	res, err := s.work.ArchiveAuto(callerFromCtx(c), allow, queryBool(c, "dry_run"))
	if err != nil {
		writeWorkError(c, err, "archive auto work items")
		return
	}
	c.JSON(http.StatusOK, res)
}

// workMessenger adapts the session relay to the work service's delivery seam: a session
// waiting for a reply gets the text through the relay, anything else through the
// one-shot messenger — exactly what the 传话 button does.
type workMessenger struct{ relay *sessionrelay.Service }

func (m workMessenger) SendRequest(ctx context.Context, sid, text, operator string) (string, error) {
	// operator is the caller id this request is made for: it is also the ceiling owner of the
	// delivery, so a messenger / relay job stays inside that caller's scope.
	msg, err := m.relay.SendMessage(ctx, sid, text, operator, operator)
	if err != nil {
		return "", err
	}
	if msg.Status == jobstore.SessionMessageFailed || msg.Status == jobstore.SessionMessageUndelivered {
		return "", errors.New(msg.Error)
	}
	return msg.Channel, nil
}

// POST /v1/work-items/{id}/report-request {session_id?, kind?}
func (s *Server) handleWorkReportRequest(c *rux.Context) {
	if !s.workReady(c) || !workNotAWorker(c) || !s.relayReady(c) {
		return
	}
	steward := callerIsSteward(c)
	if callerKindFromCtx(c) == callerKindJob && !steward {
		writeError(c, http.StatusForbidden, "job credential may not ask a session to report", "only a person can ask a session to report")
		return
	}
	var body struct {
		SessionID string `json:"session_id"`
		Kind      string `json:"kind"`
	}
	_ = c.BindJSON(&body)
	ctx, cancel := context.WithTimeout(c.Req.Context(), 2*time.Minute)
	defer cancel()
	// 目标为终端会话的 report-request 是「向会话说话」（design §1）：自己的会话（或无主会话）不需要权限，他人的需要 session.reply.others。
	allow := func(sid string) bool {
		owner, ok := s.terminalSessionOwner(sid)
		if !ok {
			// The ledger answers "会话记录已不存在" for an id it cannot resolve itself;
			// nobody can be shown to own it, so only the permission would answer.
			return s.can(c, authz.PermSessionReplyOthers)
		}
		return s.mayReplyToSession(c, owner)
	}
	if steward {
		// The steward speaks for the person who switched it on: every session is its to ask
		// (the request still goes through the ledger and is labelled steward(<agent>)).
		allow = func(string) bool { return true }
	}
	results, err := s.work.RequestSessions(ctx, c.Param("id"), work.RequestOpts{
		Kind: body.Kind, SessionID: strings.TrimSpace(body.SessionID), By: workBy(c),
		Allow: allow,
	})
	if err != nil {
		if errors.Is(err, work.ErrNoSession) {
			writeError(c, http.StatusConflict, "no running session", "this work item has no current session to ask")
			return
		}
		writeWorkError(c, err, "request work report")
		return
	}
	sent := false
	for _, r := range results {
		sent = sent || r.Sent
	}
	c.JSON(http.StatusOK, map[string]any{"sent": sent, "results": results})
}

// GET /v1/work-items/{id}/requests?active=1
func (s *Server) handleListWorkRequests(c *rux.Context) {
	if !s.workReady(c) || !workNotAWorker(c) {
		return
	}
	limit, _ := strconv.Atoi(c.Query("limit"))
	reqs, err := s.work.ListRequests(c.Param("id"), queryBool(c, "active"), limit)
	if err != nil {
		writeWorkError(c, err, "list work requests")
		return
	}
	c.JSON(http.StatusOK, map[string]any{"requests": reqs})
}

// GET /v1/work-items/requests?active=1 — the ledger across every item.
func (s *Server) handleListAllWorkRequests(c *rux.Context) {
	if !s.workReady(c) || !workNotAWorker(c) {
		return
	}
	limit, _ := strconv.Atoi(c.Query("limit"))
	reqs, err := s.work.ListRequests("", queryBool(c, "active"), limit)
	if err != nil {
		writeWorkError(c, err, "list work requests")
		return
	}
	reqs = scopeRowsByKind(s, c, "work_item", reqs, func(r jobstore.WorkRequest) string { return r.WorkItemID })
	c.JSON(http.StatusOK, map[string]any{"requests": reqs})
}

// GET /v1/work-items/digest — the digest as it would be sent now (no side effects).
func (s *Server) handleWorkDigestPreview(c *rux.Context) {
	if !s.workReady(c) || !workNotAWorker(c) {
		return
	}
	var d work.Digest
	var err error
	if s.ceilingActive(c) {
		// gofer-7798 第二期: the digest counts work items, so a restricted caller reads only its own.
		d, err = s.work.BuildDigestScopedIn(s.requestLang(c), time.Now(), s.scopeFilter(c))
	} else {
		d, err = s.work.BuildDigestScopedIn(s.requestLang(c), time.Now(), nil)
	}
	if err != nil {
		writeWorkError(c, err, "build work digest")
		return
	}
	c.JSON(http.StatusOK, d)
}

// POST /v1/work-items/digest — send it now to the subscribed webhooks.
func (s *Server) handleWorkDigestSend(c *rux.Context) {
	if !s.workReady(c) || !workNotAWorker(c) {
		return
	}
	if s.ceilingActive(c) {
		// The send fans the digest out to server-global webhooks, which a caller whose range is a
		// project subset may not speak for (gofer-7798 第二期, 计划决策 2).
		writeError(c, http.StatusForbidden, "work digest send denied",
			"a caller with a project ceiling cannot send the server-wide digest")
		return
	}
	d, n, err := s.work.SendDigest(time.Now())
	if err != nil {
		writeWorkError(c, err, "send work digest")
		return
	}
	c.JSON(http.StatusOK, map[string]any{"digest": d, "queued": n})
}

// workDeleteAllowed gates the destructive routes: a person (user / admin caller) only.
// Job credentials (member / leader / steward) are already refused by the SEC-01 tables in
// jobcredential.go before this runs; the explicit kind check here is the second lock, so
// opening a route there by mistake still cannot let a non-person delete work items.
func workDeleteAllowed(c *rux.Context) bool {
	if callerKindFromCtx(c) == callerKindJob {
		writeError(c, http.StatusForbidden, "work item deletion denied", "only a person may delete work items")
		return false
	}
	return workNotAWorker(c)
}

// DELETE /v1/work-items/{id}
func (s *Server) handleDeleteWorkItem(c *rux.Context) {
	if !s.workReady(c) || !workDeleteAllowed(c) {
		return
	}
	id := c.Param("id")
	if err := s.work.Store().DeleteWorkItem(id, callerFromCtx(c)); err != nil {
		writeWorkError(c, err, "delete work item")
		return
	}
	c.JSON(http.StatusOK, map[string]any{"id": id, "deleted": true})
}

// POST /v1/work-items/delete  body {ids:[], status?: "dropped"|"done"}
func (s *Server) handleDeleteWorkItems(c *rux.Context) {
	if !s.workReady(c) || !workDeleteAllowed(c) {
		return
	}
	var body struct {
		IDs    []string `json:"ids"`
		Status string   `json:"status"`
	}
	if err := c.BindJSON(&body); err != nil {
		writeError(c, http.StatusBadRequest, "invalid request body", err.Error())
		return
	}
	if st := strings.TrimSpace(body.Status); st != "" && !jobstore.WorkStatusFinal(st) {
		writeError(c, http.StatusBadRequest, "delete work items failed", "status must be dropped or done")
		return
	}
	// A restricted caller deletes only items it names (and that are inside its ceiling): a
	// delete by status alone would sweep every project.
	if s.ceilingActive(c) && len(body.IDs) == 0 {
		s.writeOutOfScope(c, "work_item", "")
		return
	}
	if !s.requireResourceScopes(c, "work_item", body.IDs) {
		return
	}
	res, err := s.work.Delete(body.IDs, body.Status, callerFromCtx(c))
	if err != nil {
		writeWorkError(c, err, "delete work items")
		return
	}
	c.JSON(http.StatusOK, res)
}
