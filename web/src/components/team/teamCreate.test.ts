// 新建团队表单的请求体整理（POST /v1/teams）：必填项、leader 不进成员、高级项留空不发、
// 阈值必须是非负整数。
import { describe, expect, it } from 'vitest'
import { buildTeamCreate, EMPTY_TEAM_CREATE, parseKnob, seatOptions } from './teamCreate'
import type { SeatView } from '../../api/types'

function form(patch: Partial<typeof EMPTY_TEAM_CREATE>): typeof EMPTY_TEAM_CREATE {
  return { ...EMPTY_TEAM_CREATE, members: [], ...patch }
}

function seat(id: string, name: string, purpose = ''): SeatView {
  return { id, name, project_key: 'gofer', charter_by: 'user', kind: 'terminal', state: 'none', purpose, created_at: 1, updated_at: 1 }
}

describe('parseKnob', () => {
  it('treats empty as "leave it to the server"', () => {
    expect(parseKnob('')).toBeUndefined()
    expect(parseKnob('   ')).toBeUndefined()
  })

  it('reads a non-negative integer', () => {
    expect(parseKnob('0')).toBe(0)
    expect(parseKnob(' 12 ')).toBe(12)
  })

  it('rejects anything else', () => {
    expect(parseKnob('-1')).toBeNull()
    expect(parseKnob('1.5')).toBeNull()
    expect(parseKnob('abc')).toBeNull()
    expect(parseKnob('1e3')).toBeNull()
  })
})

describe('buildTeamCreate', () => {
  it('sends the required fields and omits an empty brief and members', () => {
    const built = buildTeamCreate(form({ project: ' gofer ', name: ' 内核 ', leader: 'seat-a' }))
    expect(built.req).toEqual({ project_key: 'gofer', name: '内核', leader: 'seat-a' })
  })

  it('keeps members but never the leader itself', () => {
    const built = buildTeamCreate(form({ project: 'gofer', name: 't', leader: 'seat-a', members: ['seat-a', 'seat-b', '', ' seat-c ', 'seat-b'] }))
    expect(built.req?.members).toEqual(['seat-b', 'seat-c'])
  })

  it('leaves the advanced knobs off when they are empty', () => {
    const built = buildTeamCreate(form({ project: 'gofer', name: 't', leader: 'a' }))
    expect(built.req).not.toHaveProperty('relay_mode')
    expect(built.req).not.toHaveProperty('relay_round_limit')
    expect(built.req).not.toHaveProperty('relay_daily_limit')
    expect(built.req).not.toHaveProperty('merge_window_sec')
  })

  it('sends the advanced knobs when they are filled in', () => {
    const built = buildTeamCreate(
      form({
        project: 'gofer',
        name: 't',
        leader: 'a',
        brief: '一个团队',
        relayMode: 'direct',
        relayRoundLimit: '3',
        relayDailyLimit: '0',
        mergeWindowSec: '120',
      }),
    )
    expect(built.req).toEqual({
      project_key: 'gofer',
      name: 't',
      leader: 'a',
      brief: '一个团队',
      relay_mode: 'direct',
      relay_round_limit: 3,
      relay_daily_limit: 0,
      merge_window_sec: 120,
    })
  })

  it('asks for the three required fields first', () => {
    expect(buildTeamCreate(form({ name: 't', leader: 'a' })).errorKey).toBe('team.create.err.project')
    expect(buildTeamCreate(form({ project: 'gofer', leader: 'a' })).errorKey).toBe('team.create.err.name')
    expect(buildTeamCreate(form({ project: 'gofer', name: 't' })).errorKey).toBe('team.create.err.leader')
  })

  it('refuses a negative or non-numeric limit instead of sending it', () => {
    const bad = buildTeamCreate(form({ project: 'gofer', name: 't', leader: 'a', relayRoundLimit: '-2' }))
    expect(bad.req).toBeUndefined()
    expect(bad.errorKey).toBe('team.create.err.limit')
    expect(buildTeamCreate(form({ project: 'gofer', name: 't', leader: 'a', mergeWindowSec: 'x' })).errorKey).toBe(
      'team.create.err.limit',
    )
  })
})

describe('seatOptions', () => {
  it('maps seats to id / name / purpose and skips the excluded ones', () => {
    const rows = seatOptions([seat('s1', 'alpha', '看改动'), seat('s2', 'beta'), seat('', 'no-id')], new Set(['s2']))
    expect(rows).toEqual([{ value: 's1', label: 'alpha', hint: '看改动' }])
  })

  it('leaves the hint off seats without a purpose', () => {
    expect(seatOptions([seat('s2', 'beta')])).toEqual([{ value: 's2', label: 'beta' }])
  })
})
