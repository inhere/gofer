// issue 正文（抽屉与详情页共用）的渲染断言：标题 / 正文 / 备注 / 评论 / 关系都在，
// 只读身份下保存与评论灰显并给出原因，备注与评论里的引用/文档路径走 DocLinkText。
import { describe, expect, it, vi } from 'vitest'
import { createSSRApp, h } from 'vue'
import { renderToString } from 'vue/server-renderer'
import { createMemoryHistory, createRouter } from 'vue-router'
import IssueDetailBody from './IssueDetailBody.vue'
import type { TrackerIssueView } from '../api/types'

vi.mock('../api/client', () => ({
  listRefs: () => Promise.resolve({ items: [] }),
}))
vi.mock('dompurify', () => ({ default: { sanitize: (html: string) => html } }))

const issue: TrackerIssueView = {
  id: 'gofer-demo',
  title: '一条 issue',
  type: 'task',
  status: 'open',
  priority: 2,
  description: '正文里的文档 docs/plan.md',
  design: '设计里提到 @issue:gofer-other',
  tags: ['tag-a'],
  created_by: 'alice',
  created_at: '2026-12-01T10:00:00Z',
  notes: [{ at: '2026-12-02T10:00:00Z', by: 'bob', text: '备注说见 @plan-2612091414-47c371' }],
  comments: [{ at: '2026-12-03T10:00:00Z', by: 'carol', text: '评论' }],
}

async function render(props: Record<string, unknown>): Promise<string> {
  const app = createSSRApp({ render: () => h(IssueDetailBody, props as never) })
  app.use(createRouter({ history: createMemoryHistory(), routes: [{ path: '/:p(.*)*', component: { render: () => null } }] }))
  return renderToString(app)
}

describe('IssueDetailBody', () => {
  it('renders the issue fields, notes and comments', async () => {
    const html = await render({ issue, saving: false, expectedRev: 3, allIssues: [] })
    // 编号由外壳显示（抽屉标题行 / 详情页页头），正文里不重复
    expect(html).not.toContain('data-test="drawer-issue-id"')
    expect(html).toContain('value="一条 issue"')
    expect(html).toContain('tag-a')
    expect(html).toContain('备注说见')
    expect(html).toContain('评论')
  })

  it('links the references written in a note', async () => {
    const html = await render({ issue, saving: false, expectedRev: 3, allIssues: [] })
    expect(html).toContain('href="/ref/plan/plan-2612091414-47c371"')
  })

  it('disables the save and comment actions for a read-only caller', async () => {
    const html = await render({ issue, saving: false, expectedRev: 3, allIssues: [], writeBlock: '只读' })
    expect(html).toContain('disabled title="只读"')
    expect(html.match(/disabled title="只读"/g)?.length).toBe(2)
  })

  it('shows the parent and children relations from the repository list', async () => {
    const issueless = { ...issue, id: 'gofer-child', parent: 'gofer-parent' }
    const html = await render({
      issue: issueless,
      saving: false,
      expectedRev: 1,
      allIssues: [
        { id: 'gofer-parent', title: '父条目', status: 'open' },
        { id: 'gofer-child', title: '一条 issue', status: 'open', parent: 'gofer-parent' },
      ],
    })
    expect(html).toContain('data-test="relations"')
    expect(html).toContain('父条目')
  })
})
