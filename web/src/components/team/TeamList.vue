<script setup lang="ts">
// 团队列表（/team 不带 id，issue gofer-b75p）：一行一个团队——名字、项目、leader 座位名、成员数，
// 「等我」里还挂着这个团队的卡时加一个标记；点一行进团队详情 /team?id=<id>。
//
// 顶部一个「新建团队」按钮（emit create，对话框在页面里）：没有 seat.manage.others 或只读上限时
// 灰显，原因挂 title（createBlock）。
//
// 行是 RouterLink（可以右键在新窗口打开），数据由 store/team.ts 的 loadTeamList 读，
// 这里只负责把行摆出来 + 三种非正常状态（读不到 / 加载中 / 还没有团队）。
import { RouterLink } from 'vue-router'
import { ChevronRight, Plus } from '@lucide/vue'
import { t } from '../../i18n'
import Icon from '../../ui/Icon.vue'
import { teamLink, type TeamListRow } from '../../utils/team'

defineProps<{
  rows: TeamListRow[]
  loading?: boolean
  error?: string
  // 不能新建的原因（权限 / 只读上限）：空 = 可以点。
  createBlock?: string
}>()

const emit = defineEmits<{ (e: 'create'): void }>()
</script>

<template>
  <section class="team-list-wrap">
    <div class="team-list-head">
      <button
        class="team-create"
        type="button"
        :disabled="!!createBlock"
        :title="createBlock || undefined"
        data-test="team-list-create"
        @click="emit('create')"
      >
        <Icon :icon="Plus" size="sm" />
        {{ t('team.list.create') }}
      </button>
    </div>
    <p v-if="error" class="list-note list-note--fail" data-test="team-list-error">
      {{ t('team.list.error', { msg: error }) }}
    </p>
    <p v-else-if="loading && rows.length === 0" class="list-empty mono" data-test="team-list-loading">
      {{ t('team.loading') }}
    </p>
    <p v-else-if="rows.length === 0" class="list-empty" data-test="team-list-empty">
      {{ t('team.list.empty') }}
    </p>
    <ul v-else class="team-list" data-test="team-list">
      <li v-for="row in rows" :key="row.id">
        <RouterLink class="team-item" :to="teamLink(row.id)" :data-test="`team-row-${row.id}`">
          <span class="row-main">
            <span class="row-name" :data-test="`team-row-name-${row.id}`" :title="row.name">{{ row.name }}</span>
            <span class="row-project mono" :data-test="`team-row-project-${row.id}`">{{ row.project }}</span>
          </span>
          <span class="row-meta mono">
            <span class="row-leader" :data-test="`team-row-leader-${row.id}`">
              {{ row.leader ? t('team.list.leader', { name: row.leader }) : t('team.list.leaderUnknown') }}
            </span>
            <span class="row-members" :data-test="`team-row-members-${row.id}`">
              {{ row.members === null ? t('team.list.membersUnknown') : t('team.list.members', { n: row.members }) }}
            </span>
            <span v-if="row.waiting" class="row-waiting" :data-test="`team-row-waiting-${row.id}`">
              {{ t('team.list.waiting') }}
            </span>
          </span>
          <Icon :icon="ChevronRight" size="sm" />
        </RouterLink>
      </li>
    </ul>
  </section>
</template>

<style scoped>
.team-list-wrap {
  min-width: 0;
}
.team-list-head {
  display: flex;
  justify-content: flex-end;
  margin-bottom: var(--s2);
}
.team-create {
  display: inline-flex;
  align-items: center;
  gap: var(--s1);
  min-height: 34px;
  padding: 0 var(--s3);
  background: var(--accent);
  border: 1px solid var(--accent);
  border-radius: var(--r-ctl);
  color: var(--accent-ink);
  font: inherit;
  font-size: var(--fs-sm);
  font-weight: 600;
  cursor: pointer;
}
.team-create:disabled {
  opacity: 0.45;
  cursor: default;
}
.team-create:focus-visible {
  outline: 2px solid var(--focus);
  outline-offset: 1px;
}
.list-note {
  margin: 0 0 var(--s3);
  padding: var(--s3);
  background: var(--surface-2);
  border-radius: var(--r-panel);
  color: var(--ink-2);
  font-size: var(--fs-sm);
}
.list-note--fail {
  color: var(--fail);
}
.list-empty {
  padding: var(--s4) 0;
  color: var(--ink-3);
  font-size: var(--fs-sm);
}
.team-list {
  list-style: none;
  margin: 0;
  padding: 0;
  display: flex;
  flex-direction: column;
  gap: 2px;
}
.team-item {
  display: flex;
  align-items: center;
  gap: var(--s3);
  padding: var(--s2) var(--s3);
  background: var(--surface);
  border: 1px solid var(--line);
  border-radius: var(--r-ctl);
  color: var(--ink);
  text-decoration: none;
}
.team-item:hover {
  border-color: var(--accent);
}
.team-item:focus-visible {
  outline: 2px solid var(--focus);
  outline-offset: -2px;
}
.row-main {
  display: flex;
  align-items: baseline;
  gap: var(--s2);
  min-width: 0;
}
.row-name {
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  font-size: var(--fs-sm);
  font-weight: 600;
}
.row-project {
  flex: none;
  color: var(--ink-3);
  font-size: var(--fs-xs);
}
.row-meta {
  display: flex;
  align-items: center;
  gap: var(--s2);
  margin-left: auto;
  color: var(--ink-3);
  font-size: var(--fs-xs);
}
.row-waiting {
  padding: 0 6px;
  border: 1px solid var(--need);
  border-radius: 999px;
  color: var(--need);
}
@media (max-width: 760px) {
  .team-item {
    flex-wrap: wrap;
    gap: var(--s1) var(--s2);
    padding: var(--s3);
  }
  .row-meta {
    margin-left: 0;
  }
  .team-create {
    min-height: 40px;
  }
}
</style>
