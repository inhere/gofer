<script setup lang="ts">
// 新建座位表单（POST /v1/seats）：团队列表的「新建团队」与工作台「常驻会话」名册共用同一份，
// 不写两遍。外壳用 Sheet（Esc / 点遮罩关闭、焦点锁在里面），与其它表单对话框同一套。
//
// 项目可以外面定（团队对话框已经选了项目，这里只显示），也可以自己选（名册没有项目上下文）。
// 请求体的整理与必填校验在 seatForm.ts；这里只负责渲染、开关和把服务端错误就地显示。
import { computed, reactive, ref, watch } from 'vue'
import { listProjects } from '../../api/client'
import { createSeat } from '../../api/seats'
import type { SeatView } from '../../api/types'
import { t } from '../../i18n'
import SearchSelect from '../../ui/SearchSelect.vue'
import Sheet from '../../ui/Sheet.vue'
import type { SearchOption } from '../../ui/searchSelect'
import { buildSeatCreate, EMPTY_SEAT_FORM, type SeatForm } from './seatForm'

const props = withDefaults(defineProps<{ project?: string }>(), { project: '' })
const open = defineModel<boolean>({ default: false })
const emit = defineEmits<{ (e: 'created', seat: SeatView): void }>()

const form = reactive<SeatForm>({ ...EMPTY_SEAT_FORM })
const projects = ref<string[]>([])
const projectsError = ref('')
// 章程收到「更多选项」里：最常用的只有名字与用途。
const moreOpen = ref(false)
const busy = ref(false)
const error = ref('')

// fixedProject：外面已经定了项目，表单不再让选（团队对话框里建的座位必然属于团队的项目）。
const fixedProject = computed(() => (props.project ?? '').trim())
const projectItems = computed<SearchOption[]>(() => projects.value.map((key) => ({ value: key, label: key })))
// 座位类型：terminal 是终端里的会话，acp 是 gofer 拉起的 ACP 会话（团队 MCP 工具只在 ACP 会话里可用）。
const kindItems = computed<SearchOption[]>(() => [
  { value: 'terminal', label: t('seat.form.kindTerminal') },
  { value: 'acp', label: t('seat.form.kindAcp') },
])

async function loadProjects(): Promise<void> {
  try {
    const resp = await listProjects()
    projects.value = resp.projects ?? []
    projectsError.value = ''
  } catch (e) {
    projectsError.value = e instanceof Error ? e.message : String(e)
  }
}

watch(open, (value) => {
  if (!value) return
  Object.assign(form, EMPTY_SEAT_FORM, { project: fixedProject.value })
  moreOpen.value = false
  error.value = ''
  if (!fixedProject.value) void loadProjects()
})

async function submit(): Promise<void> {
  if (busy.value) return
  const built = buildSeatCreate({ ...form, project: fixedProject.value || form.project })
  if (!built.req) {
    error.value = built.errorKey ? t(built.errorKey) : ''
    return
  }
  busy.value = true
  error.value = ''
  try {
    const seat = await createSeat(built.req)
    emit('created', seat)
    open.value = false
  } catch (e) {
    error.value = t('seat.form.failed', { msg: e instanceof Error ? e.message : String(e) })
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <Sheet v-model="open" :label="t('seat.form.title')" sheet-id="seat-form-sheet">
    <form class="sf-form" data-test="seat-form" @submit.prevent="submit">
      <div v-if="fixedProject" class="sf-field sf-field--wide">
        <span>{{ t('seat.form.project') }}</span>
        <p class="sf-fixed mono" data-test="seat-form-project">{{ t('seat.form.projectFixed', { project: fixedProject }) }}</p>
      </div>
      <div v-else class="sf-field sf-field--wide">
        <span>{{ t('seat.form.project') }}</span>
        <SearchSelect
          v-model="form.project"
          test-id="seat-form-project-pick"
          variant="field"
          :options="projectItems"
          :label="t('seat.form.project')"
          :placeholder="t('seat.form.project')"
          :error="projectsError"
          :empty-text="t('team.create.err.project')"
        />
      </div>
      <label class="sf-field">
        <span>{{ t('seat.form.name') }}</span>
        <input
          v-model="form.name"
          type="text"
          :placeholder="t('seat.form.namePlaceholder')"
          data-test="seat-form-name"
        />
      </label>
      <label class="sf-field">
        <span>{{ t('seat.form.purpose') }}</span>
        <input
          v-model="form.purpose"
          type="text"
          :placeholder="t('seat.form.purposePlaceholder')"
          data-test="seat-form-purpose"
        />
      </label>
      <div class="sf-field">
        <span>{{ t('seat.form.kind') }}</span>
        <SearchSelect
          v-model="form.kind"
          test-id="seat-form-kind"
          variant="field"
          :options="kindItems"
          :label="t('seat.form.kind')"
          :placeholder="t('seat.form.kind')"
        />
      </div>
      <label class="sf-field">
        <span>{{ t('seat.form.agent') }}</span>
        <input
          v-model="form.agent"
          type="text"
          :placeholder="t('seat.form.agentPlaceholder')"
          data-test="seat-form-agent"
        />
      </label>
      <label class="sf-field">
        <span>{{ t('seat.form.relCwd') }}</span>
        <input
          v-model="form.relCwd"
          type="text"
          :placeholder="t('seat.form.relCwdPlaceholder')"
          data-test="seat-form-rel-cwd"
        />
      </label>
      <button
        class="sf-more"
        type="button"
        :aria-expanded="moreOpen"
        data-test="seat-form-more"
        @click="moreOpen = !moreOpen"
      >
        {{ moreOpen ? t('seat.form.less') : t('seat.form.more') }}
      </button>
      <label v-if="moreOpen" class="sf-field sf-field--wide">
        <span>{{ t('seat.form.charter') }}</span>
        <textarea
          v-model="form.charter"
          rows="4"
          :placeholder="t('seat.form.charterPlaceholder')"
          data-test="seat-form-charter"
        />
      </label>

      <p v-if="error" class="sf-error" role="alert" data-test="seat-form-error">{{ error }}</p>
      <div class="sf-actions">
        <button class="sf-cancel" type="button" :disabled="busy" @click="open = false">
          {{ t('seat.form.cancel') }}
        </button>
        <button class="sf-submit" type="submit" :disabled="busy" data-test="seat-form-submit">
          {{ busy ? t('seat.form.creating') : t('seat.form.create') }}
        </button>
      </div>
    </form>
  </Sheet>
</template>

<style scoped>
.sf-form {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: var(--s2) var(--s3);
  min-width: 0;
}
.sf-field {
  display: flex;
  flex-direction: column;
  gap: 4px;
  min-width: 0;
  color: var(--ink-3);
  font-size: var(--fs-xs);
}
.sf-field--wide {
  grid-column: span 2;
}
.sf-field input,
.sf-field textarea {
  min-width: 0;
  padding: 6px 7px;
  background: var(--surface-2);
  color: var(--ink);
  border: 1px solid var(--line);
  border-radius: var(--r-ctl);
  font: inherit;
  font-size: var(--fs-sm);
}
.sf-field textarea {
  resize: vertical;
}
.sf-field input:focus-visible,
.sf-field textarea:focus-visible {
  outline: 2px solid var(--focus);
  outline-offset: 0;
  border-color: var(--accent);
}
/* 可搜索的项目下拉（ui/SearchSelect）：与同栏的输入框同一套外观。 */
.sf-field :deep(.ss-trigger) {
  min-height: 32px;
  padding: 6px 7px;
  background: var(--surface-2);
  border-color: var(--line);
}
.sf-fixed {
  margin: 0;
  padding: 6px 0;
  color: var(--ink-2);
  font-size: var(--fs-sm);
}
.sf-more {
  grid-column: span 2;
  justify-self: start;
  padding: 2px 0;
  background: transparent;
  border: none;
  color: var(--accent);
  font: inherit;
  font-size: var(--fs-xs);
  cursor: pointer;
}
.sf-error {
  grid-column: span 2;
  margin: 0;
  padding: 6px var(--s2);
  color: var(--fail);
  border: 1px solid var(--fail);
  border-radius: var(--r-ctl);
  font-size: var(--fs-sm);
  overflow-wrap: anywhere;
}
.sf-actions {
  grid-column: span 2;
  display: flex;
  justify-content: flex-end;
  gap: var(--s2);
}
.sf-cancel,
.sf-submit {
  min-height: 36px;
  padding: 0 var(--s3);
  border-radius: var(--r-ctl);
  font: inherit;
  font-size: var(--fs-sm);
  cursor: pointer;
}
.sf-cancel {
  background: transparent;
  color: var(--ink-2);
  border: 1px solid var(--line);
}
.sf-submit {
  background: var(--accent);
  color: var(--accent-ink);
  border: 1px solid var(--accent);
  font-weight: 600;
}
.sf-submit:disabled,
.sf-cancel:disabled {
  opacity: 0.45;
  cursor: default;
}
@media (max-width: 760px) {
  .sf-form {
    grid-template-columns: 1fr;
  }
  .sf-field--wide,
  .sf-error,
  .sf-actions,
  .sf-more {
    grid-column: span 1;
  }
  .sf-field input,
  .sf-field textarea,
  .sf-cancel,
  .sf-submit {
    min-height: 40px;
    font-size: 16px;
  }
}
</style>
