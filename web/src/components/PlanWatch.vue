<script setup lang="ts">
// 计划观察期（`plan pause --until/--reason`）：页头一条「观察中 · 到 <日期> · <原因>」，以及
// 设置 / 修改 / 结束观察三个动作。文案与请求体在 utils/planWatch.ts，这里只管表单与交互。
// 只读用户（writeBlock 非空）只看横幅，不摆操作；done / archived 的计划也不摆。
import { computed, onMounted, onUnmounted, ref } from 'vue'
import type { Plan } from '../api/types'
import { planPause, planResume } from '../api/client'
import { t } from '../i18n'
import {
  pauseBody, planWatchDue, planWatchText, planWatching, watchDateInput,
  watchUntilFromDate,
} from '../utils/planWatch'

const props = defineProps<{ plan: Plan; writeBlock?: string }>()
const emit = defineEmits<{
  // toast 是成功后的 i18n key，由页面用它自己的浮层提示并整刷详情。
  (e: 'changed', toast: string): void
}>()

// 到没到期要看「现在」：页面本来就按 live topic 重刷，这里再挂一个分钟级节拍，到点后一两分钟
// 内自己从「观察中」翻成「观察期已到」。
const nowSec = ref(Math.floor(Date.now() / 1000))
let tick: number | null = null
onMounted(() => {
  tick = window.setInterval(() => {
    nowSec.value = Math.floor(Date.now() / 1000)
  }, 60_000)
})
onUnmounted(() => {
  if (tick != null) {
    window.clearInterval(tick)
  }
})

const watching = computed(() => planWatching(props.plan))
const due = computed(() => planWatchDue(props.plan, nowSec.value))
const text = computed(() => planWatchText(props.plan, nowSec.value))
const writeBlock = computed(() => props.writeBlock ?? '')
// 已完成 / 已归档的计划不再摆观察操作（横幅照旧显示，说明它为什么没在推进）。
const canAct = computed(
  () => !writeBlock.value && props.plan.status !== 'done' && props.plan.status !== 'archived',
)

const formOpen = ref(false)
const daysDraft = ref('')
const dateDraft = ref('')
const reasonDraft = ref('')
const saving = ref(false)
const error = ref('')
const DAYS_QUICK = [3, 7, 14]

// 修改时预填当前原因与日期；天数留空，由人按需改。
function openForm(): void {
  daysDraft.value = ''
  dateDraft.value = watchDateInput(props.plan.paused_until)
  reasonDraft.value = props.plan.paused_reason ?? ''
  error.value = ''
  formOpen.value = true
}

function closeForm(): void {
  formOpen.value = false
  error.value = ''
}

function pickDays(n: number): void {
  daysDraft.value = String(n)
  dateDraft.value = ''
}

function onDaysInput(): void {
  if (daysDraft.value.trim()) {
    dateDraft.value = ''
  }
}

function onDateInput(): void {
  if (dateDraft.value.trim()) {
    daysDraft.value = ''
  }
}

async function submit(): Promise<void> {
  if (saving.value) return
  const days = Number(daysDraft.value)
  const body = pauseBody({
    ...(daysDraft.value.trim() && Number.isFinite(days) && days > 0 ? { days } : {}),
    ...(dateDraft.value.trim() ? { until: watchUntilFromDate(dateDraft.value) } : {}),
    // 原因每次都发：留空 = 清掉旧的（服务端只认显式空串）。
    reason: reasonDraft.value.trim(),
  })
  if (!body || (!body.days && !body.until)) {
    error.value = t('plans.watch.needOne')
    return
  }
  saving.value = true
  error.value = ''
  try {
    await planPause(props.plan.plan_id, body)
    formOpen.value = false
    emit('changed', 'plans.watch.toast.pause')
  } catch (e) {
    error.value = e instanceof Error ? e.message : String(e)
  } finally {
    saving.value = false
  }
}

// 「结束观察并继续」= resume：服务端一并清掉原因与到期时间并按依赖继续推进。
async function endWatch(): Promise<void> {
  if (saving.value) return
  saving.value = true
  error.value = ''
  try {
    await planResume(props.plan.plan_id)
    formOpen.value = false
    emit('changed', 'plans.watch.toast.resume')
  } catch (e) {
    error.value = e instanceof Error ? e.message : String(e)
  } finally {
    saving.value = false
  }
}
</script>

<template>
  <section v-if="watching || canAct" class="plan-watch" :class="{ 'plan-watch--due': due }" data-test="plan-watch">
    <p v-if="watching" class="pw-line mono" :class="{ 'pw-line--due': due }" data-test="plan-watch-text">{{ text }}</p>
    <div v-if="canAct && !formOpen" class="pw-actions">
      <button
        v-if="!watching"
        class="status-action"
        type="button"
        data-test="plan-watch-set"
        :title="t('plans.watch.hint')"
        @click="openForm"
      >{{ t('plans.watch.set') }}</button>
      <template v-else>
        <button class="status-action" type="button" data-test="plan-watch-edit" @click="openForm">
          {{ t('plans.watch.edit') }}
        </button>
        <button
          class="status-action"
          type="button"
          data-test="plan-watch-end"
          :disabled="saving"
          @click="endWatch"
        >{{ t('plans.watch.end') }}</button>
      </template>
    </div>
    <form v-if="canAct && formOpen" class="pw-form mono" data-test="plan-watch-form" @submit.prevent="submit">
      <label class="pw-field">
        <span class="pw-label">{{ t('plans.watch.days') }}</span>
        <input
          v-model="daysDraft"
          class="pw-input"
          type="number"
          min="1"
          max="3650"
          inputmode="numeric"
          data-test="plan-watch-days"
          @input="onDaysInput"
        />
      </label>
      <span class="pw-quick">
        <span class="pw-label">{{ t('plans.watch.daysQuick') }}</span>
        <button
          v-for="n in DAYS_QUICK"
          :key="n"
          class="pw-quick-btn"
          type="button"
          :class="{ 'pw-quick-btn--on': daysDraft === String(n) }"
          :data-test="`plan-watch-quick-${n}`"
          @click="pickDays(n)"
        >{{ n }}</button>
      </span>
      <label class="pw-field">
        <span class="pw-label">{{ t('plans.watch.date') }}</span>
        <input
          v-model="dateDraft"
          class="pw-input"
          type="date"
          data-test="plan-watch-date"
          @input="onDateInput"
        />
      </label>
      <label class="pw-field pw-field--reason">
        <span class="pw-label">{{ t('plans.watch.reasonPlaceholder') }}</span>
        <input v-model="reasonDraft" class="pw-input" data-test="plan-watch-reason" />
      </label>
      <button class="status-action" type="submit" :disabled="saving" data-test="plan-watch-submit">
        {{ saving ? t('plans.watch.saving') : t('plans.watch.submit') }}
      </button>
      <button class="status-action" type="button" :disabled="saving" @click="closeForm">
        {{ t('plans.watch.cancel') }}
      </button>
    </form>
    <p v-if="error" class="pw-error mono" data-test="plan-watch-error">{{ error }}</p>
  </section>
</template>

<style scoped>
.plan-watch {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px 10px;
  padding: 6px 10px;
  margin: 6px 0 10px;
  border: 1px solid var(--line);
  border-left: 3px solid var(--time);
  border-radius: var(--r-chip);
  background: color-mix(in srgb, var(--surface) 70%, transparent);
  font-size: 12px;
}
/* 到期 = 要人决定：换成告警色，与「等我」里的同一句话一致。 */
.plan-watch--due {
  border-left-color: var(--fail);
}
.pw-line {
  margin: 0;
  color: var(--time);
  word-break: break-word;
}
.pw-line--due {
  color: var(--fail);
  font-weight: 600;
}
.pw-actions {
  display: inline-flex;
  flex-wrap: wrap;
  gap: 6px;
  margin-left: auto;
}
.pw-form {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px 10px;
  flex: 1 1 100%;
}
.pw-field {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  color: var(--ink-3);
}
.pw-field--reason {
  flex: 1 1 220px;
  min-width: 160px;
}
.pw-label {
  font-size: 11px;
  color: var(--ink-3);
  white-space: nowrap;
}
.pw-input {
  min-height: 26px;
  min-width: 90px;
  padding: 2px 6px;
  color: var(--ink);
  background: var(--surface);
  border: 1px solid var(--line);
  border-radius: var(--r-chip);
  font-size: 12px;
}
.pw-field--reason .pw-input {
  width: 100%;
  min-width: 0;
}
.pw-input:focus {
  border-color: var(--accent);
  outline: none;
}
.pw-quick {
  display: inline-flex;
  align-items: center;
  gap: 4px;
}
.pw-quick-btn {
  min-width: 26px;
  padding: 2px 6px;
  color: var(--ink-2);
  background: transparent;
  border: 1px solid var(--line);
  border-radius: var(--r-chip);
  font-size: 12px;
  cursor: pointer;
}
.pw-quick-btn--on {
  color: var(--accent);
  border-color: var(--accent);
}
.pw-error {
  flex: 1 1 100%;
  margin: 0;
  color: var(--fail);
  font-size: 12px;
  word-break: break-word;
}
@media (max-width: 760px) {
  .pw-actions {
    margin-left: 0;
  }
  .pw-field,
  .pw-field--reason {
    flex: 1 1 140px;
  }
}
</style>
