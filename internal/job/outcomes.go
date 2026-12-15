package job

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/inhere/gofer/internal/agent"
	"github.com/inhere/gofer/internal/runner"
	"github.com/inhere/gofer/internal/store"
	"github.com/inhere/gofer/internal/util"
)

// maxResultJSONBytes caps how large a <result_dir>/result.json may be before it
// is rejected from the DB (design §6.3 / D3): a larger file is left on disk but
// not inlined into the jobs.result_json column to keep the metadata DB small.
const maxResultJSONBytes = 256 * 1024

// captureHook is a test-only seam: when non-nil it runs inside captureOutcomes
// (under its recover guard). Tests set it to a panicking func to prove a failing
// capture is swallowed and never changes the job's terminal status (best-effort).
// It is nil in production.
var captureHook func(*jobEntry, runner.Request)

// captureOutcomes 在 job 跑完(终态前)采集产出，写入 entry.result 对应字段；
// best-effort：任何失败仅记 warning，绝不改变 job 终态（产出是附加审计信息，
// 不能让 result.json 解析失败把 done 变 failed）。设字段在 entry.result 上、
// 在 finish 之前 —— finish 的 snap := entry.result 会带上它们一并 persist，
// 无需改 finish 签名。
//
// 分流(P4)：远端 runner(worker/peer)已在执行机本地采集产出并经 res.Outcome 回传
// → 直接 applyOutcome 落库（host 不持有远端 result_dir，无从磁盘扫描）。本地 runner
// res.Outcome 为 nil → 走 P1–P3 的本地磁盘扫描（E15 渲染命令 / E6 结构化结果 /
// E1 产物清单 / E12 diff）。
func (s *Service) captureOutcomes(entry *jobEntry, req runner.Request, res runner.Result) {
	// best-effort 总闸：任何采集子步骤 panic 也被吞掉，绝不让产出采集影响 job 终态。
	defer func() {
		if r := recover(); r != nil {
			slog.Warn("captureOutcomes: recovered panic", "job_id", req.JobID, "panic", r)
		}
	}()

	if captureHook != nil {
		captureHook(entry, req) // 测试注入：验证 best-effort（panic 被吞，job 仍 done）。
	}

	// 远端：执行机已 capture 并经 res.Outcome 回传 → 直接落，不再扫盘（P4）。
	if res.Outcome != nil {
		entry.mu.Lock()
		prevRules := append([]RuleRef(nil), entry.result.Rules...)
		entry.mu.Unlock()
		s.applyOutcome(entry, res.Outcome)
		// v35: the worker reports the rules it ACTUALLY injected (hub library + its own
		// project file / tracker prime). When that list grew beyond the hub's library
		// rules, record the full receipt on the host job timeline with its worker origin
		// so the timeline answers what this job was told to obey.
		s.reportWorkerRuleReport(req.JobID, prevRules, res.Outcome)
		if res.Outcome.UncommittedCount > 0 {
			first := res.Outcome.UncommittedFiles
			if len(first) > 20 {
				first = first[:20]
			}
			s.recordEvent(req.JobID, EventJobUncommitted, map[string]any{"count": res.Outcome.UncommittedCount, "files": first})
		}
		// XFER-01 X2: the executing machine matched the collect globs in ITS cwd and
		// reported them on the outcome; the bytes come back through the transfer
		// manager's pull path. Doing it HERE (still inside execute, before finish)
		// means the job's artifact manifest already lists them when the terminal row
		// becomes visible. The context is a fresh one — not the job's, which is
		// already cancelled by a timeout/cancel — and the transfer manager bounds each
		// transfer itself (its own worker deadline).
		s.pullCollected(context.Background(), entry, res.Outcome)
		return
	}

	entry.mu.Lock()
	resultDir := entry.result.ResultDir
	cwd := entry.result.Cwd
	projectKey := entry.result.ProjectKey
	agentKey := effectiveOutputAgent(entry.result)
	requireReview := entry.result.RequireReview
	baseSHA := entry.result.BaseSHA
	wt := entry.wt
	baselineSHA, startSnapshot := entry.baselineSHA, entry.uncommittedBaseline
	entry.mu.Unlock()

	// A job with its own baseline (a todo continuation) reports only its own changes:
	// the commits since the baseline (baseSHA is the baseline), and not the files the
	// previous item left uncommitted and this job did not touch.
	var exclude []string
	if baselineSHA != "" {
		dir := cwd
		if wt != nil {
			dir = wt.Path
		}
		exclude = leftoverExcludes(startSnapshot, captureUncommitted(dir))
	}

	rendered := renderedCommandJSON(req)  // E15 渲染命令
	result := readResultJSON(resultDir)   // E6 结构化结果
	artifacts := scanArtifacts(resultDir) // E1 产物清单

	// E12 diff 快照(P3)：auto（默认）对 exec 关闭，除非 job 要求人工验收；非
	// exec 继续采集。显式 on 强制采集，显式 off 总是跳过。captureDiff 自身仍
	// 负责 git 探测与优雅降级。
	// WT-01: a worktree job diffs its BRANCH (base..HEAD) plus the leftover working-tree
	// changes, so a job that committed its deliverable still produces a diff (the plain
	// `git diff` of a clean worktree is empty).
	var diffSummary string
	if s.shouldCaptureDiffForJob(projectKey, agentKey, requireReview) {
		diffStarted := time.Now()
		if wt != nil {
			dwt := wt
			if baselineSHA != "" && baseSHA != "" {
				// The diff range starts at the job's baseline; the ref itself (the
				// branch base used by merge, cleanup and status) is left alone.
				c := *wt
				c.BaseSHA = baseSHA
				dwt = &c
			}
			diffSummary = captureWorktreeDiffSince(dwt, resultDir, exclude)
		} else {
			diffSummary = captureDiffExcluding(cwd, resultDir, baseSHA, exclude)
		}
		slog.Debug("capture diff completed", "job_id", req.JobID, "duration_ms", time.Since(diffStarted).Milliseconds(), "summary_bytes", len(diffSummary))
	}
	// WT-01: the branch state (HEAD sha + commits ahead of the base) is part of the
	// job's outcome independent of the diff toggle — it is how `job worktree ls` and
	// the retention sweep tell "delivered but unmerged" from "nothing to keep".
	var headSHA string
	var commitsAhead int
	if wt != nil {
		wctx, wcancel := context.WithTimeout(context.Background(), diffTimeout)
		headSHA, commitsAhead, _ = wt.worktreeState(wctx)
		wcancel()
	}
	// SUP-01 C: what the job actually delivered, base..HEAD. Like the worktree state
	// above it is captured regardless of the diff toggle (it is reporting, not a diff),
	// and an empty base / non-repository cwd yields no commits rather than an error.
	commitDir := cwd
	if wt != nil {
		commitDir = wt.Path
	}
	commits := captureCommits(commitDir, baseSHA)
	// gofer-yelm P2: changed files / lines for the dashboard, in the same git pass
	// (base vs the working tree = commits + uncommitted edits). Only where a diff is
	// wanted or the job committed something — a quick exec job in a big repo pays nothing.
	var shortStat *gitShortStat
	if baseSHA != "" && (len(commits) > 0 || s.shouldCaptureDiffForJob(projectKey, agentKey, requireReview)) {
		shortStat = captureShortStat(commitDir, baseSHA)
	}

	entry.mu.Lock()
	if rendered != "" {
		entry.result.RenderedCommand = rendered
	}
	if result != "" {
		entry.result.ResultJSON = result
	}
	if len(artifacts) > 0 {
		if b, err := json.Marshal(artifacts); err == nil {
			entry.result.ArtifactsJSON = string(b)
		} else {
			slog.Warn("captureOutcomes: marshal artifacts", "job_id", req.JobID, "err", err)
		}
	}
	if diffSummary != "" {
		entry.result.DiffSummary = diffSummary
	}
	if wt != nil {
		entry.result.WorktreeHeadSHA = headSHA
		entry.result.CommitsAhead = commitsAhead
	}
	if len(commits) > 0 {
		entry.result.Commits = commits
	}
	if shortStat != nil {
		entry.metricsLive.git = shortStat
	}
	entry.mu.Unlock()

	// session 捕获(模式②, session-capture §5.1)：仅当 session_id 仍为空时尝试——注入式
	// (claude) 已在提交时填好、显式 SessionID(resume) 也已带上，都跳过。codex 默认输出
	// 头部 `session id:`，按 agent.SessionCapture 正则先扫 stdout.log，未命中再扫
	// stderr.log；再不行读 <result_dir>/session_id 文件兜底(选项C)。整段 best-effort，
	// 在 captureOutcomes 的 recover 总闸内、绝不影响 job 终态。
	s.captureSession(entry, resultDir)

	// SUP-01 E: codex reports its token count on stderr and no structured stream
	// carries it, so the terminal capture reads it from the log tail — for the codex
	// agent only. best-effort, inside captureOutcomes' recover guard.
	s.captureCodexUsage(entry, resultDir)
}

// captureSession 在本地终态尝试为未注入会话的 job 捕获 session_id（模式②）。它读
// entry.result 的 SessionID/Agent，仅当 SessionID 为空才动作：先按该 agent 的
// SessionCapture 正则扫 <result_dir>/stdout.log，再扫 stderr.log，命中即填；否则读
// <result_dir>/session_id 文件兜底（选项C）。任何失败静默返回（不改终态）。
//
// 命中后记一条 job.session_captured {agent, by, source}（AGT-04）：by 区分"这个 id 来自
// agent 自己的正则"还是"来自 gofer 的通用兜底"——后者是"该给这个 agent 写条 session_capture
// 了"的信号；source 指出它是从哪个文件读到的。
func (s *Service) captureSession(entry *jobEntry, resultDir string) {
	entry.mu.Lock()
	sid := entry.result.SessionID
	storeCandidate := entry.storeSessionCandidate
	agentKey := effectiveOutputAgent(entry.result)
	interactive := entry.result.Interactive
	entry.mu.Unlock()
	if sid != "" && !storeCandidate {
		return // 注入式/显式已知，不捕获。
	}

	var captured, source, by string
	captured, source, by = s.scanSessionFromLogs(agentKey, resultDir, interactive)
	if captured == "" && resultDir != "" { // 选项C 兜底：任务自写的 session_id 文件。
		if b, err := os.ReadFile(filepath.Join(resultDir, "session_id")); err == nil {
			if v := acceptableSessionID(string(b)); v != "" {
				captured, source, by = v, "file", "fallback"
			}
		}
	}
	if captured == "" {
		return
	}
	entry.mu.Lock()
	entry.result.SessionID = captured
	entry.storeSessionCandidate = false
	entry.mu.Unlock()
	s.recordEvent(entry.result.ID, EventJobSessionCaptured, map[string]any{
		"agent": agentKey, "by": by, "source": source,
	})
}

// scanSessionFromLogs looks for a session id in a job's log files, in the terminal
// capture's order: stdout.log, stderr.log, then — for an INTERACTIVE job only, whose
// output never reaches either file — the de-ANSI'd pty transcript. It returns the id
// plus the {source, by} pair a job.session_captured event carries; an empty id means
// nothing matched. Both the terminal capture (captureSession) and the post-restart
// re-scan (captureOrphanSessions) go through here, so the two can never disagree
// about where they look or which regex applies (the agent's resolved SessionCapture,
// which already carries the AGT-04 generic fallback for a cli-agent that declares
// none).
//
// An empty resultDir scans nothing: the join would otherwise produce a bare relative
// "stdout.log" and read whatever file the serve process happens to have in its cwd.
func (s *Service) scanSessionFromLogs(agentKey, resultDir string, interactive bool) (sid, source, by string) {
	if resultDir == "" {
		return "", "", ""
	}
	ac, ok := s.agents.Get(agentKey)
	if !ok || ac.SessionCapture == "" {
		return "", "", ""
	}
	if sid = captureSessionID(filepath.Join(resultDir, store.StdoutFile), ac.SessionCapture); sid != "" {
		return sid, "stdout", SessionCaptureBy(ac.SessionCapture)
	}
	if sid = captureSessionID(filepath.Join(resultDir, store.StderrFile), ac.SessionCapture); sid != "" {
		return sid, "stderr", SessionCaptureBy(ac.SessionCapture)
	}
	if interactive {
		if sid = captureSessionID(filepath.Join(resultDir, store.PtyTranscriptFile), ac.SessionCapture); sid != "" {
			return sid, "pty", SessionCaptureBy(ac.SessionCapture)
		}
	}
	return "", "", ""
}

// SessionCaptureBy names WHERE a captured session id came from, for the
// job.session_captured detail: "agent_config" when the agent's own session_capture
// produced it (built-in default or explicit config), "fallback" when gofer's generic
// AGT-04 path did — the generic regex, or the <result_dir>/session_id file. The live
// pty capture (internal/httpapi) records the same event, so both paths must agree on
// the literal.
func SessionCaptureBy(reSrc string) string {
	if !agent.IsFallbackCapture(reSrc) {
		return "agent_config"
	}
	return "fallback"
}

// SessionCaptureByNDJSON is the `by` value for an id the agent's own structured
// stream carried (F11): the ndjson projector reads the agent's session row itself, so
// this is the agent-config side of SessionCaptureBy's distinction (the agent declared
// the shape) — never the generic fallback, which exists for an agent whose banner
// gofer has to guess at.
const SessionCaptureByNDJSON = "agent_config"

// sessionReCache 缓存编译后的 SessionCapture 正则（同一 agent 的正则在每个 job 终态
// 都会用到），避免重复编译。键是正则源串。
var sessionReCache sync.Map // map[string]*regexp.Regexp

// captureSessionID 从 path 文件内容用正则 reSrc 提取 session_id（第一个**非空**捕获组）。
// 任何失败（正则非法、文件读不到、无匹配、无捕获组）都返回 ""——纯 best-effort，调用方
// 据空判定回退。
//
// 扫描范围按正则来源分流（AGT-04）：内置/显式正则整读（codex 的会话 id 在输出**头部**
// 的 `session id:` 行，前缀不足会漏），通用兜底正则只读**尾部 4KB**（兜底认的是退出横幅，
// 正文里偶然出现的 `--resume xxx` 基本都在中部，靠窗口排除）。返回值还要过一遍
// acceptableSessionID（两种正则同等生效）。
func captureSessionID(path, reSrc string) string {
	if path == "" || reSrc == "" {
		return ""
	}
	re := compileSessionRe(reSrc)
	if re == nil {
		return ""
	}
	var (
		b   []byte
		err error
	)
	if agent.IsFallbackCapture(reSrc) {
		b, err = readTail(path, fallbackCaptureTailBytes)
	} else {
		b, err = os.ReadFile(path)
	}
	if err != nil {
		return ""
	}
	return acceptableSessionID(firstNonEmptyGroup(re.FindSubmatch(b)))
}

// CaptureSessionIDBytes extracts the session id from b using the same cached regex
// path as terminal log capture (the first NON-EMPTY capture group). It is exported
// for PTY relay output observation, where interactive agent output does not enter
// stdout/stderr logs.
//
// b is scanned AS GIVEN — the caller owns the window (the pty observer hands over
// its tail window; that is where AGT-04's "fallback reads only the tail" rule is
// enforced for a live stream). The placeholder guard still applies.
func CaptureSessionIDBytes(b []byte, reSrc string) string {
	if len(b) == 0 || reSrc == "" {
		return ""
	}
	re := compileSessionRe(reSrc)
	if re == nil {
		return ""
	}
	return acceptableSessionID(firstNonEmptyGroup(re.FindSubmatch(b)))
}

// acceptableSessionID reports whether a captured token is usable as a session id
// (AGT-04 误抓防护). A regex cannot express "not a placeholder", so the filter lives
// here, and it applies to EVERY capture — built-in and explicit regexes should never
// have produced one of these in the first place, so rejecting them changes nothing
// observable while closing the hole the wide fallback token class opens.
//
// Rejected: empty, longer than 128 bytes, containing whitespace (the regex cannot
// cross a space, but the session_id file can hold anything), and the placeholders an
// agent CLI prints in its own help/usage text — `<session_id>`, `SESSION_ID`,
// `session-id`, `your-session-id`, `uuid`, `id`, `xxx`, `...`, `-`, `none`, `null`
// (compared case-insensitively, after stripping `<>` and quotes).
func acceptableSessionID(s string) string {
	s = strings.TrimSpace(s)
	if s == "" || len(s) > 128 {
		return ""
	}
	for _, r := range s {
		if unicode.IsSpace(r) {
			return ""
		}
	}
	if placeholderSessionIDs[strings.ToLower(strings.Trim(s, `<>"'`))] {
		return ""
	}
	return s
}

// placeholderSessionIDs is the拒绝 list acceptableSessionID consults — the token
// shapes a CLI prints when it is explaining `--resume <id>` rather than printing a
// real id. Keys are lower-case and quote/bracket-free.
var placeholderSessionIDs = map[string]bool{
	"session_id": true, "sessionid": true, "session-id": true,
	"your-session-id": true, "uuid": true, "id": true, "xxx": true,
	"...": true, "-": true, "none": true, "null": true,
}

// fallbackCaptureTailBytes bounds how much of a log the generic fallback regex may
// read (AGT-04 误抓防护): only the last 4KB, because a real session banner is an
// EXIT banner. A built-in or explicitly configured regex still reads the whole file
// (codex prints its id in the first lines).
const fallbackCaptureTailBytes = 4 << 10

// readTail returns at most max trailing bytes of path (the whole file when it is
// shorter). It is how the generic fallback looks at a log that may be hundreds of
// megabytes: Seek(-max, io.SeekEnd) reads one window instead of the whole file.
func readTail(path string, max int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if st.Size() > max {
		if _, err := f.Seek(-max, io.SeekEnd); err != nil {
			return nil, err
		}
	}
	return io.ReadAll(f)
}

// firstNonEmptyGroup returns the first capture group carrying text (m[0] is the whole
// match, so it is skipped), trimmed; "" when there is none.
//
// A SessionCapture regex may offer several alternative shapes, and each alternative gets
// its own group — only one of them can fire per match. Reading group 1 blindly left an
// interactive omp job with an empty session_id: its id comes from the exit-banner branch
// while group 1 (the ndjson session row) stays empty (PTY-01 F6).
func firstNonEmptyGroup(m [][]byte) string {
	if len(m) < 2 { // 需要至少 1 个捕获组。
		return ""
	}
	for _, g := range m[1:] {
		if s := strings.TrimSpace(string(g)); s != "" {
			return s
		}
	}
	return ""
}

// compileSessionRe 返回 reSrc 编译后的正则（带缓存）；非法正则返回 nil（记一次 warning）。
func compileSessionRe(reSrc string) *regexp.Regexp {
	if v, ok := sessionReCache.Load(reSrc); ok {
		if re, _ := v.(*regexp.Regexp); re != nil {
			return re
		}
		return nil // 之前已判定非法（存了 nil）。
	}
	re, err := regexp.Compile(reSrc)
	if err != nil {
		slog.Warn("captureOutcomes: invalid session_capture regex, ignored", "regex", reSrc, "err", err)
		sessionReCache.Store(reSrc, (*regexp.Regexp)(nil))
		return nil
	}
	sessionReCache.Store(reSrc, re)
	return re
}

// applyOutcome 把远端 runner 回传的 Outcome 落到 entry.result（P4）。它只写非空字段
// （远端某项缺省时不覆盖），并把 Source 一并写入以标注执行来源（worker:/peer:）。
// Artifacts 是远端已序列化好的 []ArtifactItem 清单 JSON，验证后原样写入 ArtifactsJSON
// （非法 JSON 跳过，避免污染 DB / 后续 manifestFor 解析失败）。
func (s *Service) applyOutcome(entry *jobEntry, o *runner.Outcome) {
	entry.mu.Lock()
	defer entry.mu.Unlock()
	if o.RenderedCommand != "" {
		entry.result.RenderedCommand = o.RenderedCommand
	}
	if o.ResultJSON != "" {
		entry.result.ResultJSON = o.ResultJSON
	}
	if o.DiffSummary != "" {
		entry.result.DiffSummary = o.DiffSummary
	}
	if o.UncommittedCount > 0 {
		entry.result.UncommittedCount = o.UncommittedCount
		entry.result.UncommittedFiles = append([]string(nil), o.UncommittedFiles...)
	}
	if len(o.Artifacts) > 0 {
		if json.Valid(o.Artifacts) {
			entry.result.ArtifactsJSON = string(o.Artifacts)
		} else {
			slog.Warn("applyOutcome: remote artifacts manifest is not valid JSON, skipped", "job_id", entry.result.ID)
		}
	}
	if o.Source != "" {
		entry.result.Source = o.Source
	}
	// 远端(worker/peer)本地捕获/注入的 session_id 回传落库（P3），让远端执行的 job 也能
	// resume / list --session。空=远端未捕获，不覆盖既有值（与其他字段同语义）。
	if o.SessionID != "" {
		entry.result.SessionID = o.SessionID
	}
	// v32: the worker's own reason the resident session ended (idle_timeout, ...).
	if o.SessionEndReason != "" {
		entry.result.SessionEndReason = o.SessionEndReason
	}
	// WT-01：执行机自报的受管 worktree 位置与分支状态（它持有那台机器的路径）。旧 worker
	// 不发这组字段 → 全空，host 行保持无 worktree（回归红线：不伪造）。
	if o.WorktreePath != "" {
		entry.result.WorktreePath = o.WorktreePath
	}
	if o.WorktreeBranch != "" {
		entry.result.WorktreeBranch = o.WorktreeBranch
	}
	if o.WorktreeBaseSHA != "" {
		entry.result.WorktreeBaseSHA = o.WorktreeBaseSHA
	}
	if o.WorktreeHeadSHA != "" {
		entry.result.WorktreeHeadSHA = o.WorktreeHeadSHA
	}
	if o.CommitsAhead > 0 {
		entry.result.CommitsAhead = o.CommitsAhead
	}
	// SUP-01 C：执行机在它那棵 checkout 上采到的提交（host 没有那棵树）——这是"这个 job
	// 到底交付了什么"的唯一真实记录，随 Outcome 回传落库。旧 worker 不发 → 保持空。
	if o.BaseSHA != "" {
		entry.result.BaseSHA = o.BaseSHA
	}
	if len(o.Commits) > 0 {
		entry.result.Commits = commitsFromRunner(o.Commits)
	}
	// SUP-01 P2: the execution machine ran the job's verify step (it owns the
	// checkout), so its verdict lands here — the host wrote it to the job row and
	// never ran the argv itself.
	if o.Verify != nil {
		v := *o.Verify
		entry.result.Verify = &v
	}
	// SUP-01 E: the execution machine captured the agent's usage (its log stream and
	// stderr tail are over there), so it travels with the rest of the outcome. The
	// value is copied out of the frame's type into the job's own.
	if o.Usage != nil {
		u := *o.Usage
		entry.result.Usage = &u
	}
	// v35: the worker reports the rules it ACTUALLY injected (hub-rendered library
	// rules plus the project file and tracker prime read from its own checkout). A
	// non-empty list replaces the hub's library-only list; an old worker sends none and
	// the hub keeps what it resolved at submit.
	if len(o.Rules) > 0 {
		entry.result.Rules = RuleRefsFromWire(o.Rules)
	}
}

// reportWorkerRuleReport records the worker's injected rule list on the host job
// timeline when it differs from the library-only refs the hub already recorded at submit
// (v35): {names, bytes?, origin}. Identical lists add no duplicate row.
func (s *Service) reportWorkerRuleReport(jobID string, prev []RuleRef, o *runner.Outcome) {
	if len(o.Rules) == 0 {
		return
	}
	reported := RuleRefsFromWire(o.Rules)
	if len(prev) == len(reported) {
		same := true
		for i := range prev {
			if prev[i].Name != reported[i].Name || prev[i].SHA256 != reported[i].SHA256 {
				same = false
				break
			}
		}
		if same {
			return
		}
	}
	names := make([]string, 0, len(reported))
	var total int
	for _, ref := range reported {
		names = append(names, ref.Name)
		total += ref.Bytes
	}
	detail := map[string]any{"names": names}
	if total > 0 {
		detail["bytes"] = total
	}
	if o.Source != "" {
		detail["origin"] = o.Source
	}
	s.recordEvent(jobID, EventJobRulesInjected, detail)
}

// commitsFromRunner copies a remote outcome's commit list onto the job's own type
// (runner stays a leaf and defines its own Commit).
func commitsFromRunner(in []runner.Commit) []Commit {
	out := make([]Commit, 0, len(in))
	for _, c := range in {
		out = append(out, Commit{SHA: c.SHA, Subject: c.Subject})
	}
	return out
}

// captureBaseSHA resolves the commit a job starts from (SUP-01 C): a worktree
// job's baseline when it has one, else `git rev-parse HEAD` in the directory the
// job will run in. A non-repository cwd (or a missing git binary) yields "" — the
// capture is evidence, never a precondition, so it can never fail a job.
func captureBaseSHA(worktreeBase, cwd string) string {
	if worktreeBase != "" {
		return worktreeBase
	}
	if cwd == "" {
		// A remote (worker/peer) host row has no local working directory: the commit
		// base lives on the execution machine, which reports it through the Outcome.
		// Capture nothing here rather than resolving the SERVER's own checkout, which
		// would record a base this job never ran against.
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), diffTimeout)
	defer cancel()
	out, err := gitOut(ctx, cwd, "rev-parse", "HEAD")
	if err != nil {
		return ""
	}
	return out
}

// maxCapturedCommits caps the terminal commit list (SUP-01 C): the newest 50 are
// what a reader can act on, and the todo note quotes far fewer.
const maxCapturedCommits = 50

// captureCommits lists the commits a job produced — `base..HEAD`, newest first,
// abbreviated sha + subject as `git log --oneline` prints them. Empty base, no
// repository, or a git failure yields no commits (best-effort: this is reporting,
// not execution).
func captureCommits(dir, base string) []Commit {
	if base == "" || dir == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), diffTimeout)
	defer cancel()
	out, err := gitOut(ctx, dir, "log", "--oneline", "--no-decorate", "-n", strconv.Itoa(maxCapturedCommits), base+"..HEAD")
	if err != nil || out == "" {
		return nil
	}
	commits := make([]Commit, 0, 8)
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		sha, subject, _ := strings.Cut(line, " ")
		commits = append(commits, Commit{SHA: sha, Subject: strings.TrimSpace(subject)})
	}
	return commits
}

// shouldCaptureDiff reports whether E12 git-diff capture is enabled for the job's
// project (P3). It resolves the ProjectConfig the same way the service does
// elsewhere — s.config().Projects[projectKey] — and honours the capture_diff
// toggle: an explicit false skips capture entirely; nil (unset) or true defers to
// captureDiff's own is-git probe (a non-git cwd then yields no diff). An unknown
// project (should not happen post-validate) also defers to the is-git probe.
func (s *Service) shouldCaptureDiff(projectKey string) bool {
	proj, ok := s.config().Projects[projectKey]
	if !ok {
		return true
	}
	if proj.CaptureDiff != nil && !*proj.CaptureDiff {
		return false
	}
	return true
}

// shouldCaptureDiffForJob resolves the auto/on/off project setting against the
// job identity. Auto keeps diff capture for agent jobs and review-gated jobs,
// while exec jobs without review opt out of the expensive repository scan.
func (s *Service) shouldCaptureDiffForJob(projectKey, agentKey string, requireReview bool) bool {
	proj, ok := s.config().Projects[projectKey]
	if ok && proj.CaptureDiff != nil {
		return *proj.CaptureDiff
	}
	return agentKey != agent.ExecAgentKey || requireReview
}

// jobLimit is a job's own time boundary (gofer-s2er): how many seconds actually bound
// the run and the absolute moment that ends. The zero value means "no deadline" — an
// interactive pty submitted without an explicit timeout — and is what a caller passes
// when the job has none (embeds as Sec == 0 with a zero Deadline).
type jobLimit struct {
	Sec      int64
	Deadline time.Time
}

// jobTimeoutSecEnv / jobDeadlineEnv are the gofer-owned variables that tell a job its own
// limit (gofer-s2er): the effective number of seconds and the moment that expires
// (RFC3339, with the job machine's timezone offset). jobDeadlineEnv is also quoted by
// the prompt line (prompt_sections.go).
const (
	jobTimeoutSecEnv = "GOFER_JOB_TIMEOUT_SEC"
	jobDeadlineEnv   = "GOFER_JOB_DEADLINE"
)

// jobTimeLimit resolves the limit that actually governs one run and the moment it
// expires (gofer-s2er).
//
// timeout is the ADMITTED limit — normalizeTimeout's result, already clamped to the
// project ceiling — so the two variables report what the job really runs under, not what
// the caller asked for (a truncated request is otherwise invisible from inside the job).
//
// A resident ACP session (req.Session) is a conversation rather than one run, so its
// limit is the one that governs the session as a whole:
//   - max_session_sec set: that is the session's bound (the same instant the row records
//     as max_session_deadline_at), because the session outlives any single turn;
//   - no max_session: the session itself is unbounded and only its turns are, one by one,
//     by the admitted timeout — so only the per-turn seconds are reported and there is
//     no deadline: the variables are fixed at process start, and a deadline computed then
//     would already be in the past from the second turn on.
//
// maxSessionDeadlineAt > 0 is the absolute end a serve-recovered session already decided:
// recomputing it from "now" would silently extend (or shorten) the session that is still
// running, so it is taken as given.
//
// A zero limit means "no deadline" (an interactive pty without --timeout): the caller
// injects nothing.
func jobTimeLimit(now time.Time, timeout time.Duration, req *JobRequest, maxSessionDeadlineAt int64) jobLimit {
	sec := int64(timeout / time.Second)
	if req.Session {
		if req.MaxSessionSec > 0 {
			sec = int64(req.MaxSessionSec)
		}
		if maxSessionDeadlineAt > 0 {
			return jobLimit{Sec: sec, Deadline: time.Unix(maxSessionDeadlineAt, 0)}
		}
	}
	if sec <= 0 {
		return jobLimit{}
	}
	if req.Session && req.MaxSessionSec <= 0 {
		return jobLimit{Sec: sec}
	}
	return jobLimit{Sec: sec, Deadline: now.Add(time.Duration(sec) * time.Second)}
}

// goferJobEnv 在 agent-config env 之上注入 gofer 自有的 job 元数据环境变量
// （GOFER_RESULT_DIR / GOFER_CWD / GOFER_JOB_ID），返回新 map（不改入参）。
// 这些是 exec 类 job 定位自身 result_dir 的唯一通道（exec argv 逐字执行、不做
// {{result_dir}} 模板替换），从而让「写 <result_dir>/result.json（E6）/ artifacts/
// （E1）」的产出约定对 exec/wrapper 也可用；cli-agent 仍可继续用 {{result_dir}}。
// 注入值优先于继承的进程 env（util.Environ 中 req.Env 覆盖 os.Environ）。
//
// gofer-s2er：有时限的 job（limit.Sec > 0）额外注入 GOFER_JOB_TIMEOUT_SEC /
// GOFER_JOB_DEADLINE —— agent 在 job 里没有别的途径知道自己的时限，曾把「到达步数
// 上限后的收尾指令」误报成超时提前收尾。没有时限的 job（limit 零值）不注入：一个
// 恒存在但无意义的截止时间只会误导。
func goferJobEnv(base map[string]string, jobID, cwd, resultDir string, limit jobLimit) map[string]string {
	env := map[string]string{
		"GOFER_JOB_ID":     jobID,
		"GOFER_CWD":        cwd,
		"GOFER_RESULT_DIR": resultDir,
	}
	if limit.Sec > 0 {
		env[jobTimeoutSecEnv] = strconv.FormatInt(limit.Sec, 10)
		if !limit.Deadline.IsZero() {
			env[jobDeadlineEnv] = limit.Deadline.Format(time.RFC3339)
		}
	}
	return util.EnvWith(base, env)
}

// jobLimitEnvAtStart re-derives the gofer-owned limit variables from the moment execution
// actually starts (gofer-drlm). Submit composes the prompt and the env for a job that may
// still sit in a queue for a long time — a project / caller / agent slot or a held
// directory lock, none of which counts against the run (F12) — so the absolute end stamped
// there would already be in the past by the time the agent reads it. execute calls this
// right after the last queue is behind the job and before the status flips to running, so
// GOFER_JOB_DEADLINE is start + limit and GOFER_JOB_TIMEOUT_SEC is the admitted seconds.
//
// The session shapes keep jobTimeLimit's rules: max_session bounds a resident session, a
// session already decided by a serve-recovered row keeps that absolute end, and an
// unbounded session reports its per-turn seconds without a deadline.
func (s *Service) jobLimitEnvAtStart(entry *jobEntry, base map[string]string, timeout time.Duration) map[string]string {
	entry.mu.Lock()
	res := entry.result
	entry.mu.Unlock()
	limit := jobTimeLimit(s.nowFn(), timeout,
		&JobRequest{Session: res.Session, MaxSessionSec: res.MaxSessionSec}, res.MaxSessionDeadlineAt)
	// Keep the job id Submit stamped: on a worker it is the hub's id (the credential's job).
	envID := res.ID
	if id := base["GOFER_JOB_ID"]; id != "" {
		envID = id
	}
	return goferJobEnv(base, envID, res.Cwd, res.ResultDir, limit)
}

// renderedCommandJSON 把本次实际执行的命令序列化为审计 JSON：
// {command, args, env_keys}。env 只存 KEY 名、不存值（防 secret 入库，
// SR403/SR805）；env_keys 排序保证稳定输出。远端 runner 的 req.Command 为空
// → 返回 ""（P4 由执行侧回传）。
func renderedCommandJSON(req runner.Request) string {
	if req.Command == "" {
		return ""
	}
	keys := make([]string, 0, len(req.Env))
	for k := range req.Env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	b, err := json.Marshal(struct {
		Command string   `json:"command"`
		Args    []string `json:"args"`
		EnvKeys []string `json:"env_keys,omitempty"`
	}{req.Command, req.Args, keys})
	if err != nil {
		slog.Warn("captureOutcomes: marshal rendered command", "job_id", req.JobID, "err", err)
		return ""
	}
	return string(b)
}

// recoveringErrorPrefix starts the Error a job carries while it waits as `recovering`.
const recoveringErrorPrefix = "recovering: "

// setRecovering moves a RUNNING worker job into the RECOV-01 `recovering` holding
// state: its worker connection dropped, but the hub is holding the job for a bounded
// window while the same worker process may reconnect. It records recovering_since
// and persists the snapshot so the state (and how long it lasts) is queryable from
// CLI/web rather than only visible in logs. Idempotent: a second Suspend is a no-op.
//
// A job that is already terminal (its Result beat the disconnect, or the host
// cancelled it) is NOT flipped back: the terminal state is authoritative.
func (s *Service) setRecovering(entry *jobEntry, jobID, reason string) {
	entry.mu.Lock()
	if isTerminal(entry.result.Status) || entry.result.Status == StatusRecovering {
		entry.mu.Unlock()
		return
	}
	entry.result.Status = StatusRecovering
	entry.result.RecoveringSince = s.nowFn().Unix()
	if reason != "" {
		// Keep the reason visible while the job waits: a `job show` of a recovering
		// job answers WHY it is waiting without a log dive.
		entry.result.Error = recoveringErrorPrefix + reason
	}
	snap := entry.result
	entry.mu.Unlock()

	if err := s.persist(snap); err != nil {
		slog.Warn("persist recovering snapshot", "job_id", jobID, "err", err)
	}
	slog.Info("job.recovering", "event", "job.recovering", "component", "server",
		"job_id", jobID, "worker_id", snap.WorkerID, "reason", reason)
}

// clearRecovering returns a `recovering` job to `running`: the worker process came
// back and still has the job (RECOV-01). It clears recovering_since and the
// recovering reason, and persists the snapshot. A job that is not recovering is
// left alone, so a Resume arriving after the terminal state (or after a redundant
// frame) can never resurrect a finished job.
func (s *Service) clearRecovering(entry *jobEntry, jobID string) {
	entry.mu.Lock()
	if entry.result.Status != StatusRecovering {
		entry.mu.Unlock()
		return
	}
	entry.result.Status = StatusRunning
	entry.result.RecoveringSince = 0
	entry.result.Error = ""
	snap := entry.result
	entry.mu.Unlock()

	if err := s.persist(snap); err != nil {
		slog.Warn("persist resumed snapshot", "job_id", jobID, "err", err)
	}
	slog.Info("job.resumed", "event", "job.resumed", "component", "server",
		"job_id", jobID, "worker_id", snap.WorkerID)
}

// setRunningRenderedCommand applies a rendered command reported by a remote runner
// (worker/peer) while the job is still running, then persists a snapshot so job
// show/web reflect WHAT is running at once — not only at completion (G1). Idempotent
// via first-non-empty-wins: the terminal Outcome's identical rendered command is
// then a no-op, and a local job's inline value (execute.go) is never overwritten.
// Called from the remote runner's frame goroutine, so it locks the entry.
func (s *Service) setRunningRenderedCommand(entry *jobEntry, jobID, rendered string) {
	if rendered == "" {
		return
	}
	entry.mu.Lock()
	if entry.result.RenderedCommand != "" {
		entry.mu.Unlock()
		return
	}
	entry.result.RenderedCommand = rendered
	snap := entry.result
	entry.mu.Unlock()
	if err := s.persist(snap); err != nil {
		slog.Warn("persist running rendered command", "job_id", jobID, "err", err)
	}
}

// setDispatchedWorker records WHICH worker — and which of its PROCESS instances — the
// job was actually dispatched to (RECOV-01 R4). The remote runner resolves the target
// at dispatch time (explicit / label-selected / the runner's configured default, D4),
// so this is the earliest point at which the host row can name it; a D4 job would
// otherwise keep an empty worker_id and be misclassified as a local orphan by
// ReconcileOrphanJobs after a serve restart.
//
// The worker_id column is REUSED (overwriting the request-side value, which is empty
// on the D4 path); worker_instance_id is what lets the NEXT serve process adopt the
// job: only the same worker process may claim it back. Best-effort persistence — a
// write failure is logged, never fatal: the job is already dispatched.
func (s *Service) setDispatchedWorker(entry *jobEntry, jobID, workerID, instanceID string) {
	if workerID == "" {
		return
	}
	entry.mu.Lock()
	same := entry.result.WorkerID == workerID &&
		(instanceID == "" || entry.result.WorkerInstanceID == instanceID)
	if same {
		entry.mu.Unlock()
		return
	}
	entry.result.WorkerID = workerID
	if instanceID != "" {
		entry.result.WorkerInstanceID = instanceID
	}
	snap := entry.result
	entry.mu.Unlock()

	if err := s.persist(snap); err != nil {
		slog.Warn("persist dispatched worker identity", "job_id", jobID, "worker_id", workerID, "err", err)
		return
	}
	slog.Info("job.dispatched_worker", "event", "job.dispatched_worker", "component", "server",
		"job_id", jobID, "worker_id", workerID, "worker_instance_id", instanceID)
}

// readResultJSON 读 <result_dir>/result.json（agent/wrapper 经 {{result_dir}} 模板
// 模板写入）：不存在 → ""；超上限(maxResultJSONBytes)或非法 JSON → 记 warning 返
// ""（不污染 DB）。返回的字符串已是合法 JSON，get_job 透传后前端 JSON.parse。
func readResultJSON(resultDir string) string {
	if resultDir == "" {
		return ""
	}
	p := filepath.Join(resultDir, "result.json")
	fi, err := os.Stat(p)
	if err != nil {
		// 不存在是常态(多数 job 不写 result.json)，不记 warning。
		return ""
	}
	if fi.IsDir() {
		return ""
	}
	if fi.Size() > maxResultJSONBytes {
		slog.Warn("captureOutcomes: result.json too large, skipped", "path", p, "size", fi.Size(), "max", maxResultJSONBytes)
		return ""
	}
	b, err := os.ReadFile(p)
	if err != nil {
		slog.Warn("captureOutcomes: read result.json", "path", p, "err", err)
		return ""
	}
	if !json.Valid(b) {
		slog.Warn("captureOutcomes: result.json is not valid JSON, skipped", "path", p)
		return ""
	}
	return string(b)
}

// ArtifactItem is one entry in a job's产物清单 (E1): a regular file under
// <result_dir>/artifacts/. Name is the path relative to the artifacts dir
// (may contain subdir segments, slash-separated); only metadata is captured —
// the file itself stays on disk and is fetched via the download endpoint.
type ArtifactItem struct {
	Name  string `json:"name"`  // artifacts/ 下相对路径（可含子目录，'/' 分隔）
	Size  int64  `json:"size"`  // 字节
	Mtime int64  `json:"mtime"` // unix 秒
}

// maxArtifacts caps how many artifact entries are captured into the manifest:
// a job that writes a huge tree is truncated to keep the manifest (and DB
// column) bounded. When truncated the manifest still lists the first
// maxArtifacts entries; the rest are reachable on disk but not enumerated.
const maxArtifacts = 500

// ScanArtifacts is the exported entry point for the live-scan fallback used by
// the HTTP list endpoint when a job has no persisted manifest (ArtifactsJSON
// empty). It shares scanArtifacts' semantics (recursive, slash-relative names,
// skip dirs/symlinks, cap maxArtifacts, missing dir → nil).
func ScanArtifacts(resultDir string) []ArtifactItem { return scanArtifacts(resultDir) }

// scanArtifacts enumerates the regular files under <result_dir>/artifacts/
// (recursive, relative names). It is best-effort: a missing artifacts dir or a
// walk error yields nil. Directories and symlinks are skipped (symlinks never
// recursed and never listed, so a malicious symlink cannot inflate or escape
// the manifest). At most maxArtifacts entries are returned. Names use forward
// slashes regardless of platform so they round-trip into the download URL.
func scanArtifacts(resultDir string) []ArtifactItem {
	if resultDir == "" {
		return nil
	}
	base := filepath.Join(resultDir, "artifacts")
	fi, err := os.Stat(base)
	if err != nil || !fi.IsDir() {
		// 不存在/非目录是常态（多数 job 不产物），不记 warning。
		return nil
	}

	var items []ArtifactItem
	truncated := false
	walkErr := filepath.WalkDir(base, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			// 单个条目读失败：跳过它，不中断整体扫描。
			return nil
		}
		if path == base {
			return nil
		}
		// 跳目录（仍递归进入）与软链（不 stat 目标、不列出、不跟随）。
		if d.IsDir() {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if !d.Type().IsRegular() {
			return nil // 设备/管道/socket 等非常规文件不列。
		}
		if len(items) >= maxArtifacts {
			truncated = true
			return filepath.SkipAll
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		rel, err := filepath.Rel(base, path)
		if err != nil {
			return nil
		}
		items = append(items, ArtifactItem{
			Name:  filepath.ToSlash(rel),
			Size:  info.Size(),
			Mtime: info.ModTime().Unix(),
		})
		return nil
	})
	if walkErr != nil {
		slog.Warn("captureOutcomes: scan artifacts", "base", base, "err", walkErr)
	}
	if truncated {
		slog.Warn("captureOutcomes: artifacts exceed cap, manifest truncated", "base", base, "cap", maxArtifacts)
	}
	return items
}
