package httpapi

import (
	"encoding/json"
	"time"

	"github.com/inhere/gofer/internal/job"
)

// workerReplacedView is the most recent takeover of a worker's connection by a
// process with a different instance_id (worker.replaced event).
type workerReplacedView struct {
	At          int64  `json:"at"`
	OldInstance string `json:"old_instance,omitempty"`
	NewInstance string `json:"new_instance,omitempty"`
	OldRemote   string `json:"old_remote,omitempty"`
	NewRemote   string `json:"new_remote,omitempty"`
	Suppressed  int    `json:"suppressed,omitempty"`
	Conflict    bool   `json:"conflict,omitempty"`
}

// workerReplacedShowFor is how long a two-processes warning stays on the worker view.
// A fight that goes on records a new event at least every 10 minutes (the reporter's
// rate limit), so a live conflict never ages out; an old one — the duplicate process
// is gone — no longer warns forever. Before this the newest worker.replaced event
// was shown at any age: upgrades record on another stream, so a conflict from weeks
// ago stayed the newest event of the worker and the warning never went away.
const workerReplacedShowFor = 24 * time.Hour

// replacedIsRecent reports whether a worker.replaced event at unix second at is recent
// enough to show at now.
func replacedIsRecent(at int64, now time.Time) bool {
	return now.Sub(time.Unix(at, 0)) < workerReplacedShowFor
}

// latestReplaced reads the newest worker.replaced event of a worker; nil when none.
func (s *Server) latestReplaced(workerID string) *workerReplacedView {
	if s.jobs == nil {
		return nil
	}
	events, err := s.jobs.ListScopedEventsDesc(job.WorkerEventScope(workerID), 0, 1)
	if err != nil || len(events) == 0 || events[0].Type != job.EventWorkerReplaced {
		return nil
	}
	v := &workerReplacedView{At: events[0].At}
	if json.Unmarshal([]byte(events[0].Detail), v) != nil || !v.Conflict {
		// Events recorded before the conflict flag existed include plain restart and
		// upgrade handovers; they are not a two-processes warning.
		return nil
	}
	v.At = events[0].At
	if !replacedIsRecent(v.At, time.Now()) {
		return nil // an old conflict: the duplicate process has been gone for a day
	}
	return v
}
