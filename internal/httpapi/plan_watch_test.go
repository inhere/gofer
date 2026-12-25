package httpapi

import (
	"net/http"
	"testing"
	"time"

	"github.com/inhere/gofer/internal/jobstore"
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
	if v.PausedUntil != rfc.Unix() || v.PausedReason != "watch the rollout" {
		t.Fatalf("extended plan = %+v, want until=%d and the reason kept", v, rfc.Unix())
	}

	// days counts from the server's clock and keeps the reason; an explicit empty reason clears it.
	before := time.Now()
	r = do(t, s, http.MethodPost, "/v1/plans/plan-watch-http/pause", testToken, map[string]any{"days": 3})
	v = planWatchView{}
	decode(t, r, &v)
	if d := time.Unix(v.PausedUntil, 0).Sub(before); d < 71*time.Hour || d > 73*time.Hour || v.PausedReason != "watch the rollout" {
		t.Fatalf("days=3 plan = %+v", v)
	}
	r = do(t, s, http.MethodPost, "/v1/plans/plan-watch-http/pause", testToken, map[string]any{"days": 0})
	if r.StatusCode != http.StatusBadRequest {
		t.Fatalf("days=0 status=%d, want 400", r.StatusCode)
	}
	r.Body.Close()
	r = do(t, s, http.MethodPost, "/v1/plans/plan-watch-http/pause", testToken, map[string]any{"days": 3, "reason": ""})
	v = planWatchView{}
	decode(t, r, &v)
	if v.PausedReason != "" {
		t.Fatalf("explicit empty reason kept %q", v.PausedReason)
	}
	r = do(t, s, http.MethodPost, "/v1/plans/plan-watch-http/pause", testToken, map[string]any{"until": rfc.Unix()})
	v = planWatchView{}
	decode(t, r, &v)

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

// TestInboxPlanWatchDueCardActions: a plan whose watch period ended is a plan.watch_due
// card in the action column (attention class); a not-yet-due one is not; each of the three
// card actions — resume, extend (pause with days), end (PATCH status done) — takes it away.
func TestInboxPlanWatchDueCardActions(t *testing.T) {
	t.Parallel()
	s := inboxTestServer(t, nil)
	meta := s.jobs.Meta()
	now := time.Now().Unix()
	for _, id := range []string{"w-resume", "w-extend", "w-finish", "w-future"} {
		if err := meta.InsertPlan(jobstorePlan(id)); err != nil {
			t.Fatal(err)
		}
		until := now - 60
		if id == "w-future" {
			until = now + 86400
		}
		if err := meta.SetPlanWatch(id, "watch the rollout", until); err != nil {
			t.Fatal(err)
		}
	}

	in := getInbox(t, s, "tok-alice", "")
	for _, id := range []string{"w-resume", "w-extend", "w-finish"} {
		item, ok := in.find("plan.watch_due:" + id)
		if !ok || item.Kind != "plan.watch_due" || item.Column != "action" || item.Waiting != "attention" {
			t.Fatalf("%s: item = %+v ok=%v, want an attention action card", id, item, ok)
		}
	}
	if _, ok := in.find("plan.watch_due:w-future"); ok {
		t.Fatal("a watch that has not ended must not raise a card")
	}

	call := func(method, path string, body any) {
		t.Helper()
		todayCall(t, s, method, path, "tok-alice", body, http.StatusOK, nil)
	}
	call(http.MethodPost, "/v1/plans/w-resume/resume", nil)
	call(http.MethodPost, "/v1/plans/w-extend/pause", map[string]any{"days": 3})
	call(http.MethodPatch, "/v1/plans/w-finish", map[string]any{"status": "done"})

	in = getInbox(t, s, "tok-alice", "")
	for _, id := range []string{"w-resume", "w-extend", "w-finish"} {
		if _, ok := in.find("plan.watch_due:" + id); ok {
			t.Fatalf("%s: the card must be gone after its action", id)
		}
	}
	// Nothing resumed by itself: the extended plan is still paused with its reason.
	p, _, _ := meta.GetPlan("w-extend")
	if !p.Paused || p.PausedReason != "watch the rollout" || p.PausedUntil <= now+2*86400 {
		t.Fatalf("extended plan = %+v", p)
	}
	if p, _, _ = meta.GetPlan("w-finish"); p.Status != "done" {
		t.Fatalf("finished plan status = %q", p.Status)
	}
}

func jobstorePlan(id string) jobstore.Plan {
	return jobstore.Plan{PlanID: id, Title: id, Status: jobstore.PlanOpen, ProjectKey: "self", CreatedAt: 1, UpdatedAt: 1}
}
