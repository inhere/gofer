// 团队列表（/team 不带 id，issue gofer-b75p）：GET /v1/teams 的每一行、点一行进详情、没有团队时的
// 空状态、「等我」里还挂着这个团队的卡时的标记，以及侧栏 / 手机「更多」里的团队入口。
//
// 写法与 views/team.test.ts 一致：能 SSR 的渲染出来断言 HTML，纯逻辑直接对 utils/team.ts 断言，
// 跳转用渲染出来的 href + 源码断言接线；读列表的 store 用替身 api/teams 跑真流程。
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { createSSRApp, h } from 'vue'
import { createMemoryHistory, createRouter } from 'vue-router'
import { renderToString } from 'vue/server-renderer'
import type { InboxItem, InboxResponse } from '../api/inbox'
import type { TodayCard, TodayResponse } from '../api/today'
import type { TeamView } from '../api/types'
import { dicts, t } from '../i18n'
import { PALETTE_PAGES, SHELL_NAV_GROUPS, moreItems } from '../utils/shell'
import { teamListRow, teamListRows, teamWaitingIDs } from '../utils/team'

const raw = (glob: Record<string, unknown>): string => Object.values(glob)[0] as string
const listSrc = raw(import.meta.glob('../components/team/TeamList.vue', { eager: true, query: '?raw', import: 'default' }))
const teamSrc = raw(import.meta.glob('./Team.vue', { eager: true, query: '?raw', import: 'default' }))
const storeSrc = raw(import.meta.glob('../store/team.ts', { eager: true, query: '?raw', import: 'default' }))

// api/teams 的替身：列表与单团队详情各一份应答，由下面的用例改。
const calls: Array<{ project?: string }> = []
let listResp: TeamView[] = []
let details: Record<string, TeamView> = {}
let listFails = false

vi.mock('dompurify', () => ({
  default: { sanitize: (html: string) => html },
}))
vi.mock('../api/teams', () => ({
  listTeams: (opts: { project?: string } = {}) => {
    calls.push(opts)
    return listFails ? Promise.reject(new Error('boom')) : Promise.resolve(listResp)
  },
  getTeam: (id: string) => {
    const found = details[id]
    return found ? Promise.resolve(found) : Promise.reject(new Error(`no team ${id}`))
  },
  getTeamTimeline: () => Promise.resolve({ items: [], next_before: '' }),
}))

// 替身声明完之后再取 store / 页面（与 store/today.test.ts 同法，避免 mock 工厂读到未初始化的变量）。
const store = await import('../store/team')
const { inboxData } = await import('../store/inbox')
const { todayData } = await import('../store/today')
const { default: Team } = await import('./Team.vue')

const flush = () => new Promise((r) => setTimeout(r, 0))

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
    ...over,
  }
}

function seat(id: string, name: string, role: 'leader' | 'member'): NonNullable<TeamView['roster']>[number] {
  return {
    id,
    project_key: 'p1',
    name,
    charter_by: 'user',
    kind: 'terminal',
    created_at: 1,
    updated_at: 1,
    state: 'running',
    role,
  }
}

function roster(): NonNullable<TeamView['roster']> {
  return [seat('s-lead', 'lead', 'leader'), seat('s-m1', 'm1', 'member')]
}

function todayCard(teamID: string): TodayCard {
  return {
    key: `team:${teamID}`,
    kind: 'team',
    tag: '',
    urgency: 'normal',
    blocks: { score: 0, items: 0 },
    title: 'team needs you',
    waiting_since: 1,
    activity_at: 1,
    summary: 'leader missed its evaluation',
    refs: { team_id: teamID },
    actions: [],
    advice: null,
  }
}

function inboxItem(teamID: string): InboxItem {
  return {
    key: `team:${teamID}:relay_handed`,
    column: 'action',
    kind: 'team',
    title: 'team needs you',
    summary: '',
    source_revision: 'r1',
    state: 'unread',
    actions: [],
    refs: { team_id: teamID },
    activity_at: 1,
  }
}

async function renderPage(path = '/team'): Promise<string> {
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

beforeEach(() => {
  calls.length = 0
  listResp = []
  details = {}
  listFails = false
  store.resetTeam()
  store.resetTeamList()
  inboxData.value = null
  todayData.value = null
})

describe('the team list rows', () => {
  it('writes the row from the team and its roster', () => {
    const row = teamListRow(team({ roster: roster() }), new Set(['t1']))
    expect(row).toEqual({ id: 't1', name: 'crew', project: 'p1', leader: 'lead', members: 2, waiting: true })
    // 与传入顺序无关：leader 按 role 找，不是按位置
    expect(teamListRow(team({ roster: [...roster()].reverse() })).leader).toBe('lead')
  })

  it('falls back to the leader seat id and says the member count is unknown', () => {
    // 列表接口（GET /v1/teams）不带花名册：这一行还没补到详情时不能编一个 0
    const row = teamListRow(team({ leader_seat_id: 'seat-0123456789abcdef' }))
    expect(row.leader).toBe('seat-012…cdef')
    expect(row.members).toBeNull()
    expect(row.waiting).toBe(false)
    // leader 座位 id 也没有时留空，页面自己写「未知」
    expect(teamListRow(team({ leader_seat_id: '' })).leader).toBe('')
  })

  it('maps a list of teams and tolerates a missing answer', () => {
    expect(teamListRows([team(), team({ id: 't2', name: 'other', roster: roster() })]).map((r) => r.id)).toEqual(['t1', 't2'])
    expect(teamListRows(undefined)).toEqual([])
  })

  it('marks the teams that still have a "waiting on you" card', () => {
    const ids = teamWaitingIDs([
      { kind: 'team', refs: { team_id: 't1' } },
      // 别的 kind 上带了 team_id 不算
      { kind: 'review', refs: { team_id: 't2' } },
      // team 卡没带 id（旧服务端）也不造一个
      { kind: 'team', refs: {} },
      { kind: 'team' },
    ])
    expect([...ids]).toEqual(['t1'])
    expect(teamWaitingIDs(null).size).toBe(0)
    expect(teamWaitingIDs([]).size).toBe(0)
  })

  it('reads the ids out of both attention surfaces', async () => {
    store.teamList.value = [team()]
    todayData.value = { waiting: [todayCard('t1')] } as unknown as TodayResponse
    expect(await renderPage()).toContain('data-test="team-row-waiting-t1"')
    todayData.value = null
    inboxData.value = {
      columns: { action: [inboxItem('t1')], fyi: [] },
      unread: { action: 1, fyi: 0 },
      total_unread: 1,
      generated_at: 1,
    } as InboxResponse
    expect(await renderPage()).toContain('data-test="team-row-waiting-t1"')
    // 已清理的条目不标
    inboxData.value = { ...inboxData.value, columns: { action: [], fyi: [{ ...inboxItem('t1'), column: 'fyi', state: 'cleared' }] } }
    expect(await renderPage()).not.toContain('data-test="team-row-waiting-t1"')
  })
})

describe('the team list store', () => {
  it('lists the teams through GET /v1/teams and fills the roster from the team read', async () => {
    listResp = [team(), team({ id: 't2', name: 'other', project_key: 'p2' })]
    details = { t1: team({ roster: roster() }), t2: team({ id: 't2', project_key: 'p2', roster: [seat('s-lead', 'lead', 'leader')] }) }
    await store.loadTeamList('p1')
    expect(calls).toEqual([{ project: 'p1' }])
    expect(store.teamList.value.map((row) => row.id)).toEqual(['t1', 't2'])
    expect(store.teamListLoading.value).toBe(false)
    await flush()
    // 列表应答不带花名册：补读的单团队详情把 leader 名与成员数填上
    expect(store.teamList.value.map((row) => row.roster?.length)).toEqual([2, 1])
  })

  it('keeps the row when its own read fails', async () => {
    listResp = [team(), team({ id: 't2', name: 'gone' })]
    details = { t1: team({ roster: roster() }) }
    await store.loadTeamList()
    await flush()
    expect(store.teamList.value.map((row) => row.id)).toEqual(['t1', 't2'])
    expect(store.teamList.value[0].roster?.length).toBe(2)
    expect(store.teamList.value[1].roster).toBeUndefined()
    expect(store.teamListError.value).toBe('')
  })

  it('reports a failed list and leaves no rows behind', async () => {
    listFails = true
    await store.loadTeamList('p1')
    expect(store.teamList.value).toEqual([])
    expect(store.teamListError.value).toBe('boom')
    expect(store.teamListLoading.value).toBe(false)
  })

  it('asks for no project key when no filter is set', async () => {
    await store.loadTeamList()
    expect(calls).toEqual([{ project: '' }])
  })
})

describe('the team list page', () => {
  it('shows name, project, leader and member count for every team', async () => {
    store.teamList.value = [team({ roster: roster() }), team({ id: 't2', name: 'solo', project_key: 'p2', leader_seat_id: 's-lead' })]
    const html = await renderPage('/team')
    expect(html).toContain('data-test="team-list"')
    expect(html).toContain('data-test="team-row-t1"')
    expect(html).toContain('data-test="team-row-t2"')
    expect(html).toContain('crew')
    expect(html).toContain('solo')
    expect(html).toContain('p2')
    expect(html).toContain(t('team.list.leader', { name: 'lead' }))
    expect(html).toContain(t('team.list.members', { n: 2 }))
    // 没补到花名册的那一行说「成员数未知」，不显示 0
    expect(html).toContain(t('team.list.membersUnknown'))
    expect(html).toContain(t('team.list.count', { n: 2 }))
    // 这是列表页：标题是「团队」，不显示详情页的名册 / 时间线 / 发信框
    expect(html).toContain(t('team.title'))
    expect(html).not.toContain('data-test="team-roster"')
    expect(html).not.toContain('data-test="team-say"')
  })

  it('opens the detail of the row that was clicked', async () => {
    store.teamList.value = [team()]
    const html = await renderPage('/team')
    expect(html).toContain('href="/team?id=t1"')
    // 行本身就是 RouterLink，目标由 teamLink 拼出来（与「等我」团队卡同一份）
    expect(listSrc).toContain(':to="teamLink(row.id)"')
    expect(listSrc).toContain("import { teamLink, type TeamListRow } from '../../utils/team'")
  })

  it('says there are no teams yet and points at gofer team add', async () => {
    const html = await renderPage('/team')
    expect(html).toContain('data-test="team-list-empty"')
    expect(html).toContain(t('team.list.empty'))
    expect(dicts['zh-CN']['team.list.empty']).toContain('gofer team add')
    expect(dicts['en-US']['team.list.empty']).toContain('gofer team add')
  })

  it('has its own lines for loading and for a failed read', async () => {
    store.teamListLoading.value = true
    expect(await renderPage('/team')).toContain('data-test="team-list-loading"')
    store.teamListLoading.value = false
    store.teamListError.value = 'boom'
    const html = await renderPage('/team')
    expect(html).toContain('data-test="team-list-error"')
    expect(html).toContain(t('team.list.error', { msg: 'boom' }))
  })

  it('loads the list on mount and when the project filter changes', () => {
    expect(teamSrc).toContain('void loadTeamList(projectFilter.value)')
    expect(teamSrc).toContain('watch([teamID, projectFilter],')
    expect(teamSrc).toContain('void loadTeamList(project)')
    expect(teamSrc).toContain('data-test="team-list-reload"')
    // 列表接口按项目过滤：?project= 直接透传
    expect(storeSrc).toContain('listTeams({ project: (project ?? \'\').trim() })')
  })
})

describe('back to the team list', () => {
  it('puts a link to the list on top of a team page', async () => {
    store.teamView.value = team({ roster: roster() })
    store.teamItems.value = []
    const html = await renderPage('/team?id=t1')
    expect(html).toContain('data-test="team-back"')
    expect(html).toContain('href="/team"')
    expect(html).toContain(t('team.act.backToList'))
    // 列表页自己没有这个链接
    expect(await renderPage('/team')).not.toContain('data-test="team-back"')
  })
})

describe('the navigation entry', () => {
  it('keeps the team entry next to sessions in the sidebar', () => {
    const core = SHELL_NAV_GROUPS[0].items
    const at = core.findIndex((it) => it.to === '/team')
    expect(at).toBeGreaterThanOrEqual(0)
    expect(core[at]).toMatchObject({ key: 'nav.team', icon: 'team' })
    // 放在「会话」后面（同一组里挨着）
    expect(core[at - 1].to).toBe('/sessions')
    expect(dicts['zh-CN']['nav.team']).toBe('团队')
    expect(dicts['en-US']['nav.team']).toBeTruthy()
  })

  it('also appears in the mobile drawer and the command palette', () => {
    expect(moreItems().some((it) => it.to === '/team')).toBe(true)
    expect(PALETTE_PAGES.some((page) => page.to === '/team')).toBe(true)
  })
})
