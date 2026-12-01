import { describe, expect, it } from 'vitest'
import type { WorkStageView } from '../api/types'
import {
  FLOW_STALE_DAYS,
  FLOW_STEPS,
  flowAgeSec,
  flowCard,
  flowCards,
  flowColumns,
  flowOverdue,
  flowTotal,
  narrowFlows,
} from './flowBoard'

const NOW = 1_700_000_000

function view(over: Partial<WorkStageView> = {}): WorkStageView {
  return {
    work_item_id: 'w-1',
    project_key: 'proj',
    template: 'feature',
    steps: ['design', 'review', 'plan', 'doing', 'verify', 'done'],
    step: 'review',
    step_index: 1,
    step_entered_at: NOW - 3600,
    status: 'active',
    level: 'record',
    review_max: 2,
    ...over,
  }
}

describe('flowAgeSec', () => {
  it('counts the seconds spent in the step', () => {
    expect(flowAgeSec(NOW - 7200, NOW)).toBe(7200)
  })

  it('never returns a negative age', () => {
    expect(flowAgeSec(NOW + 60, NOW)).toBe(0)
    expect(flowAgeSec(0, NOW)).toBe(0)
  })
})

describe('flowOverdue', () => {
  it('marks design / review after two days and verify after one', () => {
    expect(FLOW_STALE_DAYS.design).toBe(2)
    expect(FLOW_STALE_DAYS.review).toBe(2)
    expect(FLOW_STALE_DAYS.verify).toBe(1)
    expect(flowOverdue('review', 2 * 86400)).toBe(false)
    expect(flowOverdue('review', 2 * 86400 + 1)).toBe(true)
    expect(flowOverdue('verify', 86400 + 1)).toBe(true)
  })

  it('never marks a step that has no threshold', () => {
    expect(flowOverdue('plan', 30 * 86400)).toBe(false)
    expect(flowOverdue('doing', 30 * 86400)).toBe(false)
    expect(flowOverdue('ship-it', 30 * 86400)).toBe(false)
  })
})

describe('flowCard', () => {
  it('falls back to the work item id when the title is unknown', () => {
    expect(flowCard(view(), '', NOW).title).toBe('w-1')
    expect(flowCard(view(), '导出报表', NOW).title).toBe('导出报表')
  })

  it('carries the project, repo, blocked reason and the overdue flag', () => {
    const card = flowCard(view({ step: 'verify', repo: 'apps/api', status: 'blocked', blocked_reason: '等设备' }), 'T', NOW)
    expect(card).toMatchObject({
      id: 'w-1', title: 'T', projectKey: 'proj', repo: 'apps/api', step: 'verify',
      status: 'blocked', blockedReason: '等设备', ageSec: 3600, overdue: false,
    })
    const late = flowCard(view({ step: 'verify', step_entered_at: NOW - 2 * 86400 }), 'T', NOW)
    expect(late.overdue).toBe(true)
  })

  it('leaves repo and the blocked reason empty when the flow has none', () => {
    const card = flowCard(view(), 'T', NOW)
    expect(card.repo).toBe('')
    expect(card.blockedReason).toBe('')
    expect(card.projectKey).toBe('proj')
  })

  it('builds a card per flow, taking titles by id', () => {
    const cards = flowCards([view(), view({ work_item_id: 'w-2', step: 'doing' })], (id) => (id === 'w-2' ? '导出' : ''), NOW)
    expect(cards.map((c) => c.title)).toEqual(['w-1', '导出'])
  })
})

describe('flowColumns', () => {
  it('lists the five built-in steps in order, keeping only the ones in use', () => {
    const cards = flowCards([view({ step: 'doing' }), view({ step: 'design' })], (id) => id, NOW)
    const columns = flowColumns(cards)
    expect(columns.map((c) => c.step)).toEqual(['design', 'doing'])
    expect(FLOW_STEPS).toEqual(['design', 'review', 'plan', 'doing', 'verify'])
    expect(flowTotal(columns)).toBe(2)
  })

  it('appends custom step names after the built-in columns', () => {
    const cards = flowCards([view({ step: 'ship-it' }), view({ step: 'review', work_item_id: 'w-2' })], (id) => id, NOW)
    expect(flowColumns(cards).map((c) => c.step)).toEqual(['review', 'ship-it'])
  })

  it('keeps a small template flow in the doing and verify columns', () => {
    const small = view({ template: 'small', steps: ['doing', 'verify', 'done'], step: 'doing', step_index: 0 })
    expect(flowColumns(flowCards([small], (id) => id, NOW)).map((c) => c.step)).toEqual(['doing'])
  })

  it('sorts the longest wait first inside a column and counts each column', () => {
    const cards = flowCards(
      [
        view({ work_item_id: 'w-new', step_entered_at: NOW - 60 }),
        view({ work_item_id: 'w-old', step_entered_at: NOW - 3600 }),
      ],
      (id) => id,
      NOW,
    )
    const [review] = flowColumns(cards)
    expect(review.cards.map((c) => c.id)).toEqual(['w-old', 'w-new'])
    expect(review.cards.length).toBe(2)
  })

  it('is empty for no flows', () => {
    expect(flowColumns([])).toEqual([])
    expect(flowTotal([])).toBe(0)
  })
})

describe('narrowFlows', () => {
  it('keeps every flow without a project filter and one project otherwise', () => {
    const stages = [view(), view({ work_item_id: 'w-2', project_key: 'other' }), view({ work_item_id: 'w-3', project_key: undefined })]
    expect(narrowFlows(stages, '').length).toBe(3)
    expect(narrowFlows(stages, 'proj').map((v) => v.work_item_id)).toEqual(['w-1'])
    expect(narrowFlows(stages, 'other').map((v) => v.work_item_id)).toEqual(['w-2'])
  })
})
