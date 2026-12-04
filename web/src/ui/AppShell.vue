<script setup lang="ts">
// 左上角品牌 logo：public/ 下的静态文件（与 favicon 同一张）。用绑定而不是字面 src，模板编译
// 才不会把它当成要打包导入的资源。
const BRAND_LOGO_URL = '/favicon.svg'
// 应用外壳（设计稿 §6、§16）：侧栏 / 图标栏、顶栏、信号带、手机标签栏与「更多」抽屉。
//
// 形态完全由视口宽度决定（utils/shell.ts 的 shellForm），不做路由级判断：
//   ≥1100 完整侧栏（可整体收起成图标栏）· 761–1099 图标栏 · ≤760 底部 5 标签 + 更多抽屉。
// 侧栏收起与节点区展开记在 localStorage（readShellPrefs / writeShellPrefs）。
// 页面内容由默认插槽给出，本组件只管外壳。
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import { RouterLink, useRoute, useRouter } from 'vue-router'
import { clearToken, hasToken } from '../store/auth'
import MailButton from '../components/MailButton.vue'
import QuickCapture from '../components/QuickCapture.vue'
import ThemeToggle from '../components/ThemeToggle.vue'
import NeedsMeButton from './NeedsMeButton.vue'
import WaitingPopCard from './WaitingPopCard.vue'
import CommandPalette from './CommandPalette.vue'
import Wire from './Wire.vue'
import LangToggle from './LangToggle.vue'
import Icon from './Icon.vue'
import { navIcon } from './icon'
import { PanelLeftClose, PanelLeftOpen, Search, Sparkles } from '@lucide/vue'
import { listRunners } from '../api/client'
import { getMetaCached, onMetaInvalidated } from '../api/metaCache'
import { liveStatus } from '../api/live'
import { decisionCount } from '../store/today'
import { inboxBadgeCount } from '../store/inbox'
import { createPoller } from '../utils/poller'
import { useTabBar } from '../utils/tabBar'
import { runnerOnline } from '../utils/runners'
import { t } from '../i18n'
import { staleBuild } from '../store/staleBuild'
import { updateLatest } from '../store/updateAvailable'
import { useWhoami } from '../store/whoami'
import { ceilingReadOnlyNotice } from '../utils/ceiling'
import { shouldShowCaptureEntry, shouldShowWorkBadge, workBadgeLabel, workCapturedCount, workNeedsMeCount } from '../store/workNeedsMe'
import { flowBadgeLabel, flowWaitingBadge, shouldShowFlowBadge } from '../store/flowsBadge'
import {
  DEFAULT_SHELL_PREFS,
  hasSidebar,
  hasTabBar,
  moreActive,
  moreItems,
  navItemActive,
  readShellPrefs,
  shellForm,
  sidebarExpanded,
  sidebarNavGroups,
  tabBarActive,
  tabBarItems,
  writeShellPrefs,
  type ShellPrefs,
} from '../utils/shell'

const route = useRoute()
const router = useRouter()

const prefs = ref<ShellPrefs>({ ...DEFAULT_SHELL_PREFS })
const viewportW = ref(typeof window === 'undefined' ? 0 : window.innerWidth)
const moreOpen = ref(false)
const paletteOpen = ref(false)
const readOnly = useWhoami().readOnly

const form = computed(() => shellForm(viewportW.value))
const showSidebar = computed(() => hasSidebar(form.value))
const expanded = computed(() => sidebarExpanded(form.value, prefs.value))
const hiddenNav = ref<string[]>([])
const groups = computed(() => sidebarNavGroups(hiddenNav.value))
const more = computed(() => moreItems(hiddenNav.value))
const tabs = computed(() => tabBarItems(hiddenNav.value))
const connected = ref(false)
// 手机底部标签栏的通用开关（utils/tabBar.ts）：页面（如工作台对话页）登记「这页收起底栏」，
// 这里只看登记结果，不认识任何具体路由。
const tabBar = useTabBar()
// 收起后从底部正中的小拉手手动展开过：选中某项、点空白处或换页面后再收起。
const tabsPeek = computed(() => hasTabBar(form.value) && tabBar.owners.value.length > 0 && tabBar.opened.value)

function loadNavHidden(): void {
  void getMetaCached().then((meta) => {
    hiddenNav.value = (meta.nav_hidden ?? []).filter((key) => key !== 'nav.today' && key !== 'nav.settings')
  }).catch(() => undefined)
}

const stopMetaInvalidated = onMetaInvalidated(loadNavHidden)
function savePrefs(): void {
  writeShellPrefs(prefs.value)
}

function toggleSidebar(): void {
  prefs.value = { ...prefs.value, collapsed: !prefs.value.collapsed }
  savePrefs()
}

function toggleNodes(): void {
  prefs.value = { ...prefs.value, nodesOpen: !prefs.value.nodesOpen }
  savePrefs()
}

// 服务端已更新、当前页面是旧构建：重载即拿到新资源（F8）。
function reloadPage(): void {
  window.location.reload()
}

// ---- 连接状态（顶栏 / 侧栏顶部同一份口径） ----
const connState = computed<{ cls: string; label: string }>(() => {
  if (!connected.value) return { cls: 'conn--off', label: t('shell.conn.offline') }
  switch (liveStatus.value) {
    case 'connected':
      return { cls: 'conn--on', label: t('shell.conn.connected') }
    case 'disconnected':
      return { cls: 'conn--down', label: t('shell.conn.disconnected') }
    case 'paused':
      return { cls: 'conn--wait', label: t('shell.conn.paused') }
    default:
      return { cls: 'conn--wait', label: t('shell.conn.reconnecting') }
  }
})

// ---- 运行节点摘要（侧栏底部默认收起，只显示一行） ----
const nodes = ref<Array<{ name: string; online: boolean }>>([])
async function refreshNodes(): Promise<void> {
  try {
    const resp = await listRunners()
    // 与运行节点页同一口径（utils/runners.runnerOnline）：worker 的在线值是 connected，不是 up。
    nodes.value = (resp.runners ?? []).map((r) => ({ name: r.name, online: runnerOnline(r.status) }))
  } catch {
    // 只是摘要：拉不到保持上一帧
  }
}
const nodePoller = createPoller(refreshNodes, 30_000)
const nodesOnline = computed(() => nodes.value.filter((n) => n.online).length)

function syncViewport(): void {
  if (typeof window !== 'undefined') viewportW.value = window.innerWidth
}

function logout(): void {
  clearToken()
  connected.value = false
  moreOpen.value = false
  void router.replace({ path: '/access' })
}

watch(
  () => route.path,
  () => {
    moreOpen.value = false
    // 换了页面：收起的手动展开状态复位（下一个对话页仍是默认收起）
    tabBar.close()
  },
)

onMounted(() => {
  prefs.value = readShellPrefs()
  connected.value = hasToken()
  loadNavHidden()
  window.addEventListener('resize', syncViewport)
  nodePoller.start()
})

onUnmounted(() => {
  window.removeEventListener('resize', syncViewport)
  nodePoller.stop()
  stopMetaInvalidated()
})
</script>

<template>
  <div
    class="shell"
    :class="{
      'shell--rail': showSidebar && !expanded,
      'shell--tabs': hasTabBar(form),
      'shell--handle': hasTabBar(form) && tabBar.hidden.value,
      'shell--more': moreOpen,
      'shell--fill': route.path === '/mail',
    }"
    data-test="app-shell"
    :data-form="form"
  >
    <!-- 侧栏 / 图标栏 -->
    <aside v-if="showSidebar" class="side" :class="{ 'side--rail': !expanded }" :aria-label="t('shell.nav')">
      <div class="side-head">
        <RouterLink to="/today" class="brand" :title="t('shell.home')">
          <img class="brand-mark" :src="BRAND_LOGO_URL" alt="" aria-hidden="true" width="24" height="24" data-test="brand-logo" />
          <span v-if="expanded" class="brand-name">gofer</span>
        </RouterLink>
        <span
          v-if="expanded"
          class="conn"
          :class="connState.cls"
          :title="connState.label"
          role="status"
          :aria-label="connState.label"
          data-testid="conn-state"
          ><span class="conn-dot"></span>{{ connState.label }}</span
        >
      </div>

      <nav class="side-nav">
        <section v-for="group in groups" :key="group.key" class="side-group">
          <h2 v-if="expanded" class="side-group-title">{{ t(group.key) }}</h2>
          <RouterLink
            v-for="item in group.items"
            :key="item.to"
            :to="item.to"
            class="side-link"
            :class="{ 'side-link--active': navItemActive(route.path, item.to) }"
            :title="t(item.key)"
            data-test="side-link"
          >
            <Icon :icon="navIcon(item.icon)" size="md" />
            <span v-if="expanded" class="side-label">{{ t(item.key) }}</span>
            <!-- 黄色徽标只给「需要人」的入口（§6.1）：今天 = 决策队列里要我现在处理的件数。
                 title 说明它是队列总数（含已看过 / 仅知会），与顶栏「待我决策」的收件箱未读
                 不是同一个数（issue gofer-jlrc ③）。 -->
            <span
              v-if="expanded && item.to === '/today' && decisionCount > 0"
              class="side-count"
              :title="t('shell.todayBadgeTitle', { n: decisionCount })"
              data-testid="today-needs-badge"
              >{{ decisionCount }}</span
            >
            <!-- 收件箱徽标只算「要处理」栏的未读（= /v1/inbox 的 total_unread），仅知会不进。 -->
            <span
              v-if="expanded && item.to === '/inbox' && inboxBadgeCount > 0"
              class="side-count"
              :title="t('inbox.badgeTitle', { n: inboxBadgeCount })"
              data-testid="inbox-badge"
              >{{ inboxBadgeCount }}</span
            >
            <span
              v-if="expanded && item.to === '/work' && shouldShowWorkBadge(workNeedsMeCount)"
              class="side-count"
              :title="`${workNeedsMeCount}`"
              data-testid="work-needs-me-badge"
              >{{ workBadgeLabel(workNeedsMeCount) }}</span
            >
            <!-- 流程徽标：现在在「等我」里的流程数（与「等我」里的流程卡一一对应）。 -->
            <span
              v-if="expanded && item.to === '/flows' && shouldShowFlowBadge(flowWaitingBadge)"
              class="side-count"
              :title="t('flows.badge.title', { n: flowWaitingBadge })"
              data-testid="flows-waiting-badge"
              >{{ flowBadgeLabel(flowWaitingBadge) }}</span
            >
          </RouterLink>
        </section>
      </nav>

      <div class="side-foot">
        <button
          class="nodes-summary"
          type="button"
          :aria-expanded="prefs.nodesOpen"
          data-test="nodes-summary"
          @click="toggleNodes"
        >
          <span class="nodes-dot" aria-hidden="true"></span>
          <span v-if="expanded">{{ t('shell.nodes.summary', { on: nodesOnline, total: nodes.length }) }}</span>
        </button>
        <ul v-if="prefs.nodesOpen && nodes.length" class="nodes-list" data-test="nodes-list">
          <li v-for="n in nodes" :key="n.name" class="node">
            <span class="node-dot" :class="{ 'node-dot--on': n.online }" aria-hidden="true"></span>
            <span class="node-name">{{ n.name }}</span>
          </li>
        </ul>
        <button
          v-if="form === 'desktop'"
          class="collapse-btn"
          type="button"
          :aria-label="expanded ? t('shell.collapse') : t('shell.expand')"
          :title="expanded ? t('shell.collapse') : t('shell.expand')"
          data-test="sidebar-toggle"
          @click="toggleSidebar"
        >
          <span aria-hidden="true" class="chev"><Icon :icon="expanded ? PanelLeftClose : PanelLeftOpen" size="sm" /></span>
        </button>
      </div>
    </aside>

    <div class="main">
      <!-- 顶栏 -->
      <header class="top">
        <RouterLink v-if="hasTabBar(form)" to="/today" class="brand brand--mobile">
          <img class="brand-mark" :src="BRAND_LOGO_URL" alt="" aria-hidden="true" width="24" height="24" data-test="brand-logo" />
        </RouterLink>
        <button
          class="search"
          type="button"
          :title="t('shell.search')"
          :aria-label="t('shell.search')"
          data-test="palette-open"
          @click="paletteOpen = true"
        >
          <Icon :icon="Search" size="sm" />
          <span class="search-label">{{ t('shell.search') }}</span>
          <kbd class="kbd search-kbd">Ctrl K</kbd>
        </button>

        <div class="top-right">
          <span
            v-if="hasTabBar(form)"
            class="conn conn--compact"
            :class="connState.cls"
            :title="connState.label"
            role="status"
            :aria-label="connState.label"
            data-testid="conn-state-mobile"
            ><span class="conn-dot"></span
          ></span>
          <span
            v-if="readOnly"
            class="readonly-badge"
            :title="ceilingReadOnlyNotice()"
            data-testid="readonly-badge"
            >{{ t('shell.readonly') }}</span
          >
          <button v-if="staleBuild" class="stale-build" type="button" :title="t('shell.stale')" @click="reloadPage">
            {{ t('shell.staleShort') }}
          </button>
          <RouterLink
            v-else-if="updateLatest"
            to="/settings/about"
            class="update-avail"
            :title="`gofer ${updateLatest}`"
            data-testid="update-available-badge"
            ><Icon :icon="Sparkles" size="sm" /> {{ updateLatest }}</RouterLink
          >
          <NeedsMeButton />
          <QuickCapture />
          <!-- 收集箱入口：只在有未处理条目时出现（设计稿 2026-11-01 §4.3） -->
          <RouterLink
            v-if="shouldShowCaptureEntry(workCapturedCount)"
            to="/work?tab=capture"
            class="capture-count"
            :title="t('shell.captureCountTitle', { n: workCapturedCount })"
            data-testid="capture-count"
            >{{ t('shell.captureCount', { n: workCapturedCount }) }}</RouterLink
          >
          <MailButton />
          <ThemeToggle />
          <LangToggle v-if="!hasTabBar(form)" />
        </div>
      </header>

      <Wire />

      <!-- 顶部「等我」弹卡（T5）：会话主体等回复 / 等批准时一次弹一件，其余 +N -->
      <WaitingPopCard />

      <main
        class="content"
        :class="{
          'content--workbench': route.path === '/workbench',
          'content--fill': route.path === '/mail',
        }"
      >
        <slot />
      </main>

      <!-- 手机底部标签栏 -->
      <!-- 被页面收起时（utils/tabBar.ts）：整条不渲染，只剩底部正中一个小拉手 -->
      <nav v-if="hasTabBar(form) && !tabBar.hidden.value" class="tabs" :aria-label="t('shell.nav')">
        <RouterLink
          v-for="item in tabs"
          :key="item.to"
          :to="item.to"
          class="tab"
          :class="{ 'tab--active': tabBarActive(route.path, tabs) === item.to }"
          @click="tabBar.close()"
        >
          <Icon :icon="navIcon(item.icon)" size="lg" />
          <span class="tab-label">{{ t(item.key) }}</span>
        </RouterLink>
        <button
          class="tab"
          :class="{ 'tab--active': moreActive(route.path, tabs) || moreOpen }"
          type="button"
          :aria-expanded="moreOpen"
          data-test="tab-more"
          @click="moreOpen = !moreOpen"
        >
          <Icon :icon="navIcon('more')" size="lg" />
          <span class="tab-label">{{ t('nav.more') }}</span>
        </button>
      </nav>
      <button
        v-else-if="hasTabBar(form) && tabBar.hidden.value"
        class="tabs-handle"
        type="button"
        :aria-label="t('shell.tabs.expand')"
        :title="t('shell.tabs.expand')"
        data-test="tabs-handle"
        @click="tabBar.open()"
      >
        <Icon :icon="navIcon('more')" size="sm" />
      </button>
    </div>

    <!-- 手动展开的菜单：点菜单以外的地方（空白处）收起 -->
    <div v-if="tabsPeek" class="tabs-scrim" data-test="tabs-scrim" @click.self="tabBar.close()"></div>

    <!-- 更多抽屉（手机） -->
    <div v-if="moreOpen && hasTabBar(form)" class="more-scrim" @click.self="moreOpen = false">
      <div class="more" role="dialog" aria-modal="true" :aria-label="t('nav.more')" data-test="more-sheet">
        <div class="more-grid">
          <RouterLink v-for="item in more" :key="item.to" :to="item.to" class="more-item">
            <Icon :icon="navIcon(item.icon)" size="lg" />
            <span class="more-label">{{ t(item.key) }}</span>
          </RouterLink>
        </div>
        <div class="more-actions">
          <ThemeToggle />
          <LangToggle />
          <button class="more-logout" type="button" @click="logout">{{ t('act.logout') }}</button>
        </div>
      </div>
    </div>

    <CommandPalette v-model:open="paletteOpen" :hidden="hiddenNav" />
    <!-- <CommandPalette v-model:open="paletteOpen" /> -->
  </div>
</template>

<style scoped>
.shell {
  display: flex;
  min-height: 100vh;
  background: var(--bg);
  color: var(--ink);
}
.shell--fill {
  height: 100vh;
  overflow: hidden;
}
@supports (height: 100dvh) {
  .shell--fill {
    height: 100dvh;
  }
}
.shell--tabs {
  flex-direction: column;
}
/* 底栏收起时给底部正中的拉手留出一条，页面内容（对话输入框的按钮）不会被它挡住。
   写死视口高度的页面（工作台）用 --tabs-handle-h 扣掉这一条，否则会多出滚动。 */
.shell--handle {
  --tabs-handle-h: calc(20px + env(safe-area-inset-bottom, 0px));
  padding-bottom: var(--tabs-handle-h);
}

/* ---- 侧栏 ---- */
.side {
  display: flex;
  flex-direction: column;
  width: 236px;
  flex: none;
  background: var(--surface-2);
  border-right: 1px solid var(--line);
  /* 侧栏固定为一屏高并贴住视口：页面再长，导航在 .side-nav 里自己滚，
     底部节点区始终停在窗口底部（不随右侧内容被推到很下面）。 */
  position: sticky;
  top: 0;
  height: 100vh;
  overflow: hidden;
  align-self: flex-start;
}
@supports (height: 100dvh) {
  .side {
    height: 100dvh;
  }
}
.side--rail {
  width: 64px;
}
.side-head {
  display: flex;
  align-items: center;
  gap: var(--s2);
  padding: var(--s3) var(--s3);
  min-height: 52px;
}
.brand {
  display: inline-flex;
  align-items: center;
  gap: var(--s2);
  color: var(--ink);
  font-weight: 600;
  font-size: var(--fs-md);
  text-decoration: none;
  white-space: nowrap;
}
.brand-mark {
  display: block;
  width: 24px;
  height: 24px;
  flex: none;
  /* 品牌 logo（public/favicon.svg：自带深色圆角底，浅色 / 深色主题都清楚） */
}
.conn {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  color: var(--ink-3);
  font-size: var(--fs-xs);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}
.conn-dot {
  width: 7px;
  height: 7px;
  border-radius: 50%;
  background: var(--idle);
  flex: none;
}
.conn--on {
  color: var(--done);
}
.conn--on .conn-dot {
  background: var(--done);
}
.conn--wait .conn-dot {
  background: var(--run);
}
.conn--down .conn-dot {
  background: var(--fail);
}

.side-nav {
  flex: 1;
  min-height: 0;
  overflow-y: auto;
  padding: var(--s1) var(--s2);
}
.side-group + .side-group {
  margin-top: var(--s3);
  padding-top: var(--s3);
  border-top: 1px solid var(--line);
}
.side-group-title {
  margin: 0 0 var(--s1);
  padding: 0 var(--s2);
  color: var(--ink-3);
  font-size: var(--fs-xs);
  font-weight: 600;
  letter-spacing: 0.04em;
}
.side-link {
  display: flex;
  align-items: center;
  gap: var(--s2);
  min-height: 32px;
  padding: 0 var(--s2);
  border-radius: var(--r-ctl);
  color: var(--ink-2);
  font-size: var(--fs-sm);
  text-decoration: none;
  white-space: nowrap;
}
.side--rail .side-link {
  justify-content: center;
  padding: 0;
}
.side-link:hover {
  background: var(--surface);
  color: var(--ink);
}
.side-link--active {
  background: var(--accent-soft);
  color: var(--accent);
}
.side-label {
  overflow: hidden;
  text-overflow: ellipsis;
}
.side-count {
  margin-left: auto;
  padding: 0 5px;
  border-radius: 999px;
  background: var(--need-soft);
  color: var(--need-ink);
  font-size: var(--fs-xs);
  font-variant-numeric: tabular-nums;
}

.side-foot {
  border-top: 1px solid var(--line);
  padding: var(--s2);
  display: flex;
  flex-direction: column;
  gap: var(--s1);
}
.nodes-summary {
  display: flex;
  align-items: center;
  gap: var(--s2);
  background: transparent;
  border: 0;
  color: var(--ink-3);
  font-size: var(--fs-xs);
  padding: 4px 2px;
  text-align: left;
  white-space: nowrap;
  overflow: hidden;
}
.nodes-summary:hover {
  color: var(--ink);
}
.nodes-dot {
  width: 7px;
  height: 7px;
  border-radius: 50%;
  background: var(--done);
  flex: none;
}
.side--rail .nodes-summary {
  justify-content: center;
}
.nodes-list {
  list-style: none;
  margin: 0;
  padding: 0 0 0 2px;
  max-height: 30vh;
  overflow-y: auto;
}
.node {
  display: flex;
  align-items: center;
  gap: 6px;
  font-size: var(--fs-xs);
  color: var(--ink-2);
  padding: 2px 0;
}
.node-dot {
  width: 6px;
  height: 6px;
  border-radius: 50%;
  background: var(--idle);
  flex: none;
}
.node-dot--on {
  background: var(--done);
}
.node-name {
  font-family: var(--font-mono);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.collapse-btn {
  display: flex;
  align-items: center;
  justify-content: center;
  align-self: stretch;
  min-height: 26px;
  background: transparent;
  border: 1px solid var(--line);
  border-radius: var(--r-ctl);
  color: var(--ink-3);
  padding: 2px 6px;
}
.collapse-btn:hover {
  color: var(--ink);
  border-color: var(--accent);
}

/* ---- 主区 ---- */
.main {
  flex: 1;
  min-width: 0;
  display: flex;
  flex-direction: column;
}
.top {
  display: flex;
  align-items: center;
  gap: var(--s3);
  padding: var(--s2) var(--s4);
  background: var(--surface);
  border-bottom: 1px solid var(--line);
  min-height: 52px;
}
.brand--mobile {
  flex: none;
}
.search {
  display: inline-flex;
  align-items: center;
  gap: var(--s2);
  min-width: 200px;
  padding: 5px 10px;
  background: var(--sunken);
  border: 1px solid var(--line);
  border-radius: var(--r-ctl);
  color: var(--ink-3);
  font-size: var(--fs-sm);
}
.search:hover {
  border-color: var(--line-strong);
  color: var(--ink-2);
}
.search-kbd {
  margin-left: auto;
}
.top-right {
  display: flex;
  align-items: center;
  gap: var(--s2);
  margin-left: auto;
  min-width: 0;
}
.readonly-badge {
  border: 1px solid var(--run);
  color: var(--run);
  border-radius: var(--r-ctl);
  padding: 3px 8px;
  font-size: var(--fs-xs);
  white-space: nowrap;
  flex: none;
}
.stale-build {
  background: var(--run);
  color: var(--accent-ink);
  border: 1px solid var(--run);
  border-radius: var(--r-ctl);
  padding: 4px 8px;
  font-size: var(--fs-xs);
  font-weight: 600;
}
.capture-count {
  border: 1px solid var(--line);
  color: var(--ink-2);
  border-radius: var(--r-ctl);
  padding: 3px 8px;
  font-size: var(--fs-xs);
  text-decoration: none;
  white-space: nowrap;
}
.capture-count:hover {
  color: var(--accent);
  border-color: var(--accent);
}

.update-avail {
  border: 1px solid var(--done);
  color: var(--done);
  border-radius: var(--r-ctl);
  padding: 3px 8px;
  font-size: var(--fs-xs);
  text-decoration: none;
  white-space: nowrap;
}

.content {
  flex: 1;
  min-width: 0;
  /* 页边距与宽度上限由页面容器 .page（ui/page.css）统一提供，这里不再加内边距；
     工作台 / 信箱是 .page--full，自己贴边布局。 */
  padding: 0;
  overflow-x: auto;
}
.content--workbench {
  padding: 0;
  overflow: hidden;
}
.content--fill {
  min-height: 0;
  overflow: hidden;
  display: flex;
  flex-direction: column;
}

/* ---- 手机标签栏 ---- */
.tabs {
  position: sticky;
  bottom: 0;
  z-index: 50;
  display: flex;
  align-items: stretch;
  background: var(--surface);
  border-top: 1px solid var(--line);
  padding-bottom: env(safe-area-inset-bottom, 0);
}
/* 收起后的展开按钮：底部正中一个横向拉手，贴在底部安全区之上，放中间是为了单手拇指好点；
   它占的那一条由 .shell--handle 的底部留白让出来，不压页面内容。 */
.tabs-handle {
  position: fixed;
  left: 50%;
  bottom: env(safe-area-inset-bottom, 0px);
  transform: translateX(-50%);
  z-index: 40;
  display: grid;
  place-items: center;
  width: 64px;
  height: 20px;
  padding: 0;
  background: var(--surface);
  border: 1px solid var(--line);
  border-bottom: 0;
  border-radius: var(--r-chip) var(--r-chip) 0 0;
  color: var(--ink-3);
  opacity: 0.8;
  cursor: pointer;
}
.tabs-handle:hover,
.tabs-handle:focus-visible {
  opacity: 1;
  color: var(--ink);
}
/* 手动展开时的空白遮罩：点一下就收起（不挡底栏本身：底栏 z-index 更高） */
.tabs-scrim {
  position: fixed;
  inset: 0;
  z-index: 45;
  background: transparent;
}
.tab {
  flex: 1 1 0;
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 2px;
  padding: 7px 2px;
  background: transparent;
  border: 0;
  color: var(--ink-3);
  font-size: var(--fs-xs);
  text-decoration: none;
}
.tab--active {
  color: var(--accent);
}

/* ---- 更多抽屉 ---- */
.more-scrim {
  position: fixed;
  inset: 0;
  z-index: 80;
  background: var(--scrim);
  display: flex;
  align-items: flex-end;
}
.more {
  width: 100%;
  background: var(--surface);
  border-radius: var(--r-sheet) var(--r-sheet) 0 0;
  border-top: 1px solid var(--line-strong);
  padding: var(--s4) var(--s3) var(--s5);
  max-height: 70vh;
  overflow-y: auto;
}
.more-grid {
  display: grid;
  grid-template-columns: repeat(3, 1fr);
  gap: var(--s2);
}
.more-item {
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 4px;
  padding: var(--s3) 4px;
  border-radius: var(--r-panel);
  background: var(--surface-2);
  color: var(--ink);
  font-size: var(--fs-sm);
  text-decoration: none;
}
.more-label {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  max-width: 100%;
}
.more-actions {
  display: flex;
  align-items: center;
  gap: var(--s2);
  margin-top: var(--s4);
  padding-top: var(--s3);
  border-top: 1px solid var(--line);
}
.more-logout {
  margin-left: auto;
  background: transparent;
  border: 1px solid var(--line);
  border-radius: var(--r-ctl);
  color: var(--ink-2);
  padding: 5px 10px;
  font-size: var(--fs-sm);
}

/* ---- 断点：761–1099 图标栏、≤760 手机 ---- */
@media (max-width: 1099px) {
  .side-link {
    justify-content: center;
    padding: 0;
  }
  .side-group-title {
    display: none;
  }
}
@media (max-width: 760px) {
  .shell {
    min-height: 100dvh;
  }
  .top {
    gap: var(--s2);
    padding: var(--s2) var(--s3);
  }
  .search {
    min-width: 0;
    flex: none;
    padding: 5px 8px;
  }
  .search-label,
  .search-kbd {
    display: none;
  }
  .top-right {
    gap: var(--s1);
  }
  .content {
    padding: 0;
  }
  .conn--compact {
    display: inline-flex;
  }
}
</style>
