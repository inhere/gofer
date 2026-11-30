// 外部线程的只读接口（docs/reference/http-api.md「External threads」，设计 2026-11-30
// 闭环主干 §4 / §5）：GET /v1/threads 列表、GET /v1/threads/{id} 单个 + 最近事件。
// 只读：新建 / 编辑由调度器与触发配置负责，控制台只展示。
// 事件里没有原始 payload 与去重键（服务端不下发），所以这里也不声明它们。
import { request } from './client'

export type ThreadState = 'open' | 'idle' | 'closed'

export type ThreadEventState = 'pending' | 'dispatched' | 'done' | 'dropped'

export interface ThreadEvent {
  seq: number
  kind?: string
  summary?: string
  state: ThreadEventState
  batch?: number
  dispatch_ref?: string
  created_at: number
  dispatched_at?: number
  done_at?: number
}

export interface ExternalThread {
  id: string
  // 来源：建这个线程的触发名
  source: string
  // 线程键（IM 会话 id / PR 坐标 / 触发模板渲染的值），(source, external_key) 唯一
  external_key: string
  project_key?: string
  work_item_id?: string
  // 承接方地址：job | seat:<名> | team:<名> | session:<id>
  owner: string
  state: ThreadState
  reply_target?: string
  cursor?: string
  created_at: number
  last_event_at: number
  last_dispatch_at: number
  dispatch_day?: string
  dispatch_count: number
  // limited_at 有值 = 当日派送上限拦住了排队的事件（0/缺省 = 现在没被拦）
  limited_at?: number
}

export interface ThreadDetail {
  thread: ExternalThread
  work_item_id?: string
  events: ThreadEvent[]
}

export interface ThreadListOpts {
  project?: string
  owner?: string
  state?: ThreadState
  source?: string
  limit?: number
}

export function listThreads(opts: ThreadListOpts = {}): Promise<ExternalThread[]> {
  const q = new URLSearchParams()
  if (opts.project) q.set('project', opts.project)
  if (opts.owner) q.set('owner', opts.owner)
  if (opts.state) q.set('state', opts.state)
  if (opts.source) q.set('source', opts.source)
  if (opts.limit) q.set('limit', String(opts.limit))
  const qs = q.toString()
  return request<{ threads: ExternalThread[] }>(`/v1/threads${qs ? `?${qs}` : ''}`).then((r) => r.threads ?? [])
}

// getThread 读一个线程和它最近 events 条事件（缺省 10 条，服务端按最早的在前返回）。
export function getThread(id: string, events = 10): Promise<ThreadDetail> {
  const q = events > 0 ? `?events=${events}` : ''
  return request<ThreadDetail>(`/v1/threads/${encodeURIComponent(id)}${q}`)
}
