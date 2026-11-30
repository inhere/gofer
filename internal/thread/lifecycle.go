package thread

import (
	"fmt"
	"log/slog"
	"time"

	"github.com/inhere/gofer/internal/jobstore"
)

// DefaultIdleCloseHours is how long a thread stays quiet before it turns idle; it is closed
// after the same period again (so after twice the value in total).
const DefaultIdleCloseHours = 72

func (p Params) idleAfter() time.Duration {
	h := p.IdleCloseHours
	if h <= 0 {
		h = DefaultIdleCloseHours
	}
	return time.Duration(h) * time.Hour
}

// reopen puts an idle or closed thread back to open when an event arrives; a closed one
// leaves a note in the work item's journal.
func (s *Scheduler) reopen(th jobstore.Thread) {
	if th.State == jobstore.ThreadOpen || th.State == "" {
		return
	}
	if err := s.d.Store.UpdateThreadState(th.ID, jobstore.ThreadOpen); err != nil {
		slog.Warn("thread: reopen", "thread", th.ID, "err", err)
		return
	}
	if th.State == jobstore.ThreadClosed {
		s.journal(th, "thread.journal.reopened")
	}
}

// SweepIdle moves quiet threads along open -> idle -> closed: a thread with no pending or
// in-flight event and no new event for IdleCloseHours (default 72) becomes idle, and one
// that stayed quiet for twice that becomes closed. A new event reopens either (Enqueue).
func (s *Scheduler) SweepIdle() {
	now := s.now()
	// The shortest possible window is one hour; anything newer cannot be quiet enough.
	cands, err := s.d.Store.ListQuietThreads([]string{jobstore.ThreadOpen, jobstore.ThreadIdle}, now.Add(-time.Hour).Unix())
	if err != nil {
		slog.Warn("thread: list quiet", "err", err)
		return
	}
	for _, th := range cands {
		p := s.params(th)
		quiet := now.Sub(time.Unix(th.LastEventAt, 0))
		switch {
		case quiet >= 2*p.idleAfter():
			if err := s.d.Store.UpdateThreadState(th.ID, jobstore.ThreadClosed); err != nil {
				slog.Warn("thread: close", "thread", th.ID, "err", err)
				continue
			}
			s.journal(th, "thread.journal.closed")
		case quiet >= p.idleAfter() && th.State == jobstore.ThreadOpen:
			if err := s.d.Store.UpdateThreadState(th.ID, jobstore.ThreadIdle); err != nil {
				slog.Warn("thread: idle", "thread", th.ID, "err", err)
				continue
			}
			s.journal(th, "thread.journal.idle", "hours", fmt.Sprint(int(p.idleAfter()/time.Hour)))
		}
	}
}
