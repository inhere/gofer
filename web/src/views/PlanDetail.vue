<script setup lang="ts">
// Plan 详情：getPlan 填头部 + counts 进度 + jobs 表 + decisions 决策卡 + todos 清单/看板；
// 有未终态 job 或 OPEN decision 时轮询（2.5s，H4：规划期提问也要刷新）。
//  - jobs 链入 /jobs/{id}（仿 WorkflowDetail 的 step→job）。
//  - decisions：投影成 Interaction 复用 InteractionCard（OPEN→choice/question、
//    ANSWERED→answered 回显、EXPIRED→expired 只读），作答走 answerDecision 后整刷。
//  - todos：勾选(updateTodo) / 新增(addTodo，可绑 job) / 展示绑定 job / 派发(patchTodo 置
//    ready) / 编辑派发字段(assignee、template、verify、review、runner、cwd、timeout、project)。
//  - attach：把已有 job id 补挂到本 plan（attachJob）。
//  - WEB-10 看板（PlanBoard）：同一份详情数据派生五列，拖拽落点走 patchTodo（乐观更新 +
//    失败回滚），链操作走 planRun/planPause/planResume；看板/列表视图选择写在 URL 的 ?view=。
import { runnerLabel } from '../utils/runnerDisplay'
import { normalizeDocBase, planDocBase } from '../utils/docPath'
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import Icon from '../ui/Icon.vue'
import { RouterLink, useRoute, useRouter } from 'vue-router'
import StatusPill from '../ui/StatusPill.vue'
import { jobStatusTitle } from '../utils/statusText'
import InteractionCard from '../components/InteractionCard.vue'
import PlanBoard from '../components/PlanBoard.vue'
import TodoDrawer from '../components/TodoDrawer.vue'
import RefsPanel from '../components/RefsPanel.vue'
import CommentThread from '../components/CommentThread.vue'
import DocLinkText from '../components/DocLinkText.vue'
import MarkdownBlock from '../components/MarkdownBlock.vue'
import PlanSupervisor from '../components/PlanSupervisor.vue'
import PlanWatch from '../components/PlanWatch.vue'
import PlanDriverTab from '../components/PlanDriverTab.vue'
import ExperimentalBadge from '../components/ExperimentalBadge.vue'
import BackLink from '../ui/BackLink.vue'
import ProgressBar from '../ui/ProgressBar.vue'
import Tabs from '../ui/Tabs.vue'
import { queryWithTab, type TabItem } from '../ui/tabs'
import { planProgressModel, type ProgressModel } from '../ui/progress'
import { planProgress, percentOf } from '../utils/planProgress'
import { t } from '../i18n'
import {
  addTodo, answerDecision, attachJob, getPlan, getPlanHandoff, listPlanEvents, listPlanHandoffHistory, patchTodo, planPause,
  rejectTodo,
  setPlanHandoff,
  planResume, planRun, setPlanCompleteOn, setPlanLeader, setPlanNotify, updatePlan, updateTodo, updateTodoStatus,
} from '../api/client'
import { createLiveTopic } from '../utils/useLiveTopic'
import { getAgentsCached } from '../api/metaCache'
import { fmtDateTime, fmtDuration, jobDurationSec, toUnixSec } from '../api/time'
import { formatRelative } from '../utils/format'
import type {
  AgentInfo, Decision, Interaction, Job, JobEvent, PlanDetail, PlanStatus, Todo, TodoJob, TodoPatch,
  TodoSpec, TodoStatus,
} from '../api/types'
import { deliveryStateLabel } from '../utils/delivery'
import { eventDetailText, eventIcon, eventLabel } from '../utils/eventMeta'
import { formatTokens } from '../utils/jobOutcome'
import { decisionsTabTone, jobsTabTone, todoTabTone } from '../utils/planTabTone'
import { COL } from '../utils/uiText'
import { handoffEditorDraft, isHistoricalVersion, mergeHandoffs } from '../utils/planHandoff'
import {
  PLAN_VIEW_DEFAULT, rememberPlanView, resolvePlanView, type PlanView,
} from '../utils/planView'
import { planFlowHasSteps, planFlowSteps, planFlowStepName, workItemLink } from '../utils/planFlow'
import { stageStepLabel } from '../utils/stage'
import { PLAN_CONTROL_HELP, planChainState, planUsageRows } from '../utils/planControls'
import { pageWriteBlock } from '../utils/pageGate'
import { clampPage, pageCountOf, pageQueryUpdate, pageWindow, readPageQuery } from '../utils/issuePaging'
import { useWhoami } from '../store/whoami'
import {
  continueApiErrorText, continueCandidates, continueFromValue, continuationLines, defaultContinueFrom,
} from '../utils/todoContinue'
import type { ContinuationLine } from '../utils/todoContinue'
// 链控件说明默认收起，点行尾「?」展开（用户反馈：说明常驻太占地方）。
const ctlHelpOpen = ref(false)
const ctlHelpKeys = ['leader', 'run', 'pause', 'resume', 'unblock'] as const

const props = defineProps<{ id: string }>()
const router = useRouter()
const route = useRoute()

// 页签（设计稿 §7「/plans/:id 计划详情」）：头部放进度与链控制，下方六个页签把原本纵向
// 堆叠的区块收起来；值以 URL 的 ?tab= 为准（深链、可后退），默认待办。
// 「需要人」的黄色角标只给还有 OPEN 决策的页签（§5：黄色只代表需要人）；计数徽标另按
// 含义着色（issue gofer-qw2g：失败 / 受阻告警色、进行中运行色、全完成成功色，其余中性）。
const hasOpenDecision = computed(() => (plan.value?.decisions ?? []).some((d) => d.state === 'OPEN'))
const planTabs = computed<TabItem[]>(() => {
  const p = plan.value
  const todos = p?.todos ?? []
  const jobs = p?.jobs ?? []
  return [
    {
      value: 'todos',
      label: t('plans.detail.tab.todos'),
      count: todos.length,
      tone: todoTabTone(todos, p?.blocked_todo ?? ''),
    },
    {
      value: 'jobs',
      label: t('plans.detail.tab.jobs'),
      count: jobs.length,
      tone: jobsTabTone(jobs, p?.failed_jobs ?? p?.counts?.failed ?? 0),
    },
    {
      value: 'decisions',
      label: t('plans.detail.tab.decisions'),
      count: p?.decisions?.length ?? 0,
      badge: hasOpenDecision.value,
      tone: decisionsTabTone((p?.decisions ?? []).filter((d) => d.state === 'OPEN').length),
    },
    { value: 'handoff', label: t('plans.detail.tab.handoff'), count: handoffVersions.value.length || undefined },
    // 推进记录（计划 R12）：driver 状态、预算与一致率。record 等级只算不做，所以这里
    // 没有「需要人」的角标，也不参与链控制。
    { value: 'driver', label: t('plans.detail.tab.driver') },
    { value: 'comments', label: t('plans.detail.tab.comments') },
    { value: 'events', label: t('plans.detail.tab.events') },
  ]
})
// 头部进度：与计划总览同一套分段口径（needs_review / failed_jobs 由接口直接给）。
const progress = computed(() => (plan.value ? planProgressModel(plan.value) : null))

// 所属流程（设计 2026-12-01 §2.2）：计划关联了工作项时，页头显示只读流程条（已过的步打勾、
// 当前步高亮，doing 旁边标计划进度）；点它打开工作项抽屉。没有 steps 时只给一个工作项链接。
const flowItem = computed(() => plan.value?.work_item ?? null)
const flowSteps = computed(() =>
  planFlowHasSteps(flowItem.value)
    ? planFlowSteps(flowItem.value!, progress.value ? { done: progress.value.done, total: progress.value.total } : null)
    : [],
)
const flowLink = computed(() => workItemLink(flowItem.value))
// 点流程条打开所属工作项的抽屉：与「等我」流程卡同一个深链（/work 的 ?id= 打开抽屉）。
function openFlowWorkItem(): void {
  if (flowLink.value) void router.push(flowLink.value)
}

// 待办循环里的变量名是 `t`（Todo），会遮蔽 i18n 的 t()：循环内用这个别名。
const tr = t
// 计划属于某个流程时（计划 JSON 的 work_item），页内指向文档的链接都带上 work=<id>：
// 在下游阅读页里的批注就挂到该流程的本轮评审，而不是一份无主文档。
const flowWork = computed(() => flowItem.value?.id ?? '')
function todoDocContext(todo: Todo): { projectKey: string; base?: string; work?: string } | undefined {
  const projectKey = todo.project || plan.value?.project
  const base = normalizeDocBase(todo.cwd)
  if (!projectKey) return undefined
  return flowWork.value ? { projectKey, base, work: flowWork.value } : { projectKey, base }
}

// 计划级文本（计划描述、交接说明）里的 docs/... 路径：项目根常常是个工作空间，描述写的是
// 仓库内路径，所以 base 依次取描述里的「仓库 <目录>」、待办一致的 cwd、项目根（见 utils/docPath.ts）。
function planDocContext(): { projectKey: string; base?: string; work?: string } | undefined {
  const projectKey = plan.value?.project
  if (!projectKey) return undefined
  const base = planDocBase(plan.value?.description, plan.value?.todos)
  return flowWork.value ? { projectKey, base, work: flowWork.value } : { projectKey, base }
}


// plan 的写操作（改状态 / leader / 挂起 · 继续 · 启动 / 交接说明）在服务端都是
// PATCH /v1/plans/{id}、POST /v1/plans/{id}/{run,pause,resume}、PUT /v1/plans/{id}/handoff 上的
// InHandler(permDeny, plan.manage.others)：自己的 plan 不要权限，别人的 plan 要
// plan.manage.others（gofer-bp9c，判定见 utils/pageGate.ts）。run / resume 在真的派发
// 待办时另要 job.submit，那是服务端按这次请求会不会起 job 决定的，界面不预判。
const { whoami } = useWhoami()
function planWriteBlock(): string {
  return pageWriteBlock(whoami.value, { perms: ['plan.manage.others'], ownerId: plan.value?.owner })
}

const plan = ref<PlanDetail | null>(null)
const error = ref('')
const JOBS_PAGE_SIZE = 50
const jobsPage = ref(readPageQuery(route.query, 'jobsPage'))
const jobsPageCount = computed(() => pageCountOf(plan.value?.jobs.length ?? 0, JOBS_PAGE_SIZE))
const currentJobsPage = computed(() => clampPage(jobsPage.value, jobsPageCount.value))
const pagedJobs = computed(() => {
  const start = (currentJobsPage.value - 1) * JOBS_PAGE_SIZE
  return (plan.value?.jobs ?? []).slice(start, start + JOBS_PAGE_SIZE)
})

function writeJobsPageQuery(page: number): void {
  void router.replace({ query: pageQueryUpdate(route.query, page, 'jobsPage') })
}

function gotoJobsPage(page: number): void {
  jobsPage.value = clampPage(page, jobsPageCount.value)
  writeJobsPageQuery(jobsPage.value)
}
const handoffLatest = ref<import('../api/types').PlanHandoff | null>(null)
const handoffVersions = ref<import('../api/types').PlanHandoff[]>([])
const handoffSelectedVersion = ref(0)
const handoffDraft = ref('')
const handoffEditMode = ref<'edit' | 'new' | null>(null)
const handoffPreview = ref(false)
const handoffSaving = ref(false)
const handoffError = ref('')

const handoffSelected = computed(() =>
  handoffVersions.value.find((item) => item.version === handoffSelectedVersion.value) ?? null,
)
const handoffIsHistorical = computed(() =>
  isHistoricalVersion(handoffSelectedVersion.value, handoffLatest.value?.version ?? 0),
)
const handoffEditing = computed(() => handoffEditMode.value !== null)

// 操作态
const newTodoTitle = ref('')
const newTodoJob = ref('')
const newTodoReadDirs = ref('')
const addingTodo = ref(false)
// gofer-rnp3「接着上一项的会话做」：新增表单的开关 + 选中的前序项 + 表单内错误（400 的原因
// 只在表单里显示，不挤到页面顶部的通用错误行）。关掉开关再打开不丢已选的前序项。
const newTodoContinue = ref(false)
const newTodoContinueFrom = ref('')
const newTodoContinueError = ref('')
const newTodoContinueCandidates = computed(() =>
  continueCandidates(plan.value?.todos ?? [], ''),
)
const attachJobId = ref('')
const attaching = ref(false)
const opError = ref('')
const updating = ref(false)
const statusError = ref('')
const tagsDraft = ref('')
const tagsSaving = ref(false)

// leader 开关（LEAD-02 C2）：leaderSaving 期间禁点；warnings 是 PATCH 随响应带回来的提醒
// （详情端点没有这个字段，故单独存着，点掉即清）；leaderError 是开关写入失败的原因。
const leaderSaving = ref(false)
const leaderWarnings = ref<string[]>([])
const leaderError = ref('')
// gofer-3db4：plan 级结束通知开关；notifyWarn 是 PATCH 带回的提醒（如没绑监督会话），点掉即清。
const notifySaving = ref(false)
const notifyWarnings = ref<string[]>([])
const notifyError = ref('')
const completeOnSaving = ref(false)
const completeOnError = ref('')

// plan 作用域事件流（LEAD-02 C2）：默认折叠，展开才拉第一页；「加载更多」用当前最小 seq 作
// before 往前翻。plan 整刷（含轮询）时若面板是展开的，顺带重取第一页——不另起轮询。
const EVENT_PAGE = 50
const eventsOpen = ref(false)
const planEvents = ref<JobEvent[]>([])
const eventsLoading = ref(false)
const eventsError = ref('')
const eventsHasMore = ref(false)


// 决策通道（T4）：decision → Interaction 投影（复用 InteractionCard）。
// OPEN→pending（options 非空→choice、空→question 自由文本）、ANSWERED→answered、EXPIRED→expired。
const submittingDecisions = ref<Set<string>>(new Set())

function toDecisionInteraction(d: Decision): Interaction {
  const options = (d.options ?? []).map((o) => ({ value: o }))
  if (d.state === 'ANSWERED') {
    return {
      id: d.id,
      job_id: '',
      type: options.length > 0 ? 'choice' : 'question',
      prompt: d.question,
      status: 'answered',
      answer: d.answer,
      created_at: d.asked_at,
      answered_at: d.answered_at,
      answered_by: d.answered_by,
    }
  }
  if (d.state === 'EXPIRED') {
    return {
      id: d.id,
      job_id: '',
      type: options.length > 0 ? 'choice' : 'question',
      prompt: d.question,
      status: 'expired',
      created_at: d.asked_at,
    }
  }
  return {
    id: d.id,
    job_id: '',
    type: options.length > 0 ? 'choice' : 'question',
    prompt: d.question,
    options: options.length > 0 ? options : undefined,
    status: 'pending',
    created_at: d.asked_at,
    repeat_count: d.repeat_count,
  }
}

async function onAnswerDecision(d: Decision, value: string): Promise<void> {
  if (submittingDecisions.value.has(d.id)) return
  submittingDecisions.value = new Set(submittingDecisions.value).add(d.id)
  opError.value = ''
  try {
    await answerDecision(d.id, value)
    await fetchPlan() // 整刷：卡片变只读回显，OPEN 计数/轮询门同步
  } catch (e) {
    opError.value = e instanceof Error ? e.message : String(e)
  } finally {
    const next = new Set(submittingDecisions.value)
    next.delete(d.id)
    submittingDecisions.value = next
  }
}

// plan 头部用量汇总（PLAN-02 P2）：token/成本只累加报了数字的 job，括号里是各 agent 的
// job 数（jobs 计全部挂接的 job，没报用量也算跑了）——故「—（omp 2 jobs）」= 跑过但没采
// 集到数字。没有任何 job 时返回 ""，头部整行不渲染。
const planUsageText = computed<string>(() => {
  const u = plan.value?.usage
  // 只有主会话用量（没挂 job）的 plan 也要显示合计（之前 jobs===0 时整行不渲染）。
  if (!u || (u.jobs === 0 && !u.session)) {
    return ''
  }
  // 绑定了主 Agent 会话且有归属用量时，操作条只给合计，明细看下方「用量」块。
  if (u.session && u.overall) {
    const est = u.overall.estimated_cost_usd ?? 0
    const cost =
      u.overall.cost_usd > 0
        ? ` / $${u.overall.cost_usd.toFixed(4)}${est > 0 ? t('plans.detail.usageEstimated', { cost: est.toFixed(4) }) : ''}`
        : ''
    return t('plans.detail.usageTotal', { tokens: formatTokens(u.overall.total_tokens), cost })
  }
  const parts: string[] = []
  if (u.total_tokens > 0) {
    parts.push(`${formatTokens(u.total_tokens)} tokens`)
  }
  if (u.cost_usd > 0) {
    parts.push(`$${u.cost_usd.toFixed(4)}`)
  }
  // 多 agent 时按 job 数降序（谁在干活一眼可见），同数按 key 稳定排序。
  const byAgent = Object.entries(u.by_agent ?? {})
    .sort((a, b) => b[1].jobs - a[1].jobs || a[0].localeCompare(b[0]))
    .map(([agent, a]) => `${agent} ${a.jobs} jobs`)
  const head = parts.length > 0 ? parts.join(' / ') : '—'
  return byAgent.length > 0 ? `${head}（${byAgent.join('、')}）` : head
})

// 「用量」块：jobs 与主 Agent 会话（主 / 子 agent、按模型）分开列，再给合计。
const usageRows = computed(() => planUsageRows(plan.value?.usage))
// 链状态一句话（自动推进中 / 已挂起 / 阻塞于 …），放在链控件上方。
const chainState = computed(() => planChainState(plan.value, blockedTitle.value))
// 主 Agent 会话卡片由 PlanSupervisor 负责加载会话详情与编辑状态。

const todoSummary = computed(() => {
  const todos = plan.value?.todos ?? []
  const doing = todos.filter((t) => t.status === 'doing').length
  const skipped = todos.filter((t) => t.status === 'skipped').length
  // 完成 / 总数与服务端一致（gofer-j4j1）：跳过算完成，受阻 / 失败不算；口径只有
  // utils/planProgress 一处，别在这里自己数。
  const { done, total } = planProgress({ todos })
  const base = skipped
    ? t('plans.detail.todosSummarySkipped', { done, total, skipped })
    : t('plans.detail.todosSummary', { done, total })
  return doing > 0 ? `${base}${t('plans.detail.todosDoing', { n: doing })}` : base
})

// 生命周期状态推进（Part C §C2）：下拉即改，doing/done 时间戳由服务端自动打。
// PLAN-02 P2：ready 是「可派发」——条目此时有 assignee 且无活跃 job，服务端立刻起 job
// （与行内「派发」按钮同一条路，故两者都在这里列全）。
const TODO_STATUSES: TodoStatus[] = ['pending', 'ready', 'doing', 'done', 'skipped']

async function onTodoStatus(t: Todo, status: TodoStatus): Promise<void> {
  if (status === t.status) return
  opError.value = ''
  try {
    const updated = await updateTodoStatus(t.todo_id, status)
    // ready 可能当场派发出 job（PLAN-02 P2）：job 链接与 jobs 列表只有整刷才拿得到；
    // 其余状态就地回填即可。
    if (status === 'ready') {
      await fetchPlan()
      return
    }
    if (plan.value) {
      plan.value.todos = plan.value.todos.map((x) =>
        x.todo_id === updated.todo_id ? updated : x,
      )
    }
  } catch (e) {
    opError.value = e instanceof Error ? e.message : String(e)
  }
}

// 耗时展示：done/skipped 用 started→done 区间；doing 用 started→now。
function todoDuration(t: Todo): string {
  const start = t.started_at ?? 0
  if (!start) return ''
  const end = t.done_at && t.done_at > 0 ? t.done_at : Math.floor(Date.now() / 1000)
  const s = Math.max(0, end - start)
  if (s < 60) return `${s}s`
  if (s < 3600) return `${Math.floor(s / 60)}m${String(s % 60).padStart(2, '0')}s`
  return `${Math.floor(s / 3600)}h${String(Math.floor((s % 3600) / 60)).padStart(2, '0')}m`
}

// —— PLAN-02 P2：todo 派发 + 派发字段编辑 ——

// agents 是「给没 assignee 的条目选 agent」的候选（GET /v1/agents）。页面本没有 agent
// 列表，故按需加载一次；拉不到就退回手填 key（能填的输入框 > 一个空下拉）。
const agents = ref<AgentInfo[]>([])
let agentsLoaded = false
async function loadAgents(): Promise<void> {
  if (agentsLoaded) return
  agentsLoaded = true
  try {
    agents.value = (await getAgentsCached()).agents ?? []
  } catch {
    agents.value = []
  }
}

// dispatching=正在 PATCH 的 todo id；dispatchFor=正在问 agent 的 todo id。
const dispatching = ref('')
const dispatchFor = ref('')
const dispatchAgent = ref('')

// todoLiveJob：该待办最近一次 job 还在跑（非终态）——行内链接据此高亮，回答「派发出去了吗」。
const LIVE_JOB_STATUSES = new Set([
  'queued', 'running', 'pending_interaction', 'recovering', 'waiting_dir', 'needs_review', 'awaiting_approval',
])
function todoLiveJob(t: Todo): boolean {
  const latest = t.jobs && t.jobs.length > 0 ? t.jobs[0] : undefined
  return latest ? LIVE_JOB_STATUSES.has(latest.status) : false
}

function onDispatch(t: Todo): void {
  if (dispatching.value) return
  if (!t.assignee) {
    // 没人认领的条目：先问 agent，再和 ready 一起发。
    dispatchFor.value = dispatchFor.value === t.todo_id ? '' : t.todo_id
    dispatchAgent.value = ''
    if (dispatchFor.value) void loadAgents()
    return
  }
  void dispatchTodo(t, '')
}

function onConfirmDispatch(t: Todo): void {
  const agent = dispatchAgent.value.trim()
  if (!agent) return
  void dispatchTodo(t, agent)
}

// dispatchTodo 走 PATCH /v1/todos/{id}（PLAN-02 P2）：status=ready（+ assignee）就是派发。
// 服务端在这次写入里起 job（条目转 doing 并拿到 job_id），故随后整刷详情——job 链接与
// counts 都从服务端取，不在前端拼。
async function dispatchTodo(t: Todo, agent: string): Promise<void> {
  if (dispatching.value) return
  dispatching.value = t.todo_id
  opError.value = ''
  try {
    const patch: TodoPatch = { status: 'ready' }
    if (agent) patch.assignee = agent
    await patchTodo(t.todo_id, patch)
    dispatchFor.value = ''
    await fetchPlan()
  } catch (e) {
    opError.value = e instanceof Error ? e.message : String(e)
  } finally {
    dispatching.value = ''
  }
}

// 打回（设计 2026-12-04-handoff-reliability §R1）：弹框填理由与可选的接替项标题（每行一个，
// 空白行忽略；全不填 = 复制一份）。服务端的拒绝（409 后继已开始、原项不是 done/doing 等）
// 直接显示在弹框里，弹框不关，便于改完重试。
const rejectFor = ref('')
const rejecting = ref(false)
const rejectNote = ref('')
const rejectReplaces = ref('')
const rejectError = ref('')

function openReject(t: Todo): void {
  rejectFor.value = t.todo_id
  rejectNote.value = ''
  rejectReplaces.value = ''
  rejectError.value = ''
}

function closeReject(): void {
  if (rejecting.value) return
  rejectFor.value = ''
}

async function confirmReject(): Promise<void> {
  if (rejecting.value || !rejectFor.value) return
  const note = rejectNote.value.trim()
  if (!note) return
  const replaces: TodoSpec[] = rejectReplaces.value
    .split('\n')
    .map((line) => line.trim())
    .filter((line) => line.length > 0)
    .map((title) => ({ title }))
  rejecting.value = true
  rejectError.value = ''
  try {
    await rejectTodo(rejectFor.value, note, replaces)
    rejectFor.value = ''
    await fetchPlan()
  } catch (e) {
    rejectError.value = e instanceof Error ? e.message : String(e)
  } finally {
    rejecting.value = false
  }
}

// 打回改派（§R1）：本 plan 里接替这一项的那些条目（它们的 revises 指向它）。
function reusedBy(t: Todo): Todo[] {
  return (plan.value?.todos ?? []).filter((x) => x.revises === t.todo_id)
}

// 派发字段编辑面板（PLAN-02 P2）：一次 PATCH 描述「这个条目派发时用什么」。
// 空串是【显式清空】（assignee 解除指派、cwd 回默认），而 verify/timeout 留空 = 不改
// —— 与后端 nil=保持、空值=清空同一约定（见 TodoPatch）。
interface TodoEditForm {
  assignee: string
  project: string
  template: string
  verify: string
  review: boolean
  runner: string
  cwd: string
  timeoutSec: string
  // 只读参考目录，每行一个。
  readDirs: string
  // 接续（gofer-rnp3）：continueOn=开关，continueFrom=选中的前序项（关掉时保留选中值）。
  continueOn: boolean
  continueFrom: string
}

const editFor = ref('')
const savingEdit = ref(false)
const editForm = ref<TodoEditForm>(emptyEditForm())
// 接续写入被拒时（400 invalid continue_from）的原因，显示在面板里。
const editContinueError = ref('')

function emptyEditForm(): TodoEditForm {
  return {
    assignee: '', project: '', template: '', verify: '',
    review: false, runner: '', cwd: '', timeoutSec: '', readDirs: '',
    continueOn: false, continueFrom: '',
  }
}

function toggleTodoEdit(t: Todo): void {
  if (editFor.value === t.todo_id) {
    editFor.value = ''
    return
  }
  editFor.value = t.todo_id
  editContinueError.value = ''
  editForm.value = {
    assignee: t.assignee ?? '',
    project: t.project ?? '',
    template: t.template ?? '',
    // verify 是 argv，编辑时按空格拼成一行（与 CLI --verify 的输入方式一致）。
    verify: (t.verify ?? []).join(' '),
    review: t.review === true,
    runner: t.runner ?? '',
    cwd: t.cwd ?? '',
    timeoutSec: t.timeout_sec ? String(t.timeout_sec) : '',
    readDirs: (t.read_dirs ?? []).join('\n'),
    continueOn: !!t.continue_from,
    continueFrom: t.continue_from || defaultContinueFrom(plan.value?.todos ?? [], t.todo_id),
  }
}

// editContinueCandidates：可以改选的前序项（同 plan 的其它条目，看板/列表同一份数据）。
function editContinueCandidates(t: Todo): Todo[] {
  return continueCandidates(plan.value?.todos ?? [], t.todo_id)
}

async function saveTodoEdit(t: Todo): Promise<void> {
  if (savingEdit.value) return
  const f = editForm.value
  const patch: TodoPatch = {
    // 这几个字符串总是发：空串即「清空」，不发就再也改不回去。
    assignee: f.assignee.trim(),
    project: f.project.trim(),
    template: f.template.trim(),
    runner: f.runner.trim(),
    cwd: f.cwd.trim(),
    review: f.review,
    // 接续开关同样是「总是发」：'' = 清除（服务端顺势释放旧的前序占用）。
    continue_from: continueFromValue(f.continueOn, f.continueFrom),
  }
  // verify 一行命令 → argv（空格分词）；留空 = 不改（去掉验收步骤走 CLI/MCP 的 verify:[]）。
  const verify = f.verify.trim().split(/\s+/).filter(Boolean)
  if (verify.length > 0) {
    patch.verify = verify
  }
  const sec = Number(f.timeoutSec.trim())
  if (f.timeoutSec.trim() !== '' && Number.isFinite(sec) && sec > 0) {
    patch.timeout_sec = sec
  }
  // 只读参考目录：有值就发；原来有、现在清空时发 []（显式清除）；两边都空 = 不发。
  const readDirs = f.readDirs.split('\n').map((l) => l.trim()).filter(Boolean)
  if (readDirs.length > 0 || (t.read_dirs?.length ?? 0) > 0) {
    patch.read_dirs = readDirs
  }
  savingEdit.value = true
  opError.value = ''
  editContinueError.value = ''
  try {
    await patchTodo(t.todo_id, patch)
    editFor.value = ''
    await fetchPlan() // 整刷：assignee 徽标 / dispatch_error 都可能因这次写入变
  } catch (e) {
    const contErr = continueApiErrorText(e)
    if (contErr) editContinueError.value = contErr
    else opError.value = e instanceof Error ? e.message : String(e)
  } finally {
    savingEdit.value = false
  }
}

// contLines：一条 todo 的接续文案行（接续自 / 未接续 / 已被接续），空 = 不渲染。
function contLines(t: Todo): ContinuationLine[] {
  return continuationLines(t, plan.value?.todos ?? [])
}

// 新增表单的接续开关：打开时若还没选前序项，默认选「上一项」（新增追加在末尾，故取列表
// 最后一项）。plan 里没有别的条目时开关是禁用的（没有可接续的对象）。
function onToggleNewTodoContinue(on: boolean): void {
  newTodoContinue.value = on
  newTodoContinueError.value = ''
  if (on && !newTodoContinueFrom.value) {
    newTodoContinueFrom.value = defaultContinueFrom(plan.value?.todos ?? [], '')
  }
}

// —— WEB-10 看板 ——

// 视图选择（默认看板）：列表/看板同一份数据，只换渲染方式。判定顺序（issue gofer-5inz）：
// URL 的 ?view= 优先（可分享、可前进后退）→ 本浏览器上次的选择（按 plan 记，另有一份全局
// 「最近一次」）→ 看板；切换时写回浏览器，刷新 / 下次打开沿用。默认值不写进 URL——
// 与页签同一套 queryWithTab 契约。判定本身是纯函数（utils/planView.ts），这里只做接线。
const VIEW_ITEMS: TabItem[] = [
  { value: 'board', label: '' },
  { value: 'list', label: '' },
]
const view = ref<PlanView>(resolvePlanView(route.query.view, props.id))
// 路由回退 / 深链 / 换 plan：按「URL → 记忆 → 默认」重新判定（记忆每次都现读）。
watch(
  () => [route.query.view, props.id] as const,
  () => {
    view.value = resolvePlanView(route.query.view, props.id)
  },
)
function setView(next: PlanView): void {
  if (next === view.value) return
  view.value = next
  rememberPlanView(props.id, next) // 刷新 / 再打开沿用（issue gofer-5inz）
  void router.replace({ path: route.path, query: queryWithTab(route.query, next, VIEW_ITEMS, 'view', PLAN_VIEW_DEFAULT) })
  if (next === 'board') void loadAgents() // 看板拖到 ready 时要用 agent 列表
}

// 清单进度（done + skipped / total）：与页头、计划总览同一个口径（utils/planProgress）。
const boardPct = computed(() => planProgress({ todos: plan.value?.todos }))

// 操作条的「清单进度」用同一个 ProgressBar（条 + 右侧分数同一行，gofer-hez1）：
// 只分完成 / 未完成两段（清单只看 todo 的 done+skipped），total 与 percent 来自 boardPct。
const boardModel = computed<ProgressModel>(() => {
  const { done, total } = boardPct.value
  return {
    parts: [
      { family: 'done', count: done },
      { family: 'todo', count: Math.max(0, total - done) },
    ],
    total,
    done,
    percent: percentOf(done, total),
  }
})

// 拖拽/写入进行中：暂停轮询写回（重渲染会打断拖拽，也会把乐观更新打回旧值）。
const boardDragging = ref(false)
const moving = ref<Set<string>>(new Set())
const boardBusy = computed(() => boardDragging.value || moving.value.size > 0)

function setMoving(id: string, on: boolean): void {
  const next = new Set(moving.value)
  if (on) next.add(id)
  else next.delete(id)
  moving.value = next
}

// 乐观更新：先就地改本地条目，PATCH 失败再把整条旧对象换回去（回滚 + toast）。
function patchTodoLocal(todoId: string, patch: Partial<Todo>): Todo | null {
  const prev = plan.value?.todos.find((x) => x.todo_id === todoId) ?? null
  if (plan.value && prev) {
    plan.value.todos = plan.value.todos.map((x) =>
      x.todo_id === todoId ? { ...x, ...patch } : x,
    )
  }
  return prev
}

const MOVE_TOAST = (status: TodoStatus): string => t(`plans.detail.toast.moved.${status}`)

// 看板落点：PATCH /v1/todos/{id}，status 就是落点；ready + assignee 由服务端当场起 job。
async function onBoardMove(payload: {
  todo: Todo
  status: TodoStatus
  assignee?: string
}): Promise<void> {
  const t = payload.todo
  if (moving.value.has(t.todo_id)) {
    return
  }
  const prev = patchTodoLocal(t.todo_id, {
    status: payload.status,
    ...(payload.assignee ? { assignee: payload.assignee } : {}),
  })
  setMoving(t.todo_id, true)
  opError.value = ''
  const patch: TodoPatch = { status: payload.status }
  if (payload.assignee) {
    patch.assignee = payload.assignee
  }
  try {
    await patchTodo(t.todo_id, patch)
    setMoving(t.todo_id, false)
    await fetchPlan() // 服务端真相：ready 可能当场起 job（条目转 doing 并挂上 job_id）
    const head = payload.assignee
      ? `${MOVE_TOAST(payload.status)}（${payload.assignee}）`
      : MOVE_TOAST(payload.status)
    setToast(`${head}：${t.title}`)
  } catch (e) {
    if (plan.value && prev) {
      plan.value.todos = plan.value.todos.map((x) => (x.todo_id === prev.todo_id ? prev : x))
    }
    setMoving(t.todo_id, false)
    setToast(tr('plans.detail.toast.rollback', { err: e instanceof Error ? e.message : String(e) }))
  }
}

function onBoardDrag(active: boolean): void {
  boardDragging.value = active
}

// 待办详情抽屉（issue gofer-5inz）：看板卡片（PlanBoard 的 open 事件）与列表行标题都能
// 点开；数据就是 plan 详情这一份，抽屉里的写操作复用列表行那两条路（onTodoStatus /
// dispatchTodo），不另起一套 PATCH。关闭 = 清空选中的 todo id。
const todoOpenId = ref('')
const todoOpen = computed<Todo | null>(
  () => plan.value?.todos.find((x) => x.todo_id === todoOpenId.value) ?? null,
)
const todoDrawerOpen = computed({
  get: () => todoOpen.value !== null,
  set: (v: boolean) => {
    if (!v) {
      todoOpenId.value = ''
      // 深链 `?todo=` 也一并清掉：关掉抽屉后刷新 / 回退不该再把它打开。
      if (route.query.todo) {
        const query = { ...route.query }
        delete query.todo
        void router.replace({ path: route.path, query })
      }
    }
  },
})
function openTodo(todo: Todo): void {
  todoOpenId.value = todo.todo_id
}
// 推进记录页签的动作明细里只有 todo 标识：在本页这份 plan 里找得到就开同一条抽屉，
// 找不到（条目已被删）什么都不做，不弹一个空抽屉。
function openTodoById(todoId: string): void {
  const todo = plan.value?.todos.find((x) => x.todo_id === todoId)
  if (todo) {
    openTodo(todo)
  }
}
// 没人认领的条目在抽屉里先选 agent（与看板拖到 ready 同一套：agent 随 status=ready 一起发）。
function onTodoDrawerDispatch(todo: Todo, agent: string): void {
  void dispatchTodo(todo, agent)
}

// plan 链操作（PLAN-03）：run=启动链（先解除 pause/block，把依赖已满足、已指派的 pending
// 条目置 ready 并派发）、pause=挂起自动推进（已在跑的 job 不取消）、resume=解除 pause/block
// 并继续推进。三者都返回 plan 头部快照，故就地合并再整刷一次拿条目/job。
const acting = ref('')
const confirmRun = ref(false)
async function onPlanAction(kind: 'run' | 'pause' | 'resume'): Promise<void> {
  if (acting.value) {
    return
  }
  acting.value = kind
  confirmRun.value = false
  opError.value = ''
  try {
    const fn = kind === 'run' ? planRun : kind === 'pause' ? planPause : planResume
    const head = await fn(props.id)
    // paused/blocked_todo 是 omitempty：服务端在 false/空 时根本不发这个键，直接 spread
    // 会留着旧值（解除挂起后横幅还在），故显式补默认。
    plan.value = {
      ...plan.value!,
      ...head,
      paused: head.paused ?? false,
      blocked_todo: head.blocked_todo ?? '',
    }
    await fetchPlan()
    setToast(t(`plans.detail.toast.chain${kind === 'run' ? 'Run' : kind === 'pause' ? 'Pause' : 'Resume'}`))
  } catch (e) {
    opError.value = e instanceof Error ? e.message : String(e)
  } finally {
    acting.value = ''
  }
}

// 观察期（PlanWatch）：设置 / 修改 / 结束观察后整刷一次详情，并用同一套浮层提示结果。
function onWatchChanged(toastKey: string): void {
  void fetchPlan()
  setToast(t(toastKey))
}

// blocked 横幅的两个出口（PLAN-03）：重派 = 该条目回 ready、跳过 = 该条目 skipped——服务端
// 在这两种写入里都会解除 block 并继续推进链（httpapi 的 PlanTodoChanged）。
async function onReleaseBlocked(status: 'ready' | 'skipped'): Promise<void> {
  const id = plan.value?.blocked_todo
  if (!id || acting.value) {
    return
  }
  acting.value = `blocked:${status}`
  opError.value = ''
  try {
    await patchTodo(id, { status })
    await fetchPlan()
    setToast(t(status === 'ready' ? 'plans.detail.toast.blockedRedispatch' : 'plans.detail.toast.blockedSkip'))
  } catch (e) {
    opError.value = e instanceof Error ? e.message : String(e)
  } finally {
    acting.value = ''
  }
}

const blockedTitle = computed(() => {
  const id = plan.value?.blocked_todo
  if (!id) {
    return ''
  }
  return plan.value?.todos.find((t) => t.todo_id === id)?.title ?? id
})

// 操作结果浮层（同 ReviewQueue 的口径）：点一下关掉，8s 自动消失。
const toast = ref('')
let toastTimer: number | null = null
function setToast(text: string): void {
  toast.value = text
  if (toastTimer != null) {
    window.clearTimeout(toastTimer)
  }
  toastTimer = window.setTimeout(() => {
    toast.value = ''
    toastTimer = null
  }, 8000)
}

const canFinish = computed(() => {
  const c = plan.value?.counts
  // 「可以收尾」= 没有 queued/running 的 job，且待办为空或全部 done/skipped。仅作提示，不自动改状态（C2）。
  const todos = plan.value?.todos ?? []
  const todosDone = todos.length === 0 || todos.every((t) => t.done || t.status === 'skipped')
  return !!c && c.queued === 0 && c.running === 0 && todosDone
})

async function fetchPlan(): Promise<void> {
  // 看板拖拽/写入进行中不写回：一次重渲染会把正在拖的卡片换掉，也会把乐观更新打回旧值。
  if (boardBusy.value) {
    return
  }
	try {
		plan.value = await getPlan(props.id)
		// 引用解析页经 `/plans/<id>?todo=<todo>` 进来：条目在这一次加载里才看得到。
		const wanted = typeof route.query.todo === 'string' ? route.query.todo : ''
		if (wanted) openTodoById(wanted)
		jobsPage.value = clampPage(jobsPage.value, jobsPageCount.value)
		if (jobsPage.value !== readPageQuery(route.query, 'jobsPage')) {
			writeJobsPageQuery(jobsPage.value)
		}
		tagsDraft.value = (plan.value.tags ?? []).join(', ')
		const [h, history] = await Promise.all([
			getPlanHandoff(props.id),
			listPlanHandoffHistory(props.id),
		])
		handoffLatest.value = h
		handoffVersions.value = mergeHandoffs(h, history)
		if (!handoffEditing.value) {
			handoffSelectedVersion.value = h?.version ?? 0
		}
    error.value = ''
    // 事件面板展开着就顺带重取第一页（复用同一条刷新路径，不再起第二个轮询）。
    if (eventsOpen.value) void loadEvents(true)
  } catch (e) {
    error.value = e instanceof Error ? e.message : String(e)
  }
}

async function saveTags(): Promise<void> {
  if (!plan.value || tagsSaving.value) return
  tagsSaving.value = true
  try {
    const tags = tagsDraft.value.split(',').map((tag) => tag.trim()).filter(Boolean)
    plan.value = { ...plan.value, ...(await updatePlan(props.id, plan.value.status, undefined, tags)) }
    statusError.value = ''
  } catch (e) {
    statusError.value = e instanceof Error ? e.message : String(e)
  } finally {
    tagsSaving.value = false
  }
}

async function saveHandoff(): Promise<void> {
	if (handoffSaving.value) return
	handoffSaving.value = true; handoffError.value = ''
	try {
		const h = await setPlanHandoff(props.id, handoffDraft.value, handoffLatest.value?.version ?? 0)
		handoffLatest.value = h
		handoffEditMode.value = null
		handoffPreview.value = false
		handoffSelectedVersion.value = h.version
		handoffVersions.value = mergeHandoffs(h, handoffVersions.value)
	} catch {
		handoffError.value = t('plans.detail.handoffConflict')
		const h = await getPlanHandoff(props.id)
		const history = await listPlanHandoffHistory(props.id)
		handoffLatest.value = h
		handoffVersions.value = mergeHandoffs(h, history)
		handoffSelectedVersion.value = h?.version ?? 0
	} finally { handoffSaving.value = false }
}

function startHandoffEdit(): void {
	if (!handoffLatest.value || handoffIsHistorical.value) return
	handoffDraft.value = handoffEditorDraft('edit', handoffLatest.value)
	handoffEditMode.value = 'edit'
	handoffPreview.value = false
}

function startHandoffNew(): void {
	handoffDraft.value = handoffEditorDraft('new', handoffLatest.value)
	handoffEditMode.value = 'new'
	handoffPreview.value = false
}

function cancelHandoffEdit(): void {
	handoffEditMode.value = null
	handoffPreview.value = false
	handoffDraft.value = ''
}

function returnToLatestHandoff(): void {
	handoffSelectedVersion.value = handoffLatest.value?.version ?? 0
}

async function onToggleTodo(t: Todo): Promise<void> {
  opError.value = ''
  try {
    const updated = await updateTodo(t.todo_id, !t.done)
    // 就地回填（避免整刷）
    if (plan.value) {
      plan.value.todos = plan.value.todos.map((x) =>
        x.todo_id === updated.todo_id ? updated : x,
      )
    }
  } catch (e) {
    opError.value = e instanceof Error ? e.message : String(e)
  }
}

async function onAddTodo(): Promise<void> {
  if (!newTodoTitle.value.trim() || addingTodo.value) return
  addingTodo.value = true
  opError.value = ''
  newTodoContinueError.value = ''
  try {
    // 开关关闭时不发 continue_from（键缺省 = 不接续）。
    const cont = continueFromValue(newTodoContinue.value, newTodoContinueFrom.value)
    await addTodo(
      props.id,
      newTodoTitle.value.trim(),
      newTodoJob.value.trim() || undefined,
      undefined,
      cont || undefined,
      newTodoReadDirs.value.split('\n').map((l) => l.trim()).filter(Boolean),
    )
    newTodoTitle.value = ''
    newTodoReadDirs.value = ''
    newTodoJob.value = ''
    newTodoContinue.value = false
    newTodoContinueFrom.value = ''
    await fetchPlan() // 重取拿到新 todo（也刷新 counts/updated_at）
  } catch (e) {
    const contErr = continueApiErrorText(e)
    if (contErr) newTodoContinueError.value = contErr
    else opError.value = e instanceof Error ? e.message : String(e)
  } finally {
    addingTodo.value = false
  }
}

async function onAttach(): Promise<void> {
  if (!attachJobId.value.trim() || attaching.value) return
  attaching.value = true
  opError.value = ''
  try {
    await attachJob(props.id, attachJobId.value.trim())
    attachJobId.value = ''
    await fetchPlan() // 重取拿到新挂 job + counts
  } catch (e) {
    opError.value = e instanceof Error ? e.message : String(e)
  } finally {
    attaching.value = false
  }
}

async function setStatus(next: PlanStatus): Promise<void> {
  if (updating.value) return
  updating.value = true
  try {
    plan.value = { ...plan.value!, ...(await updatePlan(props.id, next)) }
    statusError.value = ''
  } catch (e) {
    statusError.value = e instanceof Error ? e.message : String(e)
  } finally {
    updating.value = false
  }
}

// leader 开关（LEAD-02 C2）：切换本 plan 自己的 leader 回合开关。PATCH 只发 leader，返回头部
// 快照 + 可能的 warnings（例如"还有 2 个在跑的 job，它们结束时才会唤醒 leader"）；leader_round
// 只在详情里发，故写完再整刷一次详情（走的就是轮询那条 fetchPlan，不另起轮询）。
async function onToggleLeader(ev: Event): Promise<void> {
  const input = ev.target as HTMLInputElement
  if (leaderSaving.value || !plan.value) return
  leaderSaving.value = true
  leaderError.value = ''
  const next: 'on' | 'off' = plan.value.leader === 'on' ? 'off' : 'on'
  try {
    const updated = await setPlanLeader(props.id, next)
    plan.value = { ...plan.value, ...updated }
    leaderWarnings.value = updated.warnings ?? []
    await fetchPlan()
  } catch (err) {
    leaderError.value = err instanceof Error ? err.message : String(err)
    // 写入失败：浏览器已经把勾拨过去了，这里拨回 plan 上的真值（:checked 只按 vnode 变化
    // 打补丁，状态没变就不会自己纠回来）。
    input.checked = plan.value?.leader === 'on'
  } finally {
    leaderSaving.value = false
  }
}

// 结束通知开关（gofer-3db4）：只发 notify，返回头部快照 + 可能的 warnings。
async function onToggleNotify(ev: Event): Promise<void> {
  const input = ev.target as HTMLInputElement
  if (notifySaving.value || !plan.value) return
  notifySaving.value = true
  notifyError.value = ''
  const next: 'on' | 'off' = plan.value.notify === 'on' ? 'off' : 'on'
  try {
    const updated = await setPlanNotify(props.id, next)
    plan.value = { ...plan.value, ...updated }
    notifyWarnings.value = updated.warnings ?? []
  } catch (err) {
    notifyError.value = err instanceof Error ? err.message : String(err)
    input.checked = plan.value?.notify === 'on'
  } finally {
    notifySaving.value = false
  }
}

// 完成时机（gofer-94yq）：照 notify 的 PATCH 交互做，旧服务端缺字段按 job 展示。
async function onCompleteOnChange(ev: Event): Promise<void> {
  const input = ev.target as HTMLSelectElement
  if (completeOnSaving.value || !plan.value) return
  const next = input.value === 'merge' ? 'merge' : 'job'
  completeOnSaving.value = true
  completeOnError.value = ''
  try {
    const updated = await setPlanCompleteOn(props.id, next)
    plan.value = { ...plan.value, ...updated }
  } catch (err) {
    completeOnError.value = err instanceof Error ? err.message : String(err)
    input.value = plan.value.complete_on ?? 'job'
  } finally {
    completeOnSaving.value = false
  }
}

// loadEvents(true) 拉第一页（最新在前）；false 用当前最小 seq 作 before 续一页。
// 满页 = 可能还有更老的，不满页 = 到底了（服务端没有总数可问）。
async function loadEvents(reset: boolean): Promise<void> {
  if (eventsLoading.value) return
  const before = reset ? undefined : planEvents.value[planEvents.value.length - 1]?.seq
  if (!reset && before == null) return
  eventsLoading.value = true
  eventsError.value = ''
  try {
    const page = await listPlanEvents(props.id, { limit: EVENT_PAGE, before })
    planEvents.value = reset ? page : [...planEvents.value, ...page]
    eventsHasMore.value = page.length === EVENT_PAGE
  } catch (e) {
    eventsError.value = e instanceof Error ? e.message : String(e)
  } finally {
    eventsLoading.value = false
  }
}

function loadMoreEvents(): void {
  void loadEvents(false)
}

// 折叠面板开关：展开且还没拉过就拉第一页（plan 刷新会顺带重取，故收起再展开不重复拉）。
function onEventsToggle(e: Event): void {
  const open = (e.target as HTMLDetailsElement).open
  eventsOpen.value = open
  if (open && planEvents.value.length === 0 && !eventsLoading.value) {
    void loadEvents(true)
  }
}

function openJob(jobId: string): void {
  void router.push(`/jobs/${encodeURIComponent(jobId)}`)
}

// 「在 Board 查看该 plan 的 job」深链（复用 T7 的 ?plan= 过滤）。
function viewInBoard(): void {
  void router.push({ path: '/jobs', query: { plan: props.id } })
}

// 进度条 / 进度文字 / 副信息见 utils/planProgress：completion（待办优先、无待办回落 job）；
// 旧服务端无 completion 时回落原 job counts 显示。

function shortId(id: string): string {
  return id.length > 14 ? id.slice(-14) : id
}

// todoJobRef 是该待办最近一次 job 的 id（SUP-01 C）：挂接列表（服务端新→旧）的第一条
// 优先，手工绑定的 job_id 兜底——纯待办两者都为空。
function todoJobRef(t: Todo): string {
  const latest = t.jobs && t.jobs.length > 0 ? t.jobs[0] : undefined
  return latest ? latest.id : t.job_id || ''
}

// todoDelivery：最近一次挂接 job 有 PR 链接或交付失败时返回它（行内显示 PR 图标 /
// 「交付失败」），否则 null——没交付记录或交付正常且无 PR 的行不多占位置。
function todoDelivery(t: Todo): TodoJob | null {
  const latest = t.jobs && t.jobs.length > 0 ? t.jobs[0] : undefined
  if (!latest || (!latest.pr_url && latest.delivery_state !== 'failed')) return null
  return latest
}

// todoJobsTitle 是待办行的悬浮明细：每一次挂接 job 的 id/状态/agent/用时。
function todoJobsTitle(t: Todo): string {
  return (t.jobs ?? [])
    .map((j) => `${j.id} ${j.status} ${j.agent || '-'} ${j.duration_sec ?? 0}s`)
    .join('\n')
}

function rowDuration(j: Job): string {
  return fmtDuration(jobDurationSec(j))
}

function rowStartTime(j: Job): string {
  const sec = toUnixSec(j.started_at)
  if (sec == null) {
    return '—'
  }
  const d = new Date(sec * 1000)
  return [
    String(d.getHours()).padStart(2, '0'),
    String(d.getMinutes()).padStart(2, '0'),
    String(d.getSeconds()).padStart(2, '0'),
  ].join(':')
}

// Q3：`plans` 主题的失效通知触发重拉；WS 断开超过 15s 才由 30s 兜底轮询接手（恢复后自动停）。
const livePlan = createLiveTopic('plans', { initial: false, fetch: fetchPlan })

watch(
  () => route.query.jobsPage,
  (value) => {
    jobsPage.value = readPageQuery({ jobsPage: value }, 'jobsPage')
  },
)

// 页内跳转到另一个 `?todo=`（例如从抽屉里点父子条目）也要开对应的抽屉。
watch(
  () => route.query.todo,
  (value) => {
    if (typeof value === 'string' && value) openTodoById(value)
  },
)

watch(
  () => props.id,
  () => {
    plan.value = null
    // 换 plan：上一条 plan 的提醒与事件流都不适用了（面板收起到默认折叠）。
    leaderWarnings.value = []
    leaderError.value = ''
    notifyWarnings.value = []
    notifyError.value = ''
    eventsOpen.value = false
    planEvents.value = []
    eventsError.value = ''
    eventsHasMore.value = false
    void fetchPlan()
  },
)

onMounted(() => {
  void fetchPlan()
  livePlan.start()
  // 看板是默认视图：拖到 ready 要先选 agent，故进页面就备好候选列表（一次 GET /v1/agents）。
  if (view.value === 'board') void loadAgents()
})
onUnmounted(() => {
  livePlan.stop()
  if (toastTimer != null) window.clearTimeout(toastTimer)
})
</script>

<template>
  <div class="detail page" :class="{ 'detail--board': view === 'board' }">
    <div class="detail-head">
      <BackLink list="plans" to="/plans" :label="t('plans.detail.back')" />
      <div v-if="plan" class="head-status">
        <StatusPill :status="plan.status" />
        <div class="status-actions mono">
          <button
            v-if="plan.status === 'open'"
            class="status-action"
            type="button"
            :disabled="updating || !!planWriteBlock()"
            :title="planWriteBlock() || undefined"
            @click="setStatus('done')"
          >
            {{ t('plans.detail.markDone') }}
          </button>
          <details class="more-actions">
            <summary class="status-action">{{ t('plans.detail.more') }}</summary>
            <div class="more-actions-menu">
              <button
                v-if="plan.status === 'open' || plan.status === 'done'"
                class="status-action"
                type="button"
                :disabled="updating || !!planWriteBlock()"
                :title="planWriteBlock() || undefined"
                @click="setStatus('archived')"
              >
                {{ t('plans.detail.archive') }}
              </button>
              <button
                v-if="plan.status === 'done' || plan.status === 'archived'"
                class="status-action"
                type="button"
                :disabled="updating || !!planWriteBlock()"
                :title="planWriteBlock() || undefined"
                @click="setStatus('open')"
              >
                {{ t('plans.detail.reopen') }}
              </button>
              <button class="board-btn mono" type="button" @click="viewInBoard">
                {{ t('plans.detail.viewInJobs') }}
              </button>
            </div>
          </details>
        </div>
      </div>
    </div>

    <p v-if="error" class="error mono">{{ error }}</p>
    <p v-if="opError" class="error mono">{{ opError }}</p>
    <p v-if="statusError" class="error mono">{{ statusError }}</p>
    <p v-if="leaderError" class="error mono">{{ leaderError }}</p>

    <div v-if="plan" class="head-card">
      <h1 class="plan-title">{{ plan.title || plan.plan_id }}</h1>
      <!-- 观察期：页头一条「观察中 · 到 <日期> · <原因>」+ 设置 / 修改 / 结束观察。 -->
      <PlanWatch :plan="plan" :write-block="planWriteBlock()" @changed="onWatchChanged" />
      <!-- 所属流程（设计 2026-12-01 §2.2）：有 steps 时画只读流程条（复用工作项流程的同一套步骤名），
           只有 id / title 时给一个工作项链接。两者都跳到工作项抽屉（?id= 打开）。 -->
      <div v-if="flowItem && flowSteps.length" class="plan-flow" data-test="plan-flow">
        <span class="plan-flow-label">{{ t('plans.flow.title') }}</span>
        <button type="button" class="plan-flow-link" :title="t('plans.flow.open')" data-test="plan-flow-open" @click="openFlowWorkItem">
          {{ flowItem.title || flowItem.id }}
        </button>
        <ol class="plan-flow-steps" data-test="plan-flow-steps">
          <li
            v-for="(r, i) in flowSteps"
            :key="r.name + i"
            class="plan-flow-step"
            :class="`plan-flow-step--${r.state}`"
            :data-state="r.state"
          >
            <span class="plan-flow-mark" aria-hidden="true">{{ r.state === 'passed' ? '✓' : r.state === 'current' ? '▶' : '·' }}</span>
            <span>{{ stageStepLabel(r.name) }}</span>
            <span v-if="r.progressText" class="plan-flow-progress" data-test="plan-flow-progress">{{ r.progressText }}</span>
          </li>
        </ol>
      </div>
      <p v-else-if="flowItem" class="plan-flow plan-flow--plain" data-test="plan-flow-link">
        <RouterLink class="plan-flow-link" :to="flowLink">{{ t('plans.flow.workItem', { title: flowItem.title || flowItem.id }) }}</RouterLink>
        <span v-if="planFlowStepName(flowItem)" class="plan-flow-now">{{ planFlowStepName(flowItem) }}</span>
      </p>
      <!-- 头部进度（设计稿 §7）：大号分段进度条 + 图例，旁边是 job 运行数、失败数与最近活动。 -->
      <div v-if="progress" class="head-progress" data-test="plan-detail-progress">
        <ProgressBar
          :parts="progress.parts"
          :total="progress.total"
          :done="progress.done"
          :percent="progress.percent"
          size="md"
        />
        <p class="head-progress-meta mono">
          <span v-if="plan.counts" class="hp-run">{{ t('plans.detail.running', { n: plan.counts.running }) }}</span>
          <span v-if="plan.failed_jobs" class="hp-fail">{{ t('plans.detail.failed', { n: plan.failed_jobs }) }}</span>
          <span class="hp-activity">{{ t('plans.overview.activity') }} {{ formatRelative(plan.updated_at) }}</span>
        </p>
        <p v-if="canFinish && plan.status !== 'done'" class="finish-hint">
          {{ t('plans.detail.canFinish') }}
        </p>
      </div>
      <DocLinkText v-if="plan.description" :text="plan.description" :doc-context="planDocContext()" class="head-desc" />
      <dl class="meta mono">
        <div class="meta-row">
          <dt>{{ t('plans.detail.id') }}</dt>
          <dd>{{ plan.plan_id }}</dd>
        </div>
        <div class="meta-row">
          <dt>{{ t('plans.detail.status') }}</dt>
          <dd><StatusPill :status="plan.status" /></dd>
        </div>
        <div v-if="plan.owner" class="meta-row">
          <dt>{{ t('plans.detail.owner') }}</dt>
          <dd>{{ plan.owner }}</dd>
        </div>
        <!-- PLAN-02 P2：该 plan 的待办派发进哪个 project（待办可自带 project 覆盖）。 -->
        <div v-if="plan.project" class="meta-row">
          <dt>{{ t('plans.detail.project') }}</dt>
          <dd>{{ plan.project }}</dd>
        </div>
        <div class="meta-row meta-row--tags">
          <dt>{{ t('plans.detail.tags') }}</dt>
          <dd class="tag-editor">
            <input v-model="tagsDraft" class="op-input" :aria-label="t('plans.detail.tagsAria')" :placeholder="t('plans.detail.tagsPlaceholder')" />
            <button class="op-btn" type="button" :disabled="tagsSaving" @click="saveTags">{{ tagsSaving ? t('plans.detail.saving') : t('plans.detail.save') }}</button>
            <span v-if="plan.tags?.length" class="tag-list"><span v-for="tag in plan.tags" :key="tag" class="plan-tag mono">{{ tag }}</span></span>
          </dd>
        </div>
        <div v-if="plan.progress != null" class="meta-row">
          <dt>{{ t('plans.detail.progressField') }}</dt>
          <dd>{{ plan.progress }}</dd>
        </div>
        <div class="meta-row">
          <dt>{{ t('plans.detail.completeOn') }}</dt>
          <dd>
            <select
              class="op-input complete-on-select"
              data-test="plan-complete-on"
              :value="plan.complete_on ?? 'job'"
              :disabled="completeOnSaving || !!planWriteBlock()"
              :title="planWriteBlock() || undefined"
              @change="onCompleteOnChange"
            >
              <option value="job">{{ t('plans.detail.completeOnJob') }}</option>
              <option value="merge">{{ t('plans.detail.completeOnMerge') }}</option>
            </select>
          </dd>
        </div>
        <p v-if="completeOnError" class="error mono">{{ completeOnError }}</p>
        <div class="meta-row">
          <dt>{{ t('plans.detail.created') }}</dt>
          <dd>{{ fmtDateTime(plan.created_at) }}</dd>
        </div>
        <div class="meta-row">
          <dt>{{ t('plans.detail.updated') }}</dt>
          <dd>{{ fmtDateTime(plan.updated_at) }}</dd>
        </div>
      </dl>
    </div>

    <PlanSupervisor
      v-if="plan"
      :plan-id="props.id"
      :sid="plan.supervisor_session_id || ''"
      :project="plan.project"
      @changed="(sid: string) => { plan = { ...plan!, supervisor_session_id: sid } }"
    />

    <!-- WEB-10 头部操作条：进度（done+skipped/total）+ 用量汇总 + 链操作（PLAN-03）。 -->
    <section v-if="plan" class="ops plan-controls mono" data-test="plan-controls-card" :aria-label="t('plans.detail.chainLabel')">
      <div class="ops-summary">
        <div class="ops-progress" :title="t('plans.detail.listProgressTitle', { done: boardPct.done, total: boardPct.total })">
          <span class="ops-label">{{ t('plans.detail.listProgress') }}</span>
          <!-- 与页头同一个 ProgressBar 排版（gofer-hez1）：条 + 右侧数字同一行，不再自画一条窄条把分数挤到下面 -->
          <ProgressBar
            class="ops-bar"
            :parts="boardModel.parts"
            :total="boardModel.total"
            :done="boardModel.done"
            :percent="boardModel.percent"
            size="sm"
            :legend="false"
          />
        </div>
        <!-- PLAN-02 P2：plan 级用量汇总（挂接 job 的 token/成本 + 各 agent 的 job 数）。 -->
        <span v-if="planUsageText" class="ops-usage">{{ planUsageText }}</span>
      </div>

      <!-- 链控件：链状态一句话 + 控件同一行（leader 开关 / 启动链 / 挂起·继续·解除阻塞），
           各控件的作用说明收在行尾「?」里，点开再看（title 悬浮提示照旧）。 -->
      <div class="chain-ctl mono">
        <p class="chain-state" :class="`chain-state--${chainState.tone}`">
          <span class="chain-state-label">{{ t('plans.detail.chainState') }}</span>{{ chainState.text }}
        </p>
        <div class="ctl-row">
        <!-- LEAD-02 C2：本 plan 自己的 leader 回合开关（服务端缺省 off）。 -->
        <label class="leader-switch mono" :title="planWriteBlock() || PLAN_CONTROL_HELP.leader.help">
          <input
            type="checkbox"
            :checked="plan.leader === 'on'"
            :disabled="leaderSaving || !!planWriteBlock()"
            @change="onToggleLeader"
          />
          <span>{{ PLAN_CONTROL_HELP.leader.label }}：{{ leaderSaving ? '…' : plan.leader === 'on' ? t('plans.detail.on') : t('plans.detail.off') }}</span>
        </label>
        <!-- 标注挂在 label 外面：徽标不触发开关。 -->
        <ExperimentalBadge />
        <!-- gofer-3db4：plan 级结束通知开关（服务端缺省 off）。 -->
        <label class="leader-switch mono" data-test="plan-notify" :title="planWriteBlock() || PLAN_CONTROL_HELP.notify.help">
          <input
            type="checkbox"
            :checked="plan.notify === 'on'"
            :disabled="notifySaving || !!planWriteBlock()"
            @change="onToggleNotify"
          />
          <span>{{ PLAN_CONTROL_HELP.notify.label }}：{{ notifySaving ? '…' : plan.notify === 'on' ? t('plans.detail.on') : t('plans.detail.off') }}</span>
        </label>
        <!-- run：启动链（先解除 pause/block），二次确认。 -->
        <template v-if="plan.status !== 'archived'">
          <template v-if="confirmRun">
            <span class="ops-hint">{{ t('plans.detail.runConfirm') }}</span>
            <button class="status-action" type="button" :disabled="!!acting || !!planWriteBlock()" :title="planWriteBlock() || undefined" @click="onPlanAction('run')">{{ t('plans.detail.runConfirmYes') }}</button>
            <button class="status-action" type="button" @click="confirmRun = false">{{ t('plans.detail.cancel') }}</button>
          </template>
          <button
            v-else
            class="status-action"
            type="button"
            :title="planWriteBlock() || PLAN_CONTROL_HELP.run.help"
            :disabled="!!acting || !!planWriteBlock()"
            @click="confirmRun = true"
          >
            {{ PLAN_CONTROL_HELP.run.label }}
          </button>
        </template>
        <!-- pause/resume：paused 时给「继续」；blocked 时给「解除阻塞」（resume 一并解除 block）。 -->
        <button
          v-if="plan.paused"
          class="status-action"
          type="button"
          :title="planWriteBlock() || PLAN_CONTROL_HELP.resume.help"
          :disabled="!!acting || !!planWriteBlock()"
          @click="onPlanAction('resume')"
        >
          {{ acting === 'resume' ? t('plans.detail.resuming') : PLAN_CONTROL_HELP.resume.label }}
        </button>
        <button
          v-else-if="plan.status === 'blocked'"
          class="status-action"
          type="button"
          :title="planWriteBlock() || PLAN_CONTROL_HELP.unblock.help"
          :disabled="!!acting || !!planWriteBlock()"
          @click="onPlanAction('resume')"
        >
          {{ acting === 'resume' ? t('plans.detail.unblocking') : PLAN_CONTROL_HELP.unblock.label }}
        </button>
        <button
          v-else-if="plan.status !== 'done' && plan.status !== 'archived'"
          class="status-action"
          type="button"
          :title="planWriteBlock() || PLAN_CONTROL_HELP.pause.help"
          :disabled="!!acting || !!planWriteBlock()"
          @click="onPlanAction('pause')"
        >
          {{ acting === 'pause' ? t('plans.detail.pausing') : PLAN_CONTROL_HELP.pause.label }}
        </button>
        <button
          class="ctl-help-toggle mono"
          type="button"
          :aria-expanded="ctlHelpOpen"
          :aria-label="t('plans.detail.ctlHelp')"
          :title="t('plans.detail.ctlHelp')"
          @click="ctlHelpOpen = !ctlHelpOpen"
        >
          ?
        </button>
      </div>
      <dl v-if="ctlHelpOpen" class="ctl-help-list" data-test="ctl-help">
        <template v-for="k in ctlHelpKeys" :key="k">
          <dt>{{ PLAN_CONTROL_HELP[k].label }}</dt>
          <dd>{{ PLAN_CONTROL_HELP[k].help }}</dd>
        </template>
      </dl>
      </div>
    </section>

    <!-- 用量：jobs 与绑定的主 Agent 会话分开列（会话只计绑定之后、plan 未结期间上报的用量）。 -->
    <section v-if="usageRows.length > 0" class="usage-card mono" :aria-label="t('plans.detail.usage')">
      <h2 class="section-title mono">{{ t('plans.detail.usage') }}</h2>
      <dl class="usage-rows">
        <div v-for="(r, i) in usageRows" :key="i" class="usage-row">
          <dt>{{ r.label }}</dt>
          <dd>{{ r.text }}</dd>
        </div>
      </dl>
      <p v-if="plan?.usage?.session" class="usage-note">{{ t('plans.detail.usageNote') }}</p>
    </section>

    <!-- LEAD-02 C2：开启 leader 时服务端随 PATCH 带回来的提醒（例如还有在跑的成员 job，
         它们结束时才会唤醒 leader）。是提示不是错误，点「知道了」关掉。 -->
    <div v-if="leaderWarnings.length > 0" class="leader-warn mono">
      <span class="leader-warn-text">
        <span v-for="(w, i) in leaderWarnings" :key="i" class="leader-warn-line">{{ w }}</span>
      </span>
      <button class="status-action" type="button" @click="leaderWarnings = []">{{ t('plans.detail.gotIt') }}</button>
    </div>

    <p v-if="notifyError" class="error mono">{{ notifyError }}</p>
    <div v-if="notifyWarnings.length > 0" class="leader-warn mono">
      <span class="leader-warn-text">
        <span v-for="(w, i) in notifyWarnings" :key="i" class="leader-warn-line">{{ w }}</span>
      </span>
      <button class="status-action" type="button" @click="notifyWarnings = []">{{ t('plans.detail.gotIt') }}</button>
    </div>

    <!-- LEAD-02 C2 leader 回合：第 N/M 轮 + 最近一次 leader job 链接。服务端只在本 plan 自己的
         leader === 'on' 时发这个块，故 leader_round 存在即代表本 plan 开了 leader；
         active=false 是总开关（leader.enabled）关着——开了也不会真起回合。 -->
    <div v-if="plan && plan.leader_round" class="blocked mono">
      <span class="blocked-text">
        {{ t('plans.detail.leaderRound', { round: plan.leader_round.round, max: plan.leader_round.max_rounds }) }}
      </span>
      <span v-if="!plan.leader_round.active" class="leader-warn-text">
        {{ t('plans.detail.leaderInactive') }}
      </span>
      <span class="ops-actions">
        <button
          v-if="plan.leader_round.last_job_id"
          class="status-action"
          type="button"
          @click="openJob(plan.leader_round.last_job_id)"
        >
          {{ t('plans.detail.lastLeaderJob') }}
        </button>
      </span>
    </div>

    <!-- PLAN-03 blocked 横幅：链失败停在哪个条目 + 两个出口（重派 / 跳过都会解除 block 并继续）。 -->
    <div v-if="plan && plan.blocked_todo" class="blocked mono">
      <span class="blocked-text">
        {{ t('plans.detail.blockedLine', { title: blockedTitle, id: plan.blocked_todo }) }}
      </span>
      <span class="ops-actions">
        <button
          class="status-action"
          type="button"
          :disabled="!!acting"
          @click="onReleaseBlocked('ready')"
        >
          {{ t('plans.detail.redispatch') }}
        </button>
        <button
          class="status-action"
          type="button"
          :disabled="!!acting"
          @click="onReleaseBlocked('skipped')"
        >
          {{ t('plans.detail.skip') }}
        </button>
      </span>
    </div>

    <!-- 页签（设计稿 §7）：待办 / 任务 / 决策 / 交接说明 / 评论 / 事件；值记在 ?tab=。 -->
    <Tabs :tabs="planTabs" :label="t('plans.detail.tabsLabel')">
      <template #default="{ active }">
        <section v-if="plan && active === 'jobs'" class="section">
          <h2 class="section-title mono">{{ t('plans.detail.jobsTitle', { n: plan.jobs.length }) }}</h2>
          <div class="jobs-table">
            <div class="jobs-head mono">
              <span>{{ COL.status }}</span>
              <span>{{ t('plans.detail.colJob') }}</span>
              <span>{{ COL.agent }}</span>
              <span>{{ COL.runner }}</span>
              <span>{{ t('plans.detail.colStart') }}</span>
              <span>{{ t('plans.detail.colDuration') }}</span>
            </div>
            <button
              v-for="j in pagedJobs"
              :key="j.id"
              class="job-row"
              type="button"
              @click="openJob(j.id)"
            >
              <span class="job-status"><StatusPill :status="j.status" :title="jobStatusTitle(j.status, j.waiting_on_job)" /></span>
              <span class="job-main" :class="{ 'job-main--titled': j.title }">
                <span v-if="j.title" class="job-title" :title="j.title">{{ j.title }}</span>
                <span class="job-id mono" :title="j.id">{{ shortId(j.id) }}</span>
              </span>
              <span class="job-dim job-agent mono" :title="j.resume_agent ? t('plans.detail.resumeViaExec') : undefined">{{ j.resume_agent ? `${j.resume_agent} ↻` : j.agent }}</span>
              <span class="job-dim job-runner mono">{{ runnerLabel(j.runner) }}</span>
              <span class="job-dim job-start mono">{{ rowStartTime(j) }}</span>
              <span class="job-dim job-dur mono">{{ rowDuration(j) }}</span>
            </button>
            <div v-if="plan.jobs.length === 0" class="empty mono">{{ t('plans.detail.jobsEmpty') }}</div>
          </div>
          <nav v-if="plan.jobs.length > 0" class="pager" data-test="jobs-pager" :aria-label="t('workflows.pager.label')">
              <span class="pager-count" data-test="jobs-page-summary">{{ t('workflows.pageSummary', { total: plan.jobs.length, page: currentJobsPage, pages: jobsPageCount }) }}</span>
              <button type="button" class="page-btn" :disabled="currentJobsPage <= 1" data-test="jobs-page-prev" @click="gotoJobsPage(currentJobsPage - 1)">{{ t('workflows.pager.prev') }}</button>
              <template v-for="(p, i) in pageWindow(currentJobsPage, jobsPageCount)" :key="i"><span v-if="p === null" class="pager-gap">…</span><button v-else type="button" class="page-btn" :class="{ 'page-btn--on': p === currentJobsPage }" :data-test="`jobs-page-${p}`" :aria-label="t('workflows.pager.page', { page: p })" @click="gotoJobsPage(p)">{{ p }}</button></template>
              <button type="button" class="page-btn" :disabled="currentJobsPage >= jobsPageCount" data-test="jobs-page-next" @click="gotoJobsPage(currentJobsPage + 1)">{{ t('workflows.pager.next') }}</button>
            </nav>
        </section>

        <section v-if="plan && active === 'decisions' && (plan.decisions?.length ?? 0) > 0" class="section">
          <h2 class="section-title mono">{{ t('plans.detail.decisionsTitle', { n: plan.decisions!.length }) }}</h2>
          <InteractionCard
            v-for="d in plan.decisions"
            :key="d.id"
            :interaction="toDecisionInteraction(d)"
            :is-decision="true"
            :submitting="submittingDecisions.has(d.id)"
            @answer="onAnswerDecision(d, $event)"
          />
        </section>

        <!-- 推进记录页签（设计 2026-11-16 §1，计划 R12）：driver 开关、预算与一致率；
             内容在 PlanDriverTab（本文件只接线）。 -->
        <PlanDriverTab
          v-if="plan && active === 'driver'"
          :plan-id="plan.plan_id"
          :write-block="planWriteBlock()"
          @open-todo="openTodoById"
        />

        <section v-if="plan && active === 'todos'" class="section">
          <!-- 视图切换（issue gofer-qw2g）：从页头右上角挪到「待办（完成 x/y · 进行中 n）」
               这一行的右侧；值仍写在 URL 的 ?view=（默认看板不写）。 -->
          <div class="section-head todos-head">
            <h2 class="section-title mono">{{ t('plans.detail.tab.todos') }}（{{ todoSummary }}）</h2>
            <div class="view-switch mono" role="group" :aria-label="t('plans.detail.viewLabel')">
              <button
                class="view-btn"
                :class="{ 'view-btn--on': view === 'board' }"
                type="button"
                :aria-pressed="view === 'board'"
                @click="setView('board')"
              >
                {{ t('plans.detail.viewBoard') }}
              </button>
              <button
                class="view-btn"
                :class="{ 'view-btn--on': view === 'list' }"
                type="button"
                :aria-pressed="view === 'list'"
                @click="setView('list')"
              >
                {{ t('plans.detail.viewList') }}
              </button>
            </div>
          </div>
          <!-- 看板：拖到 ready 即派发（无 assignee 先选 agent）；done/skipped 落点先确认。 -->
          <PlanBoard
            v-if="view === 'board'"
            :todos="plan.todos"
            :jobs="plan.jobs"
            :agents="agents"
            :busy-ids="moving"
            @move="onBoardMove"
            @drag-active="onBoardDrag"
            @open="openTodo"
          />
          <div v-else class="todos">
            <div v-for="t in plan.todos" :key="t.todo_id" class="todo-item">
              <!-- 行容器不是 label（issue：点行内空白会误勾选 done）：只有勾选框本身切完成态。
                   故行内按钮不再需要 .prevent / .stop 防冒泡。 -->
              <div class="todo-row">
                <input
                  type="checkbox"
                  :checked="t.done"
                  :aria-label="t.title"
                  @change="onToggleTodo(t)"
                />
                <span class="todo-main">
                  <!-- 标题即详情入口（issue gofer-5inz）：点开右侧抽屉。 -->
                  <button
                    class="todo-title"
                    type="button"
                    :class="{ 'todo-title--done': t.done }"
                    :title="tr('plans.detail.todoOpen')"
                    data-test="todo-open"
                    @click="openTodo(t)"
                  ><DocLinkText :text="t.title" :doc-context="todoDocContext(t)" stop-propagation /></button>
                  <!-- PLAN-02 P2：认领这个条目的 agent（空 = 没人认领，故派发要先选 agent）。 -->
                  <span v-if="t.assignee" class="todo-assignee mono" :title="`assignee: ${t.assignee}`">
                    {{ t.assignee }}
                  </span>
                  <span class="todo-actions">
                    <button
                      class="todo-detail mono"
                      type="button"
                      :title="tr('plans.detail.todoOpen')"
                      data-test="todo-detail-btn"
                      @click="openTodo(t)"
                    >
                      {{ tr('plans.detail.todoDetail') }}
                    </button>
                    <button
                      class="todo-dispatch mono"
                      type="button"
                      :disabled="dispatching === t.todo_id"
                      :title="
                        t.assignee
                          ? tr('plans.detail.dispatchTitleAssigned', { agent: t.assignee })
                          : tr('plans.detail.dispatchTitleUnassigned')
                      "
                      @click="onDispatch(t)"
                    >
                      {{ dispatching === t.todo_id ? tr('plans.detail.dispatching') : tr('plans.detail.dispatch') }}
                    </button>
                    <button
                      class="todo-edit-btn mono"
                      :class="{ 'todo-edit-btn--on': editFor === t.todo_id }"
                      type="button"
                      :title="tr('plans.detail.editFields')"
                      @click="toggleTodoEdit(t)"
                    >
                      {{ editFor === t.todo_id ? tr('plans.detail.collapse') : tr('plans.detail.edit') }}
                    </button>
                    <!-- 打回改派（§R1）：done / doing 的项可退回，由新的项在原位置接替。 -->
                    <button
                      v-if="t.status === 'done' || t.status === 'doing'"
                      class="todo-reject-btn mono"
                      type="button"
                      :title="tr('plans.detail.rejectTitle')"
                      data-test="todo-reject-btn"
                      @click="openReject(t)"
                    >
                      {{ tr('plans.detail.reject') }}
                    </button>
                  </span>
                </span>
                <!-- 打回过的条目不再可选状态：服务端只允许 reject-todo 写 revision。 -->
                <span
                  v-if="t.status === 'revision'"
                  class="todo-status mono todo-status--revision"
                  :title="t.revise_reason || ''"
                  data-test="todo-revision"
                >{{ tr('status.revision') }}</span>
                <select
                  v-else
                  class="todo-status mono"
                  :class="`todo-status--${t.status}`"
                  :value="t.status"
                  :title="t.started_at ? tr('plans.detail.startedAt', { when: new Date(t.started_at * 1000).toLocaleString() }) : ''"
                  @change="onTodoStatus(t, ($event.target as HTMLSelectElement).value as TodoStatus)"
                >
                  <option v-for="st in TODO_STATUSES" :key="st" :value="st">{{ st }}</option>
                </select>
                <span v-if="todoDuration(t)" class="todo-duration mono" :title="t.done_at ? tr('plans.detail.doneAt', { when: new Date(t.done_at * 1000).toLocaleString() }) : tr('plans.detail.inProgress')">
                  {{ todoDuration(t) }}
                </span>
                <span
                  v-if="t.jobs && t.jobs.length > 1"
                  class="todo-job-count mono"
                  :title="todoJobsTitle(t)"
                >
                  {{ t.jobs.length }} jobs
                </span>
                <button
                  v-if="todoJobRef(t)"
                  class="todo-job mono"
                  :class="{ 'todo-job--live': todoLiveJob(t) }"
                  type="button"
                  :title="todoJobRef(t)"
                  @click="openJob(todoJobRef(t))"
                >
                  job {{ shortId(todoJobRef(t)) }} &rarr;
                </button>
                <span v-if="todoDelivery(t)" class="todo-delivery mono">
                  <a
                    v-if="todoDelivery(t)?.pr_url"
                    class="todo-pr mono"
                    :href="todoDelivery(t)?.pr_url"
                    target="_blank"
                    rel="noopener noreferrer"
                    :title="`PR · ${deliveryStateLabel(todoDelivery(t)?.delivery_state) || '-'}`"
                  >
                    PR &#8599;
                  </a>
                  <span
                    v-if="todoDelivery(t)?.delivery_state === 'failed'"
                    class="todo-delivery-failed mono"
                    :title="tr('plans.detail.deliveryFailedTitle')"
                  >
                    {{ tr('plans.detail.deliveryFailed') }}
                  </span>
                </span>
              </div>
              <!-- 打回改派（§R1）：接替项（本 plan 里 revises 指向本项的那些条目），点开可跳过去。 -->
              <div v-if="t.status === 'revision' && reusedBy(t).length > 0" class="todo-continue mono" data-test="todo-revised-by">
                <p>{{ tr('plans.detail.revisedBy', { list: reusedBy(t).map((x) => x.title).filter(Boolean).join('\u3001') }) }}</p>
              </div>
              <!-- gofer-rnp3：接续信息（接续自谁 / 为什么没续接 / 谁接走了本项的会话）。 -->
              <div v-if="contLines(t).length > 0" class="todo-continue mono">
                <p
                  v-for="line in contLines(t)"
                  :key="line.kind"
                  :class="`todo-continue--${line.kind}`"
                >
                  {{ line.text }}
                </p>
              </div>
              <!-- 没人认领的条目：先选 agent，再和 status=ready 一起发（同一次 PATCH）。 -->
              <div v-if="dispatchFor === t.todo_id" class="todo-dispatch-form mono">
                <span class="dispatch-label">agent</span>
                <select v-if="agents.length > 0" v-model="dispatchAgent" class="op-input mono">
                  <option v-for="a in agents" :key="a.key" :value="a.key">{{ a.key }} · {{ a.type }}</option>
                </select>
                <input
                  v-else
                  v-model="dispatchAgent"
                  class="op-input mono"
                  :placeholder="tr('plans.detail.agentPlaceholder')"
                />
                <button
                  class="op-btn mono"
                  type="button"
                  :disabled="!dispatchAgent.trim() || dispatching === t.todo_id"
                  @click.prevent="onConfirmDispatch(t)"
                >
                  {{ tr('plans.detail.dispatchConfirm') }}
                </button>
                <button class="op-btn mono" type="button" @click.prevent="dispatchFor = ''">{{ tr('plans.detail.cancel') }}</button>
              </div>
              <!-- PLAN-02 P2：最近一次派发没起 job 的原因（服务端写在条目上，成功后清空）。 -->
              <p v-if="t.dispatch_error" class="todo-dispatch-error mono">
                {{ tr('plans.detail.dispatchFailed', { err: t.dispatch_error }) }}
              </p>
              <!-- 备注：一行一条（--append-note 追加），裸 URL 可点、新标签页打开。 -->
              <div v-if="t.note" class="todo-note mono" data-test="todo-note">
                <MarkdownBlock :text="t.note" breaks external-links />
              </div>
              <!-- 派发字段编辑面板：prefill 自该条目，保存走同一条 PATCH（见 saveTodoEdit）。 -->
              <div v-if="editFor === t.todo_id" class="todo-edit mono">
                <label class="edit-field">
                  <span>assignee</span>
                  <input v-model="editForm.assignee" class="op-input mono" placeholder="agent key" />
                </label>
                <label class="edit-field">
                  <span>project</span>
                  <input v-model="editForm.project" class="op-input mono" :placeholder="tr('plans.detail.f.project')" />
                </label>
                <label class="edit-field">
                  <span>template</span>
                  <input v-model="editForm.template" class="op-input mono" :placeholder="tr('plans.detail.f.template')" />
                </label>
                <label class="edit-field">
                  <span>verify</span>
                  <input v-model="editForm.verify" class="op-input mono" :placeholder="tr('plans.detail.f.verify')" />
                </label>
                <label class="edit-field">
                  <span>runner</span>
                  <input v-model="editForm.runner" class="op-input mono" placeholder="local / worker:&lt;id&gt;" />
                </label>
                <label class="edit-field">
                  <span>cwd</span>
                  <input v-model="editForm.cwd" class="op-input mono" :placeholder="tr('plans.detail.f.cwd')" />
                </label>
                <label class="edit-field">
                  <span>timeout_sec</span>
                  <input
                    v-model="editForm.timeoutSec"
                    class="op-input mono"
                    inputmode="numeric"
                    :placeholder="tr('plans.detail.f.timeout')"
                  />
                </label>
                <label class="edit-field">
                  <span>read_dirs</span>
                  <textarea
                    v-model="editForm.readDirs"
                    class="op-input mono"
                    rows="2"
                    spellcheck="false"
                    :placeholder="tr('plans.detail.f.readDirs')"
                  ></textarea>
                </label>
                <label class="edit-check">
                  <input v-model="editForm.review" type="checkbox" />
                  <span>{{ tr('plans.detail.f.review') }}</span>
                </label>
                <!-- gofer-rnp3「接着上一项的会话做」：可选同 plan 的其它条目做前序项；关掉即清除
                     （保存时空串 = 服务端释放旧的前序占用）。没有别的条目时开关禁用。 -->
                <label
                  class="edit-check"
                  :title="
                    editContinueCandidates(t).length === 0
                      ? tr('plans.detail.continueNone')
                      : tr('plans.detail.continueEditHelp')
                  "
                >
                  <input
                    v-model="editForm.continueOn"
                    type="checkbox"
                    :disabled="editContinueCandidates(t).length === 0"
                  />
                  <span>{{ tr('plans.detail.continueSwitch') }}</span>
                </label>
                <label v-if="editForm.continueOn" class="edit-field">
                  <span>{{ tr('plans.detail.continuePrevious') }}</span>
                  <select v-model="editForm.continueFrom" class="op-input mono">
                    <option v-for="c in editContinueCandidates(t)" :key="c.todo_id" :value="c.todo_id">
                      {{ c.title }}
                    </option>
                  </select>
                </label>
                <p v-if="editContinueError" class="edit-error mono">{{ editContinueError }}</p>
                <div class="edit-actions">
                  <button
                    class="op-btn mono"
                    type="button"
                    :disabled="savingEdit"
                    @click.prevent="saveTodoEdit(t)"
                  >
                    {{ savingEdit ? tr('plans.detail.saving') : tr('plans.detail.save') }}
                  </button>
                  <button class="op-btn mono" type="button" @click.prevent="editFor = ''">{{ tr('plans.detail.cancel') }}</button>
                </div>
              </div>
            </div>
            <div v-if="plan.todos.length === 0" class="empty mono">{{ t('plans.detail.todosEmpty') }}</div>
          </div>
          <form class="op-form mono" @submit.prevent="onAddTodo">
            <input v-model="newTodoTitle" class="op-input mono" :placeholder="t('plans.detail.newTodoTitle')" />
            <input v-model="newTodoJob" class="op-input mono" :placeholder="t('plans.detail.newTodoJob')" />
            <textarea
              v-model="newTodoReadDirs"
              class="op-input mono"
              rows="1"
              spellcheck="false"
              :placeholder="t('plans.detail.f.readDirs')"
            ></textarea>
            <!-- gofer-rnp3：新条目默认接着本 plan 的最后一项做（追加在末尾，它就是「上一项」）。 -->
            <label
              class="edit-check"
              :title="
                newTodoContinueCandidates.length === 0
                  ? t('plans.detail.continueNone')
                  : t('plans.detail.continueNewHelp')
              "
            >
              <input
                type="checkbox"
                :checked="newTodoContinue"
                :disabled="newTodoContinueCandidates.length === 0"
                @change="onToggleNewTodoContinue(($event.target as HTMLInputElement).checked)"
              />
              <span>{{ t('plans.detail.continueSwitch') }}</span>
            </label>
            <select
              v-if="newTodoContinue"
              v-model="newTodoContinueFrom"
              class="op-input mono"
              :title="t('plans.detail.continuePreviousTitle')"
            >
              <option v-for="c in newTodoContinueCandidates" :key="c.todo_id" :value="c.todo_id">
                {{ c.title }}
              </option>
            </select>
            <button class="op-btn mono" type="submit" :disabled="!newTodoTitle.trim() || addingTodo">
              {{ addingTodo ? t('plans.detail.adding') : t('plans.detail.newTodo') }}
            </button>
          </form>
          <p v-if="newTodoContinueError" class="form-error mono">{{ newTodoContinueError }}</p>
        </section>

        <section v-if="plan && active === 'jobs'" class="section">
          <h2 class="section-title mono">{{ t('plans.detail.attachTitle') }}</h2>
          <form class="op-form mono" @submit.prevent="onAttach">
            <input v-model="attachJobId" class="op-input mono" :placeholder="t('plans.detail.attachPlaceholder')" />
            <button class="op-btn mono" type="submit" :disabled="!attachJobId.trim() || attaching">
              {{ attaching ? t('plans.detail.attaching') : t('plans.detail.attach') }}
            </button>
          </form>
        </section>

        <!-- 评论区（MCP-05 阶段 A）：plan 级线程。user 作者的评论里 @agent/@role 会派一个
             job；每条待办自己的线程在 /v1/todos/{id}/comments 上（本期 web 只做 plan 级）。 -->
        <section v-if="plan && active === 'comments'" class="section">
          <h2 class="section-title mono">{{ t('plans.detail.tab.comments') }}</h2>
          <CommentThread scope="plan" :id="props.id" :placeholder="t('plans.detail.commentPlaceholder')" />
        </section>

        <!-- plan 作用域事件流（LEAD-02 C2）：leader 回合、评论派活等记在 plan:<id> 作用域的事件，
             服务端按 seq 倒序发（最新在前）。默认折叠，展开才拉第一页；不额外轮询——plan 刷新
             时顺带重取第一页（见 fetchPlan）。 -->
        <section v-if="plan && active === 'events'" class="section">
          <details class="events-fold" :open="eventsOpen" @toggle="onEventsToggle">
            <summary class="section-title mono">
              {{ t('plans.detail.eventsTitle', { n: planEvents.length, more: eventsHasMore ? '+' : '' }) }}
            </summary>
            <div class="events-body">
              <p v-if="eventsError" class="error mono">{{ eventsError }}</p>
              <ul v-if="planEvents.length > 0" class="timeline-list">
                <li
                  v-for="ev in planEvents"
                  :key="ev.seq"
                  class="timeline-row"
                  :class="'ev-' + ev.type.replace('.', '-')"
                >
                  <Icon class="ev-icon" :icon="eventIcon(ev.type)" size="sm" />
                  <span class="ev-label mono">{{ eventLabel(ev.type) }}</span>
                  <span v-if="eventDetailText(ev)" class="ev-detail mono" :title="eventDetailText(ev)">
                    {{ eventDetailText(ev) }}
                  </span>
                  <span class="ev-time mono">{{ fmtDateTime(ev.at) }}</span>
                </li>
              </ul>
              <p v-else-if="!eventsLoading" class="empty mono">{{ t('plans.detail.eventsEmpty') }}</p>
              <button
                v-if="eventsHasMore"
                class="op-btn mono"
                type="button"
                :disabled="eventsLoading"
                @click="loadMoreEvents"
              >
                {{ eventsLoading ? t('plans.detail.eventsLoading') : t('plans.detail.eventsMore') }}
              </button>
            </div>
          </details>
        </section>

        <!-- 交接说明页签（原在头部下方，P3 收进页签）：版本选择 + 编辑 / 预览 / 历史只读。 -->
        <section v-if="plan && active === 'handoff'" class="section handoff-card">
          <div class="section-head handoff-head">
            <h2 class="section-title mono">{{ t('plans.detail.tab.handoff') }}</h2>
            <div class="handoff-controls">
              <select v-if="handoffVersions.length > 0" v-model="handoffSelectedVersion" class="op-input handoff-version-select mono" :aria-label="t('plans.detail.handoffVersion')">
                <option v-for="item in handoffVersions" :key="item.version" :value="item.version">
                  v{{ item.version }} · {{ item.by }} · {{ fmtDateTime(item.at) }}
                </option>
              </select>
              <button class="op-btn" type="button" :disabled="!!planWriteBlock()" :title="planWriteBlock() || undefined" @click="startHandoffNew">{{ t('plans.detail.handoffCreate') }}</button>
              <button v-if="handoffLatest && !handoffIsHistorical && !handoffEditing" class="op-btn" type="button" :disabled="!!planWriteBlock()" :title="planWriteBlock() || undefined" @click="startHandoffEdit">{{ t('plans.detail.handoffEdit') }}</button>
            </div>
          </div>
          <div class="handoff-body-panel">
            <p v-if="handoffIsHistorical && handoffSelected" class="handoff-history-note mono">
              {{ t('plans.detail.handoffHistory', { n: handoffSelected.version }) }} · <button class="inline-link mono" type="button" @click="returnToLatestHandoff">{{ t('plans.detail.handoffLatest') }}</button>
            </p>
            <template v-if="handoffEditing">
              <div class="handoff-edit-tabs mono">
                <button class="op-btn" :class="{ 'handoff-tab--active': !handoffPreview }" type="button" @click="handoffPreview = false">{{ t('plans.detail.handoffEditMode') }}</button>
                <button class="op-btn" :class="{ 'handoff-tab--active': handoffPreview }" type="button" @click="handoffPreview = true">{{ t('plans.detail.handoffPreview') }}</button>
              </div>
              <textarea v-if="!handoffPreview" v-model="handoffDraft" class="op-input handoff-editor" rows="12" :placeholder="t('plans.detail.handoffPlaceholder')" />
              <MarkdownBlock v-else :text="handoffDraft" />
              <p v-if="handoffError" class="error mono">{{ handoffError }}</p>
              <div class="handoff-actions">
                <button class="op-btn handoff-save" type="button" :disabled="handoffSaving || !!planWriteBlock()" :title="planWriteBlock() || undefined" @click="saveHandoff">{{ handoffSaving ? t('plans.detail.saving') : t('plans.detail.save') }}</button>
                <button class="op-btn handoff-cancel" type="button" :disabled="handoffSaving" @click="cancelHandoffEdit">{{ t('plans.detail.cancel') }}</button>
              </div>
            </template>
            <template v-else>
              <MarkdownBlock v-if="handoffSelected" :text="handoffSelected.body" :doc-context="planDocContext()" />
              <p v-else class="empty mono">{{ t('plans.detail.handoffEmpty') }}</p>
            </template>
          </div>
        </section>
      </template>
    </Tabs>

    <!-- 反向链接：谁引用了这个计划（空则不渲染）。 -->
    <RefsPanel v-if="plan" kind="plan" :id="plan.plan_id" />

    <p v-if="!plan && !error" class="loading mono">{{ t('plans.detail.loading') }}</p>

    <!-- 待办详情抽屉（issue gofer-5inz）：看板卡片 / 列表行点开；写操作复用本页已有的
         两条路径（改状态、派发），数据仍是 plan 详情这一份。 -->
    <TodoDrawer
      v-model="todoDrawerOpen"
      :todo="todoOpen"
      :todos="plan?.todos ?? []"
      :jobs="plan?.jobs ?? []"
      :agents="agents"
      :write-block="planWriteBlock()"
      :doc-context="todoOpen ? todoDocContext(todoOpen) : undefined"
      @status="onTodoStatus"
      @dispatch="onTodoDrawerDispatch"
      @open-job="openJob"
    />

    <!-- 看板拖拽/链操作的结果：右下角浮层，点一下关掉，8s 自动消失。 -->
    <div v-if="toast" class="pd-toast mono" role="status" @click="toast = ''">
      {{ toast }}
    </div>

    <!-- 打回改派（§R1）：理由必填，接替项标题每行一个（全空 = 复制一份）。服务端的拒绝
         （409 后继已开始、原项不是 done/doing 等）直接显示在这里，弹框不关。 -->
    <div v-if="rejectFor" class="pd-overlay" @click.self="closeReject">
      <div class="pd-dialog mono" role="dialog" aria-modal="true" :aria-label="tr('plans.detail.rejectTitle')">
        <p class="pd-dialog-title">{{ tr('plans.detail.rejectTitle') }}</p>
        <label class="pd-dialog-field">
          <span>{{ tr('plans.detail.rejectNote') }}</span>
          <textarea v-model="rejectNote" class="op-input mono" rows="3" data-test="reject-note"></textarea>
        </label>
        <label class="pd-dialog-field">
          <span>{{ tr('plans.detail.rejectReplaces') }}</span>
          <textarea
            v-model="rejectReplaces"
            class="op-input mono"
            rows="3"
            data-test="reject-replaces"
            :placeholder="tr('plans.detail.rejectReplacesPlaceholder')"
          ></textarea>
        </label>
        <p v-if="rejectError" class="error mono" data-test="reject-error">{{ rejectError }}</p>
        <div class="pd-dialog-actions">
          <button class="op-btn mono" type="button" :disabled="rejecting" @click="closeReject">
            {{ tr('plans.detail.cancel') }}
          </button>
          <button
            class="op-btn op-btn--danger mono"
            type="button"
            :disabled="rejecting || !rejectNote.trim()"
            data-test="reject-confirm"
            @click="confirmReject"
          >
            {{ rejecting ? tr('plans.detail.saving') : tr('plans.detail.reject') }}
          </button>
        </div>
      </div>
    </div>
  </div>
</template>

<style scoped>
/* 打回改派（§R1）弹框：与 PlanBoard 的 modal 同一套视觉（遮罩 + 描边面板）。 */
.pd-overlay {
  position: fixed;
  inset: 0;
  z-index: 60;
  display: flex;
  align-items: center;
  justify-content: center;
  background: var(--scrim);
}
.pd-dialog {
  display: flex;
  flex-direction: column;
  gap: 10px;
  width: 100%;
  max-width: 460px;
  padding: 14px;
  background: var(--surface);
  border: 1px solid var(--line-strong);
  border-radius: var(--r-panel);
  box-shadow: var(--shadow-pop);
}
.pd-dialog-title {
  margin: 0;
  color: var(--ink);
  font-size: var(--fs-md);
  word-break: break-word;
}
.pd-dialog-field {
  display: flex;
  flex-direction: column;
  gap: 4px;
  color: var(--ink-3);
  font-size: var(--fs-xs);
}
.pd-dialog-field textarea {
  resize: vertical;
}
.pd-dialog-actions {
  display: flex;
  justify-content: flex-end;
  gap: 8px;
}
.op-btn--danger {
  border-color: var(--fail);
  color: var(--fail);
}
.detail-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  margin-bottom: 14px;
}
.head-progress {
  display: flex;
  flex-direction: column;
  gap: var(--s2);
  margin-bottom: var(--s3);
}
/* 所属流程（设计 2026-12-01 §2.2）：一行标签 + 工作项链接 + 只读步骤条；窄屏横向滑动。 */
.plan-flow {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--s1) var(--s2);
  margin: 0 0 var(--s3);
  font-size: var(--fs-xs);
  color: var(--ink-3);
}
.plan-flow--plain {
  display: block;
  font-size: var(--fs-sm);
}
.plan-flow-label {
  letter-spacing: 0.04em;
}
.plan-flow-link {
  padding: 0;
  font: inherit;
  font-size: var(--fs-sm);
  color: var(--accent);
  background: transparent;
  border: 0;
  cursor: pointer;
}
.plan-flow-link:hover {
  text-decoration: underline;
}
.plan-flow-steps {
  display: flex;
  align-items: center;
  gap: 6px;
  margin: 0;
  padding: 0;
  list-style: none;
  overflow-x: auto;
}
.plan-flow-step {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  padding: 2px 8px;
  font-size: var(--fs-xs);
  color: var(--ink-3);
  background: var(--surface);
  border: 1px solid var(--line);
  border-radius: 999px;
  white-space: nowrap;
}
.plan-flow-step--passed {
  color: var(--ink-2);
}
.plan-flow-step--current {
  color: var(--accent);
  border-color: var(--accent);
  background: var(--accent-soft);
}
.plan-flow-mark {
  font-variant-numeric: tabular-nums;
}
.plan-flow-progress {
  color: var(--ink-2);
}
.plan-flow-now {
  margin-left: var(--s2);
  color: var(--accent);
}
.head-progress-meta {
  display: flex;
  flex-wrap: wrap;
  gap: var(--s1) var(--s3);
  margin: 0;
  color: var(--ink-3);
  font-size: var(--fs-xs);
}
.hp-fail {
  color: var(--fail);
}
.head-desc {
  margin: 0 0 var(--s3);
  color: var(--ink-2);
  font-size: var(--fs-sm);
  white-space: pre-wrap;
  word-break: break-word;
}
.head-status {
  display: inline-flex;
  align-items: center;
  gap: 12px;
}
.status-actions {
  display: inline-flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
}
.more-actions {
  display: contents;
}
.more-actions > summary {
  list-style: none;
}
.more-actions > summary::-webkit-details-marker {
  display: none;
}
.more-actions-menu {
  display: contents;
}
.status-action {
  background: transparent;
  color: var(--ink-3);
  border: 1px solid var(--line);
  border-radius: var(--r-chip);
  padding: 4px 8px;
  font-size: 12px;
}
.status-action:hover:not(:disabled) {
  color: var(--accent);
  border-color: var(--accent);
}
.status-action:disabled {
  opacity: 0.55;
  cursor: default;
}
.board-btn,
.op-btn {
  background: transparent;
  color: var(--accent);
  border: 1px solid var(--line);
  border-radius: var(--r-chip);
  padding: 4px 10px;
  font-size: 12px;
}
.board-btn:hover,
.op-btn:hover:not(:disabled) {
  border-color: var(--accent);
}
.op-btn:disabled {
  opacity: 0.55;
  cursor: default;
}

.error {
  color: var(--fail);
  font-size: 12px;
  border: 1px solid var(--fail);
  border-radius: var(--r-chip);
  padding: 8px 10px;
  margin: 0 0 12px;
  word-break: break-word;
}

.head-card {
  border: 1px solid var(--line);
  border-radius: var(--r-chip);
  padding: 16px;
  margin-bottom: 18px;
  background: var(--surface);
}
.plan-title {
  font-size: 18px;
  color: var(--ink);
  margin: 0 0 12px;
  word-break: break-word;
}
.meta {
  margin: 0;
  display: flex;
  flex-direction: column;
  gap: 6px;
  font-size: 12px;
}
.meta-row {
  display: grid;
  grid-template-columns: 90px 1fr;
  gap: 10px;
}
.meta-row dt {
  color: var(--ink-3);
  letter-spacing: 0.04em;
}
.meta-row dd {
  margin: 0;
  color: var(--ink);
  word-break: break-all;
}
.tag-editor { display: flex; align-items: center; flex-wrap: wrap; gap: 6px; }
.tag-editor .op-input { flex: 1 1 220px; min-width: 160px; }
.tag-list { display: inline-flex; flex-wrap: wrap; gap: 4px; }
.plan-tag { color: var(--accent); border: 1px solid var(--line); border-radius: 999px; padding: 2px 7px; font-size: 11px; }

.section {
  margin-top: 18px;
}
/* WEB-10 头部操作条：进度条 + 用量 + 链操作按钮，一行放不下就折行。 */
.ops {
  border: 1px solid var(--line);
  border-radius: var(--r-chip);
  background: var(--surface);
  overflow: hidden;
}
.ops-summary {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 12px;
  padding: 12px 14px;
}
.ops-progress {
  display: flex;
  align-items: center;
  gap: 10px;
  flex: 1 1 320px;
  min-width: 220px;
}
.ops-progress .ops-bar {
  flex: 1 1 160px;
  min-width: 0;
}
.ops-usage {
  color: var(--ink-3);
  font-size: 12px;
  word-break: break-word;
}
.ops-actions {
  display: inline-flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
  margin-left: auto;
}
.ops-hint {
  color: var(--run);
  font-size: 12px;
}
/* blocked 横幅（PLAN-03）：链失败停在某条目——比状态徽标更该被看见，故整条描红。 */
.blocked {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 12px;
  margin-top: 10px;
  padding: 10px 14px;
  border: 1px solid var(--fail);
  border-radius: var(--r-chip);
  font-size: 12px;
}
.blocked-text {
  color: var(--fail);
  word-break: break-word;
}
/* 链控件：和进度摘要共用一张卡片，中间只用细分隔线区分。 */
.chain-ctl {
  padding: 12px 14px 14px;
  border-top: 1px solid var(--line);
  display: flex;
  flex-direction: column;
  gap: 8px;
  font-size: 12px;
  min-width: 0;
}
.chain-state {
  margin: 0;
  overflow-wrap: anywhere;
}
.chain-state-label {
  color: var(--ink-3);
  margin-right: 8px;
}
.chain-state--running { color: var(--done); }
.chain-state--paused { color: var(--run); }
.chain-state--blocked { color: var(--fail); }
.chain-state--idle { color: var(--ink-3); }
.ctl-row {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px 10px;
  min-width: 0;
}
.ctl-help-toggle {
  width: 22px;
  height: 22px;
  padding: 0;
  border: 1px solid var(--line);
  border-radius: 50%;
  background: transparent;
  color: var(--ink-3);
  font-size: 12px;
  line-height: 1;
  cursor: pointer;
}
.ctl-help-toggle[aria-expanded='true'],
.ctl-help-toggle:hover {
  border-color: var(--accent);
  color: var(--accent);
}
.ctl-help-list {
  margin: 8px 0 0;
  display: grid;
  grid-template-columns: auto 1fr;
  gap: 4px 12px;
  font-size: 12px;
  color: var(--ink-3);
}
.ctl-help-list dt {
  color: var(--ink);
  white-space: nowrap;
}
.ctl-help-list dd {
  margin: 0;
  min-width: 0;
  overflow-wrap: anywhere;
}
.ops-label {
  color: var(--ink-3);
  margin-right: 6px;
}
/* 用量块：标签 / 数值两列，窄屏下折成上下两行。 */
.usage-card {
  margin-top: 10px;
  padding: 10px 14px;
  border: 1px solid var(--line);
  border-radius: var(--r-chip);
  font-size: 12px;
}
.usage-rows {
  margin: 0;
  display: grid;
  gap: 4px;
}
.usage-row {
  display: grid;
  grid-template-columns: minmax(0, 11em) minmax(0, 1fr);
  gap: 10px;
}
.usage-row dt { color: var(--ink-3); overflow-wrap: anywhere; }
.usage-row dd { margin: 0; color: var(--ink); overflow-wrap: anywhere; }
.usage-note { margin: 6px 0 0; color: var(--ink-3); }
.sup-meta { display: inline-flex; flex-wrap: wrap; gap: 6px; align-items: center; min-width: 0; }
.sup-link { color: var(--accent); overflow-wrap: anywhere; }
.sup-state, .sup-none { color: var(--ink-3); }
@media (max-width: 760px) {
  .usage-row { grid-template-columns: 1fr; gap: 0; }
}
/* leader 开关（LEAD-02 C2）：一个紧凑的 checkbox + 状态文字，跟着链操作按钮走。 */
.leader-switch {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  padding: 3px 10px;
  color: var(--ink-3);
  border: 1px solid var(--line);
  border-radius: var(--r-chip);
  font-size: 12px;
  cursor: pointer;
}
.leader-switch:hover {
  border-color: var(--accent);
}
/* 提示框（LEAD-02 C2）：leader 开关的 warnings 与「总开关未开」提示，与 blocked 横幅同形，
   但用提示色而非错误色——这两句是提醒，不是失败。 */
.leader-warn {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 12px;
  margin-top: 10px;
  padding: 10px 14px;
  border: 1px solid var(--run);
  border-radius: var(--r-chip);
  font-size: 12px;
}
.leader-warn-text {
  color: var(--run);
  word-break: break-word;
}
.leader-warn-line {
  display: block;
}
/* 事件折叠面板（LEAD-02 C2）：summary 就是 section 标题，展开后是 job 详情同款时间线。 */
.events-fold {
  margin: 0;
}
.events-fold > summary {
  cursor: pointer;
  list-style: revert;
}
.events-fold > summary:hover {
  color: var(--accent);
}
.events-body {
  margin-top: 10px;
}
.timeline-list {
  margin: 0 0 10px;
  padding: 0;
  list-style: none;
  background: var(--surface);
  border: 1px solid var(--line);
  border-radius: var(--r-chip);
}
.timeline-row {
  display: flex;
  align-items: baseline;
  gap: 10px;
  padding: 5px 12px;
  font-size: 12px;
  border-bottom: 1px solid var(--line);
}
.timeline-row:last-child {
  border-bottom: none;
}
.ev-icon {
  flex: 0 0 auto;
  width: 14px;
  text-align: center;
  color: var(--ink-3);
}
.ev-label {
  flex: 0 0 auto;
  color: var(--ink);
}
.ev-detail {
  flex: 1 1 auto;
  min-width: 0;
  color: var(--ink-3);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.ev-time {
  flex: 0 0 auto;
  color: var(--ink-3);
  font-size: 11px;
}
/* 关键转换点用 phosphor 凸显图标（同 job 详情的时间线）。 */
.ev-job-running .ev-icon,
.ev-job-terminal .ev-icon {
  color: var(--accent);
}
.ev-job-cancelled .ev-icon {
  color: var(--fail);
}
/* 列表/看板切换：两个小按钮，选中态描 phosphor。 */
.view-switch {
  display: inline-flex;
  align-items: center;
  gap: 6px;
}
.view-btn {
  background: transparent;
  color: var(--ink-3);
  border: 1px solid var(--line);
  border-radius: var(--r-chip);
  padding: 3px 10px;
  font-size: 12px;
}
.view-btn:hover,
.view-btn--on {
  color: var(--accent);
  border-color: var(--accent);
}
/* 操作结果浮层：右下角，点一下关掉，8s 自动消失（与验收台同形）。 */
.pd-toast {
  position: fixed;
  right: 16px;
  bottom: 16px;
  z-index: 50;
  max-width: 460px;
  padding: 8px 12px;
  background: var(--surface);
  border: 1px solid var(--accent);
  border-radius: var(--r-chip);
  color: var(--ink);
  font-size: 12px;
  cursor: pointer;
  word-break: break-word;
}
.section-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
}
/* 待办标题与看板/列表切换同一行（issue gofer-qw2g）：切换靠右，窄屏可换行，
   不用在页头右上角再占一组按钮。 */
.todos-head {
  flex-wrap: wrap;
  row-gap: 6px;
  margin-bottom: 10px;
}
.todos-head .section-title {
  margin: 0;
  min-width: 0;
}
.todos-head .view-switch {
  margin-left: auto;
}
.handoff-head {
  align-items: flex-start;
}
.handoff-card {
  margin-bottom: 18px;
}
.handoff-body-panel {
  margin-top: 2px;
  padding: 12px 14px;
  border: 1px solid var(--line);
  border-radius: var(--r-chip);
  background: var(--surface);
}
.handoff-body-panel :deep(.md) {
  font-size: 13px;
}
.handoff-body-panel :deep(.md h1) {
  font-size: 1.25em;
}
.handoff-body-panel :deep(.md h2) {
  font-size: 1.15em;
}
.handoff-body-panel :deep(.md h3) {
  font-size: 1.05em;
}
.handoff-controls,
.handoff-edit-tabs,
.handoff-actions {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
}
.handoff-controls {
  justify-content: flex-end;
}
.handoff-version-select {
  flex: 0 1 auto;
  min-width: 190px;
  width: auto;
  padding-top: 4px;
  padding-bottom: 4px;
}
.handoff-history-note {
  color: var(--ink-3);
  margin: 0 0 10px;
}
.inline-link {
  padding: 0;
  border: 0;
  background: transparent;
  color: var(--accent);
  cursor: pointer;
}
.handoff-editor {
  display: block;
  width: 100%;
  min-height: 220px;
  resize: vertical;
  line-height: 1.55;
}
.handoff-edit-tabs {
  margin-bottom: 8px;
}
.handoff-tab--active {
  color: var(--accent);
  border-color: var(--accent);
}
.handoff-save {
  background: var(--accent);
  border-color: var(--accent);
  color: var(--bg);
  font-weight: 600;
}
.handoff-save:hover:not(:disabled) {
  color: var(--bg);
  opacity: 0.9;
}
.handoff-cancel {
  color: var(--ink-3);
}
.handoff-actions {
  margin-top: 10px;
}
.section-title {
  font-size: 12px;
  letter-spacing: 0.08em;
  color: var(--ink-3);
  text-transform: uppercase;
  margin: 0 0 10px;
}

.counts-card {
  border: 1px solid var(--line);
  border-radius: var(--r-chip);
  padding: 12px 14px;
}
.count-line {
  display: grid;
  grid-template-columns: minmax(160px, 1fr) 60px;
  align-items: center;
  gap: 12px;
}
.count-frac {
  color: var(--ink);
  font-size: 13px;
  text-align: right;
}
.count-detail {
  color: var(--ink-3);
  font-size: 12px;
  margin: 8px 0 0;
}
.finish-hint {
  color: var(--ink-3);
  font-size: 12px;
  margin: 8px 0 0;
}
.legend {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 12px;
  margin-top: 8px;
  color: var(--ink-3);
  font-size: 11px;
}
.legend span {
  display: inline-flex;
  align-items: center;
  gap: 5px;
}
.dot {
  width: 8px;
  height: 8px;
  border-radius: 50%;
}
.dot--done {
  background: var(--done);
}
.dot--run {
  background: var(--run);
}
.dot--fail {
  background: var(--fail);
}
.dot--queue {
  background: var(--ink-3);
}

.jobs-table,
.todos {
  border: 1px solid var(--line);
  border-radius: var(--r-chip);
  overflow: hidden;
}
.jobs-head,
.job-row {
  display: grid;
  grid-template-columns: 130px minmax(180px, 1fr) 100px 100px 72px 80px;
  align-items: center;
  gap: 12px;
  padding: 9px 14px;
}
.jobs-head {
  background: var(--surface);
  border-bottom: 1px solid var(--line);
  color: var(--ink-3);
  font-size: 11px;
  letter-spacing: 0.06em;
  text-transform: uppercase;
}
.job-row {
  width: 100%;
  background: transparent;
  color: var(--ink);
  border: 0;
  border-bottom: 1px solid var(--line);
  text-align: left;
  font-size: 13px;
}
.job-row:last-child {
  border-bottom: none;
}
.job-row:hover,
.job-row:focus-visible {
  background: var(--surface);
}
.job-main {
  display: flex;
  flex-direction: column;
  min-width: 0;
}
.job-title {
  color: var(--ink);
  font-weight: 600;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.job-id {
  color: var(--accent);
  font-size: 11px;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.job-main:not(.job-main--titled) .job-id {
  font-size: 13px;
}
.job-dim {
  color: var(--ink-3);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.todo-item {
  border-bottom: 1px solid var(--line);
}
.todo-item:last-child {
  border-bottom: none;
}
.todo-row {
  display: grid;
  grid-template-columns: 22px minmax(160px, 1fr) auto auto auto auto auto;
  align-items: center;
  gap: 10px;
  padding: 9px 14px;
  font-size: 13px;
}
/* 标题列：标题 + assignee 徽标 + 行内动作（派发/编辑），动作右贴该列末尾。 */
.todo-main {
  display: flex;
  align-items: center;
  gap: 8px;
  min-width: 0;
}
.todo-assignee {
  flex: none;
  color: var(--accent);
  border: 1px solid var(--line);
  border-radius: var(--r-chip);
  padding: 1px 6px;
  font-size: 11px;
}
.todo-actions {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  margin-left: auto;
  flex: none;
}
.todo-dispatch,
.todo-detail,
.todo-edit-btn {
  background: transparent;
  color: var(--ink-3);
  border: 1px solid var(--line);
  border-radius: var(--r-chip);
  padding: 3px 8px;
  font-size: 12px;
}
.todo-dispatch:hover:not(:disabled),
.todo-detail:hover,
.todo-edit-btn:hover,
.todo-edit-btn--on {
  color: var(--accent);
  border-color: var(--accent);
}
.todo-dispatch:disabled {
  opacity: 0.55;
  cursor: default;
}
/* 派发前选 agent（没 assignee 的条目）：与 note 同缩进，贴在行下。 */
.todo-dispatch-form {
  display: flex;
  align-items: center;
  gap: 10px;
  padding: 0 14px 9px 46px;
}
.todo-dispatch-form .op-input {
  flex: 0 1 220px;
}
.dispatch-label {
  color: var(--ink-3);
  font-size: 11px;
  letter-spacing: 0.04em;
}
.todo-dispatch-error {
  margin: 0;
  padding: 0 14px 9px 46px;
  color: var(--fail);
  font-size: 12px;
  word-break: break-word;
}
/* 派发字段编辑面板：字段自动折行，保存/取消在末行。 */
.todo-edit {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(190px, 1fr));
  gap: 8px 12px;
  padding: 0 14px 12px 46px;
}
.edit-field {
  display: flex;
  flex-direction: column;
  gap: 4px;
  min-width: 0;
  color: var(--ink-3);
  font-size: 11px;
  letter-spacing: 0.04em;
}
.edit-check {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  color: var(--ink-3);
  font-size: 12px;
}
.edit-check input {
  accent-color: var(--accent);
}
.edit-actions {
  display: inline-flex;
  align-items: center;
  gap: 8px;
}
/* 状态下拉：安静的行内控件，按态着色（doing=run/done=done/skipped=queue） */
.todo-status {
  background: var(--sunken);
  color: var(--ink-3);
  border: 1px solid var(--line);
  border-radius: var(--r-chip);
  padding: 2px 6px;
  font-size: 11px;
}
.todo-status--doing {
  color: var(--run);
  border-color: var(--run);
}
/* ready = 已布防（有 assignee，等一次派发）：与 pending 的静默区分开。 */
.todo-status--ready {
  color: var(--accent);
  border-color: var(--accent);
}
.todo-status--done {
  color: var(--done);
}
.todo-status--skipped {
  color: var(--ink-3);
}
/* 打回过的条目（revision）：灰显且不可选，工作在接替项上。 */
.todo-status--revision {
  display: inline-block;
  color: var(--ink-3);
  opacity: 0.75;
  cursor: default;
}
.todo-duration {
  color: var(--ink);
  font-size: 11px;
}
.todo-note {
  margin: 0;
  padding: 0 14px 9px 46px;
  color: var(--ink-3);
  font-size: 12px;
  word-break: break-word;
  /* 不再需要 white-space: pre-line：换行由 MarkdownBlock 的 breaks 负责，
     保留它会把渲染出来的 HTML 源码换行当成额外换行。 */
}
/* 接续信息（gofer-rnp3）：与 note 同缩进的一小段；「未接续」是退回新会话的提醒，用 run 色。 */
.todo-continue {
  margin: 0;
  padding: 0 14px 9px 46px;
  color: var(--ink-3);
  font-size: 12px;
  word-break: break-word;
}
.todo-continue p {
  margin: 0;
}
.todo-continue--note {
  color: var(--run);
}
.edit-error {
  grid-column: 1 / -1;
  margin: 0;
  color: var(--fail);
  font-size: 12px;
  word-break: break-word;
}
.form-error {
  margin: 8px 0 0;
  color: var(--fail);
  font-size: 12px;
  word-break: break-word;
}
.todo-row input {
  accent-color: var(--accent);
}
/* 标题兼做详情入口（issue gofer-5inz）：按钮化但保持原来的文字样式。 */
.todo-title {
  color: var(--ink);
  word-break: break-word;
  background: none;
  border: none;
  padding: 0;
  font: inherit;
  text-align: left;
  cursor: pointer;
}
.todo-title:hover {
  text-decoration: underline;
}
.todo-title--done {
  color: var(--ink-3);
  text-decoration: line-through;
}
.todo-job {
  background: transparent;
  color: var(--accent);
  border: 1px solid var(--line);
  border-radius: var(--r-chip);
  padding: 3px 8px;
  font-size: 12px;
}
.todo-job:hover {
  border-color: var(--accent);
}
/* 最近一次 job 的交付：PR 链接（新标签页）与「交付失败」醒目提示。 */
.todo-delivery {
  display: inline-flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px;
}
.todo-pr {
  color: var(--accent);
  border: 1px solid var(--line);
  border-radius: var(--r-chip);
  padding: 3px 8px;
  font-size: 12px;
  text-decoration: none;
  white-space: nowrap;
}
.todo-pr:hover {
  border-color: var(--accent);
}
.todo-delivery-failed {
  color: var(--fail);
  border: 1px solid var(--fail);
  border-radius: var(--r-chip);
  padding: 3px 8px;
  font-size: 12px;
  white-space: nowrap;
}
/* 最近一次 job 还在跑（非终态）：链接带脉冲，行内一眼看到「派出去了、还在跑」。 */
.todo-job--live {
  color: var(--run);
  border-color: var(--run);
  animation: todo-job-live 1.6s ease-in-out infinite;
}
@keyframes todo-job-live {
  0%,
  100% {
    opacity: 1;
  }
  50% {
    opacity: 0.55;
  }
}
@media (prefers-reduced-motion: reduce) {
  .todo-job--live {
    animation: none;
  }
}
.op-form {
  display: flex;
  align-items: center;
  gap: 10px;
  margin-top: 10px;
}
.op-input {
  min-width: 0;
  flex: 1;
  background: var(--surface);
  color: var(--ink);
  border: 1px solid var(--line);
  border-radius: var(--r-chip);
  padding: 6px 8px;
  font-size: 12px;
  outline: none;
}
.op-input:focus {
  border-color: var(--accent);
}
.empty {
  padding: 18px 14px;
  text-align: center;
  color: var(--ink-3);
  font-size: 12px;
}
.pager {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: var(--s1);
  margin-top: var(--s3);
  font-size: var(--fs-sm);
}
.pager-count {
  color: var(--ink-3);
  margin-right: var(--s2);
  font-size: var(--fs-xs);
}
.page-btn {
  border: 1px solid var(--line);
  border-radius: var(--r-ctl);
  background: transparent;
  color: var(--ink);
  padding: 3px 9px;
  font: inherit;
  font-size: var(--fs-xs);
  min-width: 30px;
  min-height: 30px;
}
.page-btn--on {
  background: var(--accent);
  border-color: var(--accent);
  color: var(--accent-ink);
  font-weight: 600;
}
.page-btn:disabled {
  opacity: 0.4;
  cursor: not-allowed;
}
.pager-gap {
  color: var(--ink-3);
}

.loading {
  color: var(--ink-3);
  font-size: 13px;
  padding: 18px 0;
}

.cbar {
  display: flex;
  width: 100%;
  height: 10px;
  overflow: hidden;
  border: 1px solid var(--line);
  border-radius: var(--r-chip);
  background: var(--sunken);
}
.seg {
  height: 100%;
  min-width: 2px;
}
.seg--done {
  background: var(--done);
}

@media (max-width: 780px) {
  .detail-head,
  .head-status,
  .op-form {
    align-items: flex-start;
    flex-direction: column;
  }
  .jobs-head {
    display: none;
  }
  /* 窄屏一条 job 压成三行：状态 + agent·runner·开始·耗时 / 标题 / id */
  .job-row {
    grid-template-columns: minmax(0, 1fr) auto auto auto auto;
    grid-template-areas:
      "status agent runner start dur"
      "main main main main main";
    gap: 2px 0;
    padding: 7px 10px;
  }
  .job-status { grid-area: status; min-width: 0; }
  .job-main { grid-area: main; }
  .job-agent { grid-area: agent; }
  .job-runner { grid-area: runner; }
  .job-start { grid-area: start; }
  .job-dur { grid-area: dur; }
  .job-row .job-dim { font-size: 11px; }
  .job-runner::before,
  .job-start::before,
  .job-dur::before {
    content: " · ";
    white-space: pre;
    opacity: 0.6;
  }
  .todo-row {
    grid-template-columns: 22px 1fr auto;
  }
  .todo-status,
  .todo-duration,
  .todo-job-count,
  .todo-job,
  .todo-delivery {
    grid-column: 2 / -1;
    justify-self: start;
  }
  .todo-note,
  .todo-continue,
  .todo-dispatch-form,
  .todo-dispatch-error,
  .todo-edit {
    padding-left: 14px;
  }
  .todo-dispatch-form,
  .edit-actions {
    align-items: flex-start;
    flex-direction: column;
  }
}
@media (max-width: 760px) {
  .handoff-head {
    flex-direction: column;
    gap: 8px;
  }
  .handoff-controls {
    width: 100%;
    justify-content: flex-start;
  }
  .handoff-version-select {
    min-width: 0;
    flex: 1 1 100%;
    order: -1;
  }
}

@media (max-width: 760px) {
  /* 一行工具栏：≤780px 的规则把头部改成了纵向，这里改回横向、左对齐，放不下时横滑。 */
  .detail-head {
    flex-direction: row;
    flex-wrap: nowrap;
    justify-content: flex-start;
    align-items: center;
    gap: 6px;
    overflow-x: auto;
    padding-bottom: 2px;
  }
  .detail-head > .back,
  .head-status,
  .board-btn,
  .view-switch {
    flex: none;
  }
  /* 切换在待办标题右侧：手机上允许换行并给足点按目标（≥40px）。 */
  .todos-head .view-switch {
    margin-left: auto;
  }
  .todos-head .view-btn {
    min-height: 40px;
    padding: 0 12px;
  }
  .head-status {
    flex-direction: row;
    align-items: center;
    gap: 6px;
    flex-wrap: nowrap;
  }
  .status-actions {
    flex-wrap: nowrap;
    gap: 5px;
  }
  .more-actions {
    display: block;
    position: relative;
  }
  .more-actions > summary {
    display: block;
    cursor: pointer;
  }
  .more-actions-menu {
    display: none;
    position: absolute;
    z-index: 4;
    top: calc(100% + 5px);
    right: 0;
    min-width: 132px;
    padding: 6px;
    background: var(--surface);
    border: 1px solid var(--line);
    border-radius: var(--r-chip);
    box-shadow: 0 8px 20px rgba(0,0,0,.3);
  }
  .more-actions[open] .more-actions-menu {
    display: flex;
    flex-direction: column;
    gap: 5px;
  }
  .more-actions-menu .status-action,
  .more-actions-menu .board-btn {
    width: 100%;
    text-align: left;
  }
  .status-action,
  .board-btn,
  .view-btn,
  .back {
    padding: 4px 7px;
    white-space: nowrap;
  }
  .plan-title {
    font-size: 16px;
  }
  .head-card {
    padding: 12px;
  }
  .meta-row {
    grid-template-columns: minmax(70px, 82px) minmax(0, 1fr);
  }
}
</style>
