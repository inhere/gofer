// 巡检回执的 web 显示（设计 2026-12-04 §R3 第 4 点）：跳过的轮次在调度历史里灰显可展开、
// 「巡检没有回执」卡的跳转、job 的 skip 徽标，以及新建 / 编辑表单里的「连续几轮无回执提醒」。
//
// 项目里没有 DOM 测试环境（只有 SSR），所以展示逻辑用纯函数验，页面接线按仓库既有做法用源码断言。
import { describe, expect, it } from 'vitest'
import { TODAY_CARD_KINDS } from '../api/today'
import { eventDetailText, eventLabel } from '../utils/eventMeta'
import { INBOX_KINDS, itemLink, kindLabelKey } from '../utils/inbox'
import { selfDecisionLabel } from '../utils/jobSelfResult'
import { scheduleHistoryRows } from '../utils/scheduleHistory'
import { cardLink } from '../utils/today'
import { setLocale } from '../store/locale'
import { t } from '../i18n'

const raw = (glob: Record<string, unknown>): string => Object.values(glob)[0] as string
const schedules = raw(import.meta.glob('./Schedules.vue', { eager: true, query: '?raw', import: 'default' }))
const newSchedule = raw(import.meta.glob('./NewSchedule.vue', { eager: true, query: '?raw', import: 'default' }))

function ev(type: string, detail?: Record<string, unknown>): never {
  return { seq: 1, type, detail: detail ? JSON.stringify(detail) : '', at: 0 } as never
}

describe('schedule.receipt_missing card', () => {
  it('is a known today card and inbox kind in both locales', () => {
    expect(TODAY_CARD_KINDS).toContain('schedule.receipt_missing')
    expect(INBOX_KINDS).toContain('schedule.receipt_missing')
    expect(kindLabelKey('schedule.receipt_missing')).toBe('inbox.kind.schedule.receipt_missing')
    setLocale('zh-CN')
    expect(t('today.kind.schedule.receipt_missing')).toBe('巡检没有回执')
    expect(t('inbox.kind.schedule.receipt_missing')).toBe('巡检没有回执')
    setLocale('en-US')
    expect(t('today.kind.schedule.receipt_missing')).toBe('No receipt from the runs')
    expect(t('inbox.kind.schedule.receipt_missing')).toBe('No receipt from the runs')
    setLocale('zh-CN')
  })

  it('opens the schedules page from the today card and from the inbox item', () => {
    expect(cardLink({ kind: 'schedule.receipt_missing', refs: { schedule_id: 'sch-1' } } as never)).toBe('/schedules')
    expect(itemLink({ kind: 'schedule.receipt_missing', refs: { schedule_id: 'sch-1' } } as never)).toBe('/schedules')
  })
})

describe('schedule run history', () => {
  it('labels the no-receipt event and explains how many runs were silent', () => {
    setLocale('zh-CN')
    expect(eventLabel('schedule.receipt_missing')).toBe('巡检没有回执')
    expect(eventDetailText(ev('schedule.receipt_missing', { schedule_id: 'sch-1', runs: 3, last_job_id: 'j-9' }))).toBe(
      '连续 3 轮没有回执 · j-9',
    )
    setLocale('en-US')
    expect(eventLabel('schedule.receipt_missing')).toBe('No receipt from the runs')
    setLocale('zh-CN')
  })

  it('reads a skip reported by the run itself as an expandable grey row', () => {
    setLocale('zh-CN')
    const rows = scheduleHistoryRows([
      ev('schedule.run_skipped', { schedule_id: 'sch-1', reason: 'receipt_skip', job_id: 'j-1', receipt_reason: '没有新 PR' }),
    ])
    expect(rows).toHaveLength(1)
    expect(rows[0].skipped).toBe(true)
    expect(rows[0].jobId).toBe('j-1')
    expect(rows[0].label).toBe('本轮跳过')
    expect(rows[0].detail).toBe('跳过：没有新 PR · j-1')
    // 没给理由时也说得清，不出现空冒号
    expect(eventDetailText(ev('schedule.run_skipped', { reason: 'receipt_skip', job_id: 'j-2' }))).toBe(
      '跳过（这轮没报内容） · j-2',
    )
    // 固定枚举的跳过原因照旧（不是 agent 报的）
    expect(eventDetailText(ev('schedule.run_skipped', { reason: 'precheck' }))).toBe('前置检查要求跳过')
    setLocale('en-US')
    expect(eventDetailText(ev('schedule.run_skipped', { reason: 'receipt_skip', receipt_reason: 'nothing new' }))).toBe(
      'skipped: nothing new',
    )
    setLocale('zh-CN')
  })

  it('keeps a failed run and the no-receipt row readable, with the job link', () => {
    setLocale('zh-CN')
    const rows = scheduleHistoryRows([
      ev('schedule.receipt_missing', { schedule_id: 'sch-1', runs: 3, last_job_id: 'j-9' }),
      ev('schedule.run_failed', { reason: 'precheck', error: 'exit 1', job_id: 'j-8' }),
    ])
    expect(rows[0].skipped).toBe(false)
    expect(rows[0].jobId).toBe('j-9')
    expect(rows[0].detail).toBe('连续 3 轮没有回执 · j-9')
    expect(rows[1].jobId).toBe('j-8')
    expect(rows[1].detail).toBe('precheck · exit 1 · j-8')
    // 空事件流（还没跑过）给空列表，页面显示空状态
    expect(scheduleHistoryRows([])).toEqual([])
    expect(scheduleHistoryRows(undefined)).toEqual([])
  })
})

describe('skip result badge', () => {
  it('names the skip decision in both locales', () => {
    setLocale('zh-CN')
    expect(selfDecisionLabel('skip')).toBe('跳过')
    setLocale('en-US')
    expect(selfDecisionLabel('skip')).toBe('skipped')
    setLocale('zh-CN')
  })
})

describe('receipt threshold wiring', () => {
  it('puts the number input in both the create and the edit form', () => {
    expect(newSchedule).toContain('data-test="new-missing-receipts"')
    expect(newSchedule).toContain('receiptAlertInvalid(health.value.missingReceipts)')
    expect(schedules).toContain('data-test="edit-missing-receipts"')
    expect(schedules).toContain('receiptAlertInvalid(editHealth.value.missingReceipts)')
  })

  it('shows the streak next to the threshold and loads the history when a row opens', () => {
    expect(schedules).toContain('data-test="detail-receipts"')
    expect(schedules).toContain("t('schedules.health.receipts', { n: s.missing_receipts ?? 0, max })")
    expect(schedules).toContain('listScheduleEvents(id)')
    expect(schedules).toContain('data-test="schedule-history"')
    // 跳过的轮次灰显，理由点开才出现
    expect(schedules).toContain(":class=\"{ 'hist-row--skip': row.skipped }\"")
    expect(schedules).toContain("v-if=\"row.detail && histShown(s.id, row.seq)\"")
  })
})
