<script setup lang="ts">
// 「流程」详情（设计 2026-12-03 §4.3）：整页看一个流程——页头的可点步骤条 + 按步的主体（设计稿 / 批注、
// 计划与待办、检查命令、结束信息）+ 门禁与操作区 + 时间线（桌面在右、手机在下方，见 components/FlowTimeline.vue）。
//
// 门禁与操作区直接用 components/WorkStage.vue（工作项抽屉里同一个组件）：指纹、isStaleCard、
// orphan 的两个出口都在那一份里，这里不复制逻辑，只把动作接到接口上。
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import { RouterLink, useRoute, useRouter } from 'vue-router'
import { t } from '../i18n'
import { fmtAgo, fmtDateTime } from '../api/time'
import { ApiError, getJob, getPlan, getWorkItem, planRun, submitWorkflowFromTemplate } from '../api/client'
import { getStageBrief, getStageHistory, getWorkStage, isStaleCard, stageApprove, stageBack, stageDone, stageDrop, stageFinish, stageSetLevel, startFlowOnItem } from '../api/stage'
import FlowTimeline from '../components/FlowTimeline.vue'
import StageDispatchDialog from '../components/StageDispatchDialog.vue'
import WorkStage from '../components/WorkStage.vue'
import BackLink from '../ui/BackLink.vue'
import Button from '../ui/Button.vue'
import { useListReturn } from '../ui/useListReturn'
import { createLiveTopic } from '../utils/useLiveTopic'
import { stageDoneNotice, stageFinished, stageStepLabel } from '../utils/stage'
import { statusText } from '../utils/statusText'
import { docReaderHref } from '../utils/docPath'
import { flowBodyStep, flowEndEvent, flowHistoricRun, flowLink, flowPlanLinkOf, flowRuns, flowRunFromQuery, flowRunMatches, flowRunOf, flowRunOptionLabel, flowRunQueryValue, flowRunsOf, flowStatusText, flowStepBar, flowWaitingLabel } from '../utils/flows'
import { pageWriteBlock } from '../utils/pageGate'
import { dispatchVisibility } from '../utils/dispatch'
import { useWhoami } from '../store/whoami'
import {
  DISPATCH_QUERY,
  inflightDispatches,
  shouldAutoDispatch,
  stageActions,
  stageDispatchJobIds,
  withoutDispatchQuery,
  type StageAction,
  type StageActionSet,
  type StageDispatchJobRow,
} from '../utils/stageDispatch'
import { verifyCmdLine, verifyCmdVisible } from '../utils/verifyCmdSource'
import type { StageBrief } from '../api/stage'
import type { Job, PlanDetail, StageHistoryEvent, StageLevel, StagePlanBrief, WorkDetail, WorkStageView } from '../api/types'

const props = defineProps<{ id: string }>()

const route = useRoute()
const router = useRouter()
const { whoami } = useWhoami()

// 列表页的返回链接回到原来的筛选与滚动位置。
useListReturn('flows', '/flows')

const stage = ref<WorkStageView | null>(null)
const item = ref<WorkDetail | null>(null)
const plan = ref<PlanDetail | null>(null)
const events = ref<StageHistoryEvent[]>([])
const loading = ref(false)
const busy = ref(false)
const notFound = ref(false)
const error = ref('')
const notice = ref('')
const nowSec = ref(Math.floor(Date.now() / 1000))
// 步骤条上点过的步（主体切到那一步的产物；默认当前步）。
const picked = ref('')

const title = computed(() => stage.value?.title || item.value?.title || props.id)
const projectKey = computed(() => stage.value?.project_key || item.value?.project_key || '')
const statusLabel = computed(() => flowStatusText(stage.value?.status))
const steps = computed(() => (stage.value ? flowStepBar(stage.value) : []))

// ---------------- 轮次（设计 2026-12-03-stage-runs §7） ----------------
// 一个工作项的流程可以开好几轮：URL 的 ?run= 选看某一轮（不带 = 当前轮），历史轮是只读记录
// （服务端给归档行，没有 gate、任何写接口都 409 过期）。轮次与总轮数都由服务端给，前端只透传。
const wantRun = computed(() => flowRunFromQuery(route.query.run))
const runNow = computed(() => (stage.value ? flowRunOf(stage.value) : 1))
const totalRuns = computed(() => (stage.value ? flowRunsOf(stage.value) : 1))
const historic = computed(() => !!stage.value && flowHistoricRun(stage.value))
// 当前轮永远是最后一轮（归档轮一律比它早）。
const currentRun = computed(() => totalRuns.value)
// 写入口的灰显理由（只读上限；这些路由是 Public，不要权限）：空串 = 可以写。
const writeBlock = computed(() => pageWriteBlock(whoami.value))
const bodyStep = computed(() => (stage.value ? flowBodyStep(stage.value, picked.value) : ''))
const showDocs = computed(() => bodyStep.value === 'design' || bodyStep.value === 'review')
const showPlan = computed(() => bodyStep.value === 'plan' || bodyStep.value === 'doing')
const showVerify = computed(() => bodyStep.value === 'verify')
const showDone = computed(() => bodyStep.value === 'done')

// 关联的设计 / 计划文档（工作项的 doc 链接）：带上 work=<id> 打开阅读页，批注挂到本流程的轮次。
const docs = computed(() =>
  (item.value?.links ?? [])
    .filter((l) => l.kind === 'doc' && (l.role === 'design' || l.role === 'plan'))
    .map((l) => ({
      role: l.role ?? 'design',
      path: l.ref,
      href: projectKey.value ? docReaderHref({ projectKey: projectKey.value, work: props.id }, l.ref) : '',
    })),
)
// 门禁与操作区用同一个组件：文档由上面按步的主体显示，组件那份不再重复给。
const verifyCmd = computed(() => (stage.value ? verifyCmdLine(stage.value) : { text: '', muted: true }))
const verifyShown = computed(() => (stage.value ? verifyCmdVisible(stage.value) : false))

// 关联计划摘要：列表接口每行直接给（stage.plan）；详情页的流程视图不带，就用读到的计划详情
// 拼一个同形状的（进度用 todo 计数，与计划总览同一口径）。只认本轮关联的计划——旧轮的计划不是
// 本轮的产物（设计 2026-12-03-stage-runs §5），取不到就不显示。
const planSummary = computed<StagePlanBrief | null>(() => {
  if (stage.value?.plan) return stage.value.plan
  const p = plan.value
  if (!p) return null
  return {
    id: p.plan_id,
    title: p.title ?? '',
    status: p.status,
    done: p.todo_counts?.done ?? 0,
    total: p.todo_counts?.total ?? 0,
  }
})

// 时间线：结束原因取自最后一条完成 / 放弃事件；没有结束事件时没有结束原因。
const endEvent = computed(() => flowEndEvent(events.value))

// ---------------- 交接给 agent（设计 2026-12-03-flows-page-phase2 §4 / §5） ----------------
// 当前步的主按钮、进行中的派发小卡、派活对话框。任务书（brief）只有当前步取：按钮要靠它判
// verify 能不能一键跑，小卡要靠它看重复派发。
const brief = ref<StageBrief | null>(null)
const briefLoaded = ref(false)
const showDispatch = ref(false)
const dispatchOpened = ref(false)
const inflight = ref<StageDispatchJobRow[]>([])
const doingPlans = ref<Array<{ id: string; title?: string }>>([])

const atCurrentStep = computed(() => !!stage.value && !historic.value && !stageFinished(stage.value) && bodyStep.value === stage.value.step)
// 无 job.submit 权限时，派活的入口（主按钮与对话框）一律不摆出来——与收集箱分派同一个口径
// （dispatchVisibility）；verify 的运行 / 计划派发不需要这项权限，照常给。
const canDispatch = computed(() => dispatchVisibility(whoami.value).job)
const actions = computed<StageActionSet>(() => {
  if (!atCurrentStep.value || !stage.value) return { actions: [], note: '' }
  return stageActions(stage.value, { plans: doingPlans.value, brief: briefLoaded.value ? brief.value : undefined, canDispatch: canDispatch.value })
})

async function loadBrief(): Promise<void> {
  if (!stage.value || historic.value || stageFinished(stage.value)) {
    brief.value = null
    briefLoaded.value = false
    return
  }
  try {
    brief.value = await getStageBrief(props.id, stage.value.step)
  } catch {
    brief.value = null
  } finally {
    briefLoaded.value = true
  }
}

// doing 步「每个关联计划一个派发按钮」：工作项里的 plan 链接（与阶段门禁同一份事实），
// 只取本轮关联的那几个（设计 2026-12-03-stage-runs §5）。
async function loadDoingPlans(): Promise<void> {
  if (stage.value?.step !== 'doing' || historic.value) {
    doingPlans.value = []
    return
  }
  const run = runNow.value
  const ids = (item.value?.links ?? []).filter((l) => l.kind === 'plan' && flowRunMatches(l.stage_run, run)).map((l) => l.ref).filter(Boolean)
  const rows = await Promise.all(
    ids.map(async (id) => {
      try {
        const p = await getPlan(id)
        return { id: p.plan_id, title: p.title ?? '' }
      } catch {
        return { id, title: '' }
      }
    }),
  )
  doingPlans.value = rows
}

// 进行中的派发：工作项 links 里 role = 步名、链接不早于进入该步的 job，读它们的状态（未到终态的才显示）。
// 状态跟着 `jobs` 主题实时刷新（小卡与下次判重复派发都用这份）。
async function loadInflight(): Promise<void> {
  const ws = stage.value
  if (!ws || historic.value || stageFinished(ws)) {
    inflight.value = []
    return
  }
  const ids = stageDispatchJobIds(item.value?.links, ws.step, ws.step_entered_at)
  if (!ids.length) {
    inflight.value = []
    return
  }
  const jobs = await Promise.all(ids.map((id) => getJob(id).catch(() => null)))
  const byId: Record<string, Job> = {}
  for (const j of jobs) if (j) byId[j.id] = j
  inflight.value = inflightDispatches(item.value?.links, ws.step, ws.step_entered_at, byId)
}

function openDispatch(): void {
  dispatchOpened.value = true
  showDispatch.value = true
}

function closeDispatch(): void {
  showDispatch.value = false
}

function onDispatched(text: string): void {
  showDispatch.value = false
  notice.value = text
  void load({ silent: true })
}

// 对话框里 stale：流程在别处变了，重拉流程与时间线（对话框自己已重新取任务书）。
function onDispatchStale(): void {
  notice.value = t('today.card.stale')
  void load({ silent: true })
}

// ---------------- 主按钮（§4）：派任务书 / 派评审 job / 派发计划 / 跑验证 ----------------
async function act(a: StageAction): Promise<void> {
  if (busy.value) return
  busy.value = true
  error.value = ''
  notice.value = ''
  try {
    if (a.kind === 'plan') {
      await planRun(a.planId ?? '')
      notice.value = t('flows.action.planRunDone', { plan: a.planTitle || a.planId || '' })
      await load({ silent: true })
      return
    }
    if (a.kind === 'verify') {
      const wf = brief.value?.workflow
      if (!wf?.template) {
        error.value = t('flows.action.verifyNoWorkflow')
        return
      }
      // 参数全取服务端给的那份（与门禁计数口径同源），前端不拼
      const run = await submitWorkflowFromTemplate(wf.template, wf.vars)
      notice.value = t('flows.action.verifyStarted', { id: run.id })
      await load({ silent: true })
      return
    }
    openDispatch()
  } catch (e) {
    if (isStaleCard(e)) await staleRefresh()
    else if (e instanceof ApiError && e.status === 403) notice.value = t('work.stage.err.forbidden')
    else error.value = errText(e)
  } finally {
    busy.value = false
  }
}

async function loadPlan(): Promise<void> {
  // 详情接口（GET /v1/work-items/{id}/stage）不带计划摘要（那是列表才有的字段）：计划关联取
  // 工作项 links 里本轮的 plan（plan_flow.go 同一份事实，轮次戳见 work_links.stage_run），
  // 读不到摘要就只少这一块——旧轮的计划不算本轮的产物。
  const linked = flowPlanLinkOf(item.value?.links, runNow.value)
  const id = stage.value?.plan?.id || linked
  if (!id) {
    plan.value = null
    return
  }
  try {
    plan.value = await getPlan(id)
  } catch {
    plan.value = null
  }
}

async function load(opts?: { silent?: boolean }): Promise<void> {
  if (!opts?.silent) loading.value = true
  nowSec.value = Math.floor(Date.now() / 1000)
  try {
    // ?run= 指定轮次（不带 = 当前轮）：历史轮服务端回归档行的只读视图。
    stage.value = await getWorkStage(props.id, wantRun.value)
    notFound.value = false
    // 工作项详情给标题与文档链接（流程视图里没有文档）；读不到时只少这两块，不影响流程本身。
    item.value = await getWorkItem(props.id).catch(() => null)
    await loadPlan()
    const run = runNow.value
    events.value = (await getStageHistory(props.id, run).catch(() => ({ work_item_id: props.id, events: [] }))).events ?? []
    // 当前步的任务书（按钮与派活对话框都要）与进行中的派发小卡
    await loadBrief()
    await loadDoingPlans()
    await loadInflight()
    error.value = ''
    maybeAutoDispatch()
  } catch (e) {
    if (e instanceof ApiError && e.status === 404) notFound.value = true
    stage.value = null
    error.value = e instanceof Error ? e.message : String(e)
  } finally {
    loading.value = false
  }
}

// ?dispatch=1（新建流程的「立即交给 agent」）只自动开一次：开过就把参数从地址里摘掉，
// 刷新 / 返回时不会再弹。
function maybeAutoDispatch(): void {
  if (!canDispatch.value) return
  if (!shouldAutoDispatch(route.query[DISPATCH_QUERY], stage.value, dispatchOpened.value)) return
  openDispatch()
  void router.replace({ query: withoutDispatchQuery({ ...route.query }) })
}

// 点步骤条上的一步：主体切到那一步的产物（再点当前步回到默认）。
function pickStep(name: string): void {
  picked.value = picked.value === name ? '' : name
}

// ---------------- 轮次切换与再开一轮（设计 2026-12-03-stage-runs §7） ----------------
// 切换只改 URL 的 ?run=（当前轮不带），由 watch 重拉那一轮的视图、时间线与产物。
function switchRun(run: number): void {
  const q = flowRunQueryValue(run, totalRuns.value)
  const query: Record<string, string> = {}
  for (const [k, v] of Object.entries(route.query)) {
    if (typeof v === 'string' && v && k !== 'run') query[k] = v
  }
  if (q) query.run = q
  void router.push({ path: `/flows/${encodeURIComponent(props.id)}`, query })
}

// 已结束的流程且看得就是当前轮：给「再开一轮」。历史轮不给（先回当前轮）；只读上限下不摆。
const canRestart = computed(
  () => !!stage.value && !historic.value && stageFinished(stage.value) && !writeBlock.value,
)

// 再开一轮：沿用这一轮的模板与仓库，调现有的开流程接口（服务端归档上一轮、开出下一轮），
// 成功后跳到新一轮（URL 不带 ?run= 就是当前轮）。
async function restartFlow(): Promise<void> {
  const ws = stage.value
  if (!ws || busy.value) return
  const next = flowRunsOf(ws) + 1
  const ok = window.confirm(
    t('flows.detail.restartConfirm', { run: next, run0: flowRunOf(ws) }),
  )
  if (!ok) return
  busy.value = true
  error.value = ''
  notice.value = ''
  try {
    const v = await startFlowOnItem(props.id, { template: ws.template, repo: ws.repo ?? '' })
    stage.value = v
    notice.value = t('flows.detail.restartDone', { run: flowRunOf(v) })
    await router.replace({ path: `/flows/${encodeURIComponent(props.id)}`, query: {} })
    await load({ silent: true })
  } catch (e) {
    error.value = t('flows.detail.restartErr', { reason: errText(e) })
  } finally {
    busy.value = false
  }
}

// 流程变化（别处推进 / 批准 / 退回）触发重拉。
const live = createLiveTopic('work', { initial: false, fetch: () => load({ silent: true }) })
// 派出去的 job 状态变化（排队 → 运行 → 终态）：只重拉小卡，不重拉整页。
const liveJobs = createLiveTopic('jobs', { initial: false, fetch: () => loadInflight() })

watch(() => props.id, () => {
  picked.value = ''
  dispatchOpened.value = false
  void load()
})

// ?run= 变了（轮次切换 / 跳到当前轮）：重新取那一轮的视图、时间线与产物；点过的步回到默认。
watch(wantRun, (next, prev) => {
  if (next === prev) return
  picked.value = ''
  dispatchOpened.value = false
  void load()
})

// ---------------- 动作（与工作项抽屉同一口径：带指纹，过期时提示并重拉） ----------------
async function advance(kind: 'done' | 'approve'): Promise<void> {
  if (!stage.value || busy.value) return
  busy.value = true
  error.value = ''
  notice.value = ''
  try {
    const fp = stage.value.fingerprint ?? ''
    const res = kind === 'done' ? await stageDone(props.id, fp) : await stageApprove(props.id, fp)
    stage.value = res.stage
    if (res.advanced) {
      notice.value = t('work.stage.notice.advanced', { step: stageStepLabel(res.stage.step) })
      await load({ silent: true })
    } else {
      notice.value = stageDoneNotice(res.gate)
      stage.value = await getWorkStage(props.id).catch(() => stage.value)
    }
  } catch (e) {
    if (e instanceof ApiError && e.status === 403) notice.value = t('work.stage.err.forbidden')
    else if (isStaleCard(e)) await staleRefresh()
    else error.value = errText(e)
  } finally {
    busy.value = false
  }
}

async function backTo(reason: string): Promise<void> {
  if (!stage.value || busy.value) return
  // review 步有未解决批注时理由可以留空（服务端会把批注汇总接在理由后）。
  if (!reason.trim() && !(stage.value.annotations?.open ?? 0)) return
  busy.value = true
  error.value = ''
  notice.value = ''
  try {
    stage.value = await stageBack(props.id, reason.trim(), stage.value.fingerprint ?? '')
    notice.value = t('work.stage.notice.back')
    await load({ silent: true })
  } catch (e) {
    if (isStaleCard(e)) await staleRefresh()
    else error.value = errText(e)
  } finally {
    busy.value = false
  }
}

async function finishNow(reason: string): Promise<void> {
  if (!stage.value || busy.value) return
  busy.value = true
  error.value = ''
  notice.value = ''
  try {
    stage.value = await stageFinish(props.id, reason.trim(), stage.value.fingerprint ?? '')
    notice.value = t('work.stage.notice.finishedNow')
    await load({ silent: true })
  } catch (e) {
    if (isStaleCard(e)) await staleRefresh()
    else if (e instanceof ApiError && e.status === 403) notice.value = t('work.stage.err.forbidden')
    else error.value = errText(e)
  } finally {
    busy.value = false
  }
}

async function dropFlow(reason: string): Promise<void> {
  if (!stage.value || busy.value) return
  if (!window.confirm(t('work.stage.confirmDrop'))) return
  busy.value = true
  error.value = ''
  notice.value = ''
  try {
    stage.value = await stageDrop(props.id, reason.trim(), stage.value.fingerprint ?? '')
    notice.value = t('work.stage.notice.dropped')
    await load({ silent: true })
  } catch (e) {
    if (isStaleCard(e)) await staleRefresh()
    else if (e instanceof ApiError && e.status === 403) notice.value = t('work.stage.err.forbidden')
    else error.value = errText(e)
  } finally {
    busy.value = false
  }
}

async function setLevel(level: StageLevel): Promise<void> {
  if (!stage.value || busy.value || stage.value.level === level) return
  busy.value = true
  error.value = ''
  notice.value = ''
  try {
    stage.value = await stageSetLevel(props.id, level)
  } catch (e) {
    if (e instanceof ApiError && e.status === 403) notice.value = t('work.stage.err.forbidden')
    else error.value = errText(e)
  } finally {
    busy.value = false
  }
}

// 指纹过期（别处已推进）：动作没执行，提示并重拉流程与时间线。
async function staleRefresh(): Promise<void> {
  notice.value = t('today.card.stale')
  stage.value = await getWorkStage(props.id).catch(() => stage.value)
  await load({ silent: true })
}

function errText(e: unknown): string {
  if (e instanceof ApiError) return e.detail ? `${e.message}：${e.detail}` : e.message
  return e instanceof Error ? e.message : String(e)
}

const planLink = computed(() => {
  const id = planSummary.value?.id ?? ''
  return id ? `/plans/${encodeURIComponent(id)}` : ''
})
const workLink = computed(() => `/work?id=${encodeURIComponent(props.id)}`)
const planTodos = computed(() => (plan.value?.todos ?? []).slice(0, 10))
const planTodoMore = computed(() => Math.max(0, (plan.value?.todos ?? []).length - planTodos.value.length))

onMounted(() => {
  void load()
  live.start()
  liveJobs.start()
})
onUnmounted(() => {
  live.stop()
  liveJobs.stop()
})
</script>

<template>
  <div class="flow-detail page">
    <div class="detail-bar">
      <BackLink list="flows" to="/flows" :label="t('flows.detail.back')" />
    </div>

    <p v-if="notFound" class="empty" data-test="flow-not-found">{{ t('flows.detail.notFound') }}</p>
    <p v-else-if="!stage && loading" class="empty">{{ t('flows.detail.loading') }}</p>
    <p v-if="error && !stage" class="error" data-test="flow-detail-error">{{ t('flows.detail.err', { reason: error }) }}</p>

    <template v-if="stage">
      <header class="detail-head">
        <div class="head-text">
          <h1 class="detail-title" data-test="flow-title">{{ title }}</h1>
          <!-- 轮次切换（设计 2026-12-03-stage-runs §7）：只重开过时才给，选中项进 URL 的 ?run=。 -->
          <nav v-if="totalRuns > 1" class="run-switch" :aria-label="t('flows.detail.runSwitch')" data-test="flow-run-switch">
            <button
              v-for="n in flowRuns(totalRuns)"
              :key="n"
              type="button"
              class="run-btn"
              :class="{ on: n === runNow }"
              :aria-pressed="n === runNow"
              :data-test="`flow-run-${n}`"
              @click="switchRun(n)"
            >{{ flowRunOptionLabel(n, totalRuns) }}</button>
          </nav>
          <p class="detail-sub">
            <span v-if="projectKey" class="chip" lang="en" data-test="flow-project">{{ projectKey }}</span>
            <span class="chip" data-test="flow-template">{{ t('flows.detail.template', { template: stage.template }) }}</span>
            <span class="status" :class="`status--${stage.status}`" data-test="flow-status">{{ statusLabel }}</span>
            <span v-if="stage.waiting" class="tag tag--waiting" data-test="flow-waiting">{{ flowWaitingLabel(stage.waiting) }}</span>
            <span v-if="stage.repo" class="chip" data-test="flow-repo">{{ t('flows.list.repo', { repo: stage.repo }) }}</span>
          </p>
          <p class="detail-sub hint" data-test="flow-since">
            {{ t('work.stage.since', { d: fmtAgo(stage.step_entered_at, nowSec) }) }}
            <template v-if="stage.created_at"> · {{ t('flows.detail.startedAt', { time: fmtDateTime(stage.created_at) }) }}</template>
            <template v-if="stage.finished_at"> · {{ t('flows.detail.finishedAt', { time: fmtDateTime(stage.finished_at) }) }}</template>
          </p>
        </div>
        <div class="head-actions">
          <RouterLink class="detail-link" :to="workLink" data-test="flow-work-item">{{ t('flows.detail.workItem') }}</RouterLink>
          <RouterLink v-if="planLink" class="detail-link" :to="planLink" data-test="flow-plan-link">{{ t('flows.detail.planOpen') }}</RouterLink>
          <Button
            v-if="canRestart"
            size="sm"
            :disabled="busy"
            data-test="flow-restart"
            @click="restartFlow"
          >{{ t('flows.detail.restart') }}</Button>
        </div>
      </header>

      <!-- 历史轮是只读记录：上面一行说清它是第几轮、当前是第几轮，并给回当前轮的链接。 -->
      <p v-if="historic" class="run-notice" data-test="flow-run-notice">
        {{ t('flows.detail.historic', { run: runNow, current: currentRun }) }}
        <RouterLink class="detail-link" :to="flowLink(props.id)" data-test="flow-run-current-link">{{ t('flows.detail.historicLink') }}</RouterLink>
      </p>

      <p v-if="notice" class="msg msg--ok" data-test="flow-notice">{{ notice }}</p>
      <p v-if="error" class="error" data-test="flow-detail-error">{{ t('flows.detail.err', { reason: error }) }}</p>

      <!-- 可点的步骤条：点某步 = 主体切到那一步的产物（默认当前步）。 -->
      <ol class="step-bar" data-test="flow-step-bar">
        <li
          v-for="(cell, i) in steps"
          :key="cell.name + i"
          class="step-cell"
          :class="[`step-cell--${cell.state}`, { 'step-cell--picked': cell.name === bodyStep }]"
          :data-state="cell.state"
        >
          <button
            type="button"
            class="step-btn"
            :aria-pressed="cell.name === bodyStep"
            :data-test="`flow-step-${i}`"
            @click="pickStep(cell.name)"
          >
            <span class="step-mark" aria-hidden="true">{{ cell.state === 'passed' ? '✓' : cell.state === 'blocked' ? '⏸' : cell.state === 'current' ? '▶' : '·' }}</span>
            <span>{{ cell.label }}</span>
          </button>
        </li>
      </ol>

      <!-- 已有产物：不论点到哪一步都常驻显示（设计稿、计划文档、关联计划）。 -->
      <p v-if="docs.length || planSummary" class="docs artifacts" data-test="flow-artifacts">
        <span class="hint">{{ t('flows.detail.artifacts') }}</span>
        <RouterLink v-for="d in docs" :key="d.path" class="doc-link" :to="d.href">{{ t(`work.stage.docRole.${d.role}`) }}: {{ d.path }}</RouterLink>
        <RouterLink v-if="planSummary && planLink" class="doc-link" :to="planLink" data-test="flow-artifacts-plan">
          {{ t('flows.detail.plan') }}: {{ planSummary.title || planSummary.id }}
          ({{ t('flows.list.planProgress', { done: planSummary.done, total: planSummary.total }) }})
        </RouterLink>
      </p>

      <div class="detail-cols">
        <div class="detail-main">
          <!-- 设计 / 评审批次 -->
          <section v-if="showDocs" class="sec" data-test="flow-body-docs">
            <h2 class="sec-title">{{ t('flows.detail.body') }} · {{ stageStepLabel(bodyStep) }}</h2>
            <p v-if="stage.annotations" class="hint" data-test="flow-annotations">
              {{ t('work.stage.annCount', { open: stage.annotations.open, total: stage.annotations.total }) }}
              <span v-if="stage.annotations.round"> · {{ t('flows.detail.rounds', { round: stage.annotations.round, max: stage.review_max }) }}</span>
            </p>
            <p v-if="docs.length" class="docs" data-test="flow-docs">
              <span class="hint">{{ t('flows.detail.docs') }}</span>
              <RouterLink v-for="d in docs" :key="d.path" class="doc-link" :to="d.href">{{ t(`work.stage.docRole.${d.role}`) }}: {{ d.path }}</RouterLink>
            </p>
            <p v-else class="hint" data-test="flow-docs-empty">{{ t('flows.detail.stepEmpty') }}</p>
          </section>

          <!-- 计划与待办 -->
          <section v-else-if="showPlan" class="sec" data-test="flow-body-plan">
            <h2 class="sec-title">{{ t('flows.detail.plan') }}</h2>
            <p v-if="planSummary" class="plan-line" data-test="flow-plan">
              <RouterLink v-if="planLink" class="doc-link" :to="planLink">{{ planSummary.title || planSummary.id }}</RouterLink>
              <span class="hint">{{ t('flows.list.planProgress', { done: planSummary.done, total: planSummary.total }) }}</span>
            </p>
            <p v-else class="hint" data-test="flow-plan-empty">{{ t('flows.detail.stepEmpty') }}</p>
            <template v-if="planTodos.length">
              <h3 class="sub-title">{{ t('flows.detail.planTodos') }}</h3>
              <ul class="todos" data-test="flow-plan-todos">
                <li v-for="td in planTodos" :key="td.todo_id" class="todo" :data-status="td.status">
                  <span class="todo-status">{{ statusText(td.status) }}</span>
                  <span class="todo-title">{{ td.title || td.todo_id }}</span>
                </li>
              </ul>
              <p v-if="planTodoMore" class="hint" data-test="flow-plan-todos-more">{{ t('flows.detail.planTodosMore', { n: planTodoMore }) }}</p>
            </template>
          </section>

          <!-- 验证：检查命令来源与门禁缺项 -->
          <section v-else-if="showVerify" class="sec" data-test="flow-body-verify">
            <h2 class="sec-title">{{ stageStepLabel(bodyStep) }}</h2>
            <p v-if="verifyShown" class="verify-cmd" :class="{ 'verify-cmd--none': verifyCmd.muted }" data-test="flow-verify-cmd">
              {{ verifyCmd.text }}
            </p>
            <p v-if="stage.verify_cmd_source" class="hint" data-test="flow-verify-source">
              {{ t('flows.detail.verifySource', { source: stage.verify_cmd_source }) }}
            </p>
            <template v-if="stage.gate?.missing?.length">
              <h3 class="sub-title">{{ t('flows.detail.missing') }}</h3>
              <ul class="missing" data-test="flow-missing">
                <li v-for="(m, i) in stage.gate.missing" :key="i">{{ m }}</li>
              </ul>
            </template>
          </section>

          <!-- 完成：结束时间、提交、结束原因 -->
          <section v-else-if="showDone" class="sec" data-test="flow-body-done">
            <h2 class="sec-title">{{ stageStepLabel(bodyStep) }}</h2>
            <p v-if="stage.finished_at" class="hint" data-test="flow-finished-at">{{ t('flows.detail.finishedAt', { time: fmtDateTime(stage.finished_at) }) }}</p>
            <p v-if="stage.doing_done_sha" class="hint" data-test="flow-done-sha">{{ t('flows.detail.doingSha', { sha: stage.doing_done_sha }) }}</p>
            <p v-if="endEvent?.reason" class="hint" data-test="flow-end-reason">{{ t('flows.detail.endReason', { reason: endEvent.reason }) }}</p>
            <p v-if="!stage.finished_at && !stage.doing_done_sha && !endEvent?.reason" class="hint">{{ t('flows.detail.stepEmpty') }}</p>
          </section>

          <section v-else class="sec" data-test="flow-body-other">
            <h2 class="sec-title">{{ stageStepLabel(bodyStep) }}</h2>
            <p class="hint">{{ t('flows.detail.stepEmpty') }}</p>
          </section>

          <!-- 当前步的主按钮（设计 2026-12-03 §4）：不是每步都派 agent——verify 直接跑验证模板，
               doing 有计划时派发计划。只在流程进行中且主体就在当前步时显示。 -->
          <section v-if="atCurrentStep && (actions.actions.length || actions.note)" class="sec act-block" data-test="flow-action">
            <div class="act-row">
              <Button
                v-for="a in actions.actions"
                :key="`${a.kind}-${a.planId ?? ''}`"
                variant="primary"
                size="sm"
                :disabled="busy"
                :data-test="`flow-action-${a.kind}`"
                @click="act(a)"
              >{{ a.label }}</Button>
            </div>
            <p v-if="actions.note" class="hint" data-test="flow-action-note">{{ actions.note }}</p>
          </section>

          <!-- 进行中的派发（§5）：当前步里未到终态的 job，状态跟着 jobs 主题实时刷新。
               历史轮没有进行中的派发（旧 job 早已结束，也不是现行的一轮）。 -->
          <section v-if="!historic && inflight.length" class="sec inflight" data-test="flow-inflight">
            <h3 class="sub-title">{{ t('flows.dispatch.running') }}</h3>
            <ul class="inflight-list">
              <li v-for="row in inflight" :key="row.id" class="inflight-row" :data-status="row.status" data-test="flow-inflight-row">
                <RouterLink class="doc-link" :to="`/jobs/${encodeURIComponent(row.id)}`" data-test="flow-inflight-job">{{ row.id }}</RouterLink>
                <span v-if="row.agent" class="chip" lang="en">{{ row.agent }}</span>
                <span class="status">{{ statusText(row.status) }}</span>
                <span v-if="row.startedAt" class="hint">{{ t('flows.dispatch.runningAt', { time: fmtDateTime(row.startedAt) }) }}</span>
              </li>
            </ul>
          </section>

          <!-- 门禁与操作区：与工作项抽屉同一个组件（指纹 / isStaleCard / orphan 都在那一份里）。
               历史轮一律不渲染：归档行没有 gate，任何写接口都是 409 过期（只读记录）。 -->
          <WorkStage
            v-if="!historic"
            :stage="stage"
            :busy="busy"
            :now-sec="nowSec"
            :project-key="projectKey"
            @approve="advance('approve')"
            @done="advance('done')"
            @back="backTo"
            @finish="finishNow"
            @drop="dropFlow"
            @level="setLevel"
          />
        </div>

        <!-- 时间线：桌面在右、手机在主体下方（CSS 断点切成一列）。 -->
        <aside class="detail-side">
          <FlowTimeline :events="events" :now-sec="nowSec" />
        </aside>
      </div>

      <StageDispatchDialog
        v-if="showDispatch && canDispatch"
        :work-item-id="props.id"
        :step="stage.step"
        :template="stage.template"
        :project-key="projectKey"
        :brief="brief"
        @close="closeDispatch"
        @done="onDispatched"
        @stale="onDispatchStale"
      />
    </template>
  </div>
</template>

<style scoped>
.detail-bar { margin-bottom: var(--s2); }
.empty { border: 1px solid var(--line); border-radius: var(--r-panel); color: var(--ink-2); font-size: var(--fs-sm); padding: 28px 14px; text-align: center; }
.error { color: var(--fail); font-size: var(--fs-sm); border: 1px solid var(--fail); border-radius: var(--r-ctl); padding: 8px 10px; margin: 0 0 var(--s3); word-break: break-word; }
.detail-head { display: flex; flex-wrap: wrap; align-items: flex-start; justify-content: space-between; gap: var(--s2); margin-bottom: var(--s2); }
.head-text { min-width: 0; }
.detail-title { margin: 0; font-size: var(--fs-xl); font-weight: 600; color: var(--ink); word-break: break-word; }
.detail-sub { display: flex; flex-wrap: wrap; align-items: baseline; gap: var(--s2); margin: 4px 0 0; font-size: var(--fs-sm); color: var(--ink-2); }
.chip { padding: 0 6px; font-size: var(--fs-xs); color: var(--ink-3); border: 1px solid var(--line); border-radius: 999px; }
.status { padding: 0 6px; font-size: var(--fs-xs); border: 1px solid var(--line); border-radius: 999px; color: var(--ink-3); }
.status--active { color: var(--accent); border-color: var(--accent); }
.status--blocked { color: var(--fail); border-color: var(--fail); }
.tag--waiting { padding: 0 6px; font-size: var(--fs-xs); color: var(--run); border: 1px solid var(--run); border-radius: 999px; }
.head-actions { display: flex; flex-wrap: wrap; align-items: center; gap: var(--s2); }
.detail-link { font-size: var(--fs-xs); color: var(--accent); }
.msg--ok { margin: 0 0 var(--s2); font-size: var(--fs-sm); color: var(--accent); }

/* 轮次切换（重开过才出现）：分段按钮，选中项即 URL 的 ?run=。 */
.run-switch { display: flex; flex-wrap: wrap; gap: 4px; margin: 4px 0 0; }
.run-btn { padding: 1px 10px; font: inherit; font-size: var(--fs-xs); color: var(--ink-3); background: var(--surface); border: 1px solid var(--line); border-radius: 999px; cursor: pointer; }
.run-btn.on { color: var(--accent); border-color: var(--accent); background: var(--accent-soft); }
.run-btn:focus-visible { outline: 2px solid var(--focus); outline-offset: 1px; }
/* 历史轮的只读提示：一行，带回当前轮的链接。 */
.run-notice { margin: 0 0 var(--s2); padding: 6px 10px; font-size: var(--fs-sm); color: var(--ink-2); background: var(--surface); border: 1px solid var(--line); border-left: 3px solid var(--ink-3); border-radius: var(--r-ctl); }

/* 可点步骤条：一行横排，窄屏横向滚动（手机上手指滑）。 */
.step-bar { display: flex; align-items: center; gap: 6px; margin: 0 0 var(--s3); padding: 0; list-style: none; overflow-x: auto; }
.step-cell { flex: none; }
.step-btn { display: inline-flex; align-items: center; gap: 4px; padding: 2px 10px; font: inherit; font-size: var(--fs-xs); color: var(--ink-3); background: var(--surface); border: 1px solid var(--line); border-radius: 999px; white-space: nowrap; cursor: pointer; }
.step-cell--passed .step-btn { color: var(--ink-2); }
.step-cell--current .step-btn { color: var(--accent); border-color: var(--accent); background: var(--accent-soft); }
.step-cell--blocked .step-btn { color: var(--fail); border-color: var(--fail); }
.step-cell--picked .step-btn { border-style: dashed; }
.step-btn:focus-visible { outline: 2px solid var(--focus); outline-offset: 1px; }
.step-mark { font-variant-numeric: tabular-nums; }

/* 两栏：主体 + 时间线；手机（≤900）时间线落到主体下方。 */
.detail-cols { display: grid; grid-template-columns: minmax(0, 1fr) minmax(260px, 360px); gap: var(--s4); align-items: start; }
.detail-main { min-width: 0; }
.detail-side { min-width: 0; padding: var(--s2); border: 1px solid var(--line); border-radius: var(--r-panel); background: var(--surface); }
.sec { margin-bottom: var(--s4); }
.sec-title { margin: 0 0 var(--s2); font-size: var(--fs-md); font-weight: 600; color: var(--ink); }
.sub-title { margin: var(--s2) 0 4px; font-size: var(--fs-sm); font-weight: 600; color: var(--ink-2); }
.hint { font-size: var(--fs-xs); color: var(--ink-3); }
.docs { display: flex; flex-wrap: wrap; align-items: baseline; gap: var(--s2); margin: 0; font-size: var(--fs-xs); }
.doc-link { color: var(--accent); }
.artifacts { margin: 0 0 var(--s3); }
.plan-line { display: flex; flex-wrap: wrap; align-items: baseline; gap: var(--s2); margin: 0 0 var(--s2); font-size: var(--fs-sm); }
.todos { display: flex; flex-direction: column; gap: 4px; margin: 0; padding: 0; list-style: none; }
.todo { display: flex; align-items: baseline; gap: var(--s2); font-size: var(--fs-xs); color: var(--ink-2); }
.todo-status { flex: none; color: var(--ink-3); }
.verify-cmd { margin: 0 0 var(--s2); font-size: var(--fs-xs); color: var(--ink-2); }
.verify-cmd--none { color: var(--ink-3); }
.missing { margin: 0; padding-left: 16px; font-size: var(--fs-sm); color: var(--ink-2); list-style: disc; }
.act-block { padding: var(--s2) 0 0; }
.act-row { display: flex; flex-wrap: wrap; gap: var(--s2); }
.inflight { padding: var(--s2) var(--s3); border: 1px solid var(--run); border-left: 3px solid var(--run); border-radius: var(--r-panel); }
.inflight-list { display: flex; flex-direction: column; gap: 4px; margin: 0; padding: 0; list-style: none; }
.inflight-row { display: flex; flex-wrap: wrap; align-items: baseline; gap: var(--s2); font-size: var(--fs-xs); color: var(--ink-2); }

@media (max-width: 900px) {
  .detail-cols { grid-template-columns: minmax(0, 1fr); }
  .detail-side { order: 2; }
  .step-btn { min-height: 40px; }
  .detail-link { min-height: 40px; display: inline-flex; align-items: center; }
  .run-btn { min-height: 32px; }
}
</style>
