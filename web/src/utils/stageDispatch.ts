// 流程「交给 agent」（设计 2026-12-03-flows-page-phase2 §4 / §5）的纯逻辑：这一步能派给谁、派出去的
// 请求体怎么拼（任务书 + 补充说明、去向、worktree 的口径）、409 的两种含义（该步已有派发 / 流程已变）、
// 当前步的主按钮、进行中的派发小卡怎么筛、「?dispatch=1」要不要自动开对话框。
// 组件只管渲染与调接口；服务端仍是唯一权威（这里只提前给出可读的提示与注定被拒的按钮）。
import { t } from '../i18n'
import type { StageBrief } from '../api/stage'
import type { Job, MetaAgent, MetaProject, WorkLink, WorkStageView } from '../api/types'
import { isTerminalStatus } from './compare'
import { stageFinished, stageStepLabel } from './stage'

/** 派发的两个去向：新 job / 已有会话。 */
export type StageDispatchTo = 'job' | 'session'

/** stageDestinations：这一步允许的去向（review 只能派 job；verify / done 不派）。 */
export function stageDestinations(step: string): StageDispatchTo[] {
  switch (step) {
    case 'design':
    case 'plan':
    case 'doing':
      return ['job', 'session']
    case 'review':
      return ['job']
    default:
      return []
  }
}

/** stageDispatchable：这一步能不能交给 agent（verify 走验证运行，done 没有活）。 */
export function stageDispatchable(step: string): boolean {
  return stageDestinations(step).length > 0
}

/** stageWorktreeOffered：worktree 开关只给 doing 步——其它步的文档要提交在当前分支上。 */
export function stageWorktreeOffered(step: string): boolean {
  return step === 'doing'
}

/** stageWorktreeDefault：small 流程的 doing 默认开 worktree（实施可以直接并回），其余默认关。 */
export function stageWorktreeDefault(step: string, template: string): boolean {
  return step === 'doing' && template === 'small'
}

/** StageDispatchForm：对话框里的全部输入（文本框内容与控件值都按 string 存，提交前再收口）。 */
export interface StageDispatchForm {
  /** 服务端给的任务书全文，可编辑 */
  text: string
  /** 追加在任务书末尾的一两句补充说明 */
  extra: string
  to: StageDispatchTo
  agent: string
  model: string
  runner: string
  timeoutSec: string
  worktree: boolean
  sessionId: string
}

export const EMPTY_STAGE_DISPATCH_FORM: StageDispatchForm = {
  text: '',
  extra: '',
  to: 'job',
  agent: '',
  model: '',
  runner: '',
  timeoutSec: '',
  worktree: false,
  sessionId: '',
}

/**
 * stageDispatchText：实际派出去的正文 = 编辑后的任务书全文 + 补充说明（空行隔开）。
 * 服务端会 trim 掉首尾空白，这里先收一次，免得提交一串只有空白的内容。
 */
export function stageDispatchText(text: string, extra: string): string {
  const base = (text ?? '').replace(/\s+$/, '')
  const add = (extra ?? '').trim()
  return add ? `${base}\n\n${add}` : base.trim()
}

export interface StageDispatchBuild {
  req: {
    step: string
    expect?: string
    text: string
    to: StageDispatchTo
    job?: { agent: string; model?: string; runner?: string; timeout_sec?: number; worktree?: boolean }
    session_id?: string
    again?: boolean
  } | null
  error: string
}

/**
 * buildStageDispatchRequest：把表单收成 POST /v1/work-items/{id}/stage/dispatch 的正文。
 * 缺必填项（正文 / agent / 会话）与这一步不支持的动向都在本地拦下，不发请求。
 * worktree 只在 doing 步带上（其余步即使表单里是勾上的也不发）。
 */
export function buildStageDispatchRequest(
  step: string,
  expect: string,
  f: StageDispatchForm,
  opts: { again?: boolean } = {},
): StageDispatchBuild {
  const text = stageDispatchText(f.text, f.extra)
  if (!text) return { req: null, error: t('flows.dispatch.err.emptyText') }
  if (!stageDestinations(step).includes(f.to)) return { req: null, error: t('flows.dispatch.err.to', { step: stageStepLabel(step) }) }
  const req: StageDispatchBuild['req'] = { step, text, to: f.to }
  if (expect.trim()) req.expect = expect.trim()
  if (opts.again) req.again = true
  if (f.to === 'session') {
    const sid = (f.sessionId ?? '').trim()
    if (!sid) return { req: null, error: t('flows.dispatch.err.session') }
    req.session_id = sid
    return { req, error: '' }
  }
  const agent = (f.agent ?? '').trim()
  if (!agent) return { req: null, error: t('flows.dispatch.err.agent') }
  const job: NonNullable<StageDispatchBuild['req']>['job'] = { agent }
  const model = (f.model ?? '').trim()
  if (model) job.model = model
  const runner = (f.runner ?? '').trim()
  if (runner) job.runner = runner
  const timeout = Number.parseInt((f.timeoutSec ?? '').trim(), 10)
  if (Number.isFinite(timeout) && timeout > 0) job.timeout_sec = timeout
  if (stageWorktreeOffered(step) && f.worktree) job.worktree = true
  req.job = job
  return { req, error: '' }
}

/** StageDispatchErrorKind：派发被拒的几种含义（界面按种类给不同的出口）。 */
export type StageDispatchErrorKind = 'busy' | 'stale' | 'forbidden' | 'other'

export interface StageDispatchErrorView {
  kind: StageDispatchErrorKind
  text: string
  /** busy 时是那一个还在跑的 job */
  jobId: string
}

export interface StageDispatchErrorLike {
  status?: number
  message?: string
  detail?: string
  errCode?: string
  body?: unknown
}

/** jobIdOfBody：409 带 job_id = 该步已有未结束的派发（要 again 才放行）。 */
function jobIdOfBody(body: unknown): string {
  const b = (body ?? {}) as { job_id?: unknown }
  return typeof b.job_id === 'string' ? b.job_id.trim() : ''
}

/**
 * stageDispatchErrorView：把派发的失败翻成界面上的几种出路——
 * 409 带 job_id：已有 job 在做这一步（显示它 + 「再派一个」）；
 * 其余 409：流程变了（stale_card 指纹过期、该步已不是当前步、流程已结束），一律提示重新取任务书；
 * 403：没有派活的权限；其余用服务端的 detail / message。
 */
export function stageDispatchErrorView(e: unknown): StageDispatchErrorView {
  const x = (e ?? {}) as StageDispatchErrorLike
  if (x.status === 409) {
    const jobId = jobIdOfBody(x.body)
    if (jobId) return { kind: 'busy', text: t('flows.dispatch.busy', { job: jobId }), jobId }
    return { kind: 'stale', text: t('flows.dispatch.stale'), jobId: '' }
  }
  if (x.status === 403) return { kind: 'forbidden', text: t('flows.dispatch.err.forbidden'), jobId: '' }
  const detail = (x.detail ?? '').trim()
  const message = (x.message ?? '').trim()
  const text = detail ? t('flows.dispatch.err.failed', { reason: detail }) : message || t('flows.dispatch.err.failedPlain')
  return { kind: 'other', text, jobId: '' }
}

/** StageActionKind：当前步主按钮的种类（各自走不同的接口）。 */
export type StageActionKind = 'dispatch' | 'review' | 'plan' | 'verify'

/** StageAction：当前步的一个主按钮。kind 决定点下去做什么，plan 时带计划 id。 */
export interface StageAction {
  kind: StageActionKind
  step: string
  label: string
  planId?: string
  planTitle?: string
}

export interface StageActionSet {
  actions: StageAction[]
  /** 没有按钮时的原因（目前只有 verify：服务端没给验证模板） */
  note: string
}

export interface StageActionOpts {
  /** 工作项关联的计划（doing 步每个计划一个「派发计划」） */
  plans?: Array<{ id: string; title?: string }>
  /** 当前步的任务书：verify 的按钮要它的 workflow（undefined = 还没读到） */
  brief?: StageBrief | null
  /** 能不能派 job（job.submit）：不能时派活的入口不摆出来（verify / 计划派发不受影响） */
  canDispatch?: boolean
}

/**
 * stageActions：当前步的主按钮（设计 §4）。按步的性质给不同的动作，不是每步都派 agent：
 * design / plan 派任务书，review 派评审 job，doing 有计划时派计划、没计划时派任务书，
 * verify 跑验证模板（参数取任务书里的 workflow，前端不拼），done 没有按钮。
 */
export function stageActions(v: Pick<WorkStageView, 'step' | 'status'>, opts: StageActionOpts = {}): StageActionSet {
  if (stageFinished(v)) return { actions: [], note: '' }
  const canDispatch = opts.canDispatch !== false
  const step = v.step
  switch (step) {
    case 'design':
      if (!canDispatch) return { actions: [], note: '' }
      return { actions: [{ kind: 'dispatch', step, label: t('flows.action.design') }], note: '' }
    case 'review':
      if (!canDispatch) return { actions: [], note: '' }
      return { actions: [{ kind: 'review', step, label: t('flows.action.review') }], note: '' }
    case 'plan':
      if (!canDispatch) return { actions: [], note: '' }
      return { actions: [{ kind: 'dispatch', step, label: t('flows.action.plan') }], note: '' }
    case 'doing': {
      const plans = opts.plans ?? []
      if (plans.length > 0) {
        return {
          actions: plans.map((p) => ({
            kind: 'plan' as const,
            step,
            label: t('flows.action.planRun', { plan: p.title || p.id }),
            planId: p.id,
            planTitle: p.title ?? '',
          })),
          note: '',
        }
      }
      if (!canDispatch) return { actions: [], note: '' }
      return { actions: [{ kind: 'dispatch', step, label: t('flows.action.doing') }], note: '' }
    }
    case 'verify': {
      // 还没读到任务书时先不给结论（别闪一下「没有验证模板」）
      if (opts.brief === undefined) return { actions: [], note: '' }
      if (!opts.brief?.workflow?.template) return { actions: [], note: t('flows.action.verifyNoWorkflow') }
      return { actions: [{ kind: 'verify', step, label: t('flows.action.verify') }], note: '' }
    }
    default:
      return { actions: [], note: '' }
  }
}

/** StageDispatchJobRow：进行中的派发小卡一行。 */
export interface StageDispatchJobRow {
  id: string
  agent: string
  status: string
  startedAt: number
}

/**
 * inflightDispatches：这一步正在进行中的派发 job（与服务端判「重复派发」的口径一致）：
 * 工作项里 role = 步名的 job 链接、链接时间不早于进入该步的时间、job 还没到终态。
 * jobs 是这些 job id 的当前状态（读不到的 id 直接跳过）。
 */
export function inflightDispatches(
  links: readonly WorkLink[] | undefined,
  step: string,
  stepEnteredAt: number,
  jobs: Record<string, Pick<Job, 'status'> & { agent?: string; started_at?: number }>,
): StageDispatchJobRow[] {
  const out: StageDispatchJobRow[] = []
  const seen = new Set<string>()
  for (const l of links ?? []) {
    if (l.kind !== 'job') continue
    if ((l.role ?? '') !== step) continue
    const id = (l.ref ?? '').trim()
    if (!id || seen.has(id)) continue
    if ((l.created_at ?? 0) < stepEnteredAt) continue
    const job = jobs[id]
    if (!job || isTerminalStatus(job.status)) continue
    seen.add(id)
    out.push({ id, agent: job.agent ?? '', status: job.status, startedAt: job.started_at ?? l.created_at ?? 0 })
  }
  return out
}

/** stageDispatchJobIds：要读状态的 job id（上面那条筛选的轻量版，先取 id 再批量读 job）。 */
export function stageDispatchJobIds(links: readonly WorkLink[] | undefined, step: string, stepEnteredAt: number): string[] {
  const out: string[] = []
  for (const l of links ?? []) {
    if (l.kind !== 'job' || (l.role ?? '') !== step) continue
    const id = (l.ref ?? '').trim()
    if (!id || out.includes(id)) continue
    if ((l.created_at ?? 0) < stepEnteredAt) continue
    out.push(id)
  }
  return out
}

/**
 * stageAgentOptions：派活时能选的 agent —— 项目 allowed_agents（空白名单 = 不限）内，再去掉只能
 * 交互启动的 agent（与新建 job 页同一条反闸：裸启动会把 prompt 静默丢掉，服务端也会拒）。
 */
export function stageAgentOptions(agents: readonly MetaAgent[] | undefined, project: MetaProject | undefined): MetaAgent[] {
  const allowed = project?.allowed_agents ?? []
  const set = allowed.length > 0 ? new Set(allowed) : null
  return (agents ?? [])
    .filter((a) => !set || set.has(a.key))
    .filter((a) => a.batch === true || (a.batch === undefined && !a.interactive))
    .sort((a, b) => a.key.localeCompare(b.key))
}

/** DISPATCH_QUERY 是新建流程「立即交给 agent」带过来的查询参数（详情页据此自动开一次对话框）。 */
export const DISPATCH_QUERY = 'dispatch'

/** dispatchQueryRequested：?dispatch=1 / true / yes 都算。 */
export function dispatchQueryRequested(raw: unknown): boolean {
  const v = Array.isArray(raw) ? raw[0] : raw
  if (typeof v !== 'string') return false
  return ['1', 'true', 'yes'].includes(v.trim().toLowerCase())
}

/** withoutDispatchQuery：去掉 ?dispatch（开过对话框后把它从地址里摘掉，刷新不会又弹）。 */
export function withoutDispatchQuery<Q extends Record<string, unknown>>(query: Q): Q {
  const out: Record<string, unknown> = {}
  for (const [k, v] of Object.entries(query)) {
    if (k === DISPATCH_QUERY) continue
    out[k] = v
  }
  return out as Q
}

/**
 * shouldAutoDispatch：这次要把对话框自动打开吗——地址带 ?dispatch=1、流程在读、这一步能派，
 * 而且这次进场还没开过（只开一次）。
 */
export function shouldAutoDispatch(
  raw: unknown,
  v: Pick<WorkStageView, 'step' | 'status'> | null | undefined,
  opened: boolean,
): boolean {
  if (opened || !v) return false
  if (!dispatchQueryRequested(raw)) return false
  if (stageFinished(v)) return false
  return stageDispatchable(v.step)
}

// briefRefreshAction decides what a freshly fetched task book does to the dialog's text box.
// The flow detail page re-fetches the brief on every change of the work item (a session's
// activity, a journal line), so an unchanged gate (same `expect`) must never overwrite what the
// user is typing; a changed gate replaces an untouched text, but only flags an edited one.
//   keep    — same gate: keep the text as it is
//   replace — the gate moved and the text was not edited: load the new task book
//   notify  — the gate moved but the user edited the text: keep it, offer the new one
export function briefRefreshAction(
  prev: { text: string; expect: string } | null,
  formText: string,
  next: { text: string; expect: string },
): 'keep' | 'replace' | 'notify' {
  if (!prev) return 'replace'
  if (prev.expect === next.expect) return 'keep'
  return formText !== prev.text ? 'notify' : 'replace'
}
