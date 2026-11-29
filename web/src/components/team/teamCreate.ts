// 新建团队表单的纯逻辑（POST /v1/teams，字段以 internal/httpapi/team_handler.go 的
// teamCreateReq 与 internal/team/service.go 的 CreateInput 为准）：整理请求体、校验必填、
// 给两个下拉准备选项。组件只管渲染，判定都在这里，便于单测。
//
// 口径：
//   - 项目 / 团队名 / leader 座位必填；成员里不重复 leader（服务端也会拒），并去掉空值；
//   - 高级项（relay_mode 与三个阈值）留空就不发，由服务端取默认值（leader 模式与各自的默认
//     阈值，见 internal/jobstore 的 DefaultTeam*）；填了就必须是非负整数，服务端对负数直接
//     拒（validateTeamKnobs）；
//   - relay_mode 只有 leader / direct 两个合法值（一期两者路由行为一致），空串 = 不发。
import type { SeatView, TeamCreate } from '../../api/types'
import type { SearchOption } from '../../ui/searchSelect'

export type RelayMode = 'leader' | 'direct'

export interface TeamCreateForm {
  project: string
  name: string
  brief: string
  leader: string
  members: string[]
  // '' = 不填（服务端默认 leader）
  relayMode: '' | RelayMode
  relayRoundLimit: string
  relayDailyLimit: string
  mergeWindowSec: string
}

export const EMPTY_TEAM_CREATE: TeamCreateForm = {
  project: '',
  name: '',
  brief: '',
  leader: '',
  members: [],
  relayMode: '',
  relayRoundLimit: '',
  relayDailyLimit: '',
  mergeWindowSec: '',
}

export interface Built<T> {
  req?: T
  errorKey?: string
}

// parseKnob 读一个可选的数值项：空（含全空白）返回 undefined（不发这个字段），
// 其余必须是 >= 0 的整数；不是就返回 null，由调用方报错。
export function parseKnob(text: string): number | undefined | null {
  const raw = (text ?? '').trim()
  if (!raw) return undefined
  if (!/^\d+$/.test(raw)) return null
  const value = Number(raw)
  return Number.isSafeInteger(value) ? value : null
}

export function buildTeamCreate(form: TeamCreateForm): Built<TeamCreate> {
  const project = (form.project ?? '').trim()
  if (!project) return { errorKey: 'team.create.err.project' }
  const name = (form.name ?? '').trim()
  if (!name) return { errorKey: 'team.create.err.name' }
  const leader = (form.leader ?? '').trim()
  if (!leader) return { errorKey: 'team.create.err.leader' }

  const round = parseKnob(form.relayRoundLimit)
  const daily = parseKnob(form.relayDailyLimit)
  const merge = parseKnob(form.mergeWindowSec)
  if (round === null || daily === null || merge === null) return { errorKey: 'team.create.err.limit' }

  const req: TeamCreate = { project_key: project, name, leader }
  const brief = (form.brief ?? '').trim()
  if (brief) req.brief = brief
  // 成员去掉空值与 leader 自己：leader 也是花名册的一员，不算成员。
  const members: string[] = []
  for (const raw of form.members ?? []) {
    const id = (raw ?? '').trim()
    if (!id || id === leader || members.includes(id)) continue
    members.push(id)
  }
  if (members.length > 0) req.members = members
  if (form.relayMode) req.relay_mode = form.relayMode
  if (round !== undefined) req.relay_round_limit = round
  if (daily !== undefined) req.relay_daily_limit = daily
  if (merge !== undefined) req.merge_window_sec = merge
  return { req }
}

// seatOptions 是座位下拉的选项（leader / 成员 / 加成员三处共用）：值是座位 id，
// 标签是名字，说明写用途；exclude 用来把已经在名单里的座位拿掉。
export function seatOptions(seats: readonly SeatView[], exclude: ReadonlySet<string> = new Set()): SearchOption[] {
  return seats
    .filter((seat) => !!seat.id && !exclude.has(seat.id))
    .map((seat) => {
      const purpose = (seat.purpose ?? '').trim()
      return { value: seat.id, label: seat.name, ...(purpose ? { hint: purpose } : {}) }
    })
}
