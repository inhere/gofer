// 计划看板「需关注」横条（issue gofer-jlrc ①）的纯逻辑：从 todo 投影派生「要人看一眼」的条目。
//
// 背景：columnOf（utils/planBoard）让最近一次 job 已 failed / timeout 的 todo 仍留在 doing 列，
// 卡片上只有一个红标签；一眼扫五列时容易漏掉。横条把这些条目集中列在列头之上，点一条打开
// 待办详情（PlanBoard 的 open 事件）。
//
// 本文件只做派生，不出文案（文案在 PlanBoard.vue 的 i18n），也不 import 任何运行时模块，
// 便于用 node 直接断言。
import type { BoardJob, BoardTodo } from './planBoard'

// jobs 投影（TodoJob）在看板需要的那几个字段之上多一个交付状态；Todo 多出来的字段结构上兼容。
export interface AttentionJob extends BoardJob {
  delivery_state?: string
}

export interface AttentionTodo extends BoardTodo {
  dispatch_error?: string
  jobs?: readonly AttentionJob[]
}

// 需要关注的原因。一个 todo 可能同时占几条（job 失败 + 交付失败），横条只显示优先级最高的
// 那条：同一个 todo 在一行里出现两次没有意义，点是点同一个详情抽屉。
export type AttentionKind =
  | 'dispatch_error'
  | 'awaiting_input'
  | 'job_failed'
  | 'job_timeout'
  | 'delivery_failed'

// 优先级：派发没起来（什么都没跑，最该先看）→ 等人回复（正在阻塞）→ job 失败 / 超时
// （交付失败通常是它带出来的后果，排在最后）。
const KIND_ORDER: readonly AttentionKind[] = [
  'dispatch_error',
  'awaiting_input',
  'job_failed',
  'job_timeout',
  'delivery_failed',
]

// 「等人回复」的 job 状态：pending_interaction 是 agent 提问等人答（gate / gofer_ask），
// awaiting_input 是同一件事的另一种状态口径，两个都算。
const AWAITING: Record<string, true> = { pending_interaction: true, awaiting_input: true }

export interface AttentionItem<T extends AttentionTodo = AttentionTodo> {
  todo: T
  kind: AttentionKind
  // 该条目的最近一次 job id（没有 job 时为空串，如派发就没起来的那种）。
  jobId: string
}

function latestJob(t: AttentionTodo): AttentionJob | undefined {
  return t.jobs && t.jobs.length > 0 ? t.jobs[0] : undefined
}

// attentionReasons：这个 todo 需要关注的全部原因，按优先级从高到低；已完结（done/skipped）
// 的一律不算——人已经收尾了，横条不该再喊它。
export function attentionReasons<T extends AttentionTodo>(t: T): AttentionKind[] {
  if (t.status === 'done' || t.status === 'skipped') {
    return []
  }
  const job = latestJob(t)
  const hit: Record<string, true> = {}
  if ((t.dispatch_error ?? '').trim() !== '') hit.dispatch_error = true
  if (job && AWAITING[job.status] === true) hit.awaiting_input = true
  if (job && job.status === 'failed') hit.job_failed = true
  if (job && job.status === 'timeout') hit.job_timeout = true
  if (job && (job.delivery_state ?? '') === 'failed') hit.delivery_failed = true
  return KIND_ORDER.filter((k) => hit[k] === true)
}

// attentionItems：横条的条目，一个 todo 一行（取最高优先级的原因），保持 todo 原顺序
// （与服务端次序一致，不重排）；没有需要关注的 todo 时返回空数组（横条不占位）。
// 泛型保持调用方原类型（看板传 Todo，点开时仍要传回 Todo 给 open 事件）。
export function attentionItems<T extends AttentionTodo>(todos: readonly T[]): AttentionItem<T>[] {
  const out: AttentionItem<T>[] = []
  for (const t of todos) {
    const reasons = attentionReasons(t)
    if (reasons.length === 0) continue
    out.push({ todo: t, kind: reasons[0], jobId: latestJob(t)?.id ?? '' })
  }
  return out
}
