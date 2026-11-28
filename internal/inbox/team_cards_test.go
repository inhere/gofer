package inbox

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/team"
	"github.com/inhere/gofer/internal/today"
)

type fakeTeamSource struct {
	facts []team.AttentionFact
	err   error
}

func (f fakeTeamSource) Attention(allow func(string) bool) ([]team.AttentionFact, error) {
	var out []team.AttentionFact
	for _, x := range f.facts {
		if allow == nil || allow(x.ProjectKey) {
			out = append(out, x)
		}
	}
	return out, f.err
}

// A team whose leader missed its evaluations is one 「等我」 entry under the attention class,
// filed by the team; the card kind is an inbox kind in the action column.
func TestTeamCardsAreAttentionSubjects(t *testing.T) {
	src := fakeTeamSource{facts: []team.AttentionFact{
		{TeamID: "t1", Name: "core", ProjectKey: "p", Kind: team.AttentionMissingEval, Since: 100},
		{TeamID: "t2", Name: "other", ProjectKey: "q", Kind: team.AttentionMissingEval, Since: 200},
	}}
	cards, err := TeamCards(src, i18n.EN, nil)
	if err != nil || len(cards) != 2 {
		t.Fatalf("cards = %+v %v", cards, err)
	}
	c := cards[0]
	if c.Key != "team:t1" || c.Kind != today.KindTeam || c.Subtype != team.AttentionMissingEval || c.Refs.TeamID != "t1" || c.WaitingSince != 100 {
		t.Fatalf("card = %+v", c)
	}
	subs := SubjectsOf(i18n.EN, cards)
	if len(subs) != 2 || subs[0].Key != "team:t1" || subs[0].Category != CatAttention || subs[0].Type != "team" || subs[0].Ref != "t1" {
		t.Fatalf("subjects = %+v", subs)
	}
	waiting, _, err := WaitingSubjects(WaitingInput{Lang: i18n.EN, Team: src, Allow: func(p string) bool { return p == "p" }}, nil)
	if err != nil || len(waiting) != 1 || waiting[0].Key != "team:t1" {
		t.Fatalf("scoped waiting = %+v %v", waiting, err)
	}
	if _, err := TeamCards(fakeTeamSource{err: errors.New("boom")}, i18n.EN, nil); err == nil {
		t.Fatal("a failing source must fail the cards")
	}
	if config.InboxDefaultColumn(today.KindTeam) != "action" || today.CanAdvise(today.KindTeam) ||
		!slices.Equal(config.InboxKindEvents(today.KindTeam), []string{"session.awaiting_reply"}) {
		t.Fatal("team kind policy wrong")
	}
}

// The two derived facts get their own card keys and texts; missing_eval keeps its key. A team's
// facts fold into one waiting entry.
func TestTeamCardsOfDerivedFacts(t *testing.T) {
	src := fakeTeamSource{facts: []team.AttentionFact{
		{TeamID: "t1", Name: "core", ProjectKey: "p", Kind: team.AttentionMissingEval, Since: 100},
		{TeamID: "t1", Name: "core", ProjectKey: "p", Kind: team.AttentionMembersOffline, Since: 90, Count: 4},
		{TeamID: "t1", Name: "core", ProjectKey: "p", Kind: team.AttentionRelayHanded, Since: 80},
	}}
	for _, lang := range []i18n.Lang{i18n.EN, i18n.ZhCN} {
		cards, err := TeamCards(src, lang, nil)
		if err != nil || len(cards) != 3 {
			t.Fatalf("cards = %+v %v", cards, err)
		}
		if cards[0].Key != "team:t1" || cards[1].Key != "team:t1:members_offline" || cards[2].Key != "team:t1:relay_handed" {
			t.Fatalf("keys = %q %q %q", cards[0].Key, cards[1].Key, cards[2].Key)
		}
		for i, c := range cards {
			if c.Refs.TeamID != "t1" || c.Title == "" || strings.Contains(c.Title, "{") || strings.Contains(c.Title, "httpapi.") ||
				c.Summary == "" || strings.Contains(c.Summary, "{") || strings.Contains(c.Summary, "httpapi.") {
				t.Fatalf("card %d text = %q / %q", i, c.Title, c.Summary)
			}
		}
		if !strings.Contains(cards[1].Title, "4") || cards[1].WaitingSince != 90 {
			t.Fatalf("members_offline card = %+v", cards[1])
		}
		if subs := SubjectsOf(lang, cards); len(subs) != 1 || subs[0].Category != CatAttention || subs[0].Card.Subtype != team.AttentionMissingEval {
			t.Fatalf("subjects = %+v", subs)
		}
	}
}
