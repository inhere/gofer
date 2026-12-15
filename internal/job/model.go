// Package job is the async job state machine: it accepts a JobRequest, resolves
// the agent+cwd, runs it on a runner in a background goroutine, streams logs to
// the store and tracks status/timeout/cancel. See plan §6.2 and §9 (P4).
package job

import (
	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/runner"
)

// JobRequest is the create-job payload. JSON tags are snake_case (plan §6.2).
// yaml tags mirror the json names so the md+yaml frontmatter submit path
// (design §6.2 / P1-b) reuses the same struct via goccy/go-yaml.
type JobRequest struct {
	admissionPermit *AdmissionPermit // internal claim/advance transaction; never on wire
	ProjectKey      string           `json:"project_key" yaml:"project_key"`
	Agent           string           `json:"agent" yaml:"agent"`
	Runner          string           `json:"runner" yaml:"runner"`
	Prompt          string           `json:"prompt,omitempty" yaml:"prompt,omitempty"`
	// AgentArgs are extra CLI flags appended to a cli-agent's argv at build time.
	// Ignored for exec agents (§14). Persisted in request_json for rerun/replay.
	AgentArgs []string `json:"agent_args,omitempty" yaml:"agent_args,omitempty"`
	Cmd       []string `json:"cmd,omitempty" yaml:"cmd,omitempty"`
	// Model names the model the agent should use (N1 §B; `job run --model`, task-book
	// `model`, plan todo model, HTTP/MCP `model`). A cli-agent renders its model_args
	// ({{model}}) before the prompt argument; an acp-agent picks it over the protocol
	// after the session opens (session config option / set_model). Empty = the agent's
	// own default, with the argv exactly as before. Recorded in request_json, mirrored
	// on JobResult.Model, and inherited by a resume (which may override it).
	Model string `json:"model,omitempty" yaml:"model,omitempty"`
	// FromSession (gofer-f4z8, `job run --from-session`, HTTP/MCP `from_session`) opens a
	// NEW agent session that inherits an earlier session's context — a light
	// alternative to resume, which continues the SAME session. A cli-agent appends its
	// from_session_args ({{from_session}}) to the argv; the new session id is still
	// injected/captured as for any job. An agent without from_session_args, and any
	// continuation (session_id / resumed_from), refuse it. Recorded in request_json and
	// mirrored on JobResult.FromSession; a resume of the new session does not carry it.
	FromSession string `json:"from_session,omitempty" yaml:"from_session,omitempty"`
	// Acceptance is the job's acceptance criteria (free text, usually a markdown list;
	// `job run --acceptance`, a plan todo's acceptance, HTTP/MCP `acceptance`). Submit
	// appends it to a non-exec agent's prompt as a 「## 验收标准」 section (once — see
	// injectPromptSections); the review panel shows it next to the report. Recorded in
	// request_json and mirrored on JobResult.Acceptance.
	Acceptance string `json:"acceptance,omitempty" yaml:"acceptance,omitempty"`
	// CheckPrompt is the bounded delivery requirement consumed by the server-side checker.
	// It is inherited by resumes and never means a shell command.
	CheckPrompt string `json:"check_prompt,omitempty" yaml:"check_prompt,omitempty"`
	// CheckPromptSource says where CheckPrompt came from: "explicit" (default, the
	// caller wrote it) or "prompt_block" (extracted from a marked block of the prompt).
	// Empty means explicit; Submit normalizes it and clears it when CheckPrompt is empty.
	CheckPromptSource string `json:"check_prompt_source,omitempty" yaml:"check_prompt_source,omitempty"`
	// Scope are the path globs (relative to the repository root of the job's cwd) this
	// job is expected to change (gofer-3nxa.3; `job run --scope`, a plan todo's scope,
	// HTTP/MCP `scope`). They are named in the 「交付约定」 section, and the review marks
	// changed files outside them — advisory only, never blocking an accept.
	Scope []string `json:"scope,omitempty" yaml:"scope,omitempty"`
	// NoScopeDiscipline turns the project's scope_discipline off for this job
	// (`--no-scope-discipline`): no 「交付约定」 section is appended.
	NoScopeDiscipline bool `json:"no_scope_discipline,omitempty" yaml:"no_scope_discipline,omitempty"`
	// KnowledgeCapture records that the 「交付约定」 section asked this job for a
	// 「## 可复用经验」 report section (gofer-3nxa.2, project knowledge_capture), so its
	// finish parses the report into memory candidates. Decided by Submit (a caller's
	// value is overwritten), recorded in request_json, inherited by a continuation and
	// mirrored on JobResult.KnowledgeCapture.
	KnowledgeCapture bool `json:"knowledge_capture,omitempty" yaml:"-"`
	// Language is the language gofer writes THIS job's text in (`en` / `zh-CN`), fixed
	// at submit from the job's project (projects.<p>.language → server.language) so a
	// worker executing the job writes the same language as the hub that admitted it.
	// Empty = resolve from the config again (a request built in code).
	Language string `json:"language,omitempty" yaml:"language,omitempty"`
	// Budget is the job's spend ceiling (N2 §B GATE-02; `job run --max-tokens /
	// --max-cost / --max-turns`, task-book `budget`, plan todo, HTTP/MCP `budget`). The
	// EXECUTING machine meters the agent's streamed accounting against it and kills the
	// job (failed, failure_class=budget) the moment a limit is crossed. Submit resolves
	// the layered defaults (agent < project < this) into it, so request_json records
	// the decided value; a resume inherits it (and may override it). nil = unlimited.
	Budget *Budget `json:"budget,omitempty" yaml:"budget,omitempty"`
	// BudgetFixed marks a budget that is already the decided value (a worker's copy of a
	// dispatch whose hub resolved the layered defaults): Submit then does not merge this
	// machine's agent / project defaults into it. Internal; never on the wire.
	BudgetFixed bool `json:"-" yaml:"-"`
	// Cwd is the job's working directory, relative to the project root. Under
	// --worktree it is mapped into the job's worktree (see Worktree).
	Cwd string `json:"cwd,omitempty" yaml:"cwd,omitempty"`
	// ReadDirs are additional directories mounted read-only for cli agents.
	ReadDirs []string `json:"read_dirs,omitempty" yaml:"read_dirs,omitempty"`
	// LockPaths narrows the directory lock to project-relative paths. Empty keeps
	// the existing cwd lock behavior. ResolvedLockPaths is server-side only.
	LockPaths         []string `json:"lock_paths,omitempty" yaml:"lock,omitempty"`
	ResolvedLockPaths []string `json:"-" yaml:"-"`
	// LockSource says where LockPaths came from when Submit derived them from Scope
	// (gofer-341t): "scope", else empty (declared with --lock, or the cwd lock). It is
	// stamped by Submit only: an outside submit's value is cleared, while a hold
	// re-entry, a continuation and a rerun carry the source request's stamp.
	LockSource string `json:"lock_source,omitempty" yaml:"-"`
	// Worktree (WT-01) runs the job in a MANAGED git worktree of the project
	// checkout instead of the checkout itself: gofer creates
	// <repo top>/.worktrees/<name> on a fresh branch gofer/<job-id> at
	// WorktreeBase, runs the whole job there (cwd mapped by the same relative
	// sub-path, env GOFER_WORKTREE/_BRANCH/_BASE exported) and KEEPS it afterwards
	// (the branch is the deliverable). It is what lets several agent jobs edit and
	// commit in one checkout in parallel without fighting over .git/index.lock.
	// Rejected when the resolved cwd is not inside a git checkout. A project may
	// turn it on for every job with worktree_default: true.
	Worktree bool `json:"worktree,omitempty" yaml:"worktree,omitempty"`
	// WorktreeBase is the ref the worktree branch starts at (WT-01). Empty = the
	// checkout's current HEAD. Only meaningful together with Worktree.
	WorktreeBase string `json:"worktree_base,omitempty" yaml:"worktree_base,omitempty"`
	// WorktreeName names THIS job's worktree (--worktree-name): it fills the project's
	// worktree.dir / worktree.branch templates ({name}) and lets a caller pick a
	// readable checkout dir instead of the job id. Empty = the job id. Refused when it
	// would escape the checkout or reuse an existing worktree dir / branch.
	WorktreeName string `json:"worktree_name,omitempty" yaml:"worktree_name,omitempty"`
	// WorktreeBranch overrides the project's worktree.branch template for this job
	// (--branch). Empty = the template. Only meaningful together with Worktree.
	WorktreeBranch string `json:"worktree_branch_name,omitempty" yaml:"worktree_branch_name,omitempty"`
	// Ref is a commit this job checks out in a TEMPORARY detached worktree
	// (design 一·3, the workflow's `ref:`): gofer creates
	// <repo top>/.worktrees/<name> at that commit with NO branch, runs the job
	// there and removes the checkout when the job ends (success, failure or cancel).
	// The commit is a full sha — the workflow resolves `ref:` once at submit so every
	// fan of a step sees the same tree. On a machine whose checkout lacks the commit it
	// is fetched from the default remote first; if that fails too the job fails with an
	// explanation instead of running the wrong tree. Mutually exclusive with Worktree.
	Ref        string `json:"ref,omitempty" yaml:"ref,omitempty"`
	TimeoutSec int    `json:"timeout_sec,omitempty" yaml:"timeout_sec,omitempty"`
	// StrictTimeout refuses a timeout_sec above the applicable ceiling (400, naming the
	// limit and the config key behind it) instead of clamping it silently.
	StrictTimeout bool `json:"strict_timeout,omitempty" yaml:"strict_timeout,omitempty"`
	// Session keeps an ACP agent process alive across prompt turns.
	Session        bool `json:"session,omitempty" yaml:"session,omitempty"`
	IdleTimeoutSec int  `json:"idle_timeout_sec,omitempty" yaml:"idle_timeout_sec,omitempty"`
	MaxSessionSec  int  `json:"max_session_sec,omitempty" yaml:"max_session_sec,omitempty"`
	// Hosted makes a persistent session (Session) one that is never ended for being idle
	// and has no maximum length: it ends only when someone ends it, the agent exits or
	// it fails. Submit refuses it without Session or together with an idle or max limit.
	Hosted bool `json:"hosted,omitempty" yaml:"hosted,omitempty"`
	// AllowDetach lets the processes the job starts outlive it: they are not ended when
	// the job finishes, times out or is cancelled (the local runner builds no process-tree
	// containment). Only for non-interactive commands without a session or a worktree;
	// Submit refuses it elsewhere. A background service must redirect its own stdio.
	AllowDetach bool `json:"allow_detach,omitempty" yaml:"allow_detach,omitempty"`
	// Messenger is an internal worker dispatch hint. Cmd remains populated so a
	// v13 worker executes the marked one-shot fallback while v14 handles this
	// payload with its resident process.
	Messenger *runner.MessengerDispatch `json:"-" yaml:"-"`
	// MessengerMeta is the audit projection for a web-to-agent messenger job.
	// It contains no credentials and is persisted in request_json so job detail
	// can show what was sent even after the in-memory job is gone.
	MessengerMeta *MessengerMeta `json:"messenger,omitempty" yaml:"-"`
	Title         string         `json:"title,omitempty" yaml:"title,omitempty"`
	// Template is the task-book template this job's prompt is rendered from
	// (SUP-01 P5, design §六): a <name>.md under <project>/.gofer/templates/ or
	// <config-dir>/templates/ that the SERVER resolves and renders at submit. Prompt
	// then holds the RENDERED text — the only thing an executing machine (or a rerun)
	// ever needs — while Template/TemplateVars ride along in request_json so the
	// audit trail says which task book (and which variable values) produced it.
	Template string `json:"template,omitempty" yaml:"template,omitempty"`
	// TemplateVars are the {{var}} values supplied with Template (`job run --var k=v`,
	// HTTP/MCP `vars`). A declared var the submitter omits falls back to its default;
	// a REQUIRED one with neither rejects the submit.
	TemplateVars map[string]string `json:"vars,omitempty" yaml:"vars,omitempty"`
	// Interactive requests a pty-attached run (WEB-03, design §5/§8): the job
	// service routes an interactive job to the pty runner variant (when a pty
	// backend is registered) instead of req.Runner, so its stdin/stdout is a raw
	// terminal a browser can attach to. Non-interactive (the default false) is
	// byte-for-byte the existing path (G023). Cols/Rows are the INITIAL terminal
	// size (default 80x24). NOTE (spike): admission gating (interactive白名单 /
	// no-raw-cmd / reject exec+workflow+schedule) and threading Cols/Rows through
	// runner.Request land in P1 — P0 only wires the runner-selection seam.
	Interactive bool `json:"interactive,omitempty" yaml:"interactive,omitempty"`
	// ReadOnly (bd h-aii-0ql3) asks for a job that cannot write: a cli-agent gets its
	// read-only argv suffix (config read_only_args, built-in for codex/claude), an
	// acp-agent gets session/set_mode with the id mapped by acp.modes.read_only, and
	// an exec agent is refused (its argv is whatever the caller wrote). It is
	// persisted (jobs.read_only) and inherited by a resume — a continuation cannot be
	// upgraded to writable, only a new job can.
	ReadOnly bool `json:"read_only,omitempty" yaml:"read_only,omitempty"`
	// PermissionTier (auto|ask|strict; "" = auto) tightens an acp-agent job's approval gate
	// and switches the agent to its acp.modes.ask mode when it has one. It only ever
	// TIGHTENS what the project / agent policy already imposes (see permission_tier.go).
	// Persisted in request_json, so a continuation keeps it.
	PermissionTier string `json:"permission_tier,omitempty" yaml:"permission_tier,omitempty"`
	// Review (GATE-01 S3) asks for人工验收: when the agent finishes NORMALLY (done),
	// the job parks in `needs_review` instead of done until a HUMAN accepts (→done)
	// or rejects (→rejected) it — an agent never signs off its own work. Set by
	// `job run --review` / the HTTP body's review field, or resolved from the
	// project's require_review default at submit (see ReviewFixed). A failure
	// (failed/cancelled/timeout) never enters review.
	Review bool `json:"review,omitempty" yaml:"review,omitempty"`
	// ReviewFixed marks Review as FINAL: it was set by an explicit workflow-step
	// override (StepSpec.Review), which must beat the project's require_review default
	// for a `review: false` step too — a plain bool cannot tell "explicitly off" from
	// "unset". Internal: json/yaml "-" keeps it off the wire and out of request_json,
	// mirroring WorkflowID/StepIndex.
	ReviewFixed bool `json:"-" yaml:"-"`
	// Hold (gofer-9b1b, `job run --hold`) parks the admitted job in awaiting_approval
	// instead of starting it: nothing runs, no concurrency slot or directory lock is
	// taken, until a HUMAN approves it (it then runs under the same id) or rejects it /
	// lets it expire (cancelled). It rides request_json, so a rebuild, a retry, a
	// schedule or a resume of a held job is held again — an approval covers one run.
	Hold bool `json:"hold,omitempty" yaml:"hold,omitempty"`
	// HoldReason is the submitter's why ("push the release branch"), shown to the
	// approver. Only meaningful with Hold.
	HoldReason string `json:"hold_reason,omitempty" yaml:"hold_reason,omitempty"`
	// HoldTimeoutSec bounds the wait for a decision: 0 takes server.hold.default_timeout_sec,
	// a value above server.hold.max_timeout_sec (or a negative one) is refused. The
	// deadline is fixed at submit; the expiry sweep cancels the job when it passes.
	HoldTimeoutSec int `json:"hold_timeout_sec,omitempty" yaml:"hold_timeout_sec,omitempty"`
	// SessionApproval is the ACP approval gate THIS job runs under, replacing the project's
	// `approval` (设计 2026-10-22 mail-agent-address「D4」): the 常驻收件会话's own policy
	// (mail.agents.<名字>.approval) must not change how every other ACP session of the
	// project is approved. Set by the SERVER only (a resident session start); the entry
	// layers refuse a caller that sends it, so it can never be used to widen a gate. It
	// rides request_json, so a continuation, a retry or a rebuild keeps approving the same
	// way; nil = the project policy (the behaviour before this field existed).
	SessionApproval *config.ApprovalConfig `json:"session_approval,omitempty" yaml:"session_approval,omitempty"`
	// heldJobID marks the approval re-entry of a held job (internal, never on the wire):
	// Submit reuses this id and result dir, skips the request_id self-hit and the second
	// job.submitted, and runs instead of parking again. held carries the stored hold
	// record (digest + decision) the re-entry checks and keeps on the row.
	heldJobID string
	held      *holdRecord
	// ParentJobID is the RESIDENT job whose job credential submitted this request. The
	// receipt of its children is registered on it (see registerChildWakeup). Internal:
	// json/yaml "-" keeps it off the wire and out of request_json, so a body can never
	// nominate somebody else's job as the parent and the parent id cannot survive the
	// hold / update round trip (which would register the same receipt twice).
	ParentJobID string `json:"-" yaml:"-"`
	// NoParentWake turns the automatic child receipt off for this submission
	// (`job run --no-parent-wake`). Only a job credential's submit can carry it; every
	// other caller is refused by the HTTP entry instead of being silently ignored.
	NoParentWake bool `json:"no_parent_wake,omitempty" yaml:"no_parent_wake,omitempty"`
	// ParentWakeEvents overrides which child events wake the parent for THIS child
	// (`--parent-wake-events`), on top of `wakeup.child_events`; job.terminal is always
	// included. Same entry rule as NoParentWake.
	ParentWakeEvents []string `json:"parent_wake_events,omitempty" yaml:"parent_wake_events,omitempty"`
	// ParentWakeSync marks a submission the parent WAITED for (?wait=1 / body sync): it
	// already has the result, so no receipt is registered. Internal — the sync decision
	// belongs to the entry, which is the only layer that can see the query parameter.
	ParentWakeSync bool `json:"-" yaml:"-"`
	// decisions are the job.submit decision hook outcomes (AUTO-04b), recorded as
	// job.decision_hook events once the job exists. Internal, never on the wire.
	decisions []decisionRecord
	// Verify is the job's验证步骤 (SUP-01 B): an argv run AFTER the agent finishes
	// normally (exit 0), on the same machine, in the job's cwd/env — the check that
	// turns "the agent says it worked" into evidence. It is resolved at submit from
	// --verify or the project's `verify` default, so the Forward, request_json and
	// the persisted row all carry ONE decided value (an empty slice = no step, which
	// is what --no-verify leaves behind). The argv is executed verbatim, never through
	// a shell (write `bash -lc '…'` if you need one, exactly like an exec job), and
	// its exit status decides the job's when it fails.
	Verify []string `json:"verify,omitempty" yaml:"verify,omitempty"`
	// VerifyTimeoutSec bounds that step, independently of the job's own deadline
	// (0 = resolved at submit: the project's verify_timeout_sec, else 600s).
	VerifyTimeoutSec int `json:"verify_timeout_sec,omitempty" yaml:"verify_timeout_sec,omitempty"`
	// NoVerify turns the PROJECT's verify default off for this job (SUP-01 B).
	// It only means something when the project declares one; combined with an
	// explicit Verify it is a contradiction and the submit is rejected.
	NoVerify bool `json:"no_verify,omitempty" yaml:"no_verify,omitempty"`
	// Uploads are files that travel WITH this job (XFER-01 X2): each names a transfer
	// already staged in the server's transfer area and the path the EXECUTING machine
	// must place it at, relative to the job's cwd. They are materialized BEFORE the
	// agent starts; a failed upload fails the job (the agent never runs on a cwd the
	// caller did not describe). `job run --upload ./a.bin:tmp/in/a.bin` stages the
	// file and fills this in; the HTTP/MCP surfaces accept only staged transfer ids —
	// never a client-side path.
	Uploads []UploadSpec `json:"uploads,omitempty" yaml:"uploads,omitempty"`
	// Collect are globs matched against the job's cwd AFTER it ends (on failure too,
	// and after the verify step): every match is uploaded to the server and lands in
	// this job's artifacts as collected/<project-root-relative path>, so
	// `GET /v1/jobs/{id}/artifacts/collected/...` and the web preview serve it. A file
	// over the transfer's byte cap is skipped and listed rather than dropped silently.
	Collect []string `json:"collect,omitempty" yaml:"collect,omitempty"`
	// Skills are the working-method documents this job carries (JOB-10). Submit
	// resolves them from the four binding levels — server.skills, the agent's skills,
	// the project's skills and this request's own `--skill` — as a UNION (decision 2:
	// skills stack, unlike the retry policy's nearest-level override) and writes the
	// result back here, so request_json, the persisted row, the Forward and the
	// executing machine all carry ONE decided list and a rerun repeats it.
	Skills []string `json:"skills,omitempty" yaml:"skills,omitempty"`
	// NoSkills turns every binding off for this job (`--no-skills`, decision 2): an
	// empty result is a decision, not an omission.
	NoSkills bool `json:"no_skills,omitempty" yaml:"no_skills,omitempty"`
	// SkillsResolved marks Skills as FINAL: the SUBMITTING machine already resolved
	// the union, so the machine that runs the job must mount exactly this list and
	// never re-derive one from its own config (which may name a different library).
	// The worker dispatch path sets it; internal, so it stays off the wire, out of
	// request_json and out of a client-supplied body.
	SkillsResolved bool `json:"-" yaml:"-"`
	// MCP are the registry MCP servers this job is bound to (MCP-06): Submit resolves
	// the union of server.mcp, the agent's and project's lists and this request's own
	// `--mcp` names, and writes the final list back here (names only — never values).
	MCP []string `json:"mcp,omitempty" yaml:"mcp,omitempty"`
	// Secrets names the secrets (top-level `secrets`, allowed by projects.<p>.secrets)
	// the job receives in its environment (JOB-06②). Only the names are recorded; the
	// executing machine resolves the values and masks them in the job's logs.
	Secrets []string `json:"secrets,omitempty" yaml:"secrets,omitempty"`
	// NoMCP turns every registry binding off for this job (`--no-mcp`). gofer's own
	// MCP for the steward / leader jobs is not affected.
	NoMCP bool `json:"no_mcp,omitempty" yaml:"no_mcp,omitempty"`
	// MCPResolved marks MCP as FINAL and MCPSpecs as its declarations: set on a
	// dispatched job, whose executing machine has no registry of its own. Internal.
	MCPResolved bool                              `json:"-" yaml:"-"`
	MCPSpecs    map[string]config.MCPServerConfig `json:"-" yaml:"-"`
	// Deliver overrides the project's delivery mode for this worktree job (GIT-02):
	// none | merge | push | pr. DeliverDraft / DeliverBranch override the request's
	// draft flag and the pushed branch name.
	Deliver       string `json:"deliver,omitempty" yaml:"deliver,omitempty"`
	DeliverDraft  *bool  `json:"deliver_draft,omitempty" yaml:"deliver_draft,omitempty"`
	DeliverBranch string `json:"deliver_branch,omitempty" yaml:"deliver_branch,omitempty"`
	// Rules are the MANDATORY rules this job carries (JOB-06①, design §一.2). Submit
	// resolves them from the four binding levels — server.rules, the agent's rules, the
	// project's rules and this request's own `--rule` — as a UNION (like skills, unlike
	// the retry policy's nearest-level override), appends the project's `.gofer/RULES.md`
	// as `project:<key>`, writes the result back here, and injects the rendered section
	// into Prompt. So request_json, the persisted row, the Forward and the executing
	// machine all carry ONE decided set, and a rerun re-reads the current text.
	Rules []string `json:"rules,omitempty" yaml:"rules,omitempty"`
	// NoRules turns every binding off for this job (`--no-rules`): an empty result is a
	// decision, not an omission. Only a user caller may set it — a job credential
	// submitting a job cannot switch off the discipline that governs it (design 决策 4;
	// enforced at the HTTP boundary).
	NoRules bool `json:"no_rules,omitempty" yaml:"no_rules,omitempty"`
	// PrimeKeywords names the subsystems / languages / modules this task touches
	// (gofer-11tz): the tracker-prime the server injects matches them — together with
	// the job's title and the head of its prompt — against the memories' when.keywords,
	// keys, tags and summaries, so the material for this task is injected in full and
	// ranked first while everything else stays listed. Set by `--prime-keywords`, or by
	// GOFER_PRIME_KEYWORDS when the flag is absent; empty = the plain cwd-scoped prime.
	PrimeKeywords []string `json:"prime_keywords,omitempty" yaml:"prime_keywords,omitempty"`
	// RulesResolved marks the rules as FINAL and NOT to be resolved (or injected)
	// here: set by the worker dispatch re-entry and by a resume's continuation (whose
	// session already carries the rules the source job was given). It also gates the
	// prompt sections Submit appends (the acceptance criteria, 「交付约定」 and the job's
	// deadline line): a prompt the submitting side already composed is not touched again.
	// Internal — json / yaml "-" keeps it off the wire so no caller can skip the
	// injection or its size check by forging it.
	RulesResolved bool `json:"-" yaml:"-"`
	// RulesProjectPending (v35 worker dispatch re-entry): the hub already rendered the
	// LIBRARY rules into Prompt, and this machine (the worker) must add its OWN
	// checkout's `.gofer/RULES.md` and tracker prime to that same section. Set only by
	// the worker's dispatch mapping — json/yaml "-" keeps it off the wire so a caller
	// cannot make the server skip its own rule resolution.
	RulesProjectPending bool `json:"-" yaml:"-"`
	// RulesBase are the hub-resolved library refs already present in Prompt and
	// RulesMaxBytes the hub's total cap (server.rules_max_bytes, 0 = use this
	// machine's config), both carried on the dispatch beside RulesProjectPending so the
	// worker can record the full injected list and enforce the same cap.
	RulesBase     []RuleRef `json:"-" yaml:"-"`
	RulesMaxBytes int       `json:"-" yaml:"-"`
	// ruleRefs / ruleBytes / rulesSkipped are the resolver's own report, kept off the
	// wire and out of request_json (the names in Rules and the injected Prompt are the
	// persisted decision): they are what makes the job row's `rules: [{name,sha256}]`,
	// the job.rules_injected event and the job.rules_skipped event exact rather than
	// re-derived from a config that may have moved on.
	ruleRefs     []RuleRef
	ruleBytes    int
	rulesSkipped string
	// LeaderOfPlan marks this job as the LEADER of that plan (MCP-05 阶段 B): the leader
	// round sets it, and it is what makes the job's @-comments dispatchable, keeps its
	// own terminal state from waking another leader, and bars it from accepting or
	// rejecting a delivery. Internal and server-set — json/yaml "-" keeps it off the
	// wire and out of request_json, exactly like ReviewFixed/WorkflowID, so no caller
	// can promote itself to leader.
	LeaderOfPlan string `json:"-" yaml:"-"`
	// Steward marks this job as the W2b STEWARD's resident session: it gets the steward
	// credential kind (a narrow, default-deny route allowlist) and the gofer MCP injected
	// into its ACP session. Internal and server-set — json/yaml "-" keeps it off the wire
	// and out of request_json, so no caller can promote a job to steward; the durable
	// marker is jobstore's steward_jobs row (read back when a session is recovered).
	Steward bool `json:"-" yaml:"-"`
	// MailResident marks this job as the gofer mailbox's resident 收件会话
	// (mail.agents.<name>, design 2026-10-22 mail-agent-address「D4」): the gofer MCP is
	// injected into its ACP session and the gate auto-allows gofer_session_mail_reply.
	// Internal and server-set — json/yaml "-" keeps it off the wire and out of
	// request_json, so no caller can promote a job to a resident mailbox session.
	MailResident bool `json:"-" yaml:"-"`
	// JobToken is the job-scoped credential (SEC-01) the executing process injects as
	// GOFER_JOB_TOKEN. It is server-set on both paths and never a client input:
	//   - a hub-local job is minted one by Submit itself (issueJobToken);
	//   - a dispatched job receives the hub's token on the dispatch frame, and the
	//     worker's Submit injects that one (CredentialExternal below).
	// json/yaml "-" keeps it off the wire (the dispatch frame has its own field) and,
	// critically, OUT of request_json: the credential must never be persisted or
	// echoed back by `job show --request`.
	JobToken string `json:"-" yaml:"-"`
	// CredentialExternal marks a Submit that is RE-ENTERING from another machine — the
	// worker's dispatch handler. The credential was minted by the HUB and arrived in
	// JobToken above, so this process must not mint one of its own: it has no authority
	// over a job id that lives in someone else's store, and a second credential for the
	// same job would be one nobody can revoke. Empty JobToken + this flag is the
	// pre-v11 worker case: the job simply runs without a credential.
	CredentialExternal bool `json:"-" yaml:"-"`
	// CredentialJobID is the id of the job the credential in JobToken belongs to: the HUB's
	// job id on a worker re-entry, where this process's own job has a different (local) id.
	// The job's GOFER_JOB_ID, and with it the gofer MCP's job id, must be that id — a job
	// credential only reaches its OWN job, so naming the local id gets every own-job request
	// (gofer_ask, comments, wakeups) refused. Empty = this machine's own job id. Never on
	// the wire of a submit: set by the worker's dispatch handler only.
	CredentialJobID string `json:"-" yaml:"-"`
	// ExclusiveDir overrides the same-directory lock rule for this job (JOB-11): nil
	// (the default) applies the rule — a WRITABLE agent job (cli/acp, not read-only,
	// not interactive) takes the exclusive lock of its working directory, while exec
	// and read-only jobs share it. `--exclusive-dir` forces the lock (an exec job
	// included), `--shared-dir` gives it up. Submit resolves it ONCE and persists the
	// decided value (request_json + jobs.dir_exclusive), so a reload cannot change
	// what an already-submitted job does — and a remote executor applies the hub's
	// decision instead of re-deriving one from its own config.
	ExclusiveDir *bool `json:"exclusive_dir,omitempty" yaml:"exclusive_dir,omitempty"`
	// KeepDirLock keeps the same-directory lock of a persistent session (--session) for
	// the whole session. false (the default) lets the session give the lock back while
	// it waits for input and take it again before the next turn starts (R8).
	KeepDirLock bool `json:"keep_dir_lock,omitempty" yaml:"keep_dir_lock,omitempty"`
	// StallTimeoutSec is the AUTO-05 output-stall window in seconds for THIS job: a
	// non-interactive job that produces no stdout/stderr (and no acp update) for that
	// long is killed and failed as stalled. nil = resolve the default (agent override
	// > server.stall_timeout_sec > 900s for an agent job, 0 = OFF for an exec job —
	// builds and test suites are silent for long stretches by nature). 0 = explicitly
	// off. `job run --stall-timeout <sec>` sets it; an interactive job is never
	// watched. Resolved at submit and carried to the execution machine, which applies
	// the decision instead of re-deriving one from its own config.
	StallTimeoutSec *int `json:"stall_timeout_sec,omitempty" yaml:"stall_timeout_sec,omitempty"`
	// LockWaitSec overrides the server's directory-lock wait cap for this job.
	// nil inherits the server value; 0 waits until unlocked or cancelled.
	LockWaitSec *int `json:"lock_wait_sec,omitempty" yaml:"lock_wait_sec,omitempty"`
	// DEPRECATED(v0.83): remove in v0.86. This field remains for the existing
	// server-to-worker dispatch wire until that wire is renamed; new callers use
	// lock_wait_sec. The submit path rejects conflicting values.
	// DirWaitMaxSec is how long THIS job may queue for the same-directory lock before
	// it is failed, in seconds (JOB-11, F12 fix): nil = resolve (server.dir_lock_max_wait_sec
	// > 3600s), 0 = wait until the lock is free or the job is cancelled. Resolved at
	// submit and carried to the execution machine, which applies the decision instead
	// of re-deriving one from its own config — the same rule as ExclusiveDir and
	// StallTimeoutSec above.
	DirWaitMaxSec *int `json:"dir_wait_max_sec,omitempty" yaml:"dir_wait_max_sec,omitempty"`
	Cols          int  `json:"cols,omitempty" yaml:"cols,omitempty"`
	Rows          int  `json:"rows,omitempty" yaml:"rows,omitempty"`
	// InitialInput is text the pty runner types into an INTERACTIVE job's stdin
	// once its terminal has settled (session relay §9.1 B: the first message of a
	// `--resume` takeover). Internal: json/yaml "-" keeps it off the wire and out
	// of request_json (it is one-shot text, not a reusable request property); the
	// worker path carries it in wsproto.Dispatch.InitialInput instead. Renaming a
	// request property would be the caller's fault, so the value is never rendered
	// into argv — it goes to the child as terminal INPUT.
	InitialInput string `json:"-" yaml:"-"`
	// InitialInputQuietMs is the quiet window that decides when that text is
	// written (see runner.Request.InitialInputQuietMs). Internal for the same
	// reason; a dispatched worker receives the hub's resolved value.
	InitialInputQuietMs int `json:"-" yaml:"-"`
	// Stdin is text piped to a NON-interactive job's standard input (the relay's
	// deliver_command with deliver_stdin: the reply text, kept out of argv). Internal
	// like InitialInput: never on the wire or in request_json; a dispatched worker gets
	// it in wsproto.Dispatch.Stdin (protocol v18).
	Stdin string `json:"-" yaml:"-"`
	// RecordPty requests asciinema recording for this interactive pty session.
	// It is a per-job opt-in layered under the serve-wide storage.cast.enabled
	// capability; false means "track session metadata only, do not write pty.cast".
	RecordPty bool `json:"record_pty,omitempty" yaml:"record_pty,omitempty"`
	// Role is an OPTIONAL E35 role-preset reference (design §8.5). When set, submit
	// resolves it from cfg.Roles to fill empty Agent/SystemPrompt/ProjectKey/Tags
	// (explicit request fields win). An unknown role is rejected (ErrUnknownRole).
	Role string `json:"role,omitempty" yaml:"role,omitempty"`
	// SystemPrompt is the resident system prompt injected via the agent's
	// SystemInject template (E35). Set directly, or filled from the role preset; on
	// submit it is rendered into argv (e.g. claude --append-system-prompt). It is
	// persisted in request_json so resume can re-apply it (review #5).
	SystemPrompt string `json:"system_prompt,omitempty" yaml:"system_prompt,omitempty"`
	// Env is OPTIONAL per-job env layered onto the agent process env: it sits ON TOP
	// of the agent-config env (AgentConfig.Env) but UNDER the gofer-owned job
	// metadata (GOFER_JOB_ID/CWD/RESULT_DIR), so a job can pass extra vars to its
	// agent process (local runner; see Submit). A role preset (RoleConfig.Env) fills
	// it as a DEFAULT — an explicit per-job key wins (resolveRole). The main use is
	// `--role supervisor` injecting GOFER_AGENT_ROLE=supervisor for the MCP
	// self-register (P3). 勿放 secret：本字段随 request_json 落库（SR403/SR805），secret
	// 应改走 agent.env / K8s secret 注入（不入 request_json）。
	Env map[string]string `json:"env,omitempty" yaml:"env,omitempty"`
	// EnvDenyExtra is an internal execution policy extension. It is never caller
	// supplied or persisted; internal bridge jobs use it to remove nested-agent
	// detection variables from the child environment.
	EnvDenyExtra []string `json:"-" yaml:"-"`
	// EnvFiles declares non-sensitive dotenv file paths whose loaded values are
	// injected only into the execution env. The file list itself may be persisted
	// in request_json; loaded values must never be written back to Env/request_json.
	EnvFiles []string `json:"env_files,omitempty" yaml:"env_files,omitempty"`
	// WorkerID selects which registered worker a runner=worker job dispatches to
	// (ws-worker §8). When set it must be a known server.workers entry (explicit
	// routing wins); ignored for local/peer-http runners. When empty for a worker
	// runner, WorkerLabels (if any) drives auto-selection (D3), else the runner's
	// configured default worker is used (D4 fallback).
	WorkerID string `json:"worker_id,omitempty" yaml:"worker_id,omitempty"`
	// WorkerLabels auto-selects a worker by labels when runner=worker and WorkerID
	// is empty (D3): a candidate worker must advertise ALL these labels. Ignored
	// when WorkerID is set (explicit routing wins).
	WorkerLabels []string `json:"worker_labels,omitempty" yaml:"worker_labels,omitempty"`
	// Sync requests synchronous submit: the HTTP handler blocks until the job is
	// terminal (capped server-side) and returns the final JobResult. Can also be
	// set via ?wait=1. WaitTimeoutSec overrides the default wait cap (clamped).
	Sync           bool `json:"sync,omitempty" yaml:"sync,omitempty"`
	WaitTimeoutSec int  `json:"wait_timeout_sec,omitempty" yaml:"wait_timeout_sec,omitempty"`
	// CallerID is the authenticated submitter id (C2). It is set server-side by
	// the HTTP layer from the auth context (any client-supplied value is
	// overwritten); it is not part of the client-facing contract. yaml:"-" keeps
	// md frontmatter from forging the caller id (design §9).
	CallerID string `json:"caller_id,omitempty" yaml:"-"`
	// OriginCaller is the CEILING OWNER of the job this request creates: the user-class
	// caller whose `server.callers[].ceiling` bounds it (design 2026-10-18). The entry
	// layer stamps it — the caller itself for a user request, the source job's owner for
	// a job-credential request — and every derived path inherits it from its source, so
	// an indirectly started job is bounded like the request that caused it. It rides
	// request_json (a retry, a hold approval or an update-pause release therefore replays
	// it) but is NEVER reached by an agent: it is not in the prompt, and MCP / standalone
	// host paths carry no ceiling. Empty = a system job (see SystemJob).
	OriginCaller string `json:"origin_caller,omitempty" yaml:"-"`
	// ScheduleID / ScheduleTrigger name the schedule that started this job and how
	// (jobstore.ScheduleTrigger*). Server-set by the schedule dispatcher only, never
	// persisted in request_json (the job row's own columns carry them), so a retry or a
	// replayed request never counts toward a schedule's health.
	ScheduleID      string `json:"-" yaml:"-"`
	ScheduleTrigger string `json:"-" yaml:"-"`
	// ScheduleContext is the run's schedule context (run number, previous run), set by the
	// schedule dispatcher for a schedule with context on; Submit renders it into the start of
	// an agent job's prompt. Never in request_json or on the wire; a held run carries it in
	// its hold record, so approval renders the same section.
	ScheduleContext *ScheduleContext `json:"-" yaml:"-"`
	// ExtraCeilingOwners are ADDITIONAL ceiling owners a derived request must also satisfy
	// (design decision 8): a plan item dispatched by one caller for a todo AUTHORED by
	// another carries the author here, so both bounds apply. Server-set, never from a body;
	// it is not part of the prompt. The empty value means "one owner only".
	ExtraCeilingOwners []string `json:"extra_ceiling_owners,omitempty" yaml:"-"`
	// SystemJob marks a job gofer starts for ITSELF (see SystemJobUpgrade / SystemJobCleanup):
	// it has no calling user, so it carries no ceiling owner and is admitted without a
	// ceiling check. Server-set only (json/"-"), and admission refuses an unknown kind or a
	// registered one that also carries an owner.
	SystemJob string `json:"-" yaml:"-"`
	// InternalExec marks the exec part of this job as gofer's OWN command rather than the
	// caller's choice (see InternalExec* kinds in ceiling.go): the job still carries its
	// ceiling owner and is judged on project, runner and worker, but the owner's exec
	// dimension (allow_exec, cmd / argv / verify) and the exec carrier's agent entry do not
	// apply. Server-set only (json/"-"), so a request body, a markdown file and a replayed
	// request_json can never carry it; admission refuses an unknown kind.
	InternalExec string `json:"-" yaml:"-"`
	// SourceSessionID is the authenticated terminal session that submitted this job.
	// It is distinct from SessionID, which selects the agent's own resumable session.
	SourceSessionID string `json:"source_session_id,omitempty" yaml:"source_session_id,omitempty"`
	// Notify (gofer-3db4, `job run --notify`, `plan create --notify`, HTTP/MCP `notify`)
	// asks gofer to TELL the submitting session when this job ends, through the session
	// messenger (sessionrelay.SendMessage) instead of waiting for that session's hook to
	// notice. It is off by default on purpose: every notice starts one messenger process,
	// so it is paid for only where a caller asked for it. The target is NotifySession when
	// set, else SourceSessionID; with neither, Submit refuses (gofer cannot guess whom to
	// tell). Recorded in request_json, inherited by a continuation.
	Notify bool `json:"notify,omitempty" yaml:"notify,omitempty"`
	// NotifySession names the session to notify (`job run --notify-session <sid>`, HTTP/MCP
	// `notify_session`). It IMPLIES Notify and is the way to notify a session that is not
	// the job's trusted source: the CLI's env-detected session, a supervisor whose terminal
	// is on another machine, or a continuation (whose source link is dropped).
	NotifySession string `json:"notify_session,omitempty" yaml:"notify_session,omitempty"`
	// UpdateExempt marks gofer's own short control-plane work — a session-relay
	// delivery / injection, a session messenger — which must keep running while an
	// update waits for the server to go idle. Parking it would lose exactly what the
	// pause protects (a web reply that never lands, gofer-3db4's job-ended notice),
	// and the job is too short to stand in the way of the restart the update wants.
	// Human work still parks. Server-set, never on the wire (json/yaml "-"), like
	// NotifyDegradable.
	UpdateExempt bool `json:"-" yaml:"-"`
	// NotifyDegradable marks an end-notification that gofer itself asked for on somebody
	// else's behalf: a scheduled run, a plan dispatch, a workflow step, a wakeup / auto-
	// resume / rerun continuation. For such a submit an unusable target (an unknown
	// session, one owned by another caller, or none at all) DROPS the notification —
	// recorded as a job.notify_dropped event — and the work is submitted anyway;
	// refusing it would lose a job nobody was asked about because a notice could not be
	// addressed. A caller naming the flag itself (CLI `job run`, POST /v1/jobs, the MCP
	// submit tool) is NOT degradable: their mistake is reported as a 400. Server-set,
	// never on the wire (json/yaml "-"), like ReviewFixed / SkillsResolved.
	NotifyDegradable bool `json:"-" yaml:"-"`
	// RequestID is the optional client-supplied idempotency key (C5, e.g. a
	// UUID). When set, re-submitting the same RequestID returns the existing job
	// instead of creating a new one (deduped by the jobs.request_id unique index).
	RequestID string `json:"request_id,omitempty" yaml:"request_id,omitempty"`
	// PlanID is the client-settable grouping key (plan-orchestration P1). Unlike
	// WorkflowID/StepIndex, it is not engine-private: clients may attach a job to a
	// plan at submit time via JSON, YAML, CLI, or future MCP inputs.
	PlanID string `json:"plan_id,omitempty" yaml:"plan_id,omitempty"`
	// TodoID is the client-settable checklist key (SUP-01 C): the plan todo this job
	// is run for. Submit resolves the plan FROM the todo when PlanID is empty (and
	// refuses a contradiction), marks the todo `doing`, and the terminal hooks write
	// the outcome back into its note. Empty == not attached to a checklist item.
	TodoID    string `json:"todo_id,omitempty" yaml:"todo_id,omitempty"`
	IssueID   string `json:"issue_id,omitempty" yaml:"issue_id,omitempty"`
	TrackerID string `json:"tracker_id,omitempty" yaml:"tracker_id,omitempty"`
	// TodoForeign marks a todo that belongs to the FORWARDING hub rather than this
	// process's store (set only by the worker's dispatch re-entry): plan todos are
	// hub-managed, so this side displays the id and links nothing — the hub applies
	// the outcome to its own row.
	TodoForeign bool `json:"-" yaml:"-"`
	// SourceJobID is the lineage key set ONLY by ResumeJob / RebuildJob (P5): it points
	// the new job back to its SOURCE job id. Like ResumeSourceAgent (model.go:163) it is
	// json/yaml "-": it is NEVER written from a client body (c.BindJSON can't set it) nor
	// from md frontmatter, and it does NOT round-trip through request_json. UNLIKE
	// ResumeSourceAgent (whose "-" is a SECURITY requirement — it exempts allow_exec),
	// here "-" is chosen to ELIMINATE the forge surface: the URL /jobs/{id}/rebuild
	// already carries the authoritative source id, so the server stamps it internally
	// (submit copies it into the JobResult → jobs.source_job_id via a plain Go assignment,
	// which the json tag does not affect). Empty == not derived.
	SourceJobID string `json:"-" yaml:"-"`
	// Tags are free-form labels for the job (E5). They are persisted (jobs.tags_json)
	// and queryable via ?tag= (exact element match). Unlike WorkerLabels (routing,
	// not stored), Tags are索引/检索维度。
	Tags []string `json:"tags,omitempty" yaml:"tags,omitempty"`
	// Retry is the OPTIONAL per-job retry policy (E24 unified retry, P1, design
	// §6.2). nil == no retry (the v1 default,向后兼容). When set on a non-workflow
	// job, finish re-runs the job on a retryable failure (attempt+1, same request_json)
	// up to RetryPolicy.MaxAttempts, with backoff per the policy. It shares the SAME
	// RetryPolicy / backoffFor / retryableExit as the step-level retry (one semantics,
	// roadmap横切). P1 uses an in-process delay (time.AfterFunc): a process restart
	// loses a pending job-level retry — the可靠版 (sweeper-driven next_retry_at) is
	// left for后续; the reliable path today is a single-step workflow + step retry.
	Retry *RetryPolicy `json:"retry,omitempty" yaml:"retry,omitempty"`
	// WorkflowID / StepIndex are INTERNAL fields set ONLY by the workflow engine
	// (SubmitWorkflow / advanceWorkflow) when starting a step-job; they bind the job
	// to its workflow + 1-based step. json/yaml tag "-" keeps clients (HTTP body / md
	// frontmatter) from forging them — a plain POST /v1/jobs never sets a workflow.
	WorkflowID string `json:"-" yaml:"-"`
	StepIndex  int    `json:"-" yaml:"-"`
	// Attempt is the 1-based retry attempt of a step-job (P1, design §5.3). It is
	// set by the workflow engine (stepToRequest) and persisted to jobs.attempt so a
	// retried step's distinct runs are distinguishable. A non-workflow job (or a v1
	// step) leaves it 0; the persist path COALESCEs that to 1. json/yaml "-" keeps
	// clients from forging it.
	Attempt int `json:"-" yaml:"-"`
	// FanIndex is the 1-based parallel index of a fan-out step-job (P2, design §5.3):
	// a FanOut>1 step starts N jobs sharing (step_index, attempt), distinguished by
	// FanIndex=1..N. Set ONLY by the workflow engine (stepToRequest); a non-fan-out
	// job (single-job path, v1/P1) leaves it 0. Persisted to jobs.fan_index and forms
	// the f<fanIndex> segment of the deterministic request_id. json/yaml "-" keeps
	// clients from forging it.
	FanIndex int `json:"-" yaml:"-"`
	// SessionID, when non-empty, is the底层 agent CLI 会话标识 to bind this job to
	// (session-capture, resume path P2): it wins over auto-injection (the job uses
	// this exact id instead of generating a new uuid) and suppresses capture. It is
	// persisted onto the JobResult so the session链 round-trips. Empty == let submit
	// inject (claude) or capture (codex) decide.
	SessionID string `json:"session_id,omitempty" yaml:"session_id,omitempty"`
	// Channel is the submission CHANNEL — which interface the job was submitted
	// through: "cli" / "web" / "mcp" / "im" (future). Client-declared (CLI stamps
	// "cli", the web console "web", the MCP server "mcp"); informational provenance,
	// not an auth identity (that is CallerID). yaml tag so an md+yaml task file may
	// set it too. Empty for legacy / raw-API submits.
	Channel string `json:"channel,omitempty" yaml:"channel,omitempty"`
	// Client is the ORIGINATING client of the submission: the CLI stamps its
	// os.Hostname(); for an HTTP submit with no client given, the server stamps the
	// remote IP. Together with Channel and CallerID it answers "who/where submitted
	// this". Informational (forgeable) — not used for access control.
	Client string `json:"client,omitempty" yaml:"client,omitempty"`
	// ResumeSourceAgent is an INTERNAL marker set ONLY by ResumeJob (session-capture
	// P2, 2026-06-26 decision). A resume mechanically carries Agent="exec" (the
	// resume argv runs as the built-in exec carrier), but its REAL identity for
	// access control is the SOURCE agent whose session is being续接. When set,
	// validate gates BOTH the allowed_agents check and the exec security gate on
	// THIS source agent instead of the "exec" carrier: resume only re-runs the
	// source agent's CLI in a constrained, templated form (argv = [agent.Command] +
	// SessionResume + prompt), so it must NOT demand the broad allow_exec that an
	// arbitrary exec job would. json/yaml "-": this exemption is a property of the
	// `resume` entrypoint, NOT of the persisted job — it is never written to
	// request_json and clients cannot forge it via the public submit API (a forged
	// value would otherwise bypass allow_exec to run arbitrary exec). A `job rerun`
	// of a resume job replays the stored exec request through the public path and is
	// therefore (correctly) gated as a plain exec job — re-resume via the `resume`
	// command instead.
	ResumeSourceAgent string `json:"-" yaml:"-"`
	// ResumedFrom is the CONTINUATION marker: the source job id whose agent session
	// this job continues, stamped by ResumeJob and by nobody else (an empty value
	// means a plain job). Together with SessionID it is what makes an acp-agent
	// runner LOAD the source session (submit.resumeLoadSessionID) instead of opening
	// a fresh one (ACP-01 S2).
	//
	// It IS a wire field (json/yaml round-trip, and it rides a peer/worker forward):
	// the one thing it can do is ask an agent to session/load ITS OWN session id,
	// which an agent that does not know that session refuses on its own — so it is
	// not an access-control marker, unlike ResumeSourceAgent / ReviewFixed /
	// TodoForeign below, which stay json:"-". It also makes `job rerun` of a
	// continuation re-continue the same session (decided 2026-09-18, SUP-02 R1).
	ResumedFrom string `json:"resumed_from,omitempty" yaml:"resumed_from,omitempty"`
	// WorktreeFrom: id of the worktree job this continuation / takeover / retry
	// carries on (set by server entry points only, never from a client body); it
	// runs in and owns that job's worktree or is refused (gofer-fi7f).
	WorktreeFrom      string `json:"-" yaml:"-"`
	AutoResumeAttempt int    `json:"-" yaml:"-"`
	// CheckResumeCount is how many delivery-check resumes the chain this job belongs to
	// has used, including the one that created it (stamped by the check resume only).
	CheckResumeCount int `json:"-" yaml:"-"`
	// BaselineSHA is the commit this job's OWN changes are measured from: the base of
	// its commit list (the plan item's done line), of the diff a reviewer sees and of the
	// scope check, replacing the commit captured at start (or, for a worktree job, the
	// worktree's base). A todo continuation sets it to the point where the previous item
	// ended, so a session that carries on in the same worktree is not credited with the
	// previous item's commits. It is NOT the branch base: WorktreeBaseSHA (merge,
	// cleanup, status) is left alone. Empty = measure from the start as before.
	BaselineSHA string `json:"baseline_sha,omitempty" yaml:"baseline_sha,omitempty"`
	// FallbackAgents is the per-JOB candidate list (SUP-01 P3, `job run --fallback`):
	// it wins over the project's agent_fallbacks and over the agent's own
	// fallback_agents. Submit resolves the effective list from it and persists the
	// RESULT (jobs.fallback_json), so a config change while the job runs cannot make
	// the chain drift.
	FallbackAgents []string `json:"fallback_agents,omitempty" yaml:"fallback_agents,omitempty"`
	// NoFallback turns the transfer off for THIS job whatever the config says
	// (SUP-01 P3, `job run --no-fallback`).
	NoFallback bool `json:"no_fallback,omitempty" yaml:"no_fallback,omitempty"`
	// FellBackFrom is the INTERNAL marker of a transfer (SUP-01 P3): the id of the
	// job this one took over from. json/yaml "-" like ResumedFrom — a client cannot
	// claim lineage, and it does not round-trip through request_json.
	FellBackFrom string `json:"-" yaml:"-"`
	// Fallback is the transfer plan this job INHERITS (SUP-01 P3): the candidate list
	// resolved for the chain's root plus how many links are already used, carried
	// verbatim so the whole chain follows ONE frozen plan. Internal (json:"-"); a
	// plain submit has it resolved by Submit from the config.
	Fallback *FallbackState `json:"-" yaml:"-"`
	// RequestedAgent is the agent the CALLER asked for, kept when pre-dispatch
	// substituted a degraded one (SUP-01 P3). Internal: the server stamps it from the
	// request it received, so a client body cannot claim one.
	RequestedAgent string `json:"-" yaml:"-"`
}

// MessengerMeta describes the user-visible part of a session messenger job.
// Channel is "resident" for the v14 worker dispatch path and "one-shot" for
// the exec fallback.
type MessengerMeta struct {
	TargetSession string `json:"target_session,omitempty"`
	Message       string `json:"message,omitempty"`
	Channel       string `json:"channel,omitempty"`
}

// FallbackState is a job's resolved failover plan (SUP-01 P3), persisted as
// jobs.fallback_json at submit time: the ordered candidate agents and how many links
// of the chain are already used. The NEXT candidate is Candidates[Depth]; a Depth of
// len(Candidates) means the chain is exhausted and the failure is simply terminal.
type FallbackState struct {
	Candidates []string `json:"candidates,omitempty"`
	Depth      int      `json:"depth,omitempty"`
}

// next returns the agent that should take the job over, or "" when the chain is
// exhausted (or no candidate was resolved at all).
func (f *FallbackState) next() string {
	if f == nil || f.Depth < 0 || f.Depth >= len(f.Candidates) {
		return ""
	}
	return f.Candidates[f.Depth]
}

// Failure classes (SUP-01 P3). Every FAILED job is classified from the same pattern
// match that decides continuation/transfer, INDEPENDENTLY of whether either is
// enabled — health must reflect the provider, not the job's policy.
const (
	// FailureClassTransient marks a provider-side error (see the agent's
	// transient_error_patterns): a retry in a fresh process may well succeed.
	FailureClassTransient = "transient"
	// FailureClassOther marks every other failure — a real bug, a bad command, a
	// verify step that did not pass. Another agent would not fix it.
	FailureClassOther = "other"
	// FailureClassBudget marks a job the budget meter killed for crossing its max_tokens /
	// max_cost_usd / max_turns (N2 §B). It is neither transient (a retry would burn the
	// same budget again) nor "other" bug: no auto-resume, no failover, no health penalty
	// for the provider.
	FailureClassBudget = "budget"
	// FailureClassCallerDisabled marks a job that was refused because the caller owning it
	// was DISABLED (配置入库 P1): the work never ran. Nothing takes it over — a retry would be
	// refused by admission again, and another agent would not change whose caller it is.
	FailureClassCallerDisabled = "caller-disabled"
)

// JobResult is the persisted/queryable job state (plan §6.2).
type JobResult struct {
	ID          string         `json:"id"`
	ProjectKey  string         `json:"project_key"`
	Agent       string         `json:"agent"`
	ResumeAgent string         `json:"resume_agent,omitempty"`
	Runner      string         `json:"runner"`
	Messenger   *MessengerMeta `json:"messenger,omitempty"`
	Interactive bool           `json:"interactive,omitempty"`
	// Model mirrors JobRequest.Model (N1 §B): the model this job asked for; empty = the
	// agent's own default. Derived from request_json, so it needs no column.
	Model string `json:"model,omitempty"`
	// FromSession mirrors JobRequest.FromSession (gofer-f4z8): the earlier session this
	// job's NEW session inherited its context from. Derived from request_json.
	FromSession string `json:"from_session,omitempty"`
	// TurnCount is how many turns the job's transcript has (gofer-mmh0). Filled only
	// by the single-job detail response (GET /v1/jobs/{id}); 0 / absent elsewhere.
	TurnCount int `json:"turn_count,omitempty"`
	// Acceptance mirrors JobRequest.Acceptance: the criteria the review checks the
	// report against. Derived from request_json, so it needs no column.
	Acceptance string `json:"acceptance,omitempty"`
	// CheckPrompt mirrors JobRequest.CheckPrompt and is recovered from request_json.
	CheckPrompt string `json:"check_prompt,omitempty"`
	// CheckPromptSource mirrors JobRequest.CheckPromptSource.
	CheckPromptSource string `json:"check_prompt_source,omitempty"`
	// Scope mirrors JobRequest.Scope: the declared change scope the review checks the
	// diff's files against. Derived from request_json.
	Scope []string `json:"scope,omitempty"`
	// KnowledgeCapture mirrors JobRequest.KnowledgeCapture: the report's 「## 可复用经验」
	// items become memory candidates. Derived from request_json.
	KnowledgeCapture bool `json:"knowledge_capture,omitempty"`
	// Budget mirrors JobRequest.Budget (N2 §B): the decided ceiling the job runs under;
	// what it has spent is in Usage (tokens / cost / turns). nil = unlimited.
	Budget *Budget `json:"budget,omitempty"`
	// ReadDirs mirrors JobRequest.ReadDirs: the additional directories made available
	// to the agent for reading. It is derived from request_json and needs no column.
	ReadDirs []string `json:"read_dirs,omitempty"`
	// AllowDetach mirrors JobRequest.AllowDetach: the job's processes may outlive it.
	// Derived from request_json and needs no column.
	AllowDetach bool `json:"allow_detach,omitempty"`
	// ReadOnly mirrors JobRequest.ReadOnly and is persisted to jobs.read_only (bd
	// h-aii-0ql3): whether THIS job ran under a read-only sandbox, inheritable by a
	// resume and visible in `job show` / the web console after the fact.
	ReadOnly bool `json:"read_only,omitempty"`
	// Hold is the hold-for-approval state (gofer-9b1b): set on a job submitted with
	// --hold — the reason, the deadline, who submitted it and, once decided, the
	// decision. nil for a job that was never held. Stored in jobs.hold_json.
	Hold *HoldState `json:"hold,omitempty"`
	// holdSecret is the server-only half of the hold record (the approval digest and
	// the internal request markers the approval re-entry restores). It is persisted
	// with Hold but never serialised to an API caller.
	holdSecret *holdSecret
	// RequireReview / ReviewedBy / ReviewedAt / ReviewNote are the人工验收 (GATE-01
	// S3) audit fields. RequireReview mirrors JobRequest.Review (resolved: --review or
	// the project's require_review) and stays true after a review, so a finished job
	// still answers "was this delivery gated on a human?". ReviewedBy/At/Note record
	// the DECISION (who accepted/rejected, when, why) and are empty until one is made;
	// ReviewedBy is the caller id ("anonymous" for an empty/allow_empty_token caller,
	// "mcp:<agent>" for the MCP tool). Persisted to jobs.require_review/reviewed_by/
	// reviewed_at/review_note.
	RequireReview bool   `json:"require_review,omitempty"`
	ReviewedBy    string `json:"reviewed_by,omitempty"`
	ReviewedAt    int64  `json:"reviewed_at,omitempty"`
	ReviewNote    string `json:"review_note,omitempty"`
	// DirExclusive is the job's RESOLVED same-directory lock policy (JOB-11),
	// persisted to jobs.dir_exclusive: true means this job holds (or would hold) the
	// exclusive lock of its working directory, so no other exclusive job runs in that
	// directory, an ancestor or a descendant of it at the same time. It explains why
	// a job waited, and after the fact it answers "was this run allowed to share the
	// tree?" for a finished row.
	DirExclusive bool     `json:"dir_exclusive,omitempty"`
	LockPaths    []string `json:"lock_paths,omitempty"`
	// LockSource mirrors JobRequest.LockSource: "scope" = LockPaths were derived from the
	// declared scope (gofer-341t); empty = declared with --lock, or the cwd lock.
	LockSource    string   `json:"lock_source,omitempty"`
	HeldLockPaths []string `json:"held_lock_paths,omitempty"`
	// WaitingOnJob is the job currently HOLDING the directory lock this one waits
	// for (JOB-11): set only while Status is StatusWaitingDir and cleared the moment
	// the lock is taken. It is live-only state (no column): a job that is not waiting
	// has no holder to report, and the terminal row must not keep claiming one.
	WaitingOnJob string `json:"waiting_on_job,omitempty"`
	// TimeoutSec is the EFFECTIVE job deadline in seconds AFTER the configured
	// ceiling clamp (bd h-aii-s9ck), persisted to jobs.timeout_sec so a post-mortem
	// answers "why did my 2h request die at 1h?" without replaying config history.
	// 0 = no deadline (an interactive session submitted without an explicit timeout).
	TimeoutSec int `json:"timeout_sec,omitempty"`
	// Session metadata is persisted together as session_state_json. The job status
	// remains the authoritative lifecycle state.
	Session bool `json:"session,omitempty"`
	// Hosted marks a persistent session with no idle timeout and no maximum length
	// (JobRequest.Hosted): it ends only when someone ends it, the agent exits or it
	// fails. Persisted in session_state_json, so job show and the web can say it.
	Hosted               bool   `json:"hosted,omitempty"`
	TurnNo               int    `json:"turn_no,omitempty"`
	IdleTimeoutSec       int    `json:"idle_timeout_sec,omitempty"`
	MaxSessionSec        int    `json:"max_session_sec,omitempty"`
	IdleDeadlineAt       int64  `json:"idle_deadline_at,omitempty"`
	MaxSessionDeadlineAt int64  `json:"max_session_deadline_at,omitempty"`
	SessionEndReason     string `json:"session_end_reason,omitempty"`
	SessionEnding        bool   `json:"session_ending,omitempty"`
	// SessionImages is whether the session's ACP agent advertised
	// promptCapabilities.image. Persisted in session_state_json; re-learned from the
	// agent's initialize on every (re)start of the session process, and for a worker
	// session reported by the worker (protocol v25 — an older worker never reports it,
	// so it stays false and callers use file delivery).
	SessionImages bool `json:"session_images,omitempty"`
	// SessionLoadable is whether the session's ACP agent advertised agentCapabilities.loadSession,
	// learned from initialize on the process that runs the session. Kept in memory only: a
	// worker reads it from its own live session to decide whether an upgrade must wait for it.
	SessionLoadable bool `json:"-"`
	// RequestedTimeoutSec is the timeout_sec the caller actually asked for (0 =
	// unset, the server default applies). It differs from TimeoutSec only when the
	// ceiling truncated it.
	RequestedTimeoutSec int `json:"requested_timeout_sec,omitempty"`
	// TimeoutClamped reports that the REQUEST was truncated to the ceiling, i.e. the
	// job will be killed earlier than asked. It exists so the clamp is never silent:
	// the CLI warns on submit, and an API/Web caller can see why. A server-side
	// default that merely happens to exceed the ceiling is not a clamp (nothing was
	// requested), so it stays false.
	TimeoutClamped bool `json:"timeout_clamped,omitempty"`
	// TimeoutLimitSource says which ceiling bound this job's deadline — "project"
	// (projects.<key>.max_timeout_sec) or "server" (server.max_job_timeout_sec, default
	// included) — and TimeoutLimitKey names that config key. Set whenever the job has a
	// deadline, clamped or not; empty for rows from before it was recorded (the key is
	// derived from the persisted source, not stored).
	TimeoutLimitSource string `json:"timeout_limit_source,omitempty"`
	TimeoutLimitKey    string `json:"timeout_limit_key,omitempty"`
	// Title is the optional human-readable job name from the original JobRequest.
	// The jobs table has no title column; it persists inside request_json and is
	// recovered on the DB read path (fromRecord) so it round-trips, not just on
	// the live in-memory path.
	Title     string `json:"title"`
	Status    string `json:"status"`
	ExitCode  int    `json:"exit_code"`
	Cwd       string `json:"cwd"`
	ResultDir string `json:"result_dir"`
	// WorkerID is the worker that executed a runner=worker job (ws-worker §8),
	// persisted to jobs.worker_id and echoed for audit / filtering. Empty for
	// local/peer-http jobs.
	WorkerID string `json:"worker_id,omitempty"`
	// WorkerInstanceID is the PROCESS nonce of the worker connection this job was
	// dispatched to (RECOV-01 R4, wsproto.Register.InstanceID), persisted to
	// jobs.worker_instance_id. It is what makes adoption decidable after a serve
	// restart: a re-registering worker may only take a store-held `recovering` job
	// over when its instance matches this value (the very process that ran it).
	// Empty for local/peer jobs and for jobs dispatched before R4.
	WorkerInstanceID string `json:"worker_instance_id,omitempty"`
	StartedAt        int64  `json:"started_at"`
	// QueuedAt is when the row was accepted and began waiting for its slot (gofer-drlm):
	// together with StartedAt it separates the QUEUE — a concurrency slot or the directory
	// lock, neither of which counts against the run (F12) — from the run itself. Omitted
	// for rows written before the column existed (0), so nothing is fabricated for them.
	QueuedAt int64 `json:"queued_at,omitempty"`
	EndedAt  int64 `json:"ended_at,omitempty"`
	// RecoveringSince is the unix time the job entered `recovering` (RECOV-01); 0
	// when the job is not (or no longer) recovering. It is persisted so the window
	// a job spent waiting for its worker is visible after the fact in `job show` /
	// the web detail, not just in the live event log.
	RecoveringSince int64 `json:"recovering_since,omitempty"`
	// UpdatedAt is the unix time of the last persisted snapshot. It is stamped by
	// the metadata store write path (Service.persist) so listing/retention always
	// have a monotonic ordering value; it is not set by the runner state machine.
	UpdatedAt int64  `json:"updated_at,omitempty"`
	Error     string `json:"error,omitempty"`
	// CallerID is the authenticated submitter id (C2), persisted to
	// jobs.caller_id and echoed in responses for audit / per-caller filtering.
	CallerID string `json:"caller_id,omitempty"`
	// OriginCaller is the ceiling owner this job inherited (mirrors JobRequest): the
	// caller whose ceiling bounded it. Persisted to jobs.origin_caller so a continuation,
	// a retry, a failover or a wakeup re-entered after a restart still knows whom to
	// bound the next job by.
	OriginCaller string `json:"origin_caller,omitempty"`
	// ScheduleID / ScheduleTrigger mirror JobRequest: the schedule that started this job
	// and how (timer | run_now | webhook). Persisted to jobs.schedule_id /
	// jobs.schedule_trigger; empty = not started by a schedule.
	ScheduleID      string `json:"schedule_id,omitempty"`
	ScheduleTrigger string `json:"schedule_trigger,omitempty"`
	// SourceSessionID is the trusted caller-side session provenance, not the agent session.
	SourceSessionID string `json:"source_session_id,omitempty"`
	// Notify / NotifySession mirror JobRequest (gofer-3db4): this job asks gofer to tell a
	// session when it ends, and NotifySession names that session ("" = the source
	// session). Like Title they live in request_json — the terminal notify reads them off
	// the finished job's snapshot, so they need no column of their own.
	Notify        bool   `json:"notify,omitempty"`
	NotifySession string `json:"notify_session,omitempty"`
	// Channel / Client are the submission provenance (mirrors JobRequest): which
	// interface (cli/web/mcp/im) and which originating host/addr the job came from.
	// Persisted to jobs.channel / jobs.client; surfaced in show/list so DB records
	// answer "who/where/how submitted" alongside CallerID.
	Channel string `json:"channel,omitempty"`
	Client  string `json:"client,omitempty"`
	// Role is the E35 role-preset name this job was launched with (mirrors
	// JobRequest.Role). It is persisted to jobs.role so the supervisor router can
	// identify a job that is ITSELF a supervisor (Role=="supervisor") and refuse to
	// auto-answer or re-escalate its interactions (套娃防护, supervisor-routing P2.2,
	// design §8.4) — those go straight to a human (L3). Empty for a roleless job.
	Role string `json:"role,omitempty"`
	// PlanID is the client-settable plan grouping key persisted to jobs.plan_id.
	// Empty means this job is not grouped under a plan.
	PlanID string `json:"plan_id,omitempty"`
	// SourceJobID is the lineage key (P5): the source job this one was resumed/rebuilt
	// from. Persisted to jobs.source_job_id (single source of truth — it is NOT in
	// request_json, see JobRequest.SourceJobID). Surfaced in show/list and via
	// ?source_job= for bidirectional lineage nav. Empty == not derived (omitempty).
	SourceJobID string `json:"source_job_id,omitempty"`
	// RequestID is the idempotency key (C5) this job was created with; it is
	// persisted (jobs.request_id) and echoed so the idempotent-reuse path returns
	// it and it round-trips through persist.
	RequestID string `json:"request_id,omitempty"`
	// RequestJSON is the original JobRequest marshalled to JSON, kept for audit /
	// re-submit. It is persisted to the jobs.request_json column (SP5 replaces the
	// on-disk request.json file). json:"-" keeps it out of API responses — it is an
	// internal/audit field, not part of the queryable job state.
	RequestJSON string `json:"-"`
	// 产出与审计（job-outcomes-audit）：job 终态时 captureOutcomes 采集的产出字段。
	// 全部 best-effort（采集失败为空），omitempty 保证旧 job/未捕获时不出现在响应里。
	// RenderedCommand 是 {command,args,env_keys} 的 JSON 字符串（E15），前端 JSON.parse。
	RenderedCommand string `json:"rendered_command,omitempty"`
	// ResultJSON 是 <result_dir>/result.json 原文（已是合法 JSON 字符串），前端 JSON.parse（E6）。
	ResultJSON string `json:"result_json,omitempty"`
	// ArtifactsJSON 产物清单（E1）：不进 get_job（清单走专门端点，P2），仅入库 + 透传。
	ArtifactsJSON string `json:"-"`
	// DiffSummary git diff --stat 截断摘要（E12，P3）。
	DiffSummary string `json:"diff_summary,omitempty"`
	// UncommittedFiles is the first 200 cwd-relative dirty paths attributable to
	// this agent job. UncommittedCount retains the full count for truncated lists.
	UncommittedFiles []string `json:"uncommitted_files,omitempty"`
	UncommittedCount int      `json:"uncommitted_count,omitempty"`
	// NDJSONKept / NDJSONDropped / NDJSONTruncated 是采集期 NDJSON 投影器的行数审计
	// （bd h-aii-rpky / bd h-aii-525u）：该 job 的 stderr.log 写入了多少行紧凑事件、丢掉了
	// 多少行逐 token 增量事件、有多少行因超过单行上限被截断（标 `…(truncated)`）。文本
	// agent、远端执行（执行机自己计数）或过滤未启用的 job 恒为 0（omitempty 不出现在响应里）。
	NDJSONKept      int `json:"ndjson_kept,omitempty"`
	NDJSONDropped   int `json:"ndjson_dropped,omitempty"`
	NDJSONTruncated int `json:"ndjson_truncated,omitempty"`
	// Source 标记 job 实际执行位置（P4）：""(local) / worker:<id> / peer:<name>。
	// 远端 runner 回传时填充并入库，详情据此标注执行来源（P4-c）。
	Source string `json:"source,omitempty"`
	// Tags 是 job 的自由标签（E5），持久化到 jobs.tags_json，支持 ?tag= 检索。
	// omitempty 保证无标签的 job 响应里不出现该字段。
	Tags []string `json:"tags,omitempty"`
	// WorkflowID / StepIndex 标记此 job 属于哪个工作流的第几步（1-based）。普通 job 为
	// ""/0（omitempty 不出现在响应里）。持久化到 jobs.workflow_id/step_index，
	// finish 钩子据 WorkflowID 决定是否异步推进所属工作流。
	WorkflowID string `json:"workflow_id,omitempty"`
	StepIndex  int    `json:"step_index,omitempty"`
	// Attempt 是此 step-job 的 1-based 重试尝试号（P1）。首次运行=1；重试起的新 job
	// attempt+1。持久化到 jobs.attempt（旧库 COALESCE 成 1）。普通 job 为 0（omitempty）。
	Attempt int `json:"attempt,omitempty"`
	// FanIndex 是 fan-out step 内此并行 job 的 1-based 序号（P2）。FanOut>1 的 step 起
	// N 个 job，以 FanIndex=1..N 区分；非 fan-out（单 job 路径）为 0（omitempty）。
	// 持久化到 jobs.fan_index。
	FanIndex int `json:"fan_index,omitempty"`
	// SessionID 底层 agent CLI 会话标识(claude/codex)。注入(提交时 gofer 生成)或捕获(终态从输出)。
	// 空=无/未捕获。持久化 jobs.session_id，供 show/list/resume。
	SessionID string `json:"session_id,omitempty"`
	// StopReason 是 acp-agent job 的 session/prompt stopReason（ACP-01 S0）：
	// end_turn / max_tokens / max_turn_requests / refusal / cancelled。其余 agent 类型恒为空
	// （omitempty 不出现在响应里）。它解释"agent 为何停下"——尤其是 max_tokens/max_turn_requests
	// 这类 status 仍为 done 的提前结束。持久化 jobs.stop_reason。
	StopReason string `json:"stop_reason,omitempty"`
	// WrapUp is the agent's OWN reason for ending the run early instead of answering
	// (gofer-gk74): `max_steps` / `max_tokens` / `timeout`, as reported by the agent's
	// stream (suga's result row's wrap_up field, or its `max steps exceeded` error row).
	// Empty = the agent answered, or this dialect reports no such reason. It differs
	// from StopReason: that one is the ACP protocol's stopReason for an acp-agent job,
	// this is a CLI agent's own ceiling — and unlike a timeout the job was killed for,
	// the agent stopped itself and its report is still worth reading.
	// Persisted to jobs.wrap_up.
	WrapUp            string `json:"wrap_up,omitempty"`
	ResumedFrom       string `json:"resumed_from,omitempty"`
	AutoResumeAttempt int    `json:"auto_resume_attempt,omitempty"`
	AutoResumedBy     string `json:"auto_resumed_by,omitempty"`
	// WT-01 受管 worktree：该 job 在独立 worktree 中执行时，记录交付物位置与分支状态。
	// WorktreePath=<repo top>/.worktrees/<name>（默认保留，分支上的提交即交付物），
	// WorktreeBranch=gofer/<job-id>，WorktreeBaseSHA=基线提交，WorktreeHeadSHA=终态时该分支
	// HEAD（git rev-parse HEAD），CommitsAhead=领先基线的提交数（git rev-list --count
	// base..HEAD）。非 worktree job 全为空/0（omitempty 不出现）；一并入库 jobs 表，供
	// `job show` / web 详情 / `job worktree ls|rm` 与 retention 使用。
	WorktreePath   string `json:"worktree_path,omitempty"`
	WorktreeBranch string `json:"worktree_branch,omitempty"`
	// WorktreeLinks is the dependency links this worktree's checkout ACTUALLY carries
	// (worktree-relative paths), recorded when they were created — not what the project
	// config says now. Cleanup unlinks exactly these paths, so an entry dropped from the
	// config after the checkout was created cannot leave a link behind for
	// `git worktree remove --force` to follow into the main checkout.
	WorktreeLinks   []string `json:"worktree_links,omitempty"`
	WorktreeBaseSHA string   `json:"worktree_base_sha,omitempty"`
	WorktreeHeadSHA string   `json:"worktree_head_sha,omitempty"`
	CommitsAhead    int      `json:"commits_ahead,omitempty"`
	// TodoID is the plan todo this job was submitted for (SUP-01 C); the terminal
	// hooks write the outcome back into that todo. Empty = not a checklist job.
	TodoID    string `json:"todo_id,omitempty"`
	IssueID   string `json:"issue_id,omitempty"`
	TrackerID string `json:"tracker_id,omitempty"`
	// TodoForeign mirrors JobRequest.TodoForeign for a continuation: the todo belongs
	// to the store that submitted the job, not to this one (a worker's local copy),
	// so the continuation must not try to resolve or link it either.
	TodoForeign bool `json:"-"`
	// LeaderOfPlan is the plan this job leads (MCP-05 阶段 B), "" on every ordinary job.
	// Server-set (never on the wire), persisted as jobs.leader_of_plan so the marker
	// survives a restart and a read from the store alone.
	LeaderOfPlan string `json:"-"`
	// BaseSHA / Commits are the提交采集 (SUP-01 C): BaseSHA is the commit the job
	// STARTED from — captured on the executing machine when it turns `running`, and
	// for a worktree job simply its baseline — and Commits lists what it produced
	// between that base and HEAD at its terminal, newest first (capped). Both stay
	// empty outside a git checkout / when git is unavailable. Persisted as
	// jobs.base_sha / jobs.commits_json; `job show`, the web detail and the todo
	// note read them.
	BaseSHA string   `json:"base_sha,omitempty"`
	Commits []Commit `json:"commits,omitempty"`
	// CheckJSON is the last structured delivery-check result (P0 persistence contract).
	CheckJSON        string `json:"check_json,omitempty"`
	CheckResumeCount int    `json:"check_resume_count,omitempty"`
	CheckError       string `json:"check_error,omitempty"`
	// ResultDecision / ResultReason / ResultReportJSON / ResultAttempt are the outcome the
	// job's agent reported about itself (gofer_submit_result, see selfresult.go). Recorded
	// and shown only; they never change the job's status. Empty = no report.
	ResultDecision   string `json:"result_decision,omitempty"`
	ResultReason     string `json:"result_reason,omitempty"`
	ResultReportJSON string `json:"result_report_json,omitempty"`
	ResultAttempt    int    `json:"result_attempt,omitempty"`
	// Verify is the outcome of the job's verification step (SUP-01 B), nil when the
	// job had none. It is persisted as jobs.verify_json.
	Verify *VerifyResult `json:"verify,omitempty"`
	// FailureClass is why a FAILED job is classified the way it is (SUP-01 P3):
	// "transient" (a provider error — the health aggregation counts it) or "other".
	// Empty for anything that is not a failure. Persisted as jobs.failure_class.
	FailureClass string `json:"failure_class,omitempty"`
	// FellBackFrom / FellBackTo are the two ends of a failover link (SUP-01 P3):
	// FellBackFrom names the job this one took over from, FellBackTo the job that took
	// THIS one over after it failed. Both empty outside a transfer chain (a resubmitted
	// job never invents one). Persisted as jobs.fell_back_from / fell_back_to.
	FellBackFrom string `json:"fell_back_from,omitempty"`
	FellBackTo   string `json:"fell_back_to,omitempty"`
	// RequestedAgent is the agent the CALLER asked for, kept when Submit substituted a
	// degraded one (SUP-01 P3) and inherited by every takeover on the chain. Empty
	// when the job ran exactly the agent it was submitted with. Persisted as
	// jobs.requested_agent.
	RequestedAgent string `json:"requested_agent,omitempty"`
	// Fallback is the frozen failover plan (candidates + used depth) this job runs
	// under (SUP-01 P3), resolved once at submit and carried by every takeover.
	// Persisted as jobs.fallback_json; nil for a job with no candidates.
	Fallback *FallbackState `json:"fallback,omitempty"`
	// Usage is what the agent reported about the work's cost (SUP-01 E): tokens in /
	// out / cached and, where the agent prices its run, the cost. It is captured
	// best-effort from the source that carries it — the projected ndjson stream, the
	// agent's stderr tail (codex), or the acp runner — or回传 by the execution machine
	// for a remote job. Nil = nothing was captured (never an invented zero tally).
	// Persisted as jobs.usage_json; the Source field says where the numbers came from.
	Usage *Usage `json:"usage,omitempty"`
	// Xfer is the job's file-transfer summary (XFER-01 X2): what `--upload` placed on
	// the executing machine before the agent started and what `--collect` matched when
	// the job ended. Nil for a job that carried no files (never an empty shell for a
	// job that never asked for one). Persisted as jobs.xfer_json; the collected files
	// themselves live under the job's result dir as artifacts/collected/...
	Xfer *XferSummary `json:"xfer,omitempty"`
	// Skills are the working-method documents this job ran with (JOB-10), decided at
	// submit by the four-level union. Persisted as jobs.skills_json so `job show`, the
	// web detail and a post-mortem answer "which rules did this run actually have?"
	// without re-reading a config that may have changed since.
	Skills []string `json:"skills,omitempty"`
	// MCP are the registry MCP servers this job was bound to (MCP-06). Persisted as
	// jobs.mcp_json.
	MCP []string `json:"mcp,omitempty"`
	// Delivery is the outcome of handing the worktree branch over (GIT-02): merged /
	// pushed / pr_opened / failed / skipped, with the branch and request URL.
	// Persisted as jobs.delivery_json.
	Delivery *DeliveryResult `json:"delivery,omitempty"`
	// Rules are the MANDATORY rules this job was injected with (JOB-06①), each with
	// the sha256 of the text that went into its prompt. Persisted as jobs.rules_json:
	// the prompt itself (request_json) shows WHAT the agent read, this column shows
	// WHICH LIBRARY VERSION it read — the pair a post-mortem needs after the library
	// was edited. Nil for a job that carried no rules.
	Rules []RuleRef `json:"rules,omitempty"`
}

// VerifyResult / the verify statuses are the runner package's types, aliased here:
// the same value describes a local run and a worker's回传 result, and job already
// imports runner. See runner.VerifyResult for the field meanings.
type VerifyResult = runner.VerifyResult

// Usage is the runner package's token/cost accounting (SUP-01 E), aliased for the
// same reason as VerifyResult: one definition describes a local capture and a remote
// machine's回传 value. See runner.Usage for the field meanings.
type Usage = runner.Usage

// AgentBudgetUsage is the agent's own soft-budget snapshot carried on Usage.AgentBudget.
type AgentBudgetUsage = runner.AgentBudgetUsage

// Budget is the config package's spend ceiling, aliased for the job API (JobRequest /
// JobResult / ResumeOptions) the same way Usage aliases the runner's tally.
type Budget = config.Budget

// Verify step statuses (mirrored from runner so callers spell job.VerifyPassed).
const (
	VerifyPassed  = runner.VerifyPassed
	VerifyFailed  = runner.VerifyFailed
	VerifyTimeout = runner.VerifyTimeout
	VerifySkipped = runner.VerifySkipped
)

// Commit is one commit a job produced (SUP-01 C): the abbreviated sha git prints
// and its subject line. It is what the todo note quotes and the JobDetail block
// lists.
type Commit struct {
	SHA     string `json:"sha"`
	Subject string `json:"subject"`
}

// Job status values (plan §6.2).
const (
	StatusQueued        = "queued"
	StatusRunning       = "running"
	StatusAwaitingInput = "awaiting_input"
	StatusDone          = "done"
	StatusFailed        = "failed"
	StatusCancelled     = "cancelled"
	StatusTimeout       = "timeout"
	// StatusPendingInteraction is reserved for P9 (running-agent two-way
	// interaction). Declared here so the status set is documented in one place;
	// P4 never sets it.
	StatusPendingInteraction = "pending_interaction"
	// StatusRecovering (RECOV-01) is a NON-terminal holding state: a worker job
	// whose worker connection dropped but whose worker process may still be running
	// it. It is entered when the hub suspends the job's sink (the connection died
	// with the job in flight and recovery is enabled) and left either back to
	// StatusRunning (the same worker process reconnected and proved it still has the
	// job) or to StatusFailed / the job's own terminal state (the recovery window
	// expired → worker_lost, or the worker replayed the real Result). A recovering
	// job keeps its timeout running: a job that hangs in recovering still ends by
	// timeout. Appended to the END of the enum so existing values never shift.
	StatusRecovering = "recovering"
	// StatusNeedsReview (GATE-01 S3) is the人工验收 holding state: the agent finished
	// NORMALLY (a `done` run of a job that asked for review) but the delivery is not
	// accepted yet. It is NON-terminal (IsTerminal false): retention must not evict
	// the job a human still has to rule on, and `job resume` demands accept/reject
	// first. The PROCESS is over, though, so the finished-vs-live question is answered
	// by IsFinished (true here) — that is what closes the log stream/SSE, evicts the
	// in-memory entry and keeps crash recovery from treating it as a running job.
	StatusNeedsReview = "needs_review"
	// StatusRejected (GATE-01 S3) is the terminal outcome of a human REJECTING a
	// needs_review job: the work was delivered but not accepted. It is terminal
	// (retention collects it; a workflow step aggregates it as a failure, like failed)
	// — but it never triggers a job-level retry or an automatic continuation, because
	// only a human's `reject --resume` decides whether the work is continued.
	// Appended to the END of the enum so existing values never shift.
	StatusRejected = "rejected"
	// StatusWaitingDir (JOB-11) is the NON-terminal state of an exclusive job that is
	// parked on the same-directory lock: another job holds it for a directory that is
	// this one's cwd, an ancestor or a descendant of it. Like the concurrency gates it
	// replaces, waiting is QUEUING, not failure — the job keeps `IsFinished` false, is
	// counted with `queued` everywhere (statistics, in-flight gauge), is cancellable,
	// and leaves as soon as the holder releases the directory. Appended to the END of
	// the enum so existing values never shift.
	StatusWaitingDir = "waiting_dir"
	// StatusAwaitingApproval (gofer-9b1b) is the NON-terminal state of a job submitted
	// with --hold: admitted (every validation ran) but not started, waiting for a human
	// to approve (→ queued, then it runs under the same id) or reject it / let it expire
	// (→ cancelled). Unlike queued it has NO in-memory entry — it is pure database state,
	// so a restart keeps it, it takes no concurrency slot or directory lock, and
	// IsFinished is false (the job will still run). Appended to the END of the enum so
	// existing values never shift.
	StatusAwaitingApproval = "awaiting_approval"
	// StatusPausedForUpdate (gofer-dzv3) is the NON-terminal state of a job a one-click
	// update PARKED while it waited for the machine to go idle, so the restart that
	// follows does not have to kill in-flight work. It is deliberately a state of its
	// own rather than a flavour of awaiting_approval: nobody decides anything about
	// such a job, so the hold surfaces (the待批准 list, the approval panel, the批准
	// notifications, the expiry sweep) must never see it. Everything else is the same
	// as a held job — ONE database row, no in-memory entry, no concurrency slot, no
	// directory lock, no dispatch, IsFinished false — and it leaves the state the same
	// way: the update releases it (same id, the original request submitted again).
	// Appended to the END of the enum so existing values never shift.
	StatusPausedForUpdate = "paused_for_update"
)

// StatusLabelIn is a short label of a job status in lang, for places that show the status
// inside a sentence to a person — a delivery that never happened says WHY the machine was
// not running its job («升级等待（新任务暂停启动）» in zh-CN) instead of quoting a status
// token nobody can read. Unknown values pass through unchanged; "" reads as unknown.
func StatusLabelIn(lang i18n.Lang, status string) string {
	if status == "" {
		return i18n.T(lang, "job.status_blank.label")
	}
	if key := "job.status." + status; i18n.HasKey(lang, key) {
		return i18n.T(lang, key)
	}
	return status
}

// Job lifecycle event types (E13, design §5.2). Each is recorded append-only via
// recordEvent at the corresponding state transition's persist-success point. The
// detail payload per type is documented at each insertion site.
const (
	EventJobSubmitted         = "job.submitted"          // {project,agent,runner,caller_id,tags[,allow_detach]}
	EventJobTitleChanged      = "job.title_changed"      // {old_title,new_title,operator}
	EventJobDispatched        = "job.dispatched"         // {runner,worker_id} (remote only)
	EventJobRunning           = "job.running"            // nil
	EventJobTurnStarted       = "job.turn_started"       // {turn_no}
	EventJobTurnEnded         = "job.turn_ended"         // {turn_no,stop_reason}
	EventJobAwaitingInput     = "job.awaiting_input"     // {turn_no,idle_deadline_at}
	EventSessionAwaitingReply = "session.awaiting_reply" // delayed continuous-session reminder
	EventJobTerminal          = "job.terminal"           // {status,exit_code,error}
	EventJobUncommitted       = "job.uncommitted"        // {count,files(first 20)}
	EventJobCancelled         = "job.cancelled"          // {was_terminal}
	EventInteractionCreated   = "interaction.created"    // {interaction_id,type,prompt}
	EventInteractionAnswered  = "interaction.answered"   // {interaction_id,answer}
	EventInteractionPunted    = "interaction.punted"     // {interaction_id,caller_id}
	// EventJobACPSummary is the ONE row an acp-agent turn contributes to the timeline
	// (bd h-aii-rnxk): {tool_calls,thoughts,permissions,permissions_auto,stop_reason},
	// recorded when the prompt turn ends (permissions_auto = the requests gofer answered
	// without a human, which have no job.permission_answered row of their own, F4). The
	// per-tool-call detail it replaces now goes to the job's stderr as compact events
	// (bd h-aii-7kja), where NdjsonTimeline renders it. The literal lives in the runner
	// package (which emits it and cannot import this one — G022) and is aliased here so
	// the job event vocabulary has ONE definition.
	EventJobACPSummary = runner.EventACPSummary
	// EventJobNeedsReview is a reviewed job finishing NORMALLY and parking for人工
	// 验收 (GATE-01 S3): {job_id, exit_code}. It REPLACES job.terminal for that
	// transition (the job is not终态 yet), and it is a notification DEFAULT trigger
	// (it is a "a human must act" signal, exactly like interaction.created).
	EventJobNeedsReview = "job.needs_review"
	// EventJobReviewed is a human's accept/reject decision on a needs_review job:
	// {verdict, by, note, resume_job_id?}. It is followed by the job.terminal event of
	// the state the decision produced (done / rejected).
	EventJobReviewed = "job.reviewed"
	// EventJobCancelRequested is a cancel frame for a worker-run job that could not be
	// DELIVERED to that worker (F3, bd h-aii-tcpm): {delivered:false, worker_id, error}.
	// The host job is finished as cancelled regardless, so this is the only row that
	// says the worker may still be running it. The literal lives in the runner package
	// (which emits it and cannot import this one — G022); it is aliased here so the job
	// event vocabulary has ONE definition.
	EventJobCancelRequested = runner.EventCancelRequested
	// EventJobInputInjected is the pty runner writing priming text into an
	// interactive child's stdin once its terminal settled (session relay §9.1 B):
	// {bytes, written, quiet_ms, error?}. The literal lives in the runner package
	// (which emits it and cannot import this one — G022); it is aliased here so the
	// job event vocabulary has ONE definition and a caller may read it by name.
	EventJobInputInjected = runner.EventInputInjected
	// EventJobVerifyStarted is the verify step starting on the executing machine:
	// {command} (the argv, space-joined for reading). Recorded just before the child
	// is spawned, so a step that hangs is visible as a started-without-finished pair.
	EventJobVerifyStarted = "job.verify_started"
	// EventJobVerifyFinished is that step ending: {status, exit_code, duration_ms}
	// (status is passed|failed|timeout|skipped) — the evidence behind the job's own
	// terminal status, and the event a notification subscriber watches for a red build.
	EventJobVerifyFinished = "job.verify_finished"
	// EventJobEventsLost is the worker telling the host that mirrored events were dropped
	// before they could be delivered (protocol v30, the worker's unconfirmed buffer
	// overflowed while the connection was down): {count}. It is raised by the worker's
	// connection client itself, not by its job service, and is recorded on the host job
	// like any other mirrored event.
	EventJobEventsLost = "job.events_lost"
	// EventJobUploadFailed is a job's upload step failing (XFER-01 X2):
	// {dest, xfer_id, error}. It is recorded BEFORE the agent would have started, so a
	// subscriber sees the failure as its own event rather than only as the job's error.
	// The job then fails with "upload <dest>: <reason>" and no agent process is spawned.
	EventJobUploadFailed = "job.upload_failed"
	// EventJobFilesCollected is the collect step's result (XFER-01 X2):
	// {count, bytes, skipped}. It is recorded on the EXECUTING machine after the job's
	// (and verify's) outcome, so a subscriber learns what the job delivered without
	// fetching the summary.
	EventJobFilesCollected = "job.files_collected"
	// EventJobSkillsMounted is a job's skills being mounted (JOB-10): {names, bytes,
	// dir} when the machine that RUNS the job placed the files itself (mountSkills),
	// {names, via:"uploads"} when they travelled to a ws-worker as uploads (raised by
	// the worker runner on the host row, S4). Either way it is the receipt that the
	// knowledge the job was promised reached the machine that reads it. The literal
	// lives in the runner package (which emits the uploads half and cannot import this
	// one — G022), aliased here so the vocabulary has ONE definition.
	EventJobSkillsMounted = runner.EventSkillsMounted
	// EventJobSkillsSkipped is a job that WOULD have carried skills but does not
	// (JOB-10): {reason, names, count}. "worker_protocol" means the target worker
	// speaks a protocol below wsproto.SkillsMinProtocolVersion and cannot be trusted
	// with the upload base — the hub drops the mount rather than let an old worker
	// write the files into the working tree, and the job still runs (design §横切).
	// The literal lives in the runner package (which emits it and cannot import this
	// one — G022); it is aliased here so the job event vocabulary has ONE definition.
	EventJobSkillsSkipped = runner.EventSkillsSkipped
	// EventJobRulesInjected is a job's MANDATORY rules being injected at submit
	// (JOB-06①): {names, bytes}. It is recorded by the SUBMITTING machine right after
	// the job's result dir exists, and it is the receipt that this run's prompt
	// actually opened with the discipline the config bound to it — `job show`'s
	// `rules:` line reads the row, this reads the timeline.
	EventJobRulesInjected = "job.rules_injected"
	// EventJobRulesSkipped is a rule source that could not be read (JOB-06①):
	// {reason}. "project_file_unreachable" means the project's `.gofer/RULES.md` was
	// not readable from the machine that tried to read it (now usually the worker's
	// own checkout); "worker_protocol" means the target worker predates the dispatch
	// fields that ask it to read its local rules, so only the hub's library rules ran.
	// The job still runs — the omission is visible here rather than silently dropped.
	// The literal lives in the runner package (the worker runner emits
	// "worker_protocol"); aliased here so the vocabulary has ONE definition.
	EventJobRulesSkipped = runner.EventRulesSkipped
	// EventJobWorktreeLinks reports the dependency links of a --worktree job
	// (2026-10-21 design 一): {linked, skipped}. `linked` are the project-relative
	// directories now linked from the main checkout into the worktree; `skipped` maps a
	// path to the reason it was left alone (source missing, path already present, link
	// refused). The job runs either way — this is the receipt, not a gate.
	EventJobWorktreeLinks = "job.worktree_links"
	// EventJobTempCheckoutLeft reports a `ref:` temporary checkout that survived its job
	// (gofer-bgkk): {path, ref, error}. The finish path retried the removal and could not
	// complete it (typically a Windows directory a process still holds), so the directory
	// is left for the startup / periodic sweep (SweepStaleTempCheckouts).
	EventJobTempCheckoutLeft = "job.temp_checkout_left"
	// EventJobTempCheckoutSwept reports that the stale sweep removed the leftover
	// temporary checkout of a finished job: {path, project} — the completion of an
	// EventJobTempCheckoutLeft this machine could not finish when the job ended.
	EventJobTempCheckoutSwept = "job.temp_checkout_swept"
	// EventNotifyDropped is an end-notification gofer DROPPED instead of refusing the
	// submit (gofer-3db4): {reason, target}. Only an internal producer may degrade —
	// a scheduled run, a plan dispatch, a workflow step, a wakeup / auto-resume / rerun
	// continuation whose stored request asked to notify a session that is gone (or never
	// existed, or belongs to another caller). The work still runs; this event is where
	// "why was I not told?" is answered, instead of the job surprising its sender with
	// silence. A caller who named the flag directly still gets a 400 at submit.
	EventNotifyDropped = "job.notify_dropped"
	// EventJobLockScopeFallback records that a writable job declared --scope but its
	// directory lock stayed on the working directory (gofer-341t): {reason, scope} with
	// reason empty_prefix | invalid_glob | not_git | outside_project.
	EventJobLockScopeFallback = "job.lock_scope_fallback"
	// The permission events are emitted by the acp runner (internal/runner/acp), whose
	// gated calls cannot reach this package (G022). Their literals live in the runner
	// package — the same single-definition rule as EventJobInputInjected — and are
	// aliased here for the mirror whitelist and for callers that read them by name.
	EventJobPermissionRequested = runner.EventPermissionRequested
	EventJobPermissionAnswered  = runner.EventPermissionAnswered
	EventJobPermissionTimedOut  = runner.EventPermissionTimedOut
	// The turn-clock pause/resume rows (gofer-ji7m) follow the same rule: the acp runner
	// owns them and cannot import this package, so the literals live there.
	EventJobTurnTimeoutPaused  = runner.EventTurnTimeoutPaused
	EventJobTurnTimeoutResumed = runner.EventTurnTimeoutResumed
	// EventJobFellBack is a transient failure taken over by the next candidate agent
	// (SUP-01 P3): {to_job, agent, reason} where reason is the matched provider-error
	// text. It REPLACES job.terminal for that transition (the failure is about to be
	// continued by another agent, so an IM subscriber must not be told it is over) —
	// exactly like job.auto_resumed; when the takeover cannot be submitted, the
	// job.terminal event is recorded late instead.
	EventJobFellBack = "job.fell_back"
	// EventJobAgentSubstituted is a degraded agent replaced BEFORE dispatch
	// (SUP-01 P3, server.agent_fallback.pre_dispatch): {from, to, reason}. The job row
	// keeps the requested agent in requested_agent, so "why did this run on another
	// agent?" is answered from the job itself.
	EventJobAgentSubstituted = "job.agent_substituted"
	// EventJobWaitingDir is an exclusive job parking on the same-directory lock
	// (JOB-11): {holder_job, dir} — WHO holds the directory this job needs and which
	// directory that is. It is recorded once, as the job enters `waiting_dir`; the
	// job's own job.running event later says it got in. A subscriber sees the queue
	// without polling the row.
	EventJobWaitingDir = "job.waiting_dir"
	// EventJobWaitingWorker is a job QUEUED for a free slot on a remote worker at its
	// max_concurrent (gofer-y05q): {worker_id, in_flight, max}. The dispatch is parked in
	// the hub's per-worker FIFO and goes out in submission order once a slot frees, so the
	// job stays `queued` meanwhile — its own timeout does not start until the worker's
	// started frame. The literal lives in the runner package (it emits it) and is aliased
	// here, like the other runner-raised events.
	EventJobWaitingWorker = runner.EventWaitingWorker
	// EventJobDirWaitTimeout is a job whose wait for the same-directory lock exceeded
	// server.dir_lock_max_wait_sec (JOB-11, F12 fix 2026-09-25): {holder_job, dir,
	// wait_sec}. The job is FAILED by that wait (it never ran at all), and this row is
	// what tells its timeline that the queue — not the work — is what ended it.
	EventJobDirWaitTimeout = "job.dir_wait_timeout"
	// EventJobDirWait is a persistent session that gave its directory lock back while it
	// waited for input and now has to queue for it before the next turn: {holder_job,
	// dir, turn_no}. The job stays `awaiting_input` meanwhile.
	EventJobDirWait = "job.dir_wait"
	// SEC-01 job-scoped credentials, recorded on the job they describe:
	//   - job.env_allowed  {keys:[...]}  a project's job_env_allow re-admitted
	//     inherited variables the denylist would otherwise strip. It is recorded per
	//     job that ACTUALLY inherited one (a key the process environment does not
	//     carry is not an allowance in force), so the job detail answers "what did
	//     this run get to see that it normally would not" without reading config.
	//   - job.credential_skipped {reason:"worker_protocol"}  the job was dispatched to
	//     a worker that predates the credential frame, so it runs WITHOUT a job token
	//     (it can read nothing back). The literal lives in the runner package, which
	//     emits it and cannot import this one (G022); aliased here like the skills
	//     skip above.
	// A revocation records NO event (F9): it is implied by the terminal state the job
	// just reached, and a row after `job.terminal` would break the "the terminal event
	// is the last one" invariant the stream, the review console and `job watch` all
	// rely on. Its trace is the credential row's own revoked_at.
	// None is in the notification default set — they are facts about a run, not an
	// "a human must act" signal.
	EventJobEnvAllowed        = "job.env_allowed"
	EventJobCredentialSkipped = runner.EventCredentialSkipped
	// R2/AUTO-03 durable job retry, recorded on the SOURCE job (the one that failed)
	// for the first two and on the retried job for the third:
	//   - job.retry_scheduled {retry_id, attempt, next_run_at, reason}  a retry ROW was
	//     written; the re-run happens when the serve sweeper picks it up, so this is
	//     the row's own "I will run again" statement (and it survives a restart);
	//   - job.retry_started   {retry_id, new_job_id}  the sweeper submitted it — the
	//     attempt is now a real job;
	//   - job.retry_exhausted {attempts}  the LAST attempt failed: the budget is spent
	//     and nothing more will be tried. This one IS in the notification default set
	//     (design §二.3): retries running out is exactly the "a human must act" signal
	//     plan.blocked and job.needs_review are.
	EventJobRetryScheduled = "job.retry_scheduled"
	EventJobRetryStarted   = "job.retry_started"
	EventJobRetryExhausted = "job.retry_exhausted"
	// EventJobRetryCancelled is a retry that will never run: the sweep dropped the row
	// because the submission is PERMANENTLY refused (a caller ceiling, or a chain whose
	// ceiling owner cannot be determined). {retry_id, reason}. It is separate from
	// job.retry_exhausted, which means "the attempts ran out", not "stop trying".
	EventJobRetryCancelled = "job.retry_cancelled"
	// EventJobStalled is the AUTO-05 watchdog killing a job that produced no output for
	// its whole stall window: {silent_sec, stall_timeout_sec}. It is recorded just
	// before the runner's context is cancelled, so the timeline shows WHY the job ended
	// before its deadline; the failure itself lands in the job's error as
	// "stalled: no output for <N>s" (a transient failure — the chain continues).
	EventJobStalled = "job.stalled"
	// EventJobBudgetExceeded is the budget meter killing a job that crossed one of its
	// limits (N2 §B GATE-02): {limit, max, used}, where limit is max_tokens |
	// max_cost_usd | max_turns. Recorded just before the terminal event (the failure
	// itself reads "budget exceeded: <limit> <max> (used <n>)", failure_class=budget).
	// It IS in the notification default set: a budget stop is a "a human decides whether
	// to raise it" signal.
	EventJobBudgetExceeded = "job.budget_exceeded"
	// EventJobAgentBudgetExhausted is the AGENT reporting that its own soft budget
	// (agent_tokens / agent_cost_usd) ran out and that it is winding the run up
	// (end reason / wrap_up "budget"): {scope, limit_tokens, used_tokens, limit_cost_usd,
	// used_cost_usd, reason, estimated}. Unlike job.budget_exceeded nothing was killed —
	// the job ends normally with the agent's wrap-up report, usually unfinished work.
	EventJobAgentBudgetExhausted = "job.agent_budget_exhausted"
	// EventJobSessionCaptured is a session id captured AFTER the fact (AGT-04):
	// {agent, by, source}, where `by` is "agent_config" when the agent's own
	// session_capture regex produced it (built-in or explicitly configured) and
	// "fallback" when gofer's generic fallback did, and `source` is where it was read
	// from (stdout | stderr | pty | file). It is recorded on both capture paths — the
	// terminal scan of the logs and the live pty observer — and it is NOT in the
	// notification default set: a captured id is a fact about the job, not a "a human
	// must act" signal. Its real use is discovery: `by: "fallback"` says the agent has
	// no session_capture of its own yet.
	EventJobSessionCaptured = "job.session_captured"
	// EventConfigUpdated is a successful write through the config write API
	// (WEB-04③ V1.1 R3): {section, key, by, fields} — WHAT was written, by WHICH
	// caller, and which FIELD NAMES changed. It carries no values on purpose: config
	// values are host paths and host names (SR403), and the audit question is "who
	// changed what", not "what is it now" (the row is immutable, the value is in the
	// file). For a delete, fields is ["*"] — the whole definition went away.
	//
	// It is NOT in the notification default set (notify.DefaultTriggerEvents): an
	// operator editing config is not an "a human must act" signal for whoever watches
	// job.terminal. A subscriber that wants it lists it explicitly.
	EventConfigUpdated = "config.updated"
	// ConfigEventScope is the synthetic event-scope id config writes are recorded on
	// (config.updated belongs to no job, exactly like xfer:<id> belongs to no job), so
	// the whole config audit trail is one readable stream: ListJobEvents(ConfigEventScope).
	ConfigEventScope = "config"
	// Plan-todo session continuation (continue_from). job.continued is recorded ON THE
	// JOB that continues the session of the previous item ({pred_todo, pred_job,
	// chain}); job.continue_fallback is recorded on the PLAN's scope when a dispatch
	// could not continue and started a fresh session instead ({todo_id, reason,
	// worktree_base?}). Neither is in the default notification set.
	EventJobContinued        = "job.continued"
	EventJobContinueFallback = "job.continue_fallback"
	// PLAN-02 P2 plan-todo dispatch. plan.todo_dispatched is recorded ON THE JOB a
	// ready+assigned todo started ({todo_id, job_id, agent}), so the item's history
	// says who started what; plan.todo_dispatch_failed is recorded on the PLAN's own
	// scope (`plan:<id>`, see PlanEventScope) when the submit was REFUSED
	// ({todo_id, reason}) — there is no job to hang that one on, and a plan-level
	// subscriber is exactly who wants to hear that nothing started. Neither is in the
	// default notification set: a plan item starting is not an "a human must act"
	// signal (design §四.2).
	EventPlanTodoDispatched     = "plan.todo_dispatched"
	EventPlanTodoDispatchFailed = "plan.todo_dispatch_failed"
	// PLAN-03 chain events, all recorded on the PLAN's own scope (`plan:<id>`, see
	// PlanEventScope) because none of them belongs to a job that ran:
	//   - plan.todo_advanced  {todo_id, after}  a pending item whose dependencies are
	//     satisfied was queued (and, right after, dispatched);
	//   - plan.todo_unassigned{todo_id}         an item came due but nobody is
	//     assigned to run it — the human's cue, and the reason a chain can stall
	//     silently otherwise;
	//   - plan.blocked        {todo_id, job, reason}  a chain job FAILED and parked
	//     the plan on its item. The ONLY plan event in the notification default set
	//     (design §六, decision 1): like job.needs_review it is a "a human must act"
	//     signal, and it can only happen on a plan that uses dependencies;
	//   - plan.completed      {plan_id}         every item is done or skipped;
	//   - plan.advance_paused {plan_id}         a chain move was due while the plan is
	//     paused (the item stays where it is — the event says why nothing started).
	EventPlanTodoAdvanced   = "plan.todo_advanced"
	EventPlanTodoUnassigned = "plan.todo_unassigned"
	EventPlanBlocked        = "plan.blocked"
	EventPlanCompleted      = "plan.completed"
	EventPlanAdvancePaused  = "plan.advance_paused"
	// EventPlanHandoffUpdated records a new version of a plan's handoff note. It
	// is intentionally absent from notify.DefaultTriggerEvents: a handoff is
	// durable context, not a default human-action alert.
	EventPlanHandoffUpdated = "plan.handoff_updated"
	// JOB-09 wakeup lifecycle events, all recorded on the wakeup's TARGET job (the
	// one a fire resumes), so the job's own timeline answers "why did this job run
	// again" and the web 唤醒 block reads its trigger history from them:
	//   - job.wakeup_fired     {wakeup_id, kind, reason, continuation_job}
	//   - job.wakeup_coalesced {wakeup_id, reason}   (a trigger that found the single
	//     continuation slot busy — counted, not dispatched)
	//   - job.wakeup_expired   {wakeup_id, kind}     (TTL passed; disabled)
	//   - job.wakeup_failed    {wakeup_id, kind, reason, error} (the continuation
	//     could not be started; not part of the design's list, but a wakeup that
	//     silently never resumes is indistinguishable from a healthy idle one)
	// None is in the default notification set.
	EventJobWakeupFired     = "job.wakeup_fired"
	EventJobWakeupCoalesced = "job.wakeup_coalesced"
	EventJobWakeupExpired   = "job.wakeup_expired"
	EventJobWakeupFailed    = "job.wakeup_failed"
	// EventJobChildWakeFailed is recorded ON A RESIDENT PARENT job when a child job it
	// submitted with its own credential can no longer be reported to it: the parent
	// ended (idle timeout, a person ended it, a failure, a takeover, needs_review) or
	// the receipt's TTL passed before the child produced an outcome. It is the alert a
	// human acts on, so — unlike the four events above — it IS in the default
	// notification set (webhook, desktop, webpush) and in the inbox action column.
	// {wakeup_id, child_job_id, reason}: reason says which of the two happened
	// (parent_ended | expired). Only the automatic child-wakeup path records it; the
	// caller-registered path keeps reporting job.wakeup_failed.
	EventJobChildWakeFailed = "job.child_wake_failed"
	// EventJobCeilingDenied is recorded on the SOURCE job when a submission gofer
	// starts on that job's behalf is refused by the ceiling of the caller the chain
	// belongs to (design 2026-10-18 §准入): an automatic continuation, a failover, a
	// wakeup continuation. The refusal is PERMANENT, so the path stops there instead
	// of arranging another attempt, and this row is what says why the automatic
	// follow-up never happened — the job's own terminal event carries the ORIGINAL
	// failure, not the refusal. {path, reason}: path names the re-submission path
	// (auto-resume | uncommitted-resume | fallback | wakeup), reason is the admission
	// error. It is NOT in the default notification set (the terminal state, or
	// job.wakeup_failed, is what a human acts on).
	EventJobCeilingDenied = "job.ceiling_denied"
	// EventScheduleTriggered is recorded ON THE JOB an external webhook started
	// (AUTO-02b): {source:"webhook"}. The submission itself is the schedule's
	// run-now, so the event is what says WHY that job exists — the job's own timeline
	// answers "nobody typed this".
	EventScheduleTriggered = "schedule.triggered"
	// EventScheduleRunFailed is recorded on the SCHEDULE's own scope (see
	// ScheduleEventScope) when a due run was REFUSED: {schedule_id, reason}. A due run
	// belongs to no job (nothing was started), so the schedule's stream is where its
	// history is read — exactly like plan.todo_dispatch_failed. The schedule itself is
	// KEPT (its next instant is already advanced): it is the run that is lost. Today the
	// sweep records it for a PERMANENT refusal (a caller ceiling, design §准入); other
	// submit failures stay in the server log. Not in the default notification set.
	EventScheduleRunFailed = "schedule.run_failed"
	// EventScheduleRunNow is recorded on the SCHEDULE's own scope when a caller ran the
	// schedule by hand (design 2026-10-22 §D3): {schedule_id, job_id, params}. params
	// carries only the values THIS run overrode (its defaults are not repeated), so the
	// event answers "who really deleted something, and with which settings" without
	// replaying every default. A run-now that overrode nothing records no params key.
	EventScheduleRunNow = "schedule.run_now"
	// EventScheduleRunSkipped is recorded on the SCHEDULE's own scope when a run was not
	// submitted on purpose (design 2026-11-12 §1/§2): {schedule_id, reason, job_id?}.
	// reason is previous_running (overlap=skip and the previous job is unfinished; job_id
	// names it), precheck (the pre-run check said nothing to do) or unchanged (its output
	// is the same as last time). A skip is not a failure. Not in the default notification
	// set.
	EventScheduleRunSkipped = "schedule.run_skipped"
	// EventSchedulePaused is recorded on the SCHEDULE's own scope when gofer stopped a
	// schedule by itself: {schedule_id, reason, failures, last_job_id}. reason is failures
	// (max_failures consecutive failed runs) or max_runs (the run limit was reached). It
	// is in the default notification set, so whoever watches notifications hears that the
	// timer stopped; a failures pause also becomes a 「等我」 card.
	EventSchedulePaused = "schedule.paused"
	// EventScheduleSeatPending is recorded on the SCHEDULE's own scope when a seat schedule
	// fell due while nobody could take the text (the seat is vacant, or its terminal session
	// is offline or ended): {schedule_id, seat_id}. The text is queued for the seat
	// (jobstore.SeatPending); a 「等我」 card asks the person to open the seat.
	EventScheduleSeatPending = "schedule.seat_pending"
	// Server self-check transitions (design 2026-11-14 §5, plan R10/R11), recorded on the
	// SERVER's own scope (see ServerEventScope) because they belong to no job and no
	// project:
	//   - server.health_failing   {check, failures, error}
	//   - server.health_recovered {check, failures}
	// The runner announces a transition ONCE (a fault is not repeated while it lasts), so
	// these rows are the announcement, not a heartbeat. server.health_failing is in the
	// default notification set — a server part that keeps failing is something only a
	// person can put right — and it also becomes a 「等我」 card under 「需要你处理」.
	EventServerHealthFailing   = "server.health_failing"
	EventServerHealthRecovered = "server.health_recovered"
	// Agent health transitions (design §六), recorded on the AGENT's own scope
	// (`agent:<key>`, see AgentEventScope) because they belong to no job:
	//   - agent.degraded  {agent, transient_fail, window_sec, last_error}
	//   - agent.recovered {agent, window_sec}
	// Both are subscribable but NOT in the notification default set: a flaky provider
	// is worth telling an on-call channel about, but it must not page everyone who
	// asked for job terminals.
	EventAgentDegraded  = "agent.degraded"
	EventAgentRecovered = "agent.recovered"
	// EventWorkerReplaced is recorded on the WORKER's own scope (`worker:<id>`, see
	// WorkerEventScope) when a worker connection is replaced by one with a DIFFERENT
	// instance_id: two processes share the worker_id, or a restart raced its
	// predecessor's teardown. {worker_id, old_instance, new_instance, old_remote,
	// new_remote, suppressed}: at most one row per worker per 10 minutes, suppressed
	// counts the replacements skipped since the previous row. Subscribable, not in
	// the default notification set.
	EventWorkerReplaced = "worker.replaced"
)

// workerScopePrefix is the scope-id prefix of a worker's own event stream
// (`worker:<id>`): a worker connection is not a job.
const workerScopePrefix = "worker:"

// WorkerEventScope is the synthetic event-scope id of a worker, the stream
// EventWorkerReplaced is recorded on.
func WorkerEventScope(workerID string) string { return workerScopePrefix + workerID }

// scheduleScopePrefix is the scope-id prefix of a schedule's own event stream
// (`schedule:<id>`, mirroring planScopePrefix): a schedule is not a job, and a run it
// could not start has no job to hang an event on.
const scheduleScopePrefix = "schedule:"

// ScheduleEventScope is the synthetic event-scope id of a schedule, the stream
// EventScheduleRunFailed is recorded on.
func ScheduleEventScope(scheduleID string) string { return scheduleScopePrefix + scheduleID }

// serverScopeID is the one event-stream id of the gofer server itself
// (`server:gofer`, mirroring the `schedule:<id>` / `agent:<key>` streams): the server
// self-check transitions are recorded there, since no job and no project owns them.
const serverScopeID = "server:gofer"

// ServerEventScope is the synthetic event-scope id of the server itself.
func ServerEventScope() string { return serverScopeID }

// Workflow lifecycle event types (P1, design §5.4). Recorded append-only via
// recordWorkflowEvent at the corresponding workflow-engine transition. The detail
// payload per type is documented at each insertion site.
const (
	EventWorkflowSubmitted  = "workflow.submitted"  // {title,total_steps,caller_id}
	EventStepStarted        = "step.started"        // {step,attempt,job_id} (single-job step)
	EventStepFanout         = "step.fanout"         // {step,attempt,fan_out,join,job_ids} (P2 fan-out step)
	EventStepRetry          = "step.retry"          // {step,attempt,next_attempt,backoff_sec,next_step_at}
	EventStepSkipped        = "step.skipped"        // {step,attempt,status} (on_failure=continue)
	EventStepPicked         = "step.picked"         // {step,fan} (join=pick human choice)
	EventSubworkflowStarted = "subworkflow.started" // {step,child_workflow_id,total_steps} (P3, type=workflow step)
	EventWorkflowTerminal   = "workflow.terminal"   // {status,error}
	EventWorkflowCancelled  = "workflow.cancelled"  // {was_terminal}
	EventWorkflowRerun      = "workflow.rerun"      // {rerun_of,mode,step,steps} on the NEW workflow (S4, design §一·7)
)
