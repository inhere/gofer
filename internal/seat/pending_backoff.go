package seat

import (
	"log/slog"
	"sync"
	"time"

	"github.com/inhere/gofer/internal/sessionrelay"
)

// Retrying a queued text a seat still cannot take (pending.go): the nudge sweeper calls
// FlushPending every 30 seconds, so a seat that fails for the same reason every time (a
// terminal with no tmux pane, a session that has no messenger path) used to be retried — and
// logged at WARN — on every single pass. The attempts back off per seat and reason instead,
// and only the first failure of a reason and its recovery are logged at WARN; the repeats drop
// to DEBUG (gofer-o37a).

const (
	// flushRetryBase is the first retry interval: the sweeper's own cadence, so the first
	// repeat happens on the next pass.
	flushRetryBase = 30 * time.Second
	// flushRetryMax caps the doubled interval: a broken seat is still retried every 10
	// minutes, never dropped.
	flushRetryMax = 10 * time.Minute
)

// flushBackoff is how long to wait after the nth consecutive failure with one reason.
func flushBackoff(fails int) time.Duration {
	d := flushRetryBase
	for i := 1; i < fails; i++ {
		if d >= flushRetryMax {
			return flushRetryMax
		}
		d *= 2
	}
	if d > flushRetryMax {
		return flushRetryMax
	}
	return d
}

// flushRetry is one seat's retry budget: the reason its last attempt failed for, how many
// times in a row, and when the sweep may try again.
type flushRetry struct {
	reason string
	fails  int
	next   time.Time
}

// flushRetries holds the per-seat budgets. The mutex is only about the map: two sweeps may
// run at once (a test does), and neither may corrupt it.
type flushRetries struct {
	mu sync.Mutex
	m  map[string]*flushRetry
}

// flushReason is the reason code of a failed attempt, else the error text: the identity the
// backoff is keyed by.
func flushReason(err error) string {
	if r := sessionrelay.DeliverReason(err); r != "" {
		return r
	}
	return err.Error()
}

// flushDue reports whether the sweep may attempt seatID now: a seat that failed recently waits
// out its interval.
func (s *Service) flushDue(seatID string) bool {
	s.flush.mu.Lock()
	defer s.flush.mu.Unlock()
	st := s.flush.m[seatID]
	return st == nil || !s.d.Now().Before(st.next)
}

// flushRecord keeps the retry budget of seatID after one attempt. A failure starts a new
// reason (WARN, the first attempt with that reason), extends the backoff of the same one
// (DEBUG), and a success clears the budget (WARN when it recovers from a failure).
func (s *Service) flushRecord(seatID string, err error) {
	s.flush.mu.Lock()
	defer s.flush.mu.Unlock()
	st := s.flush.m[seatID]
	if err == nil {
		delete(s.flush.m, seatID)
		if st != nil {
			slog.Warn("seat pending flush recovered", "event", "seat.pending_flush_recovered",
				"seat_id", seatID, "reason", st.reason, "attempts", st.fails)
		}
		return
	}
	reason := flushReason(err)
	if st == nil || st.reason != reason {
		// A new reason (or the first failure): this is the one line worth WARN.
		st = &flushRetry{reason: reason}
		if s.flush.m == nil {
			s.flush.m = map[string]*flushRetry{}
		}
		s.flush.m[seatID] = st
	} else {
		slog.Debug("seat pending flush still failing", "event", "seat.pending_flush_retry",
			"seat_id", seatID, "reason", reason, "attempts", st.fails+1, "err", err)
	}
	st.fails++
	st.next = s.d.Now().Add(flushBackoff(st.fails))
	if st.fails == 1 {
		slog.Warn("seat pending flush", "seat_id", seatID, "reason", reason, "attempt", st.fails,
			"retry_in", flushBackoff(st.fails), "err", err)
	}
}

// flushReset drops the retry budget of a seat. The sweep is not the only report of a seat: a
// session that just came back (FlushSeatOf) or a fresh bind asks for an immediate attempt, so
// the next failure warns again instead of hiding behind an old backoff.
func (s *Service) flushReset(seatID string) {
	s.flush.mu.Lock()
	defer s.flush.mu.Unlock()
	delete(s.flush.m, seatID)
}
