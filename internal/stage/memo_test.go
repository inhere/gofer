package stage

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/project"
	"github.com/inhere/gofer/internal/testutil/wait"
)

// countGit makes the service's git runner count its runs; the counter is returned.
func countGit(svc *Service) *atomic.Int64 {
	var n atomic.Int64
	svc.git = func(dir string, capBytes int, args ...string) (string, error) {
		n.Add(1)
		return project.GitRO(dir, capBytes, args...)
	}
	return &n
}

// TestWaitingVerifyReadsGitOnceAcrossViews: a flow at its verify step with a failed run is read
// by every today / inbox view; the commit ancestry behind the card never changes, so the second
// and later views run no git at all while the card stays.
func TestWaitingVerifyReadsGitOnceAcrossViews(t *testing.T) {
	w := newVerifyWorld(t)
	w.tick()
	w.run("wf-failed", "verify", jobstore.WorkflowFailed, w.c1)
	runs := countGit(w.svc)

	first, err := w.svc.Waiting(nil)
	if err != nil || len(first) != 1 || first[0].Kind != WaitVerifyFailed {
		t.Fatalf("first view: %+v %v", first, err)
	}
	afterFirst := runs.Load()
	if afterFirst == 0 {
		t.Fatalf("the first view should have asked git")
	}
	for i := 0; i < 5; i++ {
		again, err := w.svc.Waiting(nil)
		if err != nil || len(again) != 1 || again[0].Kind != WaitVerifyFailed {
			t.Fatalf("view %d: %+v %v", i, again, err)
		}
	}
	if got := runs.Load(); got != afterFirst {
		t.Fatalf("later views ran git again: %d runs after the first view, %d after five more", afterFirst, got)
	}
}

// TestWaitingScopeNarrowsASharedDerivation: the scope only filters; a scoped view still lists
// exactly its own project's flows.
func TestWaitingScopeNarrowsASharedDerivation(t *testing.T) {
	f := newFix(t)
	id := f.item(TemplateFeature)
	f.stageAt(id, StepReview)
	if got := waitingKinds(t, f, func(p string) bool { return p == "p" }); got[id] != WaitReview {
		t.Fatalf("own project: %v", got)
	}
	if got := waitingKinds(t, f, func(p string) bool { return p == "other" }); len(got) != 0 {
		t.Fatalf("another project: %v", got)
	}
}

// TestFlightSharesConcurrentCalls: callers that arrive while a run is in progress share its
// answer; once it is over the next call computes again (nothing is cached).
func TestFlightSharesConcurrentCalls(t *testing.T) {
	var f flight[int]
	var runs atomic.Int64
	release := make(chan struct{})
	fn := func() (int, error) {
		runs.Add(1)
		<-release
		return 7, nil
	}
	var wg sync.WaitGroup
	results := make([]int, 4)
	for i := range results {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i], _ = f.do("k", fn)
		}()
	}
	wait.Until(t, 10*time.Second, "the other three callers joined the one run", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		c := f.calls["k"]
		return c != nil && c.shared == 3
	})
	close(release)
	wg.Wait()
	for i, v := range results {
		if v != 7 {
			t.Fatalf("result %d = %d", i, v)
		}
	}
	if got := runs.Load(); got != 1 {
		t.Fatalf("computed %d times for concurrent callers, want 1", got)
	}
	again, err := f.do("k", func() (int, error) { runs.Add(1); return 9, errors.New("boom") })
	if again != 9 || err == nil || runs.Load() != 2 {
		t.Fatalf("a call after the run must compute afresh: %d %v runs=%d", again, err, runs.Load())
	}
}

// TestMemoExpiresAfterTTL: a memo with a lifetime answers until it elapses; without one it keeps
// the entry.
func TestMemoExpiresAfterTTL(t *testing.T) {
	var m memo[string, int]
	t0 := time.Unix(1000, 0)
	m.put("a", 1, t0)
	if v, ok := m.get("a", t0.Add(30*time.Second), time.Minute); !ok || v != 1 {
		t.Fatalf("within ttl: %d %v", v, ok)
	}
	if _, ok := m.get("a", t0.Add(time.Minute), time.Minute); ok {
		t.Fatalf("entry should have expired")
	}
	if v, ok := m.get("a", t0.Add(100*time.Hour), 0); !ok || v != 1 {
		t.Fatalf("ttl 0 keeps the entry: %d %v", v, ok)
	}
}

// TestVerifyRepoForIsKeptBetweenSubmits: without a flow, each submit of the verify template used
// to walk the project root and run git in every nested repository; the answer is kept.
func TestVerifyRepoForIsKeptBetweenSubmits(t *testing.T) {
	f := newFix(t)
	c := f.commit("a.txt", "x\n")
	runs := countGit(f.svc)
	for i := 0; i < 4; i++ {
		if got := f.svc.VerifyRepoFor("p", c); got != "" {
			t.Fatalf("root holds the commit, repo = %q", got)
		}
	}
	if got := runs.Load(); got != 1 {
		t.Fatalf("git ran %d times for four submits, want 1", got)
	}
}

// TestDocHintScanIsSharedByConcurrentBeats: when a repository's cached hint answer expires, the
// beats arriving together run one scan between them.
func TestDocHintScanIsSharedByConcurrentBeats(t *testing.T) {
	f := newFix(t)
	f.commit("docs/design/d.md", "# d\n\ngofer-1 design\n")
	var runs atomic.Int64
	started, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	f.svc.git = func(dir string, capBytes int, args ...string) (string, error) {
		if len(args) > 0 && args[0] == "log" {
			runs.Add(1)
			once.Do(func() { close(started) })
			<-release
		}
		return project.GitRO(dir, capBytes, args...)
	}
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			f.svc.cachedDocHints(f.repo)
		}()
	}
	<-started
	wait.Until(t, 10*time.Second, "the other beats joined the scan", func() bool {
		f.svc.hintFlight.mu.Lock()
		defer f.svc.hintFlight.mu.Unlock()
		c := f.svc.hintFlight.calls[f.repo]
		return c != nil && c.shared == 3
	})
	close(release)
	wg.Wait()
	if got := runs.Load(); got != 1 {
		t.Fatalf("git log ran %d times for four concurrent beats, want 1", got)
	}
}
