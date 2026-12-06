import { describe, expect, it } from 'vitest'

// 「待我决策」的接线：「等我」列表一个按钮、一个计数（与收件箱徽标同源）。
const raw = (g: Record<string, unknown>): string => Object.values(g)[0] as string
const needsMe = raw(import.meta.glob('./NeedsMeButton.vue', { eager: true, query: '?raw', import: 'default' }))
const shell = raw(import.meta.glob('./AppShell.vue', { eager: true, query: '?raw', import: 'default' }))
const popCard = raw(import.meta.glob('./WaitingPopCard.vue', { eager: true, query: '?raw', import: 'default' }))
const overlay = raw(import.meta.glob('../components/today/DecisionOverlay.vue', { eager: true, query: '?raw', import: 'default' }))

describe('NeedsMeButton (waiting-on-me badge)', () => {
  it('counts the unread of the one waiting list, same as the inbox badge', () => {
    expect(needsMe).toContain('needsMeBadge(inboxData.value?.total_unread, decisionCount.value)')
  })

  it('no longer adds worker requests: they are not one of the six waiting categories', () => {
    expect(needsMe).not.toContain('listEnrollments')
    expect(needsMe).not.toContain('enrollments')
  })

  it('opens the global decision overlay', () => {
    expect(needsMe).toContain('overlayOpen.value = !overlayOpen.value')
    expect(needsMe).toContain(':aria-expanded="overlayOpen"')
  })

  it('keeps the resident top-bar subscriptions and leaves the popping to the waiting pop card', () => {
    expect(needsMe).toContain("useLiveTopic('meta'")
    expect(needsMe).toContain("useLiveTopic('stats'")
    // T5：原来的 pendingAlert 提示条已由顶部弹卡接替（按钮的计数与列表都还在）
    expect(needsMe).not.toContain("from '../utils/pendingAlert'")
    expect(needsMe).not.toContain('<Toast')
    expect(shell).toContain('<WaitingPopCard />')
  })

  // issue gofer-jlrc ③：顶栏数字（收件箱待处理未读）与侧栏「今天」（队列件数）口径不同，
  // 两处标题各说各的，浮层里再把两个数分项列出来。
  it('spells out which number each badge counts', () => {
    expect(needsMe).toContain("t('shell.needsMeTitle', { inbox: split.value.inbox, today: split.value.today })")
    expect(needsMe).toContain("t('shell.needsMeTitleNoInbox', { today: split.value.today })")
    expect(needsMe).toContain('needsMeSplit(decisionCount.value')
    expect(shell).toContain("t('shell.todayBadgeTitle'")
    expect(shell).not.toContain("t('shell.needsYou'")
  })

  it('lists today queue and inbox unread separately in the overlay', () => {
    expect(overlay).toContain('needsMeSplit(visibleCards.value.length')
    expect(overlay).toContain('data-test="overlay-split"')
    expect(overlay).toContain("t('today.decision.splitToday'")
    expect(overlay).toContain("t('today.decision.splitInbox'")
    expect(overlay).toContain("t('today.decision.splitHidden'")
    // 收件箱那条能点过去（关掉浮层再看收件箱）
    expect(overlay).toContain('to="/inbox"')
  })
})

describe('WaitingPopCard (top waiting pop, T5)', () => {
  it('pops one session item at a time, with +N for the rest and the four buttons', () => {
    expect(popCard).toContain('data-test="waiting-pop"')
    expect(popCard).toContain('data-test="waiting-pop-extra"')
    for (const id of ['waiting-pop-reply', 'waiting-pop-approve', 'waiting-pop-open', 'waiting-pop-snooze', 'waiting-pop-close']) {
      expect(popCard).toContain(`data-test="${id}"`)
    }
    // 队列 / 关闭写 seen / 答复批准稍后走今天页的提交路径都在 composable 里
    const pop = raw(import.meta.glob('../composables/useWaitingPop.ts', { eager: true, query: '?raw', import: 'default' }))
    expect(pop).toContain("markInbox('seen', { keys: [key] })")
    expect(pop).toContain('actOnCard')
    expect(pop).toContain('snoozeCard')
    expect(pop).toContain('waiting.onEnter(')
  })
})

describe('AppShell top bar', () => {
  it('has one needs-me button and no duplicate bell or gear menu', () => {
    expect(shell).toContain('<NeedsMeButton />')
    expect(shell).not.toContain('EscalationBell')
    expect(shell).not.toContain('EnrollmentBell')
    expect(shell).not.toContain('TopbarMenu')
    expect(shell).not.toContain('rail-toggle')
  })

  it('exposes the search / command-palette entry and the theme / language switches', () => {
    expect(shell).toContain('data-test="palette-open"')
    expect(shell).toContain('<ThemeToggle />')
    expect(shell).toContain('<LangToggle />')
    expect(shell).toContain('onMetaInvalidated(loadNavHidden)')
    expect(shell).toContain('<CommandPalette v-model:open="paletteOpen" />')
  })

  it('remembers the collapsed sidebar and the node area locally', () => {
    expect(shell).toContain('readShellPrefs()')
    expect(shell).toContain('writeShellPrefs(prefs.value)')
    expect(shell).toContain('data-test="sidebar-toggle"')
    expect(shell).toContain('data-test="nodes-summary"')
  })

  it('counts node online-ness with the shared runner rule (gofer-hez1)', () => {
    // worker 的在线值是 connected；只判 up 会让侧栏的「节点 N/M 在线」把已连接 worker 当离线。
    expect(shell).toContain('online: runnerOnline(r.status)')
    expect(shell).not.toContain("r.status === 'up'")
  })

  it('renders the phone tab bar and the more sheet only at the tab-bar width', () => {
    // 底栏可以被页面收起（utils/tabBar.ts）：收起时整条不渲染，只剩右下角浮动的展开按钮
    expect(shell).toContain('v-if="hasTabBar(form) && !tabBar.hidden.value" class="tabs"')
    expect(shell).toContain('data-test="tabs-handle"')
    // 浮动的圆形按钮：落在输入框下方那一行右侧，点击区域 34px 见方，不占页面高度
    expect(shell).toMatch(/\.tabs-handle \{[^}]*bottom: calc\(env\(safe-area-inset-bottom, 0px\) \+ 4px\)[^}]*width: 34px;[^}]*height: 34px;[^}]*border-radius: 50%/)
    expect(shell).not.toContain('shell--handle')
    expect(shell).toContain('data-test="tabs-scrim"')
    expect(shell).toContain('data-test="more-sheet"')
    expect(shell).toContain('data-test="tab-more"')
  })
})
