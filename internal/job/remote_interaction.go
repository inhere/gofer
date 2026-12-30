package job

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"

	"github.com/inhere/gofer/internal/runner"
)

// remoteInteractionSink implements runner.InteractionSink for a remote-runner
// (peer-http) job: it injects peer-raised interactions onto the host job and hands
// the runner a channel carrying the host-side answer.
type remoteInteractionSink struct {
	s     *Service
	jobID string
}

// Open records the peer-raised interaction on the host job (flipping it to
// pending_interaction) and returns a channel that yields the host-side answer once
// the user answers. The channel is closed without a value if the job ends / ctx is
// cancelled first (so the runner never blocks forever).
func (k remoteInteractionSink) Open(ctx context.Context, ri runner.RemoteInteraction) (<-chan string, error) {
	it := Interaction{
		ID:         ri.ID,
		JobID:      k.jobID,
		Type:       ri.Type,
		Prompt:     ri.Prompt,
		Options:    fromRemoteOptions(ri.Options),
		Status:     InteractionPending,
		CreatedAt:  k.s.nowFn().Unix(),
		ToolCall:   fromRemoteToolCall(ri.ToolCall),
		PolicyHint: ri.PolicyHint,
		ExpiresAt:  ri.ExpiresAt,
	}
	if err := k.s.injectInteraction(k.jobID, it); err != nil {
		return nil, err
	}
	ch := make(chan string, 1)
	go func() {
		defer close(ch)
		ans, err := k.s.WaitAnswer(ctx, k.jobID, ri.ID)
		if err == nil && ans.Status == InteractionAnswered {
			ch <- ans.Answer
		}
	}()
	return ch, nil
}

// fromRemoteOptions converts neutral runner options into job options (nil-safe).
func fromRemoteOptions(in []runner.RemoteInteractionOption) []InteractionOption {
	if len(in) == 0 {
		return nil
	}
	out := make([]InteractionOption, 0, len(in))
	for _, o := range in {
		out = append(out, InteractionOption{Value: o.Value, ID: o.ID, Label: o.Label, Kind: o.Kind})
	}
	return out
}

// injectInteraction records a pre-constructed interaction (carrying the PEER's id)
// on a live host job and flips it to pending_interaction. Unlike CreateInteraction
// it performs no type/prompt validation (the peer already validated) and is
// idempotent: a repeated id (the peer may resend `open`) is a no-op. Errors if the
// job is unknown or already terminal.
func (s *Service) injectInteraction(jobID string, it Interaction) error {
	entry := s.entry(jobID)
	if entry == nil {
		return s.notLiveErr(jobID, "inject")
	}

	entry.mu.Lock()
	if IsTerminal(entry.result.Status) {
		status := entry.result.Status
		entry.mu.Unlock()
		return fmt.Errorf("%w: job %q (%s): cannot inject interaction", ErrJobTerminal, jobID, status)
	}
	// Idempotent: the peer may resend `open` for an interaction we already bridged
	// or whose D2 hook is currently running.
	if findInteraction(entry.interactions, it.ID) != nil || entry.inFlightHooks[it.ID] != nil {
		entry.mu.Unlock()
		return nil
	}

	snap := entry.result
	if s.canDecideInteraction(snap, it) && s.bg.tryAdd() {
		if entry.inFlightHooks == nil {
			entry.inFlightHooks = make(map[string]chan struct{})
		}
		ready := make(chan struct{})
		entry.inFlightHooks[it.ID] = ready
		entry.mu.Unlock()
		go s.runRemoteInteractionHook(entry, jobID, snap, it, ready)
		return nil
	}

	entry.interactions = append(entry.interactions, &interactionRec{
		data:     it,
		answered: make(chan struct{}),
	})
	entry.result.Status = StatusPendingInteraction
	// AUTO-05: a job waiting on a (possibly far-away) human is not stalled.
	s.pauseStall(entry)
	snap = entry.result
	entry.mu.Unlock()

	s.persistPendingInjected(jobID, snap, it)
	return nil
}

// runRemoteInteractionHook executes D2 decision hooks for a bridged interaction off
// the wshub read loop. It always clears entry.inFlightHooks and closes ready so
// WaitAnswer callers cannot hang on cancellation or panic.
func (s *Service) runRemoteInteractionHook(entry *jobEntry, jobID string, snap JobResult, it Interaction, ready chan struct{}) {
	defer s.bg.done()
	hookCtx, hookCancel := s.entryHookContext(entry)
	defer hookCancel()

	var (
		completed   bool
		outcome     interactionHookOutcome
		wrote       bool
		pendingSnap JobResult
		out         Interaction
	)
	defer func() {
		entry.mu.Lock()
		if completed && !IsTerminal(entry.result.Status) && findInteraction(entry.interactions, it.ID) == nil {
			rec := &interactionRec{data: it, answered: make(chan struct{})}
			if outcome.answered {
				rec.data.Status = InteractionAnswered
				rec.data.Answer = outcome.answer
				rec.data.AnsweredBy = outcome.by
				rec.data.AnsweredAt = s.nowFn().Unix()
				close(rec.answered)
			} else {
				entry.result.Status = StatusPendingInteraction
				s.pauseStall(entry)
				pendingSnap = entry.result
			}
			entry.interactions = append(entry.interactions, rec)
			out = rec.data
			wrote = true
		}
		delete(entry.inFlightHooks, it.ID)
		close(ready)
		entry.mu.Unlock()

		if len(outcome.records) > 0 {
			s.recordDecisions(jobID, outcome.records)
		}
		if !wrote {
			return
		}
		if outcome.answered {
			if err := s.meta.UpsertInteraction(toInteractionRecord(out)); err != nil {
				slog.Warn("upsert auto-answered remote interaction", "job_id", jobID, "interaction_id", out.ID, "err", err)
			}
			return
		}
		s.persistPendingInjected(jobID, pendingSnap, out)
	}()

	outcome = s.decideInteraction(hookCtx, snap, it)
	completed = true
}

func (s *Service) persistPendingInjected(jobID string, snap JobResult, it Interaction) {
	// Persist outside the lock, mirroring CreateInteraction: the job snapshot and
	// the pending interaction row, both into the SQLite metadata store (best-effort，
	// 失败记 warning，避免 DB 与内存态静默漂移)。
	if err := s.persist(snap); err != nil {
		slog.Warn("persist injected-interaction snapshot", "job_id", jobID, "err", err)
	}
	if err := s.meta.UpsertInteraction(toInteractionRecord(it)); err != nil {
		slog.Warn("upsert injected interaction", "job_id", jobID, "interaction_id", it.ID, "err", err)
	}
	// E13: a bridged (worker / peer) interaction records the same lifecycle event the
	// local path records. It used to be missing, so neither the notification channels
	// nor a supervising parent job ever learned that a remote child needed a person
	// (design 2026-11-03 事件). The id guard above already makes the IN-MEMORY bridge
	// once-only; the DB check covers a serve that restarted and re-bridged the same id.
	s.recordInteractionCreatedOnce(jobID, it)
}

// recordInteractionCreatedOnce records interaction.created unless the job's timeline
// already carries an event for this interaction id, so a re-bridge after a restart
// does not tell the notification channels (and a supervising parent) twice.
func (s *Service) recordInteractionCreatedOnce(jobID string, it Interaction) {
	events, err := s.meta.ListJobEvents(jobID, 0)
	if err != nil {
		slog.Warn("list job events before recording interaction.created", "job_id", jobID, "err", err)
		return
	}
	for _, ev := range events {
		if ev.Type != EventInteractionCreated {
			continue
		}
		var detail struct {
			InteractionID string `json:"interaction_id"`
		}
		if json.Unmarshal([]byte(ev.Detail), &detail) == nil && detail.InteractionID == it.ID {
			return
		}
	}
	s.recordEvent(jobID, EventInteractionCreated, map[string]any{
		"interaction_id": it.ID,
		"type":           it.Type,
		"prompt":         it.Prompt,
	})
}
