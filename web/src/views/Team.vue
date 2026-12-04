<script setup lang="ts">
// 团队页 /team?id=（计划 2026-11-26-team-plan.md §2.6）：左边成员列表，右边公开层时间线，
// 底部输入框就是 `gofer team say`。
//
//  - 成员列表（components/team/TeamRoster.vue）：leader 在前，状态点 / 当前步骤 / 未读；点一行
//    跳到它坐着的会话在工作台的线程（acp 座位用 open-plan 补线程 id）。
//  - 时间线（components/ConversationTimeline.vue）：信件走气泡、评估与路由记录走 TeamEvent
//    （#custom），点一封信跳产出它的成员线程；「更早」用 next_before 翻页。
//  - 底部输入框往 `team:<名字>@<项目>` 发一封普通信件（与 team say 同一条路径），发完重拉。
//  - 团队不存在 / 403（别人的团队）各有自己的空状态。
//  - 不带 ?id= 时就是团队列表（components/team/TeamList.vue）：一行一个团队，点进去就是上面的详情。
import { computed, nextTick, onMounted, onUnmounted, ref, watch } from 'vue'
import { RouterLink, useRoute, useRouter } from 'vue-router'
import { seatOpenPlan, listSeats } from '../api/seats'
import type { SeatView, TeamRosterEntry, TeamView } from '../api/types'
import { fmtDateTime } from '../api/time'
import { t } from '../i18n'
import ConversationTimeline from '../components/ConversationTimeline.vue'
import TeamCreateDialog from '../components/team/TeamCreateDialog.vue'
import TeamList from '../components/team/TeamList.vue'
import TeamRoster from '../components/team/TeamRoster.vue'
import TeamEvent from '../components/team/TeamEvent.vue'
import { seatOptions } from '../components/team/teamCreate'
import Icon from '../ui/Icon.vue'
import SearchSelect from '../ui/SearchSelect.vue'
import { ChevronRight, Send } from '@lucide/vue'
import {
  addTeamMemberAction,
  archiveCurrentTeamAction,
  loadMoreTimeline,
  loadTeam,
  loadTeamList,
  removeTeamMemberAction,
  resetTeam,
  resetTeamList,
  sayToTeam,
  setTeamBriefAction,
  setTeamLeaderAction,
  teamError,
  teamForbidden,
  teamItems,
  teamList,
  teamListError,
  teamListLoading,
  teamLoading,
  teamMissing,
  teamMoreLoading,
  teamNext,
  teamSaving,
  teamSending,
  teamView,
} from '../store/team'
import { inboxData } from '../store/inbox'
import { visibleCards } from '../store/today'
import {
  itemOfKey,
  letterThread,
  outcomeLabel,
  ruleLabel,
  teamLink,
  teamListRows,
  teamWaitingIDs,
  timelineEntries,
} from '../utils/team'
import { deliveryStateLabel } from '../utils/deliveryState'
import { pageWriteBlock } from '../utils/pageGate'
import { useWhoami } from '../store/whoami'

const route = useRoute()
const router = useRouter()
// 发信是写操作：只读上限（ceiling.read_only）时灰显并说明原因（服务端也会 403）。
const { whoami } = useWhoami()
const sendBlock = computed(() => pageWriteBlock(whoami.value, {}))

const teamID = computed(() => {
  const raw = route.query.id
  const value = Array.isArray(raw) ? raw[0] : raw
  return (value ?? '').trim()
})

// 列表可带 ?project= 过滤（与其它列表页的 URL 口径一致）；空 = 所有项目。
const projectFilter = computed(() => {
  const raw = route.query.project
  const value = Array.isArray(raw) ? raw[0] : raw
  return (value ?? '').trim()
})

// waitingIDs 是「等我」里还挂着团队卡的团队 id：今天页的待办卡与收件箱条目同形（kind=team +
// refs.team_id）。两份数据没加载时就是空集——拿不到就不标，不另外请求。
const waitingIDs = computed(() => {
  const inbox = [...(inboxData.value?.columns.action ?? []), ...(inboxData.value?.columns.fyi ?? [])]
    .filter((item) => item.state !== 'cleared')
  return new Set([...teamWaitingIDs(visibleCards.value), ...teamWaitingIDs(inbox)])
})

// 列表页的行：名字 / 项目 / leader 座位名 / 成员数 / 有卡等你。
const listRows = computed(() => teamListRows(teamList.value, waitingIDs.value))

const draft = ref('')
const activeSeat = ref('')
// sayError 是上一次发送失败的原因（显示在输入框下面，不把整页变成错误状态）。
const sayError = ref('')

// 时间线的条目（气泡与 custom 混排），与页面读的原始条目同一个顺序。
const entries = computed(() => timelineEntries(teamItems.value, (at) => fmtDateTime(at), (at) => fmtDateTime(at)))

// 点开成员：有线程就跳过去；acp 座位没带 thread_id 时问一次 open-plan（与工作台名册同法）。
function pickMember(seat: TeamRosterEntry): void {
  activeSeat.value = seat.id
  const thread = seat.thread_id || (seat.kind === 'terminal' && seat.current_ref ? `r:${seat.current_ref}` : '')
  if (thread) {
    void router.push({ path: '/workbench', query: { thread } })
    return
  }
  if (seat.kind !== 'acp') return
  void seatOpenPlan(seat.id)
    .then((plan) => {
      if (plan.thread_id) void router.push({ path: '/workbench', query: { thread: plan.thread_id } })
    })
    .catch(() => undefined)
}

// 点一条信：跳到产出它的成员线程（发件端优先，其次收件端）。
function openLetter(key: string): void {
  const item = itemOfKey(teamItems.value, key)
  const thread = item ? letterThread(item) : ''
  if (thread) void router.push({ path: '/workbench', query: { thread } })
}

function canOpenLetter(key: string): boolean {
  const item = itemOfKey(teamItems.value, key)
  return !!item && !!letterThread(item)
}

// letterRule / letterOutcome 把服务端的规则 / 结局换成界面语言（字典里没有就原样显示）。
function letterRule(key: string): string {
  return ruleLabel(itemOfKey(teamItems.value, key)?.rule)
}

function letterOutcome(key: string): string {
  return outcomeLabel(itemOfKey(teamItems.value, key)?.outcome)
}

// letterDelivery 是信件 / 账本行的统一送达口径（设计 2026-12-04 §R2）：有就代替 endings 那一行里的
// outcome（它把 queued 读成「对方看到了」），没就返回空串、仍显 outcome。
function letterDelivery(key: string): string {
  return deliveryStateLabel(itemOfKey(teamItems.value, key)?.delivery_state)
}

function letterHop(key: string): number {
  return itemOfKey(teamItems.value, key)?.hop ?? 0
}

async function send(): Promise<void> {
  const team = teamView.value
  const text = draft.value.trim()
  if (!team || !text || teamSending.value) return
  sayError.value = await sayToTeam(team, text)
  if (!sayError.value) draft.value = ''
}

function onKey(ev: KeyboardEvent): void {
  // Enter 发送、Shift+Enter 换行（与其它输入框一致的处理方式）。
  if (ev.key === 'Enter' && !ev.shiftKey && !ev.isComposing) {
    ev.preventDefault()
    void send()
  }
}

// 时间线最新在前，更早的在下面：滚到底部的哨兵进入视野就自动取下一页（与按钮走同一个
// loadMoreTimeline）。IntersectionObserver 只有浏览器里有，SSR 与测试环境自然跳过。
const moreSentinel = ref<HTMLElement | null>(null)
let observer: IntersectionObserver | null = null

function watchSentinel(): void {
  observer?.disconnect()
  observer = null
  if (typeof IntersectionObserver === 'undefined') return
  const el = moreSentinel.value
  if (!el) return
  observer = new IntersectionObserver((entries) => {
    if (!entries.some((entry) => entry.isIntersecting)) return
    if (!teamNext.value || teamMoreLoading.value) return
    void loadMoreTimeline(teamID.value)
  }, { rootMargin: '120px' })
  observer.observe(el)
}

watch(teamNext, () => nextTick(watchSentinel))
watch(teamView, () => nextTick(watchSentinel))

watch(teamID, (id) => {
  activeSeat.value = ''
  draft.value = ''
  sayError.value = ''
  if (id) void loadTeam(id)
  else resetTeam()
})

// 列表页面（没有 ?id=）：进页面或换了 ?project= 就重读团队列表。
watch([teamID, projectFilter], ([id, project]) => {
  if (!id) void loadTeamList(project)
})

// 首次进入才请求（不在 setup 里发：SSR 与首帧都不该因为路由参数就去碰网络）。
onMounted(() => {
  if (teamID.value) void loadTeam(teamID.value)
  else void loadTeamList(projectFilter.value)
})

// 离开页面时清掉这一份，免得下次进来先闪一下上一个团队。
onUnmounted(() => {
  observer?.disconnect()
  observer = null
  resetTeam()
  resetTeamList()
})

// 标题：详情页是团队名，列表页是「团队」。
const pageTitle = computed(() => (teamID.value ? (teamView.value?.name ?? '').trim() : '') || t('team.title'))

// 三种空状态各由 store 的一个标记驱动（403 / 404 / 其它错误），页面只决定显示哪一句。
const forbidden = computed(() => teamForbidden.value)
const missing = computed(() => teamMissing.value)

// ---- 新建团队（列表页） ----
// 对话框里的项目默认跟列表的筛选（没筛选 = 空，得自己选一个）。
const createOpen = ref(false)

// onCreateTeam：建好了先刷新列表（回来时已经是最新的一行），再进新团队页。
async function onCreateTeam(team: TeamView): Promise<void> {
  createOpen.value = false
  if (!team?.id) return
  void loadTeamList(projectFilter.value)
  void router.push(teamLink(team.id))
}

// ---- 团队页的管理（加 / 移成员、换 leader、改说明、归档） ----
// 一切写动作都走 store 的 *_Action（成功后重读这个团队），失败原因就地显示在管理栏下面；
// 没有权限时服务端自己说 403，不把整页变成错误状态。
const projectSeats = ref<SeatView[]>([])
const addSeat = ref('')
const briefDraft = ref('')
const manageError = ref('')
const confirmingArchive = ref(false)

// 加成员的候选：同项目的座位，去掉花名册里已有的（leader 也算）。
const addSeatOptions = computed(() =>
  seatOptions(projectSeats.value, new Set((teamView.value?.roster ?? []).map((seat) => seat.id))),
)

async function loadProjectSeats(project: string): Promise<void> {
  if (!project) {
    projectSeats.value = []
    return
  }
  try {
    projectSeats.value = await listSeats({ project })
  } catch {
    // 候选列不出来不影响管理栏的其它动作（提交时服务端会说座位不存在）
    projectSeats.value = []
  }
}

watch(
  () => teamView.value?.project_key,
  (project) => {
    addSeat.value = ''
    manageError.value = ''
    void loadProjectSeats(project ?? '')
  },
)
// 团队换了（或服务端刚重读完）就把说明草稿拉回到服务端那一份。
watch(
  () => teamView.value?.brief,
  (brief) => {
    briefDraft.value = brief ?? ''
  },
  { immediate: true },
)

async function addMember(): Promise<void> {
  const team = teamView.value
  const seat = addSeat.value.trim()
  if (!team || !seat || teamSaving.value) return
  manageError.value = await addTeamMemberAction(team.id, seat)
  if (!manageError.value) {
    addSeat.value = ''
    await loadProjectSeats(team.project_key)
  }
}

async function removeMember(seat: TeamRosterEntry): Promise<void> {
  const team = teamView.value
  if (!team || teamSaving.value) return
  if (!window.confirm(t('team.manage.confirmRemove', { name: seat.name }))) return
  manageError.value = await removeTeamMemberAction(team.id, seat.id)
  if (!manageError.value) await loadProjectSeats(team.project_key)
}

async function makeLeader(seat: TeamRosterEntry): Promise<void> {
  const team = teamView.value
  if (!team || teamSaving.value) return
  manageError.value = await setTeamLeaderAction(team.id, seat.id)
}

async function saveBrief(): Promise<void> {
  const team = teamView.value
  if (!team || teamSaving.value) return
  manageError.value = await setTeamBriefAction(team.id, briefDraft.value.trim())
}

// archiveTeam：二次确认后归档，成功就回列表（归档的团队不再出现在列表里）。
async function archiveTeam(): Promise<void> {
  const team = teamView.value
  if (!team || teamSaving.value) return
  const err = await archiveCurrentTeamAction(team.id)
  if (err) {
    manageError.value = err
    return
  }
  confirmingArchive.value = false
  await loadTeamList(projectFilter.value)
  void router.push({ path: '/team' })
}
</script>

<template>
  <div class="page team" data-test="team-page">
    <RouterLink v-if="teamID" class="team-back mono" to="/team" data-test="team-back">
      <span class="team-back-arrow" aria-hidden="true">←</span>
      <span>{{ t('team.act.backToList') }}</span>
    </RouterLink>

    <header class="team-head">
      <div class="team-title-block">
        <h1 class="team-name" data-test="team-name">{{ pageTitle }}</h1>
        <p v-if="teamID && teamView" class="team-sub mono" data-test="team-sub">
          {{ t('team.subtitle', { n: teamView.roster?.length ?? 0, project: teamView.project_key }) }}
        </p>
        <p v-else-if="!teamID && listRows.length > 0" class="team-sub mono" data-test="team-list-count">
          {{ t('team.list.count', { n: listRows.length }) }}
        </p>
      </div>
      <button v-if="teamID" class="team-btn mono" type="button" :disabled="teamLoading" @click="loadTeam(teamID)">
        {{ teamLoading ? t('team.loading') : t('team.act.refresh') }}
      </button>
      <button
        v-else
        class="team-btn mono"
        type="button"
        data-test="team-list-reload"
        :disabled="teamListLoading"
        @click="loadTeamList(projectFilter)"
      >
        {{ teamListLoading ? t('team.loading') : t('team.list.reload') }}
      </button>
    </header>

    <!-- 不带 ?id=：团队列表（一行一个团队，点一行就是这个团队自己的页面） -->
    <TeamList
      v-if="!teamID"
      :rows="listRows"
      :loading="teamListLoading"
      :error="teamListError"
      :create-block="sendBlock"
      @create="createOpen = true"
    />
    <TeamCreateDialog v-if="!teamID" v-model="createOpen" :project="projectFilter" @created="onCreateTeam" />

    <template v-else>
      <p v-if="forbidden" class="team-note" data-test="team-forbidden">{{ t('team.forbidden') }}</p>
      <p v-else-if="missing" class="team-note" data-test="team-missing">{{ t('team.empty.missing') }}</p>
      <p v-else-if="teamError" class="team-note team-note--fail" data-test="team-error">
        {{ t('team.error', { msg: teamError }) }}
      </p>
    </template>

    <div v-if="teamID && teamView" class="team-body" data-test="team-body">
      <aside class="team-side">
        <p v-if="teamView.brief" class="team-brief" data-test="team-brief">
          <span class="brief-label mono">{{ t('team.brief') }}</span>
          {{ teamView.brief }}
        </p>
        <TeamRoster
          :roster="teamView.roster"
          :leader-seat-id="teamView.leader_seat_id"
          :active-seat="activeSeat"
          manage
          @pick="pickMember"
          @make-leader="makeLeader"
          @remove="removeMember"
        />

        <!-- 管理：加成员 / 改说明 / 归档（换 leader 与移成员在名册行尾） -->
        <section class="team-manage" data-test="team-manage">
          <h2 class="manage-title">
            {{ t('team.manage.title') }}
            <span v-if="teamSaving" class="manage-busy">{{ t('team.loading') }}</span>
          </h2>
          <div class="manage-row">
            <SearchSelect
              v-model="addSeat"
              class="manage-pick"
              test-id="team-add-member"
              variant="field"
              :options="addSeatOptions"
              :label="t('team.manage.addMember')"
              :placeholder="t('team.manage.pickSeat')"
              :empty-text="t('team.manage.noSeats')"
            />
            <button
              class="team-btn"
              type="button"
              :disabled="!addSeat || teamSaving"
              data-test="team-add-member-submit"
              @click="addMember"
            >
              {{ t('team.manage.add') }}
            </button>
          </div>
          <label class="manage-field">
            <span>{{ t('team.manage.briefLabel') }}</span>
            <textarea
              v-model="briefDraft"
              rows="2"
              :placeholder="t('team.manage.briefPlaceholder')"
              data-test="team-brief-input"
            />
          </label>
          <button
            class="team-btn manage-save"
            type="button"
            :disabled="teamSaving"
            data-test="team-brief-save"
            @click="saveBrief"
          >
            {{ t('team.manage.saveBrief') }}
          </button>
          <template v-if="confirmingArchive">
            <p class="manage-note" data-test="team-archive-ask">{{ t('team.manage.archiveConfirm') }}</p>
            <div class="manage-row">
              <button
                class="team-btn team-btn--danger"
                type="button"
                :disabled="teamSaving"
                data-test="team-archive-confirm"
                @click="archiveTeam"
              >
                {{ t('team.manage.archiveYes') }}
              </button>
              <button class="team-btn" type="button" @click="confirmingArchive = false">
                {{ t('team.manage.cancel') }}
              </button>
            </div>
          </template>
          <button
            v-else
            class="team-btn"
            type="button"
            :disabled="teamSaving || !!sendBlock"
            :title="sendBlock || undefined"
            data-test="team-archive"
            @click="confirmingArchive = true"
          >
            {{ t('team.manage.archive') }}
          </button>
          <p v-if="manageError" class="manage-error" role="alert" data-test="team-manage-error">
            {{ t('team.manage.failed', { msg: manageError }) }}
          </p>
        </section>
      </aside>

      <section class="team-main" data-test="team-timeline">
        <h2 class="timeline-title">{{ t('team.head.timeline') }}</h2>
        <p v-if="teamLoading && !teamItems.length" class="team-empty mono">{{ t('team.loading') }}</p>
        <p v-else-if="!teamItems.length" class="team-empty" data-test="team-timeline-empty">
          {{ t('team.empty.timeline') }}
        </p>
        <ConversationTimeline :entries="entries">
          <template #extra="{ entry }">
            <!-- 信件：hop / 规则 / 结局，以及「打开产出它的线程」 -->
            <div
              v-if="letterHop(entry.id) || letterRule(entry.id) || letterOutcome(entry.id) || canOpenLetter(entry.id)"
              class="letter-meta mono"
              :data-test="`team-letter-meta-${entry.id}`"
            >
              <span v-if="letterHop(entry.id)" class="letter-hop">{{ t('team.timeline.hop', { n: letterHop(entry.id) }) }}</span>
              <span v-if="letterRule(entry.id)" class="letter-rule">{{ letterRule(entry.id) }}</span>
              <span v-if="letterDelivery(entry.id)" class="letter-outcome" data-test="team-letter-delivery">{{ letterDelivery(entry.id) }}</span>
              <span v-else-if="letterOutcome(entry.id)" class="letter-outcome">{{ letterOutcome(entry.id) }}</span>
              <button
                v-if="canOpenLetter(entry.id)"
                class="link-btn letter-open"
                type="button"
                data-test="team-letter-open"
                @click="openLetter(entry.id)"
              >
                {{ t('team.act.openThread') }}
                <Icon :icon="ChevronRight" size="sm" />
              </button>
            </div>
          </template>
          <template #custom="{ entry }">
            <TeamEvent
              v-if="itemOfKey(teamItems, entry.id)"
              :item="itemOfKey(teamItems, entry.id)!"
              :roster="teamView?.roster"
              :time="fmtDateTime(itemOfKey(teamItems, entry.id)!.at)"
            />
          </template>
        </ConversationTimeline>

        <div v-if="teamNext" ref="moreSentinel" class="team-more-sentinel">
          <button
            class="team-btn team-more"
            type="button"
            :disabled="teamMoreLoading"
            data-test="team-more"
            @click="loadMoreTimeline(teamID)"
          >
            {{ teamMoreLoading ? t('team.act.loadingMore') : t('team.act.more') }}
          </button>
        </div>
      </section>
    </div>

    <footer v-if="teamID && teamView" class="team-say" data-test="team-say">
      <label class="say-label mono" for="team-say-input">{{ t('team.say.label') }}</label>
      <div class="say-row">
        <textarea
          id="team-say-input"
          v-model="draft"
          class="say-input"
          rows="2"
          :placeholder="t('team.say.placeholder')"
          data-test="team-say-input"
          @keydown="onKey"
        />
        <button
          class="team-btn team-btn--pri"
          type="button"
          :disabled="!draft.trim() || teamSending || !!sendBlock"
          :title="sendBlock || undefined"
          data-test="team-say-send"
          @click="send"
        >
          <Icon :icon="Send" size="sm" />
          {{ teamSending ? t('team.say.sending') : t('team.say.send') }}
        </button>
      </div>
      <p class="say-hint">{{ t('team.say.hint') }}</p>
      <p v-if="sayError" class="say-error" data-test="team-say-error">
        {{ t('team.say.failed', { msg: sayError }) }}
      </p>
    </footer>
  </div>
</template>

<style scoped>
.team {
  min-width: 0;
}
.team-back {
  display: inline-flex;
  align-items: center;
  gap: var(--s1);
  margin-bottom: var(--s2);
  padding: 0 var(--s1);
  color: var(--ink-2);
  font-size: var(--fs-sm);
  text-decoration: none;
}
.team-back:hover {
  color: var(--ink);
  text-decoration: underline;
}
.team-back-arrow {
  color: var(--ink-3);
}
.team-head {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: var(--s3);
  margin-bottom: var(--s3);
}
.team-title-block {
  min-width: 0;
}
.team-name {
  margin: 0;
  font-size: var(--fs-xl);
  letter-spacing: -0.015em;
  color: var(--ink);
  overflow-wrap: anywhere;
}
.team-sub {
  margin: var(--s1) 0 0;
  color: var(--ink-3);
  font-size: var(--fs-xs);
}
.team-btn {
  display: inline-flex;
  align-items: center;
  gap: var(--s1);
  min-height: 34px;
  padding: 0 var(--s3);
  background: var(--surface);
  border: 1px solid var(--line);
  border-radius: var(--r-ctl);
  color: var(--ink-2);
  font: inherit;
  font-size: var(--fs-sm);
  cursor: pointer;
}
.team-btn:hover:not(:disabled) {
  color: var(--ink);
  border-color: var(--accent);
}
.team-btn:disabled {
  opacity: 0.5;
  cursor: default;
}
.team-btn--pri {
  color: var(--bg);
  background: var(--accent);
  border-color: var(--accent);
  font-weight: 600;
}
.team-btn--pri:hover:not(:disabled) {
  color: var(--bg);
}
.team-note {
  margin: 0 0 var(--s3);
  padding: var(--s3);
  background: var(--surface-2);
  border-radius: var(--r-panel);
  color: var(--ink-2);
  font-size: var(--fs-sm);
}
.team-note--fail {
  color: var(--fail);
}
.team-empty {
  padding: var(--s4) 0;
  color: var(--ink-3);
  font-size: var(--fs-sm);
}
.team-body {
  display: grid;
  grid-template-columns: minmax(200px, 260px) minmax(0, 1fr);
  gap: var(--s4);
  align-items: start;
}
.team-side {
  min-width: 0;
}
.team-manage {
  margin-top: var(--s4);
  padding-top: var(--s3);
  border-top: 1px solid var(--line);
  display: flex;
  flex-direction: column;
  gap: var(--s2);
}
.manage-title {
  display: flex;
  align-items: baseline;
  gap: var(--s2);
  margin: 0;
  color: var(--ink-2);
  font-size: var(--fs-sm);
  font-weight: 600;
}
.manage-busy {
  color: var(--ink-3);
  font-size: var(--fs-xs);
}
.manage-row {
  display: flex;
  align-items: center;
  gap: var(--s2);
  min-width: 0;
}
.manage-pick {
  flex: 1;
  min-width: 0;
}
.manage-field {
  display: flex;
  flex-direction: column;
  gap: 4px;
  color: var(--ink-3);
  font-size: var(--fs-xs);
}
.manage-field textarea {
  min-width: 0;
  padding: 6px 7px;
  background: var(--surface-2);
  color: var(--ink);
  border: 1px solid var(--line);
  border-radius: var(--r-ctl);
  font: inherit;
  font-size: var(--fs-sm);
  resize: vertical;
}
.manage-field textarea:focus-visible {
  outline: 2px solid var(--focus);
  outline-offset: 0;
  border-color: var(--accent);
}
.manage-save {
  align-self: flex-start;
}
.manage-note {
  margin: 0;
  color: var(--ink-2);
  font-size: var(--fs-xs);
  line-height: 1.5;
}
.manage-error {
  margin: 0;
  color: var(--fail);
  font-size: var(--fs-xs);
  overflow-wrap: anywhere;
}
.team-btn--danger {
  color: var(--fail);
  border-color: var(--fail);
}
.team-btn--danger:hover:not(:disabled) {
  color: var(--fail);
}
.team-brief {
  margin: 0 0 var(--s3);
  padding: var(--s2);
  background: var(--surface-2);
  border-radius: var(--r-chip);
  color: var(--ink-2);
  font-size: var(--fs-xs);
  white-space: pre-wrap;
  overflow-wrap: anywhere;
}
.brief-label {
  display: block;
  margin-bottom: 2px;
  color: var(--ink-3);
  letter-spacing: 0.04em;
  text-transform: uppercase;
}
.team-main {
  min-width: 0;
}
.timeline-title {
  margin: 0 0 var(--s2);
  color: var(--ink-2);
  font-size: var(--fs-sm);
  font-weight: 600;
}
/* 时间线最新在前（服务端给的顺序），气泡靠左 / 靠右沿用对话的语义。 */
.team-main :deep(.ct) {
  min-width: 0;
}
.letter-meta {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--s1) var(--s2);
  color: var(--ink-3);
  font-size: var(--fs-xs);
}
.letter-rule,
.letter-outcome {
  padding: 0 6px;
  border: 1px solid var(--line);
  border-radius: 999px;
}
.letter-open {
  display: inline-flex;
  align-items: center;
  gap: 2px;
  padding: 0;
  background: none;
  border: 0;
  color: var(--accent);
  font: inherit;
  font-size: var(--fs-xs);
  cursor: pointer;
}
.letter-open:hover {
  text-decoration: underline;
}
.team-more {
  display: block;
  margin: var(--s4) auto 0;
}
.team-more-sentinel {
  display: flex;
  justify-content: center;
  padding-top: var(--s1);
}
.team-say {
  margin-top: var(--s4);
  padding-top: var(--s3);
  border-top: 1px solid var(--line);
}
.say-label {
  display: block;
  margin-bottom: var(--s1);
  color: var(--ink-3);
  font-size: var(--fs-xs);
  letter-spacing: 0.04em;
  text-transform: uppercase;
}
.say-row {
  display: flex;
  gap: var(--s2);
  align-items: flex-start;
}
.say-input {
  flex: 1;
  min-width: 0;
  padding: var(--s2);
  background: var(--surface-2);
  border: 1px solid var(--line-strong);
  border-radius: var(--r-ctl);
  color: var(--ink);
  font: inherit;
  font-size: var(--fs-sm);
  resize: vertical;
}
.say-input:focus-visible {
  outline: 2px solid var(--focus);
  outline-offset: 1px;
}
.say-hint {
  margin: var(--s1) 0 0;
  color: var(--ink-3);
  font-size: var(--fs-xs);
}
.say-error {
  margin: var(--s1) 0 0;
  color: var(--fail);
  font-size: var(--fs-xs);
}
@media (max-width: 900px) {
  .team-body {
    grid-template-columns: minmax(0, 1fr);
  }
  .say-row {
    flex-direction: column;
  }
  .say-row .team-btn {
    align-self: flex-end;
    min-height: 40px;
  }
  .team-btn {
    min-height: 40px;
  }
}
</style>
