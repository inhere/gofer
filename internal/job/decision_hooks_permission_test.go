package job

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gookit/goutil/x/assert"

	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/testutil/wait"
)

// TestDecisionHookPermissionHelperProcess is a subprocess stand-in for D3 hooks.
func TestDecisionHookPermissionHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_D3_HOOK_HELPER") != "1" {
		return
	}
	in, _ := io.ReadAll(os.Stdin)
	if capPath := os.Getenv("D3_HOOK_CAPTURE"); capPath != "" {
		_ = os.WriteFile(capPath, in, 0o644)
	}
	if countPath := os.Getenv("D3_HOOK_COUNT"); countPath != "" {
		f, err := os.OpenFile(countPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		if err == nil {
			_, _ = f.WriteString("x")
			_ = f.Close()
		}
	}
	if startedPath := os.Getenv("D3_HOOK_STARTED"); startedPath != "" {
		_ = os.WriteFile(startedPath, []byte("started"), 0o644)
	}
	if gatePath := os.Getenv("D3_HOOK_GATE"); gatePath != "" {
		deadline := time.Now().Add(15 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(gatePath); err == nil {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	if out := os.Getenv("D3_HOOK_ANSWER"); out != "" {
		_, _ = io.WriteString(os.Stdout, out)
	}
	code := 0
	if raw := os.Getenv("D3_HOOK_EXIT"); raw != "" {
		code, _ = strconv.Atoi(raw)
	}
	os.Exit(code)
}

func d3HookConfig(t *testing.T, name, answer string, env map[string]string) config.DecisionHookConfig {
	t.Helper()
	exe, err := os.Executable()
	assert.NoErr(t, err)
	merged := map[string]string{
		"GO_WANT_D3_HOOK_HELPER": "1",
		"D3_HOOK_ANSWER":         answer,
	}
	for k, v := range env {
		merged[k] = v
	}
	return config.DecisionHookConfig{
		Name:       name,
		Points:     []string{config.DecisionPointSessionPermission},
		Command:    []string{exe, "-test.run=^TestDecisionHookPermissionHelperProcess$"},
		Env:        merged,
		TimeoutSec: 15,
	}
}

func samplePermReq(project string) SessionPermissionHookRequest {
	return SessionPermissionHookRequest{
		ProjectKey: project,
		SessionID:  "sess-1",
		Agent:      "claude",
		Cwd:        "/repo/sub",
		CallerID:   "<caller>",
		ToolName:   "Bash",
		Summary:    "Bash `git status`",
		Input:      `{"command":"git status"}`,
		Suggestions: []SessionPermissionHookSuggestion{
			{Index: 0, Label: "Allow Bash(git status) in session"},
		},
	}
}

func TestHasPermissionHooks(t *testing.T) {
	t.Parallel()
	s := newTestService(t, t.TempDir())
	assert.False(t, s.HasPermissionHooks("demo"))

	disabled := false
	hDemo := d3HookConfig(t, "demo-hook", `{"decision":"allow"}`, nil)
	hDemo.Projects = []string{"demo"}
	hOff := d3HookConfig(t, "off-hook", `{"decision":"allow"}`, nil)
	hOff.Enabled = &disabled
	hOtherPoint := config.DecisionHookConfig{
		Name:    "d2-only",
		Points:  []string{config.DecisionPointInteraction},
		Command: hDemo.Command,
	}
	setDecisionHooks(s, hDemo, hOff, hOtherPoint)

	assert.True(t, s.HasPermissionHooks("demo"))
	assert.False(t, s.HasPermissionHooks("other"))

	// Hot reload disables hooks dynamically.
	setDecisionHooks(s)
	assert.False(t, s.HasPermissionHooks("demo"))
}

func TestDecideSessionPermissionAllowDenyAlways(t *testing.T) {
	t.Parallel()
	s := newTestService(t, t.TempDir())
	assert.Eq(t, 20*time.Second, SessionPermissionHookTotalBudget)

	// Allow + verify stdin JSON shape and sanitization.
	capture := filepath.Join(t.TempDir(), "stdin.json")
	setDecisionHooks(s, d3HookConfig(t, "allow-ro", `{"decision":"allow","reason":"read only"}`, map[string]string{
		"D3_HOOK_CAPTURE": capture,
	}))
	req := samplePermReq("demo")
	req.Input = `token=sk-secret1234567890abcdef`
	out := s.DecideSessionPermission(context.Background(), req)
	assert.True(t, out.Matched)
	assert.Eq(t, "allow", out.Answer)
	assert.Eq(t, "allow-ro", out.HookName)
	assert.Len(t, out.ShadowRecords, 0)

	raw, err := os.ReadFile(capture)
	assert.NoErr(t, err)
	assert.False(t, strings.Contains(string(raw), "sk-secret1234567890abcdef"))
	var gotIn sessionPermissionHookInput
	assert.NoErr(t, json.Unmarshal(raw, &gotIn))
	assert.Eq(t, 1, gotIn.Version)
	assert.Eq(t, config.DecisionPointSessionPermission, gotIn.Point)
	assert.Eq(t, "allow-ro", gotIn.Hook)
	assert.Eq(t, config.DecisionModeEnforce, gotIn.Mode)
	assert.Eq(t, "demo", gotIn.Project)
	assert.Eq(t, "sess-1", gotIn.Session.ID)
	assert.Eq(t, "claude", gotIn.Session.Agent)
	assert.Eq(t, "/repo/sub", gotIn.Session.Cwd)
	assert.Eq(t, "<caller>", gotIn.Session.CallerID)
	assert.Eq(t, "permission", gotIn.Permission.Kind)
	assert.Eq(t, "Bash", gotIn.Permission.ToolName)
	assert.Len(t, gotIn.Permission.Suggestions, 1)
	assert.Eq(t, 0, gotIn.Permission.Suggestions[0].Index)

	// Allow persistent (always:0) when allow_persistent is true.
	hPersist := d3HookConfig(t, "allow-persist", `{"decision":"allow","suggestion_index":0}`, nil)
	hPersist.AllowPersistent = true
	setDecisionHooks(s, hPersist)
	out = s.DecideSessionPermission(context.Background(), samplePermReq("demo"))
	assert.True(t, out.Matched)
	assert.Eq(t, "always:0", out.Answer)
	assert.Eq(t, "allow-persist", out.HookName)

	// Deny without reason -> "deny".
	setDecisionHooks(s, d3HookConfig(t, "deny-plain", `{"decision":"deny"}`, nil))
	out = s.DecideSessionPermission(context.Background(), samplePermReq("demo"))
	assert.True(t, out.Matched)
	assert.Eq(t, "deny", out.Answer)

	// Deny with reason -> sanitized & capped "deny:<reason>".
	longReason := strings.Repeat("r", 300) + " token=sk-secret1234567890abcdef"
	ansJSON, err := json.Marshal(map[string]any{"decision": "deny", "reason": longReason})
	assert.NoErr(t, err)
	setDecisionHooks(s, d3HookConfig(t, "deny-reason", string(ansJSON), nil))
	out = s.DecideSessionPermission(context.Background(), samplePermReq("demo"))
	assert.True(t, out.Matched)
	assert.True(t, strings.HasPrefix(out.Answer, "deny:"))
	reasonPart := strings.TrimPrefix(out.Answer, "deny:")
	assert.True(t, len(reasonPart) <= maxPermissionDenyReasonBytes)
	assert.False(t, strings.Contains(reasonPart, "sk-secret1234567890abcdef"))
}

func TestDecideSessionPermissionGuardrailsAndShortCircuit(t *testing.T) {
	t.Parallel()
	s := newTestService(t, t.TempDir())

	// allow_persistent=false blocks suggestion_index; on_error=ask falls through.
	hAsk := d3HookConfig(t, "persist-ask", `{"decision":"allow","suggestion_index":0}`, nil)
	hAsk.OnError = config.DecisionOnErrorAsk
	setDecisionHooks(s, hAsk)
	out := s.DecideSessionPermission(context.Background(), samplePermReq("demo"))
	assert.False(t, out.Matched)

	// allow_persistent=false + on_error=deny returns deny.
	hDeny := d3HookConfig(t, "persist-deny", `{"decision":"allow","suggestion_index":0}`, nil)
	hDeny.OnError = config.DecisionOnErrorDeny
	setDecisionHooks(s, hDeny)
	out = s.DecideSessionPermission(context.Background(), samplePermReq("demo"))
	assert.True(t, out.Matched)
	assert.Eq(t, "deny", out.Answer)
	assert.Eq(t, "persist-deny", out.HookName)

	// Out-of-range suggestion_index blocked even with allow_persistent=true.
	hOOB := d3HookConfig(t, "oob-deny", `{"decision":"allow","suggestion_index":5}`, nil)
	hOOB.AllowPersistent = true
	hOOB.OnError = config.DecisionOnErrorDeny
	setDecisionHooks(s, hOOB)
	out = s.DecideSessionPermission(context.Background(), samplePermReq("demo"))
	assert.True(t, out.Matched)
	assert.Eq(t, "deny", out.Answer)

	// Multiple hooks: ask -> allow -> third hook not run.
	countFile := filepath.Join(t.TempDir(), "count")
	h1 := d3HookConfig(t, "h1-ask", `{"decision":"ask"}`, map[string]string{"D3_HOOK_COUNT": countFile})
	h2 := d3HookConfig(t, "h2-allow", `{"decision":"allow"}`, map[string]string{"D3_HOOK_COUNT": countFile})
	h3 := d3HookConfig(t, "h3-deny", `{"decision":"deny"}`, map[string]string{"D3_HOOK_COUNT": countFile})
	setDecisionHooks(s, h1, h2, h3)
	out = s.DecideSessionPermission(context.Background(), samplePermReq("demo"))
	assert.True(t, out.Matched)
	assert.Eq(t, "allow", out.Answer)
	assert.Eq(t, "h2-allow", out.HookName)
	b, err := os.ReadFile(countFile)
	assert.NoErr(t, err)
	assert.Eq(t, "xx", string(b))
}

func TestDecideSessionPermissionShadowDoesNotAffectOutcome(t *testing.T) {
	t.Parallel()
	s := newTestService(t, t.TempDir())

	// Shadow hook returning deny and shadow hook failing with on_error=deny must
	// both only record ShadowRecords and let the following enforce hook run.
	shDeny := d3HookConfig(t, "shadow-deny", `{"decision":"deny","reason":"just watching"}`, nil)
	shDeny.Mode = config.DecisionModeShadow
	shFail := d3HookConfig(t, "shadow-fail", `not-json`, map[string]string{"D3_HOOK_EXIT": "1"})
	shFail.Mode = config.DecisionModeShadow
	shFail.OnError = config.DecisionOnErrorDeny
	enAllow := d3HookConfig(t, "enforce-allow", `{"decision":"allow"}`, nil)
	setDecisionHooks(s, shDeny, shFail, enAllow)

	out := s.DecideSessionPermission(context.Background(), samplePermReq("demo"))
	assert.True(t, out.Matched)
	assert.Eq(t, "allow", out.Answer)
	assert.Eq(t, "enforce-allow", out.HookName)
	assert.Len(t, out.ShadowRecords, 2)

	assert.Eq(t, "shadow-deny", out.ShadowRecords[0].Hook)
	assert.Eq(t, config.DecisionModeShadow, out.ShadowRecords[0].Mode)
	assert.Eq(t, "deny", out.ShadowRecords[0].WouldDecide)
	assert.Eq(t, "just watching", out.ShadowRecords[0].Reason)
	assert.Eq(t, "Bash", out.ShadowRecords[0].ToolName)

	assert.Eq(t, "shadow-fail", out.ShadowRecords[1].Hook)
	assert.Eq(t, config.DecisionModeShadow, out.ShadowRecords[1].Mode)
	assert.Eq(t, "deny", out.ShadowRecords[1].WouldDecide)
	assert.NotEmpty(t, out.ShadowRecords[1].Error)

	detail := out.ShadowRecords[0].Detail()
	assert.Eq(t, "shadow-deny", detail["hook"])
	assert.Eq(t, "shadow", detail["mode"])
	assert.Eq(t, "deny", detail["would_decide"])
	assert.Eq(t, "Bash", detail["tool_name"])
}

func TestDecideSessionPermissionContextCancelStopsImmediately(t *testing.T) {
	t.Parallel()
	s := newTestService(t, t.TempDir())
	dir := t.TempDir()
	started := filepath.Join(dir, "started")
	gate := filepath.Join(dir, "gate")
	countFile := filepath.Join(dir, "count")

	h1 := d3HookConfig(t, "slow-deny", `{"decision":"deny"}`, map[string]string{
		"D3_HOOK_STARTED": started,
		"D3_HOOK_GATE":    gate,
		"D3_HOOK_COUNT":   countFile,
	})
	h1.OnError = config.DecisionOnErrorDeny
	h2 := d3HookConfig(t, "after-cancel", `{"decision":"allow"}`, map[string]string{
		"D3_HOOK_COUNT": countFile,
	})
	setDecisionHooks(s, h1, h2)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan SessionPermissionHookOutcome, 1)
	go func() {
		done <- s.DecideSessionPermission(ctx, samplePermReq("demo"))
	}()

	wait.Until(t, 5*time.Second, "slow hook started", func() bool {
		_, err := os.Stat(started)
		return err == nil
	})
	cancel()

	select {
	case out := <-done:
		assert.False(t, out.Matched)
		assert.Empty(t, out.Answer)
	case <-time.After(5 * time.Second):
		t.Fatal("DecideSessionPermission did not stop after context cancel")
	}
	b, err := os.ReadFile(countFile)
	assert.NoErr(t, err)
	assert.Eq(t, "x", string(b))
}
