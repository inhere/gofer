// 交互卡数字键（utils/interactionKeys.ts，issue gofer-jlrc ②）：按键 → 选项下标。
import { describe, expect, it } from 'vitest'
import { keyAction, optionIndex } from './interactionKeys'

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

// 按键 → 动作：勾选列表只勾不交，点一下即作答的按钮（审批 / 单选 / 确认卡）只移焦点。
// 这条规则守着审批卡的误按风险：按一个数字绝不能等于批准。
describe('keyAction', () => {
  it('only moves the focus for a click-to-answer option', () => {
    expect(keyAction({ value: 'allow_once', select: false }, 0)).toEqual({ kind: 'focus', n: 1 })
    expect(keyAction({ value: 'reject_once', select: false }, 2)).toEqual({ kind: 'focus', n: 3 })
  })

  it('turns every key of an approval card into a focus move, never an answer', () => {
    // 审批卡的键位目标（allow / reject / other）都是 select=false：整卡按下来只改焦点。
    const ops = ['allow_once', 'allow_always', 'reject_once', 'reject_always'].map((value) => ({ value, select: false }))
    expect(ops.map((op, i) => keyAction(op, i))).toEqual([
      { kind: 'focus', n: 1 },
      { kind: 'focus', n: 2 },
      { kind: 'focus', n: 3 },
      { kind: 'focus', n: 4 },
    ])
  })

  it('toggles a checklist option (multi-select / recommended / described)', () => {
    expect(keyAction({ value: 'pg', select: true }, 0)).toEqual({ kind: 'toggle', value: 'pg' })
    expect(keyAction({ value: 'mysql', select: true }, 2)).toEqual({ kind: 'toggle', value: 'mysql' })
  })
})
