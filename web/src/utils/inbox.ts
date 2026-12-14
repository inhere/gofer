// 收件箱分栏的纯函数（页面 views/Inbox.vue 与 store/inbox.ts 共用，单测直接覆盖）。
// 栏位由服务端判定（column），这里只做展示投影：分栏取条目、计数、请求体、本地即时更新。
import type { InboxColumn, InboxItem, InboxResponse, InboxStateAction, InboxStateRequest } from '../api/inbox'
import type { StatusFamily } from './statusFamily'

export const INBOX_COLUMNS: readonly InboxColumn[] = ['action', 'fyi']

export function emptyInbox(): InboxResponse {
  return { columns: { action: [], fyi: [] }, unread: { action: 0, fyi: 0 }, total_unread: 0, generated_at: 0 }
}

// normalizeInbox：容忍缺字段的响应（旧 server / 空栏）——栏位缺失按空列表算。
export function normalizeInbox(data: Partial<InboxResponse> | null | undefined): InboxResponse {
  const cols = data?.columns
  const action: InboxItem[] = cols?.action ?? []
  const fyi: InboxItem[] = cols?.fyi ?? []
  const out: InboxResponse = {
    columns: { action, fyi },
    unread: { action: countUnread(action), fyi: countUnread(fyi) },
    total_unread: 0,
    generated_at: data?.generated_at ?? 0,
  }
  out.total_unread = out.unread.action
  return out
}

export function countUnread(items: readonly InboxItem[]): number {
  return items.filter((it) => it.state === 'unread').length
}

// inboxBadge：顶栏 / 侧栏徽标——只算「要处理」栏的未读（仅知会不进徽标）。
export function inboxBadge(data: InboxResponse | null | undefined): number {
  const n = data?.total_unread
  return typeof n === 'number' && Number.isFinite(n) && n > 0 ? Math.floor(n) : 0
}

// 本栏里已看过（seen）的条目 key：「清理已读」只清这些，不动未读。
export function seenKeys(items: readonly InboxItem[]): string[] {
  return items.filter((it) => it.state === 'seen').map((it) => it.key)
}

export function unreadKeys(items: readonly InboxItem[]): string[] {
  return items.filter((it) => it.state === 'unread').map((it) => it.key)
}

// stateRequest：POST /v1/inbox/state 的请求体。keys 为空就不带（= 按栏批量）；批量总带 column。
export function stateRequest(action: InboxStateAction, opts: { keys?: string[]; column?: InboxColumn } = {}): InboxStateRequest {
  const body: InboxStateRequest = { action }
  if (opts.keys && opts.keys.length > 0) body.keys = [...opts.keys]
  if (opts.column) body.column = opts.column
  return body
}

// applyStateLocally：写成功后立刻改本地列表与计数（随后的重拉会以服务端为准）。
// 与服务端一致：clear 的条目在不显示已清理时从列表里消失，显示时标 cleared；
// seen 不降级 cleared 的条目；restore 把 cleared 变回 seen。
export function applyStateLocally(
  data: InboxResponse,
  action: InboxStateAction,
  opts: { keys?: string[]; column?: InboxColumn; showCleared?: boolean } = {},
): InboxResponse {
  const keys = opts.keys && opts.keys.length > 0 ? new Set(opts.keys) : null
  const hit = (it: InboxItem): boolean => (keys ? keys.has(it.key) : !opts.column || it.column === opts.column)
  const next: InboxResponse = { ...data, columns: { action: [], fyi: [] }, unread: { action: 0, fyi: 0 }, total_unread: 0 }
  for (const col of INBOX_COLUMNS) {
    const out: InboxItem[] = []
    for (const it of data.columns[col] ?? []) {
      let cur = it
      if (hit(it)) {
        if (action === 'seen' && it.state === 'unread') cur = { ...it, state: 'seen' }
        else if (action === 'clear' && it.state !== 'cleared') {
          if (!opts.showCleared) continue
          cur = { ...it, state: 'cleared' }
        } else if (action === 'restore' && it.state === 'cleared') cur = { ...it, state: 'seen' }
      }
      out.push(cur)
    }
    next.columns[col] = out
    next.unread[col] = countUnread(out)
  }
  next.total_unread = next.unread.action
  return next
}

// itemFamily：条目标签的状态族——失败待决定 = fail，仅知会 = idle（不抢注意力），其余要处理 = need。
export function itemFamily(item: Pick<InboxItem, 'kind' | 'column'>): StatusFamily {
  if (item.kind === 'job.failed' || item.kind === 'job.child_wake_failed') return 'fail'
  if (item.column === 'fyi') return 'idle'
  return 'need'
}

// 已知的条目类型（i18n：inbox.kind.<kind>）；不认识的回落 inbox.kind.other。
export const INBOX_KINDS: readonly string[] = [
  'interaction',
  'decision',
  'relay',
  'acp_reply',
  'permission',
  'review',
  'approval',
  'work',
  'suggestion',
  'merge',
  'plan_blocked',
  // 计划观察期到期（internal/inbox/plan_watch.go）：动作 继续 / 再观察 N 天 / 结束 / 打开 plan
  'plan.watch_due',
  'todo_awaiting_merge',
  // 计划 todo 的 job 正常结束后 agent 自报需要人 / 需要返工（internal/today/self_report.go）
  'todo_self_report',
  'memory',
  'capture',
  'mail_held',
  'mail_notice',
  'worker_enroll',
  // 设计 2026-11-12 §1：定时任务连续失败被 gofer 自己暂停（动作：启用 / 打开）
  'schedule.paused',
  // 设计 2026-12-04 §R3：巡检连续几轮没报回执（动作：打开）
  'schedule.receipt_missing',
  // 发往 seat 的定时消息没人能收：去打开那个 seat
  'seat_schedule',
  // 设计 2026-11-14 §4/§5：调用方 token 即将到期（动作：轮换 / 打开）与 server 自检项故障
  'caller.token_expiring',
  'server.health',
  // 流程（stage）：评审等人批准 / 门禁判不了 / 验证运行失败（动作：批准 / 退回 / 打开）
  'stage',
  // 团队（internal/inbox/team_cards.go）：leader 缺评估 / 转发改送 leader / 成员全部离线
  'team',
  // 流程已结束却关不掉的工作项（internal/inbox/work_mirror.go）：关联的 issue 不在 tracker 镜像里
  'work.mirror_missing',
  // 外部线程达每日派送上限、事件保留待处理（internal/inbox/thread_limited.go）
  'thread.limited',
  // 外部线程一批事件派送连续失败被放弃（internal/inbox/thread_dropped.go）
  'thread.dropped',
  'job.terminal',
  'job.failed',
  // 子 job 有结果但回执送不到常驻父 job（父 job 已结束 / 回执过期）
  'job.child_wake_failed',
]

export function kindLabelKey(kind: string): string {
  return INBOX_KINDS.includes(kind) ? `inbox.kind.${kind}` : 'inbox.kind.other'
}

// itemLink：「打开」的站内目标。优先服务端的 deep_link（只收站内路径），否则按 refs / kind 推；没有则空串。
export function itemLink(item: Pick<InboxItem, 'kind' | 'deep_link' | 'refs'>): string {
  const dl = item.deep_link ?? ''
  if (dl.startsWith('/') && !dl.startsWith('//')) return dl
  const refs = item.refs ?? {}
  if (item.kind === 'mail_held') return '/mail?state=held'
  if (item.kind === 'capture') return '/work?tab=capture'
  if (item.kind === 'worker_enroll') return '/runners#enrollments'
  // 被自动暂停的定时任务（设计 2026-11-12 §1）：去定时任务页看看 / 重新启用
  if (item.kind === 'schedule.paused') return '/schedules'
  // 巡检没报回执（设计 2026-12-04 §R3）：去定时任务页看它的运行历史
  if (item.kind === 'schedule.receipt_missing') return '/schedules'
  if (item.kind === 'seat_schedule') {
    // 发往 seat 的定时消息没人能收：工作台名册直接定位到那个座位（与卡片的主动作同一条深链）
    return refs.seat_id ? `/workbench?seat=${encodeURIComponent(refs.seat_id)}` : '/workbench'
  }
  // 设计 2026-11-14 §4/§5：token 到期去调用方页轮换，自检故障去设置的自检页
  if (item.kind === 'caller.token_expiring') return '/settings/callers'
  if (item.kind === 'server.health') return '/settings/health'
  // 流程卡：打开那个工作项的详情（不是只回工作项列表）
  if (item.kind === 'stage' && refs.work_item_id) return `/work?id=${encodeURIComponent(refs.work_item_id)}`
  // 团队卡：打开那个团队的时间线（与卡片的「看详情」动作同一条深链；没带 id 时进团队页自己的空状态）
  if (item.kind === 'team') return refs.team_id ? `/team?id=${encodeURIComponent(refs.team_id)}` : '/team'
  // 外部线程卡：打开线程所属的工作项（线程本身没有页面；没有工作项时不给深链）
  if (item.kind === 'thread.limited' || item.kind === 'thread.dropped') return refs.work_item_id ? `/work?id=${encodeURIComponent(refs.work_item_id)}` : ''
  if (refs.plan_id) return `/plans/${encodeURIComponent(refs.plan_id)}`
  if (refs.job_id) return `/jobs/${encodeURIComponent(refs.job_id)}`
  if (refs.work_item_id) return '/work'
  if (refs.session_id) return '/sessions'
  return ''
}
