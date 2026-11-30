// 计划观察期的纯逻辑：pause 请求体组装（天数 / 日期 / 清原因）、三种文案形态、列表徽标与筛选。
// 组件（components/PlanWatch.vue、ui/PlanOverviewRow.vue）只渲染这里算出来的结果。
import { describe, expect, it } from 'vitest'
import type { Plan } from '../api/types'
import {
  fmtWatchDate, onlyWatching, pauseBody, planWatchChip, planWatchDue, planWatchText, planWatching,
  watchDateInput, watchUntilFromDate,
} from './planWatch'

const NOW = 1_760_000_000
const DAY = 86400

function plan(over: Partial<Plan> = {}): Plan {
  return { plan_id: 'p1', status: 'open', created_at: NOW - DAY, updated_at: NOW, ...over }
}

describe('pause request body', () => {
  it('sends days for the quick buttons, as a whole number', () => {
    expect(pauseBody({ days: 7 })).toEqual({ days: 7 })
    expect(onDay(pauseBody({ days: 3.6 }))).toBe(3)
  })

  it('sends until for a picked date and prefers days when both are given', () => {
    const until = watchUntilFromDate('2026-12-05')
    expect(until).toBeTypeOf('number')
    expect(pauseBody({ until })).toEqual({ until })
    // 服务端口径：days 优先于 until，两个都给时只发 days
    expect(pauseBody({ days: 3, until })).toEqual({ days: 3 })
  })

  it('keeps the three reason states apart (absent = keep, empty = clear)', () => {
    expect(pauseBody({ days: 3 })).toEqual({ days: 3 })
    expect(pauseBody({ days: 3, reason: '' })).toEqual({ days: 3, reason: '' })
    expect(pauseBody({ days: 3, reason: '看线上表现' })).toEqual({ days: 3, reason: '看线上表现' })
    // 只写原因（不设期限）也是合法的一次 pause
    expect(pauseBody({ reason: '先看看' })).toEqual({ reason: '先看看' })
  })

  it('sends no body at all when nothing is given (the plain pause)', () => {
    expect(pauseBody()).toBeUndefined()
    expect(pauseBody({})).toBeUndefined()
    expect(pauseBody({ days: 0, until: 0 })).toBeUndefined()
  })

  it('turns a date input into local 09:00 and back', () => {
    const sec = watchUntilFromDate('2026-12-05')!
    const d = new Date(sec * 1000)
    expect([d.getFullYear(), d.getMonth() + 1, d.getDate(), d.getHours(), d.getMinutes()]).toEqual([2026, 12, 5, 9, 0])
    expect(watchDateInput(sec)).toBe('2026-12-05')
    expect(watchDateInput(undefined)).toBe('')
    expect(watchUntilFromDate('')).toBeUndefined()
    expect(watchUntilFromDate('2026/12/05')).toBeUndefined()
  })
})

function onDay(body: ReturnType<typeof pauseBody>): number {
  return body?.days ?? 0
}

describe('watch text', () => {
  it('reads 「观察中 · 到 <date> · <reason>」 when both are set', () => {
    const p = plan({ paused: true, paused_until: NOW + 3 * DAY, paused_reason: '看线上表现' })
    expect(planWatching(p)).toBe(true)
    expect(planWatchText(p, NOW)).toBe(`观察中 · 到 ${fmtWatchDate(NOW + 3 * DAY)} · 看线上表现`)
  })

  it('drops the part it does not have (date only, reason only)', () => {
    const untilOnly = plan({ paused: true, paused_until: NOW + 3 * DAY })
    expect(planWatchText(untilOnly, NOW)).toBe(`观察中 · 到 ${fmtWatchDate(NOW + 3 * DAY)}`)
    const reasonOnly = plan({ paused: true, paused_reason: ' 等反馈 ' })
    expect(reasonOnly.paused_until).toBeUndefined()
    expect(planWatchText(reasonOnly, NOW)).toBe('观察中 · 等反馈')
    // 单纯挂起（没有原因也没有期限）不是观察期
    expect(planWatchText(plan({ paused: true }), NOW)).toBe('')
    expect(planWatching(plan({ paused: true, paused_reason: '   ' }))).toBe(false)
  })

  it('says 「观察期已到，待决定」 once the deadline passed, and resumes reading 「观察中」 after extending', () => {
    const due = plan({ paused: true, paused_until: NOW - 60, paused_reason: '看线上表现' })
    expect(planWatchDue(due, NOW)).toBe(true)
    expect(planWatchText(due, NOW)).toBe('观察期已到，待决定')
    // 延长期限后回到「观察中」（到点那一刻算到期）
    expect(planWatchDue(due, NOW - 60)).toBe(true)
    expect(planWatchText(due, NOW - 61)).toContain('观察中 · 到')
    // 已继续 / 已结束的计划没有观察期
    expect(planWatchDue(plan({ paused: false, paused_until: NOW - 60 }), NOW)).toBe(false)
    expect(planWatchText(plan({ paused: false, paused_until: NOW - 60 }), NOW)).toBe('')
  })

  it('formats the date in the browser local time zone', () => {
    const sec = Math.floor(new Date(2026, 11, 5, 9, 0, 0, 0).getTime() / 1000)
    expect(fmtWatchDate(sec)).toBe('2026-12-05')
  })
})

describe('list badge and filter', () => {
  it('badges every watching plan and marks the ones already due', () => {
    expect(planWatchChip(plan({ paused: true, paused_until: NOW + DAY }), NOW)).toEqual({
      label: '观察中',
      due: false,
      title: `观察中 · 到 ${fmtWatchDate(NOW + DAY)}`,
    })
    const due = planWatchChip(plan({ paused: true, paused_until: NOW - 1 }), NOW)
    expect(due?.label).toBe('观察中')
    expect(due?.due).toBe(true)
    expect(due?.title).toBe('观察期已到，待决定')
    expect(planWatchChip(plan({ paused: true }), NOW)).toBeNull()
    expect(planWatchChip(plan(), NOW)).toBeNull()
  })

  it('filters the list down to the watching plans only', () => {
    const rows = [
      plan({ plan_id: 'a', paused: true, paused_until: NOW + DAY }),
      plan({ plan_id: 'b', paused: true }),
      plan({ plan_id: 'c' }),
      plan({ plan_id: 'd', paused: true, paused_reason: '看线上表现' }),
    ]
    expect(onlyWatching(rows).map((p) => p.plan_id)).toEqual(['a', 'd'])
  })
})
