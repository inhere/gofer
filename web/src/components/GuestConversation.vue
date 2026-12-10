<script setup lang="ts">
// 一位（或全部）访客的往来列表（/guests/:id）。这里是访客内容的唯一渲染处：
// 正文、文件名、成员名一律用插值输出（Vue 会转义），不解析 HTML / markdown ——
// 访客写什么就原样显示成文字。
import { t } from '../i18n'
import { fmtAgo } from '../api/time'
import type { GuestFileRef, GuestOwnerMessage } from '../api/types'
import { guestDirKey, guestMessageKey } from '../utils/guestGroups'

defineProps<{ messages: GuestOwnerMessage[]; nowSec: number }>()
defineEmits<{ download: [file: GuestFileRef] }>()
</script>

<template>
  <ul class="convo" data-test="guest-convo">
    <li
      v-for="m in messages"
      :key="guestMessageKey(m)"
      class="msg"
      :class="`msg--${m.dir}`"
      :data-test="`guest-msg-${guestMessageKey(m)}`"
    >
      <div class="msg-head mono">
        <span class="dir" data-test="guest-msg-dir">{{ t(guestDirKey(m.dir)) }}</span>
        <!-- 访客发来的消息，名字是发信人；本方的回复，名字是收信人（写成「发给 …」，免得像是你的名字）。 -->
        <span v-if="m.dir === 'in'" class="name" data-test="guest-msg-name">{{ m.member_name || m.member }}</span>
        <span v-else-if="m.dir === 'out'" class="name" data-test="guest-msg-name">{{ t('guests.msg.to', { name: m.member_name || m.member }) }}</span>
        <span class="at">{{ fmtAgo(m.at, nowSec) }}</span>
      </div>
      <p v-if="m.text" class="msg-text" data-test="guest-msg-text">{{ m.text }}</p>
      <p v-if="m.secret_hit && m.secret_hit.length" class="msg-secret" data-test="guest-msg-secret">
        {{ t('guests.msg.secret', { rules: m.secret_hit.join(', ') }) }}
      </p>
      <div v-if="m.files && m.files.length" class="msg-files" data-test="guest-msg-files">
        <span class="files-label">{{ t('guests.msg.files') }}</span>
        <button
          v-for="f in m.files"
          :key="f.id"
          type="button"
          class="file mono"
          :title="t('guests.msg.download', { name: f.name })"
          :data-test="`guest-file-${f.id}`"
          @click="$emit('download', f)"
        >
          {{ f.name }}
        </button>
      </div>
    </li>
  </ul>
</template>

<style scoped>
.convo { display: flex; flex-direction: column; gap: var(--s2); margin: 0; padding: 0; list-style: none; }
.msg {
  padding: 8px var(--s3);
  border: 1px solid var(--line);
  border-radius: var(--r-panel);
  background: var(--surface);
  min-width: 0;
}
.msg--out { background: var(--surface-2); }
.msg--sys { border-style: dashed; color: var(--ink-3); }
.msg-head { display: flex; flex-wrap: wrap; align-items: center; gap: var(--s2); font-size: var(--fs-xs); color: var(--ink-3); }
.dir { padding: 0 6px; border: 1px solid var(--line-strong); border-radius: var(--r-chip); }
.name { color: var(--ink-2); overflow-wrap: anywhere; }
.msg-text {
  margin: 6px 0 0;
  font-size: var(--fs-md);
  color: var(--ink);
  white-space: pre-wrap;
  overflow-wrap: anywhere;
}
.msg-secret { margin: 6px 0 0; font-size: var(--fs-xs); color: var(--need-ink); }
.msg-files { display: flex; flex-wrap: wrap; align-items: center; gap: var(--s2); margin-top: 6px; }
.files-label { font-size: var(--fs-xs); color: var(--ink-3); }
.file {
  padding: 2px 8px;
  font-size: var(--fs-xs);
  color: var(--accent);
  background: var(--surface-2);
  border: 1px solid var(--line-strong);
  border-radius: var(--r-chip);
  cursor: pointer;
  overflow-wrap: anywhere;
  text-align: left;
}
.file:hover { border-color: var(--accent); }
</style>
