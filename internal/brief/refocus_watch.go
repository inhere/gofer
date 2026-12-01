package brief

import (
	"strings"
	"time"

	"github.com/inhere/gofer/internal/i18n"
)

// refocusWatchFact spells a plan's watch period for the re-injection line, in the same
// words the plan brief uses: 「观察中 · 到 <日期> · <原因>」, or 「观察期已到，待决定」 once
// the server says the deadline has passed. "" for a plan that carries no watch.
func refocusWatchFact(lang i18n.Lang, w *RefocusWatch) string {
	if w == nil {
		return ""
	}
	if w.Due {
		return briefText(lang, "brief.refocus.watch_due")
	}
	parts := []string{briefText(lang, "brief.field.watching")}
	if w.Until > 0 {
		parts = append(parts, briefText(lang, "brief.field.watch_until", "date", time.Unix(w.Until, 0).Local().Format("2006-01-02")))
	}
	if w.Reason != "" {
		parts = append(parts, w.Reason)
	}
	return strings.Join(parts, " · ")
}
