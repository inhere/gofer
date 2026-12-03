// 接线断言（不渲染 DOM）：交互卡的数字键只移焦点 / 只勾选，绝不直接作答。
//
// 审批卡上误按一个数字就等于批准，所以「按键 → 动作」由 utils/interactionKeys 的纯函数
// keyAction 决定（utils/interactionKeys.test.ts 断言它的两种返回），组件只负责执行；
// 这里用 ?raw 读源文件，守住组件确实走 keyAction、且 onKey 里没有任何作答调用。
import { describe, expect, it } from 'vitest'

function raw(modules: Record<string, unknown>): string {
  return Object.values(modules)[0] as string
}

const card = raw(import.meta.glob('./InteractionCard.vue', { eager: true, query: '?raw', import: 'default' }))

// onKeyBody：切出 onKey 的函数体（到顶层收尾的 `}` 为止），只看按键处理那段。
function onKeyBody(src: string): string {
  const start = src.indexOf('function onKey(')
  expect(start).toBeGreaterThan(-1)
  const end = src.indexOf('\n}\n', start)
  expect(end).toBeGreaterThan(start)
  return src.slice(start, end)
}

describe('InteractionCard number-key wiring', () => {
  it('asks keyAction what a digit does instead of answering by itself', () => {
    const body = onKeyBody(card)
    expect(card).toContain("import { keyAction, optionIndex, type KeyOp } from '../utils/interactionKeys'")
    expect(body).toContain('keyAction(ops[i], i)')
    // 勾选列表：动作是勾选
    expect(body).toContain("action.kind === 'toggle'")
    expect(body).toContain('togglePick(action.value)')
    // 点一下即作答的按钮：动作只是把焦点移到该按钮
    expect(body).toContain('focusOption(action.n)')
  })

  it('never submits or answers from onKey itself', () => {
    const body = onKeyBody(card)
    // 作答只发生在按钮自己的 click 上（submit / emit('answer')）；Enter 走的是勾选列表的
    // submitChoice，那是「Enter 提交」的既有行为，与数字键无关。
    expect(body).not.toContain('submit(')
    expect(body).not.toContain("emit('answer'")
    expect(body).not.toContain('emit("answer"')
    expect(body).not.toContain("emit('punt'")
  })

  it('keeps the focus helper addressed by the visible key badge', () => {
    expect(card).toContain('querySelectorAll(\'.icard-n\')')
    expect(card).toContain(".closest('button')")
  })
})
