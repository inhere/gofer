package thread

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/job"
	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/testutil/wait"
)

// fakeClock is a manual clock: timers fire only when Advance moves past them.
type fakeClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []*fakeTimer
}

type fakeTimer struct {
	at      time.Time
	f       func()
	stopped bool
	clock   *fakeClock
}

func (t *fakeTimer) Stop() bool {
	t.clock.mu.Lock()
	defer t.clock.mu.Unlock()
	was := !t.stopped
	t.stopped = true
	return was
}

func newClock() *fakeClock { return &fakeClock{now: time.Date(2026, 12, 1, 9, 0, 0, 0, time.Local)} }

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) AfterFunc(d time.Duration, f func()) Timer {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := &fakeTimer{at: c.now.Add(d), f: f, clock: c}
	c.timers = append(c.timers, t)
	return t
}

// Advance moves the clock and runs the timers that came due, in time order.
func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	var due []*fakeTimer
	rest := c.timers[:0]
	for _, t := range c.timers {
		switch {
		case t.stopped:
		case !t.at.After(c.now):
			t.stopped = true
			due = append(due, t)
		default:
			rest = append(rest, t)
		}
	}
	c.timers = rest
	c.mu.Unlock()
	sort.Slice(due, func(i, j int) bool { return due[i].at.Before(due[j].at) })
	for _, t := range due {
		t.f()
	}
}

type fakeHost struct {
	mu      sync.Mutex
	jobs    map[string]job.JobResult
	submits []job.JobRequest
	says    []string
	sayErr  error
	seq     int
}

func newHost() *fakeHost { return &fakeHost{jobs: map[string]job.JobResult{}} }

func (h *fakeHost) Submit(req job.JobRequest) (job.JobResult, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.seq++
	r := job.JobResult{ID: fmt.Sprintf("j%d", h.seq), Status: job.StatusRunning}
	h.jobs[r.ID] = r
	h.submits = append(h.submits, req)
	return r, nil
}

func (h *fakeHost) Get(id string) (job.JobResult, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	r, ok := h.jobs[id]
	return r, ok
}

func (h *fakeHost) SaySession(id, msg string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.sayErr != nil {
		return h.sayErr
	}
	h.says = append(h.says, msg)
	return nil
}

func (h *fakeHost) set(id string, f func(*job.JobResult)) job.JobResult {
	h.mu.Lock()
	defer h.mu.Unlock()
	r := h.jobs[id]
	f(&r)
	h.jobs[id] = r
	return r
}

func (h *fakeHost) submitCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.submits)
}

func (h *fakeHost) sayCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.says)
}

type fakeSeats map[string]string

func (f fakeSeats) SeatSession(project, name string) (string, bool) {
	id, ok := f[project+"/"+name]
	return id, ok
}

type rig struct {
	t     *testing.T
	store *jobstore.Store
	host  *fakeHost
	clock *fakeClock
	sch   *Scheduler
	prm   Params
	seats fakeSeats
}

func newRig(t *testing.T, prm Params) *rig {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "gofer.db")
	return newRigAt(t, dbPath, prm, newClock(), newHost())
}

// newRigAt follows G051: TempDir first, then the store close, then the scheduler stop (which
// runs first on cleanup).
func newRigAt(t *testing.T, dbPath string, prm Params, clock *fakeClock, host *fakeHost) *rig {
	t.Helper()
	store, err := jobstore.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	r := &rig{t: t, store: store, host: host, clock: clock, prm: prm, seats: fakeSeats{}}
	r.sch = New(Deps{
		Store: store, Host: host, Seats: r.seats, Clock: clock,
		Settings: func(jobstore.Thread) Params { return r.prm },
		JobRequest: func(th jobstore.Thread, input string, batch int64) (job.JobRequest, error) {
			return job.JobRequest{ProjectKey: th.ProjectKey, Prompt: input}, nil
		},
		Lang: func(string) i18n.Lang { return i18n.ZhCN },
	})
	t.Cleanup(r.sch.Stop)
	return r
}

func (r *rig) thread(owner string) jobstore.Thread {
	r.t.Helper()
	th, _, err := r.store.GetOrCreateThread(jobstore.Thread{Source: "im", ExternalKey: "conv", ProjectKey: "demo", Owner: owner})
	if err != nil {
		r.t.Fatal(err)
	}
	return th
}

func (r *rig) enqueue(th jobstore.Thread, text string) {
	r.t.Helper()
	if _, _, err := r.sch.Enqueue(th.ID, jobstore.ThreadEvent{Kind: "msg", Summary: text}); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) finish(jobID string) {
	r.t.Helper()
	res := r.host.set(jobID, func(j *job.JobResult) { j.Status = job.StatusDone })
	r.sch.JobTerminal(res)
}

func (r *rig) events(th jobstore.Thread, state string) []jobstore.ThreadEvent {
	r.t.Helper()
	evs, err := r.store.ListThreadEvents(th.ID, state)
	if err != nil {
		r.t.Fatal(err)
	}
	return evs
}

func TestWindowMergesThreeEventsIntoOneDispatch(t *testing.T) {
	r := newRig(t, Params{})
	th := r.thread("job")
	r.enqueue(th, "one")
	r.clock.Advance(5 * time.Second)
	r.enqueue(th, "two")
	r.clock.Advance(5 * time.Second)
	r.enqueue(th, "three")
	if n := r.host.submitCount(); n != 0 {
		t.Fatalf("dispatched %d times inside the merge window", n)
	}
	r.clock.Advance(10 * time.Second)
	if n := r.host.submitCount(); n != 1 {
		t.Fatalf("submits=%d, want exactly one for the three events", n)
	}
	prompt := r.host.submits[0].Prompt
	for _, want := range []string{"[gofer · 外部线程 im conv]", "1. one", "2. two", "3. three"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("input lacks %q:\n%s", want, prompt)
		}
	}
	if got := r.events(th, jobstore.ThreadEventDispatched); len(got) != 3 || got[0].DispatchRef != "job:j1" {
		t.Fatalf("dispatched=%+v", got)
	}
	if r.host.submits[0].RequestID != fmt.Sprintf("thread:%s:1", th.ID) {
		t.Fatalf("request id %q is not the batch idempotency key", r.host.submits[0].RequestID)
	}
}

func TestEventsDuringFlightReplayAsOneBatchAfterEnd(t *testing.T) {
	r := newRig(t, Params{})
	th := r.thread("job")
	r.enqueue(th, "first")
	r.clock.Advance(20 * time.Second)
	if r.host.submitCount() != 1 {
		t.Fatal("first batch not dispatched")
	}
	r.enqueue(th, "late1")
	r.enqueue(th, "late2")
	r.clock.Advance(time.Minute)
	if n := r.host.submitCount(); n != 1 {
		t.Fatalf("submits=%d while the first batch is still in flight", n)
	}
	r.finish("j1")
	if n := r.host.submitCount(); n != 2 {
		t.Fatalf("submits=%d, want the replay right after the batch ended", n)
	}
	prompt := r.host.submits[1].Prompt
	if !strings.Contains(prompt, "又来了 2 条") || !strings.Contains(prompt, "late1") || !strings.Contains(prompt, "late2") {
		t.Fatalf("replay input:\n%s", prompt)
	}
	if got := r.events(th, jobstore.ThreadEventDone); len(got) != 1 || got[0].Summary != "first" {
		t.Fatalf("done=%+v", got)
	}
}

func TestCooldownHoldsTheNextDispatch(t *testing.T) {
	r := newRig(t, Params{MergeWindowSec: -1, CooldownSec: 60})
	th := r.thread("job")
	r.enqueue(th, "a")
	if r.host.submitCount() != 1 {
		t.Fatal("no window: first event must dispatch at once")
	}
	r.finish("j1")
	r.enqueue(th, "b")
	if n := r.host.submitCount(); n != 1 {
		t.Fatalf("submits=%d inside the cooldown", n)
	}
	r.clock.Advance(61 * time.Second)
	if n := r.host.submitCount(); n != 2 {
		t.Fatalf("submits=%d after the cooldown", n)
	}
}

func TestDailyLimitKeepsEventsPendingAndRaisesCard(t *testing.T) {
	r := newRig(t, Params{MergeWindowSec: -1, MaxDispatchPerDay: 1})
	w, err := r.store.CreateWorkItem(jobstore.WorkItemInput{Title: "t"})
	if err != nil {
		t.Fatal(err)
	}
	th := r.thread("job")
	if err := r.store.UpdateThreadWorkItem(th.ID, w.ID); err != nil {
		t.Fatal(err)
	}
	r.enqueue(th, "a")
	r.finish("j1")
	r.enqueue(th, "b")
	if n := r.host.submitCount(); n != 1 {
		t.Fatalf("submits=%d past the daily cap", n)
	}
	if got := r.events(th, jobstore.ThreadEventPending); len(got) != 1 {
		t.Fatalf("pending=%d, want the capped event kept", len(got))
	}
	lim, _ := r.store.ListThreadsLimited()
	if len(lim) != 1 || lim[0].ID != th.ID {
		t.Fatalf("limited threads=%+v, want the 「等我」 source row", lim)
	}
	j := mustJournal(t, r.store, w.ID)
	if len(j) != 1 || !strings.Contains(j[0].Text, "每日派送上限") {
		t.Fatalf("journal=%+v", j)
	}
	r.sch.Scan()
	if len(mustJournal(t, r.store, w.ID)) != 1 {
		t.Fatal("limit journal repeated on every scan")
	}
	r.clock.Advance(24 * time.Hour)
	r.sch.Scan()
	if n := r.host.submitCount(); n != 2 {
		t.Fatalf("submits=%d on the next day", n)
	}
	if lim, _ := r.store.ListThreadsLimited(); len(lim) != 0 {
		t.Fatalf("limit mark must clear: %+v", lim)
	}
}

func mustJournal(t *testing.T, s *jobstore.Store, id string) []jobstore.WorkJournalEntry {
	t.Helper()
	all, err := s.ListWorkJournal(id, 50, 0)
	if err != nil {
		t.Fatal(err)
	}
	var j []jobstore.WorkJournalEntry
	for _, e := range all {
		if e.Kind == jobstore.WorkJournalNote {
			j = append(j, e)
		}
	}
	return j
}

func TestSeatVacantFallsBackToJobWithJournal(t *testing.T) {
	r := newRig(t, Params{MergeWindowSec: -1})
	w, _ := r.store.CreateWorkItem(jobstore.WorkItemInput{Title: "t"})
	th := r.thread("seat:review")
	_ = r.store.UpdateThreadWorkItem(th.ID, w.ID)
	r.enqueue(th, "hi")
	if r.host.submitCount() != 1 || r.host.sayCount() != 0 {
		t.Fatalf("submits=%d says=%d, want the job fallback", r.host.submitCount(), r.host.sayCount())
	}
	j := mustJournal(t, r.store, w.ID)
	if len(j) != 1 || !strings.Contains(j[0].Text, "seat:review") || !strings.Contains(j[0].Text, "改派 job") {
		t.Fatalf("journal=%+v", j)
	}
}

func TestSeatSessionReceivesInputOnlyWhenAwaitingAndCompletesOnNextTurnEnd(t *testing.T) {
	r := newRig(t, Params{MergeWindowSec: -1})
	r.host.jobs["s1"] = job.JobResult{ID: "s1", Session: true, Status: job.StatusRunning, TurnNo: 1}
	r.seats["demo/review"] = "s1"
	th := r.thread("seat:review")
	r.enqueue(th, "question")
	if r.host.sayCount() != 0 || r.host.submitCount() != 0 {
		t.Fatal("a busy session must not get input nor a job")
	}
	r.host.set("s1", func(j *job.JobResult) { j.Status = job.StatusAwaitingInput })
	r.sch.JobEvent("s1", job.EventJobAwaitingInput, nil)
	wait.Until(t, 5*time.Second, "say delivered", func() bool { return r.host.sayCount() == 1 })
	if !strings.Contains(r.host.says[0], "[gofer · 外部线程 im conv]") || !strings.Contains(r.host.says[0], "question") {
		t.Fatalf("say=%q", r.host.says[0])
	}
	// The say is accepted but the turn has not started: awaiting_input at the same turn is
	// not an end of the batch.
	r.sch.Scan()
	if got := r.events(th, jobstore.ThreadEventDispatched); len(got) != 1 {
		t.Fatalf("batch settled too early: %+v", got)
	}
	r.enqueue(th, "more")
	r.host.set("s1", func(j *job.JobResult) { j.TurnNo = 2; j.Status = job.StatusRunning })
	r.host.set("s1", func(j *job.JobResult) { j.Status = job.StatusAwaitingInput })
	r.sch.JobEvent("s1", job.EventJobAwaitingInput, nil)
	wait.Until(t, 5*time.Second, "second say", func() bool { return r.host.sayCount() == 2 })
	if got := r.events(th, jobstore.ThreadEventDone); len(got) != 1 {
		t.Fatalf("done=%+v", got)
	}
}

func TestSeatSessionBusySayReleasesBatch(t *testing.T) {
	r := newRig(t, Params{MergeWindowSec: -1})
	r.host.jobs["s1"] = job.JobResult{ID: "s1", Session: true, Status: job.StatusAwaitingInput, TurnNo: 1}
	r.seats["demo/review"] = "s1"
	r.host.sayErr = job.ErrSessionTurnBusy
	th := r.thread("seat:review")
	r.enqueue(th, "q")
	if got := r.events(th, jobstore.ThreadEventPending); len(got) != 1 {
		t.Fatalf("pending=%d, want the batch returned", len(got))
	}
	r.host.mu.Lock()
	r.host.sayErr = nil
	r.host.mu.Unlock()
	r.sch.Scan()
	if r.host.sayCount() != 1 {
		t.Fatalf("says=%d after retry", r.host.sayCount())
	}
}

func TestRestartKeepsPendingAndSettlesFinishedBatch(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "gofer.db")
	clock, host := newClock(), newHost()
	first := newRigAt(t, dbPath, Params{}, clock, host)
	th := first.thread("job")
	first.enqueue(th, "a")
	clock.Advance(20 * time.Second)
	if host.submitCount() != 1 {
		t.Fatal("not dispatched")
	}
	first.enqueue(th, "while-running")
	// the server stops while the batch is in flight; its job finishes meanwhile
	first.sch.Stop()
	if err := first.store.Close(); err != nil {
		t.Fatal(err)
	}
	host.set("j1", func(j *job.JobResult) { j.Status = job.StatusDone })

	second := newRigAt(t, dbPath, Params{}, clock, host)
	second.sch.Start()
	if got := second.events(th, jobstore.ThreadEventPending); len(got) != 0 {
		// settled batch -> the pending event is claimed at once (replay), not lost
		t.Fatalf("pending=%+v", got)
	}
	if n := host.submitCount(); n != 2 || !strings.Contains(host.submits[1].Prompt, "while-running") {
		t.Fatalf("submits=%d, want the stored event replayed after restart", n)
	}
}

func TestRestartPendingOnlyDispatchesAfterWindow(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "gofer.db")
	clock, host := newClock(), newHost()
	first := newRigAt(t, dbPath, Params{}, clock, host)
	th := first.thread("job")
	first.enqueue(th, "kept")
	first.sch.Stop()
	if err := first.store.Close(); err != nil {
		t.Fatal(err)
	}
	second := newRigAt(t, dbPath, Params{}, clock, host)
	second.sch.Start()
	if host.submitCount() != 0 {
		t.Fatal("dispatched before the window elapsed")
	}
	clock.Advance(20 * time.Second)
	if host.submitCount() != 1 {
		t.Fatalf("submits=%d, pending event was lost across the restart", host.submitCount())
	}
}

func TestConcurrentEnqueueKeepsSingleInflight(t *testing.T) {
	r := newRig(t, Params{MergeWindowSec: -1})
	th := r.thread("job")
	var wg sync.WaitGroup
	for i := 0; i < 24; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if _, _, err := r.sch.Enqueue(th.ID, jobstore.ThreadEvent{Summary: fmt.Sprint("e", i)}); err != nil {
				t.Errorf("enqueue: %v", err)
			}
			r.sch.TryDispatch(th.ID)
		}(i)
	}
	wg.Wait()
	if n := r.host.submitCount(); n != 1 {
		t.Fatalf("submits=%d, want one in flight", n)
	}
	r.finish("j1")
	if n := r.host.submitCount(); n > 2 {
		t.Fatalf("submits=%d, want at most one replay batch", n)
	}
	if n := r.host.submitCount(); n == 2 {
		r.finish("j2")
	}
	if got := r.events(th, jobstore.ThreadEventDone); len(got) != 24 {
		t.Fatalf("done=%d, want all 24 events delivered exactly once", len(got))
	}
}

func TestDuplicateEventIsNotQueuedTwice(t *testing.T) {
	r := newRig(t, Params{})
	th := r.thread("job")
	if _, dup, _ := r.sch.Enqueue(th.ID, jobstore.ThreadEvent{Summary: "x", DedupKey: "m1"}); dup {
		t.Fatal("first is not a duplicate")
	}
	if _, dup, _ := r.sch.Enqueue(th.ID, jobstore.ThreadEvent{Summary: "x", DedupKey: "m1"}); !dup {
		t.Fatal("same key must be a duplicate")
	}
	if got := r.events(th, ""); len(got) != 1 {
		t.Fatalf("events=%d", len(got))
	}
}

func TestBuildInputCarriesSourceMarkInBothLanguages(t *testing.T) {
	th := jobstore.Thread{Source: "dingtalk", ExternalKey: "c9"}
	ev := []jobstore.ThreadEvent{{Summary: "hello"}}
	if got := BuildInput(i18n.ZhCN, th, ev, 1); !strings.HasPrefix(got, "[gofer · 外部线程 dingtalk c9]") {
		t.Fatalf("zh: %q", got)
	}
	if got := BuildInput(i18n.EN, th, ev, 1); !strings.HasPrefix(got, "[gofer · external thread dingtalk c9]") {
		t.Fatalf("en: %q", got)
	}
}
