package jobstore

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
)

// Repeated-ask handling (handoff reliability design §R5). An agent that asks the
// same question again (same ask key, same todo — or same job when the ask has no
// todo) does not get a second card: the original decision counts the repeat.
const (
	// MaxAskKeyLen caps the agent-given question key (runes).
	MaxAskKeyLen = 128
	// DecisionRepeatBlockThreshold is the repeat_count at which the owning todo's
	// plan is parked.
	DecisionRepeatBlockThreshold = 3
	// DecisionRepeatAnsweredWindowSec is how long after an answer a repeat of the
	// same key is still folded into the answered decision.
	DecisionRepeatAnsweredWindowSec = 600
	// AskScopeTodoPrefix marks a scope that is a plan todo; releaseRepeatBlock
	// only ever unblocks such scopes.
	AskScopeTodoPrefix = "todo:"
)

// askRepeatMu makes the find-or-create of a keyed ask atomic (InsertDecision takes
// the store write lock itself, so the check and the insert cannot share it).
var askRepeatMu sync.Mutex

// NormalizeAskKey trims the key, folds it onto one line and caps it.
func NormalizeAskKey(k string) string {
	k = strings.Join(strings.Fields(k), " ")
	if r := []rune(k); len(r) > MaxAskKeyLen {
		k = string(r[:MaxAskKeyLen])
	}
	return k
}

// AskDecisionOrRepeat inserts d, unless d.AskKey is set and a decision with the
// same key and AskScope is OPEN or was answered within the answered window: then
// that decision's repeat_count is incremented (and, while OPEN, its asked_at
// refreshed so the timeout restarts), d is replaced by it and repeated is true.
// Different keys are never merged.
func (s *Store) AskDecisionOrRepeat(d *PlanDecision) (repeated bool, err error) {
	d.AskKey = NormalizeAskKey(d.AskKey)
	if d.AskKey == "" {
		return false, s.InsertDecision(d)
	}
	askRepeatMu.Lock()
	defer askRepeatMu.Unlock()
	if err := s.expireDueDecisions(); err != nil {
		return false, err
	}
	now := s.unixNow()
	s.writeMu.Lock()
	cur, scanErr := scanDecision(s.db.QueryRow(selectDecisionCols+` WHERE ask_key = ? AND COALESCE(ask_scope,'') = ?
  AND (state = 'OPEN' OR (state = 'ANSWERED' AND answered_at >= ?))
  ORDER BY asked_at DESC, rowid DESC LIMIT 1`, d.AskKey, d.AskScope, now-DecisionRepeatAnsweredWindowSec))
	if scanErr != nil {
		s.writeMu.Unlock()
		if errors.Is(scanErr, sql.ErrNoRows) {
			return false, s.InsertDecision(d)
		}
		return false, fmt.Errorf("jobstore: find repeated ask %q: %w", d.AskKey, scanErr)
	}
	askedAt := cur.AskedAt
	if cur.State == DecisionOpen {
		askedAt = now
	}
	_, err = s.db.Exec(`UPDATE plan_decisions SET repeat_count = COALESCE(repeat_count,0) + 1, asked_at = ? WHERE id = ?`, askedAt, cur.ID)
	s.writeMu.Unlock()
	if err != nil {
		return false, fmt.Errorf("jobstore: count repeated ask %q: %w", cur.ID, err)
	}
	cur.RepeatCount++
	cur.AskedAt = askedAt
	*d = cur
	s.emit(Change{Kind: ChangeDecision})
	return true, nil
}

// repeatBlockScopeLocked returns the todo scope of an answered decision that had
// reached the repeat threshold ("" otherwise). Called with writeMu held.
func (s *Store) repeatBlockScopeLocked(id string) string {
	var scope string
	var n int
	if err := s.db.QueryRow(`SELECT COALESCE(ask_scope,''), COALESCE(repeat_count,0) FROM plan_decisions WHERE id = ?`, id).Scan(&scope, &n); err != nil {
		return ""
	}
	if n < DecisionRepeatBlockThreshold || !strings.HasPrefix(scope, AskScopeTodoPrefix) {
		return ""
	}
	return scope
}

// releaseRepeatBlock unparks the plan that a repeated ask blocked on the scope's
// todo: a human answering the decision is the way out. A plan blocked on some other
// todo is left alone. Must be called without writeMu held.
func (s *Store) releaseRepeatBlock(scope string) {
	if scope == "" {
		return
	}
	todoID := strings.TrimPrefix(scope, AskScopeTodoPrefix)
	todo, ok, err := s.GetTodo(todoID)
	if err != nil || !ok {
		return
	}
	plan, ok, err := s.GetPlan(todo.PlanID)
	if err != nil || !ok || plan.Status != PlanBlocked || plan.BlockedTodo != todoID {
		return
	}
	_ = s.ClearPlanBlocked(todo.PlanID)
}
