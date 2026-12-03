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
