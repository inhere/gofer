package serve

import (
	"context"
	"sync"
	"time"

	"github.com/inhere/gofer/internal/guest"
)

// guestSweepEvery is how often the guest chat's housekeeping runs: expiry, owner checks, wake
// re-sends, orphan uploads and retention (internal/guest.Service.Sweep).
const guestSweepEvery = 30 * time.Second

// guestSweeper is the one method of the guest service the loop needs.
type guestSweeper interface {
	Sweep(ctx context.Context) guest.SweepResult
}

// startGuestLoop runs Sweep once at startup and then every interval until stop closes. The loop
// only assembles: what a sweep does is the guest package's. The returned func waits for the loop
// (and a sweep in flight) to end, so it can run before the store closes.
func startGuestLoop(sw guestSweeper, interval time.Duration, stop <-chan struct{}) (wait func()) {
	if sw == nil {
		return func() {}
	}
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		sw.Sweep(ctx)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				sw.Sweep(ctx)
			}
		}
	}()
	return func() { cancel(); wg.Wait() }
}
