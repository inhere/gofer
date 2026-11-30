// 「外部线程」小节的判定与格式化（设计 2026-11-30 闭环主干 §4）：thread link 的筛选、
// 小节该显示什么（没有 link 不渲染、403 显示无权限）、事件摘要单行截断。
import { describe, expect, it } from 'vitest'
import { summarizeThreadEvent, threadCard, threadLinks, threadsSection } from './workThread'
import type { ThreadEvent } from '../api/threads'
import type { WorkLink } from '../api/types'

function link(kind: WorkLink['kind'], ref: string): WorkLink {
  return { kind, ref }
}

function event(seq: number, summary = ''): ThreadEvent {
  return { seq, state: 'done', summary, created_at: 1700000000 + seq }
}

const idle = { denied: false, failed: false, loaded: 0 }

describe('threadLinks', () => {
  it('keeps only the thread links of a work item', () => {
    expect(threadLinks([link('job', 'job-1'), link('thread', 'th-1'), link('pr', 'o/r#1')])).toEqual([link('thread', 'th-1')])
  })

  it('is empty when the item has no thread link', () => {
    expect(threadLinks([link('plan', 'p1')])).toEqual([])
    expect(threadLinks([])).toEqual([])
  })
})

describe('threadsSection', () => {
  it('renders nothing at all without a thread link', () => {
    expect(threadsSection([link('job', 'job-1')], { denied: true, failed: true, loaded: 0 })).toBe('none')
  })

  it('says there is no permission when the server answered 403', () => {
    expect(threadsSection([link('thread', 'th-1')], { denied: true, failed: false, loaded: 0 })).toBe('denied')
  })

  it('shows a plain failure for other errors, and loading while nothing is back yet', () => {
    expect(threadsSection([link('thread', 'th-1')], { denied: false, failed: true, loaded: 0 })).toBe('error')
    expect(threadsSection([link('thread', 'th-1')], idle)).toBe('loading')
  })

  it('shows the thread once it is loaded', () => {
    expect(threadsSection([link('thread', 'th-1')], { denied: false, failed: false, loaded: 1 })).toBe('ready')
  })
})

describe('summarizeThreadEvent', () => {
  it('collapses the external text to one line', () => {
    expect(summarizeThreadEvent('第一个\n  第二  行')).toBe('第一个 第二 行')
  })

  it('truncates with an ellipsis past the limit and keeps short text whole', () => {
    expect(summarizeThreadEvent('abcdef', 3)).toBe('abc…')
    expect(summarizeThreadEvent(undefined)).toBe('')
  })
})

describe('threadCard', () => {
  it('keeps the newest N events, oldest first', () => {
    const events = [event(1), event(2), event(3)]
    expect(threadCard({ id: 'th-1' } as never, events, 2).events).toEqual([event(2), event(3)])
  })
})
