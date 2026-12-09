<script setup lang="ts">
// issue 抽屉的外壳：Drawer（Esc / 焦点循环）+ 标题行（编号、「在新页面打开」）+ 共用正文
// IssueDetailBody。正文与保存 / 评论的行为都在那两边，这里只转发意图。
import { RouterLink } from 'vue-router'
import Drawer from '../ui/Drawer.vue'
import IssueDetailBody from './IssueDetailBody.vue'
import type { IssueNode } from '../utils/issueTree'
import type { DocContext } from '../utils/docPath'
import type { TrackerIssueView } from '../api/types'
import { t } from '../i18n'

const props = defineProps<{ issue: TrackerIssueView; saving: boolean; expectedRev: number; allIssues?: IssueNode[]; writeBlock?: string; docContext?: DocContext; trackerId?: string }>()
const emit = defineEmits<{
  (event: 'close'): void
  (event: 'save', value: { title: string; status: string; priority: number; description: string }): void
  (event: 'comment', text: string): void
  (event: 'open-issue', id: string): void
}>()

// 「在新页面打开」带到独立详情页的仓库：同一 id 可能存在于多个仓库，详情页不猜。
function detailQuery(): Record<string, string> {
  return props.trackerId ? { tracker: props.trackerId } : {}
}
</script>

<template>
  <!-- 侧抽屉外壳换成统一的 ui/Drawer（设计稿 §7.3、§8）：Esc 关闭、焦点循环与归还由它负责。 -->
  <Drawer :model-value="true" :label="`${t('issues.drawer.title')} · ${issue.id}`" width="520px" @update:model-value="emit('close')">
    <div class="drawer-head">
      <p class="issue-id mono" data-test="drawer-issue-id">{{ issue.id }}</p>
      <RouterLink class="open-page" :to="{ path: `/issues/${encodeURIComponent(issue.id)}`, query: detailQuery() }" data-test="open-issue-page">{{ t('issues.drawer.openPage') }}</RouterLink>
    </div>
    <IssueDetailBody
      :issue="issue"
      :saving="saving"
      :expected-rev="expectedRev"
      :all-issues="allIssues"
      :write-block="writeBlock"
      :doc-context="docContext"
      @save="emit('save', $event)"
      @comment="emit('comment', $event)"
      @open-issue="emit('open-issue', $event)"
    />
  </Drawer>
</template>

<style scoped>
.drawer-head {
  display: flex;
  align-items: baseline;
  justify-content: space-between;
  gap: var(--s2);
  margin-bottom: var(--s2);
}
.issue-id {
  margin: 0;
  color: var(--accent);
  font-size: var(--fs-sm);
}
.open-page {
  color: var(--ink-3);
  font-size: var(--fs-xs);
  white-space: nowrap;
}
.open-page:hover {
  color: var(--accent);
}
</style>
