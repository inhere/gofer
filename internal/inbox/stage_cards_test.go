package inbox

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/stage"
	"github.com/inhere/gofer/internal/today"
)

type fakeStageSource struct {
	facts []stage.WaitingFact
	err   error
}

func (f fakeStageSource) Waiting(allow func(string) bool) ([]stage.WaitingFact, error) {
	var out []stage.WaitingFact
	for _, x := range f.facts {
		if allow == nil || allow(x.ProjectKey) {
			out = append(out, x)
		}
	}
	return out, f.err
}

func actionIDs(c today.Card) []string {
	var ids []string
	for _, a := range c.Actions {
		ids = append(ids, a.ID)
	}
	return ids
}

func TestStageCardsClassesAndActions(t *testing.T) {
	src := fakeStageSource{facts: []stage.WaitingFact{
		{WorkItemID: "w-1", Title: "login", ProjectKey: "p", Step: "review", Kind: stage.WaitReview, Since: 100},
		{WorkItemID: "w-2", Title: "export", ProjectKey: "p", Step: "verify", Kind: stage.WaitNeedsHuman, Missing: []string{"git unreadable"}, Since: 200},
		{WorkItemID: "w-3", Title: "sync", ProjectKey: "q", Step: "verify", Kind: stage.WaitVerifyFailed, Missing: []string{"run failed"}, Since: 300},
	}}
	cards, err := StageCards(src, i18n.ZhCN, nil)
	if err != nil || len(cards) != 3 {
		t.Fatalf("cards = %+v %v", cards, err)
	}
	waiting := Waiting(i18n.ZhCN, cards)
	if len(waiting) != 3 {
		t.Fatalf("waiting = %+v", waiting)
	}
	want := map[string]struct {
		cat     Category
		actions []string
	}{
		"stage:w-1": {CatApproval, []string{"stage_approve", "stage_back", "open"}},
		"stage:w-2": {CatAttention, []string{"stage_approve", "stage_back", "open"}},
		"stage:w-3": {CatAttention, []string{"stage_back", "open"}},
	}
	for _, c := range waiting {
		w, ok := want[c.Key]
		if !ok || Category(c.Waiting) != w.cat || !slices.Equal(actionIDs(c), w.actions) || c.Kind != today.KindStage || c.Refs.WorkItemID == "" {
			t.Fatalf("card %s = %+v, want %+v", c.Key, c, w)
		}
	}
	for _, c := range waiting {
		for _, a := range c.Actions {
			if a.ID == "stage_back" && !a.NeedsText {
				t.Fatalf("the back action must ask for the note: %+v", a)
			}
		}
	}
	// The subject of a stage card is the flow, so the list folds one entry per flow.
	subs := SubjectsOf(i18n.EN, cards)
	if len(subs) != 3 || subs[0].Type != "stage" || subs[0].Ref != "w-1" || subs[0].Category != CatApproval {
		t.Fatalf("subjects = %+v", subs)
	}
	// Project scope narrows the list; a failing source is an error.
	scoped, err := StageCards(src, i18n.EN, func(p string) bool { return p == "q" })
	if err != nil || len(scoped) != 1 || scoped[0].Refs.WorkItemID != "w-3" {
		t.Fatalf("scoped = %+v %v", scoped, err)
	}
	if _, err := StageCards(fakeStageSource{err: errors.New("boom")}, i18n.EN, nil); err == nil {
		t.Fatal("a failing source must fail the cards")
	}
}

func TestStageKindIsInboxActionAndNotAdvisable(t *testing.T) {
	if got := config.InboxDefaultColumn(today.KindStage); got != "action" {
		t.Fatalf("stage column = %q, want action", got)
	}
	if today.CanAdvise(today.KindStage) {
		t.Fatal("advice cannot be written for a stage card")
	}
}

func TestStageReviewCardSummaryNamesWhatIsToBeApproved(t *testing.T) {
	src := fakeStageSource{facts: []stage.WaitingFact{
		{WorkItemID: "w-1", Title: "login", Step: "review", Kind: stage.WaitReview, Since: 100,
			Review: &stage.ReviewDetail{Docs: []string{"design: docs/d.md", "plan: docs/p.md"}, Round: 2, Issues: []string{"demo-7"}}},
		{WorkItemID: "w-2", Title: "export", Step: "review", Kind: stage.WaitReview, Since: 100},
	}}
	zh, err := StageCards(src, i18n.ZhCN, nil)
	if err != nil || len(zh) != 2 {
		t.Fatalf("cards = %+v %v", zh, err)
	}
	for _, want := range []string{"design: docs/d.md", "plan: docs/p.md", "第 2 轮", "demo-7"} {
		if !strings.Contains(zh[0].Summary, want) {
			t.Fatalf("zh summary %q lacks %q", zh[0].Summary, want)
		}
	}
	en, _ := StageCards(src, i18n.EN, nil)
	for _, want := range []string{"docs/d.md", "Review round 2", "Issues: demo-7"} {
		if !strings.Contains(en[0].Summary, want) {
			t.Fatalf("en summary %q lacks %q", en[0].Summary, want)
		}
	}
	if zh[1].Summary != "" {
		t.Fatalf("a flow with no detail keeps an empty summary: %q", zh[1].Summary)
	}
}

// The review card's documents reach the console as structured links (role + path), so a click
// opens the reader with the card's work item; the text form of the summary stays.
func TestStageReviewCardCarriesTheDocumentsAsLinks(t *testing.T) {
	src := fakeStageSource{facts: []stage.WaitingFact{
		{WorkItemID: "w-1", Title: "login", ProjectKey: "p", Step: "review", Kind: stage.WaitReview, Since: 100,
			Review: &stage.ReviewDetail{
				Docs:     []string{"design: docs/d.md", "plan: docs/p.md"},
				DocLinks: []stage.DocLink{{Role: "design", Path: "docs/d.md"}, {Role: "plan", Path: "docs/p.md"}},
				Round:    1,
			}},
		{WorkItemID: "w-2", Title: "export", ProjectKey: "p", Step: "verify", Kind: stage.WaitNeedsHuman, Missing: []string{"git unreadable"}, Since: 200},
	}}
	cards, err := StageCards(src, i18n.EN, nil)
	if err != nil || len(cards) != 2 {
		t.Fatalf("cards = %+v %v", cards, err)
	}
	if !slices.Equal(cards[0].DocLinks, []today.DocLink{{Role: "design", Path: "docs/d.md"}, {Role: "plan", Path: "docs/p.md"}}) {
		t.Fatalf("review card doc links = %+v", cards[0].DocLinks)
	}
	if cards[1].DocLinks != nil {
		t.Fatalf("a flow without documents carries no links: %+v", cards[1].DocLinks)
	}
}

// An orphan flow (its issue is closed, the flow still in the middle) is a card of its own: it
// offers finishing the flow on the spot or giving it up, and opens the work item.
func TestOrphanCardOffersFinishAndDrop(t *testing.T) {
	src := fakeStageSource{facts: []stage.WaitingFact{
		{WorkItemID: "w-4", Title: "login", ProjectKey: "p", Step: "design", Kind: stage.WaitOrphan,
			Issues: []string{"demo-1"}, Missing: []string{"its issue(s) demo-1 are closed while the flow is still at design"}, Since: 100},
	}}
	zh, err := StageCards(src, i18n.ZhCN, nil)
	if err != nil || len(zh) != 1 {
		t.Fatalf("cards = %+v %v", zh, err)
	}
	c := zh[0]
	if c.Subtype != stage.WaitOrphan || !slices.Equal(actionIDs(c), []string{"stage_finish", "stage_drop", "open"}) {
		t.Fatalf("orphan card = %+v", c)
	}
	if c.Actions[0].Style != "primary" || c.Actions[2].Value != "/work?id=w-4" {
		t.Fatalf("orphan actions = %+v", c.Actions)
	}
	if !strings.Contains(c.Summary, "demo-1") {
		t.Fatalf("the summary must name the closed issue: %q", c.Summary)
	}
	// The title says which issue / step the flow is stuck on, in the interface language.
	if !strings.Contains(c.Title, "login") || !strings.Contains(c.Title, "design") || strings.HasPrefix(c.Title, "httpapi.") {
		t.Fatalf("title = %q", c.Title)
	}
	// It files under 「需要你处理」 and the labels are the interface language's.
	waiting := Waiting(i18n.EN, zh)
	if len(waiting) != 1 || waiting[0].Waiting != string(CatAttention) {
		t.Fatalf("waiting = %+v", waiting)
	}
}

func TestFeedbackCardOnlyOpensTheWorkItem(t *testing.T) {
	src := fakeStageSource{facts: []stage.WaitingFact{
		{WorkItemID: "w-9", Title: "login", ProjectKey: "p", Step: "design", Kind: stage.WaitFeedback, Missing: []string{"annotations nobody took"}, Since: 100},
	}}
	cards, err := StageCards(src, i18n.EN, nil)
	if err != nil || len(cards) != 1 {
		t.Fatalf("cards = %+v %v", cards, err)
	}
	c := cards[0]
	if c.Subtype != stage.WaitFeedback || !slices.Equal(actionIDs(c), []string{"open"}) || !strings.Contains(c.Title, "login") || strings.HasPrefix(c.Title, "httpapi.") {
		t.Fatalf("card = %+v", c)
	}
}

func TestStageCardCarriesTheFlowFingerprint(t *testing.T) {
	src := fakeStageSource{facts: []stage.WaitingFact{
		{WorkItemID: "w-1", Title: "login", Step: "review", Kind: stage.WaitReview, Fingerprint: "s3.r7"},
	}}
	cards, err := StageCards(src, i18n.ZhCN, nil)
	if err != nil || len(cards) != 1 || cards[0].Fingerprint != "s3.r7" {
		t.Fatalf("cards = %+v %v", cards, err)
	}
}
