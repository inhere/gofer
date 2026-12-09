<script setup lang="ts">
// issue 独立详情页 /issues/:id（设计 2026-12-09 §0.4）：与抽屉同一份正文（IssueDetailBody），
// 只是外壳换成整页。数据来源：先按 id 跨仓库查一次（GET /v1/issues/{id}）得到 tracker_id，
// 再用按仓库的接口取完整内容与 rev，编辑时带 expected_rev，并发改动不会被静默覆盖。
// 同一个 id 存在于多个仓库时服务端 409 并列出仓库，这里让人选（?tracker=）。
import { computed, onMounted, ref, watch } from 'vue'
import { RouterLink, useRoute, useRouter } from 'vue-router'
import IssueDetailBody from '../components/IssueDetailBody.vue'
import { ApiError, findIssue, getTrackerIssue, listTrackerIssues, listTrackerRepos } from '../api/client'
import type { TrackerIssueView, TrackerRepo } from '../api/types'
import { type IssueNode } from '../utils/issueTree'
import { normalizeDocBase } from '../utils/docPath'
import { pageWriteBlock } from '../utils/pageGate'
import { useWhoami } from '../store/whoami'
import { useIssueEditing, type IssueSaveValue } from '../composables/useIssueEditing'
import { parseIssueConflict } from '../utils/issueConflict'
import { trackerForIssueId } from '../utils/trackerView'
import { t } from '../i18n'

const props = defineProps<{ id: string }>()
const route = useRoute()
const router = useRouter()
// issue 的读写路由在服务端是 Public（design §1）：只受只读上限约束，只读身份一律灰显。
const { whoami } = useWhoami()
const writeBlock = computed(() => pageWriteBlock(whoami.value))

const trackerId = ref('')
const issue = ref<TrackerIssueView | null>(null)
const rev = ref(0)
const allIssues = ref<IssueNode[]>([])
const repos = ref<TrackerRepo[]>([])
const loading = ref(false)
const error = ref('')
const missing = ref(false)
const conflicts = ref<string[]>([])

const { saving, saveIssue, addComment } = useIssueEditing((message) => {
  error.value = message
  const list = parseIssueConflict(message)
  if (list.length) conflicts.value = list
})

const repo = computed(() => repos.value.find((item) => item.tracker_id === trackerId.value))
const docContext = computed(() => (repo.value ? { projectKey: repo.value.project_key, base: normalizeDocBase(repo.value.rel_path) } : undefined))
const target = computed(() => (trackerId.value ? { trackerId: trackerId.value, id: props.id, rev: rev.value } : null))
const repoLabel = (id: string): string => repos.value.find((item) => item.tracker_id === id)?.rel_path || id

async function loadRepos(): Promise<void> {
  if (repos.value.length) return
  const result = await listTrackerRepos()
  repos.value = result.repos ?? []
}

// loadIssue 取这一条 issue 的正文与该仓库的列表（rev + 父子关系）。
async function loadIssue(tracker: string): Promise<void> {
  const view = await getTrackerIssue(tracker, props.id)
  const list = (await listTrackerIssues(tracker)).issues ?? []
  allIssues.value = list.map((row) => ({ id: row.id, title: row.body.title, status: row.body.status, parent: row.body.parent, deps: row.body.deps }))
  issue.value = view
  rev.value = list.find((row) => row.id === props.id)?.rev ?? 0
}

async function load(): Promise<void> {
  loading.value = true
  error.value = ''
  missing.value = false
  conflicts.value = []
  try {
    await loadRepos()
    const wanted = typeof route.query.tracker === 'string' ? route.query.tracker : ''
    // 没带 ?tracker= 时先按 id 前缀猜仓库（与列表页的旧链接一致），猜不到就让服务端判 409。
    const tracker = wanted || trackerForIssueId(repos.value, props.id) || ''
    const found = await findIssue(props.id, tracker || undefined)
    trackerId.value = found.tracker_id
    await loadIssue(found.tracker_id)
  } catch (e) {
    const message = e instanceof Error ? e.message : String(e)
    const list = parseIssueConflict(message)
    if (list.length) {
      conflicts.value = list
    } else if (e instanceof ApiError && e.status === 404) {
      missing.value = true
    } else {
      error.value = message
    }
  } finally {
    loading.value = false
  }
}

function pickRepo(tracker: string): void {
  void router.replace({ path: `/issues/${encodeURIComponent(props.id)}`, query: { tracker } })
}

// 父子 issue 的链接在页内跳另一个 /issues/<id>：按新 id 重新加载（review 里同一组件不被重建）。
watch(
  () => [props.id, route.query.tracker] as const,
  () => {
    issue.value = null
    void load()
  },
)

onMounted(() => {
  void load()
})

async function onSave(value: IssueSaveValue): Promise<void> {
  if (await saveIssue(value, target.value)) await loadIssue(trackerId.value)
}

async function onComment(text: string): Promise<void> {
  if (await addComment(text, target.value)) await loadIssue(trackerId.value)
}

// 正文里的父子条目：本页内换 id（上面 watch 负责重载）。
function openIssue(id: string): void {
  if (id === props.id) return
  void router.push({ path: `/issues/${encodeURIComponent(id)}`, query: trackerId.value ? { tracker: trackerId.value } : {} })
}
</script>

<template>
  <main class="page issue-detail" data-test="issue-detail">
    <header class="detail-head">
      <div class="head-main">
        <RouterLink class="back" :to="{ path: '/issues', query: trackerId ? { tracker: trackerId } : {} }" data-test="issue-detail-back">{{ t('issues.detail.back') }}</RouterLink>
        <h1 class="title mono">{{ id }}</h1>
      </div>
    </header>

    <p v-if="error" class="err" role="alert" data-test="issue-detail-error">{{ error }}</p>
    <p v-else-if="loading || (!issue && !missing && !conflicts.length)" class="dim">{{ t('issues.detail.loading') }}</p>

    <section v-if="conflicts.length" class="conflict" data-test="issue-detail-conflict">
      <p>{{ t('issues.detail.conflict') }}</p>
      <div class="conflict-list">
        <button v-for="trk in conflicts" :key="trk" type="button" class="btn" :data-tracker="trk" @click="pickRepo(trk)">{{ repoLabel(trk) }}</button>
      </div>
    </section>

    <p v-if="missing" class="empty-line" data-test="issue-detail-missing">{{ t('issues.detail.missing', { id }) }}</p>

    <IssueDetailBody
      v-if="issue"
      :issue="issue"
      :saving="saving"
      :expected-rev="rev"
      :all-issues="allIssues"
      :write-block="writeBlock"
      :doc-context="docContext"
      @save="onSave"
      @comment="onComment"
      @open-issue="openIssue"
    />
  </main>
</template>

<style scoped>
.issue-detail {
  max-width: 760px;
}
.detail-head {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: var(--s3);
  margin-bottom: var(--s3);
}
.head-main {
  min-width: 0;
}
.back {
  color: var(--ink-3);
  font-size: var(--fs-sm);
}
.back:hover {
  color: var(--accent);
}
.title {
  margin: var(--s1) 0 0;
  font-size: var(--fs-lg);
  color: var(--ink);
  overflow-wrap: anywhere;
}
.err {
  color: var(--fail);
  font-size: var(--fs-sm);
  margin: 0 0 var(--s3);
  overflow-wrap: anywhere;
}
.dim {
  color: var(--ink-3);
  font-size: var(--fs-sm);
  margin: 0 0 var(--s3);
}
.empty-line {
  color: var(--ink-3);
  margin: 0 0 var(--s3);
  font-size: var(--fs-sm);
}
.conflict {
  margin: 0 0 var(--s3);
  padding: var(--s3);
  border: 1px solid var(--line);
  border-radius: var(--r-panel);
  background: var(--surface);
}
.conflict p {
  margin: 0 0 var(--s2);
  color: var(--ink);
  font-size: var(--fs-sm);
}
.conflict-list {
  display: flex;
  flex-wrap: wrap;
  gap: var(--s2);
}
.btn {
  display: inline-flex;
  align-items: center;
  min-height: 32px;
  padding: 0 var(--s3);
  background: var(--surface-2);
  color: var(--ink);
  border: 1px solid var(--line-strong);
  border-radius: var(--r-ctl);
  font: inherit;
  font-size: var(--fs-sm);
  cursor: pointer;
}
.btn:hover {
  border-color: var(--accent);
}
@media (max-width: 760px) {
  .btn {
    min-height: 40px;
  }
}
</style>
