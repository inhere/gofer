// 消息全屏查看的重叠层状态（双击对话里的消息打开）。
//
// 关闭有三条路：右上角按钮、Esc、手机返回手势。返回手势靠 history state 实现：打开时往历史里
// 压一条**同一个 URL** 的 state（浏览器后退回到的还是这个页面，vue-router 视作原地不动），
// 于是第一次「返回」只是关层，不会离开页面。关闭按钮 / Esc 走同一条路（退掉我们压的那条），
// 历史里不留一条无用的记录。
//
// 依赖全部以函数形式传入、只在打开时才取 window：SSR 里创建这个 store 不碰 DOM，便于单测。
import { ref, type Ref } from 'vue'
import type { ConversationMessageEntry } from './conversationTimeline'

// 历史 state 上标记「这一条是全屏消息层压进去的」。
export const FULLSCREEN_STATE_KEY = 'goferMessageFullscreen'

// historyStateWith：在现有 state 上叠加标记（原有键保留：vue-router 的 position / scroll 不能丢）。
export function historyStateWith(state: unknown): Record<string, unknown> {
  const base = state && typeof state === 'object' && !Array.isArray(state) ? (state as Record<string, unknown>) : {}
  return { ...base, [FULLSCREEN_STATE_KEY]: true }
}

// isFullscreenState：这个 state 是不是我们压进去的那一条。
export function isFullscreenState(state: unknown): boolean {
  if (!state || typeof state !== 'object') return false
  return (state as Record<string, unknown>)[FULLSCREEN_STATE_KEY] === true
}

// HistoryLike 只取用得到的三个成员（测试传内存实现即可）。
export interface HistoryLike {
  readonly state: unknown
  pushState(data: unknown, unused: string): void
  back(): void
}

export interface MessageFullscreenDeps {
  history(): HistoryLike
  // 打开前清掉双击选中的文字：不清的话全屏层里还挂着一片蓝色选区
  clearSelection(): void
  // 订阅浏览器后退（popstate）；返回退订函数
  listenBack(cb: () => void): () => void
  // 打开 / 关闭时的副作用（Esc 监听、body 不滚），默认不做
  onOpen?(): void
  onClose?(): void
}

export interface MessageFullscreenHandle {
  // 当前全屏看的那条消息（null = 没打开）
  entry: Ref<ConversationMessageEntry | null>
  open(entry: ConversationMessageEntry): void
  // closeByUser：按钮 / Esc 的关闭（顺手退掉压进去的那条历史记录）
  closeByUser(): void
  dispose(): void
}

export function createMessageFullscreen(deps: MessageFullscreenDeps): MessageFullscreenHandle {
  const entry = ref<ConversationMessageEntry | null>(null)
  let stopBack: (() => void) | null = null
  // 我们压进去的那条历史记录还在栈顶（返回手势已经退过它时置 false，别再退一次）
  let pushed = false

  // hide 只改界面；历史记录由调用方决定（返回手势触发时历史已经退过了）。
  function hide(): void {
    if (!entry.value) return
    entry.value = null
    stopBack?.()
    stopBack = null
    pushed = false
    deps.onClose?.()
  }

  return {
    entry,
    open(next: ConversationMessageEntry): void {
      deps.clearSelection()
      entry.value = next
      stopBack = deps.listenBack(() => hide())
      deps.history().pushState(historyStateWith(deps.history().state), '')
      pushed = true
      deps.onOpen?.()
    },
    closeByUser(): void {
      if (!entry.value) return
      const history = deps.history()
      const ours = pushed
      hide()
      // 按钮 / Esc：退掉我们压的那条（后退回到本页，vue-router 视作原地不动）
      if (ours && isFullscreenState(history.state)) history.back()
    },
    dispose(): void {
      stopBack?.()
      stopBack = null
      pushed = false
      entry.value = null
    },
  }
}

// browserMessageFullscreen：浏览器里的那一份（Selection / window.history / popstate）。
export function browserMessageFullscreen(): MessageFullscreenHandle {
  return createMessageFullscreen({
    history: () => window.history as unknown as HistoryLike,
    clearSelection() {
      window.getSelection()?.removeAllRanges()
    },
    listenBack(cb) {
      window.addEventListener('popstate', cb)
      return () => window.removeEventListener('popstate', cb)
    },
  })
}
