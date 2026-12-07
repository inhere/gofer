package job

// plan_revision.go is 「打回改派」 (reject-todo): a done or doing plan item is sent back and
// new items take its place in the chain. The rewrite of the plan (new items, the original's
// move to jobstore.TodoRevision, the successors' dependencies) is ONE store transaction
// (jobstore.ReviseTodo); this file adds the rules that need the job service: the reason is
// required, a running job is cancelled, a plan that was finished is reopened, the chain moves
// on, and the new items' task book says why they exist (plan_handoff.go).

import (
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/util"
)

// EventPlanTodoRevised is recorded on the plan when an item is sent back:
// {todo_id, new, reason, by}.
const EventPlanTodoRevised = "plan.todo_revised"

var (
	// ErrRejectTodoNoteRequired: the reason for sending an item back is required.
	ErrRejectTodoNoteRequired = errors.New("a reason is required to send a todo back")
	// ErrRejectTodoNotFound: no such todo.
	ErrRejectTodoNotFound = errors.New("unknown todo")
	// ErrRejectTodoPlanArchived: the todo's plan is archived and takes no new items.
	ErrRejectTodoPlanArchived = errors.New("the plan is archived")
)

// TodoSpec is one replacement item of RejectTodo. Title is required; Assignee / Model ""
// inherit the sent-back item's. Every other dispatch field is copied from it.
type TodoSpec struct {
	Title    string
	Assignee string
	Model    string
}

// RejectTodoResult reports what RejectTodo did.
type RejectTodoResult struct {
	PlanID string `json:"plan_id"`
	TodoID string `json:"todo_id"`
	// NewIDs are the replacement items in chain order.
	NewIDs []string `json:"new_ids"`
	// Successors are the direct successors that now wait for the last replacement.
	Successors []string `json:"successors,omitempty"`
	// CancelledJob is the job cancelled because the item was doing ("" = none).
	CancelledJob string `json:"cancelled_job,omitempty"`
}

// RejectTodo sends the done or doing todo back with a reason (note, required). With no
// replaces the item is copied into one new item (title + 「（返工）」, same dispatch fields) that
// takes its place; with replaces they are chained in order, the first depending on the
// original's predecessors and the original's successors on the last. The original becomes
// jobstore.TodoRevision (terminal; its job and note stay).
//
// Refused with errors that errors.Is can tell apart: ErrRejectTodoNoteRequired,
// ErrRejectTodoNotFound, ErrRejectTodoPlanArchived, jobstore.ErrTodoRevisionTerminal (already
// sent back), jobstore.ErrTodoRevisionStatus (not done or doing),
// jobstore.ErrTodoRevisionStarted (a direct or indirect successor is already doing or
// done — the message names it; nothing is rewritten), jobstore.ErrTodoRevisionCycle and
// jobstore.ErrTodoRevisionInput (an untitled replacement).
func (s *Service) RejectTodo(todoID, note string, replaces []TodoSpec, by string) (RejectTodoResult, error) {
	note = strings.TrimSpace(note)
	if note == "" {
		return RejectTodoResult{}, ErrRejectTodoNoteRequired
	}
	orig, ok, err := s.meta.GetTodo(todoID)
	if err != nil {
		return RejectTodoResult{}, err
	}
	if !ok {
		return RejectTodoResult{}, fmt.Errorf("%w %q", ErrRejectTodoNotFound, todoID)
	}
	plan, ok, err := s.meta.GetPlan(orig.PlanID)
	if err != nil {
		return RejectTodoResult{}, err
	}
	if !ok {
		return RejectTodoResult{}, fmt.Errorf("%w: unknown plan %q", ErrPlanNotFound, orig.PlanID)
	}
	if plan.Status == jobstore.PlanArchived {
		return RejectTodoResult{}, fmt.Errorf("%w: %s", ErrRejectTodoPlanArchived, plan.PlanID)
	}

	lang := s.notifyLang(firstNonEmptyString(orig.ProjectKey, plan.ProjectKey))
	specs := replaces
	if len(specs) == 0 {
		specs = []TodoSpec{{Title: strings.TrimSpace(orig.Title) + i18n.T(lang, "job.todo_note.revise_title_suffix")}}
	}
	revNote := i18n.T(lang, "job.todo_note.revise_new", "orig", orig.TodoID, "reason", note)
	in := jobstore.ReviseTodoInput{TodoID: todoID, Reason: note}
	ids := make([]string, 0, len(specs))
	for _, sp := range specs {
		id := util.ShortID("todo-", s.nowFn())
		ids = append(ids, id)
		in.New = append(in.New, jobstore.RevisedTodo{
			TodoID: id, Title: strings.TrimSpace(sp.Title), Assignee: sp.Assignee, Model: sp.Model, Note: revNote,
		})
	}
	in.OriginalNote = i18n.T(lang, "job.todo_note.revise_original", "reason", note, "ids", strings.Join(ids, ", "))

	res, err := s.meta.ReviseTodo(in)
	if err != nil {
		return RejectTodoResult{}, err
	}
	out := RejectTodoResult{PlanID: res.PlanID, TodoID: todoID, NewIDs: res.NewIDs, Successors: res.Successors}

	// The item's job stops only after the item is out of the way: its terminal hook then finds
	// a revision (no status write, no plan block) instead of a doing item.
	if orig.Status == jobstore.TodoDoing && orig.JobID != "" {
		if err := s.Cancel(orig.JobID); err != nil && !errors.Is(err, ErrJobNotRunning) {
			slog.Warn("reject todo: cancel job", "todo_id", todoID, "job_id", orig.JobID, "err", err)
		} else if err == nil {
			out.CancelledJob = orig.JobID
		}
	}
	if plan.BlockedTodo == todoID {
		if err := s.meta.ClearPlanBlocked(plan.PlanID); err != nil {
			slog.Warn("reject todo: unblock plan", "plan_id", plan.PlanID, "todo_id", todoID, "err", err)
		}
	}
	if plan.Status == jobstore.PlanDone {
		// The plan has unfinished work again.
		if err := s.meta.SetPlanStatus(plan.PlanID, jobstore.PlanOpen, -1); err != nil {
			slog.Warn("reject todo: reopen plan", "plan_id", plan.PlanID, "err", err)
		}
	}
	s.RecordScopedEvent(PlanEventScope(plan.PlanID), EventPlanTodoRevised, plan.ProjectKey, map[string]any{
		"todo_id": todoID, "new": res.NewIDs, "reason": note, "by": by,
	})
	s.advancePlan(plan.PlanID, by)
	s.startRebuiltRoot(res.NewIDs, by)
	return out, nil
}

// startRebuiltRoot starts the chain head of a revision when the sent-back item was a ROOT
// (no predecessors): advancePlan never starts a root by itself, so without this a root item
// that was already running would silently come back as an idle pending item. Only the first
// replacement is a candidate, and only when it is assigned and may auto-start — that is
// exactly what advancePlan would require of any other item.
func (s *Service) startRebuiltRoot(newIDs []string, by string) {
	if len(newIDs) == 0 {
		return
	}
	head, ok, err := s.meta.GetTodo(newIDs[0])
	if err != nil || !ok {
		return
	}
	if len(head.After) > 0 || head.Assignee == "" || !head.Auto {
		return
	}
	changed, err := s.meta.SetTodoReadyIfPending(head.TodoID)
	if err != nil {
		slog.Warn("reject todo: queue rebuilt root", "todo_id", head.TodoID, "err", err)
		return
	}
	if !changed {
		return
	}
	if p, ok, err := s.meta.GetPlan(head.PlanID); err == nil && ok {
		s.recordPlanAdvanced(p, head)
	}
	if _, err := s.MaybeDispatchTodo(head.TodoID, by); err != nil {
		slog.Warn("reject todo: dispatch rebuilt root", "todo_id", head.TodoID, "err", err)
	}
}

// todoHandoffSection is the 「上游交接」 section of todo's task book: the upstream part
// (plan_handoff.go) plus, for an item that replaces one that was sent back, the line saying
// why it exists and where the previous version's result is.
func (s *Service) todoHandoffSection(lang i18n.Lang, todo jobstore.PlanTodo) string {
	upstream := s.todoHandoffUpstream(lang, todo)
	line := s.handoffRevisedLine(lang, todo)
	switch {
	case line == "":
		return upstream
	case upstream == "":
		return "## " + i18n.T(lang, "job.plan.handoff_heading") + "\n\n" + line
	}
	return upstream + "\n\n" + line
}

// handoffRevisedLine is 「上一版被打回：<理由>，结果见 <原 job>」, or "" for an item that
// replaces nothing.
func (s *Service) handoffRevisedLine(lang i18n.Lang, todo jobstore.PlanTodo) string {
	if s.meta == nil || todo.Revises == "" {
		return ""
	}
	jobID := ""
	if orig, ok, err := s.meta.GetTodo(todo.Revises); err == nil && ok {
		jobID = orig.JobID
	}
	if jobID == "" {
		if recs, err := s.meta.ListJobsByTodo(todo.Revises, 1); err == nil && len(recs) > 0 {
			jobID = recs[0].ID
		}
	}
	if jobID == "" {
		jobID = i18n.T(lang, "job.plan.handoff_no_record")
	}
	reason := handoffSummary(lang, todo.ReviseReason)
	if reason == "" {
		reason = i18n.T(lang, "job.plan.handoff_no_record")
	}
	return "- " + i18n.T(lang, "job.plan.handoff_revised", "reason", reason, "job", jobID)
}
