// 今天页 / 收件箱的卡片类型 pill（计划 2026-12-02-batch26 §0 第 4 条）：接口里的每个 kind 都要有
// today.kind.<kind> 的中英文案，否则 pill 上显示原始 key（开发环境还会打出 [i18n] 缺少文案）。
// 遍历 TODAY_CARD_KINDS（today.ts 里由它推导 TodayCardKind），新增 kind 忘了配文案会在这里红。
import { describe, expect, it } from 'vitest'
import { TODAY_CARD_KINDS } from '../api/today'
import { dicts } from './index'

const locales = ['zh-CN', 'en-US'] as const

describe('today card kind labels', () => {
  it('lists each kind once', () => {
    expect(new Set(TODAY_CARD_KINDS).size).toBe(TODAY_CARD_KINDS.length)
  })

  it('names every kind in the zh and en dictionaries', () => {
    const missing = locales.flatMap((loc) =>
      TODAY_CARD_KINDS.filter((kind) => !dicts[loc][`today.kind.${kind}`]).map((kind) => `${loc} today.kind.${kind}`),
    )
    expect(missing).toEqual([])
  })
})
