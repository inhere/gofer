package tracker

import (
	"testing"
	"time"

	"github.com/gookit/goutil/x/assert"
)

// TestRenderFocusPlanWatchForms: a watched plan shows 「观察中 · 到 <日期>（<原因>）」 instead
// of its next todo, an expired one shows 「观察期已到，待决定」, and a plain pause (no date,
// no reason) keeps the next-todo display.
func TestRenderFocusPlanWatchForms(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.Local)
	future := time.Date(2026, 12, 5, 9, 0, 0, 0, time.Local).Unix()
	past := time.Date(2026, 11, 28, 9, 0, 0, 0, time.Local).Unix()
	render := func(p FocusPlan) string {
		p.ID, p.Title, p.Done, p.Total, p.NextTodo, p.Paused = "plan-a", "收尾", 1, 4, "发版", true
		return RenderFocus(FocusInput{Now: now, Plans: []FocusPlan{p}})
	}

	out := render(FocusPlan{PausedUntil: future, PausedReason: "看线上"})
	assert.StrContains(t, out, "- plan plan-a「收尾」1/4，观察中 · 到 2026-12-05（看线上）\n")
	assert.NotContains(t, out, "下一步")

	assert.StrContains(t, render(FocusPlan{PausedUntil: future}), "1/4，观察中 · 到 2026-12-05\n")
	assert.StrContains(t, render(FocusPlan{PausedReason: "看线上"}), "1/4，观察中（看线上）\n")

	out = render(FocusPlan{PausedUntil: past, PausedReason: "看线上"})
	assert.StrContains(t, out, "1/4，观察期已到，待决定\n")
	assert.NotContains(t, out, "下一步")

	assert.StrContains(t, render(FocusPlan{}), "1/4，下一步：发版\n")
}
