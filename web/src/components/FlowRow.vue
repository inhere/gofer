<script setup lang="ts">
// 「流程」列表的一行：标题、状态、等我 / 卡住标签、步骤进度条、项目 / 仓库 / 计划进度 / 本步停留时长。
// 只管画：判定（步骤条状态、停留过久、计划进度文案）在 utils/flows.ts，列表中点进 /flows/:id。
import { computed } from 'vue'
import { RouterLink } from 'vue-router'
import { t } from '../i18n'
import { fmtAgo, fmtDateTime } from '../api/time'
import { flowAge, flowLate, flowPlanProgress, flowRowLink, flowRunLabel, flowStatusText, flowStepBar, flowWaitingLabel } from '../utils/flows'
import type { WorkStageView } from '../api/types'

const props = defineProps<{
  stage: WorkStageView
  nowSec: number
}>()

const steps = computed(() => flowStepBar(props.stage))
const late = computed(() => flowLate(props.stage.step, flowAge(props.stage.step_entered_at, props.nowSec)))
// 同一工作项的流程可以开好几轮（设计 2026-12-03-stage-runs）：第 2 轮起带轮次标签与 ?run=。
const runLabel = computed(() => flowRunLabel(props.stage.run ?? 1))
</script>

<template>
  <li class="flow-row" :data-flow="stage.work_item_id">
    <RouterLink
      class="flow-main"
      :to="flowRowLink(stage)"
      :title="t('flows.list.open')"
      :data-test="`flow-row-${stage.work_item_id}`"
    >
      <span class="flow-title-row">
        <span class="flow-title" data-test="flow-row-title">{{ stage.title || stage.work_item_id }}</span>
        <span v-if="runLabel" class="flow-tag flow-tag--run" data-test="flow-row-run">{{ runLabel }}</span>
        <span class="flow-status" :class="`flow-status--${stage.status}`" data-test="flow-row-status">{{ flowStatusText(stage.status) }}</span>
        <span v-if="stage.waiting" class="flow-tag flow-tag--waiting" data-test="flow-row-waiting">{{ flowWaitingLabel(stage.waiting) }}</span>
        <span v-if="stage.status === 'blocked'" class="flow-tag flow-tag--blocked" data-test="flow-row-blocked">
          {{ t('work.stage.blocked', { reason: stage.blocked_reason || t('work.stage.blockedNoReason') }) }}
        </span>
      </span>
      <span class="flow-steps" data-test="flow-row-steps">
        <span
          v-for="(cell, i) in steps"
          :key="cell.name + i"
          class="flow-step"
          :class="`flow-step--${cell.state}`"
          :data-state="cell.state"
        >
          <span class="flow-step-mark" aria-hidden="true">{{ cell.state === 'passed' ? '✓' : cell.state === 'blocked' ? '⏸' : cell.state === 'current' ? '▶' : '·' }}</span>
          <span>{{ cell.label }}</span>
        </span>
      </span>
      <span class="flow-meta">
        <span v-if="stage.project_key" class="flow-meta-item" lang="en" data-test="flow-row-project">{{ stage.project_key }}</span>
        <span v-if="stage.repo" class="flow-meta-item" data-test="flow-row-repo">{{ t('flows.list.repo', { repo: stage.repo }) }}</span>
        <span v-if="stage.plan" class="flow-meta-item" data-test="flow-row-plan">
          {{ flowPlanProgress(stage.plan) }} · {{ stage.plan.title || stage.plan.id }}
        </span>
        <span class="flow-meta-item" data-test="flow-row-age">{{ t('work.stage.since', { d: fmtAgo(stage.step_entered_at, nowSec) }) }}</span>
        <span v-if="late" class="flow-late" data-test="flow-row-late">{{ t('flows.list.late') }}</span>
        <span v-if="stage.finished_at" class="flow-meta-item" data-test="flow-row-finished">
          {{ t('flows.list.finished', { time: fmtDateTime(stage.finished_at) }) }}
        </span>
      </span>
    </RouterLink>
  </li>
</template>

<style scoped>
.flow-row { border: 1px solid var(--line); border-radius: var(--r-panel); background: var(--surface); }
.flow-main { display: flex; flex-direction: column; gap: 6px; padding: 10px var(--s3); color: inherit; text-decoration: none; border-radius: var(--r-panel); }
.flow-main:hover { border-color: var(--line-strong); }
.flow-main:focus-visible { outline: 2px solid var(--focus); outline-offset: 2px; }
.flow-title-row { display: flex; align-items: baseline; flex-wrap: wrap; gap: var(--s2); min-width: 0; }
.flow-title { min-width: 0; font-size: var(--fs-sm); font-weight: 600; color: var(--ink); word-break: break-word; }
.flow-status { padding: 0 6px; font-size: var(--fs-xs); color: var(--ink-3); border: 1px solid var(--line); border-radius: 999px; }
.flow-status--blocked { color: var(--fail); border-color: var(--fail); }
.flow-status--active { color: var(--accent); border-color: var(--accent); }
.flow-tag { padding: 0 6px; font-size: var(--fs-xs); border-radius: 999px; border: 1px solid var(--line); }
.flow-tag--waiting { color: var(--run); border-color: var(--run); }
.flow-tag--blocked { color: var(--fail); border-color: var(--fail); }
.flow-tag--run { color: var(--ink-2); border-color: var(--line-strong); }
/* 步骤进度条：一行横排，窄屏自己横向滑动（不折行，保持「第几步 / 共几步」的阅读顺序）。 */
.flow-steps { display: flex; align-items: center; gap: 6px; overflow-x: auto; }
.flow-step { display: inline-flex; align-items: center; gap: 4px; padding: 1px 8px; font-size: var(--fs-xs); color: var(--ink-3); background: var(--surface); border: 1px solid var(--line); border-radius: 999px; white-space: nowrap; }
.flow-step--passed { color: var(--ink-2); }
.flow-step--current { color: var(--accent); border-color: var(--accent); background: var(--accent-soft); }
.flow-step--blocked { color: var(--fail); border-color: var(--fail); }
.flow-step-mark { font-variant-numeric: tabular-nums; }
.flow-meta { display: flex; flex-wrap: wrap; align-items: baseline; gap: var(--s2); font-size: var(--fs-xs); color: var(--ink-3); }
.flow-meta-item { white-space: nowrap; }
.flow-late { color: var(--run); white-space: nowrap; }
/* 手机档（断点与 utils/mobileLayout.ts 的 MOBILE_MAX_WIDTH 一致）：单列卡片、点按目标放大。 */
@media (max-width: 900px) {
  .flow-main { padding: 10px var(--s2); min-height: 44px; }
  .flow-title { font-size: var(--fs-md); }
}
</style>
