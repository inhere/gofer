// Package mcpserver exposes the gofer control plane as a stdio MCP server
// (plan P8). It reuses the same job.Service / project / agent registries as the
// HTTP control plane, so the MCP tools never duplicate execution logic — they
// are a thin, structured-IO wrapper over the existing contracts.
//
// All tool input/output structs use snake_case json tags: the SDK infers the
// tool input/output JSON schema from these tags, so the MCP schema stays aligned
// with the HTTP API field names (e.g. project_key, exit_code, result_dir).
//
// This package must NOT import internal/commands (commands wires mcpserver into
// the `mcp` CLI command, so importing back would create a cycle). It depends only
// on internal/job, internal/project, internal/agent, internal/store and
// internal/jobstore (plan grouping views).
package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/inhere/gofer/internal/agent"
	"github.com/inhere/gofer/internal/client"
	"github.com/inhere/gofer/internal/job"
	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/project"
	"github.com/inhere/gofer/internal/store"
	"github.com/inhere/gofer/internal/template"
)

// defaultLogTailBytes caps a tail_log response when the caller passes max_bytes
// <= 0 (whole-file is intentionally not the default to avoid huge payloads over
// stdio). It mirrors the HTTP log endpoint cap (httpapi.maxLogTailBytes).
const defaultLogTailBytes = 256 * 1024

// New builds an MCP server whose gofer_* tools are backed by the given Backend
// (localBackend for the in-process standalone path, clientBackend for forwarding
// to a central serve — E28). Handlers own input validation + view projection;
// the Backend owns the actual backend access. The server is returned
// unconnected; call Run (or Serve) to start serving over a transport.
func New(b Backend) *mcp.Server {
	return newServer(b, "")
}

// newServer builds the MCP server.
// scoped (xu64.15): "" = operator (all tools, all projects — 向后兼容); a non-empty
// project key confines the server to one project. Three tool-boundary effects:
//   - 收窄: list_projects returns only the scoped project; run_job defaults/enforces
//     project_key == scoped.
//   - 隐藏 (operator-only): create_plan/attach_job are NOT registered under a scope.
//   - 放行: the by-id get_*/interaction/mailbox tools are unchanged.
//
// This is a mis-touch guard, NOT authz (设计§7): the central serve still admits
// every project — scoping only shapes what THIS thin client surfaces.
func newServer(b Backend, scoped string) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "gofer", Version: "v1"}, nil)

	// MCP-05 阶段 B: a LEADER job's MCP (GOFER_LEADER_PLAN is exported by the job service
	// for that job only) is narrowed to the leader whitelist — it may talk in the thread,
	// read the plan, move an item to ready|skipped, arm a wakeup and ask a human, and it
	// gets nothing else (no run_job, no plan authoring, no review, no cancel, no config).
	// The surface is built from the environment the SERVER set, so an agent cannot widen
	// it by asking.
	if strings.TrimSpace(os.Getenv(envLeaderPlan)) != "" {
		registerLeaderTools(s, b)
		return s
	}
	// W2b: the steward's session gets its own narrowed surface the same way (and its server
	// credential is default-deny besides).
	if stewardMode() {
		registerStewardTools(s, b)
		return s
	}
	// gofer_ask: a resident session's own gofer MCP carries only the question tool and
	// its own outcome report (gofer_submit_result: own job only, recorded, never acted
	// on — a session can run a plan item too); the resident mailbox session keeps its
	// full surface and gains gofer_ask.
	if mailResidentMode() {
		registerGoferAsk(s, b)
		registerTeamTools(s, b)
	} else if goferAskMode() {
		registerGoferAsk(s, b)
		registerTeamTools(s, b)
		registerSubmitResultTool(s, b)
		return s
	}

	addGoferTool(s, &mcp.Tool{
		Name:        "gofer_list_projects",
		Description: "List the registered projects and their agent/runner allowlists.",
	}, listProjectsHandler(b, scoped))

	addGoferTool(s, &mcp.Tool{
		Name:        "gofer_list_agents",
		Description: "List the configured/built-in agents with their availability probe.",
	}, listAgentsHandler(b))

	addGoferTool(s, &mcp.Tool{
		Name:        "gofer_run_job",
		Description: "Submit an agent/exec job in a project and return its initial state (status, id). Set plan_id to group it under a plan. Set budget {max_tokens (input+output+cache), max_cost_usd, max_turns (model requests)} to cap its spend: the job is killed and fails with failure_class=budget when a limit is crossed (0/omitted = unlimited; the agent must report readable usage). Inside budget, agent_tokens / agent_cost_usd are a SOFT budget the agent enforces on itself (it winds the run up and reports; set them below the hard max_*): only agents with an agent_budget mapping (e.g. suga) take them, any other agent is refused. Set from_session=<session id> to open a NEW agent session that inherits an earlier session's context (cli-agent with from_session_args only; not combinable with a resume). Timeout_sec above the applicable limit is clamped, reported in the result (timeout_sec, requested_timeout_sec, timeout_clamped, timeout_limit_source project|server, timeout_limit_key); set strict_timeout=true to refuse instead. Set hold=true (with hold_reason, optional hold_timeout_sec) for an outward or irreversible step (e.g. git push) your own permissions stop: the job parks in awaiting_approval and runs only after a PERSON approves it in the web console — never approve it yourself; withdraw it with gofer_cancel_job. Set worktree=true (with worktree_base, worktree_name, worktree_branch_name — the HTTP body's fields) to run the job in a managed git worktree of the project checkout on its own branch instead of the shared checkout.",
	}, runJobHandler(b, scoped))

	addGoferTool(s, &mcp.Tool{
		Name:        "gofer_get_job",
		Description: "Get the current state of a job by id.",
	}, getJobHandler(b))

	addGoferTool(s, &mcp.Tool{
		Name:        "gofer_job_set",
		Description: "Set or clear a job title. A job credential may only change its own job.",
	}, setJobTitleHandler(b))

	addGoferTool(s, &mcp.Tool{
		Name:        "gofer_tail_log",
		Description: "Return the tail of a job's stdout/stderr log (capped at 256KB by default).",
	}, tailLogHandler(b))

	addGoferTool(s, &mcp.Tool{
		Name:        "gofer_get_job_transcript",
		Description: "Read a long job's record turn by turn, paged: outline (default) lists every turn with a preview, turns=A-B / head / tail return full turn text, search finds a literal substring; at most one mode. A response marked truncated carries next; pass it back as cursor (turn:offset) to continue.",
	}, jobTranscriptHandler(b))

	addGoferTool(s, &mcp.Tool{
		Name:        "gofer_cancel_job",
		Description: "Request cancellation of a running job and return its current state.",
	}, cancelJobHandler(b))
	addGoferTool(s, &mcp.Tool{
		Name:        "gofer_job_say",
		Description: "Send another message to the same resident ACP session job.",
	}, sessionJobSayHandler(b))
	addGoferTool(s, &mcp.Tool{
		Name:        "gofer_job_end",
		Description: "End a resident ACP session job and release its lock.",
	}, sessionJobEndHandler(b))
	addGoferTool(s, &mcp.Tool{
		Name:        "gofer_job_follow_up",
		Description: "Queue, list, or drop follow-up requests for a running job; queued requests continue its session when it ends.",
	}, jobFollowUpHandler(b))
	registerSubmitResultTool(s, b)

	// GATE-01 S3: an agent may REFUSE a delivery it judges unacceptable (with a reason,
	// and optionally hand the work back for another attempt), but it can never ACCEPT
	// one — there is deliberately no gofer_accept_job tool. Accepting is a human action
	// (web / CLI / HTTP /v1/jobs/{id}/accept).
	addGoferTool(s, &mcp.Tool{
		Name:        "gofer_reject_job",
		Description: "Reject a job awaiting human review (needs_review): record why it is unacceptable, and with resume=true start a continuation that uses the note as its prompt. Not for a job awaiting approval (hold): approving or rejecting that is a person's decision — withdraw your own held job with gofer_cancel_job.",
	}, rejectJobHandler(b))

	addGoferTool(s, &mcp.Tool{
		Name:        "gofer_get_interactions",
		Description: "List a job's running-time interactions (pending questions and their answers).",
	}, getInteractionsHandler(b))

	addGoferTool(s, &mcp.Tool{
		Name:        "gofer_answer_interaction",
		Description: "Answer a pending interaction on a running job so the agent can continue.",
	}, answerInteractionHandler(b))

	addGoferTool(s, &mcp.Tool{
		Name:        "gofer_punt_interaction",
		Description: "As a supervisor, mark a pending interaction as needing a human " + text(b, "mcp.term.leave_to_human") + ": leaves it pending for a person and stops the supervisor being re-woken for it. Use this instead of guessing when you can't safely answer.",
	}, puntInteractionHandler(b))

	addGoferTool(s, &mcp.Tool{
		Name:        "gofer_get_artifacts",
		Description: "List a finished job's captured artifact files (name/size/mtime under its result dir).",
	}, getArtifactsHandler(b))

	addGoferTool(s, &mcp.Tool{
		Name:        "gofer_get_result",
		Description: "Get a finished job's structured result.json content, as a raw JSON string.",
	}, getResultHandler(b))

	// SUP-01 P5: task-book templates — read the templates a project can be driven
	// with, then submit one with gofer_run_job's template/vars.
	addGoferTool(s, &mcp.Tool{
		Name:        "gofer_list_templates",
		Description: "List the task-book templates a project can be driven with (name/source/path/desc/vars). Submit one with gofer_run_job template=<name> vars={...}.",
	}, listTemplatesHandler(b, scoped))

	// E25: cross-job pending interactions, for a supervisor agent to discover
	// questions awaiting an answer (then answer via gofer_answer_interaction).
	addGoferTool(s, &mcp.Tool{
		Name:        "gofer_list_pending_interactions",
		Description: "List pending interactions across active jobs (for a supervisor agent to discover questions awaiting an answer).",
	}, listPendingInteractionsHandler(b))

	// Operator-only (xu64.15): plan authoring is a cross-project orchestration
	// concern, so a project-scoped MCP does NOT register these two tools.
	if scoped == "" {
		addGoferTool(s, &mcp.Tool{
			Name:        "gofer_create_plan",
			Description: "Create a lightweight plan grouping header and return it. Use plan_id from the result to attach jobs or submit jobs with plan_id set. Pass issue or work_item_id to link the plan to the flow of that issue / work item (the result's flow says what was linked and any hint). Without supervisor_session_id the plan is bound to the calling agent's own terminal session when gofer knows it (supervisor_note says so); pass no_supervisor=true to skip.",
		}, createPlanHandler(b))

		addGoferTool(s, &mcp.Tool{
			Name:        "gofer_attach_job",
			Description: "Attach an existing job to a plan by id. Returns the plan header.",
		}, attachJobHandler(b))

	}

	// Tag maintenance and filtered listing are available to both operator and
	// project-scoped MCP sessions; the server still applies its normal caller
	// authorization to writes.
	addGoferTool(s, &mcp.Tool{
		Name:        "gofer_update_plan_tags",
		Description: "Replace or remove a plan's tags and return the updated plan.",
	}, updatePlanTagsHandler(b))
	addGoferTool(s, &mcp.Tool{
		Name:        "gofer_set_plan_supervisor_session",
		Description: "Bind or clear the authenticated terminal session that supervises plan dispatches. Requires an authenticated HTTP-backed Gofer server.",
	}, setPlanSupervisorSessionHandler(b))
	addGoferTool(s, &mcp.Tool{
		Name:        "gofer_set_plan_notify",
		Description: "Turn a plan's end-notification switch on or off (on|off): with it on, every job the plan dispatches tells the plan's supervisor session that it ended, through the session messenger.",
	}, setPlanNotifyHandler(b))
	addGoferTool(s, &mcp.Tool{
		Name:        "gofer_set_plan_complete_on",
		Description: "Set when a plan's todos count as done (job|merge): job (default) = when the job finishes; merge = a worktree todo waits until its delivery lands (worktree merge or a merged delivery).",
	}, setPlanCompleteOnHandler(b))
	addGoferTool(s, &mcp.Tool{
		Name:        "gofer_list_plans",
		Description: "List plans, optionally requiring every tag and matching a title or id keyword.",
	}, listPlansHandler(b))

	addGoferTool(s, &mcp.Tool{
		Name:        "gofer_get_plan",
		Description: "Get a plan with its jobs and a live status roll-up {total,queued,running,done,failed}.",
	}, getPlanHandler(b))

	addGoferTool(s, &mcp.Tool{
		Name:        "gofer_add_todo",
		Description: "Add a todo to a plan. Omit job_id for a plain checklist item, or set it to bind the todo to a job run. The dispatch fields (assignee/project/template/vars/verify/review/runner/cwd/timeout_sec/model/budget) describe how the item runs once it turns ready; the item is created pending.",
	}, addTodoHandler(b))

	addGoferTool(s, &mcp.Tool{
		Name:        "gofer_update_todo",
		Description: "Update a todo by todo_id: move it along its lifecycle (status: pending|ready|doing|done|skipped — doing stamps started_at, done/skipped stamp done_at) and/or set a short outcome note, and/or set the dispatch fields (assignee/project/template/vars/verify/review/runner/cwd/timeout_sec/model/budget). A write that makes the item ready AND assigned dispatches it immediately (a job starts; the item turns doing). Returns the updated todo.",
	}, updateTodoHandler(b))

	addGoferTool(s, &mcp.Tool{
		Name:        "gofer_dispatch_todo",
		Description: "Dispatch a todo's assigned agent NOW, regardless of the item's status (the explicit fallback to \"ready + assigned\"): starts a job for it and returns {todo, job, dispatched, reason}. Needs an assignee and no live job — when nothing is started, reason says why.",
	}, dispatchTodoHandler(b))

	addGoferTool(s, &mcp.Tool{
		Name:        "gofer_plan_run",
		Description: "Start a plan's dependency chain: queue every pending item whose `after` dependencies are done or skipped and that has an assignee (root items included), release a pause/block, and return the plan header {plan_id, status, paused, blocked_todo, ...}. Items then run one after another as each finishes; a failed chain item parks the plan (status=blocked, blocked_todo names it).",
	}, planRunHandler(b))
	addGoferTool(s, &mcp.Tool{
		Name:        "gofer_plan_handoff",
		Description: "Read or write a plan's versioned Markdown handoff note. action=get reads the latest or version; action=set appends a version using expected_version.",
	}, planHandoffHandler(b))
	registerPlanPauseTool(s, b)

	// JOB-09 wakeups: end the run and be woken when the condition arrives. An agent
	// running inside a job passes ITS OWN id (job_id = the value of GOFER_JOB_ID) to
	// be resumed later, which is the whole point: nothing stays resident waiting.
	addGoferTool(s, &mcp.Tool{
		Name:        "gofer_wakeup_create",
		Description: "Register a wakeup on a job: an event subscription or timer that RESUMES that job when it fires. kind=at (at, unix seconds), every (every_sec >= 60), cron (cron + optional timezone) or event (event_types from job.terminal|job.verify_finished|job.needs_review|job.reviewed|job.fell_back|job.stalled|interaction.answered|session.takeover_released; optional filter_job_id + filter_status). instruction is the prompt the continuation receives; mode once (default) or continuous. From inside a job, pass that job's own id to be woken after it ends.",
	}, wakeupCreateHandler(b))

	addGoferTool(s, &mcp.Tool{
		Name:        "gofer_wakeup_list",
		Description: "List a job's wakeups with their state (enabled, next_run_at, fired_count, coalesced_count, continuation_job_id, pending_delivery). pending_delivery means the receipt already triggered and waits for the resident session to be idle; continuation_job_id is empty then.",
	}, wakeupListHandler(b))

	addGoferTool(s, &mcp.Tool{
		Name:        "gofer_wakeup_disable",
		Description: "Disable a wakeup by id so it stops firing (it stays listed; enabling again re-arms a timer from now).",
	}, wakeupDisableHandler(b))

	// MCP-05 阶段 A: the comment layer. gofer_comment records a comment in a job/plan/
	// todo thread AS THE AGENT OF THE JOB THIS PROCESS RUNS IN (GOFER_JOB_ID) — an
	// agent's comment is recorded and dispatches nothing, because only a human's
	// @-mention starts work (阶段 B adds the leader whitelist). Registered
	// unconditionally (same precedent as add_todo/ask_human): a project-scoped MCP
	// keeps them.
	addGoferTool(s, &mcp.Tool{
		Name:        "gofer_comment",
		Description: "Comment on a job, plan or todo (scope=job|plan|todo, id, body) in its thread. You speak as the agent of the job this process runs in (GOFER_JOB_ID; pass as_job to name it explicitly) — the comment is RECORDED and dispatches nothing: only a human's @mention starts a job. Use it to report progress, answer a human in the thread, or leave the reasoning behind a decision.",
	}, commentHandler(b))

	addGoferTool(s, &mcp.Tool{
		Name:        "gofer_list_comments",
		Description: "Read the comment thread of a job, plan or todo (scope=job|plan|todo, id), oldest first — including the jobs a human's @mentions dispatched.",
	}, listCommentsHandler(b))

	addGoferTool(s, &mcp.Tool{
		Name:        "gofer_refs",
		Description: "List visible jobs, plans, todos and comments that reference an issue, job, plan, todo or workflow id.",
	}, refsHandler(b))

	registerPreviewTools(s, b)
	registerScopedMemoryTools(s, b)
	registerBriefTools(s, b)
	// Inbound trigger views are an operator concern (trigger.read); a project-scoped MCP
	// does not register them.
	if scoped == "" {
		registerTriggerTools(s, b)
	}
	registerMemoryCandidateTools(s, b) // gofer-3nxa.2 knowledge candidates
	registerWorkTools(s, b, scoped)

	// Decision channel (Part C §C3). Registered UNCONDITIONALLY (plan M4, same
	// precedent as add_todo/update_todo): a project-scoped MCP keeps it too.
	addGoferTool(s, &mcp.Tool{
		Name:        "gofer_ask_human",
		Description: "Block and ask a HUMAN a question when a plan hits a decision point; the call returns when a person answers on the web console (bell / plan page) or the timeout expires. Returns {state:\"answered\", answer, answered_by} or {state:\"expired\"} — on expired, continue with your prepared fallback (e.g. recommended option, or mark the todo skipped+note); never block forever. Set timeout_sec within your host's own tool-call timeout. Optional `key`: a short identifier of the question (e.g. `deploy-window`); use the SAME key whenever you ask the same question again and a different key for a different one. A repeat does not create a second card, it counts on the first one (the human sees \"asked N times\"), and asking the same key 3 times for one todo parks the plan until a person answers — so re-ask only when the answer did not settle it.",
	}, askHumanHandler(b))

	return s
}

type planHandoffToolInput struct {
	Action          string `json:"action"`
	PlanID          string `json:"plan_id"`
	Body            string `json:"body,omitempty"`
	ExpectedVersion int    `json:"expected_version,omitempty"`
	Version         int    `json:"version,omitempty"`
}

func planHandoffHandler(b Backend) mcp.ToolHandlerFor[planHandoffToolInput, jobstore.PlanHandoff] {
	return func(_ context.Context, _ *mcp.CallToolRequest, in planHandoffToolInput) (*mcp.CallToolResult, jobstore.PlanHandoff, error) {
		if in.PlanID == "" {
			return nil, jobstore.PlanHandoff{}, fmt.Errorf("plan_id is required")
		}
		switch in.Action {
		case "get":
			h, err := b.GetPlanHandoff(in.PlanID, in.Version)
			return nil, h, err
		case "set":
			h, err := b.SetPlanHandoff(in.PlanID, in.Body, in.ExpectedVersion)
			return nil, h, err
		default:
			return nil, jobstore.PlanHandoff{}, fmt.Errorf("action must be get or set")
		}
	}
}

// Serve builds the MCP server over the given Backend and runs it over stdio. It
// blocks until stdin EOF or ctx cancellation. Nothing is written to stdout
// outside the MCP protocol (stdout is the transport), so callers must not print
// to stdout either.
func Serve(ctx context.Context, b Backend, scoped string) error {
	return newServer(b, scoped).Run(ctx, &mcp.StdioTransport{})
}

// NewLocal is the compatibility constructor for the in-process (standalone) path:
// it wires a localBackend over the given registries/job service and returns the
// MCP server.
// Equivalent to New(newLocalBackend(...)).
func NewLocal(jobs *job.Service, projects *project.Registry, agents *agent.Registry) *mcp.Server {
	return New(newLocalBackend(jobs, projects, agents))
}

// ServeLocal builds the MCP server over an in-process localBackend and runs it
// over stdio. Convenience wrapper for the standalone path so callers (commands/
// mcp.go) need not reach for newLocalBackend; equivalent to
// Serve(ctx, newLocalBackend(...)).
func ServeLocal(ctx context.Context, jobs *job.Service, projects *project.Registry, agents *agent.Registry, scoped string) error {
	return Serve(ctx, newLocalBackend(jobs, projects, agents), scoped)
}

// jobView is the snake_case projection of job.JobResult returned by the job
// tools. It mirrors the HTTP JobResult field names so callers see a consistent
// shape across MCP and HTTP.
type jobView struct {
	ID         string `json:"id"`
	Status     string `json:"status"`
	ProjectKey string `json:"project_key"`
	Agent      string `json:"agent"`
	Runner     string `json:"runner"`
	PlanID     string `json:"plan_id,omitempty"`
	ExitCode   int    `json:"exit_code"`
	Cwd        string `json:"cwd"`
	ResultDir  string `json:"result_dir"`
	StartedAt  int64  `json:"started_at"`
	EndedAt    int64  `json:"ended_at"`
	Error      string `json:"error,omitempty"`
	// TimeoutSec is the deadline the job actually runs under; when the request was above
	// the applicable limit it was clamped (TimeoutClamped, RequestedTimeoutSec), and
	// TimeoutLimitSource (project|server) / TimeoutLimitKey name the limit and its config key.
	TimeoutSec          int    `json:"timeout_sec,omitempty"`
	RequestedTimeoutSec int    `json:"requested_timeout_sec,omitempty"`
	TimeoutClamped      bool   `json:"timeout_clamped,omitempty"`
	TimeoutLimitSource  string `json:"timeout_limit_source,omitempty"`
	TimeoutLimitKey     string `json:"timeout_limit_key,omitempty"`
	// SessionID is the底层 agent CLI 会话标识 (session-capture); present when the job
	// injected (claude) or captured (codex) one. Surfaced so MCP callers see the
	// same session detail as `gofer job show` / the web console and can drive resume.
	SessionID        string `json:"session_id,omitempty"`
	SourceSessionID  string `json:"source_session_id,omitempty"`
	Session          bool   `json:"session,omitempty"`
	TurnNo           int    `json:"turn_no,omitempty"`
	IdleTimeoutSec   int    `json:"idle_timeout_sec,omitempty"`
	MaxSessionSec    int    `json:"max_session_sec,omitempty"`
	IdleDeadlineAt   int64  `json:"idle_deadline_at,omitempty"`
	SessionEndReason string `json:"session_end_reason,omitempty"`
	// Channel / Client are submission provenance (cli/web/mcp/im + originating
	// host/addr); surfaced so MCP callers see the same "who/where submitted" detail.
	Channel string `json:"channel,omitempty"`
	Client  string `json:"client,omitempty"`
	// ReadOnly reports whether this job ran under a read-only sandbox (bd
	// h-aii-0ql3), so a caller can tell a review run from an editing one.
	ReadOnly bool     `json:"read_only,omitempty"`
	ReadDirs []string `json:"read_dirs,omitempty"`
	// Model is the model the job asked for (empty = the agent's own default).
	Model string `json:"model,omitempty"`
	// FromSession is the earlier session this job's new session inherited (gofer-f4z8).
	FromSession string `json:"from_session,omitempty"`
	// Budget is the spend ceiling the job ran under (N2 §B); Usage carries what it spent.
	Budget *job.Budget `json:"budget,omitempty"`
	// RequireReview / ReviewedBy / ReviewedAt / ReviewNote are the人工验收 (GATE-01 S3)
	// audit fields: whether this delivery is gated on a human's verdict, and — once it
	// exists — who made it, when, and why. A needs_review job reports require_review
	// with the reviewed_* fields empty (nobody has ruled yet).
	RequireReview bool   `json:"require_review,omitempty"`
	ReviewedBy    string `json:"reviewed_by,omitempty"`
	ReviewedAt    int64  `json:"reviewed_at,omitempty"`
	ReviewNote    string `json:"review_note,omitempty"`
	// TodoID is the plan todo this job runs for (SUP-01 C), so a caller that
	// submitted with todo_id can read the linkage back.
	TodoID    string `json:"todo_id,omitempty"`
	IssueID   string `json:"issue_id,omitempty"`
	TrackerID string `json:"tracker_id,omitempty"`
	// Verify is the job's verification step result (SUP-01 B), nil/absent when the
	// job had none. A caller that submitted verify/verify_timeout_sec reads the
	// verdict here instead of re-running the check itself.
	Verify *job.VerifyResult `json:"verify,omitempty"`
	// Hold is the hold-for-approval state (gofer-9b1b) of a job submitted with
	// hold=true: why, until when, and — once a person decided — the decision.
	Hold *job.HoldState `json:"hold,omitempty"`
}

// toJobView projects a job.JobResult onto the snake_case jobView. It is the
// single conversion point shared by run/get/cancel handlers.
func toJobView(r job.JobResult) jobView {
	return jobView{
		ID:                  r.ID,
		Status:              r.Status,
		ProjectKey:          r.ProjectKey,
		Agent:               r.Agent,
		Runner:              r.Runner,
		PlanID:              r.PlanID,
		ExitCode:            r.ExitCode,
		Cwd:                 r.Cwd,
		ResultDir:           r.ResultDir,
		StartedAt:           r.StartedAt,
		EndedAt:             r.EndedAt,
		Error:               r.Error,
		TimeoutSec:          r.TimeoutSec,
		RequestedTimeoutSec: r.RequestedTimeoutSec,
		TimeoutClamped:      r.TimeoutClamped,
		TimeoutLimitSource:  r.TimeoutLimitSource,
		TimeoutLimitKey:     r.TimeoutLimitKey,
		SessionID:           r.SessionID,
		SourceSessionID:     r.SourceSessionID,
		Session:             r.Session,
		TurnNo:              r.TurnNo,
		IdleTimeoutSec:      r.IdleTimeoutSec,
		MaxSessionSec:       r.MaxSessionSec,
		IdleDeadlineAt:      r.IdleDeadlineAt,
		SessionEndReason:    r.SessionEndReason,
		Channel:             r.Channel,
		Client:              r.Client,
		ReadOnly:            r.ReadOnly,
		ReadDirs:            r.ReadDirs,
		Model:               r.Model,
		FromSession:         r.FromSession,
		Budget:              r.Budget,
		// GATE-01 S3 人工验收：是否要求验收 + 已做出的裁决（谁/何时/为什么）。needs_review
		// 时后者为空，正说明还没人裁。
		RequireReview: r.RequireReview,
		TodoID:        r.TodoID,
		ReviewedBy:    r.ReviewedBy,
		ReviewedAt:    r.ReviewedAt,
		ReviewNote:    r.ReviewNote,
		// SUP-01 P2：验证步骤结果（无步骤时为 nil，omitempty 不出现在响应里）。
		Verify: r.Verify,
		// gofer-9b1b：待批状态（理由 / 过期时间 / 决定）。
		Hold: r.Hold,
	}
}

// planView is the snake_case projection returned by the plan tools. It mirrors
// the HTTP plan detail shape: header + counts + jobs + todos.
type planView struct {
	PlanID              string `json:"plan_id"`
	Title               string `json:"title,omitempty"`
	Description         string `json:"description,omitempty"`
	Status              string `json:"status"`
	Owner               string `json:"owner,omitempty"`
	Progress            int    `json:"progress,omitempty"`
	Project             string `json:"project,omitempty"`
	SupervisorSessionID string `json:"supervisor_session_id,omitempty"`
	// Notify (gofer-3db4) is the plan's end-notification switch: with it `on`, every job
	// this plan dispatches tells the supervisor session that it ended. `off` by default.
	Notify string `json:"notify,omitempty"`
	// CompleteOn is when the plan's todos count as done: job (default) | merge.
	CompleteOn string `json:"complete_on,omitempty"`
	// SupervisorNote (gofer_create_plan only) says whether the plan was bound to the
	// calling agent's own session, or why not.
	SupervisorNote string `json:"supervisor_note,omitempty"`
	// Flow (gofer_create_plan only) is what the create did about the plan's flow: the work
	// item it was linked to and the hints to act on.
	Flow *client.PlanFlowLink `json:"flow,omitempty"`
	// Paused holds the chain advance (PLAN-03); BlockedTodo is the item a failed chain
	// job parked the plan on.
	Paused      bool                `json:"paused,omitempty"`
	BlockedTodo string              `json:"blocked_todo,omitempty"`
	CreatedAt   int64               `json:"created_at"`
	UpdatedAt   int64               `json:"updated_at"`
	Tags        []string            `json:"tags,omitempty"`
	Counts      jobstore.PlanCounts `json:"counts"`
	Jobs        []jobView           `json:"jobs"`
	Todos       []todoView          `json:"todos"`

	// PausedReason / PausedUntil: the watch note of a paused plan (unix seconds).
	PausedReason string `json:"paused_reason,omitempty"`
	PausedUntil  int64  `json:"paused_until,omitempty"`
}

// todoView is the snake_case projection returned by todo tools and inlined in
// gofer_get_plan. It mirrors the HTTP todo shape.
type todoView struct {
	TodoID    string `json:"todo_id"`
	PlanID    string `json:"plan_id"`
	JobID     string `json:"job_id,omitempty"`
	Title     string `json:"title"`
	Done      bool   `json:"done"`
	Status    string `json:"status"`
	StartedAt int64  `json:"started_at,omitempty"`
	DoneAt    int64  `json:"done_at,omitempty"`
	Note      string `json:"note,omitempty"`
	Sort      int    `json:"sort,omitempty"`
	CreatedAt int64  `json:"created_at"`
	UpdatedAt int64  `json:"updated_at"`
	// PLAN-02 P2 dispatch fields: the agent this item is assigned to and the request it
	// dispatches with (project/task book/vars/verify/review/runner/cwd/timeout), plus
	// dispatch_error — why the last attempt started nothing.
	Assignee      string            `json:"assignee,omitempty"`
	Project       string            `json:"project,omitempty"`
	Template      string            `json:"template,omitempty"`
	Vars          map[string]string `json:"vars,omitempty"`
	Verify        []string          `json:"verify,omitempty"`
	Review        bool              `json:"review,omitempty"`
	Runner        string            `json:"runner,omitempty"`
	Cwd           string            `json:"cwd,omitempty"`
	TimeoutSec    int               `json:"timeout_sec,omitempty"`
	DispatchError string            `json:"dispatch_error,omitempty"`
	// PLAN-03 chain fields: After lists the items this one waits for, Auto whether the
	// chain may start it, Cmd the argv of an exec item.
	After []string `json:"after,omitempty"`
	Auto  bool     `json:"auto"`
	Cmd   []string `json:"cmd,omitempty"`
	// Model is the model the item's job asks for (empty = the agent's own default).
	Model string `json:"model,omitempty"`
	// Budget is the spend ceiling the item's job runs under (N2 §B).
	Budget *job.Budget `json:"budget,omitempty"`
	// Acceptance is the item's acceptance criteria (gofer-3nxa.4).
	Acceptance string `json:"acceptance,omitempty"`
	// CheckPrompt / CheckPromptSource are the item's delivery-check requirement and its source.
	CheckPrompt       string `json:"check_prompt,omitempty"`
	CheckPromptSource string `json:"check_prompt_source,omitempty"`
	// PrimeKeywords are the task keywords of the item's job (gofer-11tz).
	PrimeKeywords []string `json:"prime_keywords,omitempty"`
	// Scope is the item's declared change scope (path globs, gofer-3nxa.3).
	Scope []string `json:"scope,omitempty"`
	// ContinueFrom / ContinuedBy / ContinueNote: the session-continuation link of the
	// item (see the plan todo docs); ContinueNote is why the last dispatch did not
	// continue.
	ContinueFrom string `json:"continue_from,omitempty"`
	ContinuedBy  string `json:"continued_by,omitempty"`
	ContinueNote string `json:"continue_note,omitempty"`
}

// todoDispatchView is the gofer_dispatch_todo output (PLAN-02 P2): the item as it
// stands after the attempt, the job it started (absent when none was) and why.
type todoDispatchView struct {
	Todo       todoView `json:"todo"`
	Job        *jobView `json:"job,omitempty"`
	Dispatched bool     `json:"dispatched"`
	Reason     string   `json:"reason,omitempty"`
}

func toTodoView(t jobstore.PlanTodo) todoView {
	return todoView{
		TodoID: t.TodoID, PlanID: t.PlanID, JobID: t.JobID, Title: t.Title,
		Done: t.Done, Status: t.Status, StartedAt: t.StartedAt, DoneAt: t.DoneAt,
		Note: t.Note, Sort: t.Sort, CreatedAt: t.CreatedAt, UpdatedAt: t.UpdatedAt,
		Assignee: t.Assignee, Project: t.ProjectKey, Template: t.Template,
		Vars: t.Vars, Verify: t.Verify, Review: t.Review, Runner: t.Runner,
		Cwd: t.Cwd, TimeoutSec: t.TimeoutSec, DispatchError: t.DispatchError,
		After: t.After, Auto: t.Auto, Cmd: t.Cmd, Model: t.Model, Budget: t.Budget,
		Acceptance: t.Acceptance, CheckPrompt: t.CheckPrompt, CheckPromptSource: t.CheckPromptSource, Scope: t.Scope, PrimeKeywords: t.PrimeKeywords,
		ContinueFrom: t.ContinueFrom, ContinuedBy: t.ContinuedBy, ContinueNote: t.ContinueNote,
	}
}

// wakeupView is the gofer_wakeup_* output: one JOB-09 wakeup (design §五.1). Its
// fields (and their order) match internal/client's Wakeup exactly, so the client
// backend can convert a decoded response with a plain conversion instead of a
// hand-written field-by-field copy. Timestamps are unix SECONDS.
type wakeupView struct {
	ID                string   `json:"id"`
	JobID             string   `json:"job_id"`
	Kind              string   `json:"kind"`
	At                int64    `json:"at,omitempty"`
	EverySec          int64    `json:"every_sec,omitempty"`
	Cron              string   `json:"cron,omitempty"`
	Timezone          string   `json:"timezone,omitempty"`
	EventTypes        []string `json:"event_types,omitempty"`
	FilterJobID       string   `json:"filter_job_id,omitempty"`
	FilterStatus      []string `json:"filter_status,omitempty"`
	Mode              string   `json:"mode"`
	Instruction       string   `json:"instruction,omitempty"`
	Enabled           bool     `json:"enabled"`
	Revision          int64    `json:"revision"`
	NextRunAt         int64    `json:"next_run_at,omitempty"`
	LastFiredAt       int64    `json:"last_fired_at,omitempty"`
	FiredCount        int64    `json:"fired_count"`
	CoalescedCount    int64    `json:"coalesced_count"`
	ContinuationJobID string   `json:"continuation_job_id,omitempty"`
	// PendingDelivery marks a receipt that already triggered and waits for its resident
	// target to come back to idle (ContinuationJobID is empty then).
	PendingDelivery bool   `json:"pending_delivery,omitempty"`
	CreatedBy       string `json:"created_by,omitempty"`
	CreatedAt       int64  `json:"created_at"`
	ExpiresAt       int64  `json:"expires_at,omitempty"`
}

// wakeupsView is the gofer_wakeup_list envelope.
type wakeupsView struct {
	Wakeups []wakeupView `json:"wakeups"`
}

// toWakeupView projects a stored wakeup (the local backend's shape).
func toWakeupView(w jobstore.WakeupRecord) wakeupView {
	cont, pending := w.ContinuationJobID, w.IsSayPending()
	if w.IsContinuationPending() || pending {
		cont = "" // an in-flight fire claim / a pending delivery, not a job id
	}
	return wakeupView{
		ID: w.ID, JobID: w.JobID, Kind: w.Kind, At: w.At, EverySec: w.EverySec,
		Cron: w.CronExpr, Timezone: w.Timezone,
		EventTypes:   jobstore.DecodeStringList(w.EventTypesJSON),
		FilterJobID:  w.FilterJobID,
		FilterStatus: jobstore.DecodeStringList(w.FilterStatusJSON),
		Mode:         w.Mode, Instruction: w.Instruction, Enabled: w.Enabled == 1,
		Revision: w.Revision, NextRunAt: w.NextRunAt, LastFiredAt: w.LastFiredAt,
		FiredCount: w.FiredCount, CoalescedCount: w.CoalescedCount,
		ContinuationJobID: cont, PendingDelivery: pending, CreatedBy: w.CreatedBy, CreatedAt: w.CreatedAt,
		ExpiresAt: w.ExpiresAt,
	}
}

// planHeaderView projects a jobstore.Plan header onto planView. GetPlan fills
// Counts/Jobs/Todos; create/attach return a header with zero counts and empty
// arrays.
func planHeaderView(p jobstore.Plan) planView {
	return planView{
		PlanID:              p.PlanID,
		Title:               p.Title,
		Description:         p.Description,
		Status:              p.Status,
		Owner:               p.Owner,
		Progress:            p.Progress,
		Project:             p.ProjectKey,
		SupervisorSessionID: p.SupervisorSessionID,
		Notify:              p.Notify,
		CompleteOn:          p.CompleteOn,
		Paused:              p.Paused,
		PausedReason:        p.PausedReason,
		PausedUntil:         p.PausedUntil,
		BlockedTodo:         p.BlockedTodo,
		Tags:                p.Tags,
		CreatedAt:           p.CreatedAt,
		UpdatedAt:           p.UpdatedAt,
		Jobs:                make([]jobView, 0),
		Todos:               make([]todoView, 0),
	}
}

// mcpHostname returns os.Hostname() to stamp an MCP submission's Client
// (provenance). A lookup failure yields "" (Submit then leaves it empty).
func mcpHostname() string {
	h, err := os.Hostname()
	if err != nil {
		return ""
	}
	return h
}

// --- gofer_list_projects ---------------------------------------------------

// listProjectsInput is intentionally empty; SDK maps an empty struct to an empty
// object input schema.
type listProjectsInput struct{}

type projectEntry struct {
	Key               string   `json:"key"`
	HostPath          string   `json:"host_path"`
	ContainerPath     string   `json:"container_path,omitempty"`
	DefaultAgent      string   `json:"default_agent,omitempty"`
	AllowedAgents     []string `json:"allowed_agents,omitempty"`
	AllowedRunners    []string `json:"allowed_runners,omitempty"`
	AllowExec         bool     `json:"allow_exec"`
	MaxConcurrentJobs int      `json:"max_concurrent_jobs,omitempty"`
}

type listProjectsOutput struct {
	Projects []projectEntry `json:"projects"`
}

func listProjectsHandler(b Backend, scoped string) mcp.ToolHandlerFor[listProjectsInput, listProjectsOutput] {
	return func(_ context.Context, _ *mcp.CallToolRequest, _ listProjectsInput) (*mcp.CallToolResult, listProjectsOutput, error) {
		entries, err := b.ListProjects()
		if err != nil {
			return nil, listProjectsOutput{}, err
		}
		// Scope 收窄 (xu64.15): a project-scoped MCP only surfaces its own project;
		// operator ("") sees all. An unknown scope simply yields an empty list (not an
		// error) — a mis-touch guard, not authz.
		return nil, listProjectsOutput{Projects: filterProjectsByScope(entries, scoped)}, nil
	}
}

// filterProjectsByScope returns only the entry whose Key == scoped; operator
// ("") passes entries through unchanged. Always returns a non-nil slice.
func filterProjectsByScope(entries []projectEntry, scoped string) []projectEntry {
	if scoped == "" {
		return entries
	}
	out := make([]projectEntry, 0, 1)
	for _, e := range entries {
		if e.Key == scoped {
			out = append(out, e)
		}
	}
	return out
}

// --- gofer_list_agents -----------------------------------------------------

type listAgentsInput struct{}

// agentEntry mirrors httpapi.agentView but uses the field name "type" for the
// agent type and a name field, matching the MCP tool contract (name/type/
// available/detail). "detail" carries the version on success or the probe error.
type agentEntry struct {
	Name      string `json:"name"`
	Type      string `json:"type"`
	Available bool   `json:"available"`
	Detail    string `json:"detail,omitempty"`
}

type listAgentsOutput struct {
	Agents []agentEntry `json:"agents"`
}

func listAgentsHandler(b Backend) mcp.ToolHandlerFor[listAgentsInput, listAgentsOutput] {
	return func(_ context.Context, _ *mcp.CallToolRequest, _ listAgentsInput) (*mcp.CallToolResult, listAgentsOutput, error) {
		entries, err := b.ListAgents()
		if err != nil {
			return nil, listAgentsOutput{}, err
		}
		return nil, listAgentsOutput{Agents: entries}, nil
	}
}

// --- gofer_run_job ---------------------------------------------------------

// runJobInput is the snake_case equivalent of job.JobRequest.
type runJobInput struct {
	// ProjectKey is omitempty so the SDK marks it OPTIONAL in the derived input
	// schema (xu64.15): a project-scoped MCP fills it from the scope when omitted.
	// Operator ("") does NOT fill it — an omitted key reaches RunJob as empty and is
	// resolved downstream (a role preset may supply its own project; otherwise the
	// unknown-project error). So relaxing the schema never yields a spurious success.
	ProjectKey string   `json:"project_key,omitempty"`
	Agent      string   `json:"agent"`
	Runner     string   `json:"runner"`
	Prompt     string   `json:"prompt,omitempty"`
	AgentArgs  []string `json:"agent_args,omitempty"`
	ReadDirs   []string `json:"read_dirs,omitempty"`
	// Model picks the agent's model (N1 §B): a cli-agent renders its model_args, an
	// acp-agent selects it over the protocol; empty = the agent's own default.
	Model  string      `json:"model,omitempty"`
	Budget *job.Budget `json:"budget,omitempty"` // N2 §B spend ceiling, see the tool description
	// FromSession opens a NEW agent session inheriting this earlier session's context
	// (gofer-f4z8): a cli-agent renders its from_session_args; not combinable with resume.
	FromSession string   `json:"from_session,omitempty"`
	LockPaths   []string `json:"lock_paths,omitempty"`
	LockWaitSec *int     `json:"lock_wait_sec,omitempty"`
	Cmd         []string `json:"cmd,omitempty"`
	Cwd         string   `json:"cwd,omitempty"`
	TimeoutSec  int      `json:"timeout_sec,omitempty"`
	// StrictTimeout refuses a timeout_sec above the applicable limit instead of clamping it.
	StrictTimeout bool `json:"strict_timeout,omitempty"`
	Session       bool `json:"session,omitempty"`
	// Hosted makes that persistent session one that never ends for being idle and has
	// no maximum length (the same field the HTTP body carries): use it like an open
	// terminal. Refused without Session or together with an idle / max limit.
	Hosted bool `json:"hosted,omitempty"`
	// AllowDetach lets the processes the job starts keep running after the job ends, times
	// out or is cancelled (the same field the HTTP body carries). A background service must
	// redirect its own stdin/stdout/stderr. Refused for interactive, session, worktree and
	// ACP-agent jobs.
	AllowDetach bool `json:"allow_detach,omitempty"`
	// KeepDirLock keeps a persistent session's directory lock while it waits for input.
	KeepDirLock    bool   `json:"keep_dir_lock,omitempty"`
	IdleTimeoutSec int    `json:"idle_timeout_sec,omitempty"`
	MaxSessionSec  int    `json:"max_session_sec,omitempty"`
	Title          string `json:"title,omitempty"`
	// PlanID groups this job under a plan header. It is forwarded to
	// job.JobRequest.PlanID so submit-time grouping works without a later attach.
	PlanID string `json:"plan_id,omitempty"`
	// SourceSessionID is the authenticated submitting session, separate from the
	// target agent session represented by job.JobRequest.SessionID.
	SourceSessionID string `json:"source_session_id,omitempty"`
	// Notify (gofer-3db4) asks gofer to tell a session, through the session
	// messenger, that this job has ENDED (terminal states, plus a delivery parked in
	// needs_review). Off by default: each notice starts one messenger process.
	Notify bool `json:"notify,omitempty"`
	// NotifySession names the session to notify and implies Notify; empty targets
	// SourceSessionID. Use it when the session is not this job's trusted source.
	NotifySession string `json:"notify_session,omitempty"`
	// TodoID (SUP-01 C) runs this job for a plan todo: submit resolves the plan from
	// the todo, marks the item doing and writes the outcome (and the commits it
	// produced) back into the todo's note.
	TodoID    string `json:"todo_id,omitempty"`
	IssueID   string `json:"issue_id,omitempty"`
	TrackerID string `json:"tracker_id,omitempty"`
	// Role is an optional E35 role preset (fills agent/system_prompt/project/tags
	// when unset); SystemPrompt overrides the role's resident system prompt.
	Role         string `json:"role,omitempty"`
	SystemPrompt string `json:"system_prompt,omitempty"`
	// ReadOnly asks for a job that cannot write (bd h-aii-0ql3): review/analysis runs
	// where the agent must not modify files. The agent needs a read-only mode
	// (cli-agent read_only_args / acp-agent acp.modes.read_only); otherwise the submit
	// is refused.
	ReadOnly bool `json:"read_only,omitempty"`
	// PermissionTier (auto|ask|strict) tightens an acp-agent job's approval gate; it only
	// ever tightens what the project policy already imposes.
	PermissionTier string `json:"permission_tier,omitempty"`
	// Verify is the job's verification step (SUP-01 B): an argv run AFTER the agent
	// finishes normally, on the executing machine and in the job's cwd/env. A
	// non-zero exit fails the job — it is the acceptance an agent's own report cannot
	// give. It needs the project's allow_exec (same trust surface as an exec job).
	Verify []string `json:"verify,omitempty"`
	// VerifyTimeoutSec bounds that step (0 = the project default, 600s).
	VerifyTimeoutSec int `json:"verify_timeout_sec,omitempty"`
	// Secrets names secrets (declared by the operator and allowed for the project)
	// the job receives in its environment; their values are masked in its logs.
	Secrets []string `json:"secrets,omitempty"`
	// NoVerify turns the project's default verify step off for this job.
	NoVerify bool `json:"no_verify,omitempty"`
	// Template is a task-book template (SUP-01 P5) the SERVER resolves and renders
	// into this job's prompt; Vars supplies its {{var}} values. Discover them with
	// gofer_list_templates.
	Template string            `json:"template,omitempty"`
	Vars     map[string]string `json:"vars,omitempty"`
	// Uploads / Collect are the job's file steps (XFER-01 X2), the same fields the HTTP
	// body carries: Uploads names transfers ALREADY staged on the server (stage a local
	// file with POST /v1/xfer or `gofer job run --upload`) and the destination on the
	// executing machine, relative to the job's cwd; Collect are globs matched in that
	// cwd after the job ends, whose matches land in the job's artifacts as
	// collected/<path>. The bytes never ride this call.
	Uploads []xferUploadInput `json:"uploads,omitempty"`
	Collect []string          `json:"collect,omitempty"`
	// Acceptance is the job's acceptance criteria (gofer-3nxa.4): appended to a
	// non-exec agent's prompt as a 「## 验收标准」 section and shown in review.
	Acceptance string `json:"acceptance,omitempty"`
	// CheckPrompt is a delivery-check requirement, not a shell command.
	CheckPrompt string `json:"check_prompt,omitempty"`
	// CheckPromptSource is "explicit" (default), "prompt_block" or "merged".
	CheckPromptSource string `json:"check_prompt_source,omitempty"`
	// Scope declares the path globs (relative to the repo root) the job is expected to
	// change (gofer-3nxa.3); files outside them are marked in review (advisory).
	Scope []string `json:"scope,omitempty"`
	// PrimeKeywords names the subsystems / languages / modules this task touches
	// (gofer-11tz): the injected tracker-prime matches them, together with the title and
	// the prompt head, to decide which memories it injects in full and ranks first.
	PrimeKeywords []string `json:"prime_keywords,omitempty"`
	// NoScopeDiscipline skips the project's 「交付约定」 section for this job.
	NoScopeDiscipline bool `json:"no_scope_discipline,omitempty"`
	// Hold parks the job in awaiting_approval until a PERSON approves it in the web
	// console (gofer-9b1b); HoldReason is shown to them, HoldTimeoutSec bounds the wait
	// (0 = the server default; rejected or expired = cancelled, never run).
	Hold           bool   `json:"hold,omitempty"`
	HoldReason     string `json:"hold_reason,omitempty"`
	HoldTimeoutSec int    `json:"hold_timeout_sec,omitempty"`
	// Worktree / WorktreeBase / WorktreeName / WorktreeBranch are the --worktree family
	// (WT-01), the same names and meaning as the HTTP body: run the job in a managed git
	// worktree of the project checkout on its own branch. The submit path validates them
	// (name characters, existing dir / branch, not inside a checkout), so nothing is
	// checked here.
	Worktree       bool   `json:"worktree,omitempty"`
	WorktreeBase   string `json:"worktree_base,omitempty"`
	WorktreeName   string `json:"worktree_name,omitempty"`
	WorktreeBranch string `json:"worktree_branch_name,omitempty"`
}

// xferUploadInput is one staged upload of gofer_run_job (XFER-01 X2).
type xferUploadInput struct {
	// XferID is the id POST /v1/xfer returned for a staged put.
	XferID string `json:"xfer_id"`
	// Dest is where the executing machine must place the file, relative to the job's cwd.
	Dest string `json:"dest"`
}

// xferUploadsFromMCP projects the tool's upload inputs onto the job request's own type
// (the MCP surface and the HTTP body carry the same fields, XFER-01 X2).
func xferUploadsFromMCP(in []xferUploadInput) []job.UploadSpec {
	if len(in) == 0 {
		return nil
	}
	out := make([]job.UploadSpec, 0, len(in))
	for _, u := range in {
		out = append(out, job.UploadSpec{XferID: u.XferID, Dest: u.Dest})
	}
	return out
}

func runJobHandler(b Backend, scoped string) mcp.ToolHandlerFor[runJobInput, jobView] {
	return func(_ context.Context, _ *mcp.CallToolRequest, in runJobInput) (*mcp.CallToolResult, jobView, error) {
		// Scope 收窄 (xu64.15): under a project scope, an omitted project_key defaults
		// to the scoped project; an explicit mismatch is rejected (can't submit into
		// another project). Operator ("") never interferes.
		if scoped != "" {
			if in.ProjectKey == "" {
				in.ProjectKey = scoped
			}
			if in.ProjectKey != scoped {
				return nil, jobView{}, fmt.Errorf("%s", text(b, "mcp.error.project_scope_denied",
					"scope", scoped, "project", strconv.Quote(in.ProjectKey)))
			}
		}
		// provenance is injected here (handler) so both backends transparently
		// forward it: MCP channel + the MCP server host name.
		res, err := b.RunJob(job.JobRequest{
			ProjectKey:      in.ProjectKey,
			Agent:           in.Agent,
			Runner:          in.Runner,
			Prompt:          in.Prompt,
			AgentArgs:       in.AgentArgs,
			ReadDirs:        in.ReadDirs,
			Model:           in.Model,
			FromSession:     in.FromSession,
			Budget:          in.Budget,
			LockPaths:       in.LockPaths,
			LockWaitSec:     in.LockWaitSec,
			Cmd:             in.Cmd,
			Cwd:             in.Cwd,
			TimeoutSec:      in.TimeoutSec,
			StrictTimeout:   in.StrictTimeout,
			Session:         in.Session,
			Hosted:          in.Hosted,
			AllowDetach:     in.AllowDetach,
			KeepDirLock:     in.KeepDirLock,
			IdleTimeoutSec:  in.IdleTimeoutSec,
			MaxSessionSec:   in.MaxSessionSec,
			Title:           in.Title,
			PlanID:          in.PlanID,
			SourceSessionID: in.SourceSessionID,
			// gofer-3db4: the end-notification (off unless asked), same fields as the
			// HTTP body — the submit path resolves and validates the target.
			Notify:        in.Notify,
			NotifySession: in.NotifySession,
			TodoID:        in.TodoID,
			IssueID:       in.IssueID,
			TrackerID:     in.TrackerID,
			// E35 role preset + optional system prompt override (resolved server-side).
			Role:         in.Role,
			SystemPrompt: in.SystemPrompt,
			// 提交来源（provenance）：MCP 渠道 + MCP server 所在主机名。
			Channel:        "mcp",
			Client:         mcpHostname(),
			ReadOnly:       in.ReadOnly,
			PermissionTier: in.PermissionTier,
			// SUP-01 P2：验证步骤（argv + 独立超时）+ 关闭项目默认的开关。
			Verify:           in.Verify,
			VerifyTimeoutSec: in.VerifyTimeoutSec,
			NoVerify:         in.NoVerify,
			// SUP-01 P5：任务书模板（服务端渲染成 prompt；vars 是它的变量值）。
			Template:     in.Template,
			TemplateVars: in.Vars,
			// XFER-01 X2：随 job 传的文件（上传的暂存 id + 收集 glob）；与 HTTP body 同字段。
			Uploads: xferUploadsFromMCP(in.Uploads),
			Collect: in.Collect,
			// gofer-3nxa.4：验收标准（注入任务书 + 验收面板显示）。
			Acceptance:        in.Acceptance,
			CheckPrompt:       in.CheckPrompt,
			CheckPromptSource: in.CheckPromptSource,
			// gofer-3nxa.3：声明的改动范围 + 单次关闭交付约定。
			Scope:             in.Scope,
			NoScopeDiscipline: in.NoScopeDiscipline,
			// gofer-11tz：任务关键词，选材 / 排序注入的 tracker-prime。
			PrimeKeywords: in.PrimeKeywords,
			// gofer-9b1b：待批（人在 web 批准后才执行）。
			Hold:           in.Hold,
			HoldReason:     in.HoldReason,
			Secrets:        in.Secrets,
			HoldTimeoutSec: in.HoldTimeoutSec,

			// WT-01: the managed worktree, same names and meaning as the HTTP body.
			Worktree:       in.Worktree,
			WorktreeBase:   in.WorktreeBase,
			WorktreeName:   in.WorktreeName,
			WorktreeBranch: in.WorktreeBranch,
		})
		if err != nil {
			return nil, jobView{}, err
		}
		return nil, toJobView(res), nil
	}
}

// --- gofer_create_plan / gofer_attach_job / gofer_get_plan -----------------

type createPlanToolInput struct {
	Title               string `json:"title,omitempty"`
	Description         string `json:"description,omitempty"`
	SupervisorSessionID string `json:"supervisor_session_id,omitempty"`
	// NoSupervisor skips binding the calling agent's own session (the default when
	// supervisor_session_id is empty).
	NoSupervisor bool     `json:"no_supervisor,omitempty"`
	Tags         []string `json:"tags,omitempty"`
	// Notify opts the plan into end-notifications at creation (gofer-3db4): on|off — with
	// it on, every job the plan dispatches tells the supervisor session that it ended.
	// Omitted/`off` is the default; `on` needs a bound supervisor session.
	Notify string `json:"notify,omitempty"`
	// CompleteOn picks when the plan's todos count as done: job (default) | merge.
	CompleteOn string `json:"complete_on,omitempty"`
	// Issue / WorkItemID name the flow the plan belongs to: the plan is linked to that work
	// item when it has a flow in progress (like `work link --plan`). NoStageHint silences the
	// "no flow yet" hint. They need an HTTP-backed server.
	Issue       string `json:"issue,omitempty"`
	WorkItemID  string `json:"work_item_id,omitempty"`
	NoStageHint bool   `json:"no_stage_hint,omitempty"`
}

// planFlowBackend is a Backend whose plan creates can carry flow arguments (the HTTP-backed one).
type planFlowBackend interface {
	WithPlanFlow(issue, workItemID string, noStageHint bool) Backend
}

func createPlanHandler(b Backend) mcp.ToolHandlerFor[createPlanToolInput, planView] {
	return func(_ context.Context, _ *mcp.CallToolRequest, in createPlanToolInput) (*mcp.CallToolResult, planView, error) {
		var pv planView
		var err error
		if strings.TrimSpace(in.Issue) != "" || strings.TrimSpace(in.WorkItemID) != "" || in.NoStageHint {
			fb, ok := b.(planFlowBackend)
			if !ok {
				return nil, planView{}, fmt.Errorf("issue / work_item_id / no_stage_hint need an HTTP-backed Gofer server; local MCP has no flow service")
			}
			b = fb.WithPlanFlow(strings.TrimSpace(in.Issue), strings.TrimSpace(in.WorkItemID), in.NoStageHint)
		}
		if in.SupervisorSessionID != "" || in.NoSupervisor {
			pv, err = b.CreatePlanWithSupervisorSession(in.Title, in.Description, in.SupervisorSessionID, in.Tags)
		} else {
			pv, err = b.CreatePlanForCurrentSession(in.Title, in.Description, in.Tags)
		}
		if err != nil {
			return nil, planView{}, err
		}
		if strings.TrimSpace(in.Notify) != "" {
			// Its own request (like the CLI's create + `plan set --notify`), so a failure
			// can say which half landed.
			pv, err = b.SetPlanNotify(pv.PlanID, strings.TrimSpace(in.Notify))
			if err != nil {
				return nil, planView{}, fmt.Errorf("plan %s created but setting notify failed: %w", pv.PlanID, err)
			}
		}
		if v := strings.TrimSpace(in.CompleteOn); v != "" {
			pv, err = setPlanCompleteOn(b, pv.PlanID, v)
			if err != nil {
				return nil, planView{}, fmt.Errorf("plan %s created but setting complete_on failed: %w", pv.PlanID, err)
			}
		}
		return nil, pv, nil
	}
}

type setPlanSupervisorSessionInput struct {
	PlanID string `json:"plan_id"`
	// Empty string explicitly clears the binding.
	SupervisorSessionID string `json:"supervisor_session_id"`
}

func setPlanSupervisorSessionHandler(b Backend) mcp.ToolHandlerFor[setPlanSupervisorSessionInput, planView] {
	return func(_ context.Context, _ *mcp.CallToolRequest, in setPlanSupervisorSessionInput) (*mcp.CallToolResult, planView, error) {
		if in.PlanID == "" {
			return nil, planView{}, fmt.Errorf("plan_id is required")
		}
		pv, err := b.SetPlanSupervisorSessionID(in.PlanID, in.SupervisorSessionID)
		if err != nil {
			return nil, planView{}, err
		}
		return nil, pv, nil
	}
}

type setPlanNotifyToolInput struct {
	PlanID string `json:"plan_id"`
	// Notify is on|off (gofer-3db4); `on` makes every job this plan dispatches tell the
	// plan's supervisor session that it ended.
	Notify string `json:"notify"`
}

func setPlanNotifyHandler(b Backend) mcp.ToolHandlerFor[setPlanNotifyToolInput, planView] {
	return func(_ context.Context, _ *mcp.CallToolRequest, in setPlanNotifyToolInput) (*mcp.CallToolResult, planView, error) {
		if in.PlanID == "" {
			return nil, planView{}, fmt.Errorf("plan_id is required")
		}
		if !jobstore.ValidPlanNotify(strings.TrimSpace(in.Notify)) {
			return nil, planView{}, fmt.Errorf("notify must be on or off")
		}
		pv, err := b.SetPlanNotify(in.PlanID, strings.TrimSpace(in.Notify))
		if err != nil {
			return nil, planView{}, err
		}
		return nil, pv, nil
	}
}

type updatePlanTagsToolInput struct {
	PlanID string    `json:"plan_id"`
	Tags   *[]string `json:"tags,omitempty"`
	Untag  []string  `json:"untag,omitempty"`
}

func updatePlanTagsHandler(b Backend) mcp.ToolHandlerFor[updatePlanTagsToolInput, planView] {
	return func(_ context.Context, _ *mcp.CallToolRequest, in updatePlanTagsToolInput) (*mcp.CallToolResult, planView, error) {
		if in.PlanID == "" {
			return nil, planView{}, fmt.Errorf("plan_id is required")
		}
		pv, err := b.UpdatePlanTags(in.PlanID, in.Tags, in.Untag)
		if err != nil {
			return nil, planView{}, err
		}
		return nil, pv, nil
	}
}

type listPlansToolInput struct {
	Tags []string `json:"tags,omitempty"`
	Q    string   `json:"q,omitempty"`
}

type planListView struct {
	Plans []planView `json:"plans"`
}

func listPlansHandler(b Backend) mcp.ToolHandlerFor[listPlansToolInput, planListView] {
	return func(_ context.Context, _ *mcp.CallToolRequest, in listPlansToolInput) (*mcp.CallToolResult, planListView, error) {
		plans, err := b.ListPlans(in.Tags, in.Q)
		if err != nil {
			return nil, planListView{}, err
		}
		if plans == nil {
			plans = []planView{}
		}
		return nil, planListView{Plans: plans}, nil
	}
}

type attachJobToolInput struct {
	PlanID string `json:"plan_id"`
	JobID  string `json:"job_id"`
}

func attachJobHandler(b Backend) mcp.ToolHandlerFor[attachJobToolInput, planView] {
	return func(_ context.Context, _ *mcp.CallToolRequest, in attachJobToolInput) (*mcp.CallToolResult, planView, error) {
		pv, err := b.AttachJob(in.PlanID, in.JobID)
		if err != nil {
			return nil, planView{}, err
		}
		return nil, pv, nil
	}
}

type getPlanToolInput struct {
	PlanID string `json:"plan_id"`
}

func getPlanHandler(b Backend) mcp.ToolHandlerFor[getPlanToolInput, planView] {
	return func(_ context.Context, _ *mcp.CallToolRequest, in getPlanToolInput) (*mcp.CallToolResult, planView, error) {
		pv, err := b.GetPlan(in.PlanID)
		if err != nil {
			return nil, planView{}, err
		}
		return nil, pv, nil
	}
}

// --- gofer_add_todo / gofer_update_todo / gofer_dispatch_todo --------------

// todoDispatchFields are the PLAN-02 P2 dispatch fields of a todo. They appear in BOTH
// todo tool inputs, written out rather than embedded: the SDK derives each tool's JSON
// schema from its own Go struct, and only explicitly declared fields are guaranteed to
// show up flat in it. A nil entry means "keep" (the same contract as the HTTP body's
// jobstore.TodoPatch), so `assignee: ""` clears an assignment.
type addTodoToolInput struct {
	PlanID string `json:"plan_id"`
	Title  string `json:"title"`
	JobID  string `json:"job_id,omitempty"`
	Note   string `json:"note,omitempty"`
	// Assignee is the agent that runs this item.
	Assignee *string `json:"assignee,omitempty"`
	// Project overrides the plan's project for this item.
	Project    *string           `json:"project,omitempty"`
	Template   *string           `json:"template,omitempty"`
	Vars       map[string]string `json:"vars,omitempty"`
	Verify     []string          `json:"verify,omitempty"`
	Review     *bool             `json:"review,omitempty"`
	Runner     *string           `json:"runner,omitempty"`
	Cwd        *string           `json:"cwd,omitempty"`
	TimeoutSec *int              `json:"timeout_sec,omitempty"`
	// Model is the model the item's job runs with (N1 §B); "" clears it.
	Model *string `json:"model,omitempty"`
	// Budget is the item's job spend ceiling (N2 §B); an all-zero object clears it.
	Budget *job.Budget `json:"budget,omitempty"`
	// Acceptance is the item's acceptance criteria (gofer-3nxa.4), appended to the
	// dispatched job's prompt and shown in review; "" clears it.
	Acceptance *string `json:"acceptance,omitempty"`
	// CheckPrompt is the item's delivery-check requirement (not a shell command); ""
	// clears it. CheckPromptSource is "explicit" (default), "prompt_block" or "merged".
	CheckPrompt       *string `json:"check_prompt,omitempty"`
	CheckPromptSource *string `json:"check_prompt_source,omitempty"`
	// Scope is the item's declared change scope (path globs relative to the repo root,
	// gofer-3nxa.3): named in the job's 「交付约定」 section, files outside it are marked
	// in review. An empty list clears it.
	Scope *[]string `json:"scope,omitempty"`
	// PrimeKeywords are the subsystems / languages / modules the item's job is about
	// (gofer-11tz): the tracker-prime the dispatched job receives is selected and ranked
	// by them, together with the item's title. An empty list clears them.
	PrimeKeywords *[]string `json:"prime_keywords,omitempty"`
	// PLAN-03 chain fields: After are the plan-todo ids this item waits for, Auto lets
	// the chain start it once they are done, Cmd is the argv an exec item runs.
	After *[]string `json:"after,omitempty"`
	Auto  *bool     `json:"auto,omitempty"`
	Cmd   *[]string `json:"cmd,omitempty"`
	// ContinueFrom is the todo id whose agent session this item continues (same plan,
	// not itself, no cycle; implies `after` on it). "" clears it.
	ContinueFrom *string `json:"continue_from,omitempty"`
}

func (in addTodoToolInput) todoPatch() jobstore.TodoPatch {
	return jobstore.TodoPatch{
		Assignee: in.Assignee, ProjectKey: in.Project, Template: in.Template,
		Vars: in.Vars, Verify: in.Verify, Review: in.Review, Runner: in.Runner,
		Cwd: in.Cwd, TimeoutSec: in.TimeoutSec, Model: in.Model, Budget: in.Budget,
		After: in.After, Auto: in.Auto, Cmd: in.Cmd, Acceptance: in.Acceptance, CheckPrompt: in.CheckPrompt, CheckPromptSource: in.CheckPromptSource,
		Scope: in.Scope, PrimeKeywords: in.PrimeKeywords, ContinueFrom: in.ContinueFrom,
	}
}

func addTodoHandler(b Backend) mcp.ToolHandlerFor[addTodoToolInput, todoView] {
	return func(_ context.Context, _ *mcp.CallToolRequest, in addTodoToolInput) (*mcp.CallToolResult, todoView, error) {
		tv, err := b.AddTodo(in.PlanID, in.Title, in.JobID, in.Note, in.todoPatch())
		if err != nil {
			return nil, todoView{}, err
		}
		return nil, tv, nil
	}
}

type updateTodoToolInput struct {
	TodoID string `json:"todo_id"`
	// Status moves the todo along its lifecycle; `ready` + an assignee dispatches it.
	// It wins over the legacy done flag. Note updates the remark (omitted =
	// unchanged). Done stays for old callers: true→done, false→pending.
	Status string  `json:"status,omitempty"`
	Note   *string `json:"note,omitempty"`
	Done   *bool   `json:"done,omitempty"`
	// AppendNote (SUP-01 C) adds ONE line to the note (newline-joined) instead of
	// replacing it — how a job's outcome is recorded on the checklist. Mutually
	// exclusive with note.
	AppendNote string `json:"append_note,omitempty"`
	// PLAN-02 P2 dispatch fields; see addTodoToolInput.
	Assignee          *string           `json:"assignee,omitempty"`
	Project           *string           `json:"project,omitempty"`
	Template          *string           `json:"template,omitempty"`
	Vars              map[string]string `json:"vars,omitempty"`
	Verify            []string          `json:"verify,omitempty"`
	Review            *bool             `json:"review,omitempty"`
	Runner            *string           `json:"runner,omitempty"`
	Cwd               *string           `json:"cwd,omitempty"`
	TimeoutSec        *int              `json:"timeout_sec,omitempty"`
	Model             *string           `json:"model,omitempty"`
	Budget            *job.Budget       `json:"budget,omitempty"`
	Acceptance        *string           `json:"acceptance,omitempty"`
	CheckPrompt       *string           `json:"check_prompt,omitempty"`
	CheckPromptSource *string           `json:"check_prompt_source,omitempty"`
	Scope             *[]string         `json:"scope,omitempty"`
	// PrimeKeywords are the subsystems / languages / modules the item's job is about
	// (gofer-11tz); see addTodoToolInput. An empty list clears them.
	PrimeKeywords *[]string `json:"prime_keywords,omitempty"`
	// PLAN-03 chain fields; see addTodoToolInput.
	After *[]string `json:"after,omitempty"`
	Auto  *bool     `json:"auto,omitempty"`
	Cmd   *[]string `json:"cmd,omitempty"`
	// ContinueFrom; see addTodoToolInput. "" clears it.
	ContinueFrom *string `json:"continue_from,omitempty"`
}

func (in updateTodoToolInput) todoPatch() jobstore.TodoPatch {
	return addTodoToolInput{
		Assignee: in.Assignee, Project: in.Project, Template: in.Template,
		Vars: in.Vars, Verify: in.Verify, Review: in.Review, Runner: in.Runner,
		Cwd: in.Cwd, TimeoutSec: in.TimeoutSec, Model: in.Model, Budget: in.Budget,
		After: in.After, Auto: in.Auto, Cmd: in.Cmd, Acceptance: in.Acceptance, CheckPrompt: in.CheckPrompt, CheckPromptSource: in.CheckPromptSource,
		Scope: in.Scope, PrimeKeywords: in.PrimeKeywords, ContinueFrom: in.ContinueFrom,
	}.todoPatch()
}

func updateTodoHandler(b Backend) mcp.ToolHandlerFor[updateTodoToolInput, todoView] {
	return func(_ context.Context, _ *mcp.CallToolRequest, in updateTodoToolInput) (*mcp.CallToolResult, todoView, error) {
		status := in.Status
		if status == "" && in.Done != nil {
			status = "pending"
			if *in.Done {
				status = "done"
			}
		}
		tv, err := b.UpdateTodo(in.TodoID, status, in.Note, in.AppendNote, in.todoPatch())
		if err != nil {
			return nil, todoView{}, err
		}
		return nil, tv, nil
	}
}

// dispatchTodoToolInput is gofer_dispatch_todo's input: the todo whose assignee must be
// started now. It is its own type (rather than jobIDInput) because the tool names a TODO,
// and the derived schema is what an MCP client reads.
type dispatchTodoToolInput struct {
	TodoID string `json:"todo_id"`
}

func dispatchTodoHandler(b Backend) mcp.ToolHandlerFor[dispatchTodoToolInput, todoDispatchView] {
	return func(_ context.Context, _ *mcp.CallToolRequest, in dispatchTodoToolInput) (*mcp.CallToolResult, todoDispatchView, error) {
		out, err := b.DispatchTodo(in.TodoID)
		if err != nil {
			return nil, todoDispatchView{}, err
		}
		return nil, out, nil
	}
}

// planRunToolInput is gofer_plan_run's input: the plan whose chain to start.
type planRunToolInput struct {
	PlanID string `json:"plan_id"`
}

// planRunHandler starts a plan's chain (PLAN-03) and answers with the plan header, so
// the caller reads the status/paused/blocked its call produced.
func planRunHandler(b Backend) mcp.ToolHandlerFor[planRunToolInput, planView] {
	return func(_ context.Context, _ *mcp.CallToolRequest, in planRunToolInput) (*mcp.CallToolResult, planView, error) {
		pv, err := b.RunPlan(in.PlanID)
		if err != nil {
			return nil, planView{}, err
		}
		return nil, pv, nil
	}
}

// --- gofer_wakeup_create / list / disable (JOB-09) -------------------------

// wakeupCreateToolInput is gofer_wakeup_create's input: the job to wake plus the
// subscription or timer that wakes it. It carries every kind's fields (only the
// ones the kind uses are read) so ONE tool covers all four, exactly like the CLI's
// single `job wakeup create`.
type wakeupCreateToolInput struct {
	JobID string `json:"job_id"`
	Kind  string `json:"kind"`
	// At is the absolute fire instant (unix seconds) for kind=at.
	At int64 `json:"at,omitempty"`
	// EverySec is the repeat interval for kind=every (>= 60).
	EverySec int64  `json:"every_sec,omitempty"`
	Cron     string `json:"cron,omitempty"`
	Timezone string `json:"timezone,omitempty"`
	// EventTypes are the subscribed types for kind=event (see the tool description
	// for the catalog).
	EventTypes []string `json:"event_types,omitempty"`
	// FilterJobID is the job whose events are watched; empty = the job the wakeup
	// is registered on.
	FilterJobID string `json:"filter_job_id,omitempty"`
	// FilterStatus narrows kind=event + job.terminal (done/failed/cancelled/rejected/timeout).
	FilterStatus []string `json:"filter_status,omitempty"`
	Mode         string   `json:"mode,omitempty"`
	Instruction  string   `json:"instruction,omitempty"`
}

type wakeupIDInput struct {
	WakeupID string `json:"wakeup_id"`
}

// wakeupJobInput is gofer_wakeup_list's input: the job whose wakeups to read. It
// spells the id `job_id` (like wakeupCreateToolInput) rather than the gofer_get_job
// family's `id`, so the two wakeup tools agree on one name.
type wakeupJobInput struct {
	JobID string `json:"job_id"`
}

func wakeupCreateHandler(b Backend) mcp.ToolHandlerFor[wakeupCreateToolInput, wakeupView] {
	return func(_ context.Context, _ *mcp.CallToolRequest, in wakeupCreateToolInput) (*mcp.CallToolResult, wakeupView, error) {
		spec := job.WakeupSpec{
			Kind: in.Kind, At: in.At, EverySec: in.EverySec,
			Cron: in.Cron, Timezone: in.Timezone, EventTypes: in.EventTypes,
			FilterJobID: in.FilterJobID, FilterStatus: in.FilterStatus,
			Mode: in.Mode, Instruction: in.Instruction,
		}
		out, err := b.CreateWakeup(in.JobID, spec)
		if err != nil {
			return nil, wakeupView{}, err
		}
		return nil, out, nil
	}
}

func wakeupListHandler(b Backend) mcp.ToolHandlerFor[wakeupJobInput, wakeupsView] {
	return func(_ context.Context, _ *mcp.CallToolRequest, in wakeupJobInput) (*mcp.CallToolResult, wakeupsView, error) {
		out, err := b.ListWakeups(in.JobID)
		if err != nil {
			return nil, wakeupsView{}, err
		}
		return nil, wakeupsView{Wakeups: out}, nil
	}
}

func wakeupDisableHandler(b Backend) mcp.ToolHandlerFor[wakeupIDInput, wakeupView] {
	return func(_ context.Context, _ *mcp.CallToolRequest, in wakeupIDInput) (*mcp.CallToolResult, wakeupView, error) {
		out, err := b.SetWakeupEnabled(in.WakeupID, false)
		if err != nil {
			return nil, wakeupView{}, err
		}
		return nil, out, nil
	}
}

// --- gofer_get_job ---------------------------------------------------------

type jobIDInput struct {
	ID string `json:"id"`
}

func getJobHandler(b Backend) mcp.ToolHandlerFor[jobIDInput, jobView] {
	return func(_ context.Context, _ *mcp.CallToolRequest, in jobIDInput) (*mcp.CallToolResult, jobView, error) {
		res, err := b.GetJob(in.ID)
		if err != nil {
			return nil, jobView{}, err
		}
		return nil, toJobView(res), nil
	}
}

type setJobTitleInput struct {
	JobID string `json:"job_id"`
	Title string `json:"title"`
}

func setJobTitleHandler(b Backend) mcp.ToolHandlerFor[setJobTitleInput, jobView] {
	return func(_ context.Context, _ *mcp.CallToolRequest, in setJobTitleInput) (*mcp.CallToolResult, jobView, error) {
		if in.JobID == "" {
			return nil, jobView{}, fmt.Errorf("job_id is required")
		}
		res, err := b.SetJobTitle(in.JobID, in.Title)
		if err != nil {
			return nil, jobView{}, err
		}
		return nil, toJobView(res), nil
	}
}

// --- gofer_tail_log --------------------------------------------------------

type tailLogInput struct {
	ID       string `json:"id"`
	Stream   string `json:"stream,omitempty"`    // "stdout" (default) or "stderr"
	MaxBytes int64  `json:"max_bytes,omitempty"` // <= 0 => defaultLogTailBytes
}

type tailLogOutput struct {
	Text string `json:"text"`
}

func tailLogHandler(b Backend) mcp.ToolHandlerFor[tailLogInput, tailLogOutput] {
	return func(_ context.Context, _ *mcp.CallToolRequest, in tailLogInput) (*mcp.CallToolResult, tailLogOutput, error) {
		// stream validation + default stay in the handler (regularised before the
		// backend sees it); backend only receives the already-vetted stream name.
		stream := in.Stream
		if stream == "" {
			stream = string(store.StreamStdout)
		}
		if stream != string(store.StreamStdout) && stream != string(store.StreamStderr) {
			return nil, tailLogOutput{}, fmt.Errorf("invalid stream %q: must be %q or %q", in.Stream, store.StreamStdout, store.StreamStderr)
		}
		maxBytes := in.MaxBytes
		if maxBytes <= 0 {
			maxBytes = defaultLogTailBytes
		}
		text, err := b.TailLog(in.ID, stream, maxBytes)
		if err != nil {
			return nil, tailLogOutput{}, err
		}
		return nil, tailLogOutput{Text: text}, nil
	}
}

// --- gofer_cancel_job ------------------------------------------------------

func cancelJobHandler(b Backend) mcp.ToolHandlerFor[jobIDInput, jobView] {
	return func(_ context.Context, _ *mcp.CallToolRequest, in jobIDInput) (*mcp.CallToolResult, jobView, error) {
		res, err := b.CancelJob(in.ID)
		if err != nil {
			// The only Cancel error is an unknown job id (terminal jobs are no-ops).
			return nil, jobView{}, err
		}
		return nil, toJobView(res), nil
	}
}

type sessionJobSayInput struct {
	JobID   string `json:"job_id"`
	Message string `json:"message"`
}

func sessionJobSayHandler(b Backend) mcp.ToolHandlerFor[sessionJobSayInput, jobView] {
	return func(_ context.Context, _ *mcp.CallToolRequest, in sessionJobSayInput) (*mcp.CallToolResult, jobView, error) {
		if in.JobID == "" || strings.TrimSpace(in.Message) == "" {
			return nil, jobView{}, fmt.Errorf("job_id and message are required")
		}
		result, err := b.SayJob(in.JobID, in.Message)
		if err != nil {
			return nil, jobView{}, err
		}
		return nil, toJobView(result), nil
	}
}

type sessionJobEndInput struct {
	JobID string `json:"job_id"`
}

func sessionJobEndHandler(b Backend) mcp.ToolHandlerFor[sessionJobEndInput, jobView] {
	return func(_ context.Context, _ *mcp.CallToolRequest, in sessionJobEndInput) (*mcp.CallToolResult, jobView, error) {
		if in.JobID == "" {
			return nil, jobView{}, fmt.Errorf("job_id is required")
		}
		result, err := b.EndJob(in.JobID)
		if err != nil {
			return nil, jobView{}, err
		}
		return nil, toJobView(result), nil
	}
}

type jobFollowUpInput struct {
	JobID      string `json:"job_id"`
	Prompt     string `json:"prompt,omitempty"`
	ReviewEach bool   `json:"review_each,omitempty"`
	List       bool   `json:"list,omitempty"`
	DropID     int64  `json:"drop_id,omitempty"`
}

type jobFollowUpOutput struct {
	FollowUps []job.FollowUp `json:"follow_ups"`
	Queued    *job.FollowUp  `json:"queued,omitempty"`
}

func jobFollowUpHandler(b Backend) mcp.ToolHandlerFor[jobFollowUpInput, jobFollowUpOutput] {
	return func(_ context.Context, _ *mcp.CallToolRequest, in jobFollowUpInput) (*mcp.CallToolResult, jobFollowUpOutput, error) {
		if in.JobID == "" {
			return nil, jobFollowUpOutput{}, fmt.Errorf("job_id is required")
		}
		if in.DropID > 0 {
			if err := b.DropFollowUp(in.JobID, in.DropID); err != nil {
				return nil, jobFollowUpOutput{}, err
			}
		} else if strings.TrimSpace(in.Prompt) != "" {
			item, err := b.QueueFollowUp(in.JobID, in.Prompt, in.ReviewEach)
			if err != nil {
				return nil, jobFollowUpOutput{}, err
			}
			items, _ := b.ListFollowUps(in.JobID)
			return nil, jobFollowUpOutput{FollowUps: items, Queued: &item}, nil
		} else if !in.List {
			return nil, jobFollowUpOutput{}, fmt.Errorf("prompt, list, or drop_id is required")
		}
		items, err := b.ListFollowUps(in.JobID)
		if err != nil {
			return nil, jobFollowUpOutput{}, err
		}
		return nil, jobFollowUpOutput{FollowUps: items}, nil
	}
}

// --- gofer_reject_job ------------------------------------------------------

// rejectJobInput is the gofer_reject_job argument shape (GATE-01 S3): the job awaiting
// review, the reason it is refused, and whether the reason should also be handed back
// to the agent as a continuation prompt.
type rejectJobInput struct {
	JobID string `json:"job_id"`
	// Note is why the delivery is unacceptable. It is required by the server, and with
	// resume=true it is also the continuation's prompt (so write it as an instruction).
	Note string `json:"note"`
	// Resume continues the work with the note as its prompt, instead of just ending the
	// job. The outcome carries the new job id.
	Resume bool `json:"resume,omitempty"`
}

// rejectJobView is jobView plus the continuation a resume reject started ("" = none).
type rejectJobView struct {
	jobView
	ResumeJobID string `json:"resume_job_id,omitempty"`
}

func rejectJobHandler(b Backend) mcp.ToolHandlerFor[rejectJobInput, rejectJobView] {
	return func(_ context.Context, _ *mcp.CallToolRequest, in rejectJobInput) (*mcp.CallToolResult, rejectJobView, error) {
		// gofer-9b1b: the server would reject a held job too (the endpoint dispatches on
		// state), but deciding a hold is a person's call. An agent withdraws its own held
		// job with gofer_cancel_job instead. A job never ENTERS awaiting_approval after
		// submit, so reading the state first leaves no window.
		if cur, gerr := b.GetJob(in.JobID); gerr == nil && cur.Status == job.StatusAwaitingApproval {
			return nil, rejectJobView{}, fmt.Errorf("job %s is awaiting approval: approving or rejecting a held job is a person's decision (web console); "+
				"to withdraw it use gofer_cancel_job", in.JobID)
		}
		res, err := b.RejectJob(in.JobID, in.Note, in.Resume)
		if err != nil {
			return nil, rejectJobView{}, err
		}
		return nil, rejectJobView{jobView: toJobView(res.JobResult), ResumeJobID: res.ResumeJobID}, nil
	}
}

// --- interaction views ------------------------------------------------------

// interactionOptionView is the snake_case projection of job.InteractionOption,
// kept local so the MCP schema never leaks the internal job type.
type interactionOptionView struct {
	Value string `json:"value"`
	Label string `json:"label,omitempty"`
}

// interactionView is the snake_case projection of job.Interaction returned by
// the interaction tools. Like jobView, it mirrors the HTTP API field names so
// MCP and HTTP callers see the same shape.
type interactionView struct {
	ID         string                  `json:"id"`
	JobID      string                  `json:"job_id"`
	Type       string                  `json:"type"`
	Prompt     string                  `json:"prompt"`
	Options    []interactionOptionView `json:"options,omitempty"`
	Status     string                  `json:"status"`
	Answer     string                  `json:"answer,omitempty"`
	CreatedAt  int64                   `json:"created_at"`
	AnsweredAt int64                   `json:"answered_at,omitempty"`
	// AnsweredBy is the审计区分 tag (P3.2): auto:<policy> / agent:<id> / human. Surfaced so
	// MCP callers (gofer_get_interactions) can tell apart L0/L1·L2/L3 应答来源.
	AnsweredBy string `json:"answered_by,omitempty"`
	// NeedsHuman is 1 once a supervisor punted this interaction to a human (y5wt). Surfaced so
	// a supervisor agent can skip already-punted interactions instead of re-deciding them.
	NeedsHuman int64 `json:"needs_human,omitempty"`
}

// toInteractionView projects a job.Interaction onto the snake_case
// interactionView. Single conversion point shared by the interaction handlers.
func toInteractionView(it job.Interaction) interactionView {
	var opts []interactionOptionView
	if len(it.Options) > 0 {
		opts = make([]interactionOptionView, 0, len(it.Options))
		for _, o := range it.Options {
			opts = append(opts, interactionOptionView{Value: o.Value, Label: o.Label})
		}
	}
	return interactionView{
		ID:         it.ID,
		JobID:      it.JobID,
		Type:       it.Type,
		Prompt:     it.Prompt,
		Options:    opts,
		Status:     it.Status,
		Answer:     it.Answer,
		CreatedAt:  it.CreatedAt,
		AnsweredAt: it.AnsweredAt,
		AnsweredBy: it.AnsweredBy,
		NeedsHuman: it.NeedsHuman,
	}
}

// --- gofer_get_interactions ------------------------------------------------

type getInteractionsOutput struct {
	Interactions []interactionView `json:"interactions"`
}

func getInteractionsHandler(b Backend) mcp.ToolHandlerFor[jobIDInput, getInteractionsOutput] {
	return func(_ context.Context, _ *mcp.CallToolRequest, in jobIDInput) (*mcp.CallToolResult, getInteractionsOutput, error) {
		list, err := b.GetInteractions(in.ID)
		if err != nil {
			return nil, getInteractionsOutput{}, err
		}
		// Always emit a non-nil array (unknown jobs yield an empty list).
		out := getInteractionsOutput{Interactions: make([]interactionView, 0, len(list))}
		for _, it := range list {
			out.Interactions = append(out.Interactions, toInteractionView(it))
		}
		return nil, out, nil
	}
}

// --- gofer_list_pending_interactions ---------------------------------------

// listPendingInteractionsInput is intentionally empty (lists across all jobs).
type listPendingInteractionsInput struct{}

func listPendingInteractionsHandler(b Backend) mcp.ToolHandlerFor[listPendingInteractionsInput, getInteractionsOutput] {
	return func(_ context.Context, _ *mcp.CallToolRequest, _ listPendingInteractionsInput) (*mcp.CallToolResult, getInteractionsOutput, error) {
		list, err := b.ListPendingInteractions()
		if err != nil {
			return nil, getInteractionsOutput{}, err
		}
		out := getInteractionsOutput{Interactions: make([]interactionView, 0, len(list))}
		for _, it := range list {
			out.Interactions = append(out.Interactions, toInteractionView(it))
		}
		return nil, out, nil
	}
}

// --- gofer_answer_interaction ----------------------------------------------

type answerInteractionInput struct {
	ID            string `json:"id"`
	InteractionID string `json:"interaction_id"`
	Answer        string `json:"answer"`
}

func answerInteractionHandler(b Backend) mcp.ToolHandlerFor[answerInteractionInput, interactionView] {
	return func(_ context.Context, _ *mcp.CallToolRequest, in answerInteractionInput) (*mcp.CallToolResult, interactionView, error) {
		it, err := b.AnswerInteraction(in.ID, in.InteractionID, in.Answer)
		if err != nil {
			return nil, interactionView{}, err
		}
		return nil, toInteractionView(it), nil
	}
}

// --- gofer_punt_interaction -------------------------------------------------

type puntInteractionInput struct {
	ID            string `json:"id"`
	InteractionID string `json:"interaction_id"`
}

type puntInteractionOutput struct {
	Status string `json:"status"`
}

// puntInteractionHandler lets a supervisor mark a pending interaction needs_human (y5wt):
// it stays pending for a person but drops out of the sup demand signal so the reconciler
// stops re-waking a sup for it. Idempotent (a no-op for an unknown/already-punted id).
func puntInteractionHandler(b Backend) mcp.ToolHandlerFor[puntInteractionInput, puntInteractionOutput] {
	return func(_ context.Context, _ *mcp.CallToolRequest, in puntInteractionInput) (*mcp.CallToolResult, puntInteractionOutput, error) {
		if err := b.PuntInteraction(in.ID, in.InteractionID); err != nil {
			return nil, puntInteractionOutput{}, err
		}
		return nil, puntInteractionOutput{Status: "ok"}, nil
	}
}

// --- gofer_get_artifacts ---------------------------------------------------

// artifactView is the snake_case projection of job.ArtifactItem so the MCP
// schema never leaks the internal job type.
type artifactView struct {
	Name  string `json:"name"`
	Size  int64  `json:"size"`
	Mtime int64  `json:"mtime"`
}

type getArtifactsOutput struct {
	Artifacts []artifactView `json:"artifacts"`
}

// getArtifactsHandler returns a job's artifact manifest (E1, D7): the persisted
// manifest when present, else a live scan of the result dir (mirroring the HTTP
// list endpoint). An unknown job is a tool error; a job with no artifacts yields
// a non-nil empty array.
func getArtifactsHandler(b Backend) mcp.ToolHandlerFor[jobIDInput, getArtifactsOutput] {
	return func(_ context.Context, _ *mcp.CallToolRequest, in jobIDInput) (*mcp.CallToolResult, getArtifactsOutput, error) {
		// The backend resolves the manifest (persisted ArtifactsJSON preferred, else
		// a live scan) and projects to []artifactView; an unknown job is a tool
		// error, a job with no artifacts yields a non-nil empty array.
		arts, err := b.GetArtifacts(in.ID)
		if err != nil {
			return nil, getArtifactsOutput{}, err
		}
		return nil, getArtifactsOutput{Artifacts: arts}, nil
	}
}

// --- gofer_get_result ------------------------------------------------------

type getResultOutput struct {
	// ResultJSON is the raw <result_dir>/result.json content (E6), already valid
	// JSON; empty when the job wrote none. Returned as a string so the caller
	// parses it (mirrors the HTTP JobResult.result_json field).
	ResultJSON string `json:"result_json"`
}

// getResultHandler returns a job's structured result.json (E6, D7). An unknown
// job is a tool error; a job with no result.json yields an empty string.
func getResultHandler(b Backend) mcp.ToolHandlerFor[jobIDInput, getResultOutput] {
	return func(_ context.Context, _ *mcp.CallToolRequest, in jobIDInput) (*mcp.CallToolResult, getResultOutput, error) {
		s, err := b.GetResult(in.ID)
		if err != nil {
			return nil, getResultOutput{}, err
		}
		return nil, getResultOutput{ResultJSON: s}, nil
	}
}

// --- gofer_list_templates --------------------------------------------------

type listTemplatesInput struct {
	// Project is the project whose templates to list. Under a project-scoped MCP an
	// omitted value defaults to the scoped project; an operator MCP omitting it gets
	// the server's GLOBAL templates only.
	Project string `json:"project,omitempty"`
}

// templatesView is the listing: which project was asked (after the scope default)
// plus the entries, project copies shadowing same-named global ones.
type templatesView struct {
	Project   string          `json:"project,omitempty"`
	Templates []template.Info `json:"templates"`
}

func listTemplatesHandler(b Backend, scoped string) mcp.ToolHandlerFor[listTemplatesInput, templatesView] {
	return func(_ context.Context, _ *mcp.CallToolRequest, in listTemplatesInput) (*mcp.CallToolResult, templatesView, error) {
		project := in.Project
		if project == "" {
			project = scoped
		}
		list, err := b.ListTemplates(project)
		if err != nil {
			return nil, templatesView{}, err
		}
		if list == nil {
			list = []template.Info{}
		}
		return nil, templatesView{Project: project, Templates: list}, nil
	}
}

// --- gofer_ask_human ---------------------------------------------------------

// askHumanPollInterval is the GetDecision poll cadence while a gofer_ask_human
// call blocks waiting for the human answer. It is a package variable (NOT a
// const) so tests can shorten it; production keeps the 2s semantics (plan T2).
var askHumanPollInterval = 2 * time.Second

// askHumanInput is the gofer_ask_human tool input (Part C §C3). plan_id /
// options are optional (empty plan = global question, empty options = free-text
// answer). timeout_sec <= 0 falls back to the 1800s default; values outside
// [2, 86400] are clamped here as an EARLY failure — the authoritative clamp
// lives in jobstore.InsertDecision (plan HIGH-2).
type askHumanInput struct {
	PlanID     string   `json:"plan_id,omitempty"`
	Title      string   `json:"title"`
	Question   string   `json:"question"`
	Options    []string `json:"options,omitempty"`
	TimeoutSec int64    `json:"timeout_sec,omitempty"`
	// Key identifies the question (see the tool description); optional.
	Key string `json:"key,omitempty"`
}

// askHumanOutput is the structured tool result: state "answered" carries the
// human's answer (+ answered_by attribution); state "expired" means the timeout
// lapsed unanswered and the agent must continue with its prepared fallback.
type askHumanOutput struct {
	State      string `json:"state"` // "answered" | "expired"
	Answer     string `json:"answer,omitempty"`
	AnsweredBy string `json:"answered_by,omitempty"`
}

// askHumanHandler raises an OPEN decision then blocks polling until it is
// answered or expires (plan T2):
//  1. validate + clamp timeout (early failure; the store re-clamps anyway);
//  2. AskDecision 落库拿 id;
//  3. ticker + deadline loop GetDecision: ANSWERED → answered, EXPIRED (lazy
//     expiry flipped it) → expired;
//  4. deadline 到 → 最后再 GetDecision 一次, 按实际状态返回 (H1: 不主动 expire);
//  5. ctx.Done() (agent 宿主断连) → 返回 ctx err, decision 留 OPEN 交懒过期 (D6).
func askHumanHandler(b Backend) mcp.ToolHandlerFor[askHumanInput, askHumanOutput] {
	return func(ctx context.Context, _ *mcp.CallToolRequest, in askHumanInput) (*mcp.CallToolResult, askHumanOutput, error) {
		if strings.TrimSpace(in.Title) == "" {
			return nil, askHumanOutput{}, fmt.Errorf("title required")
		}
		if strings.TrimSpace(in.Question) == "" {
			return nil, askHumanOutput{}, fmt.Errorf("question required")
		}
		timeoutSec := in.TimeoutSec
		switch {
		case timeoutSec <= 0:
			timeoutSec = jobstore.DefaultDecisionTimeoutSec
		case timeoutSec < jobstore.MinDecisionTimeoutSec:
			timeoutSec = jobstore.MinDecisionTimeoutSec
		case timeoutSec > jobstore.MaxDecisionTimeoutSec:
			timeoutSec = jobstore.MaxDecisionTimeoutSec
		}
		d, err := b.AskDecision(in.PlanID, in.Title, in.Question, in.Options, timeoutSec, in.Key)
		if err != nil {
			return nil, askHumanOutput{}, err
		}
		deadline := time.Now().Add(time.Duration(d.TimeoutSec) * time.Second)
		ticker := time.NewTicker(askHumanPollInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				// 提问方消失 ≠ 超时: decision 保持 OPEN (D6), 懒过期收尾.
				return nil, askHumanOutput{}, ctx.Err()
			case <-ticker.C:
			}
			out, done, err := pollDecisionOnce(b, d.ID)
			if err != nil {
				return nil, askHumanOutput{}, err
			}
			if done {
				return nil, out, nil
			}
			if !time.Now().Before(deadline) {
				// 最后一次读: 读路径懒过期会把到期 decision 置 EXPIRED; 恰被答则
				// 按 ANSWERED 返回. 仍 OPEN (时钟差) 也按 expired 收口 —— deadline 已过.
				out, done, err := pollDecisionOnce(b, d.ID)
				if err != nil {
					return nil, askHumanOutput{}, err
				}
				if done {
					return nil, out, nil
				}
				return nil, askHumanOutput{State: "expired"}, nil
			}
		}
	}
}

// pollDecisionOnce reads one decision and maps a terminal state onto the tool
// output. done=false means still OPEN (keep polling). An unknown id after a
// successful ask is a hard anomaly, not a "keep waiting".
func pollDecisionOnce(b Backend, id string) (askHumanOutput, bool, error) {
	d, ok, err := b.GetDecision(id)
	if err != nil {
		return askHumanOutput{}, false, err
	}
	if !ok {
		return askHumanOutput{}, false, fmt.Errorf("decision %q not found", id)
	}
	switch d.State {
	case jobstore.DecisionAnswered:
		return askHumanOutput{State: "answered", Answer: d.Answer, AnsweredBy: d.AnsweredBy}, true, nil
	case jobstore.DecisionExpired:
		return askHumanOutput{State: "expired"}, true, nil
	}
	return askHumanOutput{}, false, nil
}

// --- leader tool surface (MCP-05 阶段 B) -------------------------------------

// envLeaderPlan names the plan a LEADER job leads; the job service exports it into the
// leader job's process env (GOFER_LEADER_PLAN), and this MCP narrows its tool surface
// when it is present. It is server-set and never a caller-supplied value, like envJobID.
const envLeaderPlan = "GOFER_LEADER_PLAN"

// registerLeaderTools builds the narrowed surface a leader job's gofer MCP exposes
// (MCP-05 阶段 B, design §二.B): exactly the six tools the leader round is allowed to
// use. Anything absent here is absent on purpose — the leader does not run jobs, does
// not author plans, never reviews a delivery (no gofer_reject_job either: a leader must
// not hand work back on its own) and cannot touch configuration.
func registerLeaderTools(s *mcp.Server, b Backend) {
	addGoferTool(s, &mcp.Tool{
		Name:        "gofer_comment",
		Description: "Comment on a job, plan or todo (scope=job|plan|todo, id, body) as the agent of THIS job (GOFER_JOB_ID). You are the plan's leader, so an `" + text(b, "mcp.term.role_mention") + "` in your comment really dispatches work (subject to the server's throttle + the project's allowlist) — that is how you hand the next step to a member.",
	}, commentHandler(b))

	addGoferTool(s, &mcp.Tool{
		Name:        "gofer_list_comments",
		Description: "Read the comment thread of a job, plan or todo (scope=job|plan|todo, id), oldest first — including the jobs that were dispatched from it.",
	}, listCommentsHandler(b))

	addGoferTool(s, &mcp.Tool{
		Name:        "gofer_get_plan",
		Description: "Get a plan with its todos and jobs and a live status roll-up {total,queued,running,done,failed}: the state you decide on.",
	}, getPlanHandler(b))

	addGoferTool(s, &mcp.Tool{
		Name:        "gofer_update_todo",
		Description: "Move a todo of your plan to `ready` (an item that has an assignee is dispatched immediately) or `skipped` (drop it, with a note). Those two statuses are the ONLY ones a leader may set: marking work done or accepted is a human's call.",
	}, leaderUpdateTodoHandler(b))

	addGoferTool(s, &mcp.Tool{
		Name:        "gofer_wakeup_create",
		Description: "Register a wakeup on a job (kind=at|every|cron|event, see the ordinary tool) so that job is resumed later — the way to come back to a member's follow-up without staying resident.",
	}, wakeupCreateHandler(b))

	addGoferTool(s, &mcp.Tool{
		Name:        "gofer_ask_human",
		Description: "Block and ask a HUMAN when the plan needs a decision you should not make alone (gate approval, product choice, spending money). Returns {state:\"answered\", answer} or {state:\"expired\"}; never block forever. Optional `key` names the question: re-asking the same key counts on the same card (3 times for one todo parks the plan), a different question needs a different key.",
	}, askHumanHandler(b))

	registerSubmitResultTool(s, b)
}

// leaderTodoStatuses are the only statuses a leader may write: queue the next piece of
// work, or drop it. Everything else (doing/done/pending) is either the dispatcher's
// business or a human's verdict.
var leaderTodoStatuses = map[string]bool{"ready": true, "skipped": true}

// leaderUpdateTodoHandler is gofer_update_todo as a leader sees it: the same backend
// write, with the status set narrowed to ready|skipped BEFORE anything is written. The
// refusal names the allowed pair, so a leader that tried `done` learns why instead of
// guessing (the design's "leader 不能 accept/reject" boundary, expressed as a tool that
// cannot express it).
func leaderUpdateTodoHandler(b Backend) mcp.ToolHandlerFor[updateTodoToolInput, todoView] {
	return func(_ context.Context, _ *mcp.CallToolRequest, in updateTodoToolInput) (*mcp.CallToolResult, todoView, error) {
		status := strings.TrimSpace(in.Status)
		if in.Done != nil && status == "" {
			return nil, todoView{}, fmt.Errorf("a leader may only set status ready|skipped (done is a human's verdict)")
		}
		if !leaderTodoStatuses[status] {
			return nil, todoView{}, fmt.Errorf("status %q is not allowed for a leader: only ready or skipped (accepting or closing work is a human's call)", in.Status)
		}
		tv, err := b.UpdateTodo(in.TodoID, status, in.Note, in.AppendNote, in.todoPatch())
		if err != nil {
			return nil, todoView{}, err
		}
		return nil, tv, nil
	}
}

// --- gofer_comment / gofer_list_comments (MCP-05 阶段 A) ---------------------

// envJobID is the env var the job service injects into every agent process: the id of
// the job it is running in. `gofer_comment` reads it to speak AS that job's agent, the
// same identity `gofer_wakeup_create` asks the caller to pass explicitly.
const envJobID = "GOFER_JOB_ID"

// commentView is one comment on the wire (snake_case, like every other view here).
type commentView struct {
	ID         string   `json:"id"`
	Scope      string   `json:"scope"`
	ScopeID    string   `json:"scope_id"`
	Author     string   `json:"author"`
	AuthorKind string   `json:"author_kind"`
	Body       string   `json:"body"`
	Mentions   []string `json:"mentions"`
	CreatedAt  int64    `json:"created_at"`
	// TriggeredJobID / Dispatched are the jobs this comment started. An agent's comment
	// never dispatches in 阶段 A, so they are empty for a comment this tool wrote —
	// they are here because the same view also serves the thread READ.
	TriggeredJobID string                `json:"triggered_job_id,omitempty"`
	Dispatched     []commentDispatchView `json:"dispatched,omitempty"`
}

// commentDispatchView is one job an @-mention started.
type commentDispatchView struct {
	Mention string `json:"mention"`
	Kind    string `json:"kind"`
	JobID   string `json:"job_id"`
}

// commentListView is the read tool's envelope.
type commentListView struct {
	Comments []commentView `json:"comments"`
}

type commentInput struct {
	Scope string `json:"scope"` // job | plan | todo
	ID    string `json:"id"`
	Body  string `json:"body"`
	// AsJob names the job whose agent is speaking; omit it inside a job (GOFER_JOB_ID
	// is read instead).
	AsJob string `json:"as_job,omitempty"`
}

type commentListInput struct {
	Scope string `json:"scope"` // job | plan | todo
	ID    string `json:"id"`
}

// commentHandler records a comment in a job/plan/todo thread as the calling JOB's
// agent (MCP-05 阶段 A). An agent's comment is recorded, never dispatched on: the
// @-mention gate only admits a human's comment, so an agent cannot spend money by
// commenting (阶段 B adds the leader whitelist). as_job, or GOFER_JOB_ID from the job
// this process runs in, must name a real job — a comment that cannot say who wrote it
// is refused rather than guessed.
func commentHandler(b Backend) mcp.ToolHandlerFor[commentInput, commentView] {
	return func(_ context.Context, _ *mcp.CallToolRequest, in commentInput) (*mcp.CallToolResult, commentView, error) {
		scope, id, body, asJob, err := bindCommentInput(in)
		if err != nil {
			return nil, commentView{}, err
		}
		v, err := b.Comment(scope, id, body, asJob)
		if err != nil {
			return nil, commentView{}, err
		}
		return nil, v, nil
	}
}

// listCommentsHandler reads one object's comment thread.
func listCommentsHandler(b Backend) mcp.ToolHandlerFor[commentListInput, commentListView] {
	return func(_ context.Context, _ *mcp.CallToolRequest, in commentListInput) (*mcp.CallToolResult, commentListView, error) {
		scope := strings.TrimSpace(in.Scope)
		if !validCommentScope(scope) {
			return nil, commentListView{}, fmt.Errorf("scope must be job, plan or todo (got %q)", in.Scope)
		}
		id := strings.TrimSpace(in.ID)
		if id == "" {
			return nil, commentListView{}, fmt.Errorf("id is required")
		}
		list, err := b.ListComments(scope, id)
		if err != nil {
			return nil, commentListView{}, err
		}
		if list == nil {
			list = []commentView{}
		}
		return nil, commentListView{Comments: list}, nil
	}
}

// bindCommentInput validates the write tool's input and resolves the speaking identity.
func bindCommentInput(in commentInput) (scope, id, body, asJob string, err error) {
	scope = strings.TrimSpace(in.Scope)
	if !validCommentScope(scope) {
		return "", "", "", "", fmt.Errorf("scope must be job, plan or todo (got %q)", in.Scope)
	}
	id = strings.TrimSpace(in.ID)
	if id == "" {
		return "", "", "", "", fmt.Errorf("id is required")
	}
	body = in.Body
	if strings.TrimSpace(body) == "" {
		return "", "", "", "", fmt.Errorf("body is required")
	}
	asJob = strings.TrimSpace(in.AsJob)
	if asJob == "" {
		asJob = strings.TrimSpace(os.Getenv(envJobID))
	}
	if asJob == "" {
		return "", "", "", "", fmt.Errorf("as_job is required when %s is unset: a comment must say which job's agent wrote it", envJobID)
	}
	return scope, id, body, asJob, nil
}

// validCommentScope reports whether scope names a commentable object kind.
func validCommentScope(scope string) bool {
	switch scope {
	case jobstore.CommentScopeJob, jobstore.CommentScopePlan, jobstore.CommentScopeTodo:
		return true
	}
	return false
}

// toCommentView projects a stored comment onto the tool's view.
func toCommentView(cm jobstore.Comment, dispatched []job.CommentDispatch) commentView {
	v := commentView{
		ID: cm.ID, Scope: cm.Scope, ScopeID: cm.ScopeID,
		Author: cm.Author, AuthorKind: cm.AuthorKind, Body: cm.Body,
		Mentions:       decodeCommentMentions(cm.MentionsJSON),
		CreatedAt:      cm.CreatedAt,
		TriggeredJobID: cm.TriggeredJobID,
	}
	for _, d := range dispatched {
		v.Dispatched = append(v.Dispatched, commentDispatchView{Mention: d.Mention, Kind: d.Kind, JobID: d.JobID})
	}
	return v
}

// decodeCommentMentions turns the row's mentions_json into a slice, never nil.
func decodeCommentMentions(raw string) []string {
	if raw == "" {
		return []string{}
	}
	var out []string
	if err := json.Unmarshal([]byte(raw), &out); err != nil || out == nil {
		return []string{}
	}
	return out
}
