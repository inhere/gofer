package httpapi

import (
	"regexp"
	"testing"
	"time"
)

// shortObjectIDRe is the short object id shape plans, todos, workflows, decisions and
// schedules mint: "<prefix><yymmddHHMM>-<6 lowercase hex>". Ids created before the change
// keep the longer "<prefix>20060102-150405-<8 hex>" form and stay valid, so tests use this
// only to pin freshly generated ids.
var shortObjectIDRe = regexp.MustCompile(`^[a-z]+-[0-9]{10}-[0-9a-f]{6}$`)

func TestNewScheduleIDIsShortAndTimeStamped(t *testing.T) {
	now := time.Date(2026, 12, 3, 10, 7, 0, 0, time.Local)
	id := newScheduleID(now)
	if !regexp.MustCompile(`^sch-2612031007-[0-9a-f]{6}$`).MatchString(id) {
		t.Fatalf("id = %q, want sch-2612031007-<6 hex>", id)
	}
	if len(id) > 30 {
		t.Fatalf("id %q is longer than the CLI list column (30)", id)
	}
	if other := newScheduleID(now); other == id {
		t.Fatalf("two ids in the same minute collide: %q", id)
	}
}
