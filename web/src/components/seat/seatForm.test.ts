// 新建座位表单的请求体整理（POST /v1/seats）：必填项、空字段不发、kind 只在选了 acp 时才带上。
import { describe, expect, it } from 'vitest'
import { buildSeatCreate, EMPTY_SEAT_FORM } from './seatForm'

describe('buildSeatCreate', () => {
  it('sends the project and name, and leaves every empty field out', () => {
    const built = buildSeatCreate({ ...EMPTY_SEAT_FORM, project: ' gofer ', name: ' reviewer ' })
    expect(built.req).toEqual({ project_key: 'gofer', name: 'reviewer' })
    expect(built.errorKey).toBeUndefined()
  })

  it('carries purpose, agent, rel_cwd and charter when they are filled in', () => {
    const built = buildSeatCreate({
      ...EMPTY_SEAT_FORM,
      project: 'gofer',
      name: 'reviewer',
      purpose: ' 看别人的改动 ',
      agent: 'claude',
      relCwd: 'web',
      charter: '只做只读检查',
    })
    expect(built.req).toEqual({
      project_key: 'gofer',
      name: 'reviewer',
      purpose: '看别人的改动',
      agent: 'claude',
      rel_cwd: 'web',
      charter: '只做只读检查',
    })
  })

  it('keeps the default terminal kind off the wire (the server defaults it)', () => {
    expect(buildSeatCreate({ ...EMPTY_SEAT_FORM, project: 'gofer', name: 'a' }).req).not.toHaveProperty('kind')
    expect(buildSeatCreate({ ...EMPTY_SEAT_FORM, project: 'gofer', name: 'a', kind: 'acp' }).req).toMatchObject({
      kind: 'acp',
    })
  })

  it('does not send whitespace-only optional fields', () => {
    const built = buildSeatCreate({ ...EMPTY_SEAT_FORM, project: 'gofer', name: 'a', purpose: '   ', charter: '\n ' })
    expect(built.req).toEqual({ project_key: 'gofer', name: 'a' })
  })

  it('stops on a missing project or a missing name', () => {
    expect(buildSeatCreate({ ...EMPTY_SEAT_FORM, name: 'a' }).errorKey).toBe('seat.form.err.project')
    expect(buildSeatCreate({ ...EMPTY_SEAT_FORM, project: 'gofer', name: '   ' }).errorKey).toBe('seat.form.err.name')
    expect(buildSeatCreate({ ...EMPTY_SEAT_FORM, project: 'gofer', name: 'a' }).req).toBeDefined()
  })
})
