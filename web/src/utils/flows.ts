// 「流程」独立页（设计 2026-12-03）的展示逻辑：筛选值 ↔ 请求 / URL、列表行、步骤条、时间线文案。
// 组件只管画，判定都在这里，便于穷举单测。
//
// 筛选口径：后台只认 status=open / done / dropped / all；「等我」「卡住」是进行中的两个子集，
// 请求仍按 open 发（不分页），结果在本地再收一次——与计划页「观察中」同一个做法。
import { t } from '../i18n'
import type { StageHistoryEvent, StagePlanBrief, StageStatus, WorkStageView } from '../api/types'
import { flowAgeSec, flowOverdue } from './flowBoard'
import { stageStepLabel } from './stage'

/** 列表的筛选项：进行中（默认）/ 等我 / 卡住 / 已完成 / 已放弃 / 全部。 */
export type FlowFilter = 'open' | 'waiting' | 'blocked' | 'done' | 'dropped' | 'all'

/** 筛选项的顺序即 chip 的顺序。 */
export const FLOW_FILTERS: readonly FlowFilter[] = ['open', 'waiting', 'blocked', 'done', 'dropped', 'all']

/** flowFilterFromQuery：URL 里的 ?status= → 筛选项；认不得的值回到默认的「进行中」。 */
export function flowFilterFromQuery(raw: unknown): FlowFilter {
  const v = typeof raw === 'string' ? raw.trim() : ''
  return (FLOW_FILTERS as readonly string[]).includes(v) ? (v as FlowFilter) : 'open'
}

/** flowServerStatus：发给服务端的状态（「等我」「卡住」是 open 的两个子集）。 */
export function flowServerStatus(filter: FlowFilter): 'open' | 'done' | 'dropped' | 'all' {
  if (filter === 'waiting' || filter === 'blocked') return 'open'
  return filter
}

/** flowClientFiltered：这个筛选项要不要在本地再收一次（「等我」「卡住」，因此不分页）。 */
export function flowClientFiltered(filter: FlowFilter): boolean {
  return filter === 'waiting' || filter === 'blocked'
}

/** flowFilterLabel：chip 上的文案。 */
export function flowFilterLabel(filter: FlowFilter): string {
  return t(`flows.filter.${filter}`)
}

/** flowMatchesFilter：一行流程是否符合筛选项（「等我」看 waiting，「卡住」看 blocked）。 */
export function flowMatchesFilter(v: Pick<WorkStageView, 'status' | 'waiting'>, filter: FlowFilter): boolean {
  switch (filter) {
    case 'waiting':
      return !!v.waiting
    case 'blocked':
      return v.status === 'blocked'
    case 'open':
      return v.status === 'active' || v.status === 'blocked'
    case 'done':
      return v.status === 'done'
    case 'dropped':
      return v.status === 'dropped'
    default:
      return true
  }
}

/** flowsOf：按筛选项收窄（服务端已按状态筛过的结果再收子集；判定只有 flowMatchesFilter 一处）。 */
export function flowsOf(stages: readonly WorkStageView[], filter: FlowFilter): WorkStageView[] {
  return stages.filter((v) => flowMatchesFilter(v, filter))
}

/**
 * flowPageQuery：筛选项 + 项目 + 搜索 + 分页 → 请求参数。
 * 「等我」「卡住」不分页（请求不带 limit / offset），页面自己在结果里切。
 */
export function flowPageQuery(
  filter: FlowFilter,
  opts: { project?: string; q?: string; offset?: number; limit: number },
): { status: 'open' | 'done' | 'dropped' | 'all'; project?: string; q?: string; limit?: number; offset?: number } {
  const status = flowServerStatus(filter)
  const clientSide = flowClientFiltered(filter)
  return {
    status,
    project: opts.project || undefined,
    q: opts.q || undefined,
    limit: clientSide ? undefined : opts.limit,
    offset: clientSide ? undefined : opts.offset,
  }
}

/** flowClientPage：本地切页（「等我」「卡住」用，服务端不分页）。 */
export function flowClientPage<T>(rows: readonly T[], offset: number, limit: number): T[] {
  const from = Math.max(0, Math.floor(offset))
  return rows.slice(from, from + Math.max(1, Math.floor(limit)))
}

/** flowWaitingCount：侧栏徽标 = 现在在「等我」里的流程数（waiting 非空）。 */
export function flowWaitingCount(stages: readonly WorkStageView[]): number {
  return stages.filter((v) => !!v.waiting).length
}

/** flowLink：流程页的详情地址（流程 id 就是工作项 id）。 */
export function flowLink(id: string | undefined | null): string {
  const v = (id ?? '').trim()
  return v ? `/flows/${encodeURIComponent(v)}` : ''
}

/** flowWaitingLabel：等我的种类（评审等我批准 / 判不了 / 验证失败 / 批注待转交 / issue 已关）。 */
export function flowWaitingLabel(kind: string | undefined | null): string {
  if (!kind) return ''
  return t(`flows.waiting.${kind}`)
}

/** flowPlanProgress：关联计划的进度「done/total」；没有可衡量的条目时不显示。 */
export function flowPlanProgress(plan: StagePlanBrief | undefined | null): string {
  if (!plan || plan.total <= 0) return ''
  return t('flows.list.planProgress', { done: plan.done, total: plan.total })
}

/** flowStatusText：流程自己的状态（进行中 / 阻塞 / 已走完 / 已放弃），不复用 job 的状态文案。 */
export function flowStatusText(status: StageStatus | string | undefined): string {
  return t(`flows.status.${status ?? ''}`)
}

/** flowAge：本步停留的秒数（与工作项流程看板同一个口径）。 */
export function flowAge(stepEnteredAt: number, nowSec: number): number {
  return flowAgeSec(stepEnteredAt, nowSec)
}

/** flowLate：这一步停留过久（阈值与工作项流程看板同一份 FLOW_STALE_DAYS）。 */
export function flowLate(step: string, ageSec: number): boolean {
  return flowOverdue(step, ageSec)
}

/** FlowStep：详情页步骤条上的一格（已过 / 当前 / 阻塞 / 还没到），点它切主体的内容。 */
export interface FlowStepBarCell {
  name: string
  label: string
  state: 'passed' | 'current' | 'blocked' | 'future'
}

/**
 * flowStepBar：详情页页头的步骤条。列的是模板给的整条步骤（自定义模板的步名原样保留）；
 * 已结束的流程整条算已过（与工作项流程条同一个口径，不猜当前步）。
 */
export function flowStepBar(
  v: Pick<WorkStageView, 'steps' | 'step_index' | 'status'>,
): FlowStepBarCell[] {
  const finished = v.status === 'done' || v.status === 'dropped'
  return (v.steps ?? []).map((name, i) => {
    let state: FlowStepBarCell['state'] = 'future'
    if (finished) state = 'passed'
    else if (i < v.step_index) state = 'passed'
    else if (i === v.step_index) state = v.status === 'blocked' ? 'blocked' : 'current'
    return { name, label: stageStepLabel(name), state }
  })
}

/**
 * flowBodyStep：详情页主体显示哪一步的产物——点过的那一步优先（且必须是模板里的步），
 * 否则当前步，已结束的流程落在最后一步。
 */
export function flowBodyStep(
  v: Pick<WorkStageView, 'steps' | 'step' | 'status'>,
  picked: string,
): string {
  const steps = v.steps ?? []
  if (picked && steps.includes(picked)) return picked
  const finished = v.status === 'done' || v.status === 'dropped'
  if (finished) return steps.length ? steps[steps.length - 1] : v.step
  return v.step
}

/** flowEventActor：事件是谁做的——人 / agent 会话（附会话 id）/ 服务端自己。 */
export function flowEventActor(by: string | undefined): string {
  const v = (by ?? '').trim()
  if (!v) return ''
  if (v === 'human') return t('flows.event.byHuman')
  if (v === 'system' || v === 'auto') return t('flows.event.bySystem')
  if (v.startsWith('agent:')) {
    const sid = v.slice('agent:'.length)
    return t('flows.event.byAgent', { session: sid.length > 8 ? sid.slice(0, 8) : sid })
  }
  return v
}

/**
 * flowEventText：时间线一条的文字。解析不了的行（kind other）用日志原文，不丢；
 * 有原因的（退回 / 卡住 / 放弃 / 直接完成）把原因接在后面。
 */
export function flowEventText(e: StageHistoryEvent): string {
  const step = (name?: string): string => (name ? stageStepLabel(name) : '')
  const withReason = (base: string, reason?: string): string => {
    const r = (reason ?? '').trim()
    return r ? t('flows.event.withReason', { text: base, reason: r }) : base
  }
  switch (e.kind) {
    case 'start':
      return t('flows.event.start', { step: step(e.to || e.step) })
    case 'step':
      return t('flows.event.step', { from: step(e.from), to: step(e.to) })
    case 'finished':
      return withReason(t('flows.event.finished', { from: step(e.from) }), e.reason)
    case 'back':
      return withReason(t('flows.event.back', { from: step(e.from), to: step(e.to) }), e.reason)
    case 'approve':
      return t('flows.event.approve', { step: step(e.step) })
    case 'gate':
      return t('flows.event.gate', { step: step(e.step), text: e.text ?? '' })
    case 'blocked':
      return withReason(t('flows.event.blocked', { step: step(e.step) }), e.reason)
    case 'dropped':
      return withReason(t('flows.event.dropped', { step: step(e.step) }), e.reason)
    case 'level':
      return t('flows.event.level', { from: e.from ?? '', to: e.to ?? '' })
    case 'doc_linked':
      return e.text || t('flows.event.docLinked')
    case 'feedback':
      return e.text || t('flows.event.feedback')
    case 'dispatch':
      return e.job ? t('flows.event.dispatchJob', { job: e.job }) : t('flows.event.dispatchSession', { session: e.session ?? '' })
    default:
      return e.text || t('flows.event.other')
  }
}

/** flowEventKind：时间线每条的类别标签（门禁 / 退回 / 批准…）。 */
export function flowEventKind(e: StageHistoryEvent): string {
  return t(`flows.event.kind.${e.kind}`)
}

/** flowEventLink：事件可以点开时的目标（派活：job 详情 / 会话）；其余为空串。 */
export function flowEventLink(e: StageHistoryEvent): string {
  if (e.kind !== 'dispatch') return ''
  if (e.job) return `/jobs/${encodeURIComponent(e.job)}`
  return e.session ? `/sessions?sid=${encodeURIComponent(e.session)}` : ''
}

/** flowEndEvent：流程结束的那条（直接完成 / 放弃），详情页的「结束原因」取自它。 */
export function flowEndEvent(events: readonly StageHistoryEvent[]): StageHistoryEvent | null {
  for (let i = events.length - 1; i >= 0; i--) {
    const k = events[i].kind
    if (k === 'finished' || k === 'dropped') return events[i]
  }
  return null
}
