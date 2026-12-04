package httpapi

// plan_reject_todo.go is the HTTP surface of 「打回改派」 (reject-todo, design
// docs/design/2026-12-04-handoff-reliability-design.md §R1): a done or doing checklist
// item is sent back with a reason and one or more replacement items take its place in the
// chain. The rewrite rules live in job.RejectTodo / jobstore.ReviseTodo; this file binds
// the body, applies the domain's ownership and job.submit rules, and maps the service's
// errors onto the status codes a caller can act on.

import (
	"errors"
	"net/http"
	"strings"

	"github.com/gookit/rux/v2"

	"github.com/inhere/gofer/internal/authz"
	"github.com/inhere/gofer/internal/job"
	"github.com/inhere/gofer/internal/jobstore"
)

// rejectTodoReq is the POST /v1/todos/{todo_id}/reject body. note is the reason and is
// required; replaces are the items that take the sent-back item's place, in chain order —
// empty means "one copy of the item". An empty assignee / model inherits the original's.
type rejectTodoReq struct {
	Note     string         `json:"note"`
	Replaces []rejectTodoIn `json:"replaces,omitempty"`
}

// rejectTodoIn is one replacement item of rejectTodoReq (the wire form of job.TodoSpec).
type rejectTodoIn struct {
	Title    string `json:"title"`
	Assignee string `json:"assignee,omitempty"`
	Model    string `json:"model,omitempty"`
}

// handleRejectTodo is POST /v1/todos/{todo_id}/reject: send a done or doing item back and
// put its replacements in its place. The response is job.RejectTodoResult (plan_id,
// todo_id, new_ids, successors, cancelled_job), so a caller can link to what replaced what.
func (s *Server) handleRejectTodo(c *rux.Context) {
	tid := c.Param("todo_id")
	var body rejectTodoReq
	if err := c.BindJSON(&body); err != nil {
		writeError(c, http.StatusBadRequest, "invalid request body", err.Error())
		return
	}
	if strings.TrimSpace(body.Note) == "" {
		writeError(c, http.StatusBadRequest, "note required", "a todo sent back needs a reason")
		return
	}
	replaces := make([]job.TodoSpec, 0, len(body.Replaces))
	for _, r := range body.Replaces {
		if strings.TrimSpace(r.Title) == "" {
			writeError(c, http.StatusBadRequest, "title required", "every replacement item needs a title")
			return
		}
		replaces = append(replaces, job.TodoSpec{
			Title: strings.TrimSpace(r.Title), Assignee: r.Assignee, Model: r.Model,
		})
	}
	// The item's resource owner is the owner of the plan it lives in (plan.manage.others),
	// and a replacement with an assignee is dispatched right away, which is job.submit —
	// the same pair the todo PATCH asks for. Both are checked before the write, so a
	// refused request changes nothing.
	if !s.mayManageTodo(c, tid) {
		return
	}
	if !s.can(c, authz.PermJobSubmit) {
		s.denyPlanAction(c, authz.PermJobSubmit)
		return
	}
	res, err := s.jobs.RejectTodo(tid, body.Note, replaces, callerFromCtx(c))
	if err != nil {
		status := rejectTodoStatus(err)
		writeError(c, status, "reject todo failed", err.Error())
		return
	}
	c.JSON(http.StatusOK, res)
}

// rejectTodoStatus maps the service's refusals onto HTTP statuses (design §R1): what the
// caller typed is a 400, a vanished resource a 404, and a conflict with work already under
// way (or with the item's own terminal state) a 409 the caller can resolve by looking.
func rejectTodoStatus(err error) int {
	switch {
	case errors.Is(err, job.ErrRejectTodoNoteRequired),
		errors.Is(err, jobstore.ErrTodoRevisionInput):
		return http.StatusBadRequest
	case errors.Is(err, job.ErrRejectTodoNotFound),
		errors.Is(err, job.ErrPlanNotFound):
		return http.StatusNotFound
	case errors.Is(err, jobstore.ErrTodoRevisionStarted),
		errors.Is(err, jobstore.ErrTodoRevisionStatus),
		errors.Is(err, jobstore.ErrTodoRevisionTerminal),
		errors.Is(err, jobstore.ErrTodoRevisionCycle),
		errors.Is(err, job.ErrRejectTodoPlanArchived):
		return http.StatusConflict
	}
	return http.StatusInternalServerError
}

// refuseRevisionStatus answers 400 and returns true when a todo write asks for the
// `revision` state. It is written by reject-todo alone (jobstore.guardTodoStatusWrite
// refuses it too, but a 500 from the store would be the wrong answer to a caller's body).
func refuseRevisionStatus(c *rux.Context, status string) bool {
	if status != jobstore.TodoRevision {
		return false
	}
	writeError(c, http.StatusBadRequest, "invalid status",
		"revision is set by reject-todo only; a todo cannot be created or moved into it")
	return true
}
