package job

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/testutil/wait"
)

// decisionNoticeSpy records the notices the service handed to the sender seam.
type decisionNoticeSpy struct {
	mu  sync.Mutex
	got []DecisionAnsweredNotice
}

func (d *decisionNoticeSpy) NotifyDecisionAnswered(_ context.Context, n DecisionAnsweredNotice) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.got = append(d.got, n)
	return nil
}

func (d *decisionNoticeSpy) count() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.got)
}

// supervisedPlan inserts a plan with the notify switch and a supervisor session.
func supervisedPlan(t *testing.T, s *Service, planID, supervisor string, notify bool) {
	t.Helper()
	sw := jobstore.PlanNotifyOff
	if notify {
		sw = jobstore.PlanNotifyOn
	}
	if err := s.Meta().InsertPlan(jobstore.Plan{
		PlanID: planID, Title: planID, Status: jobstore.PlanOpen,
		SupervisorSessionID: supervisor, Notify: sw,
	}); err != nil {
		t.Fatalf("insert plan %s: %v", planID, err)
	}
}

// askPlanDecision inserts an OPEN plan decision and returns its id.
func askPlanDecision(t *testing.T, s *Service, planID, title string) string {
	t.Helper()
	d := jobstore.PlanDecision{PlanID: planID, Title: title, Question: "which?", OptionsJSON: `["a","b"]`}
	if err := s.Meta().InsertDecision(&d); err != nil {
		t.Fatalf("insert decision: %v", err)
	}
	return d.ID
}

// TestAnswerDecisionNotifiesThePlanSupervisor is the gofer-rge0 rule end to end at the
// job layer: answering a plan decision hands ONE notice to the sender seam, naming the
// decision, its plan, the answer and who gave it; a second answer moves no row and
// announces nothing.
func TestAnswerDecisionNotifiesThePlanSupervisor(t *testing.T) {
	t.Parallel()
	s := newTestService(t, t.TempDir())
	spy := &decisionNoticeSpy{}
	s.SetDecisionAnsweredSender(spy)
	supervisedPlan(t, s, "plan-ask", "sid-supervisor", true)
	id := askPlanDecision(t, s, "plan-ask", "pick a branch")

	ok, err := s.AnswerDecision(context.Background(), id, "b", "alice", "")
	if err != nil || !ok {
		t.Fatalf("AnswerDecision = %v, %v", ok, err)
	}
	wait.Until(t, wait.Timeout(t, 5*time.Second), "the supervisor to be told", func() bool {
		return spy.count() == 1
	})
	n := spy.got[0]
	if n.TargetSession != "sid-supervisor" || n.DecisionID != id || n.PlanID != "plan-ask" ||
		n.Title != "pick a branch" || n.Answer != "b" || n.AnsweredBy != "alice" {
		t.Fatalf("notice = %+v", n)
	}

	// Answering again is a no-op (the row is ANSWERED): no second notice.
	if ok, err := s.AnswerDecision(context.Background(), id, "a", "alice", ""); err != nil || ok {
		t.Fatalf("second answer = %v, %v, want false/nil", ok, err)
	}
	if got := spy.count(); got != 1 {
		t.Fatalf("notices after a repeated answer = %d, want 1", got)
	}
}

// TestDecisionNoticeIsSilentWhenNothingToTell walks the reasons a decision is answered
// WITHOUT a notice: notify off, no supervisor session, an expired decision, a released
// one, a relay turn, a plan-less decision, and the supervisor answering its own card.
func TestDecisionNoticeIsSilentWhenNothingToTell(t *testing.T) {
	t.Parallel()
	s := newTestService(t, t.TempDir())
	spy := &decisionNoticeSpy{}
	s.SetDecisionAnsweredSender(spy)

	supervisedPlan(t, s, "plan-off", "sid-off", false)
	supervisedPlan(t, s, "plan-nosup", "", true)
	supervisedPlan(t, s, "plan-live", "sid-live", true)

	cases := []struct {
		name      string
		planID    string
		answerBy  string
		kind      string
		timeoutSc int64
		release   bool
	}{
		{name: "notify off", planID: "plan-off"},
		{name: "no supervisor", planID: "plan-nosup"},
		{name: "no plan", planID: ""},
		{name: "relay turn", planID: "plan-live", kind: jobstore.DecisionKindRelay},
		{name: "expired", planID: "plan-live", timeoutSc: jobstore.MinDecisionTimeoutSec},
		{name: "released", planID: "plan-live", release: true},
		{name: "supervisor itself", planID: "plan-live", answerBy: "sid-live"},
	}
	for _, tc := range cases {
		d := jobstore.PlanDecision{PlanID: tc.planID, Title: tc.name, Question: "q?",
			Kind: tc.kind, TimeoutSec: tc.timeoutSc}
		if tc.timeoutSc > 0 {
			// Lazy expiry reads asked_at + timeout_sec, so an ask stamped in the past is
			// EXPIRED by the time the answer arrives (no column is written here).
			d.AskedAt = s.nowFn().Unix() - 3600
		}
		if err := s.Meta().InsertDecision(&d); err != nil {
			t.Fatalf("%s: insert: %v", tc.name, err)
		}
		if tc.release {
			if _, err := s.Meta().ReleaseDecision(d.ID, "user_returned"); err != nil {
				t.Fatalf("%s: release: %v", tc.name, err)
			}
		}
		by := "alice"
		if tc.answerBy != "" {
			by = tc.answerBy
		}
		ok, err := s.AnswerDecision(context.Background(), d.ID, "a", by, "")
		if err != nil {
			t.Fatalf("%s: answer: %v", tc.name, err)
		}
		if ok && (tc.timeoutSc > 0 || tc.release) {
			t.Fatalf("%s: a dead decision was answered", tc.name)
		}
	}
	// No goroutine was started at all: a short bounded wait would not make one appear,
	// and every silent reason is decided before the dispatch.
	if got := spy.count(); got != 0 {
		t.Fatalf("notices = %d, want 0: %+v", got, spy.got)
	}
}

// TestDecisionNoticeWithoutASenderIsHarmless: a service with no sender wired (a
// store-only deployment) answers normally and announces nothing.
func TestDecisionNoticeWithoutASenderIsHarmless(t *testing.T) {
	t.Parallel()
	s := newTestService(t, t.TempDir())
	supervisedPlan(t, s, "plan-nowire", "sid-nowire", true)
	id := askPlanDecision(t, s, "plan-nowire", "t")
	ok, err := s.AnswerDecision(context.Background(), id, "a", "alice", "")
	if err != nil || !ok {
		t.Fatalf("AnswerDecision = %v, %v", ok, err)
	}
	d, ok, err := s.Meta().GetDecision(id)
	if err != nil || !ok || d.State != jobstore.DecisionAnswered || d.Answer != "a" {
		t.Fatalf("decision = %+v, %v, %v", d, ok, err)
	}
}
