<script setup lang="ts">
// 消息全屏查看层（双击对话里的消息打开）：完整内容、保留原渲染（markdown / 代码块）、可滚动。
// 关闭：右上角按钮、Esc、手机返回手势（history state 由 utils/messageFullscreen.ts 管）。
// 挂载在 components/ConversationTimeline.vue 里，所以工作台对话、job 详情「消息」、会话抽屉
// 三处对话的正文块都能双击全屏。
import { onBeforeUnmount, onMounted } from 'vue'
import { X } from '@lucide/vue'
import Icon from '../ui/Icon.vue'
import MarkdownBlock from './MarkdownBlock.vue'
import AttachmentThumbs from './AttachmentThumbs.vue'
import { t } from '../i18n'
import type { ConversationMessageEntry } from '../utils/conversationTimeline'

defineProps<{
  entry: ConversationMessageEntry
}>()

const emit = defineEmits<{ (e: 'close'): void }>()

function onKeydown(event: KeyboardEvent): void {
  if (event.key !== 'Escape') return
  // 先停下：Esc 不再传给页面的其它监听（抽屉 / 工作台快捷键）
  event.stopPropagation()
  event.preventDefault()
  emit('close')
}

// 全屏层盖住整页：背景不跟着滚，Esc 关闭。
onMounted(() => {
  window.addEventListener('keydown', onKeydown, true)
  document.body.style.overflow = 'hidden'
})

onBeforeUnmount(() => {
  window.removeEventListener('keydown', onKeydown, true)
  document.body.style.overflow = ''
})
</script>

<template>
  <div class="mf-layer" data-test="message-fullscreen" role="dialog" aria-modal="true" :aria-label="t('conversation.fullscreen.label')">
    <header class="mf-head">
      <span class="mf-who">
        <span class="mf-name">{{ entry.label }}</span>
        <span v-if="entry.time" class="mf-time" :title="entry.timeTitle">{{ entry.time }}</span>
      </span>
      <button
        class="mf-close"
        type="button"
        :aria-label="t('act.close')"
        :title="t('act.close')"
        data-test="message-fullscreen-close"
        @click="emit('close')"
      >
        <Icon :icon="X" size="sm" />
      </button>
    </header>
    <div class="mf-body" data-test="message-fullscreen-body">
      <MarkdownBlock :text="entry.text" />
      <AttachmentThumbs v-if="entry.attachments?.length" :items="entry.attachments" />
      <span v-if="entry.truncated" class="mf-truncated">{{ t('conversation.truncated') }}</span>
    </div>
  </div>
</template>

<style scoped>
.mf-layer {
  position: fixed;
  inset: 0;
  z-index: 100;
  display: flex;
  flex-direction: column;
  background: var(--bg);
  color: var(--ink);
}
.mf-head {
  flex: none;
  display: flex;
  align-items: center;
  gap: var(--s2);
  padding: var(--s2) var(--s3);
  padding-top: calc(var(--s2) + env(safe-area-inset-top, 0px));
  background: var(--surface);
  border-bottom: 1px solid var(--line);
}
.mf-who {
  display: flex;
  align-items: baseline;
  gap: var(--s2);
  min-width: 0;
  overflow: hidden;
}
.mf-name {
  font-size: var(--fs-sm);
  font-weight: 600;
  white-space: nowrap;
}
.mf-time {
  color: var(--ink-3);
  font-size: var(--fs-xs);
  white-space: nowrap;
}
.mf-close {
  margin-left: auto;
  flex: none;
  display: grid;
  place-items: center;
  min-width: 40px;
  min-height: 40px;
  background: transparent;
  border: 1px solid var(--line);
  border-radius: var(--r-ctl);
  color: var(--ink-2);
  font: inherit;
  cursor: pointer;
}
.mf-close:hover {
  color: var(--ink);
  border-color: var(--line-strong);
}
.mf-close:focus-visible {
  outline: 2px solid var(--focus);
  outline-offset: 1px;
}
/* 正文区：整层里唯一滚动的地方，最大宽度与页面一致（长行由 .msg-body 自己处理） */
.mf-body {
  flex: 1;
  min-height: 0;
  overflow-y: auto;
  padding: var(--s4) var(--s4) calc(var(--s6) + env(safe-area-inset-bottom, 0px));
  width: 100%;
  max-width: var(--page-max);
  margin-inline: auto;
  -webkit-overflow-scrolling: touch;
}
.mf-truncated {
  display: inline-block;
  margin-top: 5px;
  color: var(--time);
  font-size: var(--fs-xs);
}
@media (max-width: 760px) {
  .mf-body {
    padding: var(--s3) var(--s3) calc(var(--s5) + env(safe-area-inset-bottom, 0px));
  }
}
</style>
