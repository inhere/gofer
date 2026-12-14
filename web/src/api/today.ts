// N3「今天」决策首页的接口（design docs/design/2026-10-09-n3-today-decision-home-design.md §2）。
// 卡片上的操作不走这里：它们直接调用各自现有的写接口（interaction / decision / session /
// job / work-item / plan），这里只有聚合读、处理审计与「已处理」列表。
import { request } from './client'
import type { DeliveryState } from './types'

// 卡片的 kind 清单。运行时值放在这里，类型由它推导：前端要为每个 kind 准备 today.kind.<kind>
// 文案（i18n 测试遍历这个数组核对），只在类型里写会漏。
export const TODAY_CARD_KINDS = [
  'interaction',
  'decision',
  'relay',
  // 托管 ACP / suga 会话停在 awaiting_input、该轮带 [needs-reply] 标记且过了宽限期（服务端从存储事实生成）
  'acp_reply',
  // 终端 agent 的工具授权请求（Claude Code PermissionRequest），只有会话本人能答
  'permission',
  'review',
  // gofer-9b1b：待批 job（awaiting_approval）——批准它就开跑，拒绝则 cancelled（不执行）
  'approval',
  'work',
  'suggestion',
  'merge',
  'plan_blocked',
  // 计划观察期到期（internal/inbox/plan_watch.go）：仍挂起、期限已过。动作 resume / extend_watch
  // （value 是默认天数 3，人可改）/ finish_plan / open（跳 /plans/<id>）。
  'plan.watch_due',
  'todo_awaiting_merge',
  // 计划 todo 的 job 正常结束但 agent 自报需要人（human）/ 需要返工（rework，gofer_submit_result）：
  // 这一项仍停在 doing，等人决定（internal/today/self_report.go）。subtype 是自报的 decision，
  // summary 带理由与需要做的事；动作 todo_done / todo_skip / open。归「计划卡住」类。
  'todo_self_report',
  'memory',
  // 收集箱汇总卡（key capture:box），点「去整理」跳 /work?tab=capture
  'capture',
  // 信箱「信件待指派」汇总卡（key mail_held:box，gofer 信箱 M7）：held 的信件没人接收，
  // 点「去指派」跳 /mail?state=held
  'mail_held',
  // 系统通知汇总卡（key mail_notice:box）：gofer 写给调用方信箱的团队通知（chain_end / member_failed），
  // 已送达但未读；读或确认后消失，点「去查看」跳 /mail
  'mail_notice',
  // worker 自助注册：有 worker 申请注册等管理员接受（只有持有 worker.manage 的人会收到这张卡），
  // 点「去处理」跳 Runners 页的「待接受」区（/runners#enrollments）。
  'worker_enroll',
  // 「等我」第 5 类：你本人提交、已失败 / 超时且没有后续 job 的任务（服务端生成，不是 today 的原生卡）
  'job.failed',
  // 子 job 有结果但回执送不到常驻父 job（父 job 已结束 / 回执过期），卡片指向父 job
  // （服务端生成，不是 today 的原生卡）
  'job.child_wake_failed',
  // 设计 2026-11-12 §1（internal/inbox/schedule_paused.go）：定时任务连续失败达阈值后被
  // gofer 自己暂停。动作 enable（立即重新启用）/ open（去定时任务页）。
  'schedule.paused',
  // 设计 2026-12-04 §R3（internal/inbox/schedule_receipt.go）：巡检连续几轮没报回执。
  // 只有 open（去定时任务页看历史）。
  'schedule.receipt_missing',
  // 发往 seat 的定时消息到点时没人能收（internal/inbox/seat_schedule.go）：去打开该 seat。
  'seat_schedule',
  // 设计 2026-11-14 §4/§5：调用方 token 快到期 / 已过期（动作 rotate / open）与 server 自检项
  // 故障（动作 open），都属于「需要你处理」。
  'caller.token_expiring',
  'server.health',
  // 流程（stage）的卡（internal/inbox/stage_cards.go）：评审等人批准（归 approval 类）/ 门禁判不了
  // / 验证运行失败（后两种归 attention 类）；动作为 stage_approve / stage_back / open。
  'stage',
  // 团队的卡（internal/inbox/team_cards.go）：leader 连续缺评估 / 转发被回环防护改送 leader /
  // 成员全部离线而还有信待送；动作为 open（跳 /team?id=），subtype 是三种之一。
  'team',
  // 流程已结束却关不掉的工作项（internal/inbox/work_mirror.go）：关联的 issue 不在 server
  // tracker 镜像里（仓库可能没开 auto_sync），多个工作项合并成一条，动作 open 跳 /work。
  'work.mirror_missing',
  // 外部线程（触发 thread:）达到每日派送上限、事件保留待处理（internal/inbox/thread_limited.go）：
  // 打开线程对应的工作项；归「需要你处理」类。
  'thread.limited',
  // 外部线程的一批事件连续派送失败后被放弃（internal/inbox/thread_dropped.go）：打开所属工作项；归「需要你处理」类。
  'thread.dropped',
] as const

export type TodayCardKind = (typeof TODAY_CARD_KINDS)[number]

// 「等我」七类（互斥、穷尽，按此顺序第一个命中）：待批准 / 待回答 / 待验收 / 计划卡住 / 你提交的任务失败 /
// 需要你处理（gofer 自己停掉的定时任务、即将到期的 token、自检故障）/ 投递待确认
export type WaitingCategory = 'approval' | 'answer' | 'review' | 'awaiting_merge' | 'plan_stuck' | 'failed' | 'attention' | 'delivery'

export type TodayUrgency = 'now' | 'blocking' | 'normal'

export interface TodayAction {
  id: string
  label: string
  style?: string
  value?: string
  needs_text?: boolean
  // 可选文字（待批卡的「拒绝」理由）：点了展开输入框，但空着也能提交。
  optional_text?: boolean
  // 动作自带的状态指纹：一张卡代表多行时（relay 卡的「已读」）用它代替卡片的指纹。
  fingerprint?: string
}

// approval 卡的「详情」（gofer-9b1b）：理由、来源与批了会跑什么（exec 的 argv / agent 的
// prompt 开头）；完整内容在 job 详情页的待批面板。
export interface TodayApproval {
  reason?: string
  origin?: string
  command?: string[]
  prompt_preview?: string
  timeout_sec?: number
}

export interface TodayRefs {
  job_id?: string
  interaction_id?: string
  decision_id?: string
  // relay 卡：该会话所有未读的 open turn（「已读」全部确认）
  decision_ids?: string[]
  session_id?: string
  thread_id?: string
  work_item_id?: string
  plan_id?: string
  todo_id?: string
  field?: string
  merge_id?: number
  // schedule.paused 卡：被暂停的定时任务 id（enable 动作的入参）。
  schedule_id?: string
  // seat_schedule 卡：要打开的 seat id。
  seat_id?: string
  // caller.token_expiring 卡：要轮换的调用方 id（rotate 动作的入参）。
  caller_id?: string
  // memory 卡：它针对的仓库 tracker 记忆（旧版本的记忆整理卡；服务端已不再产生）
  tracker_id?: string
  memory_key?: string
  // team 卡（internal/inbox/team_cards.go）：要打开的团队 id
  team_id?: string
}

export interface TodayCard {
  key: string
  kind: TodayCardKind
  tag: string
  urgency: TodayUrgency
  blocks: { score: number; items: number; text?: string }
  title: string
  project_key?: string
  agent?: string
  waiting_since: number
  expires_at?: number
  activity_at: number
  summary: string
  review?: { commits: number; adds: number; dels: number; verify?: string; digest?: string }
  approval?: TodayApproval
  refs: TodayRefs
  actions: TodayAction[]
  // 卡片关联的文档（流程卡的 design / plan）：控制台渲染成带 work= 的阅读页链接，
  // 那边的批注就挂到这张卡的流程上。
  doc_links?: Array<{ role: string; path: string }>
  // 来源的结构化事实（interaction 卡的类型；终端权限卡里的 AskUserQuestion 为 question）
  subtype?: string
  // 卡片的状态指纹（不透明字符串）：动作原样带回（expect），状态已变时服务端 409 stale_card
  fingerprint?: string
  // 「等我」类别与它的文案（服务端按请求语言生成，只有 TodayResponse.waiting 里的卡带）
  waiting?: WaitingCategory
  waiting_label?: string
  // 管家建议（T4）：action_id 是某个操作的 actionKey；digest ≤5 行，进「详情」
  advice: { text: string; action_id?: string; digest?: string; by?: string; at?: number } | null
  // 送达口径（设计 2026-12-04 §R2）：只有「有一句话没送到对方」的卡带这个字段。
  delivery_state?: DeliveryState
  // 从「稍后」回来的卡（T3）：到点 / 相关 job 结束 / 有新动静
  woke?: boolean
  woke_reason?: TodayWokeReason
}

export type TodayWokeReason = 'time' | 'job' | 'activity'

// 受限调用方（token 带 ceiling）拿到的 status 会**省略** usage_today / steward_today
// （服务端不下发这些全局用量），界面按缺省隐藏那一块，不显示 0。
export interface TodayStatus {
  usage_today?: { jobs: number; total_tokens: number; cost_usd: number; session_tokens: number }
  steward_today?: { enabled: boolean; state?: string; notes: number; summaries: number; advice?: number; review?: string }
  runners: { online: number; total: number; offline?: string[]; running_jobs: number }
  version: string
  alerts: string[]
}

export interface TodayResponse {
  digest: {
    since_last: { since: number; jobs_done: number; jobs_failed: number; commits: number }
    title: string
    text: string
  }
  // 「等我」唯一列表：收件箱「要处理」栏、顶栏徽标、今天页决策区同源
  waiting: TodayCard[]
  // 正在跑的终端会话数 / job 数（今天页的一行，链到工作台）
  running: { sessions: number; jobs: number }
  snoozed: number
  status: TodayStatus
  generated_at: number
  // Unix second at which a grace-period relay turn should be fetched again.
  recheck_at?: number
}

export interface TodayHandled {
  at: number
  actor?: string
  card_key: string
  kind?: string
  title?: string
  action_id: string
  label?: string
  advice_action_id?: string
  advice_text?: string
  advice_label?: string
  via_advice?: boolean
}

export function getToday(opts: { since?: number; includeExec?: boolean } = {}): Promise<TodayResponse> {
  const q = new URLSearchParams()
  if (opts.since && opts.since > 0) q.set('since', String(Math.floor(opts.since)))
  if (opts.includeExec) q.set('include_exec', '1')
  const qs = q.toString()
  return request<TodayResponse>(`/v1/today${qs ? `?${qs}` : ''}`)
}

export function recordTodayAction(body: {
  card_key: string
  action_id: string
  advice_action_id?: string
  advice_text?: string
  advice_label?: string
  via_advice?: boolean
  title?: string
  label?: string
  kind?: string
}): Promise<TodayHandled> {
  return request<TodayHandled>('/v1/today/actions', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
  })
}

export function listTodayHandled(days = 7): Promise<{ handled: TodayHandled[]; days: number }> {
  return request<{ handled: TodayHandled[]; days: number }>(`/v1/today/handled?days=${days}`)
}

// 「稍后」（T3，design §2.3）：until_at 与 until_job_id 二选一；服务端同时记 today.action 审计。
export interface TodaySnoozed {
  card_key: string
  kind: string
  tag?: string
  title: string
  project_key?: string
  until_at?: number
  until_job_id?: string
  expires_at?: number
  created_at: number
}

export function snoozeTodayCard(body: { card_key: string; until_at?: number; until_job_id?: string }): Promise<TodaySnoozed> {
  return request<TodaySnoozed>('/v1/today/snooze', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
  })
}

export function unsnoozeTodayCard(cardKey: string): Promise<{ card_key: string; unsnoozed: boolean }> {
  return request<{ card_key: string; unsnoozed: boolean }>(`/v1/today/snooze/${encodeURIComponent(cardKey)}`, {
    method: 'DELETE',
  })
}

export function listTodaySnoozed(includeExec = false): Promise<{ snoozed: TodaySnoozed[] }> {
  return request<{ snoozed: TodaySnoozed[] }>(`/v1/today/snoozed${includeExec ? '?include_exec=1' : ''}`)
}
