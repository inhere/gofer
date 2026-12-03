// 「流程」页（设计 2026-12-03 §4）的接线测试：
//  - 列表：状态 chip / 项目 / 搜索 / 分页都落在 URL，空状态说明怎么开流程，行里画什么；
//  - 详情：可点步骤条切主体、时间线各事件种类（含 other 原文）、门禁与操作用 WorkStage；
//  - 入口：工作项抽屉的「打开流程」、计划页的链接、工作项流程看板卡片、「等我」流程卡；
//  - 手机：列表单列卡片、详情步骤条横滑、时间线在主体下方。
// 画法用 SSR 渲染真实组件（不连接口，onMounted 不执行），纯逻辑由 utils/flows.test.ts 覆盖。
import { describe, expect, it, afterEach } from 'vitest'
import { createSSRApp, h } from 'vue'
import { renderToString } from 'vue/server-renderer'
import { createMemoryHistory, createRouter } from 'vue-router'
import { setLocale } from '../store/locale'
import { dicts } from '../i18n'
import { cardLink } from '../utils/today'
import { flowWaitingCount } from '../utils/flows'
import type { StageHistoryEvent, WorkStageView } from '../api/types'
import FlowRow from '../components/FlowRow.vue'
import FlowTimeline from '../components/FlowTimeline.vue'
import Flows from './Flows.vue'

function raw(glob: Record<string, unknown>): string {
  return Object.values(glob)[0] as string
}

const list = raw(import.meta.glob('./Flows.vue', { eager: true, query: '?raw', import: 'default' }))
const detail = raw(import.meta.glob('./FlowDetail.vue', { eager: true, query: '?raw', import: 'default' }))
const row = raw(import.meta.glob('../components/FlowRow.vue', { eager: true, query: '?raw', import: 'default' }))
const timeline = raw(import.meta.glob('../components/FlowTimeline.vue', { eager: true, query: '?raw', import: 'default' }))
const drawer = raw(import.meta.glob('../components/WorkDrawer.vue', { eager: true, query: '?raw', import: 'default' }))
const work = raw(import.meta.glob('./Work.vue', { eager: true, query: '?raw', import: 'default' }))
const shell = raw(import.meta.glob('../ui/AppShell.vue', { eager: true, query: '?raw', import: 'default' }))
const app = raw(import.meta.glob('../App.vue', { eager: true, query: '?raw', import: 'default' }))
const routes = raw(import.meta.glob('../router.routes.ts', { eager: true, query: '?raw', import: 'default' }))
const flowsDict = raw(import.meta.glob('../i18n/pages/flows.ts', { eager: true, query: '?raw', import: 'default' })) as string
const stageApi = raw(import.meta.glob('../api/stage.ts', { eager: true, query: '?raw', import: 'default' })) as string

async function render(comp: unknown, props: Record<string, unknown> = {}): Promise<string> {
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [{ path: '/:path(.*)*', component: { render: () => null } }],
  })
  const app = createSSRApp({ render: () => h(comp as never, props) })
  app.use(router)
  await router.push('/flows')
  await router.isReady()
  return renderToString(app)
}

function stage(over: Partial<WorkStageView> = {}): WorkStageView {
  return {
    work_item_id: 'w-1',
    title: '导出订单报表',
    project_key: 'shop',
    template: 'feature',
    steps: ['design', 'review', 'plan', 'doing', 'verify', 'done'],
    step: 'review',
    step_index: 1,
    step_entered_at: 1000,
    status: 'active',
    level: 'record',
    review_max: 2,
    ...over,
  }
}

function event(over: Partial<StageHistoryEvent> = {}): StageHistoryEvent {
  return { at: 1000, kind: 'step', ...over }
}

afterEach(() => setLocale('zh-CN'))

describe('flows page dictionary', () => {
  it('defines every flows.* key in both languages', () => {
    const used = new Set<string>()
    for (const m of [list, detail, row, timeline].join('\n').matchAll(/\bt\(\s*'([a-z0-9_.]+)'/g)) used.add(m[1])
    // 动态 key 的两组（流程状态、等我的种类、步骤名、时间线类别）按服务端取值逐个钉住
    for (const s of ['active', 'blocked', 'done', 'dropped']) used.add(`flows.status.${s}`)
    for (const k of ['review', 'needs_human', 'verify_failed', 'feedback', 'orphan']) used.add(`flows.waiting.${k}`)
    for (const k of ['start', 'step', 'finished', 'back', 'approve', 'gate', 'blocked', 'dropped', 'level', 'doc_linked', 'feedback', 'other']) {
      used.add(`flows.event.kind.${k}`)
    }
    for (const k of ['design', 'review', 'plan', 'doing', 'verify', 'done']) used.add(`work.stage.step.${k}`)
    for (const k of ['design', 'plan']) used.add(`work.stage.docRole.${k}`)
    const missingZh = [...used].filter((k) => !(k in dicts['zh-CN']))
    const missingEn = [...used].filter((k) => !(k in dicts['en-US']))
    expect(missingZh).toEqual([])
    expect(missingEn).toEqual([])
  })

  it('keeps the flows dictionary free of Chinese on the English side', () => {
    const en = flowsDict.slice(flowsDict.indexOf('en: {'))
    expect(/[\u4e00-\u9fff]/.test(en)).toBe(false)
  })
})

describe('flows list wiring', () => {
  it('routes /flows and /flows/:id to the two new pages', () => {
    expect(routes).toContain("path: '/flows'")
    expect(routes).toContain("path: '/flows/:id'")
    expect(routes).toContain("component: () => import('./views/Flows.vue')")
    expect(routes).toContain("component: () => import('./views/FlowDetail.vue')")
  })

  it('keeps the filters in the URL and pages through ?offset=', () => {
    expect(list).toContain('flowFilterFromQuery(route.query.status)')
    expect(list).toContain('pushQuery({ status: next === \'open\' ? undefined : next, offset: undefined })')
    expect(list).toContain("pushQuery({ q: v || undefined, offset: undefined })")
    expect(list).toContain('pushQuery({ offset: String(offset.value + PAGE_SIZE) })')
    expect(list).toContain("useProjectFilter('/flows')")
    expect(list).toContain('<FilterChips')
    expect(list).toContain('<ProjectFilter')
    expect(list).toContain('data-test="flow-search"')
    expect(list).toContain('useListReturn(\'flows\', \'/flows\')')
    // 实时刷新沿用「work」主题
    expect(list).toContain("createLiveTopic('work'")
  })

  it('explains how to start a flow when the list is empty', async () => {
    const html = await render(Flows)
    expect(html).toContain('data-test="flow-empty"')
    expect(html).toContain('还没有进行中的流程')
    expect(html).toContain('gofer stage start')
    // 六个筛选项摆在同一行 chip 里，默认选「进行中」
    expect(html).toContain('data-test="filter-chips"')
    expect(html).toContain('aria-pressed="true"')
  })

  it('shows the picked filter and the search in the URL', async () => {
    const router = createRouter({
      history: createMemoryHistory(),
      routes: [{ path: '/:path(.*)*', component: { render: () => null } }],
    })
    const app = createSSRApp({ render: () => h(Flows as never) })
    app.use(router)
    await router.push('/flows?status=done&project=shop&q=%E5%AF%BC%E5%87%BA')
    await router.isReady()
    const html = await renderToString(app)
    expect(html).toContain('data-value="done"')
    expect(html).toMatch(/data-value="done"[^>]*aria-pressed="true"|aria-pressed="true"[^>]*data-value="done"/)
    expect(html).toContain('>shop<')
    expect(html).toContain('value="导出"')
  })

  it('draws a row with title, status, steps, plan progress and the end time', async () => {
    const html = await render(FlowRow, {
      stage: stage({
        waiting: 'review',
        plan: { id: 'p-1', title: '报表计划', status: 'open', done: 3, total: 8 },
        finished_at: 1200,
        repo: 'inner/app',
      }),
      nowSec: 1130,
    })
    expect(html).toContain('data-test="flow-row-title"')
    expect(html).toContain('导出订单报表')
    expect(html).toContain('data-test="flow-row-status"')
    expect(html).toContain('进行中')
    expect(html).toContain('data-test="flow-row-waiting"')
    expect(html).toContain('等你批准')
    expect(html).toContain('data-test="flow-row-plan"')
    expect(html).toContain('计划 3/8')
    expect(html).toContain('data-test="flow-row-repo"')
    expect(html).toContain('data-test="flow-row-finished"')
    // 行链接到流程详情页
    expect(html).toContain('href="/flows/w-1"')
    const states = [...html.matchAll(/data-state="(\w+)"/g)].map((m) => m[1])
    expect(states).toEqual(['passed', 'current', 'future', 'future', 'future', 'future'])
  })

  it('marks a blocked flow and a step that has been waiting too long', async () => {
    const blocked = await render(FlowRow, { stage: stage({ status: 'blocked', blocked_reason: '等设备' }), nowSec: 1130 })
    expect(blocked).toContain('data-test="flow-row-blocked"')
    expect(blocked).toContain('阻塞：等设备')
    expect(blocked).toContain('data-state="blocked"')
    // review 的阈值是 2 天（与工作项流程看板同一份）
    const late = await render(FlowRow, { stage: stage(), nowSec: 1000 + 3 * 86400 })
    expect(late).toContain('data-test="flow-row-late"')
    expect(late).toContain('在这一步停留较久')
    const fresh = await render(FlowRow, { stage: stage(), nowSec: 1030 })
    expect(fresh).not.toContain('data-test="flow-row-late"')
  })

  it('turns a row into a single-column card on phones', () => {
    expect(row).toContain('@media (max-width: 900px)')
    expect(row).toContain('min-height: 44px')
    expect(row).toContain('.flow-title { font-size: var(--fs-md); }')
    // 列表本身就是单列，不排成多列网格
    expect(list).toContain('.flow-rows { display: flex; flex-direction: column;')
  })
})

describe('flow detail wiring', () => {
  it('reuses WorkStage for the gate and the actions instead of copying them', () => {
    expect(detail).toContain("import WorkStage from '../components/WorkStage.vue'")
    expect(detail).toContain('<WorkStage')
    expect(detail).toContain('@approve="advance(\'approve\')"')
    expect(detail).toContain('@done="advance(\'done\')"')
    expect(detail).toContain('@back="backTo"')
    // 指纹与过期处理与抽屉同一口径
    expect(detail).toContain("const fp = stage.value.fingerprint ?? ''")
    expect(detail).toContain('else if (isStaleCard(e)) await staleRefresh()')
    expect(detail).toContain("notice.value = t('today.card.stale')")
    // 读三个接口：流程、时间线、关联计划（轮次由 ?run= 指定）
    expect(detail).toContain('getWorkStage(props.id, wantRun.value)')
    expect(detail).toContain('getStageHistory(props.id, run)')
    expect(detail).toContain('getPlan(id)')
    expect(detail).toContain("createLiveTopic('work'")
    expect(detail).toContain("useListReturn('flows', '/flows')")
  })

  it('switches the body to the step that was clicked', () => {
    expect(detail).toContain('flowBodyStep(stage.value, picked.value)')
    expect(detail).toContain('@click="pickStep(cell.name)"')
    expect(detail).toContain(':aria-pressed="cell.name === bodyStep"')
    // 每一步都有各自的产物区
    for (const hook of ['flow-body-docs', 'flow-body-plan', 'flow-body-verify', 'flow-body-done']) {
      expect(detail).toContain(`data-test="${hook}"`)
    }
    // 设计 / 评审：文档与批注；计划 / 实施：计划与待办；验证：检查命令来源
    expect(detail).toContain('data-test="flow-docs"')
    expect(detail).toContain('data-test="flow-annotations"')
    expect(detail).toContain('data-test="flow-plan-todos"')
    expect(detail).toContain('data-test="flow-verify-source"')
    expect(detail).toContain('data-test="flow-finished-at"')
    // 已有产物（设计稿、计划文档、关联计划）常驻在步骤条下，不在某一步的分支里
    const artifacts = detail.indexOf('data-test="flow-artifacts"')
    expect(artifacts).toBeGreaterThan(detail.indexOf('data-test="flow-step-bar"'))
    expect(artifacts).toBeLessThan(detail.indexOf('class="detail-cols"'))
    expect(detail).toContain('data-test="flow-artifacts-plan"')
    expect(detail).toContain('data-test="flow-end-reason"')
  })

  it('says so when the work item has no flow', () => {
    expect(detail).toContain('data-test="flow-not-found"')
    expect(detail).toContain("e instanceof ApiError && e.status === 404")
  })

  it('scrolls the step bar sideways and puts the timeline under the body on phones', () => {
    expect(detail).toContain('.step-bar { display: flex;')
    expect(detail).toContain('overflow-x: auto;')
    expect(detail).toContain('grid-template-columns: minmax(0, 1fr) minmax(260px, 360px)')
    expect(detail).toContain('@media (max-width: 900px)')
    expect(detail).toContain('.detail-cols { grid-template-columns: minmax(0, 1fr); }')
    expect(detail).toContain('.step-btn { min-height: 40px; }')
  })
})

describe('flow runs in the list and the detail (design 2026-12-03-stage-runs §7)', () => {
  it('labels run 2 and later on a row and opens that run', async () => {
    const first = await render(FlowRow, { stage: stage({ status: 'dropped', run: 1, runs: 2 }), nowSec: 1130 })
    // 第 1 轮不挂标签（每行都多一个没信息的标签没意义）
    expect(first).not.toContain('data-test="flow-row-run"')
    expect(first).toContain('href="/flows/w-1?run=1"')
    const second = await render(FlowRow, { stage: stage({ status: 'done', step: 'done', step_index: 5, run: 2, runs: 2 }), nowSec: 1130 })
    expect(second).toContain('data-test="flow-row-run"')
    expect(second).toContain('第 2 轮')
    expect(second).toContain('href="/flows/w-1?run=2"')
    // 进行中的行就是当前轮：不带 ?run=
    const open = await render(FlowRow, { stage: stage({ run: 2, runs: 2 }), nowSec: 1130 })
    expect(open).toContain('href="/flows/w-1"')
    expect(open).toContain('第 2 轮')
  })

  it('keys the list rows by work item and run, so two runs are two rows', () => {
    // 那时列表里同一工作项会出现多行，只拿 work_item_id 当 key 会重复
    expect(list).toContain(':key="flowRowKey(v)"')
    expect(list).not.toContain(':key="v.work_item_id"')
  })

  it('switches runs through ?run= and calls the read interfaces with the run', () => {
    expect(detail).toContain('const wantRun = computed(() => flowRunFromQuery(route.query.run))')
    expect(detail).toContain('getWorkStage(props.id, wantRun.value)')
    expect(detail).toContain('const run = runNow.value')
    expect(detail).toContain('getStageHistory(props.id, run)')
    // 切换只改 URL（当前轮不带参数），由 watcher 重拉那一轮
    expect(detail).toContain('function switchRun(run: number): void')
    expect(detail).toContain('const q = flowRunQueryValue(run, totalRuns.value)')
    expect(detail).toContain('void router.push({ path: `/flows/${encodeURIComponent(props.id)}`, query })')
    expect(detail).toContain('watch(wantRun')
    // 只重开过时才给切换
    expect(detail).toContain('v-if="totalRuns > 1"')
    expect(detail).toContain('flowRunOptionLabel(n, totalRuns)')
    // 接口层真的把 run 拼进查询串
    expect(stageApi).toContain('`${base(id)}/history${runQuery(run)}`')
    expect(stageApi).toContain('`${base(id)}${runQuery(run)}`')
  })

  it('draws a historic run as a read-only record with a way back to the current run', async () => {
    // 历史轮不渲染门禁 / 操作区、派活、进行中的派发
    expect(detail).toContain('<WorkStage\n            v-if="!historic"')
    expect(detail).toContain('v-if="!historic && inflight.length"')
    expect(detail).toContain('!historic.value && !stageFinished(stage.value) && bodyStep.value === stage.value.step')
    expect(detail).toContain('if (!stage.value || historic.value || stageFinished(stage.value))')
    // 顶部一行提示 + 回当前轮的链接
    expect(detail).toContain('data-test="flow-run-notice"')
    expect(detail).toContain('t(\'flows.detail.historic\', { run: runNow, current: currentRun })')
    expect(detail).toContain('data-test="flow-run-current-link"')
    expect(detail).toContain('t(\'flows.detail.historicLink\')')
  })

  it('offers another run once the flow ended, after a confirmation, and jumps to it', () => {
    expect(detail).toContain('const canRestart = computed(')
    expect(detail).toContain('stageFinished(stage.value) && !writeBlock.value')
    expect(detail).toContain('data-test="flow-restart"')
    // 二次确认说清第几轮、旧轮保留、要重新关联计划
    expect(detail).toContain("window.confirm(")
    expect(detail).toContain("t('flows.detail.restartConfirm', { run: next, run0: flowRunOf(ws) })")
    expect(detail).toContain('const next = flowRunsOf(ws) + 1')
    // 沿用这一轮的模板与仓库，调现有的开流程接口，成功后回当前轮（不带 ?run=）
    expect(detail).toContain('await startFlowOnItem(props.id, { template: ws.template, repo: ws.repo ?? \'\' })')
    expect(detail).toContain('await router.replace({ path: `/flows/${encodeURIComponent(props.id)}`, query: {} })')
    expect(detail).toContain("t('flows.detail.restartDone', { run: flowRunOf(v) })")
  })

  it('reads the products of the selected run only', () => {
    // 计划只认本轮关联的（旧轮的计划不显示成本轮的）；doing 的派发按钮同理
    expect(detail).toContain('const linked = flowPlanLinkOf(item.value?.links, runNow.value)')
    expect(detail).toContain("filter((l) => l.kind === 'plan' && flowRunMatches(l.stage_run, run))")
  })

  it('writes the run words in both languages', () => {
    for (const k of [
      'flows.list.run',
      'flows.detail.runSwitch',
      'flows.detail.runOption',
      'flows.detail.runCurrent',
      'flows.detail.historic',
      'flows.detail.historicLink',
      'flows.detail.restart',
      'flows.detail.restartDone',
      'flows.detail.restartConfirm',
      'flows.detail.restartErr',
    ]) {
      expect(k in dicts['zh-CN']).toBe(true)
      expect(k in dicts['en-US']).toBe(true)
    }
  })
})

describe('flow timeline', () => {
  it('renders every event kind with its words, keeping the raw line of the unknown ones', async () => {
    const events: StageHistoryEvent[] = [
      event({ at: 1000, kind: 'start', to: 'design' }),
      event({ at: 1010, from: 'design', to: 'review', by: 'agent:session-abcdef123' }),
      event({ at: 1020, kind: 'approve', step: 'review', by: 'human' }),
      event({ at: 1030, kind: 'gate', step: 'verify', ok: false, text: '没有检查命令' }),
      event({ at: 1040, kind: 'back', from: 'review', to: 'design', by: 'human', reason: '缺验收标准' }),
      event({ at: 1050, kind: 'blocked', step: 'doing', reason: '设备不在' }),
      event({ at: 1060, kind: 'dropped', step: 'design', reason: '不做了' }),
      event({ at: 1070, kind: 'other', text: '手写的一行日志' }),
    ]
    const html = await render(FlowTimeline, { events, nowSec: 1080 })
    expect(html).toContain('data-test="flow-timeline"')
    expect(html).toContain('流程开始，第一步：设计')
    expect(html).toContain('设计 → 评审')
    expect(html).toContain('批准了 评审')
    expect(html).toContain('验证 的门禁没过：没有检查命令')
    expect(html).toContain('退回 评审 → 设计；原因：缺验收标准')
    expect(html).toContain('实施 被阻塞；原因：设备不在')
    expect(html).toContain('放弃流程（设计）；原因：不做了')
    // 解析不了的行显示原文，不丢
    expect(html).toContain('手写的一行日志')
    // 谁做的：人 / agent 会话
    expect(html).toContain('你')
    expect(html).toContain('agent 会话 session-')
    // 每条的类别标签
    expect(html).toContain('门禁')
    expect(html).toContain('记录')
    expect(html).toContain('data-kind="gate"')
  })

  it('says the timeline is empty instead of drawing an empty list', async () => {
    const html = await render(FlowTimeline, { events: [], nowSec: 1080 })
    expect(html).toContain('data-test="flow-timeline-empty"')
    expect(html).not.toContain('data-test="flow-event-0"')
  })
})

describe('entry links to the flow page', () => {
  it('links the drawer flow block to /flows/:id', () => {
    expect(drawer).toContain('data-test="stage-open-flow"')
    expect(drawer).toContain('flowLink(stage.work_item_id)')
    expect(drawer).toContain("t('work.stage.openFlow')")
  })

  it('opens the flow page from the work board and from the needs-me card', () => {
    expect(work).toContain('router.push(flowLink(card.id))')
    expect(work).toContain("import { flowLink } from '../utils/flows'")
    // 「等我」里的流程卡点标题进流程页（没有工作项 id 时才回落到 /today）
    expect(cardLink({ kind: 'stage', refs: { work_item_id: 'w-1' } } as never)).toBe('/flows/w-1')
    expect(cardLink({ kind: 'stage', refs: {} } as never)).toBe('/today')
  })

  it('keeps the sidebar badge on the waiting count', () => {
    expect(shell).toContain("item.to === '/flows'")
    expect(shell).toContain('data-testid="flows-waiting-badge"')
    expect(shell).toContain('shouldShowFlowBadge(flowWaitingBadge)')
    expect(app).toContain('startFlowBadge()')
    expect(app).toContain('stopFlowBadge()')
    // 计数口径：等我的流程数（waiting 非空），不是全部流程数
    expect(flowWaitingCount([stage({ waiting: 'review' }), stage({ work_item_id: 'w-2' })])).toBe(1)
  })
})
