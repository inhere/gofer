// 交互卡数字键（utils/interactionKeys.ts，issue gofer-jlrc ②）：按键 → 选项下标。
import { describe, expect, it } from 'vitest'
import { optionIndex } from './interactionKeys'

describe('optionIndex', () => {
  it('maps 1–9 to zero-based option indexes', () => {
    expect(optionIndex('1', 3)).toBe(0)
    expect(optionIndex('2', 3)).toBe(1)
    expect(optionIndex('9', 9)).toBe(8)
  })

  it('ignores keys outside 1–9 and options beyond the list', () => {
    expect(optionIndex('0', 3)).toBeNull()
    expect(optionIndex('10', 3)).toBeNull()
    expect(optionIndex('a', 3)).toBeNull()
    expect(optionIndex('Enter', 3)).toBeNull()
    expect(optionIndex('3', 2)).toBeNull()
    expect(optionIndex('1', 0)).toBeNull()
  })

  it('stays out of typing, IME composition and modifier combinations', () => {
    expect(optionIndex('2', 3, { typing: true })).toBeNull()
    expect(optionIndex('2', 3, { composing: true })).toBeNull()
    expect(optionIndex('2', 3, { modifier: true })).toBeNull()
    expect(optionIndex('2', 3, {})).toBe(1)
  })
})
