// 文档评审批注与评审轮次差异的接口（docs/reference/http-api.md 搜 annotations / doc-diff /
// review-rounds；设计 2026-12-01-stage-review-and-visibility 第 1 部分）。
// 写批注是人做的事：job 凭据服务端一律 403，控制台只读也不行，所以这里没有 agent 侧的开关。
import { request } from './client'
import type { AnnotationCreateReq, AnnotationState, DocAnnotation, DocDiffResult, ReviewRound } from './types'

// projectBase 是项目级批注接口的前缀；path / base 由调用方按阅读页当前的传。
const projectBase = (key: string): string => `/v1/projects/${encodeURIComponent(key)}/annotations`

export interface AnnotationQuery {
  // 项目根相对路径；不给则列整个项目的批注
  path?: string
  // 文档阅读器打开时的 base（「仓库 <目录>」），服务端按它解析 path
  base?: string
  state?: AnnotationState
  workItem?: string
  // 评审轮次；不给 = 不限
  round?: number
}

// listAnnotations 列一个项目（或其中一份文档）的批注。
export function listAnnotations(key: string, query: AnnotationQuery = {}): Promise<{ annotations: DocAnnotation[] }> {
  const params: string[] = []
  if (query.path) params.push(`path=${encodeURIComponent(query.path)}`)
  if (query.base) params.push(`base=${encodeURIComponent(query.base)}`)
  if (query.state) params.push(`state=${query.state}`)
  if (query.workItem) params.push(`work_item=${encodeURIComponent(query.workItem)}`)
  if (query.round !== undefined) params.push(`round=${query.round}`)
  const qs = params.length ? `?${params.join('&')}` : ''
  return request<{ annotations: DocAnnotation[] }>(`${projectBase(key)}${qs}`)
}

// createAnnotation 建一条批注：quote 是人选中的原文，prefix / suffix 是选区前后各至多 64
// 字符（同一渲染文本内），服务端按这三段重新定位。kind=change 要 replacement，
// comment / question 要 body。
export function createAnnotation(key: string, body: AnnotationCreateReq): Promise<DocAnnotation> {
  return request<DocAnnotation>(projectBase(key), {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
  })
}

// setAnnotationState 解决（resolved）或重开（open）一条批注，返回更新后的批注。
export function setAnnotationState(key: string, id: string, state: AnnotationState): Promise<DocAnnotation> {
  return request<DocAnnotation>(`${projectBase(key)}/${encodeURIComponent(id)}/state`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ state }),
  })
}

// deleteAnnotation 删除一条批注。
export function deleteAnnotation(key: string, id: string): Promise<{ deleted: string }> {
  return request<{ deleted: string }>(`${projectBase(key)}/${encodeURIComponent(id)}`, { method: 'DELETE' })
}

// listReviewRounds 是一个工作项进入过的评审轮次（第一轮在前）；每轮记着当时关联的设计 /
// 计划文档所在提交，文档「与第 N 轮相比」就用它。
export function listReviewRounds(workItemId: string): Promise<{ rounds: ReviewRound[] }> {
  return request<{ rounds: ReviewRound[] }>(`/v1/work-items/${encodeURIComponent(workItemId)}/review-rounds`)
}

// docDiffBetweenRounds 是文档在两轮评审之间的行级 diff（to 省略 / 0 = 文档现在的 HEAD）。
// 该轮没有记录这份文档时服务端 400，没有这一轮 404。
export function docDiffBetweenRounds(workItemId: string, path: string, from: number, to = 0): Promise<DocDiffResult> {
  const params = [`path=${encodeURIComponent(path)}`, `from=${from}`]
  if (to > 0) params.push(`to=${to}`)
  return request<DocDiffResult>(`/v1/work-items/${encodeURIComponent(workItemId)}/doc-diff?${params.join('&')}`)
}
