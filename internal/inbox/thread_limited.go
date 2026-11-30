package inbox

import (
	"strconv"

	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/today"
)

// KindThreadLimited is the card kind of an external thread stopped by its daily dispatch cap.
const KindThreadLimited = today.KindThreadLimited

// threadCardScan bounds how many limited threads one request turns into cards.
const threadCardScan = 100

// ThreadSource is the slice of the job store the limited-thread cards read.
type ThreadSource interface {
	ListThreadsLimited() ([]jobstore.Thread, error)
	ListThreadEvents(threadID, state string) ([]jobstore.ThreadEvent, error)
}

// ThreadLimitedCards builds the cards of external threads that hit the daily dispatch cap
// with events still pending. The condition is read from the thread rows (limited_at set, a
// pending event left), so the card goes away on its own once the thread dispatches again.
// A source that cannot list threads yields no cards. allow, when non-nil, is the caller's
// project scope.
func ThreadLimitedCards(src any, lang i18n.Lang, allow func(string) bool) ([]today.Card, error) {
	ts, ok := src.(ThreadSource)
	if !ok {
		return nil, nil
	}
	list, err := ts.ListThreadsLimited()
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
		pending, err := ts.ListThreadEvents(th.ID, jobstore.ThreadEventPending)
		if err != nil {
			return nil, err
		}
		c := today.Card{
			Key:          KindThreadLimited + ":" + th.ID,
			Kind:         KindThreadLimited,
			Title:        i18n.T(lang, "httpapi.inbox_thread_limited", "thread", th.Source+" "+th.ExternalKey, "n", strconv.Itoa(len(pending))),
			Summary:      i18n.T(lang, "httpapi.inbox_thread_limited_summary"),
			ProjectKey:   th.ProjectKey,
			ActivityAt:   th.LimitedAt,
			WaitingSince: th.LimitedAt,
			Refs:         today.Refs{ThreadID: th.ID, WorkItemID: th.WorkItemID},
		}
		if th.WorkItemID != "" {
			c.Actions = []today.Action{{ID: "open", Label: i18n.T(lang, "today.action.details"), Style: "link", Value: "/work?id=" + th.WorkItemID}}
		}
		cards = append(cards, c)
	}
	return cards, nil
}
