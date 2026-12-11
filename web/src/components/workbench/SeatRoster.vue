<script setup lang="ts">
// 工作台侧栏的「常驻会话」名册（计划 T5）：按项目分组，每行名字 / 用途 / 状态点 / 未读点，
// 行菜单是「在终端继续」「打开线程」「编辑」「归档」。
//
// 只渲染传进来的分组（分组与排序在 seatRoster.ts 的 groupSeats 里定，顺序只由名字决定），
// 取数在 SeatRosterPanel.vue。动作走 seatActions.ts，接口同样由父组件给。
import { computed, nextTick, ref, watch } from 'vue'
import { RouterLink, useRouter } from 'vue-router'
import type { SeatHistory, SeatPatch, SeatOpenPlan, SeatView, TeamView } from '../../api/types'
import { t } from '../../i18n'
import Icon from '../../ui/Icon.vue'
import { ChevronDown, ChevronRight, Copy, Ellipsis, Plus, Users } from '@lucide/vue'
import { formatDateTime } from '../../utils/format'
import { copyText } from '../../utils/sessionMessaging'
import {
  charterBySession,
  charterHistoryRows,
  detectShell,
  groupSeatsByTeam,
  seatCommand,
  seatDot,
  seatRefLabel,
  seatThreadID,
  seatTopicOf,
  type SeatDot,
  type SeatHistoryRow,
  type SeatProjectTeamGroup,
  type SeatShell,
} from './seatRoster'
import { archiveSeat, continueInTerminal, saveSeatEdit, type ContinueResult } from './seatActions'
import StageBadge from './StageBadge.vue'
import { teamLink } from '../../utils/team'

const props = defineProps<{
  seats: SeatView[]
  // 团队（计划 2026-11-26 §2.6）：属于某团队的座位在项目组内再按团队分组，组标题是团队名、可点进
  // 团队页；不属于任何团队的座位照旧直接列在项目下。不给时与以前完全一致。
  teams?: TeamView[]
  // 项目筛选（与侧栏的 ProjectFilter 同一值；空 = 全部）
  project?: string
  // 要定位并高亮的那一行（工作台 ?seat=）：名册展开、滚到它、行上打高亮
  highlight?: string
  // 「等我」快照里出现的 seat 主体 key（useWaiting）
  waitingKeys: string[]
  fetchOpenPlan: (seatID: string) => Promise<SeatOpenPlan>
  patchSeat: (seatID: string, patch: SeatPatch) => Promise<SeatView>
  // 编辑弹窗里的章程历史（GET /v1/seats/{id}/history）
  fetchHistory: (seatID: string) => Promise<SeatHistory>
  // 标题旁的「新建座位」（父组件弹座位表单）：建好的座位重新拉名册就出现。
  canCreate?: boolean
  // 坐在里面的会话的主题（会话 id → 主题一句话；GET /v1/seats 不带它，由取数层另拉）。
  // 缺省 / 查不到就不显示主题那一行，名册行回到两行。
  topics?: Record<string, string>
}>()

const emit = defineEmits<{
  (e: 'refresh'): void
  // 点「新建座位」：表单在父组件里（与团队对话框共用同一个）
  (e: 'create'): void
}>()

const router = useRouter()
const open = ref(true)
// 名册行：团队标题行与本组的座位行同一串（顺序固定：团队按名字、组内按名字）。
type RosterRow =
  | { kind: 'team'; teamID: string; name: string }
  | { kind: 'seat'; seat: SeatView; inTeam: boolean }
const groups = computed<SeatProjectTeamGroup[]>(() =>
  groupSeatsByTeam(props.seats, props.teams ?? [], { project: props.project || undefined }),
)
const total = computed(() =>
  groups.value.reduce((n, g) => n + g.seats.length + g.teams.reduce((m, team) => m + team.seats.length, 0), 0),
)

function rowsOf(group: SeatProjectTeamGroup): RosterRow[] {
  const rows: RosterRow[] = []
  for (const team of group.teams) {
    rows.push({ kind: 'team', teamID: team.team_id, name: team.team_name })
    for (const seat of team.seats) rows.push({ kind: 'seat', seat, inTeam: true })
  }
  for (const seat of group.seats) rows.push({ kind: 'seat', seat, inTeam: false })
  return rows
}

function rowKey(row: RosterRow): string {
  return row.kind === 'team' ? `team:${row.teamID}` : row.seat.id
}

// 当前打开行菜单的座位 id；空 = 菜单都关着（一次只开一个）。
const menuSeatID = ref('')
const editing = ref<SeatView | null>(null)
const draftPurpose = ref('')
const draftCharter = ref('')
// 章程历史：弹窗打开时拉一次；loading / error 只影响历史那一节，不影响编辑本身。
const history = ref<SeatHistoryRow[]>([])
const historyLoading = ref(false)
const historyError = ref('')
// 展开了完整正文的那一条（0 = 全部折着）
const historyOpenID = ref(0)
const continuing = ref<{ seat: SeatView; result: ContinueResult } | null>(null)
const archiving = ref('')
const busy = ref(false)
const notice = ref('')

const shell = ref<SeatShell>(detectShell(typeof navigator === 'undefined' ? '' : navigator.userAgent))

// 定位（?seat=<id>）：展开名册、把那一行滚进视野并打上高亮（样式与侧栏会话的选中行同一套）。
// 行元素按座位 id 记下来，滚动不用 querySelector 拼选择器。
const focusID = ref('')
const rowEls = new Map<string, HTMLElement>()

function setRowEl(seatID: string, el: unknown): void {
  if (el && typeof el === 'object' && 'scrollIntoView' in el) rowEls.set(seatID, el as HTMLElement)
  else rowEls.delete(seatID)
}

function scrollToSeat(seatID: string): void {
  rowEls.get(seatID)?.scrollIntoView?.({ block: 'nearest' })
}

watch(
  () => props.highlight,
  (value) => {
    focusID.value = value ?? ''
    if (!focusID.value) return
    open.value = true
    void nextTick(() => scrollToSeat(focusID.value))
  },
  { immediate: true },
)

// dot 按「等我」快照算（实时的那一份），seat 自己的 waiting 字段也算。
function dot(seat: SeatView): SeatDot {
  return seatDot(seat, new Set(props.waitingKeys))
}

function toggleMenu(seat: SeatView): void {
  menuSeatID.value = menuSeatID.value === seat.id ? '' : seat.id
  archiving.value = ''
  notice.value = ''
}

function openThread(seat: SeatView): void {
  menuSeatID.value = ''
  // 定位高亮是「它在这儿」的一次性提示：点开某一行之后不再挂在那一行上
  focusID.value = ''
  // ACP 位置以 open-plan 给的线程为准（会话重启过时 seat 行上的可能还没刷新）；
  // 终端位置直接由 seat 自己给出 r:<sid>。
  const thread = seatThreadID(seat)
  if (thread) {
    openRoute(thread)
    return
  }
  if (seat.kind !== 'acp') return
  void props
    .fetchOpenPlan(seat.id)
    .then((plan) => { if (plan.thread_id) openRoute(plan.thread_id) })
    .catch(() => { notice.value = t('workbench.seat.reason.unknown') })
}

// 与「等我」弹卡同一条深链：工作台自己定位并补拉打开的线程。
function openRoute(thread: string): void {
  void router.push({ path: '/workbench', query: { thread } })
}

// openPlanThread 是「在终端继续」弹窗里的「打开线程」（ACP 位置没有可复制的命令时）。
function openPlanThread(): void {
  const thread = continuing.value?.result.threadID ?? ''
  continuing.value = null
  if (thread) openRoute(thread)
}

async function continueHere(seat: SeatView): Promise<void> {
  menuSeatID.value = ''
  busy.value = true
  try {
    const result = await continueInTerminal(
      { fetchOpenPlan: props.fetchOpenPlan, copy: copyText, shell: shell.value },
      seat.id,
    )
    continuing.value = { seat, result }
  } catch (e) {
    notice.value = e instanceof Error ? e.message : String(e)
  } finally {
    busy.value = false
  }
}

function startEdit(seat: SeatView): void {
  menuSeatID.value = ''
  editing.value = seat
  draftPurpose.value = seat.purpose ?? ''
  draftCharter.value = seat.charter ?? ''
  void loadHistory(seat.id)
}

// loadHistory 拉这个位置的章程历史（最近的在上）。拉不到不挡编辑，只在历史那一节写一句原因。
async function loadHistory(seatID: string): Promise<void> {
  history.value = []
  historyError.value = ''
  historyOpenID.value = 0
  historyLoading.value = true
  try {
    const got = await props.fetchHistory(seatID)
    // 拉的过程中把人已经在编辑的位置换掉了：这份结果不要
    if (editing.value?.id === seatID) history.value = charterHistoryRows(got?.charter)
  } catch (e) {
    if (editing.value?.id === seatID) historyError.value = e instanceof Error ? e.message : String(e)
  } finally {
    historyLoading.value = false
  }
}

function toggleHistory(id: number): void {
  historyOpenID.value = historyOpenID.value === id ? 0 : id
}

// historyAuthor 是历史行的作者：本人（user）或从哪个会话里改的。
function historyAuthor(by: string): string {
  const sid = charterBySession(by)
  return sid ? t('workbench.seat.historyBySession', { sid }) : t('workbench.seat.historyByUser')
}

async function saveEdit(): Promise<void> {
  const seat = editing.value
  if (!seat) return
  busy.value = true
  try {
    const patch = saveSeatEdit({ patchSeat: props.patchSeat }, seat, {
      purpose: draftPurpose.value,
      charter: draftCharter.value,
    })
    if (patch) await patch
    editing.value = null
    emit('refresh')
  } catch (e) {
    notice.value = e instanceof Error ? e.message : String(e)
  } finally {
    busy.value = false
  }
}

async function confirmArchive(seat: SeatView): Promise<void> {
  busy.value = true
  try {
    await archiveSeat({ patchSeat: props.patchSeat }, seat.id)
    archiving.value = ''
    menuSeatID.value = ''
    emit('refresh')
  } catch (e) {
    notice.value = e instanceof Error ? e.message : String(e)
  } finally {
    busy.value = false
  }
}

async function copyCommand(): Promise<void> {
  const text = continuing.value?.result.command.command ?? ''
  if (!text) return
  const ok = await copyText(text)
  if (continuing.value) continuing.value.result.copied = ok
}

function switchShell(): void {
  if (!continuing.value) return
  shell.value = shell.value === 'sh' ? 'powershell' : 'sh'
  // 换写法不用再问一次服务端：open-plan 两种命令都带回来了。
  const next = seatCommand(continuing.value.result.plan, shell.value)
  if (next.command) continuing.value.result.command = next
}

function reasonText(reason: string): string {
  return reason ? t(`workbench.seat.reason.${reason}`) : ''
}

// topicOf 是行上第二行显示的主题（由取数层从会话列表里按会话 id 补；GET /v1/seats 不含它）。
// 没有主题时返回空串，那一行就不渲染，名册行回到两行。
function topicOf(seat: SeatView): string {
  return seatTopicOf(seat, props.topics)
}
</script>

<template>
  <section v-if="total > 0 || canCreate" class="seat-roster" data-test="seat-roster">
    <div class="seat-head-row">
      <button class="group-head seat-head" type="button" :aria-expanded="open" @click="open = !open">
        <Icon class="caret" :icon="open ? ChevronDown : ChevronRight" size="sm" />
        <span class="group-name">{{ t('workbench.seat.title') }}</span>
        <span class="group-count">{{ total }}</span>
      </button>
      <button
        v-if="canCreate"
        class="seat-create"
        type="button"
        :title="t('seat.form.new')"
        :aria-label="t('seat.form.new')"
        data-test="seat-create"
        @click="emit('create')"
      >
        <Icon :icon="Plus" size="sm" />
      </button>
    </div>
    <template v-if="open">
      <div v-for="group in groups" :key="group.project_key" class="seat-group" :data-project="group.project_key">
        <p class="seat-project">{{ group.project_key }}</p>
        <template v-for="row in rowsOf(group)" :key="rowKey(row)">
          <!-- 团队标题行：组内属于同一个团队的座位排在它下面，点标题进团队页 -->
          <RouterLink
            v-if="row.kind === 'team'"
            class="seat-team"
            :to="teamLink(row.teamID)"
            :data-team="row.teamID"
            :data-test="`seat-team-${row.name}`"
          >
            <Icon :icon="Users" size="sm" />
            <span class="seat-team-name">{{ row.name }}</span>
            <Icon class="seat-team-go" :icon="ChevronRight" size="sm" />
          </RouterLink>
          <div
            v-else
            :ref="(el) => setRowEl(row.seat.id, el)"
            class="seat-row"
            :class="{
              'seat-row--open': menuSeatID === row.seat.id,
              'seat-row--focus': focusID === row.seat.id,
              'seat-row--team': row.inTeam,
            }"
          >
            <button class="seat" type="button" :data-test="`seat-row-${row.seat.name}`" @click="openThread(row.seat)">
              <span class="lead">
                <span class="dot" :data-state="dot(row.seat)" :title="t(`workbench.seat.dot.${dot(row.seat)}`)" aria-hidden="true" />
                <!-- 坐在里面的会话正走着的流程步；没有 stage（空位 / 没开流程）时不显示 -->
                <StageBadge v-if="row.seat.stage" :thread-id="seatThreadID(row.seat)" :brief="row.seat.stage" plain />
              </span>
              <span class="nm" :title="row.seat.name">{{ row.seat.name }}</span>
              <span v-if="row.seat.unread" class="unread" :title="t('workbench.seat.unread')" aria-hidden="true">●</span>
              <!-- 坐在里面的会话有主题时多一行（名字 / 主题 / 用途与引用）；没有就是两行 -->
              <span v-if="topicOf(row.seat)" class="topic" :title="topicOf(row.seat)">{{ topicOf(row.seat) }}</span>
              <span class="meta">
                <span class="use">{{ row.seat.purpose || t('workbench.seat.noPurpose') }}</span>
                <span v-if="seatRefLabel(row.seat)" class="ref">{{ seatRefLabel(row.seat) }}</span>
              </span>
            </button>
            <button
              class="menu-btn"
              type="button"
              :aria-label="t('workbench.seat.menu')"
              :aria-expanded="menuSeatID === row.seat.id"
              :data-test="`seat-menu-${row.seat.name}`"
              @click.stop="toggleMenu(row.seat)"
            >
              <Icon :icon="Ellipsis" size="sm" />
            </button>
            <div v-if="menuSeatID === row.seat.id" class="seat-menu" role="menu">
              <button class="menu-item" type="button" role="menuitem" :disabled="busy" @click="continueHere(row.seat)">
                {{ t('workbench.seat.continue') }}
              </button>
              <button
                class="menu-item"
                type="button"
                role="menuitem"
                :disabled="!seatThreadID(row.seat)"
                @click="openThread(row.seat)"
              >
                {{ t('workbench.seat.openThread') }}
              </button>
              <button class="menu-item" type="button" role="menuitem" @click="startEdit(row.seat)">
                {{ t('workbench.seat.edit') }}
              </button>
              <template v-if="archiving === row.seat.id">
                <span class="menu-note">{{ t('workbench.seat.archiveConfirm') }}</span>
                <button class="menu-item danger" type="button" role="menuitem" :disabled="busy" @click="confirmArchive(row.seat)">
                  {{ t('workbench.seat.archiveYes') }}
                </button>
                <button class="menu-item" type="button" role="menuitem" @click="archiving = ''">
                  {{ t('workbench.seat.cancel') }}
                </button>
              </template>
              <button v-else class="menu-item" type="button" role="menuitem" @click="archiving = row.seat.id">
                {{ t('workbench.seat.archive') }}
              </button>
            </div>
          </div>
        </template>
      </div>
    </template>

    <p v-if="notice" class="seat-notice">{{ notice }}</p>

    <!-- 在终端继续：命令、在哪台机器 / 哪个目录里敲；不能续时说原因 -->
    <div v-if="continuing" class="seat-sheet" role="dialog" data-test="seat-continue">
      <p class="sheet-title">{{ t('workbench.seat.continueTitle', { name: continuing.seat.name }) }}</p>
      <p v-if="continuing.result.runner" class="sheet-line">
        {{ t('workbench.seat.runner', { name: continuing.result.runner }) }}
      </p>
      <p v-if="continuing.result.cwd" class="sheet-line mono">{{ continuing.result.cwd }}</p>
      <p v-if="continuing.result.alive" class="sheet-warn">{{ t('workbench.seat.alive') }}</p>
      <p v-if="continuing.result.kind === 'acp'" class="sheet-line">{{ t('workbench.seat.acpNote') }}</p>
      <template v-if="continuing.result.command.command">
        <pre class="seat-cmd" data-test="seat-command">{{ continuing.result.command.command }}</pre>
        <div class="sheet-actions">
          <button class="btn sm" type="button" @click="switchShell">{{ t('workbench.seat.switchShell') }}</button>
          <button class="btn sm" type="button" data-test="seat-copy" @click="copyCommand">
            <Icon :icon="Copy" size="sm" />
            {{ continuing.result.copied ? t('workbench.seat.copied') : t('workbench.seat.copy') }}
          </button>
          <button class="btn sm" type="button" @click="continuing = null">{{ t('workbench.seat.close') }}</button>
        </div>
      </template>
      <template v-else>
        <p class="sheet-warn">
          {{ reasonText(continuing.result.command.reason) || t('workbench.seat.reason.unknown') }}
        </p>
        <div class="sheet-actions">
          <button
            v-if="continuing.result.threadID"
            class="btn sm primary"
            type="button"
            @click="openPlanThread"
          >
            {{ t('workbench.seat.openThread') }}
          </button>
          <button class="btn sm" type="button" @click="continuing = null">{{ t('workbench.seat.close') }}</button>
        </div>
      </template>
    </div>

    <!-- 编辑用途 / 章程：显示章程是谁改的（charter_by），下面是每次修改的历史 -->
    <div v-if="editing" class="seat-sheet" role="dialog" data-test="seat-edit">
      <p class="sheet-title">{{ t('workbench.seat.editTitle', { name: editing.name }) }}</p>
      <p class="sheet-line">
        {{
          charterBySession(editing.charter_by)
            ? t('workbench.seat.charterBySession', { sid: charterBySession(editing.charter_by) })
            : t('workbench.seat.charterByUser')
        }}
      </p>
      <label class="sheet-field">
        <span>{{ t('workbench.seat.purpose') }}</span>
        <input v-model="draftPurpose" class="input" type="text" data-test="seat-purpose" />
      </label>
      <label class="sheet-field">
        <span>{{ t('workbench.seat.charter') }}</span>
        <textarea v-model="draftCharter" class="input" rows="4" data-test="seat-charter" />
      </label>
      <p class="sheet-line">{{ t('workbench.seat.charterHint') }}</p>
      <div class="sheet-actions">
        <button class="btn sm primary" type="button" :disabled="busy" data-test="seat-save" @click="saveEdit">
          {{ t('workbench.seat.save') }}
        </button>
        <button class="btn sm" type="button" @click="editing = null">{{ t('workbench.seat.cancel') }}</button>
      </div>
      <div class="sheet-history" data-test="seat-history">
        <p class="sheet-line">{{ t('workbench.seat.history') }}</p>
        <p v-if="historyLoading" class="sheet-note">{{ t('workbench.seat.historyLoading') }}</p>
        <p v-else-if="historyError" class="sheet-note">
          {{ t('workbench.seat.historyError', { error: historyError }) }}
        </p>
        <p v-else-if="!history.length" class="sheet-note">{{ t('workbench.seat.historyEmpty') }}</p>
        <ul v-else class="history-list">
          <li v-for="row in history" :key="row.id" class="history-row" :data-test="`seat-history-${row.id}`">
            <button class="history-head" type="button" :aria-expanded="historyOpenID === row.id" @click="toggleHistory(row.id)">
              <span class="history-at">{{ formatDateTime(row.at) }}</span>
              <span class="history-by">{{ historyAuthor(row.by) }}</span>
              <span class="history-preview">{{ row.preview || t('workbench.seat.historyBlank') }}</span>
            </button>
            <pre v-if="historyOpenID === row.id" class="history-body">{{ row.body }}</pre>
          </li>
        </ul>
      </div>
    </div>
  </section>
</template>

<style scoped>
.seat-roster {
  margin-top: var(--s2);
}
.seat-head-row {
  display: flex;
  align-items: center;
  gap: 2px;
}
.seat-head-row .seat-head {
  flex: 1;
  min-width: 0;
}
.seat-create {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 22px;
  height: 22px;
  padding: 0;
  background: transparent;
  border: 1px solid var(--line);
  border-radius: var(--r-ctl);
  color: var(--ink-3);
  cursor: pointer;
}
.seat-create:hover {
  color: var(--ink);
  border-color: var(--accent);
}
/* 列头一行与侧栏会话分组头（ACTIVE 3）同一套（issue gofer-x8lu）：那套 .group-head /
   .group-name / .group-count 是 WorkbenchSidebar 的 scoped 样式，落在本组件里没有效果，
   于是名字与计数挤成「Resident sessions0」。这里按同一套补回来：名字占满、计数靠右。 */
.seat-head {
  display: flex;
  align-items: center;
  gap: var(--s1);
  padding: var(--s1) var(--s2);
  background: none;
  border: 0;
  color: var(--ink-3);
  font: inherit;
  font-size: var(--fs-xs);
  letter-spacing: 0.06em;
  text-transform: uppercase;
  cursor: pointer;
}
.seat-head .group-name {
  flex: 1;
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.seat-head .group-count {
  font-variant-numeric: tabular-nums;
}
.seat-head:hover {
  color: var(--ink);
}
.seat-project {
  margin: var(--s1) var(--s2) 0;
  color: var(--ink-3);
  font-size: var(--fs-xs);
}
/* 团队标题行：组内属于同一个团队的座位排在它下面，点标题进团队页（/team?id=）。 */
.seat-team {
  display: flex;
  align-items: center;
  gap: var(--s1);
  margin-top: 2px;
  padding: 2px var(--s2);
  border-radius: var(--r-ctl);
  color: var(--ink-2);
  font-size: var(--fs-xs);
  font-weight: 600;
  text-decoration: none;
}
.seat-team:hover {
  color: var(--accent);
  background: var(--sunken);
}
.seat-team:focus-visible {
  outline: 2px solid var(--focus);
  outline-offset: -2px;
}
.seat-team-name {
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.seat-team-go {
  margin-left: auto;
  color: var(--ink-3);
}
/* 团队里的座位行缩进一格，读起来是团队组的一层。 */
.seat-row--team .seat {
  padding-left: var(--s4);
}
.seat-row {
  position: relative;
}
/* 名册行是一张固定三列的小网格：状态点 / 名字 / 未读点。第二行起（主题、用途与引用）
   都从名字那一列开始。每一格都写明列位置，不靠自动排布——自动排布会跳过第一行已有的格子，
   于是一行里同时有未读点和 job 引用时，引用被塞到下一行第 1 列，把第一列撑宽、名字被挤到中间。 */
.seat {
  width: 100%;
  display: grid;
  grid-template-columns: auto minmax(0, 1fr) auto;
  gap: 2px var(--s2);
  align-items: center;
  padding: var(--s2) var(--s2);
  background: none;
  border: 0;
  border-radius: var(--r-ctl);
  color: var(--ink);
  font: inherit;
  text-align: left;
  cursor: pointer;
}
.seat:hover {
  background: var(--sunken);
}
/* 定位高亮（?seat=）：与侧栏会话的选中行同一套样式，一眼看出是哪一行 */
.seat-row--focus .seat {
  background: var(--surface);
  box-shadow: var(--shadow-1), inset 0 0 0 1px var(--accent);
}
.seat:focus-visible {
  outline: 2px solid var(--focus);
  outline-offset: -2px;
}
.dot {
  width: 8px;
  height: 8px;
  border-radius: 50%;
  background: var(--ink-3);
}
/* 状态点与流程步徽标同一格：徽标就贴在状态点旁边 */
.lead {
  grid-column: 1;
  display: inline-flex;
  align-items: center;
  gap: 4px;
}
.lead > .dot {
  flex: none;
}
.dot[data-state='running'] {
  background: var(--run);
}
.dot[data-state='waiting'] {
  background: var(--need);
}
.dot[data-state='awaiting'] {
  background: var(--ink-2);
}
.dot[data-state='offline'] {
  background: var(--line-strong);
}
.dot[data-state='ended'] {
  background: var(--done);
}
.dot[data-state='failed'] {
  background: var(--fail);
}
.dot[data-state='none'] {
  background: transparent;
  box-shadow: inset 0 0 0 1px var(--line-strong);
}
.nm {
  grid-column: 2;
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  font-size: var(--fs-sm);
  font-weight: 500;
}
.unread {
  grid-column: 3;
  color: var(--accent);
  font-size: 8px;
}
/* 用途与 job 引用同一行：同一格，所以位置不随有无未读 / 引用而变 */
.meta {
  grid-column: 2 / 4;
  display: flex;
  align-items: baseline;
  gap: var(--s1);
  min-width: 0;
}
/* 主题（坐在里面的会话的一句话主题）：名字下面一行，超长省略 */
.topic {
  grid-column: 2 / 4;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  color: var(--ink-2);
  font-size: var(--fs-xs);
}
.use {
  flex: 1 1 auto;
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  color: var(--ink-3);
  font-size: var(--fs-xs);
}
.ref {
  flex: none;
  color: var(--ink-3);
  font-size: var(--fs-xs);
  font-variant-numeric: tabular-nums;
}
.menu-btn {
  position: absolute;
  top: 6px;
  right: 4px;
  width: 22px;
  height: 22px;
  display: grid;
  place-items: center;
  padding: 0;
  background: var(--surface);
  border: 1px solid transparent;
  border-radius: var(--r-ctl);
  color: var(--ink-3);
  font: inherit;
  cursor: pointer;
  /* 不打扰：平时收起来，悬停 / 打开菜单 / 键盘聚焦时才出现 */
  opacity: 0;
}
.seat-row:hover .menu-btn,
.seat-row--open .menu-btn,
.menu-btn:focus-visible {
  opacity: 1;
}
.menu-btn:hover {
  color: var(--ink);
  border-color: var(--line-strong);
}
.seat-menu {
  position: absolute;
  z-index: 20;
  top: 28px;
  right: 4px;
  min-width: 168px;
  padding: var(--s1);
  display: flex;
  flex-direction: column;
  gap: 1px;
  background: var(--surface);
  border: 1px solid var(--line-strong);
  border-radius: var(--r-ctl);
  box-shadow: var(--shadow-1);
}
.menu-item {
  padding: var(--s1) var(--s2);
  background: none;
  border: 0;
  border-radius: var(--r-ctl);
  color: var(--ink);
  font: inherit;
  font-size: var(--fs-sm);
  text-align: left;
  cursor: pointer;
}
.menu-item:hover:not(:disabled) {
  background: var(--sunken);
}
.menu-item:disabled {
  color: var(--ink-3);
  cursor: default;
}
.menu-item.danger {
  color: var(--fail);
}
.menu-note {
  padding: 0 var(--s2);
  color: var(--ink-3);
  font-size: var(--fs-xs);
}
.seat-notice {
  margin: 0;
  padding: var(--s1) var(--s2);
  color: var(--fail);
  font-size: var(--fs-xs);
}
.seat-sheet {
  margin: var(--s2) 0;
  padding: var(--s2);
  background: var(--surface);
  border: 1px solid var(--line-strong);
  border-radius: var(--r-ctl);
}
.sheet-title {
  margin: 0 0 var(--s1);
  font-size: var(--fs-sm);
  font-weight: 600;
}
.sheet-line {
  margin: 0 0 var(--s1);
  color: var(--ink-3);
  font-size: var(--fs-xs);
}
.sheet-line.mono {
  font-family: var(--font-mono);
  word-break: break-all;
}
.sheet-warn {
  margin: 0 0 var(--s1);
  color: var(--need-ink);
  font-size: var(--fs-xs);
}
.sheet-note {
  margin: 0;
  color: var(--ink-3);
  font-size: var(--fs-xs);
}
.seat-cmd {
  margin: 0 0 var(--s1);
  padding: var(--s1);
  background: var(--sunken);
  border-radius: var(--r-ctl);
  font-family: var(--font-mono);
  font-size: var(--fs-xs);
  white-space: pre-wrap;
  word-break: break-all;
}
.sheet-field {
  display: block;
  margin: 0 0 var(--s1);
  font-size: var(--fs-xs);
  color: var(--ink-3);
}
.sheet-field .input {
  width: 100%;
  margin-top: 2px;
}
.sheet-actions {
  display: flex;
  gap: var(--s1);
  justify-content: flex-end;
}
.sheet-history {
  margin-top: var(--s2);
}
.history-list {
  margin: 0;
  padding: 0;
  list-style: none;
  display: flex;
  flex-direction: column;
  gap: 1px;
}
.history-head {
  width: 100%;
  display: grid;
  grid-template-columns: auto auto minmax(0, 1fr);
  gap: var(--s2);
  align-items: baseline;
  padding: 2px var(--s1);
  background: none;
  border: 0;
  border-radius: var(--r-ctl);
  color: var(--ink);
  font: inherit;
  font-size: var(--fs-xs);
  text-align: left;
  cursor: pointer;
}
.history-head:hover {
  background: var(--sunken);
}
.history-at,
.history-by {
  color: var(--ink-3);
  font-variant-numeric: tabular-nums;
  white-space: nowrap;
}
.history-preview {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.history-body {
  margin: var(--s1) 0;
  padding: var(--s1);
  background: var(--sunken);
  border-radius: var(--r-ctl);
  font-family: var(--font-mono);
  font-size: var(--fs-xs);
  white-space: pre-wrap;
  word-break: break-word;
}
</style>
