<script setup lang="ts">
// 设置 → 后台 Agent（gofer-sxfk）：服务端内置三类后台 agent（整理器 / 管家 / 交付核验）的只读状态页。
// 展示每类的启用状态、agent 与模型、今日运行与用量、活跃会话的轮数与上下文占比，以及「新开会话」按钮。
// 不编辑配置，也不中断正在进行的运行；数据来自 GET /v1/background-agents 与
// POST /v1/background-agents/{kind}/session/reset。
import { computed, onMounted, ref } from 'vue'
import {
  getBackgroundAgents,
  resetBackgroundAgentSession,
  type BackgroundAgentKind,
  type BackgroundAgentPolicy,
  type BackgroundAgentSession,
} from '../../api/backgroundAgents'
import { ApiError } from '../../api/client'
import { fmtDateTime } from '../../api/time'
import { t, te } from '../../i18n'
import { useWhoami } from '../../store/whoami'

const kinds = ref<BackgroundAgentKind[]>([])
const loading = ref(false)
const loaded = ref(false)
const denied = ref(false)
const error = ref('')
const resettingKind = ref('')
const noticeByKind = ref<Record<string, { ok: boolean; text: string }>>({})

const { can } = useWhoami()
const canReset = computed(() => can('settings.write'))

function errMsg(e: unknown): string {
  return e instanceof Error ? e.message : String(e)
}

async function load(): Promise<void> {
  loading.value = true
  error.value = ''
  try {
    const view = await getBackgroundAgents()
    kinds.value = view.kinds ?? []
    denied.value = false
    loaded.value = true
  } catch (e) {
    if (e instanceof ApiError && e.status === 403) {
      denied.value = true
      kinds.value = []
      return
    }
    error.value = errMsg(e)
  } finally {
    loading.value = false
  }
}

async function onReset(kind: string): Promise<void> {
  if (resettingKind.value) return
  resettingKind.value = kind
  delete noticeByKind.value[kind]
  try {
    const res = await resetBackgroundAgentSession(kind)
    kinds.value = kinds.value.map((k) => (k.kind === kind ? res.kind : k))
    noticeByKind.value = {
      ...noticeByKind.value,
      [kind]: { ok: true, text: t('settings.bgAgents.resetDone', { n: res.reset }) },
    }
  } catch (e) {
    noticeByKind.value = {
      ...noticeByKind.value,
      [kind]: { ok: false, text: t('settings.bgAgents.resetFailed', { error: errMsg(e) }) },
    }
  } finally {
    resettingKind.value = ''
  }
}

onMounted(() => {
  void load()
})

function kindTitle(kind: string): string {
  const key = `settings.bgAgents.kind.${kind}`
  return te(key) ? t(key) : kind
}

function kindDesc(kind: string): string {
  const key = `settings.bgAgents.kindDesc.${kind}`
  return te(key) ? t(key) : ''
}

function displayAgent(k: BackgroundAgentKind): string {
  if (k.agent) return k.agent
  const active = k.sessions.find((s) => s.agent)
  return active?.agent || '-'
}

function displayModel(k: BackgroundAgentKind): string {
  if (k.model) return k.model
  const active = k.sessions.find((s) => s.model)
  return active?.model || '-'
}

function fmtTokens(n: number): string {
  if (!n) return '0'
  if (n >= 1_000_000) return `${(n / 1_000_000).toFixed(2)}M`
  if (n >= 1_000) return `${(n / 1_000).toFixed(1)}k`
  return String(n)
}

function fmtCost(usd: number): string {
  if (!usd) return '$0.00'
  if (usd < 0.01) return `$${usd.toFixed(4)}`
  return `$${usd.toFixed(2)}`
}

function fmtAgeSec(sec: number): string {
  if (sec <= 0) return ''
  if (sec % 3600 === 0) return `${sec / 3600}h`
  if (sec % 60 === 0) return `${sec / 60}m`
  return `${sec}s`
}

function policySummary(p: BackgroundAgentPolicy): string {
  const parts: string[] = []
  if (p.max_runs > 0) parts.push(t('settings.bgAgents.policyRuns', { n: p.max_runs }))
  if (p.max_context_ratio > 0) {
    parts.push(t('settings.bgAgents.policyContext', { pct: Math.round(p.max_context_ratio * 100) }))
  }
  const age = fmtAgeSec(p.max_age_sec)
  if (age) parts.push(t('settings.bgAgents.policyAge', { age }))
  return parts.length ? parts.join(' · ') : '-'
}

function contextPct(s: BackgroundAgentSession): number | null {
  if (s.context_ratio == null || Number.isNaN(s.context_ratio)) return null
  return Math.max(0, Math.min(100, Math.round(s.context_ratio * 100)))
}

function contextDetail(s: BackgroundAgentSession): string {
  if (s.context_used_tokens != null && s.context_limit_tokens != null) {
    return `${fmtTokens(s.context_used_tokens)} / ${fmtTokens(s.context_limit_tokens)}`
  }
  return ''
}

function sessionTurns(s: BackgroundAgentSession, p: BackgroundAgentPolicy): string {
  return p.max_runs > 0 ? `${s.runs} / ${p.max_runs}` : String(s.runs)
}

function lastStatusTone(status?: string): string {
  if (!status) return ''
  if (status === 'ok' || status === 'done') return 'tag--ok'
  if (status === 'blocked' || status === 'timed_out') return 'tag--warn'
  return 'tag--off'
}
</script>

<template>
  <div class="bg-page">
    <header class="page-head">
      <div class="grow">
        <h1>{{ t('settings.bgAgents.title') }}</h1>
        <p class="sub">{{ t('settings.bgAgents.sub') }}</p>
      </div>
      <button
        class="btn"
        type="button"
        :disabled="loading || denied"
        data-testid="bg-agents-refresh"
        @click="load()"
      >
        {{ loading ? t('settings.bgAgents.refreshing') : t('act.refresh') }}
      </button>
    </header>

    <p v-if="denied" class="msg msg--err" data-testid="bg-agents-denied">
      {{ t('settings.bgAgents.denied') }}
    </p>

    <template v-else>
      <p v-if="error" class="msg msg--err" :title="error">
        {{ t('settings.bgAgents.failed', { error }) }}
      </p>

      <p v-if="loaded && kinds.length === 0" class="msg" data-testid="bg-agents-empty">
        {{ t('settings.bgAgents.empty') }}
      </p>

      <div v-if="kinds.length" class="bg-grid">
        <article
          v-for="k in kinds"
          :key="k.kind"
          class="bg-card"
          :data-kind="k.kind"
        >
          <div class="card-head">
            <div class="card-title-wrap">
              <div class="card-title-row">
                <h2 class="card-title">{{ kindTitle(k.kind) }}</h2>
                <span
                  v-if="k.enabled !== undefined"
                  class="tag"
                  :class="k.enabled ? 'tag--ok' : 'tag--off'"
                  :data-testid="`bg-enabled-${k.kind}`"
                >
                  {{ k.enabled ? t('settings.bgAgents.enabled') : t('settings.bgAgents.disabled') }}
                </span>
              </div>
              <p v-if="kindDesc(k.kind)" class="card-desc">{{ kindDesc(k.kind) }}</p>
            </div>

            <button
              v-if="canReset"
              class="btn btn--sm"
              type="button"
              :disabled="resettingKind === k.kind || k.sessions.length === 0"
              :title="k.sessions.length === 0 ? t('settings.bgAgents.resetNoSession') : t('settings.bgAgents.resetTip')"
              :data-testid="`bg-reset-${k.kind}`"
              @click="onReset(k.kind)"
            >
              {{ resettingKind === k.kind ? t('settings.bgAgents.resetting') : t('settings.bgAgents.resetBtn') }}
            </button>
          </div>

          <p
            v-if="noticeByKind[k.kind]"
            class="msg msg--inline"
            :class="noticeByKind[k.kind].ok ? 'msg--ok' : 'msg--err'"
            :data-testid="`bg-notice-${k.kind}`"
          >
            {{ noticeByKind[k.kind].text }}
          </p>

          <dl class="meta-grid">
            <div class="meta-item">
              <dt>{{ t('settings.bgAgents.field.agent') }}</dt>
              <dd class="mono">{{ displayAgent(k) }}</dd>
            </div>
            <div class="meta-item">
              <dt>{{ t('settings.bgAgents.field.model') }}</dt>
              <dd class="mono">{{ displayModel(k) }}</dd>
            </div>
            <div class="meta-item meta-item--wide">
              <dt>{{ t('settings.bgAgents.field.policy') }}</dt>
              <dd class="mono">{{ policySummary(k.policy) }}</dd>
            </div>
          </dl>

          <section class="block">
            <h3 class="block-title">{{ t('settings.bgAgents.today.title') }}</h3>
            <div class="stats-row">
              <div class="stat">
                <span class="stat-label">{{ t('settings.bgAgents.today.runs') }}</span>
                <span class="stat-val mono">{{ k.today.runs }}</span>
              </div>
              <div class="stat">
                <span class="stat-label">{{ t('settings.bgAgents.today.blocked') }}</span>
                <span class="stat-val mono" :class="{ 'val--warn': k.today.blocked > 0 }">
                  {{ k.today.blocked }}
                </span>
              </div>
              <div class="stat">
                <span class="stat-label">{{ t('settings.bgAgents.today.tokens') }}</span>
                <span
                  class="stat-val mono"
                  :title="`${k.today.input_tokens} / ${k.today.output_tokens}`"
                >
                  {{ fmtTokens(k.today.total_tokens) }}
                </span>
              </div>
              <div class="stat">
                <span class="stat-label">{{ t('settings.bgAgents.today.cost') }}</span>
                <span class="stat-val mono">{{ fmtCost(k.today.cost_usd) }}</span>
              </div>
            </div>

            <p v-if="k.today.runs > 0 && k.today.usage_runs < k.today.runs" class="hint">
              {{ t('settings.bgAgents.today.usagePartial', { reported: k.today.usage_runs, total: k.today.runs }) }}
            </p>

            <div v-if="k.today.last_at || k.today.last_status" class="last-run">
              <span class="last-label">{{ t('settings.bgAgents.today.last') }}</span>
              <span v-if="k.today.last_status" class="tag" :class="lastStatusTone(k.today.last_status)">
                {{ k.today.last_status }}
              </span>
              <span v-if="k.today.last_at" class="mono muted">{{ fmtDateTime(k.today.last_at) }}</span>
              <RouterLink
                v-if="k.today.last_job_id"
                class="mono job-link"
                :to="`/jobs/${k.today.last_job_id}`"
              >
                {{ k.today.last_job_id }}
              </RouterLink>
              <span v-if="k.today.last_error" class="err" :title="k.today.last_error">
                {{ k.today.last_error }}
              </span>
            </div>
          </section>

          <section class="block">
            <div class="block-head">
              <h3 class="block-title">{{ t('settings.bgAgents.sessions.title') }}</h3>
              <span class="mono muted">{{ k.sessions.length }}</span>
            </div>

            <p v-if="k.sessions.length === 0" class="hint" :data-testid="`bg-no-sessions-${k.kind}`">
              {{ t('settings.bgAgents.sessions.empty') }}
            </p>

            <ul v-else class="session-list">
              <li v-for="s in k.sessions" :key="s.id" class="session-row" :data-session="s.id">
                <div class="session-top">
                  <span class="mono session-scope">
                    {{ s.project || '-' }}<template v-if="s.agent"> · {{ s.agent }}</template><template v-if="s.model"> ({{ s.model }})</template>
                  </span>
                  <span class="mono muted">
                    {{ t('settings.bgAgents.sessions.turns', { n: sessionTurns(s, k.policy) }) }}
                  </span>
                </div>

                <div class="session-ctx">
                  <span class="ctx-label">{{ t('settings.bgAgents.sessions.context') }}</span>
                  <template v-if="contextPct(s) !== null">
                    <div class="ctx-bar" aria-hidden="true">
                      <div
                        class="ctx-fill"
                        :class="{ 'ctx-fill--high': (contextPct(s) ?? 0) >= 70 }"
                        :style="{ width: `${contextPct(s)}%` }"
                      />
                    </div>
                    <span class="mono ctx-val">{{ contextPct(s) }}%</span>
                    <span v-if="contextDetail(s)" class="mono muted">{{ contextDetail(s) }}</span>
                  </template>
                  <span v-else class="muted" :data-testid="`bg-ctx-unknown-${s.id}`">
                    {{ t('settings.bgAgents.sessions.contextUnknown') }}
                  </span>
                </div>

                <div class="session-foot">
                  <span class="mono muted">
                    {{ t('settings.bgAgents.sessions.lastUsed', { time: s.last_used_at ? fmtDateTime(s.last_used_at) : '-' }) }}
                  </span>
                  <RouterLink
                    v-if="s.last_job_id"
                    class="mono job-link"
                    :to="`/jobs/${s.last_job_id}`"
                  >
                    {{ s.last_job_id }}
                  </RouterLink>
                </div>
              </li>
            </ul>
          </section>
        </article>
      </div>
    </template>
  </div>
</template>

<style scoped>
.bg-page {
  min-width: 0;
  display: flex;
  flex-direction: column;
  gap: 14px;
}
.page-head {
  display: flex;
  align-items: flex-start;
  gap: 12px;
}
.page-head .grow {
  flex: 1;
  min-width: 0;
}
.page-head h1 {
  margin: 0 0 4px;
  font-size: var(--fs-xl);
  color: var(--ink);
}
.sub {
  margin: 0;
  font-size: var(--fs-sm);
  color: var(--ink-3);
}
.bg-grid {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(320px, 1fr));
  gap: 14px;
}
.bg-card {
  border: 1px solid var(--line);
  border-radius: var(--r-panel);
  background: var(--surface);
  padding: 14px 16px;
  display: flex;
  flex-direction: column;
  gap: 12px;
  min-width: 0;
}
.card-head {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 10px;
}
.card-title-wrap {
  min-width: 0;
  flex: 1;
}
.card-title-row {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
}
.card-title {
  margin: 0;
  font-size: var(--fs-md);
  color: var(--ink);
}
.card-desc {
  margin: 4px 0 0;
  font-size: var(--fs-xs);
  color: var(--ink-3);
}
.meta-grid {
  margin: 0;
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 8px 12px;
  padding: 8px 10px;
  border-radius: var(--r-ctl);
  background: var(--sunken);
}
.meta-item {
  min-width: 0;
}
.meta-item--wide {
  grid-column: 1 / -1;
}
.meta-item dt {
  font-size: var(--fs-xs);
  color: var(--ink-3);
  margin-bottom: 2px;
}
.meta-item dd {
  margin: 0;
  font-size: var(--fs-sm);
  color: var(--ink);
  overflow-wrap: anywhere;
}
.block {
  display: flex;
  flex-direction: column;
  gap: 8px;
  border-top: 1px solid var(--line);
  padding-top: 10px;
}
.block-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}
.block-title {
  margin: 0;
  font-size: var(--fs-xs);
  text-transform: uppercase;
  letter-spacing: 0.03em;
  color: var(--ink-3);
}
.stats-row {
  display: grid;
  grid-template-columns: repeat(4, minmax(0, 1fr));
  gap: 8px;
}
.stat {
  display: flex;
  flex-direction: column;
  gap: 2px;
  min-width: 0;
}
.stat-label {
  font-size: var(--fs-xs);
  color: var(--ink-3);
}
.stat-val {
  font-size: var(--fs-md);
  font-weight: 600;
  color: var(--ink);
}
.val--warn {
  color: var(--need);
}
.last-run {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
  font-size: var(--fs-xs);
}
.last-label {
  color: var(--ink-3);
}
.session-list {
  list-style: none;
  margin: 0;
  padding: 0;
  display: flex;
  flex-direction: column;
  gap: 8px;
}
.session-row {
  padding: 8px 10px;
  border: 1px solid var(--line);
  border-radius: var(--r-ctl);
  display: flex;
  flex-direction: column;
  gap: 6px;
  font-size: var(--fs-xs);
}
.session-top,
.session-foot {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
}
.session-scope {
  color: var(--ink);
  font-weight: 500;
  overflow-wrap: anywhere;
}
.session-ctx {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
}
.ctx-label {
  color: var(--ink-3);
}
.ctx-bar {
  flex: 1;
  min-width: 72px;
  max-width: 140px;
  height: 6px;
  border-radius: 999px;
  background: var(--sunken);
  overflow: hidden;
}
.ctx-fill {
  height: 100%;
  background: var(--accent);
}
.ctx-fill--high {
  background: var(--need);
}
.ctx-val {
  color: var(--ink);
}
.job-link {
  color: var(--accent);
}
.muted {
  color: var(--ink-3);
}
.hint {
  margin: 0;
  font-size: var(--fs-xs);
  color: var(--ink-3);
}
.err {
  color: var(--fail);
  word-break: break-word;
}
.tag {
  font-size: var(--fs-xs);
  border: 1px solid var(--line);
  border-radius: var(--r-chip);
  padding: 1px 6px;
  white-space: nowrap;
}
.tag--ok {
  color: var(--accent);
  border-color: var(--accent);
}
.tag--off {
  color: var(--fail);
  border-color: var(--fail);
}
.tag--warn {
  color: var(--need);
  border-color: var(--need);
}
.btn {
  border: 1px solid var(--line);
  border-radius: var(--r-ctl);
  padding: 6px 12px;
  font: inherit;
  font-size: var(--fs-sm);
  background: transparent;
  color: var(--ink);
  cursor: pointer;
  white-space: nowrap;
}
.btn--sm {
  padding: 4px 9px;
  font-size: var(--fs-xs);
}
.btn:hover:not(:disabled) {
  border-color: var(--accent);
  color: var(--accent);
}
.btn:disabled {
  opacity: 0.5;
  cursor: default;
}
.msg {
  margin: 0;
  border: 1px solid var(--line);
  border-radius: var(--r-ctl);
  padding: 10px 12px;
  font-size: var(--fs-sm);
  color: var(--ink-2);
}
.msg--inline {
  padding: 6px 10px;
  font-size: var(--fs-xs);
}
.msg--err {
  color: var(--fail);
  border-color: var(--fail);
}
.msg--ok {
  color: var(--accent);
  border-color: var(--accent);
}

@media (max-width: 760px) {
  .bg-grid {
    grid-template-columns: minmax(0, 1fr);
  }
  .stats-row {
    grid-template-columns: repeat(2, minmax(0, 1fr));
  }
}
</style>
