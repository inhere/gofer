package thread

import (
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/job"
	"github.com/inhere/gofer/internal/jobstore"
)

// Defaults of the dispatch rules (design §5).
const (
	DefaultMergeWindowSec    = 20
	DefaultMaxDispatchPerDay = 20
	DefaultScanInterval      = 30 * time.Second
	DefaultRetryDelay        = 30 * time.Second
	// DefaultStaleClaim is how long a dispatched batch may stay without a settled carrier
	// (no ref recorded, or a session turn that never started) before it is returned to
	// pending.
	DefaultStaleClaim = 2 * time.Minute
)

// Params are the per-thread dispatch rules (T3 reads them from the trigger's `thread:`
// block). A zero MergeWindowSec / MaxDispatchPerDay means the default; a negative
// MaxDispatchPerDay means no cap, a negative MergeWindowSec no window.
type Params struct {
	MergeWindowSec    int
	CooldownSec       int
	MaxDispatchPerDay int
	// IdleCloseHours is the quiet period after which a thread turns idle (and, after the
	// same period again, closed); 0 = DefaultIdleCloseHours.
	IdleCloseHours int
}

func (p Params) window() time.Duration {
	switch {
	case p.MergeWindowSec == 0:
		return DefaultMergeWindowSec * time.Second
	case p.MergeWindowSec < 0:
		return 0
	}
	return time.Duration(p.MergeWindowSec) * time.Second
}

func (p Params) maxPerDay() int {
	switch {
	case p.MaxDispatchPerDay == 0:
		return DefaultMaxDispatchPerDay
	case p.MaxDispatchPerDay < 0:
		return 0
	}
	return p.MaxDispatchPerDay
}

// Host is the slice of the job service the scheduler drives (satisfied by *job.Service).
type Host interface {
	Submit(req job.JobRequest) (job.JobResult, error)
	Get(id string) (job.JobResult, bool)
	SaySession(id, message string) error
}

// SeatResolver names the resident session sitting in a seat. ok=false means the seat is
// vacant, unknown, archived or not an ACP seat the scheduler can talk to.
type SeatResolver interface {
	SeatSession(projectKey, seatName string) (sessionJobID string, ok bool)
}

// Timer is a stoppable pending call.
type Timer interface{ Stop() bool }

// Clock is the scheduler's time source (injected in tests).
type Clock interface {
	Now() time.Time
	AfterFunc(d time.Duration, f func()) Timer
}

type realClock struct{}

func (realClock) Now() time.Time                            { return time.Now() }
func (realClock) AfterFunc(d time.Duration, f func()) Timer { return time.AfterFunc(d, f) }

// Deps wires the scheduler to the rest of gofer.
type Deps struct {
	Store *jobstore.Store
	Host  Host
	Seats SeatResolver
	// Settings returns the dispatch rules of a thread; nil = all defaults.
	Settings func(t jobstore.Thread) Params
	// JobRequest builds the one-off job of a batch (the thread's owner is `job`, or a seat /
	// session owner that fell back). input is the already annotated text of the batch.
	// Nil means job dispatch is unavailable: such batches stay pending.
	JobRequest func(t jobstore.Thread, input string, batch int64) (job.JobRequest, error)
	// Lang picks the text language of a project; nil = auto.
	Lang func(project string) i18n.Lang
	// Clock defaults to the wall clock.
	Clock Clock
	// ScanInterval / RetryDelay / StaleClaim default to the Default* constants.
	ScanInterval time.Duration
	RetryDelay   time.Duration
	StaleClaim   time.Duration
	// Active reports whether any trigger of the deployment has a `thread:` block; while it
	// is false the job-event observer returns at once without marking a scan. Nil = always.
	Active func() bool
}

// Scheduler dispatches thread batches. Create with New, Start once, Stop before the store
// is closed (G051).
type Scheduler struct {
	d Deps

	mu     sync.Mutex
	timers map[string]Timer
	closed bool
	wg     sync.WaitGroup
	stop   chan struct{}

	// scanCh is the coalescing mark of a wanted scan (capacity 1); one resident worker
	// drains it, so event bursts never run scans side by side.
	scanCh   chan struct{}
	workerOn bool
	// scanProbe, when set (tests), is called with true / false around every worker scan.
	scanProbe func(begin bool)

	// failures counts the consecutive failed job dispatches of a thread (memory only: a
	// restart starts counting again).
	failures map[string]*failureRun
}

// New builds a scheduler; it does nothing until Start (or the first Enqueue / signal).
func New(d Deps) *Scheduler {
	if d.Clock == nil {
		d.Clock = realClock{}
	}
	if d.ScanInterval <= 0 {
		d.ScanInterval = DefaultScanInterval
	}
	if d.RetryDelay <= 0 {
		d.RetryDelay = DefaultRetryDelay
	}
	if d.StaleClaim <= 0 {
		d.StaleClaim = DefaultStaleClaim
	}
	return &Scheduler{d: d, timers: map[string]Timer{}, failures: map[string]*failureRun{}, stop: make(chan struct{}), scanCh: make(chan struct{}, 1)}
}

// Start runs one recovery scan synchronously (events pending after a restart are picked up,
// batches whose carrier already ended are settled) and then scans every ScanInterval.
func (s *Scheduler) Start() {
	s.Scan()
	if !s.begin() {
		return
	}
	go func() {
		defer s.wg.Done()
		t := time.NewTicker(s.d.ScanInterval)
		defer t.Stop()
		for {
			select {
			case <-s.stop:
				return
			case <-t.C:
				s.Scan()
			}
		}
	}()
}

// Stop stops the timers and the scan loop and waits for running dispatches. Idempotent.
func (s *Scheduler) Stop() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		s.wg.Wait()
		return
	}
	s.closed = true
	close(s.stop)
	for id, t := range s.timers {
		t.Stop()
		delete(s.timers, id)
	}
	s.mu.Unlock()
	s.wg.Wait()
}

// begin registers one unit of background work; false once the scheduler is stopped.
func (s *Scheduler) begin() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	s.wg.Add(1)
	return true
}

// Enqueue queues an event on a thread and arms its dispatch. duplicate reports an event
// already queued under the same DedupKey (nothing is queued then).
func (s *Scheduler) Enqueue(threadID string, ev jobstore.ThreadEvent) (stored jobstore.ThreadEvent, duplicate bool, err error) {
	ev.CreatedAt = s.d.Clock.Now().Unix()
	prev, known, _ := s.d.Store.GetThread(threadID)
	stored, duplicate, err = s.d.Store.AppendThreadEvent(threadID, ev)
	if err != nil || duplicate {
		return stored, duplicate, err
	}
	if known {
		s.reopen(prev)
	}
	s.TryDispatch(threadID)
	return stored, false, nil
}

// TryDispatch evaluates one thread now (window, cooldown, cap, single in flight).
func (s *Scheduler) TryDispatch(threadID string) {
	if !s.begin() {
		return
	}
	defer s.wg.Done()
	s.tryDispatch(threadID, false)
}

// JobTerminal is the job.Service.OnTerminal hook: a finished job may end an in-flight batch.
func (s *Scheduler) JobTerminal(res job.JobResult) {
	if !s.begin() {
		return
	}
	defer s.wg.Done()
	s.settleAndDispatch()
}

// JobEvent is the job.Service.AddEventObserver hook: a resident session returning to
// awaiting_input ends the turn that carried a batch. It only marks a scan and wakes the
// resident worker without blocking, as an observer runs on the recording path; events that
// arrive while a scan runs make the worker scan once more, never in parallel.
func (s *Scheduler) JobEvent(jobID, eventType string, _ map[string]any) {
	if eventType != job.EventJobAwaitingInput && eventType != job.EventJobTerminal {
		return
	}
	if s.d.Active != nil && !s.d.Active() {
		return
	}
	if !s.ensureWorker() {
		return
	}
	select {
	case s.scanCh <- struct{}{}:
	default:
	}
}

// ensureWorker starts the resident scan worker once; false once the scheduler is stopped.
func (s *Scheduler) ensureWorker() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	if !s.workerOn {
		s.workerOn = true
		s.wg.Add(1)
		go s.scanWorker()
	}
	return true
}

func (s *Scheduler) scanWorker() {
	defer s.wg.Done()
	for {
		select {
		case <-s.stop:
			return
		case <-s.scanCh:
			if s.scanProbe != nil {
				s.scanProbe(true)
			}
			s.settleAndDispatch()
			if s.scanProbe != nil {
				s.scanProbe(false)
			}
		}
	}
}

// Scan settles the batches whose carrier ended and evaluates every thread with pending events.
func (s *Scheduler) Scan() {
	if !s.begin() {
		return
	}
	defer s.wg.Done()
	s.settleAndDispatch()
}

func (s *Scheduler) settleAndDispatch() {
	s.settleInflight()
	s.SweepIdle()
	ths, err := s.d.Store.ListThreadsWithPending()
	if err != nil {
		slog.Warn("thread: list pending", "err", err)
		return
	}
	for _, t := range ths {
		s.tryDispatch(t.ID, false)
	}
}

func (s *Scheduler) now() time.Time { return s.d.Clock.Now() }

func (s *Scheduler) params(t jobstore.Thread) Params {
	if s.d.Settings == nil {
		return Params{}
	}
	return s.d.Settings(t)
}

func (s *Scheduler) lang(project string) i18n.Lang {
	if s.d.Lang != nil {
		return s.d.Lang(project)
	}
	return i18n.Auto()
}

// arm schedules a re-evaluation of the thread after d (replacing an earlier timer).
func (s *Scheduler) arm(threadID string, d time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	if old := s.timers[threadID]; old != nil {
		old.Stop()
	}
	if d < 0 {
		d = 0
	}
	s.timers[threadID] = s.d.Clock.AfterFunc(d, func() {
		s.mu.Lock()
		delete(s.timers, threadID)
		s.mu.Unlock()
		s.TryDispatch(threadID)
	})
}

// target is where a batch goes.
type target struct {
	kind    string // "job" | "session"
	session string
	// downgraded names the owner that was unavailable when a job is sent instead.
	downgraded string
}

func (s *Scheduler) resolve(th jobstore.Thread) (target, bool) {
	owner := th.Owner
	switch {
	case owner == "" || owner == jobstore.ThreadOwnerJob:
		return target{kind: "job"}, true
	case strings.HasPrefix(owner, "session:"):
		id := strings.TrimPrefix(owner, "session:")
		if r, ok := s.d.Host.Get(id); ok && r.Session && !job.IsTerminal(r.Status) {
			return target{kind: "session", session: id}, true
		}
		return target{kind: "job", downgraded: owner}, true
	case strings.HasPrefix(owner, "seat:"):
		if s.d.Seats != nil {
			if id, ok := s.d.Seats.SeatSession(th.ProjectKey, strings.TrimPrefix(owner, "seat:")); ok {
				if r, ok := s.d.Host.Get(id); ok && r.Session && !job.IsTerminal(r.Status) {
					return target{kind: "session", session: id}, true
				}
			}
		}
		return target{kind: "job", downgraded: owner}, true
	}
	slog.Warn("thread: unknown owner address, sending a job", "thread", th.ID, "owner", owner)
	return target{kind: "job", downgraded: owner}, true
}

func (s *Scheduler) tryDispatch(threadID string, immediate bool) {
	th, ok, err := s.d.Store.GetThread(threadID)
	if err != nil || !ok {
		return
	}
	pending, err := s.d.Store.ListThreadEvents(threadID, jobstore.ThreadEventPending)
	if err != nil || len(pending) == 0 {
		return
	}
	p := s.params(th)
	now := s.now()
	due := time.Unix(pending[0].CreatedAt, 0).Add(p.window())
	if immediate {
		due = time.Time{}
	}
	if cd := time.Duration(p.CooldownSec) * time.Second; cd > 0 && th.LastDispatchAt > 0 {
		if c := time.Unix(th.LastDispatchAt, 0).Add(cd); c.After(due) {
			due = c
		}
	}
	if now.Before(due) {
		s.arm(threadID, due.Sub(now))
		return
	}
	tg, _ := s.resolve(th)
	if tg.kind == "session" {
		r, ok := s.d.Host.Get(tg.session)
		if !ok || r.Status != job.StatusAwaitingInput {
			// The session's turn is still running: its end re-evaluates the thread.
			return
		}
	}
	if tg.kind == "job" && s.d.JobRequest == nil {
		return
	}
	day := now.Format("2006-01-02")
	batch, evs, limited, err := s.d.Store.ClaimThreadBatch(threadID, now.Unix(), day, p.maxPerDay())
	if err != nil {
		slog.Warn("thread: claim batch", "thread", threadID, "err", err)
		return
	}
	if limited {
		if th.LimitedAt == 0 {
			s.journal(th, "thread.journal.limited", "max", fmt.Sprint(p.maxPerDay()))
		}
		return
	}
	if len(evs) == 0 {
		return
	}
	if tg.downgraded != "" {
		s.journal(th, "thread.journal.downgraded", "owner", tg.downgraded)
	}
	input := BuildInput(s.lang(th.ProjectKey), th, evs, batch)
	var derr error
	switch tg.kind {
	case "session":
		derr = s.dispatchSession(th, batch, tg.session, input)
	default:
		derr = s.dispatchJob(th, batch, input)
	}
	if derr == nil {
		s.clearFailures(threadID)
		return
	}
	if tg.kind == "job" && s.failedTooLong(th, batch, derr) {
		return
	}
	if _, err := s.d.Store.ReleaseThreadBatch(threadID, batch); err != nil {
		slog.Warn("thread: release batch", "thread", threadID, "err", err)
	}
	if errors.Is(derr, job.ErrSessionTurnBusy) || errors.Is(derr, job.ErrSessionInputQueued) {
		return
	}
	slog.Warn("thread: dispatch failed, will retry", "thread", threadID, "batch", batch, "err", derr)
	s.arm(threadID, s.d.RetryDelay)
}

func (s *Scheduler) dispatchJob(th jobstore.Thread, batch int64, input string) error {
	req, err := s.d.JobRequest(th, input, batch)
	if err != nil {
		return err
	}
	if req.RequestID == "" {
		req.RequestID = fmt.Sprintf("thread:%s:%d", th.ID, batch)
	}
	res, err := s.d.Host.Submit(req)
	if err != nil {
		return err
	}
	return s.d.Store.SetThreadBatchRef(th.ID, batch, "job:"+res.ID)
}

func (s *Scheduler) dispatchSession(th jobstore.Thread, batch int64, sessionID, input string) error {
	r, ok := s.d.Host.Get(sessionID)
	if !ok {
		return job.ErrJobNotFound
	}
	if err := s.d.Store.SetThreadBatchRef(th.ID, batch, fmt.Sprintf("session:%s@%d", sessionID, r.TurnNo)); err != nil {
		return err
	}
	return s.d.Host.SaySession(sessionID, input)
}

func (s *Scheduler) journal(th jobstore.Thread, key string, args ...any) {
	if th.WorkItemID == "" {
		return
	}
	text := i18n.T(s.lang(th.ProjectKey), key, args...)
	if _, err := s.d.Store.AppendWorkJournal(th.WorkItemID, jobstore.WorkJournalNote, text, "system"); err != nil {
		slog.Warn("thread: journal", "thread", th.ID, "err", err)
	}
}

// settleInflight completes (or returns to pending) every in-flight batch whose carrier is
// finished, and dispatches the next batch of those threads at once.
func (s *Scheduler) settleInflight() {
	ths, err := s.d.Store.ListThreadsInflight()
	if err != nil {
		slog.Warn("thread: list inflight", "err", err)
		return
	}
	for _, th := range ths {
		evs, err := s.d.Store.ListThreadEvents(th.ID, jobstore.ThreadEventDispatched)
		if err != nil || len(evs) == 0 {
			continue
		}
		batch, ref := evs[0].Batch, evs[0].DispatchRef
		switch s.carrierState(ref, time.Unix(evs[0].DispatchedAt, 0)) {
		case carrierDone:
			if ok, err := s.d.Store.CompleteThreadBatch(th.ID, batch, s.now().Unix()); err != nil {
				slog.Warn("thread: complete batch", "thread", th.ID, "err", err)
			} else if ok {
				s.tryDispatch(th.ID, true)
			}
		case carrierLost:
			if ok, err := s.d.Store.ReleaseThreadBatch(th.ID, batch); err != nil {
				slog.Warn("thread: release batch", "thread", th.ID, "err", err)
			} else if ok {
				s.tryDispatch(th.ID, false)
			}
		}
	}
}

type carrier int

const (
	carrierRunning carrier = iota
	carrierDone
	// carrierLost: the batch never reached its carrier (a crash between claim and send).
	carrierLost
)

func (s *Scheduler) carrierState(ref string, claimedAt time.Time) carrier {
	stale := s.now().Sub(claimedAt) > s.d.StaleClaim
	switch {
	case strings.HasPrefix(ref, "job:"):
		r, ok := s.d.Host.Get(strings.TrimPrefix(ref, "job:"))
		if !ok || job.IsTerminal(r.Status) {
			return carrierDone
		}
	case strings.HasPrefix(ref, "session:"):
		id, turn := parseSessionRef(strings.TrimPrefix(ref, "session:"))
		r, ok := s.d.Host.Get(id)
		if !ok || job.IsTerminal(r.Status) {
			return carrierDone
		}
		if r.Status == job.StatusAwaitingInput {
			if r.TurnNo > turn {
				return carrierDone
			}
			if stale {
				return carrierLost
			}
		}
	default:
		if stale {
			return carrierLost
		}
	}
	return carrierRunning
}

func parseSessionRef(v string) (id string, turn int) {
	id, rest, found := strings.Cut(v, "@")
	if found {
		_, _ = fmt.Sscanf(rest, "%d", &turn)
	}
	return id, turn
}
