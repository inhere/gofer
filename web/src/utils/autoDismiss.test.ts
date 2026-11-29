// 工作台顶部那条一次性提示（「已定位到通知对应的会话」之类）的自动消失：
// 几秒后自己收掉、来新的一条重新计时、× 立刻收、卸载时停计时。
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { createDismissableNotice, NOTICE_DISMISS_MS } from './autoDismiss'

describe('a one-shot workbench notice', () => {
  beforeEach(() => {
    vi.useFakeTimers()
  })
  afterEach(() => {
    vi.useRealTimers()
  })

  it('shows the message and clears itself after the dwell time', () => {
    const notice = createDismissableNotice()
    notice.show('已定位到通知对应的会话')
    expect(notice.text.value).toBe('已定位到通知对应的会话')
    vi.advanceTimersByTime(NOTICE_DISMISS_MS - 1)
    expect(notice.text.value).toBe('已定位到通知对应的会话')
    vi.advanceTimersByTime(1)
    expect(notice.text.value).toBe('')
  })

  it('restarts the countdown when a newer message replaces it', () => {
    const notice = createDismissableNotice(5000)
    notice.show('已定位到通知对应的会话')
    vi.advanceTimersByTime(4000)
    notice.show('通知指向的会话尚未出现，正在等待刷新')
    // 前一条的计时不该把新的一条带走
    vi.advanceTimersByTime(4000)
    expect(notice.text.value).toBe('通知指向的会话尚未出现，正在等待刷新')
    vi.advanceTimersByTime(1000)
    expect(notice.text.value).toBe('')
  })

  it('clears on demand (the × button) and stops the timer with it', () => {
    const notice = createDismissableNotice(5000)
    notice.show('座位已经不在了')
    notice.clear()
    expect(notice.text.value).toBe('')
    // 计时已经停掉：空串不会因为到点又被改一次
    vi.advanceTimersByTime(10_000)
    expect(notice.text.value).toBe('')
  })

  it('takes an empty message as a clear, and dispose keeps the text but drops the timer', () => {
    const notice = createDismissableNotice(5000)
    notice.show('layout moved')
    notice.show('')
    expect(notice.text.value).toBe('')

    notice.show('keep me')
    notice.dispose()
    vi.advanceTimersByTime(10_000)
    expect(notice.text.value).toBe('keep me')
  })

  // 用户 2026-11-29 反馈：这条提示一直不消失。默认时长与验收台 / 计划详情的操作结果浮层同一口径。
  it('defaults to the same 8s dwell as the review and plan toasts', () => {
    expect(NOTICE_DISMISS_MS).toBe(8000)
  })
})
