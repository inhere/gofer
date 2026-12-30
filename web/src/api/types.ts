// 后端 API 形状（snake_case，全部 /v1 前缀）。与 internal handler 对齐。
import type { TodayCardKind, WaitingCategory } from './today'

export type JobStatus =
  | 'queued'
  | 'running'
  | 'awaiting_input'
  | 'pending_interaction'
  | 'done'
  | 'failed'
  | 'cancelled'
  | 'timeout'
  // RECOV-01：worker 连接断开后 job 被 held（非终态），等同一 worker 进程在窗口内重连续接；
  // 窗口超时/换实例 → failed(worker_lost)。枚举尾部追加，与后端 job.StatusRecovering 对齐。
  | 'recovering'
  // GATE-01 S3：人工验收。needs_review = agent 正常完成但等人 accept/reject（非终态、
  // 但进程已结束：它和 pending_interaction 一样"等人"，只是等的不是 agent 继续跑）；
  // rejected = 人拒绝（终态），与 failed 一样算失败但不会被自动重试/续投。
  | 'needs_review'
  | 'rejected'
  // JOB-11：同 cwd 串行锁——可写 agent job 独占其工作目录时，排在后面的 job 停在这个
  // 非终态（等同 queued：不占执行位、可取消），拿到锁才转 running。统计数据把它并入
  // queued（见 /v1/stats）。与后端 job.StatusWaitingDir 对齐。
  | 'waiting_dir'
  // gofer-9b1b 待批 job（--hold）：提交后停在这里等人批准才派发（非终态、不占名额与目录锁，
  // 纯数据库态）。批准 → queued 照常执行；拒绝 / 超时 / 提交者撤回 → cancelled（命令没跑）。
  | 'awaiting_approval'
  // gofer-dzv3 一键更新「空闲时更新」：更新等到机器空闲才重启，期间新提交的 job 停在这里
  // （非终态、不占名额与目录锁，与 awaiting_approval 一样是纯数据库态）。新的 server 起来 / 更新
  // 失败、超时或被取消时由更新自己放行——同一 job id 照常开跑，不需要任何人批准。
  | 'paused_for_update'

// 待批 job 的 hold 记录（gofer-9b1b，后端 job.HoldState，omitempty）：提交时定下理由、超时与
// 来源；exec job 带 command（argv，已脱敏），agent job 带 prompt_preview（调用方 prompt 的开头，
// 不含注入的规则段）。decision 等四个字段在有了结论后才有：approved / rejected / expired /
// cancelled（提交者撤回）。
export type HoldDecision = 'approved' | 'rejected' | 'expired' | 'cancelled'

export interface JobHold {
  reason?: string
  timeout_sec: number
  // 过期时刻（unix 秒，提交时定死）；过了仍没人批 → cancelled（error "hold expired"）。
  expires_at: number
  // 提交来源：job:<id>（job 凭据）/ agent-session:<id>（agent 会话）/ 提交渠道（cli / web / mcp …）
  origin?: string
  command?: string[]
  prompt_preview?: string
  decision?: HoldDecision | string
  decided_by?: string
  decided_at?: number
  note?: string
}

export interface Job {
  id: string
  project_key: string
  agent: string
  resume_agent?: string
  runner: string
  messenger?: {
    target_session?: string
    message?: string
    channel?: 'resident' | 'one-shot' | string
  }
  // 可选的人类可读任务名（后端 omitempty；来自原始请求，经 request_json 回放）
	title?: string
	issue_id?: string
  status: JobStatus
  // 交互式 pty job（后端 omitempty）；详情页据此决定是否展示终端入口。
  interactive?: boolean
  // 只读 job（bd h-aii-0ql3，后端 omitempty）：cli-agent 走 read_only_args 沙箱参数、
  // acp-agent 走 session/set_mode；列表打 [只读] 徽章、详情展示一行。
  read_only?: boolean
  // N1 §B（后端 omitempty）：该 job 请求的模型；空 = agent 自身默认。
  model?: string
  // N2 §B（后端 omitempty）：该 job 的预算上限（已合并 agent / 项目默认）；已用见 usage。
  budget?: JobBudget
  // gofer-3nxa.4（后端 omitempty）：验收标准原文（markdown）；验收面板逐条勾选对照。
  acceptance?: string
  // gofer-3nxa.3（后端 omitempty）：声明的改动范围（路径 glob）；Diff 页签据此标「范围外」。
  scope?: string[]
  // JOB-11（后端 omitempty）：dir_exclusive=该 job 提交期定下的同 cwd 独占决策（可写
  // agent job 默认独占）；waiting_on_job 只在 status=waiting_dir 时有值，指向持有目录锁的
  // job id（详情/日程表据此说明"在等谁"）。
  dir_exclusive?: boolean
  // 本次实际传给 agent 的只读参考目录。
  read_dirs?: string[]
  lock_paths?: string[]
  held_lock_paths?: string[]
  // ACP 持续会话：会话模式、轮次与等待输入时限。
  session?: boolean
  turn_no?: number
  // hosted: the session never ends for being idle and has no maximum length.
  hosted?: boolean
  // allow_detach（后端 omitempty）：job 起的进程在 job 结束 / 超时 / 取消后继续运行（T1 的
  // --allow-detach）。概览里据此打「允许脱离」徽标；false / 缺省 = 仍随 job 一起结束。
  allow_detach?: boolean
  idle_timeout_sec?: number
  max_session_sec?: number
  idle_deadline_at?: number
  max_session_deadline_at?: number
  session_end_reason?: string
  session_ending?: boolean
  waiting_on_job?: string
  // 人工验收（GATE-01 S3，后端 omitempty）：require_review=该 job 要人验收（正常完成
  // 落在 needs_review）；reviewed_by/at/note=已经做出的裁决（谁/何时/为什么）。needs_review
  // 时后者为空，正说明还没人裁。
  require_review?: boolean
  reviewed_by?: string
  reviewed_at?: number
  review_note?: string
  // 待批（gofer-9b1b，后端 omitempty）：只有用 --hold 提交过的 job 才有；批准后仍保留（含决定）。
  hold?: JobHold
  // 仅 job 详情端点计算；list 端点无该字段。
  can_attach?: boolean
  can_delete?: boolean
  exit_code: number
  cwd: string
  result_dir: string
  // runner=worker 时实际执行该 job 的 worker（后端 omitempty；显式或按 labels 选中）
  worker_id?: string
  // Unix 秒（后端 int64）
  started_at: number
  ended_at?: number
  // 生效的 job 超时时间（服务端上限夹紧后的值）；0/缺省表示不限时。
  timeout_sec?: number
  // 提交者请求的超时时间；仅在与生效值不同时用于说明夹紧原因。
  requested_timeout_sec?: number
  // 服务端把请求时限截到上限时由后端标出（gofer-ea2i）：timeout_clamped=true 表示发生过
  // 夹紧；timeout_limit_source 是哪一级上限（project | server）；timeout_limit_key 是那条
  // 配置键（server.max_job_timeout_sec / projects.<key>.max_timeout_sec）。详情页用它们说明
  // 「实际时限为什么比要求的短」。
  timeout_clamped?: boolean
  timeout_limit_source?: string
  timeout_limit_key?: string
  // RECOV-01：进入 recovering 的 unix 秒（后端 omitempty，0/缺省=不在 recovering）。详情页据此
  // 展示 job 在等 worker 重连了多久。
  recovering_since?: number
  error?: string
  // 产出与审计（job-outcomes-audit）：均为 JSON 字符串，前端 JSON.parse。
  // 渲染命令 {command,args,env_keys}（E15，后端 omitempty）。
  rendered_command?: string
  // 结构化结果，<result_dir>/result.json 原文（E6，后端 omitempty）。
  result_json?: string
  // git diff --stat 截断摘要（E12，P3 起填充；纯文本，非 JSON）。
  diff_summary?: string
  // GIT-01：本轮新增且未提交的路径（最多 200）与完整计数。
  uncommitted_files?: string[]
  uncommitted_count?: number
  // 执行来源（P4，后端 omitempty）：""(本机) / "worker:<id>" / "peer:<name>"。
  // 远端执行时填充，产出面板据此标注「在 worker/peer 执行」，远端产物文件留执行机。
  source?: string
  // 自由标签（E5，后端 omitempty）：来自提交时的 tags，支持 ?tag= 检索，行内渲染徽标。
  tags?: string[]
  // 底层 agent CLI 会话标识（session-capture，后端 omitempty）：claude 注入 / codex 捕获得到，
  // 用于 `gofer job resume`。详情页展示，便于人工续接定位。
  session_id?: string
  // agent 自己报告的收尾原因（gofer-gk74，后端 omitempty）：`max_steps` / `max_tokens` /
  // `timeout`，指 agent 撞到自己的上限后收尾——status 仍是 done、汇报也在，但任务很可能
  // 没做完。与 stop_reason（ACP 协议给的停止原因，见 api 文档）不是一回事。
  wrap_up?: string
  resumed_from?: string
  // 提交来源（provenance，后端 omitempty）：channel=cli/web/mcp/im（提交渠道），
  // client=来源主机名(CLI)/IP(web)。配合 caller_id 标识"谁/哪台/经哪渠道提交"。
  channel?: string
  client?: string
  caller_id?: string
  role?: string
  // plan 编排（plan-orchestration）：客户端可设的归组键；归入某 plan 时非空。
  // 详情页据此展示 plan 链接；session 续跑的新 job 自动继承源 job 的 plan_id。
  plan_id?: string
  // 血缘键（P5，本次追加）：本 job resume/rebuild 自哪个源 job
  source_job_id?: string
  // WT-01 受管 worktree（后端 omitempty）：--worktree job 在独立 worktree 里执行，
  // 交付物是该分支上的提交。详情页展示路径/分支/基线/领先提交数；rm/ls 走
  // `gofer job worktree` 与 /v1/jobs/{id}/worktree。
  // 工作流步骤 job 标记（后端 omitempty）：属于哪个 workflow / 第几步 / 第几个 fan / 第几次重试
  workflow_id?: string
  step_index?: number
  fan_index?: number
  attempt?: number
  worktree_path?: string
  worktree_branch?: string
  worktree_base_sha?: string
  worktree_head_sha?: string
  commits_ahead?: number
  // plan todo 联动 + 提交采集（SUP-01 C，后端 omitempty）：todo_id=该 job 挂接的
  // checklist 项；base_sha=开跑时的 HEAD；commits=它产出的提交（新→旧，git log
  // --oneline 的 sha+subject）。详情页「提交」块与 plan 视图据此渲染。
  todo_id?: string
  base_sha?: string
  commits?: JobCommit[]
  // 验证步骤（SUP-01 P2，后端 omitempty）：agent 正常结束后在执行机同 cwd/env 跑的验收命令
  // 结果。failed/timeout 正是该 job 失败的原因；skipped=agent 没正常结束，故没跑。
  // 列表页对失败的 job 打 verify 小徽标，详情页有独立块。
  verify?: JobVerify
  // 绑定的技能（JOB-10，后端 omitempty）：提交时按 server → agent → project → job 四层取并集
  // 定下，随 job 一起落库（job.JobResult.Skills）。文件物化在 <result_dir>/skills/，prompt 头部
  // 列路径。没有绑定的 job 不发该字段（"没绑"是缺省，不是空清单），详情页整行不显示。
  skills?: string[]
  // MCP-06：该 job 绑定的注册表 MCP server 名字（派发时按四级并集定下）。
  mcp?: string[]
  // GIT-02：worktree 分支的交付结果；delivery_mode 是按当前配置会采用的方式（只在详情接口里有）。
  delivery?: JobDelivery
  delivery_mode?: string
  // gofer-2ldy：agent 没自报费用时按价格表估算（只在详情接口里有）。
  cost_estimate_usd?: number
  // 强制规则（JOB-06①，后端 omitempty）：提交时按 server → agent → project → job 四层取并集
  // （外加项目根 .gofer/RULES.md，名为 project:<key>），注入 prompt 顶部并随 job 落库
  // （job.JobResult.Rules）。每条带注入正文的 sha256，事后可回答"这次跑的是哪一版规则"。
  // 没有绑定的 job 不发该字段，详情页整行不显示。
  rules?: JobRuleRef[]
  // 用量/成本（SUP-01 E，后端 omitempty）：agent 自报的 token/成本结算（远端 job 由执行机
  // 采集后随 Outcome 回传）。没采集到就没有该字段，详情页不显示用量块。
  usage?: JobUsage
  // 文件传输（XFER-01 X2，后端 omitempty）：仅当该 job 真用过 --upload / --collect 才有
  // （没用过 = 缺省），详情页据此渲染「文件」块。收集到的文件本体落在
  // <result_dir>/artifacts/collected/<name>，故下载/预览走既有产物通道。
  xfer?: JobXfer
  // 自报终态（gofer_submit_result，R9，后端 omitempty）：agent 自己怎么判断这次运行。
  // 只记录与展示，不改 status；result_report_json 是提交原文（含 action_required / findings，
  // 解析见 utils/jobSelfResult.ts），result_attempt 是第几次运行上报的。
  result_decision?: string
  result_reason?: string
  result_report_json?: string
  result_attempt?: number
}

// 一次上传（XFER-01 X2）。dest 是提交时给的【job cwd 相对】目标路径（执行机按 cwd
// 解析后落盘）；ok=false 时 error 说明失败原因 —— 此时 agent 根本没起跑，job 已 failed。
// 后端 size/error 都带 omitempty：size 缺省 = 0 字节（没落盘），error 缺省 = 没有原因。
export interface JobXferUpload {
  dest: string
  size?: number
  ok: boolean
  error?: string
}

// 收集到的一个文件（XFER-01 X2）：name 是【项目根相对路径】，本体在
// <result_dir>/artifacts/collected/<name>，故 URL 里的产物名就是 `collected/<name>`。
// 后端 size 带 omitempty：缺省 = 0 字节。
export interface JobXferCollected {
  name: string
  size?: number
}

// 被跳过的收集项（XFER-01 X2）：pattern 是提交时的 glob（后端 omitempty），name 是命中的
// 具体文件（omitempty），reason 是短文本（"too large" / "not a regular file" …）。
export interface JobXferSkipped {
  pattern?: string
  name?: string
  reason: string
}

// job 的文件传输汇总（GET /v1/jobs/{id} 的 xfer）。三段都可能缺省（没有就是空清单）。
export interface JobXfer {
  uploads?: JobXferUpload[]
  collected?: JobXferCollected[]
  skipped?: JobXferSkipped[]
}

// 一次验证步骤的结果（SUP-01 P2）。command=提交时的 argv（未经 shell），
// status=passed|failed|timeout|skipped，duration_ms=实际耗时，reason=跳过/超时的原因。
export interface JobVerify {
  command?: string[]
  status: 'passed' | 'failed' | 'timeout' | 'skipped'
  exit_code: number
  duration_ms: number
  reason?: string
}

// 一次运行的 token/成本结算（SUP-01 E）。缺省的计数器 = agent 没报这一项（不是 0），
// 渲染时省略；后端在总数缺失时按四项求和。source 标明这串数字从哪来：
// ndjson:omp / ndjson:claude / codex:stderr / acp:usage_update。
export interface JobUsage {
  input_tokens?: number
  output_tokens?: number
  cache_read_tokens?: number
  cache_write_tokens?: number
  total_tokens?: number
  cost_usd?: number
  // agent 自己报告的工具调用次数（usage 对象里的 tool_calls）；没报 = 缺省
  tool_calls?: number
  // N2 §B：模型请求次数（只有带预算的 job 才有，由预算计量器统计）
  turns?: number
  source?: string
  // agent 自己的软预算快照（agent_tokens / agent_cost_usd，gofer-hnqf）；agent 没报 = 缺省
  agent_budget?: JobAgentBudgetUsage
}

// agent 自报的软预算用量：某维 limit 缺省 = 该维没设上限；exceeded = agent 已用尽并自己收尾
// （不是被 gofer 杀掉）。estimated = agent 本地估算的用量，不是供应商计费值。
export interface JobAgentBudgetUsage {
  scope?: string
  limit_tokens?: number
  used_tokens?: number
  remaining_tokens?: number
  limit_cost_usd?: number
  used_cost_usd?: number
  remaining_cost_usd?: number
  exceeded?: boolean
  reason?: string
  estimated?: boolean
}

// N2 §B（GATE-02）：job 预算上限；各维 0/缺省 = 不限。与后端 config.Budget 对齐。
export interface JobBudget {
  max_tokens?: number
  max_cost_usd?: number
  max_turns?: number
  // 交给 agent 自己执行的软预算（需 agent 配置 agent_budget；gofer-hnqf）
  agent_tokens?: number
  agent_cost_usd?: number
}

// 该 job 产出的一个提交（SUP-01 C）。
export interface JobCommit {
  sha: string
  subject: string
}

export interface PtySession {
  pty_session_id: string
  job_id?: string
  session_id?: string
  state: string
  cols: number
  rows: number
  bytes_in: number
  bytes_out: number
  encrypted: boolean
  started_at: number
  ended_at?: number
  has_recording: boolean
}

export interface PtySessionsResp {
  sessions: PtySession[]
}

// JOB-09 唤醒（wakeup）：登记在 job 上的事件订阅或定时器，条件到达时自动续投该 job
// （有 session 就续同一会话，无 session 就用原请求 + 指令重跑）。时间戳都是 Unix 秒。
// kind: at | every | cron | event；mode: once（触发一次即消费）/ continuous。
// 后端 continuation_job_id 在触发派发过程中会短暂为空（那是内部的占用标记，不是 job id）。
export type WakeupKind = 'at' | 'every' | 'cron' | 'event'
export type WakeupMode = 'once' | 'continuous'

export interface Wakeup {
  id: string
  job_id: string
  kind: WakeupKind | string
  at?: number
  every_sec?: number
  cron?: string
  timezone?: string
  event_types?: string[]
  filter_job_id?: string
  filter_status?: string[]
  mode: WakeupMode | string
  instruction?: string
  enabled: boolean
  revision: number
  next_run_at?: number
  last_fired_at?: number
  fired_count: number
  coalesced_count: number
  continuation_job_id?: string
  created_by?: string
  created_at: number
  expires_at?: number
}

export interface WakeupsResp {
  wakeups: Wakeup[]
}

// AUTO-03 可靠重试：源 job 失败后，服务端为它排的一次重试（GET /v1/jobs/{id}/retries）。
// attempt 从 2 起（1 是原 job 本身）；max_attempts 为 0/缺失表示这一行没带策略上限，
// 前端就别显示分母。时间戳都是 Unix 秒：next_run_at 到点才派发，lease_until 0 = 未被
// 调度器认领（认领中会短暂非 0）。
// state：pending 待发 / claimed 已被调度器认领（正在起新 job）/ done 已派发 / cancelled 已取消。
export type RetryState = 'pending' | 'claimed' | 'done' | 'cancelled'

export interface Retry {
  id: string
  source_job_id: string
  attempt: number
  max_attempts?: number
  reason: string
  next_run_at: number
  lease_until?: number
  state: RetryState | string
  new_job_id?: string
  created_at: number
}

export interface RetriesResp {
  job_id: string
  retries: Retry[]
}

// 新建唤醒的请求体（POST /v1/jobs/{id}/wakeups）。只有当前 kind 用到的字段需要给：
// at 是绝对 Unix 秒；every_sec >= 60；event 走 event_types（可选 filter_job_id/filter_status）。
export interface WakeupSpec {
  kind: WakeupKind
  at?: number
  every_sec?: number
  cron?: string
  timezone?: string
  event_types?: string[]
  filter_job_id?: string
  filter_status?: string[]
  mode?: WakeupMode
  instruction?: string
}

// 会话中继（SESS-01）：hook 登记的 agent 会话（claude/codex 等），与 pty 会话无关。
// state：running 执行中 / idle 已停且未开中继 / waiting_reply 开中继且等人回复 /
// needs_attention 需人工注意（如 hook 报错）/ handed_off 已被 web 用 --resume 起的新进程
// 接管（原终端不再中继，见 §9.1 B）/ ended 已结束。
export type AgentSessionState =
  | 'running'
  | 'idle'
  | 'waiting_reply'
  | 'needs_attention'
  | 'handed_off'
  | 'ended'
  // 长时间没有心跳（进程可能已被杀掉）；任何新心跳会让它恢复。
  | 'offline'

// AgentSessionRelayMode 是会话中继开关的三态（R1）。
export type AgentSessionRelayMode = 'auto' | 'on' | 'off'

// AgentSessionInjectMode 是往终端投递消息的模式：auto 只在确认输入框为空时打字，
// hold 从不打字（消息留待下一次 hook），force 不检查直接粘贴。
export type AgentSessionInjectMode = 'auto' | 'hold' | 'force'

export interface SessionJobWatch {
  job_id: string
  title?: string
  status: string
  exit_code: number
  started_at?: number
  ended_at?: number
  duration_sec?: number
}

// 终端会话用量（N2 §A）：主会话 + 子 agent + 按模型拆分；只有 token，来源没给费用就没有 cost_usd。
export interface SessionUsage {
  main: JobUsage
  sub: JobUsage
  total: JobUsage
  by_model?: Record<string, JobUsage>
  // gofer-2ldy：按价格表对「没有自报费用」的模型估算的费用；unpriced_models 是价格表里没有的模型。
  estimated_cost_usd?: number
  unpriced_models?: string[]
}

// /v1/stats 的终端会话用量：按 24h/7d 窗口（按 UTC 日桶累计，窗口按整日桶取，旧端可能多一天）。
export interface StatsSessionUsageTally {
  total_tokens: number
  input_tokens: number
  output_tokens: number
  cache_read_tokens: number
  cache_write_tokens: number
  cost_usd?: number
}
export interface StatsSessionUsageWindow {
  sessions: number
  total: StatsSessionUsageTally
  by_agent: Record<string, StatsSessionUsageTally>
  estimated_cost_usd?: number
  unpriced_models?: string[]
}

export interface AgentSession {
  session_id: string
  agent: string
  project_key?: string
  runner?: string
  cwd?: string
  title?: string
  issue_id?: string
  // transcript 只存路径，不读内容
  transcript?: string
  tmux_pane?: string
  state: AgentSessionState
  // 中继开关（R1，三态）：on 每次停下都等 web 回复；off 从不等；auto 由 server 按
  // 键盘空闲 / 距上次人工输入的时长判定（session.auto_relay_idle_sec /
  // auto_relay_turn_sec）。新会话默认 auto。
  relay_mode: AgentSessionRelayMode
  // inject_mode 是怎么往终端打字（2026-10-22 D5）：auto 只在确认输入框为空时投递（否则消息留待下一个 hook）、
  // hold 从不打字、force 不检查直接粘贴。
  inject_mode?: AgentSessionInjectMode
  // relay_demoted_at：on 因终端有人工输入自动回到 auto 的时间（unix 秒；只有单会话详情返回，
  // 之后又显式拨过开关则不返回）。
  relay_demoted_at?: number
  // wait_reason 是当前判定依据：mode_on（显式开关）/ idle_probe（键盘空闲）/
  // turn_age（探测不到键盘，距上次人工输入够久）；空 = 不等。
  wait_reason?: 'mode_on' | 'idle_probe' | 'turn_age' | ''
  // wait_reason_detail 解释【当前不等】的原因（SUP-01 D）：caller 还有在跑的 job 时
  // 不自动布防，例如 "supervising 2 jobs"。wait_reason 非空时必为空。
  wait_reason_detail?: string
  // released_by=subagent_done：Stop 等待被最后一个子 agent 结束放开，且之后还没有新一轮（gofer-m80j）
  released_by?: string
  released_at?: number
  // caller_id 是注册该会话的认证 caller（会话的 owner）：谁能作答，以及按谁的在跑
  // job 判定"监督中不布防"。空 = 老会话（无 owner）或未配置 token。
  caller_id?: string
  // refused_caller_id / refused_at（gofer-eh53）：最近一次被拒的上报——hook 以这个
  // caller 身份上报，而会话不属于它（切 token 后 hook 换了身份），所以状态、最新消息、
  // 进度都停在那一刻。web 据此提示并提供「转给 <caller>」；owner 自己成功上报后清空。
  refused_caller_id?: string
  refused_at?: number
  // 空闲自动布防（SR-A5）：仅键盘空闲判据成立（wait_reason = idle_probe），
  // idle_sec 是 hook 最近上报的系统输入空闲秒数，-1 = 未知。
  auto_armed: boolean
  idle_sec: number
  // 最近一次【人】在这个会话里输入的时间（unix 秒，0 = 还没见过人）：容器里探测不到
  // 键盘时，server 用它算“安静了多久”（turn_age 判据）。
  last_human_at?: number
  turn_no: number
  last_message?: string
  // PostToolUse hook 的进行中预览；Stop 后由服务端清空，避免与最终回复重复。
  progress_text?: string
  progress_at?: number
  last_event?: string
  // Unix 秒
  last_seen_at: number
  started_at: number
  ended_at?: number
  // 接管（§9.1 B）：会话被 web 用 `--resume` 起的新 pty job 接管时，指向那个 job
  // （web 跳到 /jobs/<id>?attach=1 继续对话）；解除接管后清空。
  handed_off_job_id?: string
  handed_off_at?: number
  // notice 是给【原终端】的一行提示（hook 打到 stderr）：会话已被 web 接管、本终端
  // 中继已停用。仅 handed_off 时非空。
  notice?: string
  // mail_pending 是会话还有多少封信待读（pending 或投递中）：留待的投递也算在里面，
  // Stop hook 按它决定要不要取信。
  mail_paused?: boolean
  mail_pending?: number
  watch_count?: number
  watches?: SessionJobWatch[]
  // Claude Code 自己的会话名（`name`，其它 Claude 会话用它作 SendMessage 地址）及来源（user / auto…）；
  // 由 hook 在 Claude 所在机器 best-effort 读取，老 hook / 读不到时为空。
  peer_name?: string
  peer_name_source?: string
  peer_status?: string
  peer_messaging: boolean
  // 唤醒判定（takeover-plan 的干跑结论，每个会话行都带）：can_resume=false 时
  // resume_reason 是原因码、resume_message 是中文说明；已结束的会话也可以唤醒。
  can_resume?: boolean
  resume_reason?: string
  resume_message?: string
  // hook 最近一次心跳上报的“当前目录”，仅用于显示；与登记目录相同时后端不返回。
  last_cwd?: string
  // hook 从 transcript 增量读出的 token 用量（N2 §A）；没上报过则缺省
  usage?: SessionUsage
  // 会话主题：topic 一句话、scope 项目根相对子路径、topic_source = self / human / inferred
  // （inferred 是服务端按目录与会话名推断的，不落库）、topic_at unix 秒。
  topic?: string
  scope?: string[]
  topic_source?: 'self' | 'human' | 'inferred' | string
  topic_at?: number
  // 流程推进（stage）：会话当前所在工作项的流程走到哪一步；没有流程但项目开着流程时只有 enabled
  // （见 docs/reference/http-api.md「流程推进（stage）」）。列表接口不带这个字段。
  stage?: SessionStageBrief
  // 仅查找（GET /v1/sessions?q=&path=）结果带：命中原因与「可能不在线」。
  hits?: SessionHit[]
  maybe_offline?: boolean
}

// 查找命中原因：kind = scope / scope_weak / topic / peer_name / project；
// source 仅 scope / topic 命中有，inferred 表示命中的是推断值。
export interface SessionHit {
  kind: string
  match?: string
  source?: string
}

export interface AgentSessionsResp {
  sessions: AgentSession[]
}

export type SessionMessageStatus = 'queued' | 'delivering' | 'delivered' | 'undelivered' | 'failed'

// DeliveryState 是所有「把一段文字交给某人」的通道共用的五值口径（设计 2026-12-04 §R2）：
// queued 已写下待发 / sent 已交给传输层但无对方已开始的证据 / consumed 对方确实开始处理 /
// unknown 发出后拿不到证据 / failed 确定没送出。只在拿到对应证据时前进；
// 「已送达对方」只用于 consumed。服务端缺这个字段时按各通道原状态词显示。
export type DeliveryState = 'queued' | 'sent' | 'consumed' | 'unknown' | 'failed'
export interface SessionMessage {
  id: string
  session_id: string
  text: string
  operator?: string
  status: SessionMessageStatus
  channel?: string
  job_id?: string
  error?: string
  created_at: number
  updated_at: number
  // gofer-6er0：'reply' = 会话自己对 web 消息的回复（目标会话 hook 截获的 SendMessage 原文，
  // 或本机传话人兜底收到的原文）；缺省 = web 发给会话的消息。
  direction?: 'reply'
  source?: 'session' | 'messenger'
  peer?: string
  reply_to?: string
  // 这条 outbox 消息答的 turn（答案经 turn 送达时由服务端回填）：时间是线里同一句答复不要再画两遍。
  decision_id?: string
  // 发出去时带的图片（已发送的附件）；老消息没有这个字段。
  attachments?: AttachmentRef[]
  // 统一送达口径（设计 2026-12-04 §R2）：queued / sent / consumed / unknown / failed。
  // 缺省 = 老 server，按 status 自己的话显示；status 保留原词。
  delivery_state?: DeliveryState
}

// N2 §E 会话催办（SESS-12）：对终端会话设的定时提醒，到点走与「发消息给会话」相同的送达阶梯。
export type SessionNudgeKind = 'every' | 'stalled'
export type SessionNudgeState = 'active' | 'paused' | 'ended'
export interface SessionNudge {
  id: string
  session_id: string
  kind: SessionNudgeKind
  interval_sec: number
  text: string
  until_at?: number
  state: SessionNudgeState
  pause_reason?: string
  ended_reason?: string
  created_by?: string
  created_at: number
  next_run_at?: number
  last_fired_at?: number
  fire_count: number
  fail_count: number
  last_error?: string
}

export interface SessionMessagesResp {
  messages: SessionMessage[]
  has_more?: boolean
  next_before?: string
}

// GET /v1/sessions/{sid}?turns=N：turns 最新在前；每条 turn 是一个 Decision
// （question = agent 停下时最后一条消息，answer = 人的回复）。
export interface SessionDetailResp {
  session: AgentSession
  turns: Decision[]
  has_more: boolean
  next_before?: string
}

// POST /v1/sessions/{sid}/deliver（设计 §9.1 选路）：回复去了哪里。
// path='turn' = 答了当前 OPEN turn（decision_id 是该 turn）；path='tmux' = 被内部
// job 敲进终端（job_id 是那个 job，decision_id 是审计行）；path='takeover' = 会话没有
// 可用的 tmux pane，已用 `--resume` 起了新进程接管（§9.1 B，job_id 是那个交互 job，
// web 跳到 /jobs/<id>?attach=1）。
export interface SessionDeliverResult {
  path: 'turn' | 'tmux' | 'takeover' | 'command'
  job_id?: string
  decision_id?: string
  // 送达中：内部 job 已开始但超出服务端等待窗口（升级等待期间曾常见）。text 在路上，结果写在会话
  // outbox 里，不要把这次当失败再发一次（gofer-qzv5）。
  delivering?: boolean
}

export type AttachServerFrame =
  | { t: 'hello'; write: boolean; cols: number; rows: number }
  // pty 尺寸变更广播（tools-3xy）：写者 resize 后 serve 推给所有 viewer，客户端跟随。
  | { t: 'r'; cols: number; rows: number }
  | { t: 'x'; code?: number }

export type AttachClientFrame =
  | { t: 'i'; d: string }
  | { t: 'r'; cols: number; rows: number }

// 产物清单项（E1，P2）：<result_dir>/artifacts/ 下文件元数据。name 为相对路径
// （可含子目录，'/' 分隔），下载经 GET /v1/jobs/{id}/artifacts/{name}。
export interface Artifact {
  name: string
  size: number
  mtime: number
}

export interface ArtifactsResp {
  artifacts: Artifact[]
}

export interface HealthResp {
  ok: boolean
  service: string
  server_time: number
  // 通知 / 链接里用的控制台地址（server.web_base_url）；没配置时缺省。
  // 接入页拿它和当前 origin 比对，地址不一致时提示「从通知打开会要求重新登录」。
  web_base_url?: string
}

// 只读总览统计（/v1/stats）。
// 检查更新（GET /v1/update、POST /v1/update/check）：checked_at 为 0 表示还没检查过；
// error 非空时 latest 可能为空（来源不可达 / 解析失败）。
export interface UpdateStatus {
  current: string
  latest?: string
  newer: boolean
  source: 'github' | 'mirror' | string
  checked_at: number
  released_at?: string
  release_url?: string
  download_url?: string
  // 本平台二进制的 sha256（来源没发布时为空，此时下载不校验）
  sha256?: string
  description?: string
  error?: string
  // 这个 server 能否自我更新（以服务方式注册：gofer serve register）
  managed?: boolean
  // 最近一次一键更新
  apply?: UpdateApply
}

// 一键更新（gofer-29gi）的进度：downloading / restarting 由旧 server 写，
// 新 server 起来后接着 upgrading_workers → done（或 failed）。
export type UpdateApplyPhase =
  | 'downloading'
  | 'waiting_idle'
  | 'restarting'
  | 'upgrading_workers'
  | 'done'
  | 'failed'
  | 'cancelled'

export interface UpdateApply {
  id: string
  from: string
  version: string
  phase: UpdateApplyPhase | string
  error?: string
  workers: UpdateApplyWorker[]
  started_at: number
  updated_at: number
  // gofer-dzv3：等空闲时的报告——还挡着重启的 job（最多 20 条）、已停住的 job 数与放弃时间。
  wait_deadline?: number
  wait_timeout_sec?: number
  waiting?: UpdateApplyWaitingJob[]
  paused?: number
}

// 更新还在等哪些 job 结束：挡住 server 重启的那几个（本机在跑的；worker 已接手的不在其中）。
export interface UpdateApplyWaitingJob {
  id: string
  title?: string
  status: JobStatus | string
  runner?: string
  started_at?: number
}

export interface UpdateApplyWorker {
  id: string
  os?: string
  arch?: string
  // pending / accepted（已交接，结果看 worker 的升级记录）/ succeeded / failed / skipped
  state: string
  error?: string
  upgrade_id?: string
}

export interface Stats {
  jobs: {
    total: number
    by_status: Record<string, number>
  }
  workflows: {
    running: number
    total: number
  }
  schedules: {
    total: number
    enabled: number
  }
  runners: {
    workers_connected: number
    workers_total: number
    peers_up: number
  }
  // Server DB：元数据库文件/页几何 + 各表行数（表名以实际 schema 为准，缺失的表不出现）。
  // 受限调用方（token 带 ceiling）拿不到 db / sessions / usage / session_usage —— 字段缺省，
  // 界面据此隐藏对应那一块，不显示 0。
  db?: {
    path: string
    size_bytes: number
    wal_size_bytes: number
    page_size: number
    page_count: number
    tables: Record<string, number>
    // partial=true = 行数查询超预算被截断（已得部分照常返回，文件/页字段始终完整）。
    partial: boolean
  }
  // Sessions：agent 会话数（按状态/中继三态分布）、待回复的 relay turn 数、近 1h 活跃数。
  sessions?: {
    total: number
    by_state: Partial<Record<AgentSessionState, number>>
    by_relay_mode: Record<AgentSessionRelayMode, number>
    waiting_turns: number
    seen_within_1h: number
  }
  // 用量/成本（SUP-01 E）：按 24h/7d 窗口给出各 agent 的 job 数、token 与成本。
  // windows 里缺某个窗口 = 该窗口没算（partial=true 表示预算耗尽），不能当 0 用量读。
  usage?: {
    windows: Record<string, UsageWindow>
    partial: boolean
  }
  // 终端会话用量（N2 §A）：按 24h/7d 窗口汇总（老 server 无此块）
  session_usage?: { windows: Record<string, StatsSessionUsageWindow> }
  escalations_pending: number
  projects: number
  server_time: number
  // 服务端本地时区偏移（秒，bd h-aii-tnua）：时间渲染用它（见 api/time.ts）。
  server_tz_offset_sec?: number
  version?: string
  uptime_sec?: number
}

// 一个用量窗口（SUP-01 E）：by_agent 按 agent 键给出各自结算，total 是它们的和。
// by_agent 里没有某个 agent = 该窗口内它没有结算（跑了但没采集到），不是 0 用量。
export interface UsageWindow {
  by_agent: Record<string, UsageAgent>
  total: UsageAgent
}

// 一个 agent 在一个窗口内的用量：jobs 计它在窗口内跑过的每个 job，token/成本只累加
// 真报了数的那些。
export interface UsageAgent {
  jobs: number
  total_tokens: number
  input_tokens: number
  output_tokens: number
  cost_usd: number
}

export interface ProjectsResp {
  projects: string[]
  // 内置（配置里没声明、server 按默认工作空间注入）的项目 key，目前只有 default。
  injected?: string[]
}

export interface ProjectDetail {
  key: string
  // true = 内置项目：配置里没有它，server 注入的默认工作空间项目。编辑保存后会写入配置成为
  // 声明项目；不能删除（想换掉它就在配置里显式声明同名 default）。
  injected?: boolean
  host_path: string
  container_path?: string
  default_agent?: string
  allowed_agents?: string[]
  allowed_runners?: string[]
  // 项目默认只读目录；PUT 合并语义下显式 [] 可清空。
  read_dirs?: string[]
  allow_exec: boolean
  // 项目级交互 job 总开关（AGT-02 §2）：false = 交互 job 一律不放行，且这是项目侧**唯一**的交互
  // 闸（0.3 已彻底移除按 agent 收窄的历史名单：想只放行一部分 agent，就定义一个不带 interactive_args
  // 的 agent 变体）。后端始终下发；旧 yaml 里非空的历史列表在后端加载期被折算成 true（有效值），故这里
  // 读到的就是"能不能跑交互 job"的最终答案。⚠️ 控制台从磁盘热更（--web-dir）而二进制另走发布线，运行时
  // 仍可能是旧 server 不返回该字段 → undefined 视为"没有这个字段"（不是"闸为假"），消费方按 fail-safe
  // 放行、交给后端拒。
  allow_interactive: boolean
  max_concurrent_jobs?: number
  // JOB-06①：该项目的强制规则绑定（projects.<key>.rules）。PUT 是合并语义，省略 = 保留，
  // 显式 [] = 解绑。
  rules?: string[]
}

// 脱敏配置总览（GET /v1/config）。字段逐项对齐 internal/httpapi/config_handler.go
// 的 configView；secret 值均已在后端 bool 化为 *_set，env 仅暴露 key 名。
export interface ConfigView {
  server: ServerConfigView
  storage: StorageConfigView
  projects: ProjectDetail[]
  agents: ConfigAgentView[]
  runners: ConfigRunnerView[]
  roles: ConfigRoleView[]
  // 配置来源（配置入库 P2 T8）：文件模式 = {mode:'file'}；存储模式带库 id。
  store?: ConfigStoreView
  // 条目路径 → 来源（file / db / shadowed）。存储模式才有；文件模式下省略。
  entry_sources?: Record<string, string>
  // 库里的值与运行值不同、重启后才生效的条目路径（需重启类字段写入后）；没有时省略。
  pending_restart?: string[]
  // 写入会被暂存（进程启动时读取）的条目路径，存储模式才有：控制台据此在**写入前**把
  // 该条目的编辑控件标成「改后需重启」。文件模式下没有这个字段（那里这类条目本来就不能写）。
  restart_entries?: string[]
  // 顶层 leader 段（plan leader 回合）；配置里没有时不返回。
  leader?: LeaderView
  schedule: ConfigScheduleView
  // 已退役配置段（supervisor: / presence:）被忽略的加载期提醒；没有时不返回。
  warnings?: string[]
  // 字段写策略表（WEB-04③ V1.1）：键 = 写请求体里的字段名（yaml 名）。控制台的编辑
  // 表单按它渲染/禁用输入，服务端用同一张表拒绝越权字段——一处定义，两处消费。
  server_policy: Record<string, FieldPolicy>
  agent_policy: Record<string, FieldPolicy>
  /** 配置用 include 拆成多个文件时：顶层段 → 所在文件（相对主配置文件）；单文件时没有 */
  sources?: Record<string, string>
  // gofer-4uk5：其余顶层段（只读）。服务端已脱敏：secret 只给「已配置 / 未配置」，
  // 代理 URL 只给 *_set。字段很多且各不相同，控制台按分组展平展示，故用宽松类型。
  include?: string[]
  log?: Record<string, unknown>
  wakeup?: Record<string, unknown>
  session?: Record<string, unknown>
  work?: Record<string, unknown>
  steward?: Record<string, unknown>
  pty?: Record<string, unknown>
  mail?: Record<string, unknown>
  tools?: Record<string, unknown>[]
  mcp_servers?: Record<string, unknown>[]
  secrets?: Record<string, unknown>[]
  pricing?: Record<string, unknown>[]
  http_proxy?: Record<string, unknown>
}

// FieldPolicy 是一个配置字段的写契约（internal/config/editable.go）。
export interface FieldPolicy {
  // editable=true：PUT 接受该字段。
  editable: boolean
  // restart_required=true：进程启动时读取（监听地址、存储根、secret 载体），API 不可编辑，
  // 改了要改文件 + 重启（控制台显示「需重启」）。
  restart_required: boolean
  // secret_ref=true：字段是**环境变量名**（不是值）。
  secret_ref?: boolean
}

export interface ServerConfigView {
  addr: string
  path_view: string
  allow_empty_token: boolean
  web_enabled: boolean
  token_set: boolean
  governance: GovernanceView
  callers: CallerConfigView[]
  workers: WorkerConfigView[]
  runner_probe: RunnerProbeConfigView
  notification?: NotificationView
  metrics: MetricsConfigView
  // 控制台可热改的项：*_sec / auto_resume_max 为 null 表示"未设置"（继承默认），与 0
  // （显式关闭）不同，编辑表单必须原样回发这个区别。
  max_job_timeout_sec: number
  read_dir_allow?: string[]
  auto_resume_max: number | null
  stall_timeout_sec: number | null
  job_recover_window_sec: number | null
  retry?: RetryPolicy
  // JOB-10：全局默认技能绑定（server.skills）。可编辑且 PUT 是"整体替换"语义（body 里
  // 没有的可编辑字段会被清空），所以表单必须原样回发这份清单。
  skills: string[]
  // JOB-06①：部署级强制规则绑定（server.rules）与它的总长上限（server.rules_max_bytes，
  // 0 = 默认 16KiB）。server PUT 是**部分**更新（省略的字段保留），但规则页的反查要读它。
  rules: string[]
  rules_max_bytes: number
  // 事件钩子（server.event_hooks）：**只读**。钩子会在 server 主机上执行命令，只能改配置文件，
  // 配置写接口一律拒绝；env 只给键名，不给值。
  event_hooks?: EventHookView[]
  // 决策 hook（server.decision_hooks）：同样**只读**，只能改配置文件；env 只给键名。
  decision_hooks?: DecisionHookView[]
  // MCP-06：部署级 MCP 注册表绑定（只读显示）。
  mcp: string[]
  // gofer-4uk5：其余 server.* 段，控制台只读展示（字段多且各不相同，故用宽松类型）。
  web_dir?: string
  web_base_url?: string
  tls?: Record<string, unknown> | null
  update?: Record<string, unknown>
  worker_enrollment?: Record<string, unknown>
  push?: Record<string, unknown>
  session_messaging?: Record<string, unknown>
  policy_repush?: Record<string, unknown> | null
  agent_fallback?: Record<string, unknown>
  xfer?: Record<string, unknown>
  attachments?: Record<string, unknown>
  worker_queue_max_wait_sec?: number | null
  hold?: Record<string, unknown>
  comment_trigger?: Record<string, unknown>
  dir_lock?: boolean | null
  dir_lock_max_wait_sec?: number | null
  dir_lock_allow_unbounded_wait?: boolean | null
  agent_health?: Record<string, unknown> | null
  skill_limits?: Record<string, unknown>
  job_env_denylist?: string[]
  tunnel?: Record<string, unknown>
}

export interface DecisionHookView {
  name: string
  // 决策点：job.submit / job.deliver / job.interaction / session.permission
  points: string[]
  command: string[]
  // 空 = 全部项目。
  projects: string[]
  dir: string
  env_keys: string[]
  // 生效值（未配置时为默认 5s；on_error 按决策点默认，混合点省略时为 "default"）。
  timeout_sec: number
  on_error: 'deny' | 'allow' | 'ask' | 'default' | string
  // enforce（默认，实际生效）或 shadow（试跑：只记录不生效）。
  mode?: string
  // 是否允许自动选择持久化放行项（默认 false）。
  allow_persistent?: boolean
  include_internal: boolean
  enabled: boolean
}

export interface EventHookView {
  name: string
  command: string[]
  // 空 = 与 webhook 相同的默认事件集；["*"] = 全部事件。
  events: string[]
  // 空 = 全部项目。
  projects: string[]
  dir: string
  env_keys: string[]
  // 生效值（未配置时为默认 30s / 3 次）。
  timeout_sec: number
  max_attempts: number
  enabled: boolean
}

export interface RetryPolicy {
  max_attempts: number
  interval_sec: number
  backoff_sec?: number[]
  on_exit_codes?: number[]
}

export interface GovernanceView {
  default_caller_max_concurrent: number
  default_rate_limit: number
  default_rate_burst: number
  attach_origins?: string[]
}

export interface CallerConfigView {
  id: string
  // 显示名（callers[].name，可选）；id 仍是身份。
  name?: string
  // 来源：缺省 = 配置文件里声明的；db = 存在数据库里的（控制台新建）。
  source?: string
  // 已停用的存储用户：无法认证，名下新任务不再启动。
  disabled?: boolean
  token_set: boolean
  // token_hint：`gct_…1234`，只够区分两个 token。
  token_hint?: string
  can_admin: boolean
  max_concurrent_jobs?: number
  rate_limit?: number
  rate_burst?: number
  ceiling?: CallerCeilingView
}

export interface WorkerConfigView {
  id: string
  token_set: boolean
  labels: string[]
}

// ---- 用户管理接口（/v1/callers*，配置入库 P1）----
// 字段与后端 internal/config/caller_admin.go 的 CallerView / CallerChange 一一对应；
// token 只在 CallerChange 里出现一次。

// CallerCeilingView 是一个用户的上限。三个开关是 *操作员写没写* 而不是已生效值：
// 缺省 = 不允许（allow_exec / global_memory）、不是只读（read_only），与后端 ceiling.go 一致。
export interface CallerCeilingView {
  projects?: string[]
  runners?: string[]
  workers?: string[]
  agents?: string[]
  allow_exec?: boolean
  global_memory?: boolean
  read_only?: boolean
}

export interface CallerLimits {
  max_concurrent_jobs: number
  rate_limit: number
  rate_burst: number
}

export interface CallerView {
  id: string
  name?: string
  // file = 配置文件里声明的（操作员自己的条目），db = 控制台新建、存在数据库里的。
  source: string
  // active | disabled | expired | superseded（被同 id 的文件用户接管，需要先轮换才能启用）。
  state: string
  token_set: boolean
  // token_hint 形如 `gct_…a1b2`：只够区分两个 token，拿不回原值。
  token_hint?: string
  max_concurrent_jobs?: number
  rate_limit?: number
  rate_burst?: number
  ceiling?: CallerCeilingView
  created_by?: string
  created_at?: number
  rotated_at?: number
  updated_at?: number
  warnings?: string[]
  // 到期时间与最近一次使用（unix 秒；0 / 缺省 = 永不过期 / 从未使用），见
  // internal/config/caller_admin.go 的 CallerView。配置文件里的用户（source=file）两者都空。
  expires_at?: number
  last_used_at?: number
}

export interface CallerChange {
  caller: CallerView
  // 只有新增与轮换的响应带它，且只此一次。
  token?: string
  warnings?: string[]
}

export interface CallersResp {
  callers: CallerView[]
  count: number
}

export interface CallerAddReq extends CallerLimits {
  id: string
  name?: string
  // ceiling 与 no_ceiling 二选一：上限块，或者明确「不设上限」。
  ceiling?: CallerCeilingView
  no_ceiling?: boolean
  // expires 是 token 的到期：时长（`90d`）、日期（`2026-12-31`）或 `never`（缺省）。
  expires?: string
}

// CallerAuditEntry 是 config_audit 的一行：谁、什么时候、改了哪个条目、打码后的前后值。
export interface CallerAuditEntry {
  id?: number
  actor: string
  path: string
  before_masked?: string
  after_masked?: string
  at: number
}

// ---- 管理操作审计（GET /v1/audit，设计 2026-11-14 §1）----
// 字段与 internal/jobstore/admin_audit.go 的 AdminAuditEntry 一一对应：只有元数据，
// 没有请求体与查询值（query_keys 是键名）。

export interface AdminAuditEntry {
  id: number
  at: number
  caller_id?: string
  caller_kind?: string
  session_id?: string
  job_id?: string
  // route 是路由模板（如 `POST /v1/schedules/{id}/run`），target 是路径参数拼成的 name=value。
  method: string
  route: string
  target?: string
  query_keys?: string
  status: number
  duration_ms: number
  ip?: string
  error?: string
}

export interface AdminAuditResp {
  entries: AdminAuditEntry[]
  count: number
  // next_cursor 为下一页的游标；缺省 = 没有下一页。
  next_cursor?: number
}

// ---- server 自检（GET /v1/health/checks，设计 2026-11-14 §5）----

export interface HealthCheck {
  // name 是稳定的检查项标识（storage / disk / sweep / notification），显示时按 i18n key 翻译。
  name: string
  ok: boolean
  consecutive_failures: number
  failing: boolean
  last_error?: string
  checked_at: number
}

export interface HealthChecksResp {
  checks: HealthCheck[]
}

export interface CallerAuditResp {
  entries: CallerAuditEntry[]
  count: number
}

export interface RunnerProbeConfigView {
  interval_seconds: number
  timeout_seconds: number
}

export interface MetricsConfigView {
  enabled: boolean
  token_set: boolean
}

export interface NotificationView {
  webhooks: WebhookView[]
  max_text_runes: number
  allow_hosts: string[]
  allow_http: boolean
  max_attempts: number
  // S4：出站通知总开关（nil = 开）。关掉只停止入队新投递，已入队的仍会发完。
  enabled: boolean
  session_reply_delay_sec: number
  // B2B：「等我」再提醒的延迟（分钟）。0 = 不提醒（与「没配置」不是一回事）；
  // reminder_after_min_default 为 true 表示配置文件里没写这个值、后端用的是默认 30。
  reminder_after_min: number
  reminder_after_min_default: boolean
  // gofer-4uk5：server.notification.desktop（server 主机的桌面推送）；块未配置时不返回。
  desktop?: DesktopNotifyView
}

// DesktopNotifyView 是 server 主机的桌面通知频道（gofer-3wce / gofer-x9mb）。
export interface DesktopNotifyView {
  enabled: boolean
  // events 为空 = 频道自己的默认事件集（notify.DefaultDesktopEvents）。
  events: string[]
  projects: string[]
  // merge_sec 是合并窗口秒数（缺省 10，0 = 不合并）。
  merge_sec: number
}

// NotifyEventInfo 是通知事件目录的一条（GET /v1/notify/events）：说明文案由后端给出，
// 前端不维护第二份事件名单。
export interface NotifyEventInfo {
  key: string
  group: string
  zh: string
  en: string
  // default：webhook / 事件钩子的 events 留空时的默认订阅集。
  default: boolean
  // desktop_default：桌面频道 events 留空时的默认订阅集（比 webhook 窄）。
  desktop_default: boolean
}

export interface NotifyEventGroup {
  key: string
  zh: string
  en: string
}

export interface NotifyEventsResp {
  events: NotifyEventInfo[]
  groups: NotifyEventGroup[]
  desktop: {
    // supported：server 所在平台能否真的弹出桌面通知。
    supported: boolean
    merge_sec_default: number
  }
}

// NotifyTestResp 是一次测试投递的结果。ok=false 时 error 是投递失败原因原文（IM 机器人的
// 业务错误，如关键词不匹配），skipped 表示桌面频道因环境原因（没有交互会话 / 没装通知工具）
// 根本没有弹出。
export interface NotifyTestResp {
  ok: boolean
  target: string
  index?: number
  kind?: string
  error?: string
  code?: string
  host?: string
  skipped?: boolean
}

export interface WebhookView {
  url: string
  // url_redacted 是同一个 URL 脱敏后的样子（用户信息与查询串的值都遮掉）：列表显示用它，
  // 写回时用原始 url（配置写是整表替换）。
  url_redacted: string
  max_text_runes: number
  // OBS-07a：出站适配器（'' / generic / dingtalk / feishu）。
  kind: string
  // 钉钉 / 飞书的「自定义关键词」（不是密钥，读路径会回声）：消息里不含它时 gofer 加到标题前。
  keyword: string
  events: string[]
  projects: string[]
  // S4：单个目标的暂停开关（nil = 开）。暂停保留 url/secret_env/events（删除会丢）。
  enabled: boolean
  // secret_set 只说明"配了 secret_env 名"，名字本身不回声（SR403）——所以保存时留空 =
  // 保留服务端已配置的名字。
  secret_set: boolean
}

export interface StorageConfigView {
  default_exchange_subdir: string
  default_result_subdir: string
  root: string
  db_path: string
  retention: RetentionView
  cast: CastView
  // gofer-4uk5：邮件 / 附件的保留天数（存储段的其余部分）。
  mail_retention_days?: number
  attachment_retention_days?: number
}

export interface RetentionView {
  max_age_days: number
  max_count: number
  prune_interval_minutes: number
  workflow_max_age_days: number
}

export interface CastView {
  enabled: boolean
  retention_ttl_hours: number
  encryption_enabled: boolean
}

export interface ConfigAgentView {
  key: string
  type: string
  interactive: boolean
  command?: string
  args: string[]
  add_dir_args?: string[]
  env_keys: string[]
  allow_raw_cmd: boolean
  detect: DetectConfigView
  session_inject: string[]
  exit_keys: string[]
  exit_grace_sec: number | null
  session_store_glob: string
  session_store_id_regex: string
  session_capture?: string
  session_resume: string[]
  system_inject: string[]
  mcp_server_name?: string
  // 可编辑字段集（WEB-04③ V1.1）：编辑表单从这些字段预填。interactive_args 允许 null ——
  // null = 批处理模式，[] = 交互模式且无额外 argv（AGT-02），表单必须原样回发这个区别。
  interactive_args: string[] | null
  read_only_args: string[]
  session_resume_interactive: string[]
  transient_error_patterns: string[]
  fallback_agents: string[]
  max_concurrent: number
  stall_timeout_sec: number | null
  retry?: RetryPolicy
  output_format: string
  ndjson_keep: string[]
  ndjson_raw: boolean
  ndjson_events_to: string
  ndjson_stdout: string
  ndjson_stdout_path: string
  // 自研 agent 接入字段（G 批）。
  ndjson_usage_path?: string
  transcript_dialect?: string
  inject_process?: string[]
  session_family?: string
  deliver_command?: string[]
  deliver_stdin?: boolean
  deliver_offline_match?: string
  ndjson_fields?: Record<string, string[]>
  acp?: AcpConfigView
  // JOB-10：该 agent 自己的技能绑定（agents.<key>.skills），与 server/project 的清单取并集。
  // 同 server：可编辑 + 整体替换语义，表单必须回发。
  skills: string[]
  // JOB-06①：该 agent 自己的强制规则绑定（agents.<key>.rules）。**同样整体替换**：agent PUT
  // 会清空 body 里没有的可编辑字段，配置页表单必须原样回发，否则保存一次就把绑定抹掉。
  rules: string[]
  // injected=true：该 key 不是操作者在文件里声明的，而是运行时按内置模板注入的（CLI 在本机
  // 存在才注入）。删除它 = 删除操作者覆盖、回落到内置定义，不是删除能力。
  injected?: boolean
  // extends：声明里写的 extends（builtin / builtin:<模板> / 另一个 agent）；overrides 是它自己写的键。
  extends?: string
  overrides?: string[]
  // MCP-06：该 agent 绑定的注册表 MCP server 与注入方式（只读显示）。
  mcp?: string[]
  mcp_format?: string
  mcp_args?: string[]
  // SEC-01：提交闸门（可编辑）与可提交的 agent 白名单（空 = 默认 [exec]）。
  can_submit: boolean
  submit_agents: string[]
}

// 配置来源块（GET /v1/config 的 store）：mode = file（文件拥有全部值）/ store（库里的
// 条目叠在文件上）；id 是 config_store 标记里的库 id，只在存储模式出现。
export interface ConfigStoreView {
  mode: 'file' | 'store'
  id?: string
}

export interface AcpConfigView {
  modes?: Record<string, string>
  permission_policy?: string
}

// 配置写响应（internal/httpapi/config_write_handler.go）。
export interface ConfigWriteResp {
  status: string
  section: string
  key?: string
  created: boolean
  reloaded: boolean
  fields: string[]
  // restart_required 是该 section 中"改了要重启"的字段路径（API 无法承载的项）：
  // 控制台据此说明"本次改动已即时生效，而这些项仍需改文件 + 重启"。
  restart_required: string[]
  // 已退役配置段被忽略的提醒（supervisor: / presence:）；没有时不返回。
  warnings?: string[]
}

// 高危配置（配置入库 P3 T12）：GET /v1/config/exec 的一条值。见 internal/config/exec_write.go
// 的 ExecItem：path 是 PUT / DELETE /v1/config/exec/{path} 的地址；value 已脱敏（秘密是
// `***`，原样发回 = 保留库里的值）。
export interface ConfigExecItem {
  path: string
  kind: 'entry' | 'field'
  entry: string
  // 生效值来自哪里：file / db / shadowed（未存储模式时没有）。
  source?: 'file' | 'db' | 'shadowed'
  // writable=false：文件声明或未入库的条目，只能改配置文件。
  writable: boolean
  // restart=true：进程启动时读取，写入会被暂存到下次重启。
  restart?: boolean
  // pending_restart=true：库里已改、重启后才生效。
  pending_restart?: boolean
  value: unknown
}

export interface ConfigExecView {
  items: ConfigExecItem[]
}

// 高危配置的写入 / 删除响应：restart_required 为真 = 存下了，下一次重启生效。
export interface ConfigExecWriteResp {
  status: string
  path: string
  restart_required: boolean
}

export interface ConfigReloadResp {
  status: string
  reloaded: boolean
  rev: number
  path?: string
  changed: string[]
  restart_required: string[]
}

// ServerRestartState 是 POST/DELETE /v1/server/restart 与 GET /v1/server/restart 里
// 的重启进度（gofer-4uk5）。phase 的取值与一键更新共用：waiting_idle / restarting /
// done / failed / cancelled；waiting 是它还在等哪些 job，paused 是它停放了几个提交。
export interface ServerRestartState {
  id: string
  phase: 'waiting_idle' | 'restarting' | 'done' | 'failed' | 'cancelled'
  error?: string
  version?: string
  started_at: number
  updated_at: number
  wait_deadline?: number
  wait_timeout_sec?: number
  waiting?: UpdateApplyWaitingJob[]
  paused?: number
}

// ServerRestartView 是 GET /v1/server/restart：这台 server 能不能自己重启（只有注册成
// 受管服务的才行），以及上一次重启的进度。
export interface ServerRestartView {
  managed: boolean
  state?: ServerRestartState
}

export interface ConfigAgentDeleteResp {
  status: string
  key: string
  fell_back_to_builtin: boolean
  reloaded: boolean
  warnings?: string[]
}

export interface ConfigValidateReq {
  section: 'agents' | 'server'
  key?: string
  value: Record<string, unknown>
}

// 干跑结果。失败时 ok=false + error_fields（要高亮的字段路径），HTTP 400 —— 这是正常
// 结果而非异常（见 client.validateConfig）。
export interface ConfigValidateResult {
  ok: boolean
  detail?: string
  errors: string[]
  error_fields?: string[]
  applied: string[]
  restart_required: string[]
  preview?: string
}

export interface DetectConfigView {
  command?: string
  args: string[]
}

export interface ConfigRunnerView {
  key: string
  type: string
  base_url?: string
  token_set: boolean
  worker_id?: string
}

export interface ConfigRoleView {
  key: string
  agent: string
  system_prompt?: string
  project?: string
  tags: string[]
  env_keys: string[]
  // SEC-01 的 role 侧：该 role 的 job 是否可再提交 job、可提交哪些 agent。
  can_submit: boolean
  submit_agents: string[]
}

// 顶层 leader 段的生效视图：数值是已套用默认值的有效值，agent / scopes 为配置原值。
export interface LeaderView {
  enabled: boolean
  agent?: string
  scopes: string[]
  max_rounds_per_scope: number
  wake_delay_sec: number
  on_member_done: boolean
  // 哪些成员终态唤醒 leader：all（默认）/ exceptions（只在失败、待复核或计划末项时）
  wake_on: string
}

export interface ConfigScheduleView {
  sweep_interval_sec: number
  miss_grace_sec: number
}

export interface ProjectWriteReq {
  key: string
  host_path: string
  // 以下字段全部可选 = **不发送即保持不变**（PUT 是合并语义，AGT-02 §2）：字段缺失不动，字段存在
  // （哪怕 false / [] / ""）即覆盖。故控制台保存时必须整体下发整份表单（含空数组）——省略空数组
  // 会让"取消最后一个勾选"发不出 []，旧值被静默保留（老 bug h-aii-3scy 的另一面）。
  container_path?: string
  default_agent?: string
  allowed_agents?: string[]
  allowed_runners?: string[]
  read_dirs?: string[]
  allow_exec: boolean
  allow_interactive?: boolean
  max_concurrent_jobs?: number
  // JOB-06①：项目的强制规则绑定。合并语义同其它字段：省略保留、[] 解绑 —— 表单整体下发，
  // 所以清空最后一个绑定必须发 []。
  rules?: string[]
}

export interface ProjectWriteResp extends ProjectDetail {
  warnings?: string[]
}

// 项目 git 状态（E20，design §6.3）：GET /v1/projects/{key}/git。
// 字段与 internal/project/browse.go 的 GitStatus / Commit JSON tag 对齐。
// is_git_repo=false 表示非 git 工作树 / 非本地可达 / git 缺失（其余字段为零值）。
export interface GitCommit {
  hash: string
  subject: string
  author: string
  // committer date，Unix 秒
  ts: number
}

export interface GitStatus {
  is_git_repo: boolean
  branch: string
  dirty: boolean
  // 始终非 null（后端保证 []）；最多 10 条
  recent_commits: GitCommit[]
}

// 子 git 仓发现项（E32，design §6.4）：GET /v1/projects/{key}/repos。
// rel_path 根仓为 "."，子仓为相对 ExecPath 的斜杠分隔路径。
export interface RepoInfo {
  rel_path: string
  branch: string
  dirty: boolean
}

export interface ReposResp {
  repos: RepoInfo[]
}

// Markdown 文档内容（GET /v1/projects/{key}/doc?path=<rel>&base=<rel>）。
export interface ProjectDoc {
  path: string
  size: number
  content: string
  truncated: boolean
}

// 关键文件内容（E32，design §6.4）：GET /v1/projects/{key}/file?path=<rel>。
// 字段与 internal/project/browse.go 的 FileContent JSON tag 对齐。
// truncated=true 表示文件超过 256KB，content 为前缀切片。
export interface FileContent {
  name: string
  size: number
  content: string
  truncated: boolean
}

// Agent 近期健康度（SUP-01 P3，/v1/agents 的 health）：状态 + 判定依据。
// unknown = 窗口内没有样本（不是"健康"）；degraded = 窗口内供应商错误已达
// 阈值且尚无足够成功恢复。
export interface AgentHealth {
  state: 'healthy' | 'degraded' | 'unknown' | string
  window_sec: number
  jobs: number
  ok: number
  transient_fail: number
  last_transient_at?: number
  last_ok_at?: number
}

export interface AgentInfo {
  key: string
  type: string
  available: boolean
  version?: string
  error?: string
  health?: AgentHealth
  session_count?: number
  // 运行时由内置模板注入（config.yaml 里没有写，但本机 PATH 上有它的 CLI）。
  // 展示用：让 Agents 页能说明"这个 agent 从哪来的"；不参与任何准入判断。
  injected?: boolean
  // 声明里写的 extends（builtin / builtin:<模板> / 另一个 agent），overrides 是它自己覆盖的键。
  extends?: string
  overrides?: string[]
  // 续接能力（resume 表单据此预判；旧 server 无这些字段 = 未知，按可用处理）
  session_resume?: boolean
  session_resume_interactive?: boolean
  acp_load_session?: boolean
  // 能否「从此会话新开」（job 带 from_session；cli-agent 配了 from_session_args）。gofer-ldmp
  from_session?: boolean
  // 配置了 add_dir_args 才支持只读参考目录。
  add_dir_args?: string[]
  // 与哪些 agent 共享会话存储（同族之间才能互转续接）
  session_family?: string
}

// 探针结果（POST /v1/agents/{key}/probe）：承载它的普通 job 及其结果。
export interface AgentProbe {
  job_id: string
  status: string
  exit_code: number
  duration_ms: number
  first_line?: string
}

// 待批 job（gofer-9b1b awaiting_approval）在顶栏铃铛推送快照里的形状（gofer-5wvc）：
// 够弹一条提示并跳到 job 详情页的批准区；命令是批准要看的东西，所以带 hold_cmd，
// prompt / 请求体 / 调用方信息一律不带。字段对齐 internal/httpapi/ws_handler.go 的 approvalView。
export interface PendingApproval {
  id: string
  title?: string
  project_key: string
  // 排队等待开始（进 awaiting_approval）的时刻，unix 秒
  waiting_since: number
  // hold 到期时刻（unix 秒）；过了仍没人批 → cancelled
  expires_at: number
  // exec job 的命令 argv（已脱敏）；agent job 没有命令，用 prompt_preview 替（这里不带）
  hold_cmd?: string[]
}

// 顶栏铃铛的 pending 快照（与 /v1/interactions + /v1/decisions?state=OPEN 同形，
// 另加 approvals）。
export interface PendingSnapshot {
  interactions?: Interaction[]
  decisions?: Decision[]
  approvals?: PendingApproval[]
}

export interface AgentsResp {
  agents: AgentInfo[]
}

export interface JobsResp {
  jobs: Job[]
}

export interface ListJobsOpts {
  status?: JobStatus
  // 人工审批 hold 记录过滤；升级停放（kind=update）不属于这些集合。
  hold?: 'pending' | 'decided' | 'any'
  project?: string
  // E5 检索维度：tag（标签精确元素）/ agent / runner / since（unix 秒）/ caller。
  tag?: string
  agent?: string
  runner?: string
  since?: number
  caller?: string
  // plan 归组过滤（?plan=<id>，后端 P1 已落）：只列该 plan 下的 job。
  plan?: string
  // session 会话链过滤（?session=<sid>，后端早已落：job/list.go:29-31,118 + job_handler.go:140，
  // 但前端此前从未透传）。T9.6 用它列出「同一 agent 会话下的全部 job」（resume 链）。
  session?: string
  // 血缘反查（P5，本次追加）：列出某 job 派生出的所有 job
  source_job?: string
  // 工作流过滤：只列该 workflow 的 step-job（?workflow_id=）
  workflow_id?: string
	limit?: number
	offset?: number
	// Include internal delivery records such as session messenger jobs.
	all?: boolean
}

export type LogStream = 'stdout' | 'stderr'

// 运行中交互：question 文本问答 / choice 选项 / confirmation 确认 /
// permission 审批门（GATE-01：acp-agent 的 session/request_permission 求批，
// 作答值取 options[].value = ACP optionId）。
// 'expired' 目前只由 decision 投影产生（EXPIRED 决策，只读），job interaction 不会返回。
export type InteractionType = 'question' | 'choice' | 'confirmation' | 'permission'
export type InteractionStatus = 'pending' | 'answered' | 'cancelled' | 'expired'

export interface InteractionOption {
  value: string
  label?: string
  // permission 专用：ACP optionId（= value）与该选项的 ACP kind
  // （allow_once|allow_always|reject_once|reject_always），用于分组/徽标。
  id?: string
  kind?: string
  // 选项的一行说明（gofer_ask 的 options[].description），显示在选项下方。
  description?: string
}

// permission 交互的工具调用详情（GATE-01 §1）
export interface InteractionToolCall {
  id: string
  title?: string
  kind?: string
  locations?: string[]
  raw_input_summary?: string
}

export interface Interaction {
  id: string
  job_id: string
  type: InteractionType
  prompt: string
  options?: InteractionOption[]
  status: InteractionStatus
  needs_human?: number
  answer?: string
  // Unix 秒
  created_at: number
  escalated_at?: number
  answered_at?: number
  answered_by?: string
  // permission 交互：被求批的工具调用、策略提示（"ask: kind=edit"）与作答截止时间
  // （unix 秒，0 = 无倒计时）。
  tool_call?: InteractionToolCall
  policy_hint?: string
  expires_at?: number
  // decision 投影：同一问题已被问的次数（>1 时卡片显示「已问 N 次」）。
  repeat_count?: number
  // choice 交互的扩展（gofer_ask）：multi=可多选（答案是选中 label 的 JSON 数组）、
  // allow_other=接受选项之外的自由文本、recommended=提问方的推荐项（label 或 value）。
  // 都是加法字段，老交互没有它们。
  multi?: boolean
  allow_other?: boolean
  recommended?: string
}

// plan 决策通道（decision channel，T4）：agent 经 MCP gofer_ask_human 提问，
// 人在 web 作答。字段对齐 internal/httpapi/decision_handler.go 的 decisionView；
// 时间为 Unix 秒。options 为空 = 自由文本作答。
export type DecisionState = 'OPEN' | 'ANSWERED' | 'EXPIRED'

export interface Decision {
  id: string
  // 后端 omitempty（可空=全局提问）
  plan_id?: string
  title: string
  question: string
  // 后端 omitempty
  options?: string[]
  answer?: string
  state: DecisionState
  timeout_sec: number
  // Unix 秒
  asked_at: number
  answered_at?: number
  answered_by?: string
  // 会话中继（SESS-01）：kind=relay 的 decision 是某个 agent 会话的一个 turn，
  // session_id 指向该会话；无 options、自由文本作答。
  session_id?: string
  kind?: 'relay' | string
  // 未作答关闭的原因（SR-A5）：'user_returned' = 人回到键盘，自动布防的等待被放行
  released_by?: string
  // 非 turn 投递的审计 JSON（§9.1 A）：'{"path":"tmux","job_id":"…"}' —— 这条消息
  // 没有等待中的 turn，是被直接敲进终端的。真 turn 为空。
  detail?: string
  acked_at?: number
  acked_by?: string
  // kind=permission：终端工具授权请求（Claude Code PermissionRequest）的解析结果
  permission?: PermissionPrompt
  // 中继轮次答复时带的图片（已发送的附件）。
  attachments?: AttachmentRef[]
  // 提问方给的问题标识与已问次数（同一问题重复提问合并到本卡；无 key 时缺省）。
  ask_key?: string
  repeat_count?: number
}

// 终端工具授权请求（kind=permission 的 decision）。input 已脱敏、截断；
// suggestions 是 Claude Code 给的「总是允许」选项（按下标作答 always:<i>）。
export interface PermissionPrompt {
  tool_name: string
  summary: string
  input?: string
  suggestions?: { label: string }[]
  fp?: string
  // gofer-02fu：终端 agent 的选择题（AskUserQuestion）转到 web 时带上；有它时卡片按问题作答，
  // 答案为 answers:<JSON：问题 → 答案>。
  questions?: SessionQuestion[]
}

// job 生命周期事件（E13，append-only）。GET /v1/jobs/{id}/events 与 SSE event 帧。
// detail 是后端 detail_json 原文（JSON 字符串，可空）；前端按需 JSON.parse。
// seq 单调递增，用于去重/排序（SSE 增量与初始拉取合并）。
export type JobEventType =
  | 'job.submitted'
  | 'job.dispatched'
  | 'job.running'
  | 'job.turn_started'
  | 'job.turn_ended'
  | 'job.awaiting_input'
  | 'job.terminal'
  | 'job.uncommitted'
  | 'job.cancelled'
  | 'interaction.created'
  | 'interaction.answered'
  // acp 回合汇总（bd h-aii-rnxk）：一个 acp-agent 回合在时间线上只留这一条生命周期行；
  // 工具调用/思考/求批等执行细节改走 stderr 的紧凑事件行（NdjsonTimeline 渲染）。
  | 'job.acp_summary'
  // 审批门（GATE-01 S1）：acp-agent 的一次 session/request_permission 被求批 /
  // 被作答（含自动放行与超时兜底）/ 超时兜底
  | 'job.permission_requested'
  | 'job.permission_answered'
  | 'job.permission_timed_out'

export interface JobEvent {
  seq: number
  type: JobEventType | string
  detail?: string
  // Unix 秒
  at: number
}

export interface JobEventsResp {
  events: JobEvent[]
}

// 定时任务自己的事件流（GET /v1/schedules/{id}/events，**最新在前**）：行形状与 JobEvent 相同，
// 由 jobstore.JobEvent 编码。type 是 schedule.* 这一组（run_skipped / run_failed / paused /
// receipt_missing / seat_pending），detail 里带 job_id 或 last_job_id。
export interface ScheduleEventsResp {
  events: JobEvent[]
}

// webhook 投递（E14）。GET /v1/jobs/{id}/deliveries。字段与 jobstore.Delivery 对齐。
// status：pending（待投/重试中）/ delivered（成功）/ failed（超上限放弃）。
// attempts 已尝试次数；next_retry_at 下次到期投递时间（unix 秒，已 delivered/failed 时不再用）。
// last_error 最近一次失败原因（不含密钥）；event_seq 关联 job_events.seq。
export type DeliveryStatus = 'pending' | 'delivered' | 'failed'

export interface Delivery {
  id: number
  event_seq: number
  job_id: string
  target: string
  status: DeliveryStatus | string
  attempts: number
  next_retry_at: number
  last_error?: string
  created_at: number
  updated_at: number
}

export interface DeliveriesResp {
  deliveries: Delivery[]
}

// 运行器（/v1/runners，C6）。三类：worker / peer-http / local。
// 字段与 internal/httpapi/runner_handler.go 的 runnerView/probeView/workerView 对齐。
export type RunnerType = 'worker' | 'peer-http' | 'local'

// up/down：peer-http；connected/disconnected：worker；local 恒 up；unknown：尚无信号。
export type RunnerStatus =
  | 'up'
  | 'down'
  | 'connected'
  | 'disconnected'
  | 'unknown'

// peer-http 探活明细（毫秒时间戳/延迟/错误）。
export interface RunnerProbe {
  // Unix 毫秒（后端 server_time 同制）；0 表示从未探活
  checked_at: number
  latency_ms: number
  error?: string
}

// worker/runner 上报的 typed agent 能力（P4）。type: cli-agent|exec；
// interactive 省略即 false。前端级联据 type/interactive 收窄 agent 下拉。
export interface AgentBrief {
  key: string
  type?: string
  interactive?: boolean
  batch?: boolean
}

// 常驻传话人（Claude SendMessage 进程）状态：未启动 / 空闲 / 处理中。
export type MessengerStatus = 'stopped' | 'idle' | 'busy'

// 最近一次投递摘要（message 已截断到 200 字，不含全文）。时间为 Unix 秒。
export interface MessengerDelivery {
  at: number
  op?: 'send' | 'list_agents' | string
  target?: string
  message?: string
  ok: boolean
  error?: string
  duration_ms?: number
}

// 传话人当前进程的 token / 成本用量（来自 stream-json 的 result 帧；没上报 = 全 0）。
export interface MessengerUsage {
  input_tokens?: number
  output_tokens?: number
  cache_read_input_tokens?: number
  cache_creation_input_tokens?: number
  cost_usd?: number
}

// 一次常驻传话进程的重建记录：原因 idle | failed | max_messages | max_age，
// messages / age_sec / usage 是被换下那个进程的累计值。
export interface MessengerRotation {
  at: number
  reason: 'idle' | 'failed' | 'max_messages' | 'max_age' | string
  messages?: number
  age_sec?: number
  usage?: MessengerUsage
}

// 传话人快照（local 由 server 进程内读取，worker 来自心跳）。时间为 Unix 秒，0/缺省 = 无。
export interface MessengerSnapshot {
  status: MessengerStatus | string
  started_at?: number
  last_used_at?: number
  idle_deadline?: number
  // 当前常驻进程处理过的条数、已存活秒数（无进程时为 0 / 缺省）
  messages?: number
  age_sec?: number
  usage?: MessengerUsage
  // 轮换上限（0 = 不限）
  max_messages?: number
  max_age_sec?: number
  // 重建历史，最新在前，最多 10 条
  rotations?: MessengerRotation[]
  // 最新在前，最多 20 条
  deliveries?: MessengerDelivery[]
  // 子进程 stderr 尾部（<=4KB）
  stderr_tail?: string
}

// runner 工作目录报告（local 由 server 解析，worker 来自心跳）。exists 是在 runner 本机判断的。
export interface RunnerDirs {
  // 本机默认工作空间（GOFER_WORKSPACE 或 ~/.gofer/workspace）
  workspace?: { path: string; exists: boolean }
  // 仅 policy 模式 worker：server 侧逻辑前缀 -> 本机路径
  roots?: { from: string; to: string; exists: boolean }[]
  // 各项目在该 runner 上的执行路径
  projects?: { key: string; path: string; exists: boolean }[]
  // 未列出的项目数：它们只允许其他 worker 运行（路径属于别的机器，这里不检查）
  other_projects?: number
}

// GET /v1/runners/{name}/messenger/agents：传话人能看到的会话。
export interface MessengerAgent {
  name: string
  short_id?: string
  kind?: string
  status?: string
  // 相对时间文本（如 "3d ago"）；ListAgents 不提供目录与绝对时间
  started?: string
  cwd?: string
  last_activity?: string
}

export interface MessengerAgentsResp {
  runner: string
  // Unix 毫秒
  fetched_at: number
  cached: boolean
  self?: string
  agents: MessengerAgent[]
  raw_output: string
}

// GET /v1/sessions/{sid}/takeover-plan：唤醒会话的干跑结果。
export interface SessionResumePlan {
  can: boolean
  reason?: string
  message: string
  warning?: string
  state: string
  ended: boolean
  runner?: string
  agent?: string
  project_key?: string
  cwd?: string
  command?: string[]
  // 唤醒实际使用的目录（执行机上的绝对路径）、依据来源（transcript | registered |
  // project_root）与中文说明。
  cwd_abs?: string
  cwd_source?: string
  cwd_reason?: string
}

// worker 连接明细。heartbeat_age_ms 由后端读取时即时计算。
export interface RunnerWorker {
  // Unix 毫秒
  last_heartbeat: number
  heartbeat_age_ms: number
  in_flight: number
  labels?: string[]
  projects?: string[]
  agents?: string[]
  // typed agent 能力（key/type/interactive）与节点信息（P4，可观测面板）。
  agent_caps?: AgentBrief[]
  // worker 在 worker.yaml 里声明的本机外部工具（只作说明，不参与调度）
  tools?: RunnerTool[]
  os?: string
  arch?: string
  // worker 自报的机器 hostname（标识机器；remote_addr 经 NAT/网桥可能失真）
  hostname?: string
  // hub 侧看到的连接来源地址（观测辅助）
  remote_addr?: string
  gofer_version?: string
  upgrade_capable?: boolean
  upgrade_error?: string
  // worker 进程启动时间（Unix 秒）
  started_at?: number
  // worker 注册时上报的协议版本；过旧(< reload/policy 最低要求)时 reload/policy 会 409
	protocol_version?: number
	// 注册时上报的传话人状态；v16 起以心跳里的 messenger_detail 为准。
	messenger_status?: MessengerStatus | string
	messenger_detail?: MessengerSnapshot
	dirs?: RunnerDirs
	policy_pending?: boolean
	policy_rev?: number
	applied_rev?: number
	policy_rejected?: { key: string; reason: string }[]
	policy_degraded?: { key: string; gate: string }[]
	// 远程升级期间：不再接新任务，只等在途任务结束
	draining?: boolean
}

// worker 最近一次远程升级（GET /v1/workers/{id} 与 /v1/runners 的 worker 行）。时间为 Unix 毫秒。
export type WorkerUpgradeState = 'pending' | 'succeeded' | 'rolled_back' | 'failed'

export interface WorkerUpgradeRecord {
  worker_id: string
  upgrade_id: string
  state: WorkerUpgradeState
  from_version?: string
  target_version?: string
  target_sha256?: string
  force?: boolean
  error?: string
  started_at: number
  finished_at?: number
  duration_ms?: number
}

export interface WorkerUpgradeResp {
  worker_id: string
  accepted: boolean
  upgrade: WorkerUpgradeRecord
}

// 运行器能力摘要（projects + typed agents）：local 行由服务端配置合成、
// worker 行同源 .worker（P4）。前端据此对所选 runner 级联 project→agent。
export interface RunnerCapabilities {
  projects?: string[]
  agent_caps?: AgentBrief[]
  // 该 runner 所在机器声明的外部工具（local 取 server 配置顶层 tools，worker 取其上报）
  tools?: RunnerTool[]
}

// runner 声明的一个外部工具：name 是 agent 看到的名字，bin 缺省 = name。
export interface RunnerTool {
  name: string
  desc?: string
  bin?: string
}

export interface Runner {
  name: string
  type: RunnerType
  status: RunnerStatus
  // 传话人状态字符串（local 进程内；worker 随心跳，旧 worker 只有注册时的值）
  messenger?: MessengerStatus | string
  // 传话人快照；缺省 = 未上报（旧 worker / 还没有心跳）→ 显示“未知”
  messenger_detail?: MessengerSnapshot
  // 工作目录报告（local 由 server 解析；worker 来自心跳，缺省 = 未上报）
  dirs?: RunnerDirs
  // 能力摘要（local 合成 / worker 上报；peer-http 无）
  capabilities?: RunnerCapabilities
  // peer-http
  base_url?: string
  probe?: RunnerProbe
  // worker
  worker_id?: string
  worker?: RunnerWorker
  // 最近一次远程升级（仅 worker 行）
  upgrade?: WorkerUpgradeRecord
  // 最近十次升级，按最新到最旧；卡片默认只展示 upgrade
  upgrade_history?: WorkerUpgradeRecord[]
}

// server 自身的平台与版本：server 二进制只能升级同 os/arch 的 worker。
export interface RunnersServerInfo {
  os: string
  arch: string
  version?: string
}

export interface RunnersResp {
  runners: Runner[]
  server?: RunnersServerInfo
}

// GET /v1/workers/{id}：worker 连接明细（心跳上报的目录在 worker.dirs，含默认工作空间）。
// connected=false 时没有 worker 字段 —— 离线 worker 的项目与目录一律取不到。
export interface WorkerView {
  worker_id: string
  connected: boolean
  worker?: RunnerWorker
  upgrade?: WorkerUpgradeRecord
  upgrade_history?: WorkerUpgradeRecord[]
  // 最近一次被「同名（同 worker_id）另一个进程」顶替；从未发生过时后端不下发。
  last_replaced?: WorkerReplaced
}

// GET /v1/workers/{id} 的 last_replaced（internal/httpapi/worker_replaced_view.go 的
// workerReplacedView）：新旧 instance_id 与远端地址，suppressed 是限频期间的重复次数。
export interface WorkerReplaced {
  at: number
  old_instance?: string
  new_instance?: string
  old_remote?: string
  new_remote?: string
  suppressed?: number
}

// GET /v1/workers/{id}/projects：worker 自己在 worker.yaml 里声明的项目（worker 自有）。
export interface WorkerProjectsResp {
  worker_id: string
  connected: boolean
  projects: string[]
  worker?: RunnerWorker
}

export interface WorkerReloadResp {
  worker_id: string
  applied: boolean
  caps?: { labels?: string[]; projects?: string[]; agents?: string[]; max_concurrent?: number }
  error?: string
  detail?: string
}

export interface WorkerRegistrationResp {
  worker_id: string
  worker_token: string
  worker_connect_url: string
}

// worker 自助注册（`gofer worker join` 发起申请、管理员在 web 上限时决定）。
// 状态机：pending（等人决定）→ accepting（接受处理中，短暂）→ accepted（已登记，等 worker 领取）
// → collected（worker 已确认领取）；或 rejected / expired / superseded（同来源新申请顶替）
// / cancelled（申请方放弃）。
export type WorkerEnrollmentState =
  | 'pending'
  | 'accepting'
  | 'accepted'
  | 'collected'
  | 'rejected'
  | 'expired'
  | 'superseded'
  | 'cancelled'

// 申请方上报的主机信息（只作展示，服务端已在入口清洗）。
export interface EnrollmentHost {
  hostname?: string
  os?: string
  arch?: string
  gofer_version?: string
  protocol_version?: string
  agents?: string[]
  roots?: string[]
}

// 一条申请（GET /v1/worker-enrollments 的 items）。**不含配对码、secret_hash 与 token 指纹**——
// 配对码只在 worker 终端上显示，管理员照着输入（这正是防冒名的一步）。
export interface WorkerEnrollment {
  id: string
  state: WorkerEnrollmentState | string
  // 申请时提议的 worker id（只作提示，可空、不要求唯一）
  requested_id?: string
  // 接受时确定的 id（决定后才有）
  worker_id?: string
  labels: string[]
  projects: string[]
  host: EnrollmentHost
  // 来源地址（服务端按连接地址解析，默认不信任转发头）
  source: string
  created_at: number
  // 决定截止（unix 秒）；过了还没人处理即 expired
  decide_until: number
  // 领取截止（接受后才有）：worker 要在这之前把 token 取走
  collect_until?: number
  decided_at?: number
  decided_by?: string
  reason?: string
  collected_at?: number
}

export interface EnrollmentsResp {
  // server 配置里 server.worker_enrollment.enabled；false 时列表为空且申请一律 404
  enabled: boolean
  pending_count: number
  items: WorkerEnrollment[]
}

// POST /v1/worker-enrollments/{id}/accept：配对码 + 接受时确定的 id / 标签 / 项目。
export interface AcceptEnrollmentReq {
  pairing_code: string
  worker_id: string
  labels?: string[]
  projects?: string[]
}

export interface AcceptEnrollmentResp {
  worker_id: string
  collect_until: number
}

// POST /v1/worker-enrollments/{id}/reject：理由可选；block_source_min 屏蔽该来源的分钟数（0-1440）。
export interface RejectEnrollmentReq {
  reason?: string
  block_source_min?: number
}

// /v1/meta（G4，design §6.4）：提交表单一次取齐的选项聚合。
// 字段与 internal/httpapi/meta_handler.go 的 metaResp/metaProject/... 对齐。
export interface MetaProject {
  key: string
  allowed_agents: string[]
  allowed_runners: string[]
  // 交互 job 的放行只看项目级总开关，与 allowed_agents 相互独立（后端 job/config.go）：
  //  - allow_interactive（AGT-02 §2）：项目级总开关，false = 交互 job 一律不放行。0.3 起它是项目侧
  //    唯一的交互闸——按 agent 收窄的历史名单已彻底移除，也不再下发。
  //  - allow_exec：exec 型 agent 在 LOCAL runner 上还需它为真（worker/peer 由执行侧自己把关）。
  //
  // ⚠️ 两者都是 optional：控制台从磁盘热更（--web-dir），二进制另走一条发布线，故新前端
  // 可能跑在旧 server 上。**undefined = 该 server 没有这个字段**（不是"闸为假"）——此时必须
  // 按 fail-safe 放行（交给后端拒），否则会把 exec 全藏起来 / 交互下拉清空。后端对 allow_exec
  // 去掉了 omitempty，就是为了让 false 与 undefined 可区分。
  allow_interactive?: boolean
  allow_exec?: boolean
  default_agent?: string
  // 联邦（follow-up）：仅在线 worker 上报、host 无配置的 project。仅在选定该 worker 后可选；
  // 本地/工作流等不能本地运行的消费方按此标记过滤掉。worker-only 项 allowlists 为空。
  worker_only?: boolean
}

export interface MetaAgent {
  key: string
  // cli-agent | exec（前端据此切换 prompt 文本域 / command 输入）
  type: string
  // 交互式 agent（P4）——级联据此过滤；省略即 false
  interactive?: boolean
  batch?: boolean
}

export interface MetaRunner {
  name: string
  type: RunnerType
  // type=worker 时 config 里 pin 的目标 worker（提交时 worker_id 留空即回落到它）。
  // 级联据此在用户未手选 worker 时也能按该 worker 的能力收窄。
  worker_id?: string
}

export interface MetaWorker {
  id: string
  labels?: string[]
  projects?: string[]
  agents?: string[]
  // typed agent 能力（P4）：级联收窄目标 worker 的 agent 下拉
  agent_caps?: AgentBrief[]
  // 在线 worker 上报的协议版本（持续 ACP 会话需 >= 13）；离线 / 旧 worker 缺省。
  protocol_version?: number
  connected: boolean
}

export interface MetaResp {
  projects: MetaProject[]
  agents: MetaAgent[]
  runners: MetaRunner[]
  workers: MetaWorker[]
  nav_hidden?: string[]
}

// POST /v1/jobs 提交载荷（与 internal/job/model.go 的 JobRequest 对齐）。
// caller_id 由服务端覆盖，前端不发。
export interface SubmitJobReq {
  project_key: string
  agent: string
  runner: string
  prompt?: string
  system_prompt?: string
  cmd?: string[]
  // per-job cli-agent flags（xu64.12 §14）：追加到 agent argv 末尾；仅 cli-agent 生效，
  // 后端拒绝 exec+agent_args。与 JobRequest.AgentArgs（model.go:16）对齐。
  agent_args?: string[]
  // N1 §B：指定模型（可选）。cli-agent 走其 model_args，acp-agent 走协议；不填 = agent 自身默认。
  model?: string
  // N2 §B：预算上限（可选）；越线 job 被终止（failure_class=budget）。agent 须上报可读用量，否则后端 400。
  budget?: JobBudget
  cwd?: string
  // 只读参考目录（gofer-x4h1）：项目相对或 server.read_dir_allow 下的绝对路径，
  // 经 agent 的 add_dir_args 以只读参数传入；agent 不支持时后端 400。
  read_dirs?: string[]
  // 目录锁（gofer-jkd2，对齐 CLI 的 `--lock`）：项目根相对的路径列表，执行期间独占这些
  // 目录（含子目录）。不填/空 = 锁整个 cwd（老行为）；只动子目录的 job 写它就不互相排队。
  lock_paths?: string[]
  // 等锁时长秒（gofer-jkd2，对齐 CLI 的 `--lock-wait`）：超过即失败，0 = 不限（需服务端允许）。
  lock_wait_sec?: number
  // 独立 worktree（gofer-jkd2，对齐 CLI 的 `--worktree`）：在托管 worktree 里跑，提交落在
  // 分支 gofer/<job-id>；需要项目是 git 仓库，且 worktree job 不取目录锁。
  worktree?: boolean
  timeout_sec?: number
  session?: boolean
  // 托管常驻会话（仅 --session 有效）：不按空闲结束、不限最长时长——像开着的终端一样用。
  // 与 idle_timeout_sec / max_session_sec 同用后端 400。
  hosted?: boolean
  // 允许脱离（T1 的 --allow-detach）：job 起的进程在 job 结束 / 超时 / 取消后继续运行，
  // 默认全部结束。只支持非交互命令（不能带 session / interactive），不能与 worktree 组合，
  // 本机 ACP agent 被拒；后台服务须自行重定向 stdin / stdout / stderr。
  allow_detach?: boolean
  idle_timeout_sec?: number
  max_session_sec?: number
  title?: string
  worker_id?: string
  worker_labels?: string[]
  sync?: boolean
  interactive?: boolean
  // 只读提交（bd h-aii-0ql3）：agent 不能写文件；需 agent 配了 read_only_args（cli-agent）
  // 或 acp.modes.read_only（acp-agent），否则后端 400。
  read_only?: boolean
  cols?: number
  rows?: number
  record_pty?: boolean
  // E5：自由标签（逗号分隔输入解析为数组），支持详情/list 的 ?tag= 检索。
  tags?: string[]
  // 提交渠道（provenance）：web 控制台提交固定 "web"；client(来源 IP)由 server 盖章。
  channel?: string
  // 任务书模板（SUP-01 P5）：服务端把 <name>.md 渲染成 prompt，vars 供 {{变量}}；
  // template 与 vars 随 request_json 存档（audit/rerun）。清单见 listTemplates()。
  template?: string
  vars?: Record<string, string>
  // 文件传输（XFER-01 X2）：uploads = 已暂存的传输（见 stageXfer）+ job cwd 相对目标路径，
  // 执行机在 agent 起跑前把文件放好（放不下就 job failed，agent 不起）；collect = job 结束
  // 后（无论成败、verify 之后）按 cwd 匹配的 glob，命中项落到本 job 产物的 collected/ 下。
  uploads?: JobUpload[]
  collect?: string[]
  // 权限档位（R7，仅 acp-agent 有效）：auto（默认，按项目 / agent 现有策略）| ask（项目
  // 自动放行的种类之外都问人）| strict（每次权限请求都问人）。只能收紧，不能放宽。
  permission_tier?: 'auto' | 'ask' | 'strict'
  // 保持目录锁（R8，仅 --session 持续会话）：默认在等待输入时让出同目录锁，勾选则整段
  // 会话期间都持有（老行为）。
  keep_dir_lock?: boolean
  // 完成后通知（gofer-j2ak，对齐 CLI 的 --notify-session <job-id>）：notify_session 隐含
  // 开启 notify，把结果作为该 ACP 会话的下一轮送达；服务端只允许通知调用方自己的会话。
  notify?: boolean
  notify_session?: string
  // 可选 plan/todo 归组。todo_id 必须属于 plan_id；后端仍做最终校验。
  plan_id?: string
  todo_id?: string
  // gofer-f4z8 / ldmp：开一个继承该旧会话上下文的【新】会话；agent 须配 from_session_args，
  // 否则后端 400。与 resume 不同：源会话本身不被续接。
  from_session?: string
}

export type WorkbenchStatus = 'blocked' | 'working' | 'review' | 'done' | 'idle' | 'awaiting_input'
export type WorkbenchThreadKind = 'agent' | 'job' | 'relay'
export type WorkbenchAttentionAction = 'answer' | 'review' | 'reply'

export interface WorkbenchUsage {
  input_tokens?: number
  output_tokens?: number
  cache_read_tokens?: number
  cache_write_tokens?: number
  total_tokens?: number
  cost_usd?: number
}

export interface WorkbenchJobTurn {
  job_id: string
  status: JobStatus
  started_at: number
  ended_at?: number
  usage?: JobUsage
}

export interface WorkbenchRelaySummary {
  session_id: string
  state: AgentSessionState
  relay_mode: AgentSessionRelayMode
  last_event?: string
  last_message?: string
  progress_text?: string
  progress_at?: number
}

export interface WorkbenchThread {
  id: string
  kind: WorkbenchThreadKind
  status: WorkbenchStatus
  raw_status?: string
  stalled?: boolean
  // 服务端结论：这个线程现在要人处理（与「等我」同口径）。「需要你」分组按它，不按 status。
  attention?: boolean
  title: string
  project_key: string
  agent?: string
  runner?: string
  cwd?: string
  interactive?: boolean
  resumable: boolean
  // hosted：常驻会话——不按空闲结束、无最大时长（job 详情的「托管」徽标同一个字段）。
  hosted?: boolean
  pinned?: boolean
  seen_at?: number
  started_at: number
  updated_at: number
  waiting_since?: number
  turns: number
  usage?: WorkbenchUsage
  latest_job_id?: string
  job_ids?: string[]
  jobs?: WorkbenchJobTurn[]
  pending_interactions?: Interaction[]
  relay?: WorkbenchRelaySummary
  // A relay turn is supervised by jobs, sub-agents, or watched jobs.
  supervising?: { jobs?: number; subagents?: number; watches?: number }
  // 附图能力位（inline / file / none）：字段缺失 = 老服务端，输入框按「不支持附图」处理。
  attachments?: WorkbenchAttachmentMode
  // 能力位为 none 时的原因（服务端给的一句话；缺了就用默认说法）。
  attachments_reason?: string
}

export interface WorkbenchCounts {
  total: number
  blocked: number
  working: number
  review: number
  done: number
  idle: number
  orphan_blocked: number
  orphan_review: number
}

export interface WorkbenchProjectGroup {
  project_key: string
  status: WorkbenchStatus
  counts: WorkbenchCounts
  threads: WorkbenchThread[]
}

export interface WorkbenchAttentionItem {
  thread_id: string
  project_key: string
  title: string
  status: WorkbenchStatus
  action: WorkbenchAttentionAction
  waiting_since: number
  job_id?: string
  interaction_id?: string
  session_id?: string
  decision_id?: string
}

// 分来源条数（线程接口 counts=1，R10）：与列表同一过滤（source 与分页除外），切换页签不变。
// 老服务端没有这个字段 = 不计条数。
export interface WorkbenchSourceCounts {
  acp: number
  pty: number
  relay: number
  all: number
}

export interface WorkbenchThreadsResp {
  projects: WorkbenchProjectGroup[]
  attention: WorkbenchAttentionItem[]
  total: number
  since: number
  counts?: WorkbenchSourceCounts
  // 分页模式（带 limit / cursor）才有：还有更早的会话可拉，next_cursor 原样传回 cursor。
  // 老服务端没有这两个字段 = 没有更多。
  has_more?: boolean
  next_cursor?: string
}

export interface WorkbenchThreadPatch {
  title?: string
  seen?: boolean
  pinned?: boolean
}

export interface WorkbenchTurnResult {
  thread_id: string
  job_id?: string
  decision_id?: string
}

export type WorkbenchAttachmentMode = 'inline' | 'file' | 'arg' | 'none'

// 上传一张图后服务端回的东西（POST /v1/attachments）。
export interface AttachmentInfo {
  id: string
  mime: string
  bytes: number
  width?: number
  height?: number
  expires_at?: number
}

// 历史里一条消息引用的附件（已发送）；过期后服务端只给 expired，不再有原图。
export interface AttachmentRef {
  id: string
  mime?: string
  width?: number
  height?: number
  expired?: boolean
}

export type WorkbenchDiffSource = 'live' | 'captured'

export interface WorkbenchThreadDiffFile {
  path: string
  status: string
  additions: number
  deletions: number
  binary: boolean
}

export interface WorkbenchThreadDiff {
  source: WorkbenchDiffSource
  base: string
  head?: string
  files: WorkbenchThreadDiffFile[]
  patch: string
  truncated: boolean
  commits?: JobCommit[]
  notice?: string
}

export type WorkbenchReviewSide = 'new' | 'old'

export interface WorkbenchReviewComment {
  path: string
  line: number
  side: WorkbenchReviewSide
  text: string
}

export interface WorkbenchReviewInput {
  summary?: string
  comments?: WorkbenchReviewComment[]
}

export interface WorkbenchLayoutResp {
  version: number
  body: unknown
}

export interface PushSubscriptionKeys {
  p256dh: string
  auth: string
}

export interface PushSubscriptionInput {
  endpoint: string
  keys: PushSubscriptionKeys
}

export interface PushSubscriptionView {
  endpoint: string
  user_agent: string
  created_at: number
  last_ok_at: number
}

export interface PushSubscriptionsResp {
  subscriptions: PushSubscriptionView[]
}

// job 的一次上传（XFER-01 X2，POST /v1/jobs 的 uploads[]）：xfer_id 是先前 POST /v1/xfer
// 暂存（stage_only）拿到的 id，dest 是【job cwd 相对】的目标路径。
export interface JobUpload {
  xfer_id: string
  dest: string
}

// 暂存一个待上传文件（XFER-01 X2，POST /v1/xfer multipart）：part `meta`(本 JSON) 必须
// 在 part `file`(原始字节) 之前 —— server 边读 part 边校验，顺序反了直接 400。
// stage_only=true：server 只把它放进暂存区、不派发任何地方，等 job 的执行机起跑前来取
// （`gofer tool cp` 不用它，那里是要立即派发）。
export interface XferPutMeta {
  op: 'put'
  // 取文件的机器：worker id，或本地（server / local 别名）
  runner: string
  project: string
  path: string
  size: number
  // 十六进制摘要；空串 = 不校验内容，server 只按 size 校验
  sha256: string
  force: boolean
  stage_only: boolean
}

// 暂存结果：id 填进 uploads[].xfer_id；state=staged 表示已在暂存区（尚未派发）。
export interface XferStaged {
  id: string
  state: string
}

// 任务书模板（SUP-01 P5，GET /v1/projects/{key}/templates）。
// vars 是模板声明的变量表；source 为 project|global（同名时项目副本遮蔽全局副本）；
// error 非空表示该文件存在但解析失败（列表如实报出，不隐藏）。
export interface TemplateVar {
  default?: string
  required?: boolean
  desc?: string
}

export interface TemplateInfo {
  name: string
  source: string
  path: string
  desc?: string
  vars?: Record<string, TemplateVar>
  error?: string
}

export interface TemplatesResp {
  templates: TemplateInfo[]
}

// 模板详情 + 服务端渲染预览（GET /v1/projects/{key}/templates/{name}?var=k=v）。
// 渲染在服务端做：只有它能展开 {{include: …}}、并按将要执行的那个项目解析 {{head}}，
// 所以这里的 prompt 就是提交时真正会发出去的正文。缺必填变量在 missing 里如实列出。
export interface TemplateRender {
  prompt: string
  missing?: string[]
  warnings?: string[]
}

export interface TemplatePreview extends TemplateInfo {
  body?: string
  render: TemplateRender
}

// 提交结果：Job 快照 + async 标记（202 命中服务端等待上限退回异步）。
export interface SubmitJobResult {
  job: Job
  async: boolean
}

// 定时调度（AUTO-02）。GET/POST /v1/schedules，字段与 internal/httpapi/
// schedule_handler.go 的 scheduleView 对齐：enabled/catch_up 是 1/0 整型；
// next_run_at/last_run_at 为 Unix 秒（0 表示未排定/从未触发）；request 是被调度
// 的 JobRequest 快照（复用 SubmitJobReq 形状，触发时 channel 覆盖为 cron）。
export interface Schedule {
  id: string
  name: string
  type?: 'cron' | 'once'
  cron: string
  enabled: number
  catch_up: number
  next_run_at: number
  last_run_at: number
  last_job_id: string
  project_key: string
  request: SubmitJobReq
  // params：参数声明（设计 2026-10-22 §D1）；未声明时后端不下发。
  params?: ScheduleParam[]
  // 运行健康（设计 2026-11-12 §1）：overlap=skip 时上一轮未结束就跳过本轮；
  // max_runs 到 N 次定时触发后自动停用（0=不限）；max_failures 连续失败 N 次自动暂停
  // （0=不暂停）。run_count / consecutive_failures 只统计定时触发（channel=cron）。
  overlap?: 'skip' | 'allow'
  max_runs?: number
  run_count?: number
  max_failures?: number
  consecutive_failures?: number
  // paused_reason：failures / max_runs = gofer 自己停的；空 = 人工停用或从未暂停。
  paused_reason?: '' | 'failures' | 'max_runs'
  // 回执（设计 2026-12-04 §R3）：missing_receipt_alert 连续几轮没有任何 submit_result 才提醒
  // （0=关，旧行读 3）；missing_receipts 当前连续未报轮数；receipt_alert_at 是提醒卡的
  // 时间戳（0 / 缺省 = 没有开着的卡）。
  missing_receipt_alert?: number
  missing_receipts?: number
  receipt_alert_at?: number
  // 前置检查（设计 2026-11-12 §2）：到点先在 server 本机跑一遍，再决定提交还是跳过。
  precheck?: SchedulePrecheck
  // 跨轮上下文（设计 2026-11-12 §3）：on = 每轮告诉 job 这是第几轮、上一轮怎么结束的。
  context?: 'on' | 'off'
  // 送达口径（设计 2026-12-04 §R2）：目标 seat 上一次投递的统一状态；缺省 = 任务型定时任务
  // 或还没投递过。原本的 last_result（delivered / restarted:<id> / offline / failed:<reason>）
  // 服务端只读不改正，自己在前端读它时要先做映射。
  target?: string
  last_result?: string
  delivery_state?: DeliveryState
}

// 定时任务的前置检查：不经 shell 的 argv + 超时 + 输出无变化时跳过。
export interface SchedulePrecheck {
  argv: string[]
  timeout_sec?: number
  skip_unchanged?: boolean
}

// 定时任务的一个参数声明：值以环境变量传给 job（string|int|bool|choice）。
export interface ScheduleParam {
  name: string
  type?: 'string' | 'int' | 'bool' | 'choice'
  default?: string
  desc?: string
  choices?: string[]
}

export interface SchedulesResp {
  schedules: Schedule[]
}

// POST /v1/schedules 载荷。enabled/catch_up 省略时后端默认 true（1）。
// request.caller_id 由服务端覆盖，前端不发。
export interface CreateScheduleReq {
  name: string
  type?: 'cron' | 'once'
  cron: string
  delay_sec?: number
  run_at?: number
  request: SubmitJobReq
  enabled?: boolean
  catch_up?: boolean
  params?: ScheduleParam[]
  // 运行健康（设计 2026-11-12 §1）：省略时后端取新调度的默认值
  // （overlap=skip、max_failures=3、max_runs=0）。
  overlap?: 'skip' | 'allow'
  max_runs?: number
  max_failures?: number
  // 回执（§R3）：连续几轮没有回执就提醒；省略 = 后端默认 3，0 = 关。
  missing_receipt_alert?: number
  // 前置检查（§2）：设置需权限 schedule.precheck；非本机 runner 会被拒（400）。
  precheck?: SchedulePrecheck
  // 跨轮上下文（§3）：省略 = on。
  context?: 'on' | 'off'
}

// POST /v1/schedules/cron-preview 的响应：表达式接下来几次的运行时间（unix 秒）。
export interface CronPreviewResp {
  cron: string
  next_runs: number[]
}

// PATCH /v1/schedules/{id}（设计 2026-10-22 §D4）：只能改调度自身的设置，命令 /
// agent / runner / project 在服务端直接被拒（要换就删掉重建）。
// 设计 2026-11-12 §1/§2/§3 另加运行健康、前置检查与跨轮上下文；precheck 传 null 表示清除
// （清除不需要 schedule.precheck 权限）。
export interface PatchScheduleReq {
  cron?: string
  at?: number
  title?: string
  params?: ScheduleParam[]
  enabled?: boolean
  timeout_sec?: number
  overlap?: 'skip' | 'allow'
  max_runs?: number
  max_failures?: number
  missing_receipt_alert?: number
  precheck?: SchedulePrecheck | null
  context?: 'on' | 'off'
}

// 工作流（job 链）。状态取值是 JobStatus 的子集（running/done/failed/cancelled），
// 复用 StatusPill 渲染。与 internal/httpapi/workflow_handler.go 的
// workflowSummary（列表/提交/取消，仅头部）/ workflowDetail（详情，头部+steps）对齐。
export type WorkflowStatus = 'running' | 'done' | 'failed' | 'cancelled'

// 工作流中的一步：1-based 序号 + 步骤名 + 对应 step-job 的 id/status。
// 尚未起的步骤无 job 行（链严格串行），故未到的步骤不在列表中。
// attempt/fan_index 是 v2 维度（P1 重试 / P2 并行）：一个 step 可有多行——
// 重试每 attempt 一行、fan-out 每 fan 一行；v1 单 job 步均为 0/省略。
export interface WorkflowStep {
  step_index: number
  // 后端 omitempty：1-based 重试 attempt（v1 单跑为 0/省略）
  attempt?: number
  // 后端 omitempty：1-based fan-out 并行序号（非 fan 为 0/省略）
  fan_index?: number
  // 后端 omitempty：该路 fan 在模板里声明的 name（linux-race / web …），未命名 fan 为空
  fan_name?: string
  // 后端 omitempty：步骤名（来自 spec name / 原始请求 title）
  name?: string
  // 后端 omitempty：该步 step-job id（未起为空；workflow 型步无 job）
  job_id?: string
  // 后端 omitempty：该 step-job 当前状态（workflow 型步取子工作流状态）
  status?: JobStatus
  // 后端 omitempty：步类型，"workflow" 表示子工作流嵌套步（P3 UI 修复）
  type?: string
  // 后端 omitempty：workflow 型步的子工作流 id（链入子 wf 详情）
  child_workflow_id?: string
  // Z4：fan 行的 worktree 分支 / diff 摘要（后端 omitempty）
  worktree_branch?: string
  diff_summary?: string
  // Z4：join=pick 的扇出步为 'pick'；picked=人已选中的那一路
  join?: string
  picked?: boolean
  // 结果视图（design 2026-10-21 §一·6）：这一行在哪台 runner 上跑、退出码、耗时与失败摘录。
  // exit_code 用指针语义（后端 omitempty）：没起的步没有，成功的是 0。
  runner?: string
  exit_code?: number
  duration_sec?: number
  // 该 job 日志尾部的失败行（最多 20 行），内置步骤取它的错误信息。
  failure_excerpt?: string
  // 该行实际执行目录（ref: 步是提交时刻的临时检出目录）与它在 spec 里要检出的 ref；
  // started_at / finished_at 是 unix 秒，未起 / 未结束为空。
  cwd?: string
  ref?: string
  started_at?: number
  finished_at?: number
}

// 工作流生命周期事件（P1 workflow_events）：seq 游标 + 类型 + 可选 detail_json + 时间。
// 类型如 workflow.submitted / step.started / step.fanout / step.retry / step.skipped /
// subworkflow.started / workflow.terminal / workflow.cancelled。
export interface WorkflowEvent {
  seq: number
  workflow_id: string
  type: string
  // 后端 omitempty：detail_json 原文（已是 JSON 字符串）
  detail?: string
  // Unix 秒
  at: number
}

export interface WorkflowEventsResp {
  events: WorkflowEvent[]
}

// 工作流头部 + 步骤链。列表/提交/取消仅返回头部（steps 省略）；详情内联 steps。
export interface Workflow {
  id: string
  // 后端 omitempty
  title?: string
  status: WorkflowStatus
  // 1-based 当前活跃步
  current_step: number
  total_steps: number
  // 后端 omitempty
  caller_id?: string
  // 后端 omitempty：status=failed 时的失败原因
  error?: string
  // Unix 秒
  created_at: number
  updated_at: number
  // 仅详情（getWorkflow）内联；列表为空
  steps?: WorkflowStep[]
  // 由 rerun 产生时是原 workflow id（后端 omitempty）
  rerun_of?: string
  // 来自哪个模板（直接提交 spec 的没有；rerun 继承原件）与该模板当时的来源层
  template?: string
  template_source?: 'builtin' | 'global' | 'project' | string
}

export interface WorkflowsResp {
  workflows: Workflow[]
  // 与同一过滤条件匹配的总条数（服务端分页：limit / offset 切页，total 供页脚算页数）。
  total?: number
}

// plan 编排（plan-orchestration，design §5/§10）。归组容器：把陆续产生的独立 job
// 归到一个计划 + 跟进 todo。与 workflow（静态串行引擎）正交。字段严格对齐
// internal/httpapi/plan_handler.go 的 planView/todoView/planDetail 及 jobstore.PlanCounts。
// PLAN-03 增 blocked：链上某条 job 失败把 plan 停在某个 todo 上（非终态——人重派/跳过
// 该条目或 plan resume 后回 open 并继续推进）。
export type PlanStatus = 'open' | 'done' | 'archived' | 'blocked'

// plan 下 jobs 的实时状态聚合（查询期算，detail 恒有；list 经 T10 内联）。
export interface PlanCounts {
  total: number
  queued: number
  running: number
  done: number
  failed: number
}
// A plan's todos by lifecycle status (server roll-up).
export interface PlanTodoCounts {
  total: number
  pending: number
  doing: number
  done: number
  skipped: number
}

// A plan's single progress figure: todos when it has any (done + skipped count as
// complete), else its jobs; basis 'none' + percent null = nothing to measure.
// Absent (undefined) on older servers — treat that as "not supported", not as 0.
export interface PlanCompletion {
  basis: 'todos' | 'jobs' | 'none'
  done: number
  total: number
  percent: number | null
}

// plan 待办项（P3）。job_id 为空=纯待办；非空=绑某次 job 执行（元数据，done 纯手动）。
// todo 生命周期状态（Part C §C2）：doing 自动记 started_at，done/skipped 记 done_at。
// PLAN-02 P2 增 ready：pending=backlog 不触发，ready=可派发（它一有 assignee 且没有活跃
// job，服务端就立即派发并转 doing），故顺序是 pending → ready → doing → done|skipped。
// revision 是打回（reject-todo）后的终态：原项留着 job 与备注，由新项在原位置接替。
export type TodoStatus = 'pending' | 'ready' | 'doing' | 'done' | 'skipped' | 'revision'

export interface Todo {
  todo_id: string
  plan_id: string
  // 后端 omitempty
  job_id?: string
  title: string
  done: boolean
  status: TodoStatus
  // 挂接在该 todo 上的 job（SUP-01 C，服务端最多 10 条，新→旧）：plan 详情在待办行下
  // 显示数量与最近一次 job 的链接。老服务端不发时为 undefined。
  jobs?: TodoJob[]
  // Unix 秒；后端 omitempty（未开始/未完结为缺省）
  started_at?: number
  done_at?: number
  note?: string
  // 后端 omitempty
  sort?: number
  // PLAN-02 P2 派发字段（后端 omitempty）：assignee=跑这个条目的 agent key（空=没人认领，
  // 故它即使 ready 也不派发）；project=覆盖 plan 自己的 project；template/vars=任务书与
  // 变量；verify=agent 结束后在同一 cwd/env 跑的验收 argv；review=要不要人验收；
  // runner/cwd/timeout_sec=这次执行的开关；dispatch_error=最近一次派发没起 job 的原因
  // （成功后服务端清空）。
  assignee?: string
  project?: string
  template?: string
  vars?: Record<string, string>
  verify?: string[]
  review?: boolean
  runner?: string
  cwd?: string
  timeout_sec?: number
  dispatch_error?: string
  // PLAN-03 链字段：after=本条目等待的同 plan todo id（空=根节点，链不会自动启动它）；
  // auto=false 表示链不许自动推进它（服务端 json 无 omitempty，恒发；老服务端不发时按
  // 服务端默认 auto=1 处理，故判「手动」要用 === false）；cmd=exec 条目的 argv。
  after?: string[]
  auto?: boolean
  cmd?: string[]
  // gofer-3nxa.4：验收标准（派发时带进 job 的 prompt 与验收面板）。
  acceptance?: string
  // gofer-3nxa.3：声明的改动范围（相对仓库根的路径 glob）。
  scope?: string[]
  // gofer-rnp3「接着上一项的会话做」（后端 omitempty）：continue_from=本项续接的前序
  // todo id（派发时接续条件全满足就在前序的 agent 会话里继续，否则退回新会话）；
  // continue_note=最近一次派发没有续接的原因（真续接成功时为缺省）；continued_by=已经
  // 接走本项会话的后继 todo id（续接位占用，卡片据此显示「已被 … 接续」）。
  continue_from?: string
  continued_by?: string
  continue_note?: string
  // 打回改派（reject-todo）：本项接替的那个被退回的 todo id 与理由；普通条目没有。
  revises?: string
  revise_reason?: string
  // 只读参考目录：创建或编辑待办时提交的目录列表。
  read_dirs?: string[]
  // Unix 秒
  created_at: number
  updated_at: number
}

// PATCH /v1/todos/{id} 的 body（PLAN-02 P2，派发字段与后端 jobstore.TodoPatch 同一约定）：
// 缺省的键 = 保持原值，显式空值 = 清空（assignee '' 解除指派、verify [] 去掉验收步骤）。
// status/note 是同一个 body 的既有字段——服务端在 body 带 status=ready 或 assignee 时
// 顺手跑一次派发判定，故「置 ready」和「指派」都经这里。
export interface TodoPatch {
  status?: TodoStatus
  note?: string
  assignee?: string
  project?: string
  template?: string
  vars?: Record<string, string>
  verify?: string[]
  review?: boolean
  runner?: string
  cwd?: string
  timeout_sec?: number
  // 显式空数组清除已配置的只读参考目录。
  read_dirs?: string[]
  // PLAN-03 链字段（与后端 jobstore.TodoPatch 同名）：after 显式空数组=清空依赖，
  // auto 是自动推进开关，cmd 是 exec 条目的 argv。
  after?: string[]
  auto?: boolean
  cmd?: string[]
  // gofer-rnp3：本项续接的前序 todo id；显式空串 = 清除（键缺省 = 保持原值，故清除必须
  // 显式发 ''）。设置时服务端把前序自动加进 after；非法引用 400（error
  // `invalid continue_from`，detail 是原因）。
  continue_from?: string
}

// 打回一项时替换它的新条目（POST /v1/todos/{id}/reject 的 replaces 元素）。
// title 必填；assignee / model 留空 = 沿用被退回那一项。
export interface TodoSpec {
  title: string
  assignee?: string
  model?: string
}

// 打回的应答：新条目按链序排列，successors 是改等链尾的后继，cancelled_job 是因原项在跑
// 而被取消的 job。
export interface RejectTodoResult {
  plan_id: string
  todo_id: string
  new_ids: string[]
  successors?: string[]
  cancelled_job?: string
}

// 挂在某个 todo 上的一次 job 执行（SUP-01 C）。
export interface TodoJob {
  id: string
  // 服务端投影的是 job 状态本身（queued/running/…/needs_review），故用 JobStatus：
  // 看板按它着色、判「有没有活跃 job」。
  status: JobStatus
  // 后端 omitempty
  agent?: string
  started_at?: number
  ended_at?: number
  duration_sec?: number
  // 该 job 的交付结果投影（JobDelivery 的 state / pr_url）；没有交付记录时后端省略。
  delivery_state?: string
  pr_url?: string
}

// plan 头部（list/create/attach 返回）。counts 在 detail 恒有、list 经 T10 内联（故 optional）。
export interface Plan {
  plan_id: string
  // 后端 omitempty
  title?: string
  description?: string
  status: PlanStatus
  owner?: string
  progress?: number
  // PLAN-02 P2：该 plan 的待办派发进哪个 project（待办可用自己的 project 覆盖）；空 =
  // 未指定，此时派发要求待办自带一个。
  project?: string
  // PLAN-06：plan 绑定的主 agent 会话 id（omitempty；空 = 未绑定）。
  supervisor_session_id?: string
  // PLAN-03：paused 挂起链的自动推进（已在跑的 job 不取消）；blocked_todo 是链失败停在
  // 哪个条目上（此时 status=blocked，二者由服务端保持同步）。两者 omitempty。
  paused?: boolean
  blocked_todo?: string
  // 观察期（`plan pause --until/--reason`）：挂起的原因与再看的日子（Unix 秒）。两者 omitempty，
  // 只有 reason / until 的挂起才是「观察中」；resume / run 由服务端清掉。判定与文案在
  // utils/planWatch.ts。
  paused_reason?: string
  paused_until?: number
  // LEAD-02 C2：本 plan 自己的 leader 回合开关（'off' 是缺省，恒发）。它只管"这个 plan 要不要
  // leader"，轮次真会不会跑还要看服务端总开关 leader.enabled（见 leader_round.active）。
  leader?: 'on' | 'off'
  // gofer-3db4：plan 级结束通知开关（详情恒发；缺省视为 off）。
  notify?: 'on' | 'off'
  // gofer-3db4：plan 级完成时机；缺省按 job 处理（旧 server / 旧数据兼容）。
  complete_on?: 'job' | 'merge'
  tags?: string[]
  // LEAD-02 C2：PATCH /v1/plans/{id} 的附带提示（omitempty）。例如"开启 leader 时还有在跑的
  // 成员 job，它们结束时才会唤醒 leader"——是提醒不是错误，前端就地展示即可。
  warnings?: string[]
  // Unix 秒
  created_at: number
  updated_at: number
  // list（T10 后）与 detail 均带；老 list 响应缺省时为 undefined，渲染做兜底
  counts?: PlanCounts
  todo_counts?: PlanTodoCounts
  completion?: PlanCompletion
  // 等待验收的 job 数（gofer-rj5e）：进度条的「待验收」段与卡点列读它。
  // 老服务端没有这两个字段 = undefined，渲染做兜底（不是 0）。
  needs_review?: number
  // 失败 job 数（含 timeout / cancelled），等于 counts.failed。
  failed_jobs?: number
  // 推进引擎等级（设计 2026-11-16 §1，R12）：只有 GET /v1/plans 列表带，启用时是 'record'
  // （本版唯一等级），未启用时服务端省略这个字段。列表行据此显示「只记录」徽标。
  driver?: string
  // 所属流程（设计 2026-12-01 §2.2）：关联了这个计划的工作项及其流程，没有关联时省略。
  // 列表行只用来显示当前步的小标记，详情页头用 steps 画只读流程条。
  work_item?: PlanWorkItem
}

// plan 的 leader 回合状态（MCP-05 阶段 B）：round=已用轮次（起过一个 leader job 才算），
// max_rounds=配置上限，last_job_id=最近一次 leader job（可点进它的详情）。
// active=服务端总开关 leader.enabled 是否打开 —— 关着时即使本 plan 的 leader 是
// 'on' 也不会真的起回合，详情页据此提示"开了但不会跑"。
export interface PlanLeader {
  round: number
  max_rounds: number
  last_job_id?: string
  active: boolean
}

// plan 详情（GET /v1/plans/{id}）：头部 + counts + 其下 jobs + todos + decisions。
export interface PlanDetail extends Plan {
  counts: PlanCounts
  jobs: Job[]
  todos: Todo[]
  // leader 回合（LEAD-02 C2）：只在本 plan 自己的 leader === 'on' 时发；'off' 时不发，
  // 所以 undefined = 这个 plan 没开 leader（或老服务端）。
  leader_round?: PlanLeader
  // 决策通道（T4）：该 plan 下的全部 decision（含 OPEN/ANSWERED/EXPIRED）
  decisions?: Decision[]
  // PLAN-02 P2：该 plan 的用量汇总。新服务端恒发；老服务端不发时为 undefined。
  usage?: PlanUsage
  handoff?: PlanHandoff
}

export interface PlanHandoff {
  plan_id: string
  version: number
  body: string
  by: string
  at: number
}

// plan 级用量汇总（PLAN-02 P2）：jobs 计每一个挂接的 job（没报用量的也算跑了），
// token/成本只累加报了数字的那些 —— 所以 jobs>0 而总量为 0 是"跑过但没采集到"，
// 不是"没跑过"。by_agent 按 agent key 给同一套数字。
export interface PlanUsage {
  jobs: number
  total_tokens: number
  // gofer-rnp3：挂接 job 的缓存 token 合计（读 / 写），合计里已含它们；老服务端不发时为
  // undefined（按「没采集到」渲染，不要当 0 显示一行）。
  cache_read_tokens?: number
  cache_write_tokens?: number
  cost_usd: number
  by_agent: Record<string, PlanUsageAgent>
  // 绑定的主 Agent 会话（supervisor_session_id）在绑定后、plan 未结（open / blocked）期间上报的
  // 用量：主会话 / 子 agent / 按模型。没有归属用量时服务端不发。
  session?: SessionUsage & { sessions: number }
  // jobs + 会话的合计（新服务端恒发）。
  overall?: { total_tokens: number; cost_usd: number; estimated_cost_usd?: number }
}

// 一个 agent 在 plan 里的用量（PLAN-02 P2）。
export interface PlanUsageAgent {
  jobs: number
  total_tokens: number
  input_tokens: number
  output_tokens: number
  // gofer-rnp3：这个 agent 名下的缓存 token（读 / 写）。
  cache_read_tokens?: number
  cache_write_tokens?: number
  cost_usd: number
}

export interface PlansResp {
  plans: Plan[]
  // F-d 分页/过滤：total 是同条件下的总条数（不是本页条数），limit/offset 是服务端实际
  // 用的那一页（缺省 20、上限 100；请求超限时这里是裁剪后的值）。
  total: number
  limit: number
  offset: number
}

export interface TrackerRepo {
  tracker_id: string
  project_key: string
  rel_path: string
  prefix: string
  last_sync_at: number
  sync_summary: string
  // 最近一次推送该仓库的 job 的 runner（TRK-05）；空 = 未知，server 回落到项目默认 runner
  source_runner?: string
}

// 某台机器最近一次同步某个 tracker（含全局记忆 tracker `global`）的记录。
export interface TrackerSyncClient {
  tracker_id: string
  // 客户端主机名；旧客户端没报时为 "unknown"
  client_host: string
  // 已认证调用方 id（job 凭据时是 job id）
  caller: string
  last_sync_at: number
  summary: string
}

export interface TrackerMemory {
  id: string
  body: TrackerMemoryBody
  rev: number
  updated_at: string
  deleted?: boolean
  deleted_at?: string
  deleted_by?: string
}

export interface TrackerIssue {
  id: string
  body: TrackerIssueBody
  rev: number
  updated_at: string
}
export interface TrackerIssueBody {
  id?: string
  title?: string
  type?: string
  status?: string
  priority?: number
  description?: string
  tags?: string[]
  parent?: string
  deps?: Array<{ id: string; type: string }>
  notes?: Array<{ at: string; by: string; text: string }>
  comments?: Array<{ at: string; by: string; text: string }>
  updated_at?: string
}
export interface TrackerMemoryBody {
  key?: string
  content?: string
  tags?: string[]
  updated_at?: string
  by?: string
  // P1 MemoryMeta（全部可选）
  kind?: 'rule' | 'note' | 'handoff' | string
  summary?: string
  when?: { keywords?: string[]; paths?: string[]; commands?: string[] }
  expires_at?: string
  source?: string
  created_at?: string
  // 原始时间未知：created_at 是导入时间（如从 bd 迁移的记忆，源里没有时间），
  // 显示成「导入于 <time>」而不是创建时间。
  created_unknown?: boolean
  doctor_ignore?: string[]
  // 代理上报的「这条已不成立」（标记失效），最新在前。
  flags?: Array<{ at: string; by?: string; job?: string; reason: string }>
}
// 服务端 doctor 发现（P4；server 没有仓库检出，不含 path-missing / commit-missing）
export interface MemoryDoctorFinding {
  slug: string
  detail?: string
}
export interface ScopedMemory {
  scope: 'global' | 'project'
  scope_key?: string
  key: string
  content: string
  tags?: string[]
  kind?: string
  title?: string
  summary?: string
  source?: string
  created_unknown?: boolean
  expires_at?: string
  flags?: Array<{ at: string; by?: string; job?: string; reason: string }>
  updated_at: string
  updated_by?: string
  deleted?: boolean
}
// 反向链接（GET /v1/refs）：谁引用了某个对象。source_kind 目前有 job / plan / todo / comment / mail。
export interface RefItem {
  source_kind: string
  source_id: string
  kind: string
  id: string
  field: string
  created_at: number
  source_title?: string
}

export interface RefsResp {
  refs: RefItem[]
}

export interface TrackerIssueView { parent?: string; deps?: Array<{ id: string; type: string }>; id: string; title: string; type: string; status: string; priority: number; description?: string; design?: string; tags?: string[]; created_at?: string; created_by?: string; updated_at?: string; comments?: Array<{ at:string; by:string; text:string }>; notes?: Array<{ at:string; by:string; text:string }> }

export interface TrackerBatchSet { status?: string; close_reason?: string; add_tags?: string[] }
export interface TrackerBatchResp { results: Array<{ id: string; ok: boolean; error?: string }>; ok: number; failed: number }
export interface TrackerIssuesResp { issues: TrackerIssue[] }

export interface WorkflowRetryPolicy {
  max_attempts: number
  backoff_sec?: number[]
  on_exit_codes?: number[]
}

// POST /v1/workflows body. 字段名严格对齐 internal/job/workflow/types.go
// Spec / StepSpec 的 json tag；CLI-only file 字段是 json:"-"，Web 不发送。
export interface WorkflowSpec {
  title?: string
  steps: WorkflowStepSpec[]
  // 模板声明的入参（模板详情 / render 返回里有）
  vars?: Record<string, WorkflowTemplateVar>
}

// 模板变量声明（internal/template.Var）。
export interface WorkflowTemplateVar {
  default?: string
  required?: boolean
  desc?: string
}

// GET /v1/workflow-templates 的一项：来源 builtin / global / project。
export interface WorkflowTemplateInfo {
  name: string
  desc?: string
  source?: 'builtin' | 'global' | 'project' | string
  spec: WorkflowSpec
  // 按这个名字提交过的执行次数（调用方可见的范围内；没有为 0）
  runs?: number
  // 最近一次执行；没有执行过时省略。ended_at 在仍运行时省略（Unix 秒）
  last_run?: WorkflowTemplateLastRun
}

export interface WorkflowTemplateLastRun {
  id: string
  status: WorkflowStatus
  started_at: number
  ended_at?: number
}

export interface WorkflowTemplatesResp {
  templates: WorkflowTemplateInfo[]
}

// GET /v1/workflow-templates/{name}/source：模板自己的文本（仍带 ${vars.x}）与来源。
// shadows 是这一份盖住的来源（项目文件盖住全局与内置，全局文件盖住内置）。
export interface WorkflowTemplateSource {
  name: string
  source: 'builtin' | 'global' | 'project' | string
  path?: string
  content: string
  shadows?: string[]
}

// PUT / DELETE /v1/workflow-templates/{name} 与 POST /v1/workflows/{id}/save-as-template
// 的返回（internal/job/workflow.TemplateWriteResult）。
export interface WorkflowTemplateWriteResult {
  name: string
  scope: string
  path?: string
  content_length?: number
  // 项目模板：写进工作区的未提交改动，需要自己提交
  uncommitted?: boolean
  commit_command?: string
  // 保存的是内置同名模板（覆盖内置）
  overrides_builtin?: boolean
  // 删除后这个名字回落到哪个来源（global / builtin；都没了则省略）
  falls_back_to?: string
}

// POST /v1/workflows/{id}/rerun：failed 只保留失败的步骤 / 路，from 从该步起。
export interface WorkflowRerunReq {
  mode: 'failed' | 'from'
  step?: string
}

// POST /v1/workflows/{id}/save-as-template
export interface WorkflowSaveAsTemplateReq {
  name: string
  scope: 'global' | 'project'
  project?: string
}

// GET /v1/jobs/{id}/worktree 与 POST .../worktree/merge 的返回（internal/job.WorktreeStatus + MergeResult）。
export interface WorktreeStatus {
  job_id: string
  project?: string
  path?: string
  branch?: string
  base_sha?: string
  head_sha?: string
  commits_ahead: number
  dirty: boolean
  merged: boolean
  exists: boolean
  // 设计 2026-11-12 §6：state=gone 表示登记的目录还在本机，但已不是该 job 分支的
  // checkout（残留目录 / git 把它解析到别的仓库）——此时 exists 为 false、不再探活。
  state?: 'gone'
  // 删除完成但目录残留在磁盘上的说明（Windows 上仍被进程占用等）。
  warnings?: string[]
  // 仅 merge 返回：被 cleanup_others 清理掉的兄弟 fan job
  cleaned?: string[]
}

export interface MergeWorktreeReq {
  squash?: boolean
  cleanup_others?: boolean
}

export interface WorkflowStepSpec {
  name?: string
  project_key: string
  agent: string
  runner: string
  agents?: string[]
  worktree?: boolean
  read_only?: boolean
  prompt?: string
  cmd?: string[]
  // run/shell 是 cmd 的 GitHub Actions 风格脚本写法（提交时后端转成 cmd）。
  run?: string
  shell?: 'bash' | 'sh' | 'pwsh' | 'python' | string
  // if: always 让步骤在前面失败后仍执行（结论仍为失败）。
  if?: 'always' | string
  cwd?: string
  timeout_sec?: number
  tags?: string[]
  on_failure?: 'fail' | 'continue' | 'retry' | string
  retry?: WorkflowRetryPolicy
  fan_out?: number
  join?: 'all' | 'any' | 'quorum' | string
  type?: 'job' | 'workflow' | string
  sub_workflow?: WorkflowSpec
}

// SSE 事件（解析后）
// log-rotated：后端日志文件发生轮转（offset 重置），前端需清空该 stream 已缓冲文本后续读。
export type SSEEventType =
  | 'status'
  | 'log'
  | 'log-rotated'
  | 'interaction'
  | 'event'
  | 'acp'
  | 'end'

export interface SSELogData {
  stream: LogStream
  seq: number
  text: string
  // 本帧文本之后在日志文件中的绝对字节偏移（重连续传用）。
  off?: number
}

// log-rotated 事件载荷：哪个 stream 轮转了（前端据此清空该 stream 缓冲）。
export interface SSELogRotatedData {
  stream: LogStream
  seq: number
}

export interface SSEInteractionData {
  action: 'open' | 'answered' | 'cancelled'
  interaction: Interaction
}

// event 帧载荷（E13）：与 JobEvent 同形（seq/type/detail/at）。
export type SSEJobEventData = JobEvent

export interface SSEEvent {
  type: SSEEventType
  // status -> Job; log -> SSELogData; interaction -> SSEInteractionData;
  // event -> SSEJobEventData; end -> {}
  data: unknown
}

// GET /v1/jobs/{id}/request 的脱敏结果（rebuild 预填仅用于「显示」——env 值恒为占位、
// request_id/caller_id/session_id 已清）。字段对齐脱敏后的 job.JobRequest。
export interface RedactedRequest {
  project_key: string
  agent: string
  runner: string
  prompt?: string
  system_prompt?: string
  cmd?: string[]
  agent_args?: string[]
  model?: string
  budget?: JobBudget
  cwd?: string
  // gofer-jkd2：源 job 的目录锁声明 / 等锁时长 / worktree（rebuild 表单预填，未改不回传）。
  lock_paths?: string[]
  lock_wait_sec?: number
  worktree?: boolean
  timeout_sec?: number
  title?: string
  tags?: string[]
  env?: Record<string, string> // 值恒为 ***REDACTED*** 占位（明文不出服务端）
  env_files?: string[]
  plan_id?: string
  interactive?: boolean
  read_only?: boolean
  cols?: number
  rows?: number
  worker_id?: string
  worker_labels?: string[]
}

// POST /v1/jobs/{id}/rebuild 提交体：只发用户改动过的字段（未改字段服务端继承源真值）。
// env_set 新增/改值（值不出现在 GET，只在此处提交新值）；env_unset 删除 key。
export interface RebuildRequest {
  project_key?: string
  agent?: string
  runner?: string
  prompt?: string
  system_prompt?: string
  cmd?: string[]
  agent_args?: string[]
  model?: string
  budget?: JobBudget
  cwd?: string
  // gofer-jkd2：锁覆盖（lock_paths: [] = 清掉继承的锁声明 → 锁整个 cwd）/ 等锁时长 /
  // worktree 开关；不传则继承源 job 的 request。
  lock_paths?: string[]
  lock_wait_sec?: number
  worktree?: boolean
  title?: string
  tags?: string[]
  timeout_sec?: number
  interactive?: boolean
  read_only?: boolean
  cols?: number
  rows?: number
  worker_id?: string
  worker_labels?: string[]
  plan_id?: string
  channel?: string
  env_set?: Record<string, string>
  env_unset?: string[]
}

export type RebuildBody = RebuildRequest

// ---------------------------------------------------------------- 强制规则（JOB-06①）

// Rule 是库里的强制规则索引（internal/rule.Rule）：正文在磁盘上
// （<config-dir>/rules/<name>.md），列表/绑定反查/「哪一版被注入」都读这一行。
export interface Rule {
  name: string
  description?: string
  // 文件原文字节数（含 frontmatter）。
  size?: number
  // 文件原文（含 frontmatter）的 sha256；job 行记的就是它。
  sha256?: string
  // Unix 秒（后端 omitempty）。
  updated_at?: number
  updated_by?: string
}

// GET /v1/rules。rules 恒为数组（空库是 []，不是 null）。
export interface RulesResp {
  rules: Rule[]
}

// GET /v1/rules/{name}：索引行 + 规则原文（frontmatter 一起，与 CLI `rule show` 一致）。
export interface RuleDetail extends Rule {
  content: string
}

// job 记录的一条规则（job.RuleRef）：名字 + 注入正文（含 frontmatter）的 sha256。
export interface JobRuleRef {
  name: string
  sha256?: string
}

// ---------------------------------------------------------------- 技能库（JOB-10）

// SkillFile 是技能目录里的一个文件（path 相对技能目录、slash 分隔）。sha256/size 来自
// 导入时算出的索引，`skill update` 的 diff 就是靠它比对，不必回传字节。
export interface SkillFile {
  path: string
  sha256: string
  // 后端 omitempty：0 字节文件不发。
  size?: number
}

// Skill 是库里的一个技能（internal/skill.Skill）。字节在磁盘上（<config-dir>/skills/<name>/），
// 这里是索引：列目录、比变更都不必走文件树。
export interface Skill {
  name: string
  description?: string
  // dir|zip|url|git —— 这份技能当初从哪来。
  source?: string
  // Update 原样重取用的 spec（URL + commit/etag）。URL 型（http/git）才有。
  source_ref?: string
  // 文件清单的 sha256，随内容变化。
  version?: string
  files?: SkillFile[]
  size?: number
  // Unix 秒（后端 omitempty）。
  updated_at?: number
  updated_by?: string
}

// GET /v1/skills/{name}：Skill + SKILL.md 正文（详情页的 mono 块）。
export interface SkillDetail extends Skill {
  content: string
}

// Change 是一次 `update` 对技能做了什么（internal/skill.Change），各列表按 path 排序。
export interface SkillChange {
  name: string
  added?: string[]
  changed?: string[]
  removed?: string[]
}

// GET /v1/skills。skills 恒为数组（空库是 []，不是 null）。
export interface SkillsResp {
  skills: Skill[]
}

// POST /v1/skills/import（multipart 的 `file` 或 JSON 的 {"source":"…"}）。
export interface SkillImportResp {
  skill: Skill
  // replaced=true：同名技能已存在，这次导入覆盖了它。
  replaced: boolean
}

// POST /v1/skills/{name}/update。
export interface SkillUpdateResp {
  skill: Skill
  change: SkillChange
}

// --- 评论（MCP-05 阶段 A） ------------------------------------------------------
// 评论可挂在 job / plan / todo 上；user 作者的评论里的 @agent/@role 会派活，
// agent/system 作者的评论只记录（阶段 A）。
export type CommentScope = 'job' | 'plan' | 'todo'
export type CommentAuthorKind = 'user' | 'agent' | 'system'

// CommentDispatch 是一条提及派出去的 job（POST 响应里带全量；GET 只有回链）。
export interface CommentDispatch {
  mention: string
  // kind: agent（提及的是 agent）| role（提及的是 role，agent 由提交时解析）。
  kind: string
  job_id: string
}

export interface Comment {
  id: string
  scope: CommentScope
  scope_id: string
  author: string
  author_kind: CommentAuthorKind
  body: string
  // mentions 是已解析的 @名字列表（服务端解析，前端直接高亮，不重复解析正文）。
  mentions: string[]
  created_at: number
  // triggered_job_id 是这条评论派出去的第一个 job（""/缺省 = 没派）。
  triggered_job_id?: string
  // dispatched 只在 POST 响应里有：一次提及多个 agent 时的全部结果。
  dispatched?: CommentDispatch[]
}

// GET …/comments。comments 恒为数组（空线程是 []，不是 null）。
export interface CommentsResp {
  comments: Comment[]
}

// ---------------------------------------------------------------- 隧道（TUN-03）
// /settings/tunnels 用。字段与 internal/httpapi/tunnel_forwarder_handler.go /
// tunnel_preset_handler.go 的 wire 结构对齐（两个 handler 里的 json tag 是唯一真源）。

// 一条转发规则：本地监听 network/bind:local_port，转发到 worker 侧的 target。
export interface TunnelForwarderSpec {
  // tcp | udp
  network: string
  // 本地监听地址（spec 不写时服务端按 127.0.0.1 解析）
  bind: string
  local_port: number
  // host:port
  target: string
}

// 一个在线的 `gofer tun forward` 进程（客户端机器上跑的），外加 hub 归并到它的活跃连接。
export interface TunnelForwarder {
  id: string
  caller_id: string
  worker: string
  specs: TunnelForwarderSpec[]
  // 跑转发的那台机器（hostname）与其进程号
  host: string
  pid: number
  hosted: boolean
  hosted_name?: string
  // 转发进程登记时声明的能力；含 'stop' 才能远程停止（旧版 gofer 不发送）
  caps?: string[]
  // 已请求远程停止、等进程下一次心跳（≤30 秒）收到后退出
  stop_requested?: boolean
  stop_requested_at?: string
  // RFC3339：转发进程自己的启动时间（已运行时长以它起算）
  started_at: string
  // RFC3339：最后一次心跳（hub 时钟）——TTL 从它起算，超时即从列表消失
  last_seen_at: string
  connections: number
  bytes_up: number
  bytes_down: number
}

export interface TunnelForwardersResp {
  forwarders: TunnelForwarder[]
}

// server 上的转发预设（tunnel_presets 表）：规则是 CLI 自己的字符串拼写，一条一项。
export interface TunnelPreset {
  name: string
  worker: string
  specs: string[]
  note: string
  autostart: boolean
  // RFC3339
  updated_at: string
  updated_by: string
}

export interface TunnelPresetsResp {
  presets: TunnelPreset[]
}

// PUT /v1/tunnels/presets/{name} 的 body。specs 里的每条可以再含逗号（服务端按逗号拆开
// 再逐条校验）；force=true 才允许覆盖同名预设（缺省时服务端 409）。
export interface TunnelPresetWriteReq {
  worker: string
  specs: string[]
  note?: string
  autostart?: boolean
  force?: boolean
}

// Q1：GET /v1/jobs/{id}?include=... 的聚合响应。缺省不带任何 include 时就是普通 Job。
// 各项独立容错：失败的项在 include_errors 里写原因（pty_sessions 无权限时为 "forbidden"），
// 整体仍是 200。artifacts 只在终态 job 内联；events 默认最近 200 条（升序），truncated 时
// 更早的用 ?before=<seq> 拉。
export type JobInclude =
  | 'events'
  | 'comments'
  | 'deliveries'
  | 'retries'
  | 'wakeups'
  | 'pty_sessions'
  | 'artifacts'
  | 'session_jobs'
  | 'messages'

// JobMessage 是详情页「消息」区的一条（gofer-chd9）：发给 agent 的消息或 agent 回复摘要。
// role=user 时 text 是调用方自己的话（服务端已剥掉注入的 rules 段，剥掉的部分在 injected
// 里给 UI 折叠），role=agent 时 text 是回复摘录。at 是所属 job 的时间锚点。
export interface JobMessage {
  role: 'user' | 'agent'
  job_id?: string
  at?: number
  text: string
  truncated?: boolean
  injected?: string
  omitted?: boolean
}

export interface JobDetailResp extends Job {
  events?: JobEvent[]
  events_last_seq?: number
  events_truncated?: boolean
  comments?: Comment[]
  comments_total?: number
  deliveries?: Delivery[]
  retries?: Retry[]
  wakeups?: Wakeup[]
  pty_sessions?: PtySession[]
  artifacts?: Artifact[]
  artifacts_total?: number
  session_jobs?: Job[]
  messages?: JobMessage[]
  include_errors?: Partial<Record<JobInclude, string>>
}

// ---------------- 工作项（W1） ----------------

export type WorkStatus =
  | 'active'
  | 'needs_me'
  | 'waiting_resource'
  | 'needs_onsite'
  | 'review'
  | 'parked'
  | 'done'
  | 'dropped'
  // 收集箱：随手记下、还没整理的条目；不进看板 / 汇报 / 汇总
  | 'captured'

// status_source：谁定的状态。auto = 跟着会话自动映射；human = 人手动设的（自动映射不再覆盖）；
// report = 会话自汇报的。
export type WorkStatusSource = 'auto' | 'human' | 'report'

export interface WorkSessionBrief {
  session_id: string
  role: 'current' | 'past'
  agent?: string
  runner?: string
  project_key?: string
  cwd?: string
  title?: string
  peer_name?: string
  state?: AgentSessionState
  relay_mode?: string
  last_message?: string
  last_seen_at?: number
  // 进程已不在（offline / ended）或会话记录已不存在
  offline: boolean
  missing?: boolean
  // 'job'：关联的是 ACP 持续会话 / 终端 job（session_id 即 job id，去 /jobs/<id> 打开）
  kind?: 'job'
}

export interface WorkLink {
  // 'doc' 是关联的设计 / 计划文档（ref = 路径，role 为 design | plan）；'thread' 是外部线程（ref =
  // 线程 id，详情里单独一节显示）；'pr' 是跟着的 PR（现阶段只显示链接文本）
  kind: 'issue' | 'plan' | 'todo' | 'job' | 'thread' | 'pr' | 'doc'
  ref: string
  created_at?: number
  // 限定 doc 链接（design | plan）与 job 链接（review）；其它为空
  role?: string
  // 建这条链接时工作项进行中的流程是第几轮（0 = 当时没有进行中的流程，按第 1 轮算）：
  // 计划 / 评审 job 只属于一轮
  stage_run?: number
  // server 新建的 issue，仓库还没拉取（收集箱「转 issue」）
  pending_sync?: boolean
}

export interface WorkItem {
  id: string
  title: string
  goal: string
  status: WorkStatus
  status_source: WorkStatusSource
  blocker_kind?: string
  blocker_text?: string
  next_step?: string
  summary?: string
  project_key?: string
  workspace?: string
  priority?: number
  park_until?: number
  park_note?: string
  remind_at?: number
  reminded_at?: number
  // auto = 旧版每个会话自动生成的草稿；report = 会话首次 `gofer work report` 创建；human = 人（Web / CLI / plan 绑定）
  source: 'auto' | 'human' | 'steward' | 'report'
  // 自动生成、还没人整理的草稿
  unsorted: boolean
  // 收集箱条目的类型、完整正文与来源（仅 captured 条目有）
  kind?: 'idea' | 'issue' | 'request' | 'note'
  capture_text?: string
  capture_source_session?: string
  capture_source_job?: string
  merged_into?: string
  rev: number
  created_at: number
  updated_at: number
  updated_by?: string
  closed_at?: number
  last_activity_at: number
  // 提醒时间 / 搁置到期已过（未结束的工作项）
  due: boolean
  sessions: WorkSessionBrief[]
  session_ids: string[]
  // 所有当前会话都已离线 / 结束（工作项状态不变，只在卡片上标注）
  session_offline: boolean
  // 当前会话的 token 用量之和（N2 §A）；都没上报过则缺省
  usage?: JobUsage
  links: WorkLink[]
  // W2a：goal / blocker / next / summary 各自是谁写的、何时写的
  field_sources?: Record<string, WorkFieldSource>
  // W2a：在途 + 最近一天内结束的汇报 / 交接 / 整理请求
  requests?: WorkRequest[]
  // W2a：整理器对「人或会话写过的字段」给出的建议，等你采纳或忽略
  suggestions?: WorkSuggestion[]
  // WORK-06：最近 5 条里程碑（旧的在前）
  milestones?: WorkJournalEntry[]
  // N3：健康度与原因（ok 时原因为空）
  health?: WorkHealth
  health_reason?: string
}

// 发言者标注：human:<caller> / session:<sid>(<agent>) / steward(<agent>) / summarizer(<agent>) / job:<id> / system
export interface WorkFieldSource {
  by: string
  at: number
}

export type WorkRequestKind = 'report' | 'handoff' | 'summarize'
export type WorkRequestState = 'pending' | 'sent' | 'answered' | 'failed' | 'expired'

export interface WorkRequest {
  id: string
  work_item_id: string
  session_id?: string
  kind: WorkRequestKind
  state: WorkRequestState
  channel?: string
  text?: string
  by: string
  error?: string
  created_at: number
  sent_at?: number
  answered_at?: number
  deadline?: number
  parent_id?: string
}

export type WorkSuggestionField = 'goal' | 'blocker' | 'blocker_kind' | 'next' | 'summary' | 'status_hint'

export interface WorkSuggestion {
  field: WorkSuggestionField
  value: string
  confidence?: number
  by: string
  at: number
  state: 'pending' | 'dismissed'
  job_id?: string
}

export interface WorkSummarizerStatus {
  enabled: boolean
  agent: string
  args: string[]
  project?: string
  // 没有工作项决定时整理 job 实际落在哪：work.summarizer_project，否则 default 项目。
  effective_project?: string
  effective_dir?: string
  project_source?: 'config' | 'item' | 'default'
  available: boolean
  reason?: string
  idle_min: number
  interval_min: number
  daily_limit: number
  daily_used: number
  auto_handoff: boolean
  request_timeout_min: number
}

// work: 配置块的有效值（GET /v1/work-items/summarizer 的 settings）
export interface WorkSettings {
  summarizer_agent: string
  summarizer_args: string[]
  summarizer_project: string
  summarize_enabled: boolean
  summarize_idle_min: number
  summarize_min_interval_min: number
  // -1 = 不限
  summarize_daily_limit: number
  auto_handoff: boolean
  request_timeout_min: number
  digest_enabled: boolean
  digest_time: string
  needs_me_notify: boolean
  needs_me_throttle_min: number
}

export interface WorkSummarizerResp {
  status: WorkSummarizerStatus
  settings: WorkSettings
}

// 会话视图里的流程摘要（GET /v1/sessions/{sid} 与心跳）：工作项、当前步、第几步 / 共几步、状态。
// reason 是阻塞原因（截短到让整个对象不超过 300 字节），没有流程但项目开着流程时只带 enabled。
export interface SessionStageBrief {
  work_item_id?: string
  step?: string
  step_no?: number
  step_total?: number
  status?: 'active' | 'blocked'
  reason?: string
  enabled?: boolean
}

export type WorkJournalKind = 'report' | 'note' | 'status' | 'steward' | 'link' | 'stage' | 'stage_action'

// WORK-06：milestone = 值得留一笔的进展（默认时间线 / 泳道「最近」），detail = 流水
export type WorkJournalLevel = 'milestone' | 'detail'

export interface WorkJournalEntry {
  id: number
  work_item_id: string
  kind: WorkJournalKind
  text: string
  by: string
  at: number
  origin_item?: string
  level: WorkJournalLevel
}

// N3 §3.2 泳道健康度：ok 不显示
export type WorkHealth = 'ok' | 'at_risk' | 'stalled' | 'blocked'


export interface WorkDetail extends WorkItem {
  journal: WorkJournalEntry[]
  // 关联 issue 在 server tracker 镜像里的状态（closed / open / missing）。missing = 镜像里没有这条
  // issue（仓库可能 auto_sync 关了），工作项因此关不掉；issue_mirror_hint 是服务端按请求语言写好的
  // 提示语（去哪个仓库 gofer repo sync），前端直接显示。
  issue_mirror?: IssueMirrorEntry[]
  issue_mirror_hint?: string
}

export type IssueMirrorState = 'closed' | 'open' | 'missing'

export interface IssueMirrorEntry {
  issue_id: string
  state: IssueMirrorState
  tracker_id?: string
  last_sync_at?: number
}

// 流程推进（stage，docs/reference/http-api.md「流程推进（stage）」）：一个工作项最多一个进行中的
// 流程。step_index 是 steps 里当前步的下标（0 起）。
export type StageStatus = 'active' | 'blocked' | 'done' | 'dropped'

export type StageLevel = 'record' | 'remind'

// StageGate 是当前步门禁的实时求值：missing 的每一条都写成「下一步该做什么」；
// needs_human 表示这里判不了（项目不在本机、git 读不了、评审轮次用完），批准可以放行。
export interface StageGate {
  step: string
  ok: boolean
  missing: string[]
  needs_human?: boolean
}

// AnnotationCount 是一轮评审的批注计数（后端 stage.AnnotationCount）；控制台在 review 步
// 显示「本轮批注 open/total」，「退回」时也用 open 判断要不要提示理由可不填。
export interface AnnotationCount {
  round: number
  total: number
  open: number
}

// 文档批注（docs/reference/http-api.md 搜 annotations；设计 2026-12-01 第 1 部分）。
// kind：comment = 意见，change = 建议改成（带 replacement），question = 问题。
export type AnnotationKind = 'comment' | 'change' | 'question'
export type AnnotationState = 'open' | 'resolved'

// AnnotationLocated 是服务端按原文 + 前后文在文档现在的文本里重新定位的结果；found=false
// 表示已失位（文档改动后找不到这段原文了，批注本身仍保留）。
export interface AnnotationLocated {
  found: boolean
  line?: number
}

export interface DocAnnotation {
  id: string
  project: string
  // 项目根相对路径
  path: string
  doc_commit?: string
  quote: string
  prefix?: string
  suffix?: string
  kind: AnnotationKind
  body?: string
  replacement?: string
  author?: string
  work_item_id?: string
  review_round?: number
  state: AnnotationState
  resolved_by?: string
  created_at: number
  updated_at: number
  resolved_at?: number
  located?: AnnotationLocated
}

// AnnotationCreateReq 是 POST /v1/projects/{key}/annotations 的请求体；work_item_id 给出时
// 批注挂到该工作项当前的评审轮次。
export interface AnnotationCreateReq {
  path: string
  base?: string
  quote: string
  prefix?: string
  suffix?: string
  kind: AnnotationKind
  body?: string
  replacement?: string
  work_item_id?: string
}

// ReviewRound 是一次进入 review 步：round 是序号，docs 是当时关联的设计 / 计划文档所在提交
// （项目根相对路径 -> 提交号）。
export interface ReviewRound {
  work_item_id: string
  round: number
  entered_at: number
  docs: Record<string, string>
  feedback?: string
}

// DocDiffResult 是一份文档在两个提交之间的行级 diff（统一格式文本）。
export interface DocDiffResult {
  path: string
  from: string
  to: string
  diff: string
  truncated?: boolean
}

export interface WorkStageView {
  work_item_id: string
  project_key?: string
  template: string
  steps: string[]
  step: string
  step_index: number
  step_entered_at: number
  // 流程当前状态的指纹：推进 / 批准 / 退回时原样带回（expect），已变则 409 stale_card
  fingerprint?: string
  status: StageStatus
  level: StageLevel
  blocked_reason?: string
  doing_done_sha?: string
  // 流程代码所在的嵌套仓库（相对项目根的子目录）；项目根仓库时没有
  repo?: string
  // 项目检查命令的来源（"config" = server 配置，或 "<仓库子目录>/.gofer/stage.yaml@<提交>"）；
  // 没有声明检查命令时没有（http-api.md「流程推进（stage）」）
  verify_cmd_source?: string
  review_max: number
  approved?: boolean
  // 流程结束时没有（列表视图也不带）
  gate?: StageGate
  // 最新评审轮次的批注计数（本轮一条都没有时没有）：review 步显示「本轮批注 open/total」
  annotations?: AnnotationCount
  // 关联 issue 全已关闭、流程却还在中间（orphan）：流程条上给「直接完成 / 放弃流程」两个出口
  issues_closed?: boolean
  // 工作项已标完成 / 放弃、流程却还开着：同样给「直接完成 / 放弃流程」两个出口
  item_closed?: boolean
  // ---- 流程列表（GET /v1/work-items/stages 的每项）比流程视图多带的字段 ----
  // 工作项标题（列表不带标题时由调用方按 id 关联；新版服务端直接给）
  title?: string
  // 流程开始时间（Unix 秒）
  created_at?: number
  // 结束时间（done / dropped 时才有；进行中没有）
  finished_at?: number
  // 关联计划摘要（有多个时取最近关联的那个）；没有关联计划时没有
  plan?: StagePlanBrief
  // 现在在「等我」里的卡片种类（与「等我」同一份推导）；不在等人时没有
  waiting?: StageWaitingKind
  // 这是该工作项的流程第几次开（从 1 起）；这个工作项共开过几轮（流程视图与历史轮都有，
  // 列表行没有）。设计 2026-12-03-stage-runs：run < runs 的是归档的只读轮次。
  run?: number
  runs?: number
}

// StageWaitingKind 是流程当前在「等我」里的卡片种类（服务端 stage.Wait*）。
export type StageWaitingKind = 'review' | 'needs_human' | 'verify_failed' | 'feedback' | 'orphan'

// StagePlanBrief 是流程关联计划的摘要（列表每行的计划进度）。
export interface StagePlanBrief {
  id: string
  title: string
  status: string
  done: number
  total: number
}

// StageHistoryEvent 是流程时间线上的一条（GET /v1/work-items/{id}/stage/history，按时间正序）。
// 解析不了的行归 kind "other"，text 是原文。
export interface StageHistoryEvent {
  at: number
  kind: string
  // 换步 / 退回的两端（start 时 to 是第一步；level 时是两级放权）
  from?: string
  to?: string
  // 事件发生的步
  step?: string
  // 谁（human / agent:<session> / …）
  by?: string
  // 派发事件的目标（二选一）：交给的 job 或会话
  job?: string
  session?: string
  // 退回 / 卡住 / 放弃 / 直接完成的原因
  reason?: string
  // 只在门禁事件上有（恒 false：门禁过了就是换步那条）
  ok?: boolean
  // 日志原文；门禁事件时是缺项
  text?: string
}

export interface StageHistoryResp {
  work_item_id: string
  // 这条时间线属于第几轮（?run= 缺省为当前轮）与这个工作项共几轮
  run?: number
  runs?: number
  events: StageHistoryEvent[]
}

// StageActionResult 是可能推进流程的动作（done / approve）的答案：门禁没过时 advanced=false，
// moved 表示并发调用先推进了这一步、这次没有写任何东西。

// WorkStagesResp 是 GET /v1/work-items/stages 的答案：每项不带 gate；total 是同条件下的总条数
// （分页用，旧服务端没有这个字段）。
export interface WorkStagesResp {
  stages: WorkStageView[]
  total?: number
}

// PlanWorkItem 是计划所属的流程（GET /v1/plans 与详情里的可选 work_item）：工作项本身，以及它
// 有流程时的当前步与整条步骤（status 此时是流程状态）。没有流程时 step / steps 没有。
export interface PlanWorkItem {
  id: string
  title: string
  status: string
  step?: string
  steps?: string[]
}

export interface StageActionResult {
  advanced: boolean
  gate: StageGate
  stage: WorkStageView
  from?: string
  moved?: boolean
}

// 把本轮未解决批注发给 agent 的结果（POST /v1/work-items/{id}/review-feedback）：
// sent_to 是 session（当前会话）/ job（评审 job）/ card（暂时没人接，转成「等我」卡），
// 发送不改流程步与轮次。
export interface StageFeedbackResult {
  round: number
  count: number
  sent_to: 'session' | 'job' | 'card'
  target?: string
  step: string
  step_index: number
}

export interface WorkSummary {
  needs_me: number
  due: number
  open: number
  // 收集箱里还没整理的条目数（不计入 open）；顶栏的收集箱入口只在它大于 0 时出现
  captured?: number
}

export interface WorkListResp {
  items: WorkItem[]
  summary: WorkSummary
}

export interface WorkReportRequestResult {
  session_id: string
  request_id?: string
  // 实际记账的类型：会话不在运行 / 送达失败时会变成 summarize
  kind?: WorkRequestKind
  state?: WorkRequestState
  sent: boolean
  channel?: string
  reason?: string
}

export interface WorkReportRequestResp {
  sent: boolean
  results: WorkReportRequestResult[]
}

export interface WorkItemPatch {
  rev?: number
  title?: string
  goal?: string
  status?: WorkStatus
  // 只允许请求 'auto'：把状态交还给会话自动映射
  status_source?: 'auto'
  blocker_kind?: string
  blocker_text?: string
  next_step?: string
  summary?: string
  project_key?: string
  workspace?: string
  priority?: number
  park_until?: number
  park_note?: string
  remind_at?: number
  unsorted?: boolean
}

// POST /v1/jobs/{id}/findings/issue 的回包。
export interface FindingIssueResp {
  tracker_id: string
  issue: { id: string; title: string }
  created: boolean
}

// MCP-06：MCP 注册表（GET /v1/mcp-servers）。secret 只给变量名和「server 本机是否已设置」，不给值。
export interface MCPServerSpec {
  desc?: string
  type?: string
  command?: string
  args?: string[]
  env?: Record<string, string>
  url?: string
  headers?: Record<string, string>
  secret_env?: Record<string, string>
  secret_headers?: Record<string, string>
  tools?: string[]
  enabled?: boolean
}

export interface MCPServerView {
  name: string
  enabled: boolean
  spec: MCPServerSpec
  secrets: { env: string; set: boolean; usage: string }[]
  bound: { server: boolean; agents: string[]; projects: string[] }
}

// POST /v1/mcp-servers/{name}/test 的回包：在 server 本机握手并列出工具。
export interface MCPProbeResp {
  ok: boolean
  error?: string
  result?: { server_name?: string; server_version?: string; tools: string[]; elapsed_ms: number }
}

// gofer-02fu：AskUserQuestion 的一个问题（与 Claude Code 的形状一致）。
export interface SessionQuestion {
  question: string
  header?: string
  options?: { label: string; description?: string }[]
  multiSelect?: boolean
}

// ---- gofer 信箱（design 2026-10-16「二、gofer 信箱」；/v1/mail*）----

// 一封信的出处 / 收件方。kind 是 session / job / caller；id 是对应的会话或 job；
// caller 是拥有它的一方（前端据此判方向）；display 是服务端拼好的可读名（只有出处有）。
export interface MailParty {
  kind: string
  id?: string
  caller?: string
  display?: string
  // 这一端是谁（计划 M1，additive）：会话 / job / 收集箱的名字与状态；读不到人（已删除的会话、
  // 已清理的 job）时省略，前端退回显示 id。纯展示，不参与任何权限判定。
  persona?: MailPersona
}

// 信件一端背后的人：会话的主题 / 标题、agent、项目、执行机、状态与最后活动时间。
export interface MailPersona {
  name?: string
  agent?: string
  project_key?: string
  runner?: string
  state?: string
  last_seen_at?: number
  cwd?: string
}

// pending 待送达 / delivering 投递中 / delivered 已送达 / answered 已答复 /
// held 待指派（无人接收或过了送达期限）/ expired / failed / cancelled。
export type MailState =
  | 'pending'
  | 'delivering'
  | 'delivered'
  | 'answered'
  | 'held'
  | 'expired'
  | 'failed'
  | 'cancelled'

export interface MailMessage {
  id: number
  thread_id: string
  reply_to?: number
  from: MailParty
  // 收信人写下的地址（session:… / job:… / topic:… / path:… / caller）；待指派信件
  // 的收件方没有解析出来，只有这个原文地址。
  to_address: string
  to: MailParty
  job_id?: string
  urgent?: boolean
  body: string
  state: MailState | string
  attempts?: number
  // 待指派的原因（无人接收 / 过期 / 投递失败）。
  last_error?: string
  created_at: number
  delivered_at?: number
  read_at?: number
  ack_kind?: 'received' | 'done' | string
  ack_by?: string
  ack_at?: number
  deliver_by?: number
  capture_item_id?: string
  // 广播（设计 2026-10-22「D5」）：副本的组 id（0 / 缺省 = 单封）与整组的收件人表。
  broadcast_id?: number
  broadcast?: MailBroadcast
}

// 一封广播的收件人表（GET /v1/mail/{id} 与列表里的广播副本带）。
export interface MailBroadcast {
  id: number
  count: number
  delivered: number
  answered: number
  expired: number
  pending: number
  recipients: MailBroadcastRecipient[]
}

// 广播的一个收件人：address 是选中它的地址；skipped 表示因权限被略过（只给原因，不回报会话 id）。
export interface MailBroadcastRecipient {
  address: string
  kind: string
  id?: string
  mail_id?: number
  state?: string
  skipped?: boolean
  reason?: string
  // 仅 GET /v1/mail/{id} 的整组收件人表带：该副本的送达时间（unix 秒，缺省=未送达）与收件方是否已回复。
  delivered_at?: number
  replied?: boolean
}

// 待指派信件的候选收件方（发信 / 改投的回答里带回；列表接口不带）。
export interface MailCandidate {
  kind: string
  id: string
  topic?: string
  source?: string
  offline?: boolean
  why?: string[]
  display: string
}

export interface MailListResp {
  mail: MailMessage[]
  count: number
  // has_more：还有没有超出这一页的信（配合 order=desc + before= 翻更早的页）。
  has_more?: boolean
}

// 对话（计划 M1 / 设计决策 3）：两个参与方之间方向无关的全部信件，服务端按参与方对聚合。
// a / b 是对话里最早那封信的两端（a 先发），last_mail 是最新一封，count / unread / urgent
// 数它的信件，activity_at 是最新一封的时间。
export interface MailConversation {
  // id 是服务端给的稳定短 id（cv- + key 的 sha256 前 10 位 hex）：可复制、可按 id 直接取对话。
  id: string
  key: string
  a: MailParty
  b: MailParty
  last_mail: MailMessage
  count: number
  unread: number
  urgent: number
  activity_at: number
}

export interface MailConversationsResp {
  conversations: MailConversation[]
  // count 是这一页的条数（不是总数）：要总数看 total。
  count: number
  // total 是这个箱 / 项目下的对话总数（分页前）：筛选 chip 与页头「N 个对话」读它。
  total: number
}

// 发信 / 回信 / 改投的回答：held=true 表示这封信没能投出去，转成了「待指派」。
export interface MailSendResp {
  mail: MailMessage
  held: boolean
  capture_item_id?: string
  candidates?: MailCandidate[]
  // 广播（设计 2026-10-22「D5」）：组 id、线程、匹配数、写入数、因权限略过数、收件人表。
  broadcast_id?: number
  thread_id?: string
  matched?: number
  delivered_count?: number
  skipped_count?: number
  recipients?: MailBroadcastRecipient[]
}

// 写信框的投递预览（POST /v1/mail 带 dry_run）：与真发一次回答同一套解析结果，但不落库。
export interface MailPreviewResp {
  dry_run: boolean
  matched: number
  delivered_count: number
  skipped_count: number
  recipients: MailBroadcastRecipient[]
}

// GIT-02：交付结果（合并 / 推送 / PR）。
export interface JobDelivery {
  mode: string
  state: string
  branch?: string
  remote?: string
  base?: string
  provider?: string
  pr_url?: string
  pr_number?: number
  compare_url?: string
  note?: string
  error?: string
  at: number
}

// K5：扩展设置（GET /v1/settings）——server 数据库里的运行时旋钮，键与默认值来自
// internal/settings 的注册表。kind 决定编辑控件；min / max 只对 int 有意义，max_len 是
// string 的字节上限；multiline 标记提示词（编辑器开成大文本域）。
export type SettingKind = 'string' | 'int' | 'bool' | 'strings' | 'patterns'

// 一个设置的取值：与 kind 对应，strings / patterns 是字符串数组。
export type SettingValue = string | number | boolean | string[]

export interface SettingItem {
  key: string
  group: string
  kind: SettingKind
  description: string
  default: SettingValue
  // 生效值：库里有就用库里的，否则用 default。
  value: SettingValue
  // 是否改过（库里有存值）。
  modified: boolean
  multiline?: boolean
  min?: number
  max?: number
  max_len?: number
  // updated_by / updated_at 是最后一次写入者与时间（Unix 秒），只对改过的键有值。
  updated_by?: string
  updated_at?: number
}

export interface SettingsResp {
  settings: SettingItem[]
}

// DELETE /v1/settings/{key}：存值被丢弃，回到注册的默认值。
export interface SettingsResetResp {
  key: string
  modified: boolean
  value: SettingValue
  reset: boolean
}

// 导入预览 / 导入的一行：action 是 set / reset / unchanged，被拒的键带 error。
export interface SettingsImportChange {
  key: string
  action: 'set' | 'reset' | 'unchanged'
  old: SettingValue | null
  new: SettingValue | null
  error?: string
}

export interface SettingsImportResp {
  dry_run: boolean
  applied: boolean
  changes: SettingsImportChange[]
  // 被拒的键数（changes 里同时标了 error）。
  errors: number
}

// 收件 agent（设计 2026-10-22 mail-agent-address「D6」）：`agent:<名字>` 地址可用哪些名字，
// 以及当前常驻的会话。agents 来自 server 配置 mail.agents；residents 是正在跑的会话。
export interface MailResidentAgent {
  name: string
  agent: string
  runner?: string
  idle_minutes: number
  max_letters: number
  max_hours: number
  prompt?: string
  args?: string[]
}

export interface MailResidentSession {
  name: string
  project?: string
  job_id?: string
  session_id?: string
  letters: number
  pending: number
  status: string
  created_at: number
  idle_since?: number
  last_error?: string
}

export interface MailAgentsResp {
  agents_max_resident: number
  agents: MailResidentAgent[]
  residents: MailResidentSession[]
}

// plan 推进记录（设计 2026-11-16 §1，计划 R4 / R7 / R12）：driver 的预算上限。0 = 不限，
// 三项都是整个 plan 自开启起的上限（不是每天）。
export interface PlanDriverBudget {
  max_jobs: number
  max_rework: number
  max_hours: number
}

// GET / PUT / DELETE /v1/plans/{id}/driver 的答复（internal/job/plandriver_state.go）。
// enabled=false 时 level 为空、enabled_at 为 0，预算三项全 0（即不限）。
export interface PlanDriverStatus {
  plan_id: string
  enabled: boolean
  level?: string
  budget: PlanDriverBudget
  // Unix 秒
  enabled_at?: number
  updated_at?: number
}

// driver 预算的已用量（R8）：plan 内派出 / 续接 / 重试的 job 数、返工轮数、启用至今的小时数。
export interface PlanDriverSpent {
  jobs: number
  rework: number
  hours: number
}

// 一致率的一行：按动作（by_action）或按动作 + 规则（by_rule）。
// match / mismatch / no_followup 是已观察的结果，pending 还没观察满观察窗；
// rate = match / (match + mismatch + no_followup)，没有已观察动作时为 0。
export interface PlanDriverReportRow {
  action: string
  rule?: string
  total: number
  match: number
  mismatch: number
  no_followup: number
  pending: number
  rate: number
  recent_n?: number
  recent_match?: number
  recent_rate?: number
  upgrade_suggested?: boolean
}

// 报告里的一条动作明细（internal/job/plandriver_iface.go 的 PlanDriverActionView）：引擎在
// 那一刻算出「本来会做什么」。outcome 为空 = 还没观察满观察窗；would_pause 是这一次动作本会
// 暂停 plan（record 等级下只记录）；params 是任意 JSON（各规则自带的参数，展开时才解析）。
export interface PlanDriverAction {
  id: number
  todo_id?: string
  job_id?: string
  event_kind: string
  action: string
  rule: string
  risk: string
  would_pause?: boolean
  outcome?: string
  matched_at?: number
  // Unix 秒
  created_at: number
  params?: unknown
}

// GET /v1/plans/{id}/driver/report（internal/job/plandriver_iface.go）：记录的动作与实际
// 发生的处理对比。window_hours 是一个动作被观察多久（超时无变化 = no_followup）。
// recent 是逐条明细，最新在前，最多 PlanDriverReportRecent(100) 条。
export interface PlanDriverReport {
  plan_id: string
  enabled: boolean
  level?: string
  budget: PlanDriverBudget
  spent: PlanDriverSpent
  total: number
  pending: number
  window_hours: number
  by_action: PlanDriverReportRow[]
  by_rule: PlanDriverReportRow[]
  recent: PlanDriverAction[]
}

// job 自报的终态原文（gofer_submit_result 落库的 result_report_json 解出来的形状）。
export interface JobSelfResultReport {
  decision: string
  reason: string
  action_required?: string
  findings?: string[]
}

// 诊断的续跑链一环（GET /v1/jobs/{id}/diagnosis）：relation 说明这一环是怎么找到的
// （target / resume / source / failover / retry），status 为 missing 表示那个 job 已不在了。
export interface JobDiagnosisLink {
  job_id: string
  relation: string
  status: string
  termination_reason: string
  error?: string
  attempt?: number
  started_at?: number
  ended_at?: number
}

// 诊断时间线的一个阶段：present=false 表示 gofer 没有这一段的记录，note 说明原因。
export interface JobDiagnosisStage {
  stage: string
  label: string
  at?: number
  present: boolean
  note?: string
}

// GET /v1/jobs/{id}/diagnosis（internal/job/diagnose.go）：终止原因、续跑链与该链最早的
// 失败、阶段时间线、证据 / 未知 / 下一步建议。全部由已有字段推导，不新增列。
export interface JobDiagnosis {
  job_id: string
  status: string
  finished: boolean
  termination_reason: string
  termination_label: string
  error?: string
  chain: JobDiagnosisLink[]
  first_failure?: JobDiagnosisLink
  timeline: JobDiagnosisStage[]
  evidence: string[]
  unknowns: string[]
  next_steps: string[]
}

// WS `waiting` 主题的快照行（后端 internal/httpapi/waiting_push.go）：「等我」列表的压缩形，
// 服务端只带「等你的是什么」——key、类别、卡的 kind、项目、等待起点与标题，从不带 summary 或
// 回合正文。整个列表由 composables/useWaiting 共用一份。
export interface WaitingItem {
  // 列表折叠用的主体 key（"job:<id>" / "session:<id>" / "plan:<id>" ...）
  key: string
  // 「等我」类别 id（与 GET /v1/today 的 waiting 字段同一套）
  category: WaitingCategory
  // 背后的卡 kind（interaction / relay / acp_reply / review ...）
  kind: TodayCardKind
  project_key?: string
  // 开始等你的时刻，unix 秒
  waiting_since: number
  title?: string
}

// 常驻会话（seat）的接口形状（docs/reference/http-api.md「Seats」）：座位本身 + 由坐在里面的
// 会话推出的状态。terminal 座位坐的是终端会话 id，acp 座位坐的是 gofer 会话 job id。
export type SeatKind = 'terminal' | 'acp'

// state 只描述坐在里面的会话：none 空着 / running 在跑 / awaiting 停在等输入 / offline 离线 /
// ended 已结束（正常结束）/ failed 已结束且 job 以失败类收尾（只有 acp 位置会是 failed）。
export type SeatState = 'none' | 'running' | 'awaiting' | 'offline' | 'ended' | 'failed'

export interface SeatView {
  id: string
  caller_id?: string
  project_key: string
  name: string
  // 项目相对目录，"" = 项目根
  rel_cwd?: string
  purpose?: string
  // 章程正文，或 @<仓库相对路径>
  charter?: string
  // "user" 或 "session:<sid>"：最后一次改用途 / 章程的是谁
  charter_by: string
  kind: SeatKind
  agent?: string
  // 坐在里面的会话 id（终端）或 job id（acp）；空 = 空着
  current_ref?: string
  archived_at?: number
  created_at: number
  updated_at: number
  state: SeatState
  // 「等我」类别（与 GET /v1/today 的 waiting 同一套）；不在等就没有这个字段
  waiting?: string
  unread?: boolean
  activity_at?: number
  // 坐在里面的会话的工作台线程：终端是 r:<sid>，acp 是那个 job 的线程
  thread_id?: string
  // 坐在里面的会话正走着的流程（与会话视图的 stage 同一份，精简版）：名册行用它显示当前步。
  // 空位、或会话没有进行中的流程时，没有这个字段。
  stage?: SessionStageBrief
}

// POST /v1/seats 的请求体（新建座位，见 internal/httpapi/seat_handler.go 的 seatCreateReq）:
// 名字是必填，其余空字段不发；kind 不发时服务端取 terminal。
export interface SeatCreate {
  project_key: string
  name: string
  rel_cwd?: string
  purpose?: string
  charter?: string
  kind?: SeatKind
  agent?: string
}

export interface SeatPatch {
  name?: string
  rel_cwd?: string
  purpose?: string
  charter?: string
  agent?: string
  archived?: boolean
}

// GET /v1/seats/{id}/history：位置的绑定记录与用途 / 章程的每次修改，旧的在前。
// 一行绑定是「谁在什么时候把哪个会话 / job 放进来 / 放开」（action 是 bind / unbind 等）。
export interface SeatBindingRow {
  id: number
  action: string
  from_ref?: string
  to_ref?: string
  // "user" 或 "session:<sid>"
  by: string
  at: number
}

export interface SeatCharterRow {
  id: number
  purpose?: string
  charter?: string
  by: string
  at: number
}

export interface SeatHistory {
  bindings?: SeatBindingRow[]
  charter?: SeatCharterRow[]
}

// GET /v1/seats/{id}/open-plan：怎么回到这个座位（只读，不提交 job）。
export interface SeatOpenPlan {
  seat_id: string
  kind: SeatKind
  // 坐着的会话注册在哪台机器上
  runner?: string
  // 命令要在哪个目录里敲
  cwd?: string
  resumable: boolean
  // 终端会话还在线：此刻续接会跑起第二份
  alive?: boolean
  // 不能续的原因：vacant / unknown_agent / no_resume_template / no_project / needs_restart
  reason?: string
  sh?: string
  powershell?: string
  new_sh?: string
  new_powershell?: string
  // acp 座位的工作台线程
  thread_id?: string
  needs_restart?: boolean
  restarted?: boolean
  job_id?: string
}

// 团队（计划 2026-11-26-team-plan.md §2.1）：leader + 成员座位，成员之间用信件往来。
// GET /v1/teams/{id} 带花名册（leader 在前），列表接口不带。
export type TeamRole = 'leader' | 'member'

export interface TeamRosterEntry extends SeatView {
  role: TeamRole
}

// POST /v1/teams 的请求体（internal/httpapi/team_handler.go 的 teamCreateReq）：leader / members
// 是座位 id 或座位名，服务端都认；relay_mode 空着不发（服务端默认 leader），三个阈值空着也不发
// （服务端各有默认值）。
export interface TeamCreate {
  project_key: string
  name: string
  leader: string
  members?: string[]
  brief?: string
  relay_mode?: string
  relay_round_limit?: number
  relay_daily_limit?: number
  merge_window_sec?: number
}

// PATCH /v1/teams/{id} 的请求体：字段都可选，archived=true 归档团队。
export interface TeamPatch {
  name?: string
  leader?: string
  brief?: string
  relay_mode?: string
  relay_round_limit?: number
  relay_daily_limit?: number
  merge_window_sec?: number
  archived?: boolean
}

export interface TeamView {
  id: string
  caller_id?: string
  project_key: string
  name: string
  leader_seat_id: string
  brief?: string
  // relay_mode 一期只有 leader；relay_round_limit / relay_daily_limit 是回环防护的两个阈值，
  // merge_window_sec 是 leader 收信的合并窗口。
  relay_mode: string
  relay_round_limit: number
  relay_daily_limit: number
  merge_window_sec: number
  archived_at?: number
  created_at: number
  updated_at: number
  // roster 只有单个团队的应答带（leader 在前，每个座位带它的状态）。
  roster?: TeamRosterEntry[]
}

// 时间线的一端（信件的发件 / 收件）：kind 是 session / job / caller / gofer，ref 是会话或 job id。
// 这一端现在坐在本团队的某个座位上时带 seat_id / seat_name / role，且 ref 是该座位当前会话时带
// thread_id（点一条信就跳到产出它的那个工作台线程）。
export interface TeamTimelineParty {
  kind?: string
  ref?: string
  seat_id?: string
  seat_name?: string
  role?: string
  thread_id?: string
  address?: string
}

// 时间线条目：kind 是 letter（信件）/ eval（leader 评估）/ ledger（没有信件的路由记录），
// 每条只带自己那类字段。
export interface TeamTimelineItem {
  kind: 'letter' | 'eval' | 'ledger'
  key: string
  at: number
  id: number
  // letter
  mail_id?: number
  from?: TeamTimelineParty
  to?: TeamTimelineParty
  system_kind?: string
  state?: string
  preview?: string
  // letter 与 ledger
  hop?: number
  rule?: string
  outcome?: string
  // eval（outcome 是评估结果 dispatched / idle / failed / missing_eval）
  reason?: string
  leader_ref?: string
  // ledger
  from_ref?: string
  to_seat_ids?: string[]
  // 送达口径（设计 2026-12-04 §R2）：letter 与 ledger 有，eval 没有。
  delivery_state?: DeliveryState
}

export interface TeamTimelineResp {
  items: TeamTimelineItem[]
  // 上一页的 next_before：填进下一请求的 before 翻更早的一页；空 = 到底了。
  next_before?: string
}

// ---- 访客对话（设计 2026-12-09-guest-chat-design.md）----
//
// 本方接口 /v1/guest-groups* 的形状。标题、名字、消息正文、文件名都是访客提供的内容，
// 页面一律按纯文本渲染（不许 v-html / markdown）。

// GuestLimits 是一组的限额（服务端建组时已按默认值收口，只可调小）。
export interface GuestLimits {
  max_members: number
  per_minute: number
  max_body: number
  max_msgs_member: number
  max_body_member: number
  max_body_group: number
  max_file: number
  max_files_member: number
  max_files_group: number
  polls_member: number
  sockets_member: number
  joins_minute: number
  owner_polls_per_group: number
}

// GuestGroupView：status 是 open / closed；open 另外说明「现在是否还能收发」（到期即 false）。
export interface GuestGroupView {
  id: string
  title: string
  project: string
  session_id: string
  owner: string
  status: string
  open: boolean
  close_reason?: string
  created_at: number
  expires_at: number
  closed_at?: number
  limits: GuestLimits
  members: number
}

// GuestMemberView：unread 是这一个访客发来、本方还没读的条数。
export interface GuestMemberView {
  id: string
  name: string
  status: string
  client_info?: string
  ip?: string
  joined_at: number
  left_at?: number
  unread: number
}

// GuestFileRef 是消息里带的一个附件。
export interface GuestFileRef {
  id: string
  name: string
  size: number
}

// GuestOwnerMessage：dir 是 in（访客发来）/ out（本方回复）/ sys（gofer 的系统行，如续期）；
// secret_hit 是入站消息命中的秘密规则名（只列规则名，不含命中的文本）。
export interface GuestOwnerMessage {
  id: number
  member: string
  member_name?: string
  dir: 'in' | 'out' | 'sys'
  text: string
  files?: GuestFileRef[]
  author?: string
  secret_hit?: string[]
  at: number
  read_at?: number
}

export interface GuestGroupsResp {
  groups: GuestGroupView[]
}

export interface GuestGroupShowResp {
  group: GuestGroupView
  members: GuestMemberView[]
}

export interface GuestMessagesResp {
  messages: GuestOwnerMessage[]
}

// GuestOpenReq：session 必填（要绑定的专用会话）；ttl 形如 24h / 90m / 2d，空 = 默认 24h。
export interface GuestOpenReq {
  title?: string
  project?: string
  session: string
  ttl?: string
}

// GuestOpenResp：invite_url 只在这一个响应里出现一次（关闭后不可再取，只能重置邀请链接）。
export interface GuestOpenResp {
  group: GuestGroupView
  invite_url: string
  warnings: string[]
}

export interface GuestReplyResp {
  id: number
  member: string
  at: number
}

export interface GuestInviteResp {
  invite_url: string
}
