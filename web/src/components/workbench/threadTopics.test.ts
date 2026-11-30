// 工作台侧栏每行的会话主题：有主题的行多一行（推断值灰显），没有主题的行保持原样。
// 纯规则在 threadTopics.ts 里单测；行上是 SSR 渲染断言（本仓库没有 DOM 测试环境）。
import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { createSSRApp, h } from 'vue'
import { createMemoryHistory, createRouter } from 'vue-router'
import { renderToString } from 'vue/server-renderer'
import { setLiveClientForTest } from '../../api/live'
import type { WorkbenchThread } from '../../api/types'
import { threadTopicOf, threadTopicsOf } from './threadTopics'
import WorkbenchSidebar from './WorkbenchSidebar.vue'

function thread(id: string, title = id): WorkbenchThread {
  return {
    id,
    kind: 'agent',
    status: 'idle',
    title,
    project_key: 'p',
    resumable: true,
    started_at: 1,
    updated_at: 2,
    turns: 1,
  }
}

async function render(threads: WorkbenchThread[], topics: Record<string, { topic?: string; topic_source?: string }>): Promise<string> {
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [{ path: '/:p(.*)*', component: { render: () => null } }],
  })
  const app = createSSRApp({
    render: () =>
      h(WorkbenchSidebar, {
        threads,
        selectedId: '',
        query: '',
        projectFilter: '',
        statusFilter: '',
        projectOptions: ['p'],
        showExec: false,
        hiddenExecCount: 0,
        orphanWaiting: 0,
        topics,
      }),
  })
  app.use(router)
  await router.push('/workbench')
  await router.isReady()
  return renderToString(app)
}

beforeEach(() => {
  // 名册与主题订阅都用 live()：SSR 里给一个空客户端，不建 WebSocket。
  setLiveClientForTest({ subscribe: () => () => {}, noteSeq: () => {}, status: () => 'connected', close: () => {} })
})

afterEach(() => {
  setLiveClientForTest(null)
})

describe('workbench thread topics', () => {
  it('reads the topic of the session behind a thread id', () => {
    const topics = threadTopicsOf([
      { session_id: 's1', topic: '整理发版流程', topic_source: 'human' },
      { session_id: 's2', topic: '   ', topic_source: 'human' },
    ])
    // 空主题不进表：与查不到会话同一条路
    expect(Object.keys(topics)).toEqual(['s1'])
    expect(threadTopicOf('s:s1', topics)).toMatchObject({ text: '整理发版流程', inferred: false, tag: '人工' })
    expect(threadTopicOf('r:s1', topics).text).toBe('整理发版流程')
    // 没有主题 / 不是会话线程（job 线程 j:）都不显示
    expect(threadTopicOf('s:s2', topics).text).toBe('')
    expect(threadTopicOf('j:j1', topics).text).toBe('')
    expect(threadTopicOf('s:missing', undefined).text).toBe('')
  })

  it('marks an inferred topic so the row can dim it', () => {
    const topics = threadTopicsOf([{ session_id: 's1', topic: 'web · dev', topic_source: 'inferred' }])
    expect(threadTopicOf('s:s1', topics)).toMatchObject({ text: 'web · dev', inferred: true, tag: '推断' })
  })

  it('renders the topic line on rows that have one and leaves the others alone', async () => {
    const html = await render(
      [thread('s:s1', '有主题的会话'), thread('s:s2', '没主题的会话')],
      threadTopicsOf([
        { session_id: 's1', topic: '整理发版流程', topic_source: 'human' },
        { session_id: 's2', topic: '', topic_source: 'human' },
      ]),
    )
    // 有主题：一行小字，title 放全文
    expect(html).toContain('data-test="thread-topic"')
    expect(html).toContain('title="整理发版流程"')
    expect(html.match(/data-test="thread-topic"/g) ?? []).toHaveLength(1)
    // 没有主题的行不多出空行，也不带推断样式的灰显
    expect(html).not.toContain('tp--inferred')
  })

  it('dims an inferred topic on the row', async () => {
    const html = await render(
      [thread('s:s1')],
      threadTopicsOf([{ session_id: 's1', topic: 'web · dev', topic_source: 'inferred' }]),
    )
    expect(html).toContain('data-test="thread-topic"')
    expect(html).toContain('tp--inferred')
  })
})
