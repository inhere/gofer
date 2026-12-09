package serve

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/inhere/gofer/internal/guest"
	"github.com/inhere/gofer/internal/testutil/wait"
)

type countingSweeper struct{ n atomic.Int64 }

func (c *countingSweeper) Sweep(context.Context) guest.SweepResult {
	c.n.Add(1)
	return guest.SweepResult{}
}

// TestGuestLoopSweepsAtStartAndEveryTick: the loop sweeps once at startup, again on each tick, and
// stops (waiting for the sweep in flight) when asked to.
func TestGuestLoopSweepsAtStartAndEveryTick(t *testing.T) {
	sw := &countingSweeper{}
	stop := make(chan struct{})
	waitLoop := startGuestLoop(sw, 5*time.Millisecond, stop)
	wait.Until(t, 5*time.Second, "at least three sweeps", func() bool { return sw.n.Load() >= 3 })
	close(stop)
	waitLoop()
	done := sw.n.Load()
	time.Sleep(30 * time.Millisecond) // a stopped loop stays stopped; this is the assertion of absence
	if got := sw.n.Load(); got != done {
		t.Fatalf("sweeps after stop: %d -> %d", done, got)
	}
	if startGuestLoop(nil, time.Second, stop) == nil {
		t.Fatal("a nil sweeper must still return a wait func")
	}
}
