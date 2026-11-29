package seat

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/sessionrelay"
)

// captureSeatLog routes the default logger into a buffer for one test.
func captureSeatLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	buf := &bytes.Buffer{}
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return buf
}

// logged returns the records with one message, in order.
func logged(buf *bytes.Buffer, msg string) []map[string]any {
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		var rec map[string]any
		if json.Unmarshal([]byte(line), &rec) != nil {
			continue
		}
		if rec["msg"] == msg {
			out = append(out, rec)
		}
	}
	return out
}

// backoffOf reads a seat's retry budget (reason, failures, next attempt).
func backoffOf(s *Service, seatID string) string {
	s.flush.mu.Lock()
	defer s.flush.mu.Unlock()
	if st := s.flush.m[seatID]; st != nil {
		return st.reason
	}
	return ""
}

// failingMessenger reports one delivery reason every time.
type failingMessenger struct{ err error }

func (f *failingMessenger) SendMessage(_ context.Context, _, _, _, _ string) (jobstore.SessionMessage, error) {
	return jobstore.SessionMessage{}, f.err
}

func noTmuxErr() error {
	return &sessionrelay.UndeliverableError{Reason: sessionrelay.ReasonNoTmux, Err: errors.New("no tmux pane")}
}

// TestFlushBackoffFormula pins the doubling and its cap.
func TestFlushBackoffFormula(t *testing.T) {
	for fails, want := range map[int]time.Duration{
		1: flushRetryBase, 2: flushRetryBase * 2, 3: flushRetryBase * 4, 4: flushRetryBase * 8, 6: flushRetryMax, 40: flushRetryMax,
	} {
		if got := flushBackoff(fails); got != want {
			t.Fatalf("flushBackoff(%d) = %v, want %v", fails, got, want)
		}
	}
}

// TestPendingFlushBacksOffAndLogsOncePerReason: a queued text that keeps failing for the same
// reason is retried with a doubling interval, and only the first failure of a reason and its
// recovery are WARN; the repeats drop to DEBUG (gofer-o37a).
func TestPendingFlushBacksOffAndLogsOncePerReason(t *testing.T) {
	buf := captureSeatLog(t)
	e, _, _ := scheduleEnv(t)
	x := e.seat(t, "desk", "")
	e.session(t, "s1", "/d/work/proj")
	if _, err := e.svc.Bind(x.ID, "s1", false, "user"); err != nil {
		t.Fatal(err)
	}
	e.svc.d.Messenger = &failingMessenger{err: noTmuxErr()}
	// Queued while the session is offline; it comes back but cannot be typed into (no tmux),
	// so every sweep lands on the same failure.
	if _, err := e.st.SetSessionState("s1", jobstore.SessionOffline); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.DeliverToSeat(context.Background(), deliverReq(x.ID)); err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.SetSessionState("s1", jobstore.SessionRunning); err != nil {
		t.Fatal(err)
	}

	// The first failing sweep: one WARN naming the reason, then the seat waits.
	if n, err := e.svc.FlushPending(context.Background()); err != nil || n != 0 {
		t.Fatalf("flush = %d, %v", n, err)
	}
	warns := logged(buf, "seat pending flush")
	if len(warns) != 1 || warns[0]["level"] != "WARN" || warns[0]["reason"] != sessionrelay.ReasonNoTmux {
		t.Fatalf("the first failure must WARN once with its reason: %+v", warns)
	}
	if e.svc.flushDue(x.ID) {
		t.Fatal("a seat that just failed must wait before its next attempt")
	}
	// The sweeps inside the interval do not attempt (nor log).
	for i := 0; i < 3; i++ {
		if _, err := e.svc.FlushPending(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if got := logged(buf, "seat pending flush"); len(got) != 1 {
		t.Fatalf("a backed-off seat must not warn again: %+v", got)
	}
	if backoffOf(e.svc, x.ID) != sessionrelay.ReasonNoTmux {
		t.Fatal("the budget must keep the failure's reason")
	}

	// Past the interval it retries and fails again: the repeat is DEBUG, the interval doubles.
	e.now = e.now.Add(flushRetryBase)
	if _, err := e.svc.FlushPending(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := logged(buf, "seat pending flush"); len(got) != 1 {
		t.Fatalf("the repeat must not warn again: %+v", got)
	}
	if got := logged(buf, "seat pending flush still failing"); len(got) != 1 {
		t.Fatalf("the repeat belongs in DEBUG: %+v", got)
	}

	// Kept failing for the same reason: still one WARN, however many attempts.
	for i := 0; i < 6; i++ {
		e.now = e.now.Add(flushRetryMax)
		if _, err := e.svc.FlushPending(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if got := logged(buf, "seat pending flush"); len(got) != 1 {
		t.Fatalf("one reason, one WARN: %+v", got)
	}

	// A different reason is a new first failure: WARN again.
	e.svc.d.Messenger = &failingMessenger{err: &sessionrelay.UndeliverableError{Reason: sessionrelay.ReasonNoRunner, Err: errors.New("no runner")}}
	e.now = e.now.Add(flushRetryMax)
	if _, err := e.svc.FlushPending(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := logged(buf, "seat pending flush"); len(got) != 2 {
		t.Fatalf("a new reason warns again: %+v", got)
	}

	// The fix: the queued text goes out once, and the recovery is a WARN.
	e.svc.d.Messenger = &fakeMessenger{}
	e.now = e.now.Add(flushRetryMax)
	if n, err := e.svc.FlushPending(context.Background()); err != nil || n != 1 {
		t.Fatalf("flush after the fix = %d, %v", n, err)
	}
	if got := logged(buf, "seat pending flush recovered"); len(got) != 1 {
		t.Fatalf("the recovery warns once: %+v", got)
	}
	if !e.svc.flushDue(x.ID) || backoffOf(e.svc, x.ID) != "" {
		t.Fatal("a recovered seat has no backoff")
	}
}

// TestFlushSeatOfResetsTheBackoff: a session that just came back asks for an immediate
// attempt, so the next sweep failure warns again instead of hiding behind the old backoff.
func TestFlushSeatOfResetsTheBackoff(t *testing.T) {
	captureSeatLog(t)
	e, _, _ := scheduleEnv(t)
	x := e.seat(t, "desk", "")
	e.session(t, "s1", "/d/work/proj")
	if _, err := e.svc.Bind(x.ID, "s1", false, "user"); err != nil {
		t.Fatal(err)
	}
	e.svc.d.Messenger = &failingMessenger{err: noTmuxErr()}
	if _, err := e.st.SetSessionState("s1", jobstore.SessionOffline); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.DeliverToSeat(context.Background(), deliverReq(x.ID)); err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.SetSessionState("s1", jobstore.SessionRunning); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.FlushPending(context.Background()); err != nil {
		t.Fatal(err)
	}
	if e.svc.flushDue(x.ID) {
		t.Fatal("the sweep's failure must back off")
	}
	// The came-back report attempts at once and fails again: its error is the caller's to log,
	// and the budget starts over so the next sweep warns about its own failure.
	if _, err := e.svc.FlushSeatOf(context.Background(), "s1"); err == nil {
		t.Fatal("the messenger still fails")
	}
	if !e.svc.flushDue(x.ID) || backoffOf(e.svc, x.ID) != "" {
		t.Fatal("a came-back report clears the backoff for an immediate attempt")
	}
}
