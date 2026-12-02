import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { TodayCard, TodayResponse } from '../api/today'

const calls: string[] = []
let keepaliveDepth = 0
let failWrite = false
let failStale = false
let serverCards: TodayCard[] = []
let recheckAt = 0
let todayFetches = 0
const audits: Array<Record<string, unknown>> = []

vi.mock('../api/client', () => ({
  withKeepalive: <T>(fn: () => T): T => {
    keepaliveDepth++
    try {
      return fn()
    } finally {
      keepaliveDepth--
    }
  },
  patchWorkItem: (id: string) => {
    calls.push(`park(${id})`)
    return Promise.resolve({})
  },
  requestWorkReport: (id: string) => {
    calls.push(`report(${id})${keepaliveDepth > 0 ? ':keepalive' : ''}`)
    if (failStale) return Promise.reject(Object.assign(new Error('conflict'), { status: 409, errCode: 'stale_card' }))
    return failWrite ? Promise.reject(new Error('boom')) : Promise.resolve({})
  },
}))
vi.mock('../api/steward', () => ({}))
vi.mock('../api/today', () => ({
  getToday: () => {
    todayFetches++
    return Promise.resolve({ waiting: serverCards, recheck_at: recheckAt, generated_at: 1 } as unknown as TodayResponse)
  },
  listTodayHandled: () => Promise.resolve({ handled: [] }),
  recordTodayAction: (b: { card_key: string }) => {
    audits.push(b)
    calls.push(`audit(${b.card_key})${keepaliveDepth > 0 ? ':keepalive' : ''}`)
    return Promise.resolve({})
  },
}))
vi.mock('../utils/useLiveTopic', () => ({ createLiveTopic: () => ({ start() {}, stop() {} }) }))

const store = new Map<string, string>()
vi.stubGlobal('localStorage', {
  getItem: (k: string) => store.get(k) ?? null,
  setItem: (k: string, v: string) => void store.set(k, v),
})

const today = await import('./today')
const { t } = await import('../i18n')
const { LAST_OPEN_KEY, TODAY_SEEN_SEC } = await import('../utils/today')

const flush = () => new Promise((r) => setTimeout(r, 0))

function workCard(): TodayCard {
  return {
    key: 'work:w1',
    kind: 'work',
    tag: '等我',
    urgency: 'normal',
    blocks: { score: 0, items: 0 },
    title: 'w1',
    waiting_since: 0,
    activity_at: 0,
    summary: '',
    refs: { work_item_id: 'w1' },
    actions: [{ id: 'report', label: '请求汇报' }],
    advice: null,
  }
}

describe('since-last-open watermark', () => {
  beforeEach(() => store.clear())

  it('advances only after the page was seen, to the start of that visit', () => {
    expect(today.beginTodayVisit(1000)).toBe(0)
    // A quick pass-through does not move the watermark.
    today.endTodayVisit(1000 + TODAY_SEEN_SEC - 1)
    expect(store.get(LAST_OPEN_KEY)).toBeUndefined()

    expect(today.beginTodayVisit(2000)).toBe(0)
    // Re-entering while the visit is open keeps it.
    expect(today.beginTodayVisit(2005)).toBe(0)
    today.endTodayVisit(2000 + TODAY_SEEN_SEC)
    expect(store.get(LAST_OPEN_KEY)).toBe('2000')

    // The next visit shows what happened since the previous visit started.
    expect(today.beginTodayVisit(5000)).toBe(2000)
    expect(today.todaySince.value).toBe(2000)
    today.endTodayVisit(5100)
    expect(store.get(LAST_OPEN_KEY)).toBe('5000')
  })
})

describe('card actions', () => {
  beforeEach(() => {
    calls.length = 0
    failWrite = false
    recheckAt = 0
    todayFetches = 0
    serverCards = [workCard()]
    today.hiddenKeys.value = new Set()
  })
  afterEach(() => {
    vi.useRealTimers()
    today.undoQueue.flush(false)
  })

  it('refetches at the server grace-period recheck time', async () => {
    vi.useFakeTimers()
    try {
      vi.setSystemTime(1000)
      recheckAt = 6
      await today.refreshToday()
      expect(todayFetches).toBe(1)
      vi.advanceTimersByTime(4000)
      await Promise.resolve()
      expect(todayFetches).toBe(1)
      vi.advanceTimersByTime(1000)
      await Promise.resolve()
      await Promise.resolve()
      expect(todayFetches).toBe(2)
    } finally {
      vi.useRealTimers()
    }
  })
  it('records the audit only after the write succeeds, both keepalive on unload', async () => {
    today.actOnCard(workCard(), workCard().actions[0])
    today.undoQueue.flush(true)
    await flush()
    expect(calls).toEqual(['report(w1):keepalive', 'audit(work:w1):keepalive'])

    calls.length = 0
    failWrite = true
    today.actOnCard(workCard(), workCard().actions[0])
    today.undoQueue.flush(true)
    await flush()
    expect(calls).toEqual(['report(w1):keepalive'])
    // A failed write puts the card back.
    expect(today.hiddenKeys.value.has('work:w1')).toBe(false)
  })

  it('tells a stale card from a failed write: says the state changed, puts the card back and refetches', async () => {
    calls.length = 0
    failStale = true
    const before = todayFetches
    today.actOnCard(workCard(), workCard().actions[0])
    today.undoQueue.flush(false)
    await flush()
    await flush()
    failStale = false
    expect(today.actionError.value).toContain(t('today.card.stale'))
    expect(today.actionError.value).not.toContain('conflict')
    expect(today.hiddenKeys.value.has('work:w1')).toBe(false)
    expect(todayFetches).toBeGreaterThan(before)
    // The write never committed, so no audit line is recorded.
    expect(calls.some((c) => c.startsWith('audit'))).toBe(false)
  })

  it('records the advice of the moment in the audit, and whether 「按建议」 was clicked', async () => {
    const c: TodayCard = {
      ...workCard(),
      actions: [{ id: 'report', label: '请求汇报' }, { id: 'park', label: '搁置' }],
      advice: { text: '会话离线，先搁置', action_id: 'park' },
    }
    audits.length = 0
    today.actOnCard(c, c.actions[1], '', true)
    today.undoQueue.flush(false)
    await flush()
    await flush()
    expect(audits[0]).toMatchObject({ card_key: 'work:w1', action_id: 'park', advice_action_id: 'park', advice_label: '搁置', advice_text: '会话离线，先搁置', via_advice: true })

    today.actOnCard(c, c.actions[0])
    today.undoQueue.flush(false)
    await flush()
    await flush()
    expect(audits[1]).toMatchObject({ action_id: 'report', advice_action_id: 'park', advice_label: '搁置' })
    expect(audits[1].via_advice).toBeUndefined()
  })

  it('shows a card again when the server still returns it after the action committed', async () => {
    today.actOnCard(workCard(), workCard().actions[0])
    expect(today.hiddenKeys.value.has('work:w1')).toBe(true)
    // A refresh while the action waits in the undo window keeps it hidden.
    await today.refreshToday()
    expect(today.hiddenKeys.value.has('work:w1')).toBe(true)
    today.undoQueue.flush(false)
    await flush()
    await flush()
    // The write committed; the next refresh still sees the card (「请求汇报」 does not
    // change needs_me), so it is visible again instead of hidden forever.
    await today.refreshToday()
    expect(today.hiddenKeys.value.has('work:w1')).toBe(false)
    expect(today.visibleCards.value.map((c) => c.key)).toEqual(['work:w1'])
  })
})
