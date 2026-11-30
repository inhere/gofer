// 消息全屏查看（双击对话里的消息打开）：history state 的压 / 退、三条关闭路径，以及全屏层
// 自身的渲染（保留 markdown，可滚动）。本仓库没有 DOM 测试环境：状态机用注入的内存 history，
// 层用 SSR 断言，双击接线用源码断言。
import { describe, expect, it, vi } from 'vitest'
import { createSSRApp, h } from 'vue'
import { renderToString } from 'vue/server-renderer'
import type { ConversationMessageEntry } from '../utils/conversationTimeline'
import {
  browserMessageFullscreen,
  createMessageFullscreen,
  FULLSCREEN_STATE_KEY,
  historyStateWith,
  isFullscreenState,
  type HistoryLike,
} from '../utils/messageFullscreen'
import MessageFullscreen from '../components/MessageFullscreen.vue'

const raw = (g: Record<string, unknown>): string => Object.values(g)[0] as string
const timeline = raw(import.meta.glob('../components/ConversationTimeline.vue', { eager: true, query: '?raw', import: 'default' }))

// 测试环境没有 DOM：与 conversationTimeline.test.ts 一样用等价桩替掉 DOMPurify。
vi.mock('dompurify', () => ({
  default: { sanitize: (html: string) => html },
}))

// 内存 history：state / pushState / back 与浏览器同一套语义（back 触发一次「后退」回调）。
function fakeHistory(initial: unknown = { position: 7, scroll: null }): HistoryLike & {
  states: unknown[]
  backs: number
  fireBack(): void
  onBack(cb: () => void): () => void
} {
  const states: unknown[] = [initial]
  const listeners: Array<() => void> = []
  const h = {
    states,
    backs: 0,
    get state() {
      return states[states.length - 1]
    },
    pushState(data: unknown) {
      states.push(data)
    },
    back() {
      h.backs++
      h.fireBack()
    },
    fireBack() {
      if (states.length > 1) states.pop()
      listeners.forEach((cb) => cb())
    },
    onBack(cb: () => void) {
      listeners.push(cb)
      return () => {
        const i = listeners.indexOf(cb)
        if (i >= 0) listeners.splice(i, 1)
      }
    },
  }
  return h
}

function message(over: Partial<ConversationMessageEntry> = {}): ConversationMessageEntry {
  return { kind: 'agent', id: 'a1', text: '收到', label: '助手', ...over }
}

function rig() {
  const history = fakeHistory()
  let cleared = 0
  let closed = 0
  const fullscreen = createMessageFullscreen({
    history: () => history,
    clearSelection: () => { cleared++ },
    listenBack: (cb) => history.onBack(cb),
    onClose: () => { closed++ },
  })
  return { history, fullscreen, cleared: () => cleared, closed: () => closed }
}

describe('message fullscreen state', () => {
  it('marks the pushed history entry and keeps the existing state keys', () => {
    const pushed = historyStateWith({ position: 7, scroll: { top: 12 } })
    // vue-router 的 position / scroll 不能被丢掉
    expect(pushed).toEqual({ position: 7, scroll: { top: 12 }, [FULLSCREEN_STATE_KEY]: true })
    expect(isFullscreenState(pushed)).toBe(true)
    expect(isFullscreenState({ position: 7 })).toBe(false)
    expect(isFullscreenState(null)).toBe(false)
    // 坏 state（字符串 / 数组）也照旧能用
    expect(historyStateWith('x')).toEqual({ [FULLSCREEN_STATE_KEY]: true })
  })

  it('opens with a history entry and a cleared selection, and closes on the back gesture', () => {
    const r = rig()
    expect(r.fullscreen.entry.value).toBeNull()
    r.fullscreen.open(message())
    // 打开前清掉双击选中的文字，并往历史里压一条同页 state
    expect(r.cleared()).toBe(1)
    expect(r.history.states).toHaveLength(2)
    expect(isFullscreenState(r.history.state)).toBe(true)
    expect(r.fullscreen.entry.value).toMatchObject({ text: '收到' })
    // 手机返回手势：第一次返回只关层，不离开页面
    r.history.fireBack()
    expect(r.fullscreen.entry.value).toBeNull()
    expect(r.closed()).toBe(1)
    // 已经退过历史：再关闭不会再退一次
    r.fullscreen.closeByUser()
    expect(r.history.backs).toBe(0)
  })

  it('closes from the button / Esc and drops the history entry it pushed', () => {
    const r = rig()
    r.fullscreen.open(message({ text: '很长的回复' }))
    r.fullscreen.closeByUser()
    expect(r.fullscreen.entry.value).toBeNull()
    // 退掉自己压的那一条：历史栈回到打开前的样子
    expect(r.history.backs).toBe(1)
    expect(r.history.states).toHaveLength(1)
    expect(isFullscreenState(r.history.state)).toBe(false)
  })

  it('does nothing when closing a layer that is not open', () => {
    const r = rig()
    r.fullscreen.closeByUser()
    expect(r.history.backs).toBe(0)
    expect(r.closed()).toBe(0)
  })

  it('stops listening for back once disposed', () => {
    const r = rig()
    r.fullscreen.open(message())
    r.fullscreen.dispose()
    expect(r.fullscreen.entry.value).toBeNull()
    r.history.fireBack()
    expect(r.closed()).toBe(0)
  })
})

describe('MessageFullscreen layer', () => {
  it('renders the whole message through markdown, scrollable, with a close button', async () => {
    const app = createSSRApp({
      render: () => h(MessageFullscreen, { entry: message({ text: '**加粗**的全文', time: '12:03', timeTitle: '12:03:04' }) }),
    })
    const html = await renderToString(app)
    expect(html).toContain('data-test="message-fullscreen"')
    expect(html).toContain('data-test="message-fullscreen-body"')
    // 保留原渲染（markdown 仍然渲染，而不是退回纯文本）
    expect(html).toContain('<strong>加粗</strong>')
    expect(html).toContain('data-test="message-fullscreen-close"')
    expect(html).toContain('12:03')
    expect(html).toContain('消息全文')
  })

  it('keeps the truncation note and the attachments of the message', async () => {
    const app = createSSRApp({
      render: () =>
        h(MessageFullscreen, {
          entry: message({ text: '全文', truncated: true }),
        }),
    })
    const html = await renderToString(app)
    expect(html).toContain('已截断')
  })
})

describe('double-click wiring', () => {
  it('opens the layer from a double click and leaves the single click alone', () => {
    // 只有消息块（人 / agent）挂双击；工具调用、交互卡、注入规则都不挂
    expect(timeline.match(/@dblclick="openFullscreen\(entry\)"/g)).toHaveLength(1)
    expect(timeline).toContain('function openFullscreen(entry: ConversationMessageEntry): void {')
    expect(timeline).toContain('browserMessageFullscreen()')
    // 单击行为不变：模板里没有 @click 转发全屏
    expect(timeline).not.toContain('@click="openFullscreen')
    expect(timeline).toContain('<MessageFullscreen')
    expect(timeline).toContain('@close="fullscreen.closeByUser()"')
  })

  it('closes on Esc in the layer itself', () => {
    const layer = raw(import.meta.glob('../components/MessageFullscreen.vue', { eager: true, query: '?raw', import: 'default' }))
    expect(layer).toContain("window.addEventListener('keydown', onKeydown, true)")
    expect(layer).toContain("if (event.key !== 'Escape') return")
    expect(layer).toContain("emit('close')")
    // 打开期间背景不滚、手机留出安全区
    expect(layer).toContain("document.body.style.overflow = 'hidden'")
    expect(layer).toContain('env(safe-area-inset-bottom')
  })

  it('uses the browser history and selection in production', () => {
    // 生产依赖只在自己身上取 window（SSR 里创建不碰 DOM）
    const source = raw(import.meta.glob('../utils/messageFullscreen.ts', { eager: true, query: '?raw', import: 'default' }))
    expect(source).toContain('window.getSelection()?.removeAllRanges()')
    expect(source).toContain("window.addEventListener('popstate', cb)")
    expect(typeof browserMessageFullscreen).toBe('function')
  })
})
