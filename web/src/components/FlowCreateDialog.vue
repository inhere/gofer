<script setup lang="ts">
// 「新建流程」对话框（设计 2026-12-03-flows-page-phase2-design §3.1）：来源（新建 issue / 选已有
// issue / 已有工作项）、项目、仓库子目录、issue 仓库、标题 / 描述、模板、开始后。
// 请求编排（建 issue → 开流程，失败不重复建 issue）在 utils/flowCreate.ts，这里只管表单、搜索与渲染。
import { computed, onMounted, reactive, ref } from 'vue'
import { useRouter } from 'vue-router'
import { createTrackerIssue, listProjects, listTrackerIssues, listTrackerRepos, listWorkItems } from '../api/client'
import { startFlowByIssue, startFlowOnItem } from '../api/stage'
import ProjectFilter from '../ui/ProjectFilter.vue'
import { t } from '../i18n'
import { issueRepoLabel, issueRepos } from '../utils/dispatch'
import {
  createFlow,
  EMPTY_FLOW_CREATE_FORM,
  flowDetailLink,
  FLOW_AFTERS,
  FLOW_SOURCES,
  FLOW_TEMPLATES,
  issueOptions,
  workItemOptions,
  type FlowAfter,
  type FlowCreateForm,
  type FlowPickOption,
  type FlowSource,
  type FlowTemplate,
} from '../utils/flowCreate'
import type { TrackerRepo } from '../api/types'

const props = defineProps<{
  // 列表当前的 ?project=（没选则空）：对话框的项目初值
  project?: string
}>()
const emit = defineEmits<{ (e: 'close'): void }>()

const router = useRouter()
const form = reactive<FlowCreateForm>({ ...EMPTY_FLOW_CREATE_FORM, project: props.project ?? '' })
const busy = ref(false)
const error = ref('')
// issue 已建好但开流程失败时的提示（表单已切到「选已有 issue」）
const notice = ref('')

const projects = ref<string[]>([])
const projectError = ref('')
const repos = ref<TrackerRepo[]>([])
const usableRepos = computed(() => issueRepos(repos.value))

const issueQuery = ref('')
const itemQuery = ref('')
const issues = ref<FlowPickOption[]>([])
const items = ref<FlowPickOption[]>([])
const searching = ref(false)
const searched = ref(false)

onMounted(() => {
  void listProjects()
    .then((r) => (projects.value = r.projects ?? []))
    .catch((e) => (projectError.value = reason(e)))
  void listTrackerRepos()
    .then((r) => {
      repos.value = r.repos ?? []
      if (!form.trackerId && usableRepos.value.length === 1) form.trackerId = usableRepos.value[0].tracker_id
    })
    .catch(() => {})
})

function reason(e: unknown): string {
  if (e instanceof Error && e.message) return e.message
  return String(e ?? '')
}

const sourceLabel = (s: FlowSource): string => t(`flows.create.source.${s}`)
const templateLabel = (v: FlowTemplate): string => t(`flows.create.template.${v}`)
const afterLabel = (v: FlowAfter): string => t(`flows.create.after.${v}`)

// chooseSource：来源决定哪些字段要填。换回「新建 issue」时丢掉上次建好的 issue
// （那个 issue 还在，「选已有 issue」里还能选到它）。
function chooseSource(s: FlowSource): void {
  form.source = s
  error.value = ''
  if (s === 'new') {
    form.issueId = ''
    notice.value = ''
  }
}

function pick(value: string): void {
  error.value = ''
  if (form.source === 'issue') form.issueId = value
  else form.workItemId = value
}

async function searchIssues(): Promise<void> {
  if (searching.value) return
  if (!form.trackerId.trim()) {
    error.value = t('flows.create.pickTrackerFirst')
    return
  }
  searching.value = true
  error.value = ''
  try {
    const r = await listTrackerIssues(form.trackerId.trim(), { q: issueQuery.value.trim() })
    issues.value = issueOptions(r.issues)
    searched.value = true
  } catch (e) {
    error.value = reason(e)
  } finally {
    searching.value = false
  }
}

async function searchItems(): Promise<void> {
  if (searching.value) return
  searching.value = true
  error.value = ''
  try {
    const r = await listWorkItems({ q: itemQuery.value.trim(), project: form.project || undefined, limit: 20 })
    items.value = workItemOptions(r.items)
    searched.value = true
  } catch (e) {
    error.value = reason(e)
  } finally {
    searching.value = false
  }
}

async function submit(): Promise<void> {
  if (busy.value) return
  busy.value = true
  error.value = ''
  try {
    const res = await createFlow(
      { repos: repos.value, createIssue: (id, body) => createTrackerIssue(id, body), startByIssue: startFlowByIssue, startOnItem: startFlowOnItem },
      form,
    )
    if (!res.ok) {
      error.value = res.error
      // 开流程失败但 issue 已建好：切到「选已有 issue」并选中它，重试不再建 issue
      if (res.issueId) {
        form.issueId = res.issueId
        form.source = 'issue'
        notice.value = t('flows.create.issueCreated', { id: res.issueId })
      }
      return
    }
    await router.push(flowDetailLink(res.workItemId, form.after))
    emit('close')
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <div class="fc-mask" @click.self="emit('close')">
    <div class="fc" role="dialog" :aria-label="t('flows.create.aria')" data-test="flow-create-dlg" @keydown.esc="emit('close')">
      <header class="fc-head">
        <h4 class="fc-title mono">{{ t('flows.create.title') }}</h4>
      </header>

      <div class="fc-acts mono" role="radiogroup" :aria-label="t('flows.create.source')">
        <button
          v-for="s in FLOW_SOURCES"
          :key="s"
          type="button"
          role="radio"
          class="fc-act"
          :class="{ on: form.source === s }"
          :aria-checked="form.source === s"
          :data-test="`flow-source-${s}`"
          @click="chooseSource(s)"
        >{{ sourceLabel(s) }}</button>
      </div>

      <section class="fc-body">
        <div class="fc-field mono" data-test="flow-project">
          <span>{{ t('flows.create.project') }}</span>
          <ProjectFilter
            :model-value="form.project"
            :options="projects"
            :error="projectError"
            @update:model-value="form.project = $event"
          />
        </div>

        <label class="fc-field mono">
          <span>{{ t('flows.create.repo') }}</span>
          <input v-model="form.repo" class="fc-in mono" type="text" data-test="flow-repo" />
        </label>
        <p class="fc-hint mono">{{ t('flows.create.repoHint') }}</p>

        <template v-if="form.source !== 'item'">
          <label class="fc-field mono">
            <span>{{ t('flows.create.tracker') }}</span>
            <select v-model="form.trackerId" class="fc-in mono" data-test="flow-tracker">
              <option value="">{{ t('flows.create.pickTracker') }}</option>
              <option v-for="r in usableRepos" :key="r.tracker_id" :value="r.tracker_id">{{ issueRepoLabel(r) }}</option>
            </select>
          </label>
          <p v-if="!usableRepos.length" class="fc-hint mono" data-test="flow-no-tracker">{{ t('flows.create.noTracker') }}</p>
        </template>

        <template v-if="form.source === 'new'">
          <label class="fc-field mono">
            <span>{{ t('flows.create.titleField') }}</span>
            <input v-model="form.title" class="fc-in mono" type="text" data-test="flow-title" />
          </label>
          <label class="fc-field mono">
            <span>{{ t('flows.create.desc') }}</span>
            <textarea v-model="form.description" class="fc-in mono" rows="2" data-test="flow-desc"></textarea>
          </label>
        </template>

        <section v-else-if="form.source === 'issue'" class="fc-pick" data-test="flow-issue-pick">
          <div class="fc-search">
            <input
              v-model="issueQuery"
              class="fc-in mono"
              type="search"
              :placeholder="t('flows.create.searchIssues')"
              :aria-label="t('flows.create.searchIssues')"
              data-test="flow-issue-search"
              @keydown.enter.prevent="searchIssues"
            />
            <button class="fc-btn mono" type="button" :disabled="searching" data-test="flow-issue-search-btn" @click="searchIssues">
              {{ searching ? t('flows.create.searching') : t('flows.create.search') }}
            </button>
          </div>
          <p v-if="form.issueId" class="fc-hint mono" data-test="flow-issue-picked">{{ t('flows.create.picked', { label: form.issueId }) }}</p>
          <ul v-if="issues.length" class="fc-list" data-test="flow-issue-results">
            <li v-for="o in issues" :key="o.value">
              <button
                class="fc-card"
                :class="{ on: form.issueId === o.value }"
                type="button"
                :data-test="`flow-issue-${o.value}`"
                @click="pick(o.value)"
              >
                <span class="fc-card-main">
                  <span class="fc-card-title mono">{{ o.label }}</span>
                  <span v-if="o.hint" class="fc-card-hint">{{ o.hint }}</span>
                </span>
              </button>
            </li>
          </ul>
          <p v-else-if="searched && !searching" class="fc-hint mono" data-test="flow-issue-empty">{{ t('flows.create.noResults') }}</p>
        </section>

        <section v-else class="fc-pick" data-test="flow-item-pick">
          <div class="fc-search">
            <input
              v-model="itemQuery"
              class="fc-in mono"
              type="search"
              :placeholder="t('flows.create.searchItems')"
              :aria-label="t('flows.create.searchItems')"
              data-test="flow-item-search"
              @keydown.enter.prevent="searchItems"
            />
            <button class="fc-btn mono" type="button" :disabled="searching" data-test="flow-item-search-btn" @click="searchItems">
              {{ searching ? t('flows.create.searching') : t('flows.create.search') }}
            </button>
          </div>
          <p v-if="form.workItemId" class="fc-hint mono" data-test="flow-item-picked">{{ t('flows.create.picked', { label: form.workItemId }) }}</p>
          <ul v-if="items.length" class="fc-list" data-test="flow-item-results">
            <li v-for="o in items" :key="o.value">
              <button
                class="fc-card"
                :class="{ on: form.workItemId === o.value }"
                type="button"
                :data-test="`flow-item-${o.value}`"
                @click="pick(o.value)"
              >
                <span class="fc-card-main">
                  <span class="fc-card-title">{{ o.label }}</span>
                  <span v-if="o.hint" class="fc-card-hint mono">{{ o.hint }}</span>
                </span>
              </button>
            </li>
          </ul>
          <p v-else-if="searched && !searching" class="fc-hint mono" data-test="flow-item-empty">{{ t('flows.create.noResults') }}</p>
        </section>

        <label class="fc-field mono">
          <span>{{ t('flows.create.template') }}</span>
          <select v-model="form.template" class="fc-in mono" data-test="flow-template">
            <option v-for="v in FLOW_TEMPLATES" :key="v" :value="v">{{ templateLabel(v) }}</option>
          </select>
        </label>

        <label class="fc-field mono">
          <span>{{ t('flows.create.after') }}</span>
          <select v-model="form.after" class="fc-in mono" data-test="flow-after">
            <option v-for="v in FLOW_AFTERS" :key="v" :value="v">{{ afterLabel(v) }}</option>
          </select>
        </label>
      </section>

      <p v-if="notice" class="fc-notice mono" data-test="flow-notice">{{ notice }}</p>
      <p v-if="error" class="fc-err mono" role="alert" data-test="flow-error">{{ error }}</p>

      <div class="fc-actions">
        <button class="fc-submit mono" type="button" :disabled="busy" data-test="flow-submit" @click="submit">
          {{ busy ? t('flows.create.working') : t('flows.create.submit') }}
        </button>
        <button class="fc-cancel mono" type="button" :disabled="busy" @click="emit('close')">{{ t('util.action.cancel') }}</button>
      </div>
    </div>
  </div>
</template>

<style scoped>
.fc-mask { position: fixed; inset: 0; z-index: 90; background: rgba(0, 0, 0, 0.5); display: flex; align-items: center; justify-content: center; padding: 16px; }
.fc { width: min(560px, 100%); max-height: 100%; overflow: auto; display: flex; flex-direction: column; gap: 12px; padding: 14px; background: var(--surface); border: 1px solid var(--line); border-top: 2px solid var(--accent); border-radius: var(--r-chip); box-shadow: 0 12px 40px rgba(0, 0, 0, 0.5); }
.fc-head { display: flex; flex-direction: column; gap: 4px; }
.fc-title { margin: 0; font-size: 12px; color: var(--accent); }
.fc-acts { display: flex; flex-wrap: wrap; border: 1px solid var(--line); border-radius: var(--r-chip); overflow: hidden; }
.fc-act { flex: 1 1 auto; padding: 7px 8px; font-size: 12px; color: var(--ink-3); background: transparent; border: 0; border-right: 1px solid var(--line); cursor: pointer; white-space: nowrap; }
.fc-act:last-child { border-right: 0; }
.fc-act.on { color: var(--ink); background: color-mix(in srgb, var(--accent) 18%, transparent); }
.fc-act:focus-visible, .fc-submit:focus-visible { outline: 2px solid var(--accent); outline-offset: -2px; }
.fc-body { display: flex; flex-direction: column; gap: 10px; }
.fc-field { display: flex; flex-direction: column; gap: 4px; font-size: 11px; color: var(--ink-3); }
.fc-in { width: 100%; box-sizing: border-box; padding: 6px 8px; color: var(--ink); background: var(--sunken); border: 1px solid var(--line); border-radius: var(--r-chip); font: inherit; font-size: 13px; }
.fc-in:focus { outline: none; border-color: var(--accent); }
.fc-hint { margin: 0; font-size: 11px; line-height: 1.5; color: var(--ink-3); }
.fc-pick { display: flex; flex-direction: column; gap: 8px; }
.fc-search { display: flex; gap: 8px; }
.fc-btn { flex: 0 0 auto; padding: 4px 12px; font-size: 12px; color: var(--ink); background: transparent; border: 1px solid var(--line); border-radius: var(--r-chip); cursor: pointer; }
.fc-btn:disabled { opacity: 0.5; cursor: not-allowed; }
.fc-list { list-style: none; margin: 0; padding: 0; max-height: 180px; overflow: auto; display: flex; flex-direction: column; gap: 4px; }
.fc-card { display: flex; width: 100%; text-align: left; gap: 8px; padding: 6px 10px; color: var(--ink-2); background: transparent; border: 1px solid var(--line); border-left: 3px solid var(--ink-3); border-radius: var(--r-chip); cursor: pointer; }
.fc-card.on, .fc-card:hover { border-color: var(--accent); color: var(--ink); }
.fc-card-main { display: flex; flex-direction: column; gap: 2px; min-width: 0; }
.fc-card-title { font-size: 13px; overflow-wrap: anywhere; }
.fc-card-hint { font-size: 11px; color: var(--ink-3); overflow-wrap: anywhere; }
.fc-notice { margin: 0; padding: 6px 10px; font-size: 12px; color: var(--ink-2); border: 1px solid var(--line); border-left: 3px solid var(--accent); border-radius: var(--r-chip); overflow-wrap: anywhere; }
.fc-err { margin: 0; padding: 6px 10px; font-size: 12px; color: var(--fail); border: 1px solid var(--fail); border-radius: var(--r-chip); overflow-wrap: anywhere; }
.fc-actions { display: flex; gap: 8px; }
.fc-submit, .fc-cancel { padding: 6px 16px; font-size: 12px; color: var(--ink); background: transparent; border: 1px solid var(--line); border-radius: var(--r-chip); cursor: pointer; }
.fc-submit { border-color: var(--accent); color: var(--accent); font-weight: 600; }
.fc-submit:disabled, .fc-cancel:disabled { opacity: 0.5; cursor: not-allowed; }
@media (max-width: 760px) {
  .fc-mask { align-items: flex-end; padding: 0; }
  .fc { width: 100%; border-radius: var(--r-chip) var(--r-chip) 0 0; padding-bottom: calc(14px + env(safe-area-inset-bottom, 0px)); }
  .fc-act { padding: 10px 8px; font-size: 13px; }
  .fc-in { font-size: 16px; }
  .fc-submit, .fc-cancel { padding: 10px 18px; font-size: 14px; }
}
</style>
