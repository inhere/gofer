package sessionrelay

import (
	"context"
	"strings"
	"testing"

	"github.com/gookit/goutil/x/assert"

	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/msgprefix"
)

// TestFormatDecisionAnsweredNotice: the notice is ONE line, opens with gofer's own
// system prefix (never a person's web prefix), and states the decision, the answer and
// who gave it — the supervisor session has to be able to act on it without guessing.
func TestFormatDecisionAnsweredNotice(t *testing.T) {
	text := FormatDecisionAnsweredNotice(i18n.ZhCN, DecisionAnsweredNotice{
		DecisionID: "dec-1", PlanID: "p1", Title: "pick a\nbranch", Answer: "feature/x",
		AnsweredBy: "alice",
	})
	if !strings.HasPrefix(text, msgprefix.DecisionAnsweredOpen+" ") {
		t.Fatalf("notice = %q, want the %q prefix", text, msgprefix.DecisionAnsweredOpen)
	}
	for _, want := range []string{"dec-1", "pick a branch", "→ feature/x", "alice", "gofer plan decisions --plan p1", "系统通知"} {
		if !strings.Contains(text, want) {
			t.Errorf("notice %q does not contain %q", text, want)
		}
	}
	if strings.Contains(text, "\n") {
		t.Errorf("notice must be one line: %q", text)
	}
	if strings.Contains(text, msgprefix.WebMessageOpen) {
		t.Errorf("a system notice must not wear the web prefix: %q", text)
	}
}

// TestNotifyDecisionAnsweredDeliversThroughTheMessenger: the answer of a plan decision
// reaches its supervisor session as a gofer notice, recorded in the session outbox.
func TestNotifyDecisionAnsweredDeliversThroughTheMessenger(t *testing.T) {
	s := newSvc(t)
	f := &notifyFake{}
	s.SetMessenger(f)
	notifySession(t, s, "sid-dec")

	n := DecisionAnsweredNotice{TargetSession: "sid-dec", DecisionID: "dec-9", PlanID: "p9",
		Title: "ship it?", Answer: "yes", AnsweredBy: "alice"}
	assert.NoErr(t, s.NotifyDecisionAnswered(context.Background(), n))

	assert.Eq(t, 1, f.submitted)
	msgs := outboxMessages(t, s, "sid-dec")
	if len(msgs) != 1 {
		t.Fatalf("outbox messages = %d, want 1 (%+v)", len(msgs), msgs)
	}
	assert.Eq(t, jobstore.SessionMessageDelivered, msgs[0].Status)
	assert.Eq(t, OperatorGofer, msgs[0].Operator)
	for _, want := range []string{msgprefix.DecisionAnsweredOpen, "dec-9", "ship it?", "→ yes", "alice"} {
		if !strings.Contains(msgs[0].Text, want) {
			t.Errorf("outbox text %q does not contain %q", msgs[0].Text, want)
		}
	}
}

// TestNotifyDecisionAnsweredRequiresATargetAndADecision pins the usage error: the notice
// is only ever called for a decision and a session.
func TestNotifyDecisionAnsweredRequiresATargetAndADecision(t *testing.T) {
	s := newSvc(t)
	assert.Err(t, s.NotifyDecisionAnswered(context.Background(), DecisionAnsweredNotice{DecisionID: "dec-x"}))
	assert.Err(t, s.NotifyDecisionAnswered(context.Background(), DecisionAnsweredNotice{TargetSession: "sid-x"}))
}
