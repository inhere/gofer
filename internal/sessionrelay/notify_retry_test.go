package sessionrelay

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/gookit/goutil/x/assert"

	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/testutil/wait"
)

// retryFake is notifyFake made safe for the retry timers' goroutines: failFirst sends
// fail (the way a messenger job lost behind an upgrade drain does), later ones succeed.
type retryFake struct {
	mu        sync.Mutex
	failFirst int
	calls     int
	delivered int
}

func (f *retryFake) SubmitMessenger(_, _, _ string, _ []string, _, _ string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.calls <= f.failFirst {
		return "", errors.New("server upgrade is draining new work")
	}
	f.delivered++
	return "messenger-job-r", nil
}

func (f *retryFake) MessengerJob(string) (bool, string, int, string, string, error) {
	return true, "done", 0, "已发送", "已发送", nil
}

func (f *retryFake) counts() (calls, delivered int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls, f.delivered
}

func fastRetry(s *Service) {
	s.SetJobEndRetryDelays([]time.Duration{5 * time.Millisecond, 5 * time.Millisecond, 5 * time.Millisecond}, 5*time.Millisecond)
}

func retrySetup(t *testing.T, sid, jobID string, failFirst int) (*Service, *retryFake, JobEndedNotice) {
	t.Helper()
	s := newSvc(t)
	fastRetry(s)
	t.Cleanup(func() { s.CloseJobEndRetries(5 * time.Second) })
	f := &retryFake{failFirst: failFirst}
	s.SetMessenger(f)
	notifySession(t, s, sid)
	if _, err := s.store.AddSessionJobWatch(sid, jobID); err != nil {
		t.Fatal(err)
	}
	return s, f, JobEndedNotice{TargetSession: sid, JobID: jobID, Status: "done"}
}

func watchCount(t *testing.T, s *Service, sid string) int {
	t.Helper()
	ws, err := s.store.ListSessionJobWatches(sid)
	assert.NoErr(t, err)
	return len(ws)
}

// (a) a failed first send is retried and delivered exactly once.
func TestJobEndNoticeRetriedAfterFailedSend(t *testing.T) {
	s, f, n := retrySetup(t, "sid-r1", "job-r1", 2)
	assert.NoErr(t, s.NotifyJobEndedReliably(context.Background(), n))
	wait.Until(t, 10*time.Second, "notice delivered by a retry", func() bool {
		_, d := f.counts()
		return d == 1 && watchCount(t, s, "sid-r1") == 0
	})
	// No later attempt may send a second copy.
	time.Sleep(50 * time.Millisecond) // negative check: the retry table must stay quiet
	calls, delivered := f.counts()
	assert.Eq(t, 3, calls)
	assert.Eq(t, 1, delivered)
}

// A notice that keeps failing is given up after the bounded backoff, and the watch
// stays so the hook path can still report it.
func TestJobEndNoticeGivesUpAfterBoundedRetries(t *testing.T) {
	s, f, n := retrySetup(t, "sid-r2", "job-r2", 1000)
	assert.NoErr(t, s.NotifyJobEndedReliably(context.Background(), n))
	wait.Until(t, 10*time.Second, "all attempts made", func() bool {
		c, _ := f.counts()
		return c == 4 // first send + 3 retries
	})
	time.Sleep(50 * time.Millisecond) // negative check: no attempt beyond the backoff
	calls, delivered := f.counts()
	assert.Eq(t, 4, calls)
	assert.Eq(t, 0, delivered)
	assert.Eq(t, 1, watchCount(t, s, "sid-r2"))
}

// (b) a notice pending when the server stopped is delivered after a restart: a new
// Service over the same store re-arms it from the watch row.
func TestJobEndNoticeRecoveredAfterRestart(t *testing.T) {
	s, f, n := retrySetup(t, "sid-r3", "job-r3", 1000)
	s.SetJobEndRetryDelays([]time.Duration{time.Hour}, time.Hour)
	assert.NoErr(t, s.NotifyJobEndedReliably(context.Background(), n))
	s.CloseJobEndRetries(5 * time.Second) // the old process stops with its timer pending
	assert.Eq(t, 1, watchCount(t, s, "sid-r3"))
	assert.Eq(t, 1, f.calls)

	s2 := NewService(s.store)
	fastRetry(s2)
	t.Cleanup(func() { s2.CloseJobEndRetries(5 * time.Second) })
	f2 := &retryFake{}
	s2.SetMessenger(f2)
	armed := s2.RecoverJobEndNotices(func(sid, jobID string) (JobEndedNotice, bool) {
		if jobID != "job-r3" {
			return JobEndedNotice{}, false
		}
		return JobEndedNotice{TargetSession: sid, JobID: jobID, Status: "done"}, true
	})
	assert.Eq(t, 1, armed)
	wait.Until(t, 10*time.Second, "notice delivered after restart", func() bool {
		_, d := f2.counts()
		return d == 1 && watchCount(t, s2, "sid-r3") == 0
	})
	// A watch the resolver rejects (job still running / never asked) is not touched.
	if _, err := s2.store.AddSessionJobWatch("sid-r3", "job-other"); err != nil {
		t.Fatal(err)
	}
	assert.Eq(t, 0, s2.RecoverJobEndNotices(func(string, string) (JobEndedNotice, bool) { return JobEndedNotice{}, false }))
}

// (d) the hook path delivered it first: the watch is gone, so no retry sends a copy.
func TestJobEndNoticeNotRetriedWhenHookDeliveredFirst(t *testing.T) {
	s, f, n := retrySetup(t, "sid-r4", "job-r4", 1)
	s.SetJobEndRetryDelays([]time.Duration{200 * time.Millisecond}, 0)
	assert.NoErr(t, s.NotifyJobEndedReliably(context.Background(), n)) // fails, retry armed
	// The Stop hook's catch-up claims the watch before the retry fires.
	claimed, err := s.store.RemoveSessionJobWatch("sid-r4", "job-r4")
	assert.NoErr(t, err)
	assert.True(t, claimed)
	wait.Until(t, 10*time.Second, "retry table drained", func() bool {
		s.jobEnd.mu.Lock()
		defer s.jobEnd.mu.Unlock()
		return len(s.jobEnd.pending) == 0
	})
	calls, delivered := f.counts()
	assert.Eq(t, 1, calls, "the retry must not even start a messenger")
	assert.Eq(t, 0, delivered)
}

// A session that ended while the retry waited is not messaged.
func TestJobEndNoticeRetryStopsWhenSessionEnded(t *testing.T) {
	s, f, n := retrySetup(t, "sid-r5", "job-r5", 1)
	s.SetJobEndRetryDelays([]time.Duration{200 * time.Millisecond}, 0)
	assert.NoErr(t, s.NotifyJobEndedReliably(context.Background(), n))
	if _, err := s.store.SetSessionState("sid-r5", jobstore.SessionEnded); err != nil {
		t.Fatal(err)
	}
	wait.Until(t, 10*time.Second, "retry table drained", func() bool {
		s.jobEnd.mu.Lock()
		defer s.jobEnd.mu.Unlock()
		return len(s.jobEnd.pending) == 0
	})
	calls, _ := f.counts()
	assert.Eq(t, 1, calls)
}

// Close stops pending timers: nothing fires afterwards.
func TestJobEndRetriesStopOnClose(t *testing.T) {
	s, f, n := retrySetup(t, "sid-r6", "job-r6", 1000)
	s.SetJobEndRetryDelays([]time.Duration{20 * time.Millisecond}, 0)
	assert.NoErr(t, s.NotifyJobEndedReliably(context.Background(), n))
	s.CloseJobEndRetries(5 * time.Second)
	time.Sleep(100 * time.Millisecond) // negative check: a stopped timer must not fire
	calls, _ := f.counts()
	assert.Eq(t, 1, calls)
}
