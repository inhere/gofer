package job

import (
	"errors"
	"log/slog"
	"time"

	"github.com/inhere/gofer/internal/runner"
)

var errSessionTransition = errors.New("invalid ACP session job transition")

func (s *Service) sessionReady(entry *jobEntry, id string) {
	entry.mu.Lock()
	entry.result.SessionID = id
	if entry.result.MaxSessionSec > 0 && entry.result.MaxSessionDeadlineAt == 0 {
		entry.result.MaxSessionDeadlineAt = s.nowFn().Add(time.Duration(entry.result.MaxSessionSec) * time.Second).Unix()
	}
	snap := entry.result
	_ = s.persist(snap)
	entry.mu.Unlock()
}

func (s *Service) configureResidentACP(entry *jobEntry, request *runner.ACPRequest, timeoutSec int) {
	request.SessionCommands = entry.sessionCommands
	request.TurnTimeoutSec = timeoutSec
	request.IdleTimeoutSec = entry.result.IdleTimeoutSec
	request.MaxSessionSec = entry.result.MaxSessionSec
	request.IdleDeadlineAt = entry.result.IdleDeadlineAt
	request.MaxSessionDeadlineAt = entry.result.MaxSessionDeadlineAt
	request.InitialTurnNo = entry.result.TurnNo
	request.OnImageCapability = func(ok bool) {
		entry.mu.Lock()
		entry.result.SessionImages = ok
		entry.mu.Unlock() // persisted with the OnSessionReady snapshot that follows
	}
	request.OnLoadCapability = func(ok bool) {
		entry.mu.Lock()
		entry.result.SessionLoadable = ok
		entry.mu.Unlock()
	}
	request.OnSessionReady = func(id string) { s.sessionReady(entry, id) }
	request.OnTurnStart = func() error {
		// R8: a session that gave its directory lock back takes it again BEFORE the turn
		// begins (queued, cancellable, no entry.mu held); the job stays awaiting_input
		// until it has the lock.
		if hold := entry.dirHold.Load(); hold != nil {
			if err := hold.reacquire(); err != nil {
				var unsent *runner.TurnNotStartedError
				if errors.As(err, &unsent) {
					// Nothing was sent: the input slot is free again for a new message.
					entry.mu.Lock()
					entry.sessionCommandPending = false
					entry.mu.Unlock()
					s.scheduleSessionReply(entry)
				}
				return err
			}
		}
		if err := s.beginSessionTurn(entry); err != nil {
			return err
		}
		s.resumeStall(entry)
		return nil
	}
	request.OnTurnEnd = func(reason string) error { return s.endSessionTurn(entry, reason) }
	request.OnTurnNeedsReply = func(needs bool) {
		entry.mu.Lock()
		entry.turnNeedsReply = needs
		entry.mu.Unlock()
	}
	request.OnAwaitInput = func() error {
		// The lock goes back BEFORE the session reads as awaiting_input: whoever sees that
		// status (a person, a test, a dispatcher) may submit a same-directory job at once,
		// and it must not queue behind a turn that is already over.
		if hold := entry.dirHold.Load(); hold != nil {
			hold.yield()
		}
		if err := s.awaitSessionInput(entry); err != nil {
			return err
		}
		s.pauseStall(entry)
		return nil
	}
	request.TurnNote = func(prompt string) string {
		note := s.needsReplyConvention(entry)
		if hold := entry.dirHold.Load(); hold != nil {
			note += hold.takeNote()
		}
		// A turn gofer itself opened with a stage line (the remind level's "continue" turn) gets
		// no second one: the session would read two lines about the same step.
		if carriesStageLine(prompt) {
			return note + s.teamNoteOf(entry)
		}
		return note + s.teamNoteOf(entry) + s.stageNoteOf(entry)
	}
}

// beginSessionTurn records the first or a later prompt turn before ACP receives it.
func (s *Service) beginSessionTurn(entry *jobEntry) error {
	entry.mu.Lock()
	if !entry.result.Session || (entry.result.Status != StatusRunning && entry.result.Status != StatusAwaitingInput) ||
		(entry.result.Status == StatusRunning && entry.result.TurnNo != 0) {
		entry.mu.Unlock()
		return errSessionTransition
	}
	entry.result.Status = StatusRunning
	entry.sessionCommandPending = false
	entry.result.IdleDeadlineAt = 0
	entry.awaitNeedsReply = false
	entry.result.TurnNo++
	snap := entry.result
	if err := s.persist(snap); err != nil {
		entry.mu.Unlock()
		return err
	}
	entry.mu.Unlock()
	s.extendSessionCredential(snap)
	s.recordEvent(snap.ID, EventJobTurnStarted, map[string]any{"turn_no": snap.TurnNo})
	return nil
}

// extendSessionCredential keeps a resident job's credential usable for another turn
// without rotating the secret its live agent process already holds. It is the HUB's
// half: a local turn start reaches it directly, and a worker's turn is reported back to
// applyRemoteSessionState, which calls it too — the worker renews what it holds, the
// hub's row would otherwise expire on its own.
func (s *Service) extendSessionCredential(snap JobResult) {
	expires := s.nowFn().Unix() + int64(snap.TimeoutSec) + int64(snap.IdleTimeoutSec) + int64(jobTokenFallbackGrace.Seconds())
	if err := s.meta.ExtendJobTokenExpiry(snap.ID, expires); err != nil {
		slog.Warn("extend ACP session credential", "job_id", snap.ID, "err", err)
	}
}

// endSessionTurn closes one prompt without making the job terminal.
func (s *Service) endSessionTurn(entry *jobEntry, stopReason string) error {
	entry.mu.Lock()
	if !entry.result.Session || entry.result.Status != StatusRunning || entry.result.TurnNo < 1 {
		entry.mu.Unlock()
		return errSessionTransition
	}
	entry.result.StopReason = stopReason
	snap := entry.result
	if err := s.persist(snap); err != nil {
		entry.mu.Unlock()
		return err
	}
	entry.mu.Unlock()
	s.recordEvent(snap.ID, EventJobTurnEnded, map[string]any{"turn_no": snap.TurnNo, "stop_reason": stopReason})
	// The resident session's turn boundary, for the log file: a hung or slow turn shows
	// as ended-without-a-following job.awaiting_input instead of as silence.
	slog.Info("job.turn_ended", "event", "job.turn_ended", "job_id", snap.ID,
		"turn_no", snap.TurnNo, "stop_reason", stopReason)
	return nil
}

// awaitSessionInput starts the idle clock after a completed turn or empty start.
func (s *Service) awaitSessionInput(entry *jobEntry) error {
	entry.mu.Lock()
	if !entry.result.Session || entry.result.Status != StatusRunning {
		entry.mu.Unlock()
		return errSessionTransition
	}
	entry.result.Status = StatusAwaitingInput
	if entry.result.IdleTimeoutSec > 0 && entry.result.IdleDeadlineAt == 0 {
		entry.result.IdleDeadlineAt = s.nowFn().Add(time.Duration(entry.result.IdleTimeoutSec) * time.Second).Unix()
	}
	snap := entry.result
	if err := s.persist(snap); err != nil {
		entry.mu.Unlock()
		return err
	}
	needsReply := entry.turnNeedsReply
	entry.turnNeedsReply = false
	entry.awaitNeedsReply = needsReply
	entry.mu.Unlock()
	s.scheduleSessionReply(entry)
	s.recordEvent(snap.ID, EventJobAwaitingInput, awaitingInputDetail(snap, needsReply))
	slog.Info("job.awaiting_input", "event", "job.awaiting_input", "job_id", snap.ID,
		"turn_no", snap.TurnNo, "idle_deadline_at", snap.IdleDeadlineAt)
	// A child receipt that had to wait for this turn is delivered now (and the batch
	// the session just worked through is confirmed). Cheap for a parent with none.
	s.onParentAwaitingInput(snap.ID)
	s.teamTurnEnded(snap.ID)
	return nil
}
