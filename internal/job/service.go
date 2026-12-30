package job

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/inhere/gofer/internal/agent"
	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/daemon"
	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/notify"
	"github.com/inhere/gofer/internal/notify/desktop"
	"github.com/inhere/gofer/internal/project"
	"github.com/inhere/gofer/internal/runner"
	"github.com/inhere/gofer/internal/store"
)

// Timeout bounds (plan §9 P4, §11; bd h-aii-s9ck). TimeoutSec defaults to
// DefaultTimeoutSec when unset and is clamped to the ceiling the CALLER resolves
// (config.Config.EffectiveMaxTimeoutSec — server.max_job_timeout_sec, overridable
// per project by max_timeout_sec). AI agent jobs (cli-agent / acp-agent — a model
// turn runs long) get their own larger default DefaultAgentTimeoutSec.
const (
	DefaultTimeoutSec      = 300
	DefaultAgentTimeoutSec = 1200
	// DefaultMaxTimeoutSec is the clamp ceiling for a caller that configured none
	// (normalizeTimeout's max <= 0). It is aliased to config.DefaultMaxJobTimeoutSec
	// so both layers agree on one literal — the value this clamp used to be
	// hard-coded to — and a ceiling-less caller still cannot run a job unbounded.
	DefaultMaxTimeoutSec = config.DefaultMaxJobTimeoutSec
)

// JobIDLayout is the time prefix for a job id (matching util.ShortIDLayout:
// yymmddHHMM, no separators that would clash with directory names). A random 6-hex
// suffix makes it unique across process restarts (gofer-e1u4).
const JobIDLayout = "0601021504"

// JobIDPrefix marks a job id as a job, the way wf- / plan- / todo- / dec- do for
// their kinds: new ids look like job-2610212124-6a715d (util.ShortID). Older ids
// (job-20261021-212412-6a715d34 and pre-prefix 20261021-212412-6a715d34) stay valid
// everywhere — nothing migrates them — so any shape check must accept all three.
const JobIDPrefix = "job-"

// jobIDCreateRetries bounds how many times Submit re-rolls a colliding id.
const jobIDCreateRetries = 5

// builtinLocalRunner is the runner key that needs no config declaration,
// mirroring the built-in exec agent. It is the CANONICAL key: a caller may also
// spell it "server" (config.BuiltinLocalRunnerAlias), and normalizeRunner
// translates that onto this key at every input boundary.
const builtinLocalRunner = config.BuiltinLocalRunner

// builtinPtyRunner is the runner key an interactive job is routed to (WEB-03).
// It is registered by core ONLY when a pty backend is available; the job service
// selects it by key (submit.go) so it never imports the pty runner package.
const builtinPtyRunner = "pty"

// builtinACPRunner is the runner key an acp-agent job is routed to (ACP-01 S0).
// core always registers it (internal/runner/acp); the job service selects it by key
// for the same reason as the pty runner, and refuses the job when it is absent
// (running the ACP server's argv through the plain local runner would exec an agent
// that never receives its prompt).
const builtinACPRunner = "acp"

// Submit validation sentinels. They let the HTTP layer (internal/httpapi) map a
// rejected Submit to the right status code without string-matching: an unknown
// project is a 404, everything else (agent not allowed / exec gate / runner not
// allowed / bad request) is a 400. validate wraps these so errors.Is works.
var (
	// ErrUnknownProject is returned (wrapped) when the project_key is not
	// registered. HTTP layer maps it to 404.
	ErrUnknownProject = errors.New("unknown project")
	// ErrInvalidRequest marks a request that is well-formed but not permitted
	// (agent not allowed, exec gate, runner not allowed, missing fields). HTTP
	// layer maps it to 400.
	ErrInvalidRequest = errors.New("invalid request")
	// ErrSourceSessionElsewhere: the source session is the caller's, but it runs in
	// another project / runner / directory than the job, so the job cannot claim it as
	// its trusted source (ownership failures are plain ErrInvalidRequest).
	ErrSourceSessionElsewhere = errors.New("source session runs elsewhere")
	// ErrUnknownRole is returned when JobRequest.Role references a role not present
	// in cfg.Roles (E35). HTTP layer maps it to 400 (via submitStatus default).
	ErrUnknownRole = errors.New("unknown role")
	// ErrNoEligibleWorker is returned when a worker job supplies worker_labels but
	// no connected worker advertises all of them (or all such workers are stale).
	// HTTP layer maps it to 503 (temporarily unavailable — retry / pick another).
	ErrNoEligibleWorker = errors.New("no eligible worker")
	// ErrJobNotFound is returned by the job-scoped management helpers (WT-01
	// WorktreeStatus / RemoveWorktree) for an id that no job has. The HTTP layer maps
	// it to 404 (the Get-based read paths signal the same condition with ok=false; a
	// helper that must distinguish "no such job" from "no worktree" needs a sentinel).
	ErrJobNotFound = errors.New("unknown job")
)

// MetricsSink receives job lifecycle counters (E16, design §6). The job package
// records through this narrow interface so it never imports prometheus; the
// metrics package implements it and commands.buildCore injects it via
// SetMetrics. Every call site guards `if s.metrics != nil`, so a service with no
// sink wired is a clean no-op.
type MetricsSink interface {
	// JobSubmitted is called once per accepted Submit.
	JobSubmitted(caller, project, agent, runner string)
	// JobTerminal is called once when a job reaches a terminal state, with the
	// end-to-end (submit→terminal) duration in seconds.
	JobTerminal(status, caller, project, agent, runner string, durationSec float64)
	// WorkflowTerminal is called once when a workflow (job chain) reaches a terminal
	// state (done/failed/cancelled), with its submit→terminal duration in seconds
	// (P4 / T4.3, design §9). It is the workflow analogue of JobTerminal; the job
	// package records it through this narrow interface so it never imports prometheus.
	WorkflowTerminal(status string, durationSec float64)
}

// IssueLinker mirrors the todo lifecycle for repository tracker issues. The job
// service owns ordering; transports only bind request fields and permissions.
type IssueLinker interface {
	LinkIssueStarted(snap JobResult)
	LinkIssueFinished(snap JobResult)
}

// ServiceStats is the live in-memory job snapshot the metrics GaugeFuncs read at
// scrape time (design §6.4): InFlight = entries currently tracked in s.jobs
// (queued+running+pending, since terminal jobs are evicted in finish), Queued /
// Running break that down by status.
type ServiceStats struct {
	InFlight int
	Queued   int
	Running  int
}

// Service accepts job requests, runs them asynchronously and tracks their state.
// It is safe for concurrent use.
type Service struct {
	admissionMu        sync.Mutex
	admissionClosed    bool
	admissionUpgradeID string
	admissionInFlight  int
	admissionIdle      chan struct{}
	// pauseMu guards pauseApplyID, the one-click update's "stop starting new jobs"
	// switch (gofer-dzv3, see update_pause.go). Its lock is ALSO held across the park
	// of each paused job, which is what makes the release airtight.
	pauseMu      sync.Mutex
	pauseApplyID string
	// Worker services report the guard result but leave review/resume to the hub.
	uncommittedDecisionOnly bool
	// deliveryChecker runs the delivery-check agent; nil = the default (a one-shot
	// read-only job of server.delivery_check.agent). A test installs a fake.
	deliveryChecker DeliveryChecker
	// gitBase is a nil-in-production test seam for the pre-agent git captures.
	gitBase *gitBaseline
	// rebuildTodoRequest assembles the ORDINARY dispatch request of a plan item and is
	// wired to ordinaryTodoRequest by NewService (a test may replace it). A failed todo
	// CONTINUATION cannot be taken over by replaying a request —
	// what it ran is the previous item's session (an exec argv or a loaded session), not
	// this item's task — so its transfer asks this seam for the item's own request
	// instead. nil keeps the replay (see fallBack).
	rebuildTodoRequest func(todoID string) (JobRequest, error)
	// submitTodo is a nil-in-production test seam in place of Submit for the requests a
	// plan dispatch submits (see submitPlanJob).
	submitTodo func(JobRequest) (JobResult, error)
	// cfg holds the active config behind an atomic.Pointer so SIGHUP-driven
	// hot-reload (C3) can atomically swap it (see Reload). Read it via config():
	// every method that consults cfg takes ONE snapshot at entry and uses that
	// snapshot for its whole call, so a concurrent Reload can never make a single
	// call observe two different configs.
	cfg       atomic.Pointer[config.Config]
	projects  *project.Registry
	agents    *agent.Registry
	runnersMu sync.RWMutex
	runners   map[string]runner.Runner
	// newStore builds a Store for a given absolute result base dir. Defaults to a
	// FileStore; overridable in tests.
	newStore func(base string) store.Store

	// meta is the SQLite-backed job metadata/index store. It replaces the
	// per-project jobs.jsonl index and result.json metadata writes: job snapshots
	// are upserted here (one row per job id) and ListJobs/Get read it back. Logs
	// stay as files in the per-job result dir. See design §6/§8/§10.
	meta *jobstore.Store
	// schedDisp is the one entry every schedule run goes through (schedule_dispatch.go).
	schedDisp *ScheduleDispatcher

	// events is the append-only lifecycle event sink for recordEvent (E13). It is
	// nil in production (recordEvent falls back to s.meta); tests inject a failing
	// sink to prove event recording is best-effort and never affects job terminal
	// state.
	events eventSink

	// deliveries is the E14 webhook delivery-enqueue sink. It is nil in production
	// (enqueueDeliveries falls back to s.meta); tests inject a sink to observe or
	// fail the enqueue and prove it is best-effort.
	deliveries deliverySink

	// desktopMu guards desktop, the lazily-built desktop-notification dispatcher
	// (gofer-3wce), and desktopNotifier, its nil-in-production test seam (production
	// uses the platform notifier — a real popup, which no test may trigger).
	desktopMu       sync.Mutex
	desktop         *desktop.Dispatcher
	desktopNotifier desktop.Notifier

	// eventObserver, when set, receives the whitelisted events a REMOTE executor must
	// mirror to the machine that submitted the job (SUP-01 G). Set only by the worker
	// client (SetEventObserver); nil everywhere else, where it is a no-op on the
	// event path.
	eventObserver atomic.Pointer[JobEventObserver]
	// hubPending maps a local job id to its hub job id while Submit is still running
	// (before the jobEntry exists), guarded by hubPendingMu. See holdHubJobID.
	hubPendingMu sync.Mutex
	hubPending   map[string]string
	// eventTap is the push hub's every-event tap (SetEventTap).
	eventTap atomic.Pointer[EventTap]

	// watchers feeds WatchJob (the SSE stream's change wake-ups).
	watchers jobWatchers

	// observersMu guards observers, the ADDITIONAL in-process subscribers that see
	// EVERY recorded event (JOB-09; see AddEventObserver). The wakeup event matcher
	// is registered here in NewService. The slice is copied under the lock before
	// dispatch, so recording never holds it while a subscriber runs.
	observersMu sync.RWMutex
	observers   []JobEventObserver

	// workers supplies connected-worker candidates for label-based auto-selection
	// (P2 / D3). Injected by commands.buildCore (hub-backed); may be nil — Submit
	// only consults it on the runner=worker + worker_labels path, so every other
	// runner is unaffected.
	workers WorkerSelector

	mu   sync.Mutex
	jobs map[string]*jobEntry
	// sems holds per-project concurrency semaphores (buffered channels). Lazily
	// created from ProjectConfig.MaxConcurrentJobs on first use; a value <= 0
	// means unbounded (no semaphore).
	sems map[string]chan struct{}
	// callerSems holds per-caller concurrency semaphores (E17, design §7.2). Same
	// lazy-create + fixed-capacity model as sems (guarded by s.mu); a caller with no
	// limit (<= 0) or an empty caller id gets nil (no gating). NOTE (design §7.4):
	// like sems, a semaphore's capacity is frozen at first creation, so a hot-reload
	// changing a caller's MaxConcurrentJobs does NOT resize an already-built sem —
	// the NEW value takes effect when the caller next has no live sem / on restart.
	callerSems map[string]chan struct{}
	// agentSems holds per-agent concurrency semaphores (JOB-11,
	// agents.<key>.max_concurrent). Same lazy-create + fixed-capacity model as sems
	// (guarded by s.mu); an agent with no limit (<= 0) gets nil (no gating).
	agentSems map[string]chan struct{}
	// semWaiters counts, per concurrency semaphore, the jobs currently PARKED on it
	// (blocked in the acquire select, holding no slot yet) — the queue itself, as a
	// fact a test can wait for instead of sleeping past the moment a job "should"
	// have arrived at the gate (G052). Guarded by s.mu; an entry exists only while
	// at least one job waits on that semaphore.
	semWaiters map[chan struct{}]int
	// dirLock serializes the exclusive jobs that share a working directory (JOB-11).
	// It is process-scoped: the machine that RUNS a job is the one that locks its
	// directory (a dispatched remote job is locked by the worker's own Service).
	dirLock *dirLocks

	// nowFn yields the current time; overridable in tests.
	nowFn func() time.Time

	// ownerOnce / owner cache checkoutOwner (the database's instance id).
	ownerOnce sync.Once
	owner     string

	// stallTick is how often the AUTO-05 stall watchdog samples a running job's last
	// output (default defaultStallTick). Overridable in tests so a 1s window can be
	// observed in test time.
	stallTick time.Duration

	// agentHealthMu guards agentHealthState: the last health VERDICT announced per
	// agent key (SUP-01 P3 / design §六). The aggregate lives in SQLite; this only
	// remembers what was already announced, so a transition is recorded once (see
	// agenthealth.go).
	agentHealthMu    sync.Mutex
	agentHealthState map[string]string

	// postFn is the webhook POST used by the E14 delivery sweeper (deliverOne). It
	// defaults to notify.PostWebhook (validated + signed real HTTP POST) and is
	// overridable in tests so the claim→post→mark state machine can be driven
	// deterministically without network / the loopback SSRF block. kind is the
	// target webhook's adapter: an IM kind additionally parses the response body for
	// a provider business error (gofer-map1).
	postFn func(ctx context.Context, kind, target, eventType string, body []byte, secretValue string, cfg config.NotificationConfig) error

	// deliveryStreaks counts the consecutive failed deliveries per outbound channel
	// (notify.ChannelStreaks). The E14 executor records every attempt into it; the
	// server self-check's notification probe reads it (design 2026-11-14 §5). nil =
	// nothing is counting (tests, a process without health checks wired).
	deliveryStreaks *notify.ChannelStreaks

	// metrics is the E16 lifecycle-counter sink (nil = no metrics wired). It is
	// injected post-construction by SetMetrics (commands.buildCore) so the job
	// package never imports prometheus. All埋点 sites guard `if s.metrics != nil`.
	metrics     MetricsSink
	issueLinker IssueLinker
	// stageNotes supplies the stage-flow line a resident session takes before each turn; nil adds none.
	stageNotes StageNoter
	// teamNotes supplies the leader-protocol block a session on a team's leader seat takes before
	// each turn; nil adds none.
	teamNotes TeamNoter
	// decisionAnswered speaks the "your plan's decision was answered" notice into the plan's
	// supervisor session; nil sends none (see decision_answer.go).
	decisionAnswered DecisionAnsweredSender

	// wf is the workflow engine seam (layering design §13.4): the ONLY reverse
	// dependency from the single-job path to the workflow sub-package. finish drives
	// chain advancement through it. nil = no workflow engine wired (pure single-job
	// deployment / unit tests), in which case finish never triggers advance — exactly
	// the old "a non-workflow job does not advance" behaviour.
	wf WorkflowAdvancer

	// adoptWake is the RECOV-01 R4 adoption signal: a capacity-1 channel pinged (never
	// blocking) whenever an adoption runs, so serve's one-shot startup recovery window
	// can re-check whether any `recovering` row is still unclaimed instead of failing
	// jobs a reconnecting worker already took back. Created in NewService; read-only
	// afterwards.
	adoptWake chan struct{}
	// terminalMu guards terminalHooks, the OUTBOUND seam of a terminal job (SUP-02
	// R1; see OnTerminal). The hooks are assembled once at startup and copied under
	// this mutex before each dispatch, so registering one never races a finish. The
	// job package defines the hook type, so it stays unaware of what the hub does
	// with an outcome it cannot see (a takeover job handing its session back).
	terminalMu    sync.Mutex
	terminalHooks []JobTerminalHook
	// endedMu guards endedHooks, the seam of a job that ENDED — a terminal state OR a
	// delivery parked for review (gofer-3db4, see OnJobEnded). It is a list of its own
	// because the terminal hooks must keep their current meaning (a needs_review job is
	// finished but not terminal to them), while the end-notification has to reach the
	// sending session for BOTH.
	endedMu    sync.Mutex
	endedHooks []JobEndedHook
	// bg counts the background work that may still write after a job looks finished
	// (finish, terminal hooks, advances, timers); Shutdown waits for it (shutdown.go).
	bg bgGroup
	// planEvents serialises plan progression per plan (see emitPlanEvent).
	planEvents planEventHub
	// planEventHook is a test seam: called when a plan event starts processing, its return
	// value when the processing ends. Nil (always, in production) costs nothing.
	planEventHook func(PlanEvent) func()

	// planDriver observes processed plan events (see plandriver_iface.go); nil = unwired.
	planDriver PlanDriver

	// xfer is the XFER-01 X2 file-transfer seam (see XferBridge): uploads placed
	// before the agent starts and collected files published after the job. Injected
	// at assemble time (core.Build on a hub, the worker command on a worker); nil
	// means this deployment has no transfer wiring, and a job that asked for files
	// fails (uploads) or records without moving bytes (collect).
	xfer XferBridge

	// skills is the JOB-10 skill-library seam (see SkillLibrary): the working-method
	// documents a job's bindings resolve to. Injected at assemble time; nil means the
	// deployment has no skill library, and a job that binds one is rejected rather
	// than run without it.
	skills SkillLibrary

	// rules is the JOB-06① rule-library seam (see RuleLibrary): the MANDATORY
	// discipline a job's bindings resolve to, injected at the top of its prompt.
	// Injected at assemble time; nil means the deployment has no rule library, and a
	// job that binds a rule is rejected rather than run without it.
	rules RuleLibrary

	// wakeupSayLocks holds one receipt lock per parent job, and wakeupSayStates its
	// delivery state (see wakeup_session.go). Both are keyed by a PARENT job id, so
	// the set grows with the resident sessions of this process, never with the jobs
	// they supervise.
	wakeupSayLocks  sync.Map
	wakeupSayStates sync.Map
}

func (s *Service) SetIssueLinker(linker IssueLinker) { s.issueLinker = linker }

// WorkflowAdvancer is the job→workflow seam (layering design §13.4, D-B9): the job
// package defines it so it never imports the workflow sub-package; the workflow
// Engine implements it and core injects it via SetWorkflow. finish calls Advance
// when a step-job reaches a terminal state.
type WorkflowAdvancer interface{ Advance(wfID string) }

// SetWorkflow injects the workflow engine (the WorkflowAdvancer seam). It is called
// once at assemble time (internal/core) after the service is built; passing nil (or
// never calling it) leaves workflow advancement disabled (finish is a no-op for the
// workflow path).
func (s *Service) SetWorkflow(w WorkflowAdvancer) { s.wf = w }

// Meta / Now / Config / Metrics / Validate are the narrow accessor surface the
// workflow sub-package consumes through its JobOps interface (layering design §13.3).
// They expose existing private state/behaviour read-only without widening it further;
// Service thereby satisfies workflow.JobOps structurally (no workflow import here).
func (s *Service) Meta() *jobstore.Store  { return s.meta }
func (s *Service) Now() time.Time         { return s.nowFn() }
func (s *Service) Config() *config.Config { return s.config() }
func (s *Service) Metrics() MetricsSink   { return s.metrics }

// Validate exposes the single-job admission check (project/agent/runner allowlist +
// exec gate) so the workflow engine validates every step through the SAME gate
// (安全要点). It wraps the private validate unchanged, after normalizing the
// runner spelling exactly as Submit does — a workflow step (or the schedule
// validator at internal/httpapi/schedule_handler.go) may name the built-in runner
// with either spelling, and it must not be admitted any differently.
func (s *Service) Validate(cfg *config.Config, req JobRequest, remote bool) (config.ProjectConfig, error) {
	req.Runner = config.NormalizeRunnerName(req.Runner)
	return s.validate(cfg, req, remote)
}

// SetMetrics injects the E16 lifecycle-counter sink (design §6). It is called
// once at assemble time (commands.buildCore) before the service starts handling
// jobs; passing nil leaves metrics disabled (every埋点 is a no-op).
func (s *Service) SetMetrics(m MetricsSink) { s.metrics = m }

// SetDeliveryStreaks hands the E14 delivery executor the per-channel
// consecutive-failure counter the server self-check reads (nil = stop counting).
func (s *Service) SetDeliveryStreaks(c *notify.ChannelStreaks) { s.deliveryStreaks = c }

// Stats returns a live snapshot of the in-flight job set for the metrics
// GaugeFuncs (design §6.4). It is evaluated at scrape time, so the critical
// section is kept short. Lock order is s.mu THEN entry.mu, matching every other
// Service path (Submit/finish) so there is no reverse-hold deadlock.
func (s *Service) Stats() ServiceStats {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := ServiceStats{InFlight: len(s.jobs)}
	for _, e := range s.jobs {
		e.mu.Lock()
		switch e.result.Status {
		case StatusQueued:
			st.Queued++
		case StatusWaitingDir:
			// JOB-11: a job parked on a directory lock is QUEUED for occupancy
			// purposes (it holds no execution slot yet), exactly like the jobs waiting
			// on the project/caller/agent semaphores — the in-flight gauge must keep
			// counting it, and the queue must not look empty behind a busy directory.
			st.Queued++
		case StatusRunning, StatusAwaitingInput:
			st.Running++
		case StatusRecovering:
			// RECOV-01: a recovering job is still occupying an execution slot on its
			// worker (the worker process is expected back), so it counts as running —
			// otherwise the in-flight gauge would drop during every network blip.
			st.Running++
		}
		e.mu.Unlock()
	}
	return st
}

// jobEntry is the in-process record for one job: its current result snapshot,
// the cancel func for the running context, and a per-job lock.
type jobEntry struct {
	process               daemon.ProcessIdentity // direct local child, set once after native start
	mu                    sync.Mutex
	result                JobResult
	storeSessionCandidate bool // guarded by mu; a later PTY banner may replace it
	uncommittedBaseline   uncommittedSnapshot
	cancel                context.CancelFunc
	// cancelRequested records a cancel that arrived while the job was LIVE but had no
	// cancellable context installed yet (F3, bd h-aii-tcpm): Submit publishes the entry
	// — and therefore makes the job cancellable from every surface — before it launches
	// execute, and execute installs entry.cancel as its first act. A cancel landing in
	// that window used to be dropped silently (Cancel had nothing to call), leaving a
	// job its caller had already recorded as cancelled running to its own timeout.
	// execute honours the intent the moment the context exists. Guarded by mu.
	cancelRequested bool
	// releaseGates returns the project / caller / agent concurrency slots this entry's
	// execute holds. It is idempotent and set by execute; finish calls it before a step
	// that submits and waits for another job (the delivery check), which would
	// otherwise queue behind the very slot the job being finished still holds.
	releaseGates func()
	// executing is set by execute together with cancel: an execute goroutine drives
	// this entry. started is closed at that moment if a Shutdown that found the entry
	// not yet started asked for it (created lazily under mu). Both guarded by mu.
	executing       bool
	started         chan struct{}
	sessionCommands chan runner.SessionCommand
	// dirHold lets a persistent session give its directory lock back while awaiting
	// input (R8); nil for every other job. Set by execute before the runner starts.
	dirHold atomic.Pointer[sessionDirHold]
	// hubJobID is the hub's id of a job a worker runs for it (empty otherwise): what
	// people see, so the directory-lock notes name the job by it.
	hubJobID              string
	sessionCommandPending bool // guarded by mu; rejects concurrent say/end
	// sessionCommandTurn is the turn a pending REMOTE say was sent after; a worker
	// report of a later turn proves the worker consumed it. Guarded by mu.
	sessionCommandTurn int
	// turnBase is the host's turn count when a worker session was reloaded on a restarted
	// worker process: that process counts its turns from zero again, so every turn it reports
	// is shifted by this much. Guarded by mu.
	turnBase int
	// redispatching is true while this entry's execute is re-dispatching the session onto a
	// restarted worker process (reattachSession until the new process reports started or
	// the run ends). The serve-start recovery window leaves such a row alone: the re-dispatch
	// has its own wait and ends the job itself. Guarded by mu.
	redispatching bool
	// sessionCommandID is the command id of the pending batch (empty for a local
	// session, which needs no wire id). A re-send must reuse it — the worker drops an
	// id it has already seen and never recycles them — so it also tells a re-send
	// whether its batch is still the one holding the slot. Guarded by mu.
	sessionCommandID     string
	sessionEnding        bool // guarded by mu; cancel/end closes admission before runner exits
	manualEndRequested   bool // guarded by mu; shutdown must honor an accepted end request
	awaitReplyTimer      *time.Timer
	awaitReplyGeneration uint64
	awaitReplyNotified   bool
	shutdownRequested    bool // guarded by mu; preserve recoverable session state on serve exit
	store                store.Store
	done                 chan struct{} // closed when the job reaches a terminal state
	// interactions holds this process's authoritative interaction state for the
	// job, in creation order. Guarded by mu (shared with result, so a status
	// flip and an interaction edit never race). P9.
	interactions []*interactionRec
	// inFlightHooks tracks remote interactions whose D2 decision hook is still
	// running; WaitAnswer waits on the channel before re-checking interactions.
	// Guarded by mu.
	inFlightHooks map[string]chan struct{}

	// turnNeedsReply is the runner's verdict on the turn that just ended: its final message
	// carried the needs-reply marker. awaitSessionInput records it on the job.awaiting_input
	// event and clears it; needsReplyTaught is set once the convention text went out.
	// Guarded by mu.
	turnNeedsReply   bool
	needsReplyTaught bool
	// awaitNeedsReply keeps the verdict while the session sits in awaiting_input (a worker
	// reports it to the hub on its status frame); the next turn start clears it.
	awaitNeedsReply bool
	// adopted, when non-nil, is the RECOV-01 R4 adoption handle that drives this job:
	// the entry was rebuilt from the store by a serve process that did NOT start it, so
	// there is no execute/Run goroutine behind it. Set once at creation under Service.mu
	// before the entry is published in s.jobs; read under the same lock (adoptRecoveringJob).
	adopted *AdoptedJob
	// wt is the WT-01 managed worktree this job runs in (nil for a plain job). It is
	// set once at Submit, before the entry is published, and only read afterwards, so
	// it needs no lock: it carries the live paths the terminal capture (head sha /
	// commits ahead / two-section diff) probes. A job never created in this process
	// (adopted / read back from the store) has no entry at all.
	wt *worktreeRef
	// baselineSHA is the request's BaselineSHA (see JobRequest.BaselineSHA): set once at
	// Submit, read-only afterwards.
	baselineSHA string
	// secretValues are the values of the job's --secret grants (JOB-06②): its log
	// writers mask them. In memory only.
	secretValues []string
	// lastOutputAt is the unix-nano time of the job's last non-empty stdout/stderr
	// write (AUTO-05). Atomic: the runner's output pumps write it while the stall
	// watchdog goroutine reads it. stallPaused suspends the clock (a pending
	// interaction / the verify step) and stallErr carries the watchdog's verdict to
	// the classify step that turns it into the job's failure.
	lastOutputAt atomic.Int64
	stallPaused  atomic.Bool
	stallErr     atomic.Pointer[string]
	// meter is the job's budget meter (N2 §B; nil = no budget or a remote job). Set
	// once by execute before the runner starts and only read afterwards by the goroutine
	// that executes the job; budgetErr carries the meter's verdict (the first limit
	// crossed) to the classify step, exactly as stallErr does for the stall watchdog.
	meter     *runner.BudgetMeter
	budgetErr atomic.Pointer[runner.BudgetBreach]
	// metricsLive is what only the running job observes for its dashboard metrics row
	// (stream turn / tool counts, end-of-run git shortstat). Guarded by mu.
	metricsLive liveSignals
}

// NewService builds a job service. runners is the set of usable runners keyed by
// name (at least "local"). project/agent registries and config come from the
// loaded config. meta is the SQLite metadata store (job index/persistence); it
// must be non-nil — the caller (commands.buildCore / tests) opens it. sel
// supplies connected-worker candidates for label-based auto-selection (P2); it
// may be nil (the non-worker paths never touch it).
func NewService(cfg *config.Config, projects *project.Registry, agents *agent.Registry, runners map[string]runner.Runner, meta *jobstore.Store, sel WorkerSelector) *Service {
	s := &Service{
		projects:   projects,
		agents:     agents,
		runners:    runners,
		meta:       meta,
		workers:    sel,
		newStore:   func(base string) store.Store { return store.NewFileStore(base) },
		jobs:       map[string]*jobEntry{},
		sems:       map[string]chan struct{}{},
		callerSems: map[string]chan struct{}{},
		agentSems:  map[string]chan struct{}{},
		semWaiters: map[chan struct{}]int{},
		dirLock:    newDirLocks(),
		adoptWake:  make(chan struct{}, 1),
		nowFn:      time.Now,
	}
	s.cfg.Store(cfg)
	s.schedDisp = newScheduleDispatcher(s)
	// JOB-09: the wakeup event matcher is an in-process subscriber of every recorded
	// event (it fires the wakeups whose event filter matches). Registered here, so
	// every Service — hub, worker, test — gets it without extra wiring.
	s.AddEventObserver(s.onWakeupEvent)
	// GIT-02: a worktree job delivers itself once done / accepted (no-op unless its
	// project or request asks for a delivery mode).
	s.OnTerminal(s.autoDeliver)
	// A delivery refused because another job still worked in its worktree is retried when
	// that job ends.
	s.OnTerminal(s.retryBusyDeliveries)
	// A failed todo continuation is taken over from the item's own ordinary request.
	s.rebuildTodoRequest = s.ordinaryTodoRequest
	// Follow-ups are durable requests queued against a live session; process them only
	// after the source has reached a stable done state (review acceptance calls it too).
	s.OnJobEnded(s.processFollowUps)
	return s
}

// config returns the current config snapshot. Callers must take a single
// snapshot at entry and reuse it for the whole call (see the Service.cfg note),
// so a concurrent Reload cannot tear a single operation.
func (s *Service) config() *config.Config { return s.cfg.Load() }

// ReloadRunners atomically replaces the concrete runner registry used by new
// submissions. In-flight jobs keep their already selected runner instance;
// additions and removals therefore take effect without disturbing work that is
// already running.
func (s *Service) ReloadRunners(runners map[string]runner.Runner) {
	s.runnersMu.Lock()
	s.runners = runners
	s.runnersMu.Unlock()
}

func (s *Service) runner(name string) runner.Runner {
	s.runnersMu.RLock()
	defer s.runnersMu.RUnlock()
	return s.runners[name]
}

// Reload atomically swaps the service's config to newCfg (C3 SIGHUP hot-reload).
// It is safe to call concurrently with Submit/ListJobs/Prune; in-flight calls
// keep using the snapshot they already loaded.
func (s *Service) Reload(newCfg *config.Config) { s.cfg.Store(newCfg) }

// snapshot returns a copy of the entry's current result under its lock.
func (e *jobEntry) snapshot() JobResult {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.result
}
