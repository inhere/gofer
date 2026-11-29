<script setup lang="ts">
// 团队列表顶部的「新建团队」（POST /v1/teams）：项目、团队名、说明、leader 座位、成员座位，
// 高级项（relay_mode 与三个阈值）收在默认收起的一栏里，留空不发、由服务端取默认值。
//
// 座位下拉列的是这个项目里本人的座位（与控制台的席位名册同一个接口）；里面可以直接「新建座位」
// ——那一个座位表单与工作台名册共用 components/seat/SeatFormDialog.vue，不写两份。新建的座位
// 建好后直接出现在下拉里并选中：还没选 leader 就当 leader，否则加为成员。
//
// 请求体的整理与校验在 teamCreate.ts；成功由页面刷新列表并跳到新团队页，失败在这里就地显示
// 服务端原话（403 没权限 / 409 名字或座位被占用）。
import { computed, ref, watch } from 'vue'
import { listProjects } from '../../api/client'
import { listSeats } from '../../api/seats'
import type { SeatView, TeamView } from '../../api/types'
import { t } from '../../i18n'
import { createTeamAction } from '../../store/team'
import Sheet from '../../ui/Sheet.vue'
import SearchSelect from '../../ui/SearchSelect.vue'
import type { SearchOption } from '../../ui/searchSelect'
import SeatFormDialog from '../seat/SeatFormDialog.vue'
import {
  buildTeamCreate,
  EMPTY_TEAM_CREATE,
  seatOptions,
  type RelayMode,
  type TeamCreateForm,
} from './teamCreate'

const props = withDefaults(defineProps<{ project?: string }>(), { project: '' })
const open = defineModel<boolean>({ default: false })
const emit = defineEmits<{ (e: 'created', team: TeamView): void }>()

const form = ref<TeamCreateForm>({ ...EMPTY_TEAM_CREATE, members: [] })
const projects = ref<string[]>([])
const seats = ref<SeatView[]>([])
const moreOpen = ref(false)
const seatOpen = ref(false)
const loadingSeats = ref(false)
const busy = ref(false)
const error = ref('')

const projectItems = computed<SearchOption[]>(() => projects.value.map((key) => ({ value: key, label: key })))
// leader 的候选是这个项目的全部座位；成员的候选去掉 leader（服务端也不允许 leader 兼成员）。
const leaderOptions = computed<SearchOption[]>(() => seatOptions(seats.value))
const memberOptions = computed<SearchOption[]>(() =>
  seatOptions(seats.value, new Set(form.value.leader ? [form.value.leader] : [])),
)
const relayModes = computed<Array<{ value: '' | RelayMode; label: string }>>(() => [
  { value: '', label: t('team.create.relayDefault') },
  { value: 'leader', label: 'leader' },
  { value: 'direct', label: 'direct' },
])

async function loadProjects(): Promise<void> {
  try {
    const resp = await listProjects()
    projects.value = resp.projects ?? []
  } catch {
    // 项目列不出来时表单仍然能提交（取消掉选择的下拉即可），错误在提交时由服务端说
  }
}

// seatsSeq 是座位请求的序号：换项目后旧请求的回包一律丢掉（免得选错项目的座位）。
let seatsSeq = 0

// loadSeats 读当前项目里本人的座位；读不到就当没有（下拉空着，提交时服务端会说 leader 不存在）。
async function loadSeats(): Promise<void> {
  const project = form.value.project.trim()
  if (!project) {
    seats.value = []
    return
  }
  const seq = ++seatsSeq
  loadingSeats.value = true
  try {
    const rows = await listSeats({ project })
    if (seq !== seatsSeq) return
    seats.value = rows
    // 换项目后旧的选择不再成立：leader 与成员里只留在新名单里的那些
    const ids = new Set(rows.map((seat) => seat.id))
    if (form.value.leader && !ids.has(form.value.leader)) form.value.leader = ''
    form.value.members = form.value.members.filter((id) => ids.has(id))
  } catch {
    if (seq === seatsSeq) seats.value = []
  } finally {
    if (seq === seatsSeq) loadingSeats.value = false
  }
}

// seatsSeq 的声明在 loadSeats 上面（换项目的序号）。
function toggleMember(id: string): void {
  const members = form.value.members
  form.value.members = members.includes(id) ? members.filter((m) => m !== id) : [...members, id]
}

// onSeatCreated：内嵌表单建好一个座位，把它并进当前项目的名单并选中（leader 空着就当 leader）。
// 团队还没选项目时，座位表单里选的第一个项目就定下团队的项目：之前的候选全部作废。
function onSeatCreated(seat: SeatView): void {
  if (!seat?.id) return
  const project = (seat.project_key ?? '').trim()
  if (project && project !== form.value.project) {
    form.value = { ...form.value, project, leader: '', members: [] }
    seats.value = [seat]
    form.value.leader = seat.id
    return
  }
  if (!seats.value.some((row) => row.id === seat.id)) seats.value = [...seats.value, seat]
  if (!form.value.leader) form.value.leader = seat.id
  else if (!form.value.members.includes(seat.id)) form.value.members = [...form.value.members, seat.id]
}

async function submit(): Promise<void> {
  if (busy.value) return
  const built = buildTeamCreate(form.value)
  if (!built.req) {
    error.value = built.errorKey ? t(built.errorKey) : ''
    return
  }
  busy.value = true
  error.value = ''
  try {
    const result = await createTeamAction(built.req)
    if (result.error || !result.team) {
      error.value = t('team.create.failed', { msg: result.error })
      return
    }
    emit('created', result.team)
    open.value = false
  } finally {
    busy.value = false
  }
}

watch(open, (value) => {
  if (!value) return
  form.value = { ...EMPTY_TEAM_CREATE, members: [], project: (props.project ?? '').trim() }
  seats.value = []
  moreOpen.value = false
  seatOpen.value = false
  error.value = ''
  void loadProjects()
  void loadSeats()
})

watch(
  () => form.value.project,
  () => {
    error.value = ''
    void loadSeats()
  },
)
</script>

<template>
  <Sheet v-model="open" :label="t('team.create.title')" sheet-id="team-create-sheet">
    <form class="tc-form" data-test="team-create-form" @submit.prevent="submit">
      <div class="tc-field">
        <span>{{ t('field.project') }}</span>
        <SearchSelect
          v-model="form.project"
          test-id="team-create-project"
          variant="field"
          :options="projectItems"
          :label="t('field.project')"
          :placeholder="t('field.project')"
          :empty-text="t('team.create.err.project')"
        />
      </div>
      <label class="tc-field">
        <span>{{ t('team.create.name') }}</span>
        <input
          v-model="form.name"
          type="text"
          :placeholder="t('team.create.namePlaceholder')"
          data-test="team-create-name"
        />
      </label>
      <label class="tc-field tc-field--wide">
        <span>{{ t('team.create.brief') }}</span>
        <textarea
          v-model="form.brief"
          rows="2"
          :placeholder="t('team.create.briefPlaceholder')"
          data-test="team-create-brief"
        />
      </label>

      <div class="tc-field">
        <span>{{ t('team.create.leader') }}</span>
        <SearchSelect
          v-model="form.leader"
          test-id="team-create-leader"
          variant="field"
          :options="leaderOptions"
          :label="t('team.create.leader')"
          :placeholder="t('team.create.leaderPlaceholder')"
          :loading="loadingSeats"
          :empty-text="t('team.create.membersEmpty')"
        />
      </div>

      <section class="tc-field tc-field--wide">
        <span>{{ t('team.create.members') }}</span>
        <p v-if="memberOptions.length === 0" class="tc-hint" data-test="team-create-no-seat">
          {{ t('team.create.membersEmpty') }}
        </p>
        <ul v-else class="tc-members" data-test="team-create-members">
          <li v-for="option in memberOptions" :key="option.value">
            <label class="tc-check">
              <input
                type="checkbox"
                :value="option.value"
                :checked="form.members.includes(option.value)"
                :data-test="`team-create-member-${option.label}`"
                @change="toggleMember(option.value)"
              />
              <span class="tc-check-name">{{ option.label }}</span>
              <span v-if="option.hint" class="tc-check-hint">{{ option.hint }}</span>
            </label>
          </li>
        </ul>
        <div class="tc-seat-row">
          <button class="tc-link" type="button" data-test="team-create-new-seat" @click="seatOpen = true">
            {{ t('team.create.newSeat') }}
          </button>
          <span class="tc-hint">{{ t('team.create.newSeatHint') }}</span>
        </div>
      </section>

      <button
        class="tc-more"
        type="button"
        :aria-expanded="moreOpen"
        data-test="team-create-more"
        @click="moreOpen = !moreOpen"
      >
        {{ moreOpen ? t('team.create.less') : t('team.create.more') }}
      </button>
      <template v-if="moreOpen">
        <label class="tc-field">
          <span>{{ t('team.create.relayMode') }}</span>
          <select v-model="form.relayMode" data-test="team-create-relay-mode">
            <option v-for="mode in relayModes" :key="mode.value" :value="mode.value">{{ mode.label }}</option>
          </select>
        </label>
        <label class="tc-field">
          <span>{{ t('team.create.roundLimit') }}</span>
          <input v-model="form.relayRoundLimit" type="text" inputmode="numeric" data-test="team-create-round-limit" />
        </label>
        <label class="tc-field">
          <span>{{ t('team.create.dailyLimit') }}</span>
          <input v-model="form.relayDailyLimit" type="text" inputmode="numeric" data-test="team-create-daily-limit" />
        </label>
        <label class="tc-field">
          <span>{{ t('team.create.mergeWindow') }}</span>
          <input v-model="form.mergeWindowSec" type="text" inputmode="numeric" data-test="team-create-merge-window" />
        </label>
        <p class="tc-hint tc-field--wide">{{ t('team.create.knobHint') }}</p>
      </template>

      <p v-if="error" class="tc-error" role="alert" data-test="team-create-error">{{ error }}</p>
      <div class="tc-actions">
        <button class="tc-cancel" type="button" :disabled="busy" @click="open = false">
          {{ t('team.create.cancel') }}
        </button>
        <button class="tc-submit" type="submit" :disabled="busy" data-test="team-create-submit">
          {{ busy ? t('team.create.creating') : t('team.create.submit') }}
        </button>
      </div>
    </form>

    <!-- 内嵌的座位表单：与工作台名册的「新建座位」是同一个组件 -->
    <SeatFormDialog v-model="seatOpen" :project="form.project" @created="onSeatCreated" />
  </Sheet>
</template>

<style scoped>
.tc-form {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: var(--s2) var(--s3);
  min-width: 0;
}
.tc-field {
  display: flex;
  flex-direction: column;
  gap: 4px;
  min-width: 0;
  color: var(--ink-3);
  font-size: var(--fs-xs);
}
.tc-field--wide {
  grid-column: span 2;
}
.tc-field input,
.tc-field select,
.tc-field textarea {
  min-width: 0;
  padding: 6px 7px;
  background: var(--surface-2);
  color: var(--ink);
  border: 1px solid var(--line);
  border-radius: var(--r-ctl);
  font: inherit;
  font-size: var(--fs-sm);
}
.tc-field textarea {
  resize: vertical;
}
.tc-field input:focus-visible,
.tc-field select:focus-visible,
.tc-field textarea:focus-visible {
  outline: 2px solid var(--focus);
  outline-offset: 0;
  border-color: var(--accent);
}
.tc-field :deep(.ss-trigger) {
  min-height: 32px;
  padding: 6px 7px;
  background: var(--surface-2);
  border-color: var(--line);
}
.tc-hint {
  margin: 0;
  color: var(--ink-3);
  font-size: var(--fs-xs);
  line-height: 1.4;
}
.tc-members {
  list-style: none;
  margin: 0;
  padding: 0;
  display: flex;
  flex-direction: column;
  gap: 2px;
  max-height: 220px;
  overflow-y: auto;
}
.tc-check {
  display: flex;
  align-items: baseline;
  gap: var(--s2);
  padding: 3px 0;
  color: var(--ink);
  font-size: var(--fs-sm);
  cursor: pointer;
}
.tc-check input {
  accent-color: var(--accent);
  margin: 0;
}
.tc-check-name {
  flex: none;
}
.tc-check-hint {
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  color: var(--ink-3);
  font-size: var(--fs-xs);
}
.tc-seat-row {
  display: flex;
  flex-wrap: wrap;
  align-items: baseline;
  gap: var(--s2);
  margin-top: 2px;
}
.tc-link {
  padding: 0;
  background: none;
  border: 0;
  color: var(--accent);
  font: inherit;
  font-size: var(--fs-xs);
  cursor: pointer;
}
.tc-link:hover {
  text-decoration: underline;
}
.tc-more {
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
.tc-error {
  grid-column: span 2;
  margin: 0;
  padding: 6px var(--s2);
  color: var(--fail);
  border: 1px solid var(--fail);
  border-radius: var(--r-ctl);
  font-size: var(--fs-sm);
  overflow-wrap: anywhere;
}
.tc-actions {
  grid-column: span 2;
  display: flex;
  justify-content: flex-end;
  gap: var(--s2);
}
.tc-cancel,
.tc-submit {
  min-height: 36px;
  padding: 0 var(--s3);
  border-radius: var(--r-ctl);
  font: inherit;
  font-size: var(--fs-sm);
  cursor: pointer;
}
.tc-cancel {
  background: transparent;
  color: var(--ink-2);
  border: 1px solid var(--line);
}
.tc-submit {
  background: var(--accent);
  color: var(--accent-ink);
  border: 1px solid var(--accent);
  font-weight: 600;
}
.tc-submit:disabled,
.tc-cancel:disabled {
  opacity: 0.45;
  cursor: default;
}
@media (max-width: 760px) {
  .tc-form {
    grid-template-columns: 1fr;
  }
  .tc-field--wide,
  .tc-error,
  .tc-actions,
  .tc-more {
    grid-column: span 1;
  }
  .tc-field input,
  .tc-field select,
  .tc-field textarea,
  .tc-cancel,
  .tc-submit {
    min-height: 40px;
    font-size: 16px;
  }
}
</style>
