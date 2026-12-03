// 计划页显示所属流程（设计 2026-12-01 §2.2、计划 L2）：详情页头的只读流程条与列表行的当前步
// 标记。纯逻辑在 utils/planFlow.ts（有自己的用例），这里只核对页面接线——用 SSR 渲染真实组件，
// 断言结构与无障碍属性，不在 .vue 源码里用正则匹配 CSS 细节。
import { describe, expect, it } from 'vitest'
import { createSSRApp, h } from 'vue'
import { renderToString } from 'vue/server-renderer'
import { createMemoryHistory, createRouter } from 'vue-router'
import type { Plan } from '../api/types'
import PlanOverviewRow from '../ui/PlanOverviewRow.vue'

const detail = Object.values(
  import.meta.glob('./PlanDetail.vue', { eager: true, query: '?raw', import: 'default' }),
)[0] as string

async function render(comp: unknown, props: Record<string, unknown>): Promise<string> {
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [{ path: '/:path(.*)*', component: { render: () => null } }],
  })
  const app = createSSRApp({ render: () => h(comp as never, props) })
  app.use(router)
  await router.push('/plans')
  await router.isReady()
  return renderToString(app)
}

function plan(over: Partial<Plan> = {}): Plan {
  return {
    plan_id: 'p-1',
    title: '导出报表',
    status: 'open',
    created_at: 1000,
    updated_at: 1000,
    ...over,
  }
}

describe('PlanOverviewRow flow badge', () => {
  it('shows the current step of the linked flow', async () => {
    const html = await render(PlanOverviewRow, {
      plan: plan({ work_item: { id: 'w-1', title: '导出', status: 'active', step: 'review', steps: ['design', 'review', 'doing'] } }),
    })
    expect(html).toContain('data-test="plan-flow-badge"')
    expect(html).toContain('评审')
    // 设计 2026-12-03 §4.4：小标记本身就是去流程页的链接
    expect(html).toMatch(/<a[^>]*data-test="plan-flow-badge"[^>]*>|<a[^>]*href="\/flows\/w-1"/)
    expect(html).toContain('href="/flows/w-1"')
  })

  it('renders no badge without a linked flow', async () => {
    const html = await render(PlanOverviewRow, { plan: plan() })
    expect(html).not.toContain('data-test="plan-flow-badge"')
    // 工作项只有 id / title（没有流程）时也不显示「当前步」
    const plain = await render(PlanOverviewRow, { plan: plan({ work_item: { id: 'w-1', title: '导出', status: 'open' } }) })
    expect(plain).not.toContain('data-test="plan-flow-badge"')
  })
})

describe('PlanDetail flow bar wiring', () => {
  it('draws the read-only bar from work_item.steps and opens the work item drawer', () => {
    for (const hook of ['data-test="plan-flow"', 'data-test="plan-flow-steps"', 'data-test="plan-flow-progress"', 'data-test="plan-flow-link"']) {
      expect(detail).toContain(hook)
    }
    // 纯逻辑走 utils/planFlow，步骤名与工作项流程同一份 i18n
    expect(detail).toContain('planFlowSteps(')
    expect(detail).toContain('stageStepLabel(r.name)')
    // 点流程条打开所属流程页（设计 2026-12-03 §4.4：流程有独立页，/flows/:id）
    expect(detail).toContain('workItemLink(flowItem.value)')
    expect(detail).toContain('@click="openFlowWorkItem"')
  })
})
