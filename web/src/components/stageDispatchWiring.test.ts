// 「交给 agent」对话框与流程详情页的接线（设计 2026-12-03-flows-page-phase2 §4 / §5）：
// 对话框读任务书、按去向收表单、409 的两种出口（已有 job / 流程已变）；详情页的主按钮、进行中小卡、
// 时间线的派活事件、?dispatch=1 只开一次、无 job.submit 时不留入口。
// 纯逻辑在 utils/stageDispatch.test.ts；画出来的样子由这里的 SSR 用例覆盖。
import { beforeEach, describe, expect, it } from 'vitest'
import { createSSRApp, h } from 'vue'
import { renderToString } from 'vue/server-renderer'
import { createMemoryHistory, createRouter } from 'vue-router'
import { setLocale } from '../store/locale'
import StageDispatchDialog from './StageDispatchDialog.vue'

function raw(value: Record<string, string>): string {
  return Object.values(value)[0] as string
}

const dialogSrc = raw(import.meta.glob('./StageDispatchDialog.vue', { eager: true, query: '?raw', import: 'default' }))
const detailSrc = raw(import.meta.glob('../views/FlowDetail.vue', { eager: true, query: '?raw', import: 'default' }))
const timelineSrc = raw(import.meta.glob('./FlowTimeline.vue', { eager: true, query: '?raw', import: 'default' }))

// SSR 渲染：不做网络（onMounted 在 SSR 不跑），只看首次渲染出来的控件；brief 由调用方注入（详情页
// 本来就会取一份），这样文本框与 worktree 的初值也能一起看到。
function brief(text = ''): Record<string, unknown> {
  return { step: 'doing', text, gate: { step: 'doing', ok: false, missing: [] }, expect: 'fp-1' }
}

function render(props: Record<string, unknown>): Promise<string> {
  const app = createSSRApp({ render: () => h(StageDispatchDialog as never, props) })
  app.use(createRouter({ history: createMemoryHistory(), routes: [{ path: '/:p(.*)*', component: { render: () => null } }] }))
  return renderToString(app)
}

beforeEach(() => {
  setLocale('zh-CN')
})

describe('stage dispatch dialog', () => {
  it('reads the task book of the step it was opened for and lets it be edited', () => {
    expect(dialogSrc).toContain('getStageBrief(props.workItemId, props.step)')
    // 文本框可编辑：派出去的是编辑后的全文 + 补充说明（拼装在 utils/stageDispatch）
    expect(dialogSrc).toContain('v-model="form.text"')
    expect(dialogSrc).toContain('v-model="form.extra"')
    expect(dialogSrc).toContain("buildStageDispatchRequest(props.step, brief.value?.expect ?? '', form, { again: again.value })")
    // 指纹取任务书给的（不是流程视图的），过期由服务端判
    expect(dialogSrc).toContain('form.text = b.text')
  })

  it('offers a new job by default and a session on the steps that allow it', () => {
    expect(dialogSrc).toContain('stageDestinations(props.step)')
    expect(dialogSrc).toContain(':data-test="`stage-dispatch-to-${to}`"')
    // review 只有一个去向：切换条整条不出现
    expect(dialogSrc).toContain('v-if="destinations.length > 1"')
    expect(dialogSrc).toContain('v-model="form.agent"')
    expect(dialogSrc).toContain('v-model="form.model"')
    expect(dialogSrc).toContain('v-model="form.runner"')
    expect(dialogSrc).toContain('v-model="form.timeoutSec"')
    // 会话：推荐的（targetRows）+ 选择器，权限用同一份 canReplySession
    expect(dialogSrc).toContain('getDispatchTargets(props.workItemId)')
    expect(dialogSrc).toContain('targetRows(r.targets)')
    expect(dialogSrc).toContain('canReplySession(whoami.value')
    expect(dialogSrc).toContain('v-model="form.sessionId"')
  })

  it('shows the worktree switch on the doing step only', () => {
    expect(dialogSrc).toContain('stageWorktreeOffered(props.step)')
    expect(dialogSrc).toContain("stageWorktreeDefault(props.step, props.template ?? '')")
    expect(dialogSrc).toContain('v-if="showWorktree"')
    expect(dialogSrc).toContain('data-test="stage-dispatch-worktree"')
  })

  it('answers the two 409s: the job already on the step, or a stale flow', () => {
    expect(dialogSrc).toContain('stageDispatchErrorView(e)')
    expect(dialogSrc).toContain("busyJob.value = v.kind === 'busy' ? v.jobId : ''")
    expect(dialogSrc).toContain('v-if="busyJob"')
    expect(dialogSrc).toContain('data-test="stage-dispatch-busy"')
    expect(dialogSrc).toContain(':to="jobHref"')
    expect(dialogSrc).toContain('data-test="stage-dispatch-again"')
    expect(dialogSrc).toContain("if (v.kind === 'stale')")
    expect(dialogSrc).toContain('await loadBrief()')
    expect(dialogSrc).toContain("emit('stale')")
  })

  it('picks up a reloaded task book and closes when the flow moved to another step', () => {
    // 详情页重拉后给新的 brief：旧任务书不能再派出去
    expect(dialogSrc).toContain('() => props.brief')
    expect(dialogSrc).toContain('form.text = b.text')
    // 步变了：对话框对那一步不成立，关掉让详情页重新给按钮
    expect(dialogSrc).toContain('() => props.step')
    expect(dialogSrc).toContain("emit('close')")
    // 「再派一个」的勾选在两种重来情况下都清掉（不能带着上一次的放行去派新的一轮）
    expect(dialogSrc).toContain('again.value = false')
  })

  it('renders the step, the task book field and the submit button', async () => {
    const html = await render({ workItemId: 'w-1', step: 'doing', template: 'small', projectKey: 'p', brief: brief('服务端写好的任务书') })
    expect(html).toContain('data-test="stage-dispatch-dlg"')
    expect(html).toContain('这一步：实施')
    // 任务书是文本框里的一份可编辑文本（初值是服务端给的全文）
    expect(html).toContain('data-test="stage-dispatch-text"')
    expect(html).toContain('服务端写好的任务书')
    expect(html).toContain('data-test="stage-dispatch-extra"')
    expect(html).toContain('data-test="stage-dispatch-submit"')
    // 两个去向都在 doing 步
    expect(html).toContain('data-test="stage-dispatch-to-job"')
    expect(html).toContain('data-test="stage-dispatch-to-session"')
    // small 流程的 doing：worktree 开关在（默认开）
    expect(html).toContain('data-test="stage-dispatch-worktree"')
  })

  it('has no destination switch on a review step (a job only)', async () => {
    const html = await render({ workItemId: 'w-1', step: 'review', template: 'feature', brief: brief() })
    expect(html).not.toContain('data-test="stage-dispatch-to-session"')
    expect(html).not.toContain('data-test="stage-dispatch-to-job"')
    // review 步不给 worktree，改为说明原因
    expect(html).toContain('data-test="stage-dispatch-worktree-hint"')
    expect(html).not.toContain('data-test="stage-dispatch-worktree"')
  })

  it('keeps the worktree closed on a feature flow and open on small', async () => {
    const feature = await render({ workItemId: 'w-1', step: 'doing', template: 'feature', brief: brief('t') })
    const small = await render({ workItemId: 'w-1', step: 'doing', template: 'small', brief: brief('t') })
    const input = (html: string): string => html.match(/<input[^>]*data-test="stage-dispatch-worktree"[^>]*>/)?.[0] ?? ''
    expect(input(feature)).not.toContain('checked')
    expect(input(small)).toContain('checked')
  })
})

describe('flow detail wiring', () => {
  it('shows the main button of the current step only while the flow runs there', () => {
    expect(detailSrc).toContain('stageActions(stage.value, {')
    expect(detailSrc).toContain('!stageFinished(stage.value) && bodyStep.value === stage.value.step')
    expect(detailSrc).toContain('v-if="atCurrentStep && (actions.actions.length || actions.note)"')
    expect(detailSrc).toContain(':data-test="`flow-action-${a.kind}`"')
    // 批准按钮仍由 WorkStage 提供，详情页不重复给
    expect(detailSrc).toContain('<WorkStage')
    expect(detailSrc).not.toContain('data-test="flow-approve"')
  })

  it('runs the verification with the brief workflow and dispatches the plans one by one', () => {
    expect(detailSrc).toContain('submitWorkflowFromTemplate(wf.template, wf.vars)')
    expect(detailSrc).toContain("await planRun(a.planId ?? '')")
    // verify 没有 workflow 时按钮不出现，原因写在 note 里
    expect(detailSrc).toContain('data-test="flow-action-note"')
    // doing 的每个关联计划一个按钮（plan 链接，逐个派）
    expect(detailSrc).toContain("l.kind === 'plan'")
  })

  it('hides the dispatch entry without job.submit', () => {
    expect(detailSrc).toContain('dispatchVisibility(whoami.value).job')
    expect(detailSrc).toContain('canDispatch: canDispatch.value')
    expect(detailSrc).toContain('v-if="showDispatch && canDispatch"')
    // 自动开对话框也走同一个判定（没权限时不弹）
    expect(detailSrc).toContain('if (!canDispatch.value) return')
  })

  it('shows the in-flight dispatch and refreshes it on the jobs topic', () => {
    expect(detailSrc).toContain("createLiveTopic('jobs'")
    expect(detailSrc).toContain('inflightDispatches(item.value?.links, ws.step, ws.step_entered_at, byId)')
    expect(detailSrc).toContain('stageDispatchJobIds(item.value?.links, ws.step, ws.step_entered_at)')
    expect(detailSrc).toContain('data-test="flow-inflight-row"')
    expect(detailSrc).toContain("t('flows.dispatch.runningAt'")
    expect(detailSrc).toContain('statusText(row.status)')
  })

  it('opens the dialog once from ?dispatch=1 and drops the parameter', () => {
    expect(detailSrc).toContain('shouldAutoDispatch(route.query[DISPATCH_QUERY], stage.value, dispatchOpened.value)')
    expect(detailSrc).toContain('router.replace({ query: withoutDispatchQuery({ ...route.query }) })')
    expect(detailSrc).toContain('dispatchOpened.value = true')
  })

  it('renders the dispatch event on the timeline and links it', () => {
    expect(timelineSrc).toContain('flowEventLink(e)')
    expect(timelineSrc).toContain('<RouterLink v-if="flowEventLink(e)"')
  })
})
