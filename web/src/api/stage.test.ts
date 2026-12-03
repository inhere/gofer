import { afterEach, describe, expect, it, vi } from 'vitest'

const calls: Array<{ url: string; init?: RequestInit }> = []
vi.mock('./client', () => ({
  request: vi.fn(async (url: string, init?: RequestInit) => {
    calls.push({ url, init })
    return { advanced: true, gate: { step: 'review', ok: true, missing: [] }, stage: { work_item_id: 'w-1' } }
  }),
}))

import { dispatchStage, getStageBrief, getWorkStage, isStaleCard, listWorkStages, stageApprove, stageBack, stageDone, stageSetLevel } from './stage'

afterEach(() => {
  calls.length = 0
})

describe('stage api', () => {
  it('reads the flow of one work item', async () => {
    await getWorkStage('w-1')
    expect(calls[0].url).toBe('/v1/work-items/w-1/stage')
    expect(calls[0].init?.method).toBeUndefined()
  })

  it('advances with done and approves with approve', async () => {
    await stageDone('w-1')
    await stageApprove('w-1')
    expect(calls.map((c) => `${c.init?.method} ${c.url}`)).toEqual([
      'POST /v1/work-items/w-1/stage/done',
      'POST /v1/work-items/w-1/stage/approve',
    ])
    // 两个动作都没有请求体（谁在请求由服务端从凭据判断）
    expect(calls[0].init?.body).toBeUndefined()
  })

  it('sends the card fingerprint as expect with done, approve and back', async () => {
    await stageDone('w-1', 's1.r4')
    await stageApprove('w-1', 's1.r4')
    await stageBack('w-1', '理由', 's1.r4')
    expect(calls.map((c) => JSON.parse(String(c.init?.body)))).toEqual([
      { expect: 's1.r4' },
      { expect: 's1.r4' },
      { reason: '理由', expect: 's1.r4' },
    ])
  })

  it('recognizes a stale card refusal by status 409 and the stale_card code', () => {
    const err = (status: number, errCode: string) => Object.assign(new Error('stage approve failed'), { status, errCode })
    expect(isStaleCard(err(409, 'stale_card'))).toBe(true)
    expect(isStaleCard(err(409, 'something_else'))).toBe(false)
    expect(isStaleCard(err(400, 'stale_card'))).toBe(false)
    expect(isStaleCard(null)).toBe(false)
    expect(isStaleCard(new Error('x'))).toBe(false)
  })

  it('sends the typed reason with back', async () => {
    await stageBack('w-1', '设计稿还缺验收标准')
    expect(calls[0].url).toBe('/v1/work-items/w-1/stage/back')
    expect(calls[0].init?.method).toBe('POST')
    expect(JSON.parse(String(calls[0].init?.body))).toEqual({ reason: '设计稿还缺验收标准' })
  })

  it('switches the autonomy level', async () => {
    await stageSetLevel('w-1', 'remind')
    expect(calls[0].url).toBe('/v1/work-items/w-1/stage/level')
    expect(JSON.parse(String(calls[0].init?.body))).toEqual({ level: 'remind' })
  })

  it('escapes the work item id in the path', async () => {
    await getWorkStage('w/1')
    expect(calls[0].url).toBe('/v1/work-items/w%2F1/stage')
  })

  it('lists the flows in progress, narrowed by project when asked', async () => {
    await listWorkStages()
    await listWorkStages('proj a')
    expect(calls.map((c) => c.url)).toEqual([
      '/v1/work-items/stages',
      '/v1/work-items/stages?project=proj%20a',
    ])
    // 只读列表：不带请求体、也不是 POST
    expect(calls[0].init?.method).toBeUndefined()
  })

  it('reads the task book of the current step, or of the named one', async () => {
    await getStageBrief('w-1')
    await getStageBrief('w/1', 'verify')
    expect(calls.map((c) => c.url)).toEqual([
      '/v1/work-items/w-1/stage/brief',
      '/v1/work-items/w%2F1/stage/brief?step=verify',
    ])
  })

  it('posts the dispatch body unchanged', async () => {
    const req = {
      step: 'design',
      expect: 'fp-1',
      text: '任务书\n\n补充',
      to: 'job' as const,
      job: { agent: 'claude' },
      again: true,
    }
    await dispatchStage('w-1', req)
    expect(calls[0].url).toBe('/v1/work-items/w-1/stage/dispatch')
    expect(calls[0].init?.method).toBe('POST')
    expect(JSON.parse(String(calls[0].init?.body))).toEqual(req)
  })
})
