import { beforeEach, describe, expect, it } from 'vitest'
import { setLocale } from '../store/locale'
import type { PlanWorkItem } from '../api/types'
import {
  planFlowBadge,
  planFlowHasSteps,
  planFlowStepName,
  planFlowSteps,
  progressTextOf,
  workItemLink,
} from './planFlow'

const FEATURE = ['design', 'review', 'plan', 'doing', 'verify', 'done']

function item(over: Partial<PlanWorkItem> = {}): PlanWorkItem {
  return { id: 'w-1', title: '导出报表', status: 'doing', step: 'doing', steps: FEATURE, ...over }
}

beforeEach(() => {
  setLocale('zh-CN')
})

describe('planFlowSteps', () => {
  it('marks the earlier steps passed, the current one current and the rest future', () => {
    const rows = planFlowSteps(item(), null)
    expect(rows.map((r) => r.name)).toEqual(FEATURE)
    expect(rows.map((r) => r.state)).toEqual(['passed', 'passed', 'passed', 'current', 'future', 'future'])
  })

  it('puts the plan progress next to the doing step only', () => {
    const rows = planFlowSteps(item(), { done: 3, total: 5 })
    expect(rows[3].progressText).toBe('3/5')
    expect(rows.filter((r) => r.progressText).length).toBe(1)
    // doing 之外没有进度那一行（即使计划有进度）
    expect(rows[0].progressText).toBe('')
    expect(rows[5].progressText).toBe('')
  })

  it('marks every step passed once the flow ended', () => {
    for (const status of ['done', 'dropped']) {
      expect(planFlowSteps(item({ status, step: undefined }), null).every((r) => r.state === 'passed')).toBe(true)
    }
  })

  it('has no current step when the server sent no step name', () => {
    const rows = planFlowSteps(item({ step: undefined }), null)
    expect(rows.every((r) => r.state === 'future')).toBe(true)
  })

  it('has no rows without steps', () => {
    expect(planFlowSteps(item({ steps: undefined }), null)).toEqual([])
  })

  it('hides the progress when the plan has nothing to measure', () => {
    expect(planFlowSteps(item(), { done: 0, total: 0 })[3].progressText).toBe('')
    expect(planFlowSteps(item(), null)[3].progressText).toBe('')
  })
})

describe('progressTextOf', () => {
  it('writes done / total and nothing for zero total', () => {
    expect(progressTextOf({ done: 2, total: 7 })).toBe('2/7')
    expect(progressTextOf({ done: 0, total: 0 })).toBe('')
    expect(progressTextOf(null)).toBe('')
  })
})

describe('texts and links', () => {
  it('translates the current step and builds the list badge', () => {
    expect(planFlowStepName(item())).toBe('实施')
    expect(planFlowBadge(item())).toBe('流程 · 实施')
    // 自定义步名原样显示
    expect(planFlowBadge(item({ step: 'ship-it' }))).toBe('流程 · ship-it')
  })

  it('has no badge without a flow', () => {
    expect(planFlowBadge(item({ step: undefined }))).toBe('')
    expect(planFlowBadge(null)).toBe('')
    expect(planFlowStepName(undefined)).toBe('')
  })

  it('knows when a flow bar can be drawn', () => {
    expect(planFlowHasSteps(item())).toBe(true)
    expect(planFlowHasSteps(item({ steps: undefined }))).toBe(false)
    expect(planFlowHasSteps(item({ steps: [] }))).toBe(false)
    expect(planFlowHasSteps(null)).toBe(false)
  })

  it('links to the flow page', () => {
    // 设计 2026-12-03 §4.4：所属流程有独立页，计划页的链接指到 /flows/:id
    expect(workItemLink(item())).toBe('/flows/w-1')
    expect(workItemLink(item({ id: 'w/1' }))).toBe('/flows/w%2F1')
    expect(workItemLink(null)).toBe('')
  })

  it('speaks English too', () => {
    setLocale('en-US')
    expect(planFlowStepName(item())).toBe('Implementation')
    expect(planFlowBadge(item())).toBe('Flow · Implementation')
  })
})
