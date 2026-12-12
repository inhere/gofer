// /sessions 打开快：默认只看最近活跃的会话（时间范围下拉，默认 7 天），列表先出，
// 各页签的条数（要把整个时间窗过一遍，慢）随后单独请求。按本目录既有口径读源码断言。
import { describe, expect, it } from 'vitest'
import { DEFAULT_HISTORY_RANGE, HISTORY_RANGES, rangeSeconds } from '../utils/sessionHistory'

const page = Object.values(import.meta.glob('./Sessions.vue', { eager: true, query: '?raw', import: 'default' }))[0] as string

describe('sessions 时间范围', () => {
  it('默认 7 天，含「全部」', () => {
    expect(DEFAULT_HISTORY_RANGE).toBe('7d')
    expect(HISTORY_RANGES).toContain('all')
    expect(rangeSeconds('all')).toBe(0)
    expect(rangeSeconds(undefined)).toBe(7 * 86400)
  })

  it('页面有时间范围下拉，改范围会重新加载', () => {
    expect(page).toContain('data-test="history-range"')
    expect(page).toMatch(/watch\(\[project, agentFilter, runnerFilter, statusFilter, onlyLive, range\]/)
  })

  it('窗口翻到底时停止「加载更多」并提示放宽范围', () => {
    expect(page).toContain("windowExhausted.value = !reset && rows.length === 0 && range.value !== 'all'")
    expect(page).toContain('data-test="history-window-end"')
  })
})

describe('sessions 条数后取', () => {
  it('列表请求不带 counts，条数单独请求且防旧结果覆盖', () => {
    const load = page.slice(page.indexOf('async function loadHistory'), page.indexOf('async function loadCounts'))
    expect(load).not.toContain('counts: true')
    expect(load).toContain('if (reset) void loadCounts()')
    expect(page).toContain("historyQuery(currentFilters(), '', { limit: 1, counts: true })")
    expect(page).toContain('if (seq === countsSeq) counts.value = resp.counts ?? counts.value')
  })
})
