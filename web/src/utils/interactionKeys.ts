// 交互卡（InteractionCard.vue）的数字键（issue gofer-jlrc ②）：把按键翻成「第几个选项」。
//
// 只认 1–9，且必须落在当前显示的选项个数之内；输入框里打字、输入法组字中、带 Ctrl / ⌘ / Alt
// 一律不接（那些键要被输入框和浏览器拿走）。纯函数，组件与测试共用。
export interface OptionKeyOpts {
  /** 焦点在输入框 / 文本框里：一个键都不抢 */
  typing?: boolean
  /** 输入法组字中（ev.isComposing） */
  composing?: boolean
  /** 带 Ctrl / ⌘ / Alt：留给浏览器与全局快捷键 */
  modifier?: boolean
}

// optionIndex：按键 → 选项下标（0 起）；不是 1–9、越界或被排除时返回 null。
export function optionIndex(key: string, count: number, opts: OptionKeyOpts = {}): number | null {
  if (opts.typing || opts.composing || opts.modifier) return null
  if (!/^[1-9]$/.test(key)) return null
  const i = Number(key) - 1
  return i < count ? i : null
}

// 按键目标：卡片上的一个可按键选项。
export interface KeyOp {
  value: string
  // true = 只选中不提交（勾选列表），false = 与单击按钮同一个动作
  select: boolean
}

// 一次按键在编号选项上的动作：勾选 / 取消勾选，或只把焦点移到那个按钮。
export type KeyAction = { kind: 'toggle'; value: string } | { kind: 'focus'; n: number }

// keyAction：按键落在第 i 个选项（0 起）上该做什么。
//
// 非多选（审批 / 单选按钮 / 确认卡）只移焦点、绝不作答：审批卡上误按一个数字就等于批准。
// 勾选列表（多选 / 带推荐 / 带说明的选项）按键只勾选，Enter 才提交。判定留在这里，
// 组件只执行动作，测试不必渲染 DOM 就能守住这条规则。
export function keyAction(op: KeyOp, i: number): KeyAction {
  return op.select ? { kind: 'toggle', value: op.value } : { kind: 'focus', n: i + 1 }
}
