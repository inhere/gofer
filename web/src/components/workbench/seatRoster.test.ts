// 常驻会话名册（计划 T5）：状态点映射、分组与顺序稳定、回座位的命令、会话行上的「设为 X？」，
// 以及名册组件的渲染（SSR：这里没有 DOM 交互，点击类行为在 seatActions.test.ts 里测）。
import { describe, expect, it } from 'vitest'
import { createSSRApp, h } from 'vue'
import { renderToString } from 'vue/server-renderer'
import { createMemoryHistory, createRouter } from 'vue-router'
import { t } from '../../i18n'
import type { SeatOpenPlan, SeatView, TeamView, WorkbenchThread } from '../../api/types'
import SeatRoster from './SeatRoster.vue'
import {
  canOpenThread,
  charterBySession,
  charterHistoryRows,
  detectShell,
  foldText,
  groupSeats,
  groupSeatsByTeam,
  isSessionThread,
  readDismissedSeats,
  rememberDismissedSeat,
  seatCommand,
  seatDot,
  seatHintOf,
  seatRefLabel,
  seatSessionIDs,
  seatThreadID,
  seatTopicOf,
  seatTopics,
  seatWaitingKey,
  sessionIDOfThread,
  teamOfSeat,
  SEAT_HINT_DISMISSED_KEY,
  type SeatDot,
} from './seatRoster'

function seat(over: Partial<SeatView> = {}): SeatView {
  return {
    id: over.id ?? 's1',
    project_key: 'p',
    name: over.name ?? 'review',
    charter_by: 'user',
    kind: 'terminal',
    created_at: 1,
    updated_at: 2,
    state: 'running',
    ...over,
  }
}

describe('seat waiting key', () => {
  it('uses the session subject for terminal seats and the job subject for acp seats', () => {
    expect(seatWaitingKey({ kind: 'terminal', current_ref: 'sid-1' })).toBe('session:sid-1')
    expect(seatWaitingKey({ kind: 'acp', current_ref: 'j-1' })).toBe('job:j-1')
    expect(seatWaitingKey({ kind: 'terminal', current_ref: '' })).toBe('')
  })
})

describe('seat status dot', () => {
  const states: SeatView['state'][] = ['none', 'running', 'awaiting', 'offline', 'ended', 'failed']

  it('maps every state to exactly one dot', () => {
    const got = Object.fromEntries(states.map((state) => [state, seatDot(seat({ state }), new Set())]))
    expect(got).toEqual({
      none: 'none',
      running: 'running',
      awaiting: 'awaiting',
      offline: 'offline',
      ended: 'ended',
      failed: 'failed',
    } satisfies Record<SeatView['state'], SeatDot>)
  })

  it('shows the waiting dot over any state when the seat is waiting for me', () => {
    for (const state of states) {
      // 服务端在 seat 上给的 waiting 字段
      expect(seatDot(seat({ state, waiting: 'answer' }), new Set())).toBe('waiting')
      // 推送的「等我」快照里有这个座位的 key（实时的那一份）
      expect(seatDot(seat({ state, current_ref: 'sid-1' }), new Set(['session:sid-1']))).toBe('waiting')
    }
  })

  it('ignores a waiting key that belongs to another session', () => {
    expect(seatDot(seat({ state: 'running', current_ref: 'sid-1' }), new Set(['session:sid-2']))).toBe('running')
    // 空位没有主体 key，别人的 waiting 不会让它亮
    expect(seatDot(seat({ state: 'none', current_ref: '' }), new Set(['session:sid-1']))).toBe('none')
  })
})

describe('seat groups', () => {
  const rows = [
    seat({ id: 'c', name: 'review', project_key: 'p2' }),
    seat({ id: 'b', name: 'Build', project_key: 'p1' }),
    seat({ id: 'a', name: 'api', project_key: 'p1' }),
    seat({ id: 'd', name: 'Docs', project_key: 'p2' }),
  ]

  it('groups by project and sorts both levels by name', () => {
    const got = groupSeats(rows).map((g) => [g.project_key, g.seats.map((s) => s.name)])
    expect(got).toEqual([
      ['p1', ['api', 'Build']],
      ['p2', ['Docs', 'review']],
    ])
  })

  it('keeps the order whatever order the seats arrive in and whoever is active', () => {
    const before = groupSeats(rows).map((g) => g.seats.map((s) => s.id).join(','))
    // 打开某一行 / 它回了一句 / 状态变了：只改状态，不改顺序
    const after = groupSeats(
      [...rows].reverse().map((s) => ({ ...s, state: 'awaiting' as const, waiting: 'answer' })),
    ).map((g) => g.seats.map((s) => s.id).join(','))
    expect(after).toEqual(before)
  })

  it('filters by project and leaves archived seats out unless asked for', () => {
    const withArchived = [...rows, seat({ id: 'z', name: 'old', project_key: 'p1', archived_at: 9 })]
    expect(groupSeats(withArchived).flatMap((g) => g.seats.map((s) => s.id))).not.toContain('z')
    expect(groupSeats(withArchived, { archived: true }).flatMap((g) => g.seats.map((s) => s.id))).toEqual(['z'])
    expect(groupSeats(rows, { project: 'p2' })).toHaveLength(1)
    expect(groupSeats([])).toEqual([])
  })
})

describe('seats grouped by team', () => {
  const rows = [
    seat({ id: 'a', name: 'api', project_key: 'p1' }),
    seat({ id: 'b', name: 'build', project_key: 'p1' }),
    seat({ id: 'c', name: 'docs', project_key: 'p1' }),
  ]
  const view = (id: string, name: string, seatIDs: string[]): TeamView => ({
    id,
    project_key: 'p1',
    name,
    leader_seat_id: seatIDs[0],
    relay_mode: 'leader',
    relay_round_limit: 3,
    relay_daily_limit: 20,
    merge_window_sec: 120,
    created_at: 1,
    updated_at: 1,
    roster: seatIDs.map((seatID) => ({ ...seat({ id: seatID }), role: 'member' as const })),
  })

  it('maps a seat to its team', () => {
    const teams = [view('t1', 'crew', ['a', 'b'])]
    expect(teamOfSeat(teams, 'a')?.name).toBe('crew')
    expect(teamOfSeat(teams, 'c')).toBeUndefined()
    // 列表接口不带花名册：团队里的座位就看不到分组，退回按项目显示
    expect(teamOfSeat([{ ...view('t1', 'crew', ['a']), roster: undefined }], 'a')).toBeUndefined()
  })

  it('puts the seats of a team under the team, the rest directly under the project', () => {
    const got = groupSeatsByTeam(rows, [view('t2', 'zulu', ['c']), view('t1', 'Alpha', ['a', 'b'])])
    expect(got).toHaveLength(1)
    expect(got[0].project_key).toBe('p1')
    // 团队组按团队名，组内座位按名字
    expect(got[0].teams.map((team) => [team.team_name, team.seats.map((s) => s.name)])).toEqual([
      ['Alpha', ['api', 'build']],
      ['zulu', ['docs']],
    ])
    expect(got[0].seats).toEqual([])
  })

  it('leaves the roster exactly as before when no team is known', () => {
    expect(groupSeatsByTeam(rows, [])).toEqual([
      { project_key: 'p1', teams: [], seats: rows },
    ])
    // 不属于团队的座位留在项目下，与团队组共存
    const got = groupSeatsByTeam(rows, [view('t1', 'crew', ['a'])])
    expect(got[0].teams.map((team) => team.seats.map((s) => s.id))).toEqual([['a']])
    expect(got[0].seats.map((s) => s.id)).toEqual(['b', 'c'])
  })

  it('still filters by project and leaves archived seats out', () => {
    const withArchived = [...rows, seat({ id: 'z', name: 'old', project_key: 'p1', archived_at: 9 })]
    expect(groupSeatsByTeam(withArchived, [view('t1', 'crew', ['a'])]).flatMap((g) => g.seats.map((s) => s.id))).not.toContain('z')
    expect(groupSeatsByTeam(rows, [], { project: 'p2' })).toEqual([])
  })

  it('renders the team title as a link into the team page', async () => {
    const app = createSSRApp({
      render: () =>
        h(SeatRoster as never, {
          fetchOpenPlan: async () => ({}),
          patchSeat: async () => ({}),
          fetchHistory: async () => ({}),
          waitingKeys: [],
          seats: rows,
          teams: [view('t1', 'crew', ['a', 'b'])],
        }),
    })
    app.use(
      createRouter({
        history: createMemoryHistory(),
        routes: [{ path: '/:p(.*)*', component: { render: () => null } }],
      }),
    )
    const html = await renderToString(app)
    expect(html).toContain('data-test="seat-team-crew"')
    expect(html).toContain('href="/team?id=t1"')
    // 团队组里的座位仍按以前的结构渲染（行按钮、菜单）
    expect(html).toContain('data-test="seat-row-api"')
    expect(html).toContain('data-test="seat-row-docs"')
    // 团队标题排在它下面的座位之前
    expect(html.indexOf('seat-team-crew')).toBeLessThan(html.indexOf('seat-row-api'))
    expect(html.indexOf('seat-row-api')).toBeLessThan(html.indexOf('seat-row-docs'))
  })
})

describe('the roster header (issue gofer-x8lu)', () => {
  it('renders the name and the count as separate elements, never as "Resident sessions0"', async () => {
    const app = createSSRApp({
      render: () =>
        h(SeatRoster as never, {
          fetchOpenPlan: async () => ({}),
          patchSeat: async () => ({}),
          fetchHistory: async () => ({}),
          waitingKeys: [],
          seats: [seat({ id: 'a', name: 'api' }), seat({ id: 'b', name: 'docs' })],
        }),
    })
    app.use(
      createRouter({
        history: createMemoryHistory(),
        routes: [{ path: '/:p(.*)*', component: { render: () => null } }],
      }),
    )
    const html = await renderToString(app)
    // 名字与计数各自一个 span：名字占满一行，计数靠右（不是连在一起的一串文字）
    expect(html).toMatch(new RegExp(`<span class="group-name"[^>]*>${t('workbench.seat.title')}</span>`))
    expect(html).toMatch(/<span class="group-count"[^>]*>2<\/span>/)
  })

  it('gives the header the same spacing as the ACTIVE group header', () => {
    // 侧栏的 .group-head / .group-name / .group-count 是 WorkbenchSidebar 的 scoped 样式，
    // 进了名册组件就没了；名册自己那份必须给名字 flex: 1（否则渲染成「Resident sessions0」）。
    const src = rosterSource()
    const head = src.match(/^\.seat-head \{([^}]*)\}/m)?.[1] ?? ''
    expect(head).toContain('display: flex')
    expect(head).toContain('gap: var(--s1)')
    const name = src.match(/^\.seat-head \.group-name \{([^}]*)\}/m)?.[1] ?? ''
    expect(name).toContain('flex: 1')
    const count = src.match(/^\.seat-head \.group-count \{([^}]*)\}/m)?.[1] ?? ''
    expect(count).toContain('font-variant-numeric: tabular-nums')
  })
})

describe('opening a seat thread', () => {
  it('reads the session id out of a thread id', () => {
    expect(sessionIDOfThread('s:sid-1')).toBe('sid-1')
    expect(sessionIDOfThread('r:sid-2')).toBe('sid-2')
    expect(sessionIDOfThread('j:job-1')).toBe('')
    expect(sessionIDOfThread('')).toBe('')
  })

  it('tells session threads from one-shot job threads', () => {
    expect(isSessionThread({ id: 'r:sid-1', kind: 'relay' } as WorkbenchThread)).toBe(true)
    expect(isSessionThread({ id: 's:sid-1', kind: 'agent' } as WorkbenchThread)).toBe(true)
    expect(isSessionThread({ id: 'j:job-1', kind: 'job' } as WorkbenchThread)).toBe(false)
  })

  it('prefers the thread the seat reports and builds the terminal one otherwise', () => {
    expect(seatThreadID(seat({ thread_id: 's:x', current_ref: 'x' }))).toBe('s:x')
    expect(seatThreadID(seat({ kind: 'terminal', current_ref: 'sid-1' }))).toBe('r:sid-1')
    expect(canOpenThread(seat({ current_ref: '' }))).toBe(false)
  })

  it('shortens the sitting session id for the row', () => {
    expect(seatRefLabel({ current_ref: '', kind: 'terminal' })).toBe('')
    expect(seatRefLabel({ current_ref: 'abcdefghijklmnop', kind: 'terminal' })).toBe('abcdefgh…mnop')
    expect(seatRefLabel({ current_ref: 'short', kind: 'acp' })).toBe('short')
  })
})

describe('the command that goes back into a seat', () => {
  const plan: SeatOpenPlan = {
    seat_id: 's1',
    kind: 'terminal',
    runner: 'w-docker',
    cwd: '/work/repo',
    resumable: true,
    sh: "claude --resume sid-1",
    powershell: 'claude --resume sid-1',
    new_sh: 'claude',
    new_powershell: 'claude',
  }

  it('picks the shell for the browser platform', () => {
    expect(detectShell('Win32')).toBe('powershell')
    expect(detectShell('MacIntel')).toBe('sh')
    expect(detectShell(undefined)).toBe('sh')
  })

  it('resumes the session when it can, and falls back to a fresh session', () => {
    expect(seatCommand(plan, 'sh')).toMatchObject({ kind: 'resume', command: 'claude --resume sid-1' })
    expect(seatCommand({ ...plan, sh: 'gofer seat open review' }, 'sh').command).toBe('gofer seat open review')
    expect(seatCommand({ ...plan, resumable: false, reason: 'vacant' }, 'powershell')).toMatchObject({
      kind: 'new',
      command: 'claude',
      reason: 'vacant',
    })
  })

  it('reports the reason when there is no command at all', () => {
    expect(seatCommand({ ...plan, resumable: false, reason: 'unknown_agent', new_sh: '', new_powershell: '' }, 'sh')).toMatchObject({
      kind: 'none',
      command: '',
      reason: 'unknown_agent',
    })
    expect(seatCommand(null, 'sh')).toMatchObject({ kind: 'none', reason: '' })
  })
})

describe('charter by whom', () => {
  it('reads the writer out of charter_by', () => {
    expect(charterBySession('user')).toBe('')
    expect(charterBySession('session:sid-1')).toBe('sid-1')
    expect(charterBySession(undefined)).toBe('')
  })
})

describe('the “make it X?” hint on a session row', () => {
  it('takes the first candidate and can be dismissed for one seat', () => {
    const candidates = [seat({ id: 'a', name: 'review' }), seat({ id: 'b', name: 'build' })]
    expect(seatHintOf(candidates, new Set(), 'r:sid-1')).toEqual({ seatID: 'a', name: 'review' })
    expect(seatHintOf(candidates, new Set(['a']), 'r:sid-1')).toEqual({ seatID: 'b', name: 'build' })
    expect(seatHintOf(candidates, new Set(['a', 'b']), 'r:sid-1')).toBeNull()
    expect(seatHintOf(candidates, new Set(['r:sid-1']), 'r:sid-1')).toBeNull()
    expect(seatHintOf([], new Set(), 'r:sid-1')).toBeNull()
  })

  it('remembers a dismissal locally', () => {
    const store = new Map<string, string>()
    const storage = {
      getItem: (key: string) => store.get(key) ?? null,
      setItem: (key: string, value: string) => { store.set(key, value) },
    }
    expect(readDismissedSeats(storage).size).toBe(0)
    rememberDismissedSeat(storage, 'a')
    rememberDismissedSeat(storage, 'b')
    expect([...readDismissedSeats(storage)]).toEqual(['a', 'b'])
    expect(store.get(SEAT_HINT_DISMISSED_KEY)).toBe('a,b')
    // 没有本地存储时只在本页生效，不抛
    expect(rememberDismissedSeat(undefined, 'c').has('c')).toBe(true)
  })
})

describe('the charter history of a seat', () => {
  const rows = [
    { id: 1, purpose: 'v1', charter: 'be careful', by: 'user', at: 100 },
    { id: 2, purpose: 'v2', charter: 'line one\n\n  line   two', by: 'session:sid-w', at: 200 },
    { id: 3, purpose: 'v3', charter: '', by: 'user', at: 200 },
  ]

  it('lists the newest revision first and folds each body to one line', () => {
    const got = charterHistoryRows(rows)
    expect(got.map((r) => r.id)).toEqual([3, 2, 1])
    expect(got[1]).toMatchObject({ by: 'session:sid-w', preview: 'line one line two', body: 'line one\n\n  line   two' })
    // 没有章程正文时用用途当预览，空的给空串（界面显示「（空）」）
    expect(got[0].preview).toBe('v3')
    expect(charterHistoryRows(undefined)).toEqual([])
  })

  it('truncates a long preview with an ellipsis', () => {
    expect(foldText('a'.repeat(10), 5)).toBe('aaaa…')
    expect(foldText('  short  ', 60)).toBe('short')
    expect(foldText('multi\nline')).toBe('multi line')
  })
})

describe('the roster component', () => {
  // 行上「打开线程」走 router.push；SSR 里装一个 memory router 就够（不实际导航）。
  function render(props: Record<string, unknown>): Promise<string> {
    const app = createSSRApp({
      render: () =>
        h(SeatRoster as never, {
          fetchOpenPlan: async () => ({}),
          patchSeat: async () => ({}),
          fetchHistory: async () => ({}),
          waitingKeys: [],
          seats: [],
          ...props,
        }),
    })
    app.use(createRouter({ history: createMemoryHistory(), routes: [{ path: '/workbench', component: { render: () => null } }] }))
    return renderToString(app)
  }

  const seats = [
    seat({ id: 'a', name: 'api', project_key: 'p1', purpose: '审 PR', current_ref: 'sid-1' }),
    seat({ id: 'b', name: 'docs', project_key: 'p2', purpose: '写文档', current_ref: '' , state: 'none' }),
  ]

  it('renders one section per project with the seat rows in name order', async () => {
    const html = await render({ seats })
    expect(html).toContain('data-test="seat-roster"')
    expect(html).toContain('data-project="p1"')
    expect(html).toContain('data-project="p2"')
    expect(html).toContain('data-test="seat-row-api"')
    expect(html).toContain('data-test="seat-row-docs"')
    expect(html.indexOf('seat-row-api')).toBeLessThan(html.indexOf('seat-row-docs'))
    expect(html).toContain('审 PR')
    expect(html).toContain('写文档')
  })

  it('turns a row into 「等我」 when its key shows up in the waiting snapshot', async () => {
    expect(await render({ seats })).toContain('data-state="running"')
    const waiting = await render({ seats, waitingKeys: ['session:sid-1'] })
    expect(waiting).toContain('data-state="waiting"')
    expect(waiting).toContain('data-test="seat-row-api"')
  })

  it('shows a failed acp position as its own dot, apart from an ended one', async () => {
    const rows = [
      seat({ id: 'f', name: 'weekly', kind: 'acp', current_ref: 'job-1', state: 'failed' }),
      seat({ id: 'e', name: 'api', kind: 'acp', current_ref: 'job-2', state: 'ended' }),
    ]
    const html = await render({ seats: rows })
    expect(html).toContain('data-state="failed"')
    expect(html).toContain('data-state="ended"')
  })

  it('shows the current flow step beside the dot, and nothing for a seat with no flow', async () => {
    const rows = [
      seat({
        id: 'a',
        name: 'api',
        project_key: 'p1',
        current_ref: 'sid-1',
        stage: { work_item_id: 'w-1', step: 'doing', step_no: 2, step_total: 3, status: 'active' },
      }),
      seat({ id: 'b', name: 'docs', project_key: 'p1', current_ref: 'sid-2' }),
      seat({ id: 'c', name: 'vacant', project_key: 'p1', state: 'none' }),
    ]
    const html = await render({ seats: rows })
    // 坐着会话且开了流程的那一行有徽标：「<步骤> n/N」
    expect(html).toContain('data-test="stage-badge"')
    expect(html).toContain(t('work.stage.badge', { step: t('work.stage.step.doing'), no: 2, total: 3 }))
    // 没开流程 / 空着的两行没有徽标：整页只有一个
    expect(html.split('data-test="stage-badge"').length - 1).toBe(1)
  })

  it('respects the project filter and shows nothing when every seat is filtered out', async () => {
    const html = await render({ seats, project: 'p2' })
    expect(html).not.toContain('data-project="p1"')
    expect(await render({ seats, project: 'nope' })).not.toContain('data-test="seat-roster"')
  })

  // 名册行的排版（用户 2026-11-29 反馈）：第一行 状态点 · 名字 · 未读点，下面的行从名字那一列开始。
  // 以前 .ref 靠自动排布，有未读点时被挤到下一行第 1 列，把第 1 列撑宽、名字被挤到中间。
  it('keeps the row grid stable when a row has both an unread dot and a job ref', async () => {
    const rows = [
      seat({ id: 'a', name: 'api', project_key: 'p1', unread: true, current_ref: 'sid-1', purpose: '审 PR' }),
      // 同组里没有未读点 / 引用的行：第一列不能因为它而变宽或变窄
      seat({ id: 'b', name: 'docs', project_key: 'p1', state: 'none' }),
    ]
    const html = await render({ seats: rows })
    // 三块各在自己的格子里，都在名字那一列或其后
    expect(html).toMatch(/<span class="lead"( data-v-\w+)?>/)
    expect(html).toContain('<span class="nm" title="api"')
    expect(html).toMatch(/<span class="unread" title=/)
    // 用途与引用包在同一格里（位置不随有无未读 / 引用而变）
    expect(html).toMatch(/<span class="meta"( data-v-\w+)?><span class="use"( data-v-\w+)?>审 PR<\/span><span class="ref"( data-v-\w+)?>sid-1<\/span><\/span>/)
    // 每一块自己写明列位置（CSS 断言见下）
    const css = rosterSource()
    expect(css).toMatch(/\.lead \{[\s\S]*?grid-column: 1;/)
    expect(css).toMatch(/\.nm \{[\s\S]*?grid-column: 2;/)
    expect(css).toMatch(/\.unread \{[\s\S]*?grid-column: 3;/)
    expect(css).toMatch(/\.meta \{[\s\S]*?grid-column: 2 \/ 4;/)
    expect(css).toMatch(/\.topic \{[\s\S]*?grid-column: 2 \/ 4;/)
  })

  // 主题（用户 2026-11-29 反馈）：坐着的会话有主题时多一行，没有就是两行。
  it('shows the sitting session topic as a third line only when there is one', async () => {
    const rows = [
      seat({ id: 'a', name: 'api', project_key: 'p1', current_ref: 'sid-1' }),
      seat({ id: 'b', name: 'docs', project_key: 'p1', current_ref: 'sid-2' }),
    ]
    const withTopic = await render({ seats: rows, topics: { 'sid-1': '审 PR 队列' } })
    expect(withTopic).toMatch(/<span class="topic" title="审 PR 队列"( data-v-\w+)?>审 PR 队列<\/span>/)
    // 只有有主题的那一行多一行：整页一个 .topic
    expect(withTopic.split('class="topic"').length - 1).toBe(1)
    // 名字 / 主题 / 用途与引用 的顺序
    expect(withTopic.indexOf('class="nm"')).toBeLessThan(withTopic.indexOf('class="topic"'))
    expect(withTopic.indexOf('class="topic"')).toBeLessThan(withTopic.indexOf('class="meta"'))
    // 没有主题（或根本没给这张表）时保持两行，没有 .topic
    expect(await render({ seats: rows })).not.toContain('class="topic"')
    expect(await render({ seats: rows, topics: {} })).not.toContain('class="topic"')
  })
})

describe('the topic of a seated session', () => {
  const rows = [
    seat({ id: 'a', name: 'api', current_ref: 'sid-1' }),
    seat({ id: 'b', name: 'docs', current_ref: 'sid-2', thread_id: 's:sid-2' }),
    seat({ id: 'c', name: 'vacant', current_ref: '', state: 'none' }),
    seat({ id: 'd', name: 'acp', kind: 'acp', current_ref: 'job-1' }),
  ]

  it('reads the topic by the session the seat is sitting in', () => {
    expect(seatTopicOf(rows[0], { 'sid-1': '审 PR 队列' })).toBe('审 PR 队列')
    // seat 自己给的线程（s:）也取会话 id
    expect(seatTopicOf(rows[1], { 'sid-2': '写文档' })).toBe('写文档')
    // 空位、acp 座位（引用是 job）没有会话主题
    expect(seatTopicOf(rows[2], { 'sid-2': '写文档' })).toBe('')
    expect(seatTopicOf(rows[3], { 'job-1': 'x' })).toBe('')
    expect(seatTopicOf(rows[0], undefined)).toBe('')
  })

  it('collects the session ids of the roster and maps the topics it found', () => {
    expect(seatSessionIDs(rows)).toEqual(['sid-1', 'sid-2'])
    expect(seatSessionIDs([])).toEqual([])
    const got = seatTopics(rows, [
      { session_id: 'sid-1', topic: ' 审 PR 队列 ' },
      { session_id: 'sid-2', topic: '' },
      { session_id: 'other', topic: '不在这张名册上' },
    ])
    expect(got).toEqual({ 'sid-1': '审 PR 队列' })
  })
})

// rosterSource 读组件的源码（SSR 渲染出的 HTML 不含 scoped 样式，列位置只能从源码断言）。
function rosterSource(): string {
  const files = import.meta.glob('./SeatRoster.vue', { eager: true, query: '?raw', import: 'default' })
  return Object.values(files)[0] as string
}
