// 团队 / 座位的管理入口（新建团队、新建座位、团队页加成员 / 换 leader / 归档）：能渲染的组件
// 用 SSR 断言渲染出的钩子，对话框与页面接线按源码断言（仓库里没有 DOM 测试环境）。
import { describe, expect, it } from 'vitest'
import { createSSRApp, h } from 'vue'
import { renderToString } from 'vue/server-renderer'
import type { TeamRosterEntry } from '../../api/types'
import TeamList from './TeamList.vue'
import TeamRoster from './TeamRoster.vue'

const sources = import.meta.glob(['./*.vue', '../seat/*.vue', '../workbench/SeatRoster*.vue', '../../views/Team.vue'], {
  eager: true,
  query: '?raw',
  import: 'default',
}) as Record<string, string>

function source(name: string): string {
  const hit = Object.entries(sources).find(([path]) => path.endsWith(`/${name}`))
  if (!hit) throw new Error(`source not found: ${name}`)
  return hit[1]
}

async function render(component: unknown, props: Record<string, unknown>): Promise<string> {
  return renderToString(createSSRApp({ render: () => h(component as never, props) }))
}

// tagOf：取带这个 data-test 的那个标签本身（SSR 的属性顺序不稳定，按标签断言更稳）。
function tagOf(html: string, testId: string): string {
  const at = html.indexOf(`data-test="${testId}"`)
  if (at < 0) return ''
  return html.slice(html.lastIndexOf('<', at), html.indexOf('>', at) + 1)
}

function entry(id: string, name: string, role: TeamRosterEntry['role']): TeamRosterEntry {
  return {
    id,
    name,
    role,
    project_key: 'gofer',
    charter_by: 'user',
    kind: 'terminal',
    state: 'none',
    created_at: 1,
    updated_at: 1,
  }
}

describe('TeamList 的新建团队按钮', () => {
  it('renders the button above the rows, even with no teams yet', async () => {
    const html = await render(TeamList, { rows: [] })
    expect(html).toContain('data-test="team-list-create"')
    expect(html).toContain('data-test="team-list-empty"')
    expect(html).not.toContain('disabled')
  })

  it('greys out with the reason when the caller may not create', async () => {
    const html = await render(TeamList, { rows: [], createBlock: '需要「管理他人席位」权限' })
    const button = tagOf(html, 'team-list-create')
    expect(button).toContain('disabled')
    expect(button).toContain('title="需要「管理他人席位」权限"')
  })

  it('asks the page to open the dialog', () => {
    expect(source('TeamList.vue')).toContain("emit('create')")
  })
})

describe('TeamRoster 的管理按钮', () => {
  const roster = [entry('seat-a', 'alpha', 'leader'), entry('seat-b', 'beta', 'member')]

  it('shows the per-row actions only when managing', async () => {
    expect(await render(TeamRoster, { roster })).not.toContain('data-test="team-member-remove-beta"')
    const html = await render(TeamRoster, { roster, leaderSeatId: 'seat-a', manage: true })
    // 成员可以移除，leader 不行；leader 的「设为 leader」是灰的
    expect(tagOf(html, 'team-member-remove-beta')).toContain('member-act--danger')
    expect(html).not.toContain('data-test="team-member-remove-alpha"')
    expect(tagOf(html, 'team-member-leader-alpha')).toContain('disabled')
    expect(tagOf(html, 'team-member-leader-beta')).not.toContain('disabled')
  })

  it('emits makeLeader / remove for the page to confirm and call', () => {
    const src = source('TeamRoster.vue')
    expect(src).toContain("emit('makeLeader', seat)")
    expect(src).toContain("emit('remove', seat)")
  })
})

describe('新建团队对话框', () => {
  const src = source('TeamCreateDialog.vue')

  it('reuses the seat form instead of a second copy', () => {
    expect(src).toContain("import SeatFormDialog from '../seat/SeatFormDialog.vue'")
    expect(src).toContain('<SeatFormDialog')
    // 内嵌表单建好的座位进当前项目的候选，并选中（没有 leader 就当 leader）
    expect(src).toContain('function onSeatCreated(seat: SeatView): void')
    expect(src).toContain('form.value.leader = seat.id')
  })

  it('builds the request through the shared form logic and posts it', () => {
    expect(src).toContain('buildTeamCreate(form.value)')
    expect(src).toContain('createTeamAction(built.req)')
    expect(src).toContain("emit('created', result.team)")
    // 失败在对话框里显示服务端原话
    expect(src).toContain("t('team.create.failed', { msg: result.error })")
  })

  it('keeps the seat list of the chosen project and drops stale choices on a project change', () => {
    expect(src).toContain('listSeats({ project })')
    expect(src).toContain('if (form.value.leader && !ids.has(form.value.leader)) form.value.leader = \'\'')
    expect(src).toContain('form.value.members = form.value.members.filter((id) => ids.has(id))')
  })

  it('keeps the advanced knobs collapsed by default', () => {
    expect(src).toContain('data-test="team-create-more"')
    expect(src).toContain('v-if="moreOpen"')
    expect(src).toContain('v-model="form.relayRoundLimit"')
    expect(src).toContain('v-model="form.relayDailyLimit"')
    expect(src).toContain('v-model="form.mergeWindowSec"')
    expect(src).toContain('v-model="form.relayMode"')
  })
})

describe('新建座位对话框', () => {
  const src = source('SeatFormDialog.vue')

  it('posts through createSeat with the shared form logic', () => {
    expect(src).toContain('buildSeatCreate(')
    expect(src).toContain('createSeat(built.req)')
    expect(src).toContain("emit('created', seat)")
  })

  it('locks the project when the caller already picked one, and offers a picker otherwise', () => {
    expect(src).toContain('const fixedProject = computed(() => (props.project ?? \'\').trim())')
    expect(src).toContain('data-test="seat-form-project"')
    expect(src).toContain('test-id="seat-form-project-pick"')
  })
})

describe('团队页接线', () => {
  const src = source('Team.vue')

  it('opens the create dialog from the list and goes to the new team', () => {
    expect(src).toContain('<TeamCreateDialog')
    expect(src).toContain(':create-block="sendBlock"')
    expect(src).toContain('@create="createOpen = true"')
    expect(src).toContain('@created="onCreateTeam"')
    expect(src).toContain('void router.push(teamLink(team.id))')
  })

  it('wires the roster actions and the manage block to the store actions', () => {
    expect(src).toContain('@make-leader="makeLeader"')
    expect(src).toContain('@remove="removeMember"')
    expect(src).toContain('addTeamMemberAction(')
    expect(src).toContain('setTeamLeaderAction(')
    expect(src).toContain('setTeamBriefAction(')
    // 移除成员先确认
    expect(src).toContain("t('team.manage.confirmRemove', { name: seat.name })")
    // 归档二次确认，成功后回列表
    expect(src).toContain('@click="confirmingArchive = true"')
    expect(src).toContain('archiveCurrentTeamAction(team.id)')
    expect(src).toContain("void router.push({ path: '/team' })")
    // 加成员的候选只列同项目里还不在花名册上的座位
    expect(src).toContain('seatOptions(projectSeats.value')
    expect(src).toContain('listSeats({ project })')
  })
})

describe('常驻会话名册的新建座位', () => {
  it('puts a button next to the roster title and keeps the section reachable when empty', () => {
    const src = source('SeatRoster.vue')
    expect(src).toContain('data-test="seat-create"')
    expect(src).toContain("emit('create')")
    expect(src).toContain('v-if="total > 0 || canCreate"')
  })

  it('opens the shared seat form from the panel and refetches the roster', () => {
    const src = source('SeatRosterPanel.vue')
    expect(src).toContain("import SeatFormDialog from '../seat/SeatFormDialog.vue'")
    expect(src).toContain('@create="createSeatOpen = true"')
    expect(src).toContain('<SeatFormDialog v-model="createSeatOpen"')
    expect(src).toContain('@created="refresh"')
  })
})
