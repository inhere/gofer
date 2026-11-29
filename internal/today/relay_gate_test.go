package today

import (
	"testing"

	"github.com/gookit/goutil/x/assert"

	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/sessionrelay"
)

type fakeSupervisor struct{ v sessionrelay.Supervision }

func (f *fakeSupervisor) Supervision(jobstore.AgentSession) sessionrelay.Supervision { return f.v }

// gateFixture seeds one session with one relay turn asked askedAgo seconds ago.
func gateFixture(t *testing.T, needsReply bool, askedAgo int64) (*Service, *fakeSupervisor) {
	t.Helper()
	svc, st := newTestService(t)
	sup := &fakeSupervisor{}
	svc.d.Supervisor = sup
	_, err := st.UpsertAgentSession(jobstore.AgentSession{SessionID: "g1", Agent: "claude", ProjectKey: "p1", Title: "t"})
	assert.NoErr(t, err)
	assert.NoErr(t, st.InsertDecision(&jobstore.PlanDecision{ID: "gd", Title: "turn", Question: "q", Kind: jobstore.DecisionKindRelay,
		SessionID: "g1", AskedAt: testNow.Unix() - askedAgo, TimeoutSec: 86400, NeedsReply: needsReply}))
	return svc, sup
}

func TestRelayGateSupervisedExcluded(t *testing.T) {
	for name, v := range map[string]sessionrelay.Supervision{
		"jobs": {Jobs: 1}, "subagents": {Subagents: 1}, "watches": {Watches: 1},
	} {
		t.Run(name, func(t *testing.T) {
			svc, sup := gateFixture(t, true, 600)
			sup.v = v
			cards, err := svc.Decisions(false)
			assert.NoErr(t, err)
			assert.Eq(t, 0, len(cards))
		})
	}
}

func TestRelayGateSupervisionStartsAfterOpen(t *testing.T) {
	svc, sup := gateFixture(t, true, 600)
	cards, _ := svc.Decisions(false)
	assert.Eq(t, []string{"relay:g1"}, keys(cards))
	sup.v = sessionrelay.Supervision{Watches: 1} // supervision starts after the turn opened
	cards, _ = svc.Decisions(false)
	assert.Eq(t, 0, len(cards))
	sup.v = sessionrelay.Supervision{} // and ends again
	cards, _ = svc.Decisions(false)
	assert.Eq(t, []string{"relay:g1"}, keys(cards))
}

func TestRelayGateGrace(t *testing.T) {
	// 299s old: held back, recheck_at = asked_at + 300.
	svc, _ := gateFixture(t, true, 299)
	cards, recheck, err := svc.decisionsIn("", false)
	assert.NoErr(t, err)
	assert.Eq(t, 0, len(cards))
	assert.Eq(t, testNow.Unix()-299+relayGraceSec, recheck)
	resp, err := svc.Today(Query{})
	assert.NoErr(t, err)
	assert.Eq(t, recheck, resp.RecheckAt)

	// 300s old: in, nothing to recheck.
	svc, _ = gateFixture(t, true, 300)
	cards, recheck, _ = svc.decisionsIn("", false)
	assert.Eq(t, []string{"relay:g1"}, keys(cards))
	assert.Eq(t, int64(0), recheck)
}

func TestRelayGateRecheckIgnoresSupervisedAndUnmarked(t *testing.T) {
	svc, sup := gateFixture(t, true, 10)
	sup.v = sessionrelay.Supervision{Jobs: 1}
	_, recheck, _ := svc.decisionsIn("", false)
	assert.Eq(t, int64(0), recheck, "a supervised turn is not waiting on the grace period")

	svc, _ = gateFixture(t, false, 10)
	_, recheck, _ = svc.decisionsIn("", false)
	assert.Eq(t, int64(0), recheck, "an unmarked turn never qualifies")
}

func TestRelayGateNeedsReplyOnly(t *testing.T) {
	svc, _ := gateFixture(t, false, 3600)
	cards, err := svc.Decisions(false)
	assert.NoErr(t, err)
	assert.Eq(t, 0, len(cards))
}

// seedGateJob stores one job; sid links it to a session (source_session_id) and tagSID
// stamps the submitted_by_session tag, the way a user-credential submit from that session does.
func seedGateJob(t *testing.T, st *jobstore.Store, id, status, sourceSID, tagSID string) {
	t.Helper()
	rec := jobstore.JobRecord{
		ID: id, ProjectKey: "p1", Agent: "claude", Runner: "local", Status: status,
		ResultDir: t.TempDir(), StartedAt: testNow.Unix() - 10, UpdatedAt: testNow.Unix() - 10,
		CallerID: "default", SourceSessionID: sourceSID,
	}
	if tagSID != "" {
		rec.TagsJSON = `["` + jobstore.SubmittedBySessionTag + tagSID + `"]`
	}
	assert.NoErr(t, st.UpsertJob(rec))
}

// Supervision is per session: on one machine every local session shares the caller id
// `default`, so a running job another session dispatched must not hide this session's
// question, while a job this session dispatched (by tag or by source session) does, until
// it ends.
func TestRelayGateSupervisionIsPerSession(t *testing.T) {
	svc, st := newTestService(t)
	svc.d.Supervisor = sessionrelay.NewService(st) // the real fact source, not a fake
	_, err := st.UpsertAgentSession(jobstore.AgentSession{SessionID: "g1", Agent: "claude", ProjectKey: "p1", Title: "t", CallerID: "default"})
	assert.NoErr(t, err)
	assert.NoErr(t, st.InsertDecision(&jobstore.PlanDecision{ID: "gd", Title: "turn", Question: "q", Kind: jobstore.DecisionKindRelay,
		SessionID: "g1", AskedAt: testNow.Unix() - 600, TimeoutSec: 86400, NeedsReply: true}))

	// Another session's running jobs (same caller): g1 still waits on me.
	seedGateJob(t, st, "job-other-tag", "running", "", "g2")
	seedGateJob(t, st, "job-other-src", "running", "g2", "")
	cards, err := svc.Decisions(false)
	assert.NoErr(t, err)
	assert.Eq(t, []string{"relay:g1"}, keys(cards))

	// Its own dispatched job (tag only, as a plain `job run` stamps it) supervises it.
	seedGateJob(t, st, "job-mine-tag", "running", "", "g1")
	cards, _ = svc.Decisions(false)
	assert.Eq(t, 0, len(cards))
	seedGateJob(t, st, "job-mine-tag", "done", "", "g1")
	cards, _ = svc.Decisions(false)
	assert.Eq(t, []string{"relay:g1"}, keys(cards))

	// Same through source_session_id.
	seedGateJob(t, st, "job-mine-src", "running", "g1", "")
	cards, _ = svc.Decisions(false)
	assert.Eq(t, 0, len(cards))
	seedGateJob(t, st, "job-mine-src", "failed", "g1", "")
	cards, _ = svc.Decisions(false)
	assert.Eq(t, []string{"relay:g1"}, keys(cards))
}

// A tag for a longer id sharing the prefix (g1 vs g10) is a different session.
func TestRelayGateTagPrefixIsNotSameSession(t *testing.T) {
	svc, st := newTestService(t)
	svc.d.Supervisor = sessionrelay.NewService(st)
	_, err := st.UpsertAgentSession(jobstore.AgentSession{SessionID: "g1", Agent: "claude", ProjectKey: "p1", Title: "t"})
	assert.NoErr(t, err)
	assert.NoErr(t, st.InsertDecision(&jobstore.PlanDecision{ID: "gd", Title: "turn", Question: "q", Kind: jobstore.DecisionKindRelay,
		SessionID: "g1", AskedAt: testNow.Unix() - 600, TimeoutSec: 86400, NeedsReply: true}))
	seedGateJob(t, st, "job-g10", "running", "", "g10")
	cards, err := svc.Decisions(false)
	assert.NoErr(t, err)
	assert.Eq(t, []string{"relay:g1"}, keys(cards))
}
