package job

import (
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"time"

	"github.com/inhere/gofer/internal/agent"
	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/runner"
	"github.com/inhere/gofer/internal/store"
	"github.com/inhere/gofer/internal/util"
)

type submitRunInput struct {
	cfg          *config.Config
	proj         config.ProjectConfig
	req          JobRequest
	remote       bool
	jobID        string
	workDir      string
	resultDir    string
	prompt       string
	timeout      time.Duration
	timeoutSec   int
	limit        jobLimit
	wt           *worktreeRef
	secretEnv    map[string]string
	secretValues []string
}

func (s *Service) buildSubmitRunRequest(in submitRunInput) (runner.Runner, runner.Request, string, error) {
	cfg, proj, req, remote := in.cfg, in.proj, in.req, in.remote
	jobID, workDir, resultDir, prompt := in.jobID, in.workDir, in.resultDir, in.prompt
	timeout, timeoutSec, limit, wt := in.timeout, in.timeoutSec, in.limit, in.wt
	secretEnv, secretValues := in.secretEnv, in.secretValues

	run := s.runner(req.Runner)
	if run == nil {
		return nil, runner.Request{}, "", fmt.Errorf("runner %q is not available", req.Runner)
	}
	// WEB-03 T0: 仅【本机执行】的 interactive job 路由本机 pty runner。worker 远端
	// interactive 保持 worker runner(forward)，pty 在 worker 侧选(P2)。同一份代码在
	// serve 与 worker 都跑：worker 的 handleDispatch 强制 runner=local → !remote → 命中 pty。
	if req.Interactive && !remote {
		if pr := s.runner(builtinPtyRunner); pr != nil {
			run = pr
		}
	}
	// sessionID is the底层 agent CLI 会话标识 bound to this job (session-capture).
	// For a local cli-agent with a SessionInject template (claude) it is generated
	// here and injected into argv so gofer knows it immediately (模式①注入). An
	// explicit req.SessionID (resume path, P2) wins over injection — the job reuses
	// that exact id and capture (T1.4) is suppressed. Empty for codex (captured at
	//终态, T1.4) and for jobs whose agent supports neither.
	var sessionID string

	// Build the runner request. Remote jobs carry the ORIGINAL request in Forward
	// and leave Command/Args/WorkDir unset; local jobs resolve the executable form
	// (exec uses req.Cmd; cli-agent renders the prompt with cwd/job_id/result_dir).
	runReq := runner.Request{JobID: jobID, WorkDir: workDir}
	runReq.LockPaths = req.ResolvedLockPaths
	// XFER-01 X2: the file steps run where the job runs. For a LOCAL job that is this
	// machine (it places the uploads in workDir before the agent and matches the
	// collect globs there); a remote job's copies ride the Forward below instead.
	runReq.Uploads = xferUploadsToRunner(req.Uploads)
	runReq.Collect = req.Collect
	// JOB-10: the skills the executing machine must mount, and whether they are
	// already FINAL (a dispatched job must not re-union its own config's bindings).
	runReq.Skills = req.Skills
	runReq.SkillsResolved = req.SkillsResolved
	runReq.Interactive = req.Interactive
	runReq.Cols = req.Cols
	runReq.Rows = req.Rows
	// SUP-01 P2: the resolved verify step rides the request the job service executes
	// with, so the step runs on this machine in the job's own WorkDir/Env; a remote
	// job's copy of the same pair rides the Forward instead (see Forward.Verify).
	runReq.Verify = req.Verify
	runReq.VerifyTimeoutSec = req.VerifyTimeoutSec
	// Path B priming (session relay §9.1 B): the takeover job's first message is
	// typed into the pty once its terminal settles. The quiet window is resolved
	// HERE, from the same config snapshot as every other admitted value, so a
	// dispatched worker (Forward below) uses the window this server decided rather
	// than re-deriving one from its own config.
	runReq.InitialInput = req.InitialInput
	runReq.InitialInputQuietMs = req.InitialInputQuietMs
	runReq.Stdin = req.Stdin
	runReq.AllowDetach = req.AllowDetach
	if req.InitialInput != "" && runReq.InitialInputQuietMs == 0 {
		runReq.InitialInputQuietMs = cfg.EffectiveSessionTakeoverInputDelayMs()
	}
	if remote {
		runReq.Forward = remoteForward(req, prompt, timeoutSec, runReq)
		if req.Session && isWorkerRunner(cfg, req.Runner) {
			// First turn of a worker session: the stage-flow line (a resumed session may already be on a flow).
			runReq.Forward.Prompt = s.teamNote(req.ProjectKey, jobID, req.SessionID) + s.stageNote(req.ProjectKey, jobID, req.SessionID) + runReq.Forward.Prompt
		}
		// gofer-e2x7: a worker mirrors its acp.jsonl into this host job's result dir.
		runReq.ResultDir = resultDir
		// Bridge the peer's running-job interactions (P9) onto this host job.
		runReq.Interactions = remoteInteractionSink{s: s, jobID: jobID}
		// SEC-01: mint the credential the EXECUTING worker will inject as
		// GOFER_JOB_TOKEN. It travels on the Forward (which the ws-worker runner projects
		// onto the dispatch frame); a worker below the credential protocol never receives
		// it, runs the job without one and gets job.credential_skipped recorded against
		// this host job. Minted only for the ws-worker transport — peer-http posts the
		// Forward to another gofer, and a credential minted here must not leave this hub
		// (Forward.JobToken is deliberately not serialisable), so a peer job simply runs
		// without one.
		if isWorkerRunner(cfg, req.Runner) {
			kind, planID := jobCredentialIdentity(req)
			if tok, terr := s.issueJobToken(jobID, kind, planID, timeout); terr != nil {
				slog.Warn("job credential: issue for dispatch", "job_id", jobID, "err", terr)
			} else {
				runReq.Forward.JobToken = tok
			}
		}
	} else {
		// Resolve the agent from the SAME cfg snapshot the request was validated
		// against (BuildFrom/ResolveAgent, not the agent registry): going through the
		// registry re-reads its own config pointer, so a Reload landing between
		// validate and here produced a job that passed the OLD policy but executed the
		// NEW agent's command (mixed config state). ac is resolved once and reused by
		// every argv-injection below for the same reason.
		// MCP-06: prepare the bound MCP servers for this agent (design §3.4) before the
		// argv is built — a claude-json agent's fragment names the config file written
		// here, and a continuation's prebuilt argv has a slot for the fragment.
		mcpInj, mcpFragment, merr := s.prepareMCP(cfg, req, resultDir)
		if merr != nil {
			return nil, runner.Request{}, "", merr
		}
		buildCmd := req.Cmd
		if req.ResumeSourceAgent != "" {
			buildCmd = agent.SpliceMCPArgs(req.Cmd, agent.Render(mcpFragment, agent.Vars{MCPConfigFile: mcpInj.ConfigFile}))
		}
		resolved, berr := agent.BuildFrom(cfg, req.Agent, prompt, buildCmd, agent.Vars{
			Cwd:       workDir,
			JobID:     jobID,
			ResultDir: resultDir,
		}, agent.BuildOptions{AllowEmptyPrompt: req.Interactive || req.Session, Interactive: req.Interactive, AgentArgs: req.AgentArgs, ReadOnly: req.ReadOnly, Model: req.Model, FromSession: req.FromSession, Budget: buildBudget(req),
			MCPArgs: mcpFragment, MCPConfigFile: mcpInj.ConfigFile})
		if berr != nil {
			return nil, runner.Request{}, "", berr
		}
		ac, acOK := agent.ResolveAgent(cfg, req.Agent)
		runReq.Command = resolved.Command
		runReq.Args = resolved.Args
		if acOK && req.Interactive {
			runReq.ExitKeys = append([]string(nil), ac.ExitKeys...)
			if ac.ExitGraceSec != nil {
				runReq.ExitGraceSec = *ac.ExitGraceSec
			}
			if len(ac.SessionInject) == 0 {
				runReq.SessionStoreGlob = ac.SessionStoreGlob
				runReq.SessionStoreIDRegex = ac.SessionStoreIDRegex
			}
		}
		// ACP-01: an acp-agent's local execution is the ACP client runner, not a
		// plain child process — the prompt travels over the protocol, so the local
		// runner would exec an agent that never receives it. The runner is selected
		// by key (like the pty runner) but is REQUIRED: silently falling back to the
		// local runner would run a promptless agent process.
		if acOK && ac.Type == agent.TypeACPAgent {
			ar := s.runner(builtinACPRunner)
			if ar == nil {
				return nil, runner.Request{}, "", fmt.Errorf("%w: agent %q (acp-agent) requires the acp runner", ErrInvalidRequest, req.Agent)
			}
			run = ar
			runReq.ACP = acpRequest(cfg, ac, req, prompt, resultDir)
			runReq.Mask = secretMaskFunc(secretValues) // gofer-mmh0: acp.jsonl never carries a granted secret
			runReq.ACP.MCPServers = mergeACPMCP(runReq.ACP.MCPServers, mcpInj.ACP)
			// GATE-01: the approval gate asks THROUGH this job's interaction surface
			// (the card lands in web/CLI/MCP exactly like any other interaction, and a
			// worker's local job mirrors it up to the hub).
			runReq.Approvals = approvalSink{s: s, jobID: jobID}
		}
		// 模式①注入(session-capture §5.1): the resolved agent has a SessionInject
		// template (claude --session-id) → generate a uuid now and append the rendered
		// inject args to argv, so gofer knows the session id without parsing output.
		if acOK && len(ac.SessionInject) > 0 {
			sessionID = newUUID()
			runReq.Args = append(runReq.Args, agent.Render(ac.SessionInject, agent.Vars{SessionID: sessionID})...)
		}
		// E35 system_inject: agent configured a SystemInject template AND the request
		// carries a system prompt (set directly or filled from a role preset) → render
		// {{system_prompt}} and append to argv (e.g. claude --append-system-prompt <p>).
		// Independent of SessionInject (distinct flags, order-free); argv stays
		// element-wise (SR403, no shell join).
		if acOK && len(ac.SystemInject) > 0 && req.SystemPrompt != "" {
			runReq.Args = append(runReq.Args, agent.Render(ac.SystemInject, agent.Vars{SystemPrompt: req.SystemPrompt})...)
		}
		// gap①(issue 7z6j) codex MCP env 注入: for a codex agent carrying job/role env
		// (e.g. --role supervisor → GOFER_AGENT_ROLE=supervisor), ALSO push that env onto
		// the gofer MCP child codex spawns via `-c mcp_servers.<name>.env.<KEY>=<VALUE>`.
		// codex starts MCP stdio servers with a sanitised env that does NOT inherit the
		// codex process env (runReq.Env below), so the MCP child would otherwise never see
		// role.env. McpEnvInjectArgs no-ops for non-codex agents and for empty env, so plain
		// codex jobs and other agents are unaffected. Only req.Env (job/role env) is routed
		// here — the MCP token stays in codex config.toml and never enters the rendered
		// command (SR403). Distinct from SystemInject (own override path); argv stays
		// element-wise (SR403, no shell join).
		if acOK {
			runReq.Args = append(runReq.Args, agent.McpEnvInjectArgs(ac, req.Env)...)
		}
		// 嵌套仓（add_dir_args）：agent 声明了该片段、且 job 的 cwd 落在与项目根不同的 git
		// 仓里时，把项目根作为 {{dir}} 追加（判据见 adddir.go）。只有本机执行在这里构建 argv，
		// 远端 job 的 argv 由执行侧自己的 Submit 渲染，拿到的就是执行机上的项目根。
		if acOK {
			runReq.Args = append(runReq.Args, readDirArgs(ac, req.ReadDirs)...)
			runReq.Args = append(runReq.Args, addDirArgs(cfg, proj, ac, workDir)...)
		}
		secretMap, err := LoadEnvFilesMap(req.EnvFiles, cfg, proj)
		if err != nil {
			return nil, runner.Request{}, "", err
		}
		// Layer env_files under agent-config env and per-job env. The env_files
		// values only enter runReq.Env; they are never copied back into req.Env, so
		// request_json/API responses keep only the non-sensitive file declarations.
		// Precedence low→high:
		// os.Environ < env_files < agent.env < inherited resume env < job.env < gofer metadata.
		// Inject gofer-owned job metadata env so ANY job type (exec or cli-agent)
		// can locate its result dir / cwd / id. exec argv is executed verbatim
		// (no {{result_dir}} templating, unlike cli-agent args) — env is the only
		// channel an exec wrapper has to find <result_dir> for writing E1 artifacts
		// / E6 result.json. Set on the worker/peer side too (they run this same
		// local branch), so remote exec jobs get the executor-local paths.
		// gofer-s2er: a job with a limit also learns it here (GOFER_JOB_TIMEOUT_SEC /
		// GOFER_JOB_DEADLINE, from the limit resolved above) — the executing machine's own
		// start time is the base, so a dispatched job's variables are computed HERE, on the
		// machine that runs it, and not on the hub that wrote its prompt line.
		// gofer-drlm: execute re-derives both variables once the last queue is behind the job
		// (that is the start the agent should count from); the values set here are only the
		// pre-run shape of the same limit.
		// A continuation carrier (ResumeSourceAgent) layers the SOURCE agent's env and the
		// source job's own env between agent.env and the request's explicit env, so the
		// resumed CLI sees the same HOME / model / credentials as the first turn. They
		// are resolved here and only enter runReq.Env (resume_env.go).
		agentEnv := util.MergeEnv(resolved.Env, resumeAgentEnv(cfg, req))
		inherited := s.resumeInheritedEnv(req)
		// A worker re-entry names the HUB's job id here (CredentialJobID): the credential the
		// job carries belongs to that job, not to this machine's local one.
		envJobID := jobID
		if req.CredentialJobID != "" {
			envJobID = req.CredentialJobID
		}
		runReq.Env = goferJobEnv(util.MergeEnv(util.MergeEnv(util.MergeEnv(secretMap, agentEnv), inherited), req.Env), envJobID, workDir, resultDir, limit)
		// MCP-06: secret values for the bound MCP servers live only in the agent
		// process's environment (never in argv, request_json or a file).
		if len(mcpInj.Env) > 0 {
			runReq.Env = util.EnvWith(runReq.Env, mcpInj.Env)
		}
		// JOB-06②: the granted secrets, under the names the project's jobs expect.
		if len(secretEnv) > 0 {
			runReq.Env = util.EnvWith(runReq.Env, secretEnv)
		}
		s.recordPermissionTier(jobID, cfg, req)
		if len(req.MCP) > 0 {
			s.recordEvent(jobID, EventJobMCPInjected, map[string]any{"servers": req.MCP, "notes": mcpInj.Notes})
		}
		// SEC-01: this job's environment-privacy decision. The denylist strips inherited
		// credentials from the child's environment (each runner applies it through
		// util.EnvironWithout) and the PROJECT's allow list re-admits the ones an operator
		// deliberately keeps. Resolved here, from the same config snapshot as the rest of
		// admission, and carried on the request so the machine that actually spawns the
		// child (a worker's own job.Service) applies exactly this decision.
		runReq.EnvDeny = append(effectiveJobEnvDeny(cfg), req.EnvDenyExtra...)
		runReq.EnvAllow = proj.JobEnvAllow
		s.recordEnvAllowedEvents(jobID, runReq.EnvAllow, runReq.EnvDeny)
		// SEC-01: and the job's OWN credential, injected so the job can still reach this
		// hub now that the inherited server token is gone. A hub-local job is minted one
		// here — before execute starts — while a dispatched job already carries the hub's
		// token and must not mint a second, unrevokable one (CredentialExternal).
		// W2b: the steward's marker is durable (steward_jobs) BEFORE its credential is minted,
		// so a recovered resident session finds it again.
		if req.Steward {
			if merr := s.meta.MarkStewardJob(jobID); merr != nil {
				return nil, runner.Request{}, "", merr
			}
		}
		runReq.Env = util.EnvWith(runReq.Env, s.jobCredentialEnv(cfg, jobID, req, sessionCredentialTTL(req, timeout)))
		// A bare `gofer` program (the tracker-sync job, `job run -- gofer …`) means the gofer
		// running this job. The program is resolved against THIS process's PATH, not the
		// child's, and Windows refuses a hit found relative to the job's cwd.
		runReq.Command = selfProgram(runReq.Command, runReq.Env)
		if req.Steward {
			if serr := applyStewardRun(&runReq); serr != nil {
				return nil, runner.Request{}, "", fmt.Errorf("%w: %v", ErrInvalidRequest, serr)
			}
		}
		// gofer-sh7r: the mailbox's resident 收件会话 gets the gofer MCP (so the mailbox
		// tools are there) and the marker the acp gate auto-allows a letter's answer on.
		if req.MailResident {
			applyMailResidentRun(&runReq)
		}
		// gofer_ask: a resident ACP session can put a question to the person watching it.
		if wantsGoferAsk(req) {
			applyGoferAskRun(&runReq)
		}
		// MCP-05 阶段 B: a LEADER job tells its agent process (and the gofer MCP child
		// that process spawns) which plan it leads, so the MCP surface can narrow itself
		// to the leader tool whitelist. Server-set from the request's marker (which is
		// never on the wire), and only for a leader job: an ordinary job carries no such
		// variable at all.
		if req.LeaderOfPlan != "" {
			runReq.Env = util.EnvWith(runReq.Env, map[string]string{
				goferLeaderPlanEnv: req.LeaderOfPlan,
			})
		}
		// JOB-10: the mount root, so an agent (or a wrapper script) can find the
		// skills without parsing the prompt list. Set only when something is mounted —
		// an always-present var would point at a directory that does not exist.
		if len(req.Skills) > 0 {
			runReq.Env = util.EnvWith(runReq.Env, map[string]string{
				goferSkillsDirEnv: filepath.Join(resultDir, skillsDirName),
			})
		}
		// WT-01: the job also learns WHERE its worktree/branch/base are. Applied after
		// goferJobEnv so a user-supplied Env key can never shadow them (same rule as
		// the gofer metadata vars).
		if wt != nil {
			runReq.Env = wt.worktreeEnv(runReq.Env)
		}
	}
	// An explicit req.SessionID (resume path, P2) wins over auto-injection and is
	// honoured for both local and remote branches: the job binds to that exact
	// session id and capture (T1.4) is suppressed (entry.result.SessionID non-empty).
	if req.SessionID != "" {
		sessionID = req.SessionID
	}


	return run, runReq, sessionID, nil
}

type submitDispatchInput struct {
	cfg             *config.Config
	proj            config.ProjectConfig
	req             JobRequest
	remote          bool
	jobID           string
	workDir         string
	resultDir       string
	reqJSON         []byte
	timeout         time.Duration
	timeoutSec      int
	timeoutClamped  bool
	limitSource     string
	stallSec        int
	dirWaitSec      int
	dirExclusive    bool
	wt              *worktreeRef
	st              store.Store
	run             runner.Runner
	runReq          runner.Request
	sessionID       string
	secretValues    []string
	substitutedFrom string
	fallback        *FallbackState
	fallbackSkipped []fallbackSkip
	lockFallback    *scopeLockFallback
	notifyDrop      *droppedNotify
	dropDir         func()
	tm              *phaseTimer
}

func (s *Service) publishAndDispatchJob(in submitDispatchInput) (JobResult, error) {
	cfg, proj, req, remote := in.cfg, in.proj, in.req, in.remote
	jobID, workDir, resultDir, reqJSON := in.jobID, in.workDir, in.resultDir, in.reqJSON
	timeout, timeoutSec, timeoutClamped, limitSource := in.timeout, in.timeoutSec, in.timeoutClamped, in.limitSource
	stallSec, dirWaitSec, dirExclusive, wt := in.stallSec, in.dirWaitSec, in.dirExclusive, in.wt
	st, run, runReq, sessionID := in.st, in.run, in.runReq, in.sessionID
	secretValues, substitutedFrom, fallback, fallbackSkipped := in.secretValues, in.substitutedFrom, in.fallback, in.fallbackSkipped
	lockFallback, notifyDrop, dropDir, tm := in.lockFallback, in.notifyDrop, in.dropDir, in.tm

	// WT-01: flat the managed worktree (nil for a plain job) onto the result row —
	// the deliverable location is known from the moment the worktree exists, so even a
	// job that dies before its terminal capture advertises where its branch lives.
	var wtPath, wtBranch, wtBase string
	var wtLinks []string
	if wt != nil {
		wtPath, wtBranch, wtBase = wt.Path, wt.Branch, wt.BaseSHA
		wtLinks = wt.Links
	}
	// SUP-01 P3: whether the row should carry a requested_agent — the caller's own
	// agent when this submit substituted it, or the chain root's when this job is a
	// takeover. A plain job keeps it empty ("ran exactly what was asked").
	requestedAgent := req.RequestedAgent
	if substitutedFrom != "" {
		requestedAgent = substitutedFrom
	}

	now := s.nowFn().Unix()
	startedAt := now
	if remote {
		// Remote execution has not started when the host publishes the queued row;
		// the worker/peer supplies the real timestamp after its own queue clears.
		startedAt = 0
	}
	// ResumeSourceAgent stays an internal admission marker. Only an exec carrier
	// needs a separate persisted display identity; ACP runs under its own agent.
	resumeDisplayAgent := ""
	if req.Agent == agent.ExecAgentKey && req.ResumedFrom != "" {
		resumeDisplayAgent = req.ResumeSourceAgent
	}
	var sessionCommands chan runner.SessionCommand
	if req.Session && !remote {
		sessionCommands = make(chan runner.SessionCommand, 1)
	}
	var heldLockPaths []string
	if req.Session && dirExclusive && wt == nil {
		heldLockPaths = append([]string(nil), req.ResolvedLockPaths...)
		if len(heldLockPaths) == 0 {
			heldLockPaths = []string{workDir}
		}
	}
	entry := &jobEntry{
		store:           st,
		done:            make(chan struct{}),
		wt:              wt,
		baselineSHA:     req.BaselineSHA,
		secretValues:    secretValues,
		sessionCommands: sessionCommands,
		hubJobID:        req.CredentialJobID,
		result: JobResult{
			ID:                jobID,
			ProjectKey:        req.ProjectKey,
			Agent:             req.Agent,
			ResumeAgent:       resumeDisplayAgent,
			Runner:            req.Runner,
			Messenger:         req.MessengerMeta,
			Interactive:       req.Interactive,
			Model:             req.Model,
			FromSession:       req.FromSession,
			Acceptance:        req.Acceptance,
			CheckPrompt:       req.CheckPrompt,
			CheckPromptSource: req.CheckPromptSource,
			Scope:             req.Scope,
			// gofer-3nxa.2: decided by injectPromptSections above.
			KnowledgeCapture: req.KnowledgeCapture,
			Budget:           req.Budget,
			ReadDirs:         req.ReadDirs,
			AllowDetach:      req.AllowDetach,
			// bd h-aii-0ql3：只读是 job 的持久属性（jobs.read_only），resume 继承、show/web 可见。
			ReadOnly: req.ReadOnly,
			// JOB-10: the decided skill bindings (jobs.skills_json) — the row answers
			// "which rules did this run have" without re-reading a config that may have
			// changed since.
			Skills: req.Skills,
			// MCP-06: the bound MCP server names (jobs.mcp_json).
			MCP: req.MCP,
			// JOB-06①: the injected rules with the sha256 of each text (jobs.rules_json),
			// so the row answers "which discipline — and which version of it — did this
			// run carry?" after the library changed. The prompt itself (request_json)
			// says what the agent actually read.
			Rules: req.ruleRefs,
			// JOB-11：同 cwd 独占决策（jobs.dir_exclusive）——提交期定死，show/web 与
			// 事后排查据此回答"这次运行当初是否（被允许）独占这棵工作树"。
			DirExclusive:  dirExclusive,
			LockPaths:     req.LockPaths,
			LockSource:    req.LockSource,
			HeldLockPaths: heldLockPaths,
			// GATE-01 S3：人工验收同样是 job 的持久属性（jobs.require_review），决定
			// finish 是落 done 还是 needs_review，resume 继承、show/web 可见。
			RequireReview: req.Review,
			// MCP-05 阶段 B：leader job 的 plan 标记（jobs.leader_of_plan）。服务端盖章，
			// 客户端不可设（json:"-"），重启后仍在行上——唤醒规则与验收闸门都读它。
			LeaderOfPlan: req.LeaderOfPlan,
			// bd h-aii-s9ck: the deadline this job actually runs under, plus the
			// clamp report (requested > ceiling) so it is never a silent truncation.
			TimeoutSec:          timeoutSec,
			RequestedTimeoutSec: req.TimeoutSec,
			TimeoutClamped:      timeoutClamped,
			TimeoutLimitSource:  limitSource,
			TimeoutLimitKey:     config.TimeoutLimitKey(limitSource, req.ProjectKey),
			Session:             req.Session,
			Hosted:              req.Hosted,
			IdleTimeoutSec:      req.IdleTimeoutSec,
			MaxSessionSec:       req.MaxSessionSec,
			Title:               req.Title,
			WorkerID:            req.WorkerID,
			Status:              StatusQueued,
			Cwd:                 workDir,
			ResultDir:           resultDir,
			StartedAt:           startedAt,
			// gofer-drlm：这一行被接受、开始排队等槽位/目录锁的时刻；StartedAt 是真正开跑的时刻，
			// 两者之差就是「排队 X」（排队时间不计入执行时限，F12）。
			QueuedAt:        now,
			RequestJSON:     string(reqJSON),
			CallerID:        req.CallerID,
			OriginCaller:    req.OriginCaller,
			ScheduleID:      req.ScheduleID,
			ScheduleTrigger: req.ScheduleTrigger,
			SourceSessionID: req.SourceSessionID,
			// gofer-3db4: the decided end-notification (request_json carries it; the
			// snapshot fields are what the terminal notify reads).
			Notify:        req.Notify,
			NotifySession: req.NotifySession,
			RequestID:     req.RequestID,
			Tags:          req.Tags,
			// 工作流(job 链)：引擎起 step-job 时已在 req 上设好；普通 job 为 ""/0。
			WorkflowID: req.WorkflowID,
			StepIndex:  req.StepIndex,
			Attempt:    req.Attempt,
			FanIndex:   req.FanIndex, // P2: fan-out 并行序号（非 fan-out 为 0）
			// session 捕获：注入式(claude)立即知 id；显式 req.SessionID(resume)优先；
			// 捕获式(codex)此处为空，终态由 captureOutcomes 填充(T1.4)。
			SessionID: sessionID,
			// 提交来源（provenance）：渠道(cli/web/mcp/im) + 来源主机/IP，入口已盖章在 req 上。
			Channel: req.Channel,
			Client:  req.Client,
			// 套娃防护（supervisor-routing P2.2）：记录该 job 的角色预设名（如 supervisor），
			// 供监督路由器识别"sup 自身产生的 interaction"，对其永不自动答/回投 sup。
			Role:   req.Role,
			PlanID: req.PlanID,
			// SUP-01 C：该 job 挂接的 checklist 项（空=不挂）。落 jobs.todo_id，终态由
			// linkTodoOutcome 把结果写回该 todo。
			TodoID:      req.TodoID,
			IssueID:     req.IssueID,
			TrackerID:   req.TrackerID,
			TodoForeign: req.TodoForeign,
			// 血缘（P5）：ResumeJob/RebuildJob 内部盖在 req 上（源 job id）；普通 job 为空。
			// json:"-" 不影响此 Go 赋值——落 jobs.source_job_id（血缘的真源，不进 request_json）。
			SourceJobID: req.SourceJobID,
			// agent 故障转移（SUP-01 P3）：调用方原本要求的 agent（提交期改派才有值，并沿
			// 转移链继承）、本条 job 从哪条 job 接管（FellBackFrom）、已冻结的候选计划。
			// fell_back_to 在提交接管 job 成功后由 fallBack 回填。
			RequestedAgent:    requestedAgent,
			FellBackFrom:      req.FellBackFrom,
			Fallback:          fallback,
			ResumedFrom:       req.ResumedFrom,
			AutoResumeAttempt: req.AutoResumeAttempt,
			CheckResumeCount:  req.CheckResumeCount,
			// WT-01：受管 worktree 的交付物位置与基线（终态时 captureOutcomes 再补
			// head sha / commits_ahead / 两段 diff）。远端 job 由执行机经 Outcome 回传。
			WorktreePath:    wtPath,
			WorktreeBranch:  wtBranch,
			WorktreeLinks:   wtLinks,
			WorktreeBaseSHA: wtBase,
		},
	}
	// gofer-9b1b: an approved held job keeps its hold record (the decision, the
	// digest) on the row through every later persist.
	if req.held != nil {
		state := req.held.HoldState
		entry.result.Hold = &state
		entry.result.holdSecret = &holdSecret{Digest: req.held.Digest}
	}
	if runReq.ACP != nil && sessionCommands != nil {
		s.configureResidentACP(entry, runReq.ACP, timeoutSec)
	}
	s.mu.Lock()
	s.jobs[jobID] = entry
	s.mu.Unlock()
	// Register the authenticated source before the job is persisted or launched.
	// This uses the existing watch owner and remains idempotent on request retries.
	if req.SourceSessionID != "" {
		if _, err := s.meta.AddSessionJobWatch(req.SourceSessionID, jobID); err != nil {
			s.mu.Lock()
			delete(s.jobs, jobID)
			s.mu.Unlock()
			dropDir()
			return JobResult{}, fmt.Errorf("register source session watch: %w", err)
		}
	}
	// gofer-3db4: the notify target's watch is the pending record the end-notification
	// claims. Added here (not at the end) for the same reason as the source watch: the
	// row must exist before the job can end.
	if err := s.watchNotifyTarget(req, jobID); err != nil {
		s.dropNotifyTargetWatch(req, jobID)
		if req.SourceSessionID != "" {
			_, _ = s.meta.RemoveSessionJobWatch(req.SourceSessionID, jobID)
		}
		s.mu.Lock()
		delete(s.jobs, jobID)
		s.mu.Unlock()
		dropDir()
		return JobResult{}, err
	}

	// Record the initial (queued) snapshot in the metadata store. Capture the
	// error so the C5 concurrent-submit race can be recovered: if a competing
	// submit with the SAME request_id won the unique index, this insert returns
	// ErrRequestIDConflict and we hand back the winner instead of launching a
	// duplicate job. For the no-request_id case the write stays best-effort
	// (legacy behaviour: ignore the error, the entry lives in memory).
	tm.mark("build")
	persistErr := s.persist(entry.snapshot())
	tm.mark("persist")
	if req.RequestID != "" && errors.Is(persistErr, jobstore.ErrRequestIDConflict) {
		if req.SourceSessionID != "" {
			_, _ = s.meta.RemoveSessionJobWatch(req.SourceSessionID, jobID)
		}
		s.dropNotifyTargetWatch(req, jobID)
		// Lost the race: drop our just-created entry + dir and return the winner.
		s.mu.Lock()
		delete(s.jobs, jobID)
		s.mu.Unlock()
		dropDir()
		if rec, ok, gerr := s.meta.GetJobByRequestID(req.RequestID); gerr != nil {
			return JobResult{}, gerr
		} else if ok {
			return s.reuseRequestJob(rec, req)
		}
		// The winner's row is unexpectedly absent (should not happen, since the
		// conflict means a row with this request_id exists); surface the conflict.
		return JobResult{}, persistErr
	}
	if persistErr != nil && req.SourceSessionID != "" {
		_, _ = s.meta.RemoveSessionJobWatch(req.SourceSessionID, jobID)
		s.dropNotifyTargetWatch(req, jobID)
		s.mu.Lock()
		delete(s.jobs, jobID)
		s.mu.Unlock()
		dropDir()
		return JobResult{}, fmt.Errorf("persist watched job: %w", persistErr)
	}

	// A resident parent's own credential submitted this job: register its receipt now that
	// the child is a fact and before its first event is recorded (so a hold that parks the
	// child already has a recipient).
	if err := s.registerChildWakeup(req.ParentJobID, entry.snapshot(), req); err != nil {
		slog.Warn("job.child_wake_register_failed", "event", "job.child_wake_register_failed",
			"job_id", jobID, "parent_job_id", req.ParentJobID, "err", err)
	}

	// SUP-01 P3: the submit-time substitution is recorded once the job is a fact, and
	// the row's requested_agent keeps the caller's original choice visible.
	if substitutedFrom != "" {
		s.recordEvent(jobID, EventJobAgentSubstituted, map[string]any{
			"from": substitutedFrom, "to": req.Agent, "reason": "degraded",
		})
	}
	s.recordFallbackSkipped(jobID, fallbackSkipped)
	// E13: the queued snapshot is durably persisted (or best-effort for the
	// no-request_id case) — record the lifecycle event now that submission is a
	// fact. Detail carries the identity/routing fields (no secrets, SR403). An approved
	// held job recorded its job.submitted (and linked its todo) when it was held.
	if req.heldJobID == "" {
		s.recordEvent(jobID, EventJobSubmitted, submittedDetail(&req))
		// The same submission, for the log file (job.submitted): the event log answers
		// "what did gofer do", the log file answers "what did THIS process do" — an
		// operator watching serve.log needs the job id without opening the DB.
		logJobSubmitted(jobID, req)
		s.recordDecisions(jobID, req.decisions)
		// gofer-341t: the declared scope could not be turned into a lock, so the job
		// locks its cwd as before; the event says why.
		if lockFallback != nil {
			s.recordEvent(jobID, EventJobLockScopeFallback, map[string]any{
				"reason": lockFallback.Reason,
				"scope":  lockFallback.Scope,
			})
		}
		// gofer-3db4: an internal producer asked to be told when this job ends and its
		// target could not be addressed — the work runs anyway, and this event is where
		// the missing notice is explained instead of staying a silent mystery.
		if notifyDrop != nil {
			s.recordEvent(jobID, EventNotifyDropped, map[string]any{
				"reason": notifyDrop.Reason,
				"target": notifyDrop.Target,
			})
		}
	}
	if len(req.Secrets) > 0 {
		s.recordEvent(jobID, EventJobSecretsGranted, map[string]any{"names": req.Secrets})
	}
	if req.heldJobID == "" {
		// SUP-01 C: the job is a fact, so its checklist item can follow it (best-effort —
		// a job must never fail to start because the todo could not be updated).
		if req.TodoID != "" && !req.TodoForeign {
			s.linkTodoSubmit(req.TodoID, jobID)
		}
	}
	// E13: a remote runner (peer-http / ws-worker) forwards the job to a remote
	// executor — record the dispatch with the resolved target.
	if remote {
		s.recordEvent(jobID, EventJobDispatched, map[string]any{
			"runner":    req.Runner,
			"worker_id": req.WorkerID,
		})
	}

	// E16: count the submission (nil-safe). Labels are the bounded routing
	// identity (caller/project/agent/runner); no high-cardinality fields. A held job
	// was counted when it was held.
	if s.metrics != nil && req.heldJobID == "" {
		s.metrics.JobSubmitted(req.CallerID, req.ProjectKey, req.Agent, req.Runner)
	}

	sem := s.semaphore(req.ProjectKey, proj.MaxConcurrentJobs)
	// E17: per-caller concurrency slot (design §7.2). Resolved from the SAME cfg
	// snapshot (caller override > governance default > unlimited). nil when the
	// caller has no cap or no id — then execute does not gate on it.
	callerSem := s.callerSemaphore(req.CallerID, cfg.Server.CallerConcurrencyLimit(req.CallerID))
	// JOB-11: per-agent concurrency slot (agents.<key>.max_concurrent). Resolved from
	// the SAME snapshot as the request that was validated, and keyed on the RESOLVED
	// agent (a role/template may have filled it above).
	agentSem := s.agentSemaphore(req.Agent, cfg.Agents[req.Agent].MaxConcurrent)
	go s.execute(entry, run, execGates{
		project:     sem,
		caller:      callerSem,
		agent:       agentSem,
		exclusive:   req.ExclusiveDir != nil && *req.ExclusiveDir,
		stall:       stallSec,
		dirWait:     dirWaitSec,
		keepDirLock: req.KeepDirLock,
		// 配置入库 P1: the owners admission judged are re-judged once the job is through the
		// queue, so a caller disabled in between never runs (see disabledRecheckOwners).
		recheckOwners: disabledRecheckOwners(req),
	}, runReq, timeout)
	tm.mark("dispatch")

	snapshot := entry.snapshot()
	tm.mark("snapshot")
	return snapshot, nil
}

