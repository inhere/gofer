package worker

import (
	"log/slog"
	"sync/atomic"
	"time"
)

// Queue-overflow accounting for mirrored job events (SUP-01 G). The send queue
// (jobEvents) is bounded so a stalled hub can never push back on the job that raised an
// event; an event it cannot take is dropped. That event was already numbered by
// stampJobEvent, so once the hub acks a later seq it can never be replayed — it is LOST
// exactly like an event trimmed out of the replay buffer, and it is counted in the same
// per-job counter (inflightJob.evLost), which the next replay reports to the hub as
// job.events_lost.

// countLostJobEvent counts one event the send queue could not take in the job's lost
// counter. A job with no in-flight entry (replay not enabled, or the dispatch is gone)
// has nothing to report it to, so it is only logged.
func (cl *Client) countLostJobEvent(remoteID string) {
	cl.inflMu.Lock()
	defer cl.inflMu.Unlock()
	if f := cl.inflight[remoteID]; f != nil {
		f.evLost++
	}
}

// jobEventDropWarnEvery is the minimum interval between two queue-overflow warnings: the
// drops come in bursts while the hub is slow, and one line a minute with the running
// count is what an operator needs.
const jobEventDropWarnEvery = time.Minute

// jobEventDropWarnAt is the unix second of the last overflow warning (one worker process
// serves one hub connection, so one process-wide stamp is enough).
var jobEventDropWarnAt atomic.Int64

// warnJobEventDropped logs a queue overflow at most once per jobEventDropWarnEvery,
// carrying the cumulative number of drops this process has seen.
func warnJobEventDropped(cl *Client, remoteID, eventType string, dropped int64) {
	now := time.Now().Unix()
	last := jobEventDropWarnAt.Load()
	if last != 0 && now-last < int64(jobEventDropWarnEvery/time.Second) {
		return
	}
	if !jobEventDropWarnAt.CompareAndSwap(last, now) {
		return
	}
	slog.Warn("worker.job_event_dropped", "event", "worker.job_event_dropped", "component", "worker",
		"worker_id", cl.workerID, "job_id", remoteID, "type", eventType, "dropped", dropped)
}
