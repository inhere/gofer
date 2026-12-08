package job

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"

	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/jobstore"
)

func marshalUncommittedFiles(files []string) string {
	if len(files) == 0 {
		return ""
	}
	b, _ := json.Marshal(files)
	return string(b)
}

func unmarshalUncommittedFiles(raw string) []string {
	var files []string
	_ = json.Unmarshal([]byte(raw), &files)
	return files
}

// persist upserts one JobResult snapshot into the metadata store, stamping
// UpdatedAt with the current time. It returns the write error so finish can gate
// eviction on a durable terminal write; non-terminal callers (queued/running/
// interaction snapshots, where the entry stays in memory) ignore it best-effort.
func (s *Service) persist(snap JobResult) error {
	snap.UpdatedAt = s.nowFn().Unix()
	defer s.signalJob(snap.ID)
	if err := s.meta.UpsertJob(toRecord(snap)); err != nil {
		return err
	}
	if snap.EndedAt != 0 {
		if report, err := readReportTail(snap.ResultDir); err == nil {
			if err := s.meta.SyncTextRefs("job", snap.ID, "report", report); err != nil {
				return err
			}
		}
	}
	return nil
}

const reportRefMaxBytes = 64 * 1024

func readReportTail(dir string) (string, error) {
	if dir == "" {
		return "", os.ErrNotExist
	}
	f, err := os.Open(filepath.Join(dir, "stdout.log"))
	if err != nil {
		return "", err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return "", err
	}
	start := st.Size() - reportRefMaxBytes
	if start < 0 {
		start = 0
	}
	if _, err := f.Seek(start, io.SeekStart); err != nil {
		return "", err
	}
	b, err := io.ReadAll(io.LimitReader(f, reportRefMaxBytes))
	return string(b), err
}

// toRecord projects a JobResult onto the neutral jobstore.JobRecord written to
// SQLite. SP5 carries RequestJSON into the request_json column (the on-disk
// request.json file is no longer written). WorkerID is mapped through for
// ws-worker jobs (jobs.worker_id already exists from C1; no migration).
func toRecord(r JobResult) jobstore.JobRecord {
	return jobstore.JobRecord{
		ID:          r.ID,
		ProjectKey:  r.ProjectKey,
		Agent:       r.Agent,
		ResumeAgent: r.ResumeAgent,
		Runner:      r.Runner,
		Interactive: r.Interactive,
		ReadOnly:    r.ReadOnly,
		// JOB-11：同 cwd 独占决策（提交期定死，见 resolveDirExclusive）。
		DirExclusive: r.DirExclusive,
		// 人工验收（GATE-01 S3）：是否要求验收 + 验收决定审计。
		RequireReview:    r.RequireReview,
		ReviewedBy:       r.ReviewedBy,
		ReviewedAt:       r.ReviewedAt,
		ReviewNote:       r.ReviewNote,
		WorkerID:         r.WorkerID,
		WorkerInstanceID: r.WorkerInstanceID,
		Status:           r.Status,
		ExitCode:         r.ExitCode,
		Cwd:              r.Cwd,
		ResultDir:        r.ResultDir,
		RequestJSON:      r.RequestJSON,
		SessionStateJSON: marshalSessionState(r),
		Error:            r.Error,
		StartedAt:        r.StartedAt,
		QueuedAt:         r.QueuedAt,
		EndedAt:          r.EndedAt,
		UpdatedAt:        r.UpdatedAt,
		CallerID:         r.CallerID,
		OriginCaller:     r.OriginCaller,
		ScheduleID:       r.ScheduleID,
		ScheduleTrigger:  r.ScheduleTrigger,
		SourceSessionID:  r.SourceSessionID,
		RequestID:        r.RequestID,
		// 产出与审计字段（job-outcomes-audit）。
		RenderedCommand:      r.RenderedCommand,
		ResultJSON:           r.ResultJSON,
		ArtifactsJSON:        r.ArtifactsJSON,
		DiffSummary:          r.DiffSummary,
		UncommittedFilesJSON: marshalUncommittedFiles(r.UncommittedFiles),
		UncommittedCount:     r.UncommittedCount,
		NDJSONKept:           r.NDJSONKept,
		NDJSONDropped:        r.NDJSONDropped,
		NDJSONTruncated:      r.NDJSONTruncated,
		Source:               r.Source,
		TagsJSON:             marshalTags(r.Tags),
		// 工作流(job 链)：step-job 反向关联其 workflow + 1-based 步序号 + 重试 attempt。
		WorkflowID: r.WorkflowID,
		StepIndex:  r.StepIndex,
		Attempt:    r.Attempt,
		FanIndex:   r.FanIndex, // P2: fan-out 并行序号
		// session 捕获：底层 agent CLI 会话标识（注入/捕获）。
		SessionID:         r.SessionID,
		StopReason:        r.StopReason,
		WrapUp:            r.WrapUp,
		ResumedFrom:       r.ResumedFrom,
		AutoResumeAttempt: r.AutoResumeAttempt,
		AutoResumedBy:     r.AutoResumedBy,
		// 提交来源（provenance）：渠道 + 来源主机/IP。
		Channel: r.Channel,
		Client:  r.Client,
		// 套娃防护（supervisor-routing P2.2）：角色预设名（如 supervisor），路由器据此识别 sup 自身的 interaction。
		Role:        r.Role,
		PlanID:      r.PlanID,
		SourceJobID: r.SourceJobID,
		// plan todo 联动 + 提交采集（SUP-01 C）。
		TodoID:      r.TodoID,
		BaseSHA:     r.BaseSHA,
		CommitsJSON: marshalCommits(r.Commits),
		// verify 步骤（SUP-01 P2）：无步骤 → ""（读回即"未跑验证"）。
		VerifyJSON: marshalVerify(r.Verify),
		// agent 故障转移（SUP-01 P3）：失败归类 + 转移链两端 + 调用方原请求的 agent +
		// 提交时冻结的候选计划。无候选 → ""（读回即"这条链没有候选"，不会伪造成转移过）。
		FailureClass:   r.FailureClass,
		FellBackFrom:   r.FellBackFrom,
		FellBackTo:     r.FellBackTo,
		RequestedAgent: r.RequestedAgent,
		FallbackJSON:   marshalFallback(r.Fallback),
		// 用量/成本（SUP-01 E）：未采集到 → ""（读回即"没有用量"）。
		UsageJSON: marshalUsage(r.Usage),
		// 文件传输（XFER-01 X2）：该 job 的 upload/collect 摘要；没带文件 → ""（读回即
		// "这个 job 没有传输"，不会伪造成一份空摘要）。
		XferJSON: marshalXfer(r.Xfer),
		// 技能绑定（JOB-10）：该 job 实际绑定的技能清单；没绑定 → ""（读回即"没绑技能"，
		// 不会伪造成挂载过）。清单由执行机渲染进 prompt，这一列是"这次运行带了哪些规矩"
		// 的事后答案（job show / web job 详情读它）。
		SkillsJSON: marshalSkills(r.Skills),
		// MCP 注册表（MCP-06）：绑定的 MCP 名字；没绑 → ""。
		MCPJSON: marshalSkills(r.MCP),
		// 交付（GIT-02）：合并 / 推送 / PR 的结果；没交付 → ""。
		DeliveryJSON:     marshalDelivery(r.Delivery),
		CheckJSON:        r.CheckJSON,
		CheckResumeCount: r.CheckResumeCount,
		CheckError:       r.CheckError,
		// 强制规则（JOB-06①）：该 job 实际注入的规则 [{name,sha256}]；没注入 → ""（读回即
		// "没有规则"，不会伪造成注入过）。prompt 本身（request_json）记"agent 读到了什么"，
		// 这一列记"读的是哪个版本"，规则库改过之后这对组合才回答得了事后追问。
		RulesJSON: marshalRules(r.Rules),
		// 领导回合（MCP-05 阶段 B）：leader job 所属的 plan；普通 job 为 ""（旧行同样读回
		// ""，即"不是 leader job"）。它是 server 侧盖章、客户端不可设的标记。
		LeaderOfPlan: r.LeaderOfPlan,
		// job 超时上限可配（bd h-aii-s9ck）：生效 deadline + 请求值 + 截断标记三元组。
		TimeoutSec:          r.TimeoutSec,
		RequestedTimeoutSec: r.RequestedTimeoutSec,
		TimeoutClamped:      r.TimeoutClamped,
		TimeoutLimitSource:  r.TimeoutLimitSource,
		// RECOV-01：进入 recovering 的时刻（0=不在 recovering）。
		RecoveringSince: r.RecoveringSince,
		// WT-01：受管 worktree 的交付物位置与分支状态。
		WorktreePath:      r.WorktreePath,
		WorktreeBranch:    r.WorktreeBranch,
		WorktreeLinksJSON: marshalStringList(r.WorktreeLinks),
		WorktreeBaseSHA:   r.WorktreeBaseSHA,
		WorktreeHeadSHA:   r.WorktreeHeadSHA,
		CommitsAhead:      r.CommitsAhead,
		// gofer-9b1b：待批状态（截止时刻单列，供到期扫描走部分索引）。
		HoldExpiresAt: holdExpiresAt(r),
		HoldJSON:      marshalHold(r.Hold, r.holdSecret),
	}
}

// marshalStringList 把一个字符串清单序列化入库（worktree links 等）；空/失败存 ""。
func marshalStringList(list []string) string {
	if len(list) == 0 {
		return ""
	}
	b, err := json.Marshal(list)
	if err != nil {
		return ""
	}
	return string(b)
}

// unmarshalStringList 读回 marshalStringList 写入的列；空/非法返回 nil。
func unmarshalStringList(s string) []string {
	if s == "" {
		return nil
	}
	var list []string
	if json.Unmarshal([]byte(s), &list) != nil {
		return nil
	}
	return list
}

// marshalTags 把 tags 序列化为 tags_json 入库原文（E5）。best-effort：空/失败存 ""。
func marshalTags(tags []string) string {
	if len(tags) == 0 {
		return ""
	}
	b, err := json.Marshal(tags)
	if err != nil {
		return ""
	}
	return string(b)
}

// unmarshalTags 把 tags_json 原文反序列化为 tags（E5）。空/非法返回 nil（omitempty 不出现）。
func unmarshalTags(s string) []string {
	if s == "" {
		return nil
	}
	var t []string
	if json.Unmarshal([]byte(s), &t) != nil {
		return nil
	}
	return t
}

// marshalSkills 把该 job 绑定的技能清单（JOB-10）序列化为 jobs.skills_json 原文。
// best-effort：空/失败存 ""（读回即"没绑技能"）。
func marshalSkills(skills []string) string {
	if len(skills) == 0 {
		return ""
	}
	b, err := json.Marshal(skills)
	if err != nil {
		return ""
	}
	return string(b)
}

// marshalRules 把该 job 注入的规则清单（JOB-06①，[{name,sha256}]）序列化为
// jobs.rules_json 原文。best-effort：空/失败存 ""（读回即"没注入规则"，读作"没有"，
// 不会把历史 job 伪造成注入过）。
func marshalRules(rules []RuleRef) string {
	if len(rules) == 0 {
		return ""
	}
	b, err := json.Marshal(rules)
	if err != nil {
		return ""
	}
	return string(b)
}

// unmarshalRules 读回 jobs.rules_json。空/损坏 → nil（"没注入规则"），不伪造清单。
func unmarshalRules(s string) []RuleRef {
	if s == "" {
		return nil
	}
	var out []RuleRef
	if json.Unmarshal([]byte(s), &out) != nil {
		return nil
	}
	return out
}

// unmarshalSkills 读回 jobs.skills_json。空/损坏 → nil（"没绑技能"），不伪造清单。
func unmarshalSkills(s string) []string {
	if s == "" {
		return nil
	}
	var out []string
	if json.Unmarshal([]byte(s), &out) != nil {
		return nil
	}
	return out
}

// marshalCommits serialises the captured commit list (SUP-01 C) into
// jobs.commits_json. Empty / failed → "" (the column then reads back as none).
func marshalCommits(commits []Commit) string {
	if len(commits) == 0 {
		return ""
	}
	b, err := json.Marshal(commits)
	if err != nil {
		return ""
	}
	return string(b)
}

// unmarshalCommits rebuilds the commit list from jobs.commits_json. A malformed
// blob yields no commits rather than failing the read of the whole job row.
func unmarshalCommits(s string) []Commit {
	if s == "" {
		return nil
	}
	var c []Commit
	if json.Unmarshal([]byte(s), &c) != nil {
		return nil
	}
	return c
}

// marshalVerify serialises the verify step's result (SUP-01 P2) into
// jobs.verify_json. A job without a step (or a marshal failure) stores "" — the
// column then reads back as "no verify step", which is exactly the pre-P2 meaning.
func marshalVerify(v *VerifyResult) string {
	if v == nil {
		return ""
	}
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return string(b)
}

// unmarshalVerify rebuilds the verify result from jobs.verify_json. A malformed blob
// yields none rather than failing the read of the whole job row.
func unmarshalVerify(s string) *VerifyResult {
	if s == "" {
		return nil
	}
	var v VerifyResult
	if json.Unmarshal([]byte(s), &v) != nil {
		return nil
	}
	return &v
}

// marshalFallback serialises a job's failover plan (SUP-01 P3) into
// jobs.fallback_json. A job with no candidates (or a marshal failure) stores "" —
// the column then reads back as "no chain", which is exactly the meaning for a job
// that never had one.
func marshalFallback(f *FallbackState) string {
	if f == nil || len(f.Candidates) == 0 {
		return ""
	}
	b, err := json.Marshal(f)
	if err != nil {
		return ""
	}
	return string(b)
}

// unmarshalFallback rebuilds the failover plan from jobs.fallback_json. A malformed
// blob yields none rather than failing the read of the whole job row.
func unmarshalFallback(s string) *FallbackState {
	if s == "" {
		return nil
	}
	var f FallbackState
	if json.Unmarshal([]byte(s), &f) != nil || len(f.Candidates) == 0 {
		return nil
	}
	return &f
}

// marshalUsage serialises a job's token/cost accounting (SUP-01 E) into
// jobs.usage_json. A job that captured none (or a marshal failure) stores "" — the
// column then reads back as "no usage", never as a zero tally.
func marshalUsage(u *Usage) string {
	if u == nil {
		return ""
	}
	b, err := json.Marshal(u)
	if err != nil {
		return ""
	}
	return string(b)
}

// unmarshalUsage rebuilds the usage from jobs.usage_json. A malformed blob yields
// none rather than failing the read of the whole job row.
func unmarshalUsage(s string) *Usage {
	if s == "" {
		return nil
	}
	var u Usage
	if json.Unmarshal([]byte(s), &u) != nil {
		return nil
	}
	return &u
}

// fromRecord rebuilds a JobResult from a persisted jobstore.JobRecord. It is the
// read path for ListJobs/Get when a job is not (or no longer) in memory.
func fromRecord(rec jobstore.JobRecord) JobResult {
	var request JobRequest
	_ = json.Unmarshal([]byte(rec.RequestJSON), &request)
	result := JobResult{
		ID:                rec.ID,
		ProjectKey:        rec.ProjectKey,
		Agent:             rec.Agent,
		ResumeAgent:       rec.ResumeAgent,
		Runner:            rec.Runner,
		Messenger:         request.MessengerMeta,
		Model:             request.Model,
		FromSession:       request.FromSession,
		Acceptance:        request.Acceptance,
		CheckPrompt:       request.CheckPrompt,
		CheckPromptSource: request.CheckPromptSource,
		Scope:             request.Scope,
		// gofer-3nxa.2: whether the finish captures memory candidates.
		KnowledgeCapture: request.KnowledgeCapture,
		Budget:           request.Budget.Normalize(),
		ReadDirs:         request.ReadDirs,
		AllowDetach:      request.AllowDetach,
		Title:            TitleFromRequestJSON(rec.RequestJSON),
		Interactive:      rec.Interactive,
		ReadOnly:         rec.ReadOnly,
		// JOB-11：旧行 COALESCE 成 0 = "共享"，正是 JOB-11 之前的语义。
		DirExclusive: rec.DirExclusive,
		LockPaths:    request.LockPaths,
		LockSource:   request.LockSource,
		// 人工验收（GATE-01 S3）：旧行全为 0/空 = "未要求、未验收"。
		RequireReview: rec.RequireReview,
		ReviewedBy:    rec.ReviewedBy,
		ReviewedAt:    rec.ReviewedAt,
		ReviewNote:    rec.ReviewNote,
		WorkerID:      rec.WorkerID,
		// RECOV-01 R4：dispatch 时记录的 worker 进程 nonce（旧行 ""＝无法被收养）。
		WorkerInstanceID: rec.WorkerInstanceID,
		Status:           rec.Status,
		ExitCode:         rec.ExitCode,
		Cwd:              rec.Cwd,
		ResultDir:        rec.ResultDir,
		RequestJSON:      rec.RequestJSON,
		StartedAt:        rec.StartedAt,
		QueuedAt:         rec.QueuedAt,
		EndedAt:          rec.EndedAt,
		UpdatedAt:        rec.UpdatedAt,
		Error:            rec.Error,
		CallerID:         rec.CallerID,
		OriginCaller:     rec.OriginCaller,
		ScheduleID:       rec.ScheduleID,
		ScheduleTrigger:  rec.ScheduleTrigger,
		SourceSessionID:  rec.SourceSessionID,
		// gofer-3db4: the job's end-notification request, recovered from request_json
		// (no column) — the terminal notify reads it off this snapshot.
		Notify:        request.Notify,
		NotifySession: request.NotifySession,
		RequestID:     rec.RequestID,
		// 产出与审计字段（job-outcomes-audit）。
		RenderedCommand:  rec.RenderedCommand,
		ResultJSON:       rec.ResultJSON,
		ArtifactsJSON:    rec.ArtifactsJSON,
		DiffSummary:      rec.DiffSummary,
		UncommittedFiles: unmarshalUncommittedFiles(rec.UncommittedFilesJSON),
		UncommittedCount: rec.UncommittedCount,
		NDJSONKept:       rec.NDJSONKept,
		NDJSONDropped:    rec.NDJSONDropped,
		NDJSONTruncated:  rec.NDJSONTruncated,
		Source:           rec.Source,
		Tags:             unmarshalTags(rec.TagsJSON),
		// 工作流(job 链)。
		WorkflowID: rec.WorkflowID,
		StepIndex:  rec.StepIndex,
		Attempt:    rec.Attempt,
		FanIndex:   rec.FanIndex, // P2: fan-out 并行序号
		// session 捕获：底层 agent CLI 会话标识（注入/捕获）。
		SessionID:         rec.SessionID,
		StopReason:        rec.StopReason,
		WrapUp:            rec.WrapUp,
		ResumedFrom:       rec.ResumedFrom,
		AutoResumeAttempt: rec.AutoResumeAttempt,
		AutoResumedBy:     rec.AutoResumedBy,
		// 提交来源（provenance）：渠道 + 来源主机/IP。
		Channel: rec.Channel,
		Client:  rec.Client,
		// 套娃防护（supervisor-routing P2.2）：角色预设名，路由器据此识别 sup 自身的 interaction。
		Role:        rec.Role,
		PlanID:      rec.PlanID,
		SourceJobID: rec.SourceJobID,
		// plan todo 联动 + 提交采集（SUP-01 C）：旧行空 = 未挂 todo / 未采集。
		TodoID:  rec.TodoID,
		BaseSHA: rec.BaseSHA,
		Commits: unmarshalCommits(rec.CommitsJSON),
		// issue / tracker 关联没有独立列，只在 request_json 里：从这里读回，否则已逐出
		// 内存的 job（以及重启后从库重建的运行中 job）会丢掉关联与凭据作用域。
		IssueID:   request.IssueID,
		TrackerID: request.TrackerID,
		// verify 步骤（SUP-01 P2）：旧行 "" = 无步骤（nil），不伪造成"已验证"。
		Verify: unmarshalVerify(rec.VerifyJSON),
		// agent 故障转移（SUP-01 P3）：旧行 "" = 未分类 / 不在这条链上，不伪造成转移过的 job。
		FailureClass:   rec.FailureClass,
		FellBackFrom:   rec.FellBackFrom,
		FellBackTo:     rec.FellBackTo,
		RequestedAgent: rec.RequestedAgent,
		Fallback:       unmarshalFallback(rec.FallbackJSON),
		// 用量/成本（SUP-01 E）：旧行 "" = 未采集，不伪造成 0 用量。
		Usage: unmarshalUsage(rec.UsageJSON),
		// 文件传输（XFER-01 X2）：旧行 "" = 该 job 没带文件（nil），不伪造空摘要。
		Xfer: unmarshalXfer(rec.XferJSON),
		// 技能绑定（JOB-10）：旧行 "" = 没绑技能（nil），不伪造成挂载过。
		Skills:           unmarshalSkills(rec.SkillsJSON),
		MCP:              unmarshalSkills(rec.MCPJSON),
		Delivery:         unmarshalDelivery(rec.DeliveryJSON),
		CheckJSON:        rec.CheckJSON,
		CheckResumeCount: rec.CheckResumeCount,
		CheckError:       rec.CheckError,
		ResultDecision:   rec.ResultDecision,
		ResultReason:     rec.ResultReason,
		ResultReportJSON: rec.ResultReportJSON,
		ResultAttempt:    rec.ResultAttempt,
		// 强制规则（JOB-06①）：旧行 "" = 没注入规则（nil），不伪造成注入过。
		Rules: unmarshalRules(rec.RulesJSON),
		// 领导回合（MCP-05 阶段 B）：旧行 "" = 不是 leader job。
		LeaderOfPlan: rec.LeaderOfPlan,
		// job 超时上限可配（bd h-aii-s9ck）：生效 deadline + 请求值 + 截断标记。旧行全为
		// 0/false = "未记录"（旧 job 早于该列），不会伪装成"被截断"。
		TimeoutSec:          rec.TimeoutSec,
		RequestedTimeoutSec: rec.RequestedTimeoutSec,
		TimeoutClamped:      rec.TimeoutClamped,
		TimeoutLimitSource:  rec.TimeoutLimitSource,
		TimeoutLimitKey:     config.TimeoutLimitKey(rec.TimeoutLimitSource, rec.ProjectKey),
		// RECOV-01：进入 recovering 的时刻（旧行 0 = 从未 recovering）。
		RecoveringSince: rec.RecoveringSince,
		// WT-01：受管 worktree（旧行空/0 = 该 job 没有 worktree）。
		WorktreePath:    rec.WorktreePath,
		WorktreeBranch:  rec.WorktreeBranch,
		WorktreeLinks:   unmarshalStringList(rec.WorktreeLinksJSON),
		WorktreeBaseSHA: rec.WorktreeBaseSHA,
		WorktreeHeadSHA: rec.WorktreeHeadSHA,
		CommitsAhead:    rec.CommitsAhead,
	}
	// gofer-9b1b：旧行/从未待批 "" = nil。
	result.Hold, result.holdSecret = unmarshalHold(rec.HoldJSON)
	var state sessionState
	_ = json.Unmarshal([]byte(rec.SessionStateJSON), &state)
	result.Session = state.Session
	result.Hosted = state.Hosted
	result.TurnNo = state.TurnNo
	result.IdleTimeoutSec = state.IdleTimeoutSec
	result.MaxSessionSec = state.MaxSessionSec
	result.IdleDeadlineAt = state.IdleDeadlineAt
	result.MaxSessionDeadlineAt = state.MaxSessionDeadlineAt
	result.SessionEndReason = state.SessionEndReason
	result.SessionEnding = state.SessionEnding
	result.SessionImages = state.SessionImages
	result.HeldLockPaths = state.HeldLockPaths
	return result
}

type sessionState struct {
	Session              bool     `json:"session"`
	Hosted               bool     `json:"hosted,omitempty"`
	TurnNo               int      `json:"turn_no"`
	IdleTimeoutSec       int      `json:"idle_timeout_sec"`
	MaxSessionSec        int      `json:"max_session_sec"`
	IdleDeadlineAt       int64    `json:"idle_deadline_at"`
	MaxSessionDeadlineAt int64    `json:"max_session_deadline_at"`
	SessionEndReason     string   `json:"session_end_reason"`
	SessionEnding        bool     `json:"session_ending,omitempty"`
	SessionImages        bool     `json:"session_images,omitempty"`
	HeldLockPaths        []string `json:"held_lock_paths"`
}

func marshalSessionState(r JobResult) string {
	if !r.Session {
		return ""
	}
	b, _ := json.Marshal(sessionState{
		Session: r.Session, Hosted: r.Hosted, TurnNo: r.TurnNo,
		IdleTimeoutSec: r.IdleTimeoutSec, MaxSessionSec: r.MaxSessionSec,
		IdleDeadlineAt: r.IdleDeadlineAt, MaxSessionDeadlineAt: r.MaxSessionDeadlineAt,
		SessionEndReason: r.SessionEndReason,
		SessionEnding:    r.SessionEnding,
		SessionImages:    r.SessionImages,
		HeldLockPaths:    r.HeldLockPaths,
	})
	return string(b)
}

// TitleFromRequestJSON recovers the optional job Title from the persisted
// request_json blob. The jobs table has no title column (SP5), so the DB read
// path (fromRecord) parses it back out of the stored JobRequest to keep Title
// round-tripping through Get/ListJobs.
func TitleFromRequestJSON(s string) string {
	if s == "" {
		return ""
	}
	var t struct {
		Title string `json:"title"`
	}
	_ = json.Unmarshal([]byte(s), &t)
	return t.Title
}

func marshalDelivery(d *DeliveryResult) string {
	if d == nil {
		return ""
	}
	b, err := json.Marshal(d)
	if err != nil {
		return ""
	}
	return string(b)
}

// DeliveryFromJSON decodes a stored delivery outcome (jobstore.JobRecord.DeliveryJSON)
// for read views that only hold the record; nil when empty or undecodable.
func DeliveryFromJSON(s string) *DeliveryResult { return unmarshalDelivery(s) }

func unmarshalDelivery(s string) *DeliveryResult {
	if s == "" {
		return nil
	}
	var d DeliveryResult
	if json.Unmarshal([]byte(s), &d) != nil {
		return nil
	}
	return &d
}
