// 团队（计划 2026-11-26-team-plan.md §2.1 / §2.6）的接口：
// GET /v1/teams 列团队、GET /v1/teams/{id} 单团队带花名册、
// GET /v1/teams/{id}/timeline 时间线（letter / eval / ledger 混排，最新在前，before 翻页）。
//
// 本文件只做前端用到的读；建团队 / 改成员等写操作走 CLI（gofer team …）。「给团队发言」不是
// 独立接口：就是往 `team:<名字>@<项目>` 发一封普通信件（与 `gofer team say` 同一个地址）。
import { request } from './client'
import type { TeamTimelineResp, TeamView } from './types'

interface TeamsResp {
  teams: TeamView[]
}

export interface TeamListOpts {
  project?: string
  includeArchived?: boolean
}

export function listTeams(opts: TeamListOpts = {}): Promise<TeamView[]> {
  const q = new URLSearchParams()
  if (opts.project) q.set('project', opts.project)
  if (opts.includeArchived) q.set('include_archived', '1')
  const qs = q.toString()
  return request<TeamsResp>(`/v1/teams${qs ? `?${qs}` : ''}`).then((resp) => resp.teams ?? [])
}

export function getTeam(id: string): Promise<TeamView> {
  return request<TeamView>(`/v1/teams/${encodeURIComponent(id)}`)
}

export interface TeamTimelineOpts {
  limit?: number
  // before 是上一页的 next_before（空 = 从最新的一页开始）
  before?: string
}

export function getTeamTimeline(id: string, opts: TeamTimelineOpts = {}): Promise<TeamTimelineResp> {
  const q = new URLSearchParams()
  if (opts.limit) q.set('limit', String(opts.limit))
  if (opts.before) q.set('before', opts.before)
  const qs = q.toString()
  return request<TeamTimelineResp>(`/v1/teams/${encodeURIComponent(id)}/timeline${qs ? `?${qs}` : ''}`)
}
