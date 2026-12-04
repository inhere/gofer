package job

import (
	"log/slog"
	"strings"

	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/jobstore"
)

// AskDecisionInput is one agent / CLI / HTTP ask. Key is the agent's own question
// identifier (empty = no repeat handling); JobID is the asking job when known (the
// scope of the key is that job's todo, else the job itself).
type AskDecisionInput struct {
	PlanID      string
	Title       string
	Question    string
	OptionsJSON string
	TimeoutSec  int64
	Key         string
	JobID       string
}

// askScope names what a keyed ask is counted against: the todo of the asking job
// (so the count survives a resumed run), else the job, else the plan.
func (s *Service) askScope(in AskDecisionInput) string {
	if jobID := strings.TrimSpace(in.JobID); jobID != "" {
		if rec, ok, err := s.meta.GetJob(jobID); err == nil && ok && rec.TodoID != "" {
			return jobstore.AskScopeTodoPrefix + rec.TodoID
		}
		return "job:" + jobID
	}
	if in.PlanID != "" {
		return "plan:" + in.PlanID
	}
	return "global"
}

// AskDecision raises a decision, folding a repeat of an already asked keyed
// question into the original card. When the repeat count reaches
// jobstore.DecisionRepeatBlockThreshold the plan of the scope's todo is parked, once.
func (s *Service) AskDecision(in AskDecisionInput) (jobstore.PlanDecision, error) {
	d := jobstore.PlanDecision{
		PlanID: in.PlanID, Title: in.Title, Question: in.Question,
		OptionsJSON: in.OptionsJSON, TimeoutSec: in.TimeoutSec,
		AskKey: in.Key,
	}
	if jobstore.NormalizeAskKey(in.Key) != "" {
		d.AskScope = s.askScope(in)
	}
	repeated, err := s.meta.AskDecisionOrRepeat(&d)
	if err != nil {
		return jobstore.PlanDecision{}, err
	}
	if repeated && d.RepeatCount == jobstore.DecisionRepeatBlockThreshold {
		s.blockPlanOnRepeatedAsk(d)
	}
	return d, nil
}

// blockPlanOnRepeatedAsk parks the plan of the todo a repeated ask belongs to, notes
// the reason on the todo and records the plan.blocked event (the push). A human
// answering the decision, or `plan resume`, releases it.
func (s *Service) blockPlanOnRepeatedAsk(d jobstore.PlanDecision) {
	if !strings.HasPrefix(d.AskScope, jobstore.AskScopeTodoPrefix) {
		return
	}
	todoID := strings.TrimPrefix(d.AskScope, jobstore.AskScopeTodoPrefix)
	todo, ok, err := s.meta.GetTodo(todoID)
	if err != nil || !ok {
		return
	}
	plan, ok, err := s.meta.GetPlan(todo.PlanID)
	if err != nil || !ok {
		return
	}
	if err := s.meta.SetPlanBlocked(todo.PlanID, todoID); err != nil {
		slog.Warn("block plan on repeated ask", "plan_id", todo.PlanID, "todo_id", todoID, "err", err)
		return
	}
	what := firstRunes(strings.Join(strings.Fields(d.Question), " "), 80)
	reason := i18n.T(s.notifyLang(plan.ProjectKey), "job.todo_note.repeat_ask_blocked", "count", d.RepeatCount, "what", what)
	if _, err := s.meta.AppendTodoNote(todoID, reason); err != nil {
		slog.Warn("note repeated ask", "todo_id", todoID, "err", err)
	}
	s.RecordScopedEvent(PlanEventScope(todo.PlanID), EventPlanBlocked, plan.ProjectKey, map[string]any{
		"todo_id": todoID, "decision": d.ID, "reason": reason,
	})
}
