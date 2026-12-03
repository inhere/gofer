// 侧栏「流程」徽标：现在在「等我」里的流程数（GET /v1/work-items/stages 的每项 waiting 非空）。
// 口径与「等我」里的流程卡一一对应（服务端同一次推导）。数据源是 pushhub 的 `work` 主题
// （inval → 防抖 REST 重拉）；断线超过 15s 由 createLiveTopic 统一切回 30s 兜底轮询。
import { ref } from 'vue'
import { listWorkStages } from '../api/stage'
import { flowWaitingCount } from '../utils/flows'
import { createLiveTopic, type LiveTopicHandle } from '../utils/useLiveTopic'

export const flowWaitingBadge = ref(0)

export function shouldShowFlowBadge(count: number): boolean {
  return count > 0
}

export function flowBadgeLabel(count: number): string {
  return count > 99 ? '99+' : String(count)
}

export async function refreshFlowBadge(): Promise<void> {
  // 只要进行中的流程：它们的 waiting 才是「等我」的流程卡。
  const r = await listWorkStages({ status: 'open' })
  flowWaitingBadge.value = flowWaitingCount(r.stages ?? [])
}

let handle: LiveTopicHandle | null = null

// 进入导航壳时启动、离开（如退到 /access）时停止；重复 start 无副作用。
export function startFlowBadge(): void {
  if (!handle) handle = createLiveTopic('work', { fetch: refreshFlowBadge })
  handle.start()
}

export function stopFlowBadge(): void {
  handle?.stop()
  flowWaitingBadge.value = 0
}
