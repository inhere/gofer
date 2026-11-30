package commands

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/inhere/gofer/internal/client"
)

// planPauseOpts holds `plan pause --until / --reason`.
var planPauseOpts = struct {
	until  string
	reason string
}{}

// watchHour is the wall-clock hour a date-only --until lands on.
const watchHour = 9

// parseWatchUntil turns --until into unix seconds. YYYY-MM-DD is that day at 09:00 in
// loc; Nd (e.g. 3d) is N days after now at the same time of day. "" means no deadline.
// A moment that is not after now is refused.
func parseWatchUntil(raw string, now time.Time, loc *time.Location) (int64, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, nil
	}
	var t time.Time
	if n, ok := strings.CutSuffix(raw, "d"); ok {
		days, err := strconv.Atoi(n)
		if err != nil || days <= 0 {
			return 0, fmt.Errorf("--until %q: want YYYY-MM-DD or Nd (N days from now, e.g. 3d)", raw)
		}
		t = now.AddDate(0, 0, days)
	} else {
		d, err := time.ParseInLocation("2006-01-02", raw, loc)
		if err != nil {
			return 0, fmt.Errorf("--until %q: want YYYY-MM-DD or Nd (N days from now, e.g. 3d)", raw)
		}
		t = time.Date(d.Year(), d.Month(), d.Day(), watchHour, 0, 0, 0, loc)
	}
	if !t.After(now) {
		return 0, fmt.Errorf("--until %q is in the past", raw)
	}
	return t.Unix(), nil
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
