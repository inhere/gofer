package job

import (
	"fmt"
	"log/slog"
	"sync"

	"github.com/inhere/gofer/internal/delivery"
)

// Automatic delivery retry: a delivery refused because another job still works in its
// worktree is recorded and tried again the moment that job ends. Only this refusal is
// retried (any other failure stays final), at most deliveryRetryMaxAttempts times, and
// the queue lives in memory only — a server restart forgets it, and a person can always
// run `gofer job deliver` by hand.

// deliveryRetryMaxAttempts bounds the automatic retries of one job: each retry that finds
// the worktree busy again is one attempt.
const deliveryRetryMaxAttempts = 3

// deliveryRetryQueue holds the automatic deliveries waiting for a worktree to free up.
type deliveryRetryQueue struct {
	mu      sync.Mutex
	pending map[string]*deliveryRetry
}

// deliveryRetry is the state of one waiting delivery: how many times it was refused so
// far, and whether a retry is running right now (a terminal hook must not start a second
// one for the same job).
type deliveryRetry struct {
	refusals int
	running  bool
}

// deliveryRetryQueues maps a Service to its queue (one per service, like deliveryLocks).
var deliveryRetryQueues sync.Map // *Service -> *deliveryRetryQueue

func (s *Service) deliveryRetryQueue() *deliveryRetryQueue {
	q, _ := deliveryRetryQueues.LoadOrStore(s, &deliveryRetryQueue{pending: map[string]*deliveryRetry{}})
	return q.(*deliveryRetryQueue)
}

// refuse records one refusal of jobID and reports whether the delivery may be retried
// again (false = the attempts are used up and the job is dropped from the queue).
func (q *deliveryRetryQueue) refuse(jobID string) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	r := q.pending[jobID]
	if r == nil {
		r = &deliveryRetry{}
		q.pending[jobID] = r
	}
	r.refusals++
	if r.refusals-1 >= deliveryRetryMaxAttempts {
		delete(q.pending, jobID)
		return false
	}
	return true
}

// begin claims the retry of jobID; false when nothing waits for it or one is running.
func (q *deliveryRetryQueue) begin(jobID string) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	r := q.pending[jobID]
	if r == nil || r.running {
		return false
	}
	r.running = true
	return true
}

// end releases the claim begin took (a delivery dropped meanwhile stays dropped).
func (q *deliveryRetryQueue) end(jobID string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if r := q.pending[jobID]; r != nil {
		r.running = false
	}
}

// drop forgets jobID: it was delivered, is gone, or gave up.
func (q *deliveryRetryQueue) drop(jobID string) {
	q.mu.Lock()
	delete(q.pending, jobID)
	q.mu.Unlock()
}

// ids lists the jobs waiting for a retry.
func (q *deliveryRetryQueue) ids() []string {
	q.mu.Lock()
	defer q.mu.Unlock()
	out := make([]string, 0, len(q.pending))
	for id := range q.pending {
		out = append(out, id)
	}
	return out
}

// noteBusyDelivery records an automatic delivery refused because its worktree is busy:
// it stays queued for the terminal hook, or gives up after deliveryRetryMaxAttempts
// retries and says so in the result.
func (s *Service) noteBusyDelivery(jobID string, res *DeliveryResult) {
	if s.deliveryRetryQueue().refuse(jobID) {
		slog.Warn("job: delivery waits for the worktree", "job_id", jobID, "error", res.Error)
		return
	}
	res.Error += fmt.Sprintf("; gave up after %d automatic retries (run `gofer job deliver %s` once the worktree is free)",
		deliveryRetryMaxAttempts, jobID)
	slog.Warn("job: delivery retries exhausted", "job_id", jobID, "error", res.Error)
}

// retryBusyDeliveries is the terminal hook: a job that ends may be the one that kept a
// delivery out of its worktree, so every waiting delivery is tried again.
func (s *Service) retryBusyDeliveries(JobResult) {
	for _, jobID := range s.deliveryRetryQueue().ids() {
		s.retryBusyDelivery(jobID)
	}
}

// retryBusyDelivery delivers jobID again when its worktree is free; still busy leaves it
// queued for the next terminal event.
func (s *Service) retryBusyDelivery(jobID string) {
	q := s.deliveryRetryQueue()
	if !q.begin(jobID) {
		return
	}
	defer q.end(jobID)
	snap, ok := s.Get(jobID)
	if !ok || snap.WorktreePath == "" {
		q.drop(jobID)
		return
	}
	if snap.Delivery != nil && snap.Delivery.State != delivery.StateFailed {
		// Delivered in the meantime (a person ran `gofer job deliver`).
		q.drop(jobID)
		return
	}
	if users := s.worktreeUsersExcept(snap.WorktreePath, jobID); len(users) > 0 {
		return
	}
	res, err := s.deliver(jobID, DeliverOptions{}, true)
	if err != nil {
		slog.Warn("job: delivery retry", "job_id", jobID, "err", err)
		return
	}
	if res.State != delivery.StateFailed {
		q.drop(jobID)
	}
}

// deliveryRetryPending reports whether jobID still waits for an automatic retry.
func (s *Service) deliveryRetryPending(jobID string) bool {
	q := s.deliveryRetryQueue()
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.pending[jobID] != nil
}
