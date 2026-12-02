import { describe, expect, it } from 'vitest'
import { createSSRApp, h } from 'vue'
import { createMemoryHistory, createRouter } from 'vue-router'
import { renderToString } from 'vue/server-renderer'
import type { TodayCard } from '../../api/today'
import DecisionCard from './DecisionCard.vue'

// 流程卡的文档（计划 2026-12-02 batch 25 §0 第 3 条）：后端在卡上带 doc_links，控制台把它渲染
// 成带 work=<工作项> 的阅读页链接，那边的批注就挂到这张卡的流程上。

const NOW = 1_760_000_000

function flowCard(over: Partial<TodayCard> = {}): TodayCard {
  return {
    key: 'stage:w-1',
    kind: 'stage',
    tag: '流程',
    urgency: 'normal',
    blocks: { score: 0, items: 0 },
    title: '导出改造',
    project_key: 'self',
    waiting_since: NOW - 60,
    activity_at: NOW - 60,
    summary: 'review 步等你批准',
    refs: { work_item_id: 'w-1' },
    actions: [{ id: 'stage_approve', label: '批准', style: 'ok' }],
    doc_links: [
      { role: 'design', path: 'docs/design/x.md' },
      { role: 'plan', path: 'docs/plans/y.md' },
    ],
    advice: null,
    ...over,
  }
}

async function render(props: Record<string, unknown>): Promise<string> {
  const router = createRouter({ history: createMemoryHistory(), routes: [{ path: '/:p(.*)*', component: { render: () => null } }] })
  const app = createSSRApp({ render: () => h(DecisionCard as never, props) })
  app.use(router)
  await router.push('/today')
  return renderToString(app)
}

describe('DecisionCard flow documents', () => {
  it('links each document into the reader carrying the flow it belongs to', async () => {
    const html = await render({ card: flowCard(), nowSec: NOW })
    expect(html).toContain('data-test="dc-docs"')
    for (const path of ['docs/design/x.md', 'docs/plans/y.md']) {
      const at = html.indexOf(`href="/projects/self/doc?path=${encodeURIComponent(path)}&amp;work=w-1"`)
      expect(at, `no reader link for ${path} in ${html}`).toBeGreaterThan(-1)
    }
    expect(html).toContain('docs/design/x.md')
    expect(html).toContain('docs/plans/y.md')
  })

  it('keeps the paths as plain text when the card names no project or no work item', async () => {
    const noWork = await render({ card: flowCard({ refs: {} }), nowSec: NOW })
    expect(noWork).not.toContain('/doc?path=')
    expect(noWork).toContain('docs/design/x.md')

    const noProject = await render({ card: flowCard({ project_key: undefined }), nowSec: NOW })
    expect(noProject).not.toContain('/doc?path=')
    expect(noProject).toContain('docs/plans/y.md')
  })

  it('shows no document line at all when the card carries none', async () => {
    const html = await render({ card: flowCard({ doc_links: undefined }), nowSec: NOW })
    expect(html).not.toContain('data-test="dc-docs"')
  })
})
