// 计划观察期（web 侧）：pause 请求体、状态判定、文案、列表徽标与筛选。纯函数，单测直接覆盖。
// 服务端口径见 docs/reference/http-api.md「Plan watch period」：pause 可带 until / days / reason，
// resume / run 清掉原因与到期时间；到期不会自动恢复，由「等我」的 plan.watch_due 卡问人。
import type { Plan } from '../api/types'
import { t } from '../i18n'

// 观察期只看这三个字段（Plan 上 paused_reason / paused_until 都是 omitempty）。
type WatchFields = Pick<Plan, 'paused' | 'paused_reason' | 'paused_until'>

export interface PauseWatchOptions {
  // 再看的日子（Unix 秒），必须在未来。
  until?: number
  // 从服务端时钟起算的天数，优先于 until（服务端规则）。
  days?: number
  // 三态：undefined = 保留原原因，'' = 清空，其他 = 新原因。
  reason?: string
}

export interface PauseWatchBody {
  until?: number
  days?: number
  reason?: string
}

// pauseBody 组装 POST /v1/plans/{id}/pause 的请求体；undefined = 不带体（= 原来的普通暂停）。
// days 优先于 until：两个都给时只发 days，免得本机时钟与服务端时钟打架。
export function pauseBody(opts: PauseWatchOptions = {}): PauseWatchBody | undefined {
  const body: PauseWatchBody = {}
  const days = Math.floor(Number(opts.days))
  if (Number.isFinite(days) && days > 0) {
    body.days = days
  } else {
    const until = Math.floor(Number(opts.until))
    if (Number.isFinite(until) && until > 0) {
      body.until = until
    }
  }
  // 显式清原因时服务端只认空串，所以这里必须区分 undefined 与 ''。
  if (opts.reason !== undefined) {
    body.reason = opts.reason
  }
  return Object.keys(body).length > 0 ? body : undefined
}

// planWatching：观察中 = 挂起且写了原因或期限。单纯「挂起」（没有 reason / until）不算观察期。
export function planWatching(plan: WatchFields): boolean {
  return !!plan.paused && (!!plan.paused_until || !!(plan.paused_reason ?? '').trim())
}

// planWatchDue：观察期已到——仍在挂起、期限已过（到期不自动恢复，等人在「等我」里决定）。
export function planWatchDue(plan: WatchFields, nowSec: number): boolean {
  const until = plan.paused_until ?? 0
  return !!plan.paused && until > 0 && until <= nowSec
}

// fmtWatchDate：Unix 秒 -> 浏览器本地时区的 YYYY-MM-DD（观察期是给人看的日期，不按服务端时区平移）。
export function fmtWatchDate(sec: number): string {
  const d = new Date(sec * 1000)
  const p = (x: number): string => String(x).padStart(2, '0')
  return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())}`
}

// planWatchText：观察期一句话的三种形态——有原因有日期 / 只有一项 / 已到期。
export function planWatchText(plan: WatchFields, nowSec: number): string {
  if (!planWatching(plan)) {
    return ''
  }
  if (planWatchDue(plan, nowSec)) {
    return t('plans.watch.due')
  }
  const reason = (plan.paused_reason ?? '').trim()
  const until = plan.paused_until ?? 0
  if (until > 0 && reason) {
    return t('plans.watch.untilReason', { date: fmtWatchDate(until), reason })
  }
  if (until > 0) {
    return t('plans.watch.until', { date: fmtWatchDate(until) })
  }
  return t('plans.watch.reason', { reason })
}

// planWatchChip：列表行上的观察徽标；不是观察中的计划返回 null。
// 徽标文案统一「观察中」，到期的那条 due=true（列表用醒目色），完整一句话进 title。
export function planWatchChip(
  plan: WatchFields,
  nowSec: number,
): { label: string; due: boolean; title: string } | null {
  if (!planWatching(plan)) {
    return null
  }
  return { label: t('plans.watch.badge'), due: planWatchDue(plan, nowSec), title: planWatchText(plan, nowSec) }
}

// onlyWatching：列表筛选里的「观察中」——服务端的状态筛选没有这一项，前端按 paused + reason / until 过滤。
export function onlyWatching(plans: readonly Plan[]): Plan[] {
  return plans.filter((p) => planWatching(p))
}

// watchUntilFromDate：日期输入框的值（YYYY-MM-DD）-> 观察时点：浏览器本地当天 09:00。
// 与 CLI `--until <日期>` 的「当天 09:00」一致，只是换成浏览器本地时区。
export function watchUntilFromDate(date: string): number | undefined {
  const m = /^(\d{4})-(\d{2})-(\d{2})$/.exec(date.trim())
  if (!m) {
    return undefined
  }
  const d = new Date(Number(m[1]), Number(m[2]) - 1, Number(m[3]), 9, 0, 0, 0)
  const sec = Math.floor(d.getTime() / 1000)
  return Number.isFinite(sec) ? sec : undefined
}

// watchDateInput：把已有的到期时间填回日期输入框（本地时区 YYYY-MM-DD），没有期限时给空串。
export function watchDateInput(sec: number | undefined): string {
  return sec && sec > 0 ? fmtWatchDate(sec) : ''
}
