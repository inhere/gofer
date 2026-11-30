package httpapi

import (
	"net/http"
	"testing"
	"time"
)

type planWatchView struct {
	PlanID       string `json:"plan_id"`
	Paused       bool   `json:"paused"`
	PausedReason string `json:"paused_reason"`
	PausedUntil  int64  `json:"paused_until"`
}

// TestPlanPauseWatchRoundTrip: pause takes until (unix seconds or RFC 3339) and reason and
// the plan JSON reports them; resume clears both; a past or malformed until is a 400.
func TestPlanPauseWatchRoundTrip(t *testing.T) {
	t.Parallel()
	s := newTestServer(t, testToken, false)
	r := do(t, s, http.MethodPost, "/v1/plans", testToken, map[string]string{"plan_id": "plan-watch-http", "title": "w", "project": "self"})
	if r.StatusCode != http.StatusOK {
		t.Fatalf("create plan status=%d", r.StatusCode)
	}
	r.Body.Close()

	until := time.Now().Add(72 * time.Hour).Unix()
	r = do(t, s, http.MethodPost, "/v1/plans/plan-watch-http/pause", testToken, map[string]any{"until": until, "reason": "  watch the rollout "})
	if r.StatusCode != http.StatusOK {
		t.Fatalf("pause status=%d, want 200", r.StatusCode)
	}
	var v planWatchView
	v = planWatchView{}
	decode(t, r, &v)
	if !v.Paused || v.PausedUntil != until || v.PausedReason != "watch the rollout" {
		t.Fatalf("paused plan = %+v, want until=%d and the trimmed reason", v, until)
	}

	// RFC 3339 replaces the note (an extension).
	rfc := time.Now().Add(96 * time.Hour).UTC().Truncate(time.Second)
	r = do(t, s, http.MethodPost, "/v1/plans/plan-watch-http/pause", testToken, map[string]any{"until": rfc.Format(time.RFC3339)})
	if r.StatusCode != http.StatusOK {
		t.Fatalf("pause rfc status=%d, want 200", r.StatusCode)
	}
	v = planWatchView{}
	decode(t, r, &v)
	if v.PausedUntil != rfc.Unix() || v.PausedReason != "" {
		t.Fatalf("extended plan = %+v, want until=%d and no reason", v, rfc.Unix())
	}

	// The read side carries the same fields.
	r = do(t, s, http.MethodGet, "/v1/plans/plan-watch-http", testToken, nil)
	v = planWatchView{}
	decode(t, r, &v)
	if !v.Paused || v.PausedUntil != rfc.Unix() {
		t.Fatalf("GET plan = %+v, want paused until %d", v, rfc.Unix())
	}

	for _, bad := range []any{time.Now().Add(-time.Hour).Unix(), "tomorrow", -5} {
		r = do(t, s, http.MethodPost, "/v1/plans/plan-watch-http/pause", testToken, map[string]any{"until": bad})
		if r.StatusCode != http.StatusBadRequest {
			t.Fatalf("pause until=%v status=%d, want 400", bad, r.StatusCode)
		}
		r.Body.Close()
	}

	r = do(t, s, http.MethodPost, "/v1/plans/plan-watch-http/resume", testToken, nil)
	if r.StatusCode != http.StatusOK {
		t.Fatalf("resume status=%d", r.StatusCode)
	}
	v = planWatchView{}
	decode(t, r, &v)
	if v.Paused || v.PausedUntil != 0 || v.PausedReason != "" {
		t.Fatalf("resumed plan = %+v, want the watch note cleared", v)
	}

	// A bodiless pause is still the plain pause.
	r = do(t, s, http.MethodPost, "/v1/plans/plan-watch-http/pause", testToken, nil)
	v = planWatchView{}
	decode(t, r, &v)
	if !v.Paused || v.PausedUntil != 0 {
		t.Fatalf("plain pause = %+v", v)
	}
}
