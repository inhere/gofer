package jobstore

import (
	"errors"
	"fmt"
)

// ErrTodoStale is the refusal of a todo write whose expected fingerprint is no longer the
// todo's: the card the person acted on is out of date.
var ErrTodoStale = errors.New("jobstore: todo changed since the card was read")

// TodoFingerprint is the opaque state mark a 「等我」 card about todo t carries and its action
// sends back as `expect`: the status, the job the todo is on and the update time (which
// every write of the row advances; a todo has no revision counter of its own).
func TodoFingerprint(t PlanTodo) string {
	return fmt.Sprintf("%s|%s|%d", t.Status, t.JobID, t.UpdatedAt)
}

// UpdateTodoStatusIf is UpdateTodoStatus that only writes while the todo still has the
// fingerprint expect (empty = no condition); otherwise nothing is written and the error is
// ErrTodoStale. The check and the write happen under the same write lock.
func (s *Store) UpdateTodoStatusIf(todoID, status string, note *string, expect string) (bool, error) {
	if expect == "" {
		return s.UpdateTodoStatus(todoID, status, note)
	}
	defer s.emit(Change{Kind: ChangePlan})
	if status != "" && !ValidTodoStatus(status) {
		return false, fmt.Errorf("jobstore: update todo %q: invalid status %q", todoID, status)
	}
	now := s.unixNow()
	var noteVal any
	if note != nil {
		noteVal = *note
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	t, ok, err := s.GetTodo(todoID)
	if err != nil || !ok {
		return false, err
	}
	if TodoFingerprint(t) != expect {
		return false, ErrTodoStale
	}
	return s.updateTodoStatusLocked(todoID, status, now, noteVal)
}
