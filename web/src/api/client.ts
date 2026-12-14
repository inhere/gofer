// Typed API client。统一注入 Authorization；401 -> clearToken + 触发 unauthorized 回调并 throw。
// 非 2xx 解析 {error, detail} 抛出可读错误；text 端点返回字符串。

import { getToken, triggerUnauthorized } from '../store/auth'
import { t } from '../i18n'
import { localizeErrorDetail } from './errorText'
import { acceptLanguageHeaders } from '../store/locale'
import { setServerTZOffset } from './time'
import { permissionDeniedMessage } from '../utils/permissions'
import { pauseBody, type PauseWatchOptions } from '../utils/planWatch'
import { streamJob } from './sse'
import type {
  RefItem,
  RefsResp,
  AcceptEnrollmentReq,
  AcceptEnrollmentResp,
  AgentProbe,
  AgentsResp,
  ArtifactsResp,
  ConfigAgentDeleteResp,
  ConfigExecView,
  ConfigExecWriteResp,
  ConfigReloadResp,
  ServerRestartState,
  ServerRestartView,
  ConfigValidateReq,
  ConfigValidateResult,
  ConfigView,
  ConfigWriteResp,
  Comment,
  CommentScope,
  CommentsResp,
  CreateScheduleReq,
  Decision,
  DeliveriesResp,
  FileContent,
  ProjectDoc,
  GitStatus,
  GuestFileRef,
  GuestGroupShowResp,
  GuestGroupView,
  GuestGroupsResp,
  GuestInviteResp,
  GuestMessagesResp,
  GuestOpenReq,
  GuestOpenResp,
  GuestReplyResp,
  HealthResp,
  Interaction,
  Job,
  JobDetailResp,
  JobEvent,
  JobDiagnosis,
  JobEventsResp,
  JobInclude,
  JobsResp,
  ListJobsOpts,
  LogStream,
  MailAgentsResp,
  MailConversationsResp,
  MailListResp,
  MailMessage,
  MailPreviewResp,
  MailSendResp,
  MetaResp,
  Plan,
  PlanDetail,
  PlanDriverBudget,
  PlanDriverReport,
  PlanDriverStatus,
  PlansResp,
  PlanStatus,
  ProjectDetail,
  ProjectWriteReq,
  ProjectWriteResp,
  ProjectsResp,
  PtySessionsResp,
  AgentSession,
  AgentSessionInjectMode,
  AgentSessionRelayMode,
  AgentSessionState,
  AgentSessionsResp,
  SessionJobWatch,
  SessionDetailResp,
  SessionDeliverResult,
  SessionResumePlan,
  MessengerAgentsResp,
  SessionNudge,
  SessionNudgeKind,
  SessionMessage,
  SessionMessagesResp,
  RebuildBody,
  RedactedRequest,
  ReposResp,
  RetriesResp,
  RunnersResp,
  WorkerReloadResp,
  WorkerProjectsResp,
  WorkerView,
  WorkDetail,
  WorkItemPatch,
  WorkListResp,
  WorkReportRequestResp,
  WorkRequest,
  WorkSettings,
  WorkSummarizerResp,
  WorkerUpgradeResp,
  WorkerRegistrationResp,
  Schedule,
  ScheduleEventsResp,
  PatchScheduleReq,
  CronPreviewResp,
  SchedulesResp,
  Stats,
  UpdateApply,
  UpdateStatus,
  SubmitJobReq,
  SubmitJobResult,
  TemplatePreview,
  TemplatesResp,
  Todo,
  TodoPatch,
  TodoStatus,
  TodoSpec,
  RejectTodoResult,
  TunnelForwardersResp,
  TunnelForwarder,
  TunnelPreset,
  TunnelPresetsResp,
  TunnelPresetWriteReq,
  Workflow,
  WorkflowEventsResp,
  WorkflowRerunReq,
  WorkflowSaveAsTemplateReq,
  WorkflowSpec,
  WorkflowTemplateSource,
  WorkflowTemplateWriteResult,
  WorkflowTemplatesResp,
  WorktreeStatus,
  MergeWorktreeReq,
  WorkflowsResp,
  WorkflowStatus,
  Wakeup,
  WakeupSpec,
  WakeupsResp,
  XferPutMeta,
  XferStaged,
  FindingIssueResp,
  MCPProbeResp,
  MCPServerView,
  JobDelivery,
  EnrollmentsResp,
  RejectEnrollmentReq,
} from './types'
import type { StreamJobOpts } from './sse'

interface ErrorBody {
  error?: string
  detail?: string
  // error_fields：配置写入（WEB-04③ V1.1）在 400 里带回的字段路径，控制台据此把
  // 校验错误高亮到对应输入框。
  error_fields?: string[]
  // code / params：稳定的错误码与占位符取值。有 code 的错误，控制台优先用前端字典的
  // err.<code> 渲染 detail（api/errorText.ts），没有再用服务端的 detail。
  code?: string
  params?: Record<string, unknown>
}

export class ApiError extends Error {
  status: number
  detail?: string
  code?: string
  // errCode / errParams：错误体里稳定的 `code` 与占位符取值（服务端的键值错误才有）。
  // 注意 code 字段存的是 error 短语（历史用法），不要和 errCode 混用。
  errCode?: string
  errParams?: Record<string, unknown>
  fields?: string[]
  // 错误响应的原始 JSON（409 冲突带 current 等附加字段）。
  body?: unknown

  constructor(status: number, message: string, detail?: string, code?: string, fields?: string[]) {
    super(message)
    this.name = 'ApiError'
    this.status = status
    this.detail = detail
    this.code = code
    this.fields = fields
  }
}

// UnauthorizedError 标记 401（token 不对）：接入页据此补一条「token 从哪来」的说明。
// 401 不走 ApiError —— 响应体没有可展示的内容，文案由前端自己给。
export class UnauthorizedError extends Error {
  status = 401

  constructor() {
    super(t('util.err.unauthorized'))
    this.name = 'UnauthorizedError'
  }
}

function authHeaders(extra?: Record<string, string>): Record<string, string> {
  const headers: Record<string, string> = { ...acceptLanguageHeaders(), ...extra }
  const token = getToken()
  if (token) {
    headers['Authorization'] = `Bearer ${token}`
  }
  return headers
}

async function raiseForStatus(res: Response): Promise<never> {
  let msg = t('util.err.requestFailed', { status: res.status })
  let detail = ''
  let code = ''
  let errCode = ''
  let errParams: Record<string, unknown> | undefined
  let fields: string[] | undefined
  let raw: unknown
  try {
    const body = (await res.json()) as ErrorBody
    raw = body
    detail = body.detail ?? ''
    code = body.error ?? ''
    fields = body.error_fields
    errCode = body.code ?? ''
    errParams = body.params
    // 有稳定错误码且字典里有这句话：按当前界面语言渲染，否则沿用服务端 detail。
    detail = localizeErrorDetail(errCode || undefined, errParams, detail) ?? ''
    if (body.error || detail) {
      msg = [body.error, detail].filter(Boolean).join(' - ')
    }
  } catch {
    // 非 JSON 错误体，沿用默认
  }
  // 权限不足（缺哪项）：改写成指向「设置 → 权限」的文案，detail / code 仍是服务端原文。
  msg = permissionDeniedMessage(res.status, code) ?? msg
  const err = new ApiError(res.status, msg, detail || undefined, code || undefined, fields)
  err.body = raw
  err.errCode = errCode || undefined
  err.errParams = errParams
  throw err
}

// keepaliveDepth > 0 时发出的请求带 fetch keepalive（N3 撤销窗口：页面卸载时把还在倒计时
// 的写操作立即发出，不丢）。fetch 在 send 里同步调用，所以包住一段同步发起的请求即可。
let keepaliveDepth = 0

// withKeepalive 让 fn 里【同步发起】的请求带 keepalive（await 之后再发的不算）。
export function withKeepalive<T>(fn: () => T): T {
  keepaliveDepth++
  try {
    return fn()
  } finally {
    keepaliveDepth--
  }
}

// send 是三种响应形状（JSON / 文本 / 无体）共用的前置：统一注入 Authorization、
// 401 统一走 unauthorized 回调、非 2xx 统一解析 {error, detail} 抛 ApiError。
async function send(path: string, init?: RequestInit): Promise<Response> {
  const res = await fetch(path, {
    ...init,
    ...(keepaliveDepth > 0 ? { keepalive: true } : {}),
    headers: authHeaders(init?.headers as Record<string, string> | undefined),
  })
  if (res.status === 401) {
    triggerUnauthorized()
    throw new UnauthorizedError()
  }
  if (!res.ok) {
    return raiseForStatus(res)
  }
  return res
}

// request 是 api 层的公共传输入口：skills.ts 这类按资源拆分的模块与 client.ts 里的
// 端点函数走同一条路（同一份鉴权、401 与错误解析）。
export async function request<T>(path: string, init?: RequestInit): Promise<T> {
  const res = await send(path, init)
  // 204/空体（DELETE 一类）没有 JSON 可解 —— 请求已成功，结果就是「没有结果」，
  // 不能拿 res.json() 去撞一个空 body。
  const body = await res.text()
  return (body === '' ? undefined : JSON.parse(body)) as T
}

async function requestText(path: string, init?: RequestInit): Promise<string> {
  return (await send(path, init)).text()
}

export function listProjects(): Promise<ProjectsResp> {
  return request<ProjectsResp>('/v1/projects')
}

export function getProject(key: string): Promise<ProjectDetail> {
  return request<ProjectDetail>(`/v1/projects/${encodeURIComponent(key)}`)
}

export function patchJobTitle(id: string, title: string): Promise<Job> {
  return request<Job>(`/v1/jobs/${encodeURIComponent(id)}`, {
    method: 'PATCH',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ title }),
  })
}

export function getConfig(): Promise<ConfigView> {
  return request<ConfigView>('/v1/config')
}

// WEB-04③ V1.1：配置写（agents / server）。全部走服务端的写事务：写入即热重载，
// 失败不落盘。body 是"可编辑字段名 -> 值"的平表（字段名见 ConfigView 的
// agent_policy / server_policy）；agent 的 PUT 是**整体替换**语义 —— 控制台必须把整份
// 可编辑字段集发出去，缺哪个字段服务端就清空哪个（见 buildAgentWrite）。

export function putConfigAgent(key: string, body: Record<string, unknown>): Promise<ConfigWriteResp> {
  return request<ConfigWriteResp>(`/v1/config/agents/${encodeURIComponent(key)}`, {
    method: 'PUT',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
  })
}

export function deleteConfigAgent(key: string): Promise<ConfigAgentDeleteResp> {
  return request<ConfigAgentDeleteResp>(`/v1/config/agents/${encodeURIComponent(key)}`, {
    method: 'DELETE',
  })
}

// 配置入库 P2 T8：roles 的写（整体替换 + env 按键 patch）与「清掉被文件遮蔽的库里副本」。
// 契约见 docs/reference/http-api.md：env 省略 = 不改、null = 删键、字符串 = 新值。
export function putConfigRole(key: string, body: Record<string, unknown>): Promise<ConfigWriteResp> {
  return request<ConfigWriteResp>(`/v1/config/roles/${encodeURIComponent(key)}`, {
    method: 'PUT',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
  })
}

export function deleteConfigRole(key: string): Promise<ConfigWriteResp> {
  return request<ConfigWriteResp>(`/v1/config/roles/${encodeURIComponent(key)}`, { method: 'DELETE' })
}

// deleteConfigEntry 删掉文件遮蔽的那份库里副本（条目路径是通配段，含 / 的路径原样发）。
export function deleteConfigEntry(path: string): Promise<{ status: string; path: string }> {
  return request<{ status: string; path: string }>(`/v1/config/entries/${path}`, { method: 'DELETE' })
}

export function putConfigServer(body: Record<string, unknown>): Promise<ConfigWriteResp> {
  return request<ConfigWriteResp>('/v1/config/server', {
    method: 'PUT',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
  })
}

// 配置入库 P3 T12：高危配置（事件 / 决策 hook、triggers、update、MCP、代理、peer-http
// runner 与条目内的执行类字段）。读是脱敏视图（秘密为 `***`），写要 config.exec.write。
// 值里的 `***` 原样发回 = 保留库里的值，所以控制台只需把编辑框里的文本解析出来。
// 存储模式才有写：文件模式 409、文件声明的条目 400（错误体见 configWriteErrorBody）。
export function getConfigExec(): Promise<ConfigExecView> {
  return request<ConfigExecView>('/v1/config/exec')
}

export function putConfigExec(path: string, value: unknown): Promise<ConfigExecWriteResp> {
  return request<ConfigExecWriteResp>(`/v1/config/exec/${path}`, {
    method: 'PUT',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ value }),
  })
}

export function deleteConfigExec(path: string): Promise<ConfigExecWriteResp> {
  return request<ConfigExecWriteResp>(`/v1/config/exec/${path}`, { method: 'DELETE' })
}

// validateConfig 干跑一次写入：不落盘、不重载，返回影响面与候选 YAML 预览（预览由服务端
// 渲染，控制台不本地拼）。**400 是正常结果**（ok:false + error_fields），所以这里不走
// request()——它会把非 2xx 当异常抛出，控制台就拿不到错误字段了。
export async function validateConfig(req: ConfigValidateReq): Promise<ConfigValidateResult> {
  const res = await fetch('/v1/config/validate', {
    method: 'POST',
    headers: authHeaders({ 'Content-Type': 'application/json' }),
    body: JSON.stringify(req),
  })
  if (res.status === 401) {
    triggerUnauthorized()
    throw new UnauthorizedError()
  }
  if (res.status >= 500) {
    return raiseForStatus(res)
  }
  return (await res.json()) as ConfigValidateResult
}

// reloadConfig 让 server 重新读取配置文件（Windows 无 SIGHUP，这是唯一的手动入口）：
// 在主机编辑器里手工改过 config.yaml 之后用它生效。
export function reloadConfig(): Promise<ConfigReloadResp> {
	return request<ConfigReloadResp>('/v1/config/reload', { method: 'POST' })
}

// gofer-4uk5：重启受管的 server（与一键更新同一套“等机器空闲 → 换二进制”的交接，
// 只是不下载任何东西）。进度用 getServerRestart 轮询；「取消等待」用 cancelServerRestart，
// 只能拦下还在等空闲的那种。
export function getServerRestart(): Promise<ServerRestartView> {
  return request<ServerRestartView>('/v1/server/restart')
}

export function restartServer(waitIdleSec: number): Promise<ServerRestartState> {
  return request<ServerRestartState>('/v1/server/restart', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ wait_idle_sec: waitIdleSec }),
  })
}

export function cancelServerRestart(): Promise<ServerRestartState> {
  return request<ServerRestartState>('/v1/server/restart', { method: 'DELETE' })
}

export function createProject(req: ProjectWriteReq): Promise<ProjectWriteResp> {
  return request<ProjectWriteResp>('/v1/projects', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(req),
  })
}

export function updateProject(
  key: string,
  req: ProjectWriteReq,
): Promise<ProjectWriteResp> {
  return request<ProjectWriteResp>(`/v1/projects/${encodeURIComponent(key)}`, {
    method: 'PUT',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(req),
  })
}

export function deleteProject(key: string): Promise<{ status: string }> {
  return request<{ status: string }>(`/v1/projects/${encodeURIComponent(key)}`, {
    method: 'DELETE',
  })
}

// 项目当前 git 状态（E20，design §6.3）：GET /v1/projects/{key}/git。
// 非 git 仓 / 非本地可达 → is_git_repo:false（非错误）；详情页据此优雅降级。
export function getProjectGit(key: string): Promise<GitStatus> {
  return request<GitStatus>(`/v1/projects/${encodeURIComponent(key)}/git`)
}

// 子 git 仓发现（E32，design §6.4）：GET /v1/projects/{key}/repos。
// 含根仓（rel_path "."）；按深度/排除/上限扫描，返回 {repos:[...]}。
export function listRepos(key: string): Promise<ReposResp> {
  return request<ReposResp>(`/v1/projects/${encodeURIComponent(key)}/repos`)
}

// 关键文件读取（E32，design §6.4）：GET /v1/projects/{key}/file?path=<rel>。
// 仅白名单 basename 可读；非白名单→403、穿越/缺失→404、二进制→415、缺 path→400
// （均经 request 转可读错误抛出，调用方按需区分）。
export function getProjectFile(key: string, path: string): Promise<FileContent> {
  const qs = `?path=${encodeURIComponent(path)}`
  return request<FileContent>(
    `/v1/projects/${encodeURIComponent(key)}/file${qs}`,
  )
}

export function getProjectDoc(key: string, path: string, base?: string): Promise<ProjectDoc> {
  const params = new URLSearchParams({ path })
  if (base && base !== '.') params.set('base', base)
  return request<ProjectDoc>(
    `/v1/projects/${encodeURIComponent(key)}/doc?${params.toString()}`,
  )
}

export function listTemplates(projectKey: string): Promise<TemplatesResp> {
  return request<TemplatesResp>(
    `/v1/projects/${encodeURIComponent(projectKey)}/templates`,
  )
}

// 模板详情 + 服务端渲染预览：vars 以重复的 ?var=k=v 传出（预览是 GET 且不落库）。
export function getTemplate(
  projectKey: string,
  name: string,
  vars: Record<string, string> = {},
): Promise<TemplatePreview> {
  const params = new URLSearchParams()
  for (const [k, v] of Object.entries(vars)) {
    params.append('var', `${k}=${v}`)
  }
  const qs = params.toString()
  return request<TemplatePreview>(
    `/v1/projects/${encodeURIComponent(projectKey)}/templates/${encodeURIComponent(name)}${qs ? `?${qs}` : ''}`,
  )
}

export function listAgents(): Promise<AgentsResp> {
  return request<AgentsResp>('/v1/agents')
}

// 探针（SUP-01 P3）：提交一个 --sync 探针 job 验活 agent，返回承载它的 job 与结果。
// project 缺省由服务端取第一个允许该 agent 的项目；timeoutSec 0 = 服务端默认 120s。
export function probeAgent(
  key: string,
  project?: string,
  timeoutSec?: number,
): Promise<AgentProbe> {
  const body: Record<string, unknown> = {}
  if (project) {
    body.project = project
  }
  if (timeoutSec && timeoutSec > 0) {
    body.timeout_sec = timeoutSec
  }
  return request<AgentProbe>(`/v1/agents/${encodeURIComponent(key)}/probe`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
  })
}

// 检查更新：读 server 最近一次的检查结果 / 立即检查一次。
export function getUpdateStatus(): Promise<UpdateStatus> {
  return request<UpdateStatus>('/v1/update')
}

export function checkUpdate(): Promise<UpdateStatus> {
  return request<UpdateStatus>('/v1/update/check', { method: 'POST' })
}

// 一键更新（gofer-29gi）：受管 server 下载新版本并替换自己，重启后再升级选中的 worker。
// waitIdleSec（gofer-dzv3）是等机器空闲的最长时间：期间新 job 先停住，空闲了才重启。
export function applyUpdate(workers: string[], waitIdleSec = 7200): Promise<UpdateApply> {
  return request<UpdateApply>('/v1/update/apply', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ workers, wait_idle_sec: waitIdleSec }),
  })
}

// 取消一次还在等机器空闲的更新（gofer-dzv3）：停住的 job 立即放行，apply 记为 cancelled。
// 已经进入重启阶段时服务端回 409。
export function cancelUpdateWait(): Promise<UpdateApply | undefined> {
  return request<UpdateApply | undefined>('/v1/update/apply', { method: 'DELETE' })
}

export async function getStats(): Promise<Stats> {
  const stats = await request<Stats>('/v1/stats')
  // 服务端时区（bd h-aii-tnua）：/v1/stats 是页面上唯一稳定拉到的位置，时间渲染统一
  // 用它（见 api/time.ts）。
  setServerTZOffset(stats.server_tz_offset_sec)
  return stats
}

// /health 是免鉴权的存活探针，接入页（还没登录）也能拉：gofer-x5k4 用它取
// server.web_base_url，与当前 origin 比对后提示「通知里的地址 ≠ 你现在用的地址」。
export function getHealth(): Promise<HealthResp> {
  return request<HealthResp>('/health')
}

// 运行器舰队状态（worker / peer-http / local）。Runners 视图轮询读取。
// 传话人能看到的会话（GET /v1/runners/{name}/messenger/agents）：服务端缓存 30 秒，
// refresh=true 强制重新问一次（会让传话人跑一轮模型）。
export function listMessengerAgents(runner: string, refresh = false): Promise<MessengerAgentsResp> {
  return request<MessengerAgentsResp>(
    `/v1/runners/${encodeURIComponent(runner)}/messenger/agents${refresh ? '?refresh=1' : ''}`,
  )
}

export function listRunners(): Promise<RunnersResp> {
  return request<RunnersResp>('/v1/runners')
}

// 单个 worker 的明细（GET /v1/workers/{id}）：连接状态 + 心跳上报的目录（dirs.workspace 是
// 它的默认工作空间）。项目页的「按执行机」视图用它取每台执行机的默认工作空间。
export function getWorkerView(workerID: string): Promise<WorkerView> {
  return request<WorkerView>(`/v1/workers/${encodeURIComponent(workerID)}`)
}

// worker 自己在 worker.yaml 里声明的项目（GET /v1/workers/{id}/projects）：server 配置里没有
// 的项目只在这里能看到，项目页把它们标成「worker 自有」。
export function getWorkerProjects(workerID: string): Promise<WorkerProjectsResp> {
  return request<WorkerProjectsResp>(`/v1/workers/${encodeURIComponent(workerID)}/projects`)
}

export function reloadWorker(workerID: string, reason = 'web console', timeoutSec = 15): Promise<WorkerReloadResp> {
  return request<WorkerReloadResp>(`/v1/workers/${encodeURIComponent(workerID)}/reload`, {
    method: 'POST',
    body: JSON.stringify({ reason, timeout_sec: timeoutSec }),
  })
}

// 远程升级 worker：source=auto 由 server 按平台选二进制（同平台用 server 自身可执行文件，
// 其它平台从下载源 server.update 取该平台的发布包）；worker 校验通过后返回 202，最终结果看
// runners 行的 upgrade。
export function upgradeWorker(workerID: string, force = false): Promise<WorkerUpgradeResp> {
  return request<WorkerUpgradeResp>(`/v1/workers/${encodeURIComponent(workerID)}/upgrade`, {
    method: 'POST',
    body: JSON.stringify({ source: 'auto', force }),
  })
}

export function registerWorker(workerID: string, labels: string[], projects: string[]): Promise<WorkerRegistrationResp> {
  return request<WorkerRegistrationResp>('/v1/workers', {
    method: 'POST',
    body: JSON.stringify({ worker_id: workerID, labels, projects }),
  })
}

export function removeWorker(workerID: string): Promise<void> {
  return request<void>(`/v1/workers/${encodeURIComponent(workerID)}`, { method: 'DELETE' })
}

// worker 自助注册（worker.manage）：`gofer worker join` 发起的申请，人在 web 上限时决定。
// 列表不含配对码——配对码只在 worker 终端上显示，接受时由人照着输入（防冒名的一步）。
export function listEnrollments(): Promise<EnrollmentsResp> {
  return request<EnrollmentsResp>('/v1/worker-enrollments')
}

// 接受：配对码不符 400；申请已被处理 / 已过期，或 worker id 已存在 409（409 时申请回到 pending）。
export function acceptEnrollment(id: string, req: AcceptEnrollmentReq): Promise<AcceptEnrollmentResp> {
  return request<AcceptEnrollmentResp>(`/v1/worker-enrollments/${encodeURIComponent(id)}/accept`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(req),
  })
}

// 拒绝：理由可选（≤200 字）；block_source_min > 0 时该来源在这么多分钟内再申请会 429。
export function rejectEnrollment(id: string, req: RejectEnrollmentReq): Promise<void> {
  return request<void>(`/v1/worker-enrollments/${encodeURIComponent(id)}/reject`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(req),
  })
}

// TUN-03 隧道转发进程与预设（/settings/tunnels 用）。
//
// forwarders 是**展示状态**：`gofer tun forward` 在自己那台机器上监听并定期向 hub 报到，
// 登记本身不授予任何转发能力（真正的连接仍走 /v1/tunnels/connect 的鉴权 + worker 策略）；
// 90s 没有心跳的登记会被 hub 丢掉，所以"进程被杀"也会自然消失。
export function listTunnelForwarders(): Promise<TunnelForwardersResp> {
  return request<TunnelForwardersResp>('/v1/tunnels/forwarders')
}

// 请求外部转发进程退出：hub 只能标记，进程下一次心跳（≤30 秒）收到 410 后自行退出。
// 202 带被标记的条目；409 = 进程版本过旧不支持（或是 server 托管的转发）。
export function stopTunnelForwarder(id: string): Promise<{ forwarder: TunnelForwarder }> {
  return request<{ forwarder: TunnelForwarder }>(`/v1/tunnels/forwarders/${encodeURIComponent(id)}/stop`, { method: 'POST' })
}

export function startHostedTunnel(name: string): Promise<{ forwarder: TunnelForwarder; warning?: string }> {
  return request<{ forwarder: TunnelForwarder; warning?: string }>(`/v1/tunnels/hosted/${encodeURIComponent(name)}`, { method: 'POST' })
}

export function stopHostedTunnel(name: string): Promise<{ stopped: boolean }> {
  return request<{ stopped: boolean }>(`/v1/tunnels/hosted/${encodeURIComponent(name)}`, { method: 'DELETE' })
}

export function listLocalTunnelPresets(): Promise<TunnelPresetsResp> {
  return request<TunnelPresetsResp>('/v1/tunnels/local-presets')
}

export function importLocalTunnelPreset(name: string): Promise<{ preset: TunnelPreset; imported: boolean }> {
  return request<{ preset: TunnelPreset; imported: boolean }>(`/v1/tunnels/local-presets/${encodeURIComponent(name)}`, { method: 'POST' })
}

// 预设存在 server 上（tunnel_presets 表），换一台机器也读同一份。
export function listTunnelPresets(): Promise<TunnelPresetsResp> {
  return request<TunnelPresetsResp>('/v1/tunnels/presets')
}

// putTunnelPreset 写一个预设，名字在路径上（PUT 语义：同名需带 force 才覆盖，否则 409）。
// 规则校验在服务端：逗号/空格写法都接受，非法时 400 且 detail 带 `spec #N "原文": …`。
export function putTunnelPreset(
  name: string,
  req: TunnelPresetWriteReq,
): Promise<{ preset: TunnelPreset }> {
  return request<{ preset: TunnelPreset }>(`/v1/tunnels/presets/${encodeURIComponent(name)}`, {
    method: 'PUT',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(req),
  })
}

export function deleteTunnelPreset(name: string): Promise<{ deleted: boolean }> {
  return request<{ deleted: boolean }>(`/v1/tunnels/presets/${encodeURIComponent(name)}`, {
    method: 'DELETE',
  })
}

// 提交表单选项聚合（G4，design §6.4）：projects/agents/runners/workers 一次取齐。
export function getMeta(): Promise<MetaResp> {
  return request<MetaResp>('/v1/meta')
}

// 提交 job（POST /v1/jobs）。复用 request 的 token/401/错误体处理，但因需读
// 响应状态码判定 202（X-Gofer-Async：同步等待超服务端上限退回异步），这里独立
// 走 fetch 以拿到 Response.status。200=终态/queued，202=仍在后台。
export async function submitJob(req: SubmitJobReq): Promise<SubmitJobResult> {
  const res = await fetch('/v1/jobs', {
    method: 'POST',
    headers: authHeaders({ 'Content-Type': 'application/json' }),
    body: JSON.stringify(req),
  })
  if (res.status === 401) {
    triggerUnauthorized()
    throw new UnauthorizedError()
  }
  if (!res.ok) {
    return raiseForStatus(res)
  }
  const job = (await res.json()) as Job
  return { job, async: res.status === 202 }
}

// 暂存一个待上传文件（XFER-01 X2，POST /v1/xfer multipart）：part `meta`(JSON) 必须在
// part `file`(原始字节) 之前 —— server 边读 part 边校验，顺序反了直接 400。因此这里
// 按序 append 到 FormData，并**不**设 Content-Type（交给浏览器带上 boundary）。
// meta.stage_only=true 时 server 只暂存、不派发，文件由 job 的执行机起跑前取走
// （`gofer tool cp` 是立即派发，不用 stage_only）。
export function stageXfer(
  meta: XferPutMeta,
  file: Blob,
  filename: string,
): Promise<XferStaged> {
  const form = new FormData()
  form.append('meta', JSON.stringify(meta))
  form.append('file', file, filename)
  return request<XferStaged>('/v1/xfer', { method: 'POST', body: form })
}

export function listJobs(opts?: ListJobsOpts): Promise<JobsResp> {
  const params = new URLSearchParams()
  if (opts?.status) {
    params.set('status', opts.status)
  }
  if (opts?.hold) {
    params.set('hold', opts.hold)
  }
  if (opts?.project) {
    params.set('project', opts.project)
  }
  if (opts?.tag) {
    params.set('tag', opts.tag)
  }
  if (opts?.agent) {
    params.set('agent', opts.agent)
  }
  if (opts?.runner) {
    params.set('runner', opts.runner)
  }
  if (opts?.since != null) {
    params.set('since', String(opts.since))
  }
  if (opts?.caller) {
    params.set('caller', opts.caller)
  }
  if (opts?.plan) {
    params.set('plan', opts.plan)
  }
  if (opts?.session) {
    params.set('session', opts.session)
  }
  if (opts?.source_job) {
    params.set('source_job', opts.source_job)
  }
  if (opts?.workflow_id) {
    params.set('workflow_id', opts.workflow_id)
  }
  if (opts?.limit != null) {
    params.set('limit', String(opts.limit))
  }
  if (opts?.offset != null) {
    params.set('offset', String(opts.offset))
  }
  if (opts?.all) {
    params.set('all', '1')
  }
  const qs = params.toString()
  return request<JobsResp>(`/v1/jobs${qs ? `?${qs}` : ''}`)
}

// rebuild 预填「显示」源（P5）：拉脱敏 JobRequest（env 值恒占位）。返回 { request, redacted }。
export async function getJobRequest(
  id: string,
): Promise<{ request: RedactedRequest; redacted: boolean }> {
  const res = await fetch(`/v1/jobs/${encodeURIComponent(id)}/request`, {
    headers: authHeaders(),
  })
  if (res.status === 401) {
    triggerUnauthorized()
    throw new UnauthorizedError()
  }
  if (!res.ok) {
    return raiseForStatus(res)
  }
  const request = (await res.json()) as RedactedRequest
  return { request, redacted: res.headers.get('X-Gofer-Redacted') === '1' }
}

// rebuild 提交（P5）：只发改动过的字段 + env_set/env_unset。返回新 job（source_job_id 指回源）。
export function rebuildJob(id: string, body: RebuildBody): Promise<Job> {
  return request<Job>(`/v1/jobs/${encodeURIComponent(id)}/rebuild`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
  })
}

// 反向链接：谁引用了 kind（issue|job|plan|todo|wf）+ id 这个对象。
export async function listRefs(kind: string, id: string): Promise<RefItem[]> {
  const qs = new URLSearchParams({ kind, id })
  const r = await request<RefsResp>(`/v1/refs?${qs.toString()}`)
  return r?.refs ?? []
}

export function getJob(id: string): Promise<Job> {
  return request<Job>(`/v1/jobs/${encodeURIComponent(id)}`)
}

// Q1：一次请求取回详情页要的全部附属数据（见 JobDetailResp）。
export function getJobDetail(
  id: string,
  include: JobInclude[],
  opts?: { before?: number },
): Promise<JobDetailResp> {
  const params: string[] = []
  if (include.length > 0) params.push(`include=${include.join(',')}`)
  if (opts?.before) params.push(`before=${opts.before}`)
  const qs = params.length > 0 ? `?${params.join('&')}` : ''
  return request<JobDetailResp>(`/v1/jobs/${encodeURIComponent(id)}${qs}`)
}

export function requestAttachTicket(
  id: string,
  mode: 'write' | 'read',
): Promise<{ ticket: string; expires_in: number }> {
  const qs = `?mode=${encodeURIComponent(mode)}`
  return request<{ ticket: string; expires_in: number }>(
    `/v1/jobs/${encodeURIComponent(id)}/attach-ticket${qs}`,
    { method: 'POST' },
  )
}

export function listPtySessions(id: string): Promise<PtySessionsResp> {
  return request<PtySessionsResp>(
    `/v1/jobs/${encodeURIComponent(id)}/pty/sessions`,
  )
}

// JOB-09 唤醒：登记在 job 上的事件订阅/定时器，条件到达时自动续投该 job。
export function listWakeups(id: string): Promise<WakeupsResp> {
  return request<WakeupsResp>(`/v1/jobs/${encodeURIComponent(id)}/wakeups`)
}

// AUTO-03 可靠重试：这个 job 作为源产生的重试链（只读快照，后端按 attempt 升序）。
export function listRetries(id: string): Promise<RetriesResp> {
  return request<RetriesResp>(`/v1/jobs/${encodeURIComponent(id)}/retries`)
}

export function createWakeup(id: string, spec: WakeupSpec): Promise<Wakeup> {
  return request<Wakeup>(`/v1/jobs/${encodeURIComponent(id)}/wakeups`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(spec),
  })
}

// 开关唤醒（PATCH）。重新启用定时器是"从现在起算"，不补发关闭期间的触发。
export function setWakeupEnabled(wid: string, enabled: boolean): Promise<Wakeup> {
  return request<Wakeup>(`/v1/wakeups/${encodeURIComponent(wid)}`, {
    method: 'PATCH',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ enabled }),
  })
}

export function deleteWakeup(wid: string): Promise<{ status: string }> {
  return request<{ status: string }>(`/v1/wakeups/${encodeURIComponent(wid)}`, {
    method: 'DELETE',
  })
}

export function listRecentPtySessions(limit?: number): Promise<PtySessionsResp> {
  const qs = limit != null ? `?limit=${encodeURIComponent(String(limit))}` : ''
  return request<PtySessionsResp>(`/v1/pty/sessions${qs}`)
}

// 会话中继（SESS-01）：agent 会话列表（GET /v1/sessions）。默认不含 ended，
// all=true 含；后端已按 waiting_reply / needs_attention 优先、再按 last_seen_at 倒序。
export function listAgentSessions(opts?: {
  project?: string
  state?: AgentSessionState
  agent?: string
  all?: boolean
  limit?: number
  // 查找（有 q 和 / 或 path 时服务端按相关度排序，结果带 hits）
  q?: string
  path?: string
}): Promise<AgentSessionsResp> {
  const params = new URLSearchParams()
  if (opts?.q) params.set('q', opts.q)
  if (opts?.path) params.set('path', opts.path)
  if (opts?.project) params.set('project', opts.project)
  if (opts?.state) params.set('state', opts.state)
  if (opts?.agent) params.set('agent', opts.agent)
  if (opts?.all) params.set('all', '1')
  if (opts?.limit) params.set('limit', String(opts.limit))
  const qs = params.toString()
  return request<AgentSessionsResp>(`/v1/sessions${qs ? `?${qs}` : ''}`)
}

// 会话详情 + 最近 turns（GET /v1/sessions/{sid}?limit=N&before=cursor，最新在前）。
export function getAgentSession(sid: string, opts: { limit?: number; before?: string } = {}): Promise<SessionDetailResp> {
  const params = new URLSearchParams()
  params.set('limit', String(opts.limit ?? 10))
  if (opts.before) params.set('before', opts.before)
  return request<SessionDetailResp>(
    `/v1/sessions/${encodeURIComponent(sid)}?${params.toString()}`,
  )
}

// 原文历史经同一 Authorization header 读取，页面用 Blob 在新标签打开。
export function getSessionMessageLog(sid: string): Promise<string> {
  return requestText(`/v1/sessions/${encodeURIComponent(sid)}/messages`)
}

export function sendSessionMessage(sid: string, message: string): Promise<SessionMessage> {
  return request<SessionMessage>(`/v1/sessions/${encodeURIComponent(sid)}/messages`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ message }),
  })
}

export function listSessionMessages(sid: string, opts: { limit?: number; before?: string } = {}): Promise<SessionMessagesResp> {
  const params = new URLSearchParams({ limit: String(opts.limit ?? 10) })
  if (opts.before) params.set('before', opts.before)
  return request<SessionMessagesResp>(`/v1/sessions/${encodeURIComponent(sid)}/outbox?${params.toString()}`)
}

// ---- 会话催办（N2 §E，SESS-12）----
export function listSessionNudges(sid: string, all = false): Promise<{ nudges: SessionNudge[] }> {
  return request<{ nudges: SessionNudge[] }>(
    `/v1/sessions/${encodeURIComponent(sid)}/nudges${all ? '?all=1' : ''}`,
  )
}

export function createSessionNudge(
  sid: string,
  body: { kind: SessionNudgeKind; interval_sec: number; text: string; until_at?: number },
): Promise<SessionNudge> {
  return request<SessionNudge>(`/v1/sessions/${encodeURIComponent(sid)}/nudges`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
  })
}

// state: 'paused' 暂停 / 'active' 恢复（清零失败计数、计时重新开始）。
export function setSessionNudgeState(id: string, state: 'paused' | 'active'): Promise<SessionNudge> {
  return request<SessionNudge>(`/v1/nudges/${encodeURIComponent(id)}`, {
    method: 'PATCH',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ state }),
  })
}

export function deleteSessionNudge(id: string): Promise<{ id: string; deleted: boolean }> {
  return request<{ id: string; deleted: boolean }>(`/v1/nudges/${encodeURIComponent(id)}`, { method: 'DELETE' })
}

export function listSessionJobWatches(sid: string): Promise<{ watches: SessionJobWatch[] }> {
  return request<{ watches: SessionJobWatch[] }>(
    `/v1/sessions/${encodeURIComponent(sid)}/watches`,
  )
}

// setSessionRelay 设置会话中继开关（R1 三态 auto|on|off；POST /v1/sessions/{sid}/relay，body {mode}）。
// setSessionMailPaused pauses (paused=true) or resumes delivery of letters to a session:
// POST /v1/sessions/{sid}/mail/pause|resume, answering the updated session.
export function setSessionMailPaused(sid: string, paused: boolean): Promise<AgentSession> {
  return request<AgentSession>(`/v1/sessions/${encodeURIComponent(sid)}/mail/${paused ? 'pause' : 'resume'}`, {
    method: 'POST',
  })
}

export function setSessionRelay(sid: string, mode: AgentSessionRelayMode): Promise<AgentSession> {
  return request<AgentSession>(`/v1/sessions/${encodeURIComponent(sid)}/relay`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ mode }),
  })
}

// setSessionInjectMode 设置往终端投递的模式（POST /v1/sessions/{sid}/inject-mode，body {mode}）：
// auto 只在确认输入框为空时打字，hold 从不打字（消息留待下一次 hook），force 不检查直接粘贴。
export function setSessionInjectMode(sid: string, mode: AgentSessionInjectMode): Promise<AgentSession> {
  return request<AgentSession>(`/v1/sessions/${encodeURIComponent(sid)}/inject-mode`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ mode }),
  })
}

// sendHeldSessionMessages 是「现在送」（POST /v1/sessions/{sid}/held/send）：把这个会话
// 里等待投递的消息立即粘贴进终端，跳过输入区检查与投递模式。
export function sendHeldSessionMessages(sid: string): Promise<unknown> {
  return request<unknown>(`/v1/sessions/${encodeURIComponent(sid)}/held/send`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: '{}',
  })
}

// 修改会话主题与范围（PATCH /v1/sessions/{sid}）：只带要改的字段，省略 = 保持，scope: [] = 清空。
// 别人的会话需要 session.manage.others（403），已结束 409，未知 404，不合法 400。
export function patchSessionTopic(sid: string, patch: { topic?: string; scope?: string[] }): Promise<AgentSession> {
  return request<AgentSession>(`/v1/sessions/${encodeURIComponent(sid)}`, {
    method: 'PATCH',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(patch),
  })
}

// 转移会话归属（POST /v1/sessions/{sid}/owner，gofer-eh53）：只允许带 can_admin 的调用方。
// 切 token 后 hook 以另一个 caller 身份上报、被会话 owner 校验拒掉（状态停更）时，
// 管理员把会话转给 hook 现在用的那个 caller，心跳就又能落下了。未知 caller 400，未知会话 404。
export function setSessionOwner(sid: string, callerId: string): Promise<AgentSession> {
  return request<AgentSession>(`/v1/sessions/${encodeURIComponent(sid)}/owner`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ caller_id: callerId }),
  })
}

// 回复会话当前 OPEN turn（POST /v1/sessions/{sid}/say，body {answer}）：
// 返回作答后的 Decision；无 OPEN turn 时 409（request 抛 Error）。
export function saySession(sid: string, answer: string, expect = ''): Promise<Decision> {
  return request<Decision>(`/v1/sessions/${encodeURIComponent(sid)}/say`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(expect ? { answer, expect } : { answer }),
  })
}

// 回答终端工具授权请求：allow | always:<i> | deny | deny:<原因>。只有会话本人可答。
// expect：卡片的状态指纹，带了就随回答一起发（状态已变时服务端 409 stale_card）。
export function answerSessionPermission(sid: string, decisionID: string, answer: string, expect = ''): Promise<Decision> {
  return request<Decision>(
    `/v1/sessions/${encodeURIComponent(sid)}/permissions/${encodeURIComponent(decisionID)}/answer`,
    {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(expect ? { answer, expect } : { answer }),
    },
  )
}

export function ackSessionTurn(sid: string, decisionID: string, expect = ''): Promise<Decision> {
  return request<Decision>(`/v1/sessions/${encodeURIComponent(sid)}/turns/${encodeURIComponent(decisionID)}/ack`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(expect ? { expect } : {}),
  })
}

export function unackSessionTurn(sid: string, decisionID: string): Promise<Decision> {
  return request<Decision>(`/v1/sessions/${encodeURIComponent(sid)}/turns/${encodeURIComponent(decisionID)}/ack`, {
    method: 'DELETE',
  })
}

// 送话到会话（POST /v1/sessions/{sid}/deliver，body {text, allow_takeover}，设计 §9.1 选路）：
// 有 OPEN turn 就当作答（path=turn），否则把文本敲进会话的 tmux pane（path=tmux，
// job_id 为注入 job）；allowTakeover=true 且会话没有可用 pane 时，服务端改用 `--resume`
// 起新进程接管并把文本作为它的首条输入（path=takeover，§9.1 B —— 会把会话从原终端移走，
// 所以由调用方二次确认后显式打开）。会话够不着时 409，body.error 带原因码
// （no_runner / no_tmux / ended / handed_off:<job> / no_resume_template /
// interactive_not_allowed / cwd_outside_project），派发失败 502，文本超 8KB 400。
export function deliverSession(
  sid: string,
  text: string,
  allowTakeover = false,
): Promise<SessionDeliverResult> {
  return request<SessionDeliverResult>(`/v1/sessions/${encodeURIComponent(sid)}/deliver`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(allowTakeover ? { text, allow_takeover: true } : { text }),
  })
}

// 唤醒会话的干跑（GET /v1/sessions/{sid}/takeover-plan）：can=false 时 reason 是原因码、
// message 是中文说明；已结束（ended）的会话同样可以唤醒。
export function getSessionTakeoverPlan(sid: string): Promise<SessionResumePlan> {
  return request<SessionResumePlan>(`/v1/sessions/${encodeURIComponent(sid)}/takeover-plan`)
}

// 唤醒会话（POST /v1/sessions/{sid}/resume）：用 `--resume` 起一个交互 pty 新进程接管
// （已结束的会话也行），initial_input 可选。返回的 job_id 是要 attach 的 job
// （/jobs/<id>?attach=1）。失败时 409 + body.error「resume failed: <原因码>」+ 中文 detail。
export function resumeSession(sid: string, initialInput = ''): Promise<SessionDeliverResult> {
  return request<SessionDeliverResult>(`/v1/sessions/${encodeURIComponent(sid)}/resume`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(initialInput ? { initial_input: initialInput } : {}),
  })
}

// 解除接管（POST /v1/sessions/{sid}/release-takeover，设计 §9.1 B）：服务端先 cancel
// 接管 job，再把会话置回 idle、清空 handed_off_*，原终端恢复中继。未接管时 409，
// 接管 job 停不下来时 502。
export function releaseSessionTakeover(sid: string): Promise<AgentSession> {
  return request<AgentSession>(`/v1/sessions/${encodeURIComponent(sid)}/release-takeover`, {
    method: 'POST',
  })
}

// 移除会话登记（DELETE /v1/sessions/{sid}）。
export function deleteAgentSession(sid: string): Promise<{ deleted: boolean }> {
  return request<{ deleted: boolean }>(`/v1/sessions/${encodeURIComponent(sid)}`, {
    method: 'DELETE',
  })
}

// 日志尾部字节：默认 256KB（详情页整屏日志）；验收面板取汇报/verify 输出时按需收窄
// （REV-01 用 64KB，够装一份 agent 汇报）。
export function logsTail(id: string, stream: LogStream, bytes = 262144): Promise<string> {
  return requestText(
    `/v1/jobs/${encodeURIComponent(id)}/logs/${stream}?bytes=${encodeURIComponent(String(bytes))}`,
  )
}

export interface JobLogPage {
  text: string
  total: number
  offset: number
  lines: number
}

export async function fetchJobLog(
  id: string,
  stream: LogStream,
  opts?: { lines?: number; offset?: number; full?: boolean },
): Promise<JobLogPage> {
  const params = new URLSearchParams()
  if (opts?.full) {
    params.set('full', '1')
  } else {
    if (opts?.lines != null) {
      params.set('lines', String(opts.lines))
    }
    if (opts?.offset != null) {
      params.set('offset', String(opts.offset))
    }
  }
  const qs = params.toString()
  const res = await fetch(
    `/v1/jobs/${encodeURIComponent(id)}/logs/${stream}${qs ? `?${qs}` : ''}`,
    { headers: authHeaders() },
  )
  if (res.status === 401) {
    triggerUnauthorized()
    throw new UnauthorizedError()
  }
  if (!res.ok) {
    return raiseForStatus(res)
  }
  const text = await res.text()
  return {
    text,
    total: Number(res.headers.get('X-Log-Total-Lines') ?? '0') || 0,
    offset: Number(res.headers.get('X-Log-Offset') ?? '0') || 0,
    lines: Number(res.headers.get('X-Log-Lines') ?? '0') || logicalLineCount(text),
  }
}

function logicalLineCount(text: string): number {
  if (!text) {
    return 0
  }
  const t = text.endsWith('\n') ? text.slice(0, -1) : text
  return t.length === 0 ? 0 : t.split('\n').length
}

// 产物清单（E1，P2）：GET /v1/jobs/{id}/artifacts。
export function listArtifacts(id: string): Promise<ArtifactsResp> {
  return request<ArtifactsResp>(
    `/v1/jobs/${encodeURIComponent(id)}/artifacts`,
  )
}

// 编码产物相对路径用于 URL：逐段 encodeURIComponent 后用 '/' 连回，保留子目录结构。
function encodeArtifactPath(name: string): string {
  return name.split('/').map(encodeURIComponent).join('/')
}

// saveBlob 触发浏览器另存一个 blob：临时 URL 用完即 revoke（产物/录制/技能导出共用）。
function saveBlob(blob: Blob, filename: string): void {
  const objURL = URL.createObjectURL(blob)
  const a = document.createElement('a')
  a.href = objURL
  a.download = filename
  document.body.appendChild(a)
  a.click()
  a.remove()
  URL.revokeObjectURL(objURL)
}

// downloadFile 下载任意带鉴权的二进制端点（产物 / 终端录制 / 技能导出）。下载必须带
// Authorization，故走 fetch+blob 而不是给 <a href> 一个裸 URL；文件名优先用后端
// Content-Disposition，缺失时回退 fallback。
export async function downloadFile(url: string, fallbackName: string): Promise<void> {
  const res = await send(url)
  saveBlob(await res.blob(), contentDispositionFilename(res) ?? fallbackName)
}

// 下载单个产物（E1，P2）。
export function downloadArtifact(id: string, name: string): Promise<void> {
  return downloadFile(
    `/v1/jobs/${encodeURIComponent(id)}/artifacts/${encodeArtifactPath(name)}`,
    name.split('/').pop() ?? name,
  )
}

export function downloadPtyRecording(id: string): Promise<void> {
  return downloadFile(`/v1/jobs/${encodeURIComponent(id)}/pty/recording`, `${id}.cast`)
}

function contentDispositionFilename(res: Response): string | null {
  const header = res.headers.get('Content-Disposition')
  if (!header) {
    return null
  }
  const utf8 = header.match(/filename\*=UTF-8''([^;]+)/i)
  if (utf8?.[1]) {
    return decodeURIComponent(utf8[1].trim().replace(/^"|"$/g, ''))
  }
  const plain = header.match(/filename="?([^";]+)"?/i)
  return plain?.[1]?.trim() || null
}

// 取单个产物 blob 供 inline 预览（E19a，P2）。与下载同 endpoint，但只取 blob
// 交给 FilePreview 渲染（不触发浏览器另存）；需带鉴权头故走 fetch + res.blob()。
export async function fetchArtifactBlob(id: string, name: string): Promise<Blob> {
  const url = `/v1/jobs/${encodeURIComponent(id)}/artifacts/${encodeArtifactPath(name)}`
  const res = await fetch(url, { headers: authHeaders() })
  if (res.status === 401) {
    triggerUnauthorized()
    throw new UnauthorizedError()
  }
  if (!res.ok) {
    return raiseForStatus(res)
  }
  return res.blob()
}

// 拉取完整 diff（E12，P3）。changes.diff 是「未提交改动」(tracked vs HEAD/index)
// 的全量 patch；需带鉴权头，返回 UTF-8 文本交给页面内 <pre> 渲染。
export async function fetchDiffText(id: string): Promise<string> {
  const url = `/v1/jobs/${encodeURIComponent(id)}/diff?full=1`
  const res = await fetch(url, { headers: authHeaders() })
  if (res.status === 401) {
    triggerUnauthorized()
    throw new UnauthorizedError()
  }
  if (!res.ok) {
    return raiseForStatus(res)
  }
  return res.text()
}

export function cancelJob(id: string): Promise<Job> {
  return request<Job>(`/v1/jobs/${encodeURIComponent(id)}/cancel`, {
    method: 'POST',
  })
}

export function deleteJob(id: string): Promise<{ id: string; deleted: boolean }> {
  return request<{ id: string; deleted: boolean }>(`/v1/jobs/${encodeURIComponent(id)}`, {
    method: 'DELETE',
  })
}

export function saySessionJob(id: string, message: string): Promise<Job> {
	return request<Job>(`/v1/jobs/${encodeURIComponent(id)}/say`, {
		method: 'POST',
		headers: { 'Content-Type': 'application/json' },
		body: JSON.stringify({ message }),
	})
}

export function endSessionJob(id: string): Promise<Job> {
	return request<Job>(`/v1/jobs/${encodeURIComponent(id)}/end`, { method: 'POST' })
}

// 人工验收（GATE-01 S3）：accept 接受交付物（needs_review → done，可带备注）；
// reject 拒绝（needs_review → rejected，reason 必填），resume 时以原因为 prompt 续投
// 新 job（后端返回 resume_job_id，前端据此跳转）。二者仅人类可调用（服务端按 caller 判定）。
export function acceptJob(id: string, note?: string, noDeliver = false, expect = ''): Promise<Job> {
  return request<Job>(`/v1/jobs/${encodeURIComponent(id)}/accept`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ note: note ?? '', ...(noDeliver ? { no_deliver: true } : {}), ...(expect ? { expect } : {}) }),
  })
}

// GIT-02：立即交付已完成的 worktree job（合并 / 推送 / PR）；交付失败也是 200，state=failed。
export function deliverJob(id: string, mode?: string): Promise<JobDelivery> {
  return request<JobDelivery>(`/v1/jobs/${encodeURIComponent(id)}/deliver`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(mode ? { mode } : {}),
  })
}

// 拒绝也用于待批 job（gofer-9b1b）：服务端按状态分派——待批时理由可选（空串照样提交，
// 落成 cancelled，error "hold rejected by <who>"），resume 必须为 false（否则 400）。
export function rejectJob(id: string, reason: string, resume = false, expect = ''): Promise<Job & { resume_job_id?: string }> {
  return request<Job & { resume_job_id?: string }>(`/v1/jobs/${encodeURIComponent(id)}/reject`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ note: reason, resume, ...(expect ? { expect } : {}) }),
  })
}

// 批准待批 job（gofer-9b1b）：awaiting_approval → queued，同一 job id 照常执行。仅人类可调用
// （job 凭据 / worker token 403，开了 governance.require_answer_capability 还要 can_answer）。
// 409 = 已不在待批（被人处理过 / 已过期 / 已撤回）或请求在等待期间变了；503 = 服务升级排空中。
export function approveJob(id: string, note?: string, expect = ''): Promise<Job> {
  return request<Job>(`/v1/jobs/${encodeURIComponent(id)}/approve`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(expect ? { note: note ?? '', expect } : { note: note ?? '' }),
  })
}

// session 续跑（session-capture P2）：续投新 job 续接源 job 的底层 agent 会话。
// body {prompt}；后端同 runner、自动继承源 job 的 plan_id（归入同 plan 血缘，P4/T8）。
// 返回新 job（其 session_id 链回源会话，plan_id 继承源 job）。前端据此跳转新 job 详情。
// mode/agent 可选：mode = session（持续 ACP）| interactive（pty）| batch（一次性 --resume -p），
// 空 = 保持源 job 的形态；agent = 同会话族的另一个 agent（如 claude-acp ↔ claude）。
// lockPaths 可选（gofer-jkd2，对齐 CLI 的 `job resume --lock`）：覆盖继承自源 job 的锁定
// 目录，如只锁 gookit/ini 就不必让整个项目根的 job 排队；会话的 cwd 不变（ACP session/load
// 必须在同一 cwd）。
export function resumeJob(
  id: string,
  prompt: string,
  opts: { mode?: string; agent?: string; lockPaths?: string[] } = {},
): Promise<Job> {
  const body: Record<string, unknown> = { prompt }
  if (opts.mode) body.mode = opts.mode
  if (opts.agent) body.agent = opts.agent
  if (opts.lockPaths && opts.lockPaths.length > 0) body.lock_paths = opts.lockPaths
  return request<Job>(`/v1/jobs/${encodeURIComponent(id)}/resume`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
  })
}

export function queueFollowUp(id: string, prompt: string, reviewEach = false): Promise<{ id: number; prompt: string; status: string; review_each?: boolean }> {
  return request(`/v1/jobs/${encodeURIComponent(id)}/follow-ups`, {
    method: 'POST', headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ prompt, review_each: reviewEach }),
  })
}


// 与同一过滤条件下的总条数 total。
export function listWorkflows(
  opts: { status?: WorkflowStatus; template?: string; limit?: number; offset?: number } = {},
): Promise<WorkflowsResp> {
  const qs = new URLSearchParams()
  if (opts.status) qs.set('status', opts.status)
  if (opts.template) qs.set('template', opts.template)
  if (opts.limit && opts.limit > 0) qs.set('limit', String(opts.limit))
  if (opts.offset && opts.offset > 0) qs.set('offset', String(opts.offset))
  const query = qs.toString()
  return request<WorkflowsResp>(`/v1/workflows${query ? `?${query}` : ''}`)
}

// 工作流详情（GET /v1/workflows/{id}）：头部 + 内联 steps 步骤链。
export function getWorkflow(id: string): Promise<Workflow> {
  return request<Workflow>(`/v1/workflows/${encodeURIComponent(id)}`)
}

// 提交 workflow（POST /v1/workflows）：body 是 workflow.Spec JSON。
// Web 侧可从 YAML 解析成对象后复用同一契约，后端继续 BindJSON。
export function submitWorkflow(spec: WorkflowSpec): Promise<Workflow> {
  return request<Workflow>('/v1/workflows', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(spec),
  })
}

// 模板列表（GET /v1/workflow-templates?project=）：项目 .gofer/workflows → 全局 → 内置，同名先到先得。
export function listWorkflowTemplates(project?: string): Promise<WorkflowTemplatesResp> {
  const qs = project ? `?project=${encodeURIComponent(project)}` : ''
  return request<WorkflowTemplatesResp>(`/v1/workflow-templates${qs}`)
}

// 渲染预览（POST /v1/workflow-templates/{name}/render）：套入 vars 得到可执行 spec，不提交。
export function renderWorkflowTemplate(name: string, vars: Record<string, string>): Promise<WorkflowSpec> {
  return request<WorkflowSpec>(`/v1/workflow-templates/${encodeURIComponent(name)}/render`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ vars }),
  })
}

// 按模板提交（POST /v1/workflows，body {template, vars}）。
export function submitWorkflowFromTemplate(template: string, vars: Record<string, string>): Promise<Workflow> {
  return request<Workflow>('/v1/workflows', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ template, vars }),
  })
}

// 择优（POST /v1/workflows/{id}/pick）：记录 join=pick 步选中的 fan 并推进；不合并。
export function pickWorkflowFan(id: string, step: number, fan: number): Promise<Workflow> {
  return request<Workflow>(`/v1/workflows/${encodeURIComponent(id)}/pick`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ step, fan }),
  })
}

// job worktree 实时状态（GET /v1/jobs/{id}/worktree）。
export function getJobWorktree(id: string): Promise<WorktreeStatus> {
  return request<WorktreeStatus>(`/v1/jobs/${encodeURIComponent(id)}/worktree`)
}

// 合并到基线（POST /v1/jobs/{id}/worktree/merge）：冲突 / 主 checkout 不干净返回 409。
export function mergeJobWorktree(id: string, req: MergeWorktreeReq = {}): Promise<WorktreeStatus> {
  return request<WorktreeStatus>(`/v1/jobs/${encodeURIComponent(id)}/worktree/merge`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(req),
  })
}

// 取消运行中的工作流（POST /v1/workflows/{id}/cancel）：返回更新后的头部快照。
// 取消终态工作流为稳定 no-op（服务端）。
export function cancelWorkflow(id: string): Promise<Workflow> {
  return request<Workflow>(`/v1/workflows/${encodeURIComponent(id)}/cancel`, {
    method: 'POST',
  })
}

// 模板源文件（GET /v1/workflow-templates/{name}/source，D7）：来源、路径与模板自己的文本。
export function getWorkflowTemplateSource(name: string, project?: string): Promise<WorkflowTemplateSource> {
  const qs = project ? `?project=${encodeURIComponent(project)}` : ''
  return request<WorkflowTemplateSource>(`/v1/workflow-templates/${encodeURIComponent(name)}/source${qs}`)
}

// 保存模板（PUT /v1/workflow-templates/{name}?scope=global|project[&project=<p>]）：
// 先校验后写盘；项目范围写进工作区是未提交改动（响应带 uncommitted / commit_command）。
export function saveWorkflowTemplate(
  name: string,
  scope: 'global' | 'project',
  content: string,
  project?: string,
): Promise<WorkflowTemplateWriteResult> {
  const qs = new URLSearchParams({ scope })
  if (project) qs.set('project', project)
  return request<WorkflowTemplateWriteResult>(`/v1/workflow-templates/${encodeURIComponent(name)}?${qs.toString()}`, {
    method: 'PUT',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ content }),
  })
}

// 删除模板（DELETE /v1/workflow-templates/{name}?scope=…）：只删这一层的文件，
// 名字回落到下一层（响应 falls_back_to）。
export function deleteWorkflowTemplate(
  name: string,
  scope: 'global' | 'project',
  project?: string,
): Promise<WorkflowTemplateWriteResult> {
  const qs = new URLSearchParams({ scope })
  if (project) qs.set('project', project)
  return request<WorkflowTemplateWriteResult>(`/v1/workflow-templates/${encodeURIComponent(name)}?${qs.toString()}`, {
    method: 'DELETE',
  })
}

// 运行记录另存为模板（POST /v1/workflows/{id}/save-as-template）：服务端用 export 的
// spec（已剥 secret）序列化，走同一套校验与 scope。
export function saveWorkflowAsTemplate(
  id: string,
  req: WorkflowSaveAsTemplateReq,
): Promise<WorkflowTemplateWriteResult> {
  return request<WorkflowTemplateWriteResult>(`/v1/workflows/${encodeURIComponent(id)}/save-as-template`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(req),
  })
}

// 续跑（POST /v1/workflows/{id}/rerun）：基于原 spec 裁剪出新 workflow，原 workflow 不动。
export function rerunWorkflow(id: string, req: WorkflowRerunReq): Promise<Workflow> {
  return request<Workflow>(`/v1/workflows/${encodeURIComponent(id)}/rerun`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(req),
  })
}

// 工作流事件时间线（GET /v1/workflows/{id}/events，P1）：可选 since 增量游标。
// 返回 {events:[...]}，按 seq 升序。详情页据此渲染 fan-out/retry/子 wf 里程碑。
export function getWorkflowEvents(
  id: string,
  since?: number,
): Promise<WorkflowEventsResp> {
  const qs = since && since > 0 ? `?since=${encodeURIComponent(String(since))}` : ''
  return request<WorkflowEventsResp>(
    `/v1/workflows/${encodeURIComponent(id)}/events${qs}`,
  )
}

// plan 编排（plan-orchestration）。list 仅头部（+counts，T10）；detail 内联 counts/jobs/todos。
// F-d：list 支持 status/project/q 过滤与 limit/offset 分页，返回 {plans,total,limit,offset}
// ——total 是同条件下的总条数，翻页控件据此判断有没有下一页。
export function listPlans(opts?: {
	status?: PlanStatus | string
	statuses?: PlanStatus[]
	project?: string
	q?: string
	tags?: string[]
  limit?: number
  offset?: number
}): Promise<PlansResp> {
  const qs = new URLSearchParams()
  if (opts?.statuses?.length) qs.set('status', opts.statuses.join(','))
  else if (opts?.status) qs.set('status', opts.status)
  if (opts?.project) qs.set('project', opts.project)
  if (opts?.q) qs.set('q', opts.q)
  for (const tag of opts?.tags ?? []) if (tag) qs.append('tag', tag)
  if (opts?.limit != null && opts.limit > 0) qs.set('limit', String(opts.limit))
  if (opts?.offset != null && opts.offset > 0) qs.set('offset', String(opts.offset))
  const suffix = qs.size > 0 ? `?${qs.toString()}` : ''
  return request<PlansResp>(`/v1/plans${suffix}`)
}

export function listTrackerIssues(trackerId: string, opts?: { project?: string; repo?: string; q?: string }): Promise<import('./types').TrackerIssuesResp> {
  const qs=new URLSearchParams({tracker_id:trackerId}); if(opts?.project)qs.set('project',opts.project); if(opts?.repo)qs.set('repo',opts.repo); if(opts?.q)qs.set('q',opts.q)
  return request<import('./types').TrackerIssuesResp>(`/v1/tracker/issues?${qs}`)
}
export function batchTrackerIssues(trackerId: string, ids: string[], set: import('./types').TrackerBatchSet): Promise<import('./types').TrackerBatchResp> {
  return request('/v1/tracker/issues/batch', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ tracker_id: trackerId, ids, set }) })
}
export function getTrackerIssue(trackerId:string,id:string): Promise<import('./types').TrackerIssueView> { return request(`/v1/tracker/issues/${encodeURIComponent(id)}?tracker_id=${encodeURIComponent(trackerId)}`) }

// 跨仓库读：按 id 查一条 issue（GET /v1/issues/{id}）。同一 id 在多个仓库时服务端 409，
// detail 里列出仓库（utils/issueConflict.ts 负责解析）。
export function findIssue(id: string, trackerId?: string): Promise<{ tracker_id: string; issue: import('./types').TrackerIssue['body'] }> {
  const qs = trackerId ? `?tracker_id=${encodeURIComponent(trackerId)}` : ''
  return request(`/v1/issues/${encodeURIComponent(id)}${qs}`)
}

// 跨仓库列表（GET /v1/issues，上限 200）：issue 页「全部项目」用它，多带一个仓库列。
export interface IssueBrief {
  tracker_id: string
  project_key?: string
  id: string
  title: string
  type?: string
  status: string
  priority: number
  assignee?: string
  tags?: string[]
  updated_at?: string
}

export function listAllIssues(params: { q?: string; limit?: number; status?: string } = {}): Promise<{ issues: IssueBrief[]; total: number }> {
  const qs = new URLSearchParams()
  if (params.q) qs.set('q', params.q)
  if (params.status) qs.set('status', params.status)
  if (params.limit) qs.set('limit', String(params.limit))
  const query = qs.toString()
  return request(`/v1/issues${query ? `?${query}` : ''}`)
}
export function updateTrackerIssue(trackerId:string,id:string,body:unknown): Promise<unknown> { return request(`/v1/tracker/issues/${encodeURIComponent(id)}?tracker_id=${encodeURIComponent(trackerId)}`,{method:'PUT',headers:{'Content-Type':'application/json'},body:JSON.stringify(body)}) }
export function commentTrackerIssue(trackerId:string,id:string,text:string): Promise<unknown> { return request(`/v1/tracker/issues/${encodeURIComponent(id)}/comments?tracker_id=${encodeURIComponent(trackerId)}`,{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({text})}) }
export function listTrackerRepos(): Promise<{ repos: import('./types').TrackerRepo[] }> {
  return request('/v1/tracker/repos')
}
// 各机器最近一次同步该 tracker 的记录（最近的在前）；trackerId 可为全局记忆 tracker `global`。
export function listTrackerSyncClients(trackerId: string): Promise<{ clients: import('./types').TrackerSyncClient[] }> {
  return request(`/v1/tracker/repos/${encodeURIComponent(trackerId)}/clients`)
}
// TRK-05: ask the server to run `gofer repo sync` for a mirrored repository (person only).
export function syncTrackerRepo(trackerId: string): Promise<{ job_id: string; tracker_id: string; project_key: string; runner: string; cwd: string }> {
  return request(`/v1/tracker/repos/${encodeURIComponent(trackerId)}/sync`, { method: 'POST' })
}
export function listTrackerMemories(trackerId: string): Promise<{ memories: import('./types').TrackerMemory[]; doctor?: Record<string, import('./types').MemoryDoctorFinding[]> }> {
  return request(`/v1/tracker/memories?tracker_id=${encodeURIComponent(trackerId)}`)
}
export function updateTrackerMemory(trackerId: string, id: string, body: unknown): Promise<unknown> {
  return request(`/v1/tracker/memories/${encodeURIComponent(id)}?tracker_id=${encodeURIComponent(trackerId)}`, {
    method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body),
  })
}
export function deleteTrackerMemory(trackerId: string, id: string): Promise<unknown> {
  return request(`/v1/tracker/memories/${encodeURIComponent(id)}?tracker_id=${encodeURIComponent(trackerId)}`, { method: 'DELETE' })
}
// 「待整理」的写操作：保留 = 清除标记；归档 = 归档墓碑（各仓库同步后移入 memories-archive.jsonl，可 restore）。
export function unflagTrackerMemory(trackerId: string, id: string): Promise<unknown> {
  return request(`/v1/tracker/memories/${encodeURIComponent(id)}/flag?tracker_id=${encodeURIComponent(trackerId)}`, { method: 'DELETE' })
}
export function archiveTrackerMemory(trackerId: string, id: string, reason: string, expectedRev: number): Promise<unknown> {
  return request(`/v1/tracker/memories/${encodeURIComponent(id)}/archive?tracker_id=${encodeURIComponent(trackerId)}`, {
    method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ reason, expected_rev: expectedRev }),
  })
}
export function listScopedMemories(scope: 'global' | 'project', scopeKey = '', keyword = ''): Promise<{ memories: import('./types').ScopedMemory[] }> {
  const qs = new URLSearchParams({ scope }); if (scopeKey) qs.set('scope_key', scopeKey); if (keyword) qs.set('q', keyword)
  return request(`/v1/memories?${qs}`)
}
export function updateScopedMemory(scope: string, scopeKey: string, key: string, body: unknown): Promise<import('./types').ScopedMemory> {
  return request(`/v1/memories/${encodeURIComponent(scope)}/${encodeURIComponent(scope === 'global' ? '_' : scopeKey)}/${encodeURIComponent(key)}`, { method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) })
}
export function deleteScopedMemory(scope: string, scopeKey: string, key: string): Promise<unknown> {
  return request(`/v1/memories/${encodeURIComponent(scope)}/${encodeURIComponent(scope === 'global' ? '_' : scopeKey)}/${encodeURIComponent(key)}`, { method: 'DELETE' })
}
// flagScopedMemory：“这条已不成立”的标记（记忆抽屉里的“标记失效”）。
export function flagScopedMemory(scope: string, scopeKey: string, key: string, reason: string): Promise<import('./types').ScopedMemory> {
  return request(`/v1/memories/${encodeURIComponent(scope)}/${encodeURIComponent(scope === 'global' ? '_' : scopeKey)}/${encodeURIComponent(key)}/flag`, {
    method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ reason }),
  })
}
// unflagScopedMemory：清除 server 记忆（项目 / 全局）上的标记。
export function unflagScopedMemory(scope: string, scopeKey: string, key: string): Promise<import('./types').ScopedMemory> {
  return request(`/v1/memories/${encodeURIComponent(scope)}/${encodeURIComponent(scope === 'global' ? '_' : scopeKey)}/${encodeURIComponent(key)}/flag`, { method: 'DELETE' })
}

export function getPlan(id: string): Promise<PlanDetail> {
  return request<PlanDetail>(`/v1/plans/${encodeURIComponent(id)}`)
}

export function getPlanHandoff(id: string, version?: number): Promise<import('./types').PlanHandoff | null> {
  const suffix = version && version > 0 ? `?version=${version}` : ''
  return request<import('./types').PlanHandoff | null>(`/v1/plans/${encodeURIComponent(id)}/handoff${suffix}`)
}

export function listPlanHandoffHistory(id: string): Promise<import('./types').PlanHandoff[]> {
  return request<import('./types').PlanHandoff[]>(`/v1/plans/${encodeURIComponent(id)}/handoff/history`)
}

export function setPlanHandoff(id: string, body: string, expected_version: number): Promise<import('./types').PlanHandoff> {
  return request<import('./types').PlanHandoff>(`/v1/plans/${encodeURIComponent(id)}/handoff`, {
    method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ body, expected_version }),
  })
}

// plan 生命周期（P6）：手动置状态。系统不自动推进（C2）。
export function updatePlan(id: string, status: PlanStatus, progress?: number, tags?: string[], untag?: string[], expect = ''): Promise<Plan> {
  return request<Plan>(`/v1/plans/${encodeURIComponent(id)}`, {
    method: 'PATCH',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ status, ...(progress == null ? {} : { progress }), ...(tags ? { tags } : {}), ...(untag?.length ? { untag } : {}), ...(expect ? { expect } : {}) }),
  })
}

// PLAN-06：绑定 / 清除 plan 的主 agent 会话（PATCH 只发 supervisor_session_id；sid='' = 清除）。
// 仅 plan owner 可改，且会话须属于当前 caller、project 与 plan 一致（后端校验，错误原样抛出）。
export function setPlanSupervisorSession(id: string, sid: string): Promise<Plan> {
  return request<Plan>(`/v1/plans/${encodeURIComponent(id)}`, {
    method: 'PATCH',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ supervisor_session_id: sid }),
  })
}

// leader 开关（LEAD-02 C2）：本 plan 自己的 leader 回合开关，走同一个 PATCH 端点、只发
// leader（其余字段保持原值）。开启后成员 job 结束会唤醒一个 leader job 决定下一步；但服务端
// 总开关 leader.enabled 关着时即使开了也不会真跑——详情页据 leader_round.active
// 提示。返回 plan 头部快照，可能带 warnings（例如"还有 2 个在跑的 job，它们结束时才会唤醒
// leader"），是提醒不是错误，由调用方就地展示。
export function setPlanLeader(id: string, leader: 'on' | 'off'): Promise<Plan> {
  return request<Plan>(`/v1/plans/${encodeURIComponent(id)}`, {
    method: 'PATCH',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ leader }),
  })
}

// plan 级结束通知开关（gofer-3db4）：on = 本 plan 派发的每个 job 结束都通知监督会话。
// 只发 notify；没绑监督会话时服务端在 warnings 里提示（提醒，不是错误）。
export function setPlanNotify(id: string, notify: 'on' | 'off'): Promise<Plan> {
  return request<Plan>(`/v1/plans/${encodeURIComponent(id)}`, {
    method: 'PATCH',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ notify }),
  })
}

// plan 级完成时机（gofer-94yq）：merge 模式下 worktree todo 等交付合并后才完成。
export function setPlanCompleteOn(id: string, completeOn: 'job' | 'merge'): Promise<Plan> {
  return request<Plan>(`/v1/plans/${encodeURIComponent(id)}`, {
    method: 'PATCH',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ complete_on: completeOn }),
  })
}

// plan 作用域事件流（LEAD-02 C2）：GET /v1/plans/{id}/events，**最新在前**（seq 降序）。
// before 是翻页游标（只取 seq < before），limit 缺省 50、服务端上限 200。与 job 事件流
// （listEvents：升序、SSE 增量跟随）方向相反——这里是只读翻页，不跟随。返回解包后的数组。
export function listPlanEvents(
  id: string,
  opts?: { limit?: number; before?: number },
): Promise<JobEvent[]> {
  const q: string[] = []
  if (opts?.limit != null) q.push(`limit=${opts.limit}`)
  if (opts?.before != null) q.push(`before=${opts.before}`)
  const qs = q.length > 0 ? `?${q.join('&')}` : ''
  return request<JobEventsResp>(
    `/v1/plans/${encodeURIComponent(id)}/events${qs}`,
  ).then((r) => r.events)
}

// PLAN-03 链操作（POST /v1/plans/{id}/run|pause|resume）：返回 plan 头部快照（与 PATCH
// 同形），故调用方拿到的是这次操作产生的 status/paused/blocked。run=启动链（把无未完成
// 依赖、有 assignee 的 pending 条目置 ready，并先解除 pause/block）；pause=挂起自动推进
// （已在跑的 job 不取消）；resume=解除 pause/block 并继续推进。
export function planRun(id: string): Promise<Plan> {
  return request<Plan>(`/v1/plans/${encodeURIComponent(id)}/run`, { method: 'POST' })
}

export function planPause(id: string, opts: PauseWatchOptions = {}, expect = ''): Promise<Plan> {
  const body = pauseBody(opts)
  const payload = expect ? { ...(body ?? {}), expect } : body
  return request<Plan>(`/v1/plans/${encodeURIComponent(id)}/pause`, {
    method: 'POST',
    ...(payload ? { headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(payload) } : {}),
  })
}

export function planResume(id: string, expect = ''): Promise<Plan> {
  const init: RequestInit = expect
    ? { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ expect }) }
    : { method: 'POST' }
  return request<Plan>(`/v1/plans/${encodeURIComponent(id)}/resume`, init)
}

// 建计划（plan_id 缺省服务端生成；owner 由服务端盖 caller）。
export function createPlan(req: {
  title?: string
  description?: string
  plan_id?: string
  tags?: string[]
}): Promise<Plan> {
  return request<Plan>('/v1/plans', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(req),
  })
}

// 补挂已有 job 到 plan（提交即归组走 POST /v1/jobs 的 plan_id；此为事后补挂）。返回 plan 头部。
export function attachJob(planId: string, jobId: string): Promise<Plan> {
  return request<Plan>(`/v1/plans/${encodeURIComponent(planId)}/jobs`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ job_id: jobId }),
  })
}

// 在 plan 下建 todo（纯待办或绑 job，可带备注）；continueFrom 非空时声明「接着上一项的
// 会话做」（gofer-rnp3）：服务端把前序项自动加进 after，非法引用 400
// （error `invalid continue_from`，detail 是原因）。
export function addTodo(
  planId: string,
  title: string,
  jobId?: string,
  note?: string,
  continueFrom?: string,
  readDirs?: string[],
): Promise<Todo> {
  return request<Todo>(`/v1/plans/${encodeURIComponent(planId)}/todos`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({
      title,
      job_id: jobId ?? '',
      note: note ?? '',
      ...(continueFrom ? { continue_from: continueFrom } : {}),
      ...(readDirs && readDirs.length > 0 ? { read_dirs: readDirs } : {}),
    }),
  })
}

// 读一个 todo（GET /v1/todos/{id}）：只要拿到 todo id 就要能找到所属计划，web 的
// @todo-… 引用解析页用它。
export function getTodo(todoId: string): Promise<Todo> {
  return request<Todo>(`/v1/todos/${encodeURIComponent(todoId)}`)
}

// 勾/取消 todo 的 done（PATCH /v1/todos/{id}，旧二态入口）。
export function updateTodo(todoId: string, done: boolean): Promise<Todo> {
  return request<Todo>(`/v1/todos/${encodeURIComponent(todoId)}`, {
    method: 'PATCH',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ done }),
  })
}

// todo 生命周期/备注更新（Part C §C2）：status 空串=不变，note undefined=不变。
export function updateTodoStatus(
  todoId: string,
  status: TodoStatus | '',
  note?: string,
  expect = '',
): Promise<Todo> {
  const body: Record<string, unknown> = {}
  if (status) body.status = status
  if (note !== undefined) body.note = note
  // 卡片的状态指纹：todo 已变则 409 stale_card，什么都不写。
  if (expect) body.expect = expect
  return request<Todo>(`/v1/todos/${encodeURIComponent(todoId)}`, {
    method: 'PATCH',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
  })
}

// todo 派发字段更新（PLAN-02 P2）：assignee/project/template/vars/verify/review/runner/
// cwd/timeout_sec/continue_from 与 status 同一个 PATCH body —— 一次写入既描述"这个条目"，
// 也描述"它派发时用的请求"。键缺省=保持原值，显式空值=清空（assignee '' 解除指派、
// verify [] 去验收、continue_from '' 取消接续）。
// 服务端在 body 带 status=ready 或 assignee 时顺手跑一次派发判定：条目 ready 且有 assignee
// 且无活跃 job，这一次 PATCH 就直接起 job（todo 转 doing 并拿到 job_id）。
export function patchTodo(todoId: string, patch: TodoPatch): Promise<Todo> {
  return request<Todo>(`/v1/todos/${encodeURIComponent(todoId)}`, {
    method: 'PATCH',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(patch),
  })
}

// 打回一项（POST /v1/todos/{id}/reject，设计 2026-12-04-handoff-reliability §R1）：原项变
// revision（终态，保留 job 与备注），replaces 按顺序接替它的位置（空 = 复制一份）。
// 后继已在 doing/done、原项不是 done/doing 等冲突都是 409，服务端消息直接展示。
export function rejectTodo(
  todoId: string,
  note: string,
  replaces: TodoSpec[],
): Promise<RejectTodoResult> {
  return request<RejectTodoResult>(`/v1/todos/${encodeURIComponent(todoId)}/reject`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(replaces.length > 0 ? { note, replaces } : { note }),
  })
}

// 决策通道（decision channel，T4）：列 OPEN decision（EscalationBell 全量 /
// PlanDetail 可按 plan 过滤），GET /v1/decisions?state=OPEN[&plan_id=]。
export function listOpenDecisions(
  planId?: string,
): Promise<{ decisions: Decision[] }> {
  const qs = planId
    ? `?state=OPEN&plan_id=${encodeURIComponent(planId)}`
    : '?state=OPEN'
  return request<{ decisions: Decision[] }>(`/v1/decisions${qs}`)
}

// 作答 decision（POST /v1/decisions/{id}/answer，body {answer}）：
// 返回更新后的 Decision（state=ANSWERED）；已答/已过期返回 409、未知 id 404。
export function answerDecision(id: string, answer: string, expect = ''): Promise<Decision> {
  return request<Decision>(`/v1/decisions/${encodeURIComponent(id)}/answer`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(expect ? { answer, expect } : { answer }),
  })
}

// 工作流导出（GET /v1/workflows/{id}/export，T4.1）：返回剥离 secret 后的 spec JSON
// 文本（可再导入复现）。响应头 X-Gofer-Redacted=1 表示有占位需替换。requestText 不读
// 头，故这里独立 fetch 以拿到 redacted 标记。
export async function exportWorkflow(
  id: string,
): Promise<{ spec: string; redacted: boolean }> {
  const res = await fetch(`/v1/workflows/${encodeURIComponent(id)}/export`, {
    headers: authHeaders(),
  })
  if (res.status === 401) {
    triggerUnauthorized()
    throw new UnauthorizedError()
  }
  if (!res.ok) {
    return raiseForStatus(res)
  }
  const spec = await res.text()
  return { spec, redacted: res.headers.get('X-Gofer-Redacted') === '1' }
}

// 运行中交互：作答某个 interaction，返回更新后的 Interaction（status=answered）
export function answerInteraction(
  id: string,
  iid: string,
  answer: string,
  expect = '',
): Promise<Interaction> {
  return request<Interaction>(
    `/v1/jobs/${encodeURIComponent(id)}/interactions/${encodeURIComponent(iid)}/answer`,
    {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(expect ? { answer, expect } : { answer }),
    },
  )
}

export function puntInteraction(
  id: string,
  iid: string,
): Promise<{ status: string }> {
  return request<{ status: string }>(
    `/v1/jobs/${encodeURIComponent(id)}/interactions/${encodeURIComponent(iid)}/punt`,
    { method: 'POST' },
  )
}

// 断线兜底：拉取某 job 的全部交互（SSE 重连前对齐状态）
export function getInteractions(
  id: string,
): Promise<{ interactions: Interaction[] }> {
  return request<{ interactions: Interaction[] }>(
    `/v1/jobs/${encodeURIComponent(id)}/interactions`,
  )
}

export function listPendingInteractions(): Promise<{
  interactions: Interaction[]
}> {
  return request<{ interactions: Interaction[] }>(
    '/v1/interactions?status=pending',
  )
}

// job 生命周期事件时间线（E13）：初始拉取全量；SSE event 帧增量 append。
// since>0 时仅取该 seq 之后的事件（断线对齐用，可选）。
export function listEvents(id: string, since?: number): Promise<JobEventsResp> {
  const qs = since != null && since > 0 ? `?since=${since}` : ''
  return request<JobEventsResp>(
    `/v1/jobs/${encodeURIComponent(id)}/events${qs}`,
  )
}

// webhook 投递状态（E14）：只读查询，详情页展示每条事件外发的 delivered/重试/失败。
export function listDeliveries(id: string): Promise<DeliveriesResp> {
  return request<DeliveriesResp>(
    `/v1/jobs/${encodeURIComponent(id)}/deliveries`,
  )
}

// cron 定时调度（AUTO-02）CRUD + 操作。均走 authed 组（Bearer token），与 /jobs
// 写操作同级。列表可按 project 过滤；enable/disable/run-now 返回更新后的快照。

export function listSchedules(project?: string): Promise<SchedulesResp> {
  const qs = project ? `?project=${encodeURIComponent(project)}` : ''
  return request<SchedulesResp>(`/v1/schedules${qs}`)
}

export function getSchedule(id: string): Promise<Schedule> {
  return request<Schedule>(`/v1/schedules/${encodeURIComponent(id)}`)
}

export function createSchedule(req: CreateScheduleReq): Promise<Schedule> {
  return request<Schedule>('/v1/schedules', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(req),
  })
}

export function deleteSchedule(id: string): Promise<{ status: string }> {
  return request<{ status: string }>(`/v1/schedules/${encodeURIComponent(id)}`, {
    method: 'DELETE',
  })
}

// 启用/停用：走 /enable 或 /disable 子路径（后端 setScheduleEnabled）。
export function setScheduleEnabled(id: string, enabled: boolean, expect = ''): Promise<Schedule> {
  const verb = enabled ? 'enable' : 'disable'
  const init: RequestInit = expect
    ? { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ expect }) }
    : { method: 'POST' }
  return request<Schedule>(`/v1/schedules/${encodeURIComponent(id)}/${verb}`, init)
}

// 定时任务自己的事件流（GET /v1/schedules/{id}/events，设计 2026-12-04 §R3）：最新在前，
// ?limit= 默认 50（上限 200），?before=<seq> 往回翻页。
export function listScheduleEvents(id: string, limit?: number, before?: number): Promise<ScheduleEventsResp> {
  const q = new URLSearchParams()
  if (limit != null && limit > 0) q.set('limit', String(limit))
  if (before != null && before > 0) q.set('before', String(before))
  const qs = q.toString()
  return request<ScheduleEventsResp>(
    `/v1/schedules/${encodeURIComponent(id)}/events${qs ? `?${qs}` : ''}`,
  )
}

// 立即触发一次（不改 next_run_at）：返回提交的 job（channel=cron）。params 是本次
// 覆盖的参数值（设计 2026-10-22 §D3）；未声明的键后端 400 并列出可用参数。
export function runSchedule(id: string, params?: Record<string, string>): Promise<Job> {
  const init: RequestInit = { method: 'POST' }
  if (params && Object.keys(params).length > 0) {
    init.headers = { 'Content-Type': 'application/json' }
    init.body = JSON.stringify({ params })
  }
  return request<Job>(`/v1/schedules/${encodeURIComponent(id)}/run-now`, init)
}

// 编辑定时任务（PATCH）：只改 cron/at、标题、参数声明、启停、超时。
export function patchSchedule(id: string, req: PatchScheduleReq): Promise<Schedule> {
  return request<Schedule>(`/v1/schedules/${encodeURIComponent(id)}`, {
    method: 'PATCH',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(req),
  })
}

// cron 试算：POST /v1/schedules/cron-preview，返回表达式接下来几次的运行时间（unix 秒），
// 不写任何数据；表达式非法时服务端 400（ApiError.detail 是解析器的原话）。
export function previewCron(cron: string, count?: number): Promise<CronPreviewResp> {
  return request<CronPreviewResp>('/v1/schedules/cron-preview', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(count ? { cron, count } : { cron }),
  })
}

// SSE 流（转发到 api/sse.ts）
export function streamJobLogs(id: string, opts: StreamJobOpts): Promise<void> {
  return streamJob(id, opts)
}

// --- 评论（MCP-05 阶段 A） ------------------------------------------------------

// commentPath 把 scope+id 映射到服务端路由：todo 只用 todo id 就能定位线程，
// 调用方不需要知道它属于哪个 plan。
function commentPath(scope: CommentScope, id: string): string {
  const base = scope === 'job' ? 'jobs' : scope === 'plan' ? 'plans' : 'todos'
  return `/v1/${base}/${encodeURIComponent(id)}/comments`
}

// listComments 读一条线程（旧→新）。未知对象是 404（ApiError）。
export async function listComments(scope: CommentScope, id: string): Promise<Comment[]> {
  const res = await request<CommentsResp>(commentPath(scope, id))
  return res.comments ?? []
}

// postComment 发一条评论并返回落库后的行（含 dispatched：这次提及派出去的 job）。
// 服务端按 caller 决定作者身份；agent 作者的评论不会派活。
export function postComment(scope: CommentScope, id: string, body: string): Promise<Comment> {
  return request<Comment>(commentPath(scope, id), {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ body }),
  })
}

// createFindingIssue 把 job 汇报里的一条「发现但不碰」建成 tracker issue（服务端镜像，
// 下次 repo sync 进仓库）；同一 job 的同一条再点返回已建的那条（created=false）。
// job 没有可用 tracker 时 422，调用方退回到复制 CLI 命令。
export function createFindingIssue(jobId: string, text: string): Promise<FindingIssueResp> {
  return request<FindingIssueResp>(`/v1/jobs/${encodeURIComponent(jobId)}/findings/issue`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ text }),
  })
}

// MCP-06：MCP 注册表（只读；改动走配置文件）与 server 本机探测。
export async function listMCPServers(): Promise<MCPServerView[]> {
  const r = await request<{ servers: MCPServerView[] }>('/v1/mcp-servers')
  return r.servers ?? []
}

export function testMCPServer(name: string): Promise<MCPProbeResp> {
  return request<MCPProbeResp>(`/v1/mcp-servers/${encodeURIComponent(name)}/test`, { method: 'POST' })
}

// ---------------- 工作项（W1） ----------------

export function listWorkItems(opts: {
  status?: string[]
  project?: string
  workspace?: string
  session?: string
  q?: string
  unsorted?: boolean
  closed?: boolean
  due?: boolean
  limit?: number
} = {}): Promise<WorkListResp> {
  const params = new URLSearchParams()
  if (opts.status?.length) params.set('status', opts.status.join(','))
  if (opts.project) params.set('project', opts.project)
  if (opts.workspace) params.set('workspace', opts.workspace)
  if (opts.session) params.set('session', opts.session)
  if (opts.q) params.set('q', opts.q)
  if (opts.unsorted !== undefined) params.set('unsorted', opts.unsorted ? '1' : '0')
  if (opts.closed) params.set('closed', '1')
  if (opts.due) params.set('due', '1')
  if (opts.limit) params.set('limit', String(opts.limit))
  const qs = params.toString()
  return request<WorkListResp>(`/v1/work-items${qs ? `?${qs}` : ''}`)
}

// 收集箱随手记（POST /v1/work-items/capture）：建 captured 条目，返回详情。
export function captureWorkItem(body: { text: string; kind?: string; project?: string; workspace?: string }): Promise<WorkDetail> {
  return request<WorkDetail>('/v1/work-items/capture', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
  })
}

export function getWorkItem(id: string): Promise<WorkDetail> {
  return request<WorkDetail>(`/v1/work-items/${encodeURIComponent(id)}`)
}

export function createWorkItem(body: {
  title: string
  goal?: string
  project_key?: string
  workspace?: string
  next_step?: string
  session_ids?: string[]
}): Promise<WorkDetail> {
  return request<WorkDetail>('/v1/work-items', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
  })
}

// patchWorkItem 带 rev 做乐观锁：别人改过就 409（ApiError.status === 409）。
export function patchWorkItem(id: string, patch: WorkItemPatch): Promise<WorkDetail> {
  return request<WorkDetail>(`/v1/work-items/${encodeURIComponent(id)}`, {
    method: 'PATCH',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(patch),
  })
}

export function addWorkNote(id: string, text: string): Promise<unknown> {
  return request<unknown>(`/v1/work-items/${encodeURIComponent(id)}/journal`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ text }),
  })
}

export function attachWorkSession(id: string, sessionId: string): Promise<WorkDetail> {
  return request<WorkDetail>(`/v1/work-items/${encodeURIComponent(id)}/sessions`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ session_id: sessionId }),
  })
}

export function detachWorkSession(id: string, sessionId: string): Promise<WorkDetail> {
  return request<WorkDetail>(`/v1/work-items/${encodeURIComponent(id)}/sessions/${encodeURIComponent(sessionId)}`, {
    method: 'DELETE',
  })
}

// deleteWorkItem 永久删除一个已完成 / 已放弃的工作项及其附属数据（仅人可用；进行中的项服务端会拒绝）。
export function deleteWorkItem(id: string): Promise<{ id: string; deleted: boolean }> {
  return request<{ id: string; deleted: boolean }>(`/v1/work-items/${encodeURIComponent(id)}`, { method: 'DELETE' })
}

export function linkWorkItem(id: string, kind: string, ref: string): Promise<WorkDetail> {
  return request<WorkDetail>(`/v1/work-items/${encodeURIComponent(id)}/links`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ kind, ref }),
  })
}

export function unlinkWorkItem(id: string, kind: string, ref: string): Promise<WorkDetail> {
  const q = new URLSearchParams({ kind, ref })
  return request<WorkDetail>(`/v1/work-items/${encodeURIComponent(id)}/links?${q.toString()}`, { method: 'DELETE' })
}

export function mergeWorkItems(id: string, sources: string[]): Promise<WorkDetail> {
  return request<WorkDetail>(`/v1/work-items/${encodeURIComponent(id)}/merge`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ sources }),
  })
}

export function splitWorkItem(
  id: string,
  body: { title: string; goal?: string; session_ids?: string[]; keep_sessions?: boolean },
): Promise<{ source: WorkDetail; item: WorkDetail }> {
  return request<{ source: WorkDetail; item: WorkDetail }>(`/v1/work-items/${encodeURIComponent(id)}/split`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
  })
}

// 请它汇报 / 写交接：经请求账本向工作项下【在运行】的会话发一段固定请求（走现有传话通道）；
// 会话不在运行、或送达失败时，改为记一条「整理」请求并自动整理。
export function requestWorkReport(id: string, sessionId = '', kind: 'report' | 'handoff' = 'report'): Promise<WorkReportRequestResp> {
  return request<WorkReportRequestResp>(`/v1/work-items/${encodeURIComponent(id)}/report-request`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ ...(sessionId ? { session_id: sessionId } : {}), kind }),
  })
}

// 「整理」：马上整理这个工作项（后台一次性只读 job），返回追踪它的账本请求。
// 一次性归档所有「自动生成且没人动过」的工作项（POST /v1/work-items/archive-auto）。
// dryRun 只列出会被归档的 id，什么都不改；服务端写审计，重复调用返回 0。
export function archiveAutoWorkItems(dryRun = false): Promise<{ archived: number; ids: string[]; dry_run?: boolean }> {
  return request<{ archived: number; ids: string[]; dry_run?: boolean }>(
    `/v1/work-items/archive-auto${dryRun ? '?dry_run=1' : ''}`,
    { method: 'POST' },
  )
}

export function summarizeWorkItem(id: string): Promise<{ request: WorkRequest }> {
  return request<{ request: WorkRequest }>(`/v1/work-items/${encodeURIComponent(id)}/summarize`, { method: 'POST' })
}

// 转为 todo：加到已有 plan（plan_id）或新建 plan（new_plan_title，缺省取工作项标题）。
// 已转过 → 409，ApiError.body 带 todo_id / plan_id。
export function workToTodo(id: string, req: { plan_id?: string; new_plan_title?: string }): Promise<{ todo_id: string; plan_id: string; plan_created: boolean; item: WorkDetail }> {
  return request(`/v1/work-items/${encodeURIComponent(id)}/to-todo`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(req),
  })
}

// 收集箱的目标推荐：至多 3 个候选会话（带 hits / maybe_offline）。
export function getDispatchTargets(id: string): Promise<{ targets: AgentSession[] }> {
  return request<{ targets: AgentSession[] }>(`/v1/work-items/${encodeURIComponent(id)}/dispatch-targets`)
}

// 收集箱分派（POST /v1/work-items/{id}/dispatch）：409 的 ApiError.detail 是服务端给的原因。
export function dispatchWorkItem(id: string, req: import('../utils/dispatch').DispatchRequest): Promise<WorkDetail> {
  return request<WorkDetail>(`/v1/work-items/${encodeURIComponent(id)}/dispatch`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(req),
  })
}

// 在 server 镜像里新建 issue（仓库需要已有 id 前缀）；201 带 server_created。
export function createTrackerIssue(
  trackerId: string,
  body: { title: string; description?: string; priority?: number; labels?: string[]; type?: string },
): Promise<{ tracker_id: string; issue: { id?: string } & Record<string, unknown>; rev: number; server_created: boolean }> {
  return request(`/v1/tracker/repos/${encodeURIComponent(trackerId)}/issues`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
  })
}

// 整理建议：采纳（按你自己写的算）/ 忽略（同一条不会再提）。
export function acceptWorkSuggestion(id: string, field: string): Promise<WorkDetail> {
  return request<WorkDetail>(`/v1/work-items/${encodeURIComponent(id)}/suggestions/${encodeURIComponent(field)}/accept`, { method: 'POST' })
}

export function dismissWorkSuggestion(id: string, field: string): Promise<WorkDetail> {
  return request<WorkDetail>(`/v1/work-items/${encodeURIComponent(id)}/suggestions/${encodeURIComponent(field)}/dismiss`, { method: 'POST' })
}

export function getWorkSummarizer(): Promise<WorkSummarizerResp> {
  return request<WorkSummarizerResp>('/v1/work-items/summarizer')
}

// work: 配置块的部分更新（需要 can_admin）；只发要改的字段。
export function putConfigWork(body: Partial<WorkSettings>): Promise<ConfigWriteResp> {
  return request<ConfigWriteResp>('/v1/config/work', {
    method: 'PUT',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
  })
}

// ---- gofer 信箱（/v1/mail*；design 2026-10-16「二、gofer 信箱」）----
// 只做读 / 写请求本身；地址解析、方向与状态文案在 utils/mail.ts。

export interface ListMailOpts {
  // in 我收到的 / out 我发出的 / all（缺省）
  box?: 'in' | 'out' | 'all'
  thread?: string
  // 状态过滤（held = 待指派）；一次可给多个。
  state?: string[]
  session?: string
  // peer + with（要一起给）：只看这两个参与方之间的一个对话，方向无关、最旧在前。
  peer?: string
  with?: string
  // conv（对话短 id，cv-…）：只给 id 就能取那一个对话，与 peer/with 互斥。
  conv?: string
  limit?: number
  offset?: number
  // before：只要 id 更小的信（对话页往上翻的游标）。
  before?: number
  // order=desc：按时间倒序取（拿「最新的 N 封」）；缺省时对话 / thread 是从最早开始。
  order?: 'asc' | 'desc'
}

export function listMail(opts: ListMailOpts = {}): Promise<MailListResp> {
  const params = new URLSearchParams()
  if (opts.box) params.set('box', opts.box)
  if (opts.thread) params.set('thread', opts.thread)
  if (opts.state?.length) params.set('state', opts.state.join(','))
  if (opts.session) params.set('session', opts.session)
  if (opts.peer) params.set('peer', opts.peer)
  if (opts.with) params.set('with', opts.with)
  if (opts.conv) params.set('conv', opts.conv)
  if (opts.limit) params.set('limit', String(opts.limit))
  if (opts.offset) params.set('offset', String(opts.offset))
  if (opts.before) params.set('before', String(opts.before))
  if (opts.order) params.set('order', opts.order)
  const qs = params.toString()
  return request<MailListResp>(`/v1/mail${qs ? `?${qs}` : ''}`)
}

// 对话列表：服务端按参与方对聚合（设计 2026-10-20 决策 3），左栏一行一个对话。
export interface ListMailConversationsOpts {
  box?: 'in' | 'out' | 'all'
  limit?: number
  offset?: number
  // conv（对话短 id，cv-…）：按 id 取那一个对话（越权 / 不存在都是 404）。
  conv?: string
  // project：按项目收窄（两端任一属于该项目即算，与页面的本地过滤同一口径）。
  project?: string
}

export function listMailConversations(opts: ListMailConversationsOpts = {}): Promise<MailConversationsResp> {
  const params = new URLSearchParams()
  if (opts.box) params.set('box', opts.box)
  if (opts.limit) params.set('limit', String(opts.limit))
  if (opts.offset) params.set('offset', String(opts.offset))
  if (opts.conv) params.set('conv', opts.conv)
  if (opts.project) params.set('project', opts.project)
  const qs = params.toString()
  return request<MailConversationsResp>(`/v1/mail/conversations${qs ? `?${qs}` : ''}`)
}

export function getMail(id: number): Promise<MailMessage> {
  return request<MailMessage>(`/v1/mail/${id}`)
}

// 发信：to 是 session:<sid> / job:<id> / topic:<关键词> / path:<子路径> / caller。
// 没有唯一命中时服务端把信存成「待指派」并在回答里带 candidates（held=true）。
export function sendMail(body: { to: string | string[]; body: string; urgent?: boolean; project?: string }): Promise<MailSendResp> {
  return request<MailSendResp>('/v1/mail', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
  })
}

// 投递预览（写信框）：同一个 POST /v1/mail，带 dry_run——服务端按与真发一致的口径解析收件人
// （权限过滤、上限、each: 选择器），但不写任何信件、不占广播限流。
export function previewMail(body: {
  to: string | string[]
  body: string
  project?: string
}): Promise<MailPreviewResp> {
  return request<MailPreviewResp>('/v1/mail', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ ...body, dry_run: true }),
  })
}

// 回复：挂回同一对话串，送回原发件方地址。
export function replyMail(id: number, body: { body: string; urgent?: boolean }): Promise<MailSendResp> {
  return request<MailSendResp>(`/v1/mail/${id}/reply`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
  })
}

// 收件方读信 = 送达（state delivered + read_at）；只是发件方时原样返回。
export function ackMail(id: number, done?: boolean): Promise<MailMessage> {
  return request<MailMessage>(`/v1/mail/${id}/ack`, done == null ? { method: 'POST' } : {
    method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ done }),
  })
}

// 撤回一封还没送达的信（已送达是 409）。
export function cancelMail(id: number): Promise<MailMessage> {
  return request<MailMessage>(`/v1/mail/${id}/cancel`, { method: 'POST' })
}

// 改投一封待指派信件到新地址（等于重新发一次，旧的那封被撤回）。
export function readdressMail(id: number, body: { to: string; project?: string }): Promise<MailSendResp> {
  return request<MailSendResp>(`/v1/mail/${id}/readdress`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
  })
}

// 收件 agent（`agent:<名字>`）：配置的名字与当前常驻会话。
export function listMailAgents(): Promise<MailAgentsResp> {
  return request<MailAgentsResp>('/v1/mail/agents')
}

// 手动结束某个 agent 的常驻会话（没有常驻会话时是 404）。
export function endMailAgent(name: string, project = ''): Promise<{ name: string; project?: string; job_id?: string; status: string }> {
  const qs = project ? `?project=${encodeURIComponent(project)}` : ''
  return request(`/v1/mail/agents/${encodeURIComponent(name)}/end${qs}`, { method: 'POST' })
}

// plan 推进记录（设计 2026-11-16 §1，计划 R4 / R7 / R12）。
//
// 开关：PUT 开启（或改预算）、DELETE 关闭、GET 读状态；三个入口答复的是同一份状态。
// level 只有 'record'（assist / auto 由服务端 400 拒绝并说明「后续版本」），省略 = record。
// 预算三项 0 = 不限，按整个 plan 自开启起算。写入口要 plan 的 owner 或 plan.manage.others
// （与 pause / attach 同一条规则），读入口与 GET /v1/plans/{id} 一样是公开的。
export function getPlanDriver(id: string): Promise<PlanDriverStatus> {
  return request<PlanDriverStatus>(`/v1/plans/${encodeURIComponent(id)}/driver`)
}

export function putPlanDriver(
  id: string,
  body: { level?: string; budget?: PlanDriverBudget },
): Promise<PlanDriverStatus> {
  return request<PlanDriverStatus>(`/v1/plans/${encodeURIComponent(id)}/driver`, {
    method: 'PUT',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
  })
}

export function deletePlanDriver(id: string): Promise<PlanDriverStatus> {
  return request<PlanDriverStatus>(`/v1/plans/${encodeURIComponent(id)}/driver`, { method: 'DELETE' })
}

// 一致率：记录的动作与实际发生的处理对比（按动作 / 按规则）。读取会顺带把能观察的动作结掉，
// 只动 driver 自己的动作日志，不改 plan / todo / job。
export function getPlanDriverReport(id: string): Promise<PlanDriverReport> {
  return request<PlanDriverReport>(`/v1/plans/${encodeURIComponent(id)}/driver/report`)
}

// job 诊断（R10）：终止原因、续跑链与首错、阶段时间线、证据 / 未知 / 下一步。只读推导，
// 不重跑任何东西；服务端按请求语言给出标签与建议文案。
export function getJobDiagnosis(id: string): Promise<JobDiagnosis> {
  return request<JobDiagnosis>(`/v1/jobs/${encodeURIComponent(id)}/diagnosis`)
}

// ---- 访客对话（本方侧 /v1/guest-groups*，设计 2026-12-09-guest-chat-design.md）----
//
// 这些接口只认「建组人（或 root）的 user token」：job 凭据一律 403。邀请链接只出现在
// openGuestGroup / resetGuestInvite 的响应里一次，页面不把它发给别处（不进 URL / 存储）。

const guestGroupPath = (id: string): string => `/v1/guest-groups/${encodeURIComponent(id)}`

export function listGuestGroups(): Promise<GuestGroupsResp> {
  return request<GuestGroupsResp>('/v1/guest-groups')
}

export function getGuestGroup(id: string): Promise<GuestGroupShowResp> {
  return request<GuestGroupShowResp>(guestGroupPath(id))
}

export function openGuestGroup(body: GuestOpenReq): Promise<GuestOpenResp> {
  return request<GuestOpenResp>('/v1/guest-groups', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
  })
}

// GuestMessagesQuery：member 是成员 id 或名字（空 = 全部成员）；wait 给秒数即为长轮询。
export interface GuestMessagesQuery {
  member?: string
  after?: number
  wait?: number
  unread?: boolean
}

export function listGuestMessages(id: string, q: GuestMessagesQuery = {}): Promise<GuestMessagesResp> {
  const query = new URLSearchParams()
  if (q.member) query.set('member', q.member)
  if (q.after && q.after > 0) query.set('after', String(q.after))
  if (q.wait && q.wait > 0) query.set('wait', String(q.wait))
  if (q.unread) query.set('unread', '1')
  const qs = query.toString()
  return request<GuestMessagesResp>(`${guestGroupPath(id)}/messages${qs ? `?${qs}` : ''}`)
}

// replyGuestGroup：files 是先经 uploadGuestFile 上传拿到的文件 id。服务端在出站正文或附件
// 命中秘密规则时 422（错误体带 rules[]），页面只显示规则名、不回显内容。
export function replyGuestGroup(id: string, body: { member: string; text: string; files?: string[] }): Promise<GuestReplyResp> {
  return request<GuestReplyResp>(`${guestGroupPath(id)}/reply`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
  })
}

// uploadGuestFile 传一个附件（原始字节 + ?name=），返回可挂到回复上的 FileRef。
export function uploadGuestFile(id: string, member: string, file: Blob, name: string): Promise<GuestFileRef> {
  const query = new URLSearchParams({ member, name })
  return request<GuestFileRef>(`${guestGroupPath(id)}/files?${query.toString()}`, {
    method: 'POST',
    body: file,
  })
}

// fetchGuestFile 取附件字节：下载要带 Authorization，所以不能把裸 URL 给 <a href>。
export async function fetchGuestFile(id: string, fileId: string): Promise<Blob> {
  const res = await send(`${guestGroupPath(id)}/files/${encodeURIComponent(fileId)}`)
  return res.blob()
}

// markGuestRead 把某个成员（或全部）的入站消息标为已读，upTo 为 0 表示全部。
export function markGuestRead(id: string, member?: string, upTo = 0): Promise<{ marked: number }> {
  return request<{ marked: number }>(`${guestGroupPath(id)}/read`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ member: member ?? '', up_to: upTo }),
  })
}

export function renewGuestGroup(id: string, ttl: string): Promise<GuestGroupView> {
  return request<GuestGroupView>(`${guestGroupPath(id)}/renew`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ ttl }),
  })
}

export function rebindGuestGroup(id: string, session: string): Promise<GuestGroupView> {
  return request<GuestGroupView>(`${guestGroupPath(id)}/rebind`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ session }),
  })
}

export function resetGuestInvite(id: string): Promise<GuestInviteResp> {
  return request<GuestInviteResp>(`${guestGroupPath(id)}/reset-invite`, { method: 'POST' })
}

export function closeGuestGroup(id: string, reason = ''): Promise<{ closed: boolean }> {
  return request<{ closed: boolean }>(`${guestGroupPath(id)}/close`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ reason }),
  })
}

export function deleteGuestGroup(id: string): Promise<{ deleted: boolean }> {
  return request<{ deleted: boolean }>(guestGroupPath(id), { method: 'DELETE' })
}

export function kickGuestMember(id: string, member: string): Promise<{ kicked: string }> {
  return request<{ kicked: string }>(`${guestGroupPath(id)}/members/${encodeURIComponent(member)}/kick`, { method: 'POST' })
}
