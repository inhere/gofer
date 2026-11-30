package thread

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/inhere/gofer/internal/job"
	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/testutil/wait"
)

// TestJobEventBurstScansNeverOverlapAndEndWithAFinalScan: a burst of job events marks one
// pending scan for the resident worker; scans never run side by side, and an event that
// arrives while a scan runs makes the worker scan once more, so the batch whose job ended
// meanwhile is settled.
func TestJobEventBurstScansNeverOverlapAndEndWithAFinalScan(t *testing.T) {
	r := newRig(t, Params{MergeWindowSec: -1})
	th := r.thread("job")
	r.enqueue(th, "first")
	if r.host.submitCount() != 1 {
		t.Fatalf("submits=%d", r.host.submitCount())
	}
	var running, maxRunning, scans atomic.Int32
	gate := make(chan struct{})
	reached := make(chan struct{})
	var once sync.Once
	r.sch.scanProbe = func(begin bool) {
		if begin {
			n := running.Add(1)
			for {
				m := maxRunning.Load()
				if n <= m || maxRunning.CompareAndSwap(m, n) {
					break
				}
			}
			scans.Add(1)
			return
		}
		running.Add(-1)
		once.Do(func() {
			close(reached)
			<-gate
		})
	}
	r.sch.JobEvent("j1", job.EventJobTerminal, nil)
	<-reached // scan 1 finished its work and is held
	// The job ends and a burst of events arrives while the worker is busy.
	r.host.set("j1", func(j *job.JobResult) { j.Status = job.StatusDone })
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r.sch.JobEvent("j1", job.EventJobTerminal, nil)
		}()
	}
	wg.Wait()
	close(gate)
	wait.Until(t, 5*time.Second, "batch settled by the follow-up scan", func() bool {
		return len(r.events(th, jobstore.ThreadEventDone)) == 1
	})
	wait.Until(t, 5*time.Second, "scans drained", func() bool { return scans.Load() >= 2 && running.Load() == 0 })
	if maxRunning.Load() != 1 {
		t.Fatalf("scans overlapped: max concurrent=%d", maxRunning.Load())
	}
	if n := scans.Load(); n > 3 {
		t.Fatalf("a burst of 50 events must coalesce, got %d scans", n)
	}
}

// TestJobEventWithoutThreadTriggersDoesNotScan: with no trigger carrying a `thread:` block
// the observer neither marks a scan nor starts the worker.
func TestJobEventWithoutThreadTriggersDoesNotScan(t *testing.T) {
	r := newRig(t, Params{MergeWindowSec: -1})
	var scans atomic.Int32
	r.sch.scanProbe = func(begin bool) {
		if begin {
			scans.Add(1)
		}
	}
	r.sch.d.Active = func() bool { return false }
	for i := 0; i < 10; i++ {
		r.sch.JobEvent("j1", job.EventJobTerminal, nil)
	}
	r.sch.Stop()
	if scans.Load() != 0 {
		t.Fatalf("scans=%d, want 0", scans.Load())
	}
	r.sch.mu.Lock()
	on := r.sch.workerOn
	r.sch.mu.Unlock()
	if on {
		t.Fatal("worker started although no thread trigger exists")
	}
}
