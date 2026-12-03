// 「流程」页的手机布局（设计 2026-12-03 §4.1：列表单列卡片、详情步骤条横向滚动、时间线在主体下方）。
// 口径与其它 *Mobile.test.ts 一致：断点用 900px（utils/mobileLayout.ts 的 MOBILE_MAX_WIDTH），
// 不拿正则去匹配颜色等样式细节，只钉结构与断点规则。
import { describe, expect, it } from 'vitest'

const raw = (glob: Record<string, unknown>): string => Object.values(glob)[0] as string
const list = raw(import.meta.glob('./Flows.vue', { eager: true, query: '?raw', import: 'default' }))
const detail = raw(import.meta.glob('./FlowDetail.vue', { eager: true, query: '?raw', import: 'default' }))
const row = raw(import.meta.glob('../components/FlowRow.vue', { eager: true, query: '?raw', import: 'default' }))

describe('flows list on phones', () => {
  it('keeps the rows in a single column instead of a grid', () => {
    expect(list).toContain('.flow-rows { display: flex; flex-direction: column;')
    expect(list).not.toContain('grid-template-columns: repeat(auto-fill')
    // 窄屏把筛选换成换行、搜索独占一行
    expect(list).toContain('@media (max-width: 900px)')
    expect(list).toContain('.search { flex: 1 1 100%; }')
  })

  it('turns each row into a card with a large enough tap target', () => {
    expect(row).toContain('@media (max-width: 900px)')
    expect(row).toContain('min-height: 44px')
    expect(row).toContain('.flow-title { font-size: var(--fs-md); }')
  })
})

describe('flow detail on phones', () => {
  it('scrolls the step bar sideways instead of wrapping it', () => {
    expect(detail).toMatch(/\.step-bar \{[^}]*overflow-x: auto;/)
    expect(detail).toMatch(/\.step-btn \{[^}]*white-space: nowrap;/)
    expect(detail).toContain('.step-btn { min-height: 40px; }')
  })

  it('puts the timeline under the body by dropping to one column', () => {
    expect(detail).toContain('grid-template-columns: minmax(0, 1fr) minmax(260px, 360px)')
    expect(detail).toContain('@media (max-width: 900px)')
    expect(detail).toContain('.detail-cols { grid-template-columns: minmax(0, 1fr); }')
    // 时间线在主体之后（HTML 顺序），窄屏一列时自然落在下面
    const body = detail.indexOf('data-test="flow-step-bar"')
    const timeline = detail.indexOf('<FlowTimeline')
    expect(body).toBeGreaterThan(-1)
    expect(timeline).toBeGreaterThan(body)
  })
})
