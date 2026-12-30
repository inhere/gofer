package job

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gookit/goutil/x/assert"

	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/testutil/wait"
)

// TestInjectInteraction exercises the remote-runner injection path: a peer-raised
// interaction (carrying the PEER's id) is recorded on a live host job, flips the
// job to pending_interaction, is idempotent on a repeated id, and is rejected for
// terminal / unknown jobs.
func TestInjectInteraction(t *testing.T) {
	t.Parallel()
	s := newTestService(t, t.TempDir())
	jobID := submitRunning(t, s)

	it := Interaction{
		ID:        "peer-int-1",
		JobID:     jobID,
		Type:      InteractionTypeQuestion,
		Prompt:    "continue?",
		Status:    InteractionPending,
		CreatedAt: s.nowFn().Unix(),
	}
	if err := s.injectInteraction(jobID, it); err != nil {
		t.Fatalf("injectInteraction: %v", err)
	}

	got, err := s.GetInteractions(jobID)
	if err != nil {
		t.Fatalf("GetInteractions: %v", err)
	}
	if len(got) != 1 || got[0].ID != "peer-int-1" || got[0].Status != InteractionPending {
		t.Fatalf("expected 1 pending interaction with peer id, got %+v", got)
	}
	if j, _ := s.Get(jobID); j.Status != StatusPendingInteraction {
		t.Fatalf("expected job status pending_interaction, got %s", j.Status)
	}

	// Idempotent: re-injecting the same id must not add a second record.
	if err := s.injectInteraction(jobID, it); err != nil {
		t.Fatalf("idempotent injectInteraction: %v", err)
	}
	got, _ = s.GetInteractions(jobID)
	if len(got) != 1 {
		t.Fatalf("expected still 1 interaction after repeat inject, got %d", len(got))
	}
}

// TestInjectInteractionUnknownJob asserts injecting onto an untracked job id
// reports ErrUnknownJob.
func TestInjectInteractionUnknownJob(t *testing.T) {
	t.Parallel()
	s := newTestService(t, t.TempDir())
	err := s.injectInteraction("does-not-exist", Interaction{ID: "x", Status: InteractionPending})
	if !errors.Is(err, ErrUnknownJob) {
		t.Fatalf("expected ErrUnknownJob, got %v", err)
	}
}

// TestInjectInteractionTerminalJob asserts injecting onto a finished job is
// rejected. After SP3 a terminal job is evicted from the in-memory map, so it is
// indistinguishable from an unknown id and surfaces as ErrUnknownJob (there is no
// live agent left to consume the answer either way).
func TestInjectInteractionTerminalJob(t *testing.T) {
	t.Parallel()
	s := newTestService(t, t.TempDir())
	final := submitAndWait(t, s, JobRequest{
		ProjectKey: "self", Agent: "exec", Runner: "local",
		Cmd: []string{"go", "version"}, Cwd: ".", TimeoutSec: 30,
	})
	if !IsTerminal(final.Status) {
		t.Fatalf("expected terminal job, got %s", final.Status)
	}
	if e := s.entry(final.ID); e != nil {
		t.Fatalf("expected terminal job evicted from memory, still present")
	}
	// Evicted but still in the metadata store -> reported terminal (not unknown),
	// deterministically regardless of eviction timing.
	err := s.injectInteraction(final.ID, Interaction{ID: "x", Status: InteractionPending})
	if !errors.Is(err, ErrJobTerminal) {
		t.Fatalf("expected ErrJobTerminal, got %v", err)
	}
}

func TestRemoteInteractionHookWaitAnswerHit(t *testing.T) {
	t.Parallel()
	s := newTestService(t, t.TempDir())
	jobID := submitRunning(t, s)
	tmp := t.TempDir()
	started := filepath.Join(tmp, "started")
	gate := filepath.Join(tmp, "gate")

	setDecisionHooks(s, d2HookConfig(t, "remote-ro", `{"decision":"answer","option_id":"allow_once","reason":"ok"}`, map[string]string{
		"D2_HOOK_STARTED": started,
		"D2_HOOK_GATE":    gate,
	}))

	it := Interaction{
		ID:      "peer-hook-hit",
		JobID:   jobID,
		Type:    InteractionTypePermission,
		Prompt:  "run ls",
		Options: permissionOptionsFull(),
		Status:  InteractionPending,
	}
	assert.NoErr(t, s.injectInteraction(jobID, it))

	// WaitAnswer starts before the hook finishes.
	ansCh := make(chan Interaction, 1)
	errCh := make(chan error, 1)
	go func() {
		ans, err := s.WaitAnswer(t.Context(), jobID, it.ID)
		ansCh <- ans
		errCh <- err
	}()

	wait.Until(t, 5*time.Second, "remote hook started", func() bool {
		_, err := os.Stat(started)
		return err == nil
	})
	// While hook is in flight, the interaction is not exposed as pending.
	list, err := s.GetInteractions(jobID)
	assert.NoErr(t, err)
	assert.Eq(t, 0, len(list))
	j, _ := s.Get(jobID)
	assert.Eq(t, StatusRunning, j.Status)

	assert.NoErr(t, os.WriteFile(gate, []byte("go"), 0o644))
	assert.NoErr(t, <-errCh)
	ans := <-ansCh
	assert.Eq(t, InteractionAnswered, ans.Status)
	assert.Eq(t, "allow_once", ans.Answer)
	assert.Eq(t, "hook:remote-ro", ans.AnsweredBy)

	entry := s.entry(jobID)
	entry.mu.Lock()
	left := len(entry.inFlightHooks)
	entry.mu.Unlock()
	assert.Eq(t, 0, left)
	assert.Eq(t, 0, len(jobEventsByType(t, s, jobID, EventInteractionCreated)))
	assert.Eq(t, 1, len(jobEventsByType(t, s, jobID, EventJobDecisionHook)))
}

func TestRemoteInteractionHookWaitAnswerAskThenHuman(t *testing.T) {
	t.Parallel()
	s := newTestService(t, t.TempDir())
	jobID := submitRunning(t, s)
	tmp := t.TempDir()
	started := filepath.Join(tmp, "started")
	gate := filepath.Join(tmp, "gate")

	setDecisionHooks(s, d2HookConfig(t, "remote-ask", `{"decision":"ask","reason":"check human"}`, map[string]string{
		"D2_HOOK_STARTED": started,
		"D2_HOOK_GATE":    gate,
	}))

	it := Interaction{
		ID:      "peer-hook-ask",
		JobID:   jobID,
		Type:    InteractionTypePermission,
		Prompt:  "edit prod",
		Options: permissionOptionsFull(),
		Status:  InteractionPending,
	}
	assert.NoErr(t, s.injectInteraction(jobID, it))

	ansCh := make(chan Interaction, 1)
	errCh := make(chan error, 1)
	go func() {
		ans, err := s.WaitAnswer(t.Context(), jobID, it.ID)
		ansCh <- ans
		errCh <- err
	}()

	wait.Until(t, 5*time.Second, "remote hook started", func() bool {
		_, err := os.Stat(started)
		return err == nil
	})
	assert.NoErr(t, os.WriteFile(gate, []byte("go"), 0o644))

	wait.Until(t, 5*time.Second, "pending interaction visible", func() bool {
		got, _ := s.GetInteractions(jobID)
		return len(got) == 1 && got[0].Status == InteractionPending
	})
	_, err := s.AnswerInteractionByHuman(jobID, it.ID, "allow_once", "alice")
	assert.NoErr(t, err)
	assert.NoErr(t, <-errCh)
	ans := <-ansCh
	assert.Eq(t, InteractionAnswered, ans.Status)
	assert.Eq(t, "allow_once", ans.Answer)
	assert.Eq(t, "alice", ans.AnsweredBy)
	assert.Eq(t, 1, len(jobEventsByType(t, s, jobID, EventInteractionCreated)))
}

func TestRemoteInteractionHookCancelAndShutdownNoLeak(t *testing.T) {
	t.Parallel()
	t.Run("job cancel", func(t *testing.T) {
		t.Parallel()
		s := newTestService(t, t.TempDir())
		jobID := submitRunning(t, s)
		tmp := t.TempDir()
		started := filepath.Join(tmp, "started")
		gate := filepath.Join(tmp, "gate")

		h := d2HookConfig(t, "remote-cancel", `{"decision":"answer","option_id":"allow_once"}`, map[string]string{
			"D2_HOOK_STARTED": started,
			"D2_HOOK_GATE":    gate,
		})
		h.OnError = config.DecisionOnErrorDeny
		setDecisionHooks(s, h)

		it := Interaction{
			ID:      "peer-hook-cancel",
			JobID:   jobID,
			Type:    InteractionTypePermission,
			Prompt:  "wait",
			Options: permissionOptionsFull(),
			Status:  InteractionPending,
		}
		assert.NoErr(t, s.injectInteraction(jobID, it))
		wait.Until(t, 5*time.Second, "remote hook started", func() bool {
			_, err := os.Stat(started)
			return err == nil
		})

		errCh := make(chan error, 1)
		go func() {
			_, err := s.WaitAnswer(t.Context(), jobID, it.ID)
			errCh <- err
		}()
		assert.NoErr(t, s.Cancel(jobID))
		s.Wait(jobID)

		err := <-errCh
		assert.True(t, errors.Is(err, ErrJobTerminal) || errors.Is(err, ErrUnknownJob))
		got, listErr := s.GetInteractions(jobID)
		assert.NoErr(t, listErr)
		assert.Eq(t, 0, len(got))
	})

	t.Run("service drain", func(t *testing.T) {
		t.Parallel()
		s := newTestService(t, t.TempDir())
		jobID := submitRunning(t, s)
		tmp := t.TempDir()
		started := filepath.Join(tmp, "started")
		gate := filepath.Join(tmp, "gate")

		setDecisionHooks(s, d2HookConfig(t, "remote-drain", `{"decision":"answer","option_id":"allow_once"}`, map[string]string{
			"D2_HOOK_STARTED": started,
			"D2_HOOK_GATE":    gate,
		}))

		it := Interaction{
			ID:      "peer-hook-drain",
			JobID:   jobID,
			Type:    InteractionTypePermission,
			Prompt:  "wait",
			Options: permissionOptionsFull(),
			Status:  InteractionPending,
		}
		assert.NoErr(t, s.injectInteraction(jobID, it))
		wait.Until(t, 5*time.Second, "remote hook started", func() bool {
			_, err := os.Stat(started)
			return err == nil
		})

		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		assert.NoErr(t, s.Drain(ctx))
	})
}

func TestRemoteInteractionHookIdempotentOpen(t *testing.T) {
	t.Parallel()
	s := newTestService(t, t.TempDir())
	jobID := submitRunning(t, s)
	tmp := t.TempDir()
	started := filepath.Join(tmp, "started")
	gate := filepath.Join(tmp, "gate")
	countPath := filepath.Join(tmp, "count")

	setDecisionHooks(s, d2HookConfig(t, "remote-once", `{"decision":"answer","option_id":"allow_once"}`, map[string]string{
		"D2_HOOK_STARTED": started,
		"D2_HOOK_GATE":    gate,
		"D2_HOOK_COUNT":   countPath,
	}))

	it := Interaction{
		ID:      "peer-hook-idem",
		JobID:   jobID,
		Type:    InteractionTypePermission,
		Prompt:  "once",
		Options: permissionOptionsFull(),
		Status:  InteractionPending,
	}
	assert.NoErr(t, s.injectInteraction(jobID, it))
	wait.Until(t, 5*time.Second, "remote hook started", func() bool {
		_, err := os.Stat(started)
		return err == nil
	})
	// Duplicate open while first hook is still running must be ignored.
	assert.NoErr(t, s.injectInteraction(jobID, it))
	assert.NoErr(t, os.WriteFile(gate, []byte("go"), 0o644))

	ans, err := s.WaitAnswer(t.Context(), jobID, it.ID)
	assert.NoErr(t, err)
	assert.Eq(t, InteractionAnswered, ans.Status)
	// Duplicate open after answered must also be ignored.
	assert.NoErr(t, s.injectInteraction(jobID, it))

	raw, err := os.ReadFile(countPath)
	assert.NoErr(t, err)
	assert.Eq(t, "x", string(raw))
}
