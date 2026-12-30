package job

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/gookit/goutil/x/assert"

	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/testutil/wait"
)

// submitRunning submits a long-lived exec job and waits until it is running, so
// interactions are raised while the job is genuinely live (not terminal). It
// returns the job id and registers cleanup that cancels + drains the job to stop
// its goroutine before the temp dir is removed.
func submitRunning(t *testing.T, s *Service) string {
	t.Helper()
	res, err := s.Submit(JobRequest{
		ProjectKey: "self", Agent: "exec", Runner: "local",
		Cmd: []string{"sleep", "30"}, Cwd: ".", TimeoutSec: 60,
	})
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	// Under a full parallel run the job can sit queued for seconds (G052: give the
	// success path 5-10s, scaled, and return as soon as it is running).
	waitForStatus(t, s, res.ID, StatusRunning, wait.Timeout(t, 10*time.Second))
	t.Cleanup(func() {
		_ = s.Cancel(res.ID)
		s.Wait(res.ID)
	})
	return res.ID
}

func TestCreateInteractionFlipsStatus(t *testing.T) {
	t.Parallel()
	s := newTestService(t, t.TempDir())
	jobID := submitRunning(t, s)

	it, err := s.CreateInteraction(jobID, InteractionInput{
		Type:   InteractionTypeQuestion,
		Prompt: "continue?",
	})
	if err != nil {
		t.Fatalf("CreateInteraction: %v", err)
	}
	if it.Status != InteractionPending || it.ID == "" || it.JobID != jobID {
		t.Fatalf("unexpected interaction: %+v", it)
	}
	if j, _ := s.Get(jobID); j.Status != StatusPendingInteraction {
		t.Fatalf("expected job status pending_interaction, got %s", j.Status)
	}
	got, err := s.GetInteractions(jobID)
	if err != nil {
		t.Fatalf("GetInteractions: %v", err)
	}
	if len(got) != 1 || got[0].ID != it.ID || got[0].Status != InteractionPending {
		t.Fatalf("expected 1 pending interaction, got %+v", got)
	}
}

func TestAnswerInteractionResumesRunning(t *testing.T) {
	t.Parallel()
	s := newTestService(t, t.TempDir())
	jobID := submitRunning(t, s)

	it, err := s.CreateInteraction(jobID, InteractionInput{Type: InteractionTypeQuestion, Prompt: "q"})
	if err != nil {
		t.Fatalf("CreateInteraction: %v", err)
	}

	// WaitAnswer in another goroutine must be woken by the answer.
	woke := make(chan Interaction, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		w, werr := s.WaitAnswer(ctx, jobID, it.ID)
		if werr != nil {
			t.Errorf("WaitAnswer: %v", werr)
			close(woke)
			return
		}
		woke <- w
	}()

	answered, err := s.AnswerInteraction(jobID, it.ID, "yes")
	if err != nil {
		t.Fatalf("AnswerInteraction: %v", err)
	}
	if answered.Status != InteractionAnswered || answered.Answer != "yes" || answered.AnsweredAt == 0 {
		t.Fatalf("unexpected answered interaction: %+v", answered)
	}
	// No pending interactions remain -> job returns to running.
	if j, _ := s.Get(jobID); j.Status != StatusRunning {
		t.Fatalf("expected job back to running, got %s", j.Status)
	}

	select {
	case w, ok := <-woke:
		if !ok {
			t.Fatalf("WaitAnswer errored (see above)")
		}
		if w.Status != InteractionAnswered || w.Answer != "yes" {
			t.Fatalf("WaitAnswer returned wrong interaction: %+v", w)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("WaitAnswer was not woken by the answer")
	}
}

func TestMultiplePendingKeepsStatusUntilAllAnswered(t *testing.T) {
	t.Parallel()
	s := newTestService(t, t.TempDir())
	jobID := submitRunning(t, s)

	i1, err := s.CreateInteraction(jobID, InteractionInput{Type: InteractionTypeQuestion, Prompt: "q1"})
	if err != nil {
		t.Fatal(err)
	}
	i2, err := s.CreateInteraction(jobID, InteractionInput{Type: InteractionTypeQuestion, Prompt: "q2"})
	if err != nil {
		t.Fatal(err)
	}

	// Answering one of two leaves the job parked in pending_interaction.
	if _, err := s.AnswerInteraction(jobID, i1.ID, "a1"); err != nil {
		t.Fatalf("answer i1: %v", err)
	}
	if j, _ := s.Get(jobID); j.Status != StatusPendingInteraction {
		t.Fatalf("expected still pending_interaction with one open, got %s", j.Status)
	}
	// Answering the last pending one resumes running.
	if _, err := s.AnswerInteraction(jobID, i2.ID, "a2"); err != nil {
		t.Fatalf("answer i2: %v", err)
	}
	if j, _ := s.Get(jobID); j.Status != StatusRunning {
		t.Fatalf("expected running after all answered, got %s", j.Status)
	}
}

// TestCreateInteractionOnTerminalJobErrors asserts you cannot raise an
// interaction on a finished job. After SP3 a terminal job is evicted from the
// in-memory map, so it is indistinguishable from an unknown id and surfaces as
// ErrUnknownJob (there is no live agent left to consume the answer either way).
func TestCreateInteractionOnTerminalJobErrors(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	s := newTestService(t, root)
	final := submitAndWait(t, s, JobRequest{
		ProjectKey: "self", Agent: "exec", Runner: "local",
		Cmd: []string{"go", "version"}, Cwd: ".", TimeoutSec: 30,
	})
	if final.Status != StatusDone {
		t.Fatalf("setup: expected done, got %s", final.Status)
	}
	// The job is terminal and thus evicted from memory (SP3), but the metadata
	// store still has it, so create must report it as terminal (not unknown) —
	// deterministically, regardless of eviction timing.
	if e := s.entry(final.ID); e != nil {
		t.Fatalf("expected terminal job evicted from memory, still present")
	}
	_, err := s.CreateInteraction(final.ID, InteractionInput{Type: InteractionTypeQuestion, Prompt: "q"})
	if !errors.Is(err, ErrJobTerminal) {
		t.Fatalf("expected ErrJobTerminal creating interaction on evicted terminal job, got %v", err)
	}
}

func TestCreateInteractionUnknownJobErrors(t *testing.T) {
	t.Parallel()
	s := newTestService(t, t.TempDir())
	// Prompt is non-empty so validation passes and we reach the unknown-job check.
	_, err := s.CreateInteraction("nope", InteractionInput{Type: InteractionTypeQuestion, Prompt: "q"})
	if !errors.Is(err, ErrUnknownJob) {
		t.Fatalf("expected ErrUnknownJob, got %v", err)
	}
}

func TestCreateInteractionInvalidPayloadErrors(t *testing.T) {
	t.Parallel()
	s := newTestService(t, t.TempDir())
	jobID := submitRunning(t, s)

	// Empty prompt fails validation.
	_, err := s.CreateInteraction(jobID, InteractionInput{Type: InteractionTypeQuestion, Prompt: "   "})
	if !errors.Is(err, ErrInvalidInteraction) {
		t.Fatalf("expected ErrInvalidInteraction for empty prompt, got %v", err)
	}
	// Unknown type fails validation.
	_, err = s.CreateInteraction(jobID, InteractionInput{Type: "bogus", Prompt: "q"})
	if !errors.Is(err, ErrInvalidInteraction) {
		t.Fatalf("expected ErrInvalidInteraction for bad type, got %v", err)
	}
	// Empty type defaults to question and succeeds.
	it, err := s.CreateInteraction(jobID, InteractionInput{Prompt: "q"})
	if err != nil {
		t.Fatalf("empty type should default to question, got %v", err)
	}
	if it.Type != InteractionTypeQuestion {
		t.Fatalf("expected defaulted type question, got %q", it.Type)
	}
}

func TestAnswerUnknownInteractionErrors(t *testing.T) {
	t.Parallel()
	s := newTestService(t, t.TempDir())
	jobID := submitRunning(t, s)
	// Unknown job id.
	_, err := s.AnswerInteraction("nope", "ghost", "x")
	if !errors.Is(err, ErrUnknownJob) {
		t.Fatalf("expected ErrUnknownJob, got %v", err)
	}
	// Known job, unknown interaction id.
	_, err = s.AnswerInteraction(jobID, "ghost", "x")
	if !errors.Is(err, ErrUnknownInteraction) {
		t.Fatalf("expected ErrUnknownInteraction, got %v", err)
	}
}

func TestDoubleAnswerErrors(t *testing.T) {
	t.Parallel()
	s := newTestService(t, t.TempDir())
	jobID := submitRunning(t, s)
	it, err := s.CreateInteraction(jobID, InteractionInput{Type: InteractionTypeQuestion, Prompt: "q"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AnswerInteraction(jobID, it.ID, "first"); err != nil {
		t.Fatalf("first answer: %v", err)
	}
	_, err = s.AnswerInteraction(jobID, it.ID, "second")
	if !errors.Is(err, ErrInteractionState) {
		t.Fatalf("expected ErrInteractionState on second answer, got %v", err)
	}
}

// TestGetPersistedInteractionsReadsFromDB raises and answers a choice interaction
// on a live job, then asserts a fresh service sharing the same DB (no in-memory
// entry) reads it back from the SQLite interactions table — a single upserted row
// per id (pending overwritten by answered), with options preserved.
func TestGetPersistedInteractionsReadsFromDB(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dbPath := filepath.Join(root, "gofer.db")
	s := newTestServiceWithDB(t, root, dbPath)
	jobID := submitRunning(t, s)

	it, err := s.CreateInteraction(jobID, InteractionInput{
		Type:    InteractionTypeChoice,
		Prompt:  "pick",
		Options: []InteractionOption{{Value: "a", Label: "A"}, {Value: "b"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AnswerInteraction(jobID, it.ID, "a"); err != nil {
		t.Fatal(err)
	}

	base := filepath.Join(root, "self")

	// A fresh service sharing the same DB has no in-memory entry, so it must read
	// the interaction from SQLite. The pending+answered upserts collapse to one row
	// per id (only the answered state survives).
	fresh := newTestServiceWithDB(t, root, dbPath)
	got, err := fresh.GetPersistedInteractions(base, jobID)
	if err != nil {
		t.Fatalf("GetPersistedInteractions: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("expected 1 interaction, got %d", len(got))
	}
	if got[0].ID != it.ID || got[0].Status != InteractionAnswered || got[0].Answer != "a" {
		t.Fatalf("interaction mismatch: %+v", got[0])
	}
	if len(got[0].Options) != 2 || got[0].Options[0].Value != "a" || got[0].Options[0].Label != "A" {
		t.Fatalf("options not preserved through persistence: %+v", got[0].Options)
	}
}

func TestGetPersistedInteractionsMissingIsEmpty(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	s := newTestService(t, root)
	got, err := s.GetPersistedInteractions(filepath.Join(root, "self"), "no-such-job")
	if err != nil {
		t.Fatalf("expected no error for missing job, got %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("expected empty slice, got %d", len(got))
	}
}

func TestAnswerInteractionIf(t *testing.T) {
	t.Parallel()
	t.Run("matching expect and human compat", func(t *testing.T) {
		t.Parallel()
		s := newTestService(t, t.TempDir())
		jobID := submitRunning(t, s)

		it, err := s.CreateInteraction(jobID, InteractionInput{Type: InteractionTypeConfirmation, Prompt: "proceed?"})
		assert.NoErr(t, err)
		fp := interactionCardFingerprint(it)

		got, err := s.AnswerInteractionIf(jobID, it.ID, "yes", "alice", fp)
		assert.NoErr(t, err)
		assert.Eq(t, InteractionAnswered, got.Status)
		assert.Eq(t, "yes", got.Answer)
		assert.Eq(t, "alice", got.AnsweredBy)

		// Empty expect (via AnswerInteractionByHuman) keeps legacy compatibility.
		it2, err := s.CreateInteraction(jobID, InteractionInput{Type: InteractionTypeConfirmation, Prompt: "again?"})
		assert.NoErr(t, err)
		got2, err := s.AnswerInteractionByHuman(jobID, it2.ID, "no", "")
		assert.NoErr(t, err)
		assert.Eq(t, answeredByHuman, got2.AnsweredBy)
		assert.Eq(t, "no", got2.Answer)
	})

	t.Run("stale after hook answer returns snapshot", func(t *testing.T) {
		t.Parallel()
		s := newTestService(t, t.TempDir())
		jobID := submitRunning(t, s)

		it, err := s.CreateInteraction(jobID, InteractionInput{Type: InteractionTypeConfirmation, Prompt: "allow?"})
		assert.NoErr(t, err)
		oldFP := interactionCardFingerprint(it)

		_, err = s.AnswerInteractionIf(jobID, it.ID, "yes", "hook:auto-perm", oldFP)
		assert.NoErr(t, err)

		cur, err := s.AnswerInteractionIf(jobID, it.ID, "no", "human", oldFP)
		assert.True(t, errors.Is(err, jobstore.ErrStaleCard))
		assert.Eq(t, it.ID, cur.ID)
		assert.Eq(t, InteractionAnswered, cur.Status)
		assert.Eq(t, "hook:auto-perm", cur.AnsweredBy)
	})

	t.Run("concurrent callers allow exactly one", func(t *testing.T) {
		t.Parallel()
		s := newTestService(t, t.TempDir())
		jobID := submitRunning(t, s)

		it, err := s.CreateInteraction(jobID, InteractionInput{Type: InteractionTypeConfirmation, Prompt: "race?"})
		assert.NoErr(t, err)
		fp := interactionCardFingerprint(it)

		start := make(chan struct{})
		type res struct {
			it  Interaction
			err error
		}
		results := make([]res, 2)
		var wg sync.WaitGroup
		for i, by := range []string{"hook:fast", "human"} {
			wg.Add(1)
			go func(idx int, actor string) {
				defer wg.Done()
				<-start
				got, e := s.AnswerInteractionIf(jobID, it.ID, "yes", actor, fp)
				results[idx] = res{it: got, err: e}
			}(i, by)
		}
		close(start)
		wg.Wait()

		okCount, staleCount := 0, 0
		var winner string
		for _, r := range results {
			if r.err == nil {
				okCount++
				winner = r.it.AnsweredBy
			} else if errors.Is(r.err, jobstore.ErrStaleCard) {
				staleCount++
				assert.Eq(t, InteractionAnswered, r.it.Status)
				assert.NotEmpty(t, r.it.AnsweredBy)
			} else {
				t.Fatalf("unexpected error: %v", r.err)
			}
		}
		assert.Eq(t, 1, okCount)
		assert.Eq(t, 1, staleCount)
		assert.NotEmpty(t, winner)
	})

	t.Run("terminal live entry checks fingerprint first", func(t *testing.T) {
		t.Parallel()
		s := newTestService(t, t.TempDir())
		jobID := submitRunning(t, s)

		it, err := s.CreateInteraction(jobID, InteractionInput{Type: InteractionTypeConfirmation, Prompt: "late?"})
		assert.NoErr(t, err)
		oldFP := interactionCardFingerprint(it)

		entry := s.entry(jobID)
		assert.NotNil(t, entry)
		entry.mu.Lock()
		origStatus := entry.result.Status
		rec := findInteraction(entry.interactions, it.ID)
		rec.data.Status = InteractionCancelled
		rec.data.AnsweredBy = "hook:deny-rule"
		entry.result.Status = StatusDone
		entry.mu.Unlock()
		defer func() {
			entry.mu.Lock()
			entry.result.Status = origStatus
			entry.mu.Unlock()
		}()

		cur, err := s.AnswerInteractionIf(jobID, it.ID, "yes", "human", oldFP)
		assert.True(t, errors.Is(err, jobstore.ErrStaleCard))
		assert.Eq(t, InteractionCancelled, cur.Status)
		assert.Eq(t, "hook:deny-rule", cur.AnsweredBy)

		// Matching fingerprint reaches terminal check and returns ErrJobTerminal.
		curFP := interactionCardFingerprint(cur)
		_, err = s.AnswerInteractionIf(jobID, it.ID, "yes", "human", curFP)
		assert.True(t, errors.Is(err, ErrJobTerminal))
	})

	t.Run("evicted job falls back to snapshot", func(t *testing.T) {
		t.Parallel()
		s := newTestService(t, t.TempDir())
		oldFP := jobstore.InteractionFingerprint(jobstore.InteractionRecord{Status: InteractionPending, CreatedAt: 100})
		assert.NoErr(t, s.meta.UpsertInteraction(jobstore.InteractionRecord{
			ID: "ev-1", JobID: "job-evicted", Type: InteractionTypeConfirmation, Prompt: "ok?",
			Status: InteractionAnswered, Answer: "yes", AnsweredBy: "hook:ev", CreatedAt: 100,
		}))

		cur, err := s.AnswerInteractionIf("job-evicted", "ev-1", "no", "human", oldFP)
		assert.True(t, errors.Is(err, jobstore.ErrStaleCard))
		assert.Eq(t, "ev-1", cur.ID)
		assert.Eq(t, InteractionAnswered, cur.Status)
		assert.Eq(t, "hook:ev", cur.AnsweredBy)
	})
}
