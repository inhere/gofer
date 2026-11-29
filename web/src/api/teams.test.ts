// 团队的写接口：建团队 / 改团队 / 归档 / 加成员 / 移成员各打到哪条路由、带什么方法与方法体。
import { afterEach, describe, expect, it, vi } from 'vitest'

const calls: Array<{ url: string; init?: RequestInit }> = []
vi.mock('./client', () => ({
  request: vi.fn(async (url: string, init?: RequestInit) => {
    calls.push({ url, init })
    return { id: 'team-1', name: 't' }
  }),
}))

import { addTeamMember, archiveTeam, createTeam, patchTeam, removeTeamMember } from './teams'

afterEach(() => {
  calls.length = 0
})

function bodyOf(index: number): unknown {
  return JSON.parse(String(calls[index].init?.body))
}

describe('team writes', () => {
  it('creates a team on POST /v1/teams', async () => {
    const got = await createTeam({ project_key: 'gofer', name: 't', leader: 'seat-a', members: ['seat-b'] })
    expect(calls[0].url).toBe('/v1/teams')
    expect(calls[0].init?.method).toBe('POST')
    expect(bodyOf(0)).toEqual({ project_key: 'gofer', name: 't', leader: 'seat-a', members: ['seat-b'] })
    expect(got.id).toBe('team-1')
  })

  it('patches a team (leader / brief / archived)', async () => {
    await patchTeam('team/1', { leader: 'seat-c' })
    expect(calls[0].url).toBe('/v1/teams/team%2F1')
    expect(calls[0].init?.method).toBe('PATCH')
    expect(bodyOf(0)).toEqual({ leader: 'seat-c' })
  })

  it('archives a team with DELETE on the team path', async () => {
    await archiveTeam('team-1')
    expect(calls[0].url).toBe('/v1/teams/team-1')
    expect(calls[0].init?.method).toBe('DELETE')
    expect(calls[0].init?.body).toBeUndefined()
  })

  it('adds a member with POST /v1/teams/{id}/members', async () => {
    await addTeamMember('team-1', 'seat-b')
    expect(calls[0].url).toBe('/v1/teams/team-1/members')
    expect(calls[0].init?.method).toBe('POST')
    expect(bodyOf(0)).toEqual({ seat: 'seat-b' })
  })

  it('removes a member with DELETE /v1/teams/{id}/members/{seat} and escapes both', async () => {
    await removeTeamMember('team/1', 'seat b')
    expect(calls[0].url).toBe('/v1/teams/team%2F1/members/seat%20b')
    expect(calls[0].init?.method).toBe('DELETE')
  })
})
