// 「新建流程」对话框（设计 2026-12-03-flows-page-phase2-design §3.1）的纯逻辑：表单校验、
// 请求编排（建 issue → 开流程）、失败时保住已建的 issue、详情页地址、搜索候选的展示数据。
// 组件只负责渲染与调 createFlow；服务端仍是唯一权威（这里只提前给出可读的必填提示）。
//
// 提交顺序固定：issue（来源是「新建 issue」时才建）→ 开流程 → 详情页。开流程失败时把已建好的
// issue id 带回去，调用方据此切到「选已有 issue」并选中它，重试不会再建一个 issue。
import { t } from '../i18n'
import type { TrackerIssue, TrackerRepo, WorkItem, WorkStageView } from '../api/types'
import type { StartFlowOnItemRequest, StartFlowRequest } from '../api/stage'
import { buildNewIssueRequest, type NewIssueRequest } from './dispatch'

/** 流程的来源：新建 issue（默认）/ 选已有 issue / 已有工作项。 */
export type FlowSource = 'new' | 'issue' | 'item'

/** 内置流程模板：feature（六步，默认）/ small（三步）。 */
export type FlowTemplate = 'feature' | 'small'

/** 开始后：停在第一步（默认）/ 立即交给 agent（二期再打开派活对话框，先只带 ?dispatch=1）。 */
export type FlowAfter = 'stop' | 'dispatch'

export const FLOW_SOURCES: readonly FlowSource[] = ['new', 'issue', 'item']
export const FLOW_TEMPLATES: readonly FlowTemplate[] = ['feature', 'small']
export const FLOW_AFTERS: readonly FlowAfter[] = ['stop', 'dispatch']

export interface FlowCreateForm {
  source: FlowSource
  /** 项目（来源是已有工作项时取自工作项本身，可留空） */
  project: string
  /** 仓库子目录（相对项目根）；项目根仓库时留空 */
  repo: string
  /** 新建 issue 时的 tracker 仓库 */
  trackerId: string
  /** issue id：来源「选已有 issue」时是选中的那个；「新建 issue」建好后就填在这里 */
  issueId: string
  /** 来源「已有工作项」时选中的工作项 */
  workItemId: string
  /** 新建 issue 的标题（必填） */
  title: string
  /** 新建 issue 的描述（可选） */
  description: string
  template: FlowTemplate
  after: FlowAfter
}

/** EMPTY_FLOW_CREATE_FORM：新对话框的初值（来源默认「新建 issue」、模板 feature、停在第一步）。 */
export const EMPTY_FLOW_CREATE_FORM: FlowCreateForm = {
  source: 'new',
  project: '',
  repo: '',
  trackerId: '',
  issueId: '',
  workItemId: '',
  title: '',
  description: '',
  template: 'feature',
  after: 'stop',
}

/** 新建 issue 的优先级 / 类型用默认值（对话框不展开这两个字段）。 */
export const FLOW_ISSUE_PRIORITY = '2'
export const FLOW_ISSUE_TYPE = 'task'

/** relativeRepo：仓库子目录必须是项目根的相对路径（绝对路径服务端会拒）。 */
export function relativeRepo(raw: string): string {
  const v = (raw ?? '').trim().replace(/^\.\//, '')
  if (v === '' || v.startsWith('/') || v.startsWith('\\') || /^[A-Za-z]:/.test(v) || v.startsWith('~')) return ''
  return v
}

// issueBody：来源「新建 issue」时发给 POST /v1/tracker/repos/{id}/issues 的正文。
// 只有带 id 前缀的仓库能建 issue（buildNewIssueRequest 同一口径）。
export function issueBody(f: FlowCreateForm, repos: readonly TrackerRepo[] | undefined): { req: NewIssueRequest | null; error: string } {
  return buildNewIssueRequest(
    {
      trackerId: f.trackerId,
      title: f.title,
      description: f.description,
      priority: FLOW_ISSUE_PRIORITY,
      type: FLOW_ISSUE_TYPE,
    },
    [...(repos ?? [])],
  )
}

/**
 * validateFlowCreate：提交前的必填与格式校验，返回错误文案（空串 = 可以提交）。
 * 项目对「新建 issue」「选已有 issue」是必填（服务端按项目判范围）；来源是已有工作项时项目
 * 取自工作项本身，这里不拦。
 */
export function validateFlowCreate(f: FlowCreateForm, repos: readonly TrackerRepo[] | undefined): string {
  if (!(FLOW_TEMPLATES as readonly string[]).includes(f.template)) return t('flows.create.err.template')
  const repo = (f.repo ?? '').trim()
  if (repo !== '' && relativeRepo(repo) === '') return t('flows.create.err.repo')
  switch (f.source) {
    case 'new':
      if (!f.project.trim()) return t('flows.create.err.project')
      if (f.issueId.trim()) return '' // 上次已建好 issue：重试走「选已有 issue」，不再建
      return issueBody(f, repos).error
    case 'issue':
      if (!f.project.trim()) return t('flows.create.err.project')
      if (!f.issueId.trim()) return t('flows.create.err.issue')
      return ''
    case 'item':
      if (!f.workItemId.trim()) return t('flows.create.err.workItem')
      return ''
    default:
      return t('flows.create.err.source')
  }
}

/** 开流程要调的两个接口（调用方注入，便于测试编排）。 */
export interface FlowCreateDeps {
  /** 已登记仓库：新建 issue 前校验仓库可写 */
  repos: readonly TrackerRepo[]
  createIssue: (trackerId: string, body: NewIssueRequest) => Promise<{ issue?: { id?: string } }>
  startByIssue: (req: StartFlowRequest) => Promise<WorkStageView>
  startOnItem: (id: string, req: StartFlowOnItemRequest) => Promise<WorkStageView>
}

export interface FlowCreateResult {
  ok: boolean
  /** 失败原因（已本地化） */
  error: string
  /** 这次调用新建出来的 issue id（开流程失败时非空）：调用方切到「选已有 issue」并选中它 */
  issueId: string
  /** 开成功的流程 id（就是工作项 id） */
  workItemId: string
}

function reasonOf(e: unknown): string {
  const x = e as { detail?: string; message?: string } | null
  const detail = (x?.detail ?? '').trim()
  if (detail) return detail
  if (e instanceof Error && e.message) return e.message
  return String(e ?? '')
}

/**
 * createFlow：按表单把流程开出来。失败时：
 * - 建 issue 失败：不碰流程，error 给原因；
 * - 开流程失败：error 给原因，issueId 带回刚建好的 issue（表单据此切来源、重试不重复建）。
 * f.issueId 已经有值（上次建好但开流程失败）时不再建 issue。
 */
export async function createFlow(deps: FlowCreateDeps, f: FlowCreateForm): Promise<FlowCreateResult> {
  const bad = validateFlowCreate(f, deps.repos)
  if (bad) return { ok: false, error: bad, issueId: '', workItemId: '' }

  let issueId = f.issueId.trim()
  let created = ''
  if (f.source === 'new') {
    if (!issueId) {
      const built = issueBody(f, deps.repos)
      if (!built.req) return { ok: false, error: built.error, issueId: '', workItemId: '' }
      let resp: { issue?: { id?: string } }
      try {
        resp = await deps.createIssue(f.trackerId.trim(), built.req)
      } catch (e) {
        return { ok: false, error: t('flows.create.err.issueFailed', { reason: reasonOf(e) }), issueId: '', workItemId: '' }
      }
      issueId = (resp?.issue?.id ?? '').trim()
      if (!issueId) {
        return { ok: false, error: t('flows.create.err.issueNoId'), issueId: '', workItemId: '' }
      }
      created = issueId
    }
  }

  const repo = relativeRepo(f.repo)
  let view: WorkStageView
  try {
    if (f.source === 'item') {
      view = await deps.startOnItem(f.workItemId.trim(), { template: f.template, repo })
    } else {
      const req: StartFlowRequest = { issue: issueId, template: f.template }
      if (f.project.trim()) req.project = f.project.trim()
      // 新建 issue 时用表单标题（issue 自己的标题就是工作项标题的候选）；选已有 issue 时让服务端取 issue 标题
      if (created && f.title.trim()) req.title = f.title.trim()
      if (repo) req.repo = repo
      view = await deps.startByIssue(req)
    }
  } catch (e) {
    return { ok: false, error: t('flows.create.err.startFailed', { reason: reasonOf(e) }), issueId: created, workItemId: '' }
  }
  const workItemId = (view?.work_item_id ?? '').trim()
  if (!workItemId) return { ok: false, error: t('flows.create.err.noId'), issueId: created, workItemId: '' }
  return { ok: true, error: '', issueId: created, workItemId }
}

/** flowDetailLink：开好流程后跳转的详情页地址；「立即交给 agent」带 ?dispatch=1（二期才处理）。 */
export function flowDetailLink(workItemId: string, after: FlowAfter): string {
  const base = `/flows/${encodeURIComponent(workItemId)}`
  return after === 'dispatch' ? `${base}?dispatch=1` : base
}

/** FlowPickOption：搜索候选的一行（issue / 工作项共用一种渲染）。 */
export interface FlowPickOption {
  value: string
  label: string
  hint: string
}

/** issueOptions：tracker 搜索结果的候选（label 是 issue id，hint 是标题）。 */
export function issueOptions(issues: readonly TrackerIssue[] | undefined): FlowPickOption[] {
  const out: FlowPickOption[] = []
  for (const it of issues ?? []) {
    const id = (it.id ?? '').trim()
    if (!id) continue
    out.push({ value: id, label: id, hint: (it.body?.title ?? '').trim() })
  }
  return out
}

/** workItemOptions：工作项搜索结果的候选（label 是标题，hint 是项目 · 状态）。 */
export function workItemOptions(items: readonly WorkItem[] | undefined): FlowPickOption[] {
  const out: FlowPickOption[] = []
  for (const it of items ?? []) {
    const id = (it.id ?? '').trim()
    if (!id) continue
    out.push({ value: id, label: it.title || id, hint: [it.project_key ?? '', it.status ?? ''].filter(Boolean).join(' · ') })
  }
  return out
}
