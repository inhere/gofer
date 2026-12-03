// 侧栏「流程」徽标（设计 2026-12-03 §4.1）：数字 = 现在在「等我」里的流程数，与「等我」里的
// 流程卡一一对应。口径判定在 utils/flows.flowWaitingCount（有自己的用例），这里钉住显示规则。
import { describe, expect, it } from 'vitest'
import { flowBadgeLabel, shouldShowFlowBadge } from './flowsBadge'

describe('flows waiting badge', () => {
  it('is hidden at zero and shows the count otherwise', () => {
    expect(shouldShowFlowBadge(0)).toBe(false)
    expect(shouldShowFlowBadge(1)).toBe(true)
  })

  it('caps the label so the sidebar keeps its width', () => {
    expect(flowBadgeLabel(3)).toBe('3')
    expect(flowBadgeLabel(120)).toBe('99+')
  })
})
