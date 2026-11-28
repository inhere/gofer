// 团队页（计划 2026-11-26-team-plan.md §2.6）：成员列表、三类时间线条目的渲染、翻页与发送。
//
// 本仓库的组件测试不引 @vue/test-utils：能 SSR 的渲染出来断言 HTML（成员列表、时间线、
// 空状态），交互（翻页、发送、点成员 / 点信）用源码断言接线，纯逻辑（地址、抬头、分组）
// 直接对 utils/team.ts 断言。
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { createSSRApp, h } from 'vue'
import { createMemoryHistory, createRouter } from 'vue-router'
import { renderToString } from 'vue/server-renderer'
import type { TeamTimelineItem, TeamView } from '../api/types'
import { dicts, t } from '../i18n'
import TeamRoster from '../components/team/TeamRoster.vue'
import {
  letterThread,
  letterTitle,
  ledgerSeats,
  partyLabel,
  shortRef,
  sortRoster,
  teamAddress,
  teamLink,
  timelineEntries,
} from '../utils/team'
import { SHELL_NAV_GROUPS } from '../utils/shell'
import { teamItems, teamView } from '../store/team'
import Team from './Team.vue'

const raw = (glob: Record<string, unknown>): string => Object.values(glob)[0] as string
const teamSrc = raw(import.meta.glob('./Team.vue', { eager: true, query: '?raw', import: 'default' }))
const rosterSrc = raw(import.meta.glob('../components/team/TeamRoster.vue', { eager: true, query: '?raw', import: 'default' }))
const eventSrc = raw(import.meta.glob('../components/team/TeamEvent.vue', { eager: true, query: '?raw', import: 'default' }))
const storeSrc = raw(import.meta.glob('../store/team.ts', { eager: true, query: '?raw', import: 'default' }))
const routerSrc = raw(import.meta.glob('../router.routes.ts', { eager: true, query: '?raw', import: 'default' }))

vi.mock('dompurify', () => ({
  default: { sanitize: (html: string) => html },
}))

function team(over: Partial<TeamView> = {}): TeamView {
  return {
    id: 't1',
    project_key: 'p1',
    name: 'crew',
    leader_seat_id: 's-lead',
    relay_mode: 'leader',
    relay_round_limit: 3,
    relay_daily_limit: 20,
    merge_window_sec: 120,
    created_at: 1,
    updated_at: 2,
    roster: [
      { id: 's-m2', project_key: 'p1', name: 'm2', charter_by: 'user', kind: 'terminal', created_at: 1, updated_at: 1, state: 'awaiting', role: 'member' },
      { id: 's-lead', project_key: 'p1', name: 'lead', purpose: '分派活', charter_by: 'user', kind: 'terminal', current_ref: 'sid-lead', created_at: 1, updated_at: 1, state: 'running', thread_id: 'r:sid-lead', role: 'leader' },
      { id: 's-m1', project_key: 'p1', name: 'm1', purpose: '写代码', charter_by: 'user', kind: 'terminal', current_ref: 'sid-m1', created_at: 1, updated_at: 1, state: 'running', unread: true, role: 'member' },
    ],
    ...over,
  }
}

function letter(over: Partial<TeamTimelineItem> = {}): TeamTimelineItem {
  return {
    kind: 'letter',
    key: 'letter:1',
    at: 1_760_000_000,
    id: 1,
    mail_id: 1,
    from: { kind: 'session', ref: 'sid-m1', seat_id: 's-m1', seat_name: 'm1', role: 'member' },
    to: { kind: 'session', ref: 'sid-lead', seat_id: 's-lead', seat_name: 'lead', role: 'leader', thread_id: 'r:sid-lead' },
    hop: 1,
    rule: 'member_result',
    outcome: 'delivered',
    preview: '做完了，见 PR',
    ...over,
  }
}

function evalItem(over: Partial<TeamTimelineItem> = {}): TeamTimelineItem {
  return { kind: 'eval', key: 'eval:9', at: 1_760_000_100, id: 9, outcome: 'dispatched', reason: '派给 m1', leader_ref: 'sid-lead', ...over }
}

function ledgerItem(over: Partial<TeamTimelineItem> = {}): TeamTimelineItem {
  return {
    kind: 'ledger',
    key: 'ledger:5',
    at: 1_760_000_200,
    id: 5,
    from_ref: 's-m1',
    to_seat_ids: ['s-m2'],
    hop: 0,
    rule: 'relay',
    outcome: 'dup',
    ...over,
  }
}

async function renderPage(path = '/team?id=t1'): Promise<string> {
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [{ path: '/:p(.*)*', component: { render: () => null } }],
  })
  const app = createSSRApp({ render: () => h(Team) })
  app.use(router)
  await router.push(path)
  await router.isReady()
  return renderToString(app)
}

async function renderRoster(props: Record<string, unknown> = {}): Promise<string> {
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [{ path: '/:p(.*)*', component: { render: () => null } }],
  })
  const app = createSSRApp({ render: () => h(TeamRoster, { roster: team().roster, leaderSeatId: 's-lead', ...props }) })
  app.use(router)
  return renderToString(app)
}

beforeEach(() => {
  teamView.value = null
  teamItems.value = []
})

describe('team address and links', () => {
  it('builds the team: address the same way team say does', () => {
    expect(teamAddress({ name: 'crew', project_key: 'p1' })).toBe('team:crew@p1')
    expect(teamAddress({ name: 'crew', project_key: '' })).toBe('team:crew')
    expect(teamAddress({ name: '  ', project_key: 'p1' })).toBe('')
  })

  it('points the team page at /team?id= and encodes it', () => {
    expect(teamLink('t1')).toBe('/team?id=t1')
    expect(teamLink('a b/c')).toBe('/team?id=a%20b%2Fc')
    // 没有 id（旧服务端 / 缺字段）时打开团队页自己的空状态，不造一个假 id
    expect(teamLink(undefined)).toBe('/team')
  })

  it('shortens long refs and falls back through seat → address → id → kind', () => {
    expect(shortRef('abcdefghijklmnop')).toBe('abcdefgh…mnop')
    expect(shortRef('')).toBe('')
    expect(partyLabel({ seat_name: 'm1', address: 'seat:m1@x', ref: 'sid-1' })).toBe('m1')
    expect(partyLabel({ address: 'team:crew@p1' })).toBe('team:crew@p1')
    expect(partyLabel({ ref: 'sid-1234567890abcdef' })).toBe('sid-1234…cdef')
    expect(partyLabel({ kind: 'gofer' })).toBe('gofer')
    expect(partyLabel(undefined)).toBe('')
  })
})

describe('team timeline entries', () => {
  const time = (at: number): string => `t${at}`

  it('renders letters as bubbles: members on the left, the person on the right', () => {
    const [memberLetter] = timelineEntries([letter()], time, time)
    expect(memberLetter).toMatchObject({ kind: 'agent', id: 'letter:1', text: '做完了，见 PR', label: 'm1 → lead', time: 't1760000000' })
    const [humanLetter] = timelineEntries([letter({ from: { kind: 'caller', ref: 'alice' }, to: { seat_name: 'lead' } })], time, time)
    expect(humanLetter.kind).toBe('user')
    expect((humanLetter as { label: string }).label).toBe('alice → lead')
  })

  it('keeps evaluations and ledger rows as custom entries for the page to draw', () => {
    const entries = timelineEntries([evalItem(), ledgerItem()], time, time)
    expect(entries).toEqual([
      { kind: 'custom', id: 'eval:9' },
      { kind: 'custom', id: 'ledger:5' },
    ])
  })

  it('writes the letter title from both ends and marks system letters', () => {
    expect(letterTitle(letter())).toBe('m1 → lead')
    expect(letterTitle({ from: { seat_name: 'lead' }, to: {} })).toBe('lead')
    expect(letterTitle({ system_kind: 'member_failed' })).toBe(`${t('team.timeline.system')}`)
    expect(letterTitle({})).toBe(t('team.timeline.unknown'))
  })

  it('jumps to the thread that produced the letter (sender first, then recipient)', () => {
    expect(letterThread(letter({ from: { thread_id: 'r:sid-m1' } }))).toBe('r:sid-m1')
    expect(letterThread(letter({ from: {}, to: { thread_id: 'r:sid-lead' } }))).toBe('r:sid-lead')
    expect(letterThread(letter({ from: {}, to: {} }))).toBe('')
  })
})

describe('team roster order and ledger seats', () => {
  it('puts the leader first and the members by name', () => {
    const got = sortRoster(team().roster).map((seat) => seat.name)
    expect(got).toEqual(['lead', 'm1', 'm2'])
    // 与传入顺序无关
    expect(sortRoster([...(team().roster ?? [])].reverse()).map((seat) => seat.name)).toEqual(['lead', 'm1', 'm2'])
    expect(sortRoster(undefined)).toEqual([])
  })

  it('maps the ledger seat ids to the roster names, else a short id', () => {
    expect(ledgerSeats(['s-m2'], team().roster ?? [])).toEqual(['m2'])
    expect(ledgerSeats(['s-gone'], team().roster ?? [])).toEqual(['s-gone'])
    expect(ledgerSeats(undefined, team().roster ?? [])).toEqual([])
  })
})

describe('the roster of a team', () => {
  it('lists the leader first with its dot, stage, purpose and unread mark', async () => {
    const html = await renderRoster({
      roster: [
        { ...team().roster![2], unread: true, stage: { work_item_id: 'w-1', step: 'doing', step_no: 2, step_total: 3, status: 'active' } },
        team().roster![1],
      ],
    })
    expect(html).toContain('data-test="team-roster"')
    expect(html).toContain('data-test="team-member-lead"')
    expect(html).toContain('data-test="team-member-m1"')
    // leader 在前
    expect(html.indexOf('team-member-lead')).toBeLessThan(html.indexOf('team-member-m1'))
    // 状态点（running / awaiting）与角色标签
    expect(html).toContain('data-state="running"')
    expect(html).toContain(t('team.roster.leader'))
    expect(html).toContain(t('team.roster.member'))
    // 当前步骤徽标与未读点
    expect(html).toContain('data-test="stage-badge"')
    expect(html).toContain(t('team.roster.unread'))
    expect(html).toContain('写代码')
  })

  it('marks a vacant seat and says it has no purpose', async () => {
    const html = await renderRoster({
      roster: [{ ...team().roster![0], state: 'none', current_ref: '', purpose: '', name: 'vacant' }],
    })
    // 空位：虚线空心点 + 一句「位置空着」的说明 + 未写用途
    expect(html).toContain('data-state="none"')
    expect(html).toContain(t('team.roster.notLive'))
    expect(html).toContain(t('team.roster.noPurpose'))
  })

  it('shows the empty line when the roster is empty', async () => {
    const html = await renderRoster({ roster: [] })
    expect(html).toContain(t('team.roster.vacant'))
    expect(html).not.toContain('class="roster-list"')
  })

  it('jumps to the workbench thread of the picked member', () => {
    // 名册只发 pick，跳转在页面里：终端座位由 current_ref 拼出 r:<sid>，acp 座位用 seat 行上的
    // thread_id，两个都没有时才问 open-plan
    expect(rosterSrc).toContain("@click=\"emit('pick', seat)\"")
    expect(rosterSrc).toContain('seatThreadID(seat)')
    expect(teamSrc).toContain("seat.thread_id || (seat.kind === 'terminal' && seat.current_ref ? `r:${seat.current_ref}` : '')")
    expect(teamSrc).toContain("void router.push({ path: '/workbench', query: { thread } })")
    expect(teamSrc).toContain('seatOpenPlan(seat.id)')
  })
})

describe('the team page', () => {
  it('asks for the team in ?id= and shows the team name with the member count', async () => {
    // SSR 里 onMounted / watch(immediate) 的请求不会落地：这里先把状态摆好，验证渲染
    teamView.value = team()
    teamItems.value = [letter(), evalItem(), ledgerItem()]
    const html = await renderPage()
    expect(html).toContain('data-test="team-page"')
    expect(html).toContain('data-test="team-name"')
    expect(html).toContain('crew')
    expect(html).toContain(t('team.subtitle', { n: 3, project: 'p1' }))
    expect(html).toContain('data-test="team-roster"')
    expect(html).toContain('data-test="team-timeline"')
  })

  it('renders the three kinds of timeline items through ConversationTimeline', async () => {
    teamView.value = team()
    teamItems.value = [letter(), evalItem(), ledgerItem()]
    const html = await renderPage()
    // 信件走气泡（预览正文 + from → to 抬头）
    expect(html).toContain('data-test="conversation-timeline"')
    expect(html).toContain('做完了，见 PR')
    expect(html).toContain('m1 → lead')
    // hop 与「打开线程」
    expect(html).toContain(t('team.timeline.hop', { n: 1 }))
    expect(html).toContain(t('team.act.openThread'))
    // eval 与 ledger 是居中的记录行
    expect(html).toContain('data-test="team-event-eval"')
    expect(html).toContain('data-test="team-event-ledger"')
    expect(html).toContain(t('team.eval.dispatched'))
    expect(html).toContain('派给 m1')
    expect(html).toContain(t('team.outcome.dup'))
    expect(html).toContain('m2')
  })

  it('says so when the team has no letters yet', async () => {
    teamView.value = team()
    teamItems.value = []
    const html = await renderPage()
    expect(html).toContain('data-test="team-timeline-empty"')
    expect(html).toContain(t('team.empty.timeline'))
  })

  it('has its own empty states for a missing id, a missing team and a forbidden one', async () => {
    expect(await renderPage('/team')).toContain('data-test="team-empty-noid"')
    expect(await renderPage('/team')).toContain(t('team.empty.noId'))
    // 三个状态各由 store 的一个标记驱动，页面只选显示哪一句
    expect(teamSrc).toContain('data-test="team-forbidden"')
    expect(teamSrc).toContain('data-test="team-missing"')
    expect(teamSrc).toContain('t(\'team.forbidden\')')
    expect(teamSrc).toContain('t(\'team.empty.missing\')')
  })

  it('sends through the team address with Enter (Shift+Enter for a new line)', () => {
    expect(teamSrc).toContain('team-say-input')
    expect(teamSrc).toContain('@keydown="onKey"')
    expect(teamSrc).toContain("if (ev.key === 'Enter' && !ev.shiftKey && !ev.isComposing)")
    expect(teamSrc).toContain('sayToTeam(team, text)')
    // 发完刷新时间线、清空草稿；失败只在输入框下面说一句
    expect(storeSrc).toContain('await refreshTimeline()')
    expect(storeSrc).toContain('await sendMail({ to, body })')
    expect(storeSrc).toContain('teamAddress(team)')
    expect(teamSrc).toContain("sayError.value = await sayToTeam(team, text)")
    expect(teamSrc).toMatch(/if \(!sayError\.value\) draft\.value = ''/)
    expect(teamSrc).toContain('data-test="team-say-error"')
  })

  it('pages backwards with next_before and appends the older page', () => {
    expect(teamSrc).toContain('data-test="team-more"')
    expect(teamSrc).toContain('@click="loadMoreTimeline(teamID)"')
    expect(storeSrc).toContain('before: teamNext.value')
    expect(storeSrc).toContain('teamItems.value = [...teamItems.value, ...(page.items ?? [])]')
    expect(storeSrc).toContain('teamNext.value = page.next_before ?? \'\'')
    // 没有更多（next_before 为空）时按钮不出现
    expect(teamSrc).toContain('v-if="teamNext"')
  })

  it('also loads the older page when the timeline is scrolled to its end', () => {
    expect(teamSrc).toContain('ref="moreSentinel"')
    expect(teamSrc).toContain('new IntersectionObserver(')
    expect(teamSrc).toContain('void loadMoreTimeline(teamID.value)')
    // 没有 IntersectionObserver 的环境（SSR / 测试）不报错
    expect(teamSrc).toContain("if (typeof IntersectionObserver === 'undefined') return")
    // 离开页面时断开观察
    expect(teamSrc).toContain('observer?.disconnect()')
  })
})

describe('the team event line', () => {
  it('labels the evaluation outcome and its reason, including a missing evaluation', () => {
    expect(eventSrc).toContain(':data-test="`team-event-${item.kind}`"')
    expect(eventSrc).toContain("t('team.timeline.evalLine', { outcome })")
    expect(eventSrc).toContain("props.item.outcome === 'missing_eval'")
    expect(eventSrc).toContain("t('team.timeline.reason', { reason: item.reason })")
    for (const outcome of ['dispatched', 'idle', 'failed', 'missing_eval']) {
      for (const loc of ['zh-CN', 'en-US'] as const) {
        expect(dicts[loc][`team.eval.${outcome}`], `${loc} ${outcome}`).toBeTruthy()
      }
    }
  })

  it('shows the routing outcome, rule and target seats for ledger rows', () => {
    expect(eventSrc).toContain('team-event--ledger')
    expect(eventSrc).toContain("t('team.timeline.ledger', { outcome: outcomeLabel(props.item.outcome) })")
    expect(eventSrc).toContain('ledgerSeats(props.item.to_seat_ids, props.roster ?? [])')
    for (const outcome of ['dup', 'dropped_self', 'handed_to_leader', 'delivered', 'queued', 'merged']) {
      for (const loc of ['zh-CN', 'en-US'] as const) {
        expect(dicts[loc][`team.outcome.${outcome}`], `${loc} ${outcome}`).toBeTruthy()
      }
    }
  })
})

describe('routing and navigation', () => {
  it('registers /team and a nav entry for it', async () => {
    expect(routerSrc).toContain("path: '/team'")
    expect(routerSrc).toContain("name: 'team'")
    const item = SHELL_NAV_GROUPS.flatMap((group) => group.items).find((it) => it.to === '/team')
    expect(item?.key).toBe('nav.team')
    expect(item?.icon).toBe('team')
    // 导航文案两种语言都有
    expect(dicts['zh-CN']['nav.team']).toBeTruthy()
    expect(dicts['en-US']['nav.team']).toBeTruthy()
  })

  it('renders without touching the network on the server', async () => {
    // 没有 id 时只显示空状态（请求只在 onMounted 里发，SSR 不跑）
    const html = await renderPage('/team')
    expect(html).toContain('data-test="team-empty-noid"')
    expect(html).not.toContain('data-test="team-body"')
  })
})
