// 后台 agent 只读状态与手动重置接口（GET /v1/background-agents、POST /v1/background-agents/{kind}/session/reset）。
// 与 internal/bgagent/view.go 对齐；只读需 settings.read，新开会话需 settings.write，带项目上限的调用方一律 403。
import { request } from './client'

export interface BackgroundAgentUsage {
  input_tokens?: number
  output_tokens?: number
  cache_read_tokens?: number
  cache_write_tokens?: number
  total_tokens?: number
  cost_usd?: number
  context_used_tokens?: number
  context_limit_tokens?: number
}

export interface BackgroundAgentSession {
  id: string
  last_job_id?: string
  agent?: string
  project?: string
  work_dir?: string
  model?: string
  runs: number
  created_at: number
  last_used_at: number
  context_used_tokens: number | null
  context_limit_tokens: number | null
  context_ratio: number | null
  rotation_reason?: string
  last_usage: BackgroundAgentUsage | null
}

export interface BackgroundAgentToday {
  runs: number
  blocked: number
  input_tokens: number
  output_tokens: number
  total_tokens: number
  cost_usd: number
  usage_runs: number
  last_status?: string
  last_error?: string
  last_job_id?: string
  last_at?: number
}

export interface BackgroundAgentPolicy {
  max_runs: number
  max_context_ratio: number
  max_age_sec: number
}

export interface BackgroundAgentKind {
  kind: string
  enabled?: boolean
  agent?: string
  model?: string
  sessions: BackgroundAgentSession[]
  today: BackgroundAgentToday
  policy: BackgroundAgentPolicy
}

export interface BackgroundAgentsView {
  version: number
  kinds: BackgroundAgentKind[]
}

export interface BackgroundAgentResetResp {
  version: number
  reset: number
  kind: BackgroundAgentKind
}

export function getBackgroundAgents(): Promise<BackgroundAgentsView> {
  return request<BackgroundAgentsView>('/v1/background-agents')
}

export function resetBackgroundAgentSession(kind: string): Promise<BackgroundAgentResetResp> {
  return request<BackgroundAgentResetResp>(
    `/v1/background-agents/${encodeURIComponent(kind)}/session/reset`,
    { method: 'POST' },
  )
}
