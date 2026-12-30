import { describe, expect, it } from 'vitest'
import { staleCardMessage } from './today'
import { setLocale } from '../store/locale'

function stale(answeredBy?: string): unknown {
  return {
    status: 409,
    errCode: 'stale_card',
    errParams: { fingerprint: 'fp-2', status: 'ANSWERED', ...(answeredBy ? { answered_by: answeredBy } : {}) },
  }
}

describe('stale_card message formatting', () => {
  it('blames the decision hook when answered_by is hook:<name>', () => {
    setLocale('zh-CN')
    expect(staleCardMessage(stale('hook:ro'))).toBe('该请求已由决策 hook ro 处理，列表已刷新')
    setLocale('en-US')
    expect(staleCardMessage(stale('hook:ro'))).toBe('Already handled by decision hook ro; refreshed')
    setLocale('zh-CN')
  })

  it('shows other answered_by attribution and falls back to the generic line', () => {
    setLocale('zh-CN')
    expect(staleCardMessage(stale('alice'))).toBe('该请求已由 alice 处理，列表已刷新')
    expect(staleCardMessage(stale())).toBe('状态已变，已刷新')
    expect(staleCardMessage({ status: 409, errCode: 'stale_card' })).toBe('状态已变，已刷新')
  })
})
