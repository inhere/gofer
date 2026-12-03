<script setup lang="ts">
// 「流程」列表（设计 2026-12-03 §4.2）：流程（stage）的独立入口，与「计划」并列。
// 一行一个流程（画法在 components/FlowRow.vue）：标题、项目、仓库子目录、步骤进度条、本步停留时长
// （超时口径与工作项流程看板同一份）、等我 / 卡住标签、计划进度、结束时间。
//
// 筛选的真源是 URL：?status=（进行中 / 等我 / 卡住 / 已完成 / 已放弃 / 全部）、?project=、?q=、
// ?offset=。服务端只认 status=open/done/dropped/all；「等我」「卡住」是进行中的两个子集，
// 请求仍按 open 发且不分页，结果在本地再收一次（与计划页「观察中」同一个做法）。
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { t } from '../i18n'
import { listWorkStages } from '../api/stage'
import FlowCreateDialog from '../components/FlowCreateDialog.vue'
import FlowRow from '../components/FlowRow.vue'
import FilterChips from '../ui/FilterChips.vue'
import ProjectFilter from '../ui/ProjectFilter.vue'
import { useProjectFilter } from '../ui/projectFilter'
import { useListReturn } from '../ui/useListReturn'
import { createLiveTopic } from '../utils/useLiveTopic'
import {
  FLOW_FILTERS,
  flowClientFiltered,
  flowClientPage,
  flowFilterFromQuery,
  flowFilterLabel,
  flowPageQuery,
  flowRowKey,
  flowsOf,
  type FlowFilter,
} from '../utils/flows'
import type { WorkStageView } from '../api/types'

const route = useRoute()
const router = useRouter()
// 与流程列表的默认页大小一致（服务端缺省 50、上限 200）。
const PAGE_SIZE = 50

const rows = ref<WorkStageView[]>([])
// 新建流程对话框（设计 2026-12-03 §3.1）：右上角按钮与空状态按钮都开它。
const showCreate = ref(false)
// total 是同条件下的总条数（服务端给的，不是本页条数）：翻页按钮据此判断有没有下一页。
const total = ref(0)
const loading = ref(false)
const error = ref('')
const nowSec = ref(Math.floor(Date.now() / 1000))

const { project, setProject, options: projectOptions, loadOptions, loadError } = useProjectFilter('/flows')

// 筛选项：URL 的 ?status=（认不得的值回到默认的「进行中」）。
const filter = computed<FlowFilter>(() => flowFilterFromQuery(route.query.status))
const qFilter = computed(() => (typeof route.query.q === 'string' ? route.query.q : ''))
const offset = computed(() => {
  const o = Number(route.query.offset)
  return Number.isFinite(o) && o > 0 ? Math.floor(o) : 0
})
const qInput = ref(qFilter.value)
watch(qFilter, (v) => {
  qInput.value = v
})

// pushQuery 合并写回 URL：空值删除该键（不留下 ?status= 这种空参数）。
function pushQuery(patch: Record<string, string | undefined>): void {
  const next: Record<string, string> = {}
  for (const [k, v] of Object.entries({ ...route.query, ...patch })) {
    if (typeof v === 'string' && v) next[k] = v
  }
  void router.push({ path: '/flows', query: next })
}

function onFilter(value: string | string[]): void {
  const picked = Array.isArray(value) ? value[0] : value
  const next = (FLOW_FILTERS as readonly string[]).includes(picked) ? picked : 'open'
  // 换筛选回到第 1 页（否则换了筛选还在 offset=100 会看到空页）
  pushQuery({ status: next === 'open' ? undefined : next, offset: undefined })
}

function applyQueryInput(): void {
  const v = qInput.value.trim()
  if (v !== qFilter.value) pushQuery({ q: v || undefined, offset: undefined })
}

const chipItems = computed(() => FLOW_FILTERS.map((f) => ({ value: f, label: flowFilterLabel(f) })))
const summary = computed(() => (total.value > 0 ? t('flows.list.summary', { n: total.value }) : t('flows.list.summaryEmpty')))
const emptyText = computed(() =>
  qFilter.value || project.value || filter.value !== 'open' ? t('flows.list.emptyFiltered') : t('flows.list.empty'),
)

const pageFrom = computed(() => (rows.value.length === 0 ? 0 : offset.value + 1))
const pageTo = computed(() => offset.value + rows.value.length)
const hasPrev = computed(() => offset.value > 0)
const hasNext = computed(() => pageTo.value < total.value)

function prevPage(): void {
  const prev = offset.value - PAGE_SIZE
  pushQuery({ offset: prev > 0 ? String(prev) : undefined })
}

function nextPage(): void {
  if (hasNext.value) pushQuery({ offset: String(offset.value + PAGE_SIZE) })
}

async function fetchFlows(): Promise<void> {
  loading.value = true
  nowSec.value = Math.floor(Date.now() / 1000)
  try {
    const resp = await listWorkStages(
      flowPageQuery(filter.value, { project: project.value, q: qFilter.value, offset: offset.value, limit: PAGE_SIZE }),
    )
    const all = resp.stages ?? []
    // 「等我」「卡住」是本地收的子集（服务端只认状态），这时没有服务端 total，用收窄后的条数。
    if (flowClientFiltered(filter.value)) {
      const kept = flowsOf(all, filter.value)
      rows.value = flowClientPage(kept, offset.value, PAGE_SIZE)
      total.value = kept.length
    } else {
      rows.value = all
      total.value = resp.total ?? all.length
    }
    error.value = ''
  } catch (e) {
    error.value = t('flows.list.err', { reason: e instanceof Error ? e.message : String(e) })
  } finally {
    loading.value = false
  }
}

// 流程变化（推进 / 批准 / 退回 / 卡住）触发重拉当前页；WS 断开 >15s 才由兜底轮询接手。
const liveFlows = createLiveTopic('work', { initial: false, fetch: fetchFlows })

watch([filter, project, qFilter, offset], () => void fetchFlows())

onMounted(() => {
  void fetchFlows()
  loadOptions()
  liveFlows.start()
})

// 详情页的 BackLink 回到当前筛选与滚动位置。
useListReturn('flows', '/flows')

onUnmounted(() => {
  liveFlows.stop()
})
</script>

<template>
  <div class="flows page">
    <header class="page-head">
      <div class="head-text">
        <h1 class="page-title">{{ t('flows.list.title') }}</h1>
        <p class="page-sub" data-test="flow-summary">{{ summary }}</p>
      </div>
      <span class="poll-hint" :class="{ 'poll-hint--on': loading }" aria-hidden="true">●</span>
      <button class="new-flow mono" type="button" data-test="flow-create" @click="showCreate = true">{{ t('flows.list.create') }}</button>
    </header>

    <div class="filter-row">
      <ProjectFilter :model-value="project" :options="projectOptions" :error="loadError" @update:model-value="setProject" />
      <FilterChips :model-value="filter" :items="chipItems" :label="t('flows.list.statusFilter')" @update:model-value="onFilter" />
      <input
        v-model="qInput"
        class="search"
        type="search"
        :placeholder="t('flows.list.keywordPlaceholder')"
        :aria-label="t('flows.list.keyword')"
        data-test="flow-search"
        @keydown.enter.prevent="applyQueryInput"
        @blur="applyQueryInput"
      />
    </div>

    <p v-if="error" class="error" data-test="flow-error">{{ error }}</p>

    <div v-if="!loading && !error && rows.length === 0" class="empty" data-test="flow-empty">
      <p class="empty-main">{{ emptyText }}</p>
      <button class="new-flow mono" type="button" data-test="flow-empty-create" @click="showCreate = true">{{ t('flows.list.create') }}</button>
      <span class="empty-hint">{{ t('flows.list.emptyHint') }}</span>
      <span class="empty-hint mono">{{ t('flows.list.emptyHintCmd') }}</span>
    </div>

    <ul v-else class="flow-rows" data-test="flow-rows">
      <FlowRow v-for="v in rows" :key="flowRowKey(v)" :stage="v" :now-sec="nowSec" />
    </ul>

    <div v-if="total > 0" class="pager">
      <button class="page-btn" type="button" :disabled="!hasPrev || loading" data-test="flow-prev" @click="prevPage">
        {{ t('flows.list.prev') }}
      </button>
      <span class="page-info" data-test="flow-page">{{ t('flows.list.page', { from: pageFrom, to: pageTo, total }) }}</span>
      <button class="page-btn" type="button" :disabled="!hasNext || loading" data-test="flow-next" @click="nextPage">
        {{ t('flows.list.next') }}
      </button>
    </div>

    <FlowCreateDialog v-if="showCreate" :project="project" @close="showCreate = false" />
  </div>
</template>

<style scoped>
.page-head { display: flex; flex-wrap: wrap; align-items: flex-start; justify-content: space-between; gap: var(--s2); margin-bottom: var(--s3); }
.page-title { margin: 0; font-size: var(--fs-xl); font-weight: 600; color: var(--ink); }
.page-sub { margin: 2px 0 0; font-size: var(--fs-sm); color: var(--ink-3); }
.poll-hint { color: var(--line); font-size: 10px; transition: color 0.2s; }
.poll-hint--on { color: var(--accent); }
.filter-row { display: flex; flex-wrap: wrap; align-items: center; gap: var(--s2); margin-bottom: var(--s3); }
.search { flex: 1 1 200px; min-width: 0; min-height: 32px; padding: 4px var(--s2); font: inherit; font-size: var(--fs-sm); color: var(--ink); background: var(--surface); border: 1px solid var(--line); border-radius: var(--r-ctl); }
.search::placeholder { color: var(--ink-3); }
.error { color: var(--fail); font-size: var(--fs-sm); border: 1px solid var(--fail); border-radius: var(--r-ctl); padding: 8px 10px; margin: 0 0 var(--s3); word-break: break-word; }
.empty { border: 1px solid var(--line); border-radius: var(--r-panel); color: var(--ink-2); font-size: var(--fs-sm); padding: 28px 14px; text-align: center; }
.empty-main { margin: 0 0 var(--s2); }
.empty-hint { display: block; margin-top: var(--s1); font-size: var(--fs-xs); color: var(--ink-3); }
.new-flow { padding: 4px 12px; font-size: 12px; color: var(--accent); background: var(--surface); border: 1px solid var(--accent); border-radius: var(--r-chip); cursor: pointer; }
.new-flow:hover { background: color-mix(in srgb, var(--accent) 14%, transparent); }

/* 单列：一行一个流程，窄屏也是单列卡片（行自己的样式在 components/FlowRow.vue）。 */
.flow-rows { display: flex; flex-direction: column; gap: var(--s2); margin: 0; padding: 0; list-style: none; }

.pager { display: flex; align-items: center; justify-content: center; gap: 14px; margin-top: 10px; font-size: 12px; color: var(--ink-3); }
.page-btn { background: var(--surface); color: var(--ink); border: 1px solid var(--line); border-radius: var(--r-chip); padding: 4px 10px; font-size: 12px; }
.page-btn:hover:not(:disabled) { border-color: var(--accent); color: var(--accent); }
.page-btn:disabled { opacity: 0.45; cursor: default; }

/* 手机档（断点与 utils/mobileLayout.ts 的 MOBILE_MAX_WIDTH 一致）：筛选换行、搜索独占一行。 */
@media (max-width: 900px) {
  .page-head { flex-direction: column; }
  .filter-row { gap: 8px; }
  .search { flex: 1 1 100%; }
}
</style>
