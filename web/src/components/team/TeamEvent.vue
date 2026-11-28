<script setup lang="ts">
// 团队时间线里不是对话的那两类（计划 2026-11-26-team-plan.md §2.6）：leader 的评估（eval）与
// 没有信件的路由记录（ledger）。都以居中的一行小字出现，ledger 更弱化（淡色、虚线框），
// 与 ConversationTimeline 的气泡区分开——它们不是谁说的话。
import { computed } from 'vue'
import type { TeamRosterEntry, TeamTimelineItem } from '../../api/types'
import { t } from '../../i18n'
import { evalOutcomeLabel, ledgerSeats, outcomeLabel, ruleLabel } from '../../utils/team'

const props = defineProps<{
  item: TeamTimelineItem
  roster?: TeamRosterEntry[]
  time: string
}>()

const isEval = computed(() => props.item.kind === 'eval')
// hop 只在 letter / ledger 上有值；leading 0 不显示。
const hop = computed(() => props.item.hop ?? 0)

// evalText：「leader 评估 <结果>」；缺评估（missing_eval）时括注一句解释。
const evalText = computed(() => {
  const outcome = evalOutcomeLabel(props.item.outcome)
  const suffix = props.item.outcome === 'missing_eval' ? ` ${t('team.timeline.evalMissing')}` : ''
  return `${t('team.timeline.evalLine', { outcome })}${suffix}`
})

// ledgerText：结局为主、「规则」与「去哪些座位」为补充（规则有字典就用界面语言）。
const ledgerText = computed(() => t('team.timeline.ledger', { outcome: outcomeLabel(props.item.outcome) }))
const ledgerRule = computed(() => ruleLabel(props.item.rule))
const ledgerTo = computed(() => ledgerSeats(props.item.to_seat_ids, props.roster ?? []).join(t('util.sep.list')))
</script>

<template>
  <div
    class="team-event"
    :class="isEval ? 'team-event--eval' : 'team-event--ledger'"
    :data-kind="item.kind"
    :data-test="`team-event-${item.kind}`"
  >
    <span class="event-text">{{ isEval ? evalText : ledgerText }}</span>
    <span v-if="isEval && item.reason" class="event-detail" :title="item.reason">
      {{ t('team.timeline.reason', { reason: item.reason }) }}
    </span>
    <template v-if="!isEval">
      <span v-if="ledgerRule" class="event-detail">{{ ledgerRule }}</span>
      <span v-if="ledgerTo" class="event-detail">{{ t('team.timeline.ledgerSeats', { seats: ledgerTo }) }}</span>
    </template>
    <span v-if="hop > 0 && !isEval" class="event-hop mono">{{ t('team.timeline.hop', { n: hop }) }}</span>
    <span class="event-time mono" :title="time">{{ time }}</span>
  </div>
</template>

<style scoped>
.team-event {
  align-self: center;
  display: flex;
  flex-wrap: wrap;
  align-items: baseline;
  justify-content: center;
  gap: var(--s1) var(--s2);
  max-width: min(92%, 760px);
  padding: 2px var(--s2);
  color: var(--ink-2);
  font-size: var(--fs-xs);
  text-align: center;
}
/* ledger 更弱化：淡色 + 虚线底框，读起来是记录而不是一条消息。 */
.team-event--ledger {
  color: var(--ink-3);
  border: 1px dashed var(--line);
  border-radius: var(--r-chip);
}
.event-text {
  white-space: normal;
  overflow-wrap: anywhere;
}
.event-detail {
  color: var(--ink-3);
  overflow: hidden;
  text-overflow: ellipsis;
  max-width: 100%;
}
.event-hop,
.event-time {
  color: var(--ink-3);
  font-variant-numeric: tabular-nums;
}
</style>
