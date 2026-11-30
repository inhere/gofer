package tracker

import (
	"time"

	"github.com/inhere/gofer/internal/i18n"
)

// focusWatchText is the tail of a plan's focus line when the plan is in its watch
// period: 「观察中 · 到 <日期>（<原因>）」, or 「观察期已到，待决定」 once the deadline has
// passed. ok is false for a plan that is not paused or carries neither deadline nor reason
// (a plain pause keeps the next-todo display).
func focusWatchText(lang i18n.Lang, p FocusPlan, now time.Time) (string, bool) {
	if !p.Paused || (p.PausedUntil <= 0 && p.PausedReason == "") {
		return "", false
	}
	if p.PausedUntil > 0 && p.PausedUntil <= now.Unix() {
		return focusText(lang, "plan_watch_due"), true
	}
	reason := truncateRunes(p.PausedReason, focusTitleRunes)
	date := time.Unix(p.PausedUntil, 0).In(now.Location()).Format("2006-01-02")
	switch {
	case p.PausedUntil > 0 && reason != "":
		return focusText(lang, "plan_watch_both", "date", date, "reason", reason), true
	case p.PausedUntil > 0:
		return focusText(lang, "plan_watch_until", "date", date), true
	default:
		return focusText(lang, "plan_watch_reason", "reason", reason), true
	}
}
