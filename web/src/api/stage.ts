// 流程推进（stage）的接口（docs/reference/http-api.md「流程推进（stage）」）：
// GET 一个工作项的流程（当前步的门禁实时求值），以及 done / back / approve / level 四个写接口。
// 开始 / 放弃流程由命令行做（`gofer stage start` / `drop`），控制台只显示与推进已有的流程。
import { request } from './client'
import type { StageActionResult, StageFeedbackResult, StageGate, StageHistoryResp, StageLevel, WorkStageView, WorkStagesResp } from './types'

const base = (id: string): string => `/v1/work-items/${encodeURIComponent(id)}/stage`

// expectBody：带指纹时请求体是 {expect}，否则不带体（与旧行为一致）。
function expectBody(expect: string): { headers?: Record<string, string>; body?: string } {
  return expect ? { headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ expect }) } : {}
}

// isStaleCard：动作带的指纹已过期（状态在卡片 / 视图渲染后变了）——服务端 409 + code stale_card，
// 此时什么都没写，调用方提示「状态已变，已刷新」并重拉。
export function isStaleCard(e: unknown): boolean {
  const x = e as { status?: number; errCode?: string } | null
  return !!x && x.status === 409 && x.errCode === 'stale_card'
}

// listWorkStages 是流程列表（流程页与工作项页的流程看板共用）。只给 project 时是旧行为：所有
// 进行中的流程（工作项列表里不带标题，由调用方按 id 关联），不分页、不带门禁。
// 新版服务端接受 status（open 默认 / done / dropped / all）、q（标题子串）、limit / offset，
// 并在响应里给 total；旧调用 listWorkStages(project) 照常可用。
export type StageListStatus = 'open' | 'done' | 'dropped' | 'all'

export interface ListWorkStagesOpts {
  project?: string
  status?: StageListStatus
  q?: string
  limit?: number
  offset?: number
}

export function listWorkStages(projectOrOpts: string | ListWorkStagesOpts = {}): Promise<WorkStagesResp> {
  const opts: ListWorkStagesOpts = typeof projectOrOpts === 'string' ? { project: projectOrOpts } : projectOrOpts
  const qs: string[] = []
  const put = (key: string, value: string): void => {
    if (value) qs.push(`${key}=${encodeURIComponent(value)}`)
  }
  put('project', opts.project ?? '')
  put('status', opts.status ?? '')
  put('q', opts.q ?? '')
  if (opts.limit !== undefined && opts.limit > 0) put('limit', String(opts.limit))
  if (opts.offset !== undefined && opts.offset > 0) put('offset', String(opts.offset))
  return request<WorkStagesResp>(`/v1/work-items/stages${qs.length ? `?${qs.join('&')}` : ''}`)
}

// getStageHistory 是流程的时间线（按时间正序：开始、每次换步、退回带原因、批准、门禁失败、卡住、
// 结束 / 放弃），读的是工作项的 stage 日志。没有流程时 404。
// run 指定第几轮（缺省 / 0 = 当前轮）：同一工作项重开过流程时每轮各有自己的时间线。
export function getStageHistory(id: string, run = 0): Promise<StageHistoryResp> {
  return request<StageHistoryResp>(`${base(id)}/history${runQuery(run)}`)
}

// runQuery 是只读接口的 ?run=（0 / 负数 = 当前轮，不带参数）。
function runQuery(run: number): string {
  return Number.isFinite(run) && Math.floor(run) > 0 ? `?run=${Math.floor(run)}` : ''
}

// getWorkStage：工作项没有进行中的流程（或不存在）时 404。run 指定第几轮（缺省 / 0 = 当前轮）：
// 历史轮返回归档行的只读视图（没有 gate，任何写接口 409 过期），那一轮不存在时 404。
export function getWorkStage(id: string, run = 0): Promise<WorkStageView> {
  return request<WorkStageView>(`${base(id)}${runQuery(run)}`)
}

// stageDone 求值当前步的门禁：advanced=false 不是错误，gate.missing 说还缺什么，流程停在原步。
export function stageDone(id: string, expect = ''): Promise<StageActionResult> {
  return request<StageActionResult>(`${base(id)}/done`, { method: 'POST', ...expectBody(expect) })
}

// stageBack 退回上一步，必须带理由（服务端空理由 400、已在第一步 400）。
export function stageBack(id: string, reason: string, expect = ''): Promise<WorkStageView> {
  return request<WorkStageView>(`${base(id)}/back`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(expect ? { reason, expect } : { reason }),
  })
}

// stageApprove 是人对当前步的批准：review 的门禁就是这次批准，判不了的门禁（needs_human）被放行。
// 服务端只认人的凭据，其他情况 403。
export function stageApprove(id: string, expect = ''): Promise<StageActionResult> {
  return request<StageActionResult>(`${base(id)}/approve`, { method: 'POST', ...expectBody(expect) })
}

// stageFinish 是人在流程中途直接把它标为已走完（不判当前步的门禁），用于 issue 已关闭、
// 流程却还停在中间的情况（「等我」的 orphan 卡、工作项详情流程条的「直接完成」）。
// 与服务端 approve 同一口径：只认人的凭据，会话内 403。理由可选。
export function stageFinish(id: string, reason = '', expect = ''): Promise<WorkStageView> {
  return request<WorkStageView>(`${base(id)}/finish`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(expect ? { reason, expect } : { reason }),
  })
}

// stageDrop 放弃流程（工作项本身不动）。理由可选。
export function stageDrop(id: string, reason = '', expect = ''): Promise<WorkStageView> {
  return request<WorkStageView>(`${base(id)}/drop`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(expect ? { reason, expect } : { reason }),
  })
}

// stageSetLevel 改放权等级（record / remind），返回流程视图；只有人的凭据能改。
export function stageSetLevel(id: string, level: StageLevel): Promise<WorkStageView> {
  return request<WorkStageView>(`${base(id)}/level`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ level }),
  })
}

// StartFlowRequest 是按 issue 开流程的请求体（POST /v1/work-items/stage，设计 2026-12-03 §3.2）：
// 该 issue 已关联的工作项优先，否则新建一个工作项并关联它。project / title 只影响新建的工作项。
export interface StartFlowRequest {
  issue: string
  /** feature（默认，六步）/ small（三步） */
  template?: string
  project?: string
  title?: string
  /** 流程代码所在的仓库子目录（项目根的相对路径）；项目根仓库时留空 */
  repo?: string
}

// startFlowByIssue 从 issue 开流程（issue 可以是一个刚建好的）。
export function startFlowByIssue(req: StartFlowRequest): Promise<WorkStageView> {
  return request<WorkStageView>('/v1/work-items/stage', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(req),
  })
}

// StartFlowOnItemRequest 是在已有工作项上开流程的请求体（POST /v1/work-items/{id}/stage）：
// issue 可选（给了就把它关联到该工作项）。项目取自工作项本身。
export interface StartFlowOnItemRequest {
  issue?: string
  template?: string
  repo?: string
}

// startFlowOnItem 在已有工作项上开流程。
export function startFlowOnItem(id: string, req: StartFlowOnItemRequest = {}): Promise<WorkStageView> {
  return request<WorkStageView>(`/v1/work-items/${encodeURIComponent(id)}/stage`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(req),
  })
}

// StageBriefWorkflow 是 verify 步建议跑的那次验证运行：模板与变量由服务端按门禁的口径给，
// 前端原样带给 POST /v1/workflows（不自己拼参数）。
export interface StageBriefWorkflow {
  template: string
  vars: Record<string, string>
}

// StageBrief 是当前步的任务书（设计 2026-12-03-flows-page-phase2 §6.1）：text 是要交给 agent 的
// 全文（可编辑），expect 是流程指纹（派发时带回，流程变了就 409）。
export interface StageBrief {
  step: string
  text: string
  gate: StageGate
  expect: string
  workflow?: StageBriefWorkflow
}

// getStageBrief 取当前步的任务书；step 缺省为当前步，别的步 409（不要给过期步骤派活）。
export function getStageBrief(id: string, step = ''): Promise<StageBrief> {
  const qs = step ? `?step=${encodeURIComponent(step)}` : ''
  return request<StageBrief>(`${base(id)}/brief${qs}`)
}

// StageDispatchJob 是 to=job 时新建 job 的可选项（agent 必选，其余可留空）。
export interface StageDispatchJob {
  agent: string
  model?: string
  runner?: string
  timeout_sec?: number
  worktree?: boolean
}

// StageDispatchRequest 是 POST /v1/work-items/{id}/stage/dispatch 的请求体（§6.2）。
export interface StageDispatchRequest {
  step: string
  expect?: string
  text: string
  to: 'job' | 'session'
  job?: StageDispatchJob
  session_id?: string
  again?: boolean
}

// StageDispatchResult：to=job 给 job_id，to=session 给 session_id 与信件号。
export interface StageDispatchResult {
  step: string
  to: 'job' | 'session'
  job_id?: string
  session_id?: string
  delivery?: string
  mail_id?: number
}

// dispatchStage 把当前步交给一个 job 或一个会话。409 时：body 里有 job_id = 该步已有未结束的
// 派发（要 again），errCode stale_card = 流程已变（重新取 brief）。
export function dispatchStage(id: string, req: StageDispatchRequest): Promise<StageDispatchResult> {
  return request<StageDispatchResult>(`${base(id)}/dispatch`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(req),
  })
}

// sendReviewFeedback 把本轮未解决的批注按「退回」的同一格式发给 agent（当前会话，没有则
// 给评审 job），流程步与轮次都不变。失败原因里最常见的是 409（本轮没有未解决批注）。
export function sendReviewFeedback(id: string): Promise<StageFeedbackResult> {
  return request<StageFeedbackResult>(`/v1/work-items/${encodeURIComponent(id)}/review-feedback`, { method: 'POST' })
}
