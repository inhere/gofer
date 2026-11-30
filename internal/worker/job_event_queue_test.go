package worker

import (
	"testing"

	"github.com/inhere/gofer/internal/wsproto"
)

// An event the send queue cannot take is counted as lost (the same counter the replay
// buffer overflow uses), so the hub is told about the gap instead of silently skipping
// over the number.
func TestJobEventQueueOverflowCountsLost(t *testing.T) {
	cl := replayClient(t, wsproto.JobEventSeqMinProtocolVersion)
	// No loop drains the queue here: filling it up is what a stalled hub looks like.
	raiseEvents(cl, jobEventQueueCap)
	if got := lostOf(cl, "job-1"); got != 0 {
		t.Fatalf("lost = %d after filling the queue, want 0", got)
	}
	raiseEvents(cl, 2)
	if got := lostOf(cl, "job-1"); got != 2 {
		t.Fatalf("lost = %d after two dropped events, want 2", got)
	}
	if n := cl.jobEventDropped.Load(); n != 2 {
		t.Fatalf("dropped = %d, want 2", n)
	}
}

// lostOf reads the job's lost counter under the client's lock.
func lostOf(cl *Client, remoteID string) int64 {
	cl.inflMu.Lock()
	defer cl.inflMu.Unlock()
	if f := cl.inflight[remoteID]; f != nil {
		return f.evLost
	}
	return 0
}
