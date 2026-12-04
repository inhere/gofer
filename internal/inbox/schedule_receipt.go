package inbox

import (
	"fmt"

	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/today"
)

// KindScheduleReceipt is the card kind of a patrol schedule whose runs reported nothing
// (design 2026-12-04 R3).
const KindScheduleReceipt = today.KindScheduleReceipt

// ScheduleReceiptCards builds the cards of enabled schedules whose last missing_receipt_alert
// runs called no gofer_submit_result. The condition is read from the schedule row
// (receipt_alert_at set), never from any report text; the card goes away when a run reports
// any decision, or the schedule is disabled or turned off. The fingerprint changes each
// time the card is raised again. allow, when non-nil, is the caller's project scope.
func ScheduleReceiptCards(src ScheduleSource, lang i18n.Lang, allow func(string) bool) ([]today.Card, error) {
	list, err := src.ListSchedules("", true)
	if err != nil {
		return nil, err
	}
	cards := make([]today.Card, 0)
	for _, rec := range list {
		if len(cards) >= scheduleCardScan {
			break
		}
		if rec.Enabled == 0 || rec.ReceiptAlertAt <= 0 || rec.MissingReceiptAlert <= 0 {
			continue
		}
		if allow != nil && !allow(rec.ProjectKey) {
			continue
		}
		lastJob := "-"
		if r, ok, gerr := lastScheduleJob(src, rec.ID); gerr == nil && ok {
			lastJob = r
		}
		cards = append(cards, today.Card{
			Key:          KindScheduleReceipt + ":" + rec.ID,
			Kind:         KindScheduleReceipt,
			Title:        i18n.T(lang, "httpapi.inbox_schedule_receipt", "name", rec.Name, "runs", fmt.Sprint(rec.MissingReceiptAlert)),
			Summary:      i18n.T(lang, "httpapi.inbox_schedule_receipt_summary", "job", lastJob),
			ProjectKey:   rec.ProjectKey,
			ActivityAt:   rec.ReceiptAlertAt,
			WaitingSince: rec.ReceiptAlertAt,
			Refs:         today.Refs{ScheduleID: rec.ID},
			Fingerprint:  jobstore.ScheduleReceiptFingerprint(rec),
			Actions: []today.Action{
				{ID: "open", Label: i18n.T(lang, "today.action.details"), Style: "link", Value: "/schedules"},
			},
		})
	}
	return cards, nil
}
