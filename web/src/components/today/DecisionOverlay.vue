<script setup lang="ts">
// 全局「待我决策」浮层（design §1 / §6）：任何页面点顶栏或按 g d 打开，复用同一队列组件，
// 处理完不离开当前页；点卡片标题 / 看 diff 等跳转时自动关闭。
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import { RouterLink } from 'vue-router'
import DecisionQueue from './DecisionQueue.vue'
import {
  actOnCard,
  handledOpen,
  includeExec,
  overlayOpen,
  refreshToday,
  setIncludeExec,
  snoozeCard,
  visibleCards,
} from '../../store/today'
import { inboxData } from '../../store/inbox'
import { needsMeSplit } from '../../utils/shell'
import { t } from '../../i18n'

const nowSec = ref(Math.floor(Date.now() / 1000))
let timer: ReturnType<typeof setInterval> | null = null

onMounted(() => {
  timer = setInterval(() => {
    nowSec.value = Math.floor(Date.now() / 1000)
  }, 30_000)
})
onUnmounted(() => {
  if (timer) clearInterval(timer)
})

watch(overlayOpen, (open) => {
  if (open) {
    nowSec.value = Math.floor(Date.now() / 1000)
    void refreshToday()
  }
})

function close(): void {
  overlayOpen.value = false
}

function openHandled(): void {
  overlayOpen.value = false
  handledOpen.value = true
}

// 分项口径（issue gofer-jlrc ③）：顶栏数字是收件箱要处理未读，浮层里列的却是今天队列——
// 两个数不同时用户会以为哪个错了。这里把三件事写在一行：今天队列 N 件、其中收件箱待处理
// 未读 M 条（可点去收件箱）、剩下的 R 件已看过 / 仅知会。
const split = computed(() => needsMeSplit(visibleCards.value.length, inboxData.value?.total_unread))
</script>

<template>
  <div v-if="overlayOpen" class="ov-scrim" aria-hidden="true" @click="close"></div>
  <aside v-if="overlayOpen" class="ov" role="dialog" :aria-label="t('today.decision.aria')" data-test="decision-overlay">
    <header class="ov-head">
      <span class="ov-title">{{ t('today.decision.title') }} <span class="ov-n mono">{{ visibleCards.length }}</span></span>
      <span class="ov-hint mono">{{ t('today.decision.hint') }}</span>
      <button class="ov-x mono" type="button" @click="close">{{ t('util.action.close') }}</button>
    </header>
    <div class="ov-tools mono">
      <label class="ov-toggle">
        <input type="checkbox" :checked="includeExec" @change="setIncludeExec(($event.target as HTMLInputElement).checked)" />
        {{ t('today.decision.includeExec') }}
      </label>
      <button class="ov-link" type="button" @click="openHandled">{{ t('today.decision.handled') }}</button>
    </div>
    <!-- 两个「需要你」的数字（issue gofer-jlrc ③）：本浮层列的是今天队列全部件数，
         顶栏徽标只算收件箱「要处理」栏的未读。差额用一句话交代，免得口径不明。 -->
    <p class="ov-split mono" data-test="overlay-split">
      <span>{{ t('today.decision.splitToday', { n: split.today }) }}</span>
      <template v-if="split.inboxAvailable">
        <RouterLink class="ov-split-link" to="/inbox" @click="close">{{ t('today.decision.splitInbox', { n: split.inbox }) }}</RouterLink>
        <span v-if="split.hidden > 0">{{ t('today.decision.splitHidden', { n: split.hidden }) }}</span>
      </template>
      <span v-else>{{ t('today.decision.splitNoInbox') }}</span>
    </p>
    <div class="ov-body">
      <DecisionQueue
        :cards="visibleCards"
        :now-sec="nowSec"
        @act="actOnCard"
        @snooze="snoozeCard"
        @navigate="close"
      />
    </div>
  </aside>
</template>

<style scoped>
.ov-scrim {
  position: fixed;
  inset: 0;
  z-index: 64;
  background: rgba(0, 0, 0, 0.35);
}
.ov {
  position: fixed;
  top: 0;
  right: 0;
  bottom: 0;
  z-index: 65;
  display: flex;
  flex-direction: column;
  width: min(max(480px, 40vw), 760px, 100vw);
  background: var(--bg);
  border-left: 1px solid var(--line);
  box-shadow: -12px 0 30px rgba(0, 0, 0, 0.35);
}
.ov-head {
  display: flex;
  align-items: center;
  gap: 10px;
  padding: 12px 14px;
  border-bottom: 1px solid var(--line);
  background: var(--surface);
}
.ov-title {
  font-weight: 600;
}
.ov-n {
  color: var(--run);
}
.ov-hint {
  flex: 1;
  color: var(--ink-3);
  font-size: 11px;
}
.ov-x,
.ov-link {
  color: var(--ink-3);
  background: transparent;
  border: 1px solid var(--line);
  border-radius: var(--r-chip);
  padding: 3px 8px;
  font-size: 12px;
}
.ov-tools {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  padding: 8px 14px;
  color: var(--ink-3);
  font-size: 12px;
}
.ov-toggle {
  display: inline-flex;
  align-items: center;
  gap: 4px;
}
.ov-body {
  flex: 1;
  min-height: 0;
  overflow-y: auto;
  padding: 4px 14px 80px;
}
/* 分项口径的一行（issue gofer-jlrc ③）：不抢主体，灰字；收件箱那条可点。 */
.ov-split {
  display: flex;
  flex-wrap: wrap;
  gap: 4px 10px;
  margin: 0;
  padding: 0 14px 8px;
  color: var(--ink-3);
  font-size: 11px;
}
.ov-split-link {
  color: var(--accent);
  text-decoration: none;
}
.ov-split-link:hover {
  text-decoration: underline;
}
</style>
