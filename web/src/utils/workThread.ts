// 工作项详情里的「外部线程」小节（设计 2026-11-30 闭环主干 §4）：工作项的 link 里有
// kind='thread' 时，按 link 的 ref 读 GET /v1/threads/{id} 显示来源、线程键、状态、承接方与
// 最近几条事件。这里只放纯判定与文案格式化，拉数据在组件里做：
// - 没有 thread link 就整节不渲染（不是空小节）；
// - 服务端 403（没有 thread.read）显示「无权限查看」，不当错误；
// - 事件摘要是外部原文，单行截断。
import type { ExternalThread, ThreadEvent } from '../api/threads'
import type { WorkLink } from '../api/types'

// threadLinks 是工作项上的外部线程 link（一条工作项一般只有一个）。
export function threadLinks(links: WorkLink[]): WorkLink[] {
  return links.filter((l) => l.kind === 'thread')
}

// ThreadLoad 是一次加载的结果：denied = 403，failed = 其它失败，loaded = 读到的线程数。
export interface ThreadLoad {
  denied: boolean
  failed: boolean
  loaded: number
}

// ThreadsSection 是小节当前该显示什么：none 整节不渲染。
export type ThreadsSection = 'none' | 'denied' | 'error' | 'loading' | 'ready'

export function threadsSection(links: WorkLink[], load: ThreadLoad): ThreadsSection {
  if (threadLinks(links).length === 0) return 'none'
  if (load.denied) return 'denied'
  if (load.failed) return 'error'
  if (load.loaded <= 0) return 'loading'
  return 'ready'
}

// summarizeThreadEvent 把外部事件摘要压成一行并按 n 截断（外部原文可能很长或带换行）。
export function summarizeThreadEvent(summary: string | undefined, n = 60): string {
  const s = (summary ?? '').replace(/\s+/g, ' ').trim()
  if (s.length <= n) return s
  return `${s.slice(0, n)}…`
}

// threadCard 是小节里一张卡片的数据：线程本身 + 要显示的事件（最早的在前，最多 n 条）。
export interface ThreadCard {
  thread: ExternalThread
  events: ThreadEvent[]
}

export function threadCard(thread: ExternalThread, events: ThreadEvent[], n = 10): ThreadCard {
  return { thread, events: events.slice(-n) }
}
