import type { AttachmentRef } from '../../api/types'
import { t } from '../../i18n'

export type ACPEventKind =
  | 'prompt'
  | 'message'
  | 'thought'
  | 'tool'
  | 'permission'
  | 'plan'
  | 'usage'
  | 'stop'
  | 'truncated'
  | 'session_note'

export interface ACPEventBase {
  seq: number
  kind: ACPEventKind
  truncated?: boolean
}

export interface ACPTextEvent extends ACPEventBase {
  kind: 'prompt' | 'message' | 'thought'
  text: string
  // 附图（gofer-ha0x）：发出这条消息时附的图片，历史里在气泡下显示缩略图。
  attachments?: AttachmentRef[]
  // gofer 注入的规则（R9）：服务端把 prompt 正文里的注入段拆到这里，显示时折成一行。
  injected?: string
}

export interface ACPToolLocation {
  path: string
  line?: number
}

export interface ACPToolEvent extends ACPEventBase {
  kind: 'tool'
  tool_call_id: string
  title?: string
  tool_kind?: string
  status?: string
  raw_input?: string
  raw_output?: string
  locations?: ACPToolLocation[]
}

export interface ACPPermissionEvent extends ACPEventBase {
  kind: 'permission'
  tool_call_id?: string
  title?: string
  tool_kind?: string
  outcome?: string
  option_id?: string
  option_kind?: string
  auto?: boolean
  reason?: string
}

export interface ACPPlanEntry {
  content: string
  priority?: string
  status?: string
}

export interface ACPPlanEvent extends ACPEventBase {
  kind: 'plan'
  entries?: ACPPlanEntry[]
}

export interface ACPUsageEvent extends ACPEventBase {
  kind: 'usage'
  used?: number
  input_tokens?: number
  output_tokens?: number
  total_tokens?: number
  cost_usd?: number
  raw?: string
}

export interface ACPStopEvent extends ACPEventBase {
  kind: 'stop'
  stop_reason?: string
}

export interface ACPTruncatedEvent extends ACPEventBase {
  kind: 'truncated'
  skipped: number
}

// 会话备注：服务端在会话转录里留的一行说明（如重启前的提问已失效），按 code 显示文案。
export interface ACPSessionNoteEvent extends ACPEventBase {
  kind: 'session_note'
  code?: string
}

export type ACPEvent =
  | ACPTextEvent
  | ACPToolEvent
  | ACPPermissionEvent
  | ACPPlanEvent
  | ACPUsageEvent
  | ACPStopEvent
  | ACPTruncatedEvent
  | ACPSessionNoteEvent

export interface ACPRound {
  jobId: string
  events: ACPEvent[]
}

const ACP_KINDS = new Set<ACPEventKind>([
  'prompt',
  'message',
  'thought',
  'tool',
  'permission',
  'plan',
  'usage',
  'stop',
  'truncated',
  'session_note',
])

export function isACPEvent(value: unknown): value is ACPEvent {
  if (typeof value !== 'object' || value == null) return false
  const candidate = value as { seq?: unknown; kind?: unknown }
  return typeof candidate.seq === 'number'
    && typeof candidate.kind === 'string'
    && ACP_KINDS.has(candidate.kind as ACPEventKind)
}

// ACPNotice is a server-side explanation sent on the ACP stream instead of records
// (gofer-e2x7): the job runs where its structured record cannot reach this server —
// a peer gofer, or a worker whose protocol predates the acp.jsonl mirror.
export interface ACPNotice {
  seq: number
  kind: 'notice'
  code: string
  text: string
  worker_id?: string
  worker_protocol?: number
  min_protocol?: number
}

export function isACPNotice(value: unknown): value is ACPNotice {
  if (typeof value !== 'object' || value == null) return false
  const candidate = value as { kind?: unknown; code?: unknown }
  return candidate.kind === 'notice' && typeof candidate.code === 'string'
}

// acpNoticeText renders a notice for the workbench; unknown codes fall back to the
// server's own text.
export function acpNoticeText(notice: ACPNotice): string {
  switch (notice.code) {
    case 'acp_mirror_unsupported':
      return t('workbench.acp.mirrorUnsupported', {
        worker: notice.worker_id ?? '',
        protocol: notice.worker_protocol ?? '?',
        min: notice.min_protocol ?? '?',
      })
    case 'acp_mirror_peer':
      return t('workbench.acp.mirrorPeer')
    default:
      return notice.text
  }
}

// reduceACPEvents projects transport events into the ordered display model. A tool
// keeps the position of its first sighting while later status/content fields replace
// only values the update actually carries.
export function reduceACPEvents(events: readonly ACPEvent[]): ACPEvent[] {
  const result: ACPEvent[] = []
  const toolIndex = new Map<string, number>()

  for (const event of events) {
    if (event.kind === 'tool') {
      const index = toolIndex.get(event.tool_call_id)
      if (index == null) {
        toolIndex.set(event.tool_call_id, result.length)
        result.push(cloneEvent(event))
      } else {
        const previous = result[index] as ACPToolEvent
        result[index] = mergeDefined(previous, event)
      }
      continue
    }

    const previous = result[result.length - 1]
    if (event.kind === 'thought' && previous?.kind === 'thought') {
      result[result.length - 1] = {
        ...previous,
        seq: event.seq,
        text: previous.text + event.text,
        truncated: previous.truncated || event.truncated || undefined,
      }
      continue
    }
    if (event.kind === 'truncated' && previous?.kind === 'truncated') {
      result[result.length - 1] = {
        ...previous,
        seq: event.seq,
        skipped: previous.skipped + event.skipped,
      }
      continue
    }
    result.push(cloneEvent(event))
  }

  return result
}

export function groupACPRounds(
  jobIds: readonly string[],
  eventsByJob: Readonly<Record<string, readonly ACPEvent[]>>,
): ACPRound[] {
  return jobIds.map((jobId) => ({
    jobId,
    // The workbench timeline keeps the user's words, the agent's reply, the tool
    // calls (collapsed by default, design §7) and the permission decisions that
    // are shown inline as approval cards. Thoughts / plans / usage / stop stay in
    // the job detail.
    events: reduceACPEvents(eventsByJob[jobId] ?? []).filter(
      (event) => event.kind === 'prompt'
        || event.kind === 'message'
        || event.kind === 'tool'
        || event.kind === 'permission'
        || event.kind === 'session_note',
    ),
  }))
}

// Timeline blocks：文本气泡与「工具调用」分组交替出现，工具调用默认折叠（设计稿 §7）。
// 连续的工具调用合成一组，权限决策单独成卡（内嵌在对话里）。
export type ACPTimelineBlock =
  | { kind: 'text'; event: ACPTextEvent }
  | { kind: 'permission'; event: ACPPermissionEvent }
  | { kind: 'note'; event: ACPSessionNoteEvent }
  | { kind: 'tools'; events: ACPToolEvent[]; failed: number; running: number }

export function timelineBlocks(events: readonly ACPEvent[]): ACPTimelineBlock[] {
  const blocks: ACPTimelineBlock[] = []
  let tools: ACPToolEvent[] = []
  const flush = (): void => {
    if (tools.length === 0) return
    const failed = tools.filter((tool) => tool.status === 'failed').length
    const running = tools.filter((tool) => tool.status === 'pending' || tool.status === 'in_progress').length
    blocks.push({ kind: 'tools', events: tools, failed, running })
    tools = []
  }
  for (const event of events) {
    if (event.kind === 'tool') {
      tools = [...tools, event]
      continue
    }
    if (event.kind === 'prompt' || event.kind === 'message') {
      // 空白文本片段（无附图、未截断）不渲染气泡，也不要把连续工具调用拆散成多个独立节点。
      if (
        event.kind === 'message'
        && event.text.trim() === ''
        && !(event.attachments && event.attachments.length > 0)
        && !event.truncated
      ) {
        continue
      }
      flush()
      blocks.push({ kind: 'text', event })
    } else if (event.kind === 'permission') {
      flush()
      blocks.push({ kind: 'permission', event })
    } else if (event.kind === 'session_note') {
      flush()
      blocks.push({ kind: 'note', event })
    }
    // thought / plan / usage / stop / truncated 不在对话时间线渲染，不得打断连续工具调用分组。
  }
  flush()
  return blocks
}

// permissionOutcome 把 ACP 权限事件归成三类展示口径：批准 / 拒绝 / 自动批准。
export function permissionOutcome(event: ACPPermissionEvent): 'allowed' | 'denied' | 'auto' {
  if (event.auto) return 'auto'
  const outcome = (event.outcome ?? '').toLowerCase()
  if (outcome.includes('reject') || outcome.includes('deny') || outcome.includes('denied')) return 'denied'
  return 'allowed'
}

// emptyRoundNote 是一轮没有任何结构化事件时的说明。流已连上（live）的轮次还在运行，
// 「暂无记录」会误导：等输入的会话显示就绪，运行中的显示在等第一条输出。
export function emptyRoundNote(status: string, live: boolean): string {
  if (live && status === 'awaiting_input') return t('workbench.acp.ready')
  if (live && status !== '' && !['done', 'failed', 'timeout', 'cancelled'].includes(status)) {
    return t('workbench.acp.running')
  }
  return t('workbench.acp.empty')
}

export function visibleRoundIDs(jobIds: readonly string[], count = 3): string[] {
  if (count <= 0) return []
  return jobIds.slice(Math.max(0, jobIds.length - count))
}

function cloneEvent<T extends ACPEvent>(event: T): T {
  if (event.kind === 'tool' && event.locations) {
    return { ...event, locations: event.locations.map((location) => ({ ...location })) }
  }
  if (event.kind === 'plan' && event.entries) {
    return { ...event, entries: event.entries.map((entry) => ({ ...entry })) }
  }
  return { ...event }
}

function mergeDefined(previous: ACPToolEvent, update: ACPToolEvent): ACPToolEvent {
  const merged: ACPToolEvent = { ...previous }
  const fields = merged as unknown as Record<string, unknown>
  for (const [key, value] of Object.entries(update)) {
    if (value !== undefined) {
      fields[key] = value
    }
  }
  if (update.locations) {
    merged.locations = update.locations.map((location) => ({ ...location }))
  }
  return merged
}
