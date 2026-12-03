package job

// plandispatch.go is PLAN-02 P2: "assign an agent to a todo and it runs".
//
// The rule is deliberately small — a todo that is BOTH `ready` and assigned, and has no
// live job, becomes a job right now — and it is evaluated at the WRITE paths (HTTP,
// MCP, CLI), never by a sweeper: the design's decision 5 is that a server restart does
// NOT re-dispatch the ready items it finds (that would surprise a human who parked an
// item on purpose, and it would run work nobody asked for at boot). Every write path
// calls MaybeDispatchTodo after it has stored what the caller sent; the explicit
// `plan dispatch` / gofer_dispatch_todo fallback calls DispatchTodo, which skips the
// status check but not the assignee/active-job ones.
//
// A dispatch is a normal Submit: the todo's fields are the request, so verify / review /
// runner / cwd / timeout / task book all behave exactly as if a human had typed them.
// The only thing this file adds to the job is provenance: Channel "plan" and the todo's
// plan linkage, which SUP-01 C then walks to its outcome.

import (
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/inhere/gofer/internal/agent"
	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/jobstore"
)

// channelPlan is the submission channel (JobRequest.Channel) a dispatched todo stamps
// on the job it starts: "a plan item did this", readable in `job show` / the web
// timeline next to cli / web / mcp.
const channelPlan = "plan"

// activeTodoScanLimit bounds the jobs consulted when asking "does this todo already
// have a live job". The runs are newest-first and the live one is always the newest,
// so a small window is enough; the bound only exists so a pathological history cannot
// turn one PATCH into a full table scan.
const activeTodoScanLimit = 20

// TodoDispatch is the outcome of one dispatch attempt. Job is nil when no job was
// created — Reason then says whether a precondition was simply not met yet (the todo
// was not ready, nobody was assigned, a job is already running) or the Submit itself
// was refused (and the same text is stored on the todo as dispatch_error).
type TodoDispatch struct {
	Todo   jobstore.PlanTodo
	Job    *JobResult
	Reason string
}

// MaybeDispatchTodo dispatches a todo that is BOTH ready and assigned and has no live
// job (PLAN-02 P2, decision 5). It is what a todo WRITE path calls after storing what
// the caller sent, so the two conditions may arrive in either order. An unknown todo id
// is ErrInvalidRequest; everything else (not ready yet, nobody assigned, a job already
// running) is a normal "nothing to do" result with Reason set and no side effect.
func (s *Service) MaybeDispatchTodo(todoID, by string) (TodoDispatch, error) {
	return s.dispatchTodo(todoID, by, false)
}

// DispatchTodo is the EXPLICIT dispatch (`plan dispatch <todo>`, gofer_dispatch_todo):
// it ignores the todo's status (a `pending` item is a legitimate target — that is the
// whole point of the fallback) but still requires an assignee and no live job, and it
// reports a missing assignee as ErrInvalidRequest rather than dispatching nothing.
func (s *Service) DispatchTodo(todoID, by string) (TodoDispatch, error) {
	return s.dispatchTodo(todoID, by, true)
}

func (s *Service) dispatchTodo(todoID, by string, explicit bool) (TodoDispatch, error) {
	todo, ok, err := s.meta.GetTodo(todoID)
	if err != nil {
		return TodoDispatch{}, err
	}
	if !ok {
		return TodoDispatch{}, fmt.Errorf("%w: unknown todo_id %q", ErrInvalidRequest, todoID)
	}
	if !explicit && todo.Status != jobstore.TodoReady {
		return TodoDispatch{Todo: todo, Reason: fmt.Sprintf("todo is %s, not ready", todo.Status)}, nil
	}
	if todo.Assignee == "" {
		if explicit {
			return TodoDispatch{Todo: todo}, fmt.Errorf(
				"%w: todo %q has no assignee; set one with --assign", ErrInvalidRequest, todoID)
		}
		return TodoDispatch{Todo: todo, Reason: "todo has no assignee"}, nil
	}
	// A live job means "someone is already on this": a failed run leaves the todo
	// `doing`, and a delivery awaiting review is still the previous run's business.
	// Re-running is a human decision — set the todo ready again once the job is over.
	if holder, ok := s.todoActiveJob(todoID); ok {
		return TodoDispatch{Todo: todo, Reason: "todo already has an active job " + holder}, nil
	}

	plan, _, err := s.meta.GetPlan(todo.PlanID)
	if err != nil {
		return TodoDispatch{}, err
	}
	if plan.SupervisorSessionID != "" && (by == "" || plan.Owner == "" || plan.Owner != by) {
		return TodoDispatch{}, fmt.Errorf("%w: plan supervisor session can only dispatch for its authenticated owner", ErrInvalidRequest)
	}
	projectKey := todoProjectKey(plan, todo)
	normalReq, reason := s.normalTodoRequest(plan, todo, by)
	if reason != "" {
		return s.todoDispatchFailed(todo, projectKey, reason), nil
	}
	req, continued := normalReq, false
	if todo.ContinueFrom != "" {
		creq, why := s.todoContinuationRequest(plan, todo, req)
		if why == "" {
			req, continued = creq, true
		} else {
			baseNote, baseBranch := s.basePredecessorBranch(todo, &req)
			normalReq = req // the ordinary request, now based on the predecessor's branch
			s.recordContinueFallback(todo, projectKey, why, baseNote, baseBranch)
		}
	}
	return s.submitTodoRequest(todo, projectKey, req, normalReq, continued)
}

// ordinaryTodoRequest builds the ordinary dispatch request of the plan item todoID from
// the store (the item and its plan), the way a normal dispatch would. It is the seam a
// failed todo continuation is taken over through (Service.rebuildTodoRequest); the
// caller identity is the failed job's, which the takeover stamps itself.
func (s *Service) ordinaryTodoRequest(todoID string) (JobRequest, error) {
	todo, ok, err := s.meta.GetTodo(todoID)
	if err != nil {
		return JobRequest{}, err
	}
	if !ok {
		return JobRequest{}, fmt.Errorf("%w: unknown todo_id %q", ErrInvalidRequest, todoID)
	}
	plan, ok, err := s.meta.GetPlan(todo.PlanID)
	if err != nil {
		return JobRequest{}, err
	}
	if !ok {
		return JobRequest{}, fmt.Errorf("%w: unknown plan_id %q", ErrInvalidRequest, todo.PlanID)
	}
	req, reason := s.normalTodoRequest(plan, todo, "")
	if reason != "" {
		return JobRequest{}, fmt.Errorf("%w: %s", ErrInvalidRequest, reason)
	}
	return req, nil
}

// todoCeilingOwners returns the EXTRA ceiling owners a todo dispatch must satisfy: the
// item's author, when it is somebody other than the caller triggering the dispatch. An
// item authored by a restricted caller therefore stays bounded even when an unrestricted
// caller starts it (design 2026-10-18, decision 8).
func todoCeilingOwners(todo jobstore.PlanTodo, by string) []string {
	if todo.AuthorCaller == "" || todo.AuthorCaller == by {
		return nil
	}
	return []string{todo.AuthorCaller}
}

// todoProjectKey is the project a todo's job runs in: the item's own, else its plan's.
func todoProjectKey(plan jobstore.Plan, todo jobstore.PlanTodo) string {
	projectKey := todo.ProjectKey
	if projectKey == "" {
		projectKey = plan.ProjectKey
	}
	return projectKey
}

// normalTodoRequest assembles the ORDINARY dispatch request of a plan item: its fields
// are the request, so verify / review / runner / cwd / timeout / task book behave as if
// a human had typed them. A non-empty reason means the item cannot be dispatched (no
// project, an exec item without --cmd) and is what is stored as its dispatch_error.
func (s *Service) normalTodoRequest(plan jobstore.Plan, todo jobstore.PlanTodo, by string) (JobRequest, string) {
	projectKey := todoProjectKey(plan, todo)
	if projectKey == "" {
		return JobRequest{}, "no project"
	}

	req := JobRequest{
		ProjectKey: projectKey,
		Agent:      todo.Assignee,
		// gofer-3db4: this request is gofer's own (a plan item the supervisor asked for
		// once), so an end-notification it cannot address is DROPPED with an event
		// instead of refusing to dispatch the item.
		NotifyDegradable: true,
		Runner:           todo.Runner,
		Cwd:              todo.Cwd,
		TimeoutSec:       todo.TimeoutSec,
		Model:            todo.Model,
		Budget:           todo.Budget,
		Title:            todo.Title,
		// gofer-3nxa.4: the item's acceptance criteria travel with its job, which
		// appends them to the prompt and shows them in review.
		Acceptance:        todo.Acceptance,
		CheckPrompt:       todo.CheckPrompt,
		CheckPromptSource: todo.CheckPromptSource,
		// gofer-3nxa.3: so is the declared change scope.
		Scope:    todo.Scope,
		ReadDirs: todo.ReadDirs,
		// gofer-11tz: and the task keywords that select and rank the tracker-prime the
		// item's job receives.
		PrimeKeywords: todo.PrimeKeywords,
		// The linkage (SUP-01 C) is what makes the item follow its job: Submit resolves
		// nothing here, it just carries the ids the terminal hooks write back.
		TodoID: todo.TodoID,
		PlanID: todo.PlanID,
		// Provenance: which interface asked for this job. CallerID is the human the
		// dispatch was triggered by (the CLI's caller, the web session's caller).
		Channel:  channelPlan,
		CallerID: by,
		// A dispatched item is bounded by whoever triggered the dispatch AND by the item's
		// own author — both ceilings must admit it (design 2026-10-18, decision 8).
		OriginCaller:       by,
		ExtraCeilingOwners: todoCeilingOwners(todo, by),
		SourceSessionID:    plan.SupervisorSessionID,
		// gofer-3db4: a plan with the notify switch on makes every job it dispatches
		// tell the supervising session that it ended. The target is named EXPLICITLY as
		// well as being the source session, because the source claim is dropped below
		// when the supervisor's terminal is on another machine (ErrSourceSessionElsewhere)
		// — the notification must survive that, it only needs an address. No supervisor
		// session = no address = no notification (the plan's own state says so; see
		// `plan show`).
		Notify:        plan.NotifyOn() && plan.SupervisorSessionID != "",
		NotifySession: notifyTargetForPlan(plan),
		Verify:        todo.Verify,
		Review:        todo.Review,
		// The task book replaces the default prompt entirely: the todo's vars plus the
		// plan/todo builtins are what it renders with (see todoTemplateBuiltins).
		Template:     todo.Template,
		TemplateVars: todo.Vars,
	}
	if todo.Runner == "" {
		// A dispatch carries no --runner flag of its own, and validate requires one: the
		// built-in local runner is what `job run` defaults to, so an item that names no
		// machine runs on the server. A todo that wants a worker says so.
		req.Runner = builtinLocalRunner
	}
	// PLAN-03: an `exec` item IS its argv — the chain's last step is typically a
	// build/test command rather than an agent turn, so the dispatcher hands the item's
	// --cmd to the exec agent and refuses an exec item that names none (an exec job
	// without a command has nothing to run, and the refusal is what tells the human
	// which item to fix instead of a job that fails on an empty argv).
	if todo.Assignee == agent.ExecAgentKey {
		if len(todo.Cmd) == 0 {
			return JobRequest{}, "exec todo needs --cmd"
		}
		req.Cmd = todo.Cmd
		req.Prompt = ""
	} else if todo.Template == "" {
		req.Prompt = defaultTodoPrompt(s.config().LanguageFor(projectKey), plan, todo)
	}
	// gofer-5xuf: a dispatched item's task book closes with what its direct predecessors
	// concluded and where their output lives (plan_handoff.go). It is added for a task book
	// too: req.Prompt is what Submit appends AFTER the rendered one, and an exec item's argv
	// is not a prompt at all.
	if todo.Assignee != agent.ExecAgentKey {
		if section := s.todoHandoffSection(s.config().LanguageFor(projectKey), todo); section != "" {
			req.Prompt = appendPromptSection(req.Prompt, section)
		}
	}
	return req, ""
}

// submitTodoRequest submits the request chosen for a todo and does the shared tail:
// the ErrSourceSessionElsewhere retry, the supervisor's job watch, the dispatched event
// and the dispatch_error bookkeeping. continued marks a continuation request: it holds
// the predecessor's continuation slot, which stays held for as long as the submit
// stands and is given back when it does not (never between the two attempts of the
// source-session retry). A continuation-class refusal (continueSubmitError) falls back
// to normalReq, submitted once, without a dispatch_error.
func (s *Service) submitTodoRequest(todo jobstore.PlanTodo, projectKey string, req, normalReq JobRequest, continued bool) (TodoDispatch, error) {
	res, req, watchSupervisor, err := s.submitPlanJob(req)
	if err != nil && continued {
		s.releaseTodoContinuation(todo)
		if continueSubmitError(err) {
			baseNote, baseBranch := s.basePredecessorBranch(todo, &normalReq)
			s.recordContinueFallback(todo, projectKey, err.Error(), baseNote, baseBranch)
			req, continued = normalReq, false
			res, req, watchSupervisor, err = s.submitPlanJob(req)
		}
	}
	if err != nil {
		if req.SourceSessionID != "" {
			return TodoDispatch{}, err
		}
		return s.todoDispatchFailed(todo, projectKey, err.Error()), nil
	}
	if watchSupervisor != "" {
		if _, werr := s.meta.AddSessionJobWatch(watchSupervisor, res.ID); werr != nil {
			slog.Warn("watch plan job for supervisor session", "session_id", watchSupervisor, "job_id", res.ID, "err", werr)
		}
	}
	s.recordEvent(res.ID, EventPlanTodoDispatched, map[string]any{
		"todo_id": todo.TodoID, "job_id": res.ID, "agent": todo.Assignee,
	})
	if continued {
		// The session was handed on: whatever an earlier attempt said about not
		// continuing is history, and the chain event names what was continued.
		if err := s.meta.SetTodoContinueNote(todo.TodoID, ""); err != nil {
			slog.Warn("clear todo continue note", "todo_id", todo.TodoID, "err", err)
		}
		s.recordEvent(res.ID, EventJobContinued, map[string]any{
			"pred_todo": todo.ContinueFrom, "pred_job": res.ResumedFrom, "chain": s.continuationChainLength(res),
		})
	}
	// The attempt succeeded: the reason the PREVIOUS one failed is history, and leaving
	// it on the item would have a human chase a problem that is already gone.
	if _, err := s.meta.SetTodoDispatchError(todo.TodoID, ""); err != nil {
		slog.Warn("clear todo dispatch error", "todo_id", todo.TodoID, "err", err)
	}
	// The submit-time linkage has already moved the item to `doing`; re-read so the
	// caller sees the state its dispatch produced.
	if fresh, ok, err := s.meta.GetTodo(todo.TodoID); err == nil && ok {
		todo = fresh
	}
	return TodoDispatch{Todo: todo, Job: &res}, nil
}

// submitPlanJob submits a plan item's request. A supervising session that is not where
// the job runs (ErrSourceSessionElsewhere) cannot be its trusted source: the request is
// then re-submitted without the claim and the session is returned as the one to watch.
// The request actually submitted is returned alongside the result.
func (s *Service) submitPlanJob(req JobRequest) (JobResult, JobRequest, string, error) {
	submit := s.Submit
	if s.submitTodo != nil {
		submit = s.submitTodo
	}
	res, err := submit(req)
	watchSupervisor := ""
	if err != nil && req.SourceSessionID != "" && errors.Is(err, ErrSourceSessionElsewhere) {
		// The supervising session (a terminal in a container, on a worker, in another
		// directory) is the plan owner's, but not where this job runs, so the job cannot
		// carry it as its trusted source. Dispatch without the claim and still tell the
		// supervisor when the job ends (the watch is what the source link was for here).
		watchSupervisor = req.SourceSessionID
		req.SourceSessionID = ""
		res, err = submit(req)
	}
	return res, req, watchSupervisor, err
}

// todoDispatchFailed records a refused dispatch: the todo KEEPS its status (a ready
// item stays ready — the next attempt, or a human fixing the reason, must not have to
// re-queue it), the reason is stored on the item where a human reads it, and the event
// goes to the PLAN's scope: there is no job to hang it on, and a plan-level subscriber
// is exactly who wants to know that nothing started.
func (s *Service) todoDispatchFailed(todo jobstore.PlanTodo, projectKey, reason string) TodoDispatch {
	if _, err := s.meta.SetTodoDispatchError(todo.TodoID, reason); err != nil {
		slog.Warn("store todo dispatch error", "todo_id", todo.TodoID, "err", err)
	}
	s.RecordScopedEvent(PlanEventScope(todo.PlanID), EventPlanTodoDispatchFailed, projectKey, map[string]any{
		"todo_id": todo.TodoID, "reason": reason,
	})
	if fresh, ok, err := s.meta.GetTodo(todo.TodoID); err == nil && ok {
		todo = fresh
	}
	return TodoDispatch{Todo: todo, Reason: reason}
}

// todoActiveJob reports the id of a job of this todo that is still live: not terminal,
// and therefore — per design §四.1 — a `needs_review` delivery whose verdict is still
// pending counts too (the previous run's work is not finished as far as the checklist
// is concerned).
func (s *Service) todoActiveJob(todoID string) (string, bool) {
	recs, err := s.meta.ListJobsByTodo(todoID, activeTodoScanLimit)
	if err != nil {
		// Failing open here would dispatch a SECOND job onto work that may be running;
		// the safe reading of "we cannot tell" is "assume it is busy".
		slog.Warn("todo dispatch: list jobs by todo", "todo_id", todoID, "err", err)
		return "", true
	}
	for _, rec := range recs {
		if !IsTerminal(rec.Status) {
			return rec.ID, true
		}
	}
	return "", false
}

// PlanEventScope is the synthetic event-scope id of a plan (`plan:<id>`), mirroring
// xfer.EventJobID: an event that belongs to no job is still recorded in the shared
// event log, and its scope is what a reader filters on.
func PlanEventScope(planID string) string { return planScopePrefix + planID }

// notifyTargetForPlan is the session a plan's dispatch notifies (gofer-3db4): its
// supervisor session, or "" when the plan has none — a plan with the notify switch on
// but no supervisor tells nobody, which `plan show` states instead of silently doing
// nothing.
func notifyTargetForPlan(plan jobstore.Plan) string {
	if !plan.NotifyOn() {
		return ""
	}
	return strings.TrimSpace(plan.SupervisorSessionID)
}

// defaultTodoPrompt is the prompt of a dispatched item that names no task book: the
// plan says WHAT the work is and why, the item says which piece of it this run owns.
// Empty sections are dropped rather than left as blank headings — a plan with no
// description must not hand the agent an empty paragraph to interpret. What the items
// this one depends on already concluded follows it (plan_handoff.go), for a task book
// too: normalTodoRequest is where both shapes are put together.
func defaultTodoPrompt(lang i18n.Lang, plan jobstore.Plan, todo jobstore.PlanTodo) string {
	var b strings.Builder
	b.WriteString("# " + plan.Title)
	if plan.Description != "" {
		b.WriteString("\n\n" + plan.Description)
	}
	b.WriteString("\n\n## " + i18n.T(lang, "job.plan.todo_heading") + "\n" + todo.Title)
	if todo.Note != "" {
		b.WriteString("\n\n" + todo.Note)
	}
	return b.String()
}
