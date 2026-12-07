package httpapi

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/inhere/gofer/internal/testutil/wait"
)

// TestAnsweredDecisionReachesThePlanSupervisor is gofer-rge0 end to end over the REAL
// answering entrance (POST /v1/decisions/{id}/answer — what the web card, `gofer plan
// answer` and any MCP caller use): a person answers a plan's decision card and the
// plan's supervisor session is told, through the session messenger, in one gofer system
// notice naming the card, the answer and the answerer.
//
// A plan whose notify switch is OFF stays silent, and a repeated answer (409) cannot
// announce anything a second time.
func TestAnsweredDecisionReachesThePlanSupervisor(t *testing.T) {
	t.Parallel()
	s := newTestServer(t, testToken, false)
	msgr := &promptMessenger{}
	s.relay.SetMessenger(msgr)
	cwd := s.projects.Config().Projects["self"].HostPath

	register := func(sid string) {
		t.Helper()
		resp := do(t, s, http.MethodPost, "/v1/sessions", testToken, map[string]any{
			"session_id": sid, "agent": "claude", "project_key": "self", "runner": "local", "cwd": cwd,
			"peer_name": "proj-" + sid, "peer_messaging": true,
		})
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("register session %s status=%d", sid, resp.StatusCode)
		}
	}
	createPlan := func(planID, sid, notify string) {
		t.Helper()
		resp := do(t, s, http.MethodPost, "/v1/plans", testToken, map[string]any{
			"plan_id": planID, "title": planID, "supervisor_session_id": sid, "notify": notify,
		})
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("create plan %s status=%d body=%s", planID, resp.StatusCode, bodyString(t, resp))
		}
	}
	ask := func(planID, title string) decisionView {
		t.Helper()
		resp := do(t, s, http.MethodPost, "/v1/decisions", testToken, map[string]any{
			"plan_id": planID, "title": title, "question": "which branch?", "options": []string{"a", "b"},
		})
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("ask status=%d body=%s", resp.StatusCode, bodyString(t, resp))
		}
		var d decisionView
		decode(t, resp, &d)
		return d
	}
	answer := func(id, text string) int {
		t.Helper()
		resp := do(t, s, http.MethodPost, "/v1/decisions/"+id+"/answer", testToken, map[string]string{"answer": text})
		code := resp.StatusCode
		resp.Body.Close()
		return code
	}

	const sid, quietSID = "dec-notify-sid", "dec-notify-quiet"
	register(sid)
	register(quietSID)
	createPlan("plan-dec-notify", sid, "on")
	createPlan("plan-dec-quiet", quietSID, "off")

	asking := ask("plan-dec-notify", "pick a branch")
	if code := answer(asking.ID, "b"); code != http.StatusOK {
		t.Fatalf("answer status=%d, want 200", code)
	}
	quiet := ask("plan-dec-quiet", "quiet branch")
	if code := answer(quiet.ID, "a"); code != http.StatusOK {
		t.Fatalf("quiet answer status=%d, want 200", code)
	}

	wait.Until(t, wait.Timeout(t, 10*time.Second), "the supervisor session to be told", func() bool {
		return len(goferNotices(t, s, sid)) == 1
	})
	// The outbox row is written before the messenger is called, so wait for the
	// messenger too rather than reading it right after the row appears (G052).
	wait.Until(t, wait.Timeout(t, 10*time.Second), "the messenger to receive the notice", func() bool {
		return strings.Contains(msgr.delivered(), "[gofer · 决策已答]")
	})
	delivered := msgr.delivered()
	for _, want := range []string{"[gofer · 决策已答]", asking.ID, "pick a branch", "→ b", "default"} {
		if !strings.Contains(delivered, want) {
			t.Errorf("delivered notice %q does not contain %q", delivered, want)
		}
	}
	// The plan with the notify switch off tells nobody, and its own decision is not in
	// the notice the other plan's supervisor received.
	if others := goferNotices(t, s, quietSID); len(others) != 0 {
		t.Fatalf("a plan with notify off left notices behind: %+v", others)
	}
	if strings.Contains(delivered, quiet.ID) {
		t.Fatalf("the quiet plan's decision reached the messenger: %q", delivered)
	}

	// A repeated answer is refused (409) and announces nothing.
	if code := answer(asking.ID, "a"); code != http.StatusConflict {
		t.Fatalf("re-answer status=%d, want 409", code)
	}
	if got := len(goferNotices(t, s, sid)); got != 1 {
		t.Fatalf("gofer notices after a repeated answer = %d, want 1", got)
	}
}
