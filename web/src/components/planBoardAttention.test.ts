// 计划看板「需关注」横条（issue gofer-jlrc ①）：条目真的渲染在列头之上，没有条目时整条不占位。
// 派生规则见 utils/planAttention.test.ts；这里只看组件渲染。
import { describe, expect, it } from 'vitest'
import { createSSRApp, h } from 'vue'
import { createMemoryHistory, createRouter } from 'vue-router'
import { renderToString } from 'vue/server-renderer'
import type { Job, Todo } from '../api/types'
import PlanBoard from './PlanBoard.vue'

function todo(over: Partial<Todo> = {}): Todo {
  return {
    todo_id: 't1',
    plan_id: 'p1',
    title: '条目',
    done: false,
    status: 'doing',
    created_at: 1_700_000_000,
    updated_at: 1_700_000_000,
    ...over,
  }
}

async function render(todos: Todo[], jobs: Job[] = []): Promise<string> {
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [{ path: '/:p(.*)*', component: { render: () => null } }],
  })
  const app = createSSRApp({
    render: () => h(PlanBoard, { todos, jobs, agents: [], busyIds: new Set<string>() }),
  })
  app.use(router)
  await router.push('/plans/p1')
  return renderToString(app)
}

describe('PlanBoard attention strip', () => {
  it('lists a failed todo with its reason and title above the columns', async () => {
    const html = await render([todo({ todo_id: 't1', title: '重写导入器', jobs: [{ id: 'j1', status: 'failed' }] })])
    expect(html).toContain('data-test="plan-attention"')
    expect(html).toContain('需关注 1')
    expect(html).toContain('job 失败')
    expect(html).toContain('重写导入器')
    // 横条在五列网格之前（列头之上）
    expect(html.indexOf('data-test="plan-attention"')).toBeLessThan(html.indexOf('data-test="plan-board"'))
    // 卡片照旧留在列里：横条是补充，不是替代
    expect(html).toContain('card-title')
  })

  it('covers dispatch errors, waiting for an answer and failed delivery', async () => {
    const html = await render([
      todo({ todo_id: 'a', title: 'A', status: 'ready', dispatch_error: 'no runner online' }),
      todo({ todo_id: 'b', title: 'B', jobs: [{ id: 'jb', status: 'pending_interaction' }] }),
      todo({ todo_id: 'c', title: 'C', jobs: [{ id: 'jc', status: 'done', delivery_state: 'failed' }] }),
    ])
    expect(html).toContain('需关注 3')
    expect(html).toContain('派发出错')
    expect(html).toContain('等回复')
    expect(html).toContain('交付失败')
  })

  it('takes no room when nothing needs attention', async () => {
    const html = await render([
      todo({ todo_id: 't1', jobs: [{ id: 'j1', status: 'running' }] }),
      todo({ todo_id: 't2', status: 'pending' }),
    ])
    expect(html).not.toContain('data-test="plan-attention"')
  })

  it('ignores finished todos even when their job failed', async () => {
    const html = await render([todo({ todo_id: 't1', status: 'done', jobs: [{ id: 'j1', status: 'failed' }] })])
    expect(html).not.toContain('data-test="plan-attention"')
  })

  it('resolves the job like the card does: a manual job_id falls back to plan.jobs', async () => {
    const jobs = [{ id: 'j9', status: 'failed' } as unknown as Job]
    const html = await render([todo({ todo_id: 't9', job_id: 'j9' })], jobs)
    expect(html).toContain('job 失败')
    expect(html).toContain('需关注 1')
  })
})
