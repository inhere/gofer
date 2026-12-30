package job

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gookit/goutil/x/assert"

	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/runner"
	"github.com/inhere/gofer/internal/testutil/wait"
)

// TestDecisionHookInteractionHelperProcess is a subprocess stand-in for D2 hooks
// that supports deterministic synchronization via marker/gate files (G052).
func TestDecisionHookInteractionHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_D2_HOOK_HELPER") != "1" {
		return
	}
	in, _ := io.ReadAll(os.Stdin)
	if capPath := os.Getenv("D2_HOOK_CAPTURE"); capPath != "" {
		_ = os.WriteFile(capPath, in, 0o644)
	}
	if countPath := os.Getenv("D2_HOOK_COUNT"); countPath != "" {
		f, err := os.OpenFile(countPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		if err == nil {
			_, _ = f.WriteString("x")
			_ = f.Close()
		}
	}
	if startedPath := os.Getenv("D2_HOOK_STARTED"); startedPath != "" {
		_ = os.WriteFile(startedPath, []byte("started"), 0o644)
	}
	if gatePath := os.Getenv("D2_HOOK_GATE"); gatePath != "" {
		deadline := time.Now().Add(15 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(gatePath); err == nil {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	if out := os.Getenv("D2_HOOK_ANSWER"); out != "" {
		_, _ = io.WriteString(os.Stdout, out)
	}
	code := 0
	if raw := os.Getenv("D2_HOOK_EXIT"); raw != "" {
		code, _ = strconv.Atoi(raw)
	}
	os.Exit(code)
}

func d2HookConfig(t *testing.T, name, answer string, env map[string]string) config.DecisionHookConfig {
	t.Helper()
	exe, err := os.Executable()
	assert.NoErr(t, err)
	merged := map[string]string{
		"GO_WANT_D2_HOOK_HELPER": "1",
		"D2_HOOK_ANSWER":         answer,
	}
	for k, v := range env {
		merged[k] = v
	}
	return config.DecisionHookConfig{
		Name:       name,
		Points:     []string{config.DecisionPointInteraction},
		Command:    []string{exe, "-test.run=^TestDecisionHookInteractionHelperProcess$"},
		Env:        merged,
		TimeoutSec: 15,
	}
}

func permissionOptionsFull() []InteractionOption {
	return []InteractionOption{
		{ID: "opt-allow-once", Value: "allow_once", Label: "Allow once", Kind: "allow_once"},
		{ID: "opt-allow-always", Value: "allow_always", Label: "Always allow", Kind: "allow_always"},
		{ID: "opt-reject-once", Value: "reject_once", Label: "Reject once", Kind: "reject_once"},
		{ID: "opt-reject-always", Value: "reject_always", Label: "Reject always", Kind: "reject_always"},
	}
}

func jobEventsByType(t *testing.T, s *Service, jobID, evType string) []string {
	t.Helper()
	evs, err := s.ListJobEvents(jobID, 0)
	assert.NoErr(t, err)
	var out []string
	for _, ev := range evs {
		if ev.Type == evType {
			out = append(out, ev.Detail)
		}
	}
	return out
}

func TestDecisionHookInteractionAnswerAndSanitize(t *testing.T) {
	t.Parallel()
	s := newTestService(t, t.TempDir())
	jobID := submitRunning(t, s)
	capture := filepath.Join(t.TempDir(), "stdin.json")

	setDecisionHooks(s, d2HookConfig(t, "auto-ro", `{"decision":"answer","option_id":"opt-allow-once","reason":"safe"}`, map[string]string{
		"D2_HOOK_CAPTURE": capture,
	}))

	it, err := s.CreateInteraction(jobID, InteractionInput{
		Type:       InteractionTypePermission,
		Prompt:     "Run with token=sk-secret1234567890abcdef",
		Options:    permissionOptionsFull(),
		PolicyHint: "ask: kind=execute",
		ToolCall: &InteractionToolCall{
			ID:              "tc-1",
			Kind:            "execute",
			Title:           "Bash",
			RawInputSummary: "ANTHROPIC_API_KEY=sk-ant-api03-1234567890abcdefghij",
		},
	})
	assert.NoErr(t, err)
	assert.Eq(t, InteractionAnswered, it.Status)
	assert.Eq(t, "allow_once", it.Answer) // canonical opt.Value when matched by opt.ID
	assert.Eq(t, "hook:auto-ro", it.AnsweredBy)
	assert.True(t, it.AnsweredAt > 0)

	j, ok := s.Get(jobID)
	assert.True(t, ok)
	assert.Eq(t, StatusRunning, j.Status)

	assert.Eq(t, 0, len(jobEventsByType(t, s, jobID, EventInteractionCreated)))
	decEvs := jobEventsByType(t, s, jobID, EventJobDecisionHook)
	assert.Eq(t, 1, len(decEvs))
	assert.Contains(t, decEvs[0], `"hook":"auto-ro"`)
	assert.Contains(t, decEvs[0], `"decision":"answer"`)
	assert.Contains(t, decEvs[0], `"option_id":"allow_once"`)

	b, err := os.ReadFile(capture)
	assert.NoErr(t, err)
	var in interactionHookInput
	assert.NoErr(t, json.Unmarshal(b, &in))
	assert.Eq(t, 1, in.Version)
	assert.Eq(t, config.DecisionPointInteraction, in.Point)
	assert.Eq(t, "auto-ro", in.Hook)
	assert.Eq(t, config.DecisionModeEnforce, in.Mode)
	assert.Eq(t, "self", in.Project)
	assert.Eq(t, jobID, in.Job.ID)
	assert.False(t, strings.Contains(in.Interaction.Prompt, "sk-secret1234567890abcdef"))
	assert.NotNil(t, in.Interaction.ToolCall)
	assert.False(t, strings.Contains(in.Interaction.ToolCall.RawInputSummary, "sk-ant-api03-1234567890abcdefghij"))
}

func TestDecisionHookInteractionRejectAndConfirmationDefaults(t *testing.T) {
	t.Parallel()
	s := newTestService(t, t.TempDir())
	jobID := submitRunning(t, s)

	// 1) permission with reject_once + reject_always -> picks reject_once (never reject_always).
	setDecisionHooks(s, d2HookConfig(t, "deny-exec", `{"decision":"reject","reason":"blocked"}`, nil))
	it1, err := s.CreateInteraction(jobID, InteractionInput{
		Type:    InteractionTypePermission,
		Prompt:  "rm -rf /",
		Options: permissionOptionsFull(),
	})
	assert.NoErr(t, err)
	assert.Eq(t, InteractionAnswered, it1.Status)
	assert.Eq(t, "reject_once", it1.Answer)
	assert.Eq(t, "hook:deny-exec", it1.AnsweredBy)

	// 2) permission with ONLY reject_always -> falls back to ask (leaves pending, never cancelled).
	it2, err := s.CreateInteraction(jobID, InteractionInput{
		Type:   InteractionTypePermission,
		Prompt: "only persistent reject",
		Options: []InteractionOption{
			{ID: "allow_once", Value: "allow_once", Kind: "allow_once"},
			{ID: "reject_always", Value: "reject_always", Kind: "reject_always"},
		},
	})
	assert.NoErr(t, err)
	assert.Eq(t, InteractionPending, it2.Status)
	assert.Eq(t, "", it2.AnsweredBy)
	_, err = s.AnswerInteractionByHuman(jobID, it2.ID, "allow_once", "alice")
	assert.NoErr(t, err)

	// 3) choice without reject_once -> falls back to ask.
	it3, err := s.CreateInteraction(jobID, InteractionInput{
		Type:   InteractionTypeChoice,
		Prompt: "pick env",
		Options: []InteractionOption{
			{Value: "dev", Label: "Dev"},
			{Value: "staging", Label: "Staging"},
		},
	})
	assert.NoErr(t, err)
	assert.Eq(t, InteractionPending, it3.Status)
	_, err = s.AnswerInteractionByHuman(jobID, it3.ID, "dev", "alice")
	assert.NoErr(t, err)

	// 4) confirmation without explicit options -> exposes synthetic yes/no, reject picks "no".
	capture := filepath.Join(t.TempDir(), "confirm.json")
	setDecisionHooks(s, d2HookConfig(t, "deny-confirm", `{"decision":"reject","reason":"no"}`, map[string]string{
		"D2_HOOK_CAPTURE": capture,
	}))
	it4, err := s.CreateInteraction(jobID, InteractionInput{
		Type:   InteractionTypeConfirmation,
		Prompt: "delete temp files?",
	})
	assert.NoErr(t, err)
	assert.Eq(t, InteractionAnswered, it4.Status)
	assert.Eq(t, "no", it4.Answer)
	b, err := os.ReadFile(capture)
	assert.NoErr(t, err)
	var in interactionHookInput
	assert.NoErr(t, json.Unmarshal(b, &in))
	assert.Eq(t, 2, len(in.Interaction.Options))
	assert.Eq(t, "yes", in.Interaction.Options[0].ID)
	assert.Eq(t, "no", in.Interaction.Options[1].ID)

	decEvs := jobEventsByType(t, s, jobID, EventJobDecisionHook)
	foundFallback := false
	for _, d := range decEvs {
		if strings.Contains(d, noRejectFallbackMsg) {
			foundFallback = true
		}
	}
	assert.True(t, foundFallback)
}

func TestDecisionHookInteractionAllowPersistentGuard(t *testing.T) {
	t.Parallel()
	s := newTestService(t, t.TempDir())
	jobID := submitRunning(t, s)

	// Default allow_persistent=false + on_error=ask -> blocked and stays pending.
	hAsk := d2HookConfig(t, "always-blocked", `{"decision":"answer","option_id":"allow_always"}`, nil)
	setDecisionHooks(s, hAsk)
	it1, err := s.CreateInteraction(jobID, InteractionInput{
		Type:    InteractionTypePermission,
		Prompt:  "p1",
		Options: permissionOptionsFull(),
	})
	assert.NoErr(t, err)
	assert.Eq(t, InteractionPending, it1.Status)
	_, err = s.AnswerInteractionByHuman(jobID, it1.ID, "allow_once", "alice")
	assert.NoErr(t, err)

	// allow_persistent=false + on_error=deny -> rejects with reject_once (never allow_always).
	hDeny := d2HookConfig(t, "always-deny", `{"decision":"answer","option_id":"allow_always"}`, nil)
	hDeny.OnError = config.DecisionOnErrorDeny
	setDecisionHooks(s, hDeny)
	it2, err := s.CreateInteraction(jobID, InteractionInput{
		Type:    InteractionTypePermission,
		Prompt:  "p2",
		Options: permissionOptionsFull(),
	})
	assert.NoErr(t, err)
	assert.Eq(t, InteractionAnswered, it2.Status)
	assert.Eq(t, "reject_once", it2.Answer)
	assert.Eq(t, "hook:always-deny", it2.AnsweredBy)

	// allow_persistent=true -> allowed.
	hAllow := d2HookConfig(t, "always-ok", `{"decision":"answer","option_id":"allow_always"}`, nil)
	hAllow.AllowPersistent = true
	setDecisionHooks(s, hAllow)
	it3, err := s.CreateInteraction(jobID, InteractionInput{
		Type:    InteractionTypePermission,
		Prompt:  "p3",
		Options: permissionOptionsFull(),
	})
	assert.NoErr(t, err)
	assert.Eq(t, InteractionAnswered, it3.Status)
	assert.Eq(t, "allow_always", it3.Answer)
}

func TestDecisionHookInteractionShadowMode(t *testing.T) {
	t.Parallel()
	s := newTestService(t, t.TempDir())
	jobID := submitRunning(t, s)

	hShadow := d2HookConfig(t, "shadow-allow", `{"decision":"answer","option_id":"allow_once","reason":"would allow"}`, nil)
	hShadow.Mode = config.DecisionModeShadow
	hShadowErr := d2HookConfig(t, "shadow-err", `{"decision":"answer","option_id":"allow_always"}`, nil)
	hShadowErr.Mode = config.DecisionModeShadow
	hShadowErr.OnError = config.DecisionOnErrorDeny
	setDecisionHooks(s, hShadow, hShadowErr)

	it, err := s.CreateInteraction(jobID, InteractionInput{
		Type:    InteractionTypePermission,
		Prompt:  "shadow test",
		Options: permissionOptionsFull(),
	})
	assert.NoErr(t, err)
	assert.Eq(t, InteractionPending, it.Status)

	decEvs := jobEventsByType(t, s, jobID, EventJobDecisionHook)
	assert.Eq(t, 2, len(decEvs))
	assert.Contains(t, decEvs[0], `"mode":"shadow"`)
	assert.Contains(t, decEvs[0], `"would_decide":"answer"`)
	assert.Contains(t, decEvs[1], `"mode":"shadow"`)
	assert.Contains(t, decEvs[1], `"would_decide":"deny"`)
	assert.Contains(t, decEvs[1], "allow_persistent is false")
}

func TestDecisionHookInteractionSkipsQuestionAndMulti(t *testing.T) {
	t.Parallel()
	s := newTestService(t, t.TempDir())
	jobID := submitRunning(t, s)
	countPath := filepath.Join(t.TempDir(), "count")

	setDecisionHooks(s, d2HookConfig(t, "should-skip", `{"decision":"reject"}`, map[string]string{
		"D2_HOOK_COUNT": countPath,
	}))

	itQ, err := s.CreateInteraction(jobID, InteractionInput{
		Type:   InteractionTypeQuestion,
		Prompt: "what name?",
	})
	assert.NoErr(t, err)
	assert.Eq(t, InteractionPending, itQ.Status)

	itM, err := s.CreateInteraction(jobID, InteractionInput{
		Type:    InteractionTypeChoice,
		Prompt:  "pick many",
		Multi:   true,
		Options: []InteractionOption{{Value: "a", Label: "A"}, {Value: "b", Label: "B"}},
	})
	assert.NoErr(t, err)
	assert.Eq(t, InteractionPending, itM.Status)

	_, statErr := os.Stat(countPath)
	assert.True(t, os.IsNotExist(statErr))
}

func TestDecisionHookInteractionOnErrorDenyNoRejectFallback(t *testing.T) {
	t.Parallel()
	s := newTestService(t, t.TempDir())
	jobID := submitRunning(t, s)

	h := d2HookConfig(t, "broken-deny", `not-json`, nil)
	h.OnError = config.DecisionOnErrorDeny
	setDecisionHooks(s, h)

	it, err := s.CreateInteraction(jobID, InteractionInput{
		Type:    InteractionTypeChoice,
		Prompt:  "pick one",
		Options: []InteractionOption{{Value: "a", Label: "A"}, {Value: "b", Label: "B"}},
	})
	assert.NoErr(t, err)
	assert.Eq(t, InteractionPending, it.Status)
	decEvs := jobEventsByType(t, s, jobID, EventJobDecisionHook)
	assert.Eq(t, 1, len(decEvs))
	assert.Contains(t, decEvs[0], `"decision":"ask"`)
	assert.Contains(t, decEvs[0], noRejectFallbackMsg)
}

func TestApprovalSinkHookSkipsOnRaisedAndSetsAuto(t *testing.T) {
	t.Parallel()
	s := newTestService(t, t.TempDir())
	jobID := submitRunning(t, s)
	sink := approvalSink{s: s, jobID: jobID}

	setDecisionHooks(s, d2HookConfig(t, "auto-ro", `{"decision":"answer","option_id":"allow_once"}`, nil))
	raised := false
	out, err := sink.RequestApproval(t.Context(), runner.ApprovalRequest{
		Prompt: "allow?",
		Options: []runner.ApprovalOption{
			{ID: "allow_once", Label: "Allow once", Kind: "allow_once"},
			{ID: "reject_once", Label: "Reject", Kind: "reject_once"},
		},
		OnRaised: func(string) { raised = true },
	})
	assert.NoErr(t, err)
	assert.False(t, raised)
	assert.True(t, out.Auto)
	assert.Eq(t, "allow_once", out.Answer)
	assert.Eq(t, "hook:auto-ro", out.By)

	// When hook asks, OnRaised IS called and Auto is false.
	setDecisionHooks(s, d2HookConfig(t, "ask-human", `{"decision":"ask"}`, nil))
	raisedCh := make(chan string, 1)
	doneCh := make(chan runner.ApprovalOutcome, 1)
	errCh := make(chan error, 1)
	go func() {
		o, e := sink.RequestApproval(t.Context(), runner.ApprovalRequest{
			Prompt: "need human?",
			Options: []runner.ApprovalOption{
				{ID: "allow_once", Label: "Allow once", Kind: "allow_once"},
			},
			OnRaised: func(id string) { raisedCh <- id },
		})
		doneCh <- o
		errCh <- e
	}()
	id := <-raisedCh
	_, err = s.AnswerInteractionByHuman(jobID, id, "allow_once", "alice")
	assert.NoErr(t, err)
	assert.NoErr(t, <-errCh)
	humanOut := <-doneCh
	assert.False(t, humanOut.Auto)
	assert.Eq(t, "alice", humanOut.By)
}

func TestDecisionHookInteractionTerminalRecheck(t *testing.T) {
	t.Parallel()
	s := newTestService(t, t.TempDir())
	jobID := submitRunning(t, s)
	tmp := t.TempDir()
	started := filepath.Join(tmp, "started")
	gate := filepath.Join(tmp, "gate")

	setDecisionHooks(s, d2HookConfig(t, "slow", `{"decision":"answer","option_id":"allow_once"}`, map[string]string{
		"D2_HOOK_STARTED": started,
		"D2_HOOK_GATE":    gate,
	}))

	errCh := make(chan error, 1)
	go func() {
		_, err := s.CreateInteraction(jobID, InteractionInput{
			Type:    InteractionTypePermission,
			Prompt:  "slow?",
			Options: permissionOptionsFull(),
		})
		errCh <- err
	}()

	wait.Until(t, 5*time.Second, "hook started", func() bool {
		_, err := os.Stat(started)
		return err == nil
	})
	assert.NoErr(t, s.Cancel(jobID))
	s.Wait(jobID)
	_ = os.WriteFile(gate, []byte("go"), 0o644)

	err := <-errCh
	assert.True(t, errors.Is(err, ErrJobTerminal))
	got, listErr := s.GetInteractions(jobID)
	assert.NoErr(t, listErr)
	assert.Eq(t, 0, len(got))
}
