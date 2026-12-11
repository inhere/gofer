// 计划看板列头（issue gofer-x8lu）：空列（0 张卡）也必须显示列名 + 计数。
// 之前空列只留图标与「0」，看不出那一列是「就绪」还是「待验收」。这里只看渲染与样式。
import { describe, expect, it } from 'vitest'
import { createSSRApp, h } from 'vue'
import { createMemoryHistory, createRouter } from 'vue-router'
import { renderToString } from 'vue/server-renderer'
import { t } from '../i18n'
import type { Todo } from '../api/types'
import PlanBoard from './PlanBoard.vue'

function todo(over: Partial<Todo> = {}): Todo {
  return {
    todo_id: 't1',
    plan_id: 'p1',
    title: '条目',
    done: false,
    status: 'pending',
    created_at: 1_700_000_000,
    updated_at: 1_700_000_000,
    ...over,
  }
}

async function render(todos: Todo[]): Promise<string> {
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [{ path: '/:p(.*)*', component: { render: () => null } }],
  })
  const app = createSSRApp({
    render: () => h(PlanBoard, { todos, jobs: [], agents: [], busyIds: new Set<string>() }),
  })
  app.use(router)
  await router.push('/plans/p1')
  return renderToString(app)
}

const boardSource = Object.values(
  import.meta.glob('./PlanBoard.vue', { eager: true, query: '?raw', import: 'default' }),
)[0] as string

// 一列一块（<section 之后到下一列之前）：列头里的名字与计数一起看。
function columnSections(html: string): string[] {
  return html.split('<section ').slice(1)
}

// SSR 的 span 上还带 scoped 属性（data-v-…），只认类名与文字。
function hasName(section: string, label: string): boolean {
  return new RegExp(`<span class="col-name"[^>]*>${label}</span>`).test(section)
}

describe('plan board column headers', () => {
  // pending / doing / done 有卡片，ready 与 needs_review 是空列（截图里的那种状态）。
  const todos = [
    todo({ todo_id: 't1', title: 'A', status: 'pending' }),
    todo({ todo_id: 't2', title: 'B', status: 'doing' }),
    todo({ todo_id: 't3', title: 'C', status: 'done' }),
  ]

  it('keeps the name next to the count in an empty column', async () => {
    const html = await render(todos)
    const empty = columnSections(html).filter((c) => c.includes('data-col-count="0"'))
    expect(empty).toHaveLength(2)
    expect(hasName(empty[0], t('plans.board.label.ready'))).toBe(true)
    expect(hasName(empty[1], t('plans.board.label.needsReview'))).toBe(true)
    // 计数仍在列名旁边
    for (const section of empty) {
      expect(section).toContain('<span class="col-count"')
      expect(section).toContain('>0</span>')
    }
  })

  it('names every column, empty or not', async () => {
    const cols = columnSections(await render(todos))
    const labels = [
      t('plans.board.label.pending'),
      t('plans.board.label.ready'),
      t('plans.board.label.doing'),
      t('plans.board.label.needsReview'),
      t('plans.board.label.done'),
    ]
    expect(cols).toHaveLength(5)
    labels.forEach((label, i) => {
      expect(hasName(cols[i], label)).toBe(true)
      expect(cols[i]).toContain('<span class="col-count"')
    })
  })

  it('does not hide the empty column name in the stylesheet', () => {
    // 空列的窄轨道照旧（gofer-5inz），但列名不能整块收起，窄到放不下时折行。
    const rule = boardSource.match(/\.col--empty \.col-name \{([^}]*)\}/)?.[1] ?? ''
    expect(rule).not.toBe('')
    expect(rule).not.toContain('display: none')
    expect(rule).toContain('white-space: normal')
  })
})
