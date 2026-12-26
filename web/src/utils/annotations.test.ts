// 阅读页批注的纯逻辑（utils/annotations.ts）：选区上下文截取、排序、在渲染文本里定位。
// 定位规则要与 Go 侧 internal/stage/docreview 的宽松匹配一致（原样优先、去掉行内标记后退一步）。
import { describe, expect, it } from 'vitest'
import {
  CONTEXT_MAX,
  blockAt,
  contextAround,
  locateQuote,
  plainTextOf,
  quoteSummary,
  sortAnnotations,
} from './annotations'
import type { DocAnnotation } from '../api/types'

function ann(over: Partial<DocAnnotation> = {}): DocAnnotation {
  return {
    id: 'a',
    project: 'p',
    path: 'docs/a.md',
    quote: 'x',
    kind: 'comment',
    state: 'open',
    created_at: 1,
    updated_at: 1,
    ...over,
  }
}

describe('contextAround', () => {
  it('takes the quote and at most 64 characters either side', () => {
    const text = `${'a'.repeat(100)}QUOTE${'b'.repeat(100)}`
    const ctx = contextAround(text, 100, 105)
    expect(ctx).not.toBeNull()
    expect(ctx!.quote).toBe('QUOTE')
    expect(ctx!.prefix).toHaveLength(CONTEXT_MAX)
    expect(ctx!.prefix).toBe('a'.repeat(CONTEXT_MAX))
    expect(ctx!.suffix).toHaveLength(CONTEXT_MAX)
    expect(ctx!.suffix.endsWith('b')).toBe(true)
  })

  it('clamps at the edges of the text and refuses an empty selection', () => {
    const ctx = contextAround('hello world', 0, 5)
    expect(ctx).toEqual({ quote: 'hello', prefix: '', suffix: ' world' })
    const tail = contextAround('hello world', 6, 11)
    expect(tail).toEqual({ quote: 'world', prefix: 'hello ', suffix: '' })
    // 空选区 / 只有空白 / 越界的空白都不算一次批注
    expect(contextAround('hello', 2, 2)).toBeNull()
    expect(contextAround('a   b', 1, 4)).toBeNull()
    expect(contextAround('hello', 9, 20)).toBeNull()
    expect(contextAround('hello', Number.NaN, 2)).toBeNull()
  })
})

describe('sortAnnotations', () => {
  it('puts open ones first, then by document position, and stale ones last', () => {
    const list = [
      ann({ id: 'resolved-3', state: 'resolved', located: { found: true, line: 1 } }),
      ann({ id: 'open-20', located: { found: true, line: 20 } }),
      ann({ id: 'open-lost', located: { found: false } }),
      ann({ id: 'open-3', located: { found: true, line: 3 } }),
    ]
    expect(sortAnnotations(list).map((a) => a.id)).toEqual(['open-3', 'open-20', 'open-lost', 'resolved-3'])
  })

  it('breaks ties by creation time and does not mutate the input', () => {
    const list = [ann({ id: 'b', created_at: 5 }), ann({ id: 'a', created_at: 1 })]
    expect(sortAnnotations(list).map((a) => a.id)).toEqual(['a', 'b'])
    expect(list.map((a) => a.id)).toEqual(['b', 'a'])
  })
})

describe('plainTextOf / blockAt', () => {
  it('joins blocks with newlines and maps an offset back to a block', () => {
    const { text, starts } = plainTextOf(['one', 'two', 'three'])
    expect(text).toBe('one\ntwo\nthree\n')
    expect(starts).toEqual([0, 4, 8])
    expect(blockAt(starts, 0)).toEqual({ block: 0, offset: 0 })
    expect(blockAt(starts, 5)).toEqual({ block: 1, offset: 1 })
    expect(blockAt(starts, 9)).toEqual({ block: 2, offset: 1 })
  })
})

describe('locateQuote', () => {
  const text = 'Intro line\nUse the gofer stage done command, always after a review\nClosing words\n'

  it('finds the quote where it is rendered, without markup', () => {
    expect(locateQuote(text, { quote: 'gofer stage done' })).toEqual({ start: 19, end: 35, lost: false })
  })

  it('uses the context to pick the right occurrence of a repeated quote', () => {
    const twice = 'alpha rows\nbeta rows\n'
    // 没有上下文：取靠前那处
    expect(locateQuote(twice, { quote: 'rows' }).start).toBe(6)
    // 带上上下文：挑第二处（'alpha rows\n' 之后那处从 16 开始）
    expect(locateQuote(twice, { quote: 'rows', prefix: 'beta ' }).start).toBe(16)
  })

  it('still finds a quote whose markdown markers the reader dropped', () => {
    const source = 'run `gofer stage done` **once** and read [the guide](../g.md) first'
    // 渲染后是「run gofer stage done once and read the guide first」
    expect(locateQuote(source, { quote: 'gofer stage done' })).toEqual({ start: 5, end: 21, lost: false })
    // 链接只留文字，末尾落在源文本的 'first' 上
    expect(locateQuote(source, { quote: 'read the guide first' })).toEqual({ start: 36, end: 67, lost: false })
  })

  it('collapses whitespace the way the rendered text does', () => {
    const source = 'one\n\n\ntwo   three'
    expect(locateQuote(source, { quote: 'one two three' })).toEqual({ start: 0, end: 17, lost: false })
  })

  it('reports a lost quote (and an empty one) instead of guessing', () => {
    expect(locateQuote(text, { quote: 'never written' })).toEqual({ start: -1, end: -1, lost: true })
    expect(locateQuote(text, { quote: '   ' })).toEqual({ start: -1, end: -1, lost: true })
  })
})

describe('quoteSummary', () => {
  it('flattens whitespace and truncates long quotes', () => {
    expect(quoteSummary('a\n\n b   c')).toBe('a b c')
    const long = quoteSummary('x'.repeat(20), 10)
    expect(long).toHaveLength(10)
    expect(long.endsWith('…')).toBe(true)
  })
})
