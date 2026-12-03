// 「流程」独立页（设计 2026-12-03）的展示逻辑：筛选值 ↔ 请求 / URL、列表行、步骤条、时间线文案。
// 组件只管画，判定都在这里，便于穷举单测。
//
// 筛选口径：后台只认 status=open / done / dropped / all；「等我」「卡住」是进行中的两个子集，
// 请求仍按 open 发（不分页），结果在本地再收一次——与计划页「观察中」同一个做法。
import { t } from '../i18n'
import type { StageHistoryEvent, StagePlanBrief, StageStatus, WorkLink, WorkStageView } from '../api/types'
import type { StartFlowOnItemRequest } from '../api/stage'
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

// ---------------- 轮次（设计 2026-12-03-stage-runs §7） ----------------
// 一个工作项的流程可以开多轮：列表里同一工作项是几行（每行带 run），详情页 ?run= 选看某一轮，
// 历史轮是只读记录（没有门禁、没有操作）。run / runs 由服务端给，前端只透传、不解析指纹。

/** flowRunOf：这一行 / 这一视图是第几轮（旧服务端没有 run 时按第 1 轮）。 */
export function flowRunOf(v: { run?: number }): number {
  const n = Math.floor(Number(v.run ?? 1))
  return Number.isFinite(n) && n > 0 ? n : 1
}

/** flowRunsOf：这个工作项共开过几轮（历史轮视图也带 runs；都没有时按当前轮）。 */
export function flowRunsOf(v: { run?: number; runs?: number }): number {
  const n = Math.floor(Number(v.runs ?? 0))
  const run = flowRunOf(v)
  return Number.isFinite(n) && n > run ? n : run
}

/** flowRunFromQuery：URL 的 ?run= → 轮次；缺省 / 非法 / 0 是当前轮（0）。 */
export function flowRunFromQuery(raw: unknown): number {
  const v = Array.isArray(raw) ? raw[0] : raw
  const n = Math.floor(Number(typeof v === 'string' ? v.trim() : v))
  return Number.isFinite(n) && n > 0 ? n : 0
}

/** flowRunLabel：列表行上的轮次标签（第 1 轮不标，否则每行都多一个没信息的标签）。 */
export function flowRunLabel(run: number): string {
  return flowRunOf({ run }) > 1 ? t('flows.list.run', { run: flowRunOf({ run }) }) : ''
}

/** flowRuns：轮次切换里的全部轮次 1..runs。 */
export function flowRuns(runs: number): number[] {
  const n = Math.max(1, Math.floor(Number(runs) || 1))
  return Array.from({ length: n }, (_, i) => i + 1)
}

/** flowRunOptionLabel：切换里的一项（当前轮括注）。 */
export function flowRunOptionLabel(run: number, runs: number): string {
  return run >= runs ? t('flows.detail.runCurrent', { run }) : t('flows.detail.runOption', { run })
}

/** flowRunQueryValue：切到某轮时 URL 的 ?run= 值；当前轮不带（空串）。 */
export function flowRunQueryValue(run: number, runs: number): string {
  const n = Math.floor(Number(run) || 0)
  if (!Number.isFinite(n) || n <= 0 || n >= runs) return ''
  return String(n)
}

/**
 * flowRowLink：列表行 → 详情。已结束的行总是带上它自己那一轮（归档的更早几轮与当前轮是同一个工作项，
 * 不带 ?run= 会看到别的轮次；列表行没有 `runs`，分不出哪一行才是当前轮，所以当前轮那一行也带上面
 * 参数，结果仍是读当前轮）。进行中的行一定是当前轮，不带参数。
 */
export function flowRowLink(v: Pick<WorkStageView, 'work_item_id' | 'run' | 'status'>): string {
  const base = flowLink(v.work_item_id)
  if (!base) return ''
  const finished = v.status === 'done' || v.status === 'dropped'
  return finished ? `${base}?run=${flowRunOf(v)}` : base
}

/** flowRowKey：列表行的 key——同一工作项重开过流程时是几行，必须带上轮次。 */
export function flowRowKey(v: Pick<WorkStageView, 'work_item_id' | 'run'>): string {
  return `${v.work_item_id}#${flowRunOf(v)}`
}

/** flowHistoricRun：这一轮已经归档（有比它新的轮次）→ 只读查看。 */
export function flowHistoricRun(v: { run?: number; runs?: number }): boolean {
  return flowRunOf(v) < flowRunsOf(v)
}

/**
 * flowRunMatches：链接上的轮次戳（work_links.stage_run）是不是属于这一轮——与服务端
 * jobstore.RunMatches 同一口径：0 是轮次出现之前写的，只算第 1 轮。
 */
export function flowRunMatches(stamp: number | undefined, run: number): boolean {
  const s = Math.floor(Number(stamp ?? 0))
  return s === run || (s === 0 && run === 1)
}

/** flowPlanLinkOf：这一轮的关联计划 id（工作项的 plan 链接里属于该轮的最新一条）；没有时空串。 */
export function flowPlanLinkOf(links: readonly WorkLink[] | undefined, run: number): string {
  let best = ''
  let at = -1
  for (const l of links ?? []) {
    if (l.kind !== 'plan') continue
    const ref = (l.ref ?? '').trim()
    if (!ref || !flowRunMatches(l.stage_run, run)) continue
    const ts = l.created_at ?? 0
    if (ts >= at) {
      at = ts
      best = ref
    }
  }
  return best
}

/**
 * flowRestartConfirm：再开一轮的二次确认文案——说清会开出第几轮、旧轮保留可查、新一轮要重新关联计划。
 */
export function flowRestartConfirm(v: { run?: number; runs?: number }): string {
  const run0 = flowRunOf(v)
  return t('flows.detail.restartConfirm', { run: flowRunsOf(v) + 1, run0 })
}

/**
 * flowRestartRequest：再开一轮的请求体——模板与仓库沿用上一轮（不给就回到模板默认，结果不可预期）。
 */
export function flowRestartRequest(v: Pick<WorkStageView, 'template' | 'repo'>): StartFlowOnItemRequest {
  return { template: v.template, repo: v.repo ?? '' }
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
