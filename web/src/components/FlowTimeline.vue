<script setup lang="ts">
// 流程时间线（设计 2026-12-03 §4.3）：每条 = 时间、谁、类别、做了什么；解析不了的行（kind other）
// 显示日志原文。文案全在 utils/flows.ts（flowEventText / flowEventKind / flowEventActor），这里只管画。
// 派活（dispatch）那条带一个口子：交给的 job / 会话点得开（flowEventLink）。
import { t } from '../i18n'
import { fmtAgo, fmtDateTime } from '../api/time'
import { flowEventActor, flowEventKind, flowEventLink, flowEventText } from '../utils/flows'
import type { StageHistoryEvent } from '../api/types'

defineProps<{
  events: StageHistoryEvent[]
  nowSec: number
}>()
</script>

<template>
  <section class="timeline-block" data-test="flow-timeline">
    <h2 class="sec-title">{{ t('flows.detail.timeline') }}</h2>
    <p v-if="!events.length" class="hint" data-test="flow-timeline-empty">{{ t('flows.detail.timelineEmpty') }}</p>
    <ol v-else class="timeline">
      <li
        v-for="(e, i) in events"
        :key="`${e.at}-${i}`"
        class="tl-item"
        :class="`tl-item--${e.kind}`"
        :data-kind="e.kind"
        :data-test="`flow-event-${i}`"
      >
        <span class="tl-at" :title="fmtDateTime(e.at)">{{ fmtAgo(e.at, nowSec) }}</span>
        <span class="tl-kind" data-test="flow-event-kind">{{ flowEventKind(e) }}</span>
        <RouterLink v-if="flowEventLink(e)" class="tl-text tl-link" :to="flowEventLink(e)" data-test="flow-event-text">{{ flowEventText(e) }}</RouterLink>
        <span v-else class="tl-text" data-test="flow-event-text">{{ flowEventText(e) }}</span>
        <span v-if="flowEventActor(e.by)" class="tl-by" data-test="flow-event-by">{{ flowEventActor(e.by) }}</span>
      </li>
    </ol>
  </section>
</template>

<style scoped>
.sec-title { margin: 0 0 var(--s2); font-size: var(--fs-md); font-weight: 600; color: var(--ink); }
.hint { font-size: var(--fs-xs); color: var(--ink-3); }
.timeline { display: flex; flex-direction: column; gap: var(--s2); margin: 0; padding: 0; list-style: none; }
.tl-item { display: grid; grid-template-columns: auto auto; gap: 2px var(--s2); font-size: var(--fs-xs); color: var(--ink-2); }
.tl-at { color: var(--ink-3); font-variant-numeric: tabular-nums; }
.tl-kind { color: var(--ink-3); }
.tl-text { grid-column: 1 / -1; color: var(--ink); word-break: break-word; }
.tl-link { color: var(--accent); }
.tl-by { grid-column: 1 / -1; color: var(--ink-3); }
</style>
