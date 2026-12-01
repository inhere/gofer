package httpapi

import (
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/inhere/gofer/internal/agent"
	"github.com/inhere/gofer/internal/authz"
	"github.com/inhere/gofer/internal/core"
	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/job"
	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/thread"
	"github.com/inhere/gofer/internal/trigger"
)

// threadClock is a manual clock for the scheduler under test: timers fire in Advance.
type threadClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []*threadTimer
}

type threadTimer struct {
	at      time.Time
	f       func()
	stopped bool
	c       *threadClock
}

func (t *threadTimer) Stop() bool {
	t.c.mu.Lock()
	defer t.c.mu.Unlock()
	was := !t.stopped
	t.stopped = true
	return was
}

func (c *threadClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.now }

func (c *threadClock) AfterFunc(d time.Duration, f func()) thread.Timer {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := &threadTimer{at: c.now.Add(d), f: f, c: c}
	c.timers = append(c.timers, t)
	return t
}

func (c *threadClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	var due []*threadTimer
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

// threadHost is the test double of the job runner: it records the submitted requests and
// keeps their jobs running until the test ends them.
type threadHost struct {
	mu   sync.Mutex
	jobs map[string]job.JobResult
	reqs []job.JobRequest
}

func (h *threadHost) Submit(req job.JobRequest) (job.JobResult, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	r := job.JobResult{ID: fmt.Sprintf("tj%d", len(h.reqs)+1), Status: job.StatusRunning}
	h.jobs[r.ID] = r
	h.reqs = append(h.reqs, req)
	return r, nil
}

func (h *threadHost) Get(id string) (job.JobResult, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	r, ok := h.jobs[id]
	return r, ok
}

func (h *threadHost) SaySession(string, string) error { return nil }

func (h *threadHost) submitted() []job.JobRequest {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]job.JobRequest(nil), h.reqs...)
}

func (h *threadHost) end(id string) job.JobResult {
	h.mu.Lock()
	defer h.mu.Unlock()
	r := h.jobs[id]
	r.Status = job.StatusDone
	h.jobs[id] = r
	return r
}

type threadRig struct {
	s     *Server
	cr    *core.Core
	host  *threadHost
	clock *threadClock
	sched *thread.Scheduler
}

const threadTrigger = `    - name: chat
      enabled: true
      owner_caller: web-op
      project: seed
      template: tpl
      auth: {secret_env: GOFER_TRIGGER_HTTP_TEST}
      input: {vars: {ref: body.ref}}
      dedup: {key: "header.X-Delivery"}
      thread: {key: "{{body.room}}", merge_window_sec: 5, max_dispatch_per_day: 2}
`

func newThreadRig(t *testing.T) *threadRig {
	t.Helper()
	t.Setenv("GOFER_TRIGGER_HTTP_TEST", triggerTestSecret)
	yamlText := strings.Replace(triggerHTTPFixture(t), "  triggers:\n", "  triggers:\n"+threadTrigger, 1)
	if !strings.Contains(yamlText, "name: chat") {
		t.Fatal("fixture injection failed")
	}
	s, cr, _ := newConfigWriteTestServer(t, yamlText, agent.NoopDetector{})
	eng := trigger.NewServerEngine(cr.Config, cr.Jobs, s.CallerHasPermission)
	eng.SetClock(func() time.Time { return time.Unix(triggerHTTPNow, 0) })
	s.SetTriggerEngine(eng)
	s.setDBGrants(grantsFor([]string{authz.PermJobSubmit}))
	r := &threadRig{s: s, cr: cr, host: &threadHost{jobs: map[string]job.JobResult{}}, clock: &threadClock{now: time.Date(2026, 12, 1, 9, 0, 0, 0, time.Local)}}
	adm := trigger.NewAdmission(cr.Config, cr.Jobs, s.CallerHasPermission)
	r.sched = thread.New(thread.Deps{
		Store: cr.Store, Host: r.host, Clock: r.clock,
		Settings:   trigger.ThreadSettings(cr.Config),
		JobRequest: trigger.ThreadJobRequest(cr.Config, cr.Store, adm),
		Lang:       func(string) i18n.Lang { return i18n.ZhCN },
	})
	// G051: the scheduler stops before the store closes (cleanup runs last-in first-out).
	t.Cleanup(r.sched.Stop)
	eng.SetThreadQueue(r.sched)
	return r
}

func (r *threadRig) send(t *testing.T, room, ref, delivery string) triggerInvokeResponse {
	t.Helper()
	body := fmt.Sprintf(`{"room":%q,"ref":%q}`, room, ref)
	resp, raw := invokeTrigger(t, r.s, "chat", body, signedHeaders(triggerTestSecret, triggerHTTPNow, body, map[string]string{"X-Delivery": delivery}))
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("invoke %s = %d %s", delivery, resp.StatusCode, raw)
	}
	var out triggerInvokeResponse
	decodeBytes(t, raw, &out)
	if out.ThreadID == "" || out.JobID != "" {
		t.Fatalf("answer = %+v, want a thread id and no job id", out)
	}
	return out
}

// TestThreadTriggerEndToEnd: three events of one room inside the merge window start ONE job
// whose input carries the source mark and the three summaries; two more that arrive while that
// job runs wait and start the next job only after the first ended.
func TestThreadTriggerEndToEnd(t *testing.T) {
	r := newThreadRig(t)
	a := r.send(t, "A", "r1", "d1")
	r.clock.Advance(2 * time.Second)
	b := r.send(t, "A", "r2", "d2")
	r.send(t, "A", "r3", "d3")
	if a.ThreadID != b.ThreadID {
		t.Fatalf("same room, two threads: %s %s", a.ThreadID, b.ThreadID)
	}
	if n := len(r.host.submitted()); n != 0 {
		t.Fatalf("dispatched %d times inside the merge window", n)
	}
	r.clock.Advance(4 * time.Second)
	reqs := r.host.submitted()
	if len(reqs) != 1 {
		t.Fatalf("jobs after the window = %d, want 1", len(reqs))
	}
	q := reqs[0]
	if q.Template != "tpl" || q.ProjectKey != "seed" || q.OriginCaller != "web-op" || q.Channel != "trigger" || q.TemplateVars["ref"] != "r3" {
		t.Fatalf("job request = %+v", q)
	}
	for _, want := range []string{"chat A", "1. ref=r1", "2. ref=r2", "3. ref=r3"} {
		if !strings.Contains(q.Prompt, want) {
			t.Errorf("job input lacks %q:\n%s", want, q.Prompt)
		}
	}

	// Two more while the job is in flight: nothing starts until it ended.
	r.send(t, "A", "r4", "d4")
	r.send(t, "A", "r5", "d5")
	r.clock.Advance(time.Minute)
	if n := len(r.host.submitted()); n != 1 {
		t.Fatalf("jobs while the first is running = %d, want 1", n)
	}
	r.sched.JobTerminal(r.host.end("tj1"))
	reqs = r.host.submitted()
	if len(reqs) != 2 {
		t.Fatalf("jobs after the first ended = %d, want 2", len(reqs))
	}
	if !strings.Contains(reqs[1].Prompt, "1. ref=r4") || !strings.Contains(reqs[1].Prompt, "2. ref=r5") || strings.Contains(reqs[1].Prompt, "ref=r1") {
		t.Errorf("replay input:\n%s", reqs[1].Prompt)
	}

	// The read views show it.
	s := r.s
	s.setDBGrants(grantsFor([]string{authz.PermJobSubmit, authz.PermThreadRead}))
	var list struct {
		Threads []jobstore.Thread `json:"threads"`
	}
	decode(t, do(t, s, http.MethodGet, "/v1/threads", opToken, nil), &list)
	if len(list.Threads) != 1 || list.Threads[0].ID != a.ThreadID || list.Threads[0].Source != "chat" || list.Threads[0].ExternalKey != "A" || list.Threads[0].WorkItemID == "" {
		t.Fatalf("threads = %+v", list.Threads)
	}
	var detail struct {
		Thread     jobstore.Thread   `json:"thread"`
		WorkItemID string            `json:"work_item_id"`
		Events     []threadEventView `json:"events"`
	}
	decode(t, do(t, s, http.MethodGet, "/v1/threads/"+a.ThreadID+"?events=4", opToken, nil), &detail)
	if detail.WorkItemID != list.Threads[0].WorkItemID || len(detail.Events) != 4 || detail.Events[0].Seq != 2 || detail.Events[3].Seq != 5 {
		t.Fatalf("detail = %+v", detail)
	}
	if detail.Events[0].State != jobstore.ThreadEventDone || detail.Events[3].State != jobstore.ThreadEventDispatched {
		t.Fatalf("event states = %s / %s", detail.Events[0].State, detail.Events[3].State)
	}
}

func TestThreadDailyLimitLeavesEventsPending(t *testing.T) {
	r := newThreadRig(t)
	for i := 1; i <= 3; i++ {
		r.send(t, "L", fmt.Sprintf("r%d", i), fmt.Sprintf("l%d", i))
		r.clock.Advance(6 * time.Second)
		if i < 3 {
			r.sched.JobTerminal(r.host.end(fmt.Sprintf("tj%d", i)))
		}
	}
	if n := len(r.host.submitted()); n != 2 {
		t.Fatalf("jobs = %d, want 2 (max_dispatch_per_day: 2)", n)
	}
	ths, _ := r.cr.Store.ListThreadsLimited()
	if len(ths) != 1 {
		t.Fatalf("limited threads = %d, want 1", len(ths))
	}
	pending, _ := r.cr.Store.ListThreadEvents(ths[0].ID, jobstore.ThreadEventPending)
	if len(pending) != 1 {
		t.Fatalf("pending events = %d, want 1 kept for the person", len(pending))
	}
}

func TestThreadReadRoutesPermissionAndFilters(t *testing.T) {
	r := newThreadRig(t)
	a := r.send(t, "A", "r1", "d1")
	r.send(t, "B", "r1", "d2")
	s := r.s
	paths := []string{"/v1/threads", "/v1/threads/" + a.ThreadID}
	for _, p := range paths {
		if rsp := do(t, s, http.MethodGet, p, "", nil); rsp.StatusCode != http.StatusUnauthorized {
			t.Errorf("GET %s without a token = %d, want 401", p, rsp.StatusCode)
		}
		if rsp := do(t, s, http.MethodGet, p, opToken, nil); rsp.StatusCode != http.StatusForbidden {
			t.Errorf("GET %s without thread.read = %d, want 403", p, rsp.StatusCode)
		}
	}
	s.setDBGrants(grantsFor([]string{authz.PermJobSubmit, authz.PermThreadRead}))
	for _, p := range paths {
		if rsp := do(t, s, http.MethodGet, p, opToken, nil); rsp.StatusCode != http.StatusOK {
			t.Errorf("GET %s with thread.read = %d, want 200", p, rsp.StatusCode)
		}
	}
	count := func(q string) int {
		var list struct {
			Threads []jobstore.Thread `json:"threads"`
		}
		decode(t, do(t, s, http.MethodGet, "/v1/threads"+q, opToken, nil), &list)
		return len(list.Threads)
	}
	for q, want := range map[string]int{"": 2, "?source=chat": 2, "?source=other": 0, "?project=seed": 2, "?project=none": 0, "?state=open": 2, "?state=closed": 0, "?owner=job": 2, "?owner=seat:x": 0, "?limit=1": 1} {
		if got := count(q); got != want {
			t.Errorf("GET /v1/threads%s = %d threads, want %d", q, got, want)
		}
	}
	if rsp := do(t, s, http.MethodGet, "/v1/threads?state=bogus", opToken, nil); rsp.StatusCode != http.StatusBadRequest {
		t.Errorf("bad state = %d, want 400", rsp.StatusCode)
	}
	if rsp := do(t, s, http.MethodGet, "/v1/threads/th-none", opToken, nil); rsp.StatusCode != http.StatusNotFound {
		t.Errorf("unknown thread = %d, want 404", rsp.StatusCode)
	}
	if rsp := do(t, s, http.MethodGet, "/v1/threads", adminToken, nil); rsp.StatusCode != http.StatusOK {
		t.Errorf("root read = %d, want 200", rsp.StatusCode)
	}
	// A job credential may read the GET surface, but not external threads.
	body := `{"ref":"x"}`
	_, raw := invokeTrigger(t, s, "push", body, signedHeaders(triggerTestSecret, triggerHTTPNow, body, map[string]string{"X-Delivery": "job-seed"}))
	var seeded triggerInvokeResponse
	decodeBytes(t, raw, &seeded)
	// finish() revokes the job credential after the row turns terminal; seed after it.
	s.jobs.Wait(seeded.JobID)
	jobTok := seedJobToken(t, s, seeded.JobID, jobstore.JobCredentialMember, "")
	for _, p := range paths {
		rsp := do(t, s, http.MethodGet, p, jobTok, nil)
		var eb errorBody
		decode(t, rsp, &eb)
		if rsp.StatusCode != http.StatusForbidden || eb.Code != "thread_read_job_credential" {
			t.Errorf("GET %s with a job credential = %d %+v, want 403 thread_read_job_credential", p, rsp.StatusCode, eb)
		}
	}
}

// TestTriggerWithoutThreadBlockStillStartsAJob: the engine has a thread queue, but a trigger
// with no `thread:` block keeps one job per event.
func TestTriggerWithoutThreadBlockStillStartsAJob(t *testing.T) {
	r := newThreadRig(t)
	body := `{"room":"A","ref":"x"}`
	resp, raw := invokeTrigger(t, r.s, "push", body, signedHeaders(triggerTestSecret, triggerHTTPNow, body, map[string]string{"X-Delivery": "p1"}))
	var out triggerInvokeResponse
	decodeBytes(t, raw, &out)
	if resp.StatusCode != http.StatusAccepted || out.JobID == "" || out.ThreadID != "" {
		t.Fatalf("push = %d %+v", resp.StatusCode, out)
	}
	if ths, _ := r.cr.Store.ListThreads(jobstore.ThreadFilter{}); len(ths) != 0 {
		t.Fatalf("threads = %d, want 0", len(ths))
	}
}
