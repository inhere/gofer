// 「等我」里的观察期到期卡（kind plan.watch_due）：文案、跳转与三个动作到计划接口的映射。
// 与 today.test.ts 同一套做法：把 api/client 换成记录调用的假实现。
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { TodayCard } from '../api/today'

const calls: string[] = []
vi.mock('../api/client', () => {
  const rec = (name: string) => (...args: unknown[]) => {
    calls.push(`${name}(${args.map((a) => JSON.stringify(a)).join(',')})`)
    return Promise.resolve({})
  }
  return {
    planPause: rec('planPause'),
    planResume: rec('planResume'),
    updatePlan: rec('updatePlan'),
  }
})

const { actionLabel, cardLink, runCardAction } = await import('./today')
const { INBOX_KINDS, itemFamily, itemLink, kindLabelKey } = await import('./inbox')

// 服务端 internal/inbox/plan_watch.go 下发的四个动作，value 与文案照抄那份卡。
const ACTIONS = [
  { id: 'resume', label: '继续', style: 'primary', value: 'p 1' },
  { id: 'extend_watch', label: '再观察（天数）', value: '3', optional_text: true },
  { id: 'finish_plan', label: '结束 plan', value: 'p 1' },
  { id: 'open', label: '打开 plan', style: 'link', value: '/plans/p 1' },
]

function dueCard(over: Partial<TodayCard> = {}): TodayCard {
  return {
    key: 'plan.watch_due:p 1',
    kind: 'plan.watch_due',
    tag: '观察期已到',
    urgency: 'normal',
    blocks: { score: 0, items: 0 },
    title: '观察期已到 p 1',
    waiting_since: 0,
    activity_at: 0,
    summary: '观察期已到 2026-12-01',
    refs: { plan_id: 'p 1' },
    actions: ACTIONS,
    advice: null,
    ...over,
  }
}

describe('plan.watch_due card', () => {
  beforeEach(() => {
    calls.length = 0
  })

  it('opens the plan detail from the card title and the open action', () => {
    const card = dueCard()
    expect(cardLink(card)).toBe('/plans/p%201')
    // 三个写动作不跳转，只有 open 是链接
    expect(card.actions.map((a) => a.id)).toEqual(['resume', 'extend_watch', 'finish_plan', 'open'])
  })

  it('labels the two new actions through i18n instead of the server text', () => {
    expect(actionLabel(ACTIONS[1])).toBe('再观察')
    expect(actionLabel(ACTIONS[2])).toBe('结束 plan')
    expect(actionLabel(ACTIONS[0])).toBe('继续')
    expect(actionLabel(ACTIONS[3])).toBe('打开 plan')
  })

  it('resumes and finishes the plan through the plan routes', async () => {
    const card = dueCard()
    await runCardAction(card, ACTIONS[0])()
    await runCardAction(card, ACTIONS[2])()
    expect(calls).toEqual(['planResume("p 1")', 'updatePlan("p 1","done")'])
  })

  it('extends the watch with the default days, or the days the person typed', async () => {
    const card = dueCard()
    await runCardAction(card, ACTIONS[1])()
    expect(calls).toEqual(['planPause("p 1",{"days":3})'])

    calls.length = 0
    await runCardAction(card, ACTIONS[1], ' 7 ')()
    expect(calls).toEqual(['planPause("p 1",{"days":7})'])

    // 不是数字 / ≤0 时退回卡片带的默认天数，不把 0 天发给服务端
    calls.length = 0
    await runCardAction(card, ACTIONS[1], 'abc')()
    await runCardAction(card, { ...ACTIONS[1], value: '5' })()
    expect(calls).toEqual(['planPause("p 1",{"days":3})', 'planPause("p 1",{"days":5})'])
  })

  it('carries the card fingerprint on all three writes, and none when the card has none', async () => {
    const card = dueCard({ fingerprint: 'paused|1|1700000000|1700000000' })
    await runCardAction(card, ACTIONS[0])()
    await runCardAction(card, ACTIONS[1])()
    await runCardAction(card, ACTIONS[2])()
    expect(calls).toEqual([
      'planResume("p 1","paused|1|1700000000|1700000000")',
      'planPause("p 1",{"days":3},"paused|1|1700000000|1700000000")',
      'updatePlan("p 1","done",,,,"paused|1|1700000000|1700000000")',
    ])

    // 没有指纹（老服务端 / 没有指纹的卡）：调用与旧行为逐字一致
    calls.length = 0
    await runCardAction(dueCard(), ACTIONS[0])()
    await runCardAction(dueCard(), ACTIONS[2])()
    expect(calls).toEqual(['planResume("p 1")', 'updatePlan("p 1","done")'])
  })

  it('is a known inbox kind (label, family and link) and lands in the action column', () => {
    expect(INBOX_KINDS).toContain('plan.watch_due')
    expect(kindLabelKey('plan.watch_due')).toBe('inbox.kind.plan.watch_due')
    expect(itemFamily({ kind: 'plan.watch_due', column: 'action' })).toBe('need')
    expect(itemLink({ kind: 'plan.watch_due', refs: { plan_id: 'p 1' } })).toBe('/plans/p%201')
  })
})
