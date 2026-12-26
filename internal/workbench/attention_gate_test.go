package workbench

import (
	"testing"

	"github.com/gookit/goutil/x/assert"

	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/waitnotice"
)

const gateNow = int64(1_000_000)

func relayAt(askedAgo int64, needs bool) []jobstore.PlanDecision {
	return []jobstore.PlanDecision{{ID: "d1", SessionID: "s1", AskedAt: gateNow - askedAgo, NeedsReply: needs}}
}

func relaySession() jobstore.AgentSession {
	return jobstore.AgentSession{SessionID: "s1", Agent: "claude", ProjectKey: "p", State: jobstore.SessionWaitingReply, LastSeenAt: gateNow - 10}
}

// A terminal turn waits on a person only after the grace period, like the 「等我」 list.
func TestRelayThreadAttentionWaitsOutTheGracePeriod(t *testing.T) {
	young := projectRelayThread("r:s1", relaySession(), jobstore.WorkbenchThreadPref{}, relayAt(waitnotice.GateGraceSec-1, true), nil, gateNow)
	assert.True(t, young.attention == nil)
	assert.Eq(t, StatusIdle, young.thread.Status)

	old := projectRelayThread("r:s1", relaySession(), jobstore.WorkbenchThreadPref{}, relayAt(waitnotice.GateGraceSec, true), nil, gateNow)
	assert.True(t, old.attention != nil)
	assert.Eq(t, StatusBlocked, old.thread.Status)
	got := markAttention([]projection{old})
	assert.True(t, got[0].thread.Attention)
}

// Two open turns asked in the SAME second still come out oldest-first: the tie is broken by
// insertion order (RowID), not by the id — a short id carries only a minute, so comparing ids
// would order two turns of one minute arbitrarily, and decisions[0] is the turn a person is
// shown as the oldest.
func TestRelayThreadTurnsOfOneMinuteKeepInsertionOrder(t *testing.T) {
	decisions := []jobstore.PlanDecision{
		{ID: "dec-2612072300-000002", RowID: 2, SessionID: "s1", AskedAt: gateNow - waitnotice.GateGraceSec, NeedsReply: true},
		{ID: "dec-2612072300-000001", RowID: 1, SessionID: "s1", AskedAt: gateNow - waitnotice.GateGraceSec, NeedsReply: true},
	}
	got := projectRelayThread("r:s1", relaySession(), jobstore.WorkbenchThreadPref{}, decisions, nil, gateNow)
	if got.attention == nil {
		t.Fatal("two open turns that need a reply produced no attention")
	}
	assert.Eq(t, "dec-2612072300-000001", got.attention.DecisionID)
}

func acpJob(status string) jobstore.JobRecord {
	return jobstore.JobRecord{ID: "acp1", ProjectKey: "p", Agent: "claude-acp", SessionID: "sid-1", Status: status,
		SessionStateJSON: `{"session":true,"turn_no":1}`}
}

func TestACPThreadAttentionNeedsMarkerAndGrace(t *testing.T) {
	cases := []struct {
		name    string
		status  string
		turns   map[string]jobstore.AwaitingTurn
		wantAtt bool
	}{
		{"marked and past grace", "awaiting_input", map[string]jobstore.AwaitingTurn{"acp1": {JobID: "acp1", At: gateNow - waitnotice.GateGraceSec}}, true},
		{"marked inside grace", "awaiting_input", map[string]jobstore.AwaitingTurn{"acp1": {JobID: "acp1", At: gateNow - 10}}, false},
		{"not marked", "awaiting_input", nil, false},
		{"marker but the person already answered (running)", "running", map[string]jobstore.AwaitingTurn{"acp1": {JobID: "acp1", At: gateNow - 3600}}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			snap := jobstore.WorkbenchSnapshot{Jobs: []jobstore.JobRecord{acpJob(c.status)}, AwaitingTurns: c.turns}
			got := projectThreads(snap, 0, nil, gateNow)
			assert.Len(t, got, 1)
			assert.Eq(t, c.wantAtt, got[0].attention != nil)
			assert.Eq(t, c.wantAtt, got[0].thread.Attention)
			if c.status == "awaiting_input" {
				assert.Eq(t, StatusAwaitingInput, got[0].thread.Status)
			}
		})
	}
}
