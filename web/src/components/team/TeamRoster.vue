<script setup lang="ts">
// 团队页左栏：成员列表（计划 2026-11-26-team-plan.md §2.6）。leader 在前，每行状态点、当前步骤、
// 未读标记；点一行跳到它坐着的会话在工作台的线程（seatThreadID，与工作台名册同一口径）。
//
// 状态点与工作台名册共用 utils 里的 seatDot（「等我」优先于 state），当前步骤用 StageBadge
// （名册行本身是链接，徽标走 plain 渲染成 span）。
import { computed } from 'vue'
import type { TeamRosterEntry } from '../../api/types'
import { t } from '../../i18n'
import StageBadge from '../workbench/StageBadge.vue'
import { seatDot, seatThreadID } from '../workbench/seatRoster'
import { sortRoster } from '../../utils/team'

const props = defineProps<{
  roster?: TeamRosterEntry[]
  leaderSeatId?: string
  // 当前选中的成员（点开的那一行高亮；空 = 没选）
  activeSeat?: string
}>()

const emit = defineEmits<{
  // 点了某个成员：threadID 可能要页面去补（acp 座位用 open-plan）
  (e: 'pick', seat: TeamRosterEntry): void
}>()

const rows = computed(() => sortRoster(props.roster))

function isLeader(seat: TeamRosterEntry): boolean {
  return seat.role === 'leader' || (!!props.leaderSeatId && seat.id === props.leaderSeatId)
}

function dot(seat: TeamRosterEntry): string {
  return seatDot(seat)
}

// threadOf：终端座位直接由 current_ref 拼出 r:<sid>，acp 座位用 seat 行上带的 thread_id。
function threadOf(seat: TeamRosterEntry): string {
  return seatThreadID(seat)
}
</script>

<template>
  <section class="team-roster" data-test="team-roster">
    <h2 class="roster-title">
      {{ t('team.head.roster') }}
      <span class="roster-count">{{ rows.length }}</span>
    </h2>
    <p v-if="rows.length === 0" class="roster-empty">{{ t('team.roster.vacant') }}</p>
    <ul v-else class="roster-list">
      <li v-for="seat in rows" :key="seat.id">
        <button
          class="member"
          :class="{ 'member--active': activeSeat === seat.id }"
          type="button"
          :data-test="`team-member-${seat.name}`"
          :data-role="isLeader(seat) ? 'leader' : 'member'"
          :title="seat.purpose || t('team.roster.noPurpose')"
          @click="emit('pick', seat)"
        >
          <span class="member-head">
            <span class="dot" :data-state="dot(seat)" :title="t(`workbench.seat.dot.${dot(seat)}`)" aria-hidden="true" />
            <span class="name" :title="seat.name">{{ seat.name }}</span>
            <span v-if="seat.unread" class="unread" :title="t('team.roster.unread')" aria-hidden="true">●</span>
            <span class="role" :data-role="isLeader(seat) ? 'leader' : 'member'">
              {{ isLeader(seat) ? t('team.roster.leader') : t('team.roster.member') }}
            </span>
          </span>
          <span class="member-use">{{ seat.purpose || t('team.roster.noPurpose') }}</span>
          <span v-if="seat.stage" class="member-stage">
            <StageBadge :thread-id="threadOf(seat)" :brief="seat.stage" plain />
          </span>
          <span v-else-if="!seat.current_ref" class="member-idle">{{ t('team.roster.notLive') }}</span>
        </button>
      </li>
    </ul>
  </section>
</template>

<style scoped>
.team-roster {
  min-width: 0;
}
.roster-title {
  display: flex;
  align-items: baseline;
  gap: var(--s2);
  margin: 0 0 var(--s2);
  color: var(--ink-2);
  font-size: var(--fs-sm);
  font-weight: 600;
}
.roster-count {
  color: var(--ink-3);
  font-size: var(--fs-xs);
  font-variant-numeric: tabular-nums;
}
.roster-empty {
  margin: 0;
  color: var(--ink-3);
  font-size: var(--fs-sm);
}
.roster-list {
  list-style: none;
  margin: 0;
  padding: 0;
  display: flex;
  flex-direction: column;
  gap: 2px;
}
.member {
  display: flex;
  flex-direction: column;
  gap: 2px;
  width: 100%;
  padding: var(--s2);
  background: none;
  border: 1px solid transparent;
  border-radius: var(--r-ctl);
  color: var(--ink);
  font: inherit;
  text-align: left;
  cursor: pointer;
}
.member:hover {
  background: var(--sunken);
}
.member--active {
  background: var(--surface);
  border-color: var(--accent);
}
.member:focus-visible {
  outline: 2px solid var(--focus);
  outline-offset: -2px;
}
.member-head {
  display: flex;
  align-items: center;
  gap: var(--s2);
  min-width: 0;
}
.dot {
  flex: none;
  width: 8px;
  height: 8px;
  border-radius: 50%;
  background: var(--ink-3);
}
.dot[data-state='waiting'] {
  background: var(--need);
}
.dot[data-state='running'] {
  background: var(--run);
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
.name {
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  font-size: var(--fs-sm);
  font-weight: 500;
}
.unread {
  flex: none;
  color: var(--accent);
  font-size: 8px;
}
.role {
  flex: none;
  margin-left: auto;
  padding: 0 6px;
  border: 1px solid var(--line);
  border-radius: 999px;
  color: var(--ink-3);
  font-size: var(--fs-xs);
}
.role[data-role='leader'] {
  color: var(--accent);
  border-color: var(--accent);
}
.member-use {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  color: var(--ink-3);
  font-size: var(--fs-xs);
}
.member-stage {
  min-width: 0;
}
.member-idle {
  color: var(--ink-3);
  font-size: var(--fs-xs);
}
</style>
