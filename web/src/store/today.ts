// N3「今天」的共享状态：/today 页与全局「待我决策」浮层用同一份队列、同一个撤销窗口。
//
// 数据源 GET /v1/today；订阅推送主题 pending / jobs / work / sessions / plans，任何一个有
// 变化都防抖 1s 后重拉一次；断线超过 15s 由 createLiveTopic 回落 30s 兜底轮询。
import { computed, ref } from 'vue'
import type { Router } from 'vue-router'
import { withKeepalive } from '../api/client'
import { isStaleCard } from '../api/stage'
import { t } from '../i18n'
import { getToday, listTodayHandled, recordTodayAction, type TodayAction, type TodayCard, type TodayResponse } from '../api/today'
import { snoozeTodayCard, unsnoozeTodayCard } from '../api/today'
import { snoozeDoneLabel, type SnoozeOption } from '../utils/todaySnooze'
import { createLiveTopic, type LiveTopicHandle } from '../utils/useLiveTopic'
import {
  INCLUDE_EXEC_KEY,
  LAST_OPEN_KEY,
  TODAY_SEEN_SEC,
  UNDO_MS,
  adviceAction,
  createChordDetector,
  doneLabel,
  isTypingTarget,
  runCardAction,
  sendImmediately,
  settleHidden,
  waitingCards,
} from '../utils/today'
import { createUndoQueue } from '../utils/undoQueue'
import { isNextCardKey, nextQueueIndex } from '../utils/todayQueueJump'

export const TODAY_TOPICS = ['pending', 'jobs', 'work', 'sessions', 'plans'] as const
export const REFRESH_DEBOUNCE_MS = 1000

function readFlag(key: string): boolean {
  try {
    return globalThis.localStorage?.getItem(key) === '1'
  } catch {
    return false
  }
}

function writeValue(key: string, value: string): void {
  try {
    globalThis.localStorage?.setItem(key, value)
  } catch {
    // 隐私模式等：不记也能用
  }
}

export const todayData = ref<TodayResponse | null>(null)
export const todayError = ref('')
export const includeExec = ref(readFlag(INCLUDE_EXEC_KEY))
// 「自上次打开」水位：一次首页访问开始时读 localStorage 里上一次访问的开始时间；
// 访问结束（离开 / 切走）且看过足够久才写入本次的开始时间，见 beginTodayVisit / endTodayVisit。
export const todaySince = ref(0)
// 已操作（等撤销窗口、写请求在途或刚提交还没重拉）的卡。
export const hiddenKeys = ref<Set<string>>(new Set())
// 写操作已成功的卡 → 成功时已发起的刷新次数；之后发起的刷新若仍返回这张卡就重新显示（settleHidden）。
const committedKeys = new Map<string, number>()
let refreshSeq = 0
export const overlayOpen = ref(false)
export const handledOpen = ref(false)
export const snoozedOpen = ref(false)
export const actionError = ref('')

// staleCardMessage 格式化 409 stale_card 的提示：answered_by 为 hook:<name> 时说明由哪个
// 决策 hook 先行处理，其余非空 answered_by 也给出归因，否则沿用通用的「状态已变」。
export function staleCardMessage(e: unknown): string {
  const raw = (e as { errParams?: { answered_by?: unknown } } | null)?.errParams?.answered_by
  const by = typeof raw === 'string' ? raw.trim() : ''
  if (by.startsWith('hook:')) {
    const hook = by.slice(5).trim()
    if (hook !== '') return t('today.card.staleByHook', { hook })
  }
  if (by !== '') return t('today.card.staleBy', { by })
  return t('today.card.stale')
}
export const handledTodayCount = ref(0)

const actionDoneListeners = new Set<() => void>()

export function onTodayActionDone(fn: () => void): () => void {
  actionDoneListeners.add(fn)
  return () => actionDoneListeners.delete(fn)
}

function notifyActionDone(): void {
  actionDoneListeners.forEach((fn) => fn())
}

export const undoQueue = createUndoQueue(UNDO_MS)

export const visibleCards = computed<TodayCard[]>(() =>
  waitingCards(todayData.value).filter((c) => !hiddenKeys.value.has(c.key)),
)
export const decisionCount = computed(() => visibleCards.value.length)

// 「今天队列的下一项」光标（Ctrl/⌘+J，issue gofer-okz3 ①）：-1 = 还没跳过。
// 队列里动态进出卡片，所以只记下标，越界由 nextQueueIndex 按模收敛；页面按 key 高亮。
export const queueCursor = ref(-1)
// 当前高亮的卡片 key（空串 = 没有高亮）；卡片被处理掉后自动失效。
export const highlightedCardKey = computed(() => visibleCards.value[queueCursor.value]?.key ?? '')

// jumpToNextCard：全局快捷键的动作，光标循环前进一格并返回该卡（队列为空返回 null）。
export function jumpToNextCard(): TodayCard | null {
  const cards = visibleCards.value
  const next = nextQueueIndex(queueCursor.value, cards.length)
  queueCursor.value = next
  return cards[next] ?? null
}

export function setIncludeExec(on: boolean): void {
  includeExec.value = on
  writeValue(INCLUDE_EXEC_KEY, on ? '1' : '0')
  scheduleRefresh(0)
}

let visitStart = 0

// beginTodayVisit：首页变为可见（挂载 / 切回标签页）时调用——水位取上一次访问的开始时间
// （没有则 0 = 当天 0 点），并记下本次访问的开始时间。已在访问中则不变。
export function beginTodayVisit(nowSec = Math.floor(Date.now() / 1000)): number {
  if (visitStart > 0) return todaySince.value
  let prev = 0
  try {
    prev = Number(globalThis.localStorage?.getItem(LAST_OPEN_KEY) ?? 0) || 0
  } catch {
    prev = 0
  }
  todaySince.value = prev
  visitStart = nowSec
  return prev
}

// endTodayVisit：离开首页 / 页面隐藏 / 卸载时调用。可见满 TODAY_SEEN_SEC 才算看过，
// 这时才把水位推进到本次访问的开始时间；路过一下不改水位，下次仍从上一次访问算起。
export function endTodayVisit(nowSec = Math.floor(Date.now() / 1000)): void {
  if (visitStart > 0 && nowSec - visitStart >= TODAY_SEEN_SEC) writeValue(LAST_OPEN_KEY, String(visitStart))
  visitStart = 0
}

let recheckTimer: ReturnType<typeof setTimeout> | null = null

function scheduleRecheck(at: number | undefined): void {
  if (recheckTimer) clearTimeout(recheckTimer)
  recheckTimer = null
  if (!at || at <= 0) return
  const delay = Math.max(0, at * 1000 - Date.now())
  recheckTimer = setTimeout(() => {
    recheckTimer = null
    void refreshToday()
  }, delay)
}

export async function refreshToday(): Promise<void> {
  const seq = ++refreshSeq
  try {
    const data = await getToday({ since: todaySince.value, includeExec: includeExec.value })
    const keys = new Set(waitingCards(data).map((c) => c.key))
    hiddenKeys.value = settleHidden(hiddenKeys.value, committedKeys, keys, undoQueue.current.value?.key, seq)
    todayData.value = data
    scheduleRecheck(data.recheck_at)
    todayError.value = ''
  } catch (e) {
    todayError.value = e instanceof Error ? e.message : String(e)
  }
}

let refreshTimer: ReturnType<typeof setTimeout> | null = null

export function scheduleRefresh(delayMs = REFRESH_DEBOUNCE_MS): void {
  if (refreshTimer) clearTimeout(refreshTimer)
  refreshTimer = setTimeout(() => {
    refreshTimer = null
    void refreshToday()
  }, delayMs)
}

let handles: LiveTopicHandle[] = []

// 进入导航壳时启动（App 里与 workNeedsMe 同一处），重复调用无副作用。
export function startToday(): void {
  if (handles.length > 0) return
  handles = TODAY_TOPICS.map((topic, i) =>
    createLiveTopic(topic, {
      fetch: () => scheduleRefresh(),
      onSnap: () => scheduleRefresh(),
      initial: i === 0,
      debounceMs: REFRESH_DEBOUNCE_MS,
    }),
  )
  handles.forEach((h) => h.start())
}

export function stopToday(): void {
  handles.forEach((h) => h.stop())
  handles = []
  if (recheckTimer) clearTimeout(recheckTimer)
  recheckTimer = null
  undoQueue.flush(true)
}

function hide(key: string): void {
  committedKeys.delete(key)
  hiddenKeys.value = new Set(hiddenKeys.value).add(key)
}

function unhide(key: string): void {
  committedKeys.delete(key)
  const next = new Set(hiddenKeys.value)
  next.delete(key)
  hiddenKeys.value = next
}

// actOnCard：卡片立刻收起；写操作进撤销窗口（会在 30 秒内超时的立即发送）；写成功后才记
// today.action 审计（页面卸载时两步都带 keepalive，审计在写成功后再发）并重拉——重拉若仍
// 返回这张卡就重新显示。失败则卡片回到队列并提示。
export function actOnCard(card: TodayCard, action: TodayAction, text = '', viaAdvice = false): void {
  actionError.value = ''
  hide(card.key)
  const run = runCardAction(card, action, text)
  const audit = {
    card_key: card.key,
    action_id: action.id === 'answer' ? `answer:${action.value ?? ''}` : action.id,
    // 当时的管家建议（不论是否照做），「已处理」抽屉显示；via_advice = 点的是「按建议」
    advice_action_id: card.advice?.action_id,
    advice_text: card.advice?.text,
    advice_label: adviceAction(card)?.label,
    via_advice: viaAdvice || undefined,
    title: card.title,
    label: action.label,
    kind: card.kind,
  }
  const label = doneLabel(action, viaAdvice)
  const entry = {
    key: card.key,
    label,
    run: (keepalive: boolean) =>
      keepalive
        ? withKeepalive(run).then(() => withKeepalive(() => recordTodayAction(audit)).catch(() => null))
        : run().then(() => recordTodayAction(audit).catch(() => null)),
    onUndo: () => unhide(card.key),
    onDone: () => {
      handledTodayCount.value++
      if (hiddenKeys.value.has(card.key)) committedKeys.set(card.key, refreshSeq)
      scheduleRefresh()
      notifyActionDone()
    },
    onError: (e: unknown) => {
      unhide(card.key)
      // 指纹过期：动作没执行，卡片状态已变——提示并重拉，不当作失败。
      if (isStaleCard(e)) {
        actionError.value = `${card.title}：${staleCardMessage(e)}`
        void refreshToday()
        return
      }
      actionError.value = `${card.title}：${e instanceof Error ? e.message : String(e)}`
    },
  }
  if (sendImmediately(card, Math.floor(Date.now() / 1000))) undoQueue.now(entry)
  else undoQueue.push(entry)
}

// snoozeCard：「稍后」和其他操作走同一个撤销窗口；到点才 POST /v1/today/snooze（服务端
// 顺带记 today.action 审计，这里不再另记）。不计入「今天处理了 N 张」。
export function snoozeCard(card: TodayCard, opt: SnoozeOption): void {
  actionError.value = ''
  hide(card.key)
  const body = { card_key: card.key, until_at: opt.until_at, until_job_id: opt.until_job_id }
  const entry = {
    key: card.key,
    label: snoozeDoneLabel(opt),
    run: (keepalive: boolean) => (keepalive ? withKeepalive(() => snoozeTodayCard(body)) : snoozeTodayCard(body)),
    onUndo: () => unhide(card.key),
    onDone: () => {
      if (hiddenKeys.value.has(card.key)) committedKeys.set(card.key, refreshSeq)
      scheduleRefresh(0)
      notifyActionDone()
    },
    onError: (e: unknown) => {
      unhide(card.key)
      actionError.value = `${card.title}：${e instanceof Error ? e.message : String(e)}`
    },
  }
  if (sendImmediately(card, Math.floor(Date.now() / 1000))) undoQueue.now(entry)
  else undoQueue.push(entry)
}

// unsnoozeCard：「放回队列」，立即生效。
export async function unsnoozeCard(cardKey: string): Promise<void> {
  await unsnoozeTodayCard(cardKey)
  await refreshToday()
  notifyActionDone()
}

export async function loadHandledToday(): Promise<void> {
  try {
    const r = await listTodayHandled(1)
    const d = new Date()
    const midnight = Math.floor(new Date(d.getFullYear(), d.getMonth(), d.getDate()).getTime() / 1000)
    handledTodayCount.value = r.handled.filter((h) => h.at >= midnight && h.action_id !== 'snooze').length
  } catch {
    // 只是一行提示
  }
}

let installed = false

// 全局：页面卸载 / 换路由时立即提交撤销窗口里的操作；z 撤销；g d 打开浮层；Esc 关浮层。
export function installTodayGlobals(router: Router): void {
  if (installed || typeof window === 'undefined') return
  installed = true
  window.addEventListener('pagehide', () => undoQueue.flush(true))
  router.afterEach((to, from) => {
    if (to.path !== from.path) undoQueue.flush(false)
  })
  const chord = createChordDetector()
  window.addEventListener('keydown', (ev) => {
    // Ctrl/⌘+J：跳到「今天」队列里的下一项（循环）。不在 /today 时先把页面带过去，
    // 这样这个键在哪儿都能用、按第二下就继续往下走（issue gofer-okz3 ①）。
    if (isNextCardKey(ev)) {
      const card = jumpToNextCard()
      if (!card) return
      ev.preventDefault()
      if (router.currentRoute.value.path !== '/today') void router.push('/today')
      return
    }
    if (ev.ctrlKey || ev.metaKey || ev.altKey) return
    const typing = isTypingTarget(ev.target)
    if (!typing && ev.key === 'z' && undoQueue.current.value) {
      ev.preventDefault()
      undoQueue.undo()
      return
    }
    if (ev.key === 'Escape' && (overlayOpen.value || handledOpen.value || snoozedOpen.value)) {
      overlayOpen.value = false
      handledOpen.value = false
      snoozedOpen.value = false
      return
    }
    if (chord(ev.key, typing)) {
      ev.preventDefault()
      overlayOpen.value = true
    }
  })
}
