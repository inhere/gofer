package thread

import (
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/inhere/gofer/internal/job"
	"github.com/inhere/gofer/internal/jobstore"
)

// failingBuilder makes the batch job builder fail while fail is set (a trigger that was
// removed, or an owner that lost its permission).
func failingBuilder(r *rig, fail *atomic.Bool, calls *atomic.Int32) {
	r.sch.d.JobRequest = func(th jobstore.Thread, input string, batch int64) (job.JobRequest, error) {
		calls.Add(1)
		if fail.Load() {
			return job.JobRequest{}, errors.New("trigger \"gone\" is not available")
		}
		return job.JobRequest{ProjectKey: th.ProjectKey, Prompt: input}, nil
	}
}

func TestBatchGivenUpAfterRepeatedBuildFailures(t *testing.T) {
	r := newRig(t, Params{MergeWindowSec: -1})
	var fail atomic.Bool
	var calls atomic.Int32
	fail.Store(true)
	failingBuilder(r, &fail, &calls)
	th := r.thread("job")
	r.enqueue(th, "one")
	r.enqueue(th, "two")
	for i := 0; i < MaxDispatchFailures+3; i++ {
		r.clock.Advance(r.sch.d.RetryDelay)
	}
	if n := calls.Load(); n != MaxDispatchFailures {
		t.Fatalf("builder called %d times, want %d and then no more retries", n, MaxDispatchFailures)
	}
	if got := r.events(th, jobstore.ThreadEventDropped); len(got) != 2 {
		t.Fatalf("dropped=%+v", got)
	}
	if got := r.events(th, jobstore.ThreadEventPending); len(got) != 0 {
		t.Fatalf("pending=%+v", got)
	}
	cur, _, _ := r.store.GetThread(th.ID)
	if cur.DroppedAt == 0 || cur.DropCount != 2 || cur.DropNote == "" || cur.DispatchCount != 0 {
		t.Fatalf("thread=%+v", cur)
	}
	if lst, _ := r.store.ListThreadsDropped(); len(lst) != 1 || lst[0].ID != th.ID {
		t.Fatalf("dropped list=%+v", lst)
	}
	// Restored: the next event of the thread is sent as usual and clears the mark.
	fail.Store(false)
	r.enqueue(th, "three")
	if n := r.host.submitCount(); n != 1 {
		t.Fatalf("submits=%d after the trigger was restored", n)
	}
	cur, _, _ = r.store.GetThread(th.ID)
	if cur.DroppedAt != 0 || cur.DropCount != 0 || cur.DropNote != "" {
		t.Fatalf("mark not cleared: %+v", cur)
	}
}

func TestBatchGivenUpWhenFirstFailureIsTooOld(t *testing.T) {
	r := newRig(t, Params{MergeWindowSec: -1})
	r.sch.d.RetryDelay = 20 * time.Minute
	var fail atomic.Bool
	var calls atomic.Int32
	fail.Store(true)
	failingBuilder(r, &fail, &calls)
	th := r.thread("job")
	r.enqueue(th, "one")
	r.clock.Advance(20 * time.Minute)
	r.clock.Advance(20 * time.Minute)
	if got := r.events(th, jobstore.ThreadEventDropped); len(got) != 1 {
		t.Fatalf("dropped=%+v after calls=%d", got, calls.Load())
	}
}

func TestSuccessfulBuildResetsFailureCount(t *testing.T) {
	r := newRig(t, Params{MergeWindowSec: -1})
	var fail atomic.Bool
	var calls atomic.Int32
	fail.Store(true)
	failingBuilder(r, &fail, &calls)
	th := r.thread("job")
	r.enqueue(th, "one")
	for i := 0; i < MaxDispatchFailures-2; i++ {
		r.clock.Advance(r.sch.d.RetryDelay)
	}
	fail.Store(false)
	r.clock.Advance(r.sch.d.RetryDelay)
	if n := r.host.submitCount(); n != 1 {
		t.Fatalf("submits=%d, want the batch sent once the builder recovered", n)
	}
	r.finish("j1")
	// A fresh run of failures starts from zero: one short of the limit is not enough.
	fail.Store(true)
	r.enqueue(th, "two")
	for i := 0; i < MaxDispatchFailures-2; i++ {
		r.clock.Advance(r.sch.d.RetryDelay)
	}
	if got := r.events(th, jobstore.ThreadEventDropped); len(got) != 0 {
		t.Fatalf("dropped=%+v, the counter should have been reset", got)
	}
	if got := r.events(th, jobstore.ThreadEventPending); len(got) != 1 {
		t.Fatalf("pending=%+v", got)
	}
}
