package tracker

import (
	"time"

	"github.com/inhere/gofer/internal/i18n"
)

// FocusWatch is a plan's watch period as the focus displays read it: why the plan is
// held ("" = no reason given), the deadline it was given (unix seconds, 0 = no deadline)
// and whether that deadline has passed.
type FocusWatch struct {
	Reason string
	Until  int64
	Due    bool
}

// PlanWatchIn reports the watch period a paused plan carries at now. ok is false for a
// plan that is not paused or has neither deadline nor reason: a plain pause keeps the
// next-todo display. The ONE judgment behind every focus entrance (the opening focus and
// GET /v1/sessions/{sid}/focus).
func PlanWatchIn(paused bool, until int64, reason string, now time.Time) (FocusWatch, bool) {
	if !paused || (until <= 0 && reason == "") {
		return FocusWatch{}, false
	}
	return FocusWatch{Reason: reason, Until: until, Due: until > 0 && until <= now.Unix()}, true
}

// focusWatchText is the tail of a plan's focus line when the plan is in its watch
// period: 「观察中 · 到 <日期>（<原因>）」, or 「观察期已到，待决定」 once the deadline has
// passed. ok is false for a plan that is not paused or carries neither deadline nor reason
// (a plain pause keeps the next-todo display).
func focusWatchText(lang i18n.Lang, p FocusPlan, now time.Time) (string, bool) {
	w, ok := PlanWatchIn(p.Paused, p.PausedUntil, p.PausedReason, now)
	if !ok {
		return "", false
	}
	if w.Due {
		return focusText(lang, "plan_watch_due"), true
	}
	reason := truncateRunes(w.Reason, focusTitleRunes)
	date := time.Unix(w.Until, 0).In(now.Location()).Format("2006-01-02")
	switch {
	case w.Until > 0 && reason != "":
		return focusText(lang, "plan_watch_both", "date", date, "reason", reason), true
	case w.Until > 0:
		return focusText(lang, "plan_watch_until", "date", date), true
	default:
		return focusText(lang, "plan_watch_reason", "reason", reason), true
	}
}
