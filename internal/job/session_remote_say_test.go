package job

import (
	"context"
	"testing"
	"time"
)

// remoteSessionSender is a worker selector that also carries remote session
// commands, recording what was sent.
type remoteSessionSender struct{ sent []string }

func (r *remoteSessionSender) Candidates() []WorkerCandidate { return nil }
func (r *remoteSessionSender) Candidate(string) (WorkerCandidate, bool) {
	return WorkerCandidate{}, false
}
func (r *remoteSessionSender) SendSessionCommand(_, _, _, action, prompt string) error {
	r.sent = append(r.sent, action+":"+prompt)
	return nil
}
func (r *remoteSessionSender) IsWorkerOnline(string) bool { return true }

// TestRemoteSessionAcceptsSayEveryTurn: the host marked a remote say as pending
// and never cleared it, so a remote session took exactly one `say` and every later
// one failed with "session input already queued" (found by the v0.87 real-process
// smoke: turn 3 never ran). A worker report of a later turn consumes the pending
// command — whether the turn_started frame arrived or only the awaiting_input one.
func TestRemoteSessionAcceptsSayEveryTurn(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	sender := &remoteSessionSender{}
	s := newWorkerTestServiceSel(t, root, &stubWorkerRunner{}, nil, sender)
	result := JobResult{
		ID: "remote-session-say", ProjectKey: "self", Agent: "exec", Runner: "remote-w1",
		WorkerID: "w1", Session: true, Status: StatusAwaitingInput, TurnNo: 1,
		Cwd: ".", ResultDir: t.TempDir(),
	}
	if err := s.persist(result); err != nil {
		t.Fatal(err)
	}
	entry := &jobEntry{result: result, done: make(chan struct{})}
	s.mu.Lock()
	s.jobs[result.ID] = entry
	s.mu.Unlock()

	if err := s.SaySession(result.ID, "second"); err != nil {
		t.Fatalf("say turn 2: %v", err)
	}
	s.applyRemoteSessionState(entry, WorkerInflightJob{JobID: result.ID, SessionStatus: "turn_started", TurnNo: 2}, false)
	s.applyRemoteSessionState(entry, WorkerInflightJob{JobID: result.ID, SessionStatus: StatusAwaitingInput, TurnNo: 2}, false)
	if err := s.SaySession(result.ID, "third"); err != nil {
		t.Fatalf("say turn 3: %v", err)
	}
	// turn_started for turn 3 lost on the wire: the awaiting_input report alone
	// still proves the command was consumed.
	s.applyRemoteSessionState(entry, WorkerInflightJob{JobID: result.ID, SessionStatus: StatusAwaitingInput, TurnNo: 3}, false)
	if err := s.SaySession(result.ID, "fourth"); err != nil {
		t.Fatalf("say turn 4: %v", err)
	}
	// Until the worker reports a later turn, a second say is still refused.
	if err := s.SaySession(result.ID, "too-early"); err == nil {
		t.Fatal("second say before the worker consumed the first was accepted")
	}
	if len(sender.sent) != 3 {
		t.Fatalf("sent = %v, want three says", sender.sent)
	}
}

// TestShutdownResidentSessionsLeavesRemoteSessions: a graceful serve stop cancelled
// every resident session, remote ones included, so the cancel reached the worker
// and ended a session that lives there and should have been adopted after the
// restart (found by the v0.87 real-process smoke). Only local sessions — the ones
// whose agent process this server owns — are stopped.
func TestShutdownResidentSessionsLeavesRemoteSessions(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	s := newWorkerTestServiceSel(t, root, &stubWorkerRunner{}, nil, &remoteSessionSender{})
	cancelled := false
	remote := &jobEntry{
		result: JobResult{ID: "remote-keep", Runner: "remote-w1", WorkerID: "w1", Session: true, Status: StatusAwaitingInput, TurnNo: 1},
		done:   make(chan struct{}),
		cancel: func() { cancelled = true },
	}
	s.mu.Lock()
	s.jobs[remote.result.ID] = remote
	s.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := s.ShutdownResidentSessions(ctx); err != nil {
		t.Fatalf("shutdown waited on a remote session: %v", err)
	}
	if cancelled || remote.sessionEnding || remote.shutdownRequested {
		t.Fatalf("remote session touched by serve shutdown: cancelled=%v ending=%v shutdown=%v", cancelled, remote.sessionEnding, remote.shutdownRequested)
	}
}

// TestRemoteSessionStatusCarriesSessionID: the host learned a remote session's id
// only from the final Result frame, so a session whose worker restarted failed
// with a "use gofer job resume" hint that resume then refused ("no captured
// session_id"). The worker's session status report now carries it.
func TestRemoteSessionStatusCarriesSessionID(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	s := newWorkerTestServiceSel(t, root, &stubWorkerRunner{}, nil, &remoteSessionSender{})
	entry := &jobEntry{
		result: JobResult{ID: "remote-sid", Runner: "remote-w1", WorkerID: "w1", Session: true, Status: StatusRunning, TurnNo: 1, ResultDir: t.TempDir()},
		done:   make(chan struct{}),
	}
	s.mu.Lock()
	s.jobs[entry.result.ID] = entry
	s.mu.Unlock()
	s.applyRemoteSessionState(entry, WorkerInflightJob{JobID: "remote-sid", SessionStatus: StatusAwaitingInput, TurnNo: 1, SessionID: "acp-sess-1"}, false)
	got, ok := s.Get("remote-sid")
	if !ok || got.SessionID != "acp-sess-1" {
		t.Fatalf("session id = %q (ok=%v), want acp-sess-1", got.SessionID, ok)
	}
	rec, ok, err := s.Meta().GetJob("remote-sid")
	if err != nil || !ok || rec.SessionID != "acp-sess-1" {
		t.Fatalf("persisted session id = %+v ok=%v err=%v", rec.SessionID, ok, err)
	}
}

// TestUpgradeIdleSessionIDsKeepsRemoteSessions: an idle worker session blocked a
// managed server upgrade until its drain deadline expired, although the worker
// keeps the ACP process across the server restart and the row is adopted when the
// same worker process reconnects. Idle remote sessions with a recorded worker
// instance are now left out of the drain; busy ones and rows that could never be
// adopted still count.
func TestUpgradeIdleSessionIDsKeepsRemoteSessions(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	s := newWorkerTestServiceSel(t, root, &stubWorkerRunner{}, nil, &remoteSessionSender{})
	add := func(id, status, instance string, pending bool) {
		t.Helper()
		result := JobResult{
			ID: id, ProjectKey: "self", Agent: "exec", Runner: "remote-w1", WorkerID: "w1",
			WorkerInstanceID: instance, Session: true, Status: status, TurnNo: 1,
			Cwd: ".", ResultDir: t.TempDir(),
		}
		if err := s.persist(result); err != nil {
			t.Fatal(err)
		}
		s.mu.Lock()
		s.jobs[id] = &jobEntry{result: result, done: make(chan struct{}), sessionCommandPending: pending}
		s.mu.Unlock()
	}
	add("remote-idle", StatusAwaitingInput, "inst-1", false)
	add("remote-say-queued", StatusAwaitingInput, "inst-1", true)
	add("remote-no-instance", StatusAwaitingInput, "", false)
	add("remote-busy", StatusRunning, "inst-1", false)

	if _, err := s.UpgradeIdleSessionIDs(); err == nil {
		t.Fatal("census ran with admission open")
	}
	if err := s.CloseUpgradeAdmission(context.Background(), "upgrade-1"); err != nil {
		t.Fatal(err)
	}
	ids, err := s.UpgradeIdleSessionIDs()
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 1 || ids[0] != "remote-idle" {
		t.Fatalf("idle sessions = %v, want [remote-idle]", ids)
	}
}
