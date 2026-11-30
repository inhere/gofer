package jobstore

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
)

func newTestThread(t *testing.T, s *Store, key string) Thread {
	t.Helper()
	th, _, err := s.GetOrCreateThread(Thread{Source: "im", ExternalKey: key, ProjectKey: "demo"})
	if err != nil {
		t.Fatal(err)
	}
	return th
}

func TestGetOrCreateThreadConcurrentSameKeyCreatesOne(t *testing.T) {
	s := openTest(t)
	const n = 16
	var wg sync.WaitGroup
	ids := make([]string, n)
	var created atomic.Int32
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			th, c, err := s.GetOrCreateThread(Thread{Source: "im", ExternalKey: "conv-1"})
			if err != nil {
				t.Errorf("create: %v", err)
				return
			}
			if c {
				created.Add(1)
			}
			ids[i] = th.ID
		}(i)
	}
	wg.Wait()
	if created.Load() != 1 {
		t.Fatalf("created=%d, want exactly 1", created.Load())
	}
	for _, id := range ids {
		if id != ids[0] || id == "" {
			t.Fatalf("ids diverge: %v", ids)
		}
	}
	all, err := s.ListThreads(ThreadFilter{})
	if err != nil || len(all) != 1 {
		t.Fatalf("threads=%d err=%v", len(all), err)
	}
	if all[0].Owner != ThreadOwnerJob || all[0].State != ThreadOpen {
		t.Fatalf("defaults: %+v", all[0])
	}
}

func TestAppendThreadEventSeqAndDedup(t *testing.T) {
	s := openTest(t)
	th := newTestThread(t, s, "c")
	e1, dup, err := s.AppendThreadEvent(th.ID, ThreadEvent{Kind: "msg", Summary: "a", DedupKey: "x1"})
	if err != nil || dup || e1.Seq != 1 || e1.State != ThreadEventPending {
		t.Fatalf("e1=%+v dup=%v err=%v", e1, dup, err)
	}
	e2, dup, err := s.AppendThreadEvent(th.ID, ThreadEvent{Summary: "b"})
	if err != nil || dup || e2.Seq != 2 {
		t.Fatalf("e2=%+v dup=%v err=%v", e2, dup, err)
	}
	again, dup, err := s.AppendThreadEvent(th.ID, ThreadEvent{Summary: "a-again", DedupKey: "x1"})
	if err != nil || !dup || again.Seq != 1 || again.Summary != "a" {
		t.Fatalf("dup=%v again=%+v err=%v", dup, again, err)
	}
	evs, _ := s.ListThreadEvents(th.ID, "")
	if len(evs) != 2 {
		t.Fatalf("events=%d, want 2 (duplicate must not queue)", len(evs))
	}
	other := newTestThread(t, s, "other")
	if _, dup, _ := s.AppendThreadEvent(other.ID, ThreadEvent{DedupKey: "x1"}); dup {
		t.Fatal("dedup key is per thread")
	}
	if _, _, err := s.AppendThreadEvent("th-missing", ThreadEvent{}); err != ErrThreadNotFound {
		t.Fatalf("err=%v", err)
	}
	got, _, _ := s.GetThread(th.ID)
	if got.LastEventAt == 0 {
		t.Fatal("last_event_at not stamped")
	}
}

func TestClaimThreadBatchSingleInflightConcurrent(t *testing.T) {
	s := openTest(t)
	th := newTestThread(t, s, "c")
	for i := 0; i < 5; i++ {
		if _, _, err := s.AppendThreadEvent(th.ID, ThreadEvent{Summary: fmt.Sprint(i)}); err != nil {
			t.Fatal(err)
		}
	}
	const n = 12
	var wg sync.WaitGroup
	var winners, total atomic.Int32
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, evs, _, err := s.ClaimThreadBatch(th.ID, 100, "d1", 0)
			if err != nil {
				t.Errorf("claim: %v", err)
				return
			}
			if len(evs) > 0 {
				winners.Add(1)
				total.Add(int32(len(evs)))
			}
		}()
	}
	wg.Wait()
	if winners.Load() != 1 || total.Load() != 5 {
		t.Fatalf("winners=%d total=%d, want 1 and 5", winners.Load(), total.Load())
	}
	// events arriving while a batch is in flight are not claimed until it settles
	if _, _, err := s.AppendThreadEvent(th.ID, ThreadEvent{Summary: "late"}); err != nil {
		t.Fatal(err)
	}
	if _, evs, limited, _ := s.ClaimThreadBatch(th.ID, 101, "d1", 0); len(evs) != 0 || limited {
		t.Fatalf("claimed during in-flight: %d limited=%v", len(evs), limited)
	}
	ready, _ := s.ListThreadsWithPending()
	if len(ready) != 0 {
		t.Fatalf("thread with in-flight batch must not be listed ready: %+v", ready)
	}
	inflight, _ := s.ListThreadsInflight()
	if len(inflight) != 1 {
		t.Fatalf("inflight=%d", len(inflight))
	}
}

func TestThreadBatchCompleteReleaseAndReclaim(t *testing.T) {
	s := openTest(t)
	th := newTestThread(t, s, "c")
	s.AppendThreadEvent(th.ID, ThreadEvent{Summary: "a"})
	s.AppendThreadEvent(th.ID, ThreadEvent{Summary: "b"})
	b1, evs, _, _ := s.ClaimThreadBatch(th.ID, 10, "d1", 0)
	if len(evs) != 2 || b1 != 1 {
		t.Fatalf("batch=%d evs=%d", b1, len(evs))
	}
	if err := s.SetThreadBatchRef(th.ID, b1, "job-1"); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.ReleaseThreadBatch(th.ID, b1); err != nil || !ok {
		t.Fatalf("release ok=%v err=%v", ok, err)
	}
	pend, _ := s.ListThreadEvents(th.ID, ThreadEventPending)
	if len(pend) != 2 || pend[0].DispatchRef != "" {
		t.Fatalf("after release: %+v", pend)
	}
	if got, _, _ := s.GetThread(th.ID); got.DispatchCount != 0 {
		t.Fatalf("dispatch_count=%d after release", got.DispatchCount)
	}
	b2, evs, _, _ := s.ClaimThreadBatch(th.ID, 11, "d1", 0)
	if len(evs) != 2 || b2 != 2 {
		t.Fatalf("reclaim batch=%d evs=%d", b2, len(evs))
	}
	if ok, _ := s.CompleteThreadBatch(th.ID, b2, 12); !ok {
		t.Fatal("complete changed nothing")
	}
	if ok, _ := s.CompleteThreadBatch(th.ID, b2, 13); ok {
		t.Fatal("second complete must be a no-op")
	}
	done, _ := s.ListThreadEvents(th.ID, ThreadEventDone)
	if len(done) != 2 {
		t.Fatalf("done=%d", len(done))
	}
	s.AppendThreadEvent(th.ID, ThreadEvent{Summary: "c"})
	ready, _ := s.ListThreadsWithPending()
	if len(ready) != 1 || ready[0].ID != th.ID {
		t.Fatalf("ready=%+v", ready)
	}
}

func TestClaimThreadBatchDailyLimit(t *testing.T) {
	s := openTest(t)
	th := newTestThread(t, s, "c")
	for i := 0; i < 2; i++ {
		s.AppendThreadEvent(th.ID, ThreadEvent{Summary: "x"})
		b, evs, limited, err := s.ClaimThreadBatch(th.ID, 10, "d1", 2)
		if err != nil || limited || len(evs) == 0 {
			t.Fatalf("claim %d: evs=%d limited=%v err=%v", i, len(evs), limited, err)
		}
		s.CompleteThreadBatch(th.ID, b, 11)
	}
	s.AppendThreadEvent(th.ID, ThreadEvent{Summary: "over"})
	_, evs, limited, _ := s.ClaimThreadBatch(th.ID, 12, "d1", 2)
	if len(evs) != 0 || !limited {
		t.Fatalf("over limit: evs=%d limited=%v", len(evs), limited)
	}
	if pend, _ := s.ListThreadEvents(th.ID, ThreadEventPending); len(pend) != 1 {
		t.Fatal("event must stay pending when limited")
	}
	if lim, _ := s.ListThreadsLimited(); len(lim) != 1 || lim[0].LimitedAt != 12 {
		t.Fatalf("limited list: %+v", lim)
	}
	if _, evs, limited, _ := s.ClaimThreadBatch(th.ID, 13, "d2", 2); len(evs) != 1 || limited {
		t.Fatalf("next day: evs=%d limited=%v", len(evs), limited)
	}
	if lim, _ := s.ListThreadsLimited(); len(lim) != 0 {
		t.Fatalf("limit mark must clear after a claim: %+v", lim)
	}
}

func TestThreadListFiltersAndUpdates(t *testing.T) {
	s := openTest(t)
	a, _, _ := s.GetOrCreateThread(Thread{Source: "im", ExternalKey: "a", ProjectKey: "p1", Owner: "seat:x"})
	s.GetOrCreateThread(Thread{Source: "im", ExternalKey: "b", ProjectKey: "p2"})
	if got, _ := s.ListThreads(ThreadFilter{Owner: "seat:x"}); len(got) != 1 || got[0].ID != a.ID {
		t.Fatalf("owner filter: %+v", got)
	}
	if got, _ := s.ListThreads(ThreadFilter{ProjectKey: "p2"}); len(got) != 1 {
		t.Fatalf("project filter: %+v", got)
	}
	if err := s.UpdateThreadState(a.ID, ThreadClosed); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.ListThreads(ThreadFilter{State: ThreadClosed}); len(got) != 1 {
		t.Fatalf("state filter: %+v", got)
	}
	if err := s.UpdateThreadState(a.ID, "bogus"); err == nil {
		t.Fatal("bogus state accepted")
	}
	if err := s.UpdateThreadState("th-none", ThreadIdle); err != ErrThreadNotFound {
		t.Fatalf("err=%v", err)
	}
	if got, ok, _ := s.GetThreadByKey("im", "a"); !ok || got.State != ThreadClosed {
		t.Fatalf("by key: %+v", got)
	}
}

func TestWorkLinkThreadAndPRKinds(t *testing.T) {
	s := openTest(t)
	w, err := s.CreateWorkItem(WorkItemInput{Title: "t"})
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{WorkLinkThread, WorkLinkPR} {
		if _, err := s.AddWorkLink(w.ID, k, "ref-"+k, "human:a"); err != nil {
			t.Fatalf("%s link: %v", k, err)
		}
	}
}
