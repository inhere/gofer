// 计划页显示所属流程（设计 2026-12-01 §2.2、计划 L2）：计划详情页头的只读流程条，以及计划
// 列表行上的当前步小标记。数据是计划 JSON 里的可选 work_item（{id, title, step?, steps?, status}），
// 没有关联工作项时整个字段省略。
// 组件只管画，判定都在这里（可穷举单测）。
import { t } from '../i18n'
import type { PlanWorkItem } from '../api/types'
import { stageStepLabel, type StageStepState } from './stage'
import { flowLink } from './flows'

/** 流程条上的一格：已过的步打勾、当前步高亮、后面的步灰着。 */
export interface PlanFlowStep {
  name: string
  state: StageStepState
  // 只在 doing 那一格带计划进度（「完成/总数」）；其余为空串
  progressText: string
}

// planFlowSteps 把计划所属流程排成流程条：列计划的人先看到「走到哪一步了」。
//   - 流程已结束（done / dropped）时全部算已过，不猜当前步；
//   - 当前步的判定用 step 在 steps 里的位置，找不到时（老服务端只给 title）当作没有当前步；
//   - doing 步旁边标计划进度（planProgress 的唯一口径见 utils/planProgress）。
export function planFlowSteps(
  item: Pick<PlanWorkItem, 'step' | 'steps' | 'status'>,
  progress: { done: number; total: number } | null,
): PlanFlowStep[] {
  const steps = item.steps ?? []
  const finished = item.status === 'done' || item.status === 'dropped'
  const index = item.step ? steps.indexOf(item.step) : -1
  const progressText = progressTextOf(progress)
  return steps.map((name, i) => {
    let state: StageStepState = 'future'
    if (finished) state = 'passed'
    else if (index >= 0 && i < index) state = 'passed'
    else if (i === index) state = 'current'
    return { name, state, progressText: name === 'doing' ? progressText : '' }
  })
}

// progressTextOf：计划进度的「完成/总数」；没有可衡量的条目（total = 0）时不显示。
export function progressTextOf(progress: { done: number; total: number } | null): string {
  if (!progress || progress.total <= 0) return ''
  return t('plans.flow.progress', { done: progress.done, total: progress.total })
}

/** planFlowHasSteps：计划所属流程有步骤（能画流程条）；只有 id / title 时为 false。 */
export function planFlowHasSteps(item: PlanWorkItem | undefined | null): boolean {
  return !!item && (item.steps?.length ?? 0) > 0
}

/** planFlowStepName：当前步的名字（走流程步骤同一份 i18n）；没有流程 / 没有当前步时为空串。 */
export function planFlowStepName(item: PlanWorkItem | undefined | null): string {
  const step = item?.step
  return step ? stageStepLabel(step) : ''
}

/** planFlowBadge：列表行上的小标记「流程 · review」；没有进行中的流程时为空串（不渲染）。 */
export function planFlowBadge(item: PlanWorkItem | undefined | null): string {
  const name = planFlowStepName(item)
  return name ? t('plans.list.flowStep', { step: name }) : ''
}

/** workItemLink：计划所属流程 / 工作项的链接——流程有独立页（设计 2026-12-03 §4.4），指到
 * `/flows/:id`（流程 id 就是工作项 id）；没有 id 时为空串（不渲染链接）。 */
export function workItemLink(item: Pick<PlanWorkItem, 'id'> | undefined | null): string {
  return flowLink(item?.id)
}
