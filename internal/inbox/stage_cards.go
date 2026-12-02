package inbox

import (
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/stage"
	"github.com/inhere/gofer/internal/today"
)

// KindStage is the card kind of a stage flow that waits for a person.
const KindStage = today.KindStage

// stageSummaryRunes bounds the gate's missing items on the card.
const stageSummaryRunes = 200

// StageSource is what the flow cards read: the flows that wait (stage.Service implements it).
type StageSource interface {
	Waiting(allow func(string) bool) ([]stage.WaitingFact, error)
}

// StageCards builds the cards of flows that wait for a person (plan F4): the review step's
// approval, a gate that cannot be judged here, a failed verify run. Everything is derived from
// the stored flow on every read, so a card goes away with its fact and nothing is kept.
//
// The card's actions name existing write APIs the console calls: stage_approve is POST
// /v1/work-items/{id}/stage/approve, stage_back is POST .../stage/back with the typed text as
// the reason (a person's note sent back with the flow).
func StageCards(src StageSource, lang i18n.Lang, allow func(string) bool) ([]today.Card, error) {
	facts, err := src.Waiting(allow)
	if err != nil {
		return nil, err
	}
	cards := make([]today.Card, 0, len(facts))
	for _, f := range facts {
		summary := strings.Join(f.Missing, "; ")
		if utf8.RuneCountInString(summary) > stageSummaryRunes {
			summary = string([]rune(summary)[:stageSummaryRunes]) + "…"
		}
		if f.Kind == stage.WaitReview && f.Review != nil {
			summary = reviewSummary(lang, f.Review)
		}
		c := today.Card{
			Key:          KindStage + ":" + f.WorkItemID,
			Kind:         KindStage,
			Subtype:      f.Kind,
			Title:        i18n.T(lang, "httpapi.inbox_stage_"+f.Kind, "title", f.Title, "step", f.Step),
			Summary:      summary,
			ProjectKey:   f.ProjectKey,
			ActivityAt:   f.Since,
			WaitingSince: f.Since,
			Refs:         today.Refs{WorkItemID: f.WorkItemID},
			DocLinks:     stageDocLinks(f.Review),
			Fingerprint:  f.Fingerprint,
		}
		back := today.Action{ID: "stage_back", Label: i18n.T(lang, "today.action.stage_back"), NeedsText: true}
		open := today.Action{ID: "open", Label: i18n.T(lang, "today.action.open_work"), Style: "link", Value: "/work?id=" + f.WorkItemID}
		switch f.Kind {
		case stage.WaitOrphan:
			// The flow outlived its issue: the two ways out are abandoning it or finishing it on
			// the spot (POST …/stage/finish), both of them a person's own decision.
			c.Actions = []today.Action{
				{ID: "stage_finish", Label: i18n.T(lang, "today.action.stage_finish"), Style: "primary"},
				{ID: "stage_drop", Label: i18n.T(lang, "today.action.stage_drop")},
				open,
			}
		case stage.WaitVerifyFailed:
			c.Actions = []today.Action{back, open}
		case stage.WaitFeedback:
			c.Actions = []today.Action{open}
		default:
			c.Actions = []today.Action{
				{ID: "stage_approve", Label: i18n.T(lang, "today.action.approve"), Style: "primary"},
				back, open,
			}
		}
		cards = append(cards, c)
	}
	return cards, nil
}

// stageDocLinks is the card's document list (a review card's design / plan), empty when the
// flow has none: the console makes each entry a reader link carrying the work item.
func stageDocLinks(d *stage.ReviewDetail) []today.DocLink {
	if d == nil || len(d.DocLinks) == 0 {
		return nil
	}
	out := make([]today.DocLink, 0, len(d.DocLinks))
	for _, l := range d.DocLinks {
		out = append(out, today.DocLink{Role: l.Role, Path: l.Path})
	}
	return out
}

// reviewSummary names what a review card asks the person to approve: the documents, the review
// round and the linked issues; a part that is not known is left out.
func reviewSummary(lang i18n.Lang, d *stage.ReviewDetail) string {
	var parts []string
	if len(d.Docs) > 0 {
		parts = append(parts, i18n.T(lang, "httpapi.inbox_stage_review_docs", "docs", strings.Join(d.Docs, ", ")))
	}
	if d.Round > 0 {
		parts = append(parts, i18n.T(lang, "httpapi.inbox_stage_review_round", "round", strconv.Itoa(d.Round)))
	}
	if len(d.Issues) > 0 {
		parts = append(parts, i18n.T(lang, "httpapi.inbox_stage_review_issues", "issues", strings.Join(d.Issues, ", ")))
	}
	summary := strings.Join(parts, "; ")
	if utf8.RuneCountInString(summary) > stageSummaryRunes {
		summary = string([]rune(summary)[:stageSummaryRunes]) + "…"
	}
	return summary
}
