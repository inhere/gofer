package inbox

import (
	"time"

	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/today"
)

// KindPlanWatchDue is the card kind of a plan whose watch period has ended.
const KindPlanWatchDue = today.KindPlanWatchDue

// planWatchCardScan bounds how many due plans one request turns into cards.
const planWatchCardScan = 100

// planWatchDefaultDays is the days the 「再观察」 action starts with.
const planWatchDefaultDays = "3"

// PlanWatchSource is the slice of the job store the watch-due cards read.
type PlanWatchSource interface {
	ListPlansWatchDue(now int64, limit int) ([]jobstore.Plan, error)
	UnixNow() int64
}

// PlanWatchDueCards builds the cards of plans whose watch period ended: still paused with
// a deadline that has passed, not done or archived. The condition is read from the plan
// rows, so resuming, moving the deadline out or ending the plan removes the card on its
// own; nothing here resumes a plan. A source that cannot list plans yields no cards.
// allow, when non-nil, is the caller's project scope. Longest overdue first.
func PlanWatchDueCards(src any, lang i18n.Lang, allow func(string) bool) ([]today.Card, error) {
	ws, ok := src.(PlanWatchSource)
	if !ok {
		return nil, nil
	}
	list, err := ws.ListPlansWatchDue(ws.UnixNow(), planWatchCardScan)
	if err != nil {
		return nil, err
	}
	cards := make([]today.Card, 0, len(list))
	for _, p := range list {
		if allow != nil && !allow(p.ProjectKey) {
			continue
		}
		name := p.PlanID
		if p.Title != "" {
			name = p.PlanID + " " + p.Title
		}
		date := time.Unix(p.PausedUntil, 0).Format("2006-01-02")
		summary := i18n.T(lang, "httpapi.inbox_plan_watch_due_summary", "date", date)
		if p.PausedReason != "" {
			summary = i18n.T(lang, "httpapi.inbox_plan_watch_due_summary_reason", "date", date, "reason", p.PausedReason)
		}
		cards = append(cards, today.Card{
			Key:          KindPlanWatchDue + ":" + p.PlanID,
			Kind:         KindPlanWatchDue,
			Title:        i18n.T(lang, "httpapi.inbox_plan_watch_due", "plan", name),
			Summary:      summary,
			ProjectKey:   p.ProjectKey,
			ActivityAt:   p.PausedUntil,
			WaitingSince: p.PausedUntil,
			Refs:         today.Refs{PlanID: p.PlanID},
			Fingerprint:  jobstore.PlanFingerprint(p),
			Actions: []today.Action{
				{ID: "resume", Label: i18n.T(lang, "today.action.resume"), Style: "primary", Value: p.PlanID},
				{ID: "extend_watch", Label: i18n.T(lang, "today.action.extend_watch"), Value: planWatchDefaultDays, OptionalText: true},
				{ID: "finish_plan", Label: i18n.T(lang, "today.action.finish_plan"), Value: p.PlanID},
				{ID: "open", Label: i18n.T(lang, "today.action.open_plan"), Style: "link", Value: "/plans/" + p.PlanID},
			},
		})
	}
	return cards, nil
}
