<script setup lang="ts">
// Job 详情：getJob 填头部；非终态走 SSE 回放+跟随，终态日志走 HTTP 按行分页。
//  - SSE from 仅用于断线重连（已收 stdout 字节数）。
//  - status 事件回填头部/徽标/耗时；end/终态停 live；非终态（可取消的）显示 cancel。
import { runnerLabel } from '../utils/runnerDisplay'
import { canCancelJob } from '../utils/jobCancel'
import { DIR_LOCK_HINT, parseLockPaths } from '../utils/lockPaths'
import { deliveryLink, deliveryModeLabel, deliveryText } from '../utils/delivery'
import { computed, nextTick, onMounted, onUnmounted, ref, watch } from 'vue'
import { ChevronDown, ChevronRight } from '@lucide/vue'
import Icon from '../ui/Icon.vue'
import { useRoute, useRouter } from 'vue-router'
import { marked } from 'marked'
import DOMPurify from 'dompurify'
import StatusPill from '../ui/StatusPill.vue'
import { jobStatusTitle } from '../utils/statusText'
import { useWhoami } from '../store/whoami'
import Signal from '../components/Signal.vue'
import UncommittedBadge from '../components/UncommittedBadge.vue'
import LogTape from '../components/LogTape.vue'
import Tabs from '../ui/Tabs.vue'
import Composer from '../ui/Composer.vue'
import BackLink from '../ui/BackLink.vue'
import { queryWithTab, type TabItem } from '../ui/tabs'
import { JOB_TAB, jobTabForStatus } from '../utils/jobsLayout'
import { t } from '../i18n'
import InteractionCard from '../components/InteractionCard.vue'
import ConversationTimeline from '../components/ConversationTimeline.vue'
import CommentThread from '../components/CommentThread.vue'
import FilePreview from '../components/FilePreview.vue'
import ReviewPanel from '../components/ReviewPanel.vue'
import ApprovalPanel from '../components/ApprovalPanel.vue'
// 自报终态与诊断（计划 R9 / R10 / R12）：两个子组件各自拿去数据，详情页只接线。
import JobSelfResult from '../components/JobSelfResult.vue'
import JobDiagnosis from '../components/JobDiagnosis.vue'
import JobPreviews from '../components/JobPreviews.vue'
import MergeDialog from '../components/MergeDialog.vue'
import RefsPanel from '../components/RefsPanel.vue'
import AttachTerminal from '../components/AttachTerminal.vue'
import {
  answerInteraction,
  cancelJob,
  deleteJob,
  saySessionJob,
  endSessionJob,
  downloadArtifact,
  downloadPtyRecording,
  fetchArtifactBlob,
  fetchDiffText,
  fetchJobLog,
  getInteractions,
  getJob,
  getJobWorktree,
  deliverJob,
  getJobDetail,
  listArtifacts,
  listDeliveries,
  listEvents,
  listJobs,
  listPtySessions,
  listRetries,
  listWakeups,
  patchJobTitle,
  puntInteraction,
  resumeJob,
  queueFollowUp,
  getWorkflow,
  createWakeup,
  deleteWakeup,
  setWakeupEnabled,
} from '../api/client'
import { getAgentsCached, getMetaCached, onMetaInvalidated } from '../api/metaCache'
import { detailIncludes, showJobMessages } from '../utils/jobDetailInclude'
import { createLiveTopic, type LiveTopicHandle } from '../utils/useLiveTopic'
import { MAX_STDERR_BUFFER_BYTES, appendCappedWithStats, streamJob } from '../api/sse'
import { fmtDuration, jobDurationSec, toUnixSec } from '../api/time'
import { eventDetailText, eventIcon, eventLabel } from '../utils/eventMeta'
import { fanNameForJob, jobWorkflowLabel } from '../utils/workflowResult'
import { fmtJobTimeout, jobTimeoutClampNote, jobTimeoutTitle } from '../utils/jobTimeout'
import { wrapUpText } from '../utils/wrapUpDisplay'
import { jobMessageEntries, type ConversationEntry } from '../utils/conversationTimeline'
import { normalizeJobTitle } from '../utils/jobTitle'
import { stripAnsi } from '../utils/logRender'
import { agentBudgetExhausted, agentBudgetLine, budgetLine, shortSha, usageLine, verifyClass, verifyLabel } from '../utils/jobOutcome'
import { createPoller } from '../utils/poller'
import { attachQuery, resumeChoices, resumePromptNeed, type ResumeChoice, type ResumeMode } from '../utils/resumeChoice'
import { fromSessionChoice, fromSessionQuery, type FromSessionSource } from '../utils/fromSession'
import { continueThread } from '../utils/sessionContinue'
import { acpThreadLink } from '../utils/acpThreads'
import { sessionRunnerBlock } from '../utils/runnerChoice'
import { isTerminalStatus, mergeAvailability } from '../utils/compare'
import { decisionText } from '../utils/approval'
import { canReviewJob } from '../utils/reviewGate'
import type {
  AgentInfo,
  Comment,
  JobDetailResp,
  MetaResp,
  Artifact,
  WorktreeStatus,
  Delivery,
  Interaction,
  Job,
  JobCommit,
  JobEvent,
  JobMessage,
  JobStatus,
  JobUsage,
  JobVerify,
  JobXfer,
  JobXferCollected,
  JobXferSkipped,
  JobXferUpload,
  LogStream,
  PtySession,
  Retry,
  SSEEvent,
  SSEInteractionData,
  SSEJobEventData,
  SSELogData,
  SSELogRotatedData,
  Wakeup,
  WakeupKind,
} from '../api/types'

// embedded：被任务详情宿主页（JobsView）并排嵌入时为 true——此时不显示返回列表的链接
// （列表就在左边），页头只保留任务自身的操作。
const props = defineProps<{ id: string; embedded?: boolean }>()
const route = useRoute()
// 删除他人的 job 记录需要 job.delete.others（自己的不需要）；没有就不摆「删除记录」。
// 只读身份（调用方上限 read_only）时写入口一律不摆；审阅按钮另按 canReviewJob 判（见 utils/reviewGate）。
const { can, readOnly, whoami } = useWhoami()
const router = useRouter()

const job = ref<Job | null>(null)
const editingTitle = ref(false)
const titleDraft = ref('')
const savingTitle = ref(false)
const stdout = ref('')
const stderr = ref('')
const stdoutLines = ref(0)
const stderrLines = ref(0)
const stdoutAppend = ref<{ seq: number; text: string } | null>(null)
const stderrAppend = ref<{ seq: number; text: string } | null>(null)
const stdoutReset = ref(0)
const stderrReset = ref(0)
const headError = ref('')
const streamError = ref('')
const cancelling = ref(false)
const deleting = ref(false)
const sessionMessage = ref('')
const sessionBusy = ref(false)
const sessionError = ref('')
const LOG_PAGE_SIZE = 200

interface LogPageState {
  offset: number
  total: number
  loading: boolean
}

const logPages = ref<Record<LogStream, LogPageState>>({
  stdout: { offset: 0, total: 0, loading: false },
  stderr: { offset: 0, total: 0, loading: false },
})

// 运行中交互：按 id upsert（SSE interaction 事件 + answer 返回回填）
const interactions = ref<Map<string, Interaction>>(new Map())
// 每张卡的提交态（防重复提交）
const submittingIds = ref<Set<string>>(new Set())
// 单条交互作答失败文案（按 id）
const interactionErrors = ref<Map<string, string>>(new Map())

function upsertInteraction(it: Interaction): void {
  // 重新赋值 new Map 触发响应式
  const next = new Map(interactions.value)
  next.set(it.id, it)
  interactions.value = next
}

function setInteractionSubmitting(iid: string, submitting: boolean): void {
  const next = new Set(submittingIds.value)
  if (submitting) {
    next.add(iid)
  } else {
    next.delete(iid)
  }
  submittingIds.value = next
}

function clearInteractionError(iid: string): void {
  if (!interactionErrors.value.has(iid)) {
    return
  }
  const next = new Map(interactionErrors.value)
  next.delete(iid)
  interactionErrors.value = next
}

function setInteractionError(iid: string, message: string): void {
  interactionErrors.value = new Map(interactionErrors.value).set(iid, message)
}

async function refreshInteractions(): Promise<void> {
  const resp = await getInteractions(props.id)
  interactions.value = new Map(
    (resp.interactions ?? []).map((it) => [it.id, it]),
  )
}

// ── 事件时间线（E13）──────────────────────────────────────────────
// append-only 生命周期事件，按 seq 去重有序。初始 listEvents 拉全量 + SSE event
// 帧增量 append（seq 已存在则跳过，保证幂等且不依赖到达顺序）。
const timelineSeqs = new Set<number>()
const timelineEvents = ref<JobEvent[]>([])

const sessionIDSource = computed(() => {
  if (!job.value?.interactive || !job.value.session_id) return ''
  let fromStore = false
  for (const captured of timelineEvents.value) {
    if (captured.type !== 'job.session_captured' || !captured.detail) continue
    try {
      const source = (JSON.parse(captured.detail) as { source?: string }).source
      if (source === 'pty') return t('jobs.detail.sessionSource.pty')
      if (source === 'store') fromStore = true
    } catch { /* older or malformed event detail */ }
  }
  if (fromStore) return t('jobs.detail.sessionSource.store')
  return job.value.resumed_from ? t('jobs.detail.sessionSource.resumed') : t('jobs.detail.sessionSource.prealloc')
})

function addTimelineEvent(ev: JobEvent): void {
  if (timelineSeqs.has(ev.seq)) {
    return
  }
  timelineSeqs.add(ev.seq)
  // 二分插入保持 seq 升序（事件量小，splice 足够；不依赖到达顺序）。
  const arr = timelineEvents.value
  let lo = 0
  let hi = arr.length
  while (lo < hi) {
    const mid = (lo + hi) >> 1
    if (arr[mid].seq < ev.seq) {
      lo = mid + 1
    } else {
      hi = mid
    }
  }
  const next = arr.slice()
  next.splice(lo, 0, ev)
  timelineEvents.value = next
}

// MCP-05 阶段 B（S4）：leader job 的身份只在 tags 上（`leader` + `leader_round:<n>`），
// 配合 job.plan_id 就够渲染徽标 —— 不需要新接口。普通 job 两个都为空，整行不渲染。
const isLeaderJob = computed(() => (job.value?.tags ?? []).includes('leader'))
const leaderRound = computed<number | null>(() => {
  const tag = (job.value?.tags ?? []).find((t) => t.startsWith('leader_round:'))
  if (!tag) {
    return null
  }
  const n = Number(tag.slice('leader_round:'.length))
  return Number.isFinite(n) ? n : null
})

// 待应答（pending），按 created_at 升序排队作答
const pendingInteractions = computed<Interaction[]>(() =>
  Array.from(interactions.value.values())
    .filter((it) => it.status === 'pending')
    .sort((a, b) => a.created_at - b.created_at),
)

// 已应答（answered），按 created_at 升序，折叠淡化展示
const answeredInteractions = computed<Interaction[]>(() =>
  Array.from(interactions.value.values())
    .filter((it) => it.status === 'answered')
    .sort((a, b) => a.created_at - b.created_at),
)

async function onAnswer(iid: string, value: string): Promise<void> {
  if (submittingIds.value.has(iid)) {
    return
  }
  // 标记 submitting + 清旧错误
  setInteractionSubmitting(iid, true)
  clearInteractionError(iid)
  try {
    const updated = await answerInteraction(props.id, iid, value)
    // 乐观回填（SSE answered 事件也会回填，幂等）
    upsertInteraction(updated)
  } catch (e) {
    const msg = e instanceof Error ? e.message : String(e)
    setInteractionError(iid, msg)
  } finally {
    setInteractionSubmitting(iid, false)
  }
}

async function onPunt(iid: string): Promise<void> {
  if (submittingIds.value.has(iid)) {
    return
  }
  setInteractionSubmitting(iid, true)
  clearInteractionError(iid)
  try {
    await puntInteraction(props.id, iid)
    await refreshInteractions()
  } catch (e) {
    const msg = e instanceof Error ? e.message : String(e)
    setInteractionError(iid, msg)
  } finally {
    setInteractionSubmitting(iid, false)
  }
}

// 终态集合（rejected = GATE-01 S3：人拒绝，与 failed 一样是终态，只是不会被自动重试/续投）
const TERMINAL: JobStatus[] = ['done', 'failed', 'cancelled', 'timeout', 'rejected']
function isTerminal(s: JobStatus | undefined): boolean {
  return s != null && TERMINAL.includes(s)
}

const status = computed<JobStatus>(() => job.value?.status ?? 'queued')
const live = computed(() => status.value === 'running' || status.value === 'awaiting_input' || status.value === 'recovering')
const sessionAlive = computed(() => !!job.value?.session && (status.value === 'running' || status.value === 'awaiting_input' || status.value === 'recovering'))
// 取消按钮（gofer-83fe）：排队中（queued / waiting_dir / recovering …）与待批、更新停靠等非终态
// 都能取消，口径由 canCancelJob 统一（服务端 cancel 允许的范围）；终态与 needs_review 不给。
// 用 job.value?.status 而不是 status：job 还没加载出来时不应出现按钮。
const canCancel = computed(() => canCancelJob(job.value?.status) && !readOnly.value)
const showCancel = computed(() => canCancel.value && !cancelling.value)
const canOpenTerminal = computed(
  () =>
    !!job.value?.interactive &&
    status.value === 'running' &&
    !!job.value?.can_attach,
)
const showTerminalButton = computed(
  () => !!job.value?.interactive && status.value === 'running',
)
// 头部 exit_code 仅在终态展示（运行中无意义）
const isTerminalView = computed(() => isTerminal(job.value?.status))
const stdoutCanLoadEarlier = computed(() => canLoadEarlier('stdout'))
const stderrCanLoadEarlier = computed(() => canLoadEarlier('stderr'))

// 实时秒级时钟（驱动 running 耗时刷新）
const nowSec = ref(Math.floor(Date.now() / 1000))
// F8：时钟也走 createPoller——后台标签页/失焦窗口里停表（不发请求，只是显示），
// 回到页面立刻校准一次。SSE 流本身的生命周期不动（设计明确）。
const clock = createPoller(() => {
  nowSec.value = Math.floor(Date.now() / 1000)
}, 1000)

const durationSec = computed(() => {
  if (!job.value) {
    return null
  }
  return jobDurationSec(job.value, nowSec.value)
})
const durationText = computed(() => fmtDuration(durationSec.value))
const timeoutText = computed(() => fmtJobTimeout(job.value?.timeout_sec))
const timeoutTitle = computed(() =>
  jobTimeoutTitle(job.value?.requested_timeout_sec, job.value?.timeout_sec),
)
// gofer-ea2i：请求时限被服务端上限截短时，在生效值旁边直接写出请求值与封顶的配置键
// （与 `gofer job show` 的 "(timeout 14400s clamped to 5400s by server.max_job_timeout_sec)"
// 同一口径）——只藏在 tooltip 里，调用方过滤输出后就看不到自己要求的是多少。
const timeoutClampText = computed(() =>
  jobTimeoutClampNote(
    job.value?.requested_timeout_sec,
    job.value?.timeout_sec,
    job.value?.timeout_limit_key,
    job.value?.timeout_limit_source,
  ),
)

// SSE 速率估算：滑动窗口内收到的 stdout/stderr 文本行数 / 时间 -> 行每秒
const recentLines = ref<Array<{ t: number; n: number }>>([])
const logRate = computed(() => {
  const cutoff = Date.now() - 4000
  const recent = recentLines.value.filter((r) => r.t >= cutoff)
  const lines = recent.reduce((a, r) => a + r.n, 0)
  return lines > 0 ? lines / 4 : 0
})

// 已累计接收的 stdout 字节数（按 UTF-8 字节计，用于断线重连 from）
const encoder = new TextEncoder()
let stdoutBytes = 0
// 与 stdoutBytes 对应的 stderr 续传偏移；带 tail 起流后以服务端帧里的 off 为准。
let stderrBytes = 0
// 运行中日志的起流行数（带 tail，不再全量回放）；「加载更早」把它放大后重连。
const LIVE_TAIL_LINES = 500
const LIVE_TAIL_STEP = 500
const LIVE_TAIL_MAX = 5000
const liveTail = ref(LIVE_TAIL_LINES)
// 本次起流收到的第一帧在文件里的起始偏移；> 0 说明前面还有更早的内容可加载。
const firstOff = ref<Record<LogStream, number | null>>({ stdout: null, stderr: null })

let abortCtrl: AbortController | null = null
let reconnectedOnce = false
let pendingStdout = ''
let pendingStderr = ''
let logFlushHandle: number | null = null
let stdoutAppendSeq = 0
let stderrAppendSeq = 0

function flushPendingLogs(): void {
  logFlushHandle = null
  if (pendingStdout) {
    const text = pendingStdout
    const capped = appendCappedWithStats(stdout.value, text)
    stdout.value = capped.text
    stdoutLines.value += countLines(text) - capped.removedLines
    stdoutAppend.value = { seq: ++stdoutAppendSeq, text }
    pendingStdout = ''
  }
  if (pendingStderr) {
    const text = pendingStderr
    const capped = appendCappedWithStats(stderr.value, text, MAX_STDERR_BUFFER_BYTES)
    stderr.value = capped.text
    stderrLines.value += countLines(text) - capped.removedLines
    stderrAppend.value = { seq: ++stderrAppendSeq, text }
    pendingStderr = ''
  }
}

function scheduleLogFlush(): void {
  if (logFlushHandle !== null) return
  if (typeof window !== 'undefined' && typeof window.requestAnimationFrame === 'function') {
    logFlushHandle = window.requestAnimationFrame(flushPendingLogs)
  } else {
    logFlushHandle = window.setTimeout(flushPendingLogs, 200)
  }
}

function applyStatus(j: Job): void {
  // 合并字段（status 事件可能只带部分信息，但后端给的是完整 Job）
  job.value = { ...(job.value ?? {}), ...j } as Job
}

function onEvent(ev: SSEEvent): void {
  if (ev.type === 'status') {
    applyStatus(ev.data as Job)
    return
  }
  if (ev.type === 'log-rotated') {
    // 后端日志轮转：清空该 stream 的缓冲后续读新文件（不重置 stdoutBytes，
    // 它用于断线重连的 from offset，由后端 offset 语义对齐）。
    const d = ev.data as SSELogRotatedData
    pendingStdout = ''
    pendingStderr = ''
    if (d.stream === 'stderr') {
      stderr.value = ''
      stderrLines.value = 0
      stderrReset.value++
    } else {
      stdout.value = ''
      stdoutLines.value = 0
      stdoutReset.value++
    }
    return
  }
  if (ev.type === 'log') {
    const d = ev.data as SSELogData
    // 帧按到达顺序（= seq 顺序，单连接 TCP 有序）追加，并窗口化到字节上限：
    // 超大/高频日志只保留最近 N 字节，避免浏览器内存无界增长（C4 前端兜底）。
    const nbytes = encoder.encode(d.text).length
    if (firstOff.value[d.stream] === null && d.off != null) {
      firstOff.value = { ...firstOff.value, [d.stream]: Math.max(0, d.off - nbytes) }
    }
    if (d.stream === 'stdout') {
      pendingStdout += d.text
      stdoutBytes = d.off ?? stdoutBytes + nbytes
    } else {
      pendingStderr += d.text
      stderrBytes = d.off ?? stderrBytes + nbytes
    }
    scheduleLogFlush()
    const n = countLines(d.text)
    if (n > 0) {
      recentLines.value.push({ t: Date.now(), n })
      // 限制窗口大小
      if (recentLines.value.length > 200) {
        recentLines.value.splice(0, recentLines.value.length - 200)
      }
    }
    return
  }
  if (ev.type === 'interaction') {
    const d = ev.data as SSEInteractionData
    // action: open/answered/cancelled —— 统一按 id upsert（幂等）
    upsertInteraction(d.interaction)
    return
  }
  if (ev.type === 'event') {
    // E13 生命周期事件：按 seq 去重 append 到时间线（与初始 listEvents 合并）。
    addTimelineEvent(ev.data as SSEJobEventData)
    return
  }
  // end：无更多事件；终态由 status 事件回填，这里仅停 live 由 status 决定
}

function countLines(text: string): number {
  if (!text) {
    return 0
  }
  let c = 0
  for (const ch of text) {
    if (ch === '\n') {
      c++
    }
  }
  return c
}

// startStream：首次连接带 tail（只回放末尾若干行）；重连（from 给定）沿用字节偏移、不再带 tail。
async function startStream(from?: number, stderrFrom?: number): Promise<void> {
  const ctrl = new AbortController()
  abortCtrl = ctrl
  const resume = from !== undefined
  try {
    await streamJob(props.id, {
      from: resume ? from : undefined,
      stderrFrom: resume ? stderrFrom : undefined,
      tail: resume ? undefined : liveTail.value,
      signal: ctrl.signal,
      onEvent,
    })
    // 流正常结束：若非终态且未重连过 -> 自动用 from 重连一次
    if (!isTerminal(job.value?.status) && !reconnectedOnce) {
      reconnectedOnce = true
      void startStream(stdoutBytes, stderrBytes)
    }
  } catch (e) {
    if (ctrl.signal.aborted) {
      return
    }
    // 异常结束：非终态自动重连一次，再失败提示手动重连
    if (!isTerminal(job.value?.status) && !reconnectedOnce) {
      reconnectedOnce = true
      void startStream(stdoutBytes, stderrBytes)
    } else {
      streamError.value = e instanceof Error ? e.message : String(e)
    }
  }
}

function manualReconnect(): void {
  streamError.value = ''
  reconnectedOnce = false
  void startStream(stdoutBytes, stderrBytes)
}

function logTextRef(stream: LogStream) {
  return stream === 'stdout' ? stdout : stderr
}

function canLoadEarlier(stream: LogStream): boolean {
  if (!isTerminalView.value) {
    // 运行中：起流是从末尾 tail 行开始的，前面还有内容（起始偏移 > 0）就能加载更早。
    return (firstOff.value[stream] ?? 0) > 0 && liveTail.value < LIVE_TAIL_MAX
  }
  const page = logPages.value[stream]
  return page.offset + LOG_PAGE_SIZE < page.total
}

async function loadTerminalLog(
  stream: LogStream,
  mode: 'initial' | 'earlier' | 'all',
): Promise<void> {
  const page = logPages.value[stream]
  if (page.loading) {
    return
  }
  page.loading = true
  streamError.value = ''
  try {
    const nextOffset = mode === 'earlier' ? page.offset + LOG_PAGE_SIZE : 0
    const resp = await fetchJobLog(props.id, stream, {
      lines: LOG_PAGE_SIZE,
      offset: nextOffset,
      full: mode === 'all',
    })
    const target = logTextRef(stream)
    if (mode === 'earlier') {
      target.value = resp.text + target.value
      if (stream === 'stdout') stdoutLines.value += countLines(resp.text)
      else stderrLines.value += countLines(resp.text)
      page.offset = resp.offset
    } else {
      target.value = resp.text
      if (stream === 'stdout') stdoutLines.value = countLines(resp.text)
      else stderrLines.value = countLines(resp.text)
      if (stream === 'stdout') stdoutReset.value++
      else stderrReset.value++
      page.offset = mode === 'all' ? resp.total : resp.offset
    }
    page.total = resp.total
  } catch (e) {
    streamError.value = e instanceof Error ? e.message : String(e)
  } finally {
    page.loading = false
  }
}

async function loadTerminalLogs(): Promise<void> {
  await Promise.all([
    loadTerminalLog('stdout', 'initial'),
    loadTerminalLog('stderr', 'initial'),
  ])
}

// 运行中「加载更早 / 全部加载」：放大 tail 行数后重连。重连是原子的（清空缓冲、
// 服务端按新 tail 重放并带回绝对偏移），不会和实时追加的行重复或丢行。
function reloadLiveTail(lines: number): void {
  liveTail.value = Math.min(lines, LIVE_TAIL_MAX)
  if (abortCtrl) {
    abortCtrl.abort()
    abortCtrl = null
  }
  pendingStdout = ''
  pendingStderr = ''
  stdout.value = ''
  stderr.value = ''
  stdoutLines.value = 0
  stderrLines.value = 0
  stdoutBytes = 0
  stderrBytes = 0
  firstOff.value = { stdout: null, stderr: null }
  stdoutReset.value++
  stderrReset.value++
  reconnectedOnce = false
  void startStream()
}

function onLoadEarlier(stream: LogStream): void {
  if (!isTerminalView.value) {
    reloadLiveTail(liveTail.value + LIVE_TAIL_STEP)
    return
  }
  void loadTerminalLog(stream, 'earlier')
}

function onLoadAll(stream: LogStream): void {
  if (!isTerminalView.value) {
    reloadLiveTail(LIVE_TAIL_MAX)
    return
  }
  void loadTerminalLog(stream, 'all')
}

// session 续跑：仅对有 session_id 的 job 可用。续投新 job（同会话、继承 plan_id），跳新 job。
const showResumeForm = ref(false)
// session_id 行的「继续会话 / 从此会话新开」与续接表单都是写入口（提交新 job）。
const canResume = computed(() => !readOnly.value)
const resumePrompt = ref('')
// 续接的目录锁（gofer-jkd2）：留空 = 继承源 job 的锁声明。cwd 不能改（ACP session/load
// 必须在同一 cwd），所以这里只给「缩小或改锁」一个入口。
const resumeLockPaths = ref('')
const resuming = ref(false)
const resumeError = ref('')
// ACP job 的「继续会话」开持续会话、停在等待输入，第一句话选填；批处理 cli job
// 的续跑仍需一条指令（后端也拒绝空指令），所以要区分 agent 类型。
const agentTypes = ref<Record<string, string>>({})
const agentInfos = ref<AgentInfo[]>([])
const resumeMeta = ref<MetaResp | null>(null)
// Q1：agents / meta 走模块级缓存（多个页面共用一份）；推送的 meta 失效通知到来时重取。
function loadAgentsMeta(): void {
  void getAgentsCached()
    .then((r) => {
      agentInfos.value = r.agents ?? []
      agentTypes.value = Object.fromEntries((r.agents ?? []).map((a) => [a.key, a.type]))
    })
    .catch(() => {})
  void getMetaCached()
    .then((m) => {
      resumeMeta.value = m
    })
    .catch(() => {})
}
// 只在「继续会话」表单打开时才取（冷启动打开详情页不为它多发两个请求）；取过之后，meta 失效通知
// 到来时再刷新一次。
let agentsMetaLoaded = false
watch(showResumeForm, (open) => {
  if (open) {
    agentsMetaLoaded = true
    loadAgentsMeta()
  }
})
const offMetaInvalidated = onMetaInvalidated(() => {
  if (agentsMetaLoaded) loadAgentsMeta()
})
const resumeIsAcp = computed(() => !!job.value && agentTypes.value[job.value.agent] === 'acp-agent')
// 「接着聊」（R14）：已结束的 ACP 会话一键续接（与工作台 / 历史页同一个 helper：新开持续
// 会话、session/load 后停在等待输入）。
const continuing = ref(false)
const canContinue = computed(
  () => !!job.value && resumeIsAcp.value && isTerminalView.value && !!job.value.session_id && canResume.value,
)
async function continueEndedJob(): Promise<void> {
  if (continuing.value || !job.value) return
  continuing.value = true
  resumeError.value = ''
  try {
    const next = await continueThread({ latest_job_id: job.value.id })
    if (next.session_id) {
      void router.push(acpThreadLink(`s:${next.session_id}`))
    } else {
      void router.push(`/jobs/${encodeURIComponent(next.id)}`)
    }
  } catch (e) {
    resumeError.value = e instanceof Error ? e.message : String(e)
  } finally {
    continuing.value = false
  }
}
// 续接方式（按原样 / 持续交互 ACP / PTY 终端 / 批处理续投）：能力来自 /v1/agents，
// 不可用的方式灰显并写原因；选中的方式决定 mode 与（同族）目标 agent。
const resumeMode = ref<ResumeMode>('')
// 续接载体（exec）的真实 agent 记在 resume_agent 上。
const resumeSrcAgent = computed(() => job.value?.resume_agent || job.value?.agent || '')
const resumeChoiceList = computed<ResumeChoice[]>(() => {
  if (!job.value) return []
  const meta = resumeMeta.value
  const runner = meta?.runners.find((r) => r.name === job.value?.runner)
  const proj = meta?.projects.find((p) => p.key === job.value?.project_key)
  return resumeChoices(
    { agent: resumeSrcAgent.value, interactive: !!job.value.interactive },
    agentInfos.value,
    {
      runnerSessionOk: runner ? !sessionRunnerBlock(runner, meta?.workers ?? []) : undefined,
      projectAllowsInteractive: proj?.allow_interactive,
    },
  )
})
// 「从此会话新开」（gofer-ldmp）：已结束且有 session_id 的 job，带 from_session 打开新建表单。
// 能力判断要 /v1/agents（模块级缓存）：job 进入终态且有 session_id 时才取，冷启动的运行中 job 不多发请求。
watch(
  () => !!job.value?.session_id && isTerminalView.value,
  (need) => {
    if (need && !agentsMetaLoaded) {
      agentsMetaLoaded = true
      loadAgentsMeta()
    }
  },
  { immediate: true },
)
const fromSessionSrc = computed<FromSessionSource>(() => ({
  agent: resumeSrcAgent.value,
  sessionId: job.value?.session_id,
  project: job.value?.project_key,
  runner: job.value?.runner,
  cwd: job.value?.cwd,
}))
const fromSessionPick = computed(() => fromSessionChoice(fromSessionSrc.value, agentInfos.value))
function openFromSession(): void {
  const c = fromSessionPick.value
  if (c.disabled) return
  void router.push({ path: '/new', query: fromSessionQuery(fromSessionSrc.value, c) })
}
const selectedResumeChoice = computed(() => resumeChoiceList.value.find((c) => c.value === resumeMode.value))
const resumePromptNeedKind = computed(() =>
  resumePromptNeed(resumeMode.value, !!job.value?.interactive, resumeIsAcp.value),
)
const resumeNeedsPrompt = computed(() => resumePromptNeedKind.value === 'required')
const resumeHidesPrompt = computed(() => resumePromptNeedKind.value === 'none')
const resumeButtonLabel = computed(() => {
  switch (resumeMode.value) {
    case 'session': return t('jobs.detail.resume.session')
    case 'interactive': return t('jobs.detail.resume.interactive')
    case 'batch': return t('jobs.detail.resume.batch')
    default: return job.value?.interactive ? t('jobs.detail.resume.interactive') : (resumeIsAcp.value ? t('jobs.detail.resume.session') : t('jobs.detail.resume.batch'))
  }
})

async function doResume(): Promise<void> {
  if (resuming.value) return
  resuming.value = true
  resumeError.value = ''
  try {
    const choice = selectedResumeChoice.value
    const newJob = await resumeJob(props.id, resumeHidesPrompt.value ? '' : resumePrompt.value, {
      mode: resumeMode.value,
      agent: choice?.agent,
      lockPaths: parseLockPaths(resumeLockPaths.value),
    })
    resumePrompt.value = ''
    showResumeForm.value = false
    // 是否自动接入终端（?attach=1，上面 route.query.attach 已有处理）看**返回的新 job**：
    // 选了 PTY 终端、或交互源按原样续接，新 job 才是 pty。
    const q = attachQuery(newJob)
    void router.push(`/jobs/${encodeURIComponent(newJob.id)}${q}`)
  } catch (e) {
    resumeError.value = e instanceof Error ? e.message : String(e)
  } finally {
    resuming.value = false
  }
}

const followUpPrompt = ref('')
const followUpReviewEach = ref(false)
const followUpBusy = ref(false)
const followUpError = ref('')
const followUps = ref<Array<{ id: number; prompt: string; status: string; review_each?: boolean }>>([])
async function submitFollowUp(): Promise<void> {
  if (!job.value || !followUpPrompt.value.trim() || followUpBusy.value) return
  followUpBusy.value = true
  followUpError.value = ''
  try {
    const item = await queueFollowUp(job.value.id, followUpPrompt.value, followUpReviewEach.value)
    followUps.value.push(item)
    followUpPrompt.value = ''
  } catch (e) { followUpError.value = e instanceof Error ? e.message : String(e) }
  finally { followUpBusy.value = false }
}

// 会话链：同 session_id 的全部 job（含本 job）。resume 复用源 job 的 session_id，
// 故一条 resume 链共享同一 sid。后端无 parent_job_id，链内顺序按 started_at 升序还原。
const sessionJobs = ref<Job[]>([])
const sessionJobsOpen = ref(false)

// 「消息」区（gofer-chd9）：服务端在详情聚合里带回发给 agent 的消息（首条 prompt +
// 会话每轮 say）与 agent 回复摘要，按时间升序。只展示，不编辑。
const messages = ref<JobMessage[]>([])

function messageRoleLabel(role: JobMessage['role']): string {
  return role === 'agent' ? t('jobs.detail.msg.agent') : t('jobs.detail.msg.toAgent')
}

// 「消息」区改用统一的对话时间线（R12）：人的消息也走 markdown，注入规则折成一行。
// 别的轮次的消息才给可点 id（本 job 的不重复显示）。
const messageEntries = computed<ConversationEntry[]>(() => jobMessageEntries(
  messages.value.map((message) => ({
    ...message,
    job_id: message.job_id === job.value?.id ? undefined : message.job_id,
  })),
  { user: messageRoleLabel('user'), agent: messageRoleLabel('agent') },
  (at) => fmtTime(at),
))

async function loadSessionJobs(): Promise<void> {
  const sid = job.value?.session_id
  if (!sid) return
  try {
    const resp = await listJobs({ session: sid, limit: 50 })
    sessionJobs.value = [...resp.jobs].sort((a, b) => a.started_at - b.started_at)
  } catch {
    sessionJobs.value = []  // 链表是增强信息，拉取失败静默降级，不打断详情页
  }
}

// 人工验收（GATE-01 S3 + REV-01）：验收面板是一个独立组件（五个页签 + 底部裁决条），
// 出现时机 = 待裁决（needs_review）、已拒绝（rejected）或按要求验收且已完成（done +
// require_review，此时面板只读地回显 reviewed_by/at/note）。裁决与跳转由面板回传。
const showReviewPanel = computed<boolean>(() => {
  const j = job.value
  if (!j) {
    return false
  }
  if (j.status === 'needs_review' || j.status === 'rejected') {
    return true
  }
  return j.status === 'done' && !!j.require_review
})

// 待批面板（gofer-9b1b）：仅 awaiting_approval 时显示在页首。批准 / 拒绝成功后面板交回最新
// job：批准 → queued，重新起流跟随日志；拒绝 → cancelled，按终态补拉（日志为空，命令没跑）。
const showApprovalPanel = computed<boolean>(() => job.value?.status === 'awaiting_approval')
const holdDecision = computed(() => decisionText(job.value?.hold))

// 验收 / 批准的显示规则（后端 E4 为准，界面只决定摆不摆按钮）：
// 只读身份、没有 job.review（他人还要 job.review.others）、受限调用方审自己的 job 都不摆，
// 并在原位置给一行灰字说明原因；面板本身（验收材料、批准理由）照常可看。
const reviewGate = computed(() => canReviewJob(whoami.value, job.value))
const reviewBlockedReason = computed(() => reviewGate.value.reason)

function restartStreamAfterHold(): void {
  if (abortCtrl) {
    abortCtrl.abort()
    abortCtrl = null
  }
  streamError.value = ''
  reconnectedOnce = false
  void startStream()
}

function onHoldDecided(j: Job): void {
  applyStatus(j)
  if (isTerminal(j.status)) {
    void refreshDetail()
    return
  }
  restartStreamAfterHold()
}

// reject 勾了「自动续投」时后端另起一个 job：跳过去继续盯（与旧验收卡同行为）。
function onReviewResumed(jobId: string): void {
  void router.push(`/jobs/${encodeURIComponent(jobId)}`)
}

async function doCancel(): Promise<void> {
  cancelling.value = true
  try {
    const j = await cancelJob(props.id)
    // 乐观：以返回回填；最终终态以后续 status 事件为准
    applyStatus(j)
  } catch (e) {
    cancelling.value = false
    streamError.value = e instanceof Error ? e.message : String(e)
  }
}

async function doDelete(): Promise<void> {
  if (!job.value || !isTerminalView.value || deleting.value) return
  if (!window.confirm(t('jobs.detail.deleteConfirm'))) return
  deleting.value = true
  try {
    await deleteJob(props.id)
    await router.push('/jobs')
  } catch (err) {
    headError.value = err instanceof Error ? err.message : String(err)
  } finally {
    deleting.value = false
  }
}

async function doSessionSay(): Promise<void> {
  const message = sessionMessage.value.trim()
  if (!message || sessionBusy.value || status.value !== 'awaiting_input') return
  sessionBusy.value = true
  sessionError.value = ''
  try {
    applyStatus(await saySessionJob(props.id, message))
    sessionMessage.value = ''
    // 刚发出的这句会先落进 job 的 ACP 记录（prompt 事件），再拉一次详情就能在「消息」
    // 区看到它（gofer-chd9）。
    void refreshDetail()
  } catch (e) {
    sessionError.value = e instanceof Error ? e.message : String(e)
  } finally {
    sessionBusy.value = false
  }
}

function onSessionMessageKeydown(event: KeyboardEvent): void {
  if (event.key === 'Enter' && (event.ctrlKey || event.metaKey)) {
    event.preventDefault()
    void doSessionSay()
  }
}

async function doSessionEnd(): Promise<void> {
  if (sessionBusy.value || !sessionAlive.value || job.value?.session_ending) return
  sessionBusy.value = true
  sessionError.value = ''
  try {
    applyStatus(await endSessionJob(props.id))
  } catch (e) {
    sessionError.value = e instanceof Error ? e.message : String(e)
  } finally {
    sessionBusy.value = false
  }
}

function beginTitleEdit(): void {
  titleDraft.value = job.value?.title ?? ''
  editingTitle.value = true
}

function cancelTitleEdit(): void {
  editingTitle.value = false
  titleDraft.value = ''
}

async function saveTitle(): Promise<void> {
  if (!job.value || savingTitle.value) return
  savingTitle.value = true
  try {
    job.value = { ...job.value, ...(await patchJobTitle(props.id, normalizeJobTitle(titleDraft.value))) }
    cancelTitleEdit()
  } catch (e) {
    headError.value = e instanceof Error ? e.message : String(e)
  } finally {
    savingTitle.value = false
  }
}

// Z4：worktree「合并到基线」。job 结束后才可合并；远程 runner 灰显并说明。合并状态实时探测。
const wtStatus = ref<WorktreeStatus | null>(null)
const mergeOpen = ref(false)
const wtMergeInfo = computed(() => mergeAvailability(job.value ?? undefined))
const showWtMerge = computed<boolean>(() => {
  const j = job.value
  return !!j?.worktree_path && (isTerminalStatus(j.status) || j.status === 'needs_review')
})
// 属于扇出步（有兄弟分支可清理）才给「清理其余分支」选项。
const wtCanCleanup = computed<boolean>(() => !!job.value?.workflow_id && (job.value?.fan_index ?? 0) >= 1)
const wtMergeText = computed<string>(() => {
  if (!wtMergeInfo.value.ok) return wtMergeInfo.value.reason
  const st = wtStatus.value
  if (!st) return ''
  // 设计 2026-11-12 §6：目录还在但已不是该分支的 checkout（残留目录 / 其它仓库），
  // 比单纯的「目录不存在」更需要人看。
  if (st.state === 'gone') return t('jobs.detail.wt.stateGone')
  if (st.merged) return t('jobs.detail.wt.merged')
  if (!st.exists) return t('jobs.detail.wt.gone')
  return st.commits_ahead > 0 ? t('jobs.detail.wt.ahead', { n: st.commits_ahead }) : t('jobs.detail.wt.nothing')
})
// 合并与交付都是写操作：只读身份只留状态文字，不给按钮。
const canWriteGit = computed(() => !readOnly.value)

// GIT-02：交付（合并 / 推送 / PR）。job done 后可手动交付或重试；结果写回 job.delivery。
const deliverMode = ref('')
const delivering = ref(false)
const deliverError = ref('')
const showDelivery = computed<boolean>(() => !!job.value?.worktree_path && (job.value?.status === 'done' || !!job.value?.delivery))
async function onDeliver(): Promise<void> {
  if (!job.value || delivering.value) return
  delivering.value = true
  deliverError.value = ''
  try {
    const d = await deliverJob(job.value.id, deliverMode.value || undefined)
    if (job.value) job.value = { ...job.value, delivery: d }
  } catch (e) {
    deliverError.value = e instanceof Error ? e.message : String(e)
  } finally {
    delivering.value = false
  }
}

async function loadWorktreeStatus(): Promise<void> {
  wtStatus.value = null
  if (!showWtMerge.value || !wtMergeInfo.value.ok || !job.value) return
  const id = job.value.id
  try {
    const st = await getJobWorktree(id)
    if (job.value?.id === id) wtStatus.value = st
  } catch {
    // 探测失败不影响页面；按钮仍可点，后端会给出具体原因
  }
}

// 只刷新合并状态：loadCurrentJob 会先把 job 置空，弹层里的合并结果会被一并卸载。
function onMergeDone(): void {
  void loadWorktreeStatus()
}

watch(
  () => [job.value?.id, job.value?.status, job.value?.worktree_path] as const,
  () => void loadWorktreeStatus(),
)

async function loadCurrentJob(): Promise<void> {
  if (abortCtrl) {
    abortCtrl.abort()
    abortCtrl = null
  }
  job.value = null
  stdout.value = ''
  stderr.value = ''
  stdoutLines.value = 0
  stderrLines.value = 0
  stdoutAppend.value = null
  stderrAppend.value = null
  stdoutReset.value++
  stderrReset.value++
  stdoutAppendSeq = 0
  stderrAppendSeq = 0
  headError.value = ''
  streamError.value = ''
  cancelling.value = false
  editingTitle.value = false
  titleDraft.value = ''
  showResumeForm.value = false
  resumePrompt.value = ''
  resumeMode.value = ''
  resumeError.value = ''
  sessionJobs.value = []
  sessionJobsOpen.value = false
  messages.value = []
  interactions.value = new Map()
  submittingIds.value = new Set()
  interactionErrors.value = new Map()
  timelineSeqs.clear()
  timelineEvents.value = []
  recentLines.value = []
  stdoutBytes = 0
  stderrBytes = 0
  liveTail.value = LIVE_TAIL_LINES
  firstOff.value = { stdout: null, stderr: null }
  reconnectedOnce = false
  logPages.value = {
    stdout: { offset: 0, total: 0, loading: false },
    stderr: { offset: 0, total: 0, loading: false },
  }
  artifacts.value = []
  downloadingNames.value = new Set()
  artifactError.value = ''
  deliveries.value = []
  ptySessions.value = []
  ptySessionError.value = ''
  downloadingRecordingIds.value = new Set()
  wakeups.value = []
  wakeupError.value = ''
  wakeupBusy.value = new Set()
  wakeupFormOpen.value = false
  wakeupFormError.value = ''
  preview.value = null
  previewingNames.value = new Set()
  previewError.value = ''
  xferFileError.value = ''
  diffError.value = ''
  diffLoading.value = false
  diffOpen.value = false
  fullDiffText.value = ''
  terminalOpen.value = false
  termExitCode.value = null
  termExited.value = false
  termError.value = ''
  // Q1：一次聚合请求取回头部 + 事件 / 评论 / 投递 / 重试 / 唤醒 / pty / 产物 / 会话链。
  // 运行中的 job 不再单独请求 /events（SSE 已重放，按 seq 去重合并）。
  try {
    const d = await getJobDetail(props.id, detailIncludes(job.value))
    applyDetail(d)
    await loadMessagesIfSession()
    if (route.query.attach === '1') {
      openTerminal()
    }
  } catch (e) {
    headError.value = e instanceof Error ? e.message : String(e)
  }
  if (isTerminal(currentStatus())) {
    // 终态 job 不再走 SSE 全量回放：按行分页加载，避免 2MiB 前端窗口丢历史。
    void loadTerminalLogs()
  } else {
    // 非终态保持原 SSE 路径：历史回放 + 实时跟随 + 断线 from 重连。
    void startStream()
  }
}

// job.value 在 loadCurrentJob 开头被置空，TS 会把后续读取收窄成 null——经函数读取绕开。
function currentStatus(): JobStatus | undefined {
  return job.value?.status
}

// 评论线程的初值（聚合响应带回）；undefined = 还没取到，CommentThread 先不挂。
const commentsInit = ref<Comment[] | undefined>(undefined)
const commentsReloadKey = ref(0)
const eventsTruncated = ref(false)
const eventsLoadingEarlier = ref(false)

// 所属工作流（job 详情页 workflow 行）：id / 步骤 / fan 序号在 job 自身字段上，
// fan 名只在 workflow 步骤链里，所以按 workflow_id 取一次详情。取不到就只显示序号。
const wfFanName = ref('')
watch(
  () => [job.value?.workflow_id, job.value?.step_index, job.value?.attempt, job.value?.fan_index] as const,
  async ([wfID]) => {
    wfFanName.value = ''
    const j = job.value
    if (!wfID || !j) return
    try {
      const wf = await getWorkflow(wfID)
      wfFanName.value = fanNameForJob(wf.steps, j)
    } catch {
      // 工作流详情取不到不影响 job 详情：仍然显示 id 与步骤 / fan 序号
    }
  },
)

const workflowLabel = computed(() => (job.value ? jobWorkflowLabel(job.value, wfFanName.value) : ''))

// 把聚合响应拆开落到各自的状态上；某一项在 include_errors 里就退回该项原来的单独请求，
// 保证「聚合失败一项」不比拆开请求更差。
function applyDetail(d: JobDetailResp): void {
  const {
    events, events_last_seq: _ls, events_truncated, comments, comments_total: _ct, deliveries: dels, retries: rs, wakeups: ws,
    pty_sessions, artifacts: arts, artifacts_total: _at, session_jobs, messages: msgs, include_errors, ...head
  } = d
  void _ls; void _ct; void _at
  job.value = head as Job
  const errs = include_errors ?? {}
  for (const ev of events ?? []) addTimelineEvent(ev)
  eventsTruncated.value = !!events_truncated
  if (errs.events) void loadTimeline()
  // 评论失败（undefined）：commentsInit 保持 undefined，CommentThread 自己拉。
  commentsInit.value = comments
  if (dels !== undefined) deliveries.value = dels
  else if (errs.deliveries) void loadDeliveries()
  retries.value = rs ?? []
  if (errs.retries) void loadRetries()
  if (ws !== undefined) wakeups.value = ws
  else if (errs.wakeups) void loadWakeups()
  if (pty_sessions !== undefined) ptySessions.value = pty_sessions
  else if (errs.pty_sessions && errs.pty_sessions !== 'forbidden') void loadPtySessions()
  if (arts !== undefined) artifacts.value = arts
  else if (errs.artifacts) void loadArtifacts()
  if (session_jobs !== undefined) {
    sessionJobs.value = [...session_jobs]
  } else if (errs.session_jobs) void loadSessionJobs()
  if (msgs !== undefined) messages.value = msgs
}

// 首次加载时 job 还未知，聚合请求不带 messages；确认是会话 job 后补一次（gofer-h7hy）。
async function loadMessagesIfSession(): Promise<void> {
  if (!showJobMessages(job.value) || messages.value.length > 0) return
  try {
    const d = await getJobDetail(props.id, ['messages'])
    if (d.messages !== undefined) messages.value = d.messages
  } catch {
    // 辅助信息，静默；下一次刷新再试
  }
}

// 更早的事件（聚合响应只带最近 200 条）。
async function loadEarlierEvents(): Promise<void> {
  const oldest = timelineEvents.value[0]?.seq
  if (!oldest || eventsLoadingEarlier.value) return
  eventsLoadingEarlier.value = true
  try {
    const d = await getJobDetail(props.id, ['events'], { before: oldest })
    for (const ev of d.events ?? []) addTimelineEvent(ev)
    eventsTruncated.value = !!d.events_truncated
  } catch {
    // 辅助信息，静默
  } finally {
    eventsLoadingEarlier.value = false
  }
}

// 聚合重拉（推送通知状态变化 / 兜底轮询）：只刷新头部与附属数据，不动日志流。
let refreshingDetail = false
async function refreshDetail(): Promise<void> {
  if (refreshingDetail) return
  refreshingDetail = true
  try {
    const prevStatus = job.value?.status
    const d = await getJobDetail(props.id, detailIncludes(job.value))
    applyDetail(d)
    await loadMessagesIfSession()
    commentsReloadKey.value++
    if (prevStatus !== d.status && isTerminal(d.status) && !isTerminal(prevStatus)) {
      // 刚进入终态：SSE 已结束，补拉日志分页视图。
      void loadTerminalLogs()
    } else if (prevStatus === 'awaiting_approval' && d.status !== 'awaiting_approval') {
      // gofer-9b1b：在别处（今天页 / CLI / 另一台设备）被批准，job 开跑了——待批时的 SSE
      // 早已结束（服务端把纯数据库态的 job 当历史流），这里重新起流跟随日志。
      restartStreamAfterHold()
    }
  } catch {
    // 下一次推送 / 兜底轮询再试
  } finally {
    refreshingDetail = false
  }
}

function fmtTime(v: string | number | undefined): string {
  const sec = toUnixSec(v)
  if (sec == null) {
    return '—'
  }
  return new Date(sec * 1000).toLocaleString()
}

function shortId(id: string): string {
  return id.length > 8 ? id.slice(-8) : id
}

// ── 浏览器终端 attach（WEB-03 P4）──────────────────────────────────
const terminalOpen = ref(false)
const termMode = ref<'write' | 'read'>('write')
const termExitCode = ref<number | null>(null)
const termExited = ref(false)
const termError = ref('')

function openTerminal(): void {
  if (!canOpenTerminal.value) {
    return
  }
  termError.value = ''
  termExited.value = false
  termExitCode.value = null
  terminalOpen.value = true
}

function closeTerminal(): void {
  terminalOpen.value = false
}

async function refreshJob(): Promise<void> {
  try {
    job.value = { ...(job.value ?? {}), ...(await getJob(props.id)) } as Job
  } catch {
    // 终端 ready 状态是辅助态，刷新失败不影响详情主流程。
  }
}

async function onTermExit(code?: number): Promise<void> {
  termExited.value = true
  termExitCode.value = code ?? null
  await refreshJob()
  void loadPtySessions()
}

function onTermError(msg: string): void {
  termError.value = msg
}

const terminalExitText = computed(() => {
  if (!termExited.value && !isTerminalView.value) {
    return ''
  }
  const code = isTerminalView.value ? job.value?.exit_code : termExitCode.value
  return code == null ? t('jobs.detail.termExited') : t('jobs.detail.termExitedCode', { code })
})

// ── 产出与审计（job-outcomes-audit）──────────────────────────────
// 渲染命令(E15)：后端 rendered_command 是 {command,args,env_keys} 的 JSON 字符串。
interface RenderedCommand {
  command: string
  args?: string[]
  env_keys?: string[]
}
const renderedCommand = computed<RenderedCommand | null>(() => {
  const raw = job.value?.rendered_command
  if (!raw) {
    return null
  }
  try {
    return JSON.parse(raw) as RenderedCommand
  } catch {
    return null
  }
})
// 命令行展示文本：command + args（空格连接，仅用于「复制」）。
const renderedCommandLine = computed<string>(() => {
  const rc = renderedCommand.value
  if (!rc) {
    return ''
  }
  return [rc.command, ...(rc.args ?? [])].join(' ')
})
const commandMarkdownMode = ref(false)
const canViewCommandMarkdown = computed<boolean>(() => {
  return (job.value?.agent ?? '') !== 'exec' && renderedCommandLine.value.length > 200
})
const renderedCommandMarkdown = computed<string>(() => {
  return DOMPurify.sanitize(marked.parse(renderedCommandLine.value, { async: false }))
})

// 结构化结果(E6)：后端 result_json 是原始 JSON 字符串，pretty-print 展示。
const resultJsonPretty = computed<string>(() => {
  const raw = job.value?.result_json
  if (!raw) {
    return ''
  }
  try {
    return JSON.stringify(JSON.parse(raw), null, 2)
  } catch {
    // 后端已校验为合法 JSON；万一解析失败则原样展示，不丢内容。
    return raw
  }
})

// 产物清单(E1)：终态后拉取一次（GET /v1/jobs/{id}/artifacts）。
const artifacts = ref<Artifact[]>([])
const downloadingNames = ref<Set<string>>(new Set())
const artifactError = ref('')

// 文件传输（XFER-01 X2）：后端只在 job 真用过 --upload/--collect 时发 xfer（没用过 =
// 缺省 → 整个「文件」块不渲染）。收集到的文件就列在产物清单的 collected/ 下，故它复用
// 下面同一套预览/下载（只是错误提示就近落在自己的块里，见 ArtifactScope）。
const xfer = computed<JobXfer | null>(() => job.value?.xfer ?? null)
const xferUploads = computed<JobXferUpload[]>(() => xfer.value?.uploads ?? [])
const xferCollected = computed<JobXferCollected[]>(() => xfer.value?.collected ?? [])
const xferSkipped = computed<JobXferSkipped[]>(() => xfer.value?.skipped ?? [])
// 三段全空（如提交了 collect 但一个都没匹配上）等同没有内容，不摆一个空盒子。
const hasXferDetail = computed<boolean>(
  () =>
    xferUploads.value.length > 0 ||
    xferCollected.value.length > 0 ||
    xferSkipped.value.length > 0,
)
// 收集到的文件在产物里的固定前缀（后端落盘位置）：name 是项目根相对路径，产物名再加这层。
const COLLECTED_PREFIX = 'collected/'
function collectedName(name: string): string {
  return COLLECTED_PREFIX + name
}

async function loadArtifacts(): Promise<void> {
  try {
    const resp = await listArtifacts(props.id)
    artifacts.value = resp.artifacts ?? []
  } catch (e) {
    artifactError.value = e instanceof Error ? e.message : String(e)
  }
}

// 时间线初始拉取（E13）：SSE event 帧与之合并去重，故初拉失败不致命（静默）。
async function loadTimeline(): Promise<void> {
  try {
    const resp = await listEvents(props.id)
    for (const ev of resp.events ?? []) {
      addTimelineEvent(ev)
    }
  } catch {
    // 时间线为辅助信息：拉取失败静默（SSE event 帧仍会增量补齐）。
  }
}

// ── webhook 投递（E14）──────────────────────────────────────────────
// 只读：拉取本 job 的事件外发投递记录（无通知配置时为空，整节不展示）。
const deliveries = ref<Delivery[]>([])

async function loadDeliveries(): Promise<void> {
  try {
    const resp = await listDeliveries(props.id)
    deliveries.value = resp.deliveries ?? []
  } catch {
    // 投递为辅助信息：拉取失败静默（不影响详情主流程）。
  }
}

// ── pty sessions 元数据（WEB-03 P4）───────────────────────────────
const ptySessions = ref<PtySession[]>([])
const ptySessionError = ref('')
const downloadingRecordingIds = ref<Set<string>>(new Set())

async function loadPtySessions(): Promise<void> {
  try {
    const resp = await listPtySessions(props.id)
    ptySessions.value = resp.sessions ?? []
    ptySessionError.value = ''
  } catch (e) {
    ptySessionError.value = e instanceof Error ? e.message : String(e)
  }
}

function ptySessionDuration(s: PtySession): string {
  const end = s.ended_at && s.ended_at > 0 ? s.ended_at : nowSec.value
  return fmtDuration(Math.max(0, end - s.started_at))
}

function ptySessionBytes(s: PtySession): string {
  return t('jobs.detail.ptyBytes', { in: s.bytes_in, out: s.bytes_out })
}

async function onDownloadRecording(sessionID: string): Promise<void> {
  if (downloadingRecordingIds.value.has(sessionID)) {
    return
  }
  ptySessionError.value = ''
  downloadingRecordingIds.value = new Set(downloadingRecordingIds.value).add(sessionID)
  try {
    await downloadPtyRecording(props.id)
  } catch (e) {
    ptySessionError.value = e instanceof Error ? e.message : String(e)
  } finally {
    const next = new Set(downloadingRecordingIds.value)
    next.delete(sessionID)
    downloadingRecordingIds.value = next
  }
}

// ── 唤醒（JOB-09）─────────────────────────────────────────────────
// 登记在 job 上的事件订阅/定时器：条件到达时 gofer 自动续投这个 job。列表是只读快照
// （开关/新建后重拉），触发历史直接用事件时间线里的 job.wakeup_* 事件，不再单独请求。
const wakeups = ref<Wakeup[]>([])
const wakeupError = ref('')
const wakeupBusy = ref<Set<string>>(new Set())
const wakeupFormOpen = ref(false)
const wakeupSubmitting = ref(false)
const wakeupFormError = ref('')
const wakeupForm = ref<{
  kind: WakeupKind
  after: string
  every: string
  cron: string
  timezone: string
  event: string
  filterJob: string
  status: string
  mode: string
  instruction: string
}>({
  kind: 'at',
  after: '10m',
  every: '1h',
  cron: '',
  timezone: '',
  event: 'job.terminal',
  filterJob: '',
  status: '',
  mode: '',
  instruction: '',
})

// 事件目录（与后端 job.WakeupEventTypes 同序）：下拉/提示共用一份。
const WAKEUP_EVENT_TYPES = [
  'job.terminal',
  'job.verify_finished',
  'job.needs_review',
  'job.reviewed',
  'job.fell_back',
  'job.stalled',
  'interaction.answered',
  'session.takeover_released',
]

async function loadWakeups(): Promise<void> {
  try {
    const resp = await listWakeups(props.id)
    wakeups.value = resp.wakeups ?? []
    wakeupError.value = ''
  } catch (e) {
    wakeupError.value = e instanceof Error ? e.message : String(e)
  }
}

// wakeupSummary 是头部一行摘要：还有几条在等、分别是什么形态。
const wakeupSummary = computed<string>(() => {
  const on = wakeups.value.filter((w) => w.enabled)
  if (wakeups.value.length === 0) {
    return ''
  }
  if (on.length === 0) {
    return t('jobs.detail.wakeup.none', { n: wakeups.value.length })
  }
  const counts = new Map<string, number>()
  for (const w of on) {
    counts.set(w.kind, (counts.get(w.kind) ?? 0) + 1)
  }
  const parts = ['at', 'every', 'cron', 'event']
    .filter((k) => counts.has(k))
    .map((k) => `${counts.get(k)} ${k}`)
  return t('jobs.detail.wakeup.count', { n: on.length, parts: parts.join(t('util.sep.list')) })
})

// wakeupTrigger 是「它在等什么」：定时器的下次时刻，或订阅的事件（含状态过滤）。
function wakeupTrigger(w: Wakeup): string {
  switch (w.kind) {
    case 'event': {
      const types = (w.event_types ?? []).join(', ')
      const st = (w.filter_status ?? []).length > 0 ? `[${(w.filter_status ?? []).join(',')}]` : ''
      return t('jobs.detail.wakeup.listen', { types, status: st })
    }
    case 'every':
      return t('jobs.detail.wakeup.every', { every: fmtDuration(w.every_sec ?? 0) })
    case 'cron':
      return t('jobs.detail.wakeup.cron', {
        cron: w.cron ?? '',
        tz: w.timezone ? t('jobs.detail.wakeup.tz', { tz: w.timezone }) : '',
      })
    default:
      return t('jobs.detail.wakeup.at', { time: fmtTime(w.next_run_at || w.at) })
  }
}

// wakeupTarget 说明这条唤醒是谁在等谁：事件订阅可指向另一个 job（--job-id）。
function wakeupTarget(w: Wakeup): string {
  if (w.kind !== 'event') {
    return w.job_id === props.id ? t('jobs.detail.wakeup.thisJob') : shortId(w.job_id)
  }
  const src = w.filter_job_id ?? ''
  if (!src || src === props.id) {
    return t('jobs.detail.wakeup.thisJobEvents')
  }
  return t('jobs.detail.wakeup.jobEvents', { id: shortId(src) })
}

function wakeupBusyOn(id: string): boolean {
  return wakeupBusy.value.has(id)
}

function setWakeupBusy(id: string, busy: boolean): void {
  const next = new Set(wakeupBusy.value)
  if (busy) {
    next.add(id)
  } else {
    next.delete(id)
  }
  wakeupBusy.value = next
}

async function onToggleWakeup(w: Wakeup): Promise<void> {
  setWakeupBusy(w.id, true)
  wakeupError.value = ''
  try {
    await setWakeupEnabled(w.id, !w.enabled)
    await loadWakeups()
  } catch (e) {
    wakeupError.value = e instanceof Error ? e.message : String(e)
  } finally {
    setWakeupBusy(w.id, false)
  }
}

async function onDeleteWakeup(w: Wakeup): Promise<void> {
  setWakeupBusy(w.id, true)
  wakeupError.value = ''
  try {
    await deleteWakeup(w.id)
    await loadWakeups()
  } catch (e) {
    wakeupError.value = e instanceof Error ? e.message : String(e)
  } finally {
    setWakeupBusy(w.id, false)
  }
}

// parseDuration 只认 <数字><单位> 的简单写法（s/m/h），够用且不会把 10m 误读成别的。
function parseDuration(text: string): number | null {
  const m = /^(\d+)([smh])$/.exec(text.trim())
  if (!m) {
    return null
  }
  const n = Number(m[1])
  return m[2] === 's' ? n : m[2] === 'm' ? n * 60 : n * 3600
}

// onCreateWakeup 把表单折成四种 kind 各自的最小请求体（其余字段后端有默认值）。
async function onCreateWakeup(): Promise<void> {
  const f = wakeupForm.value
  const spec: Record<string, unknown> = { kind: f.kind }
  if (f.instruction.trim()) {
    spec.instruction = f.instruction.trim()
  }
  if (f.mode) {
    spec.mode = f.mode
  }
  switch (f.kind) {
    case 'at': {
      const sec = parseDuration(f.after)
      if (sec == null) {
        wakeupFormError.value = t('jobs.detail.wakeup.errAfter')
        return
      }
      spec.at = Math.floor(Date.now() / 1000) + sec
      break
    }
    case 'every': {
      const sec = parseDuration(f.every)
      if (sec == null || sec < 60) {
        wakeupFormError.value = t('jobs.detail.wakeup.errEvery')
        return
      }
      spec.every_sec = sec
      break
    }
    case 'cron': {
      if (!f.cron.trim()) {
        wakeupFormError.value = t('jobs.detail.wakeup.errCron')
        return
      }
      spec.cron = f.cron.trim()
      if (f.timezone.trim()) {
        spec.timezone = f.timezone.trim()
      }
      break
    }
    default: {
      const types = f.event.split(',').map((x) => x.trim()).filter(Boolean)
      if (types.length === 0) {
        wakeupFormError.value = t('jobs.detail.wakeup.errEvent')
        return
      }
      spec.event_types = types
      if (f.filterJob.trim()) {
        spec.filter_job_id = f.filterJob.trim()
      }
      const st = f.status.split(',').map((x) => x.trim()).filter(Boolean)
      if (st.length > 0) {
        spec.filter_status = st
      }
    }
  }
  wakeupSubmitting.value = true
  wakeupFormError.value = ''
  try {
    await createWakeup(props.id, spec as never)
    wakeupFormOpen.value = false
    await loadWakeups()
  } catch (e) {
    wakeupFormError.value = e instanceof Error ? e.message : String(e)
  } finally {
    wakeupSubmitting.value = false
  }
}

// wakeupHistory 是触发历史：直接筛事件时间线里的 job.wakeup_* 行（倒序，最近的在前）。
const wakeupHistory = computed<JobEvent[]>(() =>
  timelineEvents.value.filter((ev) => ev.type.startsWith('job.wakeup')).slice().reverse(),
)

function wakeupHistoryText(ev: JobEvent): string {
  return eventDetailText(ev) || eventLabel(ev.type)
}

// ── 可靠重试（AUTO-03）─────────────────────────────────────────────
// 这个 job 作为源的重试链：只在还有待发（pending）或已被调度器认领（claimed）的重试时，
// 头部才显示一行提示——回答"它还会不会再跑一次、什么时候"。失败静默忽略：这是辅助信息，
// 不该把详情主流程带崩（与 wakeups 不同，这里不渲染错误块，没有空态 UI）。
const retries = ref<Retry[]>([])

async function loadRetries(): Promise<void> {
  try {
    const resp = await listRetries(props.id)
    retries.value = resp.retries ?? []
  } catch {
    retries.value = []
  }
}

// 重试提示只到分钟（HH:MM），不显示日期：notice 要挤在头部一行内，日期让 meta.v 变宽。
// 与 time.ts 的 fmtDateTime 不同，这里不套服务端时区——只需要一个粗略的相对时刻。
function fmtRetryClock(sec: number): string {
  const d = new Date(sec * 1000)
  const p = (x: number): string => String(x).padStart(2, '0')
  return `${p(d.getHours())}:${p(d.getMinutes())}`
}

// retryHint 取"最先要跑的那条"：ListRetries 已按 attempt 升序，多条待发时取第一条，
// 用 (+N) 说明后面还排着几条。没有待发/认领中的重试就整条不显示。
const retryHint = computed<{ text: string; rest: number } | null>(() => {
  const pending = retries.value.filter((r) => r.state === 'pending' || r.state === 'claimed')
  if (pending.length === 0) {
    return null
  }
  const first = pending[0]
  // max_attempts 为 0/缺失 = 这一行没带策略上限，只报"第几次"，别编造分母。
  const head = t('jobs.detail.retry.head', { attempt: first.attempt })
    + (first.max_attempts ? `/${first.max_attempts}` : '')
  const text = first.next_run_at > 0 ? t('jobs.detail.retry.next', { head, time: fmtRetryClock(first.next_run_at) }) : head
  return { text, rest: pending.length - 1 }
})

// 投递 status -> 中文标签（pending 区分「重试中」：attempts>0 已失败过）。
function deliveryLabel(d: Delivery): string {
  switch (d.status) {
    case 'delivered':
      return t('jobs.detail.delivery.delivered')
    case 'failed':
      return t('jobs.detail.delivery.failed')
    case 'pending':
      return d.attempts > 0 ? t('jobs.detail.delivery.retrying', { n: d.attempts }) : t('jobs.detail.delivery.pending')
    default:
      return d.status
  }
}

// 产物（含文件传输收集到的 collected/*）的下载/预览走同一套 helper + 同一条 URL
// （client 里逐段编码路径）。区别只在失败提示落哪一块：产物块与「文件」块各自行文，
// 谁触发的就写在谁那里 —— 否则点收集行失败时，错误可能落在没渲染的产物块里看不见。
type ArtifactScope = 'artifact' | 'xfer'
const xferFileError = ref('')

function scopeError(scope: ArtifactScope, message: string): void {
  if (scope === 'xfer') {
    xferFileError.value = message
  } else {
    artifactError.value = message
  }
}

async function onDownload(name: string, scope: ArtifactScope = 'artifact'): Promise<void> {
  if (downloadingNames.value.has(name)) {
    return
  }
  const next = new Set(downloadingNames.value)
  next.add(name)
  downloadingNames.value = next
  try {
    await downloadArtifact(props.id, name)
  } catch (e) {
    scopeError(scope, e instanceof Error ? e.message : String(e))
  } finally {
    const after = new Set(downloadingNames.value)
    after.delete(name)
    downloadingNames.value = after
  }
}

// ── 产物 inline 预览（E19a）──────────────────────────────────────────
// 点「预览」→ 取 blob（带鉴权）→ 弹层挂 FilePreview（md/图/json/文本，按 D5）。
// previewingNames 标记取数中（防重复点击）；preview 为当前弹层文件（null=未打开）。
// scope 随弹层记住，弹层里的「下载」沿用同一条错误落点。
const preview = ref<{ name: string; blob: Blob; scope: ArtifactScope } | null>(null)
const previewingNames = ref<Set<string>>(new Set())
const previewError = ref('')

async function onPreview(name: string, scope: ArtifactScope = 'artifact'): Promise<void> {
  if (previewingNames.value.has(name)) {
    return
  }
  scopeError(scope, '')
  const next = new Set(previewingNames.value)
  next.add(name)
  previewingNames.value = next
  try {
    const blob = await fetchArtifactBlob(props.id, name)
    preview.value = { name, blob, scope }
  } catch (e) {
    scopeError(scope, e instanceof Error ? e.message : String(e))
  } finally {
    const after = new Set(previewingNames.value)
    after.delete(name)
    previewingNames.value = after
  }
}

function closePreview(): void {
  preview.value = null
}

// FilePreview 在「过大/二进制」回退时 emit download，或弹层「下载」按钮 → 复用 onDownload。
function onPreviewDownload(): void {
  if (preview.value) {
    void onDownload(preview.value.name, preview.value.scope)
  }
}

// 人类可读文件大小（B/KB/MB），mono 列展示。缺省（后端 omitempty 省略 0 字节）按 0 计。
function fmtSize(bytes: number | undefined): string {
  const n = bytes ?? 0
  if (n < 1024) {
    return `${n} B`
  }
  if (n < 1024 * 1024) {
    return `${(n / 1024).toFixed(1)} KB`
  }
  return `${(n / (1024 * 1024)).toFixed(1)} MB`
}

// diff 快照(E12)：后端 diff_summary 是 `git diff --stat` 摘要文本（未提交改动，
// tracked vs HEAD/index）。有摘要时给「查看完整 diff」（/v1/jobs/{id}/diff?full=1）。
const diffSummary = computed<string>(() => job.value?.diff_summary ?? '')
const diffError = ref('')
const diffLoading = ref(false)
const diffOpen = ref(false)
const fullDiffText = ref('')

// 完整 diff 走右侧抽屉展示（内容通常较长，内联高度不够）。已加载过则直接开抽屉。
async function onViewDiff(): Promise<void> {
  if (diffLoading.value) {
    return
  }
  if (fullDiffText.value !== '') {
    diffOpen.value = true
    return
  }
  diffLoading.value = true
  diffError.value = ''
  try {
    fullDiffText.value = await fetchDiffText(props.id)
    diffOpen.value = true
  } catch (e) {
    diffError.value = e instanceof Error ? e.message : String(e)
  } finally {
    diffLoading.value = false
  }
}

function closeDiff(): void {
  diffOpen.value = false
}

// 执行来源标注（P4）：source = "" | "worker:<id>" | "peer:<name>"。远端执行时
// 产出由执行机回传（清单+小结果），大产物文件留执行机（worker/peer 侧或共享盘）。
const sourceKind = computed<'local' | 'worker' | 'peer'>(() => {
  const s = job.value?.source ?? ''
  if (s.startsWith('worker:')) {
    return 'worker'
  }
  if (s.startsWith('peer:')) {
    return 'peer'
  }
  return 'local'
})
const isRemoteSource = computed<boolean>(() => sourceKind.value !== 'local')
// 人类可读来源标签，如「在 worker w-gpu 执行」「在 peer docker-1 执行」。
const sourceLabel = computed<string>(() => {
  const s = job.value?.source ?? ''
  if (sourceKind.value === 'worker') {
    return t('jobs.detail.source.worker', { id: s.slice('worker:'.length) })
  }
  if (sourceKind.value === 'peer') {
    return t('jobs.detail.source.peer', { id: s.slice('peer:'.length) })
  }
  return ''
})

// 整个「产出与审计」面板是否有内容（避免空面板）。
const hasOutcomes = computed<boolean>(
  () =>
    resultJsonPretty.value !== '' ||
    artifacts.value.length > 0 ||
    diffSummary.value !== '' ||
    commits.value.length > 0 ||
    // SUP-01 P2：验证步骤是"到底验没验、过没过"的结论，即使 job 没有其他产出也要展示。
    verify.value !== null ||
    // SUP-01 E：用量/成本是这个 job 花了多少的唯一记录，同样独立于其他产出。
    usageText.value !== '' ||
    budgetText.value !== '' ||
    agentBudgetText.value !== '' ||
    // XFER-01 X2：传了文件（上传/收集）就是实打实的产出，没别的产出时面板也要出现。
    hasXferDetail.value,
)

// 提交列表（SUP-01 C）：本 job 从 base_sha 到 HEAD 产出的提交，新→旧。
const commits = computed<JobCommit[]>(() => job.value?.commits ?? [])

// 验证步骤（SUP-01 P2）：agent 结束后本机跑的验收命令。块只在后端有结果时出现（无步骤=无块），
// 颜色随 status（passed 绿 / failed、timeout 红 / skipped 灰），命令与耗时直接可读。
// 文案与配色口径与验收台共用（utils/jobOutcome）。
const verify = computed<JobVerify | null>(() => job.value?.verify ?? null)
const verifyCommand = computed<string>(() => (verify.value?.command ?? []).join(' '))
const verifyText = computed<string>(() => verifyLabel(verify.value))
const verifyTone = computed<string>(() => verifyClass(verify.value))

// 用量/成本（SUP-01 E）：agent 自报的 token 与成本。缺项省略（agent 没报 ≠ 0），行尾括号
// 是来源——与后端 `job show` / job.FormatUsage 同一行格式（口径见 utils/jobOutcome）。
const usage = computed<JobUsage | null>(() => job.value?.usage ?? null)
const usageText = computed<string>(() => {
  const line = usageLine(usage.value)
  // gofer-2ldy：agent 没自报费用、配置了价格表时，服务端给出估算。
  const est = job.value?.cost_estimate_usd ?? 0
  return est > 0 && line ? t('jobs.detail.usage.estimated', { line, cost: est.toFixed(4) }) : line
})
// N2 §B：预算上限与已用（没设预算为 ""）。
const budgetText = computed<string>(() => budgetLine(job.value?.budget, usage.value))
// gofer-hnqf：agent 自己的软预算「已用 / 上限」与「预算耗尽收尾」徽标（agent 用尽后自行收尾，非被杀）。
const agentBudgetText = computed<string>(() => agentBudgetLine(usage.value))
const agentBudgetDone = computed<boolean>(() => agentBudgetExhausted(usage.value, job.value?.wrap_up))

// scrollToVerifyOutput：把读者带到验证输出（stderr 末尾）。
const logTape = ref<InstanceType<typeof LogTape> | null>(null)
function scrollToVerifyOutput(): void {
  // 验证输出在「日志」页签：先切过去再聚焦 stderr 末尾（页签没挂载时 logTape 为空）。
  goTab(JOB_TAB.log)
  void nextTick(() => logTape.value?.focusStderr())
}

function copyCommit(sha: string): void {
  void navigator.clipboard.writeText(sha).catch(() => {
    // 剪贴板不可用（非安全上下文）时静默：sha 仍可手动选中复制。
  })
}

const copied = ref(false)
async function copyCommand(): Promise<void> {
  const text = renderedCommandLine.value
  if (!text) {
    return
  }
  try {
    await navigator.clipboard.writeText(text)
    copied.value = true
    window.setTimeout(() => {
      copied.value = false
    }, 1500)
  } catch {
    // 剪贴板不可用（非安全上下文等）时静默：用户仍可手动选择文本复制。
  }
}

watch(
  () => props.id,
  () => {
    void loadCurrentJob()
    startJobLive()
  },
)

// Q3：`job:<id>` 推送——状态变化时聚合重拉头部与附属数据；事件按 seq 合并进时间线；
// 评论 / 交互类事件触发对应区块刷新。WS 断开超过 15s 才由兜底轮询（30s）重拉聚合。
// 日志仍走 SSE（运行中）/ 分页（终态），不进 WS。
let jobLive: LiveTopicHandle | null = null
function startJobLive(): void {
  jobLive?.stop()
  jobLive = createLiveTopic(`job:${props.id}`, {
    initial: false,
    fetch: refreshDetail,
    onEvent: (d) => {
      if (d.kind === 'status') {
        if (d.status && d.status !== job.value?.status) void refreshDetail()
        return
      }
      if (d.kind === 'event' && typeof d.seq === 'number' && typeof d.type === 'string') {
        addTimelineEvent({ seq: d.seq, job_id: props.id, type: d.type, detail: (d.detail as string) || undefined, at: d.at as number } as JobEvent)
        if (d.type.startsWith('comment.')) commentsReloadKey.value++
        return
      }
      if (d.kind === 'interaction' && !isTerminal(job.value?.status)) void refreshInteractions().catch(() => {})
    },
  })
  jobLive.start()
}

// 概览里的「最近日志」：取 stdout（没有就 stderr）最后 6 行，完整日志在「日志」页签。
// 这里是纯文本（不走 LogTape 的 ANSI 渲染），控制字符不能显示给用户：先 stripAnsi 去转义码。
const logTail = computed<string[]>(() => {
  const text = stripAnsi(stdout.value.length > 0 ? stdout.value : stderr.value)
  if (!text) return []
  const lines = text.split('\n').filter((line) => line.trim() !== '')
  return lines.slice(-6)
})

// 页签（设计稿 §7.1、§16-5）：值以 URL 的 ?tab= 为准（可深链、可前进后退）；
// 默认页签按状态——needs_review 进「验收」、failed 进「日志」、其余「概览」。
const tabItems = computed<TabItem[]>(() => [
  { value: JOB_TAB.overview, label: t('jobs.tab.overview') },
  { value: JOB_TAB.review, label: t('jobs.tab.review'), badge: status.value === 'needs_review' },
  { value: JOB_TAB.log, label: t('jobs.tab.log') },
  { value: JOB_TAB.changes, label: t('jobs.tab.changes'), count: commits.value.length || undefined },
  { value: JOB_TAB.messages, label: t('jobs.tab.messages'), count: messages.value.length || undefined },
  { value: JOB_TAB.artifacts, label: t('jobs.tab.artifacts'), count: artifacts.value.length || undefined },
  {
    value: JOB_TAB.events,
    label: t('jobs.tab.events'),
    count: timelineEvents.value.length + pendingInteractions.value.length + answeredInteractions.value.length || undefined,
  },
])

const defaultTab = computed(() => jobTabForStatus(status.value))

// 概览里的「去验收」条：与点页签同一条路径（写 ?tab=review）。
function goTab(value: string): void {
  void router.replace({
    path: route.path,
    query: queryWithTab(route.query, value, tabItems.value, 'tab', defaultTab.value),
  })
}

onMounted(() => {
  clock.start()
  void loadCurrentJob()
  startJobLive()
})

onUnmounted(() => {
  jobLive?.stop()
  offMetaInvalidated()
  if (abortCtrl) {
    abortCtrl.abort()
  }
  if (logFlushHandle !== null) {
    if (typeof window.cancelAnimationFrame === 'function') window.cancelAnimationFrame(logFlushHandle)
    else window.clearTimeout(logFlushHandle)
    logFlushHandle = null
  }
  clock.stop()
})
</script>

<template>
  <div class="detail">
    <div class="detail-head">
      <BackLink v-if="!embedded" list="jobs" to="/jobs" :label="t('jobs.detail.back')" />
      <div class="head-right">
        <StatusPill v-if="job" :status="status" :title="jobStatusTitle(status, job.waiting_on_job)" />
        <span v-if="job?.hosted" class="hosted-badge" data-test="hosted-badge">{{ t('sessions.hosted') }}</span>
        <UncommittedBadge v-if="job" :count="job.uncommitted_count" :files="job.uncommitted_files" />
        <Signal v-if="job" :status="status" :rate="logRate" :duration-sec="durationSec" />
        <RouterLink
          v-if="job && isTerminalView && job.can_delete && !readOnly"
          class="rebuild-btn mono"
          :to="`/new?from=${encodeURIComponent(job.id)}`"
          :title="t('jobs.detail.rebuildTitle')"
        >
          {{ t('jobs.detail.rebuild') }}
        </RouterLink>
        <button
          v-if="showTerminalButton"
          class="terminal-open mono"
          type="button"
          :disabled="!canOpenTerminal"
          :title="canOpenTerminal ? t('jobs.detail.openTerminal') : t('jobs.detail.terminalPending')"
          @click="openTerminal"
        >
          {{ t('jobs.detail.openTerminal') }}
        </button>
        <button
          v-if="showCancel"
          class="cancel mono"
          type="button"
          @click="doCancel"
        >
          {{ t('jobs.detail.cancel') }}
        </button>
        <!-- 诊断（计划 R10 / R12）：按钮 + 右侧抽屉全在子组件里，点开才请求。 -->
        <JobDiagnosis v-if="job" :job-id="job.id" />
        <button
          v-if="job && isTerminalView && can('job.delete', job.caller_id) && !readOnly"
          class="cancel mono"
          type="button"
          data-test="job-delete"
          :disabled="deleting"
          @click="doDelete"
        >{{ deleting ? t('jobs.detail.deleting') : t('jobs.detail.delete') }}</button>
        <button v-if="sessionAlive && !readOnly" class="cancel mono" type="button" :disabled="sessionBusy || job?.session_ending" @click="doSessionEnd">
          {{ job?.session_ending ? t('jobs.detail.ending') : t('jobs.detail.endSession') }}
        </button>
        <span v-else-if="cancelling && canCancel" class="cancelling mono">{{ t('jobs.detail.cancelling') }}</span>
      </div>
    </div>

    <header v-if="job" class="job-header">
      <div v-if="editingTitle" class="job-title-editor">
        <input
          v-model="titleDraft"
          class="job-title-input"
          type="text"
          maxlength="200"
          :aria-label="t('jobs.detail.jobTitleAria')"
          autofocus
          @keydown.enter.prevent="saveTitle"
          @keydown.esc.prevent="cancelTitleEdit"
        />
        <button class="title-action mono" type="button" :disabled="savingTitle" @click="saveTitle">{{ t('jobs.detail.save') }}</button>
        <button class="title-action mono" type="button" :disabled="savingTitle" @click="cancelTitleEdit">{{ t('jobs.detail.cancel') }}</button>
      </div>
      <template v-else>
        <h1 v-if="job.title" class="job-name" :title="job.title">{{ job.title }}</h1>
        <h1 v-else class="job-name job-name--id mono" :title="job.id">{{ job.id }}</h1>
        <button class="title-action title-edit mono" type="button" :title="t('jobs.detail.editTitle')" @click="beginTitleEdit">{{ t('jobs.detail.edit') }}</button>
      </template>
      <span v-if="job.title" class="job-subid mono" :title="job.id">{{ shortId(job.id) }}</span>
    </header>

    <p v-if="headError" class="error mono">{{ headError }}</p>

    <!-- 详情页签（设计稿 §7.1）：概览 / 验收 / 日志 / 变更 / 消息 / 产物 / 事件；
         ?tab= 深链，默认页签按状态（needs_review → 验收，failed → 日志，其余 → 概览）。 -->
    <Tabs :tabs="tabItems" :fallback="defaultTab" :label="t('jobs.detail.tabs')">
      <template #default="{ active }">
    <!-- 需要验收时在概览里先给一条指路的横幅，免得「验收」页签被漏看。 -->
    <p v-if="active === 'overview' && job && status === 'needs_review'" class="review-banner mono" data-test="review-banner">
      {{ t('jobs.detail.reviewBanner') }}
      <button class="review-banner-btn mono" type="button" @click="goTab(JOB_TAB.review)">
        {{ t('jobs.detail.toReview') }}
      </button>
    </p>
    <!-- 待批面板（gofer-9b1b）：理由 / 完整命令 / 在哪跑 / 谁提交 / 倒计时 + 批准 / 拒绝。
         只读身份、没审阅权限、受限身份审自己的 job 时只留面板与一行灰字原因（buttons 收起）。 -->
    <ApprovalPanel
      v-if="active === 'overview' && job && showApprovalPanel"
      :job="job"
      :now-sec="nowSec"
      :blocked-reason="reviewBlockedReason"
      @decided="onHoldDecided"
    />

    <!-- 自报终态（gofer_submit_result，计划 R9 / R12）：徽标 + 理由 + 需人处理 + findings。
         agent 没自报过时子组件不渲染，概览里也不会多出一个空盒子。 -->
    <JobSelfResult v-if="active === 'overview' && job" :job="job" />

    <div v-if="active === 'overview' && job" class="meta">
      <div class="meta-item">
        <span class="meta-k mono">id</span><span class="meta-v mono id">{{ job.id }}</span>
      </div>
      <div class="meta-item">
        <span class="meta-k mono">project</span><span class="meta-v mono">{{ job.project_key }}</span>
      </div>
      <div class="meta-item">
        <span class="meta-k mono">agent</span><span class="meta-v mono" :title="job.resume_agent ? t('jobs.row.resumeTitle') : undefined">{{ job.resume_agent ? `${job.resume_agent} ↻` : job.agent }}</span>
      </div>
      <!-- 绑定的技能（JOB-10）：派发时按 server → agent → project → job 的并集定下，物化在
           <result_dir>/skills/ 且 prompt 头部列了路径。没绑定的 job 没有该字段，整行不渲染。 -->
      <!-- MCP-06：绑定的注册表 MCP server（注入方式与被跳过的原因见事件 job.mcp_injected / job.mcp_skipped）。 -->
      <div v-if="job.mcp && job.mcp.length > 0" class="meta-item">
        <span class="meta-k mono">mcp</span>
        <span class="meta-v mono" :title="job.mcp.join(', ')">{{ job.mcp.join(', ') }}</span>
      </div>
      <div v-if="job.skills && job.skills.length > 0" class="meta-item">
        <span class="meta-k mono">skills</span>
        <span class="meta-v mono" :title="job.skills.join(', ')">{{ job.skills.join(', ') }}</span>
      </div>
      <!-- 强制规则（JOB-06①）：提交时按 server → agent → project → job 取并集（外加项目根的
           .gofer/RULES.md，名为 project:<key>），拼在 prompt 最前面。每个名字 hover 显示注入正文的
           sha256 前 8 位 —— 规则库改过之后，这是"这次跑的是哪一版"的答案。没绑定的 job 无该字段。 -->
      <div v-if="job.rules && job.rules.length > 0" class="meta-item">
        <span class="meta-k mono">rules</span>
        <span class="meta-v mono">
          <template v-for="(r, i) in job.rules" :key="r.name">
            <span :title="r.sha256 ? `${r.name} @ sha256 ${r.sha256.slice(0, 8)}` : r.name">{{ r.name }}</span
            ><span v-if="i < job.rules.length - 1">, </span>
          </template>
        </span>
      </div>
      <div class="meta-item">
        <span class="meta-k mono">runner</span>
        <span class="meta-v mono" :class="{ remote: job.runner !== 'local' }">{{ runnerLabel(job.runner) }}</span>
      </div>
      <!-- 允许脱离：job 起的进程在 job 结束后继续运行。不标出来的话，它留下的后台服务
           会被当成上一个 job 的残留。false / 缺省整行不渲染。 -->
      <div v-if="job.allow_detach" class="meta-item">
        <span class="meta-k mono">detach</span>
        <span class="allow-detach-badge" data-test="allow-detach-badge" :title="t('jobs.detail.allowDetachHint')">{{ t('jobs.detail.allowDetach') }}</span>
      </div>
      <div v-if="job.worker_id" class="meta-item">
        <span class="meta-k mono">worker_id</span>
        <span class="meta-v mono remote" :title="job.worker_id">{{ job.worker_id }}</span>
      </div>
      <div v-if="job.channel" class="meta-item">
        <span class="meta-k mono">channel</span><span class="meta-v mono">{{ job.channel }}</span>
      </div>
      <div v-if="job.plan_id" class="meta-item">
        <span class="meta-k mono">plan</span>
        <RouterLink class="meta-v meta-link mono" :to="`/plans/${encodeURIComponent(job.plan_id)}`">
          {{ job.plan_id }}
        </RouterLink>
      </div>
      <div v-if="job.workflow_id" class="meta-item">
        <span class="meta-k mono">workflow</span>
        <RouterLink class="meta-v meta-link mono" :to="`/workflows/${encodeURIComponent(job.workflow_id)}`" :title="job.workflow_id">
          {{ job.workflow_id }}
        </RouterLink>
        <span class="meta-v mono">{{ workflowLabel }}</span>
      </div>
      <!-- MCP-05 阶段 B：这条 job 是 leader 回合起的（tags: leader / leader_round:<n>）。 -->
      <div v-if="isLeaderJob" class="meta-item">
        <span class="meta-k mono">leader</span>
        <span class="meta-v mono">
          leader · {{ leaderRound != null ? t('jobs.detail.leaderRound', { n: leaderRound }) : t('jobs.detail.leaderRoundUnknown') }} ·
          <template v-if="job.plan_id">plan {{ job.plan_id }}</template>
          <template v-else>plan -</template>
        </span>
      </div>
      <div v-if="job.source_job_id" class="meta-item">
        <span class="meta-k mono">{{ t('jobs.detail.derivedFrom') }}</span>
        <RouterLink class="meta-v meta-link mono" :to="`/jobs/${encodeURIComponent(job.source_job_id)}`">
          {{ job.source_job_id }}
        </RouterLink>
      </div>
      <div v-if="job.client" class="meta-item">
        <span class="meta-k mono">client</span><span class="meta-v mono">{{ job.client }}</span>
      </div>
      <div v-if="job.session_id" class="meta-item">
        <span class="meta-k mono">session_id</span>
        <span class="meta-v mono" :title="job.session_id">{{ job.session_id }}</span>
        <span v-if="sessionIDSource" class="meta-v">{{ sessionIDSource }}</span>
        <button v-if="isTerminalView && canResume" class="resume-btn mono" type="button" @click="showResumeForm = !showResumeForm">
          {{ showResumeForm ? t('jobs.detail.expand') : t('jobs.detail.resumeSession') }}
        </button>
        <button
          v-if="isTerminalView && canContinue"
          class="resume-btn mono"
          type="button"
          data-test="job-continue"
          :disabled="continuing"
          :title="t('jobs.detail.continueTitle')"
          @click="continueEndedJob"
        >{{ continuing ? t('jobs.detail.continuing') : t('jobs.detail.continue') }}</button>
        <button
          v-if="isTerminalView && fromSessionPick.visible && canResume"
          class="resume-btn mono"
          type="button"
          data-test="from-session-btn"
          :disabled="fromSessionPick.disabled"
          :title="fromSessionPick.note || t('jobs.detail.fromSessionTitle')"
          @click="openFromSession"
        >
          {{ t('jobs.detail.fromSession') }}
        </button>
        <span v-if="isTerminalView && fromSessionPick.visible && fromSessionPick.note" class="meta-v resume-mode-note" data-test="from-session-note">{{ fromSessionPick.note }}</span>
      </div>
      <div v-if="job.session_id && !isTerminalView && canResume" class="resume-form follow-up-form">
        <!-- ACP 会话用与工作台一致的输入框（ui/Composer）；非 ACP 的 job 保持原表单。 -->
        <Composer
          v-if="resumeIsAcp"
          v-model="followUpPrompt"
          :placeholder="t('jobs.detail.followUpPh')"
          :sending="followUpBusy"
          :can-send="!!followUpPrompt.trim()"
          :modes="['send']"
          :send-label="followUpBusy ? t('jobs.detail.followUpSubmitting') : t('jobs.detail.followUpSubmit')"
          submit-on-enter
          data-test="job-followup-composer"
          @send="submitFollowUp"
        />
        <textarea v-else v-model="followUpPrompt" class="resume-input mono" rows="2" :placeholder="t('jobs.detail.followUpPh')"></textarea>
        <label class="mono"><input v-model="followUpReviewEach" type="checkbox" /> {{ t('jobs.detail.followUpEach') }}</label>
        <div class="resume-actions">
          <button v-if="!resumeIsAcp" class="resume-go mono" type="button" :disabled="followUpBusy || !followUpPrompt.trim()" @click="submitFollowUp">{{ followUpBusy ? t('jobs.detail.followUpSubmitting') : t('jobs.detail.followUpSubmit') }}</button>
          <span v-if="followUpError" class="resume-err mono">{{ followUpError }}</span>
        </div>
        <ul v-if="followUps.length" class="chain-list"><li v-for="item in followUps" :key="item.id" class="mono">[{{ item.status }}] {{ item.prompt }}</li></ul>
      </div>
      <div v-if="job.session_id && isTerminalView && showResumeForm && canResume" class="resume-form">
        <div class="resume-modes" role="radiogroup" :aria-label="t('jobs.detail.resumeModes')">
          <label
            v-for="c in resumeChoiceList"
            :key="c.value || 'same'"
            class="resume-mode mono"
            :class="{ 'resume-mode--off': c.disabled }"
          >
            <input v-model="resumeMode" type="radio" name="resume-mode" :value="c.value" :disabled="c.disabled" />
            <span>{{ c.label }}</span>
            <span v-if="c.note" class="resume-mode-note">{{ c.note }}</span>
          </label>
        </div>
        <textarea
          v-if="!resumeHidesPrompt"
          v-model="resumePrompt"
          class="resume-input mono"
          rows="3"
          :placeholder="resumeNeedsPrompt ? t('jobs.detail.resumePromptRequired') : t('jobs.detail.firstLine')"
        ></textarea>
        <input
          v-model="resumeLockPaths"
          class="resume-input mono"
          type="text"
          :title="DIR_LOCK_HINT"
          :aria-label="t('jobs.detail.lockDir')"
          :placeholder="t('jobs.detail.lockDirPh')"
        />
        <div class="resume-actions">
          <button
            class="resume-go mono"
            type="button"
            :disabled="resuming || (resumeNeedsPrompt && !resumePrompt.trim())"
            @click="doResume"
          >
            {{ resuming ? t('jobs.detail.resuming') : resumeButtonLabel }}
          </button>
          <span v-if="resumeError" class="resume-err mono">{{ resumeError }}</span>
        </div>
      </div>
      <div v-if="job.session_id && sessionJobs.length > 1" class="meta-item">
        <span class="meta-k mono">{{ t('jobs.detail.sessionJobs') }}</span>
        <button class="chain-toggle mono" type="button" @click="sessionJobsOpen = !sessionJobsOpen">
          {{ t('jobs.detail.sessionJobsCount', { n: sessionJobs.length }) }}<Icon :icon="sessionJobsOpen ? ChevronDown : ChevronRight" size="sm" />
        </button>
      </div>
      <ol v-if="sessionJobsOpen && sessionJobs.length > 1" class="chain-list">
        <li v-for="sj in sessionJobs" :key="sj.id" class="chain-item">
          <RouterLink
            v-if="sj.id !== props.id"
            class="chain-link meta-link mono"
            :to="`/jobs/${encodeURIComponent(sj.id)}`"
          >{{ sj.id }}</RouterLink>
          <span v-else class="chain-self mono">{{ sj.id }}{{ t('jobs.detail.current') }}</span>
          <StatusPill :status="sj.status" />
        </li>
      </ol>
      <div class="meta-item">
        <span class="meta-k mono">cwd</span><span class="meta-v mono">{{ job.cwd }}</span>
      </div>
      <!-- 只读 job（bd h-aii-0ql3）：agent 不能写文件；resume 继承该状态，不可升级为可写。 -->
      <div v-if="job.read_only" class="meta-item">
        <span class="meta-k mono">read_only</span>
        <span class="meta-v mono">{{ t('jobs.detail.readonlyNote') }}</span>
      </div>
      <!-- 只读参考目录：非空才显示（agent 只能读、不能写）。 -->
      <div v-if="job.read_dirs?.length" class="meta-item" data-test="read-dirs">
        <span class="meta-k mono">read_dirs</span>
        <ul class="meta-v meta-dirs mono">
          <li v-for="d in job.read_dirs" :key="d">{{ d }}</li>
        </ul>
      </div>
      <!-- N1 §B：指定模型（空 = agent 自身默认，不显示）。 -->
      <div v-if="job.model" class="meta-item">
        <span class="meta-k mono">model</span>
        <span class="meta-v mono">{{ job.model }}</span>
      </div>
      <!-- 同 cwd 串行锁（JOB-11）：独占=这个 job 不接受别的独占 job 与它共用工作目录（祖先/
           子目录也算同一棵）；等待时点名持有者，回答"为什么还没跑"。 -->
      <div v-if="job.dir_exclusive || job.waiting_on_job" class="meta-item">
        <span class="meta-k mono">dir</span>
        <span class="meta-v mono">
          {{ job.dir_exclusive ? t('jobs.detail.dirExclusive') : t('jobs.detail.dirShared') }}
          <template v-if="job.waiting_on_job">{{ t('jobs.detail.waitingLock', { path: job.lock_paths?.length ? job.lock_paths.join(', ') : (job.cwd ?? ''), holder: job.waiting_on_job ?? '' }) }}</template>
        </span>
      </div>
      <div v-if="job.session" class="meta-item">
        <span class="meta-k mono">{{ t('jobs.detail.acpSession') }}</span>
        <span class="meta-v mono">{{ t('jobs.detail.turnNo', { n: job.turn_no ?? 0 }) }} · {{ job.session_ending ? t('jobs.detail.ending') : status === 'awaiting_input' ? t('jobs.detail.awaitingInput') : status }}</span>
      </div>
      <div v-if="(status === 'running' || status === 'awaiting_input') && job.held_lock_paths?.length" class="meta-item">
        <span class="meta-k mono">{{ t('jobs.detail.holdsLock') }}</span>
        <span class="meta-v mono">{{ job.held_lock_paths.join(', ') }}</span>
      </div>
      <div v-if="job.session && job.session_end_reason" class="meta-item">
        <span class="meta-k mono">{{ t('jobs.detail.endReason') }}</span><span class="meta-v mono">{{ job.session_end_reason }}</span>
      </div>
      <!-- gofer-gk74：agent 自己撞上限后收尾（status 仍是 done）——把补上来的汇报与做完的
           任务区分开。 -->
      <div v-if="job.wrap_up" class="meta-item">
        <span class="meta-k mono">{{ t('jobs.detail.wrapUpReason') }}</span><span class="meta-v mono">{{ wrapUpText(job.wrap_up) }}</span>
      </div>
      <div v-if="job.status === 'waiting_dir'" class="waiting-dir-help mono">
        {{ t('jobs.detail.waitingDirHelp.before') }}<code>--read-only</code>{{ t('jobs.detail.waitingDirHelp.or') }}<code>--lock</code>{{ t('jobs.detail.waitingDirHelp.narrow') }}<code>--shared-dir</code>{{ t('jobs.detail.waitingDirHelp.noExclusive') }}<code>--worktree</code>{{ t('jobs.detail.waitingDirHelp.after') }}
      </div>
      <!-- 可靠重试（AUTO-03）：这个 job 失败后服务端还排着重试，点出第几次/上限与下次时刻；
           多条待发只报最先那条，(+N) 表示后面还排着几条。没有待发重试则整条不渲染。 -->
      <div v-if="retryHint" class="meta-item">
        <span class="meta-k mono">retry</span>
        <span class="meta-v mono"
          >{{ retryHint.text }}<template v-if="retryHint.rest > 0"> (+{{ retryHint.rest }})</template></span
        >
      </div>
      <!-- gofer-3nxa.3：声明的改动范围（验收面板 Diff 页签据此标「范围外」）。 -->
      <div v-if="job.scope?.length" class="meta-item">
        <span class="meta-k mono">scope</span>
        <span class="meta-v mono">{{ job.scope.join(', ') }}</span>
      </div>
      <!-- gofer-3nxa.4：验收标准（折叠；验收面板里有可勾选的版本）。 -->
      <div v-if="job.acceptance" class="meta-item">
        <span class="meta-k mono">acceptance</span>
        <details class="meta-v mono">
          <summary>{{ t('jobs.detail.acceptance') }}</summary>
          <pre class="acceptance-pre">{{ job.acceptance }}</pre>
        </details>
      </div>
      <!-- 人工验收（GATE-01 S3）：是否要求人验收 + 已经做出的裁决（谁/何时/为什么）。
           needs_review 时 reviewed_* 为空，正说明还没人裁。 -->
      <div v-if="job.require_review" class="meta-item">
        <span class="meta-k mono">require_review</span>
        <span class="meta-v mono">{{ t('jobs.detail.needsReview') }}</span>
      </div>
      <div v-if="job.reviewed_by" class="meta-item">
        <span class="meta-k mono">reviewed_by</span>
        <span class="meta-v mono"
          >{{ job.reviewed_by }}<template v-if="job.reviewed_at"> · {{ fmtTime(job.reviewed_at) }}</template></span
        >
      </div>
      <!-- 已有结论的待批记录（gofer-9b1b）：决定 / 人 / 时间 / 备注；理由一并回显。 -->
      <template v-if="job.hold && holdDecision">
        <div class="meta-item" data-test="hold-decision">
          <span class="meta-k mono">hold</span>
          <span class="meta-v mono"
            >{{ holdDecision }}<template v-if="job.hold.decided_by"> · {{ job.hold.decided_by }}</template
            ><template v-if="job.hold.decided_at"> · {{ fmtTime(job.hold.decided_at) }}</template></span
          >
        </div>
        <div v-if="job.hold.reason" class="meta-item">
          <span class="meta-k mono">hold_reason</span>
          <span class="meta-v mono">{{ job.hold.reason }}</span>
        </div>
        <div v-if="job.hold.note" class="meta-item">
          <span class="meta-k mono">hold_note</span>
          <span class="meta-v mono">{{ job.hold.note }}</span>
        </div>
      </template>
      <div v-if="job.review_note" class="meta-item">
        <span class="meta-k mono">review_note</span>
        <span class="meta-v mono">{{ job.review_note }}</span>
      </div>
      <!-- WT-01：受管 worktree。commits_ahead>0 = 分支上已有提交、还没合回基线分支，
           这就是"job 干完了但代码还没合"的可视信号。 -->
      <div v-if="job.worktree_path" class="meta-item">
        <span class="meta-k mono">worktree</span>
        <span class="meta-v mono" :title="job.worktree_path">{{ job.worktree_path }}</span>
      </div>
      <!-- 设计 2026-11-12 §6：state=gone = 目录还在，但已不是该分支的 checkout。gofer 不删
           未经确认的目录，只把情况说清楚。 -->
      <div v-if="wtStatus?.state === 'gone'" class="meta-item" data-test="wt-state-gone">
        <span class="meta-k mono">wt_state</span>
        <span class="meta-v mono">{{ t('jobs.detail.wt.stateGone') }} · {{ t('jobs.detail.wt.stateGoneHint') }}</span>
      </div>
      <div v-if="job.worktree_branch" class="meta-item">
        <span class="meta-k mono">wt_branch</span>
        <span class="meta-v mono">{{ job.worktree_branch }}<template v-if="job.commits_ahead"> · {{ job.commits_ahead }} commit(s) ahead</template></span>
      </div>
      <!-- Z4：把 worktree 分支合回基线分支（本机 runner；远程灰显说明） -->
      <div v-if="showWtMerge" class="meta-item meta-item--merge" data-test="wt-merge">
        <span class="meta-k mono">wt_merge</span>
        <span class="meta-v mono" :title="wtMergeText">{{ wtMergeText }}</span>
        <button
          v-if="canWriteGit"
          class="wt-merge-btn mono"
          type="button"
          :disabled="!wtMergeInfo.ok || wtStatus?.merged === true || (wtStatus != null && !wtStatus.exists)"
          :title="wtMergeInfo.reason || t('jobs.detail.mergeBranchTitle')"
          data-test="wt-merge-btn"
          @click="mergeOpen = true"
        >
          {{ t('jobs.detail.mergeToBase') }}
        </button>
        <span v-else class="meta-v mono wt-blocked" data-test="wt-merge-blocked">{{ t('jobs.detail.mergeBlocked') }}</span>
      </div>
      <!-- GIT-02：交付状态与 PR 链接；done 的 worktree job 可手动交付 / 重试 -->
      <div v-if="showDelivery" class="meta-item meta-item--merge" data-test="wt-deliver">
        <span class="meta-k mono">delivery</span>
        <span class="meta-v mono" :title="deliveryText(job.delivery)">
          {{ deliveryText(job.delivery) || (job.delivery_mode && job.delivery_mode !== 'none' ? t('jobs.detail.willDeliver', { label: deliveryModeLabel(job.delivery_mode) }) : t('jobs.detail.notDelivered')) }}
          <a v-if="deliveryLink(job.delivery)" :href="deliveryLink(job.delivery)?.href" target="_blank" rel="noopener">{{ deliveryLink(job.delivery)?.label }}</a>
        </span>
        <template v-if="job.status === 'done' && canWriteGit">
          <select v-model="deliverMode" class="mono wt-deliver-mode" :disabled="delivering">
            <option value="">{{ t('jobs.detail.deliveryDefault') }}</option>
            <option value="merge">{{ t('jobs.detail.deliveryMerge') }}</option>
            <option value="push">{{ t('jobs.detail.deliveryPush') }}</option>
            <option value="pr">{{ t('jobs.detail.deliveryPr') }}</option>
          </select>
          <button class="wt-merge-btn mono" type="button" :disabled="delivering" data-test="wt-deliver-btn" @click="onDeliver">
            {{ delivering ? t('jobs.detail.delivering') : t('jobs.detail.deliver') }}
          </button>
        </template>
        <span v-if="deliverError" class="meta-v mono bad">{{ deliverError }}</span>
      </div>
      <div class="meta-item">
        <span class="meta-k mono">started</span><span class="meta-v mono">{{ fmtTime(job.started_at) }}</span>
      </div>
      <!-- RECOV-01：worker 断线后 job 被 held 在 recovering；显示进入该状态的时刻（0/缺省不渲染） -->
      <div v-if="job.recovering_since" class="meta-item">
        <span class="meta-k mono">recovering_since</span>
        <span class="meta-v mono">{{ fmtTime(job.recovering_since) }}</span>
      </div>
      <div class="meta-item">
        <span class="meta-k mono">duration</span>
        <span class="meta-v duration-value mono">
          {{ durationText }}
          <span class="duration-timeout mono" :title="timeoutTitle">({{ timeoutText }})</span>
          <span v-if="timeoutClampText" class="duration-clamp mono" data-test="timeout-clamp">{{ timeoutClampText }}</span>
        </span>
      </div>
      <div class="meta-item">
        <span class="meta-k mono">exit_code</span>
        <span class="meta-v mono" :class="{ bad: job.exit_code !== 0 && isTerminalView }">
          {{ isTerminalView ? job.exit_code : '—' }}
        </span>
      </div>
    </div>

    <p v-if="job?.error" class="error mono">{{ job.error }}</p>

    <p v-if="streamError" class="stream-err mono">
      {{ t('jobs.detail.disconnected', { msg: streamError }) }}
      <button class="reconnect" type="button" @click="manualReconnect">{{ t('jobs.detail.reconnect') }}</button>
    </p>

    <!-- 验收面板（REV-01）：汇报 / 提交 / Diff / 验证 / 用量五页签 + 底部 Accept/Reject
         （已验收则回显 reviewed_by/at/note）。裁决与跳转经事件回传本页。 -->
    <MergeDialog
      v-if="mergeOpen && job"
      :job-id="job.id"
      :branch="job.worktree_branch"
      :can-cleanup="wtCanCleanup"
      :remote-reason="wtMergeInfo.reason"
      @close="mergeOpen = false"
      @done="onMergeDone"
    />
    <ReviewPanel
      v-if="active === 'review' && job && showReviewPanel"
      :job="job"
      :blocked-reason="reviewBlockedReason"
      @updated="applyStatus"
      @resumed="onReviewResumed"
    />

    <!-- 预览（job preview）：对运行中 job 的本机端口开一个短期浏览器预览；逻辑在 utils/jobPreviews.ts。 -->
    <JobPreviews v-if="active === 'overview' && job" :job-id="job.id" :status="status" />

    <!-- 渲染命令：独立于「产出与审计」，running 态只要后端给出 rendered_command 即展示。 -->
    <section v-if="active === 'overview' && renderedCommand" class="rendered-command">
      <div class="outcome-block">
        <div class="outcome-head">
          <span class="outcome-k mono">{{ t('jobs.detail.renderedCommand') }}</span>
          <span class="outcome-actions">
            <button
              v-if="canViewCommandMarkdown"
              class="copy-btn mono"
              type="button"
              @click="commandMarkdownMode = !commandMarkdownMode"
            >
              {{ commandMarkdownMode ? t('jobs.detail.viewSource') : t('jobs.detail.viewMarkdown') }}
            </button>
            <button class="copy-btn mono" type="button" @click="copyCommand">
              {{ copied ? t('jobs.detail.copied') : t('jobs.detail.copy') }}
            </button>
          </span>
        </div>
        <div
          v-if="canViewCommandMarkdown && commandMarkdownMode"
          class="outcome-pre outcome-pre--cmd outcome-md msg-body"
          v-html="renderedCommandMarkdown"
        />
        <pre v-else class="outcome-pre outcome-pre--cmd mono"><span class="cmd-bin">{{ renderedCommand.command }}</span><template
          v-for="(a, i) in renderedCommand.args ?? []"
          :key="i"
        > {{ a }}</template></pre>
        <details
          v-if="(renderedCommand.env_keys ?? []).length > 0"
          class="env-fold"
        >
          <summary class="mono">
            {{ t('jobs.detail.envKeys', { n: (renderedCommand.env_keys ?? []).length }) }}
          </summary>
          <ul class="env-list mono">
            <li v-for="k in renderedCommand.env_keys ?? []" :key="k">{{ k }}</li>
          </ul>
        </details>
      </div>
    </section>

    <section v-if="active === 'messages' && job?.messenger" class="messenger-meta">
      <div class="outcome-block">
        <div class="outcome-head">
          <span class="outcome-k mono">{{ t('jobs.detail.messengerMessage') }}</span>
          <span class="messenger-channel mono">{{ t('jobs.detail.messengerChannel', { kind: job.messenger.channel === 'resident' ? t('jobs.detail.messengerResident') : t('jobs.detail.messengerOneShot') }) }}</span>
        </div>
        <dl class="messenger-fields mono">
          <dt>{{ t('jobs.detail.targetSession') }}</dt>
          <dd>{{ job.messenger.target_session || '—' }}</dd>
          <dt>{{ t('jobs.detail.messageBody') }}</dt>
          <dd><pre>{{ job.messenger.message || '—' }}</pre></dd>
        </dl>
      </div>
    </section>

    <!-- 「消息」区（gofer-chd9）：发给 agent 的消息（首条 prompt + 会话每轮 say）与 agent
         回复摘要，按时间升序。首条消息可展开看被剥掉的完整注入内容（rules 段）。 -->
    <section v-if="active === 'messages' && showJobMessages(job) && messages.length > 0" class="job-messages" data-test="job-messages">
      <h2 class="outcomes-title mono">{{ t('jobs.detail.messages') }}</h2>
      <ConversationTimeline :entries="messageEntries" data-test="job-message-timeline" />
    </section>

    <section v-if="active === 'messages' && job?.session" class="session-composer-card">
      <div class="session-composer-head">
        <h2 class="outcomes-title mono">{{ t('jobs.detail.acpMessages') }}</h2>
        <span class="session-composer-state mono">
          <template v-if="status === 'awaiting_input' && !job?.session_ending">{{ t('jobs.detail.awaitingInput') }}</template>
          <template v-else>{{ t('jobs.detail.sessionStates') }}</template>
        </span>
      </div>
      <div class="session-composer-row">
        <textarea
          v-model="sessionMessage"
          class="session-input session-input-multiline mono"
          rows="3"
          :disabled="readOnly || sessionBusy || status !== 'awaiting_input' || !!job?.session_ending"
          :placeholder="t('jobs.detail.firstLine')"
          :aria-label="t('jobs.detail.acpMessageAria')"
          @keydown="onSessionMessageKeydown"
        ></textarea>
        <button
          v-if="!readOnly"
          class="title-action mono"
          type="button"
          :disabled="sessionBusy || status !== 'awaiting_input' || !!job?.session_ending || !sessionMessage.trim()"
          @click="doSessionSay"
        >{{ sessionBusy ? t('jobs.detail.sending') : t('jobs.detail.send') }}</button>
      </div>
      <p v-if="readOnly" class="session-composer-help mono" data-test="session-readonly">{{ t('jobs.detail.readonlySend') }}</p>
      <p v-if="status !== 'awaiting_input' || job?.session_ending" class="session-composer-help mono">
        {{ t('jobs.detail.notInputtable', { state: job?.session_ending ? t('jobs.detail.ending') : status }) }}
      </p>
      <p v-if="sessionError" class="error mono">{{ sessionError }}</p>
    </section>

    <!-- 运行中交互区：待应答卡片（排队作答）+ 已应答折叠 -->
    <section
      v-if="active === 'events' && (pendingInteractions.length > 0 || answeredInteractions.length > 0)"
      class="interactions"
    >
      <h2 class="interactions-title mono">
        <span class="warn">⚠</span> {{ t('jobs.detail.interactions') }}
        <span v-if="pendingInteractions.length > 0" class="count mono"
          >{{ pendingInteractions.length }}</span
        >
      </h2>

      <div v-for="it in pendingInteractions" :key="it.id" class="icard-wrap">
        <InteractionCard
          :interaction="it"
          :submitting="submittingIds.has(it.id)"
          :readonly="readOnly"
          @answer="(v) => onAnswer(it.id, v)"
          @punt="onPunt(it.id)"
        />
        <p v-if="interactionErrors.get(it.id)" class="icard-err mono">
          {{ t('jobs.detail.interactionFailed', { msg: String(interactionErrors.get(it.id) ?? '') }) }}
        </p>
      </div>

      <details v-if="answeredInteractions.length > 0" class="answered-fold">
        <summary class="mono">
          {{ t('jobs.detail.answeredCount', { n: answeredInteractions.length }) }}
        </summary>
        <InteractionCard
          v-for="it in answeredInteractions"
          :key="it.id"
          :interaction="it"
        />
      </details>
    </section>

    <section v-if="active === 'overview' && logTail.length > 0" class="log-tail" data-test="log-tail">
      <h2 class="outcomes-title mono">{{ t('jobs.detail.recentLog') }}</h2>
      <pre class="log-tail-pre mono">{{ logTail.join('\n') }}</pre>
      <button class="review-banner-btn mono" type="button" @click="goTab(JOB_TAB.log)">
        {{ t('jobs.tab.log') }}
      </button>
    </section>

    <!-- 事件时间线（E13）：append-only 生命周期事件，每事件一行（图标 + 标签 +
         关键 detail + 相对时间）。仿 interactions 渲染风格，仅在有事件时展示。 -->
    <section v-if="active === 'events' && timelineEvents.length > 0" class="timeline">
      <h2 class="timeline-title mono">{{ t('jobs.detail.timeline') }}</h2>
      <button
        v-if="eventsTruncated"
        type="button"
        class="timeline-earlier mono"
        :disabled="eventsLoadingEarlier"
        @click="loadEarlierEvents"
      >
        {{ eventsLoadingEarlier ? t('jobs.detail.loading') : t('jobs.detail.timelineEarlier') }}
      </button>
      <ul class="timeline-list">
        <li
          v-for="ev in timelineEvents"
          :key="ev.seq"
          class="timeline-row"
          :class="'ev-' + ev.type.replace('.', '-')"
        >
          <Icon class="ev-icon" :icon="eventIcon(ev.type)" size="sm" />
          <span class="ev-label mono">{{ eventLabel(ev.type) }}</span>
          <span v-if="eventDetailText(ev)" class="ev-detail mono" :title="eventDetailText(ev)">
            {{ eventDetailText(ev) }}
          </span>
          <span class="ev-time mono">{{ fmtTime(ev.at) }}</span>
        </li>
      </ul>
    </section>

    <!-- 评论区（MCP-05 阶段 A）：job 上的评论线程。user 作者的评论里 @agent/@role
         会经服务端同一个 Submit 入口派一个 job，行上显示回链。 -->
    <section v-if="active === 'events'" class="comments">
      <h2 class="comments-title mono">{{ t('jobs.detail.comments') }}</h2>
      <CommentThread
        v-if="job"
        :key="props.id"
        scope="job"
        :id="props.id"
        :initial="commentsInit"
        :reload-key="commentsReloadKey"
        :readonly="readOnly"
        :placeholder="t('jobs.detail.commentPlaceholder')"
      />
    </section>

    <!-- webhook 投递（E14）：只读，每条投递一行（状态徽标 + 目标 + 关键信息）。
         无通知配置时 deliveries 为空，整节不展示。 -->
    <section v-if="active === 'events' && deliveries.length > 0" class="deliveries">
      <h2 class="deliveries-title mono">{{ t('jobs.detail.deliveries') }}</h2>
      <ul class="deliveries-list">
        <li
          v-for="d in deliveries"
          :key="d.id"
          class="delivery-row"
        >
          <span class="dl-badge mono" :class="'dl-' + d.status">{{ deliveryLabel(d) }}</span>
          <span class="dl-target mono" :title="d.target">{{ d.target }}</span>
          <span
            v-if="d.last_error"
            class="dl-error mono"
            :title="d.last_error"
          >{{ d.last_error }}</span>
          <span
            v-if="d.status === 'pending' && d.next_retry_at > 0 && d.attempts > 0"
            class="dl-time mono"
          >{{ t('jobs.detail.nextRetry', { time: fmtTime(d.next_retry_at) }) }}</span>
        </li>
      </ul>
    </section>

    <!-- 终端会话：pty relay 元数据与录制下载入口。 -->
    <section v-if="active === 'events' && ptySessions.length > 0" class="pty-sessions">
      <h2 class="pty-sessions-title mono">{{ t('jobs.detail.ptySessions') }}</h2>
      <ul class="pty-sessions-list">
        <li
          v-for="s in ptySessions"
          :key="s.pty_session_id"
          class="pty-session-row"
        >
          <span class="pty-size mono">{{ s.cols }}×{{ s.rows }}</span>
          <span class="pty-bytes mono">{{ ptySessionBytes(s) }}</span>
          <span class="pty-duration mono">{{ ptySessionDuration(s) }}</span>
          <span v-if="s.encrypted" class="pty-encrypted mono">{{ t('jobs.detail.encrypted') }}</span>
          <span class="pty-state mono">{{ s.state }}</span>
          <button
            v-if="s.has_recording"
            class="pty-download mono"
            type="button"
            :disabled="downloadingRecordingIds.has(s.pty_session_id)"
            @click="onDownloadRecording(s.pty_session_id)"
          >
            {{ downloadingRecordingIds.has(s.pty_session_id) ? t('jobs.detail.downloading') : t('jobs.detail.downloadRecording') }}
          </button>
        </li>
      </ul>
      <p v-if="ptySessionError" class="artifact-err mono">{{ ptySessionError }}</p>
    </section>

    <!-- 唤醒（JOB-09）：登记在 job 上的事件订阅/定时器 —— 条件到达时 gofer 自动续投
         这个 job。列表 + 开关 + 新建表单 + 触发历史（来自 job.wakeup_* 事件）。 -->
    <section v-if="active === 'events' && (wakeups.length > 0 || wakeupFormOpen)" class="wakeups">
      <h2 class="wakeups-title mono">
        {{ t('jobs.detail.wakeups') }}
        <span v-if="wakeupSummary" class="wakeups-sum mono">{{ wakeupSummary }}</span>
        <button class="wakeups-add mono" type="button" @click="wakeupFormOpen = !wakeupFormOpen">
          {{ wakeupFormOpen ? t('jobs.detail.expand') : t('jobs.detail.wakeupNew') }}
        </button>
      </h2>

      <ul v-if="wakeups.length > 0" class="wakeups-list">
        <li v-for="w in wakeups" :key="w.id" class="wakeup-row" :class="{ 'wakeup-row--off': !w.enabled }">
          <span class="wakeup-kind mono">{{ w.kind }}</span>
          <span class="wakeup-target mono">{{ wakeupTarget(w) }}</span>
          <span class="wakeup-trigger mono" :title="wakeupTrigger(w)">{{ wakeupTrigger(w) }}</span>
          <span class="wakeup-instruction mono" :title="w.instruction || ''">{{ w.instruction || t('jobs.detail.wakeupNoInstruction') }}</span>
          <span class="wakeup-count mono" :title="`coalesced ${w.coalesced_count}`">
            {{ t('jobs.detail.wakeupFired', { n: w.fired_count }) }}<template v-if="w.coalesced_count > 0">{{ t('jobs.detail.wakeupCoalesced', { n: w.coalesced_count }) }}</template>
          </span>
          <RouterLink
            v-if="w.continuation_job_id"
            class="wakeup-cont mono"
            :to="`/jobs/${w.continuation_job_id}`"
          >{{ t('jobs.detail.wakeupLastContinuation', { id: shortId(w.continuation_job_id) }) }}</RouterLink>
          <button
            class="wakeup-btn mono"
            type="button"
            :disabled="wakeupBusyOn(w.id)"
            @click="onToggleWakeup(w)"
          >{{ w.enabled ? t('jobs.detail.disable') : t('jobs.detail.enable') }}</button>
          <button
            class="wakeup-btn mono"
            type="button"
            :disabled="wakeupBusyOn(w.id)"
            @click="onDeleteWakeup(w)"
          >{{ t('jobs.detail.wakeupDelete') }}</button>
        </li>
      </ul>

      <form v-if="wakeupFormOpen" class="wakeup-form" @submit.prevent="onCreateWakeup">
        <label class="wakeup-field mono">
          {{ t('jobs.detail.wakeupKind') }}
          <select v-model="wakeupForm.kind" class="mono">
            <option value="at">{{ t('jobs.detail.wakeupKindAt') }}</option>
            <option value="every">{{ t('jobs.detail.wakeupKindEvery') }}</option>
            <option value="cron">{{ t('jobs.detail.wakeupKindCron') }}</option>
            <option value="event">{{ t('jobs.detail.wakeupKindEvent') }}</option>
          </select>
        </label>
        <label v-if="wakeupForm.kind === 'at'" class="wakeup-field mono">
          {{ t('jobs.detail.wakeupDelay') }}
          <input v-model="wakeupForm.after" class="mono" placeholder="10m" />
        </label>
        <label v-if="wakeupForm.kind === 'every'" class="wakeup-field mono">
          {{ t('jobs.detail.wakeupEvery') }}
          <input v-model="wakeupForm.every" class="mono" placeholder="1h" />
        </label>
        <template v-if="wakeupForm.kind === 'cron'">
          <label class="wakeup-field mono">
            {{ t('jobs.detail.wakeupCron') }}
            <input v-model="wakeupForm.cron" class="mono" placeholder="0 9 * * 1-5" />
          </label>
          <label class="wakeup-field mono">
            {{ t('jobs.detail.wakeupTz') }}
            <input v-model="wakeupForm.timezone" class="mono" :placeholder="t('jobs.detail.wakeupTzPh')" />
          </label>
        </template>
        <template v-if="wakeupForm.kind === 'event'">
          <label class="wakeup-field mono">
            {{ t('jobs.detail.wakeupEvent') }}
            <input v-model="wakeupForm.event" class="mono" :placeholder="WAKEUP_EVENT_TYPES.join(',')" />
          </label>
          <label class="wakeup-field mono">
            {{ t('jobs.detail.wakeupWatchJob') }}
            <input v-model="wakeupForm.filterJob" class="mono" :placeholder="t('jobs.detail.wakeupWatchJobPh')" />
          </label>
          <label class="wakeup-field mono">
            {{ t('jobs.detail.wakeupStatus') }}
            <input v-model="wakeupForm.status" class="mono" :placeholder="t('jobs.detail.wakeupStatusPh')" />
          </label>
        </template>
        <label class="wakeup-field mono">
          {{ t('jobs.detail.wakeupMode') }}
          <select v-model="wakeupForm.mode" class="mono">
            <option value="">{{ t('jobs.detail.wakeupModeDefault') }}</option>
            <option value="once">once</option>
            <option value="continuous">continuous</option>
          </select>
        </label>
        <label class="wakeup-field wakeup-field--wide mono">
          {{ t('jobs.detail.wakeupInstruction') }}
          <input v-model="wakeupForm.instruction" class="mono" :placeholder="t('jobs.detail.wakeupInstructionPh')" />
        </label>
        <button class="wakeup-btn wakeup-btn--primary mono" type="submit" :disabled="wakeupSubmitting">
          {{ wakeupSubmitting ? t('jobs.detail.submitting') : t('jobs.detail.create') }}
        </button>
        <p v-if="wakeupFormError" class="artifact-err mono">{{ wakeupFormError }}</p>
      </form>

      <div v-if="wakeupHistory.length > 0" class="wakeup-history">
        <p class="diff-note mono">{{ t('jobs.detail.wakeupHistory', { n: wakeupHistory.length }) }}</p>
        <ul class="timeline-list">
          <li v-for="ev in wakeupHistory" :key="ev.seq" class="timeline-row">
            <Icon class="ev-icon" :icon="eventIcon(ev.type)" size="sm" />
            <span class="ev-label mono">{{ eventLabel(ev.type) }}</span>
            <span class="ev-detail mono" :title="wakeupHistoryText(ev)">{{ wakeupHistoryText(ev) }}</span>
            <span class="ev-time mono">{{ fmtTime(ev.at) }}</span>
          </li>
        </ul>
      </div>

      <p v-if="wakeupError" class="artifact-err mono">{{ wakeupError }}</p>
    </section>

    <!-- 变更（§7.1）：提交（sha 可复制）与未提交 diff 从「产物」里拆出来，单独一页签。 -->
    <section v-if="active === 'changes'" class="outcomes" data-test="job-changes">
      <h2 class="outcomes-title mono">{{ t('jobs.tab.changes') }}</h2>
      <!-- 提交列表（SUP-01 C）：本 job 产出的提交（base..HEAD，新→旧）。worktree job
           的交付物就在这些提交里；点 sha 复制，便于合回主干或核对。 -->
      <div v-if="commits.length > 0" class="outcome-block">
        <div class="outcome-head">
          <span class="outcome-k mono">{{ t('jobs.detail.commitsCount', { n: commits.length }) }}</span>
          <span v-if="job?.base_sha" class="diff-note mono" :title="job.base_sha">{{ t('jobs.detail.baseline', { sha: shortSha(job.base_sha) }) }}</span>
        </div>
        <ul class="artifact-list">
          <li v-for="c in commits" :key="c.sha" class="artifact-row">
            <button class="artifact-dl mono" type="button" :title="t('jobs.detail.copySha', { sha: c.sha })" @click="copyCommit(c.sha)">
              {{ c.sha }}
            </button>
            <span class="artifact-name" :title="c.subject">{{ c.subject }}</span>
          </li>
        </ul>
      </div>

      <!-- diff 快照(E12)：git diff --stat 摘要（未提交改动）+ 查看完整 diff。 -->
      <div v-if="diffSummary" class="outcome-block">
        <div class="outcome-head">
          <span class="outcome-k mono">{{ t('jobs.detail.changed') }}</span>
          <button
            class="copy-btn mono"
            type="button"
            :disabled="diffLoading"
            @click="onViewDiff"
          >
            {{ diffLoading ? t('jobs.detail.loading') : t('jobs.detail.viewFullDiff') }}
          </button>
        </div>
        <p class="diff-note mono">{{ t('jobs.detail.uncommittedNote') }}</p>
        <pre class="outcome-pre diff-stat mono">{{ diffSummary }}</pre>
        <p v-if="diffError" class="artifact-err mono">{{ diffError }}</p>
      </div>

      <p v-if="commits.length === 0 && !diffSummary" class="changes-empty mono">
        {{ t('jobs.changes.empty') }}
      </p>
    </section>

    <!-- 产出与审计：结构化结果(E6) + 产物 + diff。仅在有内容时展示。 -->
    <section v-if="active === 'artifacts' && hasOutcomes" class="outcomes">
      <h2 class="outcomes-title mono">
        {{ t('jobs.detail.outcomes') }}
        <span v-if="isRemoteSource" class="source-badge mono" :class="'source-' + sourceKind">{{ sourceLabel }}</span>
      </h2>

      <!-- 结构化结果：<result_dir>/result.json pretty-print。 -->
      <div v-if="resultJsonPretty" class="outcome-block">
        <div class="outcome-head">
          <span class="outcome-k mono">{{ t('jobs.detail.structured') }}</span>
        </div>
        <pre class="outcome-pre result-json mono">{{ resultJsonPretty }}</pre>
      </div>

      <!-- 产物清单(E1)：name(title) + size(mono) + 下载（带鉴权 fetch+blob）。
           远端执行(P4)：仅回清单元数据，文件留执行机 → 不提供下载，标注来源。 -->
      <div v-if="artifacts.length > 0" class="outcome-block">
        <div class="outcome-head">
          <span class="outcome-k mono">{{ t('jobs.detail.artifactsCount', { n: artifacts.length }) }}</span>
        </div>
        <p v-if="isRemoteSource" class="diff-note mono">
          {{ t('jobs.detail.remoteNote', { source: sourceLabel }) }}
        </p>
        <ul class="artifact-list">
          <li v-for="a in artifacts" :key="a.name" class="artifact-row">
            <span class="artifact-name" :title="a.name">{{ a.name }}</span>
            <span class="artifact-size mono">{{ fmtSize(a.size) }}</span>
            <template v-if="!isRemoteSource">
              <button
                class="artifact-dl mono"
                type="button"
                :disabled="previewingNames.has(a.name)"
                @click="onPreview(a.name)"
              >
                {{ previewingNames.has(a.name) ? t('jobs.detail.opening') : t('jobs.detail.preview') }}
              </button>
              <button
                class="artifact-dl mono"
                type="button"
                :disabled="downloadingNames.has(a.name)"
                @click="onDownload(a.name)"
              >
                {{ downloadingNames.has(a.name) ? t('jobs.detail.downloading') : t('jobs.detail.download') }}
              </button>
            </template>
            <span v-else class="artifact-remote mono">{{ t('jobs.detail.remoteKeep') }}</span>
          </li>
        </ul>
        <p v-if="artifactError" class="artifact-err mono">{{ artifactError }}</p>
        <p v-if="previewError" class="artifact-err mono">{{ previewError }}</p>
      </div>

      <!-- 文件传输（XFER-01 X2）：--upload / --collect 的落地结果。后端只在真用过时发
           xfer；三段全空也不摆空盒子。收集到的文件本体就在产物的 collected/ 下（且即使
           远端执行也已在 hub 上），故点击直接复用产物预览/下载通道。 -->
      <div v-if="xfer && hasXferDetail" class="outcome-block">
        <div class="outcome-head">
          <span class="outcome-k mono">{{ t('jobs.detail.files') }}</span>
        </div>

        <!-- 上传：执行机在 agent 起跑前放进 dest（cwd 相对）的文件；失败的会说明原因
             （此时 agent 没跑、job 已 failed）。 -->
        <div v-if="xferUploads.length > 0" class="xfer-part">
          <p class="diff-note mono">{{ t('jobs.detail.uploadsNote', { n: xferUploads.length }) }}</p>
          <ul class="artifact-list">
            <li v-for="(u, i) in xferUploads" :key="`up-${i}-${u.dest}`" class="artifact-row">
              <span class="artifact-name mono" :title="u.dest">{{ u.dest }}</span>
              <span class="artifact-size mono">{{ fmtSize(u.size) }}</span>
              <span class="xfer-chip mono" :class="u.ok ? 'xfer-chip--ok' : 'xfer-chip--bad'">
                {{ u.ok ? t('jobs.detail.xferOk') : t('jobs.detail.xferFailed') }}
              </span>
              <span v-if="!u.ok && u.error" class="xfer-note mono" :title="u.error">{{ u.error }}</span>
            </li>
          </ul>
        </div>

        <!-- 收集：job 结束后按 cwd 匹配到的文件，本体落在本 job 产物的 collected/ 下。 -->
        <div v-if="xferCollected.length > 0" class="xfer-part">
          <p class="diff-note mono">{{ t('jobs.detail.collectedNote', { n: xferCollected.length }) }}</p>
          <ul class="artifact-list">
            <li v-for="c in xferCollected" :key="`col-${c.name}`" class="artifact-row">
              <button
                class="artifact-name xfer-name-btn mono"
                type="button"
                :title="t('jobs.detail.previewTitle', { name: collectedName(c.name) })"
                :disabled="previewingNames.has(collectedName(c.name))"
                @click="onPreview(collectedName(c.name), 'xfer')"
              >
                {{ c.name }}
              </button>
              <span class="artifact-size mono">{{ fmtSize(c.size) }}</span>
              <button
                class="artifact-dl mono"
                type="button"
                :disabled="downloadingNames.has(collectedName(c.name))"
                @click="onDownload(collectedName(c.name), 'xfer')"
              >
                {{ downloadingNames.has(collectedName(c.name)) ? t('jobs.detail.downloading') : t('jobs.detail.download') }}
              </button>
            </li>
          </ul>
        </div>

        <!-- 跳过：匹配到但没传回的文件（超单文件/总量上限等），连同原因列出。 -->
        <div v-if="xferSkipped.length > 0" class="xfer-part">
          <p class="diff-note mono">{{ t('jobs.detail.skippedNote', { n: xferSkipped.length }) }}</p>
          <ul class="artifact-list">
            <li v-for="(sk, i) in xferSkipped" :key="`skip-${i}-${sk.name || sk.pattern || ''}`" class="artifact-row">
              <span class="artifact-name mono" :title="sk.name || sk.pattern || ''">{{ sk.name || sk.pattern || t('jobs.detail.unnamed') }}</span>
              <span v-if="sk.pattern && sk.name" class="artifact-size mono" :title="`pattern ${sk.pattern}`">{{ sk.pattern }}</span>
              <span class="xfer-note mono" :title="sk.reason">{{ sk.reason }}</span>
            </li>
          </ul>
        </div>

        <p v-if="xferFileError" class="artifact-err mono">{{ xferFileError }}</p>
      </div>

      <!-- 验证步骤（SUP-01 P2）：agent 正常结束后在执行机同 cwd/env 跑的验收命令。
           failed/timeout 就是该 job 失败的原因；点「查看输出」跳到 stderr 末尾看命令的原始输出。 -->
      <div v-if="verify" class="outcome-block" :class="verifyTone">
        <div class="outcome-head">
          <span class="outcome-k mono">{{ t('jobs.detail.verify') }}</span>
          <span class="verify-status mono" :class="verifyTone">{{ verifyText }}</span>
          <button class="copy-btn mono" type="button" @click="scrollToVerifyOutput">
            {{ t('jobs.detail.verifyOutput') }}
          </button>
        </div>
        <pre class="outcome-pre verify-cmd mono">{{ verifyCommand }}</pre>
      </div>

      <!-- 用量/成本（SUP-01 E）：agent 自报的 token/成本结算。缺项不显示（没报 ≠ 0），
           行尾括号是来源；远端 job 的数字由执行机采集后随 Outcome 回传。 -->
      <div v-if="usageText || budgetText || agentBudgetText" class="outcome-block">
        <div class="outcome-head">
          <span class="outcome-k mono">{{ t('jobs.detail.usage') }}</span>
          <span v-if="agentBudgetDone" class="budget-done-badge mono" data-test="agent-budget-exhausted">{{ t('jobs.detail.budgetExhausted') }}</span>
        </div>
        <pre v-if="usageText" class="outcome-pre verify-cmd mono">{{ usageText }}</pre>
        <!-- N2 §B：预算上限（已合并 agent / 项目默认）与已用；越线的 job failure_class=budget。 -->
        <pre v-if="budgetText" class="outcome-pre verify-cmd mono">{{ t('jobs.detail.budget', { value: budgetText }) }}</pre>
        <!-- gofer-hnqf：agent 自报的软预算（agent_tokens / agent_cost_usd）已用 / 上限。 -->
        <pre v-if="agentBudgetText" class="outcome-pre verify-cmd mono" data-test="agent-budget-line">{{ t('jobs.detail.budget', { value: agentBudgetText }) }}</pre>
      </div>
    </section>

    <template v-if="active === 'log'">
    <LogTape
      ref="logTape"
      :stdout-label="job?.interactive ? t('jobs.detail.terminal') : 'stdout'"
      :stdout="stdout"
      :stderr="stderr"
      :stdout-lines="stdoutLines"
      :stderr-lines="stderrLines"
      :stdout-append="stdoutAppend"
      :stderr-append="stderrAppend"
      :stdout-reset="stdoutReset"
      :stderr-reset="stderrReset"
      :live="live"
      :mode="isTerminalView ? 'paged' : 'live'"
      :stdout-total="logPages.stdout.total"
      :stderr-total="logPages.stderr.total"
      :stdout-can-load-earlier="stdoutCanLoadEarlier"
      :stderr-can-load-earlier="stderrCanLoadEarlier"
      :stdout-loading="logPages.stdout.loading"
      :stderr-loading="logPages.stderr.loading"
      @load-earlier="onLoadEarlier"
      @load-all="onLoadAll"
    />
    </template>

    <!-- 页签内容结束：上面各区块用默认插槽的作用域变量 active 决定所在页签。 -->
      </template>
    </Tabs>

    <!-- 反向链接：谁引用了这个 job（空则不渲染）。 -->
    <RefsPanel v-if="job" kind="job" :id="job.id" />

    <!-- 产物预览弹层（E19a）：点击产物「预览」打开；md/图/json/文本经 FilePreview
         渲染（md 走 marked + DOMPurify sanitize）。点遮罩或「关闭」收起。 -->
    <div
      v-if="preview"
      class="preview-overlay"
      @click.self="closePreview"
    >
      <div class="preview-modal">
        <div class="preview-head">
          <span class="preview-name mono" :title="preview.name">{{ preview.name }}</span>
          <div class="preview-actions">
            <button class="copy-btn mono" type="button" @click="onPreviewDownload">{{ t('jobs.detail.download') }}</button>
            <button class="copy-btn mono" type="button" @click="closePreview">{{ t('jobs.detail.close') }}</button>
          </div>
        </div>
        <div class="preview-body">
          <FilePreview
            :name="preview.name"
            :blob="preview.blob"
            @download="onPreviewDownload"
          />
        </div>
      </div>
    </div>

    <!-- 完整 diff 右侧抽屉：点遮罩或「关闭」收起。diff 内容通常较长，抽屉给足高度纵向滚动。 -->
    <div
      v-if="diffOpen"
      class="drawer-overlay"
      @click.self="closeDiff"
    >
      <div class="drawer-panel" role="dialog" :aria-label="t('jobs.detail.fullDiff')">
        <div class="drawer-head">
          <span class="drawer-title mono">{{ t('jobs.detail.fullDiff') }}</span>
          <button class="copy-btn mono" type="button" @click="closeDiff">{{ t('jobs.detail.close') }}</button>
        </div>
        <div class="drawer-body">
          <pre class="drawer-diff mono">{{ fullDiffText }}</pre>
        </div>
      </div>
    </div>

    <!-- 浏览器终端右侧抽屉：与日志 SSE 并存，pty 输出不写 stdout.log。 -->
    <div
      v-if="terminalOpen"
      class="drawer-overlay"
      @click.self="closeTerminal"
    >
      <div
        class="drawer-panel terminal-drawer"
        role="dialog"
        :aria-label="t('jobs.detail.terminal')"
      >
        <div class="drawer-head terminal-drawer-head">
          <span class="drawer-title mono">{{ t('jobs.detail.terminal') }} · {{ shortId(props.id) }}</span>
          <div class="term-mode-toggle mono" role="group" :aria-label="t('jobs.detail.terminalMode')">
            <button
              type="button"
              :class="{ active: termMode === 'write' }"
              @click="termMode = 'write'"
            >
              {{ t('jobs.detail.write') }}
            </button>
            <button
              type="button"
              :class="{ active: termMode === 'read' }"
              @click="termMode = 'read'"
            >
              {{ t('jobs.detail.readonly') }}
            </button>
          </div>
          <button class="copy-btn mono" type="button" @click="closeTerminal">{{ t('jobs.detail.close') }}</button>
        </div>
        <div class="drawer-body terminal-drawer-body">
          <AttachTerminal
            :key="termMode"
            :job-id="props.id"
            :mode="termMode"
            @exit="onTermExit"
            @closed="closeTerminal"
            @error="onTermError"
          />
          <p v-if="terminalExitText" class="term-exit mono">{{ terminalExitText }}</p>
          <p v-if="termError" class="term-error mono">{{ termError }}</p>
        </div>
      </div>
    </div>
  </div>
</template>

<style scoped>
.detail {
  min-width: 0;
}
/* 概览里的「去验收」横幅（§7.1）：黄色只代表「需要人」（§5）。 */
.review-banner {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: var(--s2);
  margin: 0 0 var(--s3);
  padding: var(--s2) var(--s3);
  border: 1px solid var(--need);
  border-left-width: 3px;
  border-radius: var(--r-ctl);
  color: var(--ink);
  font-size: var(--fs-sm);
}
.review-banner-btn {
  min-height: 28px;
  padding: 0 var(--s2);
  background: none;
  border: 1px solid var(--need);
  border-radius: var(--r-ctl);
  color: var(--ink);
  font: inherit;
  cursor: pointer;
}
.review-banner-btn:hover {
  background: var(--surface-2);
}
.review-banner-btn:focus-visible {
  outline: 2px solid var(--focus);
  outline-offset: 1px;
}
.changes-empty {
  color: var(--ink-3);
  font-size: var(--fs-sm);
}
/* 概览里的最近日志：只看末 6 行，完整日志在「日志」页签。 */
.log-tail-pre {
  margin: 0 0 var(--s2);
  padding: var(--s2);
  max-height: 180px;
  overflow: auto;
  border: 1px solid var(--line);
  border-radius: var(--r-ctl);
  font-size: var(--fs-xs);
  white-space: pre-wrap;
  word-break: break-all;
}
.hosted-badge,
.allow-detach-badge {
  padding: 0 6px;
  border: 1px solid var(--line);
  border-radius: 999px;
  font-size: 11px;
  color: var(--ink-3);
}

.detail-head {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
  justify-content: space-between;
  margin-bottom: 12px;
}
.back {
  font-size: 13px;
  color: var(--ink-3);
}
.back:hover {
  color: var(--accent);
}
.head-right {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 16px;
}
.terminal-open,
.rebuild-btn {
  background: transparent;
  color: var(--accent);
  border: 1px solid var(--accent);
  border-radius: var(--r-chip);
  padding: 4px 12px;
  font-size: 12px;
}
.terminal-open:hover:not(:disabled),
.rebuild-btn:hover {
  background: var(--accent);
  color: var(--bg);
}
.terminal-open:disabled {
  color: var(--ink-3);
  border-color: var(--line);
  cursor: default;
  opacity: 0.65;
}
.cancel {
  background: transparent;
  color: var(--fail);
  border: 1px solid var(--fail);
  border-radius: var(--r-chip);
  padding: 4px 12px;
  font-size: 12px;
}
.cancel:hover {
  background: var(--fail);
  color: var(--bg);
}
.cancelling {
  color: var(--run);
  font-size: 12px;
}

/* Prominent job name (the human title) with the short id as secondary; falls
   back to the full id as the name when the job has no title. */
.job-header {
  display: flex;
  align-items: baseline;
  gap: 12px;
  margin: 0 0 12px;
  min-width: 0;
}
.job-name {
  font-size: 18px;
  font-weight: 600;
  color: var(--ink);
  margin: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  min-width: 0;
}
.job-title-editor {
  display: flex;
  align-items: center;
  gap: 6px;
  min-width: 0;
  flex: 1;
}
.job-title-input {
  min-width: 0;
  width: min(560px, 100%);
  color: var(--ink);
  background: var(--surface);
  border: 1px solid var(--accent);
  border-radius: var(--r-chip);
  padding: 6px 8px;
  font: inherit;
}
.title-action {
  color: var(--accent);
  background: transparent;
  border: 1px solid var(--line);
  border-radius: var(--r-chip);
  padding: 4px 7px;
  cursor: pointer;
  flex: none;
}
.title-action:hover:not(:disabled) { border-color: var(--accent); }
.title-action:disabled { opacity: .55; cursor: wait; }
@media (max-width: 760px) {
  .job-header { align-items: flex-start; flex-wrap: wrap; }
  .job-name,
  .job-name--id {
    white-space: normal;
    overflow-wrap: anywhere;
    overflow: visible;
    text-overflow: clip;
    flex: 1 1 100%;
  }
  .job-title-editor { flex-wrap: wrap; }
  .job-title-input { flex: 1 1 100%; width: 100%; }
}
.job-name--id {
  font-size: 15px;
  color: var(--accent);
}
.job-subid {
  font-size: 12px;
  color: var(--accent);
  flex: none;
}

.meta {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 6px 24px;
  background: var(--surface);
  border: 1px solid var(--line);
  border-radius: var(--r-chip);
  padding: 12px 16px;
  margin-bottom: 14px;
}
.meta-item {
  display: flex;
  gap: 12px;
  font-size: 12px;
  min-width: 0;
}
/* 标签列按最长键自适应（issue gofer-shue）：曾经定长 78px + 不可断词，require_review /
   reviewed_by / wt_branch 这类长键会直接顶到值上（显示成「REQUIRE_REV需要人验收」）。
   现在：至少 78px（常见短键仍对齐）、随内容长到行的 46%、超过就断词换行；值列占余下
   宽度并照旧省略号截断，两者不再重叠。 */
.meta-k {
  color: var(--ink-3);
  text-transform: uppercase;
  letter-spacing: 0.06em;
  flex: 0 1 auto;
  min-width: 78px;
  max-width: 46%;
  overflow-wrap: anywhere;
  word-break: break-word;
}
.meta-item--merge {
  align-items: center;
}
.wt-deliver-mode {
  font-size: 11px;
  margin-left: 6px;
}
.wt-blocked {
  color: var(--ink-3);
  font-size: 11px;
  opacity: 0.8;
}
.wt-merge-btn {
  flex: none;
  background: transparent;
  color: var(--accent);
  border: 1px solid var(--accent);
  border-radius: var(--r-chip);
  padding: 2px 8px;
  font-size: 12px;
}
.wt-merge-btn:disabled {
  color: var(--ink-3);
  border-color: var(--line);
  cursor: default;
  opacity: 0.7;
}
.meta-v {
  color: var(--ink);
  flex: 1 1 auto;
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.meta-dirs {
  list-style: none;
  margin: 0;
  padding: 0;
}
.session-input {
  min-width: 180px;
  flex: 1;
  color: var(--ink);
  background: transparent;
  border: 1px solid var(--ink-3);
  border-radius: 4px;
  padding: 6px 8px;
}
.session-composer-card {
  margin: 0 0 14px;
  padding: 10px 12px;
  background: var(--surface);
  border: 1px solid var(--line);
  border-radius: var(--r-chip);
}
.session-composer-head,
.session-composer-row {
  display: flex;
  align-items: center;
  gap: 8px;
}
.session-composer-head {
  justify-content: space-between;
  margin-bottom: 8px;
}
.session-composer-head .outcomes-title {
  margin: 0;
}
.session-composer-state,
.session-composer-help {
  color: var(--ink-3);
  font-size: 11px;
}
.session-input-multiline {
  min-height: 72px;
  resize: vertical;
  background: var(--sunken);
}
.session-composer-row .title-action {
  align-self: stretch;
}
.session-composer-help {
  margin: 8px 0 0;
}
.job-messages {
  margin: 0 0 14px;
  padding: 10px 12px;
  background: var(--surface);
  border: 1px solid var(--line);
  border-radius: var(--r-chip);
}
.job-messages .outcomes-title {
  margin: 0 0 8px;
}
@media (max-width: 760px) {
  .session-composer-row {
    align-items: stretch;
    flex-direction: column;
  }
  .session-composer-row .title-action {
    align-self: flex-end;
  }
}
.meta-link {
  color: var(--accent);
}
.meta-link:hover {
  text-decoration: underline;
}
.duration-value {
  display: inline-flex;
  align-items: baseline;
  gap: 0.5em;
}
.duration-timeout {
  color: var(--ink-3);
}
/* 请求时限被上限截短：与生效值同行写出请求值与封顶的配置键（gofer-ea2i）。 */
.duration-clamp {
  color: var(--time);
}
.meta-v.id {
  color: var(--accent);
}
/* 远端执行（peer-http / worker）：runner / worker_id 用 phosphor 凸显「在哪执行」。 */
.meta-v.remote {
  color: var(--accent);
}
.meta-v.bad {
  color: var(--fail);
}
@media (max-width: 760px) {
  .meta {
    grid-template-columns: minmax(0, 1fr);
  }
  .meta-v {
    white-space: normal;
    overflow: visible;
    text-overflow: clip;
    overflow-wrap: anywhere;
  }
  .duration-value {
    flex-wrap: wrap;
  }
}
.resume-btn,
.chain-toggle {
  flex: none;
  background: transparent;
  color: var(--accent);
  border: 1px solid var(--accent);
  border-radius: var(--r-chip);
  padding: 2px 9px;
  font-size: 11px;
}
.resume-btn:hover,
.chain-toggle:hover {
  background: var(--accent);
  color: var(--bg);
}
/* 验收面板（REV-01）自带样式；这里只留 resume 系列输入框给 resume 表单复用。 */
.resume-form {
  grid-column: 1 / -1;
  display: flex;
  flex-direction: column;
  gap: 8px;
  padding-left: 90px;
}
.resume-modes {
  display: flex;
  flex-direction: column;
  gap: 4px;
}
.resume-mode {
  display: flex;
  flex-wrap: wrap;
  align-items: baseline;
  gap: 4px 8px;
  font-size: 12px;
  color: var(--ink);
}
.resume-mode--off {
  color: var(--ink-3);
  opacity: 0.7;
}
.resume-mode-note {
  flex-basis: 100%;
  padding-left: 22px;
  font-size: 11px;
  color: var(--ink-3);
}
.resume-input {
  min-height: 70px;
  resize: vertical;
  background: var(--sunken);
  color: var(--ink);
  border: 1px solid var(--line);
  border-radius: var(--r-chip);
  padding: 8px 10px;
  font-size: 12px;
  line-height: 1.45;
  outline: none;
}
.resume-input:focus {
  border-color: var(--accent);
}
.resume-input::placeholder {
  color: var(--ink-3);
}
.resume-actions {
  display: flex;
  align-items: center;
  gap: 10px;
}
.resume-go {
  background: var(--accent);
  color: var(--bg);
  border: 1px solid var(--accent);
  border-radius: var(--r-chip);
  padding: 4px 12px;
  font-size: 12px;
  font-weight: 600;
}
.resume-go:hover:not(:disabled) {
  opacity: 0.9;
}
.resume-go:disabled {
  background: transparent;
  color: var(--ink-3);
  border-color: var(--line);
  cursor: default;
  opacity: 0.65;
}
.resume-err {
  color: var(--fail);
  font-size: 11px;
}
.chain-list {
  grid-column: 1 / -1;
  display: flex;
  flex-direction: column;
  gap: 6px;
  margin: 0;
  padding: 0 0 0 90px;
  list-style: none;
}
.chain-item {
  display: flex;
  align-items: center;
  gap: 10px;
  min-width: 0;
  font-size: 12px;
}
.chain-link,
.chain-self {
  flex: 1 1 auto;
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.chain-link {
  color: var(--accent);
}
.chain-self {
  color: var(--ink-3);
  opacity: 0.75;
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
.stream-err {
  color: var(--run);
  font-size: 12px;
  margin: 0 0 12px;
}
.reconnect {
  margin-left: 10px;
  background: var(--run);
  color: var(--bg);
  border: none;
  border-radius: var(--r-chip);
  padding: 3px 10px;
  font-size: 11px;
  font-weight: 600;
}
.rendered-command {
  margin: 0 0 14px;
}
.messenger-meta {
  margin: 0 0 14px;
}
.messenger-channel {
  color: var(--accent);
  font-size: 11px;
}
.messenger-fields {
  display: grid;
  grid-template-columns: 84px minmax(0, 1fr);
  gap: 8px 12px;
  margin: 0;
  font-size: 12px;
}
.messenger-fields dt {
  color: var(--ink-3);
}
.messenger-fields dd {
  min-width: 0;
  margin: 0;
  color: var(--ink);
}
.messenger-fields pre {
  max-height: 180px;
  margin: 0;
  overflow: auto;
  white-space: pre-wrap;
  overflow-wrap: anywhere;
  font: inherit;
}

.interactions {
  margin: 0 0 14px;
}
.interactions-title {
  display: flex;
  align-items: center;
  gap: 8px;
  font-size: 12px;
  letter-spacing: 0.06em;
  color: var(--accent);
  text-transform: uppercase;
  margin: 0 0 10px;
}
.interactions-title .warn {
  color: var(--accent);
}
.interactions-title .count {
  background: var(--accent);
  color: var(--bg);
  border-radius: var(--r-chip);
  padding: 0 6px;
  font-size: 11px;
  font-weight: 600;
}
.icard-wrap {
  margin-bottom: 4px;
}
.icard-err {
  color: var(--fail);
  font-size: 11px;
  margin: -4px 0 10px;
}
.answered-fold {
  margin-top: 6px;
}
.answered-fold > summary {
  cursor: pointer;
  color: var(--ink-3);
  font-size: 11px;
  letter-spacing: 0.06em;
  padding: 4px 0;
  list-style: revert;
}
.answered-fold > summary:hover {
  color: var(--accent);
}

/* 事件时间线面板（E13）：每事件一行，等宽、紧凑，仿 interactions 风格。 */
.timeline {
  margin: 0 0 14px;
}
.timeline-title {
  font-size: 12px;
  letter-spacing: 0.06em;
  color: var(--accent);
  text-transform: uppercase;
  margin: 0 0 10px;
}
.timeline-list {
  margin: 0;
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
/* 关键转换点用 phosphor 凸显图标。 */
.ev-job-running .ev-icon,
.ev-job-terminal .ev-icon {
  color: var(--accent);
}
.ev-job-cancelled .ev-icon {
  color: var(--fail);
}

/* webhook 投递面板（E14）：状态徽标 + 目标 + 错误/下次重试。 */
.deliveries {
  margin: 0 0 14px;
}
.deliveries-title {
  font-size: 12px;
  letter-spacing: 0.06em;
  color: var(--accent);
  text-transform: uppercase;
  margin: 0 0 10px;
}
.deliveries-list {
  margin: 0;
  padding: 0;
  list-style: none;
  background: var(--surface);
  border: 1px solid var(--line);
  border-radius: var(--r-chip);
}
.delivery-row {
  display: flex;
  align-items: baseline;
  gap: 10px;
  padding: 5px 12px;
  font-size: 12px;
  border-bottom: 1px solid var(--line);
}
.delivery-row:last-child {
  border-bottom: none;
}
.dl-badge {
  flex: 0 0 auto;
  font-size: 11px;
  padding: 1px 6px;
  border-radius: 3px;
  border: 1px solid var(--ink-3);
  color: var(--ink-3);
}
.dl-badge.dl-delivered {
  color: var(--done);
  border-color: var(--done);
}
.dl-badge.dl-failed {
  color: var(--fail);
  border-color: var(--fail);
}
.dl-badge.dl-pending {
  color: var(--run);
  border-color: var(--run);
}
.dl-target {
  flex: 1 1 auto;
  min-width: 0;
  color: var(--ink);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.dl-error {
  flex: 0 1 auto;
  min-width: 0;
  color: var(--fail);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.dl-time {
  flex: 0 0 auto;
  color: var(--ink-3);
  font-size: 11px;
}

/* pty_sessions 元数据：只读列表，与 timeline / deliveries 保持相同密度。 */
.pty-sessions {
  margin: 0 0 14px;
}
.pty-sessions-title {
  font-size: 12px;
  letter-spacing: 0.06em;
  color: var(--accent);
  text-transform: uppercase;
  margin: 0 0 10px;
}
.pty-sessions-list {
  margin: 0;
  padding: 0;
  list-style: none;
  background: var(--surface);
  border: 1px solid var(--line);
  border-radius: var(--r-chip);
}
.pty-session-row {
  display: flex;
  align-items: baseline;
  gap: 10px;
  padding: 6px 12px;
  font-size: 12px;
  border-bottom: 1px solid var(--line);
}
.pty-session-row:last-child {
  border-bottom: none;
}
.pty-size {
  flex: 0 0 auto;
  color: var(--accent);
}
.pty-bytes {
  flex: 1 1 auto;
  min-width: 0;
  color: var(--ink);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.pty-duration,
.pty-state {
  flex: 0 0 auto;
  color: var(--ink-3);
}
.pty-encrypted {
  flex: 0 0 auto;
  color: var(--run);
  border: 1px solid var(--run);
  border-radius: 3px;
  padding: 1px 6px;
  font-size: 11px;
}
.pty-download {
  flex: 0 0 auto;
  background: transparent;
  color: var(--ink-3);
  border: 1px solid var(--line);
  border-radius: var(--r-chip);
  padding: 2px 10px;
  font-size: 11px;
}
.pty-download:hover:not(:disabled) {
  color: var(--accent);
  border-color: var(--accent);
}
.pty-download:disabled {
  cursor: default;
  opacity: 0.5;
}

/* 产出与审计面板：渲染命令 + 结构化结果。 */
.outcomes {
  margin: 0 0 14px;
}
.outcomes-title {
  font-size: 12px;
  letter-spacing: 0.06em;
  color: var(--accent);
  text-transform: uppercase;
  margin: 0 0 10px;
}
/* 执行来源徽标（P4）：远端 worker/peer 执行时标注。 */
.source-badge {
  display: inline-block;
  margin-left: 8px;
  padding: 1px 7px;
  font-size: 10px;
  letter-spacing: 0.04em;
  text-transform: none;
  border: 1px solid var(--line);
  border-radius: var(--r-chip);
  color: var(--ink-3);
}
.source-badge.source-worker {
  color: var(--accent);
  border-color: var(--accent);
}
.source-badge.source-peer {
  color: var(--ink-3);
  border-color: var(--ink-3);
}
.artifact-remote {
  color: var(--ink-3);
  font-size: 11px;
  opacity: 0.75;
}
.outcome-block {
  background: var(--surface);
  border: 1px solid var(--line);
  border-radius: var(--r-chip);
  padding: 10px 12px;
  margin-bottom: 10px;
}
.outcome-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  margin-bottom: 8px;
}
.outcome-k {
  color: var(--ink-3);
  text-transform: uppercase;
  letter-spacing: 0.06em;
  font-size: 11px;
}
.copy-btn {
  background: transparent;
  color: var(--ink-3);
  border: 1px solid var(--line);
  border-radius: var(--r-chip);
  padding: 2px 10px;
  font-size: 11px;
}
.copy-btn:hover {
  color: var(--accent);
  border-color: var(--accent);
}
.outcome-actions {
  display: inline-flex;
  flex-wrap: wrap;
  justify-content: flex-end;
  gap: 6px;
}
.outcome-pre {
  margin: 0;
  font-size: 12px;
  line-height: 1.5;
  color: var(--ink);
  white-space: pre-wrap;
  word-break: break-word;
  overflow-x: auto;
}
/* markdown 形态的渲染命令：HTML 不能 pre-wrap，否则标签间的换行变成空行 */
.outcome-pre.outcome-md {
  white-space: normal;
}
.outcome-pre--cmd {
  max-height: 360px;
  overflow: auto;
}
.outcome-pre .cmd-bin {
  color: var(--accent);
  font-weight: 600;
}
/* 验证步骤（SUP-01 P2）：块边框随结论变色，右上角状态文字同色——一眼看出"验收过没过"。 */
.outcome-block.verify--ok {
  border-color: var(--done);
}
.outcome-block.verify--bad {
  border-color: var(--fail);
}
.verify-status {
  font-size: 12px;
}
.verify-status.verify--ok {
  color: var(--done);
}
.verify-status.verify--bad {
  color: var(--fail);
}
.verify-status.verify--skip {
  color: var(--ink-3);
  opacity: 0.85;
}
/* 预算耗尽收尾徽标（gofer-hnqf）：agent 自己收尾、汇报仍在但任务可能没做完——用 --run 的琥珀色，
   区别于被杀的失败（--fail）。 */
.budget-done-badge {
  font-size: 12px;
  color: var(--run);
  border: 1px solid var(--run);
  border-radius: var(--r-chip);
  padding: 0 6px;
}
.verify-cmd {
  max-height: 160px;
  overflow: auto;
  color: var(--accent);
}
.outcome-md {
  white-space: normal;
}
.outcome-md :deep(h1),
.outcome-md :deep(h2),
.outcome-md :deep(h3),
.outcome-md :deep(h4) {
  color: var(--ink);
  line-height: 1.3;
  margin: 1em 0 0.5em;
}
.outcome-md :deep(p),
.outcome-md :deep(ul),
.outcome-md :deep(ol) {
  margin: 0.5em 0;
}
.outcome-md :deep(a) {
  color: var(--accent);
}
/* inline code：加发丝边框 + 暖色前景，确保在 --panel 容器上（两种主题）都清晰可辨。 */
.outcome-md :deep(code) {
  background: var(--sunken);
  border: 1px solid var(--line);
  border-radius: 3px;
  color: var(--run);
  font-family: var(--font-mono, monospace);
  font-size: 0.92em;
  padding: 0 5px;
}
.outcome-md :deep(pre) {
  background: var(--sunken);
  border: 1px solid var(--line);
  border-radius: var(--r-chip);
  overflow: auto;
  padding: 10px 12px;
}
.outcome-md :deep(pre code) {
  background: none;
  border: 0;
  color: inherit;
  padding: 0;
}
.outcome-pre.result-json {
  max-height: 360px;
  overflow: auto;
  white-space: pre;
}
/* diff --stat 摘要：等宽、可滚，与 result-json 同款。 */
.outcome-pre.diff-stat {
  max-height: 360px;
  overflow: auto;
  white-space: pre;
}
/* diff 语义提示：澄清「未提交改动」，避免误读为「全部改动」。 */
.diff-note {
  margin: 0 0 6px;
  font-size: 11px;
  color: var(--ink-3);
}
.env-fold {
  margin-top: 8px;
}
.env-fold > summary {
  cursor: pointer;
  color: var(--ink-3);
  font-size: 11px;
  letter-spacing: 0.06em;
  padding: 4px 0;
  list-style: revert;
}
.env-fold > summary:hover {
  color: var(--accent);
}
.env-list {
  margin: 6px 0 0;
  padding-left: 18px;
  font-size: 12px;
  color: var(--ink);
}
.env-list li {
  padding: 1px 0;
}

/* 产物清单：name 占满 + size + 下载按钮一行。 */
.artifact-list {
  margin: 0;
  padding: 0;
  list-style: none;
}
.artifact-row {
  display: flex;
  align-items: center;
  gap: 10px;
  padding: 4px 0;
  border-bottom: 1px solid var(--line);
}
.artifact-row:last-child {
  border-bottom: none;
}
.artifact-name {
  flex: 1 1 auto;
  min-width: 0;
  color: var(--ink);
  font-size: 12px;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.artifact-size {
  flex: 0 0 auto;
  color: var(--ink-3);
  font-size: 11px;
}
.artifact-dl {
  flex: 0 0 auto;
  background: transparent;
  color: var(--ink-3);
  border: 1px solid var(--line);
  border-radius: var(--r-chip);
  padding: 2px 10px;
  font-size: 11px;
}
.artifact-dl:hover:not(:disabled) {
  color: var(--accent);
  border-color: var(--accent);
}
.artifact-dl:disabled {
  opacity: 0.5;
  cursor: default;
}
.artifact-err {
  color: var(--fail);
  font-size: 11px;
  margin: 6px 0 0;
}
.acceptance-pre {
  margin: 4px 0 0;
  white-space: pre-wrap;
  word-break: break-word;
  font-size: 12px;
}
.waiting-dir-help {
  margin: 4px 0 10px;
  padding: 8px 10px;
  border: 1px solid var(--line);
  border-radius: var(--r-chip);
  color: var(--ink-3);
  background: var(--surface);
}
.waiting-dir-help code {
  color: var(--accent);
  background: var(--sunken);
  padding: 1px 4px;
  border-radius: var(--r-chip);
}

/* 文件传输（XFER-01 X2）：一块里三段（上传/收集/跳过），段间留白，段内复用产物行样式。 */
.xfer-part + .xfer-part {
  margin-top: 10px;
}
/* 收集行的文件名是个按钮（点击预览）：去掉按钮外观，保留 artifact-name 的排版。 */
.xfer-name-btn {
  flex: 1 1 auto;
  min-width: 0;
  padding: 0;
  background: transparent;
  border: none;
  text-align: left;
  font: inherit;
  color: var(--ink);
  cursor: pointer;
}
.xfer-name-btn:hover:not(:disabled) {
  color: var(--accent);
  text-decoration: underline;
}
.xfer-name-btn:disabled {
  cursor: default;
  opacity: 0.6;
}
/* 状态芯片：上传成功/失败一眼可辨（失败时紧随其后的 .xfer-note 给原因）。 */
.xfer-chip {
  flex: 0 0 auto;
  border: 1px solid var(--line);
  border-radius: var(--r-chip);
  padding: 1px 7px;
  font-size: 11px;
  color: var(--ink-3);
}
.xfer-chip--ok {
  color: var(--done);
  border-color: var(--done);
}
.xfer-chip--bad {
  color: var(--fail);
  border-color: var(--fail);
}
/* 失败原因 / 跳过原因：行内一等公民但可截断，悬停看全文。 */
.xfer-note {
  flex: 1 1 auto;
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  color: var(--fail);
  font-size: 11px;
}

/* 产物预览弹层（E19a）：居中模态，遮罩点击关闭；内容交给 FilePreview。 */
.preview-overlay {
  position: fixed;
  inset: 0;
  z-index: 50;
  display: flex;
  align-items: center;
  justify-content: center;
  background: rgba(0, 0, 0, 0.6);
  padding: 24px;
}
.preview-modal {
  display: flex;
  flex-direction: column;
  width: min(960px, 100%);
  max-height: 86vh;
  background: var(--surface);
  border: 1px solid var(--line);
  border-radius: var(--r-chip);
  overflow: hidden;
}
.preview-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding: 10px 14px;
  border-bottom: 1px solid var(--line);
  flex: none;
}
.preview-name {
  flex: 1 1 auto;
  min-width: 0;
  color: var(--ink);
  font-size: 12px;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.preview-actions {
  flex: none;
  display: flex;
  gap: 8px;
}
.preview-body {
  flex: 1 1 auto;
  min-height: 0;
  overflow: auto;
  padding: 14px 16px;
}

/* 完整 diff 右侧抽屉：遮罩右侧滑入面板，占足高度，内容纵向滚动。 */
.drawer-overlay {
  position: fixed;
  inset: 0;
  z-index: 50;
  display: flex;
  justify-content: flex-end;
  background: rgba(0, 0, 0, 0.6);
}
.drawer-panel {
  display: flex;
  flex-direction: column;
  width: min(880px, 92vw);
  height: 100%;
  background: var(--surface);
  border-left: 1px solid var(--line);
  overflow: hidden;
}
.drawer-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding: 10px 14px;
  border-bottom: 1px solid var(--line);
  flex: none;
}
.drawer-title {
  flex: 1 1 auto;
  min-width: 0;
  color: var(--ink);
  font-size: 12px;
  letter-spacing: 0.04em;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.drawer-body {
  flex: 1 1 auto;
  min-height: 0;
  overflow: auto;
  padding: 12px 14px;
}
.drawer-diff {
  margin: 0;
  font-size: 12px;
  line-height: 1.5;
  color: var(--ink);
  white-space: pre;
}
.terminal-drawer {
  width: min(1040px, 96vw);
}
.terminal-drawer-head {
  align-items: center;
}
.term-mode-toggle {
  display: inline-flex;
  flex: none;
  border: 1px solid var(--line);
  border-radius: var(--r-chip);
  overflow: hidden;
}
.term-mode-toggle button {
  background: transparent;
  color: var(--ink-3);
  border: 0;
  border-right: 1px solid var(--line);
  padding: 3px 10px;
  font-size: 11px;
}
.term-mode-toggle button:last-child {
  border-right: 0;
}
.term-mode-toggle button.active {
  background: var(--accent);
  color: var(--bg);
}
.terminal-drawer-body {
  display: flex;
  flex-direction: column;
  gap: 8px;
  padding: 12px;
}
.terminal-drawer-body :deep(.attach-terminal) {
  flex: 1 1 auto;
  min-height: 0;
}
.term-exit,
.term-error {
  flex: none;
  margin: 0;
  font-size: 12px;
}
.term-exit {
  color: var(--ink-3);
}
.term-error {
  color: var(--fail);
}
@media (prefers-reduced-motion: no-preference) {
  .drawer-panel {
    animation: drawer-slide-in 0.18s ease-out;
  }
}
@keyframes drawer-slide-in {
  from {
    transform: translateX(100%);
  }
  to {
    transform: translateX(0);
  }
}
/* 唤醒（JOB-09）：列表一行一条，形态/目标/等什么/指令/次数 + 开关。 */
.wakeups {
  margin: 0 0 14px;
}
.wakeups-title {
  display: flex;
  align-items: center;
  gap: 8px;
  margin: 0 0 6px;
  font-size: 13px;
}
.wakeups-sum {
  color: #8a94a6;
  font-weight: 400;
}
.wakeups-add {
  margin-left: auto;
  padding: 2px 8px;
  border: 1px solid #3a4354;
  border-radius: 4px;
  background: transparent;
  color: inherit;
  cursor: pointer;
}
.wakeups-list {
  margin: 0;
  padding: 0;
  list-style: none;
}
.wakeup-row {
  display: flex;
  align-items: center;
  gap: 10px;
  padding: 3px 0;
  border-bottom: 1px solid #222833;
}
.wakeup-row--off {
  opacity: 0.55;
}
.wakeup-kind {
  min-width: 48px;
  color: #8a94a6;
}
.wakeup-target {
  min-width: 110px;
}
.wakeup-trigger {
  min-width: 170px;
}
.wakeup-instruction {
  flex: 1;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  color: #8a94a6;
}
.wakeup-count {
  color: #8a94a6;
}
.wakeup-cont {
  color: #6ea8fe;
}
.wakeup-btn {
  padding: 1px 8px;
  border: 1px solid #3a4354;
  border-radius: 4px;
  background: transparent;
  color: inherit;
  cursor: pointer;
}
.wakeup-btn:disabled {
  opacity: 0.5;
  cursor: default;
}
.wakeup-btn--primary {
  border-color: #6ea8fe;
}
.wakeup-form {
  display: flex;
  flex-wrap: wrap;
  align-items: flex-end;
  gap: 8px;
  margin-top: 8px;
}
.wakeup-field {
  display: flex;
  flex-direction: column;
  gap: 2px;
  color: #8a94a6;
}
.wakeup-field--wide {
  flex: 1;
  min-width: 240px;
}
.wakeup-field input,
.wakeup-field select {
  padding: 2px 6px;
  border: 1px solid #3a4354;
  border-radius: 4px;
  background: #171b22;
  color: inherit;
}
.wakeup-history {
  margin-top: 8px;
}
.comments {
  margin: 0 0 14px;
}
.comments-title {
  font-size: 12px;
  letter-spacing: 0.06em;
  color: var(--accent);
  text-transform: uppercase;
  margin: 0 0 10px;
}
</style>
