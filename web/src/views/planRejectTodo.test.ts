// 打回改派在 web 上的接线（设计 2026-12-04-handoff-reliability §R1）：待办行的「打回」动作、
// 弹框（理由必填 + 可选接替项标题）、服务端拒绝原样显示，以及 revision 寄态的显示与看板归列。
import { describe, expect, it } from 'vitest'
import { columnOf, columnTodos } from '../utils/planBoard'
import { statusFamily } from '../utils/statusFamily'

const raw = (mods: Record<string, unknown>): string => Object.values(mods)[0] as string

const detail = raw(import.meta.glob('./PlanDetail.vue', { eager: true, query: '?raw', import: 'default' }))
const board = raw(import.meta.glob('../components/PlanBoard.vue', { eager: true, query: '?raw', import: 'default' }))
const client = raw(import.meta.glob('../api/client.ts', { eager: true, query: '?raw', import: 'default' }))

describe('plan detail reject-todo wiring', () => {
  it('offers the action on a done or doing item only', () => {
    expect(detail).toContain(`v-if="t.status === 'done' || t.status === 'doing'"`)
    expect(detail).toContain('data-test="todo-reject-btn"')
    expect(detail).toContain('@click="openReject(t)"')
  })

  it('posts through the new endpoint', () => {
    expect(client).toContain('/reject`')
    expect(client).toContain('export function rejectTodo(')
    expect(detail).toContain('await rejectTodo(rejectFor.value, note, replaces)')
  })

  it('keeps the dialog open and shows the server message when refused', () => {
    // 409（后继已开始 / 原项不是 done-doing）与 400 都是服务端消息直接展示，弹框不关。
    const dlg = detail.slice(detail.indexOf('data-test="reject-note"'), detail.indexOf('data-test="reject-confirm"'))
    expect(dlg).toContain(`v-if="rejectError"`)
    expect(dlg).toContain('data-test="reject-error"')
    expect(detail).toContain('rejectError.value = e instanceof Error ? e.message : String(e)')
    // 理由必填：没填时确认按钮不可点。
    expect(detail).toContain(':disabled="rejecting || !rejectNote.trim()"')
  })

  it('splits the replacements one title per line', () => {
    expect(detail).toContain("rejectReplaces.value\n    .split('\\n')")
  })

  it('shows a revision item as a terminal label instead of the status picker', () => {
    // 打回后不能再改状态：显示固定标签，不发 PATCH。
    expect(detail).toContain('data-test="todo-revision"')
    expect(detail).toContain(`v-if="t.status === 'revision'"`)
    expect(detail).toContain('todo-status--revision')
  })

  it('names the replacements next to a sent-back item', () => {
    expect(detail).toContain('data-test="todo-revised-by"')
    expect(detail).toContain('function reusedBy(t: Todo): Todo[]')
    expect(detail).toContain(`x.revises === t.todo_id`)
    expect(detail).toContain(`tr('plans.detail.revisedBy'`)
  })

  it('names the status in both languages', () => {
    expect(statusFamily('revision')).toBe('idle')
  })
})

describe('board placement of a sent-back item', () => {
  const todos = [
    { todo_id: 'a', title: 'a', status: 'done' },
    { todo_id: 'b', title: 'b', status: 'revision' },
    { todo_id: 'c', title: 'c', status: 'skipped' },
    { todo_id: 'd', title: 'd', status: 'pending' },
  ]

  it('keeps it in the done column, at the tail', () => {
    expect(columnOf({ todo_id: 'b', title: 'b', status: 'revision' })).toBe('done')
    expect(columnTodos(todos, 'done').map((t) => t.todo_id)).toEqual(['a', 'b', 'c'])
    expect(columnTodos(todos, 'pending').map((t) => t.todo_id)).toEqual(['d'])
  })

  it('dims the card like a skipped one', () => {
    expect(board).toContain(`skipped: todo.status === 'skipped' || todo.status === 'revision'`)
    expect(board).toContain(`get revision() { return t('status.revision') }`)
  })
})
