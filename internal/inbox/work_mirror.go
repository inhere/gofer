package inbox

import (
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/today"
)

// KindWorkMirrorMissing is the card kind of the merged tracker-mirror hint card.
const KindWorkMirrorMissing = today.KindWorkMirrorMissing

// WorkMirrorSource is what the hint card reads: the items whose flow reached done but which the
// automatic close cannot settle because a linked issue is absent from the tracker mirror
// (work.Service implements it).
type WorkMirrorSource interface {
	MirrorMissing() ([]jobstore.MirrorMissingItem, error)
}

// workMirrorCard is the stable key of the card. It stands for every stranded item at once, so
// the person's read / cleared state follows the fact and not one item.
var workMirrorCard = KindWorkMirrorMissing + ":all"

// workMirrorSummaryRunes bounds the item list on the card.
const workMirrorSummaryRunes = 300

// WorkMirrorCards builds the ONE card that says finished work items cannot close because an
// issue they link is not in the tracker mirror: the mirror never got it, so the item never
// counts as settled (jobstore.AllLinkedIssuesClosed) and stays open turn after turn. The card
// merges every such item, lists the items and their issues, and names the repositories where
// `gofer repo sync` has to run — the one action it offers opens the work page.
func WorkMirrorCards(src WorkMirrorSource, lang i18n.Lang, allow func(string) bool) ([]today.Card, error) {
	items, err := src.MirrorMissing()
	if err != nil || len(items) == 0 {
		return nil, err
	}
	var lines, repos []string
	seen := map[string]bool{}
	var since int64
	for _, it := range items {
		if allow != nil && !allow(it.ProjectKey) {
			continue
		}
		lines = append(lines, i18n.T(lang, "httpapi.inbox_work_mirror_item",
			"item", it.WorkItemID, "title", it.Title, "issues", strings.Join(it.Issues, ", ")))
		if it.Since > since {
			since = it.Since
		}
		for _, r := range it.Repos {
			if r.TrackerID == "" || seen[r.TrackerID] {
				continue
			}
			seen[r.TrackerID] = true
			repos = append(repos, r.TrackerID)
		}
	}
	if len(lines) == 0 {
		return nil, nil
	}
	summary := strings.Join(lines, "; ")
	if utf8.RuneCountInString(summary) > workMirrorSummaryRunes {
		summary = string([]rune(summary)[:workMirrorSummaryRunes]) + "…"
	}
	if len(repos) > 0 {
		summary += " — " + i18n.T(lang, "httpapi.inbox_work_mirror_sync", "repos", strings.Join(repos, ", "))
	}
	return []today.Card{{
		Key:          workMirrorCard,
		Kind:         KindWorkMirrorMissing,
		Title:        i18n.T(lang, "httpapi.inbox_work_mirror_missing", "count", strconv.Itoa(len(lines))),
		Summary:      summary,
		ActivityAt:   since,
		WaitingSince: since,
		Actions: []today.Action{{
			ID: "open", Label: i18n.T(lang, "today.action.open_work"), Style: "link", Value: "/work",
		}},
	}}, nil
}
