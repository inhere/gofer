package inbox

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/today"
)

func watchTestStore(t *testing.T, now int64) *jobstore.Store {
	t.Helper()
	s, err := jobstore.Open(filepath.Join(t.TempDir(), "gofer.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	s.SetClock(func() time.Time { return time.Unix(now, 0) })
	for _, p := range []jobstore.Plan{
		{PlanID: "due", Title: "phase one", ProjectKey: "self", Status: jobstore.PlanOpen},
		{PlanID: "later", ProjectKey: "self", Status: jobstore.PlanOpen},
		{PlanID: "other", ProjectKey: "other", Status: jobstore.PlanOpen},
		{PlanID: "plain", ProjectKey: "self", Status: jobstore.PlanOpen},
	} {
		p.CreatedAt, p.UpdatedAt = 1, 1
		if err := s.InsertPlan(p); err != nil {
			t.Fatal(err)
		}
	}
	for id, until := range map[string]int64{"due": now - 60, "later": now + 3600, "other": now - 60} {
		if err := s.SetPlanWatch(id, "watch the rollout", until); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.SetPlanPaused("plain", true); err != nil {
		t.Fatal(err)
	}
	return s
}

// TestPlanWatchDueCards: only a paused plan whose deadline passed is a card (scoped by
// project, three actions); a not-yet-due, a plain-paused and a resumed plan are not, and
// the card is gone after resume and after the plan is done.
func TestPlanWatchDueCards(t *testing.T) {
	const now = int64(1_800_000_000)
	s := watchTestStore(t, now)
	allowSelf := func(p string) bool { return p == "self" }

	cards, err := PlanWatchDueCards(s, i18n.ZhCN, allowSelf)
	if err != nil {
		t.Fatal(err)
	}
	if len(cards) != 1 {
		t.Fatalf("cards = %d, want only the due plan of the caller's project", len(cards))
	}
	c := cards[0]
	if c.Kind != today.KindPlanWatchDue || c.Key != "plan.watch_due:due" || c.Refs.PlanID != "due" || c.ProjectKey != "self" {
		t.Fatalf("card = %+v", c)
	}
	ids := map[string]today.Action{}
	for _, a := range c.Actions {
		ids[a.ID] = a
	}
	if ids["resume"].ID == "" || ids["extend_watch"].Value != "3" || ids["finish_plan"].ID == "" {
		t.Fatalf("actions = %+v, want resume / extend_watch (default 3) / finish_plan", c.Actions)
	}
	// The card carries the plan's mark so a resume / extend / finish taken from a stale card is
	// refused (409 stale_card) instead of landing on a plan the person never saw.
	plan, _, err := s.GetPlan("due")
	if err != nil {
		t.Fatal(err)
	}
	if c.Fingerprint == "" || c.Fingerprint != jobstore.PlanFingerprint(plan) {
		t.Fatalf("card fingerprint = %q, want %q", c.Fingerprint, jobstore.PlanFingerprint(plan))
	}

	// The card reaches the 「等我」 list as an attention item of the plan.
	subjects, _, err := WaitingSubjects(WaitingInput{Store: s, Lang: i18n.ZhCN}, nil)
	if err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, sub := range subjects {
		if sub.Card.Kind == today.KindPlanWatchDue {
			found++
			if sub.Type != "plan" || (sub.Ref != "due" && sub.Ref != "other") || sub.Category != CatAttention {
				t.Fatalf("subject = %+v", sub)
			}
		}
	}
	if found != 2 { // "due" and "other" without a project scope
		t.Fatalf("watch-due subjects = %d, want 2", found)
	}

	// Not due yet: the clock before the deadline yields nothing.
	s.SetClock(func() time.Time { return time.Unix(now-7200, 0) })
	if cards, _ = PlanWatchDueCards(s, i18n.ZhCN, nil); len(cards) != 0 {
		t.Fatalf("cards before the deadline = %d, want 0", len(cards))
	}
	s.SetClock(func() time.Time { return time.Unix(now, 0) })

	// Resume removes the card; finishing a plan does too.
	if err := s.SetPlanPaused("due", false); err != nil {
		t.Fatal(err)
	}
	if err := s.SetPlanStatus("other", jobstore.PlanDone, -1); err != nil {
		t.Fatal(err)
	}
	if cards, _ = PlanWatchDueCards(s, i18n.ZhCN, nil); len(cards) != 0 {
		t.Fatalf("cards after resume / done = %d, want 0", len(cards))
	}

	// A source that cannot list plans yields no cards.
	if cards, err = PlanWatchDueCards(struct{}{}, i18n.ZhCN, nil); err != nil || len(cards) != 0 {
		t.Fatalf("foreign source: %v %v", cards, err)
	}
}

// TestPlanWatchDueCardExtendMovesDeadline: the extend action's request (pause with a later
// deadline) takes the card away until the new deadline passes, and the reason survives.
func TestPlanWatchDueCardExtendMovesDeadline(t *testing.T) {
	const now = int64(1_800_000_000)
	s := watchTestStore(t, now)
	if err := s.SetPlanWatch("due", "watch the rollout", now+3*86400); err != nil {
		t.Fatal(err)
	}
	if cards, _ := PlanWatchDueCards(s, i18n.EN, func(p string) bool { return p == "self" }); len(cards) != 0 {
		t.Fatalf("cards after extending = %d, want 0", len(cards))
	}
	s.SetClock(func() time.Time { return time.Unix(now+3*86400+1, 0) })
	cards, _ := PlanWatchDueCards(s, i18n.EN, func(p string) bool { return p == "self" })
	back := false
	for _, c := range cards {
		back = back || c.Refs.PlanID == "due"
	}
	if !back {
		t.Fatalf("cards after the new deadline = %+v, want the plan back", cards)
	}
}
