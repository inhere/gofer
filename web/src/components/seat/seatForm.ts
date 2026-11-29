// 新建座位表单的纯逻辑（POST /v1/seats，字段以 internal/httpapi/seat_handler.go 的
// seatCreateReq 为准）：只做整理与最少的必填校验，组件负责渲染与开关，便于单测。
//
// 口径：项目与名字必填；用途 / agent / 工作子目录 / 章程空着就不发（服务端存空串，不猜默认值）；
// kind 不发时服务端取 terminal，所以只有一个字段要显式选时才带上。
import type { SeatCreate, SeatKind } from '../../api/types'

export interface SeatForm {
  project: string
  name: string
  purpose: string
  agent: string
  relCwd: string
  charter: string
  kind: SeatKind
}

export const EMPTY_SEAT_FORM: SeatForm = {
  project: '',
  name: '',
  purpose: '',
  agent: '',
  relCwd: '',
  charter: '',
  kind: 'terminal',
}

// Built 是一次提交要发的请求（req）或拦下来的原因（errorKey 是 i18n key，组件再翻译）。
export interface Built<T> {
  req?: T
  errorKey?: string
}

export function buildSeatCreate(form: SeatForm): Built<SeatCreate> {
  const project = (form.project ?? '').trim()
  if (!project) return { errorKey: 'seat.form.err.project' }
  const name = (form.name ?? '').trim()
  if (!name) return { errorKey: 'seat.form.err.name' }
  const req: SeatCreate = { project_key: project, name }
  const purpose = (form.purpose ?? '').trim()
  if (purpose) req.purpose = purpose
  const agent = (form.agent ?? '').trim()
  if (agent) req.agent = agent
  const relCwd = (form.relCwd ?? '').trim()
  if (relCwd) req.rel_cwd = relCwd
  const charter = (form.charter ?? '').trim()
  if (charter) req.charter = charter
  if (form.kind === 'acp') req.kind = 'acp'
  return { req }
}
