package sessionrelay

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/gookit/goutil/x/assert"

	"github.com/inhere/gofer/internal/jobstore"
)

func permInput(fp string) PermissionInput {
	return PermissionInput{PermissionDetail: PermissionDetail{
		ToolName: "Bash", Summary: "Bash `rm -rf node_modules`", Input: `{"command":"rm -rf node_modules"}`,
		Suggestions: []PermissionSuggestion{{Label: "规则 Bash(rm:*)"}}, Fingerprint: fp,
	}, TimeoutSec: 600}
}

func TestPermissionOpenNeedsAWaitingSession(t *testing.T) {
	s := newSvc(t)
	_, err := s.Register(RegisterInput{SessionID: "sid-p", Agent: "claude"})
	assert.NoErr(t, err)
	// auto with nothing armed: the person is at the keyboard → the terminal handles it
	_, err = s.OpenPermission("sid-p", permInput("fp1"))
	assert.True(t, errors.Is(err, ErrRelayOff))

	_, err = s.SetRelayMode("sid-p", jobstore.RelayModeOn)
	assert.NoErr(t, err)
	d, err := s.OpenPermission("sid-p", permInput("fp1"))
	assert.NoErr(t, err)
	assert.Eq(t, jobstore.DecisionKindPermission, d.Kind)
	assert.Eq(t, "需要授权：Bash `rm -rf node_modules`", d.Question)
	assert.Eq(t, "fp1", ParsePermissionDetail(d.Detail).Fingerprint)
	a, _ := s.Session("sid-p")
	assert.Eq(t, jobstore.SessionNeedsAttention, a.State)

	// a permission prompt is not a turn: say / deliver never answer it with free text
	_, err = s.Say("sid-p", "yes do it", "u1")
	assert.True(t, errors.Is(err, ErrNoOpenTurn))

	// a newer prompt supersedes the old one
	d2, err := s.OpenPermission("sid-p", permInput("fp2"))
	assert.NoErr(t, err)
	old, _, _ := s.store.GetDecision(d.ID)
	assert.Eq(t, jobstore.DecisionExpired, old.State)
	assert.Eq(t, ReleaseBySuperseded, old.ReleasedBy)

	// the long poll sees the answer
	got, err := s.AnswerPermission("sid-p", d2.ID, "always:0", "u1")
	assert.NoErr(t, err)
	assert.Eq(t, "always:0", got.Answer)
	st, err := s.WaitTurn(context.Background(), "sid-p", d2.ID, 0)
	assert.NoErr(t, err)
	assert.Eq(t, TurnAnswered, st.Outcome)
	a, _ = s.Session("sid-p")
	assert.Eq(t, jobstore.SessionRunning, a.State)
	ev, ok, err := s.store.LatestAuditEvent(AuditPermissionAnswered, "sid-p")
	assert.NoErr(t, err)
	assert.True(t, ok)
	assert.Eq(t, "u1", ev.Actor)
}

func TestPermissionAnswerValidation(t *testing.T) {
	s := newSvc(t)
	_, _ = s.Register(RegisterInput{SessionID: "sid-v", Agent: "claude"})
	_, _ = s.SetRelayMode("sid-v", jobstore.RelayModeOn)
	d, err := s.OpenPermission("sid-v", permInput("fp"))
	assert.NoErr(t, err)
	for _, bad := range []string{"always:1", "always:-1", "yes", ""} {
		_, err := s.AnswerPermission("sid-v", d.ID, bad, "u1")
		assert.True(t, errors.Is(err, ErrInvalidInput), bad)
	}
	_, err = s.AnswerPermission("other", d.ID, "allow", "u1")
	assert.True(t, errors.Is(err, ErrUnknownTurn))
	got, err := s.AnswerPermission("sid-v", d.ID, "deny: 不要删 ", "u1")
	assert.NoErr(t, err)
	assert.Eq(t, "deny:不要删", got.Answer)
	_, err = s.AnswerPermission("sid-v", d.ID, "allow", "u1")
	assert.True(t, errors.Is(err, ErrNoOpenTurn))

	// a relay turn is not answerable as a permission
	turn, err := s.OpenTurn("sid-v", "done", 600, false)
	assert.NoErr(t, err)
	_, err = s.AnswerPermission("sid-v", turn.ID, "allow", "u1")
	assert.True(t, errors.Is(err, ErrUnknownTurn))
}

func TestPermissionSettledInTheTerminal(t *testing.T) {
	s := newSvc(t)
	_, _ = s.Register(RegisterInput{SessionID: "sid-t", Agent: "claude"})
	_, _ = s.SetRelayMode("sid-t", jobstore.RelayModeOn)

	// PostToolUse of ANOTHER call leaves it; the matching call settles it
	d, _ := s.OpenPermission("sid-t", permInput("fp-a"))
	n, err := s.ResolvePermissions("sid-t", "fp-other")
	assert.NoErr(t, err)
	assert.Eq(t, 0, n)
	n, err = s.ResolvePermissions("sid-t", "fp-a")
	assert.NoErr(t, err)
	assert.Eq(t, 1, n)
	got, _, _ := s.store.GetDecision(d.ID)
	assert.Eq(t, ReleaseByTerminal, got.ReleasedBy)
	st, _ := s.WaitTurn(context.Background(), "sid-t", d.ID, 0)
	assert.Eq(t, TurnExpired, st.Outcome)

	// a typed prompt (even with relay `on`) / a Stop settle every pending prompt
	for _, ev := range []string{EventUserPromptSubmit, EventStop} {
		d, err := s.OpenPermission("sid-t", permInput("fp-b"))
		assert.NoErr(t, err)
		_, err = s.Heartbeat("sid-t", HeartbeatInput{Event: ev, Injected: true})
		assert.NoErr(t, err)
		got, _, _ := s.store.GetDecision(d.ID)
		assert.Eq(t, jobstore.DecisionExpired, got.State, ev)
		assert.Eq(t, ReleaseByTerminal, got.ReleasedBy, ev)
	}
}

func TestPermissionNotificationKeepsPreciseMessage(t *testing.T) {
	s := newSvc(t)
	f := &fakeNotifier{}
	s.SetNotifier(f)
	_, _ = s.Register(RegisterInput{SessionID: "sid-m", Agent: "claude"})
	_, _ = s.SetRelayMode("sid-m", jobstore.RelayModeOn)
	a, err := s.Heartbeat("sid-m", HeartbeatInput{Event: EventPermissionRequest, LastMessage: "需要授权：Bash `ls`"})
	assert.NoErr(t, err)
	assert.Eq(t, jobstore.SessionNeedsAttention, a.State)
	a, err = s.Heartbeat("sid-m", HeartbeatInput{Event: EventNotification, LastMessage: "Claude needs your permission"})
	assert.NoErr(t, err)
	assert.Eq(t, "需要授权：Bash `ls`", a.LastMessage)
	assert.Eq(t, []string{"sid-m:需要授权：Bash `ls`"}, f.attention)
}

// TestPermissionIgnoresSupervisingGate: the SUP-01 D gate (running sub-agents, the
// caller's live jobs) keeps a Stop from parking, but a permission dialog already
// blocks the terminal — open, wait and the idle-probe release must not apply it, or a
// supervisor away from the keyboard could never answer the prompt from the web.
func TestPermissionIgnoresSupervisingGate(t *testing.T) {
	s := newSvc(t)
	s.AutoArmIdleSec, s.SkipWhenSupervising, s.SupervisingWindowSec = 300, true, 7200
	_, err := s.Register(RegisterInput{SessionID: "sid-g", Agent: "claude"})
	assert.NoErr(t, err)
	idle := int64(600)
	_, err = s.Heartbeat("sid-g", HeartbeatInput{Event: EventPermissionRequest, IdleSec: &idle})
	assert.NoErr(t, err)
	subBeat(t, s, "sid-g", EventSubagentStart, "sub-1")

	a, _ := s.Session("sid-g")
	reason, detail := s.WaitDecision(a)
	assert.Eq(t, "", reason) // a Stop does not wait: the gate holds
	assert.Contains(t, detail, "supervising 1 subagents")
	assert.Eq(t, WaitIdleProbe, s.PermissionWaitReason(a))

	d, err := s.OpenPermission("sid-g", permInput("fp-g"))
	assert.NoErr(t, err)
	st, err := s.WaitTurn(context.Background(), "sid-g", d.ID, 0)
	assert.NoErr(t, err)
	assert.Eq(t, TurnOpen, st.Outcome) // not released as relay_off
	assert.True(t, st.Relay)
	assert.Eq(t, WaitIdleProbe, st.Reason)

	// a second sub-agent starting mid-wait still leaves the prompt open
	subBeat(t, s, "sid-g", EventSubagentStart, "sub-2")
	st, _ = s.WaitTurn(context.Background(), "sid-g", d.ID, 0)
	assert.Eq(t, TurnOpen, st.Outcome)

	// the idle-probe release still works for the permission wait
	released, err := s.ReleaseTurn("sid-g", d.ID, 5)
	assert.NoErr(t, err)
	assert.True(t, released)

	// relay turns (Stop) keep the gate
	_, err = s.OpenTurn("sid-g", "done", 600, false)
	assert.True(t, errors.Is(err, ErrRelayOff))
}

// TestPermissionRedactedServerSide: whatever the hook sent, the stored prompt (decision
// question, detail, session message) carries no credential.
func TestPermissionRedactedServerSide(t *testing.T) {
	s := newSvc(t)
	_, _ = s.Register(RegisterInput{SessionID: "sid-r", Agent: "claude"})
	_, _ = s.SetRelayMode("sid-r", jobstore.RelayModeOn)
	a, err := s.Heartbeat("sid-r", HeartbeatInput{Event: EventPermissionRequest, LastMessage: "需要授权：Bash `mysql -uroot -pS3cret db`"})
	assert.NoErr(t, err)
	assert.NotContains(t, a.LastMessage, "S3cret")
	in := PermissionInput{PermissionDetail: PermissionDetail{
		ToolName: "Bash", Summary: "Bash `curl -u bob:hunter2 https://x`",
		Input:       `{"command":"curl -u bob:hunter2 https://x --token abcdefgh"}`,
		Suggestions: []PermissionSuggestion{{Label: "规则 Bash(curl -u bob:hunter2:*)"}}, Fingerprint: "fp-r",
	}, TimeoutSec: 60}
	d, err := s.OpenPermission("sid-r", in)
	assert.NoErr(t, err)
	for _, stored := range []string{d.Question, d.Detail} {
		assert.NotContains(t, stored, "hunter2")
		assert.NotContains(t, stored, "abcdefgh")
	}
	assert.Eq(t, "fp-r", ParsePermissionDetail(d.Detail).Fingerprint)
}

func TestPermissionPrepareSanitisesAndRejectsStates(t *testing.T) {
	s := newSvc(t)
	_, err := s.Register(RegisterInput{SessionID: "sid-prep", Agent: "claude"})
	assert.NoErr(t, err)

	// Empty ToolName rejected.
	_, err = s.PreparePermission("sid-prep", PermissionInput{PermissionDetail: PermissionDetail{ToolName: "   "}})
	assert.True(t, errors.Is(err, ErrInvalidInput))

	// Unknown session rejected.
	_, err = s.PreparePermission("missing-sid", permInput("fp"))
	assert.True(t, errors.Is(err, ErrUnknownSession))

	// Second-pass redaction, truncation, and maxPermissionSuggestions=4 cap.
	longInput := `{"command":"curl -u bob:hunter2 https://x ` + strings.Repeat("a", maxPermissionInput+100) + `"}`
	prep, err := s.PreparePermission("sid-prep", PermissionInput{
		PermissionDetail: PermissionDetail{
			ToolName: "Bash " + strings.Repeat("t", 250),
			Summary:  "Bash `mysql -uroot -pS3cret db` " + strings.Repeat("s", maxPermissionSummary+50),
			Input:    longInput,
			Suggestions: []PermissionSuggestion{
				{Label: "s0 curl -u bob:hunter2"},
				{Label: "s1 " + strings.Repeat("l", maxPermissionLabel+30)},
				{Label: "s2"},
				{Label: "s3"},
				{Label: "s4-dropped"},
			},
			Fingerprint: "fp-prep",
		},
		TimeoutSec: 60,
	})
	assert.NoErr(t, err)
	assert.True(t, len(prep.Input.ToolName) <= 200+len("…"))
	assert.NotContains(t, prep.Input.Summary, "S3cret")
	assert.NotContains(t, prep.Input.Input, "hunter2")
	assert.Len(t, prep.Input.Suggestions, maxPermissionSuggestions)
	assert.NotContains(t, prep.Input.Suggestions[0].Label, "hunter2")
	assert.True(t, len(prep.Input.Suggestions[1].Label) <= maxPermissionLabel+len("…"))
	assert.NotEmpty(t, prep.Question)
	assert.NotEmpty(t, prep.Detail)

	// Handed-off session rejected.
	_, err = s.store.SetSessionHandedOff("sid-prep", "job-takeover")
	assert.NoErr(t, err)
	_, err = s.PreparePermission("sid-prep", permInput("fp"))
	assert.True(t, errors.Is(err, ErrRelayOff))

	// Ended session rejected.
	_, err = s.Register(RegisterInput{SessionID: "sid-ended", Agent: "claude"})
	assert.NoErr(t, err)
	_, err = s.Heartbeat("sid-ended", HeartbeatInput{Event: EventSessionEnd})
	assert.NoErr(t, err)
	_, err = s.PreparePermission("sid-ended", permInput("fp"))
	assert.True(t, errors.Is(err, ErrRelayOff))
}

func TestPermissionRecordHookAndShadow(t *testing.T) {
	s := newSvc(t)
	f := &fakeNotifier{}
	s.SetNotifier(f)
	_, err := s.Register(RegisterInput{SessionID: "sid-hook", Agent: "claude"})
	assert.NoErr(t, err)
	_, err = s.SetRelayMode("sid-hook", jobstore.RelayModeOn)
	assert.NoErr(t, err)

	// Shadow audit record writes without touching session or notifications.
	s.RecordPermissionHookShadow("sid-hook", map[string]any{
		"hook": "shadow-rule", "mode": "shadow", "would_decide": "allow", "tool_name": "Bash",
	})
	ev, ok, err := s.store.LatestAuditEvent(AuditPermissionHookShadow, "sid-hook")
	assert.NoErr(t, err)
	assert.True(t, ok)
	var shadowDetail map[string]any
	assert.NoErr(t, json.Unmarshal([]byte(ev.Detail), &shadowDetail))
	assert.Eq(t, "shadow-rule", shadowDetail["hook"])
	assert.Eq(t, "allow", shadowDetail["would_decide"])

	// Simulate session already in needs_attention before hook answers.
	_, err = s.store.SetSessionState("sid-hook", jobstore.SessionNeedsAttention)
	assert.NoErr(t, err)

	prep, err := s.PreparePermission("sid-hook", permInput("fp-h"))
	assert.NoErr(t, err)
	d, err := s.RecordHookPermission("sid-hook", prep, "deny:curl -u bob:hunter2 blocked "+strings.Repeat("x", maxPermissionDenyMessage), "deny-rule")
	assert.NoErr(t, err)
	assert.NotEmpty(t, d.ID)
	assert.Eq(t, jobstore.DecisionAnswered, d.State)
	assert.Eq(t, "hook:deny-rule", d.AnsweredBy)
	assert.True(t, d.AskedAt > 0 && d.AnsweredAt > 0)
	assert.NotContains(t, d.Answer, "hunter2")
	assert.True(t, len(strings.TrimPrefix(d.Answer, permissionDenyPrefix)) <= maxPermissionDenyMessage)

	// Not in open permissions list.
	open, err := s.store.ListOpenSessionPermissions("sid-hook", 10)
	assert.NoErr(t, err)
	assert.Len(t, open, 0)

	// Session restored to running; zero outbound notifications.
	a, _ := s.Session("sid-hook")
	assert.Eq(t, jobstore.SessionRunning, a.State)
	assert.Len(t, f.attention, 0)

	// AuditPermissionAnswered written with hook actor.
	ansEv, ok, err := s.store.LatestAuditEvent(AuditPermissionAnswered, "sid-hook")
	assert.NoErr(t, err)
	assert.True(t, ok)
	assert.Eq(t, "hook:deny-rule", ansEv.Actor)

	// Non-attention state (idle) is not clobbered by RecordHookPermission.
	_, err = s.store.SetSessionState("sid-hook", jobstore.SessionIdle)
	assert.NoErr(t, err)
	prep2, err := s.PreparePermission("sid-hook", permInput("fp-h2"))
	assert.NoErr(t, err)
	d2, err := s.RecordHookPermission("sid-hook", prep2, "always:0", "allow-rule")
	assert.NoErr(t, err)
	assert.Eq(t, "always:0", d2.Answer)
	assert.Eq(t, "hook:allow-rule", d2.AnsweredBy)
	a, _ = s.Session("sid-hook")
	assert.Eq(t, jobstore.SessionIdle, a.State)
}

func TestPermissionMarkWaitingAndDeferHeartbeat(t *testing.T) {
	s := newSvc(t)
	f := &fakeNotifier{}
	s.SetNotifier(f)
	_, err := s.Register(RegisterInput{SessionID: "sid-def", Agent: "claude", ProjectKey: "demo"})
	assert.NoErr(t, err)
	_, err = s.SetRelayMode("sid-def", jobstore.RelayModeOn)
	assert.NoErr(t, err)
	_, err = s.Heartbeat("sid-def", HeartbeatInput{Event: EventUserPromptSubmit, LastMessage: "previous summary"})
	assert.NoErr(t, err)

	deferHook := func(proj string) bool { return proj == "demo" }

	// Deferred PermissionRequest keeps state, keeps LastMessage, sends zero notification.
	a, err := s.Heartbeat("sid-def", HeartbeatInput{
		Event:                       EventPermissionRequest,
		LastMessage:                 "需要授权：Bash `git status`",
		DeferPermissionAttentionFor: deferHook,
	})
	assert.NoErr(t, err)
	assert.Eq(t, jobstore.SessionRunning, a.State)
	assert.Eq(t, "previous summary", a.LastMessage)
	assert.Len(t, f.attention, 0)

	// MarkPermissionWaiting writes precise message with zero notification and keeps Notification dedup.
	prep, err := s.PreparePermission("sid-def", permInput("fp-w"))
	assert.NoErr(t, err)
	assert.NoErr(t, s.MarkPermissionWaiting("sid-def", prep))
	a, _ = s.Session("sid-def")
	assert.Eq(t, jobstore.SessionNeedsAttention, a.State)
	assert.Eq(t, prep.Question, a.LastMessage)
	assert.Len(t, f.attention, 0)
	a, err = s.Heartbeat("sid-def", HeartbeatInput{Event: EventNotification, LastMessage: "Claude needs your permission"})
	assert.NoErr(t, err)
	assert.Eq(t, prep.Question, a.LastMessage)
	assert.Len(t, f.attention, 0)

	// Deferred PermissionRequest on an already-needs_attention session preserves message and stays silent.
	a, err = s.Heartbeat("sid-def", HeartbeatInput{
		Event:                       EventPermissionRequest,
		LastMessage:                 "需要授权：Bash `rm -rf`",
		DeferPermissionAttentionFor: deferHook,
	})
	assert.NoErr(t, err)
	assert.Eq(t, prep.Question, a.LastMessage)
	assert.Len(t, f.attention, 0)
}

func TestOpenPermissionNotifyAfterDeferNoDoubleNotify(t *testing.T) {
	// With hook defer: Heartbeat silent, OpenPermission notifies once.
	s := newSvc(t)
	f := &fakeNotifier{}
	s.SetNotifier(f)
	_, err := s.Register(RegisterInput{SessionID: "sid-d1", Agent: "claude", ProjectKey: "demo"})
	assert.NoErr(t, err)
	_, err = s.SetRelayMode("sid-d1", jobstore.RelayModeOn)
	assert.NoErr(t, err)

	_, err = s.Heartbeat("sid-d1", HeartbeatInput{
		Event:                       EventPermissionRequest,
		LastMessage:                 "需要授权：Bash `rm -rf node_modules`",
		DeferPermissionAttentionFor: func(proj string) bool { return proj == "demo" },
	})
	assert.NoErr(t, err)
	assert.Len(t, f.attention, 0)

	_, err = s.OpenPermission("sid-d1", permInput("fp-d1"))
	assert.NoErr(t, err)
	assert.Len(t, f.attention, 1)
	assert.Eq(t, "sid-d1:需要授权：Bash `rm -rf node_modules`", f.attention[0])

	// Without hook defer: Heartbeat notifies once, OpenPermission does NOT double-notify.
	_, err = s.Register(RegisterInput{SessionID: "sid-d2", Agent: "claude", ProjectKey: "other"})
	assert.NoErr(t, err)
	_, err = s.SetRelayMode("sid-d2", jobstore.RelayModeOn)
	assert.NoErr(t, err)

	_, err = s.Heartbeat("sid-d2", HeartbeatInput{
		Event:                       EventPermissionRequest,
		LastMessage:                 "需要授权：Bash `rm -rf node_modules`",
		DeferPermissionAttentionFor: func(proj string) bool { return proj == "demo" },
	})
	assert.NoErr(t, err)
	assert.Len(t, f.attention, 2)

	_, err = s.OpenPermission("sid-d2", permInput("fp-d2"))
	assert.NoErr(t, err)
	assert.Len(t, f.attention, 2)
}

func TestPermissionAnswerIfAtomicOrder(t *testing.T) {
	s := newSvc(t)
	_, err := s.Register(RegisterInput{SessionID: "sid-if", Agent: "claude"})
	assert.NoErr(t, err)
	_, err = s.SetRelayMode("sid-if", jobstore.RelayModeOn)
	assert.NoErr(t, err)

	d, err := s.OpenPermission("sid-if", permInput("fp-if"))
	assert.NoErr(t, err)
	oldFP := jobstore.DecisionFingerprint(d)

	// Step 1: foreign session / wrong kind / missing ID return ErrUnknownTurn even with stale expect.
	_, err = s.AnswerPermissionIf("other-sid", d.ID, "allow", "u1", "bad-fp")
	assert.True(t, errors.Is(err, ErrUnknownTurn))
	_, err = s.AnswerPermissionIf("sid-if", "missing-id", "allow", "u1", "bad-fp")
	assert.True(t, errors.Is(err, ErrUnknownTurn))
	_, err = s.SetRelayMode("sid-if", jobstore.RelayModeOn)
	assert.NoErr(t, err)
	turn, err := s.OpenTurn("sid-if", "not a permission", 60, false)
	assert.NoErr(t, err)
	_, err = s.AnswerPermissionIf("sid-if", turn.ID, "allow", "u1", "bad-fp")
	assert.True(t, errors.Is(err, ErrUnknownTurn))

	// Re-open permission because OpenTurn didn't close permission, or just open fresh.
	d2, err := s.OpenPermission("sid-if", permInput("fp-if2"))
	assert.NoErr(t, err)
	oldFP = jobstore.DecisionFingerprint(d2)

	// Step 2: hook already answered → stale expect returns (d, ErrStaleCard) with answered_by.
	ok, err := s.store.AnswerDecisionIf(d2.ID, "allow", "hook:auto-perm", oldFP)
	assert.NoErr(t, err)
	assert.True(t, ok)

	cur, err := s.AnswerPermissionIf("sid-if", d2.ID, "deny", "u1", oldFP)
	assert.True(t, errors.Is(err, jobstore.ErrStaleCard))
	assert.Eq(t, d2.ID, cur.ID)
	assert.Eq(t, jobstore.DecisionAnswered, cur.State)
	assert.Eq(t, "hook:auto-perm", cur.AnsweredBy)

	// Step 3: matching current fingerprint on non-OPEN returns ErrNoOpenTurn.
	_, err = s.AnswerPermissionIf("sid-if", d2.ID, "deny", "u1", jobstore.DecisionFingerprint(cur))
	assert.True(t, errors.Is(err, ErrNoOpenTurn))

	// Step 4: concurrent answers with same expect → exactly one wins, loser gets (cur, ErrStaleCard).
	d3, err := s.OpenPermission("sid-if", permInput("fp-if3"))
	assert.NoErr(t, err)
	fp3 := jobstore.DecisionFingerprint(d3)

	start := make(chan struct{})
	type res struct {
		d   jobstore.PlanDecision
		err error
	}
	results := make([]res, 2)
	var wg sync.WaitGroup
	for i, by := range []string{"hook:race", "u1"} {
		wg.Add(1)
		go func(idx int, actor string) {
			defer wg.Done()
			<-start
			got, e := s.AnswerPermissionIf("sid-if", d3.ID, "allow", actor, fp3)
			results[idx] = res{d: got, err: e}
		}(i, by)
	}
	close(start)
	wg.Wait()

	okCount, staleCount := 0, 0
	for _, r := range results {
		if r.err == nil {
			okCount++
		} else if errors.Is(r.err, jobstore.ErrStaleCard) {
			staleCount++
			assert.Eq(t, jobstore.DecisionAnswered, r.d.State)
			assert.NotEmpty(t, r.d.AnsweredBy)
		} else {
			t.Fatalf("unexpected error: %v", r.err)
		}
	}
	assert.Eq(t, 1, okCount)
	assert.Eq(t, 1, staleCount)
}
