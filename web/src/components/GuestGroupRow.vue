<script setup lang="ts">
// 访客组列表的一行（/guests）：标题、项目、绑定会话、成员数、剩余时间、状态。
// 标题与项目都是服务端 / 访客提供的内容，按纯文本渲染（插值），不解析 HTML。
import { computed } from 'vue'
import { RouterLink } from 'vue-router'
import { t } from '../i18n'
import { fmtDateTime, fmtDuration } from '../api/time'
import type { GuestGroupView } from '../api/types'
import { guestRemainingSec, guestStateKey } from '../utils/guestGroups'

const props = defineProps<{ group: GuestGroupView; nowSec: number }>()

const stateKey = computed(() => guestStateKey(props.group, props.nowSec))
// 样式用的短名（open / expiring / expired / closed），与 i18n key 分开：类名里不能带点。
const stateSlug = computed(() => stateKey.value.replace('guests.state.', ''))
const remainingSec = computed(() => guestRemainingSec(props.group.expires_at, props.nowSec))
const remainingText = computed(() =>
  remainingSec.value > 0
    ? t('guests.remaining.label', { text: fmtDuration(remainingSec.value) })
    : t('guests.remaining.none'),
)
</script>

<template>
  <li class="guest-row" :data-test="`guest-row-${group.id}`">
    <RouterLink class="row-link" :to="`/guests/${encodeURIComponent(group.id)}`">
      <span class="row-main">
        <span class="row-title" data-test="guest-row-title">{{ group.title || group.id }}</span>
        <span class="row-meta">
          <span class="chip mono" data-test="guest-row-project">{{ group.project || '—' }}</span>
          <span class="chip mono" data-test="guest-row-session">{{ t('guests.detail.session') }} {{ group.session_id }}</span>
          <span class="chip mono" data-test="guest-row-members">{{ t('guests.detail.members') }} {{ group.members }}</span>
        </span>
      </span>
      <span class="row-right">
        <span class="state" :class="`state--${stateSlug}`" data-test="guest-row-state">{{ t(stateKey) }}</span>
        <span class="remaining mono" data-test="guest-row-remaining">{{ remainingText }}</span>
        <span class="expires mono" data-test="guest-row-expires">{{ fmtDateTime(group.expires_at) }}</span>
      </span>
    </RouterLink>
  </li>
</template>

<style scoped>
.guest-row { list-style: none; }
.row-link {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: var(--s2);
  padding: 10px var(--s3);
  border: 1px solid var(--line);
  border-radius: var(--r-panel);
  background: var(--surface);
  color: var(--ink);
}
.row-link:hover { border-color: var(--accent); }
.row-main { display: flex; flex-direction: column; gap: 4px; min-width: 0; }
.row-title { font-size: var(--fs-md); color: var(--ink); overflow-wrap: anywhere; }
.row-meta { display: flex; flex-wrap: wrap; gap: 6px; font-size: var(--fs-xs); color: var(--ink-3); }
.chip { padding: 1px 6px; border: 1px solid var(--line); border-radius: var(--r-chip); overflow-wrap: anywhere; }
.row-right { display: flex; align-items: center; gap: var(--s2); font-size: var(--fs-sm); }
.state { padding: 1px 8px; border: 1px solid var(--line-strong); border-radius: var(--r-chip); font-size: var(--fs-xs); color: var(--ink-2); }
.state--open { color: var(--done); border-color: var(--done); }
.state--expiring { color: var(--need-ink); border-color: var(--need); }
.state--expired, .state--closed { color: var(--ink-3); }
.remaining { color: var(--ink-2); }
.expires { color: var(--ink-3); font-size: var(--fs-xs); }
@media (max-width: 760px) {
  .row-link { flex-direction: column; align-items: flex-start; }
  .row-right { flex-wrap: wrap; }
}
</style>
