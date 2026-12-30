// Package runner abstracts where a job's process executes. The MVP ships the
// local runner (internal/runner/local); the peer-http runner
// (internal/runner/peerhttp), added in P7, forwards a job to a peer bridge.
// See plan §6.3, §9 (P4) and §11.1 (P7).
package runner

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"time"

	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/wsproto"
)

// EventInputInjected is the job event a runner records when it wrote priming
// input into an interactive child's stdin (session relay §9.1 B). It lives here —
// not in the job package — because the runner emits it and the runner package
// cannot import job (G022); job.EventJobInputInjected aliases it, so the literal
// has exactly one definition.
const EventInputInjected = "job.input_injected"

// The approval-gate job events (GATE-01 §1): recorded by the acp runner when a
// session/request_permission is raised, answered (by a human or automatically) or
// timed out. They live here for the same reason as EventInputInjected — the acp
// runner cannot import job — and, since SUP-01 G, also because the job package's
// worker→hub mirror whitelist must name them without a second literal that could
// drift. job.EventJobPermission* alias these.
const (
	EventPermissionRequested = "job.permission_requested"
	EventPermissionAnswered  = "job.permission_answered"
	EventPermissionTimedOut  = "job.permission_timed_out"
)

// The turn-clock job events (gofer-ji7m): recorded by the acp runner when a resident
// turn's running budget is paused for a wait on a human (an approval) and resumed by the
// answer. They live here for the same reason as the approval-gate events above — the acp
// runner cannot import job (G022) and the worker→hub mirror whitelist must name them;
// job.EventJobTurnTimeoutPaused / job.EventJobTurnTimeoutResumed alias them.
const (
	EventTurnTimeoutPaused  = "job.turn_timeout_paused"
	EventTurnTimeoutResumed = "job.turn_timeout_resumed"
)

// EventACPSummary is the ONE lifecycle row an acp turn contributes to the job timeline
// (bd h-aii-rnxk): {tool_calls,thoughts,permissions,permissions_auto,stop_reason},
// recorded when the prompt turn ends. The per-tool-call detail it replaces lives on the
// job's stderr as compact events (bd h-aii-7kja), and the AUTO-answered requests it
// counts live only here + on stderr + in acp.jsonl — they are no job events (F4). It
// lives in this package for the same reason as the permission events; job.EventJobACPSummary
// aliases it.
const EventACPSummary = "job.acp_summary"

// EventCancelRequested is the job event a runner records when the cancel frame for a
// worker-run job could not be DELIVERED (F3, bd h-aii-tcpm): {delivered:false,
// worker_id}. The host has already finished the job as cancelled, so this is what
// makes "the worker may still be running it" visible on the job's own timeline
// instead of only in a server log. It lives in this package for the same reason as
// the events above (the runner cannot import job, G022); job.EventJobCancelRequested
// aliases it.
const EventCancelRequested = "job.cancel_requested"

// EventSkillsSkipped is the job event a worker runner records when it dispatched a
// job to a peer that cannot carry the job's skill mount (JOB-10, design §横切):
// {reason:"worker_protocol", count, names}. The job runs — the skills are dropped
// rather than risk a pre-v10 worker writing them into the shared working tree — so
// this event is the only place that omission is visible. It lives in this package
// for the same reason as the events above (the runner cannot import job, G022);
// job.EventJobSkillsSkipped aliases it.
const EventSkillsSkipped = "job.skills_skipped"

// EventRulesSkipped is the job event a worker runner records when the executor-local
// rule sources cannot be requested from the target worker (its protocol predates the
// dispatch fields): {reason:"worker_protocol"}. The job still runs with the hub-rendered
// library rules alone. job.EventJobRulesSkipped aliases this constant.
const EventRulesSkipped = "job.rules_skipped"

// EventMCPSkipped records that a dispatched job's MCP servers were not sent because the
// worker's protocol predates them (MCP-06).
const EventMCPSkipped = "job.mcp_skipped"

// EventSkillsMounted is the job event the HOST records for a job whose skill mount
// travelled to a ws-worker as uploads (JOB-10, S4 2026-09-23): {names, via:"uploads"}.
// The local mount path records its own receipt (job.mountSkills runs on the machine
// that places the files — the worker, for a dispatched job, where it is a local job of
// its own and the host sees nothing); this one is the host's half, raised by the worker
// runner the moment the dispatch carrying the mount went out. It lives in this package
// for the same reason as the events above (the runner cannot import job, G022);
// job.EventJobSkillsMounted aliases it.
const EventSkillsMounted = "job.skills_mounted"

// EventCredentialSkipped is the job event a worker runner records when it dispatched
// a job to a peer whose protocol predates the job-credential frame (SEC-01):
// {reason:"worker_protocol"}. The job runs — it just has no credential of its own, so
// it cannot call the hub back — and this event is the only place that omission is
// visible, exactly like EventSkillsSkipped above (which it mirrors). It lives in this
// package for the same reason (the runner cannot import job, G022);
// job.EventJobCredentialSkipped aliases it.
const EventCredentialSkipped = "job.credential_skipped"

// EventWaitingWorker records that a job is QUEUED for a free slot on a remote worker at
// its max_concurrent (gofer-y05q): {worker_id, in_flight, max}. A dispatch beyond the
// worker's capacity no longer fails the job; it stays queued and is dispatched, in
// submission order, as soon as a slot frees. This event is what makes the queue visible
// on the job's own timeline (its job.running event follows once the worker starts it).
// job.EventJobWaitingWorker aliases it.
const EventWaitingWorker = "job.waiting_worker"

// Runner executes one resolved command and reports how it ended.
type Runner interface {
	// Name returns the runner's stable identifier (e.g. "local").
	Name() string
	// Run executes req under ctx and returns the exit code and any error.
	Run(ctx context.Context, req Request) Result
}

// Request is a ready-to-execute command for a runner.
//
// Stdout/Stderr meaning differs by runner:
//   - The LOCAL runner wires these io.Writers directly to the child process so
//     the job service can stream output straight into stdout.log / stderr.log as
//     it is produced.
//   - REMOTE runners (peer-http, P7) do NOT resolve a local command. They
//     re-submit the original request (carried in Forward) to a peer bridge and
//     MIRROR the peer's log stream back into these same writers, so the local
//     job's stdout.log / stderr.log (and thus /logs, /stream and list) stay
//     transparently usable for the proxied job. Command/Args/WorkDir are unset
//     for remote runners (the peer resolves them with its own config). A remote
//     runner additionally uses Interactions (an InteractionSink) to bridge the
//     peer's running-job interactions (P9) onto the HOST job.
//
// Forward is nil for local jobs (the local runner ignores it) and set by the
// job service for remote-runner jobs.
type Request struct {
	// OnProcessStarted is a local-only observation of the direct child PID.
	// It is not part of Forward or any wire protocol.
	OnProcessStarted func(pid int)
	JobID            string
	WorkDir          string   // absolute host dir; the job service supplies a SafeJoin'd path
	LockPaths        []string // resolved directory lock paths selected by the job service
	Command          string
	Args             []string
	Env              map[string]string // agent-config env, layered over the process env
	Stdout           io.Writer         // child stdout sink / mirrored remote stdout (see type doc)
	Stderr           io.Writer         // child stderr sink / mirrored remote stderr (see type doc)

	// Mask, when non-nil, replaces the job's granted secret values in text the
	// runner persists itself (the ACP runner's acp.jsonl events). Local-only like
	// OnProcessStarted: it is never part of Forward or any wire protocol.
	Mask func(string) string

	// Interactive requests a pty-backed run. Cols/Rows are the initial terminal
	// size in character cells; zero values let the runner apply its defaults.
	Interactive         bool
	Cols                int
	Rows                int
	ExitKeys            []string // ordered literal PTY input on cancellation
	ExitGraceSec        int      // <= 0 uses the PTY runner's 8s default
	SessionStoreGlob    string   // execution-machine glob for a non-injected CLI session
	SessionStoreIDRegex string

	// InitialInput is text the pty runner writes to the interactive child's stdin
	// once its terminal is ready — after the FIRST output and then a quiet window,
	// so a TUI has drawn its prompt before the text arrives (session relay §9.1 B:
	// the takeover job's first message). "" = nothing is written. Only the pty
	// runner reads it; every other runner ignores it.
	InitialInput string
	// InitialInputQuietMs is that quiet window in milliseconds (0 = the runner's
	// default, resolved from session.takeover_input_delay_ms by the job service).
	InitialInputQuietMs int
	// Stdin is text written to a NON-interactive command's standard input, then EOF
	// (the local runner; the pty runner ignores it — use InitialInput there).
	Stdin string

	// AllowDetach (the job's --allow-detach) tells the local runner not to contain the
	// command's process tree: descendants survive the job's end, timeout and cancel.
	AllowDetach bool

	// EnvDeny / EnvAllow are SEC-01's env-privacy decision for this job, resolved by
	// the job service from the process's own config (server.job_env_denylist) and the
	// project's (projects.<k>.job_env_allow). Every runner that spawns a child filters
	// the INHERITED environment through them (util.EnvironWithout), so a job never
	// starts with the serve process's bearer token in its environment unless an
	// operator deliberately allowed that key for the project. Env is not filtered: it
	// is the caller's own written-down config.
	EnvDeny  []string
	EnvAllow []string
	// EnvDenyExtra is an internal additive policy for trusted worker dispatches;
	// it is never caller input or persisted job state.
	EnvDenyExtra []string

	// Forward carries the original (pre-resolution) request a remote runner
	// re-submits to a peer bridge. Nil for local jobs.
	Forward *Forward
	// ResultDir is the HOST job's result directory, set for remote jobs only: the
	// ws-worker runner appends the worker's mirrored acp.jsonl under it
	// (ACPArtifactPath, gofer-e2x7). A local runner never reads it — the acp runner
	// gets its own result dir on ACPRequest.
	ResultDir string

	// Uploads / Collect are the job's file-transfer steps (XFER-01 X2), already
	// resolved by the job service. The EXECUTING machine carries them out (its cwd is
	// the only one that matters): it places each staged upload in the job's cwd BEFORE
	// the agent starts, and matches the collect globs there AFTER the job ends. A
	// remote job's copies ride the Forward instead (a worker's own job service runs
	// them on its machine).
	Uploads []XferUpload
	Collect []string

	// Skills / SkillsResolved are JOB-10's resolved skill binding for THIS request.
	// Skills is the decided list (config.EffectiveSkills); SkillsResolved is the
	// dispatch-side marker: true means the submitting machine already resolved it, so
	// the executing machine must NOT re-union the binding against its own config (a
	// worker's library may hold a different set, and re-deriving would mount skills
	// the hub never chose). False on a local job that has not been through resolution
	// yet, which is the pre-JOB-10 reading.
	Skills         []string
	SkillsResolved bool

	// Verify / VerifyTimeoutSec are the job's验证步骤 (SUP-01 B), already resolved by
	// the job service (project default + --no-verify). The LOCAL runner does not read
	// them: the job service runs the step itself right after Run returns, on this
	// machine and in this WorkDir/Env — which is why they are on the request the job
	// service built rather than on the Forward (a remote job's step runs on the
	// EXECUTING machine and travels in Forward).
	Verify           []string
	VerifyTimeoutSec int

	// Interactions bridges a peer's running-job interactions onto the host job.
	// Nil for local jobs; set by the job service for remote runners so a peer's
	// interactions surface on the host job (see InteractionSink).
	Interactions InteractionSink

	// Approvals lets a runner RAISE an approval request of its own — an interaction of
	// type permission — and block until it is answered (GATE-01 §1). The acp runner
	// uses it for a tool call the project's approval policy will not auto-approve; nil
	// means the executing side has no interaction surface, and a runner that needs one
	// must refuse to run the gated action rather than approve it silently.
	Approvals ApprovalSink

	// OnRendered (nil-safe) is invoked by a remote runner with the rendered command
	// as soon as the executing machine reports it, so the host can show WHAT is
	// running immediately (G1). The host cannot render a remote agent's argv itself
	// (it lacks that worker's agent config), so a worker/peer reports it out-of-band.
	// Local runs set the rendered command inline and leave this nil.
	OnRendered func(rendered string)
	// OnStarted is called by a remote runner when the execution machine has
	// actually begun running the job (after its own queue). Local runners leave it nil.
	OnStarted func()
	// OnStartedAt is the timestamped form of OnStarted. A terminal remote result
	// may use this as a last-chance start notification when a fast job finishes
	// before the periodic started status frame is sent.
	OnStartedAt func(startedAt int64)
	// OnSessionStatus mirrors protocol-v13 remote ACP turn state onto the host job.
	OnSessionStatus func(wsproto.Status)

	// OnSuspend (nil-safe) is invoked by a remote runner when the executing machine's
	// connection dropped but the job is being HELD for a possible reconnect (RECOV-01)
	// instead of failed: the host job moves to `recovering` and keeps its timeout
	// running. Local runs leave it nil.
	OnSuspend func(reason string)
	// OnResume (nil-safe) is called when that connection came back and the executing
	// machine still runs the job: the host job returns to `running` (RECOV-01). It
	// must be safe to call after a terminal signal (it is a no-op then). Local runs
	// leave it nil.
	OnResume func()

	// OnDispatchedWorker (nil-safe) is invoked by a remote runner the moment it has
	// committed the job to a resolved target — after the sink is registered and the
	// worker proven online, before the dispatch frame is written (RECOV-01 R4). It
	// carries the RESOLVED worker_id (explicit, label-selected, or the runner's
	// configured default — the D4 fallback the request itself never names) plus that
	// connection's process instance id, so the host row records which worker PROCESS
	// owns the job. Only the same instance may later ADOPT the job after a serve
	// restart. Local runs leave it nil.
	OnDispatchedWorker func(workerID, instanceID string)

	// ACP carries the inputs of an acp-agent job (prompt, event-stream directory,
	// MCP servers, permission policy). It is set by the job service when the
	// resolved agent is type acp-agent, and the acp runner is the only runner that
	// reads it. Nil for every other job.
	ACP *ACPRequest

	// OnJobEvent (nil-safe) lets a runner record a job lifecycle event (e.g. the acp
	// runner's job.permission_* / job.acp_summary rows) on the job. The job service
	// wires it to its event log; the runner never touches the store itself.
	OnJobEvent func(eventType string, detail map[string]any)

	// OnWorkerJobEvent (nil-safe) is OnJobEvent for an event a WORKER mirrored with its
	// per-job sequence number (protocol v30): the job service records it only when seq
	// is above the highest already applied, so a replay after a reconnect adds no row and
	// fires no notification. WorkerEventSeq returns that highest applied seq (the cursor
	// the hub echoes in the resume ack). Only the remote worker runner reads them.
	OnWorkerJobEvent func(eventType string, detail map[string]any, seq int64)
	WorkerEventSeq   func() int64

	// Meter, when non-nil, is the job's budget meter (N2 §B GATE-02): a runner that
	// observes the agent's accounting itself (the acp runner) feeds it; it is also wired
	// into the ndjson capture by the job service. Local-only, never on the wire. nil =
	// no budget.
	Meter *BudgetMeter
}

// ErrSessionEndRequested is what a resident ACP session's OnTurnStart returns when the
// session was ended (not cancelled) while it waited to start the next turn: the runner
// ends the session as a manual end instead of failing it.
var ErrSessionEndRequested = errors.New("session end requested before the next turn")

// TurnNotStartedError is what OnTurnStart returns when the turn was NOT started and the
// session should go back to waiting for input (the prompt is not sent). Reason is the
// visible explanation written to the session's event stream.
type TurnNotStartedError struct{ Reason string }

func (e *TurnNotStartedError) Error() string { return "turn not started: " + e.Reason }

// ACPRequest is the acp-agent payload of a runner.Request: everything the acp
// runner needs beyond the process argv (Command/Args/WorkDir/Env) and the log
// writers.
type ACPRequest struct {
	// Prompt is the turn's prompt text (sent as one text content block).
	Prompt string
	// SessionCommands keeps one ACP process alive for subsequent prompts. Nil means
	// the existing one-turn job. The job service owns admission and the channel.
	SessionCommands <-chan SessionCommand
	OnSessionReady  func(string)
	// OnImageCapability reports whether the agent advertised promptCapabilities.image.
	// It is called once per session, before OnSessionReady (initialize runs on every
	// start, including a session/load recovery, so the fact is re-learned each time).
	OnImageCapability func(bool)
	// OnLoadCapability reports whether the agent advertised agentCapabilities.loadSession,
	// i.e. whether the session can be reloaded by a later process. Called with
	// OnImageCapability.
	OnLoadCapability func(bool)
	OnTurnStart      func() error
	// TurnNote, when set, is called right after OnTurnStart succeeded, with the prompt of that
	// turn, and returns text put in front of it ("" = nothing).
	TurnNote             func(prompt string) string
	OnTurnEnd            func(string) error
	OnAwaitInput         func() error
	TurnTimeoutSec       int
	IdleTimeoutSec       int
	MaxSessionSec        int
	IdleDeadlineAt       int64
	MaxSessionDeadlineAt int64
	AppendEvents         bool
	InitialTurnNo        int
	// ResultDir is the job's result directory; the runner writes its structured
	// event stream to <ResultDir>/artifacts/acp.jsonl.
	ResultDir string
	// Approval is the RESOLVED approval policy of this job (GATE-01 §1): the project's
	// approval block tightened by the agent's acp.permission_policy
	// (config.Config.EffectiveApproval), defaults applied. It is the runner's ONLY
	// input for session/request_permission — the agent's raw permission_policy is
	// folded in by the resolver, so a stricter policy can never be lost in transit —
	// and Mode off reproduces the S0 auto-allow.
	Approval config.ApprovalConfig
	// MCPServers are advertised to the agent in session/new.
	MCPServers []ACPMCPServer
	// MailResident marks the gofer mailbox's resident 收件会话 (mail.agents.<name>): the
	// gate auto-allows its call to gofer_session_mail_reply, so answering a letter does
	// not park on a human. Everything else stays gated (gofer-sh7r).
	MailResident bool
	// LoadSessionID, when non-empty, is the agent session this job CONTINUES: the
	// runner calls session/load{sessionId} instead of session/new (ACP-01 S2). It is
	// filled only for a resume (JobRequest.ResumedFrom set) — a plain job that carries
	// a session_id binds to it without replaying the agent's history. An agent that
	// does not advertise agentCapabilities.loadSession fails the job rather than
	// silently running the prompt in a fresh, context-free session.
	LoadSessionID string
	// ModelID, when non-empty, is the model the job asked for (N1 §B): after the
	// session is opened and BEFORE the first prompt the runner selects it through the
	// protocol (a session config option of category "model", else session/set_model).
	// An agent that exposes neither, or does not offer this id, fails the job with an
	// explicit error rather than answering with a model nobody asked for.
	ModelID string
	// ReadOnlyModeID, when non-empty, switches the session into this agent mode
	// (session/set_mode) BEFORE the prompt turn (bd h-aii-0ql3): it is the operator's
	// acp.modes.read_only mapping, and admission has already refused the job when the
	// agent maps none. When the session reports availableModes and this id is not
	// among them, the run fails instead of prompting in a writable mode.
	ReadOnlyModeID string
	// SessionModeID, when non-empty and no ReadOnlyModeID is set, switches the session into
	// this agent mode before the prompt turn exactly like ReadOnlyModeID does (the job's
	// permission tier maps to the agent's acp.modes.ask). The same rule applies: an id the
	// agent does not offer fails the run instead of being guessed past.
	SessionModeID string
	// LogThoughts keeps the agent's thinking in the job's logs (bd h-aii-7kja ②):
	// true (the default) writes the coalesced thought line to stderr and acp.jsonl,
	// false keeps the run's logs free of it. config.ACPConfig.LogsThoughts is the
	// reader of the operator's `agents.<k>.acp.log_thoughts`.
	LogThoughts bool
	// ClaudeSettingsEnv lets the runner seed the agent's environment from claude's
	// user settings file before it starts the process (F14): the `env` block's keys
	// that neither the process environment nor Env already define, minus SEC-01's
	// denied ones. config.ACPConfig.InheritsClaudeSettingsEnv is the reader of the
	// operator's `agents.<k>.acp.claude_settings_env`; the value is read on the
	// EXECUTING machine (the runner is where the ACP process starts).
	ClaudeSettingsEnv bool
	// OnTurnNeedsReply is called after OnTurnEnd with whether the turn's final message
	// ended with the needs-reply marker line (the runner has already left that line out
	// of the logs).
	OnTurnNeedsReply func(bool)
}

// SessionCommand is one message or a graceful end for a resident ACP job.
type SessionCommand struct {
	Prompt string
	// Images are sent after the Prompt text, in order, as ACP image content blocks.
	// Only set for an agent that advertised promptCapabilities.image (the job layer
	// gates it); the runner refuses them otherwise.
	Images []ImageInput
	End    bool
}

// ImageInput is one image attached to a resident-session prompt: its media type and
// raw (not base64) bytes.
type ImageInput struct {
	Mime string
	Data []byte
}

// ACPMCPServer is one MCP server advertised to an acp-agent through session/new.
type ACPMCPServer struct {
	Name    string
	Command string
	Args    []string
	Env     map[string]string
	// Type is "" / stdio (Command/Args/Env) or http (URL/Headers, MCP-06); an http
	// server is only sent to an agent whose mcpCapabilities.http is true.
	Type    string
	URL     string
	Headers map[string]string
}

// ApprovalOption is one choice offered for an approval request, mirroring an ACP
// permission option (session/request_permission.options).
type ApprovalOption struct {
	// ID is the ACP optionId — what an answer selects.
	ID string
	// Label is the agent's human-facing name for the option.
	Label string
	// Kind is the ACP option kind: allow_once|allow_always|reject_once|reject_always.
	Kind string
}

// ApprovalToolCall is the tool call an approval request is about (ACP toolCall,
// reduced to what an approver needs).
type ApprovalToolCall struct {
	ID              string
	Title           string
	Kind            string
	Locations       []string
	RawInputSummary string
}

// ApprovalRequest is one approval gate request (GATE-01 §1): the tool call an agent
// wants to run, the options the agent offered for it, and why the gate stopped it.
type ApprovalRequest struct {
	// Prompt is the question shown to the approver.
	Prompt string
	// Options are the agent's own options, verbatim and in its order.
	Options []ApprovalOption
	// ToolCall is the gated tool call (nil when the agent sent none).
	ToolCall *ApprovalToolCall
	// PolicyHint is the human-readable rationale, e.g. "ask: kind=edit".
	PolicyHint string
	// TimeoutSec is how long this request may wait for an answer (0 = no deadline).
	// The sink stamps it onto the raised interaction so an answerer can show a
	// countdown: the deadline is the one the runner will actually honour.
	TimeoutSec int
	// OnRaised (nil-safe) is invoked EXACTLY ONCE, synchronously, with the interaction
	// id as soon as the request is visible to approvers — before the call starts
	// waiting. That is where a caller records its "a human is needed" event or
	// notification; emitting it after the wait would announce an approval nobody can
	// act on any more.
	OnRaised func(interactionID string)
}

// ApprovalOutcome is the approver's decision.
type ApprovalOutcome struct {
	// Answer is the chosen optionId ("" when the request was cancelled instead of
	// answered — the caller decides what a cancellation means).
	Answer string
	// By is the interaction's answered_by attribution (human / agent:<id> /
	// auto:<policy> / hook:<name>); "" for an unattributed or cancelled answer.
	By string
	// Auto is true when a decision hook answered without raising a human prompt.
	Auto bool
}

// ApprovalSink raises an approval request on a job and blocks until it is answered or
// ctx ends. The implementation is the job service (an interaction of type permission);
// the interface lives here so runner implementations need not import job. A ctx that
// ends (the gate's own deadline or the job's) MUST leave no pending interaction behind.
type ApprovalSink interface {
	RequestApproval(ctx context.Context, req ApprovalRequest) (ApprovalOutcome, error)
}

// RemoteInteractionOption mirrors a peer interaction option without importing the
// job package (runner must stay cycle-free: job imports runner).
type RemoteInteractionOption struct {
	Value string
	Label string
	// ID / Kind carry a permission interaction's ACP option identity and kind
	// (GATE-01 §1); "" for every other interaction.
	ID   string
	Kind string
}

// RemoteInteraction is a peer-raised interaction a remote runner surfaces to the
// host job via an InteractionSink. Fields mirror job.Interaction's wire shape.
type RemoteInteraction struct {
	ID      string
	Type    string
	Prompt  string
	Options []RemoteInteractionOption
	// ToolCall / PolicyHint carry a type=permission interaction's approval detail
	// (GATE-01 §1); nil/"" for every other interaction, as does ExpiresAt (the
	// approval deadline, unix seconds, 0 = none).
	ToolCall   *RemoteInteractionToolCall
	PolicyHint string
	ExpiresAt  int64
}

// RemoteInteractionToolCall mirrors job.InteractionToolCall for the same
// cycle-free reason as RemoteInteractionOption.
type RemoteInteractionToolCall struct {
	ID              string
	Title           string
	Kind            string
	Locations       []string
	RawInputSummary string
}

// InteractionSink lets a remote runner bridge a peer's running-job interactions
// into the HOST job: Open records the interaction on the host job (host ->
// pending_interaction) and returns a channel delivering the host-side answer once
// the user answers it; the runner then forwards that answer to the peer. The
// channel is closed WITHOUT a value if the host job ends / ctx is cancelled before
// an answer. Open must be idempotent-safe for a repeated interaction id.
type InteractionSink interface {
	Open(ctx context.Context, it RemoteInteraction) (<-chan string, error)
}

// Forward carries the original (pre-resolution) request a remote runner needs to
// re-submit to a peer bridge (peer resolves agent/cwd/command with its own
// config). Nil for local jobs; the local runner ignores it.
type Forward struct {
	ProjectKey   string
	Agent        string
	PeerRunner   string // runner to use on the peer; default "local"
	Prompt       string
	AgentArgs    []string
	ReadDirs     []string
	Model        string         // N1 §B: the executing machine renders ITS agent's model_args
	FromSession  string         // gofer-f4z8: the executing machine renders ITS agent's from_session_args
	Budget       *config.Budget // N2 §B: decided spend ceiling the EXECUTING machine meters; nil = unlimited
	SystemPrompt string
	Cmd          []string
	Cwd          string // ORIGINAL relative cwd; peer SafeJoins against ITS project
	// Worktree (WT-01) asks the EXECUTING machine to run the job in a managed git
	// worktree of ITS project checkout (the peer SafeJoins Cwd against its own
	// project root and then maps it into the worktree). WorktreeBase is the base ref
	// (empty = the executing checkout's HEAD). The project-level worktree_default is
	// already resolved into Worktree by the submitting service, so the executor never
	// re-derives a default from its own config.
	Worktree     bool
	WorktreeBase string
	// WorktreeName / WorktreeBranch are the caller's --worktree-name and --branch
	// (2026-10-21 design 一). The EXECUTOR renders the project's worktree.dir/branch
	// templates with them, so the name override has to travel with a dispatched job.
	WorktreeName   string
	WorktreeBranch string
	// Ref is the commit the EXECUTING machine checks out in a TEMPORARY detached
	// worktree for this job (design 一·3 `ref:`). The submitting side resolved the
	// spec's ref to a full sha, so every fan of a step checks out the same commit. The
	// executor fetches the commit if its checkout lacks it, runs the job there and
	// removes the checkout when the job ends. Mutually exclusive with Worktree.
	Ref string
	// Env is the job's extra environment (a workflow step / fan `env`), layered over
	// the executor's process env. It travels in Dispatch.Env, so a worker below
	// wsproto.JobEnvMinProtocolVersion is refused rather than given a job that runs
	// without its variables.
	Env         map[string]string
	TimeoutSec  int
	Interactive bool
	Cols        int
	Rows        int
	// InitialInput / InitialInputQuietMs carry path B's priming text and quiet
	// window to the EXECUTING machine (session relay §9.1 B): the pty is started
	// there, so the text and the window the hub resolved must travel with the
	// dispatch instead of being re-derived from the worker's own config.
	InitialInput        string
	InitialInputQuietMs int
	// Stdin is text piped to the (non-interactive) command's stdin on the executing
	// machine (protocol v18).
	Stdin string
	// ResumeSourceAgent is an internal resume marker carried over trusted worker
	// dispatch so the worker validates the exec resume carrier against the source
	// agent. It is not part of the public HTTP job contract.
	ResumeSourceAgent string
	// SessionID / ResumedFrom (ACP-01 S2) carry a continuation to a remote executor:
	// ResumedFrom is the source job id (set only by ResumeJob) and SessionID the agent
	// session to LOAD. A remote runner sends them over Dispatch only when the request
	// really is a resume — a plain job that merely carries a session_id is not one.
	SessionID         string
	ResumedFrom       string
	AutoResumeAttempt int
	// ReadOnly (bd h-aii-0ql3) asks the remote executor to run the job in its own
	// read-only mode (cli-agent argv sandbox / acp-agent session/set_mode). The
	// executor validates it against ITS agent config, so an agent without a read-only
	// mode fails there with the explanation the host could not have produced.
	ReadOnly bool
	// PermissionTier is the job's approval tier (auto|ask|strict), applied by the executor's
	// own approval gate; "" = as configured.
	PermissionTier string
	// Hosted marks a persistent session that is never ended for being idle; the executor's own
	// Submit applies it (protocol v32).
	Hosted bool
	// AllowDetach lets the job's processes outlive it; the executor's own Submit applies it
	// (protocol v34).
	AllowDetach bool
	// WaitWorkerOnline makes the runner wait up to this long for the target worker to be
	// connected before it dispatches, instead of failing at once when it is offline. Set only
	// for the re-dispatch of a session whose worker process restarted (the new process may
	// still be registering); 0 = fail immediately, the default.
	WaitWorkerOnline time.Duration
	// NoRules is the caller's `--no-rules`: the executing machine must not add the
	// sections it renders itself (its declared tools, CFG-16). The rules were already
	// decided — and skipped — by the submitting machine.
	NoRules bool
	// RulesProjectPending asks the executing WORKER to read its own checkout's
	// `.gofer/RULES.md` and tracker prime and merge them into the hub-rendered rules
	// section (order: library rules → project file → tracker prime). Rules carries the
	// hub-resolved library refs already in the section (with their body sizes) and
	// RulesMaxBytes is the total cap (server.rules_max_bytes) the worker must apply to
	// library + local rules alike. All three ride Dispatch only for a worker at
	// wsproto.RulesProjectMinProtocolVersion or above.
	RulesProjectPending bool
	RulesMaxBytes       int
	Rules               []wsproto.RuleRef
	// WorkerID is the resolved target worker for a runner=worker job (P2 dynamic
	// routing): the explicit req.WorkerID or the one auto-selected from labels.
	// Empty for peer-http forwards and for worker jobs that rely on the runner's
	// configured default worker (D4 fallback).
	WorkerID string
	// TodoID (SUP-01 C) is the hub's checklist item for this job, carried so the
	// execution machine's job row can DISPLAY it. The todo itself lives in the
	// hub's store, so the linkage is the hub's alone (JobRequest.TodoForeign) — a
	// peer re-submits without it and links its own nothing.
	TodoID string
	// Verify / VerifyTimeoutSec are the job's验证步骤 (SUP-01 B): the argv to run
	// AFTER the agent finishes normally, and its own deadline in seconds. The
	// EXECUTING machine runs it in its checkout with the job's env, because that is
	// where the work happened — the hub has no checkout to verify. Empty = no step
	// (an old hub never sets them, and an old worker ignores them; the hub refuses
	// the dispatch instead, see wsproto.VerifyMinProtocolVersion).
	Verify           []string
	VerifyTimeoutSec int
	// Uploads / Collect are the job's file-transfer steps (XFER-01 X2). The executor
	// owns the cwd they act on, so both travel to it: the uploads' staged ids (the
	// bytes are fetched over HTTP, this frame carries only the instruction) and the
	// collect globs. Empty on a job that carries no files, and absent entirely from a
	// pre-v9 hub's frame — such a hub never dispatches a job that needs them (see
	// wsproto.FileXferMinProtocolVersion).
	Uploads []XferUpload
	Collect []string
	// Skills (JOB-10) is the RESOLVED skill binding the executing machine mounts —
	// the union the hub decided, never re-derived there (the peer's own config names
	// a different library). The files travel as Uploads with Base=result_dir, so the
	// machine that owns the result dir writes them and renders the prompt list from
	// these names (决策 1). It is dropped for a peer below wsproto.SkillsMinProtocolVersion
	// (the hub dispatches without it and records job.skills_skipped instead of risking a
	// mount in the shared working tree).
	Skills []string
	// MCP are the job's registry MCP servers (MCP-06), resolved by the hub.
	MCP []wsproto.MCPSpec
	// ExclusiveDir / StallTimeoutSec are the JOB-11 / AUTO-05 execution policies the
	// submitting hub RESOLVED (server.dir_lock + the agent's max_concurrent/stall
	// knobs): the executing machine applies them instead of re-deriving its own from
	// its own config, exactly like TimeoutSec/Verify above. Pointers because "0 /
	// false" is a DECISION (no lock, no watchdog) that must not be confused with
	// "unresolved" — an old hub omits both keys and the executor falls back to its own
	// config. Additive/optional: a peer that predates them ignores the fields, which
	// only means these protections do not apply on that machine (nothing is corrupted
	// by running as before), so no protocol floor refuses the dispatch.
	ExclusiveDir    *bool
	StallTimeoutSec *int
	// DirWaitMaxSec (JOB-11, F12) is how long the EXECUTOR may leave this job queued on
	// the same-directory lock before failing it, in seconds (0 = no cap). It travels for
	// the same reason as ExclusiveDir: the lock is taken on that machine, and the
	// policy the hub resolved is what must apply there.
	DirWaitMaxSec *int
	// KeepDirLock rides the dispatch so a persistent session keeps its directory lock on
	// the executing machine while it waits for input.
	KeepDirLock bool
	// EnvDenyExtra is an internal trusted execution policy carried to workers.
	EnvDenyExtra []string
	// JobToken (SEC-01) is the job-scoped credential the HUB minted for this job. The
	// ws-worker runner puts it on the dispatch frame (protocol ≥ 11) and the worker's
	// own job service injects it as GOFER_JOB_TOKEN, which is what lets a job talk to
	// the hub after the inherited server token is gone. It is deliberately NOT
	// serialisable: peer-http posts this whole struct to another gofer
	// (`POST /v1/jobs`), and a credential minted by this hub must never travel to an
	// unrelated peer. A peer-http job therefore runs with no job credential — that
	// transport has no field to carry one.
	JobToken string `json:"-"`
	// Session fields are carried only by the ws-worker transport in protocol v13.
	// Peer-http remains a one-shot transport and rejects session jobs.
	Session        bool
	IdleTimeoutSec int
	MaxSessionSec  int
	// Messenger is an additive worker dispatch hint. Old workers ignore it and
	// execute Cmd, the explicitly retained v13 fallback.
	Messenger *MessengerDispatch
}

// MessengerDispatch mirrors the wire payload without making runner depend on
// wsproto. The worker runner projects it at the transport boundary.
type MessengerDispatch struct {
	// Op is "" / "send" (forward Command's prompt) or "list_agents" (v16).
	Op          string
	SessionName string
	Command     []string
	Cwd         string
	TimeoutSec  int
	IdleSec     int
}

// XferUpload is one staged file a job takes with it (XFER-01 X2): the id of a
// transfer already staged on the hub and the path it must be placed at on the
// EXECUTING machine, relative to Base.
type XferUpload struct {
	// XferID is the staging-area id (the payload itself rides HTTP).
	XferID string `json:"xfer_id"`
	// Dest is the destination path on the executing machine, relative to Base.
	Dest string `json:"dest"`
	// Base is the directory Dest is relative to: "" / "cwd" is the job's working
	// directory (the pre-JOB-10 reading, and what every ordinary --upload uses), and
	// "result_dir" is the job's own result directory (a skills mount, which must
	// never land in the shared checkout). It only reaches a peer at
	// wsproto.SkillsMinProtocolVersion or above — see splitSkillUploads.
	Base string `json:"base,omitempty"`
}

// Result is the outcome of a single Run. ExitCode is the process exit status
// (or a synthetic non-zero when the process could not start / was killed); Err
// carries the underlying error when execution failed or the context ended. The
// job service maps ExitCode/Err plus the context reason to a job status.
//
// Outcome is the P4 remote-capture channel: a LOCAL runner leaves it nil (the
// job service then captures产出 from its own result dir / DB — P1–P3). A REMOTE
// runner (worker / peer-http) executed the job on another machine, so it carries
// the产出 captured there back to the host job here; the job service detects a
// non-nil Outcome and applies it directly instead of scanning a (远端) result dir
// the host does not own (design §6.6 / D6).
type Result struct {
	ExitCode int
	Err      error
	// TimedOut is set when a remote executor reports its own execution deadline.
	// It avoids a race with the host's delayed timeout context.
	TimedOut bool
	// Outcome, when non-nil, carries产出 captured on a remote execution machine
	// (worker / peer). Nil for local jobs. See Outcome doc.
	Outcome *Outcome
	// SessionID is a session identifier an execution-local runner learned out of
	// band from the process it ran — today the acp runner's sessionId, which the job
	// row records so `job resume` has a uniform entry point. Empty when the runner
	// has none (local, remote: a remote's session id travels in Outcome).
	SessionID string
	// StopReason is the acp runner's session/prompt stopReason. It is empty for
	// runners with no such notion; the job row records it when set.
	StopReason       string
	SessionEndReason string
	// Usage is the token/cost accounting an execution-local runner learned from the
	// process it ran — today the acp runner's accumulated usage_update tally
	// (SUP-01 E). Nil when the runner has none (local exec, and the ndjson/codex
	// captures, which run inside the job service rather than in a runner).
	Usage *Usage
}

// Outcome is the产出与审计 payload a REMOTE runner回传 from the execution machine
// to the host job (P4, design §6.6). v1 carries only清单+小结果: the rendered
// command, the structured result.json, the diff摘要 and the artifacts清单
// METADATA — the大产物文件本身留 worker 侧/共享盘, NOT inlined here (D6).
//
// Artifacts is carried as raw JSON (the `[]ArtifactItem` manifest the execution
// machine already serialised) so the runner package stays a cycle-free leaf: the
// job package owns ArtifactItem and imports runner, never the reverse. The job
// service applies it verbatim into the jobs.artifacts_json column.
type Outcome struct {
	RenderedCommand  string          `json:"rendered_command,omitempty"`
	ResultJSON       string          `json:"result_json,omitempty"`
	DiffSummary      string          `json:"diff_summary,omitempty"`
	UncommittedFiles []string        `json:"uncommitted_files,omitempty"`
	UncommittedCount int             `json:"uncommitted_count,omitempty"`
	Artifacts        json.RawMessage `json:"artifacts,omitempty"` // []ArtifactItem 清单元数据(JSON)
	// Source marks WHERE the job actually ran: "worker:<id>" or "peer:<name>"
	// (empty for local). It is persisted (jobs.source) and surfaced so the详情
	// can标注 "在 worker w-xxx / peer X 执行" (P4-c).
	Source string `json:"source,omitempty"`
	// SessionID is the底层 agent CLI 会话标识 the EXECUTION machine captured/injected
	// for this job (P3). The remote runner (worker/peer) ran its own P1
	// captureOutcomes against its local JobResult, so this carries that machine's
	// SessionID back to the host (applyOutcome → entry.result.SessionID), enabling
	// `job resume` / `list --session` for remotely-executed jobs. Empty = the
	// remote produced no session id (unsupported agent / not captured).
	SessionID string `json:"session_id,omitempty"`
	// SessionEndReason is why the execution machine's resident session ended (v32).
	SessionEndReason string `json:"session_end_reason,omitempty"`
	// WT-01: the managed worktree the job ran in — recorded on the EXECUTION machine
	// (it owns that path), so a host row for a runner=worker/peer job still shows
	// where the deliverable branch lives. All empty/0 for a non-worktree job and for
	// an old worker that never sends them (host fields stay empty).
	WorktreePath    string `json:"worktree_path,omitempty"`
	WorktreeBranch  string `json:"worktree_branch,omitempty"`
	WorktreeBaseSHA string `json:"worktree_base_sha,omitempty"`
	WorktreeHeadSHA string `json:"worktree_head_sha,omitempty"`
	CommitsAhead    int    `json:"commits_ahead,omitempty"`
	// BaseSHA / Commits are the SUP-01 C提交采集: the commit the job started from
	// and the commits it produced (newest first), captured on the execution machine
	// — the host has no checkout there, so both travel with the outcome.
	BaseSHA string   `json:"base_sha,omitempty"`
	Commits []Commit `json:"commits,omitempty"`
	// Verify is the job's验证步骤 result (SUP-01 B). The step runs on the EXECUTION
	// machine (it owns the checkout being verified), so its structured result travels
	// back here; nil = the job had no verify step (or the worker predates it — the
	// hub refuses such a dispatch rather than running a step it can no longer trust).
	Verify *VerifyResult `json:"verify,omitempty"`
	// Usage is the token/cost accounting the EXECUTION machine captured for this job
	// (SUP-01 E): an agent's own numbers live in the log stream / stderr tail over
	// there, so they travel with the outcome like the commits and the verify verdict.
	// Nil = that machine captured none.
	Usage *Usage `json:"usage,omitempty"`
	// Xfer is the job's file-transfer summary as the EXECUTION machine computed it
	// (XFER-01 X2): which uploads it placed and which files its collect globs matched.
	// It travels with the rest of the outcome because the host has no cwd there — and
	// it is what the host's row shows (`xfer_json`) and what tells the hub which
	// collected files to PULL. Nil = the job carried no files.
	//
	// Raw JSON for the same reason as Artifacts: the job package owns the summary
	// type, and runner stays a cycle-free leaf. The job service unmarshals it into
	// job.XferSummary.
	Xfer json.RawMessage `json:"xfer,omitempty"`
	// Rules is the full list of rules the EXECUTING worker injected (hub-rendered
	// library rules plus the project file and tracker prime read from its checkout).
	// Nil = not reported (an old worker, or a run where the rules were fixed by the
	// hub alone); the hub then keeps the library refs it resolved itself.
	Rules []wsproto.RuleRef `json:"rules,omitempty"`
}

// VerifyResult is the outcome of one job's verify step (SUP-01 B): the argv that
// ran, how it ended and how long it took. It lives in the runner package — not in
// job — because it is carried across the wire by Outcome (job imports runner, so the
// job package aliases this type: job.VerifyResult).
type VerifyResult struct {
	// Command is the argv as submitted (element-wise, never a shell join).
	Command []string `json:"command,omitempty"`
	// Status is passed|failed|timeout|skipped.
	Status string `json:"status"`
	// ExitCode is the step's exit status (-1 when it did not end on its own: a
	// timeout, or a job cancelled while the step ran). 0 for skipped/passed.
	ExitCode int `json:"exit_code"`
	// DurationMs is how long the step ran, in milliseconds (0 for skipped).
	DurationMs int64 `json:"duration_ms"`
	// Reason explains a non-obvious status, e.g. why the step was skipped
	// ("agent failed") or why it timed out.
	Reason string `json:"reason,omitempty"`
}

// Verify step statuses (VerifyResult.Status).
const (
	// VerifyPassed: the step ran and exited 0 — the job keeps its status.
	VerifyPassed = "passed"
	// VerifyFailed: the step ran and exited non-zero — the job fails (or parks in
	// needs_review when a human is asked to rule on the delivery).
	VerifyFailed = "failed"
	// VerifyTimeout: the step exceeded its own deadline and was killed.
	VerifyTimeout = "timeout"
	// VerifySkipped: the step never ran because the agent did not finish normally
	// (failed / cancelled / timed out) — the agent's outcome is the job's outcome.
	VerifySkipped = "skipped"
)

// Commit is one commit the execution machine captured for a job (SUP-01 C):
// abbreviated sha + subject line, as `git log --oneline` prints them.
type Commit struct {
	SHA     string `json:"sha"`
	Subject string `json:"subject"`
}
