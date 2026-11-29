// 团队页（计划 2026-11-26-team-plan.md §2.6）的纯逻辑：团队地址、时间线条目、卡片文案。
//
// 时间线用统一的 ConversationTimeline 渲染（components/ConversationTimeline.vue）：
//   - letter 是信件，按「谁发的」走气泡（人发的是 user 靠右，成员 / leader 是 agent 靠左），
//     抬头写「from → to」，正文是服务端给的预览，hop / 规则 / 结局与「打开成员线程」走 #extra；
//   - eval 与 ledger 是流程记录，不是对话：转成 custom 条目，由页面渲染成居中的一行小字
//     （ledger 更弱化）。
// 服务端给的都是已经拼好的字段（internal/team/timeline.go），这里不再推导业务含义。
import { t, te } from '../i18n'
import type { TeamRosterEntry, TeamTimelineItem, TeamTimelineParty, TeamView } from '../api/types'
import type { ConversationEntry } from './conversationTimeline'

// teamAddress 是给团队发言用的地址（与 `gofer team say` 同一个：team:<名字>@<项目>）。
export function teamAddress(team: Pick<TeamView, 'name' | 'project_key'>): string {
  const name = (team.name ?? '').trim()
  if (!name) return ''
  const project = (team.project_key ?? '').trim()
  return project ? `team:${name}@${project}` : `team:${name}`
}

// teamLink 是团队页的站内目标（「等我」团队卡与名册的团队标题都指向它）。
export function teamLink(id: string | undefined): string {
  const value = (id ?? '').trim()
  return value ? `/team?id=${encodeURIComponent(value)}` : '/team'
}

// shortRef 把会话 / job id 缩短成一眼能看的长度（完整值放在 title 里）。
export function shortRef(ref: string | undefined): string {
  const value = (ref ?? '').trim()
  if (!value) return ''
  return value.length > 14 ? `${value.slice(0, 8)}…${value.slice(-4)}` : value
}

// partyLabel 是时间线一端的显示名：座位名 > 地址 > 短 id > 主体类型。
export function partyLabel(party: TeamTimelineParty | undefined): string {
  if (!party) return ''
  const seat = (party.seat_name ?? '').trim()
  if (seat) return seat
  const address = (party.address ?? '').trim()
  if (address) return address
  const ref = (party.ref ?? '').trim()
  if (ref) return shortRef(ref)
  return (party.kind ?? '').trim()
}

// letterTitle 是 letter 条目的抬头：「<发件> → <收件>」，两端都缺时用「系统」。
export function letterTitle(item: Pick<TeamTimelineItem, 'from' | 'to' | 'system_kind'>): string {
  const from = partyLabel(item.from) || (item.system_kind ? t('team.timeline.system') : t('team.timeline.unknown'))
  const to = partyLabel(item.to)
  return to ? `${from} → ${to}` : from
}

// labelOr 是「字典里有就用界面语言，没有就原样显示服务端字段」：新增的规则 / 结局不会变成空白。
function labelOr(key: string, raw: string): string {
  return te(key) ? t(key) : raw
}

export function ruleLabel(rule: string | undefined): string {
  const value = (rule ?? '').trim()
  return value ? labelOr(`team.rule.${value}`, value) : ''
}

export function outcomeLabel(outcome: string | undefined): string {
  const value = (outcome ?? '').trim()
  return value ? labelOr(`team.outcome.${value}`, value) : ''
}

export function evalOutcomeLabel(outcome: string | undefined): string {
  const value = (outcome ?? '').trim()
  return value ? labelOr(`team.eval.${value}`, value) : ''
}

// isDirectionUser：人发的信靠右、成员 / leader / 系统的信靠左（与工作台对话的左右语义一致）。
export function isDirectionUser(item: Pick<TeamTimelineItem, 'from'>): boolean {
  return (item.from?.kind ?? '') === 'caller'
}

// timelineEntries 把服务端的时间线条目转成 ConversationTimeline 的条目：letter 走气泡，
// eval / ledger 走 custom（id 就是服务端的 key，页面据此取原始条目）。顺序照服务端给的
// （最新在前），不重排。
export function timelineEntries(
  items: readonly TeamTimelineItem[],
  time: (at: number) => string,
  timeTitle: (at: number) => string,
): ConversationEntry[] {
  return items.map((item) => {
    if (item.kind === 'letter') {
      return {
        kind: isDirectionUser(item) ? 'user' : 'agent',
        id: item.key,
        text: item.preview ?? '',
        label: letterTitle(item),
        time: time(item.at),
        timeTitle: timeTitle(item.at),
      }
    }
    return { kind: 'custom', id: item.key }
  })
}

// itemOfKey：custom 条目回到服务端原始条目（页面的 #custom 插槽只拿到 id）。
export function itemOfKey(items: readonly TeamTimelineItem[], key: string): TeamTimelineItem | undefined {
  return items.find((item) => item.key === key)
}

// letterThread 是「这条信产自哪个工作台线程」：先看发件端（成员写的结果），再退到收件端
// （leader 派活时收件的那一侧）。两端都没有线程时返回空串，不造一个假的目标。
export function letterThread(item: Pick<TeamTimelineItem, 'from' | 'to'>): string {
  const from = (item.from?.thread_id ?? '').trim()
  if (from) return from
  return (item.to?.thread_id ?? '').trim()
}

// sortRoster 把花名册排成 leader 在前、其余按名字（服务端已经是这个顺序，这里兜住旧 server 与
// 手工拼的应答；名字比较与工作台名册同一口径：小写、忽略首尾空白）。
export function sortRoster(
  roster: readonly TeamRosterEntry[] | undefined,
): TeamRosterEntry[] {
  const rows = [...(roster ?? [])]
  rows.sort((a, b) => {
    const byRole = (a.role === 'leader' ? 0 : 1) - (b.role === 'leader' ? 0 : 1)
    if (byRole !== 0) return byRole
    const left = (a.name ?? '').trim().toLocaleLowerCase()
    const right = (b.name ?? '').trim().toLocaleLowerCase()
    if (left === right) return 0
    return left < right ? -1 : 1
  })
  return rows
}

// ---- 团队列表（/team 不带 id） ----

// TeamCardLike 是「等我」卡片的最小形状：今天页的 TodayCard 与收件箱的 InboxItem 都是这两列。
export interface TeamCardLike {
  kind?: string
  refs?: { team_id?: string } | null
}

// teamWaitingIDs 从一份「等我」卡片里挑出 kind=team 的团队 id：列表行据此标「有卡等你」。
// 数据还没加载（今天 / 收件箱都可能是空）时传空数组即可——拿不到就不标，不另外请求。
export function teamWaitingIDs(cards: readonly TeamCardLike[] | null | undefined): Set<string> {
  const out = new Set<string>()
  for (const card of cards ?? []) {
    if ((card?.kind ?? '') !== 'team') continue
    const id = (card.refs?.team_id ?? '').trim()
    if (id) out.add(id)
  }
  return out
}

// TeamListRow 是团队列表的一行：列表接口不带花名册，所以 leader 名与成员数来自补读的单团队详情；
// 读不到时 leader 回落成座位 id 的短写、members 为 null（界面说「未知」，不编一个 0）。
export interface TeamListRow {
  id: string
  name: string
  project: string
  leader: string
  members: number | null
  // waiting = 「等我」里还挂着这个团队的一张卡
  waiting: boolean
}

// teamLeaderSeat：花名册里的 leader（先按 role，再退到团队行上的 leader_seat_id）。
export function teamLeaderSeat(team: Pick<TeamView, 'roster' | 'leader_seat_id'>): TeamRosterEntry | undefined {
  const roster = team.roster ?? []
  return roster.find((seat) => seat.role === 'leader') ?? roster.find((seat) => seat.id === team.leader_seat_id)
}

export function teamListRow(team: TeamView, waiting: ReadonlySet<string> = new Set()): TeamListRow {
  const id = (team.id ?? '').trim()
  const leader = teamLeaderSeat(team)
  return {
    id,
    name: (team.name ?? '').trim(),
    project: (team.project_key ?? '').trim(),
    leader: (leader?.name ?? '').trim() || shortRef(team.leader_seat_id),
    // 成员数按花名册人数算（leader + 成员），与团队页副标题同一个口径
    members: team.roster ? team.roster.length : null,
    waiting: waiting.has(id),
  }
}

export function teamListRows(
  teams: readonly TeamView[] | null | undefined,
  waiting: ReadonlySet<string> = new Set(),
): TeamListRow[] {
  return (teams ?? []).map((team) => teamListRow(team, waiting))
}

// ledgerSeats 把账本记录里的座位 id 换成座位名（这个团队的座位上才有名字；不在团队里的给短 id）。
export function ledgerSeats(seatIDs: readonly string[] | undefined, roster: readonly TeamRosterEntry[]): string[] {
  const byID = new Map(roster.map((seat) => [seat.id, seat.name]))
  return (seatIDs ?? []).map((id) => byID.get(id) || shortRef(id))
}

// 团队卡的类别标签（「等我」/ 收件箱 / 今天页共用）：kind=team 的三种 subtype 各有一句，
// 其它 kind 返回空串，调用方回落到原来的 kind 文案。
export function teamCardLabel(kind: string, subtype: string | undefined): string {
  if (kind !== 'team') return ''
  const value = (subtype ?? '').trim()
  if (value && te(`today.team.${value}`)) return t(`today.team.${value}`)
  return t('today.kind.team')
}

// teamSubtypeOfKey 是收件箱条目的 subtype：InboxItem 不带 subtype 字段，而服务端给团队卡定的
// key 就是 `team:<id>`（missing_eval）与 `team:<id>:<kind>`（另外两种），见
// internal/inbox/team_cards.go。只认这三种已知值，不认识的返回空串（由调用方回落到通用文案）。
export const TEAM_SUBTYPES: readonly string[] = ['missing_eval', 'relay_handed', 'members_offline']

export function teamSubtypeOfKey(subtype: string | undefined, key: string): string {
  const value = (subtype ?? '').trim()
  if (value && TEAM_SUBTYPES.includes(value)) return value
  const parts = (key ?? '').split(':')
  if (parts.length >= 3) {
    const tail = parts.slice(2).join(':')
    if (TEAM_SUBTYPES.includes(tail)) return tail
  }
  return ''
}
