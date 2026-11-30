package commands

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/inhere/gofer/internal/client"
)

// TestParseWatchUntil: a date is that day at 09:00 in the given zone, Nd is N days later at
// the same time, empty is no deadline, and a past date or garbage is refused.
func TestParseWatchUntil(t *testing.T) {
	loc := time.FixedZone("", 8*3600)
	now := time.Date(2026, 12, 1, 15, 30, 0, 0, loc)

	got, err := parseWatchUntil("2026-12-05", now, loc)
	if err != nil || got != time.Date(2026, 12, 5, 9, 0, 0, 0, loc).Unix() {
		t.Fatalf("date = %d err=%v, want 2026-12-05 09:00 +08:00", got, err)
	}
	got, err = parseWatchUntil("3d", now, loc)
	if err != nil || got != now.AddDate(0, 0, 3).Unix() {
		t.Fatalf("3d = %d err=%v, want now+3 days", got, err)
	}
	if got, err = parseWatchUntil("", now, loc); err != nil || got != 0 {
		t.Fatalf("empty = %d err=%v, want 0", got, err)
	}
	for _, bad := range []string{"2026-11-30", "2026-12-01", "0d", "-2d", "xd", "12/05", "tomorrow"} {
		if _, err := parseWatchUntil(bad, now, loc); err == nil {
			t.Errorf("parseWatchUntil(%q) accepted, want an error", bad)
		}
	}
}

// TestPlanWatchNoteForms: both parts, only one of them, and the plain pause (no line).
func TestPlanWatchNoteForms(t *testing.T) {
	t.Setenv("GOFER_LANG", "zh-CN")
	until := time.Date(2026, 12, 5, 9, 0, 0, 0, watchLocation()).Unix()
	cases := []struct {
		p    client.Plan
		want string
	}{
		{client.Plan{Paused: true, PausedUntil: until, PausedReason: "看发布"}, "观察中 · 到 2026-12-05 · 看发布"},
		{client.Plan{Paused: true, PausedReason: "看发布"}, "观察中 · 看发布"},
		{client.Plan{Paused: true, PausedUntil: until}, "观察中 · 到 2026-12-05"},
		{client.Plan{Paused: true}, ""},
		{client.Plan{PausedReason: "stale"}, ""},
	}
	for _, c := range cases {
		if got := planWatchNote(c.p); got != c.want {
			t.Errorf("planWatchNote(%+v) = %q, want %q", c.p, got, c.want)
		}
	}
	if !strings.Contains(planWatchNote(client.Plan{Paused: true, PausedReason: "r"}), "r") {
		t.Fatal("reason missing")
	}
}

// TestPlanPauseWatchFlags: `plan pause --until Nd --reason` sends both in the pause body,
// a plain pause sends none, and a past date is refused before any request.
func TestPlanPauseWatchFlags(t *testing.T) {
	var pauseBody map[string]any
	var pauses int
	ts := isolateTodoCLI(t, func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/pause") {
			http.NotFound(w, r)
			return
		}
		pauses++
		pauseBody = nil
		_ = json.NewDecoder(r.Body).Decode(&pauseBody)
		until, _ := pauseBody["until"].(float64)
		reason, _ := pauseBody["reason"].(string)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(client.Plan{PlanID: "plan-1", Status: "open", Paused: true, PausedUntil: int64(until), PausedReason: reason})
	})
	t.Cleanup(resetPlanFlagGlobals)

	before := time.Now()
	if code := NewApp("test").Run([]string{"plan", "pause", "--server", ts.URL, "--until", "3d", "--reason", "watch it", "plan-1"}); code != 0 {
		t.Fatalf("pause exit code=%d", code)
	}
	until, _ := pauseBody["until"].(float64)
	if d := time.Unix(int64(until), 0).Sub(before); d < 71*time.Hour || d > 73*time.Hour || pauseBody["reason"] != "watch it" {
		t.Fatalf("pause body = %v, want until about 72h out and the reason", pauseBody)
	}

	resetPlanFlagGlobals()
	if code := NewApp("test").Run([]string{"plan", "pause", "--server", ts.URL, "plan-1"}); code != 0 {
		t.Fatalf("plain pause exit code=%d", code)
	}
	if len(pauseBody) != 0 {
		t.Fatalf("a plain pause sent %v, want no body", pauseBody)
	}

	resetPlanFlagGlobals()
	n := pauses
	if code := NewApp("test").Run([]string{"plan", "pause", "--server", ts.URL, "--until", "2020-01-01", "plan-1"}); code == 0 || pauses != n {
		t.Fatalf("past --until: exit=%d requests=%d, want a refusal with no request", code, pauses-n)
	}
}
