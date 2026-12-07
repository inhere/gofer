package httpapi

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"testing"

	"github.com/inhere/gofer/internal/job/workflow"
	"github.com/inhere/gofer/internal/util"
)

// captureEvents runs fn with a JSON logger and returns the rows keyed by their event name.
func captureEvents(t *testing.T, fn func()) map[string]map[string]any {
	t.Helper()
	b := &lockedBuffer{} // locked: server goroutines log through the default logger too
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(b, nil)))
	defer slog.SetDefault(old)
	fn()
	out := map[string]map[string]any{}
	for _, line := range bytes.Split(bytes.TrimSpace(b.Bytes()), []byte{'\n'}) {
		var row map[string]any
		if json.Unmarshal(line, &row) == nil {
			if ev, ok := row["event"].(string); ok {
				out[ev] = row
			}
		}
	}
	return out
}

func requireFields(t *testing.T, row map[string]any, event string, fields ...string) {
	t.Helper()
	if row == nil {
		t.Fatalf("no %s row was logged", event)
	}
	for _, f := range fields {
		if _, ok := row[f]; !ok {
			t.Fatalf("%s lacks field %s: %v", event, f, row)
		}
	}
}

// TestSlowPhaseLogsNameTheSlowPart: with every request counting as slow, the slow routes log one
// row per event with the timing of each part, and the answers are unchanged.
func TestSlowPhaseLogsNameTheSlowPart(t *testing.T) {
	prev := util.SlowPhaseThreshold
	util.SlowPhaseThreshold = 0
	t.Cleanup(func() { util.SlowPhaseThreshold = prev })
	s := newTestServer(t, testToken, false)

	var wfID string
	ev := captureEvents(t, func() {
		resp := do(t, s, http.MethodPost, "/v1/workflows", testToken, workflow.Spec{Title: "chain", Steps: []workflow.StepSpec{echoStep("a")}})
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("create status=%d", resp.StatusCode)
		}
		var created struct {
			ID string `json:"id"`
		}
		decode(t, resp, &created)
		wfID = created.ID
	})
	requireFields(t, ev["workflow.submit_slow"], "workflow.submit_slow", "total_ms", "checks_ms", "submit_ms")

	ev = captureEvents(t, func() {
		resp := do(t, s, http.MethodGet, "/v1/workflows/"+wfID, testToken, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("detail status=%d", resp.StatusCode)
		}
		resp.Body.Close()
	})
	requireFields(t, ev["workflow.detail_slow"], "workflow.detail_slow", "workflow_id", "total_ms", "header_ms", "steps_ms")
	requireFields(t, ev["workflow.steps_slow"], "workflow.steps_slow", "workflow_id", "jobs_ms", "header_ms", "spec_ms")

	ev = captureEvents(t, func() {
		resp := do(t, s, http.MethodGet, "/v1/today", testToken, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("today status=%d", resp.StatusCode)
		}
		resp.Body.Close()
	})
	requireFields(t, ev["today.slow"], "today.slow", "total_ms", "cards_ms", "digest_ms", "status_ms", "running_ms")
	requireFields(t, ev["today.cards_slow"], "today.cards_slow", "total_ms", "interactions_ms", "reviews_ms", "approvals_ms")
	requireFields(t, ev["waiting.slow"], "waiting.slow", "total_ms", "caller_tokens_ms", "health_ms", "subjects_ms")
	requireFields(t, ev["inbox.sources_slow"], "inbox.sources_slow", "total_ms", "terminal_ms", "child_wake_ms")

	ev = captureEvents(t, func() {
		resp := do(t, s, http.MethodPost, "/v1/sessions", testToken, map[string]any{"session_id": "sid-slow", "agent": "claude", "event": "SessionStart"})
		resp.Body.Close()
		resp = do(t, s, http.MethodPost, "/v1/sessions/sid-slow/heartbeat", testToken, map[string]any{"event": "Stop"})
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("heartbeat status=%d", resp.StatusCode)
		}
		resp.Body.Close()
	})
	requireFields(t, ev["session.heartbeat_slow"], "session.heartbeat_slow", "event_type", "total_ms", "relay_ms", "view_ms", "stage_brief_ms")
}

// TestSlowPhaseLogsStaySilentWhenFast: under the default threshold a quick request logs none of them.
func TestSlowPhaseLogsStaySilentWhenFast(t *testing.T) {
	s := newTestServer(t, testToken, false)
	ev := captureEvents(t, func() {
		resp := do(t, s, http.MethodGet, "/v1/today", testToken, nil)
		resp.Body.Close()
	})
	for name := range ev {
		switch name {
		case "today.slow", "today.cards_slow", "waiting.slow", "inbox.sources_slow":
			t.Fatalf("a fast request logged %s", name)
		}
	}
}
