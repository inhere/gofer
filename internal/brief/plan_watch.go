package brief

import (
	"strings"
	"time"

	"github.com/inhere/gofer/internal/client"
	"github.com/inhere/gofer/internal/i18n"
)

// watchFact is the 「观察中 · 到 <日期> · <原因>」 fact of a paused plan that carries a
// deadline or a reason.
func watchFact(lang i18n.Lang, p client.Plan) string {
	parts := []string{briefText(lang, "brief.field.watching")}
	if p.PausedUntil > 0 {
		parts = append(parts, briefText(lang, "brief.field.watch_until", "date", time.Unix(p.PausedUntil, 0).Local().Format("2006-01-02")))
	}
	if p.PausedReason != "" {
		parts = append(parts, p.PausedReason)
	}
	return strings.Join(parts, " · ")
}
