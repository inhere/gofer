// 「工作」页「流程」视图（设计 2026-12-01 §2.1、计划 L2）：把进行中的流程按当前步分列。
// 分列顺序、本步停留时长、是否停留过久都在这里算，列表返回的流程视图也不带门禁
// （GET /v1/work-items/stages 不为每行跑 git），所以卡片上只有「阻塞原因」没有门禁缺项。
// 组件只管画，判定便于穷举单测。
import type { StageStatus, WorkStageView } from '../api/types'

/** 看板的五列：内置模板里「在做」的步，顺序即列顺序（small 模板只有 doing / verify）。 */
export const FLOW_STEPS = ['design', 'review', 'plan', 'doing', 'verify'] as const

/** 本步停留超过这么多天就标黄（设计里的默认阈值）；没列出的步不标。 */
export const FLOW_STALE_DAYS: Record<string, number> = {
  design: 2,
  review: 2,
  verify: 1,
}

const DAY_SEC = 86400

export interface FlowCard {
  /** 工作项 id（列表不带标题，由调用方按 id 关联） */
  id: string
  title: string
  projectKey: string
  /** 流程代码所在的嵌套仓库；项目根仓库时为空 */
  repo: string
  step: string
  stepEnteredAt: number
  status: StageStatus
  /** status=blocked 时的原因，没有写时为空串 */
  blockedReason: string
  /** 在本步已停留的秒数 */
  ageSec: number
  /** 停留过久（超过该步的阈值），卡片标黄 */
  overdue: boolean
}

export interface FlowColumn {
  step: string
  cards: FlowCard[]
}

/** flowAgeSec：本步停留的秒数；时间戳缺失或落在未来时算 0（不显示负数）。 */
export function flowAgeSec(stepEnteredAt: number, nowSec: number): number {
  if (!stepEnteredAt || stepEnteredAt <= 0) return 0
  const d = nowSec - stepEnteredAt
  return d > 0 ? d : 0
}

/** flowOverdue：这一步已经停留超过阈值；这一步没有阈值时永不过期。 */
export function flowOverdue(step: string, ageSec: number): boolean {
  const days = FLOW_STALE_DAYS[step]
  if (!days) return false
  return ageSec > days * DAY_SEC
}

/** flowCard：一个进行中的流程 → 看板上的一张卡；标题取不到时用工作项 id。 */
export function flowCard(v: WorkStageView, title: string, nowSec: number): FlowCard {
  const ageSec = flowAgeSec(v.step_entered_at, nowSec)
  return {
    id: v.work_item_id,
    title: title || v.work_item_id,
    projectKey: v.project_key ?? '',
    repo: v.repo ?? '',
    step: v.step,
    stepEnteredAt: v.step_entered_at,
    status: v.status,
    blockedReason: v.blocked_reason ?? '',
    ageSec,
    overdue: flowOverdue(v.step, ageSec),
  }
}

/** flowCards：流程列表 + 按 id 取标题的函数 → 卡片（同一步里等得久的排前面）。 */
export function flowCards(
  stages: readonly WorkStageView[],
  titleOf: (id: string) => string,
  nowSec: number,
): FlowCard[] {
  return stages.map((v) => flowCard(v, titleOf(v.work_item_id), nowSec))
}

/**
 * flowColumns 按当前步分列：五列固定顺序在前，模板里自带的其它步名按第一次出现的顺序接在后面
 * （自定义模板的流程也不能从看板上消失）；没有流程的列不出现。
 */
export function flowColumns(cards: readonly FlowCard[]): FlowColumn[] {
  const byStep = new Map<string, FlowCard[]>()
  for (const card of cards) {
    const list = byStep.get(card.step)
    if (list) list.push(card)
    else byStep.set(card.step, [card])
  }
  const known = FLOW_STEPS.filter((step) => byStep.has(step))
  const others = [...byStep.keys()].filter((step) => !(FLOW_STEPS as readonly string[]).includes(step))
  return [...known, ...others].map((step) => {
    // 等得久的排前面：step_entered_at 小的在前，同时刻按 id 稳定排序
    const list = [...(byStep.get(step) ?? [])].sort(
      (a, b) => a.stepEnteredAt - b.stepEnteredAt || a.id.localeCompare(b.id),
    )
    return { step, cards: list }
  })
}

/** flowTotal：看板上一共几张卡（列头之外的一句话汇总）。 */
export function flowTotal(columns: readonly FlowColumn[]): number {
  return columns.reduce((n, col) => n + col.cards.length, 0)
}

/** narrowFlows：按项目收窄流程（空串 = 全部）。 */
export function narrowFlows(stages: readonly WorkStageView[], project: string): WorkStageView[] {
  const want = project.trim()
  if (!want) return [...stages]
  return stages.filter((v) => (v.project_key ?? '').trim() === want)
}
