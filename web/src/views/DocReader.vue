<script setup lang="ts">
import { computed, nextTick, onMounted, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { ApiError, getProjectDoc } from '../api/client'
import { createAnnotation, deleteAnnotation, docDiffBetweenRounds, listAnnotations, listReviewRounds, setAnnotationState } from '../api/annotations'
import { sendReviewFeedback } from '../api/stage'
import type { AnnotationKind, DocAnnotation, ProjectDoc, ReviewRound } from '../api/types'
import MarkdownBlock from '../components/MarkdownBlock.vue'
import UnifiedDiff from '../components/UnifiedDiff.vue'
import { t } from '../i18n'
import {
  annotationKindLabel,
  blockAt,
  contextAround,
  locateQuote,
  quoteSummary,
  sortAnnotations,
} from '../utils/annotations'
import { blockTextsOf, clearHighlights, highlightOffsets, rangeOffsets, type BlockText } from '../utils/docDom'
import { docBackAction } from '../utils/docBack'
import { readerDocContext } from '../utils/docPath'

interface Heading { id: string; level: number; text: string }

const route = useRoute()
const router = useRouter()
const doc = ref<ProjectDoc | null>(null)
const loading = ref(false)
const errorStatus = ref(0)
const errorText = ref('')
const copied = ref(false)
const headings = ref<Heading[]>([])
const contentEl = ref<HTMLElement | null>(null)
// 正文块与其纯文本（批注定位用）：正文重渲染后重算
const blockText = ref<BlockText>({ text: '', starts: [], blocks: [] })

const projectKey = computed(() => String(route.params.key ?? ''))
const path = computed(() => String(route.query.path ?? ''))
const base = computed(() => String(route.query.base ?? ''))
const line = computed(() => {
  const value = Number(route.query.line)
  return Number.isInteger(value) && value > 0 ? value : 0
})
const anchor = computed(() => String(route.query.anchor ?? ''))
const worktreeBranch = computed(() => String(route.query.wtb ?? ''))
// 从工作项流程条打开时带 work=<work-item-id>：批注挂到该工作项当前评审轮次，页头多一个
// 「与第 N 轮相比」开关。直接打开的文档没有它，批注只挂文档。
const workItemId = computed(() => String(route.query.work ?? '').trim())
const docDir = computed(() => {
  const value = doc.value?.path ?? ''
  const index = value.lastIndexOf('/')
  return index >= 0 ? value.slice(0, index) : ''
})

function errorMessage(status: number, withWorktree: boolean): string {
  if (status === 409) return t('docReader.error.remote')
  if (status === 403) return t('docReader.error.forbidden')
  if (status === 415) return t('docReader.error.binary')
  if (status === 400) return t('docReader.error.missingPath')
  if (withWorktree) return t('docReader.error.missingWorktree', { branch: worktreeBranch.value })
  return t('docReader.error.missing')
}

async function load(): Promise<void> {
  doc.value = null
  headings.value = []
  errorStatus.value = 0
  errorText.value = ''
  copied.value = false
  annotations.value = []
  pending.value = null
  formOpen.value = false
  feedbackSent.value = false
  feedbackText.value = ''
  feedbackError.value = ''
  if (!projectKey.value || !path.value) {
    errorStatus.value = 400
    errorText.value = errorMessage(400, false)
    return
  }
  loading.value = true
  try {
    doc.value = await getProjectDoc(projectKey.value, path.value, base.value || undefined)
  } catch (error) {
    errorStatus.value = error instanceof ApiError ? error.status : 0
    errorText.value = errorMessage(errorStatus.value, !!worktreeBranch.value)
  } finally {
    loading.value = false
  }
  // 正文在 loading=false 之后才渲染（v-else），所以等下一帧再给标题编号、建目录、按 anchor 滚动。
  if (doc.value) {
    await nextTick()
    decorateHeadings()
    await recomputeBlocks()
    // 批注与轮次各自失败不影响读文档：列表空着 / 开关不出现就是了。
    void loadAnnotations()
    void loadRounds()
  }
}

function decorateHeadings(): void {
  const root = contentEl.value
  if (!root) return
  const result: Heading[] = []
  root.querySelectorAll<HTMLElement>('h1, h2, h3').forEach((heading, index) => {
    const id = `doc-h-${index + 1}`
    heading.id = id
    result.push({ id, level: Number(heading.tagName.slice(1)), text: heading.textContent ?? '' })
  })
  headings.value = result
  if (anchor.value) {
    const wanted = anchor.value.trim().toLocaleLowerCase()
    const match = result.find((item) => item.text.trim().toLocaleLowerCase() === wanted)
    if (match) document.getElementById(match.id)?.scrollIntoView({ block: 'start' })
  }
}

// 目录项只在页内滚动：改 URL 的 hash 会触发路由 fullPath 变化，进而整页重新加载文档。
function scrollToHeading(id: string): void {
  document.getElementById(id)?.scrollIntoView({ block: 'start' })
}

function readerUrl(): string {
  return window.location.href
}

// 返回：站内点进来（计划 / 待办里的 docs/... 链接）时回到来处，否则回项目页。
function goBack(): void {
  const action = docBackAction(window.history.state?.back, workItemId.value)
  if (action.kind === 'back') router.back()
  else void router.push(action.to)
}

async function copyPath(): Promise<void> {
  try {
    await navigator.clipboard.writeText(readerUrl())
    copied.value = true
    window.setTimeout(() => { copied.value = false }, 1500)
  } catch {
    copied.value = false
  }
}

// ---------------- 批注（设计 2026-12-01 第 1 部分） ----------------
// 选中正文里的文字 → 浮层「批注」→ 填类型与内容 → POST 到项目批注接口。选中的是渲染后的
// 文字，所以 quote / prefix / suffix 在渲染纯文本里截，服务端会做宽松匹配（找不到原样时
// 按同一套规范化再找一次）。
const annotations = ref<DocAnnotation[]>([])
const annotationError = ref('')
const submitting = ref(false)
// 当前选区：pending 是尚未提交的那一刻的选区上下文，top / left 是浮层「批注」按钮相对正文
// 容器左上角的位量；formOpen 才展开填写框。
interface PendingSelection { quote: string; prefix: string; suffix: string; start: number; end: number; top: number; left: number }
const pending = ref<PendingSelection | null>(null)
const formOpen = ref(false)
const formKind = ref<AnnotationKind>('comment')
const formBody = ref('')
const formReplacement = ref('')
// 当前被点开的批注（列表里选中）：正文里先清旧底色再重新标亮它。
const activeId = ref('')

const sorted = computed(() => sortAnnotations(annotations.value))
const openCount = computed(() => annotations.value.filter((a) => a.state === 'open').length)

// ---------------- 把本轮的未解决批注发给 agent（计划 2026-12-02 §0 第 3 条） ----------------
// 带 work= 且本文档所在流程本轮有未解决批注时，侧栏出现一个按钮：按「退回」的同一格式与送达
// 顺序（当前会话 → 评审 job → 「等我」卡）发出去，流程步与轮次都不变。本轮已发过就改口成
// 「再发一次」。
const feedbackBusy = ref(false)
const feedbackSent = ref(false)
const feedbackText = ref('')
const feedbackError = ref('')
const canSendFeedback = computed(() => !!workItemId.value && openCount.value > 0)

async function sendFeedback(): Promise<void> {
  if (!canSendFeedback.value || feedbackBusy.value) return
  feedbackBusy.value = true
  feedbackError.value = ''
  try {
    const res = await sendReviewFeedback(workItemId.value)
    feedbackSent.value = true
    feedbackText.value = t(`docReader.feedback.sent.${res.sent_to}`, { target: res.target ?? '' })
  } catch (error) {
    feedbackError.value = error instanceof ApiError ? t('docReader.feedback.err') : String(error)
  } finally {
    feedbackBusy.value = false
  }
}
const ANNOTATION_KINDS: AnnotationKind[] = ['comment', 'change', 'question']
// 每条批注在正文里的位置：一次算好，列表、滚动、标亮都用它（文本很长时不重复扫）。
const locatedMap = computed(() => {
  const map = new Map<string, { start: number; end: number; lost: boolean }>()
  for (const a of annotations.value) map.set(a.id, locateQuote(blockText.value.text, a))
  return map
})

async function loadAnnotations(): Promise<void> {
  annotations.value = []
  annotationError.value = ''
  activeId.value = ''
  if (!projectKey.value || !doc.value?.path) return
  try {
    const res = await listAnnotations(projectKey.value, {
      path: doc.value.path,
      ...(workItemId.value ? { workItem: workItemId.value } : {}),
    })
    annotations.value = res.annotations ?? []
  } catch (error) {
    annotationError.value = error instanceof ApiError ? t('docReader.ann.errCreate') : String(error)
  }
}

// recomputeBlocks：正文画好后数块、记下每块的纯文本（选区换算与定位都靠它）。
async function recomputeBlocks(): Promise<void> {
  blockText.value = { text: '', starts: [], blocks: [] }
  await nextTick()
  // 只数 markdown 正文（.md 容器）：页内浮层、批注表单与 diff 区里的段落不是文档内容。
  const root = contentEl.value?.querySelector<HTMLElement>('.md') ?? null
  if (!root) return
  blockText.value = blockTextsOf(root)
  paintActive()
}

// popoverAt 算出浮层该放在哪（相对正文容器）：选区第一行的上沿之上。
function popoverAt(range: Range): { top: number; left: number } {
  const root = contentEl.value
  const rect = range.getBoundingClientRect()
  const host = root?.getBoundingClientRect()
  if (!host) return { top: 0, left: 0 }
  return { top: Math.max(0, rect.top - host.top - 36), left: Math.max(0, rect.left - host.left) }
}

// 选完就弹「批注」按钮（mousedown / mouseup 都听：键盘 Shift+方向选也可以用 keyup）。
function onSelectionChange(): void {
  if (formOpen.value) return
  const selection = typeof window === 'undefined' ? null : window.getSelection()
  if (!selection || selection.isCollapsed || selection.rangeCount === 0) {
    pending.value = null
    return
  }
  const range = selection.getRangeAt(0)
  const root = contentEl.value
  if (!root || !root.contains(range.commonAncestorContainer)) {
    pending.value = null
    return
  }
  const offsets = rangeOffsets(blockText.value, range)
  if (!offsets) {
    pending.value = null
    return
  }
  const context = contextAround(blockText.value.text, offsets.start, offsets.end)
  if (!context) {
    pending.value = null
    return
  }
  const at = popoverAt(range)
  pending.value = { ...context, start: offsets.start, end: offsets.end, ...at }
}

function openForm(): void {
  if (!pending.value) return
  formKind.value = 'comment'
  formBody.value = ''
  formReplacement.value = ''
  annotationError.value = ''
  formOpen.value = true
}

function cancelForm(): void {
  formOpen.value = false
  pending.value = null
  if (typeof window !== 'undefined') window.getSelection()?.removeAllRanges()
}

// canSubmit：意见 / 问题要内容，建议改成要替换文本（与服务端的校验一致）。
const canSubmit = computed(() => {
  if (!pending.value) return false
  return formKind.value === 'change' ? !!formReplacement.value.trim() : !!formBody.value.trim()
})

async function submitForm(): Promise<void> {
  const sel = pending.value
  if (!sel || !canSubmit.value || submitting.value || !doc.value?.path) return
  submitting.value = true
  annotationError.value = ''
  try {
    const created = await createAnnotation(projectKey.value, {
      path: doc.value.path,
      ...(base.value ? { base: base.value } : {}),
      quote: sel.quote,
      ...(sel.prefix ? { prefix: sel.prefix } : {}),
      ...(sel.suffix ? { suffix: sel.suffix } : {}),
      kind: formKind.value,
      ...(formKind.value === 'change' ? { replacement: formReplacement.value.trim() } : { body: formBody.value.trim() }),
      ...(workItemId.value ? { work_item_id: workItemId.value } : {}),
    })
    annotations.value = [...annotations.value, created]
    cancelForm()
  } catch (error) {
    annotationError.value = error instanceof ApiError ? t('docReader.ann.errCreate') : String(error)
  } finally {
    submitting.value = false
  }
}

// paintActive：先清掉旧底色，再把当前选中的那条批注的原文亮一下（找不到就不亮，列表里
// 它自己会标「已失位」）。
function paintActive(): void {
  const root = contentEl.value?.querySelector<HTMLElement>('.md') ?? null
  clearHighlights(root)
  if (!root || !activeId.value) return
  const at = locatedMap.value.get(activeId.value)
  if (!at || at.lost) return
  highlightOffsets(root, at.start, at.end)
}

// located 是一条批注在正文里能不能定位（失位时列表标「已失位」、点击不滚动）。
function located(a: DocAnnotation): { start: number; end: number; lost: boolean } {
  return locatedMap.value.get(a.id) ?? { start: -1, end: -1, lost: true }
}

// revealAnnotation：点列表里的一条批注 → 选中它、滚到那块、亮一下。
function revealAnnotation(a: DocAnnotation): void {
  activeId.value = activeId.value === a.id ? '' : a.id
  paintActive()
  if (!activeId.value) return
  const at = located(a)
  if (at.lost) return
  const { block } = blockAt(blockText.value.starts, at.start)
  blockText.value.blocks[block]?.scrollIntoView({ block: 'center' })
}

async function toggleState(a: DocAnnotation): Promise<void> {
  activeId.value = a.id
  try {
    const next = a.state === 'open' ? 'resolved' : 'open'
    const updated = await setAnnotationState(projectKey.value, a.id, next)
    annotations.value = annotations.value.map((item) => (item.id === updated.id ? updated : item))
  } catch (error) {
    annotationError.value = error instanceof ApiError ? t('docReader.ann.errCreate') : String(error)
  }
}

async function removeAnnotation(a: DocAnnotation): Promise<void> {
  if (!window.confirm(t('docReader.ann.delete') + '?')) return
  try {
    await deleteAnnotation(projectKey.value, a.id)
    annotations.value = annotations.value.filter((item) => item.id !== a.id)
    if (activeId.value === a.id) {
      activeId.value = ''
      paintActive()
    }
  } catch (error) {
    annotationError.value = error instanceof ApiError ? t('docReader.ann.errCreate') : String(error)
  }
}

// ---------------- 与上一轮相比（设计 2026-12-01 §1.3） ----------------
// 带 work= 且该工作项有过 ≥ 2 轮评审、本文档在两轮里都有记录时，页头出现开关：显示这两轮
// 之间本文档的行级 diff（服务端 git diff，复用 UnifiedDiff 渲染），关闭恢复正文。
const rounds = ref<ReviewRound[]>([])
const diffOpen = ref(false)
const diffText = ref('')
const diffLoading = ref(false)
const diffError = ref('')
// 对比的基准轮：最新一轮的上一轮（第一轮没有基线，不显示开关）。
const diffBaseRound = computed(() => {
  if (rounds.value.length < 2) return 0
  return rounds.value[rounds.value.length - 2].round
})
const diffRound = computed(() => rounds.value[rounds.value.length - 1]?.round ?? 0)
// 本文档在这两轮里都有记录才能比（该轮没记这份文档时服务端 400，不如先不显示）。
const diffAvailable = computed(() => {
  const path = doc.value?.path ?? ''
  if (!workItemId.value || !path || diffBaseRound.value === 0) return false
  const base = rounds.value.find((r) => r.round === diffBaseRound.value)
  const head = rounds.value.find((r) => r.round === diffRound.value)
  return !!base?.docs?.[path] && !!head?.docs?.[path]
})

async function loadRounds(): Promise<void> {
  rounds.value = []
  diffOpen.value = false
  diffText.value = ''
  diffError.value = ''
  if (!workItemId.value) return
  try {
    const res = await listReviewRounds(workItemId.value)
    rounds.value = res.rounds ?? []
  } catch {
    // 没有流程 / 没有权限都不影响读文档：开关不出现就是了
    rounds.value = []
  }
}

async function toggleDiff(): Promise<void> {
  if (diffOpen.value) {
    diffOpen.value = false
    return
  }
  const path = doc.value?.path ?? ''
  if (!diffAvailable.value || !path) return
  diffOpen.value = true
  if (diffText.value) return
  diffLoading.value = true
  diffError.value = ''
  try {
    const res = await docDiffBetweenRounds(workItemId.value, path, diffBaseRound.value, diffRound.value)
    diffText.value = res.diff ?? ''
  } catch (error) {
    diffError.value = error instanceof ApiError ? t('docReader.diff.err') : String(error)
  } finally {
    diffLoading.value = false
  }
}

watch(() => route.fullPath, () => void load())
onMounted(() => void load())
</script>

<template>
  <main class="page doc-reader" data-test="doc-reader">
    <header class="doc-head">
      <button class="doc-back" type="button" data-test="doc-back" @click="goBack">{{ t('act.back') }}</button>
      <div>
        <p class="doc-project mono">{{ projectKey }}</p>
        <h1 class="doc-path mono">{{ doc?.path || path }}</h1>
        <p v-if="line" class="doc-line">{{ t('docReader.line', { line }) }}</p>
        <p v-if="doc?.truncated" class="doc-warning">{{ t('docReader.truncated') }}</p>
      </div>
      <button v-if="doc" class="doc-copy" type="button" data-test="copy-doc-path" @click="copyPath">{{ copied ? t('docReader.copied') : t('docReader.copy') }}</button>
      <!-- 与上一轮相比：只在该工作项有过 ≥ 2 轮评审、且本文档两轮都有记录时出现。 -->
      <button
        v-if="doc && diffAvailable"
        class="doc-copy doc-diff-toggle"
        :class="{ on: diffOpen }"
        type="button"
        data-test="doc-diff-toggle"
        @click="toggleDiff"
      >{{ diffOpen ? t('docReader.diff.hide') : t('docReader.diff.toggle', { round: diffBaseRound }) }}</button>
    </header>

    <p v-if="loading" class="doc-state">{{ t('docReader.loading') }}</p>
    <section v-else-if="errorText" class="doc-error" role="alert" data-test="doc-error">
      <strong>{{ errorText }}</strong>
      <p v-if="errorStatus">{{ t('docReader.error.status', { status: errorStatus }) }}</p>
    </section>
    <div v-else class="doc-layout">
      <article ref="contentEl" class="doc-content" @mouseup="onSelectionChange" @keyup="onSelectionChange">
        <section v-if="diffOpen" class="doc-diff" data-test="doc-diff">
          <p v-if="diffLoading" class="doc-diff-state">{{ t('docReader.diff.loading') }}</p>
          <p v-else-if="diffError" class="doc-diff-state doc-diff-state--err">{{ diffError }}</p>
          <p v-else-if="!diffText" class="doc-diff-state">{{ t('docReader.diff.empty') }}</p>
          <UnifiedDiff v-else :text="diffText" :download-name="`${doc?.path || path}.diff`" />
        </section>
        <MarkdownBlock
          v-if="doc"
          :text="doc.content"
          :doc-context="readerDocContext(projectKey, doc?.path, base, worktreeBranch, workItemId)"
          :doc-dir="docDir"
        />
        <!-- 选中文字后的浮层：先「批注」，点开才展开类型与内容（窄屏也靠这一块） -->
        <div
          v-if="pending && !formOpen"
          class="ann-pop"
          :style="{ top: `${pending.top}px`, left: `${pending.left}px` }"
          data-test="ann-popover"
        >
          <button type="button" class="ann-pop-btn" data-test="ann-open-form" @click="openForm">{{ t('docReader.ann.button') }}</button>
        </div>
        <form
          v-if="pending && formOpen"
          class="ann-form"
          :style="{ top: `${pending.top}px`, left: `${pending.left}px` }"
          data-test="ann-form"
          @submit.prevent="submitForm"
        >
          <p class="ann-quote">{{ quoteSummary(pending.quote, 120) }}</p>
          <div class="ann-kinds" role="group" :aria-label="t('docReader.ann.kindLabel')">
            <button
              v-for="k in ANNOTATION_KINDS"
              :key="k"
              type="button"
              class="ann-kind"
              :class="{ on: formKind === k }"
              :aria-pressed="formKind === k"
              :data-test="`ann-kind-${k}`"
              @click="formKind = k"
            >{{ annotationKindLabel(k) }}</button>
          </div>
          <textarea
            v-if="formKind === 'change'"
            v-model="formReplacement"
            class="ann-input"
            rows="2"
            maxlength="4000"
            :placeholder="t('docReader.ann.replacementPlaceholder')"
            :aria-label="t('docReader.ann.kind.change')"
            data-test="ann-replacement"
          ></textarea>
          <textarea
            v-model="formBody"
            class="ann-input"
            rows="2"
            maxlength="4000"
            :placeholder="t('docReader.ann.bodyPlaceholder')"
            :aria-label="t('docReader.ann.kind.' + formKind)"
            data-test="ann-body"
          ></textarea>
          <p v-if="annotationError" class="ann-err" data-test="ann-error">{{ annotationError }}</p>
          <div class="ann-actions">
            <button type="submit" class="ann-submit" :disabled="submitting || !canSubmit" data-test="ann-submit">
              {{ submitting ? t('docReader.ann.submitting') : t('docReader.ann.submit') }}
            </button>
            <button type="button" class="ann-cancel" data-test="ann-cancel" @click="cancelForm">{{ t('docReader.ann.cancel') }}</button>
          </div>
        </form>
      </article>
      <aside class="doc-side">
        <nav v-if="headings.length" class="doc-toc" :aria-label="t('docReader.toc')">
          <strong>{{ t('docReader.toc') }}</strong>
          <a v-for="heading in headings" :key="heading.id" :href="`#${heading.id}`" :class="`doc-toc-l${heading.level}`" @click.prevent="scrollToHeading(heading.id)">{{ heading.text }}</a>
        </nav>
        <!-- 本文档的批注：未解决在前，按在正文里的位置排；点一条滚到那里并亮一下 -->
        <section v-if="doc" class="ann-list" data-test="ann-list">
          <strong class="ann-list-title">{{ t('docReader.ann.list') }}<template v-if="annotations.length"> · {{ openCount }}/{{ annotations.length }}</template></strong>
          <p v-if="!sorted.length" class="ann-empty">{{ t('docReader.ann.empty') }}</p>
          <article
            v-for="a in sorted"
            :key="a.id"
            class="ann-card"
            :class="{ 'ann-card--resolved': a.state === 'resolved', 'ann-card--active': a.id === activeId }"
            :data-test="`ann-card-${a.id}`"
          >
            <button type="button" class="ann-card-main" @click="revealAnnotation(a)">
              <span class="ann-kind-chip">{{ annotationKindLabel(a.kind) }}</span>
              <span v-if="a.review_round" class="ann-round">{{ t('docReader.ann.round', { round: a.review_round }) }}</span>
              <span v-if="located(a).lost" class="ann-lost" :title="t('docReader.ann.lostHint')">{{ t('docReader.ann.lost') }}</span>
              <span v-else-if="a.located?.line" class="ann-line">{{ a.located.line }}</span>
              <span class="ann-quote-text">“{{ quoteSummary(a.quote) }}”</span>
              <span v-if="a.body" class="ann-body-text">{{ a.body }}</span>
              <span v-if="a.replacement" class="ann-body-text">→ {{ a.replacement }}</span>
            </button>
            <div class="ann-card-actions">
              <button type="button" :data-test="`ann-toggle-${a.id}`" @click="toggleState(a)">
                {{ a.state === 'open' ? t('docReader.ann.resolve') : t('docReader.ann.reopen') }}
              </button>
              <button type="button" class="ann-del" :data-test="`ann-del-${a.id}`" @click="removeAnnotation(a)">{{ t('docReader.ann.delete') }}</button>
            </div>
          </article>
        </section>
        <!-- 本轮的未解决批注可以随时推给 agent：与「退回」同一份汇总、同一条送达链，但流程不动 -->
        <section v-if="canSendFeedback" class="ann-send" data-test="ann-send">
          <button type="button" class="ann-send-btn" :disabled="feedbackBusy" data-test="ann-send-btn" @click="sendFeedback">
            {{ feedbackBusy
              ? t('docReader.feedback.busy')
              : feedbackSent
                ? t('docReader.feedback.again', { count: openCount })
                : t('docReader.feedback.send', { count: openCount }) }}
          </button>
          <p v-if="feedbackText" class="ann-send-ok" data-test="ann-send-ok">{{ feedbackText }}</p>
          <p v-if="feedbackError" class="ann-send-err" role="alert" data-test="ann-send-err">{{ feedbackError }}</p>
        </section>
      </aside>
    </div>
  </main>
</template>

<style scoped>
.doc-reader { max-width: 1180px; }
.doc-head { display: flex; justify-content: space-between; align-items: flex-start; gap: 16px; margin-bottom: 18px; }
.doc-head > div { flex: 1 1 auto; min-width: 0; }
.doc-project { margin: 0 0 4px; color: var(--accent); }
.doc-path { margin: 0; overflow-wrap: anywhere; }
.doc-line, .doc-warning { color: var(--ink-3); margin: 6px 0 0; }
.doc-warning { color: var(--run); }
.doc-state, .doc-error { padding: 22px; border: 1px solid var(--line); }
.doc-error { color: var(--fail); }
.doc-error p { color: var(--ink-3); }
.doc-layout { display: grid; grid-template-columns: minmax(0, 1fr) 220px; gap: 28px; align-items: start; }
.doc-content { position: relative; min-width: 0; }
.doc-toc { position: sticky; top: 16px; display: flex; flex-direction: column; gap: 6px; border-left: 1px solid var(--line); padding-left: 14px; font-size: 12px; }
.doc-toc a { color: var(--ink-3); text-decoration: none; }
.doc-toc a:hover { color: var(--accent); }
.doc-toc-l2 { padding-left: 10px; }
.doc-toc-l3 { padding-left: 20px; }
.doc-copy, .doc-back { flex: none; background: transparent; color: var(--accent); border: 1px solid var(--line); border-radius: var(--r-chip); padding: 4px 10px; font-size: 12px; cursor: pointer; }
.doc-copy:hover, .doc-back:hover { border-color: var(--accent); }
.doc-diff-toggle.on { color: var(--bg); background: var(--accent); border-color: var(--accent); }
/* 左侧正文 + 右侧（目录、批注）。窄屏时右侧整体排在正文下方（见媒体查询）。 */
.doc-side { display: flex; flex-direction: column; gap: 18px; min-width: 0; }
.doc-diff { margin-bottom: 18px; padding: 10px 12px; border: 1px solid var(--line); border-radius: var(--r-panel); background: var(--surface); }
.doc-diff-state { margin: 0; color: var(--ink-3); font-size: var(--fs-sm); }
.doc-diff-state--err { color: var(--fail); }
/* 选区浮层与表单：相对正文容器绝对定位（top / left 由选区算出来）。 */
.ann-pop, .ann-form { position: absolute; z-index: 5; border: 1px solid var(--line-strong); border-radius: var(--r-ctl); background: var(--surface); box-shadow: var(--shadow-1); }
.ann-pop { padding: 3px; }
.ann-pop-btn { padding: 3px 10px; font: inherit; font-size: var(--fs-xs); color: var(--accent-ink); background: var(--accent); border: 0; border-radius: var(--r-chip); cursor: pointer; }
.ann-form { display: flex; flex-direction: column; gap: 6px; width: min(320px, 90vw); padding: 10px; }
.ann-quote { margin: 0; color: var(--ink-3); font-size: var(--fs-xs); }
.ann-kinds { display: flex; gap: 4px; }
.ann-kind { padding: 2px 8px; font: inherit; font-size: var(--fs-xs); color: var(--ink-3); background: var(--surface); border: 1px solid var(--line); border-radius: 999px; cursor: pointer; }
.ann-kind.on { color: var(--accent); background: var(--accent-soft); border-color: var(--accent); }
.ann-input { width: 100%; box-sizing: border-box; padding: 4px 6px; font: inherit; font-size: var(--fs-sm); color: var(--ink); background: var(--bg); border: 1px solid var(--line); border-radius: var(--r-chip); resize: vertical; }
.ann-err { margin: 0; color: var(--fail); font-size: var(--fs-xs); }
.ann-actions { display: flex; gap: 6px; }
.ann-submit, .ann-cancel { padding: 3px 10px; font: inherit; font-size: var(--fs-xs); border-radius: var(--r-chip); cursor: pointer; }
.ann-submit { color: var(--accent-ink); background: var(--accent); border: 0; }
.ann-submit:disabled { opacity: 0.5; cursor: default; }
.ann-cancel { color: var(--ink-3); background: transparent; border: 1px solid var(--line); }
/* 批注列表：未解决在前，点一条滚到正文并亮一下。 */
.ann-list { display: flex; flex-direction: column; gap: 8px; font-size: var(--fs-sm); }
.ann-list-title { color: var(--ink-2); font-size: var(--fs-xs); }
.ann-empty { margin: 0; color: var(--ink-3); font-size: var(--fs-xs); }
/* 把本轮的未解决批注发给 agent：侧栏列表下面一块，发过之后只换按钮文字。 */
.ann-send { display: flex; flex-direction: column; gap: 4px; }
.ann-send-btn { padding: 4px 10px; font: inherit; font-size: var(--fs-xs); color: var(--accent); background: var(--accent-soft); border: 1px solid var(--accent); border-radius: var(--r-ctl); cursor: pointer; }
.ann-send-btn:disabled { opacity: 0.6; cursor: default; }
.ann-send-ok { margin: 0; color: var(--ink-2); font-size: var(--fs-xs); }
.ann-send-err { margin: 0; color: var(--fail); font-size: var(--fs-xs); }
.ann-card { display: flex; flex-direction: column; gap: 4px; padding: 6px 8px; border: 1px solid var(--line); border-radius: var(--r-chip); background: var(--surface); }
.ann-card--resolved { opacity: 0.65; }
.ann-card--active { border-color: var(--accent); background: var(--accent-soft); }
.ann-card-main { display: flex; flex-wrap: wrap; align-items: baseline; gap: 4px; padding: 0; font: inherit; font-size: var(--fs-xs); color: var(--ink); background: transparent; border: 0; text-align: left; cursor: pointer; }
.ann-kind-chip { padding: 0 5px; color: var(--accent); border: 1px solid var(--line); border-radius: var(--r-chip); }
.ann-round, .ann-line { color: var(--ink-3); }
.ann-lost { color: var(--fail); }
.ann-quote-text { color: var(--ink-2); }
.ann-body-text { flex-basis: 100%; color: var(--ink); }
.ann-card-actions { display: flex; gap: 6px; }
.ann-card-actions button { padding: 0 6px; font: inherit; font-size: var(--fs-xs); color: var(--accent); background: transparent; border: 1px solid var(--line); border-radius: var(--r-chip); cursor: pointer; }
.ann-card-actions .ann-del { color: var(--fail); }
/* 正文里被批注亮到的文字（元素是 v-html 渲染出来的，用 :deep 才够得到）。 */
.doc-content :deep(mark.doc-hl) { background: var(--accent-soft); color: inherit; outline: 1px solid var(--accent); border-radius: 2px; }
@media (max-width: 760px) {
  /* 手机上页头改纵向：返回 / 复制按钮排在标题前面一行（与桌面一样都显示）。 */
  .doc-head { flex-wrap: wrap; }
  .doc-back { order: -2; }
  .doc-copy { order: -1; }
  .doc-head > div { flex-basis: 100%; }
  .doc-layout { display: flex; flex-direction: column; }
  /* 窄屏：批注列表排在正文下方（目录在上），不再占右栏。 */
  .doc-side { width: 100%; }
  .ann-list { flex-direction: column; }
  .doc-toc { position: static; order: -1; width: 100%; border-left: 0; border-bottom: 1px solid var(--line); padding: 0 0 10px; }
}
</style>
