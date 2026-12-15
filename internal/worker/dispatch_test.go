package worker

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/job"
	ptyrunner "github.com/inhere/gofer/internal/runner/pty"
	"github.com/inhere/gofer/internal/testutil/testcmd"
	"github.com/inhere/gofer/internal/testutil/wait"
	"github.com/inhere/gofer/internal/wsproto"
)

func TestDispatchInjectsHTTPServerAddr(t *testing.T) {
	for _, tc := range []struct{ name, ws, want string }{
		{"ws", "ws://worker.example:8765/v1/workers/connect", "http://worker.example:8765"},
		{"wss", "wss://worker.example:8765/v1/workers/connect", "https://worker.example:8765"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u, err := url.Parse(tc.ws)
			if err != nil {
				t.Fatal(err)
			}
			got := workerServerAddr(u)
			if got != tc.want {
				t.Fatalf("workerServerAddr(%q)=%q, want %q", tc.ws, got, tc.want)
			}
		})
	}
}

// stubJobs is a fake worker.Jobs for unit-testing handleDispatch without a real
// job.Service: it returns a configurable Submit result/error and a terminal Wait.
type stubJobs struct {
	submitErr  error
	submitID   string
	submitDir  string
	waitResult job.JobResult
	waitOK     bool
	getResult  job.JobResult
	getOK      bool
	gotProject string
	gotRunner  string
	// gotInteractive/gotCols/gotRows capture the T5 interactive projection so a test
	// can assert the worker forwards Interactive+window to its own job.Service.
	gotInteractive bool
	gotCols        int
	gotRows        int
	submitCalls    int
	// gotEnv / gotNoRules capture the CFG-16 projection: the worker id the job's env
	// carries and the caller's --no-rules.
	gotEnv     map[string]string
	gotNoRules bool
	// gotPermissionTier captures the dispatch's permission tier as the worker's local Submit saw it.
	gotPermissionTier string
	// gotCredentialJobID / gotJobToken capture the credential projection: whose job the credential belongs to.
	gotCredentialJobID string
	gotJobToken        string
	// gotKeepDirLock captures the request's keep_dir_lock (R8).
	gotKeepDirLock bool
	// gotHosted captures the request's hosted flag (protocol v32).
	gotHosted bool
	// gotAllowDetach captures the request's allow_detach flag (protocol v34).
	gotAllowDetach bool
	// gotRulesPending / gotRulesBase / gotRulesMaxBytes capture the v35 executor-local
	// rules projection (dispatch → job.Service.Submit).
	gotRulesPending  bool
	gotRulesBase     []job.RuleRef
	gotRulesMaxBytes int

	// interactions returned by GetInteractions (drives the worker→hub open bridge).
	interactions []job.Interaction
	// recorded inbound cancel/answer the worker delivers to the local job.
	cancelledID    string
	answeredJob    string
	answeredIID    string
	answeredAnswer string

	mu sync.Mutex
}

func (s *stubJobs) Submit(req job.JobRequest) (job.JobResult, error) {
	s.mu.Lock()
	s.submitCalls++
	s.gotProject = req.ProjectKey
	s.gotRunner = req.Runner
	s.gotInteractive = req.Interactive
	s.gotCols, s.gotRows = req.Cols, req.Rows
	s.gotEnv, s.gotNoRules = req.Env, req.NoRules
	s.gotPermissionTier = req.PermissionTier
	s.gotCredentialJobID, s.gotJobToken = req.CredentialJobID, req.JobToken
	s.gotKeepDirLock = req.KeepDirLock
	s.gotHosted = req.Hosted
	s.gotAllowDetach = req.AllowDetach
	s.gotRulesPending = req.RulesProjectPending
	s.gotRulesBase = req.RulesBase
	s.gotRulesMaxBytes = req.RulesMaxBytes
	s.mu.Unlock()
	if s.submitErr != nil {
		return job.JobResult{}, s.submitErr
	}
	return job.JobResult{ID: s.submitID, ResultDir: s.submitDir, Status: job.StatusRunning}, nil
}
func (s *stubJobs) Get(string) (job.JobResult, bool)  { return s.getResult, s.getOK }
func (s *stubJobs) Wait(string) (job.JobResult, bool) { return s.waitResult, s.waitOK }

func (s *stubJobs) Cancel(id string) error {
	s.mu.Lock()
	s.cancelledID = id
	s.mu.Unlock()
	return nil
}

func (s *stubJobs) SetXferBridge(job.XferBridge) {}

func (s *stubJobs) GetInteractions(string) ([]job.Interaction, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]job.Interaction(nil), s.interactions...), nil
}

func (s *stubJobs) AnswerInteraction(jobID, iid, answer string) (job.Interaction, error) {
	s.mu.Lock()
	s.answeredJob, s.answeredIID, s.answeredAnswer = jobID, iid, answer
	s.mu.Unlock()
	return job.Interaction{ID: iid, Status: job.InteractionAnswered, Answer: answer}, nil
}

// SetEventObserver accepts (and ignores) the SUP-01 G mirror hook: the stub raises no
// events of its own, and the client's installation is covered by the real-service
// e2e tests.
func (s *stubJobs) SetEventObserver(job.JobEventObserver) {}

// Config is unused by the dispatch unit tests (nothing there resolves host paths).
func (s *stubJobs) Config() *config.Config { return nil }

func (s *stubJobs) cancelled() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cancelledID
}

func (s *stubJobs) answered() (string, string, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.answeredJob, s.answeredIID, s.answeredAnswer
}

// connectClientToFakeHub stands up a minimal hub that only accepts the WS, reads
// the register, replies registered{accepted}, and returns the server-side conn
// so the test can read the frames the worker pushes. The worker.Client is wired
// to the given stubJobs.
func connectClientToFakeHub(t *testing.T, jobs Jobs) (*Client, chan wsproto.Envelope) {
	t.Helper()
	frames := make(chan wsproto.Envelope, 16)
	// Use a stdlib handler (not rux) for this client-only dispatch test — the
	// worker dials a plain WS endpoint here. (Real upgrades through rux's
	// responseWriter are covered by wshub's spike + the worker e2e; rux v2.0.2
	// flushes the 101 on Hijack natively, so no adapter is involved.)
	h := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		conn, err := websocket.Accept(w, req, &websocket.AcceptOptions{InsecureSkipVerify: true, CompressionMode: websocket.CompressionDisabled})
		if err != nil {
			return
		}
		ctx := req.Context()
		var reg wsproto.Envelope
		if err := wsjson.Read(ctx, conn, &reg); err != nil {
			return
		}
		_ = wsjson.Write(ctx, conn, wsproto.Envelope{Type: wsproto.TypeRegistered, Payload: mustRaw(wsproto.Registered{Accepted: true})})
		_ = wsjson.Write(ctx, conn, wsproto.Envelope{Type: wsproto.TypeDispatch, JobID: "d1", Payload: mustRaw(wsproto.Dispatch{
			JobID: "d1", ProjectKey: "alpha", Agent: "exec", Runner: "local", Cmd: []string{"echo", "hi"},
			NoRules: true, // CFG-16: must reach the local JobRequest (stubJobs ignores it otherwise)
		})})
		for {
			var env wsproto.Envelope
			if err := wsjson.Read(ctx, conn, &env); err != nil {
				return
			}
			frames <- env
		}
	})
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/v1/workers/connect"
	cl := New(Config{WorkerID: "w1", URLs: []string{wsURL}, Token: "t"}, jobs)
	cl.pollInterval = 20 * time.Millisecond
	return cl, frames
}

func TestHandleDispatchSubmitsLocal(t *testing.T) {
	root := t.TempDir()
	jobs := &stubJobs{
		submitID:   "local-1",
		submitDir:  root + "/alpha/local-1",
		getResult:  job.JobResult{Status: job.StatusDone},
		getOK:      true,
		waitResult: job.JobResult{Status: job.StatusDone, ExitCode: 0},
		waitOK:     true,
	}
	client, frames := connectClientToFakeHub(t, jobs)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	StartClient(t, ctx, client)

	// The fake hub auto-dispatches d1; wait for the worker to push a result frame.
	res := waitForResult(t, frames, "d1")
	if res.Status != job.StatusDone || res.ExitCode != 0 {
		t.Fatalf("result = %+v, want done/0", res)
	}
	jobs.mu.Lock()
	gotRunner, gotProject := jobs.gotRunner, jobs.gotProject
	jobs.mu.Unlock()
	if gotRunner != builtinLocalRunner {
		t.Fatalf("submit runner = %q, want local", gotRunner)
	}
	if gotProject != "alpha" {
		t.Fatalf("submit project = %q, want alpha", gotProject)
	}
	// CFG-16: the job learns which worker runs it (GOFER_WORKER_ID, next to the hub
	// address) and the caller's --no-rules reaches the worker's own Submit.
	jobs.mu.Lock()
	gotEnv, gotNoRules := jobs.gotEnv, jobs.gotNoRules
	jobs.mu.Unlock()
	if gotEnv[job.EnvWorkerID] != "w1" || gotEnv[job.EnvServerAddr] == "" {
		t.Fatalf("submit env = %v, want %s=w1 and %s set", gotEnv, job.EnvWorkerID, job.EnvServerAddr)
	}
	if !gotNoRules {
		t.Fatal("submit NoRules = false, want the dispatch's no_rules carried")
	}
}

func TestWorkerMessengerDispatchUsesResidentProcess(t *testing.T) {
	t.Setenv("GOFER_TEST_STREAM_JSON", "1")
	t.Setenv("GOFER_TEST_STREAM_JSON_ENV", "GOFER_MESSENGER")
	jobs := &stubJobs{}
	cl, frames, sessionURL := dialLiveClient(t, jobs)
	// Resolve the helper (possibly building it) before the dispatch clock starts.
	command := testcmd.Cmd(t, "stream-json-env")
	ctx, cancel := context.WithTimeout(context.Background(), wait.Timeout(t, 5*time.Second))
	defer cancel()
	for _, id := range []string{"m1", "m2"} {
		cl.handleDispatch(ctx, sessionURL, wsproto.Dispatch{
			JobID: id, Runner: builtinLocalRunner,
			Messenger: &wsproto.MessengerDispatch{SessionName: "claude-main", Command: command, Cwd: ""},
		})
		res, resLog := waitForMessengerFrames(t, frames, id)
		if res.Status != job.StatusDone || res.ExitCode != 0 {
			t.Fatalf("messenger result %s = %+v, want done/0", id, res)
		}
		// The host judges a one-shot job on its receipt, so the resident dispatch reports
		// the canonical one — the child-env proof lives in internal/messenger, where the
		// raw result text is readable.
		if resLog != "sent" {
			t.Fatalf("messenger receipt %s = %q, want sent", id, resLog)
		}
	}
	jobs.mu.Lock()
	submits := jobs.submitID
	jobs.mu.Unlock()
	if submits != "" {
		t.Fatalf("resident messenger unexpectedly submitted local job %q", submits)
	}
}

// TestWorkerMessengerDispatchReportsFailedReceipt: a SendMessage tool failure is a
// result value on the resident path, so the worker still finishes done/0 and writes the
// canonical single-line failure receipt the host reads.
func TestWorkerMessengerDispatchReportsFailedReceipt(t *testing.T) {
	t.Setenv("GOFER_TEST_STREAM_JSON", "1")
	t.Setenv("GOFER_TEST_STREAM_JSON_FAIL", "Failed to send to uds:/tmp/cc-socks/1.sock: ENOENT")
	jobs := &stubJobs{}
	cl, frames, sessionURL := dialLiveClient(t, jobs)
	command := testcmd.Cmd(t, "stream-json-fake")
	ctx, cancel := context.WithTimeout(context.Background(), wait.Timeout(t, 5*time.Second))
	defer cancel()
	cl.handleDispatch(ctx, sessionURL, wsproto.Dispatch{
		JobID: "m-fail", Runner: builtinLocalRunner,
		Messenger: &wsproto.MessengerDispatch{SessionName: "claude-main", Command: command, Cwd: ""},
	})
	res, resLog := waitForMessengerFrames(t, frames, "m-fail")
	if res.Status != job.StatusDone || res.ExitCode != 0 {
		t.Fatalf("messenger result = %+v, want done/0 (a tool failure is not a process failure)", res)
	}
	if want := "send failed: Failed to send to uds:/tmp/cc-socks/1.sock: ENOENT"; resLog != want {
		t.Fatalf("messenger receipt = %q, want %q", resLog, want)
	}
}

func TestWorkerMessengerRespawnsAfterIdleExit(t *testing.T) {
	t.Setenv("GOFER_TEST_STREAM_JSON", "1")
	jobs := &stubJobs{}
	cl, frames, sessionURL := dialLiveClient(t, jobs)
	cl.residentMessenger.SetIdle(25 * time.Millisecond)
	// Resolve the helper (possibly building it) before the dispatch clock starts.
	command := testcmd.Cmd(t, "stream-json-fake")
	ctx, cancel := context.WithTimeout(context.Background(), wait.Timeout(t, 5*time.Second))
	defer cancel()
	for _, id := range []string{"m-idle-1", "m-idle-2"} {
		cl.handleDispatch(ctx, sessionURL, wsproto.Dispatch{
			JobID: id, Runner: builtinLocalRunner,
			Messenger: &wsproto.MessengerDispatch{SessionName: "claude-main", Command: command, Cwd: ""},
		})
		if _, _ = waitForMessengerFrames(t, frames, id); id == "m-idle-1" {
			time.Sleep(100 * time.Millisecond)
		}
	}
}

func waitForMessengerFrames(t *testing.T, frames chan wsproto.Envelope, jobID string) (wsproto.Result, string) {
	t.Helper()
	var result wsproto.Result
	var logText string
	gotResult, gotLog := false, false
	deadline := time.After(5 * time.Second)
	for !gotResult || !gotLog {
		select {
		case env := <-frames:
			if env.JobID != jobID {
				continue
			}
			if env.Type == wsproto.TypeLog {
				log, _ := wsproto.As[wsproto.Log](env)
				logText, gotLog = log.Text, true
			} else if env.Type == wsproto.TypeResult {
				result, _ = wsproto.As[wsproto.Result](env)
				gotResult = true
			}
		case <-deadline:
			t.Fatal("did not receive messenger result and log frames")
		}
	}
	return result, logText
}

func TestHandleDispatchValidateFail(t *testing.T) {
	// Submit fails (worker's local config rejects the agent): the worker must push
	// result{failed} and NOT proceed to Wait.
	jobs := &stubJobs{submitErr: errors.New("agent not allowed")}
	client, frames := connectClientToFakeHub(t, jobs)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	StartClient(t, ctx, client)

	res := waitForResult(t, frames, "d1")
	if res.Status != job.StatusFailed {
		t.Fatalf("result status = %q, want failed", res.Status)
	}
	if res.Error == "" {
		t.Fatal("expected an error message on the failed result")
	}
}

// TestHandleDispatchRejectedProject is the gofer-l1kn worker-side fallback: a dispatch for
// a project the applied policy REJECTED must fail with that reason instead of reaching the
// local Submit, where a same-named injected project (a POLICY worker's built-in `default`)
// would answer it and report a misleading agent/allowlist error. A hub that knows the
// rejection refuses at submit time; this covers one that does not.
func TestHandleDispatchRejectedProject(t *testing.T) {
	jobs := &stubJobs{}
	client, frames := connectClientToFakeHub(t, jobs)
	client.storeRejected([]wsproto.AppliedRejection{{Key: "alpha", Reason: "path_outside_roots"}})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	StartClient(t, ctx, client)

	res := waitForResult(t, frames, "d1")
	if res.Status != job.StatusFailed {
		t.Fatalf("result status = %q, want failed", res.Status)
	}
	for _, want := range []string{"alpha", "path_outside_roots"} {
		if !strings.Contains(res.Error, want) {
			t.Fatalf("refusal must name %q, got %q", want, res.Error)
		}
	}
	jobs.mu.Lock()
	calls := jobs.submitCalls
	jobs.mu.Unlock()
	if calls != 0 {
		t.Fatalf("a rejected project must not reach the local Submit, submitCalls=%d", calls)
	}
}

func TestRegisterRejected(t *testing.T) {
	// A hub that rejects the register → runSession returns the rejection error.
	// (Run, the reconnect supervisor, would back off and RETRY a rejection — the
	// config may be fixed — and only returns on ctx cancel; §5.2. So the rejection
	// semantics are asserted at the session granularity.)
	h := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		conn, err := websocket.Accept(w, req, &websocket.AcceptOptions{InsecureSkipVerify: true, CompressionMode: websocket.CompressionDisabled})
		if err != nil {
			return
		}
		ctx := req.Context()
		var reg wsproto.Envelope
		_ = wsjson.Read(ctx, conn, &reg)
		_ = wsjson.Write(ctx, conn, wsproto.Envelope{Type: wsproto.TypeRegistered, Payload: mustRaw(wsproto.Registered{Accepted: false, Reason: "nope"})})
		// Close like the real hub does after a binding rejection, so the client's
		// graceful close handshake completes promptly (no 5s close-handshake wait).
		_ = conn.Close(websocket.StatusPolicyViolation, "binding")
	})
	srv := httptest.NewServer(h)
	defer srv.Close()
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/v1/workers/connect"
	cl := New(Config{WorkerID: "w1", URLs: []string{wsURL}, Token: "t"}, &stubJobs{})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	registered, err := cl.runSession(ctx, wsURL)
	if registered {
		t.Fatal("a rejected register must not report registered=true")
	}
	if err == nil || !strings.Contains(err.Error(), "register rejected") {
		t.Fatalf("expected register rejected error, got %v", err)
	}
}

// TestOutcomeFrameSessionID proves the worker's outcomeFrame copies the local
// terminal JobResult.SessionID (P1 已捕获/注入) into the回传 wsproto.Outcome.SessionID
// (P3), and that a session_id alone is enough to send the frame (旧逻辑只看产出字段)。
func TestOutcomeFrameSessionID(t *testing.T) {
	// 仅有 session_id（无 rendered/result/diff/artifacts）也要回传。
	o, send := outcomeFrame("j1", job.JobResult{SessionID: "sess-xyz"})
	if !send {
		t.Fatalf("a session_id-only outcome must still be sent")
	}
	if o.SessionID != "sess-xyz" || o.JobID != "j1" {
		t.Fatalf("outcomeFrame lost session_id/job_id: %+v", o)
	}

	// 完全空 → 不发帧（回归红线：旧 worker 行为不变）。
	if _, send := outcomeFrame("j2", job.JobResult{}); send {
		t.Fatalf("an empty JobResult must not produce a frame")
	}
}

// dialLiveClient stands up a bare ws server that captures every frame the worker
// writes, dials it, and wires cl.conn directly so a test can call handleDispatch
// in isolation (no Run/recvLoop). It returns the client, the captured-frames chan,
// and the hub session URL (ending /v1/workers/connect, so an interactive dispatch
// derives its pty-connect URL from it).
func dialLiveClient(t *testing.T, jobs Jobs) (*Client, chan wsproto.Envelope, string) {
	t.Helper()
	frames := make(chan wsproto.Envelope, 32)
	h := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		conn, err := websocket.Accept(w, req, &websocket.AcceptOptions{InsecureSkipVerify: true, CompressionMode: websocket.CompressionDisabled})
		if err != nil {
			return
		}
		for {
			var env wsproto.Envelope
			if rerr := wsjson.Read(req.Context(), conn, &env); rerr != nil {
				return
			}
			frames <- env
		}
	})
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/v1/workers/connect"
	cl := New(Config{WorkerID: "w1", URLs: []string{wsURL}, Token: "t"}, jobs)
	cl.pollInterval = 10 * time.Millisecond
	conn, _, err := websocket.Dial(context.Background(), wsURL, nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	cl.conn = conn
	t.Cleanup(func() { _ = conn.Close(websocket.StatusNormalClosure, "test done") })
	return cl, frames, wsURL
}

// TestHandleDispatchInteractiveFailFast (T5, D-P2-4): an interactive dispatch with
// no relay credentials can never attach; the worker must report failed WITHOUT
// submitting a bare pty job.
func TestHandleDispatchInteractiveFailFast(t *testing.T) {
	jobs := &stubJobs{submitID: "local-1"}
	cl, frames, url := dialLiveClient(t, jobs)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	cl.handleDispatch(ctx, url, wsproto.Dispatch{JobID: "d1", Interactive: true}) // no nonce/pty_session_id

	res := waitForResult(t, frames, "d1")
	if res.Status != job.StatusFailed {
		t.Fatalf("result status = %q, want failed", res.Status)
	}
	if !strings.Contains(res.Error, "missing relay credentials") {
		t.Fatalf("result error = %q, want to mention missing relay credentials", res.Error)
	}
	jobs.mu.Lock()
	calls := jobs.submitCalls
	jobs.mu.Unlock()
	if calls != 0 {
		t.Fatalf("Submit called %d times on fail-fast, want 0", calls)
	}
}

// TestHandleDispatchInteractiveProjection (T5): a credentialed interactive dispatch
// projects Interactive/Cols/Rows onto the worker's local Submit (so its job.Service
// picks the pty runner). No session is delivered here, so waitSession returns nil
// and no pump is started — the assertion is purely the Submit projection.
func TestHandleDispatchInteractiveProjection(t *testing.T) {
	jobs := &stubJobs{
		submitID:   "local-1",
		waitResult: job.JobResult{Status: job.StatusDone, ExitCode: 0},
		waitOK:     true,
	}
	cl, frames, url := dialLiveClient(t, jobs)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	cl.handleDispatch(ctx, url, wsproto.Dispatch{
		JobID: "d1", Interactive: true, Cols: 120, Rows: 40,
		RelayNonce: "nonce-1", PtySessionID: "psid-1",
	})

	res := waitForResult(t, frames, "d1")
	if res.Status != job.StatusDone {
		t.Fatalf("result status = %q, want done", res.Status)
	}
	jobs.mu.Lock()
	gotI, gotC, gotR := jobs.gotInteractive, jobs.gotCols, jobs.gotRows
	jobs.mu.Unlock()
	if !gotI || gotC != 120 || gotR != 40 {
		t.Fatalf("Submit projection = interactive:%v cols:%d rows:%d, want true/120/40", gotI, gotC, gotR)
	}
}

// TestHandleDispatchCarriesPermissionTier: the hub's permission tier reaches the worker's own
// local Submit, where effectiveApproval tightens the worker's approval gate with it.
func TestHandleDispatchCarriesPermissionTier(t *testing.T) {
	jobs := &stubJobs{
		submitID:   "local-1",
		waitResult: job.JobResult{Status: job.StatusDone, ExitCode: 0},
		waitOK:     true,
	}
	cl, frames, url := dialLiveClient(t, jobs)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	cl.handleDispatch(ctx, url, wsproto.Dispatch{JobID: "d1", PermissionTier: "strict"})
	waitForResult(t, frames, "d1")
	jobs.mu.Lock()
	got := jobs.gotPermissionTier
	jobs.mu.Unlock()
	if got != "strict" {
		t.Fatalf("local Submit permission tier = %q, want strict", got)
	}
}

// TestHandleDispatchNamesTheHubJobAsCredentialJob: the credential on a dispatch is the HUB
// job's, so the worker's local Submit is told that job id (it becomes GOFER_JOB_ID and the
// gofer MCP's job id); the local job has its own, different id.
func TestHandleDispatchNamesTheHubJobAsCredentialJob(t *testing.T) {
	jobs := &stubJobs{
		submitID:   "local-9",
		waitResult: job.JobResult{Status: job.StatusDone, ExitCode: 0},
		waitOK:     true,
	}
	cl, frames, url := dialLiveClient(t, jobs)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	cl.handleDispatch(ctx, url, wsproto.Dispatch{JobID: "hub-job-1", JobToken: "gjt_hub-job-1_tok"})
	waitForResult(t, frames, "hub-job-1")
	jobs.mu.Lock()
	id, tok := jobs.gotCredentialJobID, jobs.gotJobToken
	jobs.mu.Unlock()
	if id != "hub-job-1" || tok != "gjt_hub-job-1_tok" {
		t.Fatalf("local Submit credential = job %q token %q, want the hub job hub-job-1 and its token", id, tok)
	}
	if id == jobs.submitID {
		t.Fatal("the credential job id must not be the local job id")
	}
}

// TestHandleDispatchPendingCancel (T5, D-P2-9): a cancel that arrived before the
// mapping existed is consumed after putJobMapping and cancels the fresh local job
// (covers a non-interactive dispatch).
func TestHandleDispatchPendingCancel(t *testing.T) {
	jobs := &stubJobs{
		submitID:   "local-1",
		waitResult: job.JobResult{Status: job.StatusCancelled, ExitCode: -1},
		waitOK:     true,
	}
	cl, frames, url := dialLiveClient(t, jobs)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	cl.recordPendingCancel("d1") // cancel raced ahead of the mapping
	cl.handleDispatch(ctx, url, wsproto.Dispatch{JobID: "d1", ProjectKey: "alpha", Agent: "exec", Cmd: []string{"sleep", "1"}})

	_ = waitForResult(t, frames, "d1")
	if got := jobs.cancelled(); got != "local-1" {
		t.Fatalf("cancelled local id = %q, want local-1", got)
	}
}

// TestHandleDispatchJoinsPumpBeforeResult (T5): the terminal Result is not sent
// until the interactive pump's pumpDone closes (worker drained + closed the pty ws
// → serve recordLoop EOF, so the browser sees tail bytes before the job finishes).
func TestHandleDispatchJoinsPumpBeforeResult(t *testing.T) {
	jobs := &stubJobs{
		submitID:   "local-1",
		waitResult: job.JobResult{Status: job.StatusDone, ExitCode: 0},
		waitOK:     true,
	}
	cl, frames, url := dialLiveClient(t, jobs)
	// Override the pump with a controllable blocking pumpDone (no real 2nd ws/pty).
	pumpBlock := make(chan struct{})
	var pumpCalls int32
	cl.pumpPtyFn = func(_ context.Context, _, _, _, _, _ string, _ ptySession) <-chan struct{} {
		atomic.AddInt32(&pumpCalls, 1)
		return pumpBlock // stays open until the test closes it
	}
	// Buffer the session so waitSession returns it immediately (localID = submitID).
	cl.OnSessionStart("local-1", &ptyrunner.PtySession{})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	go cl.handleDispatch(ctx, url, wsproto.Dispatch{
		JobID: "d1", Interactive: true, RelayNonce: "nonce-1", PtySessionID: "psid-1",
	})

	// While pumpDone is open the Result must NOT arrive (any incidental non-Result
	// frame is fine; only a Result is a violation).
	held := false
	deadline := time.After(300 * time.Millisecond)
	for !held {
		select {
		case env := <-frames:
			if env.Type == wsproto.TypeResult {
				t.Fatalf("Result sent before pump join (pumpDone still open): %+v", env)
			}
		case <-deadline:
			held = true
		}
	}
	if atomic.LoadInt32(&pumpCalls) != 1 {
		t.Fatalf("pump launched %d times, want 1", atomic.LoadInt32(&pumpCalls))
	}

	close(pumpBlock) // pump done → join releases → Result sent
	res := waitForResult(t, frames, "d1")
	if res.Status != job.StatusDone {
		t.Fatalf("result status = %q, want done", res.Status)
	}
}

// waitForResult waits for a result frame for jobID on frames.
func waitForResult(t *testing.T, frames chan wsproto.Envelope, jobID string) wsproto.Result {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case env := <-frames:
			if env.Type == wsproto.TypeResult && env.JobID == jobID {
				r, _ := wsproto.As[wsproto.Result](env)
				return r
			}
		case <-deadline:
			t.Fatal("did not receive result frame")
		}
	}
}

// TestDispatchBudgetProjectsToTheJobRequest: the hub's decided ceiling becomes the worker
// job's budget as-is (no budget on the frame = none on the job).
func TestDispatchBudgetProjectsToTheJobRequest(t *testing.T) {
	if dispatchBudget(nil) != nil || dispatchBudget(&wsproto.Budget{}) != nil {
		t.Fatal("an absent / empty wire budget must stay nil")
	}
	got := dispatchBudget(&wsproto.Budget{MaxTokens: 10, MaxCostUSD: 0.5, MaxTurns: 3})
	if got == nil || *got != (job.Budget{MaxTokens: 10, MaxCostUSD: 0.5, MaxTurns: 3}) {
		t.Fatalf("budget = %+v", got)
	}
	got = dispatchBudget(&wsproto.Budget{AgentTokens: 7, AgentCostUSD: 1.5})
	if got == nil || *got != (job.Budget{AgentTokens: 7, AgentCostUSD: 1.5}) {
		t.Fatalf("agent budget = %+v", got)
	}
}
