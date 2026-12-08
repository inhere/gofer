<script setup lang="ts">
// 「交给 agent」对话框（设计 2026-12-03-flows-page-phase2 §5）：打开时取当前步的任务书（可编辑），
// 底下一行补充说明追加在末尾；去向是新 job（agent 必选，模型 / runner / 超时可选）或交给会话
// （review 步不出现）。重复派发与 stale 由服务端判，这里按 409 的两种含义给出口。
// 与收集箱的 WorkDispatchDialog 不复用：那里的六种去向与流程无关；会话推荐行（targetRows）与
// 权限判断（canReplySession / dispatchVisibility）是同一份实现。
import { computed, onMounted, reactive, ref, watch } from 'vue'
import { getDispatchTargets, listAgentSessions } from '../api/client'
import { dispatchStage, getStageBrief } from '../api/stage'
import type { StageBrief } from '../api/stage'
import { getAgentsCached, getMetaCached } from '../api/metaCache'
import { acpThreadJobLink } from '../utils/acpThreads'
import { canReplySession, dispatchVisibility, targetRows } from '../utils/dispatch'
import { runnerOptionText } from '../utils/runnerDisplay'
import { projectRunnerOptions } from '../utils/runnerChoice'
import { useWhoami } from '../store/whoami'
import {
  briefRefreshAction,
  buildStageDispatchRequest,
  EMPTY_STAGE_DISPATCH_FORM,
  stageAgentOptions,
  stageDestinations,
  stageDispatchErrorView,
  stageWorktreeDefault,
  stageWorktreeOffered,
  type StageDispatchForm,
  type StageDispatchTo,
} from '../utils/stageDispatch'
import { stageStepLabel } from '../utils/stage'
import type { AgentSession, MetaAgent, MetaProject, MetaRunner } from '../api/types'
import { t } from '../i18n'

const props = defineProps<{
  workItemId: string
  step: string
  template?: string
  projectKey?: string
  // 调用方已经取到当前步的任务书时直接给（详情页本来就会取一份）：省一次请求，也只认这一份
  brief?: StageBrief | null
}>()
const emit = defineEmits<{
  (e: 'close'): void
  // done：派发成功——调用方刷新流程与时间线；text 是「已派给 job …」这类提示
  (e: 'done', text: string): void
  // stale：流程在别处变了，任务书已重新取；调用方刷新流程与时间线
  (e: 'stale'): void
}>()

const { whoami } = useWhoami()
const visible = computed(() => dispatchVisibility(whoami.value))

const brief = ref<StageBrief | null>(props.brief ?? null)
const loading = ref(!props.brief)
const form = reactive<StageDispatchForm>({
  ...EMPTY_STAGE_DISPATCH_FORM,
  text: props.brief?.text ?? '',
  worktree: stageWorktreeDefault(props.step, props.template ?? ''),
})
const busy = ref(false)
const error = ref('')
// 409 带 job_id：该步已有未结束的派发，勾「再派一个」才能重试
const busyJob = ref('')
const again = ref(false)

const agents = ref<MetaAgent[]>([])
const runners = ref<MetaRunner[]>([])
const projects = ref<MetaProject[]>([])
const sessions = ref<AgentSession[]>([])
const targets = ref<ReturnType<typeof targetRows>>([])
const targetsLoading = ref(true)

const destinations = computed(() => stageDestinations(props.step))
const showWorktree = computed(() => stageWorktreeOffered(props.step))
const project = computed(() => projects.value.find((p) => p.key === props.projectKey))
const agentOptions = computed(() => stageAgentOptions(agents.value, project.value))
const runnerOptions = computed(() => projectRunnerOptions(project.value, runners.value))
// 候选里的会话：能收信的（自己的，或有 session.reply.others）
const pickable = computed(() => sessions.value.filter((s) => s.state !== 'ended' && canReplySession(whoami.value, s)))
const rec = computed(() => targets.value.filter((r) => canReplySession(whoami.value, { caller_id: r.callerId })))
const stepLabel = computed(() => stageStepLabel(props.step))
const jobHref = computed(() => (busyJob.value ? acpThreadJobLink(busyJob.value) : ''))

function choose(to: StageDispatchTo): void {
  form.to = to
  error.value = ''
  busyJob.value = ''
  again.value = false
}

async function loadBrief(): Promise<void> {
  loading.value = true
  try {
    const b = await getStageBrief(props.workItemId, props.step)
    brief.value = b
    form.text = b.text
  } catch (e) {
    const v = stageDispatchErrorView(e)
    // 推不过去的那几种（409 stale / 403）：把服务端的说法摆出来，不静默空着
    error.value = v.text
    brief.value = null
    form.text = ''
  } finally {
    loading.value = false
  }
}

onMounted(() => {
  if (!props.brief) void loadBrief()
  void getAgentsCached()
    .then((r) => (agents.value = r.agents ?? []))
    .catch(() => {})
  void getMetaCached()
    .then((r) => {
      projects.value = r.projects ?? []
      runners.value = r.runners ?? []
    })
    .catch(() => {})
  if (!destinations.value.includes('session')) {
    targetsLoading.value = false
    return
  }
  void getDispatchTargets(props.workItemId)
    .then((r) => (targets.value = targetRows(r.targets)))
    .catch(() => (targets.value = []))
    .finally(() => (targetsLoading.value = false))
  void listAgentSessions({ all: true, limit: 100 })
    .then((r) => (sessions.value = r.sessions ?? []))
    .catch(() => {})
})

// 调用方重新取到任务书时：详情页每次刷新（工作项上任何变化，如会话活动、journal）都会重取一份，
// 流程没变时不能把用户正在改的文本冲掉——只有门禁指纹 expect 变了（流程真的变了）才换任务书；
// 用户已经改过文本时也不覆盖，改为提示「任务书已更新」，由用户点一下载入新版本。
const briefUpdated = ref(false)
watch(
  () => props.brief,
  (b) => {
    if (!b) return
    const action = briefRefreshAction(brief.value, form.text, b)
    loading.value = false
    brief.value = b
    if (action === 'keep') return
    busyJob.value = ''
    again.value = false
    if (action === 'notify') {
      briefUpdated.value = true
      return
    }
    form.text = b.text
    briefUpdated.value = false
  },
)

function useNewBrief(): void {
  if (brief.value) form.text = brief.value.text
  briefUpdated.value = false
}
// 步变了（流程在别处推进）：对话框对新的那一步不成立，直接关掉让详情页重新给按钮。
watch(
  () => props.step,
  () => {
    busyJob.value = ''
    again.value = false
    error.value = ''
    emit('close')
  },
)

async function submit(): Promise<void> {
  if (busy.value) return
  const built = buildStageDispatchRequest(props.step, brief.value?.expect ?? '', form, { again: again.value })
  if (!built.req) {
    error.value = built.error
    return
  }
  busy.value = true
  error.value = ''
  try {
    const res = await dispatchStage(props.workItemId, built.req)
    const text = res.job_id
      ? t('flows.dispatch.done.job', { job: res.job_id })
      : t('flows.dispatch.done.session', { session: res.session_id ?? form.sessionId })
    emit('done', text)
  } catch (e) {
    const v = stageDispatchErrorView(e)
    error.value = v.text
    busyJob.value = v.kind === 'busy' ? v.jobId : ''
    again.value = false
    if (v.kind === 'stale') {
      // 流程在别处变了：先让详情页重拉（它会带来新的任务书与步骤），没有调用方给的任务书时自己再取一次
      emit('stale')
      if (!props.brief) await loadBrief()
    }
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <div class="sd-mask" @click.self="emit('close')">
    <div class="sd" role="dialog" :aria-label="t('flows.dispatch.aria')" data-test="stage-dispatch-dlg" @keydown.esc="emit('close')">
      <header class="sd-head">
        <h4 class="sd-title mono">{{ t('flows.dispatch.title') }}</h4>
        <p class="sd-step mono" data-test="stage-dispatch-step">{{ t('flows.dispatch.step', { step: stepLabel }) }}</p>
      </header>

      <div v-if="destinations.length > 1" class="sd-acts mono" role="radiogroup" :aria-label="t('flows.dispatch.to')">
        <button
          v-for="to in destinations"
          :key="to"
          type="button"
          role="radio"
          class="sd-act"
          :class="{ on: form.to === to }"
          :aria-checked="form.to === to"
          :data-test="`stage-dispatch-to-${to}`"
          @click="choose(to)"
        >{{ t(`flows.dispatch.to.${to}`) }}</button>
      </div>

      <p v-if="loading" class="sd-hint mono">{{ t('flows.detail.loading') }}</p>
      <template v-else>
        <label class="sd-field mono">
          <span>{{ t('flows.dispatch.brief') }}</span>
          <textarea v-model="form.text" class="sd-in sd-brief mono" rows="10" data-test="stage-dispatch-text"></textarea>
        </label>
        <p v-if="briefUpdated" class="sd-hint mono" data-test="stage-dispatch-brief-updated">
          {{ t('flows.dispatch.briefUpdated') }}
          <button type="button" class="sd-link" data-test="stage-dispatch-use-new-brief" @click="useNewBrief">{{ t('flows.dispatch.useNewBrief') }}</button>
        </p>
        <p class="sd-hint mono">{{ t('flows.dispatch.briefHint') }}</p>
        <label class="sd-field mono">
          <span>{{ t('flows.dispatch.extra') }}</span>
          <input v-model="form.extra" class="sd-in mono" type="text" data-test="stage-dispatch-extra" />
        </label>

        <template v-if="form.to === 'job'">
          <label class="sd-field mono">
            <span>{{ t('flows.dispatch.agent') }}</span>
            <select v-model="form.agent" class="sd-in mono" data-test="stage-dispatch-agent">
              <option value="">{{ t('flows.dispatch.agentPick') }}</option>
              <option v-for="a in agentOptions" :key="a.key" :value="a.key">{{ a.key }}</option>
            </select>
          </label>
          <label class="sd-field mono">
            <span>{{ t('flows.dispatch.model') }}</span>
            <input v-model="form.model" class="sd-in mono" type="text" :placeholder="t('flows.dispatch.modelPlaceholder')" data-test="stage-dispatch-model" />
          </label>
          <label class="sd-field mono">
            <span>{{ t('flows.dispatch.runner') }}</span>
            <select v-model="form.runner" class="sd-in mono" data-test="stage-dispatch-runner">
              <option value="">{{ t('flows.dispatch.runnerDefault') }}</option>
              <option v-for="r in runnerOptions" :key="r.name" :value="r.name">{{ runnerOptionText(r) }}</option>
            </select>
          </label>
          <label class="sd-field mono">
            <span>{{ t('flows.dispatch.timeout') }}</span>
            <input v-model="form.timeoutSec" class="sd-in mono" type="number" min="1" data-test="stage-dispatch-timeout" />
          </label>
          <label v-if="showWorktree" class="sd-check mono">
            <input v-model="form.worktree" type="checkbox" data-test="stage-dispatch-worktree" />
            <span>{{ t('flows.dispatch.worktree') }}</span>
          </label>
          <p v-else class="sd-hint mono" data-test="stage-dispatch-worktree-hint">{{ t('flows.dispatch.worktreeHint') }}</p>
        </template>

        <template v-else>
          <p v-if="targetsLoading" class="sd-hint mono">{{ t('work.dispatch.finding') }}</p>
          <template v-else>
            <p v-if="rec.length" class="sd-hint mono">{{ t('flows.dispatch.recommend') }}</p>
            <p v-else class="sd-hint mono" data-test="stage-dispatch-no-rec">{{ t('flows.dispatch.noRec') }}</p>
            <ul v-if="rec.length" class="sd-rec">
              <li v-for="row in rec" :key="row.sessionId">
                <label class="sd-card" :class="{ on: form.sessionId === row.sessionId }" data-test="stage-dispatch-target">
                  <input v-model="form.sessionId" type="radio" name="sd-sid" :value="row.sessionId" />
                  <span class="sd-card-main">
                    <span class="sd-card-title">{{ row.title }}<span class="sd-agent mono">{{ row.agent }}</span><span v-if="row.project" class="sd-agent mono">{{ row.project }}</span></span>
                    <span v-if="row.topic" class="sd-topic">{{ row.topic }}<em v-if="row.topicInferred" class="sd-inf mono">{{ t('work.dispatch.inferred') }}</em></span>
                    <span class="sd-hits">
                      <span v-for="(h, i) in row.hits" :key="i" class="sd-hit mono" :class="{ 'sd-hit--inf': h.inferred }" data-test="stage-dispatch-hit">{{ h.text }}</span>
                      <span v-if="row.maybeOffline" class="sd-hit sd-hit--off mono" data-test="stage-dispatch-offline">{{ row.offlineLabel }}</span>
                    </span>
                  </span>
                </label>
              </li>
            </ul>
          </template>
          <label class="sd-field mono">
            <span>{{ t('flows.dispatch.orOtherSession') }}</span>
            <select v-model="form.sessionId" class="sd-in mono" data-test="stage-dispatch-session-pick">
              <option value="">{{ t('flows.dispatch.sessionPick') }}</option>
              <option v-for="s in pickable" :key="s.session_id" :value="s.session_id">
                {{ s.title || s.peer_name || s.session_id.slice(0, 8) }} · {{ s.agent }}<template v-if="s.project_key"> · {{ s.project_key }}</template>
              </option>
            </select>
          </label>
        </template>
      </template>

      <div v-if="busyJob" class="sd-busy" data-test="stage-dispatch-busy">
        <p class="sd-busy-text mono">{{ t('flows.dispatch.busy', { job: busyJob }) }}</p>
        <RouterLink class="sd-link mono" :to="jobHref" data-test="stage-dispatch-busy-job">{{ t('flows.dispatch.openJob') }}</RouterLink>
        <label class="sd-check mono">
          <input v-model="again" type="checkbox" data-test="stage-dispatch-again" />
          <span>{{ t('flows.dispatch.again') }}</span>
        </label>
        <p class="sd-hint mono">{{ t('flows.dispatch.againHint') }}</p>
      </div>

      <p v-if="error" class="sd-err mono" role="alert" data-test="stage-dispatch-error">{{ error }}</p>

      <div class="sd-actions">
        <button class="sd-submit mono" type="button" :disabled="busy || loading || !visible.job" data-test="stage-dispatch-submit" @click="submit">
          {{ busy ? t('flows.dispatch.working') : t('flows.dispatch.submit') }}
        </button>
        <button class="sd-cancel mono" type="button" :disabled="busy" @click="emit('close')">{{ t('util.action.cancel') }}</button>
      </div>
    </div>
  </div>
</template>

<style scoped>
.sd-mask { position: fixed; inset: 0; z-index: 90; background: rgba(0, 0, 0, 0.5); display: flex; align-items: center; justify-content: center; padding: 16px; }
.sd { width: min(600px, 100%); max-height: 100%; overflow: auto; display: flex; flex-direction: column; gap: 12px; padding: 14px; background: var(--surface); border: 1px solid var(--line); border-top: 2px solid var(--accent); border-radius: var(--r-chip); box-shadow: 0 12px 40px rgba(0, 0, 0, 0.5); }
.sd-head { display: flex; flex-direction: column; gap: 4px; }
.sd-title { margin: 0; font-size: 12px; color: var(--accent); }
.sd-step { margin: 0; font-size: 13px; color: var(--ink); }
.sd-acts { display: flex; flex-wrap: wrap; border: 1px solid var(--line); border-radius: var(--r-chip); overflow: hidden; }
.sd-act { flex: 1 1 auto; padding: 7px 8px; font-size: 12px; color: var(--ink-3); background: transparent; border: 0; border-right: 1px solid var(--line); cursor: pointer; white-space: nowrap; }
.sd-act:last-child { border-right: 0; }
.sd-act.on { color: var(--ink); background: color-mix(in srgb, var(--accent) 18%, transparent); }
.sd-act:focus-visible, .sd-submit:focus-visible { outline: 2px solid var(--accent); outline-offset: -2px; }
.sd-field { display: flex; flex-direction: column; gap: 4px; font-size: 11px; color: var(--ink-3); }
.sd-in { width: 100%; box-sizing: border-box; padding: 6px 8px; color: var(--ink); background: var(--sunken); border: 1px solid var(--line); border-radius: var(--r-chip); font: inherit; font-size: 13px; }
.sd-in:focus { outline: none; border-color: var(--accent); }
.sd-brief { min-height: 160px; resize: vertical; line-height: 1.5; }
.sd-link { background: none; border: 0; padding: 0; color: var(--accent, inherit); text-decoration: underline; cursor: pointer; font: inherit; }
.sd-hint { margin: 0; font-size: 11px; line-height: 1.5; color: var(--ink-3); }
.sd-check { display: flex; align-items: center; gap: 6px; font-size: 12px; color: var(--ink-2); }
.sd-rec { list-style: none; margin: 0; padding: 0; display: flex; flex-direction: column; gap: 6px; }
.sd-card { display: flex; gap: 8px; align-items: flex-start; padding: 8px 10px; border: 1px solid var(--line); border-left: 3px solid var(--ink-3); border-radius: var(--r-chip); cursor: pointer; }
.sd-card.on, .sd-card:hover { border-color: var(--accent); }
.sd-card input { margin-top: 3px; }
.sd-card-main { display: flex; flex-direction: column; gap: 4px; min-width: 0; }
.sd-card-title { font-size: 13px; color: var(--ink); overflow-wrap: anywhere; }
.sd-agent { margin-left: 8px; font-size: 11px; color: var(--ink-3); }
.sd-topic { font-size: 12px; color: var(--ink); opacity: 0.85; overflow-wrap: anywhere; }
.sd-inf { margin-left: 6px; font-style: normal; font-size: 10px; padding: 0 5px; color: var(--run); border: 1px dashed var(--run); border-radius: 8px; }
.sd-hits { display: flex; flex-wrap: wrap; gap: 4px; }
.sd-hit { font-size: 11px; padding: 0 7px; color: var(--accent); border: 1px solid var(--line); border-radius: 9px; overflow-wrap: anywhere; }
.sd-hit--inf { color: var(--run); border-style: dashed; border-color: var(--run); }
.sd-hit--off { color: var(--ink-3); }
.sd-busy { display: flex; flex-direction: column; gap: 6px; padding: 8px 10px; border: 1px solid var(--run); border-left: 3px solid var(--run); border-radius: var(--r-chip); }
.sd-busy-text { margin: 0; font-size: 12px; color: var(--run); }
.sd-link { font-size: 12px; color: var(--accent); }
.sd-err { margin: 0; padding: 6px 10px; font-size: 12px; color: var(--fail); border: 1px solid var(--fail); border-radius: var(--r-chip); overflow-wrap: anywhere; }
.sd-actions { display: flex; gap: 8px; }
.sd-submit, .sd-cancel { padding: 6px 16px; font-size: 12px; color: var(--ink); background: transparent; border: 1px solid var(--line); border-radius: var(--r-chip); cursor: pointer; text-decoration: none; }
.sd-submit { border-color: var(--accent); color: var(--accent); font-weight: 600; }
.sd-submit:disabled, .sd-cancel:disabled { opacity: 0.5; cursor: not-allowed; }
@media (max-width: 760px) {
  .sd-mask { align-items: flex-end; padding: 0; }
  .sd { width: 100%; border-radius: var(--r-chip) var(--r-chip) 0 0; padding-bottom: calc(14px + env(safe-area-inset-bottom, 0px)); }
  .sd-act { padding: 10px 8px; font-size: 13px; }
  .sd-in { font-size: 16px; }
  .sd-submit, .sd-cancel { padding: 10px 18px; font-size: 14px; }
}
</style>
