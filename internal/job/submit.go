package job

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/inhere/gofer/internal/agent"
	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/project"
	"github.com/inhere/gofer/internal/runner"
	"github.com/inhere/gofer/internal/wsproto"
)

// xferUploadsToRunner projects the request's upload specs onto the runner package's
// type (runner is a leaf and owns no job types).
func xferUploadsToRunner(in []UploadSpec) []runner.XferUpload {
	if len(in) == 0 {
		return nil
	}
	out := make([]runner.XferUpload, 0, len(in))
	for _, u := range in {
		out = append(out, runner.XferUpload{XferID: u.XferID, Dest: u.Dest, Base: u.Base})
	}
	return out
}

// baselineSHARe is what a request's BaselineSHA may look like: a (possibly abbreviated)
// hex commit id, never a ref or an option.
var baselineSHARe = regexp.MustCompile(`^[0-9a-fA-F]{7,64}$`)

// Submit validates the request, creates the result dir, persists the request and
// starts the job asynchronously. It returns the initial JobResult (status
// running) once the goroutine is launched. Validation/setup failures return an
// error and no job.
func (s *Service) Submit(req JobRequest) (JobResult, error) {
	if req.admissionPermit != nil {
		return s.SubmitWithPermit(req.admissionPermit, req)
	}
	permit, err := s.BeginUpgradeWork()
	if err != nil {
		// gofer-dzv3: while an update drains the server, admission is closed and a
		// submit is normally refused (ErrUpgradeDraining). When THAT update is the one
		// pausing starts, the submit parks instead of being lost — the gap between
		// "nothing left to wait for" and "the new server is up" is exactly where a
		// caller would otherwise get a 503 for a job nobody ever gets to run. A manual
		// `serve upgrade` (no pause) keeps refusing.
		if errors.Is(err, ErrUpgradeDraining) && s.UpdatePauseOwner() != "" {
			return s.submitAdmitted(req)
		}
		return JobResult{}, err
	}
	defer permit.Release()
	return s.submitAdmitted(req)
}

func (s *Service) submitAdmitted(req JobRequest) (JobResult, error) {
	// Snapshot the config ONCE for the whole Submit so a concurrent Reload cannot
	// make this single submit observe two different configs (peer classification,
	// validation, result base dir all read the same snapshot).
	cfg := s.config()

	// gofer-341t: lock_source is a server stamp. An outside submit's value is dropped here,
	// BEFORE the held request is captured below; only the hold re-entry, a continuation
	// and a rerun (their request comes from a stored request_json) keep it.
	if req.heldJobID == "" && req.ResumeSourceAgent == "" && req.SourceJobID == "" {
		req.LockSource = ""
	}

	// gofer-9b1b: a held submit keeps the request AS RECEIVED — before any resolution
	// below rewrites it — because approval re-submits exactly that request (and every
	// resolution step runs again then). The internal json:"-" markers a server-side
	// producer set ride the hold record, since request_json cannot carry them.
	// gofer-dzv3: an update waiting for idle parks a job the same way, so the decision
	// whether this submit parks is taken ONCE, here, and the raw request below is the
	// one that gets parked (a pause that ends mid-submit lets the job run normally).
	var holdRaw []byte
	var holdCarry *heldInternals
	// A job gofer submits on its own behalf to reach a session (UpdateExempt) is not
	// parked: it is short, and losing it is exactly the damage the pause is meant to
	// avoid (see UpdateExempt).
	pauseForUpdate := req.heldJobID == "" && s.UpdatePauseOwner() != "" && !req.UpdateExempt
	park := req.holdPending() || pauseForUpdate
	// AUTO-04b: a decision hook may turn this submit into a held one, so the request
	// as received is kept whenever one could run. Neither the approval re-entry (a
	// human already approved what the hooks shaped) nor a worker's re-entry of a job
	// the hub decided asks them again.
	askHooks := req.heldJobID == "" && !req.CredentialExternal && len(cfg.Server.DecisionHooks) > 0
	var received []byte
	if park || askHooks {
		b, err := json.Marshal(req)
		if err != nil {
			return JobResult{}, fmt.Errorf("marshal held request: %w", err)
		}
		received, holdCarry = b, captureHeldInternals(&req)
		if park {
			holdRaw = received
		}
	}

	// gofer-5foz: per-phase timing of this synchronous path; one warn when slow.
	tm := newPhaseTimer()
	timedJobID := ""
	defer func() {
		tm.report("job.submit_slow", submitSlowThreshold, "job_id", timedJobID, "project", req.ProjectKey, "agent", req.Agent)
	}()

	// Runner spelling first: everything below (remote classification, validate's
	// allowlist check, the runner registry lookup, the persisted row) keys on the
	// canonical name. See normalizeRunner.
	req.Runner = config.NormalizeRunnerName(req.Runner)
	req.SourceSessionID = strings.TrimSpace(req.SourceSessionID)
	req.FromSession = strings.TrimSpace(req.FromSession)
	if checkErr := normalizeCheckFields(&req); checkErr != nil {
		return JobResult{}, fmt.Errorf("%w: %s", ErrInvalidRequest, checkErr)
	}

	// E35: resolve a role preset BEFORE validate so the role-filled agent/project
	// are still allowlist-checked (and an empty agent does not fail validation
	// first). Explicit request fields always win over the preset's defaults.
	if err := resolveRole(cfg, &req); err != nil {
		return JobResult{}, err
	}

	// SUP-01 P5: render a task-book template into the request. It runs AFTER
	// resolveRole (a role may supply the project key the template is looked up in)
	// and BEFORE resolveVerify / validate, so a template default is itself validated
	// and the executed command, the Forward, request_json and the persisted row all
	// carry one decided prompt.
	tpl, err := s.renderTemplate(cfg, &req)
	if err != nil {
		return JobResult{}, err
	}
	applyTemplateMeta(&req, tpl)
	// A task book may have supplied the requirement: bound and tag it like a caller's.
	// The prompt's own <delivery-check> blocks join it here (the prompt keeps them),
	// and the length limit applies to the merged text.
	applyPromptCheckBlocks(&req)
	if checkErr := normalizeCheckFields(&req); checkErr != nil {
		return JobResult{}, fmt.Errorf("%w: %s", ErrInvalidRequest, checkErr)
	}
	// AUTO-04b: the job.submit decision hooks see the decided work (role and
	// template applied) before gofer's own sections and rules are added, and may
	// refuse it or make it more conservative. Their patch is carried onto the request
	// kept for a hold, so the approval re-entry describes the same work.
	if askHooks {
		patches, recs, err := s.decideSubmit(cfg, &req)
		if err != nil {
			return JobResult{}, err
		}
		req.decisions = recs
		if len(patches) > 0 && (req.holdPending() || park) {
			if holdRaw, err = patchReceived(received, patches); err != nil {
				return JobResult{}, err
			}
		}
	}
	// gofer-3nxa.4 / .3: the acceptance criteria and the 「交付约定」 section are appended
	// to the RENDERED prompt (a task book is part of the work description, these close
	// it), before the interactive first input is derived from it and before the rules
	// are prepended. The language is fixed HERE (design 2026-10-27-i18n-design.md §3),
	// so the text a worker appends later speaks the same language.
	if req.Language == "" {
		req.Language = string(cfg.LanguageFor(req.ProjectKey))
	}
	injectScheduleContext(cfg, &req)
	injectPromptSections(cfg, &req)
	// 常驻 job 的派发提示（design 2026-11-03-resident-job-child-wakeup-design.md 「范围」4）:
	// 只有拿得到提交权限的会话 job 才会派子 job，也就只有它需要这段。权限按 job 的 agent /
	// role 判定，与 job 凭据提交时用的是同一个 SubmitGrant。
	if req.Session {
		canSubmit, _ := s.SubmitGrantFor(req.Agent, req.Role)
		injectResidentDispatchSection(cfg, &req, canSubmit)
	}
	if req.Interactive && req.InitialInput == "" {
		req.InitialInput = interactiveInitialInput(req.Prompt)
	}

	// SUP-01 P2: resolve the verify step (argv + deadline) from the SAME cfg snapshot
	// BEFORE validate, so the admission gates, the Forward, request_json and the
	// persisted row all carry one decided pair — an executing machine (or a rerun)
	// never re-derives the project default. A verify/no_verify contradiction is
	// rejected here, while both are still visible.
	if err := resolveVerify(cfg, &req); err != nil {
		return JobResult{}, err
	}
	req.Secrets = normalizeSecretNames(req.Secrets)

	// gofer-9b1b: refuse the shapes a hold cannot cover before their own admission
	// checks run (role and template have filled the request by now), so the caller is
	// told to drop --hold rather than something else.
	if req.Hold {
		if err := checkHoldCombination(req); err != nil {
			return JobResult{}, err
		}
	}

	// A remote runner (peer-http OR ws-worker) forwards the original request to a
	// remote executor that resolves agent/cwd/command with its OWN config. The host
	// therefore skips local agent/cwd resolution for remote jobs (it still validates
	// the project, the agent allowlist and the runner allowlist).
	remote := IsRemoteRunner(cfg, req.Runner)
	if req.Steward && remote {
		return JobResult{}, fmt.Errorf("%w: the steward runs on the server's own machine", ErrInvalidRequest)
	}

	// JOB-10: expand the four binding levels (server → agent → project → this
	// request) into the job's final skill list from the SAME cfg snapshot, check every
	// name against the library, and stage the files for a worker-bound job. It runs
	// BEFORE validate and before the result dir exists, so an unknown skill name is a
	// rejected submit that creates nothing.
	//
	// CEILING ADMISSION (design 2026-10-18 §准入) runs BEFORE it, because staging a skill
	// for a worker-bound job is already a side effect: nothing is created, staged or locked
	// for a submit a ceiling refuses. It is the single point every submission path funnels
	// through (HTTP, timer, plan item, retry, hold approval), and the refusal is permanent
	// (ErrCeilingDenied), so a re-submission path terminates instead of retrying.
	// A missing runner is a malformed request, whoever asks: say so before the ceiling
	// judges the empty name (a caller with a ceiling used to get "runner "" is not in
	// the caller's ceiling", a permission error for a missing field).
	if req.Runner == "" {
		return JobResult{}, fmt.Errorf("%w: runner is required", ErrInvalidRequest)
	}
	if err := admitCeiling(cfg, req); err != nil {
		return JobResult{}, err
	}
	if err := s.resolveSkills(cfg, &req, remote); err != nil {
		return JobResult{}, err
	}

	// JOB-06①: same idea for the MANDATORY rules — the four-level union plus the
	// project's `.gofer/RULES.md`, checked against the size cap, rendered into
	// req.Prompt (so request_json owns the text the agent will read) and kept on the
	// request as the {name,sha256} list the row records. It runs BEFORE validate, so an
	// unknown rule or an over-limit set is a rejected submit that creates nothing.
	if err := s.resolveRules(cfg, &req, remote); err != nil {
		return JobResult{}, err
	}

	// MCP-06: the registry MCP servers this job is bound to — the same four-level
	// union, every name checked against the registry and the agent's ability to take
	// them, so a binding that cannot be honoured is a rejected submit.
	if err := resolveMCP(cfg, &req, remote); err != nil {
		return JobResult{}, err
	}

	tm.mark("resolve")
	if p, ok := cfg.Projects[req.ProjectKey]; ok {
		mergeProjectReadDirs(cfg, &req, p)
	}
	proj, err := s.validate(cfg, req, remote)
	if err != nil {
		return JobResult{}, err
	}
	if !remote {
		if err := resolveReadDirForRequest(cfg, proj, &req); err != nil {
			return JobResult{}, fmt.Errorf("invalid read_dirs: %w", err)
		}
	}
	// machine (only a local runner takes them) before anything is created, so a
	// missing variable is a refused submit that names it.
	if err := checkSecrets(cfg, proj, req, remote); err != nil {
		return JobResult{}, err
	}
	var secretEnv map[string]string
	var secretValues []string
	if !req.holdPending() {
		if secretEnv, secretValues, err = resolveSecrets(cfg, req.Secrets); err != nil {
			return JobResult{}, err
		}
	}
	tm.mark("validate")
	if req.AllowDetach {
		if req.Interactive || req.Session {
			return JobResult{}, fmt.Errorf("%w: allow_detach is only supported for non-interactive commands without --session", ErrInvalidRequest)
		}
		if !remote {
			if ac, ok := agent.ResolveAgent(cfg, req.Agent); ok && ac.Type == agent.TypeACPAgent {
				return JobResult{}, fmt.Errorf("%w: allow_detach is not supported for ACP agents", ErrInvalidRequest)
			}
		}
	}
	if req.Session {
		if remote && !isWorkerRunner(cfg, req.Runner) {
			return JobResult{}, fmt.Errorf("%w: %s", ErrInvalidRequest, i18n.T(s.notifyLang(req.ProjectKey), "job.errors.session_local_only"))
		}
		if req.Interactive || req.IdleTimeoutSec < 0 || req.MaxSessionSec < 0 {
			return JobResult{}, fmt.Errorf("%w: ACP session requires non-interactive mode and non-negative session timeouts", ErrInvalidRequest)
		}
		if !remote {
			ac, ok := agent.ResolveAgent(cfg, req.Agent)
			if !ok || ac.Type != agent.TypeACPAgent {
				return JobResult{}, fmt.Errorf("%w: session requires an acp-agent", ErrInvalidRequest)
			}
		}
		if req.Hosted && (req.IdleTimeoutSec > 0 || req.MaxSessionSec > 0) {
			return JobResult{}, fmt.Errorf("%w: a hosted session has no idle timeout or maximum length", ErrInvalidRequest)
		}
		if req.IdleTimeoutSec == 0 && !req.Hosted {
			req.IdleTimeoutSec = 1800
		}
	} else if req.Hosted {
		return JobResult{}, fmt.Errorf("%w: hosted requires a persistent session (session)", ErrInvalidRequest)
	}
	// SUP-01 C: a todo-attached submit resolves its plan from the todo (and refuses a
	// contradiction) BEFORE anything is persisted, so a bad linkage is a rejected
	// submit rather than a job that silently links nothing.
	if err := s.todoPlanForSubmit(&req); err != nil {
		return JobResult{}, err
	}
	// SUP-01 P3: resolve the failover plan from the SAME cfg snapshot (request >
	// project > agent) and freeze it on the request, so every link of the chain runs
	// the ONE list the root resolved. A job that IS a takeover inherits the plan it
	// was handed (json:"-" internal field) instead of re-reading a config that may
	// have changed while the chain was running.
	fallbackCands, fallbackSkipped := resolveFallbackCandidates(cfg, req.ProjectKey, req.Agent, req.FallbackAgents)
	fallback := &FallbackState{Candidates: fallbackCands}
	if req.Fallback != nil {
		fallback = req.Fallback
		fallbackSkipped = nil // the root already recorded what it dropped
	}
	if len(fallback.Candidates) == 0 {
		fallback = nil
	}
	// SUP-01 P3 (pre_dispatch): with server.agent_fallback.pre_dispatch on, an agent
	// that is currently degraded hands the job to the first candidate that is not,
	// BEFORE anything is dispatched. The row keeps the agent the caller asked for
	// (requested_agent) and an event says why.
	substitutedFrom := ""
	if cfg.AgentFallbackPreDispatch() {
		if to, depth := s.substituteDegradedAgent(fallback, req.RequestedAgent); to != "" {
			substitutedFrom = req.Agent
			req.Agent = to
			req.Fallback = &FallbackState{Candidates: fallback.Candidates, Depth: depth}
			fallback = req.Fallback
		}
	}
	req.Fallback = fallback

	// Preserve whether the caller explicitly chose --shared-dir/--exclusive-dir before
	// stamping the resolved three-state decision below. Repo-mode admission needs this
	// distinction; an internally resolved default is not an explicit declaration.
	explicitDirLockMode := req.ExclusiveDir != nil
	// JOB-11: resolve the same-directory lock decision ONCE, from the SAME cfg snapshot
	// that validated the request and AFTER any submit-time agent substitution (the
	// substituted agent's TYPE is what the default rule reads). Stamping it back onto
	// the request keeps one decided value on every surface: request_json, the persisted
	// row, the peer/worker forward and the executing machine.
	// A declared --lock asks for a lock, so it cannot be combined with an explicit
	// --shared-dir. Server-built continuations inherit their source's stamped
	// values and are not re-judged here.
	if len(req.LockPaths) > 0 && req.ExclusiveDir != nil && !*req.ExclusiveDir && req.ResumeSourceAgent == "" {
		return JobResult{}, fmt.Errorf("%w: --lock declares a directory lock and cannot be combined with --shared-dir", ErrInvalidRequest)
	}
	dirExclusive := resolveDirExclusive(cfg, &req)
	if !dirLockDecisionBelongsToExecutor(cfg, &req) {
		req.ExclusiveDir = &dirExclusive
	}

	// AUTO-05: same for the output-stall window — resolved from the SAME snapshot
	// (request > agent > server, exec jobs off unless asked) and stamped, so the
	// executing machine watches with the window this server decided instead of
	// re-deriving one from its own config.
	stallAgentType := ""
	if ac, ok := agent.ResolveAgent(cfg, req.Agent); ok {
		stallAgentType = ac.Type
	}
	stallSec := cfg.EffectiveStallTimeoutSec(req.Agent, stallAgentType, req.StallTimeoutSec, req.Interactive)
	req.StallTimeoutSec = &stallSec

	// JOB-11 (F12): same for the directory-lock WAIT cap — resolved from the SAME
	// snapshot and stamped, so a remote executor applies this server's policy instead of
	// re-deriving one from its own config (the rule ExclusiveDir/StallTimeoutSec follow).
	if req.LockWaitSec != nil && req.DirWaitMaxSec != nil && *req.LockWaitSec != *req.DirWaitMaxSec {
		return JobResult{}, fmt.Errorf("%w: lock_wait_sec conflicts with dir_wait_max_sec", ErrInvalidRequest)
	}
	requestedWait := req.LockWaitSec
	if requestedWait == nil {
		requestedWait = req.DirWaitMaxSec
	}
	if requestedWait != nil && *requestedWait < 0 {
		return JobResult{}, fmt.Errorf("%w: lock_wait_sec must be >= 0", ErrInvalidRequest)
	}
	if requestedWait != nil && *requestedWait == 0 && cfg.Server.DirLockAllowUnboundedWait != nil && !*cfg.Server.DirLockAllowUnboundedWait && !req.CredentialExternal {
		return JobResult{}, fmt.Errorf("%w: lock_wait_sec=0 is disabled by server.dir_lock_allow_unbounded_wait", ErrInvalidRequest)
	}
	dirWaitSec := cfg.EffectiveDirLockMaxWaitSec(requestedWait)
	req.DirWaitMaxSec = &dirWaitSec
	req.LockWaitSec = &dirWaitSec

	// bd h-aii-s9ck: resolve the job's deadline ONCE, from the SAME cfg snapshot as
	// validation (project ceiling > server ceiling > 1h default), BEFORE the entry /
	// forward are built. The running job (execute's ctx), the persisted row, the API
	// response and a remote dispatch then all carry one number, and a truncated
	// request is reported instead of silently clamped.
	timeout, timeoutClamped := admittedTimeout(cfg, &req)
	timeoutSec := int(timeout / time.Second)
	limitSec, limitSource := cfg.EffectiveMaxTimeout(req.ProjectKey)
	if timeoutClamped && req.StrictTimeout {
		return JobResult{}, fmt.Errorf("%w: timeout %ds exceeds the limit %ds set by %s (strict_timeout refuses to clamp)",
			ErrInvalidRequest, req.TimeoutSec, limitSec, config.TimeoutLimitKey(limitSource, req.ProjectKey))
	}
	if timeoutSec == 0 {
		limitSource = "" // no deadline (an interactive session): no ceiling applies
	}
	if len(req.EnvFiles) > 0 && (remote || req.Runner != builtinLocalRunner) {
		return JobResult{}, fmt.Errorf("%w: env_files are supported only for local runner jobs", ErrInvalidRequest)
	}

	// Attempt is 1-based: a first run (no engine-set attempt) is attempt 1 when the
	// job opts into retry (E24) OR belongs to a workflow, so the persisted attempt
	// numbering is meaningful. A plain non-retry job leaves it 0 (omitempty).
	if req.Attempt < 1 && (req.Retry != nil || req.WorkflowID != "") {
		req.Attempt = 1
	}

	// The baseline ends up in git arguments (base..HEAD): only a commit id is accepted.
	if req.BaselineSHA != "" && !baselineSHARe.MatchString(req.BaselineSHA) {
		return JobResult{}, fmt.Errorf("%w: baseline_sha must be a commit id", ErrInvalidRequest)
	}

	// An explicit title is the caller's own text: allow it generously (only the
	// auto-extracted default is kept short). A resumed job inherits its source's
	// title, so it is trimmed rather than rejected.
	if len([]rune(strings.TrimSpace(req.Title))) > TitleMaxRunes && req.ResumedFrom == "" {
		return JobResult{}, fmt.Errorf("%w: title must be at most %d characters", ErrInvalidRequest, TitleMaxRunes)
	}
	if r := []rune(strings.TrimSpace(req.Title)); len(r) > TitleMaxRunes {
		req.Title = string(r[:TitleMaxRunes])
	}
	if strings.TrimSpace(req.Title) == "" {
		req.Title = defaultJobTitle(req)
	}

	// Resolve the target worker for a worker runner when worker_id was not given
	// explicitly (P2: labels → auto-select, else the runner's configured default).
	// Done right after validate so the chosen id rides the Forward + JobResult.
	if err := s.selectTargetWorker(cfg, &req); err != nil {
		return JobResult{}, err
	}
	if req.Session && isWorkerRunner(cfg, req.Runner) {
		workerID := req.WorkerID
		if workerID == "" {
			workerID = cfg.Runners[req.Runner].WorkerID
		}
		if workerID != "" && s.workers != nil {
			if caps, online := s.workers.Candidate(workerID); online && caps.ProtocolKnown && caps.ProtocolVersion < wsproto.SessionJobMinProtocolVersion {
				return JobResult{}, fmt.Errorf("%w: %s", ErrInvalidRequest, i18n.T(s.notifyLang(req.ProjectKey), "job.errors.session_protocol", "worker", workerID, "version", caps.ProtocolVersion))
			}
		}
	}

	// N2 §B GATE-02: resolve the layered budget defaults (agent < project < request) into
	// the request NOW, so the Forward, request_json and the executing machine act on one
	// decided value; then refuse a budget the target worker's protocol cannot carry.
	resolveBudget(cfg, &req, remote)
	if err := s.checkBudgetWorker(cfg, req); err != nil {
		return JobResult{}, err
	}
	if err := s.checkPermissionTierWorker(cfg, req); err != nil {
		return JobResult{}, err
	}
	if err := s.checkHostedWorker(cfg, req); err != nil {
		return JobResult{}, err
	}
	if err := s.checkAllowDetachWorker(cfg, req); err != nil {
		return JobResult{}, err
	}
	if err := s.checkWorkflowStepWorker(cfg, req); err != nil {
		return JobResult{}, err
	}
	stampWorkflowStepLang(cfg, &req)

	// WT-01: resolve the project-level worktree_default into the request NOW, so the
	// Forward, request_json and the executing machine all act on one explicit
	// decision (a worker then never has to re-derive a default from its own config).
	req.Worktree = worktreeRequested(cfg, &req)
	if req.AllowDetach && (req.Worktree || req.Ref != "" || req.WorktreeFrom != "") {
		return JobResult{}, fmt.Errorf("%w: allow_detach cannot be combined with a worktree (including the project's worktree_default)", ErrInvalidRequest)
	}

	// GATE-01 S3: resolve the人工验收 request NOW (--review / the project's
	// require_review default / a workflow step's explicit override), so the Forward,
	// request_json and the persisted result all carry one decided value — the
	// executing side never has to re-derive a default from its own config.
	req.Review = reviewRequested(cfg, &req)

	// Resolve cwd to an absolute host dir inside the project root. Skipped for
	// remote jobs: the cwd is an opaque relative path the peer SafeJoins against
	// its own project root.
	var workDir string
	if !remote {
		workDir, err = project.SafeJoin(cfg.ExecPath(proj), req.Cwd)
		if err != nil {
			return JobResult{}, err
		}
	}
	if err := s.validateSourceSession(req, workDir, remote); err != nil {
		return JobResult{}, err
	}
	tm.mark("source_session")
	// gofer-3db4: who to tell when this job ends (an explicit --notify-session, else the
	// source session). Resolved and proven BEFORE any row exists: an unusable target
	// refuses the submit for a caller who named the flag, and is DROPPED (with a
	// job.notify_dropped event on the new job) for an internal producer.
	if err := s.inheritPlanNotify(&req); err != nil {
		return JobResult{}, err
	}
	notifyDrop, err := s.resolveNotifyRequest(&req)
	if err != nil {
		return JobResult{}, err
	}
	tm.mark("notify")
	// C5 idempotency: authenticate the request context first, then reuse the old job.
	// The approval re-entry of a held job would find ITSELF here, so it skips the check.
	if req.RequestID != "" && req.heldJobID == "" {
		if rec, ok, gerr := s.meta.GetJobByRequestID(req.RequestID); gerr != nil {
			return JobResult{}, gerr
		} else if ok {
			return s.reuseRequestJob(rec, req)
		}
	}
	// gofer-341t: an exclusive job that declared --scope but no --lock gets its directory
	// lock derived from the scope. Placed AFTER workDir/Worktree are known and BEFORE the
	// lock paths are resolved and the repo-mode check, so everything downstream (resolved
	// paths, held paths, repo mode, resume) sees the derived set as a declared one.
	// dirExclusive (decided above) is never revisited: the scope narrows a lock, it does
	// not decide whether there is one.
	var lockFallback *scopeLockFallback
	if !remote && dirExclusive && len(req.LockPaths) == 0 && !req.Worktree && len(cleanScope(req.Scope)) > 0 {
		paths, reason := scopeLockPathsForSubmit(context.Background(), cfg.ExecPath(proj), workDir, req.Scope)
		if reason == "" {
			req.LockPaths, req.LockSource = paths, "scope"
		} else {
			lockFallback = &scopeLockFallback{Reason: reason, Scope: cleanScope(req.Scope)}
		}
	}
	tm.mark("scope_lock")
	if !remote && len(req.LockPaths) > 0 {
		resolved := make([]string, 0, len(req.LockPaths))
		for _, rel := range req.LockPaths {
			path, pathErr := project.SafeJoin(cfg.ExecPath(proj), rel)
			if pathErr != nil {
				return JobResult{}, fmt.Errorf("invalid lock path %q: %w", rel, pathErr)
			}
			resolved = append(resolved, path)
		}
		req.ResolvedLockPaths = resolved
	}
	if !remote && proj.DirLockMode == "repo" && !req.ReadOnly && !req.Interactive && !req.Worktree &&
		len(req.LockPaths) == 0 && !explicitDirLockMode && req.ResumeSourceAgent == "" {
		roots := nestedGitRoots(context.Background(), workDir)
		if len(roots) > 0 {
			relRoots := make([]string, 0, len(roots))
			for _, root := range roots {
				rel, relErr := filepath.Rel(workDir, root)
				if relErr == nil {
					relRoots = append(relRoots, filepath.ToSlash(rel))
				}
			}
			return JobResult{}, fmt.Errorf("repo lock mode requires an explicit lock declaration for nested repositories (%s); use --lock <repo>, --shared-dir, or --exclusive-dir", strings.Join(relRoots, ", "))
		}
	}

	tm.mark("admit")

	// gofer-9b1b: every admission check has run and nothing has been created yet — the
	// hold point. A held submit parks here (holdJob); the approval re-entry must still
	// describe the work the human approved. gofer-dzv3: an update waiting for idle parks
	// at the same point, so the job is fully validated (the caller gets the same errors)
	// and still starts only when the update releases it.
	//
	// holdPending is re-read HERE rather than taken from the snapshot above: a submission
	// decision hook (AUTO-04b) may have turned this submit into a held one a few lines
	// up (it patches the request before the hold point), and such a job must wait for its
	// human — never for the update, which would run it unapproved.
	if req.holdPending() {
		return s.holdJob(cfg, proj, &req, workDir, holdRaw, holdCarry)
	}
	if park {
		if res, parked, err := s.parkForUpdate(cfg, proj, &req, workDir, holdRaw, holdCarry); parked {
			return res, err
		}
	}
	if req.held != nil && req.held.Digest != "" && holdDigest(&req) != req.held.Digest {
		return JobResult{}, ErrHoldDrift
	}

	// Result base dir + a collision-resistant job id; create the dir up front.
	// The host keeps a local result dir even for proxied jobs so its logs (mirrored
	// from the peer) and DB index entry stay queryable. An approved held job keeps the
	// id (and the dir) it was given when it was held.
	base, err := project.ResultBaseDir(cfg, req.ProjectKey, proj)
	if err != nil {
		return JobResult{}, err
	}
	if cfg.UsesDefaultResultPath(proj) {
		if err := project.EnsureGoferGitignore(cfg.ExecPath(proj)); err != nil {
			slog.Warn("job.gofer_gitignore_failed", "event", "job.gofer_gitignore_failed", "component", "job",
				"project_root", cfg.ExecPath(proj), "err", err)
		}
	}
	st := s.newStore(base)
	jobID := req.heldJobID
	if jobID != "" {
		if err := st.Ensure(jobID); err != nil && !errors.Is(err, os.ErrExist) {
			return JobResult{}, err
		}
	} else if jobID, err = s.createJobDir(st); err != nil {
		return JobResult{}, err
	}
	resultDir := st.Dir(jobID)
	// A worker's hub-dispatched job is nameable by its hub id from here on, so the events
	// recorded before the entry is published still reach the hub mirror.
	defer s.holdHubJobID(jobID, req.CredentialJobID)()
	// dropDir undoes the dir of a submit that will not run. A held job's dir predates
	// this submit and belongs to its row, so it stays.
	dropDir := func() {
		if req.heldJobID == "" {
			_ = os.RemoveAll(resultDir)
		}
	}
	timedJobID = jobID
	tm.mark("jobdir")

	// WT-01: `--worktree` runs the job in a managed git worktree of this checkout
	// (<top>/.worktrees/<name>, branch gofer/<job-id>) so parallel jobs stop
	// sharing one index. Created HERE — on the EXECUTING machine (serve-local, or the
	// worker's own job.Service, which re-enters this very function with runner=local)
	// — and only after the job's result dir exists, because the worktree dir is keyed
	// by job id. A remote (forwarding) submit skips it: the flag rides the Forward and
	// the peer creates the worktree against its own project root (设计 §二).
	var wt *worktreeRef
	// `ref:` (design 一·3) and `--worktree` are mutually exclusive: the first is a
	// detached checkout of ONE fixed commit that is thrown away when the job ends, the
	// second a branch meant to be delivered. A job that asked for both has not decided
	// what it produces, so it is refused instead of guessing.
	if req.Ref != "" && req.Worktree {
		dropDir()
		return JobResult{}, fmt.Errorf("%w: ref and worktree are mutually exclusive (ref checks out one commit in a temporary worktree)", ErrInvalidRequest)
	}
	if (req.Worktree || req.Ref != "") && !remote {
		wtOpts, oerr := worktreeOptionsFor(proj, &req, jobID)
		if oerr != nil {
			dropDir()
			return JobResult{}, oerr
		}
		// Each step inside carries its own budget: the light ones worktreeTimeout, `worktree add`
		// the project's (minutes-long) checkout budget. The outer context only has to outlive
		// them plus their cleanup (gofer-zbhd).
		wtCtx, wtCancel := context.WithTimeout(context.Background(), wtOpts.addTimeout()+2*worktreeTimeout)
		if req.Ref != "" {
			// `ref:` (design 一·3): the commit must be in THIS checkout before the temporary
			// worktree can be created — fetch it from the default remote when this machine
			// (typically a worker) has never seen it, and fail with the reason when the
			// remote does not have it either (D3: only pushed commits can be checked out
			// remotely). The fetch keeps the short worktreeTimeout: it is a network call, not
			// a checkout.
			fetchCtx, fetchCancel := context.WithTimeout(context.Background(), worktreeTimeout)
			ferr := fetchCommit(fetchCtx, s.notifyLang(req.ProjectKey), existingAncestor(workDir), req.Ref)
			fetchCancel()
			if ferr != nil {
				wtCancel()
				dropDir()
				return JobResult{}, ferr
			}
			wt, err = prepareTempWorktree(wtCtx, existingAncestor(workDir), jobID, req.Ref, wtOpts)
			if err == nil {
				s.stampCheckoutOwner(wtCtx, wt.Path)
			}
		} else {
			wt, err = prepareJobWorktree(wtCtx, workDir, jobID, req.WorktreeBase, wtOpts)
		}
		wtCancel()
		if err != nil {
			// No job was launched, so drop the just-created result dir (nothing else
			// references this id yet).
			dropDir()
			return JobResult{}, err
		}
		// Dependency links (2026-10-21 design 一) land BEFORE the job runs, so the agent
		// finds them from its first command. Best-effort by design: a missing source or a
		// refused link is an event, never a failed job.
		links := linkWorktreeDeps(wt, wtOpts.Links)
		// Keep only what was ACTUALLY linked: cleanup unlinks this list, not whatever the
		// project config says by then. An entry dropped from the config after the checkout
		// was created would otherwise be left for `git worktree remove --force` to follow
		// into the main checkout.
		wt.Links = links.Linked
		if len(links.Linked) > 0 || len(links.Skipped) > 0 {
			s.recordEvent(jobID, EventJobWorktreeLinks, map[string]any{
				"linked": links.Linked, "skipped": links.Skipped,
			})
		}
		if mapped, merr := wt.mapCwd(workDir); merr != nil {
			dropDir()
			return JobResult{}, merr
		} else {
			workDir = mapped
		}
	} else if !remote && req.WorktreeFrom != "" {
		// A continuation of a --worktree job runs inside that job's worktree (see
		// resumeCwd); it carries the same worktree so its commits, review and
		// delivery cover the branch instead of losing it (gofer-glyo). A worktree
		// that is gone refuses the submit (gofer-fi7f).
		if wt, err = s.continuationWorktree(req.WorktreeFrom, workDir); err != nil {
			dropDir()
			return JobResult{}, err
		}
	}

	tm.mark("worktree")

	// `ref:` temp checkout: from here until the job's ENTRY owns it, every early return
	// below must not leave it behind — the entry hands it to cleanupTempWorktree when the
	// job ends, and a submit that stops before launching has no such owner (gofer-bgkk:
	// those checkouts used to wait for the next startup sweep instead).
	checkoutOwned := false
	if wt != nil && wt.Temp {
		defer func() {
			if checkoutOwned {
				return
			}
			ctx, cancel := context.WithTimeout(context.Background(), worktreeTimeout)
			defer cancel()
			if rerr := removeTempCheckout(ctx, wt); rerr != nil {
				slog.Warn("job.temp_checkout_left", "event", EventJobTempCheckoutLeft, "component", "job",
					"job_id", jobID, "path", wt.Path, "err", rerr)
			}
		}()
	}

	// Marshal the original request for audit / re-submit. It rides along on the
	// entry's result so every persist (queued/running/terminal) carries it into the
	// jobs.request_json column (SP5: replaces the on-disk request.json file).
	reqJSON, err := json.Marshal(req)
	if err != nil {
		return JobResult{}, fmt.Errorf("marshal request: %w", err)
	}

	// JOB-10 (决策 1, 2026-09-23): the prompt the job RUNS with — the caller's text
	// with the mounted-skills list in front of it — is assembled HERE, by the machine
	// that mounts the files, so every path in the list is one this machine can read.
	// The old design rendered it at submit with a {{skills_dir}} placeholder for the
	// executing machine to substitute, which handed a protocol-9 worker a list of
	// files it was never given (决策 1) and a peer-http job a list of paths no peer
	// could read (决策 2). request_json was marshalled above and keeps req.Prompt, so
	// audit/rerun replay the caller's ask rather than one machine's result dir.
	prompt := req.Prompt
	var injected string
	switch {
	case len(req.Skills) == 0:
	case remote && isWorkerRunner(cfg, req.Runner):
		// hub → worker: the WORKER renders the list, in its own Submit, after its
		// result dir exists — this machine only decided the binding and staged the
		// bytes (they ride the uploads with Base=result_dir).
	case remote:
		// peer-http (决策 2): a peer's transport carries no files and this hub knows
		// nothing about its paths, so a peer job mounts nothing and lists nothing. The
		// job still runs; the omission goes on its timeline instead of failing it.
		s.recordEvent(jobID, EventJobSkillsSkipped, map[string]any{
			"reason": "peer_runner", "names": req.Skills, "count": len(req.Skills),
		})
	default:
		// JOB-06①: the manifest goes AFTER the injected rules section — rules are the
		// frame, the skills list is content — so insertSkillsManifest locates the
		// section structurally instead of putting the list above it.
		injected = s.skillsPromptPrefix(&req, resultDir)
	}
	// CFG-16: the declared-tools section follows the skills list, by the same rule —
	// only the machine that runs the job knows what is installed on it, so a remote
	// (forwarding) submit renders nothing and the worker's own Submit renders its own.
	if !remote {
		injected += toolsPromptSection(cfg, &req)
	}
	prompt = insertSkillsManifest(prompt, injected)

	// gofer-s2er: the limit this job actually has and the moment it expires — resolved ONCE
	// (from the same ADMITTED timeout the row persists, i.e. after the project ceiling) and
	// used for both the prompt's last line and the gofer metadata env, so the line and the
	// variables can never disagree. It runs HERE, on the side that composes the prompt for
	// this job (the hub for a dispatched job carries it in Forward.Prompt, the worker's own
	// re-entry must not add a second), and BEFORE the runner branch so both cases get it.
	// gofer-drlm: the prompt line quotes the DURATION only — the absolute end is the moment
	// execution starts, and execute re-derives GOFER_JOB_DEADLINE from there (a prompt is
	// written once, here, but a job can queue for a long time before it runs).
	limit := jobTimeLimit(s.nowFn(), timeout, &req, 0)
	prompt = appendJobDeadlineLine(cfg, &req, prompt, limit)

	// JOB-06①: the injected-rules receipt. The result dir exists by now, so the event
	// can be recorded against the job; the DECISION (names, bytes) was taken in
	// resolveRules and is only reported here.
	if len(req.ruleRefs) > 0 {
		names := make([]string, 0, len(req.ruleRefs))
		for _, ref := range req.ruleRefs {
			names = append(names, ref.Name)
		}
		s.recordEvent(jobID, EventJobRulesInjected, map[string]any{
			"names": names, "bytes": req.ruleBytes,
		})
	}
	if req.rulesSkipped != "" {
		s.recordEvent(jobID, EventJobRulesSkipped, map[string]any{"reason": req.rulesSkipped})
	}

	run, runReq, sessionID, err := s.buildSubmitRunRequest(submitRunInput{
		cfg:          cfg,
		proj:         proj,
		req:          req,
		remote:       remote,
		jobID:        jobID,
		workDir:      workDir,
		resultDir:    resultDir,
		prompt:       prompt,
		timeout:      timeout,
		timeoutSec:   timeoutSec,
		limit:        limit,
		wt:           wt,
		secretEnv:    secretEnv,
		secretValues: secretValues,
	})
	if err != nil {
		return JobResult{}, err
	}
	snapshot, err := s.publishAndDispatchJob(submitDispatchInput{
		cfg:             cfg,
		proj:            proj,
		req:             req,
		remote:          remote,
		jobID:           jobID,
		workDir:         workDir,
		resultDir:       resultDir,
		reqJSON:         reqJSON,
		timeout:         timeout,
		timeoutSec:      timeoutSec,
		timeoutClamped:  timeoutClamped,
		limitSource:     limitSource,
		stallSec:        stallSec,
		dirWaitSec:      dirWaitSec,
		dirExclusive:    dirExclusive,
		wt:              wt,
		st:              st,
		run:             run,
		runReq:          runReq,
		sessionID:       sessionID,
		secretValues:    secretValues,
		substitutedFrom: substitutedFrom,
		fallback:        fallback,
		fallbackSkipped: fallbackSkipped,
		lockFallback:    lockFallback,
		notifyDrop:      notifyDrop,
		dropDir:         dropDir,
		tm:              tm,
	})
	if err != nil {
		return JobResult{}, err
	}
	// The entry owns the temporary checkout from now on: its finish path removes it.
	checkoutOwned = true
	return snapshot, nil
}
