package job

import (
	"log/slog"

	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/jobstore"
)

// selfresult_plan.go: the plan chain reads what a job said about itself. A job that ended
// done still delivers its todo unless its agent reported otherwise:
//
//   - fail: the todo stays open and the plan is blocked with the agent's reason;
//   - human / rework: the todo stays open and a 「等我」 card (today.KindTodoSelfReport)
//     carries the report until a person moves the todo (set-todo, a new run of it).
//
// pass, or no report, changes nothing. The job's own status is never touched.

// selfResultStopsTodo reports whether a self-reported decision keeps the todo of a done job
// from being completed.
func selfResultStopsTodo(decision string) bool {
	switch decision {
	case ResultFail, ResultHuman, ResultRework:
		return true
	}
	return false
}

// holdTodoForSelfResult applies a stopping self-report of a job that ended done: a line on
// the todo's note and, for fail, the block. It reports whether the todo was held.
func (s *Service) holdTodoForSelfResult(snap JobResult, todo jobstore.PlanTodo) bool {
	if !selfResultStopsTodo(snap.ResultDecision) {
		return false
	}
	lang := s.notifyLang(snap.ProjectKey)
	reason := firstRunes(snap.ResultReason, maxTodoNoteErrorRunes)
	key := map[string]string{ResultFail: "job.todo_note.self_fail", ResultHuman: "job.todo_note.self_human", ResultRework: "job.todo_note.self_rework"}[snap.ResultDecision]
	s.appendTodoNote(snap, i18n.T(lang, key, "job", snap.ID, "reason", reason))
	if snap.ResultDecision == ResultFail {
		s.blockPlanOnSelfFail(snap, todo, i18n.T(lang, "job.todo_note.plan_blocked_self_fail", "reason", reason))
	}
	return true
}

// blockPlanOnSelfFail parks the plan on the todo whose job reported failure.
func (s *Service) blockPlanOnSelfFail(snap JobResult, todo jobstore.PlanTodo, reason string) {
	plan, ok, err := s.meta.GetPlan(todo.PlanID)
	if err != nil || !ok {
		return
	}
	if plan.Status == jobstore.PlanBlocked && plan.BlockedTodo == todo.TodoID {
		return
	}
	if err := s.meta.SetPlanBlocked(todo.PlanID, todo.TodoID); err != nil {
		slog.Warn("block plan on self-reported failure", "plan_id", todo.PlanID, "todo_id", todo.TodoID, "err", err)
		return
	}
	s.RecordScopedEvent(PlanEventScope(todo.PlanID), EventPlanBlocked, plan.ProjectKey, map[string]any{
		"todo_id": todo.TodoID, "job": snap.ID, "reason": reason,
	})
}
