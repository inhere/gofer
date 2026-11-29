// 团队（计划 2026-11-26-team-plan.md §2.1 / §2.6）的接口：
// GET /v1/teams 列团队、GET /v1/teams/{id} 单团队带花名册、
// GET /v1/teams/{id}/timeline 时间线（letter / eval / ledger 混排，最新在前，before 翻页）。
//
// 本文件只做前端用到的读写：读是列表 / 单团队 / 时间线，写是建团队、改团队（名字 / leader /
// 说明 / 三个阈值）、归档，以及加成员 / 移成员（POST/DELETE 见 internal/httpapi/team_handler.go）。
// 「给团队发言」不是独立接口：就是往 `team:<名字>@<项目>` 发一封普通信件（与 `gofer team say`
// 同一个地址）。
import { request } from './client'
import type { TeamCreate, TeamPatch, TeamTimelineResp, TeamView } from './types'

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

// createTeam 建一个团队：leader / members 传座位 id（服务端也认座位名）。
// 应答是带花名册的单个团队（与 getTeam 同形）。
export function createTeam(input: TeamCreate): Promise<TeamView> {
  return request<TeamView>('/v1/teams', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(input),
  })
}

// patchTeam 改团队的名字 / leader / 说明 / 阈值；archived: true 与 archiveTeam 等价。
export function patchTeam(id: string, patch: TeamPatch): Promise<TeamView> {
  return request<TeamView>(`/v1/teams/${encodeURIComponent(id)}`, {
    method: 'PATCH',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(patch),
  })
}

// archiveTeam 归档团队（DELETE /v1/teams/{id}）：名字与座位都释放，行还在。
export function archiveTeam(id: string): Promise<TeamView> {
  return request<TeamView>(`/v1/teams/${encodeURIComponent(id)}`, { method: 'DELETE' })
}

// addTeamMember 把一个座位加成成员（seat 是座位 id 或名字）。
export function addTeamMember(id: string, seat: string): Promise<TeamView> {
  return request<TeamView>(`/v1/teams/${encodeURIComponent(id)}/members`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ seat }),
  })
}

// removeTeamMember 把一个成员移出团队（座位本身不动）；本来就不是成员时服务端 404。
export function removeTeamMember(id: string, seat: string): Promise<TeamView> {
  return request<TeamView>(
    `/v1/teams/${encodeURIComponent(id)}/members/${encodeURIComponent(seat)}`,
    { method: 'DELETE' },
  )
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
