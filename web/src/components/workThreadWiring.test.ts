// 工作项详情里的「外部线程」小节接了真实接口（设计 2026-11-30 闭环主干 §4）：
// 有 thread link 才渲染，403 说无权限，pr link 先只显示链接文本。
// 与仓库其它界面测试同法：这里看源码接线（本项目没有 DOM 渲染测试工具），
// 判定逻辑本身在 utils/workThread.test.ts 里逐条断言。
import { describe, expect, it } from 'vitest'
import { dicts } from '../i18n'
import { threadLinks } from '../utils/workThread'

const mods = import.meta.glob(['./WorkDrawer.vue', '../api/threads.ts', '../utils/workThread.ts'], {
  eager: true,
  query: '?raw',
  import: 'default',
}) as Record<string, string>
const src = (n: string): string => {
  const k = Object.keys(mods).find((x) => x.endsWith(n))
  if (!k) throw new Error(`missing ${n}`)
  return mods[k]
}

describe('work item detail: external thread section', () => {
  it('renders the section only when the item has a thread link', () => {
    const v = src('WorkDrawer.vue')
    expect(v).toContain('data-test="work-thread"')
    expect(v).toContain(`v-if="threadSection !== 'none'"`)
    // 整节由 threadsSection 决定：没有 thread link 时是 none，不发请求也不渲染
    expect(v).toContain('threadsSection(detail.value?.links ?? [], threadLoad.value)')
    expect(threadLinks([{ kind: 'job', ref: 'job-1' }])).toEqual([])
  })

  it('shows the thread: source, key, state and owner, plus the newest events', () => {
    const v = src('WorkDrawer.vue')
    expect(v).toContain('getThread(l.ref, 10)')
    expect(v).toContain('threadCard(d.thread, d.events)')
    expect(v).toContain('c.thread.source')
    expect(v).toContain('c.thread.external_key')
    expect(v).toContain('c.thread.state')
    expect(v).toContain('c.thread.owner')
    expect(v).toContain('summarizeThreadEvent(e.summary)')
    expect(v).toContain('fmtAgo(e.created_at)')
    expect(v).toContain('data-test="work-thread-card"')
  })

  it('says there is no permission on a 403 instead of reporting an error', () => {
    const v = src('WorkDrawer.vue')
    expect(v).toContain('e.status === 403')
    expect(v).toContain('data-test="work-thread-denied"')
    expect(v).toContain(`t('work.thread.denied')`)
  })

  it('keeps a pr link as plain text for now', () => {
    const v = src('WorkDrawer.vue')
    // 只有 job / plan / todo / issue 有专门渲染，其余（pr、thread 等）走兜底的纯文本
    expect(v).toContain('<span v-else>{{ l.ref }}</span>')
    expect(v).not.toContain(`l.kind === 'pr'`)
  })

  it('reads the thread through the threads API module', () => {
    const v = src('threads.ts')
    expect(v).toContain('/v1/threads/${encodeURIComponent(id)}')
    expect(v).toContain('?events=')
  })

  it('has both language texts for the section', () => {
    for (const key of [
      'work.thread.title',
      'work.thread.loading',
      'work.thread.denied',
      'work.thread.error',
      'work.thread.limited',
      'work.thread.noEvents',
    ]) {
      for (const loc of ['zh-CN', 'en-US'] as const) {
        expect(Object.prototype.hasOwnProperty.call(dicts[loc], key), `${key} (${loc})`).toBe(true)
      }
    }
  })
})
