// Sessions 历史页（R13）的列表逻辑：三类会话（ACP / 终端 / relay）合成一条列表，
// 数据全部来自工作台线程接口（R10 加了 agent / runner 筛选与 counts）。页面与测试共用。
import type { WorkbenchSourceCounts, WorkbenchStatus } from '../api/types'

// 来源页签的值；'' = 全部（接口不带 source）。
export type HistorySource = '' | 'acp' | 'pty' | 'relay'

// 时间范围：只看这段时间内有活动的会话（进行中 / 置顶的不受限）。默认只看最近的，
// 打开页面不必把全部历史都扫一遍；'all' = 全部历史。
export type HistoryRange = '1d' | '3d' | '7d' | '30d' | 'all'
export const HISTORY_RANGES: readonly HistoryRange[] = ['1d', '3d', '7d', '30d', 'all']
export const DEFAULT_HISTORY_RANGE: HistoryRange = '7d'
const RANGE_SECONDS: Record<Exclude<HistoryRange, 'all'>, number> = {
  '1d': 86400,
  '3d': 3 * 86400,
  '7d': 7 * 86400,
  '30d': 30 * 86400,
}

// rangeSeconds 是时间范围对应的秒数；'all' 返回 0（不限）。
export function rangeSeconds(range: HistoryRange | undefined): number {
  const r = range ?? DEFAULT_HISTORY_RANGE
  return r === 'all' ? 0 : RANGE_SECONDS[r]
}

export interface HistoryFilters {
  project?: string
  agent?: string
  runner?: string
  status?: WorkbenchStatus | ''
  q?: string
  range?: HistoryRange
}

export interface HistoryPage {
  limit?: number
  cursor?: string
  // 只有第一页要 counts（后续页的计数与分页无关，重复要一遍是白读全表）。
  counts?: boolean
}

// historyQuery 把页面筛选转成线程列表参数：counts 与 source 无关，所以切页签时
// 计数与列表始终出自同一份过滤条件。
export function historyQuery(filters: HistoryFilters, source: HistorySource, page: HistoryPage = {}) {
  return {
    project: filters.project || undefined,
    agent: filters.agent || undefined,
    runner: filters.runner || undefined,
    status: filters.status || undefined,
    q: filters.q?.trim() || undefined,
    source: source || undefined,
    counts: page.counts || undefined,
    limit: page.limit,
    cursor: page.cursor || undefined,
    // 'all' 用 since=1（全部历史）；其余用 active_within（最近 N 秒内有活动）。
    since: rangeSeconds(filters.range) > 0 ? undefined : 1,
    active_within: rangeSeconds(filters.range) || undefined,
  }
}

// emptyCounts 给老服务端（无 counts 字段）用：不计条数而不是显示 0。
export const EMPTY_COUNTS: WorkbenchSourceCounts = { acp: 0, pty: 0, relay: 0, all: 0 }

// countFor 取某个来源页签的条数。
export function countFor(counts: WorkbenchSourceCounts | undefined, source: HistorySource): number | undefined {
  if (!counts) return undefined
  return source === '' ? counts.all : counts[source]
}

export interface HistoryTabItem {
  value: HistorySource
  label: string
  count?: number
}

// historyTabs 生成页签（含条数）：条数来自接口 counts，任意筛选下都与列表一致。
export function historyTabs(
  counts: WorkbenchSourceCounts | undefined,
  labels: Record<HistorySource, string>,
): HistoryTabItem[] {
  return (['', 'acp', 'pty', 'relay'] as HistorySource[]).map((value) => ({
    value,
    label: labels[value],
    count: countFor(counts, value),
  }))
}
