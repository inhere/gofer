package sessionrelay

// notify_retry.go makes the job-end notice (notify_job.go) survive a failed send.
//
// NotifyJobEnded already keeps the notice recoverable: the session's job WATCH is the
// durable "not told yet" record, deleted to claim the notice and put back when the
// send fails. What it did not do is try again: a failure (the messenger job timed out
// behind a server upgrade drain, the worker was briefly away) was logged once and the
// session only heard about the job when its human typed again, hours later.
//
// This file adds the missing half, bounded on purpose:
//
//   - a failed send is retried on a fixed backoff (jobEndRetryDelays, a few attempts
//     over minutes), then given up with ONE warning that names the reason;
//   - a server restart drops the timers, so the assembly calls RecoverJobEndNotices on
//     start: every watch whose job already ended and asked for a notice is re-armed;
//   - a retry never double-delivers: every attempt goes through NotifyJobEnded, whose
//     watch claim is the at-most-once rule, and an attempt is dropped when the watch is
//     gone (the Stop hook / catch-up path or an earlier attempt delivered it) or the
//     session ended.
//
// At most maxPendingJobEndNotices notices are pending at once and each owns one timer;
// CloseJobEndRetries stops them all (G051).

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/inhere/gofer/internal/jobstore"
)

// jobEndRetryDelays is the wait before each retry (the first send is immediate): about
// seven and a half minutes in total, long enough for a drain / restart / worker
// reconnect, short enough that a notice is not stale when it lands.
var jobEndRetryDelays = []time.Duration{5 * time.Second, 30 * time.Second, 2 * time.Minute, 5 * time.Minute}

const (
	// maxPendingJobEndNotices bounds the retry table (one timer each).
	maxPendingJobEndNotices = 256
	// jobEndRecoverDelay is the pause before the first re-attempt of a notice found at
	// startup (workers need a moment to reconnect); recoverStagger spaces them out.
	jobEndRecoverDelay   = 10 * time.Second
	jobEndRecoverStagger = 200 * time.Millisecond
	jobEndRecoverMax     = 60 * time.Second
	// maxRecoverWatches bounds how many watch rows one startup sweep reads.
	maxRecoverWatches = 500
)

type pendingJobEnd struct {
	notice  JobEndedNotice
	attempt int // retries already made
	timer   *time.Timer
}

// jobEndRetry is the zero-value-usable retry table of a Service.
type jobEndRetry struct {
	mu      sync.Mutex
	pending map[string]*pendingJobEnd
	closed  bool
	ctx     context.Context
	cancel  context.CancelFunc
	wg      sync.WaitGroup
	// delays overrides jobEndRetryDelays (tests); nil = the default.
	delays []time.Duration
	// recoverDelay overrides jobEndRecoverDelay (tests); 0 = the default.
	recoverDelay time.Duration
}

func jobEndKey(session, job string) string { return session + "\x00" + job }

func (r *jobEndRetry) retryDelays() []time.Duration {
	if r.delays != nil {
		return r.delays
	}
	return jobEndRetryDelays
}

// SetJobEndRetryDelays replaces the retry backoff (tests); an empty list disables retries.
func (s *Service) SetJobEndRetryDelays(delays []time.Duration, recoverDelay time.Duration) {
	s.jobEnd.mu.Lock()
	s.jobEnd.delays = append([]time.Duration{}, delays...)
	s.jobEnd.recoverDelay = recoverDelay
	s.jobEnd.mu.Unlock()
}

// NotifyJobEndedReliably sends the notice now and, when that fails, keeps trying on
// the bounded backoff. It returns an error only for a request that can never succeed
// (no target / no job id); a failed send is reported through the log, not the caller.
func (s *Service) NotifyJobEndedReliably(ctx context.Context, n JobEndedNotice) error {
	target, jobID := strings.TrimSpace(n.TargetSession), strings.TrimSpace(n.JobID)
	if target == "" || jobID == "" {
		return s.NotifyJobEnded(ctx, n) // the invalid-input error
	}
	err := s.NotifyJobEnded(ctx, n)
	if err == nil {
		return nil
	}
	s.scheduleJobEndRetry(n, 0, err)
	return nil
}

// scheduleJobEndRetry arms the next retry (attempt = retries already made) or gives
// up with a warning when the backoff is used up or the table is full.
func (s *Service) scheduleJobEndRetry(n JobEndedNotice, attempt int, cause error) {
	r := &s.jobEnd
	key := jobEndKey(n.TargetSession, n.JobID)
	delays := r.retryDelays()
	if attempt >= len(delays) {
		s.giveUpJobEnd(n, "retries exhausted", attempt, cause)
		return
	}
	s.armJobEnd(key, n, attempt, delays[attempt], cause)
}

// armJobEnd registers one timer for the notice after delay.
func (s *Service) armJobEnd(key string, n JobEndedNotice, attempt int, delay time.Duration, cause error) {
	r := &s.jobEnd
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	if _, dup := r.pending[key]; dup {
		r.mu.Unlock()
		return
	}
	if len(r.pending) >= maxPendingJobEndNotices {
		r.mu.Unlock()
		s.giveUpJobEnd(n, "retry table full", attempt, cause)
		return
	}
	if r.pending == nil {
		r.pending = make(map[string]*pendingJobEnd)
		r.ctx, r.cancel = context.WithCancel(context.Background())
	}
	p := &pendingJobEnd{notice: n, attempt: attempt}
	p.timer = time.AfterFunc(delay, func() { s.runJobEndRetry(key) })
	r.pending[key] = p
	r.mu.Unlock()
	fields := []any{"event", "sessionrelay.job_end_retry_scheduled", "session_id", n.TargetSession,
		"job_id", n.JobID, "attempt", attempt + 1, "in", delay.String()}
	if cause != nil {
		fields = append(fields, "err", cause)
	}
	slog.Info("sessionrelay: job end notification will be retried", fields...)
}

// runJobEndRetry is one timer firing: decide whether the notice is still owed, send it
// and either finish or re-arm.
func (s *Service) runJobEndRetry(key string) {
	r := &s.jobEnd
	r.mu.Lock()
	p := r.pending[key]
	if r.closed || p == nil {
		r.mu.Unlock()
		return
	}
	delete(r.pending, key)
	r.wg.Add(1)
	ctx := r.ctx
	r.mu.Unlock()
	defer r.wg.Done()

	n, attempt := p.notice, p.attempt+1
	if a, ok, err := s.store.GetAgentSession(n.TargetSession); err == nil && ok && a.State == jobstore.SessionEnded {
		s.giveUpJobEnd(n, "session ended", attempt, nil)
		return
	}
	if !s.hasJobWatch(n.TargetSession, n.JobID) {
		slog.Info("sessionrelay: job end notification no longer owed (delivered by another path)",
			"event", "sessionrelay.job_end_retry_settled", "session_id", n.TargetSession, "job_id", n.JobID)
		return
	}
	err := s.NotifyJobEnded(ctx, n)
	switch {
	case err == nil:
		if s.hasJobWatch(n.TargetSession, n.JobID) {
			slog.Info("sessionrelay: job end notification left to the parked Stop hook",
				"event", "sessionrelay.job_end_retry_settled", "session_id", n.TargetSession, "job_id", n.JobID)
			return
		}
		slog.Info("sessionrelay: job end notification delivered by retry",
			"event", "sessionrelay.job_end_retry_succeeded", "session_id", n.TargetSession,
			"job_id", n.JobID, "attempt", attempt)
	case errors.Is(err, ErrInvalidInput):
		s.giveUpJobEnd(n, "undeliverable", attempt, err)
	case ctx.Err() != nil:
		// shutting down: the watch is back in the store, the next start re-arms it
	default:
		s.scheduleJobEndRetry(n, attempt, err)
	}
}

func (s *Service) giveUpJobEnd(n JobEndedNotice, reason string, attempts int, cause error) {
	fields := []any{"event", "sessionrelay.job_end_retry_gave_up", "session_id", n.TargetSession,
		"job_id", n.JobID, "reason", reason, "attempts", attempts}
	if cause != nil {
		fields = append(fields, "err", cause)
	}
	slog.Warn("sessionrelay: job end notification given up (the Stop hook / next prompt still reports it)", fields...)
}

func (s *Service) hasJobWatch(sessionID, jobID string) bool {
	ws, err := s.store.ListSessionJobWatches(sessionID)
	if err != nil {
		return true // cannot tell: let NotifyJobEnded's own claim decide
	}
	for _, w := range ws {
		if w.JobID == jobID {
			return true
		}
	}
	return false
}

// RecoverJobEndNotices re-arms the notices a restart interrupted. resolve maps a
// (session, job) watch to its notice — false when that watch is not an owed end
// notice (the job still runs, or never asked to notify), which is the assembly's call
// because only it can read the job. Returns how many notices were armed.
func (s *Service) RecoverJobEndNotices(resolve func(sessionID, jobID string) (JobEndedNotice, bool)) int {
	watches, err := s.store.ListAllSessionJobWatches(maxRecoverWatches)
	if err != nil {
		slog.Warn("sessionrelay: job end notice recovery could not list watches", "err", err)
		return 0
	}
	base := s.jobEnd.recoverDelay
	if base <= 0 {
		base = jobEndRecoverDelay
	}
	armed := 0
	for _, w := range watches {
		n, ok := resolve(w.SessionID, w.JobID)
		if !ok {
			continue
		}
		n.TargetSession, n.JobID = w.SessionID, w.JobID
		delay := base + time.Duration(armed)*jobEndRecoverStagger
		if delay > base+jobEndRecoverMax {
			delay = base + jobEndRecoverMax
		}
		s.armJobEnd(jobEndKey(w.SessionID, w.JobID), n, 0, delay, nil)
		armed++
	}
	if armed > 0 {
		slog.Info("sessionrelay: job end notices re-armed after start",
			"event", "sessionrelay.job_end_recovered", "count", armed)
	}
	return armed
}

// CloseJobEndRetries stops every pending retry timer and waits (up to timeout) for an
// attempt already running. The watches stay in the store, so nothing is lost: the next
// start re-arms them.
func (s *Service) CloseJobEndRetries(timeout time.Duration) {
	r := &s.jobEnd
	r.mu.Lock()
	r.closed = true
	for k, p := range r.pending {
		p.timer.Stop()
		delete(r.pending, k)
	}
	if r.cancel != nil {
		r.cancel()
	}
	r.mu.Unlock()
	done := make(chan struct{})
	go func() { r.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(timeout):
	}
}
