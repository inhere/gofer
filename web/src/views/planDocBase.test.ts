// 计划级文本（计划描述、交接说明）的文档链接按仓库目录解析（见 utils/docPath.ts 的
// planDocBase）：项目根常常是个工作空间，描述写的是仓库内路径。base 的推导规则用纯函数验，
// 页面接线按仓库既有做法用源码断言（项目里没有 DOM 测试环境）。
import { describe, expect, it } from 'vitest'
import { planDocBase } from '../utils/docPath'

const raw = (glob: Record<string, unknown>): string => Object.values(glob)[0] as string
const planDetail = raw(import.meta.glob('./PlanDetail.vue', { eager: true, query: '?raw', import: 'default' }))

describe('planDocBase', () => {
  it('prefers the repo named in the description over the todo cwd', () => {
    expect(planDocBase('仓库 inhere-tools/gofer；设计 docs/design/x.md', [{ cwd: 'other' }]))
      .toBe('inhere-tools/gofer')
  })

  it('uses the single shared todo cwd and falls back to the project root', () => {
    expect(planDocBase('设计 docs/a.md', [{ cwd: 'repo' }, { cwd: 'repo' }])).toBe('repo')
    expect(planDocBase('设计 docs/a.md', [{ cwd: 'a' }, { cwd: 'b' }])).toBeUndefined()
  })
})

describe('PlanDetail wiring', () => {
  it('hands the plan-level base to the description and the handoff body', () => {
    expect(planDetail).toMatch(/function planDocContext\(\): \{ projectKey: string; base\?: string \} \| undefined \{[\s\S]*?planDocBase\(plan\.value\?\.description, plan\.value\?\.todos\)/)
    expect(planDetail).toContain(':doc-context="planDocContext()" class="head-desc"')
    expect(planDetail).toContain('<MarkdownBlock v-if="handoffSelected" :text="handoffSelected.body" :doc-context="planDocContext()" />')
    // 待办自己的链接仍按该待办的 cwd 解析
    expect(planDetail).toContain(':doc-context="todoDocContext(t)"')
  })
})
