package commands

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gookit/cliui/show/table"
	"github.com/gookit/gcli/v3"
	"github.com/gookit/gcli/v3/gflag"

	"github.com/inhere/gofer/internal/client"
	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/job"
	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/secret"
	"github.com/inhere/gofer/internal/tracker"
	"github.com/inhere/gofer/internal/util"
)

// jobRunFlags is the `job run` flag surface. It is a NAMED type so tests (and any
// future caller) can reset the flag state with one literal instead of restating every
// field — restating it is how a newly added flag silently fell out of the tests'
// reset path.
type jobRunFlags struct {
	project         string
	agent           string
	runner          string
	cwd             string
	prompt          string
	timeout         int
	strictTimeout   bool
	title           string
	wait            bool
	sync            bool
	waitTimeout     int
	file            string
	workerID        string
	workerLabels    string
	tags            string
	plan            string
	todo            string
	issue           string
	trackerID       string
	channel         string
	sourceSessionID string
	notify          bool
	notifySession   string
	noNotify        bool
	role            string
	systemPrompt    string
	agentArgs       gcli.Strings
	readDirs        gcli.Strings
	lock            gcli.Strings
	lockWait        string
	interactive     bool
	session         bool
	hosted          bool
	allowDetach     bool
	idleTimeout     int
	maxSession      int
	noParentWake    bool
	parentWakeEv    gcli.Strings
	cols            int
	rows            int
	worktree        bool
	worktreeBase    string
	worktreeName    string
	worktreeBranch  string
	review          bool
	readOnly        bool
	permissionTier  string
	model           string
	fromSession     string
	budget          budgetFlags
	exclusiveDir    bool
	sharedDir       bool
	keepDirLock     bool
	stallTimeout    int
	noStall         bool
	verify          string
	verifyTime      int
	noVerify        bool
	fallback        string
	noFallback      bool
	retry           string
	retryOn         string
	noRetry         bool
	template        string
	templateVars    gcli.Strings
	upload          gcli.Strings
	collect         gcli.Strings
	skill           gcli.Strings
	noSkills        bool
	mcp             gcli.Strings
	secret          gcli.Strings
	noMCP           bool
	deliver         string
	deliverBranch   string
	rule            gcli.Strings
	noRules         bool
	primeKeywords   string
	env             gcli.Strings
	noSecretCheck   bool
	acceptance      string
	checkPrompt     string
	scope           gcli.Strings
	noScopeDisc     bool
	hold            bool
	holdReason      string
	holdTimeout     int
}

// jobRunOpts holds `job run` flags. prompt is supplied via the --prompt flag
// (for cli-agents); exec argv comes from the tokens after `--`, which gcli hands
// to the Func handler as remainArgs (see runJobRun). The config path is the
// app-level global -c (config.InputCfgFile), not a per-command flag (P1).
var jobRunOpts = jobRunFlags{}

// jobCommonOpts holds non-connection flags shared by show/logs/cancel (the
// --server/--token connection flags live in the shared jobConnOpts).
var jobCommonOpts = struct {
	logsStream string
	logsStderr bool
	logsLines  int
	logsHead   bool
	logsTail   bool
}{}

// jobConnOpts holds the --server/--token connection flags shared by EVERY `job`
// AND `workflow` subcommand (bound via bindServerFlags). --server reads
// GOFER_SERVER_ADDR via gcli ${ENV} interpolation; --token's GOFER_SERVER_TOKEN
// fallback is resolved at runtime in resolveClientToken (NOT via the flag default,
// which gcli would render into --help and leak). Either lets a node submit without
// a config.yaml; an explicit flag or config server.addr still applies (newClient).
var jobConnOpts = struct{ server, token string }{}

// jobRunOptCategory applies a help category and an explicit default to options
// bound through gcli's *Opt2 helpers. Keeping both in one helper makes the
// category assignment happen while the option is registered, which is required
// for gcli to build grouped help sections.
func jobRunOptCategory(category string, def any) gflag.CliOptFn {
	return func(opt *gflag.CliOpt) {
		opt.Category = category
		opt.DefVal = def
	}
}

// bindServerFlags binds the shared --server/-s and --token connection flags onto a
// subcommand (mirrors bindConfigFlag for -c). Every `job` and `workflow` subcommand
// calls it so the connection env defaults apply uniformly. --server keeps the
// ${GOFER_SERVER_ADDR} env default (addr is not secret; do NOT switch it to an empty
// default — that drops the env fallback, see E38③). --token uses an EMPTY default on
// purpose: a ${GOFER_SERVER_TOKEN} default leaks the token into --help (xu64.1); its
// env fallback lives in resolveClientToken instead.
func bindServerFlags(c *gcli.Command) {
	c.StrOpt(&jobConnOpts.server, "server", "s", "${GOFER_SERVER_ADDR}", "server address (overrides config server.addr)")
	c.StrOpt(&jobConnOpts.token, "token", "", "", "bearer token override (prefer config/env: GOFER_SERVER_TOKEN)")
}

// jobListOpts holds `job list` filter dimensions (mapped 1:1 onto job.ListOpts).
var jobListOpts = struct {
	project, status string
	caller, tag     string
	agent, runner   string
	session         string
	plan            string
	sourceJob       string
	workflow        string
	hold            string
	since           int
	limit           int
	all             bool
}{}

// jobWatchOpts / jobRerunOpts hold `job watch` / `job rerun` flags.
var jobWatchOpts = struct {
	from int
}{}

var jobRerunOpts = struct {
	watch bool
}{}

// jobResumeOpts holds `job resume` flags (session-capture P2). prompt is the new
// turn's text; runner optionally pins the target runner (must equal the source
// job's runner — 同 runner 约束 — else the server rejects it). mode picks the
// continuation form (session = resident ACP, interactive = pty, batch = one-shot
// `--resume -p`); agent switches to another agent of the same session family. plan
// overrides the plan inherited from the source job; noPlan drops it entirely.
var jobResumeOpts = struct {
	prompt string
	runner string
	mode   string
	agent  string
	model  string
	plan   string
	noPlan bool
	// noNotify drops the end-notification the continuation would inherit from its
	// source (gofer-3db4); the default is to inherit it.
	noNotify bool
	budget   budgetFlags
	env      gcli.Strings
	// lock narrows/relocates the directory lock the continuation inherits from its
	// source (gofer-jkd2, `job resume --lock`): a resident session locks the whole
	// directory it was started in, which makes every job of a sub-module queue behind
	// the project root. Empty = inherit the source's declaration (the cwd is not
	// overridable: an ACP continuation must load its session from the same cwd).
	lock gcli.Strings
}{}

var jobSetOpts struct{ title string }

var jobFollowUpOpts struct {
	list       bool
	drop       int
	reviewEach bool
}

var jobRedactOpts struct {
	literalFromStdin bool
	patterns         gcli.Strings
}

var jobSecretScanOpts struct {
	literalFromStdin bool
	patterns         gcli.Strings
	project          string
	since            string
	redact           bool
	yes              bool
	vacuum           bool
}

var jobDeleteOpts struct{ yes bool }

// NewJobCmd builds the `job` command group (run/show/logs/cancel). It wraps the
// server's /v1/jobs HTTP API so the host can drive jobs without curl (plan §9-P6).
func NewJobCmd() *gcli.Command {
	return &gcli.Command{
		Name: "job",
		Desc: "Submit and manage jobs via the bridge server",
		Subs: []*gcli.Command{
			{
				Name:    "run",
				Desc:    "Submit a new job",
				Aliases: []string{"add"},
				Config: func(c *gcli.Command) {
					bindConfigFlag(c)
					bindServerFlags(c)
					bindJobRunFlags(c)
				},
				Func: runJobRun,
			},
			{
				Name: "preview",
				Desc: cliText("cli.job.desc.preview"),
				Subs: []*gcli.Command{newJobPreviewOpenCmd(), newJobPreviewListCmd(), newJobPreviewCloseCmd(), newJobPreviewRenewCmd()},
			},
			{
				Name: "show",
				Desc: "Query a job's status",
				Config: func(c *gcli.Command) {
					bindConfigFlag(c)
					bindServerFlags(c)
					c.AddArg("id", "job id", true)
				},
				Func: runJobShow,
			},
			{
				Name: "diagnose",
				Desc: cliText("cli.job.desc.diagnose"),
				Config: func(c *gcli.Command) {
					bindConfigFlag(c)
					bindServerFlags(c)
					c.BoolOpt(&jobDiagnoseOpts.jsonOut, "json", "", false, cliText("cli.job.flag.diagnose_json"))
					c.AddArg("id", "job id", true)
				},
				Func: runJobDiagnose,
			},
			{
				Name: "set",
				Desc: "Set or clear a job title",
				Config: func(c *gcli.Command) {
					bindConfigFlag(c)
					bindServerFlags(c)
					c.StrOpt(&jobSetOpts.title, "title", "", "", "job title; empty clears it")
					c.AddArg("id", "job id", true)
				},
				Func: runJobSet,
			},
			{
				Name: "redact",
				Desc: "Redact literals or patterns from a terminal job",
				Config: func(c *gcli.Command) {
					bindConfigFlag(c)
					bindServerFlags(c)
					c.BoolOpt(&jobRedactOpts.literalFromStdin, "literal-from-stdin", "", false, "read the literal from stdin; it is never accepted as an argument")
					c.VarOpt(&jobRedactOpts.patterns, "pattern", "", "RE2 pattern to redact (repeatable)")
					c.AddArg("id", "job id", true)
				},
				Func: runJobRedact,
			},
			{
				Name: "secret-scan",
				Desc: "Find a literal or pattern across terminal job text",
				Config: func(c *gcli.Command) {
					bindConfigFlag(c)
					bindServerFlags(c)
					c.BoolOpt(&jobSecretScanOpts.literalFromStdin, "literal-from-stdin", "", false, "read the literal from stdin; it is never accepted as an argument")
					c.VarOpt(&jobSecretScanOpts.patterns, "pattern", "", "RE2 pattern to scan (repeatable)")
					c.StrOpt(&jobSecretScanOpts.project, "project", "p", "", "limit scan to a project")
					c.StrOpt(&jobSecretScanOpts.since, "since", "", "", "only jobs started within a duration (for example 24h)")
					c.BoolOpt(&jobSecretScanOpts.redact, "redact", "", false, "redact every terminal hit")
					c.BoolOpt(&jobSecretScanOpts.yes, "yes", "y", false, "confirm --redact")
					c.BoolOpt(&jobSecretScanOpts.vacuum, "vacuum", "", false, "VACUUM once after redaction")
				},
				Func: runJobSecretScan,
			},
			{
				Name: "delete",
				Desc: "Delete terminal job records and keep a deletion audit",
				Config: func(c *gcli.Command) {
					bindConfigFlag(c)
					bindServerFlags(c)
					c.BoolOpt(&jobDeleteOpts.yes, "yes", "y", false, "confirm deletion without an interactive prompt")
					c.AddArg("ids", "one or more job ids", true, true)
				},
				Func: runJobDelete,
			},
			{
				Name: "logs",
				Desc: "Read a job's stdout/stderr logs",
				Config: func(c *gcli.Command) {
					bindConfigFlag(c)
					bindServerFlags(c)
					c.StrOpt(&jobCommonOpts.logsStream, "stream", "", "", "log stream: stdout|stderr")
					c.BoolOpt(&jobCommonOpts.logsStderr, "stderr", "", false, "read stderr stream")
					c.IntOpt(&jobCommonOpts.logsLines, "lines", "n", 0, "number of lines (last N; first N with --head; default 20 with --head/--tail)")
					c.BoolOpt(&jobCommonOpts.logsHead, "head", "", false, "read first lines")
					c.BoolOpt(&jobCommonOpts.logsTail, "tail", "", false, "read last lines")
					c.AddArg("id", "job id", true)
				},
				Func: runJobLogs,
			},
			{
				Name: "cancel",
				Desc: "Cancel a running job",
				Config: func(c *gcli.Command) {
					bindConfigFlag(c)
					bindServerFlags(c)
					c.AddArg("id", "job id", true)
				},
				Func: runJobCancel,
			},
			{
				Name: "say",
				Desc: "Send the next message to a resident ACP session job",
				Config: func(c *gcli.Command) {
					bindConfigFlag(c)
					bindServerFlags(c)
					c.AddArg("id", "session job id", true)
					c.AddArg("message", "message for the next ACP turn", true)
				},
				Func: runJobSay,
			},
			{
				Name: "end",
				Desc: "End a resident ACP session job and release its lock",
				Config: func(c *gcli.Command) {
					bindConfigFlag(c)
					bindServerFlags(c)
					c.AddArg("id", "session job id", true)
				},
				Func: runJobEnd,
			},
			{
				Name: "accept",
				Desc: "Accept a job awaiting review (needs_review -> done)",
				Config: func(c *gcli.Command) {
					bindConfigFlag(c)
					bindServerFlags(c)
					c.StrOpt(&jobAcceptOpts.note, "note", "", "", "optional note recorded with the acceptance")
					c.BoolOpt(&jobAcceptOpts.noDeliver, "no-deliver", "", false, "accept without delivering the worktree branch (skip the project's delivery)")
					c.AddArg("id", "job id", true)
				},
				Func: runJobAccept,
			},
			{
				Name: "reject",
				Desc: "Reject a job awaiting review (needs_review -> rejected; --resume continues it with the note) or a job awaiting approval (-> cancelled, never run; the reason is optional)",
				Config: func(c *gcli.Command) {
					bindConfigFlag(c)
					bindServerFlags(c)
					c.StrOpt(&jobRejectOpts.note, "note", "", "", "why it is refused (required for a delivery, optional for a held job; also the continuation's prompt with --resume)")
					c.StrOpt(&jobRejectOpts.reason, "reason", "", "", "alias of --note")
					c.BoolOpt(&jobRejectOpts.resume, "resume", "", false, "continue the work: start a new job with the note as its prompt (not for a held job)")
					c.AddArg("id", "job id", true)
				},
				Func: runJobReject,
			},
			{
				Name: "approve",
				Desc: "Approve a job awaiting approval (awaiting_approval -> queued, then it runs). A person's decision: refused inside an agent session",
				Config: func(c *gcli.Command) {
					bindConfigFlag(c)
					bindServerFlags(c)
					c.StrOpt(&jobApproveOpts.note, "note", "", "", "optional note recorded with the approval")
					c.AddArg("id", "job id", true)
				},
				Func: runJobApprove,
			},
			{
				Name: "review",
				Desc: cliText("cli.job.desc.review"),
				Config: func(c *gcli.Command) {
					bindConfigFlag(c)
					bindServerFlags(c)
					c.IntOpt(&jobReviewOpts.tail, "tail", "", defaultReviewTailLines, "how many lines of the agent's final report (stdout tail) to print")
					c.BoolOpt(&jobReviewOpts.diff, "diff", "", false, "also print the full diff (the captured changes.diff)")
					c.BoolOpt(&jobReviewOpts.jsonOut, "json", "", false, "print the job's id/status and the review hints as JSON instead of the review screen")
					c.AddArg("id", "job id", true)
				},
				Func: runJobReview,
			},
			{
				Name: "findings",
				Desc: cliText("cli.job.desc.findings"),
				Config: func(c *gcli.Command) {
					bindConfigFlag(c)
					bindServerFlags(c)
					c.BoolOpt(&jobFindingsOpts.create, "create-issues", "", false, "create one issue per finding in the current repository's tracker (description names the job) and print the new ids")
					c.IntOpt(&jobFindingsOpts.priority, "priority", "p", 2, "priority of the created issues, 0 (highest)..4")
					c.StrOpt(&jobFindingsOpts.tag, "tag", "", "discovered", "comma-separated tags of the created issues")
					c.AddArg("id", "job id", true)
				},
				Func: runJobFindings,
			},
			{
				Name:   "transcript",
				Desc:   cliText("cli.job.desc.transcript"),
				Config: configJobTranscript,
				Func:   runJobTranscript,
			},
			{
				Name: "comment",
				Desc: "Comment on a job. A mention like @omp or @reviewer in a USER's comment dispatches a job for it; inside a job (GOFER_JOB_ID set) the comment is recorded as that agent's and dispatches nothing",
				Config: func(c *gcli.Command) {
					bindConfigFlag(c)
					bindServerFlags(c)
					c.AddArg("id", "job id", true)
					c.AddArg("text", "comment body; @<agent|role> dispatches a job", true)
				},
				Func: runJobComment,
			},
			{
				Name:    "comments",
				Aliases: []string{"comment-ls"},
				Desc:    "List a job's comment thread",
				Config: func(c *gcli.Command) {
					bindConfigFlag(c)
					bindServerFlags(c)
					c.AddArg("id", "job id", true)
				},
				Func: runJobComments,
			},
			{
				Name:    "list",
				Desc:    "List jobs with optional filters (tag/agent/runner/since/...)",
				Aliases: []string{"ls"},
				Config: func(c *gcli.Command) {
					bindConfigFlag(c)
					bindServerFlags(c)
					c.StrOpt(&jobListOpts.project, "project", "p", "", "filter by project key")
					c.StrOpt(&jobListOpts.status, "status", "", "", "filter by status (awaiting_approval/paused_for_update/queued/running/recovering/pending_interaction/needs_review/done/failed/cancelled/timeout/rejected)")
					c.StrOpt(&jobListOpts.caller, "caller", "", "", "filter by caller id")
					c.StrOpt(&jobListOpts.tag, "tag", "", "", "filter by tag (exact element match)")
					c.StrOpt(&jobListOpts.agent, "agent", "a", "", "filter by agent key")
					c.StrOpt(&jobListOpts.runner, "runner", "", "", "filter by runner key")
					c.StrOpt(&jobListOpts.session, "session", "", "", "filter by session id (exact match; lists a session's turns)")
					c.StrOpt(&jobListOpts.plan, "plan", "", "", "filter by plan id (exact match)")
					c.StrOpt(&jobListOpts.sourceJob, "source-job", "", "", "filter by source job id (list jobs derived from it)")
					c.StrOpt(&jobListOpts.workflow, "wf", "", "", "filter by workflow id (list that workflow's step-jobs)")
					c.StrOpt(&jobListOpts.hold, "hold", "", "", "only human-hold jobs: pending (awaiting a decision) / decided (approved, rejected, expired) / any")
					c.IntOpt(&jobListOpts.since, "since", "", 0, "keep jobs with started_at >= since (unix seconds)")
					c.IntOpt(&jobListOpts.limit, "limit", "", 0, "max jobs to return (0 = server default)")
					c.BoolOpt(&jobListOpts.all, "all", "", false, "include internal delivery jobs (messenger)")
				},
				Func: runJobList,
			},
			{
				Name: "watch",
				Desc: "Stream a job's status + logs live until it finishes",
				Config: func(c *gcli.Command) {
					bindConfigFlag(c)
					bindServerFlags(c)
					c.IntOpt(&jobWatchOpts.from, "from", "", 0, "resume stdout from a byte offset")
					c.AddArg("id", "job id", true)
				},
				Func: runJobWatch,
			},
			{
				Name: "rerun",
				Desc: "Re-submit a job from its original request (fresh idempotency key)",
				Config: func(c *gcli.Command) {
					bindConfigFlag(c)
					bindServerFlags(c)
					c.BoolOpt(&jobRerunOpts.watch, "watch", "w", false, "watch the new job's stream until it finishes")
					c.AddArg("id", "source job id", true)
				},
				Func: runJobRerun,
			},
			{
				Name: "resume",
				Desc: "Resume a job's underlying agent session as a new job (same runner)",
				Config: func(c *gcli.Command) {
					bindConfigFlag(c)
					bindServerFlags(c)
					c.StrOpt(&jobResumeOpts.prompt, "prompt", "", "", "prompt text for the resumed turn")
					c.StrOpt(&jobResumeOpts.runner, "runner", "", "", "target runner (must equal the source job's runner; default = source runner)")
					c.StrOpt(&jobResumeOpts.mode, "mode", "", "", "continuation form: session (resident ACP) | interactive (pty) | batch (one-shot --resume -p); default = what the source job implies")
					c.StrOpt(&jobResumeOpts.agent, "agent", "", "", "continue with another agent of the same session family (e.g. claude-acp <-> claude); default = the source's agent")
					c.StrOpt(&jobResumeOpts.model, "model", "", "", "model for the continuation (default = the source job's model)")
					c.StrOpt(&jobResumeOpts.plan, "plan", "", "", "plan to group the continuation under (default = the source job's plan)")
					c.BoolOpt(&jobResumeOpts.noPlan, "no-plan", "", false, "group the continuation under no plan (drops the inherited plan and its checklist link)")
					c.BoolOpt(&jobResumeOpts.noNotify, "no-notify", "", false, "do not notify the session when the continuation ends (the source job's end-notification is inherited by default)")
					jobResumeOpts.budget.bind(c, "Execution") // N2 §B: override the budget inherited from the source job
					c.VarOpt(&jobResumeOpts.env, "env", "", "extra env var for the resumed process: K=V (repeatable; overrides the env inherited from the source agent/job). The value is stored with the new job (request_json) - never pass secrets here")
					c.VarOpt(&jobResumeOpts.lock, "lock", "", "narrow the directory lock to this project-relative path (repeatable): overrides the lock inherited from the source job, e.g. --lock gookit/ini so jobs of other sub-modules stop queueing behind the project root. The continuation's cwd is unchanged")
					c.AddArg("id", "source job id", true)
				},
				Func: runJobResume,
			},
			{
				Name:    "follow-up",
				Aliases: []string{"followup"},
				Desc:    "Queue a follow-up request for a running job's session",
				Config: func(c *gcli.Command) {
					bindConfigFlag(c)
					bindServerFlags(c)
					c.BoolOpt(&jobFollowUpOpts.list, "list", "", false, "list queued follow-ups")
					c.IntOpt(&jobFollowUpOpts.drop, "drop", "", 0, "drop queued follow-up by its position")
					c.BoolOpt(&jobFollowUpOpts.reviewEach, "review-each", "", false, "pause for human review after this follow-up")
					c.AddArg("id", "running job id", true)
					c.AddArg("prompt", "follow-up request", false)
				},
				Func: runJobFollowUp,
			},
			{
				Name: "interactions",
				Desc: "List a job's interactions (questions, choices, approval requests)",
				Config: func(c *gcli.Command) {
					bindConfigFlag(c)
					bindServerFlags(c)
					c.AddArg("id", "job id", true)
				},
				Func: runJobInteractions,
			},
			{
				Name: "answer",
				Desc: "Answer a job's pending interaction (an approval takes one of its option ids)",
				Config: func(c *gcli.Command) {
					bindConfigFlag(c)
					bindServerFlags(c)
					c.AddArg("id", "job id", true)
					c.AddArg("interaction-id", "interaction id (see `job interactions`)", true)
					c.AddArg("answer", "the answer; for an approval, one of the interaction's option ids", true)
				},
				Func: runJobAnswer,
			},
			newJobWorktreeCmd(),
			newJobWaitCmd(),
			newJobResultCmd(),
			newJobDeliverCmd(),
			newJobWakeupCmd(),
			newJobRetryCmd(),
		},
	}
}

// jobWakeupOpts holds `job wakeup` flags (JOB-09). `--after`/`--at`/`--every` are
// DURATION / RFC3339 strings on the command line and become absolute unix seconds in
// the request, so the server never has to guess a client's clock offset.
var jobWakeupOpts = struct {
	kind        string
	after       string
	at          string
	every       string
	cron        string
	tz          string
	event       string
	filterJob   string
	status      string
	mode        string
	instruction string
	file        string
}{}

// newJobWakeupCmd builds the `job wakeup` group (JOB-09): register an event
// subscription or timer on a job so gofer CONTINUES it when the condition arrives.
// An agent can register one for itself from inside a job (`$GOFER_JOB_ID`), which is
// the point of the feature: the job ends instead of polling, and gofer starts the
// next turn when there is something to react to.
func newJobWakeupCmd() *gcli.Command {
	return &gcli.Command{
		Name:    "wakeup",
		Desc:    "Register an event subscription or timer that resumes a job when it fires",
		Aliases: []string{"wk"},
		Subs: []*gcli.Command{
			{
				Name:    "create",
				Desc:    "Register a wakeup on a job (--kind at|every|cron|event; -m/-f carries the instruction)",
				Aliases: []string{"add"},
				Config: func(c *gcli.Command) {
					bindConfigFlag(c)
					bindServerFlags(c)
					c.StrOpt(&jobWakeupOpts.kind, "kind", "k", "", "at | every | cron | event")
					c.StrOpt(&jobWakeupOpts.after, "after", "", "", "kind=at: fire after this duration (e.g. 10m, 2h)")
					c.StrOpt(&jobWakeupOpts.at, "at", "", "", "kind=at: fire at this RFC3339 instant")
					c.StrOpt(&jobWakeupOpts.every, "every", "", "", "kind=every: repeat interval (>= 60s, e.g. 1h)")
					c.StrOpt(&jobWakeupOpts.cron, "cron", "", "", "kind=cron: five-field cron expression")
					c.StrOpt(&jobWakeupOpts.tz, "tz", "", "", "kind=cron: IANA timezone (default: server local time)")
					c.StrOpt(&jobWakeupOpts.event, "event", "", "", "kind=event: event type(s), comma-separated (e.g. job.terminal)")
					c.StrOpt(&jobWakeupOpts.filterJob, "job-id", "", "", "kind=event: watch THIS job's events (default: the job the wakeup is on)")
					c.StrOpt(&jobWakeupOpts.status, "status", "", "", "kind=event + job.terminal: only these terminal statuses, comma-separated")
					c.StrOpt(&jobWakeupOpts.mode, "mode", "", "", "once | continuous (default: once, or continuous for every/cron)")
					c.StrOpt(&jobWakeupOpts.instruction, "message", "m", "", "instruction the continuation receives")
					c.StrOpt2(&jobWakeupOpts.file, "file,f", "read the instruction from a file", jobRunOptCategory("Execution", ""))
					c.AddArg("id", "job id the wakeup is registered on", true)
				},
				Func: runJobWakeupCreate,
			},
			{
				Name:    "list",
				Desc:    "List a job's wakeups",
				Aliases: []string{"ls"},
				Config: func(c *gcli.Command) {
					bindConfigFlag(c)
					bindServerFlags(c)
					c.AddArg("id", "job id", true)
				},
				Func: runJobWakeupList,
			},
			{
				Name: "show",
				Desc: "Show one wakeup",
				Config: func(c *gcli.Command) {
					bindConfigFlag(c)
					bindServerFlags(c)
					c.AddArg("wakeup-id", "wakeup id", true)
				},
				Func: runJobWakeupShow,
			},
			{
				Name: "enable",
				Desc: "Enable a wakeup (a timer is re-armed from now; missed ticks are not replayed)",
				Config: func(c *gcli.Command) {
					bindConfigFlag(c)
					bindServerFlags(c)
					c.AddArg("wakeup-id", "wakeup id", true)
				},
				Func: func(c *gcli.Command, _ []string) error { return runJobWakeupToggle(c, true) },
			},
			{
				Name: "disable",
				Desc: "Disable a wakeup without removing it",
				Config: func(c *gcli.Command) {
					bindConfigFlag(c)
					bindServerFlags(c)
					c.AddArg("wakeup-id", "wakeup id", true)
				},
				Func: func(c *gcli.Command, _ []string) error { return runJobWakeupToggle(c, false) },
			},
			{
				Name:    "rm",
				Desc:    "Remove a wakeup",
				Aliases: []string{"remove", "delete"},
				Config: func(c *gcli.Command) {
					bindConfigFlag(c)
					bindServerFlags(c)
					c.AddArg("wakeup-id", "wakeup id", true)
				},
				Func: runJobWakeupRemove,
			},
		},
	}
}

// newJobRetryCmd builds the `job retry` group (R2/AUTO-03): the human surface over a
// failed job's durable retry chain. It is deliberately read+cancel only — scheduling a
// retry is the job's OWN failure path (or `job run --retry`), never a standalone
// command, so "re-run this now" stays `job rerun` and no second path can create a row.
func newJobRetryCmd() *gcli.Command {
	return &gcli.Command{
		Name:    "retry",
		Desc:    "Inspect or cancel the durable retries of a failed job",
		Aliases: []string{"rt"},
		Subs: []*gcli.Command{
			{
				Name:    "ls",
				Desc:    "List a job's retry chain (attempt/state/reason/next run)",
				Aliases: []string{"list"},
				Config: func(c *gcli.Command) {
					bindConfigFlag(c)
					bindServerFlags(c)
					c.AddArg("id", "job id", true)
				},
				Func: runJobRetryList,
			},
			{
				Name: "cancel",
				Desc: "Cancel one pending retry so the sweeper will not submit it",
				Config: func(c *gcli.Command) {
					bindConfigFlag(c)
					bindServerFlags(c)
					c.AddArg("retry-id", "retry id (see `job retry ls <job>`)", true)
				},
				Func: runJobRetryCancel,
			},
		},
	}
}

// runJobWakeupCreate builds the WakeupSpec from the flags and registers it. The
// duration/instant flags are parsed HERE (client-side), so the request carries
// absolute unix seconds.
func runJobWakeupCreate(c *gcli.Command, _ []string) error {
	id := argID(c)
	if id == "" {
		return fmt.Errorf("job wakeup create requires a <job> argument")
	}
	spec, err := wakeupSpecFromFlags(jobWakeupOpts, time.Now())
	if err != nil {
		return err
	}
	cli, err := newClient(config.InputCfgFile, jobConnOpts.server, jobConnOpts.token)
	if err != nil {
		return err
	}
	w, err := cli.CreateWakeup(id, spec)
	if err != nil {
		return err
	}
	c.Printf("wakeup %s created on job %s: %s\n", w.ID, w.JobID, formatWakeupTrigger(w))
	return nil
}

// wakeupSpecFromFlags turns the flag set into a request. It is a pure function
// (now is passed in) so the four kinds' request bodies are table-testable.
func wakeupSpecFromFlags(o struct {
	kind        string
	after       string
	at          string
	every       string
	cron        string
	tz          string
	event       string
	filterJob   string
	status      string
	mode        string
	instruction string
	file        string
}, now time.Time) (job.WakeupSpec, error) {
	spec := job.WakeupSpec{
		Kind:         strings.TrimSpace(o.kind),
		Cron:         strings.TrimSpace(o.cron),
		Timezone:     strings.TrimSpace(o.tz),
		FilterJobID:  strings.TrimSpace(o.filterJob),
		Mode:         strings.TrimSpace(o.mode),
		Instruction:  strings.TrimSpace(o.instruction),
		EventTypes:   splitCSV(o.event),
		FilterStatus: splitCSV(o.status),
	}
	if spec.Kind == "" {
		return job.WakeupSpec{}, fmt.Errorf("--kind is required (at|every|cron|event)")
	}
	switch {
	case strings.TrimSpace(o.after) != "" && strings.TrimSpace(o.at) != "":
		return job.WakeupSpec{}, fmt.Errorf("--after and --at are mutually exclusive")
	case strings.TrimSpace(o.after) != "":
		d, err := time.ParseDuration(strings.TrimSpace(o.after))
		if err != nil {
			return job.WakeupSpec{}, fmt.Errorf("--after: %w", err)
		}
		spec.At = now.Add(d).Unix()
	case strings.TrimSpace(o.at) != "":
		ts, err := time.Parse(time.RFC3339, strings.TrimSpace(o.at))
		if err != nil {
			return job.WakeupSpec{}, fmt.Errorf("--at must be RFC3339 (e.g. 2026-09-21T09:00:00+08:00): %w", err)
		}
		spec.At = ts.Unix()
	}
	if s := strings.TrimSpace(o.every); s != "" {
		d, err := time.ParseDuration(s)
		if err != nil {
			return job.WakeupSpec{}, fmt.Errorf("--every: %w", err)
		}
		spec.EverySec = int64(d / time.Second)
	}
	if o.file != "" {
		if spec.Instruction != "" {
			return job.WakeupSpec{}, fmt.Errorf("--file/-f and -m/--message are mutually exclusive")
		}
		body, err := os.ReadFile(o.file)
		if err != nil {
			return job.WakeupSpec{}, fmt.Errorf("read instruction file: %w", err)
		}
		spec.Instruction = strings.TrimSpace(string(body))
	}
	return spec, nil
}

func runJobWakeupList(c *gcli.Command, _ []string) error {
	id := argID(c)
	if id == "" {
		return fmt.Errorf("job wakeup list requires a <job> argument")
	}
	cli, err := newClient(config.InputCfgFile, jobConnOpts.server, jobConnOpts.token)
	if err != nil {
		return err
	}
	ws, err := cli.ListWakeups(id)
	if err != nil {
		return err
	}
	if len(ws) == 0 {
		c.Printf("job %s has no wakeups\n", id)
		return nil
	}
	for _, w := range ws {
		c.Printf("%s  %-8s %s%s  %s  fired=%d coalesced=%d\n",
			w.ID, wakeupState(w), formatWakeupTrigger(w), wakeupPendingSuffix(w), shortInstruction(w.Instruction), w.FiredCount, w.CoalescedCount)
	}
	return nil
}

// wakeupPendingSuffix marks a wakeup whose receipt already triggered and waits for its
// resident target to come back to idle. Without it such a line reads as "armed, never
// fired" while the result is already sitting in the pending-delivery state.
func wakeupPendingSuffix(w client.Wakeup) string {
	if !w.PendingDelivery {
		return ""
	}
	return " (pending delivery)"
}

func runJobWakeupShow(c *gcli.Command, _ []string) error {
	id := argValue(c, "wakeup-id")
	if id == "" {
		return fmt.Errorf("job wakeup show requires a <wakeup-id>")
	}
	cli, err := newClient(config.InputCfgFile, jobConnOpts.server, jobConnOpts.token)
	if err != nil {
		return err
	}
	w, err := cli.GetWakeup(id)
	if err != nil {
		return err
	}
	c.Printf("id:          %s\n", w.ID)
	c.Printf("job:         %s\n", w.JobID)
	c.Printf("kind:        %s\n", w.Kind)
	c.Printf("mode:        %s\n", w.Mode)
	c.Printf("enabled:     %t\n", w.Enabled)
	c.Printf("trigger:     %s\n", formatWakeupTrigger(w))
	if w.Kind == "event" {
		c.Printf("watches:     %s\n", w.FilterJobID)
	}
	if w.NextRunAt > 0 {
		c.Printf("next_run_at: %s\n", formatStarted(w.NextRunAt))
	}
	if w.LastFiredAt > 0 {
		c.Printf("last_fired:  %s\n", formatStarted(w.LastFiredAt))
	}
	c.Printf("fired:       %d (coalesced %d)\n", w.FiredCount, w.CoalescedCount)
	if w.ContinuationJobID != "" {
		c.Printf("continuation: %s\n", w.ContinuationJobID)
	}
	// A pending delivery is NOT a job id: the receipt already triggered and waits for the
	// resident target to come back to idle, so it gets its own line.
	if w.PendingDelivery {
		c.Printf("pending:     delivery (the receipt waits for the session to be idle)\n")
	}
	if w.CreatedBy != "" {
		c.Printf("created_by:  %s\n", w.CreatedBy)
	}
	if w.ExpiresAt > 0 {
		c.Printf("expires_at:  %s\n", formatStarted(w.ExpiresAt))
	}
	if w.Instruction != "" {
		c.Printf("instruction: %s\n", w.Instruction)
	}
	return nil
}

// runJobWakeupToggle backs `job wakeup enable|disable`.
func runJobWakeupToggle(c *gcli.Command, enabled bool) error {
	id := argValue(c, "wakeup-id")
	if id == "" {
		return fmt.Errorf("job wakeup %s requires a <wakeup-id>", wakeupToggleWord(enabled))
	}
	cli, err := newClient(config.InputCfgFile, jobConnOpts.server, jobConnOpts.token)
	if err != nil {
		return err
	}
	w, err := cli.SetWakeupEnabled(id, enabled)
	if err != nil {
		return err
	}
	c.Printf("wakeup %s %sd (%s)\n", w.ID, wakeupToggleWord(enabled), formatWakeupTrigger(w))
	return nil
}

func runJobWakeupRemove(c *gcli.Command, _ []string) error {
	id := argValue(c, "wakeup-id")
	if id == "" {
		return fmt.Errorf("job wakeup rm requires a <wakeup-id>")
	}
	cli, err := newClient(config.InputCfgFile, jobConnOpts.server, jobConnOpts.token)
	if err != nil {
		return err
	}
	if err := cli.DeleteWakeup(id); err != nil {
		return err
	}
	c.Printf("wakeup %s removed\n", id)
	return nil
}

func wakeupToggleWord(enabled bool) string {
	if enabled {
		return "enable"
	}
	return "disable"
}

// wakeupState is the CLI's short status word for a wakeup line.
func wakeupState(w client.Wakeup) string {
	if !w.Enabled {
		return "disabled"
	}
	return "enabled"
}

// formatWakeupTrigger renders what a wakeup waits for: a timer's next instant, or
// the event types (with the status filter) it subscribes to.
func formatWakeupTrigger(w client.Wakeup) string {
	switch w.Kind {
	case "event":
		types := strings.Join(w.EventTypes, ",")
		if len(w.FilterStatus) > 0 {
			types += "[" + strings.Join(w.FilterStatus, ",") + "]"
		}
		return "on " + types
	case "every":
		return fmt.Sprintf("every %ds", w.EverySec)
	case "cron":
		if w.Timezone != "" {
			return fmt.Sprintf("cron %q (%s)", w.Cron, w.Timezone)
		}
		return fmt.Sprintf("cron %q", w.Cron)
	default:
		if w.NextRunAt > 0 {
			return "at " + formatStarted(w.NextRunAt)
		}
		return "at " + formatStarted(w.At)
	}
}

// shortInstruction truncates an instruction for a one-line list.
func shortInstruction(s string) string {
	s = strings.ReplaceAll(strings.TrimSpace(s), "\n", " ")
	if len(s) > 60 {
		cut := 57
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		return s[:cut] + "..."
	}
	if s == "" {
		return "(no instruction)"
	}
	return s
}

// runJobRetryList prints a job's retry chain, oldest attempt first. A job with no
// retries says so explicitly: an empty output would read as "the command did nothing".
func runJobRetryList(c *gcli.Command, _ []string) error {
	id := argID(c)
	if id == "" {
		return fmt.Errorf("job retry ls requires a <job> argument")
	}
	cli, err := newClient(config.InputCfgFile, jobConnOpts.server, jobConnOpts.token)
	if err != nil {
		return err
	}
	rs, err := cli.ListRetries(id)
	if err != nil {
		return err
	}
	if len(rs) == 0 {
		c.Printf("job %s has no retries\n", id)
		return nil
	}
	for _, r := range rs {
		c.Println(formatRetryLine(r))
	}
	return nil
}

// runJobRetryCancel drops one retry that has not run yet. A retry that already ran or
// was already cancelled is terminal and the server answers 404 — the error is passed
// through rather than printed as a success.
func runJobRetryCancel(c *gcli.Command, _ []string) error {
	id := argValue(c, "retry-id")
	if id == "" {
		return fmt.Errorf("job retry cancel requires a <retry-id>")
	}
	cli, err := newClient(config.InputCfgFile, jobConnOpts.server, jobConnOpts.token)
	if err != nil {
		return err
	}
	if err := cli.CancelRetry(id); err != nil {
		return err
	}
	c.Printf("retry %s cancelled\n", id)
	return nil
}

// formatRetryAttempt renders a retry row's `attempt N/M`. When the row carries no
// policy (MaxAttempts 0 — a hand-written row) it prints the bare attempt: the ceiling
// is unknown there, and a made-up "/M" would be worse than printing none.
func formatRetryAttempt(r client.Retry) string {
	if r.MaxAttempts > 0 {
		return fmt.Sprintf("%d/%d", r.Attempt, r.MaxAttempts)
	}
	return strconv.Itoa(r.Attempt)
}

// formatRetryLine renders one `job retry ls` row: id, attempt, state, why it was
// scheduled and when it runs. A done row prints the job it became instead of a "next"
// instant — its next_run_at is the moment it WAS due, and calling that "next" would
// read as "still scheduled".
func formatRetryLine(r client.Retry) string {
	line := fmt.Sprintf("%s  attempt %s  %-9s %s", r.ID, formatRetryAttempt(r), r.State, r.Reason)
	if r.State == jobstore.RetryDone {
		return line + "  submitted as " + r.NewJobID
	}
	line += "  next " + fmtServerTime(r.NextRunAt)
	if r.NewJobID != "" {
		line += "  -> " + r.NewJobID
	}
	return line
}

// formatRetries summarizes what a job is still WAITING on, for the `job show` retry
// line: the lowest attempt still pending/claimed, plus how many more are queued behind
// it. Rows that already ran or were cancelled are history, not "still coming", so a job
// whose chain ended prints nothing at all (the same rule as the wakeups/verify lines:
// an absent thing gets no empty line).
func formatRetries(rs []client.Retry) string {
	best, waiting := -1, 0
	for i, r := range rs {
		if r.State != jobstore.RetryPending && r.State != jobstore.RetryClaimed {
			continue
		}
		waiting++
		if best < 0 || r.Attempt < rs[best].Attempt {
			best = i
		}
	}
	if best < 0 {
		return ""
	}
	line := fmt.Sprintf("attempt %s, next at %s", formatRetryAttempt(rs[best]), fmtServerTime(rs[best].NextRunAt))
	if waiting > 1 {
		line += fmt.Sprintf(" (+%d more)", waiting-1)
	}
	return line
}

// retryPolicyFromFlags maps the --retry/--retry-on/--no-retry trio onto the request's
// retry policy. Three states, like --stall-timeout/--no-stall: nothing given = nil
// (the server resolves request > project > agent > server), --no-retry = an explicit
// max_attempts:1 (how a caller switches retry OFF over a config layer that turned it
// on), --retry = this job's own policy. Contradictory flags are refused instead of
// letting whichever gcli bound last win silently.
func retryPolicyFromFlags() (*job.RetryPolicy, error) {
	retryFlag := strings.TrimSpace(jobRunOpts.retry)
	retryOn := strings.TrimSpace(jobRunOpts.retryOn)
	switch {
	case jobRunOpts.noRetry && retryFlag != "":
		return nil, fmt.Errorf("--no-retry and --retry are mutually exclusive")
	case jobRunOpts.noRetry:
		return &job.RetryPolicy{MaxAttempts: 1}, nil
	case retryFlag == "":
		// --retry-on alone says nothing about how many attempts to allow, and a
		// request-level policy REPLACES the config layers wholesale — so it would have
		// nothing to narrow. Refuse rather than drop the flag on the floor.
		if retryOn != "" {
			return nil, fmt.Errorf("--retry-on requires --retry")
		}
		return nil, nil
	}
	policy, err := parseRetryFlag(retryFlag)
	if err != nil {
		return nil, err
	}
	if retryOn != "" {
		codes, cerr := parseRetryExitCodes(retryOn)
		if cerr != nil {
			return nil, cerr
		}
		policy.OnExitCodes = codes
	}
	return policy, nil
}

// parseRetryFlag parses the --retry value: `<n>` = n total attempts (the first run
// counted as 1) with the built-in backoff table, or `<n>:<b1,b2,...>` = the same with
// an explicit backoff table in seconds. It is pure so the grammar is testable without
// an app run or a server.
func parseRetryFlag(s string) (*job.RetryPolicy, error) {
	head, tail, hasTable := strings.Cut(strings.TrimSpace(s), ":")
	n, err := strconv.Atoi(strings.TrimSpace(head))
	if err != nil {
		return nil, fmt.Errorf("--retry: want <n> or <n>:<b1,b2,...> (got %q)", s)
	}
	if n < 1 {
		return nil, fmt.Errorf("--retry: attempts must be >= 1 (got %q)", s)
	}
	policy := &job.RetryPolicy{MaxAttempts: n}
	if !hasTable {
		return policy, nil // no colon = the built-in backoff table (empty BackoffSec)
	}
	// `3:` / `3: ` is a typo, NOT "use the default table" — leaving the colon off is
	// how a caller asks for the default, so an empty table here must not be guessed at.
	parts := strings.Split(tail, ",")
	backoff := make([]int, 0, len(parts))
	for _, part := range parts {
		sec, serr := strconv.Atoi(strings.TrimSpace(part))
		if serr != nil {
			return nil, fmt.Errorf("--retry: backoff wants seconds, e.g. 3:60,300 (got %q)", s)
		}
		if sec < 0 {
			return nil, fmt.Errorf("--retry: backoff must be >= 0 seconds (got %q)", s)
		}
		backoff = append(backoff, sec)
	}
	policy.BackoffSec = backoff
	return policy, nil
}

// parseRetryExitCodes parses --retry-on's comma-separated exit codes. Only a malformed
// token is an error: the retry path compares codes for equality, and a signal-killed
// job reports a negative one, so the value space is not narrowed here.
func parseRetryExitCodes(s string) ([]int, error) {
	parts := strings.Split(s, ",")
	out := make([]int, 0, len(parts))
	for _, part := range parts {
		code, err := strconv.Atoi(strings.TrimSpace(part))
		if err != nil {
			return nil, fmt.Errorf("--retry-on: want a comma-separated list of exit codes (got %q)", s)
		}
		out = append(out, code)
	}
	return out, nil
}

// jobWorktreeOpts holds `job worktree ls/rm` flags (WT-01).
var jobWorktreeOpts = struct {
	project       string
	limit         int
	force         bool
	deleteBranch  bool
	squash        bool
	cleanupOthers bool
	todoDone      bool
	note          string
	comment       string
	cleanup       bool
}{}

// newJobWorktreeCmd builds the `job worktree` group: the cleanup/inspection surface
// for WT-01 managed worktrees. `job run --worktree` KEEPS its worktree (the branch
// is the deliverable), so an operator needs a way to see what is still lying around
// and to reclaim it once the branch is merged.
func newJobWorktreeCmd() *gcli.Command {
	return &gcli.Command{
		Name:    "worktree",
		Desc:    "List or remove the managed worktrees of --worktree jobs",
		Aliases: []string{"wt"},
		Subs: []*gcli.Command{
			{
				Name:    "ls",
				Desc:    "List managed worktrees of --worktree jobs (branch, commits ahead, dirty, merged)",
				Aliases: []string{"list"},
				Config: func(c *gcli.Command) {
					bindConfigFlag(c)
					bindServerFlags(c)
					c.StrOpt(&jobWorktreeOpts.project, "project", "p", "", "filter by project key")
					c.IntOpt(&jobWorktreeOpts.limit, "limit", "", 0, "max jobs to inspect (0 = server default)")
				},
				Func: runJobWorktreeList,
			},
			{
				Name: "merge",
				Desc: "Merge a local managed worktree branch into the project main checkout",
				Config: func(c *gcli.Command) {
					bindConfigFlag(c)
					bindServerFlags(c)
					c.BoolOpt(&jobWorktreeOpts.squash, "squash", "", false, "squash the selected branch into one commit")
					c.BoolOpt(&jobWorktreeOpts.cleanupOthers, "cleanup-others", "", false, "after merging, force-remove the other fan worktrees (and branches) of the same workflow step")
					c.BoolOpt(&jobWorktreeOpts.todoDone, "todo-done", "", false, "after merging, mark the job's plan todo done (ignored, with a note, for a job without one). Has no effect for a plan with complete_on=merge: merging always completes the todo there")
					c.StrOpt(&jobWorktreeOpts.note, "note", "", "", cliText("cli.job.flag.worktree_note"))
					c.StrOpt(&jobWorktreeOpts.comment, "comment", "", "", "after merging, record this comment on the job")
					c.BoolOpt(&jobWorktreeOpts.cleanup, "cleanup", "", false, "after merging, unlink the dependency links, remove the worktree and delete the merged branch")
					c.AddArg("id", "job id", true)
				},
				Func: runJobWorktreeMerge,
			},
			{
				Name:    "rm",
				Desc:    "Remove a job's managed worktree (refuses uncommitted changes without --force)",
				Aliases: []string{"remove", "delete"},
				Config: func(c *gcli.Command) {
					bindConfigFlag(c)
					bindServerFlags(c)
					c.BoolOpt(&jobWorktreeOpts.force, "force", "", false, "discard uncommitted changes in the worktree")
					c.BoolOpt(&jobWorktreeOpts.deleteBranch, "delete-branch", "", false, "also delete the branch (the deliverable — only when it is safe to lose)")
					c.AddArg("id", "job id", true)
				},
				Func: runJobWorktreeRemove,
			},
		},
	}
}

func runJobWorktreeMerge(c *gcli.Command, _ []string) error {
	id := argID(c)
	if id == "" {
		return fmt.Errorf("job worktree merge requires an <id> argument")
	}
	cli, err := newClient(config.InputCfgFile, jobConnOpts.server, jobConnOpts.token)
	if err != nil {
		return err
	}
	st, err := cli.MergeJobWorktree(id, job.MergeOptions{
		Squash:        jobWorktreeOpts.squash,
		CleanupOthers: jobWorktreeOpts.cleanupOthers,
		TodoDone:      jobWorktreeOpts.todoDone,
		Note:          jobWorktreeOpts.note,
		Comment:       jobWorktreeOpts.comment,
		Cleanup:       jobWorktreeOpts.cleanup,
	})
	if err != nil {
		return err
	}
	c.Printf("merged worktree %s into main checkout%s\n", st.Branch, baseSuffix(st.Base))
	if st.TodoDone {
		c.Printf("todo done       %s: %s\n", st.TodoID, st.TodoNote)
	}
	if st.Commented {
		c.Printf("comment         recorded on job %s\n", id)
	}
	if st.Removed {
		c.Printf("cleanup         worktree removed, branch %s deleted\n", st.Branch)
	}
	for _, other := range st.Cleaned {
		c.Printf("cleaned sibling worktree of job %s\n", other)
	}
	for _, w := range st.Warnings {
		c.Printf("warning: %s\n", w)
	}
	return nil
}

// baseSuffix renders " (on <branch>)" for the merge report.
func baseSuffix(base string) string {
	if base == "" {
		return ""
	}
	return " (on " + base + ")"
}

// runJobWorktreeList prints one line per managed worktree of the (project-filtered)
// job list. Branch state is fetched per job from the server so it is LIVE — `ls`
// answers "which branches are still unmerged / still dirty", not "what did the job
// look like when it ended".
func runJobWorktreeList(c *gcli.Command, _ []string) error {
	cli, err := newClient(config.InputCfgFile, jobConnOpts.server, jobConnOpts.token)
	if err != nil {
		return err
	}
	listed, err := cli.ListJobs(job.ListOpts{Project: jobWorktreeOpts.project, Limit: jobWorktreeOpts.limit})
	if err != nil {
		return err
	}
	// Only --worktree jobs carry one; a job whose row has no path (removed already,
	// or a job predating WT-01) is skipped rather than shown empty.
	var rows []job.WorktreeStatus
	for _, j := range listed {
		if j.WorktreePath == "" {
			continue
		}
		st, err := cli.GetJobWorktree(j.ID)
		if err != nil {
			return fmt.Errorf("job %s: %w", j.ID, err)
		}
		rows = append(rows, st)
	}
	if len(rows) == 0 {
		c.Printf("no managed worktrees\n")
		return nil
	}
	c.Printf("%-14s %-28s %-26s %5s %-6s %-7s %s\n", "JOB", "PROJECT", "BRANCH", "AHEAD", "DIRTY", "MERGED", "PATH")
	for _, st := range rows {
		state := "present"
		if !st.Exists {
			state = "MISSING"
		}
		if st.State == job.WorktreeStateGone {
			state = "GONE: directory is not a checkout of the branch"
		}
		c.Printf("%-14s %-28s %-26s %5d %-6s %-7s %s (%s)\n",
			st.JobID, st.Project, st.Branch, st.CommitsAhead,
			yesNo(st.Dirty), yesNo(st.Merged), st.Path, state)
	}
	return nil
}

// runJobWorktreeRemove removes one job's managed worktree on the server (which runs
// the git command), then reports what happened. It does not re-list: the returned
// status is the post-removal state.
func runJobWorktreeRemove(c *gcli.Command, _ []string) error {
	id := argID(c)
	if id == "" {
		return fmt.Errorf("job worktree rm requires an <id> argument")
	}
	cli, err := newClient(config.InputCfgFile, jobConnOpts.server, jobConnOpts.token)
	if err != nil {
		return err
	}
	st, err := cli.RemoveJobWorktree(id, jobWorktreeOpts.force, jobWorktreeOpts.deleteBranch)
	if err != nil {
		return err
	}
	c.Printf("removed worktree %s\n", st.Path)
	if jobWorktreeOpts.deleteBranch {
		c.Printf("deleted branch  %s\n", st.Branch)
	} else if st.Branch != "" {
		// The branch is the deliverable and is kept by default — say so, with the
		// hint that removes it, so nobody assumes the job's commits were dropped.
		c.Printf("kept branch     %s (use --delete-branch once it is merged)\n", st.Branch)
	}
	// A directory another process still holds (Windows) leaves everything else done:
	// say plainly what is left on disk instead of reporting a failure.
	for _, w := range st.Warnings {
		c.Printf("warning: %s\n", w)
	}
	return nil
}

// jobWaitOpts holds `job wait` flags.
var jobWaitOpts = struct {
	any      bool
	timeout  string
	interval string
}{}

// newJobWaitCmd builds `job wait <id>...`: block until the given jobs are terminal (all
// of them, or any one with --any), then report each one's status, exit code and title.
// It polls the existing read API (GET /v1/jobs/{id}) — no new HTTP route — so a script
// outside a session gets "wait for the work" without hand-rolling a poll loop.
func newJobWaitCmd() *gcli.Command {
	return &gcli.Command{
		Name: "wait",
		Desc: "Wait until the given jobs are terminal (all of them, or any with --any)",
		Config: func(c *gcli.Command) {
			bindConfigFlag(c)
			bindServerFlags(c)
			c.BoolOpt(&jobWaitOpts.any, "any", "", false, "return as soon as ANY of the jobs is terminal")
			c.StrOpt(&jobWaitOpts.timeout, "timeout", "", "", "give up after this duration (e.g. 90s, 30m); empty or 0 = wait forever")
			c.StrOpt(&jobWaitOpts.interval, "interval", "", "", "poll interval (default 2s)")
			c.AddArg("id", "job ids (several may be given)", true)
		},
		Func: runJobWait,
	}
}

func runJobWait(c *gcli.Command, args []string) error {
	ids := jobWaitIDs(c, args)
	if len(ids) == 0 {
		return fmt.Errorf("job wait requires at least one <id> argument")
	}
	cli, err := newClient(config.InputCfgFile, jobConnOpts.server, jobConnOpts.token)
	if err != nil {
		return err
	}
	interval := 2 * time.Second
	if s := strings.TrimSpace(jobWaitOpts.interval); s != "" {
		d, derr := time.ParseDuration(s)
		if derr != nil {
			return fmt.Errorf("invalid --interval %q: %w", s, derr)
		}
		if d > 0 {
			interval = d
		}
	}
	var deadline time.Time
	if s := strings.TrimSpace(jobWaitOpts.timeout); s != "" && s != "0" {
		d, derr := time.ParseDuration(s)
		if derr != nil {
			return fmt.Errorf("invalid --timeout %q: %w", s, derr)
		}
		if d > 0 {
			deadline = time.Now().Add(d)
		}
	}
	for {
		results := make([]job.JobResult, 0, len(ids))
		terminal := 0
		for _, id := range ids {
			res, gerr := cli.GetJob(id)
			if gerr != nil {
				return fmt.Errorf("job %s: %w", id, gerr)
			}
			results = append(results, res)
			if job.IsTerminal(res.Status) {
				terminal++
			}
		}
		// --any returns on the first terminal job, the default waits for every one.
		if terminal == len(ids) || (jobWaitOpts.any && terminal > 0) {
			printJobWaitResults(c, results)
			return nil
		}
		if !deadline.IsZero() && !time.Now().Before(deadline) {
			printJobWaitResults(c, results)
			var pending []string
			for _, res := range results {
				if !job.IsTerminal(res.Status) {
					pending = append(pending, res.ID+" ("+res.Status+")")
				}
			}
			return fmt.Errorf("timed out after %s waiting for %s", jobWaitOpts.timeout, strings.Join(pending, ", "))
		}
		time.Sleep(interval)
	}
}

// jobWaitIDs flattens the positional ids: gcli hands the parsed arguments both as the
// Func args and as the declared argument, so accept whichever carried them.
func jobWaitIDs(c *gcli.Command, args []string) []string {
	var out []string
	seen := make(map[string]bool, util.CapSum(len(args), 1))
	add := func(id string) {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			return
		}
		seen[id] = true
		out = append(out, id)
	}
	for _, id := range args {
		add(id)
	}
	if a := c.Arg("id"); a != nil {
		add(a.String())
	}
	return out
}

// printJobWaitResults reports one line per job: id, status, exit code, title.
func printJobWaitResults(c *gcli.Command, results []job.JobResult) {
	for _, res := range results {
		c.Printf("%-14s %-12s exit=%-4d %s\n", res.ID, res.Status, res.ExitCode, res.Title)
	}
}

// yesNo renders a boolean flag column in the `worktree ls` table.
func yesNo(v bool) string {
	if v {
		return "yes"
	}
	return "no"
}

// bindJobRunFlags registers the deliberately large `job run` option surface in
// help groups. Connection flags (--config/--server/--token) remain in the
// uncategorized section; the groups below describe the request itself.
func bindJobRunFlags(c *gcli.Command) {
	// Target: where the job should run and which project/agent it targets.
	c.StrOpt2(&jobRunOpts.project, "project,p", "project key (required)", jobRunOptCategory("Target", ""))
	c.StrOpt2(&jobRunOpts.agent, "agent,a", "agent key (required)", jobRunOptCategory("Target", ""))
	c.StrOpt2(&jobRunOpts.runner, "runner", "runner key (server = server-local; local is a compatibility alias)", jobRunOptCategory("Target", "server"))
	c.StrOpt2(&jobRunOpts.workerID, "worker-id", "target worker id for runner=worker (explicit routing)", jobRunOptCategory("Target", ""))
	c.StrOpt2(&jobRunOpts.workerLabels, "worker-labels", "comma-separated labels to auto-select a worker (runner=worker, when --worker-id is unset)", jobRunOptCategory("Target", ""))

	// Execution: command/prompt construction and execution policy.
	c.StrOpt2(&jobRunOpts.cwd, "cwd", "working directory within the project; determines where the job runs", jobRunOptCategory("Execution", "."))
	// WT-01: run in a managed git worktree (own branch gofer/<job-id>) so parallel
	// jobs stop sharing one checkout/index.
	c.BoolOpt2(&jobRunOpts.worktree, "worktree", "run in a managed git worktree of the project checkout (branch gofer/<job-id>, kept afterwards)", gflag.WithCategory("Execution"))
	c.StrOpt2(&jobRunOpts.worktreeBase, "worktree-base", "base ref for --worktree (default: the checkout's current HEAD)", jobRunOptCategory("Execution", ""))
	c.StrOpt2(&jobRunOpts.worktreeName, "worktree-name", "name of this job's --worktree (fills the project's {name} template; default: the job id)", jobRunOptCategory("Execution", ""))
	c.StrOpt2(&jobRunOpts.worktreeBranch, "branch", "branch name for --worktree (overrides the project's worktree.branch template)", jobRunOptCategory("Execution", ""))
	c.StrOpt2(&jobRunOpts.prompt, "prompt", "prompt text for cli-agent (use -- <argv...> for exec)", jobRunOptCategory("Execution", ""))
	c.StrOpt2(&jobRunOpts.file, "file,f", "submit a md+yaml task file (frontmatter params + prompt body)", jobRunOptCategory("Execution", ""))
	// SUP-01 P5：任务书模板——服务端把 <name>.md 渲染成 prompt（frontmatter 可给 agent/
	// timeout/tags/verify 等默认值），--var 供 {{变量}}，--prompt 是追加在模板正文后的补充。
	c.StrOpt2(&jobRunOpts.template, "template,t", "render the prompt from a task-book template (see `gofer template ls`)", jobRunOptCategory("Execution", ""))
	c.VarOpt(&jobRunOpts.templateVars, "var", "", "template variable k=v (repeatable; requires --template/-t)", gflag.WithCategory("Execution"))
	c.StrOpt2(&jobRunOpts.role, "role", "role preset: fills agent/system_prompt/project/tags when unset", jobRunOptCategory("Execution", ""))
	c.StrOpt2(&jobRunOpts.systemPrompt, "system-prompt", "resident system prompt injected via the agent (advanced; overrides role's)", jobRunOptCategory("Execution", ""))
	// N1 §B：指定模型（cli-agent 渲染 model_args，acp-agent 走协议；不给 = agent 自身默认）。
	c.StrOpt2(&jobRunOpts.permissionTier, "permission-tier", "acp-agent approval tier: auto (as configured, default) | ask | strict; it only tightens the project's approval gate and switches the agent to its acp.modes.ask mode when it has one", jobRunOptCategory("Execution", ""))
	c.StrOpt2(&jobRunOpts.model, "model", "model for the agent (cli-agent: its model_args, built in for claude/codex; acp-agent: picked over the protocol); default = the agent's own", jobRunOptCategory("Execution", ""))
	// gofer-f4z8：开一个继承旧会话上下文的【新】会话（agent 需配 from_session_args；与 resume 互斥）。
	c.StrOpt2(&jobRunOpts.fromSession, "from-session", "start a NEW agent session that inherits this earlier session's context (cli-agent with from_session_args, e.g. suag --from); unlike `job resume` the source session is not continued", jobRunOptCategory("Execution", ""))
	// N2 §B GATE-02：花费上限——执行侧按 agent 流式用量计量，越线即杀整棵进程树并判 failed（failure_class=budget）。
	jobRunOpts.budget.bind(c, "Execution")
	c.VarOpt(&jobRunOpts.agentArgs, "agent-arg", "", "extra arg appended to cli-agent argv (repeatable)", gflag.WithCategory("Execution"))
	c.VarOpt(&jobRunOpts.readDirs, "read-dir", "", "extra read-only directory (project-relative or absolute; repeatable)", gflag.WithCategory("Execution"))
	c.VarOpt(&jobRunOpts.lock, "lock", "", "project-relative directory lock path (repeatable)", gflag.WithCategory("Directory lock (advanced)"))
	c.StrOpt2(&jobRunOpts.lockWait, "lock-wait", "directory lock wait cap in seconds (0 = no cap, if server allows)", jobRunOptCategory("Directory lock (advanced)", ""))
	// bd h-aii-0ql3：只读 job（cli-agent 追加沙箱参数 / acp-agent session/set_mode）。
	c.BoolOpt2(&jobRunOpts.readOnly, "read-only", "run read-only: audit/analysis only, the agent cannot write (cli-agent read_only_args / acp-agent acp.modes.read_only)", gflag.WithCategory("Execution"))
	// JOB-11：同 cwd 串行锁的两个反转开关。默认规则 = 可写 agent job 独占其工作目录、
	// exec/只读 job 共享；两者都不给 = 交给 server 按默认规则判定（三态）。
	c.BoolOpt2(&jobRunOpts.exclusiveDir, "exclusive-dir", "force the exclusive same-directory lock for this job (an exec job included): no other exclusive job runs in this directory, its ancestors or its subdirectories", gflag.WithCategory("Directory lock (advanced)"))
	c.BoolOpt2(&jobRunOpts.sharedDir, "shared-dir", "give up the exclusive same-directory lock for this job (share the tree with other jobs, at your own risk)", gflag.WithCategory("Directory lock (advanced)"))
	c.BoolOpt2(&jobRunOpts.keepDirLock, "keep-dir-lock", "persistent session (--session): keep the directory lock while the session waits for input (default: give it back and take it again before the next turn)", gflag.WithCategory("Directory lock (advanced)"))
	// AUTO-05：输出停滞窗口。默认 = agent 配置 > server.stall_timeout_sec（900s）；exec job
	// 默认关（构建/测试本来就会长时间没输出），交互 job 恒关。gcli 无法区分"没给"与"给了 0"，
	// 所以"关掉"由 --no-stall 表达（与 --verify/--no-verify、--fallback/--no-fallback 同一手法）。
	c.IntOpt2(&jobRunOpts.stallTimeout, "stall-timeout", "kill the job after this many seconds without any output (default: the agent's setting, then the server's)", jobRunOptCategory("Execution", 0))
	c.BoolOpt2(&jobRunOpts.noStall, "no-stall", "never kill this job for silence (overrides --stall-timeout, the agent's and the server's settings)", gflag.WithCategory("Execution"))
	// GATE-01 S3：人工验收——agent 正常完成后停在 needs_review，等人 accept/reject。
	c.BoolOpt2(&jobRunOpts.review, "review", "require human review: on a normal completion the job parks in needs_review until someone accepts or rejects it", gflag.WithCategory("Execution"))
	// gofer-3nxa.4：验收标准——非 exec agent 的 prompt 末尾追加「## 验收标准」节，验收面板 / job review 显示。
	// gofer-3nxa.3：声明改动范围（验收时越界文件标「范围外」）+ 单次关闭「交付约定」节。
	c.VarOpt(&jobRunOpts.scope, "scope", "", "declared change scope: path globs relative to the repo root (comma-separated and/or repeatable); an exclusive job also narrows its directory lock to these paths; changed files outside it are marked in review", gflag.WithCategory("Execution"))
	c.BoolOpt2(&jobRunOpts.noScopeDisc, "no-scope-discipline", cliText("cli.job.flag.no_scope_discipline"), gflag.WithCategory("Execution"))
	c.StrOpt2(&jobRunOpts.acceptance, "acceptance", cliText("cli.job.flag.acceptance"), jobRunOptCategory("Execution", ""))
	c.StrOpt2(&jobRunOpts.checkPrompt, "check-prompt", "delivery-check requirement for the server-side structured checker (not a shell command)", jobRunOptCategory("Execution", ""))
	c.IntOpt2(&jobRunOpts.timeout, "timeout", "job timeout in seconds (0 = server default)", jobRunOptCategory("Execution", 0))
	c.BoolOpt2(&jobRunOpts.strictTimeout, "strict-timeout", "refuse a --timeout above the applicable limit with an error (naming the limit and its config key) instead of clamping it", gflag.WithCategory("Execution"))
	c.BoolOpt2(&jobRunOpts.session, "session", "keep an ACP agent in the same job across turns", gflag.WithCategory("Execution"))
	c.IntOpt2(&jobRunOpts.idleTimeout, "idle-timeout", "seconds to await the next session message (0 = 1800)", jobRunOptCategory("Execution", 0))
	c.IntOpt2(&jobRunOpts.maxSession, "max-session", "whole session ceiling in seconds (0 = unlimited)", jobRunOptCategory("Execution", 0))
	// 托管常驻会话（第 6 批）：不按空闲结束、不限最长时长。只在 --session 下有效，
	// 与 --idle-timeout / --max-session 同用报错——判定由 Submit 做，CLI 不另判。
	c.BoolOpt2(&jobRunOpts.allowDetach, "allow-detach", "processes the job starts keep running after the job ends, times out or is cancelled (default: they are all ended). A background service must redirect its own stdin/stdout/stderr (e.g. nohup cmd > svc.log 2>&1 < /dev/null &), or it holds the job's output open. Non-interactive commands only: not with --session, --worktree or an ACP agent", gflag.WithCategory("Execution"))
	c.BoolOpt2(&jobRunOpts.hosted, "hosted", "persistent session (--session) that never ends for being idle and has no maximum length: use it like an open terminal (cannot be combined with --idle-timeout / --max-session)", gflag.WithCategory("Execution"))
	// Resi dent-job child receipts (design 2026-11-03): a resident job that submits a job
	// with its own credential is woken when that job has a result. These two shape or turn
	// off that receipt for THIS submission; only a job credential's submit can carry them
	// (the server refuses them for any other caller).
	c.BoolOpt2(&jobRunOpts.noParentWake, "no-parent-wake", "do not wake the resident job that submits this job when it ends (only a job credential's submit registers a receipt)", gflag.WithCategory("Execution"))
	c.VarOpt(&jobRunOpts.parentWakeEv, "parent-wake-events", "", "with a resident parent: which child events wake it, comma-separated (job.terminal,job.needs_review,job.awaiting_approval,interaction.created; job.terminal is always included)", gflag.WithCategory("Execution"))
	// SUP-01 P2：验证步骤——agent 正常结束（exit 0）后在同一个 cwd/env 里跑的验收命令；
	// 失败即 job failed。CLI 收一整条命令行（shell-words 拆 argv；gofer 不经过 shell，
	// 需要 shell 就写成 --verify 'bash -lc "…"'）。
	c.StrOpt2(&jobRunOpts.verify, "verify", "command to run after the agent finishes (shell-words, no shell); a non-zero exit fails the job", jobRunOptCategory("Execution", ""))
	c.IntOpt2(&jobRunOpts.verifyTime, "verify-timeout", "timeout for the --verify step in seconds (0 = project default, 600s)", jobRunOptCategory("Execution", 0))
	c.BoolOpt2(&jobRunOpts.noVerify, "no-verify", "do not run the project's default verify step for this job", gflag.WithCategory("Execution"))
	// SUP-01 P3：故障转移——agent 因供应商错误挂掉时改派下一个候选（覆盖项目/agent 级配置）。
	c.StrOpt2(&jobRunOpts.fallback, "fallback", "comma-separated fallback agents for a transient failure (e.g. omp,claude); overrides the project/agent lists", jobRunOptCategory("Execution", ""))
	c.BoolOpt2(&jobRunOpts.noFallback, "no-fallback", "do not hand this job to a fallback agent (overrides every configured list)", gflag.WithCategory("Execution"))
	// R2/AUTO-03：失败重试。本 job 的策略压过 server/agent/project 配置层（request >
	// project > agent > server）。gcli 分不清"没给"与"给了空"，所以"关掉"由 --no-retry
	// 表达（显式 max_attempts:1，与 --no-fallback/--no-stall 同一手法）。
	c.StrOpt2(&jobRunOpts.retry, "retry", "re-run this job after a failure: <n>[:<b1,b2,...>] (n = total attempts including the first; the backoff table defaults to 30,120,300,900,3600)", jobRunOptCategory("Execution", ""))
	c.StrOpt2(&jobRunOpts.retryOn, "retry-on", "with --retry: only re-run on these exit codes, comma-separated (default: any non-zero exit)", jobRunOptCategory("Execution", ""))
	c.BoolOpt2(&jobRunOpts.noRetry, "no-retry", "never re-run this job after a failure (overrides every configured policy)", gflag.WithCategory("Execution"))
	// XFER-01 X2：随 job 传文件——--upload 在提交前把本地文件暂存到 server，执行机在 agent
	// 开跑前放到 job 的 cwd 里（放不下即 job failed、agent 不启动）；--collect 在 job 结束
	// 后按 glob 在同一个 cwd 收文件，回传落进该 job 的 artifacts/collected/。
	c.VarOpt(&jobRunOpts.upload, "upload", "", "local file to place on the executing machine: <local path>:<dest relative to the job cwd> (repeatable)", gflag.WithCategory("Execution"))
	c.VarOpt(&jobRunOpts.collect, "collect", "", "glob collected from the job's cwd into its artifacts after the job ends (repeatable, e.g. 'tmp/out/*.csv')", gflag.WithCategory("Execution"))
	// JOB-10：技能绑定——--skill 追加到 server/agent/project 三级并集（可重复）；--no-skills
	// 关掉本次的所有绑定。物化到 job 私有 result_dir、不写项目工作树；exec agent 不带 skills。
	c.VarOpt(&jobRunOpts.skill, "skill", "", "skill to mount into this job's private dir (repeatable; adds to the server/agent/project bindings)", gflag.WithCategory("Execution"))
	c.BoolOpt2(&jobRunOpts.noSkills, "no-skills", "mount no skills for this job (overrides every configured binding)", gflag.WithCategory("Execution"))
	// MCP-06：注册表里的 MCP server——--mcp 追加到 server/agent/project 三级并集（可重复、可逗号分隔）；--no-mcp 全部关闭。
	c.VarOpt(&jobRunOpts.mcp, "mcp", "", "registry MCP server to give this job (repeatable or comma-separated; adds to the server/agent/project bindings)", gflag.WithCategory("Execution"))
	c.VarOpt(&jobRunOpts.secret, "secret", "", "secret to give this job by name (repeatable or comma-separated; declared under secrets: and allowed by the project; server runner only)", gflag.WithCategory("Execution"))
	c.BoolOpt2(&jobRunOpts.noMCP, "no-mcp", "give this job no registry MCP servers (overrides every configured binding)", gflag.WithCategory("Execution"))
	// GIT-02：--worktree job 结束（或验收通过）后的交付方式，覆盖项目的 delivery.mode。
	c.StrOpt2(&jobRunOpts.deliver, "deliver", "with --worktree: deliver the branch once done / accepted: none | merge | push | pr (overrides the project's delivery.mode)", jobRunOptCategory("Execution", ""))
	c.StrOpt2(&jobRunOpts.deliverBranch, "deliver-branch", "with --deliver push|pr: the remote branch name", jobRunOptCategory("Execution", ""))
	// JOB-06①：强制规则——--rule 追加到 server/agent/project 四级并集（可重复）；--no-rules
	// 关掉本次的全部规则（user caller 专用：job 凭证提交的 job 关不掉规则）。规则在提交时
	// 注入 prompt 顶部，随 request_json 存档。
	c.VarOpt(&jobRunOpts.rule, "rule", "", "MANDATORY rule to inject at the top of this job's prompt (repeatable; adds to the server/agent/project bindings)", gflag.WithCategory("Execution"))
	c.BoolOpt2(&jobRunOpts.noRules, "no-rules", "inject no rules for this job (overrides every configured binding; a job credential may not use this)", gflag.WithCategory("Execution"))
	// F-f：per-job env（补 CLI 缺口；`--env K=V` 可重复）。值随 request_json 落库，帮助文本
	// 明确警告不要放密钥（密钥走 agent.env / 平台 secret，JOB-06② 之前没有引用语法）。
	c.VarOpt(&jobRunOpts.env, "env", "", "extra env var for the job process: K=V (repeatable). The value is stored with the job (request_json) — never pass secrets here", gflag.WithCategory("Execution"))
	c.BoolOpt2(&jobRunOpts.noSecretCheck, "no-secret-check", "disable the advisory secret-shape scan before submitting this job", gflag.WithCategory("Execution"))

	// gofer-9b1b 待批 job：提交后停在 awaiting_approval，人在 web 批准才执行（不占名额/目录锁）。
	c.BoolOpt2(&jobRunOpts.hold, "hold", "hold the job for a person's approval: it parks in awaiting_approval and runs only after someone approves it in the web console (or gofer job approve outside an agent session); rejected or expired = cancelled, never run", gflag.WithCategory("Approval"))
	c.StrOpt2(&jobRunOpts.holdReason, "hold-reason", "why the job needs approval, shown to the approver (with --hold)", jobRunOptCategory("Approval", ""))
	c.IntOpt2(&jobRunOpts.holdTimeout, "hold-timeout", "seconds to wait for a decision before the job is cancelled (0 = server.hold.default_timeout_sec, 86400; above server.hold.max_timeout_sec is refused)", jobRunOptCategory("Approval", 0))

	// Submission: provenance and grouping metadata.
	c.StrOpt2(&jobRunOpts.title, "title", "optional job title", jobRunOptCategory("Submission", ""))
	c.StrOpt2(&jobRunOpts.tags, "tags", "comma-separated free-form tags for the job (search dimension, e.g. --tags ci,nightly)", jobRunOptCategory("Submission", ""))
	c.StrOpt2(&jobRunOpts.plan, "plan", "attach the job to a plan (grouping key)", jobRunOptCategory("Submission", ""))
	c.StrOpt2(&jobRunOpts.todo, "todo", "run this job for a plan todo: the plan is resolved from the todo, the item turns doing and its outcome/commits are written back to its note", jobRunOptCategory("Submission", ""))
	c.StrOpt2(&jobRunOpts.issue, "issue", "link this job to a repository tracker issue", jobRunOptCategory("Submission", ""))
	c.StrOpt2(&jobRunOpts.trackerID, "tracker-id", "tracker repository identity used with --issue", jobRunOptCategory("Submission", ""))
	c.StrOpt2(&jobRunOpts.primeKeywords, "prime-keywords", "comma-separated subsystems / languages / modules this task touches: the injected tracker-prime matches them (with the title and the prompt head) against the memories' keywords, keys, tags and summaries, injecting the matching ones in full and first (default: $GOFER_PRIME_KEYWORDS)", jobRunOptCategory("Submission", ""))
	c.StrOpt2(&jobRunOpts.channel, "channel", "submission channel recorded as provenance (cli/web/mcp/...)", jobRunOptCategory("Submission", "cli"))
	c.StrOpt2(&jobRunOpts.sourceSessionID, "source-session-id", "authenticated terminal session submitting this job; never the agent target session", jobRunOptCategory("Submission", ""))
	// gofer-3db4: 结束时通知提交会话（默认关：每次通知都起一个传话人进程，只在明说时用）。
	c.BoolOpt2(&jobRunOpts.notify, "notify", "tell the submitting session through the gofer messenger when this job ends (a system notice; off by default because each notice starts a messenger process)", gflag.WithCategory("Submission"))
	c.BoolOpt2(&jobRunOpts.noNotify, "no-notify", "do not notify the submitting session when this job ends (a --hold job run from an agent session notifies that session by default)", gflag.WithCategory("Submission"))
	c.StrOpt2(&jobRunOpts.notifySession, "notify-session", "session id to notify when this job ends (implies --notify); also accepts a persistent session job id (job-…), which gets the result as its next turn; default: the source session, else the agent session this command runs in ($GOFER_SESSION_ID / $CLAUDE_CODE_SESSION_ID)", jobRunOptCategory("Submission", ""))

	// Wait: synchronous submission and client-side polling controls.
	c.BoolOpt2(&jobRunOpts.wait, "wait", "poll until the job reaches a terminal state", gflag.WithCategory("Wait"))
	c.BoolOpt2(&jobRunOpts.sync, "sync", "submit synchronously: server waits for terminal state, then returns", gflag.WithCategory("Wait"))
	c.IntOpt2(&jobRunOpts.waitTimeout, "wait-timeout", "sync wait cap in seconds (0 = server default 30s)", jobRunOptCategory("Wait", 0))

	// Interactive: pty-specific controls.
	c.BoolOpt2(&jobRunOpts.interactive, "interactive", "request an interactive pty job", gflag.WithCategory("Interactive"))
	c.IntOpt2(&jobRunOpts.cols, "cols", "initial terminal columns for --interactive (0 = server default 80)", jobRunOptCategory("Interactive", 0))
	c.IntOpt2(&jobRunOpts.rows, "rows", "initial terminal rows for --interactive (0 = server default 24)", jobRunOptCategory("Interactive", 0))

	// exec argv after `--`, e.g. `job run -a exec -- go version`.
	c.AddArg("cmd", "raw command for exec agent (after --)", false, true)
}

// newClient loads the config and builds an HTTP client. The server address
// priority is: --server flag > server.addr from config (plan §9-P6). The token
// is resolved from config/env (and an optional --token override) so it never
// needs to appear in shell history. A bare host:port is normalised and
// 0.0.0.0 -> 127.0.0.1 (see client.NormalizeBaseURL).
//
// In client mode (GOFER_RUN_MODE=client) there is no local config to point at, so
// a missing address is reported as the connection env the node is supposed to
// carry instead of the generic "no config file" hint (which would send the
// operator looking for a config.yaml a client node must not have).
func newClient(configPath, serverFlag, tokenFlag string) (*client.Client, error) {
	cfg, path, err := config.Load(configPath)
	if err != nil {
		return nil, err
	}
	addr := cfg.Server.Addr
	if serverFlag != "" {
		addr = serverFlag
	}
	if config.IsClientRunMode() {
		// A client node's address arrives from --server (bound to the
		// ${GOFER_SERVER_ADDR} env default) or from an explicitly named --config;
		// with neither, ApplyDefaults' fallback address would point at a local
		// 0.0.0.0:8765 nobody is serving — so fail with the client-node hint.
		if path == "" && serverFlag == "" {
			return nil, fmt.Errorf("client mode: set GOFER_SERVER_ADDR/GOFER_SERVER_TOKEN in $GOFER_CONFIG_DIR/.env or pass -s/--token")
		}
		return client.New(addr, resolveClientToken(&cfg.Server, tokenFlag)), nil
	}
	// 配置文件缺失(path=="") 且未显式指定 server 时，ApplyDefaults 会静默回落到
	// DefaultAddr(0.0.0.0:8765)，导致请求失败时报出含糊的 connection refused/404，
	// 用户不知道根因是"没配置也没指定 server"。这里在构造 client 前 fail-fast 报清晰错误。
	// serverFlag 已经过 gcli 的 ${GOFER_SERVER_ADDR} 环境变量插值(含 dotenv 加载后的
	// GOFER_CONFIG_DIR/.env)，非空即视为"显式指定"，不误伤正常配置场景。
	if path == "" && serverFlag == "" {
		return nil, errors.New(cliText("cli.job.err.no_config"))
	}
	if addr == "" {
		return nil, fmt.Errorf("no server address: pass --server or set server.addr in config")
	}
	token := resolveClientToken(&cfg.Server, tokenFlag)
	return client.New(addr, token), nil
}

// resolveClientToken resolves the bearer token for client-side calls.
// Precedence (highest first): explicit --token flag > GOFER_JOB_TOKEN >
// GOFER_SERVER_TOKEN env > server.token_env > server.token.
//
// GOFER_JOB_TOKEN (SEC-01) sits directly under the explicit flag because it is set by
// gofer itself, for the job this process is running inside: a `gofer job comment`
// typed by an agent must authenticate as that job, not as the server token that is no
// longer in the environment at all. An explicit --token still wins, so a human (or a
// script that must act as a user) can override it deliberately.
//
// The GOFER_SERVER_TOKEN env fallback used to be carried via the --token flag's
// ${ENV} default, but gcli interpolates that into --help and leaks the token
// (xu64.1); it is resolved here at runtime instead.
func resolveClientToken(sc *config.ServerConfig, flagToken string) string {
	if flagToken != "" {
		return flagToken
	}
	if v := os.Getenv(job.EnvJobToken); v != "" {
		return v
	}
	if v := os.Getenv("GOFER_SERVER_TOKEN"); v != "" {
		return v
	}
	token := sc.Token
	if sc.TokenEnv != "" {
		if v := os.Getenv(sc.TokenEnv); v != "" {
			token = v
		}
	}
	return token
}

// argID returns the required <id> positional from the gcli-bound named arg.
// id is declared via AddArg(..., true), so gcli enforces presence; this only
// reads the bound value.
func argID(c *gcli.Command) string {
	if c != nil {
		if a := c.Arg("id"); a != nil {
			return a.String()
		}
	}
	return ""
}

// runJobInteractions lists a job's interactions (question/choice/confirmation and —
// for an acp-agent under an approval policy — the permission requests waiting for a
// human). Each permission line names the gated tool call, and every line lists the
// option ids an answer may name, so `job answer` can be driven straight from it.
func runJobInteractions(c *gcli.Command, _ []string) error {
	id := argID(c)
	if id == "" {
		return fmt.Errorf("job interactions requires an <id> argument")
	}
	cli, err := newClient(config.InputCfgFile, jobConnOpts.server, jobConnOpts.token)
	if err != nil {
		return err
	}
	list, err := cli.GetInteractions(id)
	if err != nil {
		return err
	}
	if len(list) == 0 {
		c.Printf("job %s has no interactions\n", id)
		return nil
	}
	for _, it := range list {
		c.Printf("%s  %-8s %-12s %s\n", it.ID, it.Status, it.Type, interactionSummary(it))
		if opts := interactionOptions(it.Options); opts != "" {
			c.Printf("    options: %s\n", opts)
		}
	}
	return nil
}

// runJobAnswer answers one pending interaction. For a permission interaction the
// answer is one of the ACP option ids (`allow-once-id`, `reject-once-id`, …) — the
// agent's own option is relayed to it verbatim, so gofer never decides for the agent
// what a rejection means.
func runJobAnswer(c *gcli.Command, _ []string) error {
	id, iid := argID(c), argString(c, "interaction-id")
	answer := argString(c, "answer")
	if id == "" || iid == "" || answer == "" {
		return fmt.Errorf("job answer requires <id> <interaction-id> <answer>")
	}
	cli, err := newClient(config.InputCfgFile, jobConnOpts.server, jobConnOpts.token)
	if err != nil {
		return err
	}
	it, err := cli.AnswerInteraction(id, iid, answer)
	if err != nil {
		return err
	}
	c.Printf("interaction %s answered: %s (status=%s, by=%s)\n", it.ID, it.Answer, it.Status, it.AnsweredBy)
	return nil
}

// interactionSummary renders an interaction's one-line description: for a permission
// request (GATE-01 §1) the gated tool call comes first — kind, title, the files it
// touches and the truncated raw input — followed by the prompt and the policy hint.
func interactionSummary(it job.Interaction) string {
	var parts []string
	if tc := it.ToolCall; tc != nil {
		tool := "tool call"
		if tc.Kind != "" {
			tool = "[" + tc.Kind + "]"
		}
		if tc.Title != "" {
			tool += " " + strconv.Quote(tc.Title)
		}
		if len(tc.Locations) > 0 {
			tool += " @" + strings.Join(tc.Locations, ",")
		}
		if tc.RawInputSummary != "" {
			tool += " input=" + tc.RawInputSummary
		}
		parts = append(parts, tool)
	}
	if it.Prompt != "" {
		parts = append(parts, it.Prompt)
	}
	if it.PolicyHint != "" {
		parts = append(parts, "("+it.PolicyHint+")")
	}
	if it.Answer != "" {
		parts = append(parts, "answer="+it.Answer)
	}
	return strings.Join(parts, " ")
}

// interactionOptions renders "label=value" pairs (label falls back to the value), so
// the ids to pass to `job answer` are visible without another call.
func interactionOptions(opts []job.InteractionOption) string {
	if len(opts) == 0 {
		return ""
	}
	out := make([]string, 0, len(opts))
	for _, o := range opts {
		label := o.Label
		if label == "" {
			label = o.Value
		}
		out = append(out, label+"="+o.Value)
	}
	return strings.Join(out, ", ")
}

// argString reads a named positional argument ("" when absent).
func argString(c *gcli.Command, name string) string {
	if c != nil {
		if a := c.Arg(name); a != nil {
			return a.String()
		}
	}
	return ""
}

// runJobRun submits a job. With -f/--file it reads a md+yaml task file and
// submits it as text/markdown (frontmatter params + prompt body). Otherwise
// prompt comes from --prompt (cli-agents) and exec argv comes from the arrayed
// `cmd` arg, i.e. the tokens after `--` (e.g. `job run -a exec -- go version`).
// --sync asks the server to wait for the terminal state; a 202/async fallback
// transparently degrades to client-side polling.
func runJobRun(c *gcli.Command, _ []string) error {
	autoDetectJobProject(c)
	guardInteractiveSync(c)
	guardHoldSync(c)

	cli, err := newClient(config.InputCfgFile, jobConnOpts.server, jobConnOpts.token)
	if err != nil {
		return err
	}

	if err := checkJobRunSources(c); err != nil {
		return err
	}

	var sub client.SubmitResult
	if jobRunOpts.file != "" {
		sub, err = submitMarkdownFile(c, cli)
	} else {
		sub, err = submitJSONJob(c, cli)
	}
	if err != nil {
		return err
	}
	res := sub.Job
	// gofer-9b1b: a held job is NOT running; neither line may read "finished" (the
	// session hook would take that as the job's end). gofer-dzv3: neither is a job an
	// update parked for idle — it starts by itself once the update goes ahead.
	held := res.Status == job.StatusAwaitingApproval
	parked := res.Status == job.StatusPausedForUpdate
	if held {
		printHeldSubmit(c, cli, sub)
	} else if parked {
		c.Printf("job %s submitted: status=%s result_dir=%s (parked: an update is waiting for the server to go idle; it starts by itself when the update goes ahead)\n",
			res.ID, res.Status, res.ResultDir)
	} else {
		c.Printf("job %s submitted: status=%s result_dir=%s%s\n", res.ID, res.Status, res.ResultDir, timeoutClampSuffix(res))
	}
	// gofer-rge0: a job that queues on the DIRECTORY LOCK at submit must say so here.
	// Without it `job run` prints only "submitted: status=queued" and the caller has no
	// idea the work is parked behind another job (holding the lock) for possibly hours.
	if locked, ok := jobRunWaitingDir(cli, res); ok {
		printWaitingDir(c, locked)
	}
	// gofer-3db4: say WHICH session the end-notification will reach, so a wrong
	// target is visible at submit rather than only after the job is over.
	if target := jobRunNotifyTargetOf(res); target != "" {
		c.Println(cliText("cli.job.run.notify", "session", shortSID(target)))
	}
	// bd h-aii-s9ck: the server clamps timeout_sec to the project ceiling. Say so on
	// stderr (never silently truncate a long job's budget) — the job will be killed
	// at res.TimeoutSec, not at what was asked for.
	if res.TimeoutClamped {
		fmt.Fprintf(os.Stderr, "warning: %s (pass --strict-timeout to refuse instead of clamping)\n", timeoutClampNote(res))
	}
	warnJobRunEnvIgnoredByRunner(c, res)

	// --wait (client polling) or a sync submit that fell back to async (202): poll
	// until terminal. A sync submit that completed server-side already returns the
	// final result, so no extra poll is needed.
	// A held job answers async at once; it is only waited on with an explicit --wait.
	// A parked job is answered the same way: it cannot finish before the update does.
	polled := false
	if jobRunOpts.wait || (sub.Async && !held && !parked) {
		final, err := waitTerminal(cli, res.ID, jobRunWaitSec(res, jobRunOpts.timeout))
		if err != nil {
			return err
		}
		res = final
		polled = true
	}
	// Print the terminal line for any wait/sync flow (sync that finished
	// server-side, sync/md that fell back to polling, or --wait).
	if polled || (jobRunOpts.sync && !held && !parked) || job.IsFinished(res.Status) {
		c.Printf("job %s finished: status=%s exit_code=%d\n", res.ID, res.Status, res.ExitCode)
		if shouldPrintJobStderr(res) {
			if logs, e := cli.GetLogsWindow(res.ID, client.LogOpts{Stream: "stderr", Lines: 20}); e == nil && logs != "" {
				fmt.Fprint(os.Stderr, "--- stderr (last 20 lines) ---\n", logs)
			}
		}
	}
	// F2: an implementation job (anything but the shell runner) dispatched from a session
	// that has no flow in progress gets one hint, at the end of the output.
	if stageRemindAgent(res.Agent) {
		project := res.ProjectKey
		if project == "" {
			project = jobRunOpts.project
		}
		stageRemind(c, cli, project)
	}
	return nil
}

// printWaitingDir prints the two lines of a job queued on the directory lock (JOB-11):
// WHO holds it and on which paths, then what the caller can do about it. `job show` and
// the `job run` submit (gofer-rge0) print the same two lines from here, so the wording
// and the i18n keys cannot drift apart.
func printWaitingDir(c *gcli.Command, res job.JobResult) {
	lockPaths := res.LockPaths
	if len(lockPaths) == 0 {
		lockPaths = []string{res.Cwd}
	}
	lockSource := "cli.job.show.waiting_dir_source_cwd"
	if res.LockSource == "scope" {
		lockSource = "cli.job.show.waiting_dir_source_scope"
	} else if len(res.LockPaths) > 0 {
		lockSource = "cli.job.show.waiting_dir_source_lock"
	}
	c.Printf("waiting_dir: holder=%s lock_paths=%s %s\n", res.WaitingOnJob, strings.Join(lockPaths, ", "), cliText(lockSource))
	c.Println(cliText("cli.job.show.waiting_dir_help"))
}

// jobRunWaitingDir reports the submit snapshot to print the waiting_dir lines from
// (gofer-rge0), when the job this submit created is queued on a directory lock.
//
// A submit answers before the job's own goroutine takes the lock, so the response's
// status is normally `queued` even when the job is about to park on the holder — and
// under load that goroutine may not have run yet when the first read arrives. A job that
// has not started yet (queued / waiting_dir) is therefore read back until it either shows
// `waiting_dir` or leaves that window (running, or another queue). A running / finished
// or non-exclusive job costs no request at all: it cannot be waiting on the lock (JOB-11).
func jobRunWaitingDir(cli *client.Client, res job.JobResult) (job.JobResult, bool) {
	switch {
	case res.Status == job.StatusWaitingDir:
	case res.Status == job.StatusQueued && res.DirExclusive:
	default:
		return job.JobResult{}, false
	}
	deadline := time.Now().Add(waitingDirProbeWindow)
	for {
		fresh, err := cli.GetJob(res.ID)
		if err != nil {
			// The submit itself succeeded: a failed read only costs the hint, never the job.
			if res.Status == job.StatusWaitingDir {
				return res, true // the submit already said so — print what it said
			}
			return job.JobResult{}, false
		}
		if fresh.Status == job.StatusWaitingDir {
			return fresh, true
		}
		// No longer queued: it took the lock and is running (or ended), so this job is not
		// waiting for anybody.
		if fresh.Status != job.StatusQueued || !time.Now().Before(deadline) {
			return job.JobResult{}, false
		}
		time.Sleep(waitingDirProbeInterval)
	}
}

// waitingDirProbeWindow bounds the read-back above: long enough for a submitted job's own
// goroutine to reach the directory lock on a loaded server, short enough that a job queued
// on a concurrency SLOT (not the lock) does not visibly stall `job run`.
const (
	waitingDirProbeWindow   = time.Second
	waitingDirProbeInterval = 50 * time.Millisecond
)

// warnJobRunEnvIgnoredByRunner warns when --env cannot reach the job's runner
// (F-f). --env is applied by the server process that spawns the job, so a worker
// /peer/remote runner never sees those variables (SEC-01: the variable stays on
// the execution machine) — without this line the caller would believe the
// variable travelled. The runner is taken from the submit RESULT, which is the
// server's resolved runner, so a template/role-resolved one is covered too; an
// empty echo (an old/fake server that does not report it) warns about nothing
// rather than guessing from the --runner flag.
func warnJobRunEnvIgnoredByRunner(c *gcli.Command, res job.JobResult) {
	if len(jobRunOpts.env) == 0 || res.Runner == "" {
		return
	}
	if config.IsBuiltinLocalRunnerName(res.Runner) {
		return
	}
	c.Printf("warning: --env is only applied to jobs the server runs itself; runner %s will not see these variables\n", res.Runner)
}

func shouldPrintJobStderr(res job.JobResult) bool {
	return res.ExitCode != 0 || res.Status == job.StatusFailed || res.Status == job.StatusTimeout || res.Status == job.StatusCancelled
}

// guardInteractiveSync forces async submission for --interactive jobs (tools-l8p).
// Interactive jobs are resident pty sessions with no natural terminal state, so a
// --sync submit would block the POST response for up to the server wait cap
// (SubmitSync's 30-60s) before runJobRun ever reaches the "job %s submitted"
// print — starving scripts that need the id right away to watch/attach next.
func guardInteractiveSync(c *gcli.Command) {
	if (jobRunOpts.interactive || jobRunOpts.session) && jobRunOpts.sync {
		c.Println("note: --sync is ignored for a resident session; submitting async so the job id prints immediately")
		jobRunOpts.sync = false
	}
}

// guardHoldSync forces async submission for a held job (gofer-9b1b): it waits for a
// person, not for a process, so a synchronous submit would only time out. The note
// says so; --wait still polls until the job ends (approved and run, rejected or
// expired).
func guardHoldSync(c *gcli.Command) {
	if jobRunOpts.hold && jobRunOpts.sync {
		c.Println("note: --sync is ignored for a held job (it waits for a person's approval); submitting async — add --wait to block until it ends")
		jobRunOpts.sync = false
	}
}

// timeoutClampNote says what was clamped, to what and by which config key, e.g.
// "timeout 10800s clamped to 3600s by server.max_job_timeout_sec". A row from before the
// source was recorded names only the limit.
func timeoutClampNote(res job.JobResult) string {
	note := fmt.Sprintf("timeout %ds clamped to %ds", res.RequestedTimeoutSec, res.TimeoutSec)
	switch {
	case res.TimeoutLimitKey != "":
		return note + " by " + res.TimeoutLimitKey
	case res.TimeoutLimitSource != "":
		return note + " by the " + res.TimeoutLimitSource + " limit"
	}
	return note + " by the job timeout ceiling"
}

// timeoutClampSuffix is appended to the stdout "submitted" line: a clamped job's real
// deadline is the one thing a caller reading only stdout must not miss.
func timeoutClampSuffix(res job.JobResult) string {
	if !res.TimeoutClamped {
		return ""
	}
	return fmt.Sprintf(" timeout=%ds (clamped from %ds)", res.TimeoutSec, res.RequestedTimeoutSec)
}

// printHeldSubmit prints the two submit lines of a held job: the submitted line (the
// session hook registers its watch from it) and where a person approves it.
func printHeldSubmit(c *gcli.Command, cli *client.Client, sub client.SubmitResult) {
	res := sub.Job
	expires := ""
	if res.Hold != nil && res.Hold.ExpiresAt > 0 {
		expires = " expires_at=" + time.Unix(res.Hold.ExpiresAt, 0).Format(time.RFC3339)
	}
	c.Printf("job %s submitted: status=%s%s result_dir=%s\n", res.ID, res.Status, expires, res.ResultDir)
	c.Printf("awaiting approval: %s\n", cli.ApprovalURL(res.ID, sub.ApproveURL))
}

// jobRunWaitSec is the client wait window of `job run --wait`: the job's own timeout,
// plus — for a held job — the hold timeout, since it may wait that long before it even
// starts. 0 (no --timeout) keeps the window open: the server drives every job (a held
// one included, by its expiry) to an end.
func jobRunWaitSec(res job.JobResult, timeoutSec int) int {
	if timeoutSec <= 0 {
		return 0
	}
	if res.Status == job.StatusAwaitingApproval && res.Hold != nil {
		return timeoutSec + res.Hold.TimeoutSec
	}
	return timeoutSec
}

// holdPollInterval is how often `job run --wait` re-reads a job that is still awaiting
// approval: a decision takes a person minutes, so there is no point asking every 300ms.
// A var so tests can shorten it.
var holdPollInterval = 5 * time.Second

// autoDetectJobProject mirrors the `job run` D7 convenience: only when -p is
// absent, resolve the current directory to a configured project and relative cwd.
// Schedule add reuses it before building the stored JobRequest template.
//
// F-g: when the cwd matches NO project, fall back to the `default` project (the
// workspace `gofer init` registers, or the built-in one the server injects) and say so on stderr — the stdout of `job run` is
// parsed by scripts, so the hint must not land there. A config with no `default` and no
// resolvable home keeps the pre-existing "--project/-p is required" error. The fallback is
// skipped when --role/--template is given: those carry their own project server-side
// and filling in `default` would silently override it.
func autoDetectJobProject(c *gcli.Command) {
	if jobRunOpts.project != "" {
		return
	}
	if cfg, _, err := config.Load(config.InputCfgFile); err == nil {
		// The server serves a built-in `default` when none is declared; mirror it here so
		// the fallback below agrees with what the server will accept.
		config.InjectDefaultProject(cfg)
		// config-into-db T7: in store mode the project table lives in the database, so read
		// the server's (the file's own table may be empty). A reply that never came means no
		// project can be matched — say why instead of quietly submitting to `default`.
		table, terr := storeProjectTable(cfg)
		if terr != nil {
			fmt.Fprintf(jobRunStderr, "note: cannot read the projects from the server: %v\n", terr)
			return
		}
		if abs, e := filepath.Abs("."); e == nil {
			if key, rel, found := table.resolve(abs); found {
				jobRunOpts.project = key
				if jobRunOpts.cwd == "" || jobRunOpts.cwd == "." {
					jobRunOpts.cwd = rel
				}
				c.Printf("auto-detected project %q (cwd=%s)\n", key, rel)
				return
			}
		}
		if jobRunOpts.role != "" || jobRunOpts.template != "" {
			return
		}
		if def := table.hostPath(defaultWorkspaceProjectKey); def != "" {
			jobRunOpts.project = defaultWorkspaceProjectKey
			fmt.Fprintf(jobRunStderr, "note: current directory matches no project; using the default project %q (%s)\n",
				defaultWorkspaceProjectKey, def)
		}
	}
}

// jobRunStderr is where `job run` writes advisory lines that must NOT pollute the
// stdout a script parses (F-g). A var, not os.Stderr directly, so tests can capture it.
var jobRunStderr io.Writer = os.Stderr

// submitMarkdownFile reads the -f task file and submits it as text/markdown. It
// rejects mixing -f with --prompt or a post-`--` argv (the file is the single
// source of params + prompt).
func submitMarkdownFile(c *gcli.Command, cli *client.Client) (client.SubmitResult, error) {
	if jobRunOpts.prompt != "" {
		return client.SubmitResult{}, fmt.Errorf("--file/-f and --prompt are mutually exclusive")
	}
	if a := c.Arg("cmd"); a != nil && len(a.Strings()) > 0 {
		return client.SubmitResult{}, fmt.Errorf("--file/-f and a post-`--` argv are mutually exclusive")
	}
	// XFER-01 X2: the file steps are flags of this command (`--upload` stages through
	// the client, which the md path does not run); a task file carries them in its
	// frontmatter instead, where they are a static part of the request.
	if len(jobRunOpts.upload) > 0 || len(jobRunOpts.collect) > 0 {
		return client.SubmitResult{}, fmt.Errorf("--upload/--collect are not available with --file/-f: put them in the task file's frontmatter")
	}
	// JOB-10: same reason — the md path submits the file verbatim, so a --skill here
	// would be dropped in silence; the frontmatter's own skills:/no_skills: carry it.
	if len(jobRunOpts.skill) > 0 || jobRunOpts.noSkills {
		return client.SubmitResult{}, fmt.Errorf("--skill/--no-skills are not available with --file/-f: put them in the task file's frontmatter")
	}
	if len(jobRunOpts.mcp) > 0 || jobRunOpts.noMCP {
		return client.SubmitResult{}, fmt.Errorf("--mcp/--no-mcp are not available with --file/-f: put them in the task file's frontmatter (mcp: / no_mcp:)")
	}
	if len(jobRunOpts.secret) > 0 {
		return client.SubmitResult{}, fmt.Errorf("--secret is not available with --file/-f: put it in the task file's frontmatter (secrets:)")
	}
	// JOB-06①: same reason — the md path submits the file verbatim, so a --rule here
	// would be dropped in silence; the frontmatter's own rules:/no_rules: carry it.
	if len(jobRunOpts.rule) > 0 || jobRunOpts.noRules {
		return client.SubmitResult{}, fmt.Errorf("--rule/--no-rules are not available with --file/-f: put them in the task file's frontmatter")
	}
	// F-f: --env is a flag-only input (the md frontmatter has its own env: map), and a
	// silently dropped one would run the job without the variables the caller expected.
	if len(jobRunOpts.env) > 0 {
		return client.SubmitResult{}, fmt.Errorf("--env is not available with --file/-f: put them in the task file's frontmatter `env:` map")
	}
	if jobRunOpts.lockWait != "" {
		return client.SubmitResult{}, fmt.Errorf("--lock-wait is not available with --file/-f: put lock_wait_sec in the task file's frontmatter")
	}
	body, err := os.ReadFile(jobRunOpts.file)
	if err != nil {
		return client.SubmitResult{}, fmt.Errorf("read task file: %w", err)
	}
	warnJobRunSecrets(nil, string(body))
	return cli.SubmitMarkdown(body)
}

// submitJSONJob builds a JobRequest from flags + post-`--` argv and submits it
// as JSON. --project/--agent are required on this path.
func submitJSONJob(c *gcli.Command, cli *client.Client) (client.SubmitResult, error) {
	req, err := buildJobRunRequest(c, cli)
	if err != nil {
		return client.SubmitResult{}, err
	}
	if err := stageJobUploads(c, cli, &req); err != nil {
		return client.SubmitResult{}, err
	}
	warnJobRunSecrets(&req, "")
	res, err := cli.SubmitJobSync(req)
	if err != nil && implicitHoldNotify(req) && client.IsNotifyTargetRejected(err) {
		// The default notice must not cost the job: drop it, say so, submit once more.
		// An explicit --notify / --notify-session never gets here and still fails.
		fmt.Fprintln(jobRunStderr, cliText("cli.job.warn.hold_notify_rejected", "err", err))
		req.Notify, req.NotifySession = false, ""
		return cli.SubmitJobSync(req)
	}
	return res, err
}

// implicitHoldNotify reports whether req's notification is the --hold default that
// holdDefaultNotify added, rather than something the caller asked for by flag.
func implicitHoldNotify(req job.JobRequest) bool {
	return jobRunOpts.hold && !jobRunOpts.noNotify && !jobRunOpts.notify &&
		strings.TrimSpace(jobRunOpts.notifySession) == "" && req.Notify && req.NotifySession != ""
}

func warnJobRunSecrets(req *job.JobRequest, prompt string) {
	if jobRunOpts.noSecretCheck {
		return
	}
	var command, args, tags []string
	var title string
	if req != nil {
		title = req.Title
		tags = req.Tags
		if len(req.Cmd) > 0 {
			command = req.Cmd[:1]
			args = req.Cmd[1:]
			prompt = req.Prompt
		}
	}
	locations := secret.ScanSubmissionWithMetadata(command, args, prompt, title, tags)
	if len(locations) == 0 {
		return
	}
	fmt.Fprintln(jobRunStderr, cliText("cli.job.warn.secret_in_command", "locations", strings.Join(locations, ", ")))
}

// stageJobUploads turns every --upload spec into a staged transfer and fills the
// request's uploads with the returned ids (XFER-01 X2). The push is stage_only: the
// job's EXECUTING machine places the file — at the job's own cwd — when the job
// starts, so dispatching it from here would put it at the wrong path.
//
// A staging failure aborts the submit: a job whose files could not be staged must not
// be created (the server would reject it anyway, and a silently dropped upload would
// run the agent against a cwd the caller did not describe).
func stageJobUploads(c *gcli.Command, cli *client.Client, req *job.JobRequest) error {
	if len(jobRunOpts.upload) == 0 {
		return nil
	}
	if req.ProjectKey == "" {
		return fmt.Errorf("--upload needs --project: the transfer is staged against a project")
	}
	runner := uploadRunner(req)
	for _, spec := range jobRunOpts.upload {
		local, dest, err := parseUploadSpec(spec)
		if err != nil {
			return err
		}
		rec, err := cli.XferStage(context.Background(), runner, req.ProjectKey, dest, local)
		if err != nil {
			return fmt.Errorf("stage %s: %w", local, err)
		}
		req.Uploads = append(req.Uploads, job.UploadSpec{XferID: rec.ID, Dest: dest})
		c.Printf("staged %s -> %s (%s)\n", local, dest, rec.ID)
	}
	return nil
}

// uploadRunner is the transfer runner an upload is staged against: the WORKER that
// will execute the job (a worker only serves transfers assigned to itself), else the
// server's own machine. --worker pins the worker id; without it the runner name IS the
// worker id for a worker runner — the same convention `gofer tool cp` uses — and the
// built-in local/server aliases normalize onto each other.
func uploadRunner(req *job.JobRequest) string {
	if id := strings.TrimSpace(jobRunOpts.workerID); id != "" {
		return id
	}
	return config.NormalizeRunnerName(req.Runner)
}

// parseUploadSpec splits an --upload value into `<local path>:<destination>`. The LAST
// colon is the separator: a Windows local path carries a drive letter
// (`D:\in\a.bin:tmp/a.bin`) that must stay part of the file, while a destination is a
// project-relative path and never contains one.
func parseUploadSpec(spec string) (local, dest string, err error) {
	i := strings.LastIndexByte(spec, ':')
	if i <= 0 || i == len(spec)-1 {
		return "", "", fmt.Errorf("--upload %q: want <local path>:<dest relative to the job cwd>", spec)
	}
	local, dest = strings.TrimSpace(spec[:i]), strings.TrimSpace(spec[i+1:])
	if local == "" || dest == "" {
		return "", "", fmt.Errorf("--upload %q: want <local path>:<dest relative to the job cwd>", spec)
	}
	return local, dest, nil
}

// resolveJobRunNotify turns the `job run` notification flags into the request's
// Notify / NotifySession pair (gofer-3db4):
//
//   - neither flag: off, and the request carries nothing (every existing submit is
//     byte-for-byte unchanged — G023);
//   - --notify-session <sid>: that session is the target (and implies the switch);
//   - --notify alone: the session that submitted the job — --source-session-id when
//     given, else the agent session this command runs in, resolved from the same env
//     keys `plan create` uses ($GOFER_SESSION_ID / $CLAUDE_CODE_SESSION_ID /
//     $CODEX_THREAD_ID) and confirmed against the server;
//   - --notify with no session anywhere: a usage error naming both ways to fix it.
//     Silently notifying nobody would look like the feature fired.
//
// The env-detected session travels as NotifySession, never as SourceSessionID: the
// source claim is a trust statement (same project / runner / cwd, caller-owned) that
// a session running elsewhere would fail, and its rejection would take the whole
// submit down. The notification only needs an address.
func resolveJobRunNotify(cli *client.Client) (bool, string, error) {
	explicit := strings.TrimSpace(jobRunOpts.notifySession)
	if jobRunOpts.noNotify {
		if jobRunOpts.notify || explicit != "" {
			return false, "", fmt.Errorf("--no-notify cannot be combined with --notify / --notify-session")
		}
		return false, "", nil
	}
	if !jobRunOpts.notify && explicit == "" {
		return holdDefaultNotify(cli)
	}
	sid := explicit
	if sid == "" {
		sid = strings.TrimSpace(jobRunOpts.sourceSessionID)
	}
	if sid == "" && cli != nil {
		// The session is only an address: no project filter, same as holdDefaultNotify.
		if bind := cli.LookupCurrentAgentSession(os.Getenv, ""); bind.Bound() {
			sid = bind.Session.SessionID
		}
	}
	if sid == "" {
		return false, "", errors.New(cliText("cli.job.err.notify_no_session"))
	}
	return true, sid, nil
}

// holdDefaultNotify is the default end-notification of a --hold job (gofer-fxbu): a
// held job is the one whose submitter walks away until a person decides, and a session
// that submitted it from a background shell has no other link to it, so it would sit at
// its Stop until somebody typed. When the command runs inside an agent session the job
// therefore notifies that session. Only --hold gets this default: a plain job's
// submitter normally waits on it (--wait / --sync) or watches it itself, and every
// notice starts a messenger process. --no-notify opts out.
//
// The session is an address only (no project match, no trust check — the same stance as
// an explicit --notify-session): it may belong to another project or machine than the
// job. Finding none is not an error here, the job is simply submitted without it.
func holdDefaultNotify(cli *client.Client) (bool, string, error) {
	if !jobRunOpts.hold || cli == nil {
		return false, "", nil
	}
	if sid := strings.TrimSpace(jobRunOpts.sourceSessionID); sid != "" {
		return true, sid, nil
	}
	if bind := cli.LookupCurrentAgentSession(os.Getenv, ""); bind.Bound() {
		return true, bind.Session.SessionID, nil
	}
	return false, "", nil
}

// jobRunNotifyTargetOf is the session a submitted job will notify, for the one-line
// confirmation the CLI prints ("" when the job does not notify at all).
func jobRunNotifyTargetOf(res job.JobResult) string {
	if !res.Notify && strings.TrimSpace(res.NotifySession) == "" {
		return ""
	}
	if sid := strings.TrimSpace(res.NotifySession); sid != "" {
		return sid
	}
	return strings.TrimSpace(res.SourceSessionID)
}

// buildJobRunRequest maps the `job run` flag state and post-`--` argv into the
// JobRequest wire type. `schedule add` reuses it so scheduled jobs accept the
// same request flags as an immediate job run.
func buildJobRunRequest(c *gcli.Command, cli *client.Client) (job.JobRequest, error) {
	if err := validateJobRunRequired(); err != nil {
		return job.JobRequest{}, err
	}
	if err := checkJobRunSources(c); err != nil {
		return job.JobRequest{}, err
	}
	var cmd []string
	if a := c.Arg("cmd"); a != nil {
		cmd = a.Strings()
	}
	if err := rejectRawCmdForAgent(jobRunOpts.agent, cmd); err != nil {
		return job.JobRequest{}, err
	}
	tplVars, err := jobRunTemplateVars()
	if err != nil {
		return job.JobRequest{}, err
	}
	// F-f: `--env K=V`（可重复）→ JobRequest.Env。格式在这里就校验，坏键名不发给 server。
	jobEnv, err := parseJobRunEnv(jobRunOpts.env)
	if err != nil {
		return job.JobRequest{}, err
	}
	channel := jobRunOpts.channel
	if channel == "" {
		channel = "cli"
	}
	runner := normalizeJobRunner(jobRunOpts.runner)
	// SUP-01 P5：带 -t 时若调用方没钉 runner，就把它留给模板（模板默认 > 内置 local）。
	// gcli 无法区分"没给 --runner"与"给了 --runner server"（后者就是默认值），所以默认值
	// 本身充当哨兵——两种拼写都映射到同一个内置 local runner，唯一的差别正是"模板里写了
	// 另一个 runner"这一种情况，而那正是本分支存在的理由。
	if jobRunOpts.template != "" && jobRunOpts.runner == jobRunDefaultRunner {
		runner = ""
	}
	// SUP-01 P2: --verify takes ONE command line and the wire takes an argv, so the
	// split happens here (never later: gofer runs the argv verbatim). An empty or
	// unsplittable value is a usage error, not a silently dropped step.
	var verify []string
	if strings.TrimSpace(jobRunOpts.verify) != "" {
		words, verr := splitShellWords(jobRunOpts.verify)
		if verr != nil {
			return job.JobRequest{}, verr
		}
		if len(words) == 0 {
			return job.JobRequest{}, fmt.Errorf("--verify is empty")
		}
		verify = words
	}
	// JOB-11：同 cwd 独占的三态——两个都不给 = nil（server 按默认规则判定）。
	var exclusive *bool
	switch {
	case jobRunOpts.exclusiveDir && jobRunOpts.sharedDir:
		return job.JobRequest{}, fmt.Errorf("--exclusive-dir and --shared-dir are mutually exclusive")
	case jobRunOpts.exclusiveDir:
		v := true
		exclusive = &v
	case jobRunOpts.sharedDir:
		v := false
		exclusive = &v
	}
	// AUTO-05：停滞窗口的三态——都不给 = nil（server 按 request > agent > server 解析）；
	// --no-stall = 显式 0（关）；--stall-timeout N = 显式窗口。
	var stall *int
	switch {
	case jobRunOpts.noStall && jobRunOpts.stallTimeout > 0:
		return job.JobRequest{}, fmt.Errorf("--no-stall and --stall-timeout are mutually exclusive")
	case jobRunOpts.noStall:
		stall = intPtr(0)
	case jobRunOpts.stallTimeout > 0:
		stall = &jobRunOpts.stallTimeout
	}
	budget, err := jobRunOpts.budget.build()
	if err != nil {
		return job.JobRequest{}, err
	}
	var lockWait *int
	if jobRunOpts.lockWait != "" {
		seconds, err := strconv.Atoi(jobRunOpts.lockWait)
		if err != nil || seconds < 0 {
			return job.JobRequest{}, fmt.Errorf("--lock-wait must be a non-negative number of seconds")
		}
		lockWait = &seconds
	}
	// R2/AUTO-03：重试策略的三态——都不给 = nil（server 按 request > project > agent >
	// server 解析）；--no-retry = 显式 max_attempts:1（关）；--retry[,--retry-on] = 本 job
	// 的策略。解析在提交前完成，参数写错就不发请求。
	retryPolicy, retryErr := retryPolicyFromFlags()
	if retryErr != nil {
		return job.JobRequest{}, retryErr
	}
	trackerID, err := resolveJobTrackerID()
	if jobRunOpts.trackerID != "" {
		trackerID = jobRunOpts.trackerID
	}
	if jobRunOpts.issue != "" && trackerID == "" {
		return job.JobRequest{}, errors.New(cliText("cli.job.err.no_tracker_id"))
	}
	notify, notifySession, err := resolveJobRunNotify(cli)
	if err != nil {
		return job.JobRequest{}, err
	}
	req := job.JobRequest{
		ProjectKey:     jobRunOpts.project,
		Agent:          jobRunOpts.agent,
		Runner:         runner,
		Prompt:         jobRunOpts.prompt,
		AgentArgs:      []string(jobRunOpts.agentArgs),
		ReadDirs:       []string(jobRunOpts.readDirs),
		LockPaths:      []string(jobRunOpts.lock),
		LockWaitSec:    lockWait,
		Cmd:            cmd, // tokens after `--`, e.g. ["go","version"]
		Cwd:            jobRunOpts.cwd,
		Worktree:       jobRunOpts.worktree,
		WorktreeBase:   jobRunOpts.worktreeBase,
		WorktreeName:   jobRunOpts.worktreeName,
		WorktreeBranch: jobRunOpts.worktreeBranch,
		TimeoutSec:     jobRunOpts.timeout,
		StrictTimeout:  jobRunOpts.strictTimeout,
		Session:        jobRunOpts.session,
		Hosted:         jobRunOpts.hosted,
		AllowDetach:    jobRunOpts.allowDetach,
		IdleTimeoutSec: jobRunOpts.idleTimeout,
		MaxSessionSec:  jobRunOpts.maxSession,
		// Child receipt of the resident job that submits this one (server-side: the parent
		// id comes from the job credential, never from here).
		NoParentWake:     jobRunOpts.noParentWake,
		ParentWakeEvents: flattenPlanTags(jobRunOpts.parentWakeEv),
		Title:            jobRunOpts.title,
		Sync:             jobRunOpts.sync,
		WaitTimeoutSec:   jobRunOpts.waitTimeout,
		WorkerID:         jobRunOpts.workerID,
		WorkerLabels:     splitLabels(jobRunOpts.workerLabels),
		Tags:             splitLabels(jobRunOpts.tags), // comma-separated, same parsing as worker-labels
		PlanID:           jobRunOpts.plan,
		SourceSessionID:  jobRunOpts.sourceSessionID,
		// gofer-3db4: who to tell when this job ends (--notify / --notify-session, the
		// latter implying the former). Resolved above, so a --notify with nobody to tell
		// fails before a job exists.
		Notify:         notify,
		NotifySession:  notifySession,
		TodoID:         jobRunOpts.todo,
		IssueID:        jobRunOpts.issue,
		TrackerID:      trackerID,
		Interactive:    jobRunOpts.interactive,
		ReadOnly:       jobRunOpts.readOnly,
		PermissionTier: strings.TrimSpace(jobRunOpts.permissionTier),
		Model:          strings.TrimSpace(jobRunOpts.model),
		FromSession:    strings.TrimSpace(jobRunOpts.fromSession),
		Budget:         budget,
		// JOB-11：同 cwd 独占决策（nil = 交给 server 的默认规则）。
		ExclusiveDir: exclusive,
		KeepDirLock:  jobRunOpts.keepDirLock,
		// AUTO-05：停滞窗口（nil = 交给 server 按 request > agent > server 解析）。
		StallTimeoutSec: stall,
		// GATE-01 S3：人工验收（正常完成 → needs_review，等人 accept/reject）。
		Review: jobRunOpts.review,
		// gofer-3nxa.4：验收标准（服务端追加进 prompt；exec job 只记录）。
		Acceptance:  strings.TrimSpace(jobRunOpts.acceptance),
		CheckPrompt: strings.TrimSpace(jobRunOpts.checkPrompt),
		// gofer-3nxa.3：声明的改动范围 + 单次关闭交付约定。
		Scope:             flattenPlanTags(jobRunOpts.scope),
		NoScopeDiscipline: jobRunOpts.noScopeDisc,
		// SUP-01 P2：验证步骤（argv 已在此拆好）+ 它的独立超时 + 关闭项目默认的开关。
		Verify:           verify,
		VerifyTimeoutSec: jobRunOpts.verifyTime,
		NoVerify:         jobRunOpts.noVerify,
		// SUP-01 P3：本 job 的候选列表（覆盖项目/agent 级）+ 关闭开关。
		FallbackAgents: splitLabels(jobRunOpts.fallback),
		NoFallback:     jobRunOpts.noFallback,
		// R2/AUTO-03：本 job 的重试策略（nil = 交给配置层；max_attempts:1 = 显式关）。
		Retry: retryPolicy,
		// SUP-01 P5：任务书模板 + 它的变量值（服务端渲染；两者随 request_json 存档）。
		Template:     jobRunOpts.template,
		TemplateVars: tplVars,
		// XFER-01 X2：collect glob 原样上报（执行机在 job 的 cwd 里匹配）；uploads 由
		// stageJobUploads 在提交前暂存后填进来（它要 client，拿得到 xfer id）。
		Collect: []string(jobRunOpts.collect),
		Cols:    jobRunOpts.cols,
		Rows:    jobRunOpts.rows,
		// JOB-10：--skill 追加绑定、--no-skills 全部关闭（两者同时给时各自如实上报，由
		// server 按"no_skills 优先"解释——CLI 不替它猜）。
		Skills:   []string(jobRunOpts.skill),
		NoSkills: jobRunOpts.noSkills,
		// MCP-06：--mcp 追加绑定（逗号分隔也接受）、--no-mcp 全部关闭。
		MCP:     splitCSV(strings.Join(jobRunOpts.mcp, ",")),
		Secrets: splitCSV(strings.Join(jobRunOpts.secret, ",")),
		NoMCP:   jobRunOpts.noMCP,
		// GIT-02：交付方式与远端分支名（服务端校验取值并要求 --worktree）。
		Deliver:       strings.TrimSpace(jobRunOpts.deliver),
		DeliverBranch: strings.TrimSpace(jobRunOpts.deliverBranch),
		// JOB-06①：--rule 追加强制规则、--no-rules 全部关闭（同样由 server 解释优先级）。
		Rules:   []string(jobRunOpts.rule),
		NoRules: jobRunOpts.noRules,
		// gofer-11tz: the task's keywords for the injected tracker-prime (the flag, else
		// $GOFER_PRIME_KEYWORDS): with the title and the prompt head they select which
		// memories are injected in full and ranked first.
		PrimeKeywords: primeKeywordsFromFlag(jobRunOpts.primeKeywords),
		// F-f：per-job env（K=V，可重复；非法格式在 CLI 就报错，不把一个坏键名发给 server）。
		Env: jobEnv,
		// gofer-9b1b：待批（人批准后才执行）+ 给批准人看的理由 + 等待决定的上限。
		Hold:           jobRunOpts.hold,
		HoldReason:     strings.TrimSpace(jobRunOpts.holdReason),
		HoldTimeoutSec: jobRunOpts.holdTimeout,
		// 提交来源（provenance）：CLI 渠道(默认 cli，可 --channel 覆盖) + 本机 hostname。
		// server 端若 client 为空会以 remote IP 兜底盖章。
		Channel: channel,
		Client:  cliHostname(),
		// E35 role preset + optional system prompt override (resolved server-side).
		Role:         jobRunOpts.role,
		SystemPrompt: jobRunOpts.systemPrompt,
	}
	return req, nil
}

func rejectRawCmdForAgent(agentName string, cmd []string) error {
	if len(cmd) > 0 && strings.TrimSpace(agentName) != "" && agentName != "exec" {
		return fmt.Errorf("positional arguments after -- require exec agent; use --prompt or -f for %s", agentName)
	}
	return nil
}

func resolveJobTrackerID() (string, error) {
	paths := []string{"."}
	if strings.TrimSpace(jobRunOpts.cwd) != "" && jobRunOpts.cwd != "." {
		paths = append(paths, jobRunOpts.cwd)
	}
	for _, root := range paths {
		if s, err := tracker.Discover(root, ""); err == nil {
			if cfg, e := s.ReadConfig(); e == nil && strings.TrimSpace(cfg.TrackerID) != "" {
				return cfg.TrackerID, nil
			}
		}
	}
	return "", nil
}

// splitShellWords splits ONE command line into an argv the way a POSIX shell would
// do it for QUOTING only — no expansion, no globbing, no operators. It exists because
// `--verify` takes a command as a human writes it while the wire format (and the
// execution) is an argv: gofer never runs a shell, so the operator's intent has to be
// captured here rather than re-interpreted later.
//
// Rules: whitespace separates words; single quotes are literal; inside double quotes
// `\"` and `\\` escape; outside quotes a backslash escapes the next character; `”`
// and `""` produce an empty word. An unbalanced quote or a trailing backslash is an
// error — the CLI must refuse to guess an argv, not run something nobody wrote.
func splitShellWords(s string) ([]string, error) {
	var (
		out     []string
		cur     strings.Builder
		quote   rune
		started bool
		escaped bool
	)
	flush := func() {
		if started {
			out = append(out, cur.String())
			cur.Reset()
			started = false
		}
	}
	for _, r := range s {
		switch {
		case escaped:
			cur.WriteRune(r)
			escaped = false
		case r == '\\' && quote != '\'':
			escaped = true
			started = true
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
			started = true
		case r == '\'' || r == '"':
			quote = r
			started = true
		case r == ' ' || r == '\t' || r == '\n' || r == '\r':
			flush()
		default:
			cur.WriteRune(r)
			started = true
		}
	}
	if escaped {
		return nil, fmt.Errorf("--verify ends with a backslash: %q", s)
	}
	if quote != 0 {
		return nil, fmt.Errorf("--verify has an unbalanced %c quote: %q", quote, s)
	}
	flush()
	return out, nil
}

// jobRunDefaultRunner is the `--runner` flag's default value: the sentinel for
// "the caller did not pin a runner" (see buildJobRunRequest).
const jobRunDefaultRunner = "server"

// checkJobRunSources rejects an ambiguous prompt source combination: the markdown
// task file (-f), a task-book template (-t) and a post-`--` exec argv each define
// what the job IS, so at most one of them may name the work.
func checkJobRunSources(c *gcli.Command) error {
	hasArgv := false
	if a := c.Arg("cmd"); a != nil {
		hasArgv = len(a.Strings()) > 0
	}
	if jobRunOpts.file != "" && jobRunOpts.template != "" {
		return fmt.Errorf("--file/-f and --template/-t are mutually exclusive")
	}
	if jobRunOpts.template != "" && hasArgv {
		return fmt.Errorf("--template/-t and a post-`--` argv are mutually exclusive (a template renders a prompt, an exec job carries its own command)")
	}
	return nil
}

// jobRunTemplateVars parses the repeated --var k=v flags into the request's template
// variables. A --var without --template is a usage error: a value nobody renders
// would otherwise be dropped in silence.
func jobRunTemplateVars() (map[string]string, error) {
	if len(jobRunOpts.templateVars) == 0 {
		return nil, nil
	}
	if jobRunOpts.template == "" {
		return nil, fmt.Errorf("--var requires --template/-t")
	}
	return parseVarFlags(jobRunOpts.templateVars)
}

// parseVarFlags parses repeated `k=v` flags. The value may contain '=' (only the
// first one separates), and an empty value is allowed (`--var note=`).
//
// A value may come from a FILE instead of the command line (2026-10-21 design「二」),
// so a task book can be kept in a file and passed as `--var task=@brief.md`:
//
//	key=@file   read the value from file (read HERE, on the CLI side: the server only
//	            ever receives the resolved value)
//	key=@-      read it from stdin
//	key=@@text  a literal value starting with '@'
func parseVarFlags(flags gcli.Strings) (map[string]string, error) {
	out := make(map[string]string, len(flags))
	for _, kv := range flags {
		k, v, ok := strings.Cut(kv, "=")
		k = strings.TrimSpace(k)
		if !ok || k == "" {
			return nil, fmt.Errorf("--var expects k=v, got %q", kv)
		}
		value, err := varFlagValue(k, v)
		if err != nil {
			return nil, err
		}
		out[k] = value
	}
	return out, nil
}

// maxVarValueBytes bounds a --var value read from a file/stdin: the value becomes part
// of the rendered prompt, and a prompt is not a data channel (the same ballpark as a
// large task book; beyond it, pass the path inside the task instead).
const maxVarValueBytes = 1 << 20

// varFlagValue resolves one --var value, expanding the `@` forms documented on
// parseVarFlags. A read failure names the VARIABLE, because the flag that failed is
// usually far up the command line from the error message.
func varFlagValue(key, v string) (string, error) {
	switch {
	case strings.HasPrefix(v, "@@"):
		return v[1:], nil
	case v == "@-":
		data, err := io.ReadAll(io.LimitReader(os.Stdin, maxVarValueBytes+1))
		if err != nil {
			return "", fmt.Errorf("--var %s: read stdin: %w", key, err)
		}
		if len(data) > maxVarValueBytes {
			return "", fmt.Errorf("--var %s: stdin is larger than %d bytes", key, maxVarValueBytes)
		}
		return string(data), nil
	case strings.HasPrefix(v, "@"):
		path := strings.TrimPrefix(v, "@")
		if path == "" {
			return "", fmt.Errorf("--var %s=@ requires a file path (use @@ for a literal '@' value)", key)
		}
		info, err := os.Stat(path)
		if err != nil {
			return "", fmt.Errorf("--var %s: cannot read %s: %w", key, path, err)
		}
		if info.IsDir() {
			return "", fmt.Errorf("--var %s: %s is a directory, not a file", key, path)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return "", fmt.Errorf("--var %s: cannot read %s: %w", key, path, err)
		}
		if len(data) > maxVarValueBytes {
			return "", fmt.Errorf("--var %s: %s is larger than %d bytes", key, path, maxVarValueBytes)
		}
		return string(data), nil
	}
	return v, nil
}

// normalizeJobRunner keeps the public CLI name unambiguous while preserving the
// server's existing wire identifier. `server` and the legacy `local` alias both
// mean the server process's built-in local runner; configured runner ids pass
// through unchanged.
//
// The alias vocabulary itself lives in config (config.NormalizeRunnerName) so the
// CLI and the server cannot drift apart; the CLI-only part is mapping its own
// flag DEFAULT (an empty value) to local, because for the CLI "no --runner" means
// the sentinel that buildJobRunRequest resolves against a task template.
func normalizeJobRunner(value string) string {
	if strings.TrimSpace(value) == "" {
		return config.BuiltinLocalRunner
	}
	return config.NormalizeRunnerName(value)
}

func validateJobRunRequired() error {
	// --role (E35) fills agent/project server-side, so they are not required when a
	// role is given (the server rejects an unknown role / still-missing fields).
	if jobRunOpts.role != "" {
		return nil
	}
	if jobRunOpts.project == "" {
		return fmt.Errorf("--project/-p is required (or pass --role)")
	}
	// --template/-t (SUP-01 P5) renders the prompt and may carry the agent in its
	// frontmatter, so a missing --agent is not a usage error on that path; the server
	// rejects a template that names no agent either.
	if jobRunOpts.agent == "" && jobRunOpts.template == "" {
		return fmt.Errorf("--agent/-a is required (or pass --role/--template)")
	}
	return nil
}

// cliHostname returns os.Hostname() for stamping a CLI submission's Client
// (provenance). A lookup failure yields "" — the server then falls back to the
// remote IP, so provenance is never wholly lost.
func cliHostname() string {
	h, err := os.Hostname()
	if err != nil {
		return ""
	}
	return h
}

// parseJobRunEnv turns repeated `--env K=V` flags into the request's env map (F-f).
// The format is validated HERE — one `=` splitting a non-empty key from its value, no
// whitespace or `=` left in the key — so a typo is a usage error rather than a job
// that runs without the variable the caller expected.
//
// Values are NOT scrubbed, and that is deliberate: `--env` exists for the case where
// the value is part of the request (a mode flag, a branch name), it rides request_json
// by design, and the flag's help says so. A SECRET belongs in agent.env / the
// platform's secret injection (JOB-06② will bring a reference syntax); gofer has none
// yet, so it must not look like it does.
func parseJobRunEnv(items []string) (map[string]string, error) {
	if len(items) == 0 {
		return nil, nil
	}
	out := make(map[string]string, len(items))
	for _, raw := range items {
		k, v, ok := strings.Cut(raw, "=")
		k = strings.TrimSpace(k)
		if !ok || k == "" {
			return nil, fmt.Errorf("invalid --env %q: expected K=V", raw)
		}
		if strings.ContainsAny(k, " \t\r\n=") {
			return nil, fmt.Errorf("invalid --env %q: %q is not an environment variable name", raw, k)
		}
		out[k] = v
	}
	return out, nil
}

// formatJobRules renders the job's injected rules for `job show`: `name@sha256prefix`
// per rule, joined. The prefix (12 hex chars of the sha256, the same shortening
// `agent rule ls` uses) is enough to compare against the library's current version —
// the full digest stays on the row (jobs.rules_json) for a scripted comparison. An
// empty list renders as "" so the caller prints no line at all.
func formatJobRules(rules []job.RuleRef) string {
	if len(rules) == 0 {
		return ""
	}
	parts := make([]string, 0, len(rules))
	for _, r := range rules {
		if r.SHA256 == "" {
			parts = append(parts, r.Name)
			continue
		}
		parts = append(parts, r.Name+"@"+shortSkillVersion(r.SHA256))
	}
	return strings.Join(parts, ", ")
}

// splitLabels parses a comma-separated flag value (--worker-labels, --tags) into
// a trimmed, non-empty slice (returns nil for an empty/whitespace-only input so
// the JobRequest omits the field).
func splitLabels(s string) []string {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	var out []string
	for _, part := range strings.Split(s, ",") {
		if l := strings.TrimSpace(part); l != "" {
			out = append(out, l)
		}
	}
	return out
}

// waitTerminal polls GetJob until the job reaches a terminal state.
// waitGrace is how long the client keeps polling past the job's own timeout.
const waitGrace = 2 * time.Minute

// waitDeadline bounds a client-side wait: the job's timeout plus waitGrace when
// the caller knows it, else the zero time (no client cap — the server's own
// timeout still drives the job to a terminal state).
func waitDeadline(now time.Time, timeoutSec int) time.Time {
	if timeoutSec <= 0 {
		return time.Time{}
	}
	return now.Add(time.Duration(timeoutSec)*time.Second + waitGrace)
}

// dirLockLabel renders a job's resolved same-directory lock policy (JOB-11) for
// `job show`: "exclusive" when the job holds (or would hold) the lock of its working
// directory, "shared" when it runs alongside whoever else is there.
func dirLockLabel(exclusive bool) string {
	if exclusive {
		return "exclusive"
	}
	return "shared"
}

func displayJobAgent(res job.JobResult) string {
	if res.ResumeAgent != "" {
		return res.ResumeAgent + " (resume)"
	}
	return res.Agent
}

// intPtr returns a pointer to n, for the request fields whose tri-state needs to
// distinguish "unset" (nil) from an explicit zero.
func intPtr(n int) *int { return &n }

func waitTerminal(cli *client.Client, id string, timeoutSec int) (job.JobResult, error) {
	deadline := waitDeadline(time.Now(), timeoutSec)
	for {
		res, err := cli.GetJob(id)
		if err != nil {
			return res, err
		}
		if job.IsFinished(res.Status) {
			return res, nil
		}
		if !deadline.IsZero() && time.Now().After(deadline) {
			return job.JobResult{}, fmt.Errorf("job %s did not finish within the wait window", id)
		}
		if res.Status == job.StatusAwaitingApproval {
			time.Sleep(holdPollInterval)
			continue
		}
		time.Sleep(300 * time.Millisecond)
	}
}

// jobWorkflowLine renders a step-job's workflow association for `job show`:
// the workflow id, the 1-based step and (for a fan-out step) the fan number and
// name. The fan name lives in the workflow spec, not on the job row, so it costs
// one best-effort detail fetch; when that fails the id/step still print.
func jobWorkflowLine(cli *client.Client, res job.JobResult) string {
	line := fmt.Sprintf("%s step %d", res.WorkflowID, res.StepIndex)
	if res.Attempt > 1 {
		line += fmt.Sprintf(" attempt %d", res.Attempt)
	}
	if res.FanIndex > 0 {
		line += fmt.Sprintf(" fan %d", res.FanIndex)
	}
	if wf, err := cli.GetWorkflow(res.WorkflowID); err == nil {
		for _, st := range wf.Steps {
			if st.FanIndex != res.FanIndex || st.StepIndex != res.StepIndex || st.Attempt != res.Attempt {
				continue
			}
			if st.FanName != "" {
				line += " (" + st.FanName + ")"
			}
			break
		}
	}
	return line
}

func runJobShow(c *gcli.Command, _ []string) error {
	id := argID(c)
	if id == "" {
		return fmt.Errorf("job show requires an <id> argument")
	}
	cli, err := newClient(config.InputCfgFile, jobConnOpts.server, jobConnOpts.token)
	if err != nil {
		return err
	}
	res, err := cli.GetJob(id)
	if err != nil {
		return err
	}
	c.Printf("id:         %s\n", res.ID)
	c.Printf("project:    %s\n", res.ProjectKey)
	c.Printf("agent:      %s\n", displayJobAgent(res))
	c.Printf("runner:     %s\n", res.Runner)
	if res.WorkflowID != "" {
		c.Printf("workflow:   %s\n", jobWorkflowLine(cli, res))
	}
	c.Printf("status:     %s\n", res.Status)
	c.Printf("exit_code:  %d\n", res.ExitCode)
	// gofer-drlm：排队（并发槽位 / 目录锁，不计入执行时限）与运行分开显示——排了多久看一眼就知道，
	// 不必自己拿 started_at 去减提交时刻。
	if res.QueuedAt > 0 {
		c.Printf("queued_at:  %s\n", formatStarted(res.QueuedAt))
	}
	if res.StartedAt > 0 {
		c.Printf("started_at: %s\n", formatStarted(res.StartedAt))
	}
	if res.QueuedAt > 0 && res.StartedAt > res.QueuedAt {
		c.Println(cliText("cli.job.show.queued_wait", "duration", (time.Duration(res.StartedAt-res.QueuedAt) * time.Second).String()))
	}
	c.Printf("cwd:        %s\n", res.Cwd)
	c.Printf("result_dir: %s\n", res.ResultDir)
	// bd h-aii-s9ck：生效 deadline 与截断提示，解释 job 为何在请求时长之前被杀
	// （0 = 无 deadline，例如未显式给 timeout 的交互会话）。
	c.Printf("timeout:    %ds\n", res.TimeoutSec)
	if res.TimeoutClamped {
		c.Printf("            (%s)\n", timeoutClampNote(res))
	}
	// RECOV-01：worker 断线后台 job 被 held 在 recovering（同实例重连→running，窗口超时→
	// failed/worker_lost）。打印进入 recovering 的时刻（本地时间），与 list 的 STARTED 同格式。
	if res.RecoveringSince > 0 {
		c.Printf("recovering_since: %s\n", formatStarted(res.RecoveringSince))
	}
	// 提交来源（provenance）：渠道 / 来源主机|IP / 鉴权身份——回答"谁/哪台/经哪渠道提交"。
	if res.Channel != "" {
		c.Printf("channel:    %s\n", res.Channel)
	}
	if res.Client != "" {
		c.Printf("client:     %s\n", res.Client)
	}
	if res.CallerID != "" {
		c.Printf("caller_id:  %s\n", res.CallerID)
	}
	if res.SessionID != "" {
		c.Printf("session_id: %s\n", res.SessionID)
	}
	// 托管会话（不按空闲结束、不限最长时长）——回答"这个会话为什么一直没结束"。
	if res.Hosted {
		c.Printf("hosted:     true\n")
	}
	// 允许脱离：job 起的进程在 job 结束 / 超时 / 取消后继续运行，不再随 job 结束。
	if res.AllowDetach {
		c.Printf("allow_detach: true\n")
	}
	// gofer-gk74：agent 自己的收尾原因（步数 / 用量 / 时限到顶）。status 仍是 done、汇报也在，
	// 但任务很可能没做完——不说出来就与正常成功分不开。
	if res.WrapUp != "" {
		c.Printf("wrap_up:    %s\n", job.WrapUpText(res.WrapUp))
	}
	// bd h-aii-0ql3：只读 job（沙箱）——回答"这次运行是否被允许写文件"。
	if res.ReadOnly {
		c.Printf("read_only:  true\n")
	}
	// N1 §B：请求的模型（空 = agent 自身默认，不打印）。
	if res.Model != "" {
		c.Printf("model:      %s\n", res.Model)
	}
	// gofer-f4z8：本 job 的新会话继承自哪个旧会话。
	if res.FromSession != "" {
		c.Printf("from_session: %s\n", res.FromSession)
	}
	// N2 §B：预算上限与已用（已用来自 usage；只列设了上限的维度）。
	if line := formatBudget(res.Budget); line != "" {
		if spent := formatBudgetSpent(res.Budget, res.Usage); spent != "" {
			line += "  (used " + spent + ")"
		}
		c.Printf("budget:     %s\n", line)
	}
	if line := formatAgentBudgetUsage(res.Usage); line != "" {
		c.Printf("agent_budget: %s\n", line)
	}
	// JOB-11：同 cwd 独占/共享 + 等在目录锁上时的持有者——回答"为什么我的 job 还没跑"。
	dirLabel := dirLockLabel(res.DirExclusive)
	if res.WorktreePath != "" && len(res.LockPaths) > 0 {
		dirLabel += " " + cliText("cli.job.show.worktree_no_dir_lock")
	}
	c.Printf("dir:        %s\n", dirLabel)
	if res.Status == job.StatusWaitingDir {
		printWaitingDir(c, res)
	}
	// GATE-01 S3：人工验收——是否要求人验收，以及已经做出的裁决（谁/何时/为什么）。
	// needs_review 时 reviewed_* 为空，正说明"还没人裁"。
	if res.RequireReview {
		c.Printf("require_review: true\n")
	}
	if res.ReviewedBy != "" {
		c.Printf("reviewed_by: %s\n", res.ReviewedBy)
	}
	if res.ReviewedAt > 0 {
		c.Printf("reviewed_at: %s\n", formatStarted(res.ReviewedAt))
	}
	if res.ReviewNote != "" {
		c.Printf("review_note: %s\n", res.ReviewNote)
	}
	// gofer-9b1b：待批——为什么要批、谁提交、何时过期、要批的命令；有了决定就显示谁/何时/备注。
	printJobHold(c, res.Hold)
	// WT-01：受管 worktree 的交付物位置与分支状态（commits_ahead>0 = 分支上已提交、
	// 还没合回基线分支的交付物；这就是"job 干完了但代码还没合"的可视信号）。
	if res.WorktreePath != "" {
		c.Printf("worktree:   %s\n", res.WorktreePath)
		c.Printf("wt_branch:  %s\n", res.WorktreeBranch)
		if res.WorktreeBaseSHA != "" {
			c.Printf("wt_base:    %s\n", res.WorktreeBaseSHA)
		}
		if res.WorktreeHeadSHA != "" {
			c.Printf("wt_head:    %s (%d commit(s) ahead)\n", res.WorktreeHeadSHA, res.CommitsAhead)
		}
	}
	// plan-orchestration P4 / SUP-01 C：plan 归组与 checklist 挂接——"这个 job 属于哪个
	// plan、为哪个 todo 跑"；没有 plan 的行不打印（gofer-z414：plan 以前完全不显示，
	// 于是续接 job 看起来"没挂 plan"）。
	if res.PlanID != "" {
		c.Printf("plan:       %s\n", res.PlanID)
	}
	if res.TodoID != "" {
		c.Printf("todo:       %s\n", res.TodoID)
	}
	if res.BaseSHA != "" {
		c.Printf("base_sha:   %s\n", res.BaseSHA)
	}
	printJobFallbackSkipped(c, cli, res.ID)
	if len(res.Commits) > 0 {
		c.Printf("commits:    %d\n", len(res.Commits))
		for _, cm := range res.Commits {
			c.Printf("            %s %s\n", cm.SHA, cm.Subject)
		}
	}
	// SUP-01 P2：验证步骤的结果——"验收跑了什么、过没通过、为什么"。skipped 说明 agent 没
	// 正常结束（reason 写明是 agent 失败/取消/超时），failed/timeout 就是 job 失败的原因。
	if v := res.Verify; v != nil {
		c.Printf("verify:     %s\n", formatVerify(v))
	}
	printDeliveryCheck(c, res)
	printSelfResult(c, res)
	// SUP-01 E：该 job 的 token/成本结算（agent 自报，来源在行尾）。没采集到（agent 不报 /
	// 采集失败）就不打印——不伪造 0 用量。
	if line := job.FormatUsage(res.Usage); line != "" {
		c.Printf("usage:      %s\n", line)
	}
	// XFER-01 X2：随 job 传的文件——上传放在哪、收回了多少、跳过了什么。没带文件的 job
	// 不打印（不伪造一行空的传输）。
	if line := formatXfer(res.Xfer); line != "" {
		c.Printf("xfer:       %s\n", line)
	}
	// JOB-10：这次运行绑定了哪些技能（四级并集的最终结果）。没绑定就不打印——不摆一行空清单。
	if len(res.MCP) > 0 {
		c.Printf("mcp:        %s\n", strings.Join(res.MCP, ", "))
	}
	if res.Delivery != nil {
		c.Printf("delivery:   %s\n", formatDelivery(res.Delivery))
	}
	if len(res.Skills) > 0 {
		c.Printf("skills:     %s\n", strings.Join(res.Skills, ", "))
	}
	// JOB-06①：这次运行注入的强制规则（名字 + 注入时那份文本的 sha256 前缀）。没注入就不打印
	// ——不摆一行空清单。
	if line := formatJobRules(res.Rules); line != "" {
		c.Printf("rules:      %s\n", line)
	}
	// JOB-09：唤醒——这个 job 登记了几条、其中几条还在等（kind 分布），回答"它会不会自己
	// 再跑一次"。列表是另一次读请求，失败就不打印（job 本身的状态才是这个命令的重点）。
	if ws, werr := cli.ListWakeups(res.ID); werr == nil {
		if line := formatWakeups(ws); line != "" {
			c.Printf("wakeups:    %s\n", line)
		}
	}
	// R2/AUTO-03：重试——失败后还剩几条待发的重试，回答"它还会自己再跑一次吗、什么时候"。
	// 列表同样是一次额外的读请求，失败就不打印（job 状态本身才是这个命令的重点）。
	if rs, rerr := cli.ListRetries(res.ID); rerr == nil {
		if line := formatRetries(rs); line != "" {
			c.Printf("retry:      %s\n", line)
		}
	}
	if res.Error != "" {
		c.Printf("error:      %s\n", res.Error)
	}
	if hint := turnHint(res); hint != "" {
		c.Println(hint)
	}
	return nil
}

func runJobSet(c *gcli.Command, _ []string) error {
	id := argID(c)
	if id == "" {
		return fmt.Errorf("job set requires an <id> argument")
	}
	cli, err := newClient(config.InputCfgFile, jobConnOpts.server, jobConnOpts.token)
	if err != nil {
		return err
	}
	res, err := cli.SetJobTitle(id, jobSetOpts.title)
	if err != nil {
		return err
	}
	c.Printf("job %s title: %s\n", res.ID, res.Title)
	return nil
}

func runJobRedact(c *gcli.Command, _ []string) error {
	id := argID(c)
	if id == "" {
		return fmt.Errorf("job redact requires an <id> argument")
	}
	if !jobRedactOpts.literalFromStdin && len(jobRedactOpts.patterns) == 0 {
		return fmt.Errorf("job redact requires --literal-from-stdin and/or --pattern")
	}
	req := client.JobRedactRequest{Patterns: append([]string(nil), jobRedactOpts.patterns...)}
	if jobRedactOpts.literalFromStdin {
		raw, err := io.ReadAll(os.Stdin)
		if err != nil {
			return fmt.Errorf("read literal from stdin: %w", err)
		}
		literal := strings.TrimRight(string(raw), "\r\n")
		if literal == "" {
			return fmt.Errorf("job redact literal from stdin is empty")
		}
		req.Literals = []string{literal}
	}
	cli, err := newClient(config.InputCfgFile, jobConnOpts.server, jobConnOpts.token)
	if err != nil {
		return err
	}
	report, err := cli.RedactJob(id, req)
	if err != nil {
		return err
	}
	c.Printf("job %s redacted: db_matches=%d file_matches=%d skipped_files=%d\n", id, report.DBMatches, report.FileMatches, len(report.SkippedFiles))
	for _, path := range report.SkippedFiles {
		c.Printf("skipped binary: %s\n", path)
	}
	return nil
}

func runJobSecretScan(c *gcli.Command, _ []string) error {
	if !jobSecretScanOpts.literalFromStdin && len(jobSecretScanOpts.patterns) == 0 {
		return fmt.Errorf("job secret-scan requires --literal-from-stdin and/or --pattern")
	}
	if jobSecretScanOpts.redact && !jobSecretScanOpts.yes {
		return fmt.Errorf("job secret-scan --redact requires --yes")
	}
	req := client.JobSecretScanRequest{
		Patterns: append([]string(nil), jobSecretScanOpts.patterns...),
		Project:  jobSecretScanOpts.project,
		Vacuum:   jobSecretScanOpts.vacuum,
		Yes:      jobSecretScanOpts.yes,
	}
	if jobSecretScanOpts.literalFromStdin {
		raw, err := io.ReadAll(os.Stdin)
		if err != nil {
			return fmt.Errorf("read literal from stdin: %w", err)
		}
		literal := strings.TrimRight(string(raw), "\r\n")
		if literal == "" {
			return fmt.Errorf("job secret-scan literal from stdin is empty")
		}
		req.Literals = []string{literal}
	}
	if rawSince := strings.TrimSpace(jobSecretScanOpts.since); rawSince != "" {
		dur, err := time.ParseDuration(rawSince)
		if err != nil || dur <= 0 {
			return fmt.Errorf("job secret-scan --since must be a positive duration")
		}
		req.Since = time.Now().Add(-dur).Unix()
	}
	cli, err := newClient(config.InputCfgFile, jobConnOpts.server, jobConnOpts.token)
	if err != nil {
		return err
	}
	if jobSecretScanOpts.redact {
		req.Redact = true
		out, err := cli.RedactJobSecrets(req)
		if err != nil {
			return err
		}
		c.Printf("secret scan redacted: jobs=%d mail=%d wal_purged=%t vacuumed=%t\n", len(out.Redacted), len(out.Mail), out.WALPurged, out.Vacuumed)
		return nil
	}
	out, err := cli.ScanJobSecrets(req)
	if err != nil {
		return err
	}
	for _, hit := range out.Jobs {
		c.Printf("job %s status=%s title=%q locations=%d\n", hit.JobID, hit.Status, hit.Title, len(hit.Locations))
	}
	for _, hit := range out.Running {
		c.Printf("job %s status=%s running (cannot redact) locations=%d\n", hit.JobID, hit.Status, len(hit.Locations))
	}
	// The mailbox half of the same scan (M8): letters are redacted by id, not with the job.
	for _, hit := range out.Mail {
		c.Printf("mail #%d state=%s %s → %s locations=%d\n", hit.MailID, hit.State, hit.From, hit.To, len(hit.Locations))
	}
	return nil
}

func runJobDelete(c *gcli.Command, _ []string) error {
	if !jobDeleteOpts.yes {
		return fmt.Errorf("job delete requires --yes (or an interactive confirmation)")
	}
	ids := c.Arg("ids").Array()
	if len(ids) == 0 {
		return fmt.Errorf("job delete requires at least one <id>")
	}
	cli, err := newClient(config.InputCfgFile, jobConnOpts.server, jobConnOpts.token)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := cli.DeleteJob(id); err != nil {
			return fmt.Errorf("delete job %s: %w", id, err)
		}
		c.Printf("job %s deleted\n", id)
	}
	return nil
}

// formatWakeups summarizes a job's wakeups for `job show`: how many are still armed
// and of which kinds, in a stable kind order. No wakeups at all prints nothing (the
// same rule as the xfer/verify lines: an absent feature gets no empty line).
func formatWakeups(ws []client.Wakeup) string {
	if len(ws) == 0 {
		return ""
	}
	enabled := 0
	counts := map[string]int{}
	for _, w := range ws {
		if !w.Enabled {
			continue
		}
		enabled++
		counts[w.Kind]++
	}
	if enabled == 0 {
		return fmt.Sprintf("0 enabled (%d disabled)", len(ws))
	}
	kinds := make([]string, 0, len(counts))
	for _, k := range []string{"at", "every", "cron", "event"} {
		if n := counts[k]; n > 0 {
			kinds = append(kinds, fmt.Sprintf("%d %s", n, k))
		}
	}
	return fmt.Sprintf("%d enabled (%s)", enabled, strings.Join(kinds, ", "))
}

// defaultLogWindowLines is the line count `job logs --head/--tail` uses without -n.
const defaultLogWindowLines = 20

// resolveLogOpts maps the `job logs` flags onto a log window request. Without
// -n/--head/--tail the result keeps the legacy byte-tail read (Lines == 0); -n
// alone means the last N lines; --head/--tail without -n default to
// defaultLogWindowLines.
func resolveLogOpts(stream string, stderr bool, lines int, head, tail bool) (client.LogOpts, error) {
	if head && tail {
		return client.LogOpts{}, fmt.Errorf("--head and --tail are mutually exclusive")
	}
	if stderr && stream != "" && stream != "stderr" {
		return client.LogOpts{}, fmt.Errorf("--stderr conflicts with --stream %s", stream)
	}
	if lines < 0 {
		return client.LogOpts{}, fmt.Errorf("--lines must be >= 1")
	}
	if stderr {
		stream = "stderr"
	}
	if stream == "" {
		stream = "stdout"
	}
	if (head || tail) && lines == 0 {
		lines = defaultLogWindowLines
	}
	return client.LogOpts{Stream: stream, Lines: lines, Head: head}, nil
}

func runJobLogs(c *gcli.Command, _ []string) error {
	id := argID(c)
	if id == "" {
		return fmt.Errorf("job logs requires an <id> argument")
	}
	opts, err := resolveLogOpts(jobCommonOpts.logsStream, jobCommonOpts.logsStderr,
		jobCommonOpts.logsLines, jobCommonOpts.logsHead, jobCommonOpts.logsTail)
	if err != nil {
		return err
	}
	cli, err := newClient(config.InputCfgFile, jobConnOpts.server, jobConnOpts.token)
	if err != nil {
		return err
	}
	out, err := cli.GetLogsWindow(id, opts)
	if err != nil {
		return err
	}
	c.Print(out)
	printTurnHintForLogs(cli, id)
	return nil
}

func runJobCancel(c *gcli.Command, _ []string) error {
	id := argID(c)
	if id == "" {
		return fmt.Errorf("job cancel requires an <id> argument")
	}
	cli, err := newClient(config.InputCfgFile, jobConnOpts.server, jobConnOpts.token)
	if err != nil {
		return err
	}
	res, err := cli.CancelJob(id)
	if err != nil {
		return err
	}
	c.Printf("job %s cancel requested: status=%s\n", res.ID, res.Status)
	return nil
}

func runJobSay(c *gcli.Command, _ []string) error {
	id, message := argID(c), argString(c, "message")
	if id == "" || strings.TrimSpace(message) == "" {
		return fmt.Errorf("job say requires <id> <message>")
	}
	cli, err := newClient(config.InputCfgFile, jobConnOpts.server, jobConnOpts.token)
	if err != nil {
		return err
	}
	res, err := cli.SayJob(id, message)
	if err != nil {
		return err
	}
	c.Printf("job %s message queued: status=%s\n", res.ID, res.Status)
	return nil
}

func runJobEnd(c *gcli.Command, _ []string) error {
	id := argID(c)
	if id == "" {
		return fmt.Errorf("job end requires <id>")
	}
	cli, err := newClient(config.InputCfgFile, jobConnOpts.server, jobConnOpts.token)
	if err != nil {
		return err
	}
	res, err := cli.EndJob(id)
	if err != nil {
		return err
	}
	c.Printf("job %s end requested: status=%s\n", res.ID, res.Status)
	return nil
}

// jobAcceptOpts / jobRejectOpts hold the review subcommand flags (GATE-01 S3). The
// note is optional on accept and required on reject.
var (
	jobAcceptOpts struct {
		note      string
		noDeliver bool
	}
	jobRejectOpts struct {
		note   string
		reason string // alias of note (gofer-9b1b)
		resume bool
	}
	// jobApproveOpts holds `job approve` flags (gofer-9b1b).
	jobApproveOpts struct{ note string }
)

// jobReviewOpts holds `job review` flags (REV-01 §1.3): how much of the agent's
// final report to print, whether to append the full diff, and whether to emit JSON.
var jobReviewOpts = struct {
	tail    int
	diff    bool
	jsonOut bool
}{}

// defaultReviewTailLines is how much of the agent's report `job review` shows
// without --tail: a summary plus its closing lines, still on one screen next to the
// other four blocks.
const defaultReviewTailLines = 60

// reviewLogBytes is the stdout window `job review` fetches before trimming to lines
// (design §1.3: one bounded read, then take the last N lines client-side — the
// server's line-window endpoint would be a second contract to keep in step).
const reviewLogBytes = 64 * 1024

// runJobReview prints a job's验收材料 on one screen (REV-01 §1.3): what the job
// became (status/review), what it proved (verify), what it delivered (commits/diff
// stat), what it cost (usage) and what the agent REPORTED (the tail of stdout).
// Nothing here is new information — it is the same five surfaces `job show`, `job
// logs`, `job diff` and the web panel read, assembled for the person doing the
// accepting inside the container. Viewing only: the exit code stays 0 whatever the
// job's status (accept/reject remain separate commands).
func runJobReview(c *gcli.Command, _ []string) error {
	id := argID(c)
	if id == "" {
		return fmt.Errorf("job review requires an <id> argument")
	}
	cli, err := newClient(config.InputCfgFile, jobConnOpts.server, jobConnOpts.token)
	if err != nil {
		return err
	}
	res, err := cli.GetJob(id)
	if err != nil {
		return err
	}
	if jobReviewOpts.jsonOut {
		return writeJobReviewJSON(c, cli, &res)
	}

	c.Printf("id:         %s\n", res.ID)
	if res.Title != "" {
		c.Printf("title:      %s\n", res.Title)
	}
	c.Printf("project:    %s\nagent:      %s\nrunner:     %s\n", res.ProjectKey, res.Agent, res.Runner)
	c.Printf("status:     %s\n", res.Status)
	c.Printf("exit_code:  %d\n", res.ExitCode)
	// 验收裁决 (GATE-01 S3)：谁/何时/为什么。缺省（还没人裁）只说等待，不伪造一行空字段。
	if res.RequireReview {
		c.Printf("require_review: true\n")
	}
	if res.ReviewedBy != "" {
		c.Printf("reviewed_by: %s\nreviewed_at: %s\n", res.ReviewedBy, formatStarted(res.ReviewedAt))
		if res.ReviewNote != "" {
			c.Printf("review_note: %s\n", res.ReviewNote)
		}
	} else if res.Status == job.StatusNeedsReview {
		c.Printf("review:     (awaiting a human: `job accept %s` or `job reject %s --note …`)\n", res.ID, res.ID)
	}
	// gofer-gk74：agent 自己的收尾原因（status 仍是 done）——验收的第一屏要能看出
	// "这份汇报是提前收尾的"。
	if res.WrapUp != "" {
		c.Printf("wrap_up:    %s\n", job.WrapUpText(res.WrapUp))
	}
	// 提交 / checklist 挂接：交付物落在哪个基线上、为哪个 todo 跑。
	if res.TodoID != "" {
		c.Printf("todo:       %s\n", res.TodoID)
	}
	if res.BaseSHA != "" {
		c.Printf("base_sha:   %s\n", res.BaseSHA)
	}
	if len(res.Commits) > 0 {
		commits := res.Commits
		c.Printf("commits:    %d\n", len(commits))
		if len(commits) > reviewMaxCommits {
			commits = commits[:reviewMaxCommits]
		}
		for _, cm := range commits {
			c.Printf("            %s %s\n", cm.SHA, cm.Subject)
		}
		if len(res.Commits) > reviewMaxCommits {
			c.Printf("            … %d more\n", len(res.Commits)-reviewMaxCommits)
		}
	}
	if v := res.Verify; v != nil {
		c.Printf("verify:     %s\n", formatVerify(v))
	}
	printDeliveryCheck(c, res)
	printSelfResult(c, res)
	if line := job.FormatUsage(res.Usage); line != "" {
		c.Printf("usage:      %s\n", line)
	}
	if res.Error != "" {
		c.Printf("error:      %s\n", res.Error)
	}
	// diff 摘要：job 行上的 --stat；没采集到（非 git 仓 / 采集失败）就说明一句，
	// 而不是留一块空白让人以为"没有改动"。
	if strings.TrimSpace(res.DiffSummary) == "" {
		c.Printf("diff --stat: (this job captured no diff)\n")
	} else {
		c.Printf("diff --stat:\n%s\n", strings.TrimRight(res.DiffSummary, "\n"))
	}

	// gofer-3nxa.3：声明了改动范围时，用 job 的 diff 文件列表比对，越界文件标「范围外」
	// （只提示，不阻塞 accept）。全量 diff 只取一次，--diff 复用。
	var fullDiff string
	var diffErr error
	diffFetched := false
	fetchDiff := func() (string, error) {
		if !diffFetched {
			fullDiff, diffErr = cli.GetJobDiffFull(id)
			diffFetched = true
		}
		return fullDiff, diffErr
	}
	if len(res.Scope) > 0 {
		c.Printf("scope:      %s\n", strings.Join(res.Scope, ", "))
		if diff, err := fetchDiff(); err != nil {
			c.Printf("out_of_scope: (no diff to check: %v)\n", err)
		} else if outside := job.OutOfScope(job.DiffFiles(diff), res.Scope); len(outside) > 0 {
			c.Println(cliText("cli.job.review.out_of_scope", "count", len(outside)))
			for _, f := range outside {
				c.Printf("            %s\n", f)
			}
		} else {
			c.Printf("out_of_scope: none\n")
		}
	}

	// gofer-hjj1：审阅提示（删除热点 / 被删注释 / 汇报里的验证结果行）服务端现算，
	// Web 汇报页用同一接口，两边看到的提示一致。取不到只是少一块建议，不影响首屏。
	if hints, err := cli.GetJobReviewHints(id); err != nil {
		c.Printf("\nreview_hints: unavailable (%v)\n", err)
	} else {
		printReviewHints(c, hints)
	}

	// gofer-3nxa.4：验收标准放在汇报前——先看标准，再对照汇报逐条判断。
	if a := strings.TrimSpace(res.Acceptance); a != "" {
		c.Printf("\n%s\n%s\n", cliText("cli.job.review.acceptance"), a)
	}

	tail := jobReviewOpts.tail
	if tail < 0 {
		tail = 0
	}
	if tail > 0 {
		report, err := cli.GetLogsTail(id, "stdout", reviewLogBytes)
		if err != nil {
			// 日志缺失不是验收材料缺失：其他块照常打印，只说明这一块为什么是空的。
			c.Printf("\nreport (stdout): unavailable (%v)\n", err)
		} else {
			c.Printf("\nreport (stdout, last %d lines):\n%s\n", tail, lastLines(report, tail))
			// gofer-3nxa.3：汇报里「发现但不碰」小节单列（从整个 64KB 窗口解析，不受 --tail 限制）。
			if findings := job.ParseFindings(report); len(findings) > 0 {
				c.Printf("\n%s\n", cliText("cli.job.review.findings", "count", len(findings), "id", id))
				for _, f := range findings {
					c.Printf("- %s\n", f)
				}
			}
		}
	}

	if jobReviewOpts.diff {
		diff, err := fetchDiff()
		if err != nil {
			// Same rule as the report block above: a job that captured no diff (many
			// have nothing uncommitted) is not a failed review — say why the block is
			// empty and keep the exit code 0 the screen contract promises.
			c.Printf("\n--- full diff ---\n(the job captured no diff: %v)\n", err)
		} else {
			c.Printf("\n--- full diff ---\n%s\n", strings.TrimRight(diff, "\n"))
		}
	}
	return nil
}

// reviewMaxCommits caps the commit list `job review` prints: the review screen is a
// summary, and a job that delivered hundreds of commits still answers "what did it
// base on / did it commit at all" in the first twenty.
const reviewMaxCommits = 20

// jobReviewJSON is `job review --json` (gofer-hjj1): the job's identity and verdict
// plus the same review hints the human screen prints, for a script that sorts the
// queue by "which delivery deleted the most".
type jobReviewJSON struct {
	ID          string          `json:"id"`
	Status      string          `json:"status"`
	ReviewHints job.ReviewHints `json:"review_hints"`
}

// writeJobReviewJSON prints the --json form of the review screen.
func writeJobReviewJSON(c *gcli.Command, cli *client.Client, res *job.JobResult) error {
	hints, err := cli.GetJobReviewHints(res.ID)
	if err != nil {
		return err
	}
	out, err := json.MarshalIndent(jobReviewJSON{ID: res.ID, Status: res.Status, ReviewHints: hints}, "", "  ")
	if err != nil {
		return err
	}
	c.Println(string(out))
	return nil
}

// printReviewHints writes the 审阅提示 block: where to start reviewing, and which
// proof the agent's report closes with. Empty sections are left out entirely, and a
// job with nothing to hint at prints no block (a clean diff is not "no review").
func printReviewHints(c *gcli.Command, h job.ReviewHints) {
	if len(h.DeletionHotspots) == 0 && len(h.RemovedComments) == 0 && len(h.VerifyLines) == 0 &&
		len(h.ReportVerify) == 0 {
		return
	}
	c.Printf("\n%s\n", cliText("cli.job.review.hints_head"))
	if len(h.DeletionHotspots) > 0 {
		c.Printf("%s\n", cliText("cli.job.review.hotspots"))
		for _, d := range h.DeletionHotspots {
			mark := "  "
			if d.DeletionHeavy {
				mark = "⚠ "
			}
			c.Printf("  %s%+d/-%d net %+d  %s\n", mark, d.Added, d.Deleted, d.Net, d.Path)
		}
	}
	if len(h.RemovedComments) > 0 {
		c.Printf("%s\n", cliText("cli.job.review.removed_comments"))
		for _, rc := range h.RemovedComments {
			c.Printf("  %s:%d  %s\n", rc.Path, rc.Line, rc.Text)
		}
	}
	if len(h.VerifyLines) > 0 {
		c.Printf("%s\n", cliText("cli.job.review.verify_lines"))
		for _, line := range h.VerifyLines {
			c.Printf("  %s\n", line)
		}
	}
	if len(h.ReportVerify) > 0 {
		// 来源是 agent 自述：没有 verify 步骤的 job 只能作参考，不能当验收证据。
		c.Printf("%s\n", cliText("cli.job.review.report_verify"))
		for _, b := range h.ReportVerify {
			c.Printf("  [%s] source=%s\n", b.Heading, b.Source)
			for _, line := range strings.Split(b.Text, "\n") {
				c.Printf("    %s\n", line)
			}
		}
	}
}

// lastLines returns the last n lines of s, with the trailing newline dropped.
func lastLines(s string, n int) string {
	s = strings.TrimRight(s, "\n")
	if s == "" {
		return ""
	}
	lines := strings.Split(s, "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// runJobAccept records a human's acceptance of a job awaiting review. The server
// stamps the reviewer from the token; the only identity the CLI adds is the in-job one
// (GOFER_JOB_ID) — a LEADER job's verdict is refused server-side (MCP-05 阶段 B), and
// unsetting GOFER_JOB_ID (or reviewing from the web) is how a person inside a job says
// "this is me, not the agent". Same rule as `gofer job comment`.
func runJobAccept(c *gcli.Command, _ []string) error {
	id := argID(c)
	if id == "" {
		return fmt.Errorf("job accept requires an <id> argument")
	}
	cli, err := newClient(config.InputCfgFile, jobConnOpts.server, jobConnOpts.token)
	if err != nil {
		return err
	}
	accept := cli.AcceptJob
	if jobAcceptOpts.noDeliver {
		accept = cli.AcceptJobWithoutDelivery
	}
	res, err := accept(id, jobAcceptOpts.note)
	if err != nil {
		return err
	}
	c.Printf("job %s accepted: status=%s by=%s\n", res.ID, res.Status, res.ReviewedBy)
	return nil
}

// runJobReject records a human's refusal of a job awaiting review or awaiting
// approval. For a delivery --note is required (the reason, and with --resume the
// continuation's prompt); --resume starts that continuation and prints its id so the
// caller can watch it. A held job (gofer-9b1b) needs no reason: without one the job is
// read first, and only a held job may go on without it. --reason is an alias of --note.
func runJobReject(c *gcli.Command, _ []string) error {
	id := argID(c)
	if id == "" {
		return fmt.Errorf("job reject requires an <id> argument")
	}
	note := strings.TrimSpace(jobRejectOpts.note)
	if note == "" {
		note = strings.TrimSpace(jobRejectOpts.reason)
	}
	cli, err := newClient(config.InputCfgFile, jobConnOpts.server, jobConnOpts.token)
	if err != nil {
		return err
	}
	if note == "" {
		cur, gerr := cli.GetJob(id)
		if gerr != nil {
			return gerr
		}
		if cur.Status != job.StatusAwaitingApproval {
			return fmt.Errorf("job reject requires --note \"<why the delivery is refused>\"")
		}
	}
	res, err := cli.RejectJob(id, note, jobRejectOpts.resume)
	if err != nil {
		return err
	}
	if res.Hold != nil && res.Hold.Decision == job.HoldDecisionRejected {
		c.Printf("job %s rejected (hold): status=%s by=%s\n", res.ID, res.Status, res.Hold.DecidedBy)
		return nil
	}
	c.Printf("job %s rejected: status=%s by=%s\n", res.ID, res.Status, res.ReviewedBy)
	if res.ResumeJobID != "" {
		c.Printf("continuation job %s started with the note as its prompt\n", res.ResumeJobID)
	}
	return nil
}

// approvalSessionEnvKeys are the variables that say "this process runs inside an agent
// session or a job": the agent session ids (client.AgentSessionEnvKeys) and the job
// credential. `job approve` refuses to run under any of them.
var approvalSessionEnvKeys = append(append([]string(nil), client.AgentSessionEnvKeys...), config.EnvJobToken)

// runJobApprove records a person's approval of a held job (gofer-9b1b). Inside an agent
// session (any approvalSessionEnvKeys variable set) it refuses locally and offers no
// way around it: an agent must never approve the work it held for a person. This is a
// guard rail, not a security boundary — the server cannot tell a container agent from
// its person when both use one user token (give the agent its own token and turn on
// governance.require_answer_capability for real separation).
func runJobApprove(c *gcli.Command, _ []string) error {
	id := argID(c)
	if id == "" {
		return fmt.Errorf("job approve requires an <id> argument")
	}
	for _, key := range approvalSessionEnvKeys {
		if strings.TrimSpace(os.Getenv(key)) != "" {
			return fmt.Errorf("job approve refused: %s is set, so this runs inside an agent session or job. %s",
				key, cliText("cli.job.err.approval_needs_person"))
		}
	}
	cli, err := newClient(config.InputCfgFile, jobConnOpts.server, jobConnOpts.token)
	if err != nil {
		return err
	}
	res, err := cli.ApproveJob(id, jobApproveOpts.note)
	if err != nil {
		return err
	}
	by := ""
	if res.Hold != nil {
		by = res.Hold.DecidedBy
	}
	c.Printf("job %s approved: status=%s by=%s\n", res.ID, res.Status, by)
	return nil
}

// runJobList queries GET /v1/jobs with the bound filters and renders a table via
// gcli show/table (column widths are computed by the component, incl. CJK). It
// surfaces submission provenance (CHANNEL/CLIENT) so the listing answers "who /
// where / how submitted". An empty result prints a friendly hint.
func runJobList(c *gcli.Command, _ []string) error {
	cli, err := newClient(config.InputCfgFile, jobConnOpts.server, jobConnOpts.token)
	if err != nil {
		return err
	}
	if jobListOpts.hold != "" && !jobstore.ValidHoldFilter(jobListOpts.hold) {
		return fmt.Errorf("invalid --hold %q: must be pending, decided or any", jobListOpts.hold)
	}
	jobs, err := cli.ListJobs(job.ListOpts{
		Project:    jobListOpts.project,
		Status:     jobListOpts.status,
		Caller:     jobListOpts.caller,
		Tag:        jobListOpts.tag,
		Agent:      jobListOpts.agent,
		Runner:     jobListOpts.runner,
		Session:    jobListOpts.session,
		Plan:       jobListOpts.plan,
		SourceJob:  jobListOpts.sourceJob,
		WorkflowID: jobListOpts.workflow,
		Hold:       jobListOpts.hold,
		Since:      int64(jobListOpts.since),
		Limit:      jobListOpts.limit,
		All:        jobListOpts.all,
	})
	if err != nil {
		return err
	}
	if len(jobs) == 0 {
		c.Println("no jobs matched the given filters")
		return nil
	}
	// gookit/cliui show/table 原生按显示宽度对齐(含 CJK，实测中文标题列对齐)+ ColMaxWidth
	// 截断，无需手工 padding。CHANNEL/CLIENT 为提交来源(provenance)。
	tb := table.New("", table.WithColMaxWidth(30))
	tb.SetHeads("ID", "TITLE", "STATUS", "CHANNEL", "CLIENT", "AGENT", "RUNNER", "PROJECT", "TAGS", "STARTED")
	for _, j := range jobs {
		// bd h-aii-0ql3：只读 job 在 TAGS 列前标 [ro]（列不宜再加一列，标记随行即可见）。
		tags := strings.Join(j.Tags, ",")
		if j.ReadOnly {
			if tags == "" {
				tags = "[ro]"
			} else {
				tags = "[ro] " + tags
			}
		}
		tb.AddRow(j.ID, j.Title, j.Status, j.Channel, j.Client, displayJobAgent(j), j.Runner,
			j.ProjectKey, tags, formatStarted(j.StartedAt))
	}
	c.Print(tb.Render())
	return nil
}

// formatVerify renders a job's verify step for `job show`: the status plus the
// detail a reader acts on — the exit code for a failed/timed-out step, the duration
// for one that ran, and the reason for a skipped step (which is WHY there is no
// duration: the agent never finished). SUP-01 P2.
func formatVerify(v *job.VerifyResult) string {
	dur := fmt.Sprintf("%.1fs", float64(v.DurationMs)/1000)
	switch v.Status {
	case job.VerifySkipped:
		if v.Reason != "" {
			return fmt.Sprintf("%s (%s)", v.Status, v.Reason)
		}
		return v.Status
	case job.VerifyPassed:
		return fmt.Sprintf("%s (%s)", v.Status, dur)
	default:
		return fmt.Sprintf("%s (exit %d, %s)", v.Status, v.ExitCode, dur)
	}
}

// formatXfer renders a job's file-transfer summary as one line for `job show`: what
// was uploaded (and whether every upload landed), what was collected and how big it
// was, and how many files were skipped. "" for a job that carried no files.
func formatXfer(x *job.XferSummary) string {
	if x == nil {
		return ""
	}
	var parts []string
	if len(x.Uploads) > 0 {
		ok := 0
		for _, u := range x.Uploads {
			if u.OK {
				ok++
			}
		}
		parts = append(parts, fmt.Sprintf("uploads %d/%d ok", ok, len(x.Uploads)))
	}
	if len(x.Collected) > 0 {
		var bytes int64
		for _, f := range x.Collected {
			bytes += f.Size
		}
		parts = append(parts, fmt.Sprintf("collected %d (%s)", len(x.Collected), humanBytes(bytes)))
	}
	if len(x.Skipped) > 0 {
		parts = append(parts, fmt.Sprintf("skipped %d", len(x.Skipped)))
	}
	return strings.Join(parts, " · ")
}

// formatStarted renders a unix-seconds started_at in the SERVER's zone with its
// UTC offset (bd h-aii-tnua); 0 (never started) renders as "-". See fmtServerTime
// for the one place the server's offset is resolved.
func formatStarted(sec int64) string {
	return fmtServerTime(sec)
}

// runJobWatch streams a job's SSE (status + incremental logs) until it reaches a
// terminal state, printing status changes and raw log text. On a terminal status
// it maps the job state to a process exit code (done=0, cancelled=130, any other
// non-done terminal=1) so it is scriptable. Ctrl-C (SIGINT) cancels the stream
// and exits cleanly. The terminal exit-code mapping is applied via os.Exit on the
// non-zero path because gcli only derives exit codes from coded errors, and watch
// is the last thing the process does.
func runJobWatch(c *gcli.Command, _ []string) error {
	id := argID(c)
	if id == "" {
		return fmt.Errorf("job watch requires an <id> argument")
	}
	cli, err := newClient(config.InputCfgFile, jobConnOpts.server, jobConnOpts.token)
	if err != nil {
		return err
	}

	return watchToTerminal(c, cli, id, jobWatchOpts.from)
}

// watchToTerminal streams a job's SSE to terminal, printing status changes and
// raw log text, then maps the terminal status to a process exit code (done=0 /
// cancelled=130 / other=1) via os.Exit on the non-zero path. Ctrl-C cancels the
// stream and exits 130. Shared by `job watch` and `job rerun --watch`. The SSE
// watch state-machine lives in client.WatchJob (BP6); this keeps only the
// command presentation (printing + the exit-code mapping, a command concern).
func watchToTerminal(c *gcli.Command, cli *client.Client, id string, from int) error {
	// Ctrl-C cancels the stream context for a clean exit.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	finalStatus, streamErr := cli.WatchJob(ctx, id, from, client.WatchHandlers{
		OnStatus: func(status string) { c.Printf(">> status: %s\n", status) },
		OnLog:    func(text string) { c.Print(text) },
	})
	if streamErr != nil {
		return streamErr
	}

	// Ctrl-C path: the stream ended because ctx was cancelled, not because the job
	// finished. Report and exit 130 (SIGINT convention) without claiming a status.
	if ctx.Err() != nil && finalStatus == "" {
		c.Println("\nwatch interrupted")
		os.Exit(130)
	}

	c.Printf("job %s finished: status=%s\n", id, finalStatus)
	if code := terminalExitCode(finalStatus); code != 0 {
		os.Exit(code)
	}
	return nil
}

// terminalExitCode maps a job terminal status to a process exit code: done=0,
// cancelled=130 (SIGINT convention), every other terminal (failed/timeout) or
// unknown=1. Aligns with the existing status constants in internal/job.
func terminalExitCode(status string) int {
	switch status {
	case job.StatusDone:
		return 0
	case job.StatusCancelled:
		return 130
	default:
		// failed / timeout / empty / non-terminal-unknown.
		return 1
	}
}

// runJobRerun re-submits <id> server-side via rebuild with empty overrides, then
// prints the new job id. With --watch it then streams the new job to terminal
// (reusing runJobWatch's path semantics by delegating to a fresh StreamJob).
func runJobRerun(c *gcli.Command, _ []string) error {
	id := argID(c)
	if id == "" {
		return fmt.Errorf("job rerun requires an <id> argument")
	}
	cli, err := newClient(config.InputCfgFile, jobConnOpts.server, jobConnOpts.token)
	if err != nil {
		return err
	}
	// P5: rerun = 服务端 rebuild 空 body（原样重投；env 全程不出服务端；血缘服务端盖 source_job_id）。
	res, err := cli.RebuildJob(id, job.RebuildOverrides{})
	if err != nil {
		return err
	}
	c.Printf("rerun of %s submitted: new job %s status=%s\n", id, res.ID, res.Status)
	// gofer-9b1b: hold rides the request, so a rerun of a held job waits for approval again.
	if res.Status == job.StatusAwaitingApproval {
		c.Printf("awaiting approval: %s\n", cli.ApprovalURL(res.ID, ""))
	}

	if !jobRerunOpts.watch {
		return nil
	}
	return watchToTerminal(c, cli, res.ID, 0)
}

func runJobFollowUp(c *gcli.Command, _ []string) error {
	id := argID(c)
	if id == "" {
		return fmt.Errorf("job follow-up requires an <id> argument")
	}
	cli, err := newClient(config.InputCfgFile, jobConnOpts.server, jobConnOpts.token)
	if err != nil {
		return err
	}
	if jobFollowUpOpts.list {
		items, err := cli.ListFollowUps(id)
		if err != nil {
			return err
		}
		for i, item := range items {
			c.Printf("%d. [%s] %s\n", i+1, item.Status, item.Prompt)
		}
		return nil
	}
	if jobFollowUpOpts.drop > 0 {
		items, err := cli.ListFollowUps(id)
		if err != nil {
			return err
		}
		pending := make([]client.FollowUp, 0, len(items))
		for _, item := range items {
			if item.Status == "pending" {
				pending = append(pending, item)
			}
		}
		if jobFollowUpOpts.drop > len(pending) {
			return fmt.Errorf("follow-up position %d is out of range", jobFollowUpOpts.drop)
		}
		if err := cli.DropFollowUp(id, pending[jobFollowUpOpts.drop-1].ID); err != nil {
			return err
		}
		c.Printf("dropped follow-up %d\n", jobFollowUpOpts.drop)
		return nil
	}
	prompt := strings.TrimSpace(argString(c, "prompt"))
	if prompt == "" {
		return fmt.Errorf("job follow-up requires a prompt, --list, or --drop")
	}
	item, err := cli.QueueFollowUp(id, prompt, jobFollowUpOpts.reviewEach)
	if err != nil {
		return err
	}
	c.Printf("follow-up %d queued for %s\n", item.ID, id)
	return nil
}

// runJobResume续接 the source job's底层 agent 会话 (session-capture P2): it POSTs
// to /v1/jobs/{id}/resume (server-side编排 in job.Service.ResumeJob) and prints
// the new job id. Default async (design §10-2: claude 慢任务 sync 会超时) — it
// prints a `gofer job watch <id>` hint rather than polling.
func runJobResume(c *gcli.Command, _ []string) error {
	id := argID(c)
	if id == "" {
		return fmt.Errorf("job resume requires an <id> argument")
	}
	if jobResumeOpts.plan != "" && jobResumeOpts.noPlan {
		return fmt.Errorf("--plan and --no-plan are mutually exclusive")
	}
	// plan stays nil (inherit the source job's plan) unless one of the flags asked
	// for another plan; --no-plan is the explicit "no plan at all" (an empty string).
	var plan *string
	switch {
	case jobResumeOpts.noPlan:
		empty := ""
		plan = &empty
	case jobResumeOpts.plan != "":
		want := strings.TrimSpace(jobResumeOpts.plan)
		plan = &want
	}
	cli, err := newClient(config.InputCfgFile, jobConnOpts.server, jobConnOpts.token)
	if err != nil {
		return err
	}
	env, err := parseJobRunEnv(jobResumeOpts.env)
	if err != nil {
		return err
	}
	resumeBudget, err := jobResumeOpts.budget.build()
	if err != nil {
		return err
	}
	res, err := cli.ResumeJobWith(id, jobResumeOpts.prompt, jobResumeOpts.runner, job.ResumeOptions{
		Mode: jobResumeOpts.mode, Agent: jobResumeOpts.agent, Model: strings.TrimSpace(jobResumeOpts.model), Budget: resumeBudget, Env: env, Plan: plan,
		// gofer-3db4: the continuation inherits the source job's end-notification by
		// default; --no-notify opts out of it.
		NoNotify: jobResumeOpts.noNotify,
		// gofer-jkd2: --lock overrides the directory lock inherited from the source.
		LockPaths: []string(jobResumeOpts.lock),
	})
	if err != nil {
		return err
	}
	c.Printf("resume of %s submitted: new job %s status=%s session_id=%s\n",
		id, res.ID, res.Status, res.SessionID)
	if target := jobRunNotifyTargetOf(res); target != "" {
		c.Println(cliText("cli.job.resume.notify", "session", shortSID(target)))
	}
	c.Printf("watch it: gofer job watch %s\n", res.ID)
	return nil
}

// printJobHold renders a job's hold record for `job show` (gofer-9b1b): nothing for a
// job that was never held.
func printJobHold(c *gcli.Command, h *job.HoldState) {
	if h == nil {
		return
	}
	if h.Reason != "" {
		c.Printf("hold_reason: %s\n", h.Reason)
	}
	if h.Origin != "" {
		c.Printf("hold_origin: %s\n", h.Origin)
	}
	if h.ExpiresAt > 0 {
		c.Printf("hold_expires: %s (timeout %ds)\n", formatStarted(h.ExpiresAt), h.TimeoutSec)
	}
	if len(h.Command) > 0 {
		c.Printf("hold_cmd:   %s\n", strings.Join(h.Command, " "))
	}
	if h.PromptPreview != "" {
		c.Printf("hold_prompt: %s\n", firstLines(h.PromptPreview, 5))
	}
	if h.Decision != "" {
		c.Printf("hold_decision: %s by=%s at=%s\n", h.Decision, h.DecidedBy, formatStarted(h.DecidedAt))
	}
	if h.Note != "" {
		c.Printf("hold_note:  %s\n", h.Note)
	}
}

// firstLines keeps the first n lines of s.
func firstLines(s string, n int) string {
	lines := strings.SplitN(s, "\n", n+1)
	if len(lines) > n {
		lines = lines[:n]
	}
	return strings.Join(lines, "\n")
}

// jobDeliverOpts are the flags of `job deliver` (GIT-02).
var jobDeliverOpts = struct {
	mode   string
	draft  bool
	ready  bool
	branch string
	dryRun bool
}{}

// newJobDeliverCmd builds `job deliver <id>`: hand a done worktree job's branch over
// now (merge / push / pull request), e.g. to retry a failed delivery or to deliver a
// job whose project delivers nothing by default.
func newJobDeliverCmd() *gcli.Command {
	return &gcli.Command{
		Name: "deliver",
		Desc: "Deliver a done --worktree job now: merge its branch, push it, or push it and open a pull / merge request",
		Config: func(c *gcli.Command) {
			bindConfigFlag(c)
			bindServerFlags(c)
			c.StrOpt(&jobDeliverOpts.mode, "mode", "m", "", "merge | push | pr (default: the job's / project's delivery mode)")
			c.BoolOpt(&jobDeliverOpts.draft, "draft", "", false, "open the request as a draft")
			c.BoolOpt(&jobDeliverOpts.ready, "ready", "", false, "open the request ready for review (not a draft)")
			c.StrOpt(&jobDeliverOpts.branch, "branch", "", "", "remote branch name (default: the project's delivery.branch template)")
			c.BoolOpt(&jobDeliverOpts.dryRun, "dry-run", "", false, "show the delivery plan without executing it")
			c.AddArg("id", "job id", true)
		},
		Func: runJobDeliver,
	}
}

func runJobDeliver(c *gcli.Command, _ []string) error {
	id := argID(c)
	if id == "" {
		return fmt.Errorf("job deliver requires an <id> argument")
	}
	if jobDeliverOpts.draft && jobDeliverOpts.ready {
		return fmt.Errorf("--draft and --ready are exclusive")
	}
	var draft *bool
	if jobDeliverOpts.draft || jobDeliverOpts.ready {
		v := jobDeliverOpts.draft
		draft = &v
	}
	cli, err := newClient(config.InputCfgFile, jobConnOpts.server, jobConnOpts.token)
	if err != nil {
		return err
	}
	if jobDeliverOpts.dryRun {
		preview, err := cli.PreviewDelivery(id, jobDeliverOpts.mode, draft, jobDeliverOpts.branch)
		if err != nil {
			return err
		}
		c.Println(formatDeliveryPreview(preview))
		return nil
	}
	res, err := cli.DeliverJob(id, jobDeliverOpts.mode, draft, jobDeliverOpts.branch)
	if err != nil {
		return err
	}
	c.Println(formatDelivery(&res))
	if res.State == "failed" {
		return fmt.Errorf("delivery failed")
	}
	return nil
}

func formatDeliveryPreview(p job.DeliveryPreview) string {
	return fmt.Sprintf("Mode: %s\nBranch: %s → %s (remote: %s)\nBase: %s\nDraft: %t\nTitle: %s\n\n%s",
		p.Mode, p.Branch, p.RemoteBranch, p.Remote, p.Base, p.Draft, p.Title, p.Body)
}

// formatDelivery renders a delivery outcome on one line.
func formatDelivery(d *job.DeliveryResult) string {
	if d == nil {
		return ""
	}
	parts := []string{d.Mode, d.State}
	if d.Branch != "" {
		parts = append(parts, "branch "+d.Branch)
	}
	if d.Base != "" {
		parts = append(parts, "base "+d.Base)
	}
	if d.PRURL != "" {
		parts = append(parts, d.PRURL)
	} else if d.CompareURL != "" && d.State == "pushed" {
		parts = append(parts, "open: "+d.CompareURL)
	}
	if d.Note != "" {
		parts = append(parts, "("+d.Note+")")
	}
	if d.Error != "" {
		parts = append(parts, "error: "+d.Error)
	}
	return strings.Join(parts, " · ")
}

// printDeliveryCheck renders the delivery-check (交付核验) lines of `job show`: whether
// the job carries a requirement, the last verdict with its unmet items, the number of
// check-driven continuations and a checker error. Nothing is printed for a job that
// has none of them.
func printDeliveryCheck(c *gcli.Command, res job.JobResult) {
	if res.CheckPrompt != "" {
		src := res.CheckPromptSource
		if src == "" {
			src = job.CheckPromptSourceExplicit
		}
		c.Printf("check_req:  yes (%s)\n", src)
	}
	if sc, ok := job.DecodeStoredCheck(res.CheckJSON); ok {
		c.Printf("check:      %s (round %d, %s)", sc.Verdict, sc.Round, sc.Action)
		if sc.Summary != "" {
			c.Printf(" - %s", sc.Summary)
		}
		c.Println()
		if sc.Action == "resume" && res.AutoResumedBy != "" {
			c.Printf("            continued by: %s\n", res.AutoResumedBy)
		}
		for _, it := range sc.Items {
			if it.Passed {
				continue
			}
			src := it.Source
			if src == "" {
				src = "-"
			}
			c.Printf("            [%s] %s", src, it.Requirement)
			if it.Action != "" {
				c.Printf(" -> %s", it.Action)
			}
			c.Println()
		}
	}
	if res.CheckResumeCount > 0 {
		c.Printf("check_resumes: %d\n", res.CheckResumeCount)
	}
	if res.CheckError != "" {
		c.Printf("check_error: %s\n", res.CheckError)
	}
}
