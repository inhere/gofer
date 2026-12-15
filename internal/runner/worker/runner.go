// Package worker implements the ws-worker host-side runner (main plan §4,
// internal/runner/worker). It is the third execution location after local and
// peer-http: instead of running a child process (local) or forwarding over HTTP
// (peer-http), it dispatches the job to a remote worker over the hub WebSocket
// and mirrors the worker's log frames back into the host job's stdout.log /
// stderr.log so /logs, /stream and list stay transparently usable.
//
// The runner is constructed by commands.buildCore with the hub singleton; one
// worker-runner targets one configured worker_id (dynamic routing is WP4).
//
// Import note: this package's import path is internal/runner/worker; callers
// alias it (e.g. workerrunner) to avoid clashing with internal/worker (the
// client side).
package worker

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/inhere/gofer/internal/agent"
	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/ptyrelay"
	"github.com/inhere/gofer/internal/runner"
	"github.com/inhere/gofer/internal/util"
	"github.com/inhere/gofer/internal/wshub"
	"github.com/inhere/gofer/internal/wsproto"
)

// maxWSFrameBytes caps the text of a single mirrored log frame (review #3,
// aligned with the C4 SSE maxSSEFrameBytes). A larger frame is truncated with a
// marker. It is a var so tests can shrink it.
var maxWSFrameBytes = 1 << 20 // 1 MiB

// hostCancelGrace bounds how long an INTERACTIVE Run waits for the serve relay to
// finish draining (relayRegistry.Done) after a worker result / a host cancel,
// before finishing anyway (D-P2-6). Done is a pre-closed chan for pending/missing
// relays, so this grace only ever elapses for a genuinely stuck open relay. It is
// a var (not const) so tests can shrink it to exercise the fallback without a real
// 10s wait; the stage/request timeout must stay > hostCancelGrace (§待办).
var hostCancelGrace = 10 * time.Second

// sinkTruncateMark is appended once when a job's mirrored output is truncated by
// back-pressure, so the reader sees that bytes were dropped (review #3).
const sinkTruncateMark = "\n[gofer: log frame truncated by worker back-pressure]\n"

// xferUploadsToWire projects the runner's upload specs onto the wire type (wsproto
// stays a leaf and defines its own, like Outcome.Commits).
func xferUploadsToWire(in []runner.XferUpload) []wsproto.XferUpload {
	if len(in) == 0 {
		return nil
	}
	out := make([]wsproto.XferUpload, 0, len(in))
	for _, u := range in {
		out = append(out, wsproto.XferUpload{XferID: u.XferID, Dest: u.Dest, Base: u.Base})
	}
	return out
}

// uploadBaseResultDir is the runner.XferUpload.Base value meaning "relative to the
// job's private result dir" (job.SkillBaseResultDir on the job side). It is spelled
// here rather than imported because job imports runner, never the reverse (G022).
const uploadBaseResultDir = "result_dir"

// splitSkillUploads separates the uploads a worker at protocol version proto can
// actually carry from the ones it cannot, so a job can be dispatched WITHOUT its
// skills instead of refused over them (JOB-10, design §横切).
//
// A skill rides the ordinary upload channel but to Base "result_dir" — a destination
// outside the job's cwd — and Base is a v10 field: a peer that predates it silently
// drops the key and would write the skill into the WORKING TREE, the one place the
// design forbids. So an upload whose Base is "result_dir" is dropped (and counted)
// unless the peer is KNOWN and at SkillsMinProtocolVersion or above. Every other
// upload (Base "" / "cwd") is kept: it means what it always meant, and an old peer
// that drops the key places it exactly as before.
//
// known=false means the worker's protocol version could not be determined (offline
// or a legacy connection with no recorded version) — treated as "cannot carry",
// because the cost of guessing wrong is a skill in the shared checkout. It is pure:
// no logging, no side effects, so the negotiation is unit-testable on its own.
func splitSkillUploads(in []runner.XferUpload, proto int, known bool) (keep []runner.XferUpload, dropped int) {
	carries := known && wsproto.SupportsSkills(proto)
	if len(in) == 0 {
		return nil, 0
	}
	keep = make([]runner.XferUpload, 0, len(in))
	for _, u := range in {
		if u.Base == uploadBaseResultDir && !carries {
			dropped++
			continue
		}
		keep = append(keep, u)
	}
	return keep, dropped
}

// skillsCarried is what the dispatch hands the worker as its skill list: the names
// the hub resolved, or NOTHING when the mount was dropped (skillsDropped > 0). The
// two travel together because the names are what the WORKER renders into the running
// prompt (JOB-10 决策 1): a peer that cannot receive the files must not be told to
// read them, so the same decision that withholds the uploads withholds the list.
func skillsCarried(names []string, dropped int) []string {
	if dropped > 0 {
		return nil
	}
	return names
}

// jobTokenFor is the credential that goes on the dispatch frame: the hub's token when
// the peer is KNOWN to speak wsproto.JobCredentialMinProtocolVersion, and "" for
// anyone else (including an unknown version — see splitSkillUploads for why "unknown"
// reads as "cannot carry"). Pure, so the negotiation is unit-testable on its own.
//
// There is no refusal branch here on purpose: a job that cannot be given a credential
// still runs (it simply cannot call back), which is why this capability sits with
// skills rather than with the floors that refuse a dispatch.
func jobTokenFor(proto int, known bool, token string) string {
	if token == "" || !known || !wsproto.SupportsJobCredential(proto) {
		return ""
	}
	return token
}

// unsupportedDispatchFields lists the dispatch fields this job NEEDS that a worker
// at protocol version proto cannot carry (SUP-01 P2, G032). It is the single place
// that maps a request field to the capability floor it depends on, so a newly added
// optional field cannot be shipped without deciding what an older peer does with it.
//
// An absent field is never a reason to refuse (the second half of the rule): a v5
// worker can still run an ordinary job.
func unsupportedDispatchFields(proto int, f *runner.Forward) []string {
	var lacks []string
	if f.Session && !wsproto.SupportsSessionJob(proto) {
		lacks = append(lacks, "session")
	}
	if len(f.Verify) > 0 && !wsproto.SupportsVerify(proto) {
		lacks = append(lacks, "verify")
	}
	if f.TodoID != "" && !wsproto.SupportsVerify(proto) {
		lacks = append(lacks, "todo_id")
	}
	if !wsproto.SupportsSessionLoad(proto) {
		if f.ResumedFrom != "" {
			lacks = append(lacks, "session_id")
		}
		if f.ReadOnly {
			lacks = append(lacks, "read_only")
		}
	}
	// A tier an old worker would drop runs the job under that worker's own, possibly
	// looser, approval gate: refuse and name the capability, never downgrade.
	if f.PermissionTier != "" && !wsproto.SupportsPermissionTier(proto) {
		lacks = append(lacks, "permission_tier")
	}
	// A hosted session an old worker would drop is given that worker's idle default and
	// ended after 30 minutes: refuse and name the capability.
	if f.Hosted && !wsproto.SupportsHosted(proto) {
		lacks = append(lacks, "hosted")
	}
	// An old worker would drop allow_detach and kill the job's descendants at its end.
	if f.AllowDetach && !wsproto.SupportsAllowDetach(proto) {
		lacks = append(lacks, "allow_detach")
	}
	if f.InitialInput != "" && !wsproto.SupportsInitialInput(proto) {
		lacks = append(lacks, "initial_input")
	}
	if len(f.ReadDirs) > 0 && !wsproto.SupportsReadDirs(proto) {
		lacks = append(lacks, "read_dirs")
	}
	if f.Model != "" && !wsproto.SupportsModel(proto) {
		lacks = append(lacks, "model")
	}
	if f.FromSession != "" && !wsproto.SupportsFromSession(proto) {
		lacks = append(lacks, "from_session")
	}
	if f.Budget.HasHard() && !wsproto.SupportsBudget(proto) {
		lacks = append(lacks, "budget")
	}
	if f.Budget.HasAgent() && !wsproto.SupportsAgentBudget(proto) {
		lacks = append(lacks, "agent_budget")
	}
	if f.Stdin != "" && !wsproto.SupportsStdin(proto) {
		lacks = append(lacks, "stdin")
	}
	// A job that carries its own environment (a workflow step / fan env) needs v26's
	// dispatch.env: a peer below it drops the key silently and runs the job WITHOUT the
	// variables the spec asked for (a verify fan differing only in GOOS would check the
	// wrong target) while reporting success — refuse and name the capability.
	if len(f.Env) > 0 && !wsproto.SupportsJobEnv(proto) {
		lacks = append(lacks, "env")
	}
	// `ref:` needs v26's dispatch.ref for the same reason: a peer that drops the key runs
	// the job in its MAIN checkout instead of the requested commit — the wrong tree.
	if f.Ref != "" && !wsproto.SupportsTempCheckout(proto) {
		lacks = append(lacks, "ref")
	}
	// A list_agents op on an older worker would run as a plain send and forward the
	// list prompt to a session as a message: refuse it with the capability named.
	if f.Messenger != nil && f.Messenger.Op == "list_agents" && !wsproto.SupportsMessengerList(proto) {
		lacks = append(lacks, "messenger_list_agents")
	}
	// XFER-01 X2: a job that carries files needs the transfer capability AND the
	// dispatch fields that name them (both enter at v9). A peer below it would run the
	// job with the uploads never placed and the globs never matched, and report it as
	// an ordinary success — refuse instead. The floor is judged on the uploads the peer
	// would actually RECEIVE: a skill upload (Base "result_dir") is dropped for any
	// worker that cannot carry skills (JOB-10 — splitSkillUploads), so a job whose only
	// uploads are skills is NOT refused over them; it is dispatched without the mount.
	carried, _ := splitSkillUploads(f.Uploads, proto, true)
	if (len(carried) > 0 || len(f.Collect) > 0) && !wsproto.SupportsFileXfer(proto) {
		lacks = append(lacks, "uploads/collect")
	}
	// JOB-11 / AUTO-05 (exclusive_dir / stall_timeout_sec) are deliberately NOT in this
	// list: an older worker ignores them and runs the job exactly as it does today
	// (sharing the directory, never stalling it) — the protections simply do not apply
	// there, and nothing the caller asked for is silently lost. That is the difference
	// from uploads/collect, whose absence would run the job without its input files.
	return lacks
}

// dispatcher is the subset of *wshub.Hub the runner uses. It is an interface so
// the runner's sink-lifecycle can be unit-tested with a fake (the production
// value is the concrete hub singleton). *wshub.Hub satisfies it.
type dispatcher interface {
	LiveInstance(workerID string) (instanceID string, ok bool)
	// WorkerProtocol reports the wire protocol version the target worker registered
	// with (ok=false when offline), for negotiation of additive dispatch fields.
	WorkerProtocol(workerID string) (proto int, ok bool)
	RegisterSink(workerID, jobID string, sk wshub.JobSink) error
	DeregisterSink(workerID, jobID string)
	Dispatch(workerID string, d wsproto.Dispatch) error
	// DispatchWait sends a dispatch, parking in the hub's per-worker capacity queue when
	// the worker is at its advertised max_concurrent instead of failing the job
	// (gofer-y05q). onWait (may be nil) reports the parked job's worker capacity once.
	DispatchWait(ctx context.Context, workerID string, d wsproto.Dispatch, onWait func(inFlight, max int)) error
	// Answer sends the host-side answer of a worker interaction back over WS so
	// the worker's local job resumes (P2).
	Answer(workerID, jobID, interactionID, answer string) error
	// Cancel sends a cancel frame to the worker for jobID (P2, best-effort on a
	// host ctx cancel/timeout).
	Cancel(workerID, jobID string) error
}

type nonceIssuer interface {
	Issue(ptyrelay.NonceBinding) string
}

type relayPreparer interface {
	Prepare(ptyrelay.RelayBinding) *ptyrelay.RelayEntry
	// Done reports the serve-drain completion signal for jobID (T2 registry): a
	// live relay's recordLoop-EOF chan, or a pre-closed chan for pending/finalized/
	// missing (nothing to drain). Run waits on it before finishing an interactive
	// job so the browser sees the pty tail bytes (D-P2-2/6).
	Done(jobID string) <-chan struct{}
	Close(jobID, reason string)
}

// Runner forwards a job to a worker over the hub and returns the worker's
// authoritative terminal result.
type Runner struct {
	name          string
	workerID      string
	hub           dispatcher
	nonceStore    nonceIssuer
	relayRegistry relayPreparer
	nowUnix       func() int64
	// queueMaxWait bounds how long a dispatch may sit in the hub's capacity queue for a
	// worker at its max_concurrent (gofer-y05q; server.worker_queue_max_wait_sec). 0 = no
	// cap: queue until a slot frees or the job is cancelled. The wait does NOT count
	// against the job's own timeout, which a remote job starts at the worker's started
	// frame (same rule as the hub-side directory lock).
	queueMaxWait time.Duration
	// languageFor picks the language of the errors a job ends with (WithLanguageFor); nil =
	// the default language.
	languageFor func(project string) i18n.Lang
}

// Option configures a Runner.
type Option func(*Runner)

// WithPtyRelay injects the serve-side relay lifecycle dependencies used by
// interactive worker dispatches.
func WithPtyRelay(nonces nonceIssuer, relays relayPreparer) Option {
	return func(r *Runner) {
		r.nonceStore = nonces
		r.relayRegistry = relays
	}
}

// WithLanguageFor sets how the runner picks the language of the error text it hands a
// job (config.LanguageFor: the job's project language, else the server's).
func WithLanguageFor(f func(project string) i18n.Lang) Option {
	return func(r *Runner) { r.languageFor = f }
}

// lang is the language of a job's error text in project.
func (r *Runner) lang(project string) i18n.Lang {
	if r.languageFor == nil {
		return i18n.Default
	}
	return i18n.Resolve(r.languageFor(project))
}

// WithQueueMaxWait bounds how long a dispatch may wait for a free slot on a worker at
// its max_concurrent (gofer-y05q). Non-positive means no cap: queue until a slot frees
// or the job is cancelled.
func WithQueueMaxWait(d time.Duration) Option {
	return func(r *Runner) {
		if d > 0 {
			r.queueMaxWait = d
		} else {
			r.queueMaxWait = 0
		}
	}
}

// New builds a worker runner named name that dispatches to workerID via hub.
func New(name, workerID string, hub *wshub.Hub, opts ...Option) *Runner {
	r := &Runner{name: name, workerID: workerID, hub: hub, nowUnix: func() int64 { return time.Now().Unix() }}
	for _, opt := range opts {
		opt(r)
	}
	return r
}

// Name implements runner.Runner.
func (r *Runner) Name() string { return r.name }

// Run dispatches req.Forward to the worker and returns the worker's terminal
// result. Lifecycle (review #2):
//
//	(a) register a per-job sink on the hub BEFORE dispatch (so the worker's first
//	    log frame is never lost);
//	(b) send the dispatch frame;
//	(c) the hub's read loop mirrors inbound log frames into the sink (=
//	    req.Stdout/Stderr) and delivers the terminal result;
//	(d) wait for the result (or ctx end);
//	(e) deregister the sink.
func (r *Runner) Run(ctx context.Context, req runner.Request) runner.Result {
	f := req.Forward
	if f == nil {
		return runner.Result{ExitCode: -1, Err: errors.New("worker runner requires forward request")}
	}

	// Resolve the target worker (P2 dynamic routing): the Submit-resolved
	// Forward.WorkerID (explicit or label-selected) takes precedence; if empty fall
	// back to the runner's configured default worker (D4 — the legacy "one runner
	// binds one worker" config). A runner with neither has no target.
	workerID := f.WorkerID
	if workerID == "" {
		workerID = r.workerID
	}
	if workerID == "" {
		return runner.Result{ExitCode: -1, Err: errors.New("worker runner: no target worker_id")}
	}
	// Capability gate (SUP-01 P2, G032): every field below is ADDITIVE on the wire, so
	// a peer that predates it would decode the frame and silently ignore the field —
	// the job would run without its verify step / continuation / priming and be
	// reported as if it had. Refuse the dispatch instead, naming exactly what the
	// worker is missing, so the operator upgrades THAT worker (a v<n> worker stays
	// fully usable for every job that does not need the newer capabilities).
	//
	// protoKnown is kept for the skills negotiation below: an unknown version (an
	// offline worker, or a legacy connection with none recorded) is treated as "cannot
	// carry the mount", because guessing wrong would write a skill into the shared
	// checkout. JOB-10 does NOT gate the dispatch on skills — see splitSkillUploads.
	// A session being re-dispatched after its worker process restarted may find the new
	// process still registering: wait for it (bounded) instead of failing at once.
	if f.WaitWorkerOnline > 0 {
		if err := r.waitWorkerOnline(ctx, workerID, f.WaitWorkerOnline); err != nil {
			return runner.Result{ExitCode: -1, Err: err}
		}
	}
	proto, protoKnown := r.hub.WorkerProtocol(workerID)
	if f.Session && !protoKnown {
		if _, online := r.hub.LiveInstance(workerID); online {
			return runner.Result{ExitCode: -1, Err: fmt.Errorf("worker %q protocol unknown; cannot submit continuous session", workerID)}
		}
	}
	if protoKnown {
		if lacks := unsupportedDispatchFields(proto, f); len(lacks) > 0 {
			return runner.Result{ExitCode: -1, Err: fmt.Errorf(
				"worker %q protocol v%d lacks %s; upgrade the worker",
				workerID, proto, strings.Join(lacks, ", "))}
		}
	}

	var relayPrepared bool
	var relayNonce string
	var ptySessionID string
	relayCloseReason := "runner_returned"
	if f.Interactive {
		if r.nonceStore == nil || r.relayRegistry == nil {
			return runner.Result{ExitCode: -1, Err: errors.New("worker runner: pty relay dependencies not configured")}
		}
		instanceID, ok := r.hub.LiveInstance(workerID)
		if !ok {
			return runner.Result{ExitCode: -1, Err: wshub.ErrWorkerOffline}
		}
		ptySessionID = newPtySessionID(req.JobID)
		expiry := r.nowUnix() + relayNonceTTLSeconds
		relayNonce = r.nonceStore.Issue(ptyrelay.NonceBinding{
			WorkerID:     workerID,
			InstanceID:   instanceID,
			JobID:        req.JobID,
			PtySessionID: ptySessionID,
			Expiry:       expiry,
		})
		r.relayRegistry.Prepare(ptyrelay.RelayBinding{
			WorkerID:     workerID,
			InstanceID:   instanceID,
			JobID:        req.JobID,
			PtySessionID: ptySessionID,
			Nonce:        relayNonce,
			Expiry:       expiry,
			Cols:         f.Cols, // D-P3-2: initial window for the cast header (0 = sink default)
			Rows:         f.Rows,
		})
		relayPrepared = true
	}
	defer func() {
		if relayPrepared {
			r.relayRegistry.Close(req.JobID, relayCloseReason)
		}
	}()

	var sessionJobID string
	if req.Forward != nil && req.Forward.Session {
		sessionJobID = req.JobID
	}
	sink := newBoundedSink(req.Stdout, req.Stderr, req.OnRendered, req.OnStarted, req.OnStartedAt, req.OnSessionStatus, sessionJobID, r.lang(f.ProjectKey))
	// RECOV-01: the hub holds this job in `recovering` while the worker's connection
	// is down (Suspend) and returns it to `running` when the same worker process
	// proves it still runs it (Resume). Both are nil for a local job.
	sink.onSuspend = req.OnSuspend
	sink.onResume = req.OnResume
	sink.resultDir = req.ResultDir
	// SUP-01 G: the worker's own job events (its approval gate, its verify step) land
	// on the host job, tagged with the worker that raised them — the host otherwise
	// has no way to learn that they happened. Nil-safe on both sides.
	if req.OnJobEvent != nil {
		sink.onJobEvent = func(eventType string, detail map[string]any) {
			req.OnJobEvent(eventType, withWorkerOrigin(detail, workerID))
		}
	}
	if req.OnWorkerJobEvent != nil {
		sink.onWorkerJobEvent = func(eventType string, detail map[string]any, seq int64) {
			req.OnWorkerJobEvent(eventType, withWorkerOrigin(detail, workerID), seq)
		}
	}
	sink.eventSeq = req.WorkerEventSeq
	// Wire the interaction bridge: an inbound interaction{open} is injected onto
	// the host job (via req.Interactions, the same remoteInteractionSink peer-http
	// uses) and the host-side answer is sent back over WS (hub.Answer). Mirrors
	// peerhttp.handleFrame exactly, swapping "POST answer" for "WS answer".
	sink.bridge = &interactionBridge{
		ctx:     ctx,
		sinks:   req.Interactions,
		answer:  func(iid, ans string) { _ = r.hub.Answer(workerID, req.JobID, iid, ans) },
		seen:    map[string]bool{},
		jobID:   req.JobID,
		hasSink: req.Interactions != nil,
	}

	// (a) sink-before-dispatch.
	if err := r.hub.RegisterSink(workerID, req.JobID, sink); err != nil {
		relayCloseReason = "register_failed"
		return runner.Result{ExitCode: -1, Err: err} // worker offline
	}
	defer r.hub.DeregisterSink(workerID, req.JobID) // (e)

	// RECOV-01 R4: the target is now FINAL and the connection is proven live, so the
	// host row can record which worker process owns this job. Reported BEFORE the
	// dispatch frame so a crash between the two never leaves the job running on a
	// worker the row cannot name (which would make it unadoptable after a restart).
	// LiveInstance can only fail for an offline worker, and RegisterSink just proved
	// the opposite, so an empty instance id here means a legacy worker connection
	// with no instance — reported as-is (the row is then correctly never adopted).
	if req.OnDispatchedWorker != nil {
		instanceID, _ := r.hub.LiveInstance(workerID)
		req.OnDispatchedWorker(workerID, instanceID)
	}

	// (b) dispatch (runner is always local on the worker side).
	//
	// JOB-10: the skill mount is withheld from a peer that cannot carry it (see
	// splitSkillUploads) — the job is dispatched WITHOUT its skills rather than
	// refused over them, and the omission is reported below.
	uploads, skillsDropped := splitSkillUploads(f.Uploads, proto, protoKnown)
	// v35: the executor-local rule sources (project .gofer/RULES.md + tracker prime) are
	// requested only from a worker that understands the fields. A worker below the
	// floor ignores them and runs with the hub-rendered library rules alone — the job
	// still runs, and the omission is recorded below as job.rules_skipped.
	rulesPending := f.RulesProjectPending && protoKnown && wsproto.SupportsRulesProject(proto)
	d := wsproto.Dispatch{
		JobID:          req.JobID,
		ProjectKey:     f.ProjectKey,
		Agent:          f.Agent,
		Runner:         "local",
		Prompt:         f.Prompt,
		AgentArgs:      f.AgentArgs,
		ReadDirs:       f.ReadDirs,
		Model:          f.Model,
		FromSession:    f.FromSession,
		Budget:         wireBudget(f.Budget),
		SystemPrompt:   f.SystemPrompt,
		Cmd:            mcpCmdFor(f.Cmd, proto, protoKnown),
		Cwd:            f.Cwd,
		Worktree:       f.Worktree,     // WT-01: created on the worker (below)
		WorktreeBase:   f.WorktreeBase, // WT-01: base ref, empty = that checkout's HEAD
		WorktreeName:   f.WorktreeName, // 2026-10-21: {name} in the worker's templates
		WorktreeBranch: f.WorktreeBranch,
		// `ref:` (design 一·3): the commit to check out in a temporary worktree here;
		// disjoint from Worktree, which the gate above mirrors.
		Ref: f.Ref,
		// The job's own env (v26). The worker's own Submit layers it over its process
		// env, G042's EnvWith keeping gofer's metadata keys on top.
		Env:            f.Env,
		TimeoutSec:     f.TimeoutSec,
		Session:        f.Session,
		IdleTimeoutSec: f.IdleTimeoutSec,
		MaxSessionSec:  f.MaxSessionSec,
		Messenger: func() *wsproto.MessengerDispatch {
			if f.Messenger == nil {
				return nil
			}
			return &wsproto.MessengerDispatch{Op: f.Messenger.Op, SessionName: f.Messenger.SessionName, Command: f.Messenger.Command, Cwd: f.Messenger.Cwd, TimeoutSec: f.Messenger.TimeoutSec, IdleSec: f.Messenger.IdleSec}
		}(),
		Interactive:       f.Interactive,
		Cols:              f.Cols,
		Rows:              f.Rows,
		ResumeSourceAgent: f.ResumeSourceAgent,
		RelayNonce:        relayNonce,
		PtySessionID:      ptySessionID, // T1: worker echoes it in pty-connect hello for serve-side check
		// bd h-aii-0ql3: the worker applies the read-only mode with its own agent config
		// (and its own admission, which refuses the job if that agent has no mode).
		ReadOnly: f.ReadOnly,
		// The tier travels so the worker's own Submit tightens its approval gate with it.
		PermissionTier: f.PermissionTier,
		Hosted:         f.Hosted,
		AllowDetach:    f.AllowDetach,
		// CFG-16: the worker renders its own tools section and skips it on --no-rules.
		NoRules: f.NoRules,
		// v35: the hub rendered only the library rules; the worker reads its own
		// checkout's project file + tracker prime and merges them into that section.
		// The refs/cap ride only a peer at the floor (filled below with the flag).
		RulesProjectPending: rulesPending,
		// Session relay §9.1 B: the worker starts the pty, so path B's priming text
		// and the quiet window the hub resolved travel with the dispatch.
		InitialInput:        f.InitialInput,
		InitialInputQuietMs: f.InitialInputQuietMs,
		Stdin:               f.Stdin,
		// SUP-01 C: display-only on the worker — the todo itself is the hub's, so the
		// worker shows the id and links nothing (see JobRequest.TodoForeign).
		TodoID: f.TodoID,
		// SUP-01 P2: the verify step's argv + deadline travel together; the worker runs
		// the step against ITS checkout and reports the result back on the outcome.
		Verify:           f.Verify,
		VerifyTimeoutSec: f.VerifyTimeoutSec,
		// XFER-01 X2: the file steps are the worker's to carry out (its cwd is the one
		// they act on) — the staged upload ids and the collect globs ride the dispatch.
		// JOB-10: a skills upload (Base "result_dir") is already gone from `uploads`
		// when this peer cannot carry it.
		Uploads: xferUploadsToWire(uploads),
		Collect: f.Collect,
		// JOB-10: the binding the hub resolved (never re-derived on the worker). Its
		// files are among the uploads above, and the list of names is what the WORKER
		// renders into the running prompt — so a peer that cannot carry the mount gets
		// NO names either (skillsCarried): the names alone would make it promise paths
		// its result dir will never hold. The skip is reported as an event below.
		Skills: skillsCarried(f.Skills, skillsDropped),
		// MCP-06: the bound MCP servers, only to a peer that understands them.
		MCP: mcpCarried(f.MCP, proto, protoKnown),
		// JOB-11 / AUTO-05: the hub resolved the directory lock and the stall window
		// against ITS config (this machine validated the request), so the worker applies
		// them as decided instead of re-deriving its own (see Dispatch's field docs).
		ExclusiveDir:    f.ExclusiveDir,
		StallTimeoutSec: f.StallTimeoutSec,
		DirWaitMaxSec:   f.DirWaitMaxSec,
		KeepDirLock:     f.KeepDirLock,
		EnvDenyExtra:    f.EnvDenyExtra,
		// SEC-01: the job's own credential. Only a peer at
		// wsproto.JobCredentialMinProtocolVersion or above understands the field, so it
		// is left OFF for anyone else — an old worker would ignore the key and run the
		// job without a credential anyway, but sending it blind would also mean the
		// secret travelled to a peer whose code cannot be trusted to keep it out of the
		// job's environment. The omission is reported below.
		JobToken: jobTokenFor(proto, protoKnown, f.JobToken),
	}
	// ACP-01 S2: a continuation carries its session + lineage so the worker's local
	// job resolves the same session/load. Set ONLY for a resume — a plain job's
	// session_id is not a continuation and never travels here.
	if f.ResumedFrom != "" {
		d.SessionID = f.SessionID
		d.ResumedFrom = f.ResumedFrom
		d.AutoResumeAttempt = f.AutoResumeAttempt
	}
	if rulesPending {
		d.RulesMaxBytes = f.RulesMaxBytes
		d.Rules = f.Rules
	}
	if err := r.dispatchWait(ctx, workerID, d, req.OnJobEvent); err != nil {
		relayCloseReason = "dispatch_failed"
		return runner.Result{ExitCode: -1, Err: err}
	}
	// JOB-10 (S4, 2026-09-23): the HOST's receipt for a mount that travelled as uploads.
	// A dispatched job never gets the job.skills_mounted row a local job records in
	// mountSkills (that runs on the machine that places the files, and this host places
	// none), so the host records it here — the moment the dispatch that CARRIES the mount
	// went out, which is strictly after execute() flipped this job's row to `running`.
	// `via:"uploads"` is the point of the row: the files ride the transfer channel and
	// land in the job's own result dir on the worker. A mount the peer cannot carry gets
	// job.skills_skipped instead (below) — the two are mutually exclusive.
	if carried := skillsCarried(f.Skills, skillsDropped); len(carried) > 0 && req.OnJobEvent != nil {
		req.OnJobEvent(runner.EventSkillsMounted, map[string]any{
			"names": carried, "via": "uploads",
		})
	}
	// JOB-10 (design §横切): the peer cannot carry the skill mount, so the job runs
	// WITHOUT it. The job itself is unaffected (that is the point — an old worker is
	// never refused over skills), so this event is the only place the omission is
	// visible on the job's own timeline. Nil-safe: a job with no event sink ignores it.
	if skillsDropped > 0 && req.OnJobEvent != nil {
		req.OnJobEvent(runner.EventSkillsSkipped, map[string]any{
			"reason": "worker_protocol", "count": skillsDropped, "names": f.Skills,
		})
	}
	// MCP-06: an older worker runs the job without its MCP servers; say so.
	if len(f.MCP) > 0 && len(mcpCarried(f.MCP, proto, protoKnown)) == 0 && req.OnJobEvent != nil {
		names := make([]string, 0, len(f.MCP))
		for _, m := range f.MCP {
			names = append(names, m.Name)
		}
		req.OnJobEvent(runner.EventMCPSkipped, map[string]any{"reason": "worker_protocol", "names": names})
	}
	// v35: an older worker cannot read its local project rules / tracker prime, so the
	// job runs with the hub-rendered library rules alone; say so on the job timeline
	// (never refuse — G032).
	if f.RulesProjectPending && !rulesPending && req.OnJobEvent != nil {
		req.OnJobEvent(runner.EventRulesSkipped, map[string]any{"reason": "worker_protocol"})
	}
	// SEC-01: the peer cannot receive the job's credential, so the job runs WITHOUT
	// one — it can read nothing back from the hub (every `gofer` call inside it gets a
	// 401). Nothing is corrupted by that: the job does its work and reports its result
	// over the connection the hub already holds. So this is not a refusal, it is an
	// omission that must be visible on the job's own timeline.
	if f.JobToken != "" && jobTokenFor(proto, protoKnown, f.JobToken) == "" && req.OnJobEvent != nil {
		req.OnJobEvent(runner.EventCredentialSkipped, map[string]any{"reason": "worker_protocol"})
	}

	// (c)(d) wait for the worker's authoritative terminal result, a worker-lost
	// disconnect (§5.3) or ctx end.
	select {
	case res := <-sink.resultCh:
		relayCloseReason = "worker_result"
		// D-P2-6 (interactive only): the worker has finished, but its pty tail may
		// still be draining through the serve relay to the browser. Wait for the
		// relay's drain-complete signal (recordLoop EOF) — bounded by hostCancelGrace
		// — before returning, so the terminal Result never truncates the visible
		// output. Done is a pre-closed chan for a pending/missing relay, so a
		// non-attached interactive job proceeds at once. Non-interactive is untouched
		// (returns immediately — bytes unchanged, G023).
		if f.Interactive {
			select {
			case <-r.relayRegistry.Done(req.JobID):
			case <-time.After(hostCancelGrace):
			}
		}
		// P4: attach the worker-captured产出 (delivered just before this result via
		// OnOutcome). Source marks it ran on this worker so the详情 can标注 it (大
		// 产物文件留 worker 侧, only清单+小结果回传 — D6). nil when the worker is old
		// and sent no outcome frame (host job outcome then stays empty —回归红线).
		return runner.Result{
			ExitCode: res.ExitCode,
			Err:      ResultErr(res),
			TimedOut: res.Status == "timeout",
			Outcome:  OutcomeFrom(sink.takeOutcome(), workerID),
		}
	case err := <-sink.lostCh:
		relayCloseReason = "worker_lost"
		// WP3 worker-lost (§5.3): the hub dropped the worker connection while this
		// job was in flight. Return a non-nil Err with NO ctx deadline/cancel, so
		// classify (service.go) maps it to StatusFailed and the "worker disconnected"
		// text flows verbatim into jobs.error. No cancel frame is sent — the worker
		// is gone. The deferred DeregisterSink frees the sink. (Interactive is NOT
		// waited here — the worker is already gone, nothing more will drain.)
		return runner.Result{ExitCode: -1, Err: err}
	case <-ctx.Done():
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			relayCloseReason = "ctx_timeout"
		} else {
			relayCloseReason = "cancelled"
		}
		// P2: a host cancel/timeout forwards a cancel frame to the worker (best-effort,
		// same as peerhttp's r.c.CancelJob) so its local job tears down its child
		// process; the job service still classifies timeout vs cancelled from ctx.
		// F3 (bd h-aii-tcpm): the host job is finished as cancelled either way, so a
		// frame that did NOT go out would leave the worker running a job the host
		// considers over, with nothing on the job's own timeline saying so. Record it.
		if err := r.hub.Cancel(workerID, req.JobID); err != nil && req.OnJobEvent != nil {
			req.OnJobEvent(runner.EventCancelRequested, map[string]any{
				"delivered": false, "worker_id": workerID, "error": err.Error(),
			})
		}
		// D-P2-6 (interactive only): three-way wait so the browser sees the pty tail
		// the worker emits while tearing down (e.g. a cancel-triggered sentinel).
		// Resolve on whichever comes first: the relay drained (Done), the worker
		// dropped (lostCh), or the grace elapsed. Non-interactive returns immediately
		// (unchanged截尾 semantics, G023).
		if f.Interactive {
			select {
			case <-r.relayRegistry.Done(req.JobID):
			case <-sink.lostCh:
			case <-time.After(hostCancelGrace):
			}
		}
		// G1: no outcome is attached on timeout/cancel here. The rendered command was
		// already applied to the RUNNING host entry the moment the worker reported it
		// (req.OnRendered → boundedSink.onRendered), so a timed-out/cancelled job keeps
		// it without stamping a worker Source (which a non-completed job must not have).
		return runner.Result{ExitCode: -1, Err: ctx.Err()}
	}
}

const relayNonceTTLSeconds = 60

// workerOnlinePoll is how often waitWorkerOnline looks for the worker's connection.
const workerOnlinePoll = 200 * time.Millisecond

// waitWorkerOnline returns once the worker has a live connection, ErrWorkerOffline when
// max passes first, or the ctx error when the job is cancelled while it waits.
func (r *Runner) waitWorkerOnline(ctx context.Context, workerID string, max time.Duration) error {
	deadline := time.NewTimer(max)
	defer deadline.Stop()
	tick := time.NewTicker(workerOnlinePoll)
	defer tick.Stop()
	for {
		if _, ok := r.hub.LiveInstance(workerID); ok {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return wshub.ErrWorkerOffline
		case <-tick.C:
		}
	}
}

func newPtySessionID(jobID string) string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	if jobID == "" {
		return "pty-" + hex.EncodeToString(b[:])
	}
	return jobID + "-pty-" + hex.EncodeToString(b[:])
}

// OutcomeFrom projects a worker-sent Outcome frame onto a runner.Outcome,
// stamping the Source as worker:<id> so the host job records WHERE it ran. It is
// exported because the serve-side ADOPTION path (RECOV-01 R4, internal/core) must
// apply exactly the same projection to a frame that arrives for a job this process
// did not dispatch — one mapping, two entry points.
// stamping Source="worker:<id>" so the host job records WHERE it ran (P4-c). A
// nil frame (old worker, no产出回传) yields nil so the host job outcome stays
// empty (回归红线). Artifacts is the raw清单 JSON the worker already serialised —
// passed through verbatim (大产物文件本身留 worker 侧, D6).
func OutcomeFrom(o *wsproto.Outcome, workerID string) *runner.Outcome {
	if o == nil {
		return nil
	}
	return &runner.Outcome{
		RenderedCommand:  o.RenderedCommand,
		ResultJSON:       o.ResultJSON,
		DiffSummary:      o.DiffSummary,
		UncommittedFiles: o.UncommittedFiles,
		UncommittedCount: o.UncommittedCount,
		Artifacts:        o.Artifacts,
		Source:           "worker:" + workerID,
		SessionID:        o.SessionID, // worker 本地捕获/注入的 agent 会话标识 (P3)
		SessionEndReason: o.SessionEndReason,
		// WT-01: the worker owns the worktree paths it reports; pass them through so the
		// host row shows where the deliverable branch lives (empty for an old worker).
		WorktreePath:    o.WorktreePath,
		WorktreeBranch:  o.WorktreeBranch,
		WorktreeBaseSHA: o.WorktreeBaseSHA,
		WorktreeHeadSHA: o.WorktreeHeadSHA,
		CommitsAhead:    o.CommitsAhead,
		// SUP-01 C: the worker captured the commits on ITS checkout, so they travel
		// with the outcome like the worktree state does.
		BaseSHA: o.BaseSHA,
		Commits: commitsFromFrame(o.Commits),
		// SUP-01 P2: the worker ran the verify step against ITS checkout, so its verdict
		// travels with the outcome and the host applies it to the job row.
		Verify: verifyFromFrame(o.Verify),
		// SUP-01 E: the worker captured the usage on its own machine (the agent's log
		// stream / stderr tail are there), so it travels with the outcome like the rest.
		Usage: usageFromFrame(o.Usage),
		// XFER-01 X2: the worker matched the collect globs in ITS cwd and placed the
		// uploads there, so its summary is the record of what the job's file steps did.
		// The hub applies it and pulls the collected bytes (job.pullCollected).
		Xfer: o.Xfer,
		// v35: the full rule list the worker injected (library + its own project file
		// and tracker prime); nil from an old worker leaves the hub's library list alone.
		Rules: o.Rules,
	}
}

// JobEventDetail decodes one mirrored job event's raw detail into the map the host
// job records, with the worker origin stamped (SUP-01 G). Exported so the adoption
// path (internal/core) applies exactly the same projection as the dispatched one —
// one mapping, two entry points (like OutcomeFrom).
func JobEventDetail(ev wsproto.JobEvent, workerID string) map[string]any {
	return withWorkerOrigin(decodeJobEventDetail(ev), workerID)
}

// decodeJobEventDetail unmarshals a mirrored event's detail; a body-less or
// unparsable detail yields nil (the event is still recorded by type).
func decodeJobEventDetail(ev wsproto.JobEvent) map[string]any {
	if len(ev.Detail) == 0 {
		return nil
	}
	var detail map[string]any
	if json.Unmarshal(ev.Detail, &detail) != nil {
		return nil
	}
	return detail
}

// withWorkerOrigin returns a copy of a mirrored event's detail with the
// provenance field added (SUP-01 G): the host job records that this event was
// RAISED ON A WORKER, not on the machine that owns the row, so a reader can tell
// "the worker's approval gate asked" from a local gate. The input map is never
// mutated (it may be shared with the worker-side event record).
func withWorkerOrigin(detail map[string]any, workerID string) map[string]any {
	out := make(map[string]any, util.CapSum(len(detail), 1))
	for k, v := range detail {
		out[k] = v
	}
	out["origin"] = "worker:" + workerID
	return out
}

// verifyFromFrame copies the frame's verify result onto the runner's own type
// (wsproto stays a leaf and defines its own, like Outcome.Commits).
func verifyFromFrame(v *wsproto.VerifyResult) *runner.VerifyResult {
	if v == nil {
		return nil
	}
	return &runner.VerifyResult{
		Command:    v.Command,
		Status:     v.Status,
		ExitCode:   v.ExitCode,
		DurationMs: v.DurationMs,
		Reason:     v.Reason,
	}
}

// usageFromFrame copies the frame's usage onto the runner's own Usage type (wsproto
// stays a leaf and defines its own, like Outcome.Commits).
func usageFromFrame(u *wsproto.Usage) *runner.Usage {
	if u == nil {
		return nil
	}
	return &runner.Usage{
		InputTokens:      u.InputTokens,
		OutputTokens:     u.OutputTokens,
		CacheReadTokens:  u.CacheReadTokens,
		CacheWriteTokens: u.CacheWriteTokens,
		TotalTokens:      u.TotalTokens,
		CostUSD:          u.CostUSD,
		Source:           u.Source,
	}
}

// commitsFromFrame copies the frame's commit list onto the runner's own Commit
// type (wsproto stays a leaf and defines its own, like Outcome.Artifacts).
func commitsFromFrame(in []wsproto.Commit) []runner.Commit {
	if len(in) == 0 {
		return nil
	}
	out := make([]runner.Commit, 0, len(in))
	for _, c := range in {
		out = append(out, runner.Commit{SHA: c.SHA, Subject: c.Subject})
	}
	return out
}

// ResultErr maps a worker terminal result to a runner error (mirrors
// peerhttp.errFromStatus): done → nil; failed/timeout/cancelled or a non-terminal
// status → an error so the host job service classifies the job. The host still
// inspects its own ctx, so cancel/timeout stay correct. Exported for the RECOV-01 R4
// adoption path (internal/core), which finishes a job from the same wire frame.
func ResultErr(res wsproto.Result) error {
	switch res.Status {
	case "done":
		return nil
	case "failed", "timeout", "cancelled":
		if res.Error != "" {
			return errors.New(res.Error)
		}
		return errors.New("worker job " + res.Status)
	default:
		if res.Error != "" {
			return errors.New(res.Error)
		}
		return errors.New("worker job not terminal: " + res.Status)
	}
}

// boundedSink mirrors the worker's log frames into the host job's stdout/stderr
// writers (the same store.LogWriter files the local runner uses, so /logs +
// SSE work unchanged) and delivers the terminal result.
//
// Back-pressure (review #3, WP1 baseline): WriteLog caps each frame's text to
// maxWSFrameBytes (appending a one-time truncation marker) and writes
// synchronously to the file (FileStore append is fast). It does NOT spawn a
// per-frame goroutine — that would break the hub's in-order delivery (review #2).
// A stronger per-job async bounded buffer is a P3 enhancement (design §15 TODO).
type boundedSink struct {
	stdout, stderr io.Writer
	resultCh       chan wsproto.Result // buffered 1: first result wins
	lostCh         chan error          // buffered 1: worker-lost wakes Run (§5.3)
	bridge         *interactionBridge  // P2 interaction passthrough (nil-safe)
	// onRendered (nil-safe) pushes the worker's rendered command onto the RUNNING
	// host job entry the moment it arrives (G1), so `job show`/web reflect WHAT is
	// running immediately — not only at completion. Fired at most once.
	onRendered func(string)
	// onSuspend / onResume (nil-safe) drive the host job's `recovering` state
	// (RECOV-01): the hub calls Suspend when the worker connection dropped but the
	// job is being held, Resume when the same worker process proved it still runs it.
	onSuspend       func(reason string)
	onResume        func()
	onSessionStatus func(wsproto.Status)
	sessionJobID    string
	// lang is the language of the error a worker restart leaves the persistent session.
	lang i18n.Lang
	// onJobEvent (nil-safe) records a worker-raised job event (SUP-01 G) on the HOST
	// job, tagged with the origin the runner stamps. Set from req.OnJobEvent.
	onJobEvent func(eventType string, detail map[string]any)
	// onWorkerJobEvent / eventSeq (nil-safe) are the v30 numbered-event path: the first
	// records an event de-duplicated by its seq, the second reads the highest applied seq
	// for the resume ack.
	onWorkerJobEvent func(eventType string, detail map[string]any, seq int64)
	eventSeq         func() int64
	// resultDir is the HOST job's result dir: "acp" log frames (protocol v22) are
	// appended to its artifacts/acp.jsonl instead of a stdio writer (gofer-e2x7).
	// Empty drops them.
	resultDir string

	mu              sync.Mutex
	truncated       bool
	renderedApplied bool // onRendered fired (guards the once semantics)
	startedApplied  bool
	onStarted       func()
	onStartedAt     func(int64)
	// delivered latches the terminal result: Finish delivers at most one result per
	// job even if the worker replays it (RECOV-01).
	delivered atomic.Bool
	// stdoutOff / stderrOff count the bytes this sink has DURABLY written to each
	// stream. They are the SERVER-side offsets a resuming worker is rewound to
	// (RECOV-01): a frame that fails to write never advances them, so "what the host
	// has" and "what the worker may re-send from" can never drift apart.
	stdoutOff, stderrOff int64
	// outcome stashes the latest P4 worker-captured产出 frame, delivered just before
	// the terminal result frame (strict read-loop ordering). Run reads it after the
	// result lands and returns it on runner.Result.Outcome. nil when an old worker
	// sends no outcome frame (回归红线: host job outcome stays empty).
	outcome *wsproto.Outcome
}

func newBoundedSink(stdout, stderr io.Writer, onRendered func(string), callbacks ...any) *boundedSink {
	var onStarted func()
	var onStartedAt func(int64)
	var onSessionStatus func(wsproto.Status)
	var sessionJobID string
	var lang i18n.Lang
	for _, callback := range callbacks {
		switch typed := callback.(type) {
		case func():
			onStarted = typed
		case func(int64):
			onStartedAt = typed
		case func(wsproto.Status):
			onSessionStatus = typed
		case string:
			sessionJobID = typed
		case i18n.Lang:
			lang = typed
		}
	}
	return &boundedSink{
		stdout:          stdout,
		stderr:          stderr,
		resultCh:        make(chan wsproto.Result, 1),
		lostCh:          make(chan error, 1),
		onRendered:      onRendered,
		onStarted:       onStarted,
		onStartedAt:     onStartedAt,
		onSessionStatus: onSessionStatus,
		sessionJobID:    sessionJobID,
		lang:            lang,
	}
}

// OnStarted implements the optional worker start notification. It is invoked
// once, after the worker's local job leaves its own queue and is authoritative
// for starting the host-side remote timeout.
func (s *boundedSink) OnStarted() {
	s.start(0)
}

// OnStartedAt is the timestamped started notification. It also acts as a
// terminal-result fallback for a very short worker job whose periodic status
// frame was overtaken by its result frame.
func (s *boundedSink) OnStartedAt(startedAt int64) {
	s.start(startedAt)
}

func (s *boundedSink) start(startedAt int64) {
	s.mu.Lock()
	if s.startedApplied {
		s.mu.Unlock()
		return
	}
	s.startedApplied = true
	cb := s.onStarted
	cbAt := s.onStartedAt
	s.mu.Unlock()
	if cbAt != nil {
		cbAt(startedAt)
		return
	}
	if cb != nil {
		cb()
	}
}

// OnSessionStatus implements the optional protocol-v13 turn-state callback.
func (s *boundedSink) OnSessionStatus(status wsproto.Status) {
	if s.onSessionStatus != nil {
		s.onSessionStatus(status)
	}
}

// WriteLog implements wshub.JobSink: it writes text to the matching stream
// writer, capping oversize frames and appending a one-time truncation marker.
//
// It also counts the bytes actually written per stream (RECOV-01): those offsets
// are the authoritative server-side positions a resuming worker is rewound to, so
// the count must reflect ONLY what landed (a short/failed write advances it by what
// the writer took, and no write at all advances nothing).
func (s *boundedSink) WriteLog(stream string, _ int, text string) {
	if text == "" {
		return
	}
	// Output proves the job is executing on the worker. A worker that predates the
	// started frame never sends one, which left such jobs "queued" for their whole
	// run; the first log frame starts them (idempotent with a later started frame).
	s.start(0)
	if stream == wsproto.LogStreamACP {
		// The structured stream is a mirror, not a stdio log: it is appended verbatim
		// (the worker bounds each frame and keeps lines whole, so no truncation marker
		// may be spliced into the JSONL) and has no resume offset of its own.
		if _, err := runner.AppendACPMirror(s.resultDir, text); err != nil {
			slog.Debug("worker acp mirror append", "component", "server", "err", err)
		}
		return
	}
	w := s.stdout
	stderrStream := stream == "stderr"
	if stderrStream {
		w = s.stderr
	}
	if w == nil {
		return
	}
	if len(text) > maxWSFrameBytes {
		text = text[:maxWSFrameBytes]
		s.mu.Lock()
		first := !s.truncated
		s.truncated = true
		s.mu.Unlock()
		n, _ := io.WriteString(w, text)
		if first {
			n2, _ := io.WriteString(w, sinkTruncateMark)
			n += n2
		}
		s.addOffset(stderrStream, int64(n))
		return
	}
	n, _ := io.WriteString(w, text)
	s.addOffset(stderrStream, int64(n))
}

// addOffset advances the per-stream mirrored-byte counter by n (n <= 0 is a no-op:
// a failed write must never move the resume point forward).
func (s *boundedSink) addOffset(stderr bool, n int64) {
	if n <= 0 {
		return
	}
	s.mu.Lock()
	if stderr {
		s.stderrOff += n
	} else {
		s.stdoutOff += n
	}
	s.mu.Unlock()
}

// Suspend implements wshub.JobSink (RECOV-01): the worker connection dropped while
// this job was in flight and the hub is holding it for a possible reconnect. It
// moves the host job to `recovering` and returns the byte counts the host has
// durably written, which the hub echoes in the resume ack.
func (s *boundedSink) Suspend(reason string) (int64, int64) {
	s.mu.Lock()
	out, errOut := s.stdoutOff, s.stderrOff
	s.mu.Unlock()
	if s.onSuspend != nil {
		s.onSuspend(reason)
	}
	return out, errOut
}

// Resume implements wshub.JobSink (RECOV-01): the same worker process came back
// and still runs this job, so the host job returns to `running`.
func (s *boundedSink) Resume() {
	if s.onResume != nil {
		s.onResume()
	}
}

// OnJobEvent implements wshub.JobSink: it records one worker-raised job event on the
// HOST job (SUP-01 G), stamped with the worker that raised it — the durable record of
// an approval request or a verify step that happened on the execution machine. The
// hub has already dropped duplicates. Nil-safe: a host job with no event sink simply
// ignores it.
func (s *boundedSink) OnJobEvent(ev wsproto.JobEvent) {
	if ev.Seq > 0 && s.onWorkerJobEvent != nil {
		s.onWorkerJobEvent(ev.Type, decodeJobEventDetail(ev), ev.Seq)
		return
	}
	if s.onJobEvent == nil {
		return
	}
	s.onJobEvent(ev.Type, decodeJobEventDetail(ev))
}

// ResumeCursor implements wshub.ResumeCursorSink (protocol v30): the highest worker
// event seq the host job has applied and the size of its mirrored acp.jsonl, which the
// hub echoes in the resume ack so the worker replays from exactly there.
func (s *boundedSink) ResumeCursor() (eventSeq, acpOff int64) {
	if s.eventSeq != nil {
		eventSeq = s.eventSeq()
	}
	return eventSeq, runner.ACPMirrorSize(s.resultDir)
}

// OnInteraction implements wshub.JobSink: it forwards one worker interaction frame
// to the interaction bridge (nil-safe — a job with no host interaction sink simply
// ignores it). The call is non-blocking on the hub's read loop: the bridge only
// records/injects synchronously and spawns the WaitAnswer wait in its own goroutine.
func (s *boundedSink) OnInteraction(action string, interaction json.RawMessage) {
	if s.bridge != nil {
		s.bridge.handle(action, interaction)
	}
}

// OnOutcome implements wshub.JobSink: it stashes the worker-captured产出 frame
// (P4), latest-wins, and — on the first frame carrying a rendered command — pushes
// it onto the running host entry via onRendered (G1: WHAT ran is visible while the
// job runs, not only at completion). The worker sends it twice: an early
// rendered-command-only frame right after the job starts, then the full frame just
// before the terminal result. Run reads the stash after the result lands
// (takeOutcome); the mutex guards the stash + the fire-once flag.
func (s *boundedSink) OnOutcome(o wsproto.Outcome) {
	s.mu.Lock()
	cp := o
	s.outcome = &cp
	fire := o.RenderedCommand != "" && !s.renderedApplied && s.onRendered != nil
	if fire {
		s.renderedApplied = true
	}
	s.mu.Unlock()
	// Invoke outside the sink lock: onRendered locks the host job entry (a different
	// mutex) — keep the two lock domains disjoint.
	if fire {
		s.onRendered(o.RenderedCommand)
	}
}

// takeOutcome returns the stashed outcome frame (nil when the worker sent none).
func (s *boundedSink) takeOutcome() *wsproto.Outcome {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.outcome
}

// Finish implements wshub.JobSink: it delivers the terminal result, non-blocking
// and EXACTLY ONCE (a duplicate result is dropped with a debug line).
//
// Recovery (RECOV-01) makes the duplicate case reachable: a worker that finished a
// job while its connection was down replays the Result after reconnecting (and the
// design relies on that replay being idempotent). A job must never be finished twice
// — the second Finish would re-enter the host job's terminal path (a second event,
// a second workflow advance attempt) for a job that is already terminal.
func (s *boundedSink) Finish(res wsproto.Result) {
	if !s.delivered.CompareAndSwap(false, true) {
		slog.Debug("worker.result_duplicate", "event", "worker.result_duplicate", "component", "server",
			"job_id", res.JobID, "status", res.Status, "reason", "result already delivered")
		return
	}
	select {
	case s.resultCh <- res:
	default:
	}
}

// OnDisconnect implements wshub.JobSink: it wakes the Run wait with a worker-lost
// error (§5.3), non-blocking. If a real result already landed (resultCh full or
// drained), Run will have selected the result first — the buffered lostCh value
// is then simply never read (the deferred DeregisterSink GC's the sink), so a
// disconnect arriving after a completed job never overrides its true outcome.
func (s *boundedSink) OnDisconnect(err error) {
	restarted := errors.Is(err, wshub.ErrWorkerRestarted)
	if s.sessionJobID != "" && err != nil && (strings.Contains(err.Error(), "worker lost") || strings.Contains(err.Error(), "worker restarted")) {
		err = errors.New(i18n.T(s.lang, "job.errors.worker_restarted", "job", s.sessionJobID))
	}
	if restarted {
		// Keep the readable text but stay recognisable: a session the job service can
		// reload on the new process is re-dispatched instead of failed.
		err = runner.NewWorkerRestartedError(err)
	}
	select {
	case s.lostCh <- err:
	default:
	}
}

// wireInteraction mirrors job.Interaction's wire shape for decoding the raw
// interaction body off the WS frame. It is declared here (not imported from job)
// to keep the runner cycle-free: job imports runner, so runner must project the
// interaction onto runner.RemoteInteraction itself.
type wireInteraction struct {
	ID      string `json:"id"`
	Type    string `json:"type"`
	Prompt  string `json:"prompt"`
	Options []struct {
		Value string `json:"value"`
		Label string `json:"label,omitempty"`
		ID    string `json:"id,omitempty"`
		Kind  string `json:"kind,omitempty"`
	} `json:"options,omitempty"`
	// ToolCall / PolicyHint carry a permission interaction's approval detail
	// (GATE-01 §1); absent on every other interaction type.
	ToolCall *struct {
		ID              string   `json:"id"`
		Title           string   `json:"title,omitempty"`
		Kind            string   `json:"kind,omitempty"`
		Locations       []string `json:"locations,omitempty"`
		RawInputSummary string   `json:"raw_input_summary,omitempty"`
	} `json:"tool_call,omitempty"`
	PolicyHint string `json:"policy_hint,omitempty"`
	ExpiresAt  int64  `json:"expires_at,omitempty"`
}

// interactionBridge bridges worker-raised interactions onto the host job. It is
// the WS analogue of peerhttp.handleFrame's interaction branch: an open frame
// injects the interaction via the host InteractionSink (-> pending_interaction)
// and a goroutine waits for the host answer to send it back over WS. seen dedupes
// a re-sent open (e.g. a worker resend) so the answer is forwarded only once.
type interactionBridge struct {
	ctx     context.Context
	sinks   runner.InteractionSink
	answer  func(interactionID, answer string)
	jobID   string
	hasSink bool

	mu   sync.Mutex
	seen map[string]bool
}

// handle processes one interaction frame. Only action "open" drives the bridge
// (matching peer-http): answered/cancelled are state-cleanup actions the host
// already owns via its own interaction record, so they are accepted and ignored
// (forward-compatible per P2 §3.1). An unparseable body is dropped.
func (b *interactionBridge) handle(action string, raw json.RawMessage) {
	if !b.hasSink || action != "open" {
		return
	}
	var wi wireInteraction
	if err := json.Unmarshal(raw, &wi); err != nil || wi.ID == "" {
		return
	}

	b.mu.Lock()
	if b.seen[wi.ID] {
		b.mu.Unlock()
		return
	}
	b.seen[wi.ID] = true
	b.mu.Unlock()

	opts := make([]runner.RemoteInteractionOption, 0, len(wi.Options))
	for _, o := range wi.Options {
		opts = append(opts, runner.RemoteInteractionOption{Value: o.Value, Label: o.Label, ID: o.ID, Kind: o.Kind})
	}
	var tc *runner.RemoteInteractionToolCall
	if wi.ToolCall != nil {
		tc = &runner.RemoteInteractionToolCall{
			ID:              wi.ToolCall.ID,
			Title:           wi.ToolCall.Title,
			Kind:            wi.ToolCall.Kind,
			Locations:       wi.ToolCall.Locations,
			RawInputSummary: wi.ToolCall.RawInputSummary,
		}
	}
	ansCh, err := b.sinks.Open(b.ctx, runner.RemoteInteraction{
		ID:         wi.ID,
		Type:       wi.Type,
		Prompt:     wi.Prompt,
		Options:    opts,
		ToolCall:   tc,
		PolicyHint: wi.PolicyHint,
		ExpiresAt:  wi.ExpiresAt,
	})
	if err != nil {
		return
	}
	iid := wi.ID
	go func() {
		// The host answer arrives on ansCh; forward it to the worker so its local
		// job resumes. If the channel closes without a value (job ended / ctx
		// cancelled), do nothing (no answer to forward).
		if ans, ok := <-ansCh; ok {
			b.answer(iid, ans)
		}
	}()
}

// wireBudget projects the decided budget onto the dispatch frame (nil stays nil, so a
// budget-less job's frame is byte-identical to a pre-v20 one).
func wireBudget(b *config.Budget) *wsproto.Budget {
	if b.IsZero() {
		return nil
	}
	return &wsproto.Budget{MaxTokens: b.MaxTokens, MaxCostUSD: b.MaxCostUSD, MaxTurns: b.MaxTurns, AgentTokens: b.AgentTokens, AgentCostUSD: b.AgentCostUSD}
}

// mcpCarried is the MCP list a peer at proto receives: all of it from v23 on, none
// before (MCP-06). An unknown protocol is treated as current.
func mcpCarried(in []wsproto.MCPSpec, proto int, known bool) []wsproto.MCPSpec {
	if len(in) == 0 || known && !wsproto.SupportsMCP(proto) {
		return nil
	}
	return in
}

// mcpCmdFor strips a continuation's MCP placeholder for a peer that cannot fill it
// (MCP-06): the worker's Submit replaces the element only when it understands it.
func mcpCmdFor(cmd []string, proto int, known bool) []string {
	if !known || wsproto.SupportsMCP(proto) {
		return cmd
	}
	return agent.SpliceMCPArgs(cmd, nil)
}

// dispatchWait sends the dispatch frame, QUEUEING it when the target worker is at its
// advertised max_concurrent instead of failing the job (gofer-y05q): the hub parks it in
// a per-worker FIFO and re-dispatches it, in submission order, the moment a slot frees (a
// job ends, a job's sink is deregistered, the worker raises its cap or reconnects). While
// it waits the job stays `queued` and records one job.waiting_worker event carrying the
// worker id and its in_flight/max, so the timeline says WHY it has not started.
//
// The wait is bounded by server.worker_queue_max_wait_sec (0 = no cap). The queue time
// does NOT count against the job's own timeout: a remote job's deadline starts only at
// the worker's started frame (internal/job/execute.go), exactly like the directory-lock
// wait — so a job parked here still gets its full budget once it actually runs.
func (r *Runner) dispatchWait(ctx context.Context, workerID string, d wsproto.Dispatch, onEvent func(string, map[string]any)) error {
	qctx := ctx
	if r.queueMaxWait > 0 {
		var cancel context.CancelFunc
		qctx, cancel = context.WithTimeout(ctx, r.queueMaxWait)
		defer cancel()
	}
	onWait := func(inFlight, max int) {
		if onEvent == nil {
			return
		}
		onEvent(runner.EventWaitingWorker, map[string]any{
			"worker_id": workerID, "in_flight": inFlight, "max": max,
		})
	}
	err := r.hub.DispatchWait(qctx, workerID, d, onWait)
	if err == nil {
		return nil
	}
	if r.queueMaxWait > 0 && ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
		// The QUEUE cap expired, not the job: the job never started, so the error says
		// exactly that instead of looking like a failed execution.
		return fmt.Errorf("worker %q stayed at capacity for %ds (queued for a free slot; server.worker_queue_max_wait_sec)",
			workerID, int(r.queueMaxWait/time.Second))
	}
	return err
}
