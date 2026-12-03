package job

import "log/slog"

// leader_wakeon.go is gofer-wxz1: the `leader.wake_on: exceptions` reading rule the wake
// hook consults (leader.go, maybeWakeLeader). The rule itself is one question — "is the
// member that just ended done with the plan, or only with its own item?" — and the answer
// decides whether a normal ending hands the chain over silently or summons a round.

// leaderHasOpenItems reports whether a plan still has work that is neither done nor
// skipped, i.e. the member that just finished was NOT the plan's last item.
//
// The judgement reuses the plan's own completion condition instead of a query of its own:
// ListTodosByPlan is the read the dispatch/advance path already uses, and todosFinished
// (planadvance.go) is exactly "every item done or skipped". A plan whose last item just
// closed therefore reads as finished here, and so does a plan with no checklist at all
// (nothing left to advance — the round's brief still has the plan's jobs to look at).
//
// An unreadable plan is treated as "has open items" = false, so a store failure cannot
// silently swallow a round nobody asked to skip: the failure is logged and the wake
// hook's remaining gates decide.
func (s *Service) leaderHasOpenItems(planID string) bool {
	todos, err := s.meta.ListTodosByPlan(planID)
	if err != nil {
		slog.Warn("leader wake: list todos", "plan_id", planID, "err", err)
		return false
	}
	return !todosFinished(todos)
}
