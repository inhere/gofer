package job

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// WatchHour is the wall-clock hour a date-only watch deadline lands on.
const WatchHour = 9

// ParseWatchUntil turns a watch deadline written by a person into unix seconds.
// YYYY-MM-DD is that day at WatchHour:00 in loc; Nd (e.g. 3d) is N days after now at
// the same time of day. "" means no deadline. A moment that is not after now is refused.
//
// label names the parameter in the error, so the same rule reads right at every entrance
// ("--until" from the CLI, "until" from MCP).
func ParseWatchUntil(label, raw string, now time.Time, loc *time.Location) (int64, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, nil
	}
	name := strings.TrimSpace(label)
	if name == "" {
		name = "until"
	}
	var t time.Time
	if n, ok := strings.CutSuffix(raw, "d"); ok {
		days, err := strconv.Atoi(n)
		if err != nil || days <= 0 {
			return 0, fmt.Errorf("%s %q: want YYYY-MM-DD or Nd (N days from now, e.g. 3d)", name, raw)
		}
		t = now.AddDate(0, 0, days)
	} else {
		d, err := time.ParseInLocation("2006-01-02", raw, loc)
		if err != nil {
			return 0, fmt.Errorf("%s %q: want YYYY-MM-DD or Nd (N days from now, e.g. 3d)", name, raw)
		}
		t = time.Date(d.Year(), d.Month(), d.Day(), WatchHour, 0, 0, 0, loc)
	}
	if !t.After(now) {
		return 0, fmt.Errorf("%s %q is in the past", name, raw)
	}
	return t.Unix(), nil
}
