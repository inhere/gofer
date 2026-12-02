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
    expect(planDetail).toMatch(/function planDocContext\(\): \{ projectKey: string; base\?: string; work\?: string \} \| undefined \{[\s\S]*?planDocBase\(plan\.value\?\.description, plan\.value\?\.todos\)/)
    expect(planDetail).toContain(':doc-context="planDocContext()" class="head-desc"')
    expect(planDetail).toContain('<MarkdownBlock v-if="handoffSelected" :text="handoffSelected.body" :doc-context="planDocContext()" />')
    // 待办自己的链接仍按该待办的 cwd 解析
    expect(planDetail).toContain(':doc-context="todoDocContext(t)"')
  })

  it('carries the flow of the plan on every document link it renders', () => {
    // 计划属于某个流程时（计划 JSON 的 work_item），描述与待办里的文档链接都带 work=<id>：
    // 阅读页里的批注就挂到该流程的本轮评审。
    expect(planDetail).toContain('const flowWork = computed(() => flowItem.value?.id ?? \'\')')
    expect(planDetail).toMatch(/return flowWork\.value \? \{ projectKey, base, work: flowWork\.value \} : \{ projectKey, base \}/)
  })
})
