// 一次性提示的自动消失（工作台顶部那条「已定位到通知对应的会话」之类）。
//
// 这类提示只是告知一件已经发生的事（定位到会话、布局被拒、座位不在了），看完就该走，
// 不该一直挂在页面顶部等人去点 ×。来新的一条重新计时，× 仍可立刻收掉（clear），
// 组件卸载时 dispose 停掉计时，免得回调往已经卸载的组件里写。
import { ref, type Ref } from 'vue'

// 提示条停留时长：与验收台 / 计划详情的操作结果浮层同一口径（8s）。
export const NOTICE_DISMISS_MS = 8000

export interface DismissableNotice {
  // 当前要显示的那一条（空串 = 不显示）。
  text: Ref<string>
  // show 换成这一条并重新计时；空串等于 clear。
  show(message: string): void
  // clear 立刻收掉（停掉计时）。
  clear(): void
  // dispose 只停计时（组件卸载时调）。
  dispose(): void
}

export function createDismissableNotice(ms = NOTICE_DISMISS_MS): DismissableNotice {
  const text = ref('')
  let timer: ReturnType<typeof setTimeout> | null = null

  function stop(): void {
    if (timer == null) return
    clearTimeout(timer)
    timer = null
  }

  function clear(): void {
    stop()
    text.value = ''
  }

  function show(message: string): void {
    stop()
    text.value = message
    if (!message) return
    timer = setTimeout(() => {
      timer = null
      text.value = ''
    }, ms)
  }

  return { text, show, clear, dispose: stop }
}
