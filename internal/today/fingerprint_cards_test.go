package today

import (
	"testing"

	"github.com/gookit/goutil/x/assert"

	"github.com/inhere/gofer/internal/job"
	"github.com/inhere/gofer/internal/jobstore"
)

// cardFingerprints is every 「等我」 card that carries a write action and the row its mark
// describes: a card whose action is offered must bring the mark, or the console cannot tell a
// stale card from a current one.
func TestWritingCardsCarryTheirFingerprint(t *testing.T) {
	svc, st := newTestService(t)

	// A held job (approval card) and a delivery in review (review card).
	putJob(t, st, jobstore.JobRecord{ID: "j-hold", ProjectKey: "p1", Agent: "exec", Status: job.StatusAwaitingApproval,
		HoldExpiresAt: testNow.Unix() + 600, HoldJSON: `{"reason":"push","timeout_sec":3600}`})
	putJob(t, st, jobstore.JobRecord{ID: "j-rev", ProjectKey: "p1", Agent: "codex", Status: job.StatusNeedsReview, EndedAt: ago(30)})
	// A question for a person (decision card) and an open relay turn with a mark.
	assert.NoErr(t, st.InsertDecision(&jobstore.PlanDecision{
		ID: "dec-fp", Title: "which?", Question: "pick one", State: jobstore.DecisionOpen, AskedAt: ago(5),
	}))
	sid := "sess-fp"
	if _, err := st.UpsertAgentSession(jobstore.AgentSession{
		SessionID: sid, Agent: "claude", RelayMode: jobstore.RelayModeOn, State: jobstore.SessionWaitingReply,
	}); err != nil {
		t.Fatal(err)
	}
	turn := &jobstore.PlanDecision{
		ID: "turn-fp", Title: "t", Question: "your turn", State: jobstore.DecisionOpen,
		SessionID: sid, Kind: jobstore.DecisionKindRelay, NeedsReply: true, AskedAt: ago(10),
	}
	assert.NoErr(t, st.InsertDecision(turn))
	// A blocked plan.
	assert.NoErr(t, st.InsertPlan(jobstore.Plan{PlanID: "plan-fp", Title: "plan", Status: jobstore.PlanOpen, ProjectKey: "p1"}))
	assert.NoErr(t, st.SetPlanBlocked("plan-fp", "todo-1"))

	cards, err := svc.Decisions(false)
	assert.NoErr(t, err)

	for _, key := range []string{"approval:j-hold", "review:j-rev", "decision:dec-fp", "plan_blocked:plan-fp"} {
		c, ok := find(cards, key)
		if !ok {
			t.Fatalf("no %s card in %v", key, keys(cards))
		}
		if c.Fingerprint == "" {
			t.Fatalf("%s card has no fingerprint: %+v", key, c)
		}
	}

	// The relay card folds several turns, so it carries NO card fingerprint: its 「已读」 carries
	// the mark of the set it acks instead (each ack names one turn).
	relay, ok := find(cards, "relay:"+sid)
	if !ok {
		t.Fatalf("no relay card in %v", keys(cards))
	}
	if relay.Fingerprint != "" {
		t.Fatalf("a relay card must not carry one card-wide mark: %q", relay.Fingerprint)
	}
	want := jobstore.RelayFingerprint([]*jobstore.PlanDecision{turn})
	for _, a := range relay.Actions {
		// 「回复」 and 「已读」 both act on the turns the card stands for, so both carry the mark.
		if a.ID == "ack" || a.ID == "reply" {
			if a.Fingerprint == "" {
				t.Fatalf("the relay %s action has no fingerprint of its turns", a.ID)
			}
			assert.Eq(t, want, a.Fingerprint)
		}
	}
}

// A review card's mark is the review fingerprint (it includes the result), the one the accept
// and reject actions check; an approval card keeps the plain job fingerprint.
func TestReviewCardCarriesTheReviewFingerprint(t *testing.T) {
	svc, st := newTestService(t)
	putJob(t, st, jobstore.JobRecord{ID: "j-rev2", ProjectKey: "p1", Agent: "codex", Status: job.StatusNeedsReview,
		EndedAt: ago(30), WorktreeBranch: "gofer/j-rev2", CommitsJSON: `[{"sha":"abc"}]`, ResultDecision: "pass", ResultReason: "ok"})
	cards, err := svc.Decisions(false)
	assert.NoErr(t, err)
	c, ok := find(cards, "review:j-rev2")
	if !ok {
		t.Fatalf("no review card in %v", keys(cards))
	}
	rec, _, err := st.GetJob("j-rev2")
	assert.NoErr(t, err)
	assert.Eq(t, jobstore.JobReviewFingerprint(rec), c.Fingerprint)
	assert.NotEq(t, jobstore.JobFingerprint(rec), c.Fingerprint)
}
