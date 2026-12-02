package util

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
	"time"
)

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &buf
}

func TestPhaseTimerReportsOnlyWhenSlow(t *testing.T) {
	buf := captureLog(t)
	prev := SlowPhaseThreshold
	t.Cleanup(func() { SlowPhaseThreshold = prev })

	SlowPhaseThreshold = time.Hour
	fast := NewPhaseTimer()
	fast.Mark("a")
	fast.Report("x.slow", "route", "r")
	if buf.Len() != 0 {
		t.Fatalf("a fast path logged: %s", buf)
	}

	SlowPhaseThreshold = 0
	slow := NewPhaseTimer()
	slow.Mark("cards")
	slow.Mark("digest")
	slow.Mark("cards") // adds to the first mark
	slow.Report("x.slow", "route", "r")
	out := buf.String()
	for _, want := range []string{"x.slow", "event=x.slow", "route=r", "total_ms=", "cards_ms=", "digest_ms="} {
		if !strings.Contains(out, want) {
			t.Fatalf("log lacks %q: %s", want, out)
		}
	}
	if strings.Count(out, "cards_ms=") != 1 {
		t.Fatalf("a repeated phase must be one attribute: %s", out)
	}
	var nilTimer *PhaseTimer
	nilTimer.Mark("a")
	nilTimer.Report("x.slow")
}
