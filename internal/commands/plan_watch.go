package commands

import (
	"strings"
	"time"

	"github.com/inhere/gofer/internal/client"
	"github.com/inhere/gofer/internal/job"
)

// planPauseOpts holds `plan pause --until / --reason`.
var planPauseOpts = struct {
	until  string
	reason string
}{}

// parseWatchUntil turns --until into unix seconds. YYYY-MM-DD is that day at 09:00 in
// loc; Nd (e.g. 3d) is N days after now at the same time of day. "" means no deadline.
// A moment that is not after now is refused.
func parseWatchUntil(raw string, now time.Time, loc *time.Location) (int64, error) {
	return job.ParseWatchUntil("--until", raw, now, loc)
}

// watchLocation is the zone a date-only --until and the shown dates use: the server's.
func watchLocation() *time.Location {
	if off, ok := serverTZ(); ok {
		return time.FixedZone("", off)
	}
	return time.Local
}

// planWatchNote renders the 「观察中 · 到 <日期> · <原因>」 line of a paused plan that
// carries a deadline or a reason; "" for a plain pause (or a plan that is not paused).
func planWatchNote(p client.Plan) string {
	if !p.Paused || (p.PausedUntil <= 0 && p.PausedReason == "") {
		return ""
	}
	parts := []string{cliText("cli.plan.watch.label")}
	if p.PausedUntil > 0 {
		parts = append(parts, cliText("cli.plan.watch.until", "date", time.Unix(p.PausedUntil, 0).In(watchLocation()).Format("2006-01-02")))
	}
	if p.PausedReason != "" {
		parts = append(parts, p.PausedReason)
	}
	return strings.Join(parts, " · ")
}
