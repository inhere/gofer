// 外壳（AppShell）的纯逻辑：断点形态、本地记忆、导航分组、命令面板筛选。
//
// 设计稿 §6：桌面（≥1100）是完整侧栏、761–1099 是 64px 图标栏、≤760 是底部 5 标签 + 更多抽屉。
// 三种形态按「视口宽度」决定，不做容器查询；侧栏是否收起、节点区是否展开都记在 localStorage
// （`gofer.shell`），与设计稿 §16 的两条追加要求一致。这里只放纯函数，DOM / 组件在 ui/AppShell.vue。

// 图标名只借类型：图标组件表在 ui/icon.ts，这里是纯逻辑模块，不引入组件运行时代码。
import type { NavIcon } from '../ui/icon'

// 断点：与设计稿 §4.3 一致（只保留这三个口径）。
export const SHELL_MOBILE_MAX = 760
export const SHELL_RAIL_MAX = 1099

export type ShellForm = 'tabs' | 'rail' | 'desktop'

// shellForm：视口宽度 → 导航形态。取不到宽度（0 / 负数）按桌面处理，避免 SSR 抖动成手机布局。
export function shellForm(width: number): ShellForm {
  if (!(width > 0)) return 'desktop'
  if (width <= SHELL_MOBILE_MAX) return 'tabs'
  if (width <= SHELL_RAIL_MAX) return 'rail'
  return 'desktop'
}

// hasSidebar / hasTabBar：两种形态各自挂哪个导航容器。
export function hasSidebar(form: ShellForm): boolean {
  return form !== 'tabs'
}
export function hasTabBar(form: ShellForm): boolean {
  return form === 'tabs'
}

// sidebarExpanded：侧栏是否展开成 236px 的完整形态。
// 手机没有侧栏；图标栏宽度下强制图标栏（本地记忆只在桌面档生效，缩到平板再回来还认原来的选择）。
export function sidebarExpanded(form: ShellForm, prefs: ShellPrefs): boolean {
  if (form === 'tabs') return false
  if (form === 'rail') return false
  return !prefs.collapsed
}

// ---- 本地记忆（localStorage `gofer.shell`） ----

export interface ShellPrefs {
  // 侧栏收起成图标栏（桌面档）
  collapsed: boolean
  // 侧栏底部运行节点区展开（默认收起，只显示一行摘要）
  nodesOpen: boolean
}

export const SHELL_PREFS_KEY = 'gofer.shell'

export const DEFAULT_SHELL_PREFS: ShellPrefs = { collapsed: false, nodesOpen: false }

// 只依赖 getItem / setItem，测试里传内存实现即可。
export interface StorageLike {
  getItem(key: string): string | null
  setItem(key: string, value: string): void
}

function defaultStorage(): StorageLike | null {
  try {
    if (typeof localStorage === 'undefined') return null
    return localStorage
  } catch {
    return null
  }
}

// parseShellPrefs：坏值一律回落默认（隐私模式、手改过的值）。
export function parseShellPrefs(raw: string | null | undefined): ShellPrefs {
  if (!raw) return { ...DEFAULT_SHELL_PREFS }
  let parsed: unknown
  try {
    parsed = JSON.parse(raw)
  } catch {
    return { ...DEFAULT_SHELL_PREFS }
  }
  if (!parsed || typeof parsed !== 'object') return { ...DEFAULT_SHELL_PREFS }
  const o = parsed as Record<string, unknown>
  return {
    collapsed: o.collapsed === true,
    nodesOpen: o.nodesOpen === true,
  }
}

export function readShellPrefs(storage: StorageLike | null = defaultStorage()): ShellPrefs {
  if (!storage) return { ...DEFAULT_SHELL_PREFS }
  try {
    return parseShellPrefs(storage.getItem(SHELL_PREFS_KEY))
  } catch {
    return { ...DEFAULT_SHELL_PREFS }
  }
}

export function writeShellPrefs(prefs: ShellPrefs, storage: StorageLike | null = defaultStorage()): void {
  if (!storage) return
  try {
    storage.setItem(SHELL_PREFS_KEY, JSON.stringify({ collapsed: prefs.collapsed, nodesOpen: prefs.nodesOpen }))
  } catch {
    // 隐私模式 / 禁用存储：仅当前会话生效
  }
}

// ---- 导航分组（设计稿 §6.1） ----
//
// 图标是 lucide 的语义名（ui/icon.ts 的 NAV_ICONS），名称一律走 i18n 的 nav.*，
// 与顶栏 / 页面标题同源。
export interface ShellNavItem {
  // 路由；/jobs 是任务列表（旧 /board 重定向过来）
  to: string
  // i18n key（nav.*）
  key: string
  // 图标（ui/icon.ts 的 NAV_ICONS）：侧栏、图标栏、手机标签、更多抽屉共用
  icon: NavIcon
}

export interface ShellNavGroup {
  // 分组名（i18n key）
  key: string
  items: ShellNavItem[]
}

export const SHELL_NAV_GROUPS: readonly ShellNavGroup[] = [
  {
    key: 'nav.group.core',
    items: [
      { to: '/today', key: 'nav.today', icon: 'today' },
      { to: '/workbench', key: 'nav.workbench', icon: 'workbench' },
      { to: '/work', key: 'nav.work', icon: 'work' },
      { to: '/plans', key: 'nav.plans', icon: 'plans' },
      { to: '/flows', key: 'nav.flows', icon: 'flows' },
      { to: '/jobs', key: 'nav.jobs', icon: 'jobs' },
      { to: '/sessions', key: 'nav.sessions', icon: 'sessions' },
      // 团队（计划 2026-11-26 §2.6）：leader 与成员、成员之间的信件与 leader 评估。
      { to: '/team', key: 'nav.team', icon: 'team' },
    ],
  },
  {
    key: 'nav.group.collab',
    items: [
      // 收件箱（design 2026-10-28）：要处理 / 仅知会两栏，排在协作组第一位。
      { to: '/inbox', key: 'nav.inbox', icon: 'inbox' },
      { to: '/mail', key: 'nav.mail', icon: 'mail' },
      // 访客组（设计 2026-12-09）：外部访客的对话组，绑定的专用会话负责唤醒与回复。
      { to: '/guests', key: 'nav.guests', icon: 'guests' },
      { to: '/review', key: 'nav.review', icon: 'review' },
      { to: '/approvals', key: 'nav.approvals', icon: 'review' },
      { to: '/issues', key: 'nav.issues', icon: 'issues' },
      // 记忆（issue gofer-hez1）：原 Issues 页的记忆页签，独立成页后放进「协作」组。
      { to: '/memory', key: 'nav.memory', icon: 'memory' },
      { to: '/dashboard', key: 'nav.dashboard', icon: 'dashboard' },
    ],
  },
  {
    key: 'nav.group.auto',
    items: [
      { to: '/workflows', key: 'nav.workflows', icon: 'workflows' },
      { to: '/schedules', key: 'nav.schedules', icon: 'schedules' },
    ],
  },
  {
    key: 'nav.group.infra',
    items: [
      { to: '/runners', key: 'nav.runners', icon: 'runners' },
      { to: '/agents', key: 'nav.agents', icon: 'agents' },
      { to: '/projects', key: 'nav.projects', icon: 'projects' },
      { to: '/settings', key: 'nav.settings', icon: 'settings' },
    ],
  },
]

// sidebarNavGroups：侧栏去掉手机专属项（手机「更多」里才放的主题/语言不在这里）。
export function sidebarNavGroups(hidden: readonly string[] = []): ShellNavGroup[] {
  const blocked = new Set(hidden)
  return SHELL_NAV_GROUPS.map((g) => ({ key: g.key, items: g.items.filter((it) => !blocked.has(it.key) || it.key === 'nav.today' || it.key === 'nav.settings') }))
    .filter((g) => g.items.length > 0)
}

// 手机底部标签：今天 / 工作台 / 任务 / 计划 / 更多（§16-3：工作项放「更多」第一位）。
export const TAB_BAR_ITEMS: readonly ShellNavItem[] = [
  { to: '/today', key: 'nav.today', icon: 'today' },
  { to: '/workbench', key: 'nav.workbench', icon: 'workbench' },
  { to: '/jobs', key: 'nav.jobs', icon: 'jobs' },
  { to: '/plans', key: 'nav.plans', icon: 'plans' },
]

// moreItems：更多抽屉里的宫格，工作项排第一（§16-3）。
export function tabBarItems(hidden: readonly string[] = []): ShellNavItem[] {
  const blocked = new Set(hidden)
  const candidates = [...TAB_BAR_ITEMS, ...moreItems()]
  return candidates.filter((it) => !blocked.has(it.key) || it.key === 'nav.today' || it.key === 'nav.settings').slice(0, 4)
}

export function moreItems(hidden: readonly string[] = []): ShellNavItem[] {
  const blocked = new Set(hidden)
  const first: ShellNavItem = { to: '/work', key: 'nav.work', icon: 'work' }
  const rest: ShellNavItem[] = []
  for (const g of SHELL_NAV_GROUPS) {
    for (const it of g.items) {
      if (it.to === '/today' || it.to === '/workbench' || it.to === '/jobs' || it.to === '/plans' || it.to === '/work') continue
      if (blocked.has(it.key) && it.key !== 'nav.settings') continue
      rest.push(it)
    }
  }
  return [first, ...rest].filter((it) => !blocked.has(it.key) || it.key === 'nav.settings')
}

// navItemActive：当前路径是否落在该项上（含子页，如 /plans/:id、/jobs/:id）。
export function navItemActive(path: string, to: string): boolean {
  if (path === to) return true
  return path.startsWith(`${to}/`)
}

// tabBarActive / moreActive：手机标签与「更多」的高亮。
export function tabBarActive(path: string, items: readonly ShellNavItem[] = TAB_BAR_ITEMS): string | null {
  for (const it of items) if (navItemActive(path, it.to)) return it.to
  return null
}

export function moreActive(path: string, items: readonly ShellNavItem[] = TAB_BAR_ITEMS): boolean {
  const hit = tabBarActive(path, items)
  return hit === null && path !== '/access'
}

// ---- 「待我决策」计数（合并 worker 申请） ----
//
// EscalationBell 的决策数 + EnrollmentBell 的 worker 申请数合成一个数字（§16-4）。
// 负数/NaN 当 0，避免接口异常时显示「待我决策 -1」。
// needsMeBadge：顶栏「待我决策」徽标 = 「等我」列表的未读数（GET /v1/inbox 的 total_unread，
// 与侧栏收件箱徽标同一个数）；收件箱不可用（关闭 / 无权限）时回落为列表长度。
export function needsMeBadge(inboxUnread: number | null | undefined, listLength: number): number {
  const pick = typeof inboxUnread === 'number' ? inboxUnread : listLength
  return Number.isFinite(pick) && pick > 0 ? Math.floor(pick) : 0
}

// needsMeSplit：两个「需要你」的数字本来就不同，这里给它们各起一个名字（issue gofer-jlrc ③）：
//  - today：「今天」队列的件数（侧栏今天徽标 / 今天页）——全部等你处理的卡，含已看过的、
//    分到收件箱「仅知会」的、以及没被任何收件箱规则分类的；
//  - inbox：收件箱「要处理」栏的未读（顶栏「待我决策」徽标 / 侧栏收件箱徽标，同一个数）；
//  - hidden：今天队列里没算进 inbox 的件数（已看过 / 仅知会 / 未分类），用一句话解释差额。
// 收件箱不可用（关闭 / 无权限）时 inboxAvailable=false、inbox 与 hidden 都是 0：不编数字。
export interface NeedsMeSplit {
  today: number
  inbox: number
  hidden: number
  inboxAvailable: boolean
}

export function needsMeSplit(
  todayCount: number | null | undefined,
  inboxUnread: number | null | undefined,
): NeedsMeSplit {
  const today = Number.isFinite(todayCount) && (todayCount as number) > 0 ? Math.floor(todayCount as number) : 0
  const hasInbox = typeof inboxUnread === 'number' && Number.isFinite(inboxUnread)
  const inbox = hasInbox ? Math.max(0, Math.floor(inboxUnread as number)) : 0
  return { today, inbox, hidden: hasInbox ? Math.max(0, today - inbox) : 0, inboxAvailable: hasInbox }
}

export function needsMeTotal(decisions: number, enrollments: number): number {
  const a = Number.isFinite(decisions) && decisions > 0 ? Math.floor(decisions) : 0
  const b = Number.isFinite(enrollments) && enrollments > 0 ? Math.floor(enrollments) : 0
  return a + b
}

// ---- 命令面板（§6.5，P1 只做页面跳转与 p: 项目前缀） ----

export interface PalettePage {
  key: string
  to: string
  // 支持 ?project= 过滤（§6.4 的列表页）
  projectFilter: boolean
}

export const PALETTE_PAGES: readonly PalettePage[] = [
  { key: 'nav.today', to: '/today', projectFilter: true },
  { key: 'nav.workbench', to: '/workbench', projectFilter: true },
  { key: 'nav.work', to: '/work', projectFilter: true },
  { key: 'nav.plans', to: '/plans', projectFilter: true },
  { key: 'nav.flows', to: '/flows', projectFilter: true },
  { key: 'nav.jobs', to: '/jobs', projectFilter: true },
  { key: 'nav.sessions', to: '/sessions', projectFilter: true },
  { key: 'nav.team', to: '/team', projectFilter: false },
  { key: 'nav.mail', to: '/mail', projectFilter: false },
  { key: 'nav.review', to: '/review', projectFilter: true },
  { key: 'nav.approvals', to: '/approvals', projectFilter: true },
  { key: 'nav.issues', to: '/issues', projectFilter: true },
  { key: 'nav.memory', to: '/memory', projectFilter: true },
  { key: 'nav.dashboard', to: '/dashboard', projectFilter: true },
  { key: 'nav.workflows', to: '/workflows', projectFilter: true },
  { key: 'nav.schedules', to: '/schedules', projectFilter: true },
  { key: 'nav.runners', to: '/runners', projectFilter: false },
  { key: 'nav.agents', to: '/agents', projectFilter: false },
  { key: 'nav.projects', to: '/projects', projectFilter: false },
  { key: 'nav.settings', to: '/settings', projectFilter: false },
]

// parsePaletteQuery：`p:<项目>` 前缀（可带后面的关键词），其余是普通关键词。
export function parsePaletteQuery(raw: string): { project: string; text: string } {
  const q = (raw ?? '').trim()
  const m = /^p:(\S*)\s*(.*)$/i.exec(q)
  if (!m) return { project: '', text: q.toLowerCase() }
  return { project: m[1] ?? '', text: (m[2] ?? '').toLowerCase() }
}

// paletteHits：按关键词过滤页面；有 p: 前缀时只留支持项目过滤的页面，并把项目写进目标 URL。
export function paletteHits(
  raw: string,
  pages: readonly PalettePage[] = PALETTE_PAGES,
  label: (key: string) => string = (key) => key,
  hidden: readonly string[] = [],
): Array<{ to: string; label: string; hidden?: boolean }> {
  const { project, text } = parsePaletteQuery(raw)
  const out: Array<{ to: string; label: string; hidden?: boolean }> = []
  for (const p of pages) {
    if (project && !p.projectFilter) continue
    const name = label(p.key)
    if (text && !`${name} ${p.to}`.toLowerCase().includes(text)) continue
    out.push({ to: withProject(p.to, project), label: name, hidden: hidden.includes(p.key) })
  }
  return out
}

// withProject：把项目筛选写进 URL（唯一真源，§6.4）；空项目原样返回。
export function withProject(path: string, project: string): string {
  if (!project) return path
  const sep = path.includes('?') ? '&' : '?'
  return `${path}${sep}project=${encodeURIComponent(project)}`
}

// ---- 全局快捷键清单 ----
//
// 命令面板（Ctrl/⌘K）底部的「快捷键」区就是这份清单：新加快捷键必须在这里登记一行，
// 否则用户只能从别处听说。keys 是给人看的写法（macOS 用 ⌘），匹配逻辑在各自的 listener 里。
export interface ShellShortcut {
  // 键位写法（`Ctrl/⌘ K`）
  keys: string
  // 做什么（i18n key）
  key: string
}

export const SHELL_SHORTCUTS: readonly ShellShortcut[] = [
  { keys: 'Ctrl/⌘ K', key: 'palette.shortcut.palette' },
  // Ctrl/⌘+J：跳到「今天」队列的下一项（循环），实现在 store/today.ts
  { keys: 'Ctrl/⌘ J', key: 'palette.shortcut.next' },
  { keys: 'g d', key: 'palette.shortcut.needsMe' },
  { keys: '/', key: 'palette.shortcut.search' },
]
