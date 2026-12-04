import { beforeEach, describe, expect, it } from 'vitest'
import { createSSRApp, h } from 'vue'
import { renderToString } from 'vue/server-renderer'
import { createMemoryHistory, createRouter } from 'vue-router'
import { setLocale } from '../store/locale'
import type { StageGate, WorkStageView } from '../api/types'
import WorkStage from './WorkStage.vue'

// 只测用户看得见的结果：步骤条的格子状态、模板名、门禁缺项、阻塞说明、三个动作的显隐与可点性。
function stage(over: Partial<WorkStageView> = {}, gate?: StageGate): WorkStageView {
  return {
    work_item_id: 'w-1',
    template: 'feature',
    steps: ['design', 'review', 'plan', 'doing', 'verify', 'done'],
    step: 'review',
    step_index: 1,
    step_entered_at: 1000,
    status: 'active',
    level: 'record',
    review_max: 2,
    gate,
    ...over,
  }
}

function render(s: WorkStageView, props: Record<string, unknown> = {}): Promise<string> {
  // 文档链接是 RouterLink（站内跳转，阅读页的返回才有来处），渲染要挂路由。
  const app = createSSRApp({ render: () => h(WorkStage as any, { stage: s, nowSec: 1060, ...props }) })
  app.use(createRouter({ history: createMemoryHistory(), routes: [{ path: '/:p(.*)*', component: { render: () => null } }] }))
  return renderToString(app)
}

function tag(html: string, hook: string): string {
  return html.match(new RegExp(`<button[^>]*data-test="${hook}"[^>]*>`))?.[0] ?? ''
}

beforeEach(() => {
  setLocale('zh-CN')
})

describe('WorkStage', () => {
  it('shows a repo tag only when the flow recorded a nested repository', async () => {
    const withRepo = await render(stage({ repo: 'inner/proj' }))
    expect(withRepo).toContain('data-test="stage-repo"')
    expect(withRepo).toContain('仓库 inner/proj')
    expect(await render(stage())).not.toContain('stage-repo')
  })

  it('shows where the check command comes from once the flow reaches verify', async () => {
    const atVerify = await render(stage({ step: 'verify', step_index: 4, verify_cmd_source: 'config' }))
    expect(atVerify).toContain('data-test="stage-verify-cmd"')
    expect(atVerify).toContain('检查命令：server 配置')

    const declared = await render(stage({ step: 'verify', step_index: 4, verify_cmd_source: '.gofer/stage.yaml@b3968697' }))
    expect(declared).toContain('检查命令：.gofer/stage.yaml@b3968697')

    // 过了 verify 也显示；没有声明检查命令时是灰字提示
    const past = await render(stage({ step: 'done', step_index: 5, status: 'done' }))
    expect(past).toContain('未声明检查命令')
    expect(past).toContain('stage-verify-cmd--none')

    // 还没到 verify 的步骤不显示
    expect(await render(stage({ verify_cmd_source: 'config' }))).not.toContain('data-test="stage-verify-cmd"')
  })

  it('shows the template, the current step and one cell per step with its state', async () => {
    const html = await render(stage())
    expect(html).toContain('流程 · feature')
    expect(html).toContain('评审')
    const states = [...html.matchAll(/data-test="stage-step-\d"[\s\S]{0,40}?data-state="(\w+)"/g)].map((m) => m[1])
    expect(states).toEqual(['passed', 'current', 'future', 'future', 'future', 'future'])
    // 空格子用 · 而不是把文字藏掉
    expect(html).toContain('stage-step--passed')
  })

  it('marks a blocked flow on the current cell and prints the reason', async () => {
    const html = await render(stage({ status: 'blocked', blocked_reason: '等设备' }))
    expect(html).toContain('data-state="blocked"')
    expect(html).toContain('阻塞：等设备')
    expect(html).toContain('data-test="stage-blocked"')
  })

  it('lists what the gate still wants, and says when this machine cannot judge it', async () => {
    const html = await render(
      stage({ step: 'doing', step_index: 3 }, { step: 'doing', ok: false, missing: ['关联 plan 的 todo 还没全完成'], needs_human: true }),
    )
    expect(html).toContain('data-test="stage-missing"')
    expect(html).toContain('关联 plan 的 todo 还没全完成')
    expect(html).toContain('data-test="stage-needs-human"')
  })

  it('offers approve on the review step and advance / send back everywhere else', async () => {
    const review = await render(stage())
    expect(review).toContain('data-test="stage-approve"')
    expect(review).toContain('data-test="stage-done"')

    const plan = await render(stage({ step: 'plan', step_index: 2 }))
    expect(plan).not.toContain('data-test="stage-approve"')
    expect(plan).toContain('data-test="stage-done"')

    // 第一步没有上一步可退：按钮在但不可点
    const first = await render(stage({ step: 'design', step_index: 0, steps: ['design', 'review'] }))
    expect(tag(first, 'stage-back-toggle')).toContain('disabled')
  })

  it('hides the actions of a finished flow and says so', async () => {
    const html = await render(stage({ status: 'done', step: 'done', step_index: 5 }))
    expect(html).toContain('流程已走完')
    expect(html).not.toContain('data-test="stage-approve"')
    expect(html).not.toContain('data-test="stage-done"')
  })

  it('shows the autonomy level with the current one pressed', async () => {
    const html = await render(stage({ level: 'remind' }))
    expect(tag(html, 'stage-level-remind')).toContain('aria-pressed="true"')
    expect(tag(html, 'stage-level-record')).toContain('aria-pressed="false"')
    expect(html).toContain('提醒')
    expect(html).toContain('只记录')
  })

  it('asks for a reason before sending the flow back', async () => {
    const html = await render(stage())
    expect(html).not.toContain('data-test="stage-back-reason"')
    expect(html).toContain('data-test="stage-back-toggle"')
  })

  it('counts the annotations of the round and links the documents with the work item', async () => {
    const counted = await render(stage({ annotations: { round: 2, total: 3, open: 1 } }), {
      projectKey: 'proj a',
      docs: [{ role: 'design', path: 'docs/design/x.md' }, { role: 'plan', path: 'docs/plans/y.md' }],
    })
    expect(counted).toContain('data-test="stage-ann-count"')
    expect(counted).toContain('本轮批注：1/3 未解决')
    expect(counted).toContain('data-test="stage-docs"')
    // 文档链接带着 work=<工作项>，在那里加的批注才挂到本流程的评审轮次
    expect(counted).toContain('href="/projects/proj%20a/doc?path=docs%2Fdesign%2Fx.md&amp;work=w-1"')
    expect(counted).toContain('设计稿: docs/design/x.md')
    expect(counted).toContain('计划: docs/plans/y.md')
    // 没有批注 / 没有文档链接时这两行都不出现
    const bare = await render(stage())
    expect(bare).not.toContain('stage-ann-count')
    expect(bare).not.toContain('stage-docs')
  })

  it('lets the reason be empty when the round has open annotations', async () => {
    // 服务端把批注汇总接在理由后，所以有未解决批注时理由可不填（后端会考虑）
    const html = await render(stage({ annotations: { round: 1, total: 2, open: 2 } }))
    expect(html).toContain('data-test="stage-back-toggle"')
    const source = Object.values(import.meta.glob('./WorkStage.vue', { eager: true, query: '?raw', import: 'default' }))[0] as string
    expect(source).toContain('work.stage.backReasonOptional')
    expect(source).toContain('(!backReason.trim() && !backOptional)')
  })

  it('keeps the buttons disabled while a request is in flight', async () => {
    const html = await render(stage(), { busy: true })
    expect(tag(html, 'stage-done')).toContain('disabled')
    expect(html).toContain('处理中…')
  })

  it('offers finishing or abandoning a flow whose issue is closed while it is still running', async () => {
    const orphan = await render(stage({ issues_closed: true }))
    expect(orphan).toContain('data-test="stage-orphan"')
    expect(orphan).toContain('直接完成')
    expect(orphan).toContain('放弃流程')
    expect(tag(orphan, 'stage-finish')).not.toContain('disabled')
    expect(tag(orphan, 'stage-drop')).not.toContain('disabled')
    // 普通流程（issue 还开着）不出这两个按钮与提示
    const plain = await render(stage())
    expect(plain).not.toContain('data-test="stage-orphan"')
    expect(plain).not.toContain('data-test="stage-finish"')
    expect(plain).not.toContain('data-test="stage-drop"')
    // 普通流程平时也能放弃（只有一个不显眼的「放弃流程」）
    expect(plain).toContain('data-test="stage-drop-any"')
    // 结束的流程上也不出
    const closed = await render(stage({ status: 'done', step: 'done', step_index: 5, issues_closed: true }))
    expect(closed).not.toContain('data-test="stage-orphan"')
    expect(closed).not.toContain('data-test="stage-drop"')
    expect(closed).not.toContain('data-test="stage-drop-any"')
  })

  it('offers the same two exits when the work item was marked done while the flow still runs', async () => {
    const html = await render(stage({ item_closed: true }))
    expect(html).toContain('data-test="stage-orphan"')
    expect(html).toContain('工作项已标为完成或放弃')
    expect(tag(html, 'stage-finish')).not.toContain('disabled')
    expect(tag(html, 'stage-drop')).not.toContain('disabled')
    expect(html).not.toContain('data-test="stage-drop-any"')
  })
})
