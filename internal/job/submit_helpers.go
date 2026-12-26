package job

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/inhere/gofer/internal/agent"
	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/runner"
	"github.com/inhere/gofer/internal/store"
	"github.com/inhere/gofer/internal/util"
)

// interactiveInitialInput turns an interactive job's prompt into the first
// submitted terminal message. The pty runner writes the body and carriage
// return separately through writeSubmitted, so paste-detecting TUIs submit it
// as a message instead of inserting a newline into the composer.
func interactiveInitialInput(prompt string) string {
	if strings.TrimSpace(prompt) == "" {
		return ""
	}
	if strings.HasSuffix(prompt, "\r") {
		return prompt
	}
	return prompt + "\r"
}

// resolveDirExclusive decides whether a job takes the exclusive same-directory lock
// (JOB-11, design §二 + decision 3) and STAMPS the decision onto the request, so
// request_json, the persisted row, the peer/worker forward and the executing machine
// all carry ONE value instead of each re-deriving one from its own config:
//
//   - server.dir_lock off → every job shares (the operator's escape hatch);
//   - an explicit --exclusive-dir / --shared-dir wins either way;
//   - otherwise a WRITABLE agent job is exclusive: a cli-agent/acp-agent that is not
//     read-only and not interactive. exec jobs are shared by default (git log, go
//     test, a巡检 must not queue behind an agent), and so are read-only ones;
//   - an agent this server cannot resolve (peer-only) is NOT assumed exclusive: the
//     decision then belongs to the machine that runs it, which can resolve it.
func resolveDirExclusive(cfg *config.Config, req *JobRequest) bool {
	switch {
	case !cfg.EffectiveDirLock():
		return false
	case req.ExclusiveDir != nil:
		return *req.ExclusiveDir
	case len(req.LockPaths) > 0:
		// Declaring --lock is an explicit request for the lock, whatever the agent
		// type: an exec job with --lock must not silently run unlocked.
		return true
	}
	ac, ok := agent.ResolveAgent(cfg, req.Agent)
	if !ok {
		return false
	}
	return ac.Type != agent.TypeExec && !req.ReadOnly && !req.Interactive
}

// dirLockDecisionBelongsToExecutor reports whether the same-directory lock decision must
// be left UNSTAMPED (nil) so the machine that runs the job makes it: the request has no
// explicit choice, no --lock, the lock is not switched off here, and this server cannot
// resolve the agent (a worker-only agent). Stamping the false that resolveDirExclusive
// answers for an unknown agent would turn "I do not know" into a DECISION the worker
// then obeys, and a writable agent job (a worker-hosted ACP session included) would
// never take its directory lock there.
func dirLockDecisionBelongsToExecutor(cfg *config.Config, req *JobRequest) bool {
	if !cfg.EffectiveDirLock() || req.ExclusiveDir != nil || len(req.LockPaths) > 0 {
		return false
	}
	_, ok := agent.ResolveAgent(cfg, req.Agent)
	return !ok
}

// TitleMaxRunes caps an explicit job title (submit and later edits). It is
// generous on purpose: before titles became editable any length was accepted.
const TitleMaxRunes = 200

// titleMaxRunes caps an auto-extracted job title (defaultJobTitle).
const titleMaxRunes = 32

// isAgentJob reports whether the named agent is one of the long-running AI
// agents — a cli-agent (claude/codex style session) or an acp-agent (an ACP
// server driven over stdio). Both run whole model turns and share the larger
// default timeout; an exec job is a plain command and keeps the short one.
// Unknown agents (e.g. peer-only agents on a remote submit the host cannot
// resolve) are not AI agents.
func isAgentJob(cfg *config.Config, name string) bool {
	a, ok := cfg.Agents[name]
	return ok && (a.Type == agent.TypeCLIAgent || a.Type == agent.TypeACPAgent)
}

// validateSourceSession proves the submitting session from the authenticated caller
// context and the already-resolved job execution context. It never treats the
// agent-target SessionID as caller identity and runs before result/job writes.
func (s *Service) validateSourceSession(req JobRequest, workDir string, remote bool) error {
	sid := strings.TrimSpace(req.SourceSessionID)
	if sid == "" {
		return nil
	}
	if strings.TrimSpace(req.CallerID) == "" {
		return fmt.Errorf("%w: source_session_id requires an authenticated caller", ErrInvalidRequest)
	}
	session, ok, err := s.meta.GetAgentSession(sid)
	if err != nil {
		return fmt.Errorf("load source session: %w", err)
	}
	if !ok {
		// The session is not registered HERE. That is the same fact as "it lives on
		// another machine" for the caller's purposes, so it is classified as
		// ErrSourceSessionElsewhere: a plan dispatch then drops the claim and still runs
		// the item (a supervisor whose session was cleaned up must not block the chain),
		// while an explicit submit is refused with the same 400 as before. Ownership is
		// NOT part of this branch — a session that exists but is somebody else's is a
		// trust failure, never "elsewhere".
		return fmt.Errorf("%w: %w: source session is not registered on this server", ErrInvalidRequest, ErrSourceSessionElsewhere)
	}
	if session.CallerID == "" || session.CallerID != req.CallerID {
		return fmt.Errorf("%w: source session is unknown or not owned by the authenticated caller", ErrInvalidRequest)
	}
	if session.ProjectKey == "" || session.ProjectKey != req.ProjectKey {
		return fmt.Errorf("%w: %w: source session project does not match job project", ErrInvalidRequest, ErrSourceSessionElsewhere)
	}
	if session.Runner == "" || config.NormalizeRunnerName(session.Runner) != config.NormalizeRunnerName(req.Runner) {
		return fmt.Errorf("%w: %w: source session runner does not match job runner", ErrInvalidRequest, ErrSourceSessionElsewhere)
	}
	// A remote runner's resolved absolute cwd belongs to that executor. This server
	// has no trustworthy mapping to compare it with, so a source-bound remote submit
	// is rejected until the existing runner path resolver can prove the same path.
	if remote || req.Worktree || workDir == "" || session.Cwd == "" || !sameExecutionPath(session.Cwd, workDir) {
		return fmt.Errorf("%w: %w: source session cwd does not match effective job cwd", ErrInvalidRequest, ErrSourceSessionElsewhere)
	}
	if req.PlanID != "" {
		plan, found, err := s.meta.GetPlan(req.PlanID)
		if err != nil {
			return fmt.Errorf("load source plan: %w", err)
		}
		if !found {
			return fmt.Errorf("%w: source plan does not exist", ErrInvalidRequest)
		}
		if plan.Owner == "" || plan.Owner != req.CallerID {
			return fmt.Errorf("%w: source plan is not owned by the authenticated caller", ErrInvalidRequest)
		}
		if plan.SupervisorSessionID != "" && plan.SupervisorSessionID != sid {
			return fmt.Errorf("%w: source session does not match the plan supervisor session", ErrInvalidRequest)
		}
	}
	return nil
}

func sameExecutionPath(a, b string) bool {
	aa, errA := filepath.Abs(filepath.Clean(a))
	bb, errB := filepath.Abs(filepath.Clean(b))
	if errA != nil || errB != nil {
		return false
	}
	if os.PathSeparator == '\\' {
		return strings.EqualFold(aa, bb)
	}
	return aa == bb
}

func (s *Service) reuseRequestJob(rec jobstore.JobRecord, req JobRequest) (JobResult, error) {
	if rec.SourceSessionID != req.SourceSessionID || (req.SourceSessionID != "" && rec.CallerID != req.CallerID) {
		return JobResult{}, fmt.Errorf("%w: request_id already belongs to a different source session context", ErrInvalidRequest)
	}
	if req.SourceSessionID != "" {
		if _, err := s.meta.AddSessionJobWatch(req.SourceSessionID, rec.ID); err != nil {
			return JobResult{}, fmt.Errorf("restore source session watch for existing job: %w", err)
		}
	}
	// gofer-3db4: the reused job's notify request was already decided; make sure its
	// pending record exists (a retried POST must not silently lose the notification).
	if err := s.watchNotifyTarget(req, rec.ID); err != nil {
		return JobResult{}, err
	}
	return fromRecord(rec), nil
}

// acpRequest builds the acp runner payload (ACP-01) from an acp-agent's config and
// the request being submitted: the prompt, the result dir the runner writes
// acp.jsonl under, the RESOLVED approval policy of this job (GATE-01: the project's
// approval block tightened by the agent's acp.permission_policy), the MCP servers it
// advertises in session/new, whether the agent's thinking goes to the logs
// (acp.log_thoughts), and — for a continuation — the session to LOAD. A nil acp
// sub-block yields the defaults (auto-allow permissions, no MCP servers, thoughts kept).
//
// prompt is passed in rather than read off req because an acp agent's turn is the
// prompt itself: it has to be the RUNNING text (the JOB-10 skills list in front of the
// caller's own words), not the audit copy request_json keeps.
func acpRequest(cfg *config.Config, ac config.AgentConfig, req JobRequest, prompt, resultDir string) *runner.ACPRequest {
	r := &runner.ACPRequest{
		Prompt:        prompt,
		ResultDir:     resultDir,
		Approval:      effectiveApproval(cfg, req),
		LoadSessionID: resumeLoadSessionID(req),
		ModelID:       req.Model,
		LogThoughts:   ac.ACP.LogsThoughts(),
		// gofer-sh7r: the mailbox's resident 收件会话 answers letters without a human;
		// its run request carries the marker (applyMailResidentRun).
		MailResident: req.MailResident,
		// F14: read claude's user settings file on the EXECUTING machine. For a
		// dispatched job this resolves against the WORKER's own agent config (the
		// worker builds its own acp request), which is the machine that has the file.
		ClaudeSettingsEnv: ac.ACP.InheritsClaudeSettingsEnv(),
	}
	if ac.ACP == nil {
		return r
	}
	if req.ReadOnly {
		// The id is guaranteed non-empty here: admission refuses a read-only acp job
		// whose agent maps no read-only mode.
		r.ReadOnlyModeID = ac.ACP.Modes["read_only"]
	}
	// permission_tier: the agent's own "ask" mode, when it maps one (the gofer gate alone
	// applies otherwise). A read-only job keeps its read-only mode.
	if !req.ReadOnly {
		r.SessionModeID = permissionTierModeID(ac, req.PermissionTier)
	}
	for _, s := range ac.ACP.MCPServers {
		r.MCPServers = append(r.MCPServers, runner.ACPMCPServer{
			Name:    s.Name,
			Command: s.Command,
			Args:    s.Args,
			Env:     s.Env,
		})
	}
	return r
}

// resumeLoadSessionID returns the session an acp-agent job must LOAD, or "" for a
// fresh session. Only a continuation LOADS: ResumedFrom is stamped by ResumeJob and
// never travels through a client body (json:"-"), so a plain `job run` that carries a
// session_id binds to that id without replaying the agent's history (design §S2).
func resumeLoadSessionID(req JobRequest) string {
	if req.ResumedFrom == "" || req.SessionID == "" {
		return ""
	}
	return req.SessionID
}

func defaultJobTitle(req JobRequest) string {
	if len(req.Cmd) > 0 {
		return trimTitleRunes(strings.Join(req.Cmd, " "))
	}
	// JOB-06①: the prompt opens with gofer's injected rules section, which is the same
	// text for every job on this deployment — titling a job after it would name every
	// row identically and hide the caller's actual ask. The title is the caller's own
	// prompt, so the section is stripped first.
	return trimTitleRunes(stripRulesSection(req.Prompt))
}

func trimTitleRunes(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	r := []rune(s)
	if len(r) > titleMaxRunes {
		r = r[:titleMaxRunes]
	}
	return strings.TrimSpace(string(r))
}

// createJobDir generates a unique job id and creates its result dir, retrying on
// collision with a fresh suffix (plan §9 P4 cross-restart uniqueness).
func (s *Service) createJobDir(st store.Store) (string, error) {
	var lastErr error
	for i := 0; i < jobIDCreateRetries; i++ {
		id := s.genJobID()
		err := st.Ensure(id)
		if err == nil {
			return id, nil
		}
		if errors.Is(err, os.ErrExist) {
			lastErr = err
			continue
		}
		// A real filesystem error (permission, etc.) is not retryable.
		return "", err
	}
	return "", fmt.Errorf("could not allocate unique job id: %w", lastErr)
}

// genJobID returns a kind-prefixed short id (gofer-e1u4), e.g.
// job-2612261015-1a2b3c, sharing util.ShortID with plan / todo / wf / dec / sch.
// Older long ids stay valid everywhere and are never migrated.
func (s *Service) genJobID() string {
	return util.ShortID(JobIDPrefix, s.nowFn())
}

// resolveRole expands a JobRequest.Role preset (E35, design §8.5) IN PLACE: an
// empty Role is a no-op; an unknown Role is rejected with ErrUnknownRole. The
// preset fills ONLY the request fields the caller left empty (explicit input wins),
// so `--role reviewer --agent codex` still runs on codex. ProjectKey/Tags get the
// preset defaults too. The filled values are then validated/allowlisted by the
// normal Submit path (role does not bypass any gate).
func resolveRole(cfg *config.Config, req *JobRequest) error {
	if req.Role == "" {
		return nil
	}
	rc, ok := cfg.Roles[req.Role]
	if !ok {
		return fmt.Errorf("%w: %q", ErrUnknownRole, req.Role)
	}
	if req.Agent == "" {
		req.Agent = rc.Agent
	}
	if req.SystemPrompt == "" {
		req.SystemPrompt = rc.SystemPrompt
	}
	if req.ProjectKey == "" {
		req.ProjectKey = rc.Project
	}
	if len(req.Tags) == 0 {
		req.Tags = rc.Tags
	}
	// role.Env fills env DEFAULTS; an explicit per-job key wins (same precedence as
	// the other role fields above). Merged into the job process env at Submit.
	if len(rc.Env) > 0 {
		req.Env = util.MergeEnv(rc.Env, req.Env)
	}
	return nil
}

// RandomSuffix returns 8 lowercase hex chars from crypto/rand, falling back to a
// nanosecond-derived value if the RNG is unavailable.
func RandomSuffix() string {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%08x", time.Now().UnixNano()&0xffffffff)
	}
	return hex.EncodeToString(b[:])
}

// newUUID returns a random RFC 4122 version-4 UUID string
// (xxxxxxxx-xxxx-4xxx-yxxx-xxxxxxxxxxxx). claude's --session-id requires a legal
// UUID, so we set the version (4) and variant (10xx) bits explicitly. There is no
// uuid dependency in this工具库; 16 crypto/rand bytes are formatted by hand. On a
// (practically impossible) RNG failure it falls back to a time-derived value so a
// non-empty id is always produced.
func newUUID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		// Deterministic fallback: seed all 16 bytes from the nanosecond clock so the
		// version/variant fixup below still yields a syntactically valid UUID.
		ns := uint64(time.Now().UnixNano())
		for i := range b {
			b[i] = byte(ns >> (8 * (uint(i) % 8)))
		}
	}
	b[6] = (b[6] & 0x0f) | 0x40 // version 4
	b[8] = (b[8] & 0x3f) | 0x80 // variant 10xx
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// normalizeTimeout applies the default and clamps to the CONFIGURED ceiling
// (plan §9 P4; bd h-aii-s9ck: the ceiling is no longer hard-coded — it is
// config.Config.EffectiveMaxTimeoutSec for the job's project). Interactive
// sessions are resident terminals: an omitted timeout means no job deadline,
// while an explicit timeout_sec still bounds the session. AI agent jobs —
// cli-agent and acp-agent alike (isAgentJob) — default to
// DefaultAgentTimeoutSec (a model turn runs long); everything else defaults to
// DefaultTimeoutSec. max <= 0 means the caller resolved no ceiling and falls back
// to DefaultMaxTimeoutSec.
//
// The second return reports whether the clamp actually truncated an EXPLICIT
// request (requested > max). A default that happens to exceed the ceiling is not
// a clamp of the request — the caller never asked for that value — so it does not
// raise the flag and does not warn.
func normalizeTimeout(sec int, interactive bool, agentJob bool, max int) (time.Duration, bool) {
	if max <= 0 {
		max = DefaultMaxTimeoutSec
	}
	if interactive && sec <= 0 {
		return 0, false
	}
	requested := sec
	if sec <= 0 {
		if agentJob {
			sec = DefaultAgentTimeoutSec
		} else {
			sec = DefaultTimeoutSec
		}
	}
	clamped := requested > max
	if sec > max {
		sec = max
	}
	return time.Duration(sec) * time.Second, clamped
}

// buildBudget is the budget BuildFrom renders into the agent's argv / env. A resume
// carrier (ResumeSourceAgent set) runs as the exec agent with an argv that already
// carries the soft budget (cliCarrierRequest rendered it), so nothing is rendered again.
func buildBudget(req JobRequest) *Budget {
	if req.ResumeSourceAgent != "" {
		return nil
	}
	return req.Budget
}
