// 计划看板「需关注」横条（utils/planAttention.ts，issue gofer-jlrc ①）：派生规则 + 看板
// 真的用了它（组件按源码断言，沿用 planDetailTabs.test.ts / todoContinue.test.ts 的做法）。
import { describe, expect, it } from 'vitest'
import { attentionItems, attentionReasons, type AttentionTodo } from './planAttention'

function todo(over: Partial<AttentionTodo> = {}): AttentionTodo {
  return { todo_id: 't1', title: '条目', status: 'doing', ...over }
}

describe('attentionReasons', () => {
  it('flags a failed or timed-out latest job', () => {
    expect(attentionReasons(todo({ jobs: [{ id: 'j1', status: 'failed' }] }))).toEqual(['job_failed'])
    expect(attentionReasons(todo({ jobs: [{ id: 'j1', status: 'timeout' }] }))).toEqual(['job_timeout'])
  })

  it('flags a job waiting for an answer, in both status spellings', () => {
    expect(attentionReasons(todo({ jobs: [{ id: 'j1', status: 'pending_interaction' }] }))).toEqual(['awaiting_input'])
    expect(attentionReasons(todo({ jobs: [{ id: 'j1', status: 'awaiting_input' }] }))).toEqual(['awaiting_input'])
  })

  it('flags a dispatch that never started a job', () => {
    expect(attentionReasons(todo({ status: 'ready', dispatch_error: 'no runner online' }))).toEqual(['dispatch_error'])
    // 空串 / 空白不算（服务端成功后清空）
    expect(attentionReasons(todo({ status: 'ready', dispatch_error: '  ' }))).toEqual([])
  })

  it('flags a failed delivery of the latest job', () => {
    expect(attentionReasons(todo({ jobs: [{ id: 'j1', status: 'done', delivery_state: 'failed' }] }))).toEqual([
      'delivery_failed',
    ])
  })

  it('ignores healthy, unfinished and finished todos', () => {
    expect(attentionReasons(todo())).toEqual([])
    expect(attentionReasons(todo({ jobs: [{ id: 'j1', status: 'running' }] }))).toEqual([])
    expect(attentionReasons(todo({ jobs: [{ id: 'j1', status: 'needs_review' }] }))).toEqual([])
    expect(attentionReasons(todo({ status: 'done', jobs: [{ id: 'j1', status: 'failed' }] }))).toEqual([])
    expect(attentionReasons(todo({ status: 'skipped', jobs: [{ id: 'j1', status: 'timeout' }] }))).toEqual([])
  })

  it('ranks a dispatch error above a failed job and a failed job above its delivery', () => {
    const both = todo({ dispatch_error: 'boom', jobs: [{ id: 'j1', status: 'failed', delivery_state: 'failed' }] })
    expect(attentionReasons(both)).toEqual(['dispatch_error', 'job_failed', 'delivery_failed'])
    const awaiting = todo({ jobs: [{ id: 'j1', status: 'pending_interaction', delivery_state: 'failed' }] })
    expect(attentionReasons(awaiting)).toEqual(['awaiting_input', 'delivery_failed'])
  })

  it('only looks at the latest job (jobs are newest first)', () => {
    const t = todo({
      jobs: [
        { id: 'j2', status: 'running' },
        { id: 'j1', status: 'failed' },
      ],
    })
    expect(attentionReasons(t)).toEqual([])
  })
})

describe('attentionItems', () => {
  it('lists one row per todo, in todo order, with the top reason and its job id', () => {
    const items = attentionItems([
      todo({ todo_id: 'a', jobs: [{ id: 'j-a', status: 'failed' }] }),
      todo({ todo_id: 'b', status: 'ready' }),
      todo({ todo_id: 'c', status: 'ready', dispatch_error: 'no runner' }),
      todo({ todo_id: 'd', jobs: [{ id: 'j-d', status: 'pending_interaction', delivery_state: 'failed' }] }),
    ])
    expect(items.map((i) => [i.todo.todo_id, i.kind, i.jobId])).toEqual([
      ['a', 'job_failed', 'j-a'],
      ['c', 'dispatch_error', ''],
      ['d', 'awaiting_input', 'j-d'],
    ])
  })

  it('is empty when nothing needs attention (the strip takes no space)', () => {
    expect(attentionItems([])).toEqual([])
    expect(attentionItems([todo({ jobs: [{ id: 'j1', status: 'done' }] })])).toEqual([])
  })
})

describe('PlanBoard wiring', () => {
  it('renders the 需关注 strip above the columns and opens the todo on click', async () => {
    const raw = import.meta.glob('../components/PlanBoard.vue', { eager: true, query: '?raw', import: 'default' })
    const board = Object.values(raw)[0] as string
    expect(board).toContain("from '../utils/planAttention'")
    expect(board).toContain('attentionItems(')
    // 没有条目时不占位
    expect(board).toContain('v-if="attention.length > 0"')
    expect(board).toContain('data-test="plan-attention"')
    // 点一条 → 打开待办详情抽屉（复用既有的 open 事件）
    expect(board).toContain("emit('open', item.todo)")
    // 三种原因各有文案（i18n key 在模板里按 kind 拼）
    expect(board).toContain('plans.board.attention.kind.')
  })
})
