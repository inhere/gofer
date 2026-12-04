package httpapi

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/inhere/gofer/internal/agent"
	"github.com/inhere/gofer/internal/castrec"
	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/job"
	"github.com/inhere/gofer/internal/job/workflow"
	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/jobstore/jobstoretest"
	"github.com/inhere/gofer/internal/project"
	"github.com/inhere/gofer/internal/ptyrelay"
	"github.com/inhere/gofer/internal/runner"
	localrunner "github.com/inhere/gofer/internal/runner/local"
	"github.com/inhere/gofer/internal/testutil/wait"
)

type localObserverFakeSource struct {
	outCh chan []byte

	mu       sync.Mutex
	closed   bool
	leftover []byte
}

func newLocalObserverFakeSource() *localObserverFakeSource {
	return &localObserverFakeSource{outCh: make(chan []byte, 16)}
}

func (f *localObserverFakeSource) Emit(b []byte) { f.outCh <- b }
func (f *localObserverFakeSource) EOF()          { close(f.outCh) }

func (f *localObserverFakeSource) Read(p []byte) (int, error) {
	if len(f.leftover) > 0 {
		n := copy(p, f.leftover)
		f.leftover = f.leftover[n:]
		return n, nil
	}
	chunk, ok := <-f.outCh
	if !ok {
		return 0, io.EOF
	}
	n := copy(p, chunk)
	if n < len(chunk) {
		f.leftover = append([]byte(nil), chunk[n:]...)
	}
	return n, nil
}

func (f *localObserverFakeSource) Write(p []byte) (int, error) { return len(p), nil }
func (f *localObserverFakeSource) Resize(int, int) error       { return nil }
func (f *localObserverFakeSource) Close() error {
	f.mu.Lock()
	f.closed = true
	f.mu.Unlock()
	return nil
}

// startTestLocalPtyRelay starts the relay the way OnSessionStart does — as the job
// service's tracked background work — and returns the stop that stands in for the
// pty session ending (what sess.Done() signals in production). The cleanup it
// registers now runs before every TempDir the test made earlier (the job's result
// dir with the transcript): it stops the relay and drains the service, so the
// relay's last writes (transcript seal, closed pty_sessions row) never outlive the
// test.
func startTestLocalPtyRelay(t *testing.T, s *Server, jobID string, src ptyrelay.PtySource) (stop func()) {
	t.Helper()
	done := make(chan struct{})
	stop = sync.OnceFunc(func() { close(done) })
	s.startLocalPtyRelay(jobID, src, done)
	t.Cleanup(func() {
		stop()
		drainJobs(t, s.jobs)
	})
	return stop
}

// slowClosedPtyStore delays the relay's final write (the closed pty_sessions row)
// and records that it landed.
type slowClosedPtyStore struct {
	PtySessionStore
	closedWritten atomic.Bool
}

func (st *slowClosedPtyStore) UpsertPtySession(rec jobstore.PtySessionRecord) error {
	if rec.State != "closed" {
		return st.PtySessionStore.UpsertPtySession(rec)
	}
	time.Sleep(300 * time.Millisecond)
	err := st.PtySessionStore.UpsertPtySession(rec)
	st.closedWritten.Store(true)
	return err
}

// A local pty relay outlives its job's execute: after the child exits it still
// writes the closed pty_sessions row. job.Service.Shutdown / Drain must wait for it,
// or serve closes the store under it (the row stays "open") and a test's TempDir is
// still held on Windows (TestPtyTranscriptWrittenForLocalAndWorkerPty/local, r7am).
func TestJobDrainWaitsForLocalPtyRelay(t *testing.T) {
	t.Parallel()
	s := newPtyCaptureServer(t)
	st := &slowClosedPtyStore{PtySessionStore: s.jobs.Meta()}
	s.SetPtySessionStore(st)
	upsertPtyJob(t, s, "job-relay-drain", "exec")

	src := newLocalObserverFakeSource()
	done := make(chan struct{})
	s.startLocalPtyRelay("job-relay-drain", src, done)
	waitForPtyRelay(t, s.ptyRelays, "job-relay-drain", ptyrelay.RelayOpen)
	src.EOF()
	close(done)

	ctx, cancel := context.WithTimeout(context.Background(), wait.Timeout(t, drainBudget))
	defer cancel()
	if err := s.jobs.Drain(ctx); err != nil {
		t.Fatalf("drain: %v", err)
	}
	if !st.closedWritten.Load() {
		t.Fatal("Drain returned while the local pty relay was still writing its closed pty_sessions row")
	}
}

func TestLocalPtyObserverOpensAttachableRelayAndSessionRow(t *testing.T) {
	t.Parallel()
	s := newTestServerCfg(t, config.ServerConfig{
		Callers: []config.CallerConfig{{ID: "alice", Token: "tok-alice", CanAttach: true}},
	})
	s.SetPtyRelay(ptyrelay.NewNonceStore(), ptyrelay.NewRegistry())
	s.SetPtySessionStore(s.jobs.Meta())

	now := time.Now().Unix()
	requestJSON := `{"project_key":"self","agent":"exec","runner":"local","interactive":true,"cols":132,"rows":43}`
	if err := s.jobs.Meta().UpsertJob(jobstore.JobRecord{
		ID: "job-local", ProjectKey: "self", Agent: "exec", Runner: "local",
		Interactive: true, Status: "running", Cwd: ".", ResultDir: t.TempDir(),
		RequestJSON: requestJSON, StartedAt: now, UpdatedAt: now, CallerID: "alice",
	}); err != nil {
		t.Fatalf("upsert local job: %v", err)
	}

	src := newLocalObserverFakeSource()
	stop := startTestLocalPtyRelay(t, s, "job-local", src)

	entry := waitForPtyRelay(t, s.ptyRelays, "job-local", ptyrelay.RelayOpen)
	if got := entry.Binding.PtySessionID; got != "local-job-local" {
		t.Fatalf("pty session id = %q, want local-job-local", got)
	}
	if entry.Binding.Cols != 132 || entry.Binding.Rows != 43 {
		t.Fatalf("binding size = %dx%d, want 132x43", entry.Binding.Cols, entry.Binding.Rows)
	}
	if got := getJobDetailMap(t, s, "job-local", "tok-alice")["can_attach"]; got != true {
		t.Fatalf("can_attach=%v, want true", got)
	}
	open := waitPtySession(t, s.jobs.Meta(), "job-local", "open")
	if open.Owner != "alice" || open.Cols != 132 || open.Rows != 43 {
		t.Fatalf("open row = %+v, want owner alice size 132x43", open)
	}

	src.Emit([]byte("local-output"))
	waitRecordedLen(t, entry.Relay, len("local-output"))
	src.EOF()
	stop()

	closed := waitPtySession(t, s.jobs.Meta(), "job-local", "closed")
	if closed.BytesOut < int64(len("local-output")) {
		t.Fatalf("bytes_out=%d, want >= %d", closed.BytesOut, len("local-output"))
	}
	if _, ok := s.ptyRelays.Lookup("job-local"); ok {
		t.Fatalf("local relay still live after close")
	}
	resp, _ := postAttachTicket(t, s, "job-local", "tok-alice", "")
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("attach after local close status=%d, want 409", resp.StatusCode)
	}
}

func TestLocalPtyObserverRecordsWhenRequested(t *testing.T) {
	t.Parallel()
	s := newTestServerCfg(t, config.ServerConfig{
		Callers: []config.CallerConfig{{ID: "alice", Token: "tok-alice", CanAttach: true}},
	})
	s.SetPtyRelay(ptyrelay.NewNonceStore(), ptyrelay.NewRegistry())
	s.SetPtySessionStore(s.jobs.Meta())
	rec, err := castrec.New(config.CastConfig{Enabled: true}, nil)
	if err != nil {
		t.Fatalf("new recorder: %v", err)
	}
	s.SetCastRecorder(rec)

	now := time.Now().Unix()
	resultDir := t.TempDir()
	requestJSON := `{"project_key":"self","agent":"exec","runner":"local","interactive":true,"record_pty":true,"cols":100,"rows":30}`
	if err := s.jobs.Meta().UpsertJob(jobstore.JobRecord{
		ID: "job-local-rec", ProjectKey: "self", Agent: "exec", Runner: "local",
		Interactive: true, Status: "running", Cwd: ".", ResultDir: resultDir,
		RequestJSON: requestJSON, StartedAt: now, UpdatedAt: now, CallerID: "alice",
	}); err != nil {
		t.Fatalf("upsert local job: %v", err)
	}

	src := newLocalObserverFakeSource()
	stop := startTestLocalPtyRelay(t, s, "job-local-rec", src)
	waitForPtyRelay(t, s.ptyRelays, "job-local-rec", ptyrelay.RelayOpen)
	src.Emit([]byte("local-recorded-output"))
	src.EOF()
	stop()

	closed := waitPtySession(t, s.jobs.Meta(), "job-local-rec", "closed")
	if closed.RecordingURI == "" || closed.Encrypted != 2 {
		t.Fatalf("closed row = %+v, want recording_uri set encrypted=2", closed)
	}
	if _, err := os.Stat(filepath.Join(resultDir, "pty.cast")); err != nil {
		t.Fatalf("pty.cast stat: %v", err)
	}
}

func TestLocalPtyObserverCapturesSessionIDFromPtyOutput(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	cfg := &config.Config{
		Server:  config.ServerConfig{Callers: []config.CallerConfig{{ID: "alice", Token: "tok-alice", CanAttach: true}}},
		Storage: config.StorageConfig{Root: root},
		Projects: map[string]config.ProjectConfig{
			"self": {HostPath: root, AllowedAgents: []string{"codex"}, AllowedRunners: []string{"local"}},
		},
		Agents: map[string]config.AgentConfig{
			"codex": {Type: agent.TypeCLIAgent, Command: "codex", Args: []string{"{{prompt}}"}},
		},
	}
	projects := project.NewRegistry(cfg, "")
	agents := agent.NewRegistry(cfg)
	runners := map[string]runner.Runner{localrunner.Name: localrunner.New()}
	meta, err := jobstoretest.Open(t, filepath.Join(root, "gofer.db"))
	if err != nil {
		t.Fatalf("open jobstore: %v", err)
	}
	t.Cleanup(func() { _ = meta.Close() })
	jobs := drainOnCleanup(t, job.NewService(cfg, projects, agents, runners, meta, nil))
	eng := workflow.NewEngine(jobs)
	jobs.SetWorkflow(eng)
	s := New(&cfg.Server, "", false, jobs, eng, projects, agents, nil, nil, nil, nil)
	s.SetPtyRelay(ptyrelay.NewNonceStore(), ptyrelay.NewRegistry())
	s.SetPtySessionStore(meta)

	now := time.Now().Unix()
	if err := meta.UpsertJob(jobstore.JobRecord{
		ID: "job-codex-pty", ProjectKey: "self", Agent: "codex", Runner: "local",
		Interactive: true, Status: "running", Cwd: ".", ResultDir: t.TempDir(),
		RequestJSON: `{"project_key":"self","agent":"codex","runner":"local","interactive":true}`,
		StartedAt:   now, UpdatedAt: now, CallerID: "alice",
	}); err != nil {
		t.Fatalf("upsert local job: %v", err)
	}

	src := newLocalObserverFakeSource()
	stop := startTestLocalPtyRelay(t, s, "job-codex-pty", src)
	waitForPtyRelay(t, s.ptyRelays, "job-codex-pty", ptyrelay.RelayOpen)

	const sid = "abcd1234-aaaa-bbbb-cccc-001122334455"
	src.Emit([]byte("banner\nsession id: " + sid + "\nready\n"))
	waitForLocalObserver(t, 10*time.Second, func() bool {
		got, ok := s.jobs.Get("job-codex-pty")
		return ok && got.SessionID == sid
	})
	src.EOF()
	stop()
}

func waitForLocalObserver(t *testing.T, d time.Duration, cond func() bool) {
	t.Helper()
	wait.Until(t, d, "local pty observer condition", cond) // load-scaled (gofer-r7am)
}
