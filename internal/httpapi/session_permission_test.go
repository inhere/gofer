package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gookit/goutil/x/assert"

	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/sessionrelay"
	"github.com/inhere/gofer/internal/testutil/wait"
)

func openPermissionHTTP(t *testing.T, s *Server, token, sid string) decisionView {
	t.Helper()
	resp := do(t, s, http.MethodPost, "/v1/sessions/"+sid+"/permissions", token, map[string]any{
		"tool_name": "Bash", "summary": "Bash `rm -rf node_modules`", "input": `{"command":"rm -rf node_modules"}`,
		"suggestions": []map[string]string{{"label": "规则 Bash(rm:*)"}}, "fp": "fp-1", "timeout_sec": 600,
	})
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("open permission status=%d body=%s", resp.StatusCode, b)
	}
	var v decisionView
	if err := json.NewDecoder(resp.Body).Decode(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

func statusOf(t *testing.T, s *Server, method, path, token string, body any) int {
	t.Helper()
	resp := do(t, s, method, path, token, body)
	resp.Body.Close()
	return resp.StatusCode
}

// TestSessionPermissionHTTP: the hook opens a prompt on a waiting session, only the
// session's owner answers it (not another person, not a worker, not a job / steward
// credential, not through the generic decision endpoint), the answer is audited and
// the hook's long poll sees it.
func TestSessionPermissionHTTP(t *testing.T) {
	t.Parallel()
	s := newTestServerCfg(t, config.ServerConfig{
		Callers: []config.CallerConfig{{ID: "alice", Token: "tok-alice"}, {ID: "bob", Token: "tok-bob"},
			{ID: "helper", Token: "tok-helper"}},
		Workers: map[string]config.WorkerAuthConfig{"worker-1": {Token: "tok-worker"}},
	})
	closeGate(t, s, gateAnswer, "helper")
	sid := "sid-perm"
	for _, step := range []struct {
		path string
		body any
	}{
		{"/v1/sessions", map[string]any{"session_id": sid, "agent": "claude"}},
		{"/v1/sessions/" + sid + "/relay", map[string]any{"mode": "on"}},
	} {
		if code := statusOf(t, s, http.MethodPost, step.path, "tok-alice", step.body); code != http.StatusOK {
			t.Fatalf("POST %s status=%d", step.path, code)
		}
	}
	// Only the owner's hook may open one.
	if code := statusOf(t, s, http.MethodPost, "/v1/sessions/"+sid+"/permissions", "tok-bob",
		map[string]any{"tool_name": "Bash", "summary": "x"}); code != http.StatusForbidden {
		t.Fatalf("foreign open status=%d, want 403", code)
	}
	v := openPermissionHTTP(t, s, "tok-alice", sid)
	if v.Kind != jobstore.DecisionKindPermission || v.Permission == nil || v.Permission.ToolName != "Bash" ||
		len(v.Permission.Suggestions) != 1 {
		t.Fatalf("decision view = %+v", v)
	}

	answer := "/v1/sessions/" + sid + "/permissions/" + v.ID + "/answer"
	stewardTok := seedJobToken(t, s, "job-steward", jobstore.JobCredentialSteward, "")
	memberTok := seedJobToken(t, s, "job-member", jobstore.JobCredentialMember, "")
	for name, tok := range map[string]string{"bob": "tok-bob", "can_answer helper": "tok-helper", "worker": "tok-worker",
		"steward": stewardTok, "member job": memberTok} {
		if code := statusOf(t, s, http.MethodPost, answer, tok, map[string]string{"answer": "allow"}); code != http.StatusForbidden {
			t.Fatalf("%s answer status=%d, want 403", name, code)
		}
	}
	// The generic decision endpoint refuses it (structured answer, owner only).
	if code := statusOf(t, s, http.MethodPost, "/v1/decisions/"+v.ID+"/answer", "tok-alice",
		map[string]string{"answer": "allow"}); code != http.StatusConflict {
		t.Fatalf("generic answer status=%d, want 409", code)
	}
	// Free text into the reply box never answers it.
	if code := statusOf(t, s, http.MethodPost, "/v1/sessions/"+sid+"/say", "tok-alice",
		map[string]string{"answer": "yes"}); code != http.StatusConflict {
		t.Fatalf("say status=%d, want 409 (no open turn)", code)
	}
	if code := statusOf(t, s, http.MethodPost, answer, "tok-alice", map[string]string{"answer": "always:3"}); code != http.StatusBadRequest {
		t.Fatalf("bad suggestion status=%d, want 400", code)
	}
	resp := do(t, s, http.MethodPost, answer, "tok-alice", map[string]string{"answer": "always:0"})
	var got decisionView
	_ = json.NewDecoder(resp.Body).Decode(&got)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || got.State != jobstore.DecisionAnswered || got.Answer != "always:0" || got.AnsweredBy != "alice" {
		t.Fatalf("owner answer status=%d view=%+v", resp.StatusCode, got)
	}
	if ev, ok, err := s.jobs.Meta().LatestAuditEvent(sessionrelay.AuditPermissionAnswered, sid); err != nil || !ok || ev.Actor != "alice" {
		t.Fatalf("audit = %+v ok=%v err=%v", ev, ok, err)
	}
	resp = do(t, s, http.MethodGet, "/v1/sessions/"+sid+"/turns/"+v.ID, "tok-alice", nil)
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(b), `"outcome":"answered"`) {
		t.Fatalf("wait turn = %s", b)
	}
	if code := statusOf(t, s, http.MethodPost, answer, "tok-alice", map[string]string{"answer": "deny"}); code != http.StatusConflict {
		t.Fatalf("second answer status=%d, want 409", code)
	}

	// An owner-less session (pre-owner row): any person may answer, a worker never.
	if _, err := s.jobs.Meta().UpsertAgentSession(jobstore.AgentSession{SessionID: "sid-legacy", Agent: "claude", RelayMode: jobstore.RelayModeOn}); err != nil {
		t.Fatal(err)
	}
	lv := openPermissionHTTP(t, s, "tok-bob", "sid-legacy")
	legacy := "/v1/sessions/sid-legacy/permissions/" + lv.ID + "/answer"
	if code := statusOf(t, s, http.MethodPost, legacy, "tok-worker", map[string]string{"answer": "allow"}); code != http.StatusForbidden {
		t.Fatalf("worker on owner-less session status=%d, want 403", code)
	}
	if code := statusOf(t, s, http.MethodPost, legacy, "tok-bob", map[string]string{"answer": "allow"}); code != http.StatusOK {
		t.Fatalf("person on owner-less session status=%d, want 200", code)
	}
}

// TestSessionPermissionAdminCanAnswer (gofer-hxld): the session owner is the HOOK's
// identity (the agent the terminal runs as), so once callers have their own tokens the
// person at the web console is a DIFFERENT caller id and used to be refused. A root
// administrator (can_admin) may answer now; a worker and a job credential still may not,
// and neither may a person without the bit.
func TestSessionPermissionAdminCanAnswer(t *testing.T) {
	t.Parallel()
	s := newTestServerCfg(t, config.ServerConfig{
		Callers: []config.CallerConfig{
			{ID: "agent-dev", Token: "tok-agent"},
			{ID: "default", Token: "tok-web", CanAdmin: true},
			{ID: "bob", Token: "tok-bob"},
		},
		Workers: map[string]config.WorkerAuthConfig{"w1": {Token: "tok-worker"}},
	})
	registerAndRelay := func(sid string) {
		t.Helper()
		if code := statusOf(t, s, http.MethodPost, "/v1/sessions", "tok-agent",
			map[string]any{"session_id": sid, "agent": "claude"}); code != http.StatusOK {
			t.Fatalf("register %s status=%d", sid, code)
		}
		if code := statusOf(t, s, http.MethodPost, "/v1/sessions/"+sid+"/relay", "tok-agent",
			map[string]any{"mode": "on"}); code != http.StatusOK {
			t.Fatalf("relay %s status=%d", sid, code)
		}
	}

	// Session A: the refusals, then the administrator answers it.
	registerAndRelay("sid-admin")
	va := openPermissionHTTP(t, s, "tok-agent", "sid-admin")
	answerA := "/v1/sessions/sid-admin/permissions/" + va.ID + "/answer"
	stewardTok := seedJobToken(t, s, "job-steward-2", jobstore.JobCredentialSteward, "")
	memberTok := seedJobToken(t, s, "job-member-2", jobstore.JobCredentialMember, "")
	for name, tok := range map[string]string{"worker": "tok-worker", "steward": stewardTok,
		"member job": memberTok, "non-admin person": "tok-bob"} {
		if code := statusOf(t, s, http.MethodPost, answerA, tok, map[string]string{"answer": "allow"}); code != http.StatusForbidden {
			t.Fatalf("%s answer status=%d, want 403", name, code)
		}
	}
	resp := do(t, s, http.MethodPost, answerA, "tok-web", map[string]string{"answer": "deny"})
	var got decisionView
	_ = json.NewDecoder(resp.Body).Decode(&got)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || got.State != jobstore.DecisionAnswered ||
		got.Answer != "deny" || got.AnsweredBy != "default" {
		t.Fatalf("administrator answer status=%d view=%+v", resp.StatusCode, got)
	}

	// Session B: the owner still answers its own.
	registerAndRelay("sid-owner")
	vb := openPermissionHTTP(t, s, "tok-agent", "sid-owner")
	if code := statusOf(t, s, http.MethodPost, "/v1/sessions/sid-owner/permissions/"+vb.ID+"/answer", "tok-agent",
		map[string]string{"answer": "allow"}); code != http.StatusOK {
		t.Fatalf("owner answer status=%d, want 200", code)
	}
}

// TestSessionPermissionResolveAndRelayOff: a prompt on a session that is not
// waiting is refused (409, the hook leaves it to the terminal), and the PostToolUse
// resolve closes exactly the matching prompt.
func TestSessionPermissionResolveAndRelayOff(t *testing.T) {
	t.Parallel()
	s := newTestServerCfg(t, config.ServerConfig{Callers: []config.CallerConfig{{ID: "alice", Token: "tok-alice"}}})
	sid := "sid-res"
	if code := statusOf(t, s, http.MethodPost, "/v1/sessions", "tok-alice", map[string]any{"session_id": sid, "agent": "claude"}); code != http.StatusOK {
		t.Fatalf("register status=%d", code)
	}
	if code := statusOf(t, s, http.MethodPost, "/v1/sessions/"+sid+"/permissions", "tok-alice",
		map[string]any{"tool_name": "Bash", "summary": "x"}); code != http.StatusConflict {
		t.Fatalf("not-waiting open status=%d, want 409", code)
	}
	if code := statusOf(t, s, http.MethodPost, "/v1/sessions/"+sid+"/relay", "tok-alice", map[string]any{"mode": "on"}); code != http.StatusOK {
		t.Fatalf("relay on status=%d", code)
	}
	v := openPermissionHTTP(t, s, "tok-alice", sid)
	resp := do(t, s, http.MethodPost, "/v1/sessions/"+sid+"/permissions/resolve", "tok-alice", map[string]string{"fp": "other"})
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(b), `"resolved":0`) {
		t.Fatalf("resolve other = %s", b)
	}
	resp = do(t, s, http.MethodPost, "/v1/sessions/"+sid+"/permissions/resolve", "tok-alice", map[string]string{"fp": "fp-1"})
	b, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(b), `"resolved":1`) {
		t.Fatalf("resolve fp-1 = %s", b)
	}
	d, _, _ := s.jobs.Meta().GetDecision(v.ID)
	if d.State != jobstore.DecisionExpired || d.ReleasedBy != sessionrelay.ReleaseByTerminal {
		t.Fatalf("decision after resolve = %+v", d)
	}
}

func TestSessionPermissionHTTPDecisionHookHelper(t *testing.T) {
	if os.Getenv("GO_WANT_HTTP_D3_HELPER") != "1" {
		return
	}
	if started := os.Getenv("HTTP_D3_STARTED"); started != "" {
		_ = os.WriteFile(started, []byte("started"), 0o644)
	}
	if gate := os.Getenv("HTTP_D3_GATE"); gate != "" {
		deadline := time.Now().Add(15 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(gate); err == nil {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	if out := os.Getenv("HTTP_D3_ANSWER"); out != "" {
		_, _ = io.WriteString(os.Stdout, out)
	}
	code := 0
	if raw := os.Getenv("HTTP_D3_EXIT"); raw != "" {
		code, _ = strconv.Atoi(raw)
	}
	os.Exit(code)
}

func httpD3Hook(t *testing.T, name, answer string, projects []string, env map[string]string) config.DecisionHookConfig {
	t.Helper()
	exe, err := os.Executable()
	assert.NoErr(t, err)
	merged := map[string]string{
		"GO_WANT_HTTP_D3_HELPER": "1",
		"HTTP_D3_ANSWER":         answer,
	}
	for k, v := range env {
		merged[k] = v
	}
	return config.DecisionHookConfig{
		Name:       name,
		Points:     []string{config.DecisionPointSessionPermission},
		Command:    []string{exe, "-test.run=^TestSessionPermissionHTTPDecisionHookHelper$"},
		Projects:   projects,
		Env:        merged,
		TimeoutSec: 15,
	}
}

func TestSessionPermissionHasHooksAndDeferHeartbeat(t *testing.T) {
	t.Parallel()
	hook := httpD3Hook(t, "demo-perm", `{"decision":"allow"}`, []string{"demo"}, nil)
	s := newTestServerCfg(t, config.ServerConfig{
		Callers:       []config.CallerConfig{{ID: "alice", Token: "tok-alice"}},
		DecisionHooks: []config.DecisionHookConfig{hook},
	})

	for _, reg := range []map[string]any{
		{"session_id": "sid-demo", "agent": "claude", "project_key": "demo"},
		{"session_id": "sid-other", "agent": "claude", "project_key": "other"},
	} {
		assert.Eq(t, http.StatusOK, statusOf(t, s, http.MethodPost, "/v1/sessions", "tok-alice", reg))
	}

	// Project with hook: has_permission_hooks=true and heartbeat does not flip to needs_attention.
	resp := do(t, s, http.MethodPost, "/v1/sessions/sid-demo/heartbeat", "tok-alice", map[string]any{
		"event": sessionrelay.EventPermissionRequest, "last_message": "need perm demo",
	})
	var demoView sessionView
	decode(t, resp, &demoView)
	assert.True(t, demoView.HasPermissionHooks)
	assert.NotEq(t, jobstore.SessionNeedsAttention, demoView.State)
	assert.Eq(t, "", demoView.LastMessage)

	// Project without hook: has_permission_hooks=false and normal attention transition runs.
	resp = do(t, s, http.MethodPost, "/v1/sessions/sid-other/heartbeat", "tok-alice", map[string]any{
		"event": sessionrelay.EventPermissionRequest, "last_message": "need perm other",
	})
	var otherView sessionView
	decode(t, resp, &otherView)
	assert.False(t, otherView.HasPermissionHooks)
	assert.Eq(t, jobstore.SessionNeedsAttention, otherView.State)
}

func TestSessionPermissionDecideOnlyShadowAndReload(t *testing.T) {
	t.Parallel()
	allowHook := httpD3Hook(t, "allow-ro", `{"decision":"allow"}`, []string{"demo"}, nil)
	s := newTestServerCfg(t, config.ServerConfig{
		Callers:       []config.CallerConfig{{ID: "alice", Token: "tok-alice"}},
		DecisionHooks: []config.DecisionHookConfig{allowHook},
	})
	assert.Eq(t, http.StatusOK, statusOf(t, s, http.MethodPost, "/v1/sessions", "tok-alice",
		map[string]any{"session_id": "sid-d3", "agent": "claude", "project_key": "demo"}))

	// decide_only hit -> 200 ANSWERED, answered_by=hook:<name>.
	resp := do(t, s, http.MethodPost, "/v1/sessions/sid-d3/permissions", "tok-alice", map[string]any{
		"tool_name": "Bash", "summary": "Bash `git status`", "decide_only": true,
	})
	var hit decisionView
	decode(t, resp, &hit)
	assert.Eq(t, jobstore.DecisionAnswered, hit.State)
	assert.Eq(t, "allow", hit.Answer)
	assert.Eq(t, "hook:allow-ro", hit.AnsweredBy)

	// shadow hook -> 200 ASK and writes session.permission_hook_shadow audit record.
	shHook := httpD3Hook(t, "watch-deny", `{"decision":"deny","reason":"shadow only"}`, []string{"demo"}, nil)
	shHook.Mode = config.DecisionModeShadow
	s.jobs.Config().Server.DecisionHooks = []config.DecisionHookConfig{shHook}

	resp = do(t, s, http.MethodPost, "/v1/sessions/sid-d3/permissions", "tok-alice", map[string]any{
		"tool_name": "Bash", "summary": "Bash `ls`", "decide_only": true,
	})
	var askBody map[string]any
	decode(t, resp, &askBody)
	assert.Eq(t, "ASK", askBody["state"])
	ev, ok, err := s.jobs.Meta().LatestAuditEvent(sessionrelay.AuditPermissionHookShadow, "sid-d3")
	assert.NoErr(t, err)
	assert.True(t, ok)
	assert.True(t, strings.Contains(ev.Detail, `"would_decide":"deny"`))
	open, err := s.jobs.Meta().ListOpenSessionPermissions("sid-d3", 10)
	assert.NoErr(t, err)
	assert.Len(t, open, 0)

	// Hot reload disables hook while decide_only request arrives -> 200 ASK, session needs_attention.
	s.jobs.Config().Server.DecisionHooks = nil
	resp = do(t, s, http.MethodPost, "/v1/sessions/sid-d3/permissions", "tok-alice", map[string]any{
		"tool_name": "Bash", "summary": "Bash `pwd`", "decide_only": true,
	})
	var reloadBody map[string]any
	decode(t, resp, &reloadBody)
	assert.Eq(t, "ASK", reloadBody["state"])
	sess, err := s.relay.Session("sid-d3")
	assert.NoErr(t, err)
	assert.Eq(t, jobstore.SessionNeedsAttention, sess.State)
}

func TestSessionPermissionCancelNoOrphanCard(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	started := filepath.Join(dir, "started")
	gate := filepath.Join(dir, "gate")
	slowHook := httpD3Hook(t, "slow-ask", `{"decision":"ask"}`, []string{"demo"}, map[string]string{
		"HTTP_D3_STARTED": started,
		"HTTP_D3_GATE":    gate,
	})
	s := newTestServerCfg(t, config.ServerConfig{
		Callers:       []config.CallerConfig{{ID: "alice", Token: "tok-alice"}},
		DecisionHooks: []config.DecisionHookConfig{slowHook},
	})
	assert.Eq(t, http.StatusOK, statusOf(t, s, http.MethodPost, "/v1/sessions", "tok-alice",
		map[string]any{"session_id": "sid-cancel", "agent": "claude", "project_key": "demo"}))
	assert.Eq(t, http.StatusOK, statusOf(t, s, http.MethodPost, "/v1/sessions/sid-cancel/relay", "tok-alice",
		map[string]any{"mode": "on"}))

	ctx, cancel := context.WithCancel(context.Background())
	body, _ := json.Marshal(map[string]any{"tool_name": "Bash", "summary": "Bash `slow`"})
	req := httptest.NewRequest(http.MethodPost, "/v1/sessions/sid-cancel/permissions", bytes.NewReader(body)).WithContext(ctx)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer tok-alice")
	rec := httptest.NewRecorder()

	done := make(chan struct{})
	go func() {
		defer close(done)
		s.Handler().ServeHTTP(rec, req)
	}()

	wait.Until(t, 5*time.Second, "slow hook started", func() bool {
		_, err := os.Stat(started)
		return err == nil
	})
	cancel()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("handler did not exit after request cancellation")
	}

	open, err := s.jobs.Meta().ListOpenSessionPermissions("sid-cancel", 10)
	assert.NoErr(t, err)
	assert.Len(t, open, 0)
}
