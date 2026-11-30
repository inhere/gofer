package thread

import (
	"fmt"
	"log/slog"
	"time"

	"github.com/inhere/gofer/internal/jobstore"
)

// A batch whose job cannot be built or submitted is retried every RetryDelay; once the
// failures reach MaxDispatchFailures in a row, or the first of them is older than
// MaxDispatchFailureAge, the batch is given up (its events turn dropped, a journal note and
// a 「等我」 card tell a person). A trigger that was deleted / disabled or an owner that lost
// its permission would otherwise be retried forever.
const (
	MaxDispatchFailures   = 5
	MaxDispatchFailureAge = 30 * time.Minute
	// maxDropNoteBytes bounds the failure reason kept on the thread.
	maxDropNoteBytes = 300
)

type failureRun struct {
	n     int
	first time.Time
}

func (s *Scheduler) clearFailures(threadID string) {
	s.mu.Lock()
	delete(s.failures, threadID)
	s.mu.Unlock()
}

// failedTooLong records one failed dispatch of the in-flight batch and, when the limit is
// reached, gives the batch up. It reports whether the batch was given up (the caller then
// neither releases nor retries it).
func (s *Scheduler) failedTooLong(th jobstore.Thread, batch int64, cause error) bool {
	now := s.now()
	s.mu.Lock()
	run := s.failures[th.ID]
	if run == nil {
		run = &failureRun{first: now}
		s.failures[th.ID] = run
	}
	run.n++
	over := run.n >= MaxDispatchFailures || now.Sub(run.first) > MaxDispatchFailureAge
	s.mu.Unlock()
	if !over {
		return false
	}
	note := cause.Error()
	if len(note) > maxDropNoteBytes {
		note = note[:maxDropNoteBytes]
	}
	n, err := s.d.Store.DropThreadBatch(th.ID, batch, now.Unix(), note)
	if err != nil {
		slog.Warn("thread: drop batch", "thread", th.ID, "batch", batch, "err", err)
		return false
	}
	s.clearFailures(th.ID)
	if n == 0 {
		return true
	}
	slog.Warn("thread: batch given up after repeated dispatch failures", "thread", th.ID, "batch", batch, "events", n, "err", cause)
	s.journal(th, "thread.journal.dropped", "n", fmt.Sprint(n), "reason", note)
	// Events that arrived since keep their turn: the thread dispatches them as usual.
	s.armRetry(th.ID)
	return true
}

// armRetry re-evaluates the thread after the retry delay (the pending events that
// came in behind a given-up batch are not lost).
func (s *Scheduler) armRetry(threadID string) { s.arm(threadID, s.d.RetryDelay) }
