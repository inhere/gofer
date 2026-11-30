package inbox

import (
	"strconv"

	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/today"
)

// KindThreadDropped is the card kind of an external thread whose batch was given up.
const KindThreadDropped = today.KindThreadDropped

// ThreadDroppedSource is the slice of the job store the dropped-thread cards read.
type ThreadDroppedSource interface {
	ListThreadsDropped() ([]jobstore.Thread, error)
}

// ThreadDroppedCards builds the cards of external threads whose batch the scheduler gave up
// after repeated failures to send it. The condition is read from the thread rows
// (dropped_at set), so the card goes away on its own once the thread dispatches again. A
// source that cannot list them yields no cards. allow, when non-nil, is the caller's project
// scope.
func ThreadDroppedCards(src any, lang i18n.Lang, allow func(string) bool) ([]today.Card, error) {
	ts, ok := src.(ThreadDroppedSource)
	if !ok {
		return nil, nil
	}
	list, err := ts.ListThreadsDropped()
	if err != nil {
		return nil, err
	}
	cards := make([]today.Card, 0)
	for _, th := range list {
		if len(cards) >= threadCardScan {
			break
		}
		if allow != nil && !allow(th.ProjectKey) {
			continue
		}
		c := today.Card{
			Key:          KindThreadDropped + ":" + th.ID,
			Kind:         KindThreadDropped,
			Title:        i18n.T(lang, "httpapi.inbox_thread_dropped", "thread", th.Source+" "+th.ExternalKey, "n", strconv.Itoa(th.DropCount)),
			Summary:      i18n.T(lang, "httpapi.inbox_thread_dropped_summary", "reason", th.DropNote),
			ProjectKey:   th.ProjectKey,
			ActivityAt:   th.DroppedAt,
			WaitingSince: th.DroppedAt,
			Refs:         today.Refs{ThreadID: th.ID, WorkItemID: th.WorkItemID},
		}
		if th.WorkItemID != "" {
			c.Actions = []today.Action{{ID: "open", Label: i18n.T(lang, "today.action.details"), Style: "link", Value: "/work?id=" + th.WorkItemID}}
		}
		cards = append(cards, c)
	}
	return cards, nil
}
