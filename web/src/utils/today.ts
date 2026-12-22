// N3「今天」决策队列的纯逻辑：分组、短标记、时间文案、卡片操作到现有写接口的映射、跳转目标。
// 组件只管渲染与交互，便于在 node 环境下单测。
import {
  ackSessionTurn,
  acceptJob,
  acceptWorkSuggestion,
  addWorkNote,
  answerDecision,
  answerInteraction,
  answerSessionPermission,
  approveJob,
  dismissWorkSuggestion,
  patchWorkItem,
  planPause,
  planResume,
  rejectJob,
  requestWorkReport,
  updateTodoStatus,
  saySession,
  sendSessionMessage,
  setScheduleEnabled,
  updatePlan,
} from '../api/client'
import { stageApprove, stageBack, stageDrop, stageFinish } from '../api/stage'
import { acceptMergeSuggestion, dismissMergeSuggestion } from '../api/steward'
import { postInboxState } from '../api/inbox'
import { CAPTURE_BOX_LINK } from './capture'
import { ENROLLMENTS_LINK } from './enrollments'
import { flowLink } from './flows'
import { MAIL_HELD_LINK } from './mail'
import type { TodayAction, TodayCard } from '../api/today'
import { t } from '../i18n'

export const TOP_N = 5
// 撤销窗口（design §2.3）：5 秒后才真正调用写接口；会在 30 秒内超时的卡立即发送。
export const UNDO_MS = 5000
export const SEND_NOW_WITHIN_SEC = 30

export type Tier = 'now' | 'block' | 'normal'

export const TIER_LABEL: Record<Tier, string> = {
  get now() { return t('today.tier.now') },
  get block() { return t('today.tier.block') },
  get normal() { return t('today.tier.normal') },
}

// waitingCards：今天页首屏决策区 / 全局浮层 / 顶栏计数读的唯一列表（服务端 `waiting`，与收件箱
// 「要处理」栏同源）。服务端的旧全量 `decisions` 已删除。
export function waitingCards(data: { waiting?: TodayCard[] } | null | undefined): TodayCard[] {
  return data?.waiting ?? []
}

export function tierOf(card: TodayCard): Tier {
  if (card.urgency === 'now') return 'now'
  return card.blocks.score > 0 ? 'block' : 'normal'
}

// 「卡住 N」短标记：阻塞项数；没有阻塞时不显示。
export function blockShort(card: TodayCard): string {
  return card.blocks.items > 0 ? t('today.blockShort', { n: card.blocks.items }) : ''
}

export function minutesText(sec: number): string {
  const s = Math.max(0, Math.floor(sec))
  if (s < 60) return t('today.minutes.under1')
  if (s < 3600) return t('today.minutes.m', { n: Math.floor(s / 60) })
  if (s < 86400) return t('today.minutes.h', { n: Math.floor(s / 3600) })
  return t('today.minutes.d', { n: Math.floor(s / 86400) })
}

export function waitText(card: TodayCard, nowSec: number): string {
  return card.waiting_since > 0 ? t('today.wait', { d: minutesText(nowSec - card.waiting_since) }) : ''
}

export function expiresText(card: TodayCard, nowSec: number): string {
  if (!card.expires_at) return ''
  const left = card.expires_at - nowSec
  return left <= 0 ? t('today.expires.overdue') : t('today.expires.left', { d: minutesText(left) })
}

export interface TierGroup {
  tier: Tier
  label: string
  cards: TodayCard[]
}

// 按出现顺序把（已排好序的）卡切成分组；后端排序已保证同组相邻。
export function groupByTier(cards: TodayCard[]): TierGroup[] {
  const out: TierGroup[] = []
  for (const c of cards) {
    const t = tierOf(c)
    const last = out[out.length - 1]
    if (last && last.tier === t) last.cards.push(c)
    else out.push({ tier: t, label: TIER_LABEL[t], cards: [c] })
  }
  return out
}

// 管家建议对应的操作（T4 才会有）；有就做成最前面的「按建议：X」主按钮。
export function adviceAction(card: TodayCard): TodayAction | null {
  const id = card.advice?.action_id
  if (!id) return null
  return card.actions.find((a) => actionKey(a) === id || a.id === id) ?? null
}

// actionKey 是一个操作的稳定标识：answer 类按 value 区分。
export function actionKey(a: TodayAction): string {
  return a.id === 'answer' ? `answer:${a.value ?? ''}` : a.id
}

// ACTION_LABEL_KEYS 把服务端下发的动作名（internal/today 的 Action.Label，固定中文）对到本页
// i18n key：动作的语义是「id + 文案」一起定的——open 在不同卡上是「看详情」/「去整理」/「去指派」/
// 「打开 plan」——所以按 id:label 配对映射。表里没有的（answer 的选项文案、服务端新加的动作、
// 业务内容）原样显示服务端给的文案。
const ACTION_LABEL_KEYS: Record<string, string> = {
  'reply:回复': 'today.action.reply',
  'ack:已读': 'today.action.ack',
  'accept:通过': 'today.action.accept',
  'rerun:附意见重跑': 'today.action.rerun',
  'diff:看 diff': 'today.action.diff',
  'approve:批准': 'today.action.approve',
  'reject:拒绝': 'today.action.reject',
  'open:看详情': 'today.action.openDetail',
  'open:打开 seat': 'today.action.openSeat',
  'open:去整理': 'today.action.openCapture',
  'open:去指派': 'today.action.openMailHeld',
  'open:去查看': 'today.action.openMailNotice',
  'open:打开 plan': 'today.action.openPlan',
  'open:去处理': 'today.action.openEnroll',
  // 被 gofer 自己暂停的定时任务（设计 2026-11-12 §1）：主动作是直接重新启用它。
  // 服务端的动作名随请求语言变化，zh 下是「启用」。
  'enable:启用': 'today.action.enableSchedule',
  // 设计 2026-11-14 §4：即将到期 / 已过期的调用方 token，主动作是去调用方页轮换它（卡片上只跳转）。
  'rotate:轮换': 'today.action.rotateToken',
  'report:请求汇报': 'today.action.report',
  'park:搁置': 'today.action.park',
  'adopt:采纳': 'today.action.adopt',
  'dismiss:忽略': 'today.action.dismiss',
  'resume:继续': 'today.action.resume',
  // 流程（stage）卡：服务端的动作名固定中文，这里只把「附意见退回」换成界面语言（「批准」已有）。
  'stage_approve:批准': 'today.action.approve',
  'stage_back:附意见退回': 'today.action.stageBack',
  // issue 已关闭、流程还在中间的 orphan 卡：两个出口（直接完成 / 放弃流程）。
  'stage_finish:直接完成': 'today.action.stageFinish',
  'stage_drop:放弃流程': 'today.action.stageDrop',
}

// actionLabel 是动作按钮上显示的文案：已知动作走 i18n（跟界面语言一致），未知的原样显示。
export function actionLabel(a: Pick<TodayAction, 'id' | 'label'>): string {
  const key = a.id === 'clear'
    ? 'today.action.clear'
    : a.id === 'todo_done'
      ? 'today.action.todoDone'
      : a.id === 'todo_skip'
        ? 'today.action.todoSkip'
        // 观察期到期卡的两个新动作（服务端的动作名随语言变，按 id 对，不按 label）
        : a.id === 'extend_watch'
          ? 'today.action.extendWatch'
          : a.id === 'finish_plan'
            ? 'today.action.finishPlan'
            : ACTION_LABEL_KEYS[`${a.id}:${a.label}`]
  return key ? t(key) : a.label
}

// handledActionLabel 是「已处理」列表里的动作名：采纳 / 忽略建议的 label 是点的时候按当时的界面
// 语言记下的（dismiss:goal 这类），换语言后不能把旧中文直接展示，按 action_id 前缀重新取；其余
// 动作走 actionLabel，都不认识就原样显示。
export function handledActionLabel(actionId: string, label: string): string {
  if (actionId.startsWith('adopt:')) return t('today.suggestion.adopt')
  if (actionId.startsWith('dismiss:')) return t('today.suggestion.dismiss')
  return actionLabel({ id: actionId, label })
}

// isLinkAction：点了只做跳转、不发写请求的操作——diff / open，以及即将到期的调用方 token 卡的
//「轮换」。轮换会让旧 token 立刻失效，新 token 只在响应里出现一次：在卡片上调掉它，人看不到新
// token，用它的自动化就被锁在门外。所以卡片只跳到调用方页（actionLink）让人在面板里确认并抄走。
export function isLinkAction(card: Pick<TodayCard, 'kind'>, a: Pick<TodayAction, 'id'>): boolean {
  if (a.id === 'diff' || a.id === 'open') return true
  return card.kind === 'caller.token_expiring' && a.id === 'rotate'
}

// 纯跳转 / 展开类操作：不进撤销窗口、不记审计。
export function isLocalAction(card: Pick<TodayCard, 'kind'>, a: TodayAction): boolean {
  return isLinkAction(card, a) || a.id === 'reply' || a.id === 'rerun'
}

// 卡片标题的跳转目标（design §6）：会话类 → 工作台；工作项 → Works 抽屉；plan → 详情；job → 详情。
export function cardLink(card: TodayCard): string {
  const r = card.refs
  switch (card.kind) {
    case 'relay':
    case 'acp_reply':
    case 'permission':
    case 'interaction':
      if (r.thread_id) return `/workbench?thread=${encodeURIComponent(r.thread_id)}`
      if (r.job_id) return `/jobs/${encodeURIComponent(r.job_id)}`
      break
    case 'review':
    case 'approval':
    case 'job.failed':
    case 'job.child_wake_failed':
      if (r.job_id) return `/jobs/${encodeURIComponent(r.job_id)}`
      break
    case 'work':
    case 'suggestion':
    case 'merge':
      if (r.work_item_id) return `/work?id=${encodeURIComponent(r.work_item_id)}`
      break
    case 'stage':
      // 流程「等我」卡（评审等人批准 / 门禁判不了 / 验证失败）：点标题进流程详情页（设计 2026-12-03 §4.4）；
      // 没有流程 id（老服务端 / 异常卡）时退回工作项抽屉。
      if (r.work_item_id) return flowLink(r.work_item_id)
      break
    case 'team':
      // 团队「等我」卡（计划 2026-11-26 §2.6）：三种 subtype 都打开这个团队的时间线
      return r.team_id ? `/team?id=${encodeURIComponent(r.team_id)}` : '/team'
    case 'thread.limited':
    case 'thread.dropped':
      // 外部线程「等我」卡：线程没有自己的页面，打开它所属的工作项（动作 open 带同一条路径）
      if (r.work_item_id) return `/work?id=${encodeURIComponent(r.work_item_id)}`
      break
    case 'capture':
      return CAPTURE_BOX_LINK
    case 'mail_held':
      // 信箱「信件待指派」汇总卡（gofer 信箱 M7）：没人接收的信件在信箱的待指派页签里改投 / 撤回
      return MAIL_HELD_LINK
    case 'mail_notice':
      // 系统通知汇总卡：通知是已送达的信，在信箱里打开即标记已读
      return '/mail'
    case 'worker_enroll':
      // worker 自助注册：卡片的唯一动作就是跳 Runners 页的「待接受」区
      return ENROLLMENTS_LINK
    case 'seat_schedule':
      // 没人能收的 seat 定时消息已排队：主动作带 value=/workbench?seat=<id>，未知时也定位到那个座位
      return r.seat_id ? `/workbench?seat=${encodeURIComponent(r.seat_id)}` : '/workbench'
    case 'schedule.paused':
      // 被自动暂停的定时任务：动作里带 value=/schedules，未知时也回到定时页
      return '/schedules'
    case 'schedule.receipt_missing':
      // 巡检没报回执（设计 2026-12-04 §R3）：回定时页，展开那一条看运行历史
      return '/schedules'
    case 'caller.token_expiring':
      // 设计 2026-11-14 §4：调用方页能看到到期 / 最近使用，并在那里轮换。
      return '/settings/callers'
    case 'server.health':
      // 设计 2026-11-14 §5：自检项与它的连续失败数在设置的自检页。
      return '/settings/health'
    case 'decision':
    case 'plan_blocked':
    // 观察期到期卡：卡片标题与 action open 都回计划详情（value 带 /plans/<id>）
    case 'plan.watch_due':
    case 'todo_awaiting_merge':
    // agent 自报需要人 / 需要返工的 todo（internal/today/self_report.go）：同样回计划详情，
    // 没有计划时回 job 详情。
    case 'todo_self_report':
      if (r.plan_id) return `/plans/${encodeURIComponent(r.plan_id)}`
      if (r.job_id) return `/jobs/${encodeURIComponent(r.job_id)}`
      break
    case 'memory':
      if (r.tracker_id) {
        const q = new URLSearchParams({ tab: 'memories', memory_scope: 'repo', tracker: r.tracker_id })
        if (r.memory_key) q.set('memory', r.memory_key)
        return `/issues?${q.toString()}`
      }
      break
  }
  if (r.plan_id) return `/plans/${encodeURIComponent(r.plan_id)}`
  return '/today'
}

// 卡片上「跳转类」操作的目标：diff 去 job；open 带站内路径 value（如收集箱）就用它；其余用卡片标题的目标。
export function awaitingMergeLabel(subtype: string | undefined): string {
  const known = ['awaiting_merge', 'pushed', 'delivery_failed', 'discarded', 'merged_unmarked']
  return subtype && known.includes(subtype) ? t(`today.awaitingMerge.${subtype}`) : t('today.kind.todo_awaiting_merge')
}

// selfReportLabel：todo 上 job 自报的结论（subtype）——human 需要你决定、rework 需要返工；
// 没见过的结论退回 kind 文案（理由与需要做的事在卡片摘要里）。
export function selfReportLabel(subtype: string | undefined): string {
  const known = ['human', 'rework']
  return subtype && known.includes(subtype) ? t(`today.selfReport.${subtype}`) : t('today.kind.todo_self_report')
}

export function actionLink(card: TodayCard, a: TodayAction): string {
  if (a.id === 'diff' && card.refs.job_id) return `/jobs/${encodeURIComponent(card.refs.job_id)}`
  // 自检卡的「看详情」：服务端给的 value 是 /settings，具体区块在自检页。
  if (card.kind === 'server.health' && a.id === 'open') return '/settings/health'
  // 到期 token 卡的「轮换」：不在这里换，跳到调用方页并由页面按 ?rotate= 打开那个调用方的轮换
  // 面板（新 token 只在响应里出现一次，人得在面板里看到）。动作没带 id 时退回调用方页。
  if (card.kind === 'caller.token_expiring' && a.id === 'rotate') {
    const id = a.value || card.refs.caller_id || ''
    if (id) return `/settings/callers?rotate=${encodeURIComponent(id)}`
  }
  if (a.id === 'open' && a.value && a.value.startsWith('/') && !a.value.startsWith('//')) return a.value
  return cardLink(card)
}

// toast 文案：「已批准」「已回复」……
export function doneLabel(a: TodayAction, viaAdvice = false): string {
  switch (a.id) {
    case 'reply':
      return t('today.done.reply')
    case 'rerun':
      return t('today.done.rerun')
    case 'ack':
      return t('today.done.ack')
  }
  return viaAdvice ? t('today.done.viaAdvice', { label: a.label }) : t('today.done.plain', { label: a.label })
}

// 明早 9:00（本地时区）——「搁置」不另弹输入，默认搁置到明早。
export function tomorrowNine(now = new Date()): number {
  const d = new Date(now.getFullYear(), now.getMonth(), now.getDate() + 1, 9, 0, 0, 0)
  return Math.floor(d.getTime() / 1000)
}

// todoStatus：带指纹时一并发给服务端（todo 已变则 409 stale_card），没有就与旧调用一致。
function todoStatus(id: string, status: 'done' | 'skipped', fp: string): Promise<unknown> {
  return fp ? updateTodoStatus(id, status, undefined, fp) : updateTodoStatus(id, status)
}

// fpArg 把卡片指纹作为写接口的最后一个实参：没有指纹时什么也不传，调用与旧行为逐字一致（
// 命令行 / 老客户端不受影响）。
function fpArg(fp: string): [string] | [] {
  return fp ? [fp] : []
}

// 把一次卡片操作映射为现有写接口调用。返回的函数同步发起第一个请求（keepalive 包装依赖这一点）。
export function runCardAction(
  card: Pick<TodayCard, 'kind' | 'refs'> & { key?: string; fingerprint?: string },
  a: TodayAction,
  text = '',
): () => Promise<unknown> {
  const r = card.refs
  // 卡片的状态指纹原样带回：状态已变的写接口返回 409 stale_card（动作不执行）。
  // 动作自带指纹的（relay 卡的「已读」，一张卡代表多条 turn）优先用动作上的。
  const fp = a.fingerprint ?? card.fingerprint ?? ''
  switch (card.kind) {
    case 'interaction':
      return () => answerInteraction(r.job_id ?? '', r.interaction_id ?? '', a.id === 'answer' ? a.value ?? '' : text, ...fpArg(fp))
    case 'decision':
      return () => answerDecision(r.decision_id ?? '', a.id === 'answer' ? a.value ?? '' : text, ...fpArg(fp))
    case 'permission':
      // 允许 / 总是允许 / 拒绝 带 value；「附原因拒绝」把输入的原因拼成 deny:<原因>
      return () =>
        answerSessionPermission(r.session_id ?? '', r.decision_id ?? '', a.id === 'answer' ? a.value ?? '' : `deny:${text}`, ...fpArg(fp))
    case 'relay':
      // 「已读」确认这张卡代表的所有未读 turn（同会话只出一张卡）；请求同步发起。
      if (a.id === 'ack') {
        const ids = r.decision_ids?.length ? r.decision_ids : [r.decision_id ?? '']
        return () => Promise.all(ids.map((id) => ackSessionTurn(r.session_id ?? '', id, ...fpArg(fp))))
      }
      return () => saySession(r.session_id ?? '', text, ...fpArg(fp))
    case 'review':
      if (a.id === 'rerun') return () => rejectJob(r.job_id ?? '', text, a.value !== '0', ...fpArg(fp))
      // acceptJob / updatePlan 的指纹不是最后一个可选参数（中间还有 note / days 等），
      // 无指纹时走短签名，调用与旧行为逐字一致。
      return () => (fp ? acceptJob(r.job_id ?? '', undefined, false, fp) : acceptJob(r.job_id ?? ''))
    case 'approval':
      // gofer-9b1b：/v1/today/actions 只记审计，批准 / 拒绝要直接调 job 接口。拒绝理由可空
      // （optional_text），resume 恒 false——待批的拒绝不续投。
      if (a.id === 'reject') return () => rejectJob(r.job_id ?? '', text.trim(), false, ...fpArg(fp))
      if (a.id === 'approve') return () => approveJob(r.job_id ?? '', ...fpArg(fp))
      break
    case 'work': {
      const id = r.work_item_id ?? ''
      if (a.id === 'report') return () => requestWorkReport(id)
      if (a.id === 'park') return () => patchWorkItem(id, { status: 'parked', park_until: tomorrowNine() })
      if (a.id.startsWith('adopt:')) return () => acceptWorkSuggestion(id, a.id.slice(6))
      if (a.id.startsWith('dismiss:')) return () => dismissWorkSuggestion(id, a.id.slice(8))
      // 回复 = 写一条日志；有在线会话时同时经会话送达（web 传话），两个请求同步发起。
      return () => {
        const note = addWorkNote(id, text)
        const msg = r.session_id ? sendSessionMessage(r.session_id, text) : Promise.resolve(null)
        return Promise.all([note, msg])
      }
    }
    case 'suggestion':
      if (a.id === 'dismiss') return () => dismissWorkSuggestion(r.work_item_id ?? '', r.field ?? '')
      return () => acceptWorkSuggestion(r.work_item_id ?? '', r.field ?? '')
    case 'stage': {
      // 流程卡：批准直调批准接口；退回把输入的意见作为理由（服务端要求非空）；
      // orphan 卡（issue 已关闭、流程还在中间）的两个出口是直接完成与放弃流程。
      const id = r.work_item_id ?? ''
      if (a.id === 'stage_approve') return () => stageApprove(id, fp)
      if (a.id === 'stage_back') return () => stageBack(id, text, fp)
      if (a.id === 'stage_finish') return () => stageFinish(id, text, fp)
      if (a.id === 'stage_drop') return () => stageDrop(id, text, fp)
      break
    }
    case 'merge':
      if (a.id === 'dismiss') return () => dismissMergeSuggestion(r.merge_id ?? 0)
      return () => acceptMergeSuggestion(r.merge_id ?? 0)
    case 'todo_awaiting_merge':
      if (a.id === 'todo_done') return () => todoStatus(r.todo_id ?? '', 'done', fp)
      if (a.id === 'todo_skip') return () => todoStatus(r.todo_id ?? '', 'skipped', fp)
      break
    case 'todo_self_report':
      // agent 自报 human / rework 后由人收尾：与待收尾的 todo 同一套（标完成 / 跳过）。
      if (a.id === 'todo_done') return () => todoStatus(r.todo_id ?? '', 'done', fp)
      if (a.id === 'todo_skip') return () => todoStatus(r.todo_id ?? '', 'skipped', fp)
      break
    case 'plan_blocked':
      return () => planResume(r.plan_id ?? '', ...fpArg(fp))
    case 'plan.watch_due': {
      // 观察期到期（internal/inbox/plan_watch.go）：三个动作各自调计划接口。
      // 「再观察」卡片带 value = 默认天数 3，人可以把它改成别的天数（optional_text），
      // 不填就用默认值；原因由服务端保留（不带 reason）。
      const id = r.plan_id ?? ''
      if (a.id === 'extend_watch') {
        const typed = Number(text.trim())
        const days = Number.isFinite(typed) && typed > 0 ? Math.floor(typed) : Number(a.value) || 3
        return () => planPause(id, { days }, ...fpArg(fp))
      }
      if (a.id === 'finish_plan')
        return () => (fp ? updatePlan(id, 'done', undefined, undefined, undefined, fp) : updatePlan(id, 'done'))
      return () => planResume(id, ...fpArg(fp))
    }
    case 'schedule.paused':
      // 设计 2026-11-12 §1：卡片上的唯一写操作是「启用」——沿用现有的启用接口
      // （POST /v1/schedules/{id}/enable，服务端同时清零连续失败数与暂停原因）。
      if (a.id === 'enable') return () => setScheduleEnabled(r.schedule_id ?? '', true, ...fpArg(fp))
      break
    case 'job.failed':
      // 失败/超时 job 卡片的「清理」写个人收件箱状态（POST /v1/inbox/state action=clear），
      // 让「待我决策」与 /inbox 同步隐藏该条目（源变化或手动恢复时再回来）。
      if (a.id === 'clear') {
        const key = card.key || (r.job_id ? `job.terminal:${r.job_id}` : '')
        return () => postInboxState({ action: 'clear', keys: [key] })
      }
      break
  }
  return () => Promise.resolve(null)
}

// settleHidden：重拉 /v1/today 后决定哪些卡继续藏着。
// - 还在撤销窗口或写请求在途（未进 committed）的卡：服务端还返回就继续藏；
// - 写操作已成功（committed 记下了成功时的刷新序号 doneSeq）且这次刷新是在那之后才发起的
//   （doneSeq < seq）：不再藏——服务端没返回就自然消失；还返回（如「已读」后又来新 turn、
//   工作项「回复」/「请求汇报」后仍是等我）就重新显示，不会在这个标签页里永远消失。
// committed 会被就地清理。
export function settleHidden(
  hidden: Set<string>,
  committed: Map<string, number>,
  serverKeys: Set<string>,
  pendingKey: string | undefined,
  seq: number,
): Set<string> {
  const next = new Set<string>()
  for (const k of hidden) {
    const doneSeq = committed.get(k)
    if (doneSeq !== undefined && doneSeq < seq) {
      committed.delete(k)
      continue
    }
    if (serverKeys.has(k) || k === pendingKey) next.add(k)
  }
  for (const k of [...committed.keys()]) {
    if (!next.has(k)) committed.delete(k)
  }
  return next
}

// 「自上次打开」水位只在看过首页之后推进：可见满这么久才算看过。
export const TODAY_SEEN_SEC = 10

// 会在 30 秒内超时的卡不等撤销窗口，立即发送。
export function sendImmediately(card: TodayCard, nowSec: number): boolean {
  return !!card.expires_at && card.expires_at - nowSec < SEND_NOW_WITHIN_SEC
}

// 「g」再「d」全局快捷键（800ms 内），输入框里不触发。
export function createChordDetector(windowMs = 800, now: () => number = () => Date.now()) {
  let gAt: number | null = null
  return (key: string, typing: boolean): boolean => {
    if (typing) return false
    if (key === 'g') {
      gAt = now()
      return false
    }
    const hit = key === 'd' && gAt !== null && now() - gAt <= windowMs
    gAt = null
    return hit
  }
}

export function isTypingTarget(t: EventTarget | null): boolean {
  const el = t as { tagName?: string; isContentEditable?: boolean } | null
  if (!el || !el.tagName) return false
  const tag = el.tagName.toUpperCase()
  return tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT' || !!el.isContentEditable
}

// 「自上次打开」的时间水位：localStorage 记上一次打开首页的时间。
export const LAST_OPEN_KEY = 'gofer.today.lastOpen'
export const INCLUDE_EXEC_KEY = 'gofer.today.includeExec'

export function fmtTokens(n: number): string {
  if (!n) return '0'
  if (n >= 1_000_000) return `${(n / 1_000_000).toFixed(1)}M`
  if (n >= 1_000) return `${(n / 1_000).toFixed(1)}k`
  return String(n)
}
