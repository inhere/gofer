package trigger

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/jobstore"
)

// storeQueue is a ThreadQueue that only appends to the store (no scheduler).
type storeQueue struct {
	store *jobstore.Store
	mu    sync.Mutex
	calls int
}

func (q *storeQueue) Enqueue(id string, ev jobstore.ThreadEvent) (jobstore.ThreadEvent, bool, error) {
	q.mu.Lock()
	q.calls++
	q.mu.Unlock()
	return q.store.AppendThreadEvent(id, ev)
}

func threadFixture(t *testing.T, th *config.TriggerThreadConfig) (*fixture, *storeQueue) {
	t.Helper()
	cfg := testCfg(func(tc *config.TriggerConfig) { tc.Thread = th })
	f := newFixture(t, cfg)
	q := &storeQueue{store: f.store}
	f.eng.SetThreadQueue(q)
	return f, q
}

func (f *fixture) invokeEvent(t *testing.T, id, body string) Result {
	t.Helper()
	res, err := f.eng.Invoke(context.Background(), f.req(body, map[string]string{"Idempotency-Key": id}))
	if err != nil {
		t.Fatalf("invoke %s: %v", id, err)
	}
	return res
}

func TestThreadTriggerSameKeyOneThreadOneWorkItem(t *testing.T) {
	f, q := threadFixture(t, &config.TriggerThreadConfig{Key: "{{body.room}}"})
	var ids []string
	for i := 1; i <= 3; i++ {
		res := f.invokeEvent(t, "e"+strconv.Itoa(i), `{"room":"A","ref":"r`+strconv.Itoa(i)+`"}`)
		if res.JobID != "" || res.ThreadID == "" {
			t.Fatalf("event %d: res=%+v", i, res)
		}
		ids = append(ids, res.ThreadID)
	}
	if ids[0] != ids[1] || ids[1] != ids[2] {
		t.Fatalf("thread ids differ: %v", ids)
	}
	if f.subs.Load() != 0 {
		t.Fatalf("a threaded trigger submitted %d job(s) directly", f.subs.Load())
	}
	ths, _ := f.store.ListThreads(jobstore.ThreadFilter{})
	if len(ths) != 1 || ths[0].Source != "push" || ths[0].ExternalKey != "A" || ths[0].ProjectKey != "demo" || ths[0].Owner != "job" {
		t.Fatalf("threads = %+v", ths)
	}
	if ths[0].WorkItemID == "" {
		t.Fatal("thread has no work item")
	}
	links, err := f.store.ListWorkLinks(ths[0].WorkItemID)
	if err != nil || len(links) != 1 || links[0].Kind != jobstore.WorkLinkThread || links[0].Ref != ths[0].ID {
		t.Fatalf("links = %+v err=%v", links, err)
	}
	evs, _ := f.store.ListThreadEvents(ths[0].ID, jobstore.ThreadEventPending)
	if len(evs) != 3 || !strings.Contains(evs[2].Summary, "ref=r3") {
		t.Fatalf("events = %+v", evs)
	}
	if q.calls != 3 {
		t.Fatalf("enqueue calls = %d", q.calls)
	}
	// One work item only, with the creation noted in its journal.
	items, _ := f.store.ListWorkItems(jobstore.WorkListOpts{})
	if len(items) != 1 {
		t.Fatalf("work items = %d", len(items))
	}
	j, _ := f.store.ListWorkJournal(ths[0].WorkItemID, 50, 0)
	found := false
	for _, e := range j {
		if strings.Contains(e.Text, "push") && strings.Contains(e.Text, "A") {
			found = true
		}
	}
	if !found {
		t.Fatalf("journal lacks the source note: %+v", j)
	}
}

func TestThreadTriggerDifferentKeysTwoThreads(t *testing.T) {
	f, _ := threadFixture(t, &config.TriggerThreadConfig{Key: "{{body.room}}"})
	f.invokeEvent(t, "e1", `{"room":"A","ref":"x"}`)
	f.invokeEvent(t, "e2", `{"room":"B","ref":"x"}`)
	ths, _ := f.store.ListThreads(jobstore.ThreadFilter{})
	if len(ths) != 2 {
		t.Fatalf("threads = %d, want 2", len(ths))
	}
	items, _ := f.store.ListWorkItems(jobstore.WorkListOpts{})
	if len(items) != 2 {
		t.Fatalf("work items = %d, want 2", len(items))
	}
}

func TestThreadTriggerRedeliveryIsNotQueuedTwice(t *testing.T) {
	f, _ := threadFixture(t, &config.TriggerThreadConfig{Key: "{{body.room}}"})
	f.invokeEvent(t, "e1", `{"room":"A","ref":"x"}`)
	res := f.invokeEvent(t, "e1", `{"room":"A","ref":"x"}`)
	if !res.Duplicate {
		t.Fatalf("redelivery not flagged: %+v", res)
	}
	ths, _ := f.store.ListThreads(jobstore.ThreadFilter{})
	evs, _ := f.store.ListThreadEvents(ths[0].ID, jobstore.ThreadEventPending)
	if len(evs) != 1 {
		t.Fatalf("events = %d, want 1", len(evs))
	}
}

func TestThreadTriggerOwnerAndConfigOwnerChange(t *testing.T) {
	f, _ := threadFixture(t, &config.TriggerThreadConfig{Key: "{{body.room}}", Owner: "seat:reviewer"})
	f.invokeEvent(t, "e1", `{"room":"A","ref":"x"}`)
	ths, _ := f.store.ListThreads(jobstore.ThreadFilter{})
	if ths[0].Owner != "seat:reviewer" {
		t.Fatalf("owner = %q", ths[0].Owner)
	}
	f.eng.cfg.Server.Triggers[0].Thread.Owner = "session:s-1"
	f.invokeEvent(t, "e2", `{"room":"A","ref":"x"}`)
	got, _, _ := f.store.GetThread(ths[0].ID)
	if got.Owner != "session:s-1" {
		t.Fatalf("owner after reload = %q", got.Owner)
	}
}

func TestThreadTriggerUnresolvedKeyFallsBackToJob(t *testing.T) {
	f, q := threadFixture(t, &config.TriggerThreadConfig{Key: "{{body.room}}"})
	res := f.invokeEvent(t, "e1", `{"ref":"x"}`)
	if res.JobID == "" || res.ThreadID != "" || f.subs.Load() != 1 || q.calls != 0 {
		t.Fatalf("res=%+v subs=%d calls=%d", res, f.subs.Load(), q.calls)
	}
	if ths, _ := f.store.ListThreads(jobstore.ThreadFilter{}); len(ths) != 0 {
		t.Fatalf("threads = %d", len(ths))
	}
}

func TestThreadTriggerWithoutThreadBlockStaysOnJobPath(t *testing.T) {
	f, q := threadFixture(t, nil)
	res := f.invokeEvent(t, "e1", `{"room":"A","ref":"x"}`)
	if res.JobID != "job-1" || res.ThreadID != "" || q.calls != 0 {
		t.Fatalf("res=%+v calls=%d", res, q.calls)
	}
	if ths, _ := f.store.ListThreads(jobstore.ThreadFilter{}); len(ths) != 0 {
		t.Fatalf("threads = %d", len(ths))
	}
}

func TestThreadTriggerWithoutQueueSubmitsJob(t *testing.T) {
	cfg := testCfg(func(tc *config.TriggerConfig) { tc.Thread = &config.TriggerThreadConfig{Key: "{{body.room}}"} })
	f := newFixture(t, cfg)
	res := f.invokeEvent(t, "e1", `{"room":"A","ref":"x"}`)
	if res.JobID == "" || res.ThreadID != "" {
		t.Fatalf("res=%+v", res)
	}
}

func TestThreadTriggerDingTalkGroupsByConversation(t *testing.T) {
	f := newIMFix(t, "dingtalk", func(tc *config.TriggerConfig) { tc.Thread = &config.TriggerThreadConfig{} })
	q := &storeQueue{store: f.eng.store}
	f.eng.SetThreadQueue(q)
	body := imFixtureBody(t, "dingtalk", "text_message.json")
	ctx := context.Background()
	r1, err := f.eng.Invoke(ctx, ddReq(body))
	if err != nil || r1.ThreadID == "" || r1.JobID != "" {
		t.Fatalf("first: %+v %v", r1, err)
	}
	r2, err := f.eng.Invoke(ctx, ddReq(strings.Replace(body, "msg-dd-0001", "msg-dd-0002", 1)))
	if err != nil || r2.ThreadID != r1.ThreadID {
		t.Fatalf("second: %+v %v", r2, err)
	}
	other := strings.Replace(strings.Replace(body, "msg-dd-0001", "msg-dd-0003", 1), "cid-demo-room", "cid-other-room", 1)
	r3, err := f.eng.Invoke(ctx, ddReq(other))
	if err != nil || r3.ThreadID == "" || r3.ThreadID == r1.ThreadID {
		t.Fatalf("third: %+v %v", r3, err)
	}
	th, _, _ := f.eng.store.GetThread(r1.ThreadID)
	if th.ExternalKey != "cid-demo-room" {
		t.Fatalf("key = %q", th.ExternalKey)
	}
	evs, _ := f.eng.store.ListThreadEvents(r1.ThreadID, jobstore.ThreadEventPending)
	if len(evs) != 2 || evs[0].Kind != "message" || !strings.Contains(evs[0].Summary, "Alice Example: build the widget") {
		t.Fatalf("events = %+v", evs)
	}
	if len(f.submitted()) != 0 {
		t.Fatalf("an IM thread trigger submitted jobs: %d", len(f.submitted()))
	}
}

func TestThreadTriggerIMWithoutThreadBlockStillSubmitsJob(t *testing.T) {
	f := newIMFix(t, "dingtalk", nil)
	q := &storeQueue{store: f.eng.store}
	f.eng.SetThreadQueue(q)
	res, err := f.eng.Invoke(context.Background(), ddReq(imFixtureBody(t, "dingtalk", "text_message.json")))
	if err != nil || res.JobID == "" || res.ThreadID != "" || q.calls != 0 {
		t.Fatalf("res=%+v err=%v calls=%d", res, err, q.calls)
	}
}

func TestRenderThreadKey(t *testing.T) {
	look := map[string]string{"a": "x y", "b": "z"}
	res := func(ref string) (string, bool) { v, ok := look[ref]; return v, ok }
	if k, ok := renderThreadKey("p-{{a}}-{{ b }}", res); !ok || k != "p-x y-z" {
		t.Fatalf("got %q %v", k, ok)
	}
	if _, ok := renderThreadKey("{{missing}}", res); ok {
		t.Fatal("missing ref accepted")
	}
	if _, ok := renderThreadKey("", res); ok {
		t.Fatal("empty template accepted")
	}
	long := strings.Repeat("é", 300)
	look["a"] = long
	k, ok := renderThreadKey("{{a}}", res)
	if !ok || len(k) > config.MaxThreadKeyBytes {
		t.Fatalf("long key len=%d ok=%v", len(k), ok)
	}
	k2, _ := renderThreadKey("{{a}}", res)
	if k != k2 {
		t.Fatal("long key is not stable")
	}
}

func TestThreadTriggerGitHubKeyIsRepositoryAndNumber(t *testing.T) {
	f := newGHFix(t, func(tc *config.TriggerConfig) { tc.Thread = &config.TriggerThreadConfig{} })
	q := &storeQueue{store: f.eng.store}
	f.eng.SetThreadQueue(q)
	body := ghFixtureBody(t, "pull_request_opened.json")
	res, err := f.eng.Invoke(context.Background(), ghReq("pull_request", "d-1", body))
	if err != nil || res.ThreadID == "" || res.JobID != "" {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	th, _, _ := f.eng.store.GetThread(res.ThreadID)
	if !strings.Contains(th.ExternalKey, "#") || strings.Contains(th.ExternalKey, "{{") {
		t.Fatalf("key = %q", th.ExternalKey)
	}
	evs, _ := f.eng.store.ListThreadEvents(th.ID, jobstore.ThreadEventPending)
	if len(evs) != 1 || evs[0].Kind != "pull_request.opened" || !strings.HasPrefix(evs[0].Summary, "pull_request.opened ") {
		t.Fatalf("events = %+v", evs)
	}
	if len(f.submitted()) != 0 {
		t.Fatal("a threaded github trigger submitted a job")
	}
}

func TestThreadTriggerGitHubWithoutNumberFallsBackToJob(t *testing.T) {
	f := newGHFix(t, func(tc *config.TriggerConfig) {
		tc.Thread = &config.TriggerThreadConfig{}
		tc.GitHub.Events = append(tc.GitHub.Events, "push")
	})
	q := &storeQueue{store: f.eng.store}
	f.eng.SetThreadQueue(q)
	res, err := f.eng.Invoke(context.Background(), ghReq("push", "d-2", ghFixtureBody(t, "push.json")))
	if err != nil {
		t.Fatal(err)
	}
	if res.ThreadID != "" || res.JobID == "" || q.calls != 0 {
		t.Fatalf("res=%+v calls=%d", res, q.calls)
	}
}
