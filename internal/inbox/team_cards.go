package inbox

import (
	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/team"
	"github.com/inhere/gofer/internal/today"
)

// KindTeam is the card kind of a team that needs a person.
const KindTeam = today.KindTeam

// TeamSource is what the team cards read: the teams that need a person (team.Service implements
// it).
type TeamSource interface {
	Attention(allow func(string) bool) ([]team.AttentionFact, error)
}

// TeamCards builds the cards of teams that need a person (plan 2026-11-26-team-plan.md §2.4,
// §2.6): the leader missed MissingEvalLimit evaluations in a row (missing_eval), a relay was
// handed to the leader by the loop guard (relay_handed), or letters wait while no member seat
// is live (members_offline). Everything is derived from stored rows on every read, so a card
// goes away with its fact and nothing is kept. A team's facts fold into one 「等我」 entry (they
// share the subject team:<id>), the first fact in the order of Attention wins.
func TeamCards(src TeamSource, lang i18n.Lang, allow func(string) bool) ([]today.Card, error) {
	facts, err := src.Attention(allow)
	if err != nil {
		return nil, err
	}
	cards := make([]today.Card, 0, len(facts))
	for _, f := range facts {
		key, n := KindTeam+":"+f.TeamID, team.MissingEvalLimit
		if f.Kind != team.AttentionMissingEval {
			// missing_eval keeps its original key; the other facts of the team get their own.
			key, n = key+":"+f.Kind, f.Count
		}
		cards = append(cards, today.Card{
			Key:          key,
			Kind:         KindTeam,
			Subtype:      f.Kind,
			Title:        i18n.T(lang, "httpapi.inbox_team_"+f.Kind, "team", f.Name, "n", n),
			Summary:      i18n.T(lang, "httpapi.inbox_team_"+f.Kind+"_summary", "team", f.Name),
			ProjectKey:   f.ProjectKey,
			ActivityAt:   f.Since,
			WaitingSince: f.Since,
			Refs:         today.Refs{TeamID: f.TeamID},
			Actions: []today.Action{
				{ID: "open", Label: i18n.T(lang, "today.action.open_team"), Style: "link", Value: "/team?id=" + f.TeamID},
			},
		})
	}
	return cards, nil
}
