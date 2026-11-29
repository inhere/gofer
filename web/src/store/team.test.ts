// 团队页 / 团队列表的写动作（store/team.ts）：每个动作打哪条接口，成功后重读这个团队，
// 失败把服务端原话交回调用方（页面就地显示），不改整页的错误状态。
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { TeamView } from '../api/types'

const addMemberCalls: Array<{ id: string; seat: string }> = []
const removeMemberCalls: Array<{ id: string; seat: string }> = []
const patches: Array<{ id: string; patch: unknown }> = []
const archived: string[] = []
const created: unknown[] = []
let getTeamCalls: string[] = []
// failWith：非空时每个写接口都抛这个错（模拟 403 / 409 的服务端说法）
let failWith = ''

function team(id: string, patch: Partial<TeamView> = {}): TeamView {
  return {
    id,
    project_key: 'gofer',
    name: 'team-' + id,
    leader_seat_id: 'seat-a',
    relay_mode: 'leader',
    relay_round_limit: 1,
    relay_daily_limit: 1,
    merge_window_sec: 1,
    created_at: 1,
    updated_at: 1,
    roster: [],
    ...patch,
  }
}

function maybeFail(): void {
  if (failWith) throw new Error(failWith)
}

vi.mock('../api/client', () => ({
  ApiError: class ApiError extends Error {},
  sendMail: vi.fn(async () => ({})),
}))

vi.mock('../api/teams', () => ({
  getTeam: vi.fn(async (id: string) => {
    getTeamCalls.push(id)
    return team(id)
  }),
  getTeamTimeline: vi.fn(async () => ({ items: [], next_before: '' })),
  listTeams: vi.fn(async () => []),
  createTeam: vi.fn(async (req: unknown) => {
    created.push(req)
    maybeFail()
    return team('new-team')
  }),
  patchTeam: vi.fn(async (id: string, patch: unknown) => {
    patches.push({ id, patch })
    maybeFail()
    return team(id)
  }),
  archiveTeam: vi.fn(async (id: string) => {
    archived.push(id)
    maybeFail()
    return team(id, { archived_at: 2 })
  }),
  addTeamMember: vi.fn(async (id: string, seat: string) => {
    addMemberCalls.push({ id, seat })
    maybeFail()
    return team(id)
  }),
  removeTeamMember: vi.fn(async (id: string, seat: string) => {
    removeMemberCalls.push({ id, seat })
    maybeFail()
    return team(id)
  }),
}))

import {
  addTeamMemberAction,
  archiveCurrentTeamAction,
  createTeamAction,
  removeTeamMemberAction,
  resetTeam,
  setTeamBriefAction,
  setTeamLeaderAction,
  teamSaving,
  teamView,
} from './team'

beforeEach(() => {
  addMemberCalls.length = 0
  removeMemberCalls.length = 0
  patches.length = 0
  archived.length = 0
  created.length = 0
  getTeamCalls = []
  failWith = ''
  teamSaving.value = false
  resetTeam()
})

describe('createTeamAction', () => {
  it('posts the request and hands back the created team', async () => {
    const result = await createTeamAction({ project_key: 'gofer', name: 't', leader: 'seat-a' })
    expect(created).toEqual([{ project_key: 'gofer', name: 't', leader: 'seat-a' }])
    expect(result.error).toBe('')
    expect(result.team?.id).toBe('new-team')
    expect(teamSaving.value).toBe(false)
  })

  it('returns the server message instead of throwing', async () => {
    failWith = 'team "t" already exists in project "gofer"'
    const result = await createTeamAction({ project_key: 'gofer', name: 't', leader: 'seat-a' })
    expect(result.team).toBeNull()
    expect(result.error).toContain('already exists')
  })
})

describe('team management actions', () => {
  it('adds a member and re-reads the team', async () => {
    const err = await addTeamMemberAction('team-1', 'seat-b')
    expect(err).toBe('')
    expect(addMemberCalls).toEqual([{ id: 'team-1', seat: 'seat-b' }])
    expect(getTeamCalls).toEqual(['team-1'])
    expect(teamView.value?.id).toBe('team-1')
  })

  it('removes a member and re-reads the team', async () => {
    const err = await removeTeamMemberAction('team-1', 'seat-b')
    expect(err).toBe('')
    expect(removeMemberCalls).toEqual([{ id: 'team-1', seat: 'seat-b' }])
    expect(getTeamCalls).toEqual(['team-1'])
  })

  it('changes the leader through PATCH and refreshes the roster', async () => {
    await setTeamLeaderAction('team-1', 'seat-c')
    expect(patches).toEqual([{ id: 'team-1', patch: { leader: 'seat-c' } }])
    expect(getTeamCalls).toEqual(['team-1'])
  })

  it('changes the brief through PATCH', async () => {
    await setTeamBriefAction('team-1', '新的说明')
    expect(patches).toEqual([{ id: 'team-1', patch: { brief: '新的说明' } }])
  })

  it('keeps the server error and does not refresh when a write is refused', async () => {
    await teamView.value // 确保模块状态可用
    failWith = 'seat "seat-b" is not a member of this team'
    const err = await addTeamMemberAction('team-1', 'seat-b')
    expect(err).toContain('not a member')
    expect(getTeamCalls).toEqual([])
    expect(teamSaving.value).toBe(false)
  })

  it('archives the team and clears the current view', async () => {
    failWith = ''
    await addTeamMemberAction('team-1', 'seat-b')
    expect(teamView.value?.id).toBe('team-1')
    const err = await archiveCurrentTeamAction('team-1')
    expect(err).toBe('')
    expect(archived).toEqual(['team-1'])
    expect(teamView.value).toBeNull()
  })

  it('does nothing without a team id', async () => {
    expect(await addTeamMemberAction('', 'seat-b')).toBe('')
    expect(await archiveCurrentTeamAction('   ')).toBe('')
    expect(addMemberCalls).toEqual([])
    expect(archived).toEqual([])
  })
})
