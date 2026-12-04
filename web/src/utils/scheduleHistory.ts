// 定时任务运行历史的展示模型（设计 2026-12-04 §R3 第 4 点）：GET /v1/schedules/{id}/events
// 返回的是这个调度自己作用域的事件（最新在前），一行一轮。跳过的轮次（含 agent 自己报的
// skip）灰显、可展开理由——用于抽查模型有没有滥用 skip；没报回执的那几轮也在这里出现。
// 纯函数，组件只负责取数与渲染。
import type { JobEvent } from '../api/types'
import { eventDetailText, eventLabel } from './eventMeta'

export interface ScheduleHistoryRow {
  seq: number
  // Unix 秒
  at: number
  type: string
  label: string
  // detail_json 解析后的一行摘要（可能为空）
  detail: string
  // 这一行对应的 job：跳过的轮次在 job_id，暂停 / 无回执在 last_job_id；没有则空串
  jobId: string
  // 本轮被跳过（事件本身或 agent 自己报的 skip）：灰显
  skipped: boolean
}

function parseDetail(raw: string | undefined): Record<string, unknown> {
  if (!raw) return {}
  try {
    return JSON.parse(raw) as Record<string, unknown>
  } catch {
    return {}
  }
}

// scheduleHistoryRows 把事件流换成历史行；输入为空 / 缺字段时给空数组，页面据此显示空状态。
export function scheduleHistoryRows(events: readonly JobEvent[] | null | undefined): ScheduleHistoryRow[] {
  return (events ?? []).map((ev) => {
    const d = parseDetail(ev.detail)
    return {
      seq: Number(ev.seq ?? 0),
      at: Number(ev.at ?? 0),
      type: ev.type ?? '',
      label: eventLabel(ev.type ?? ''),
      detail: eventDetailText(ev),
      jobId: String(d.job_id ?? d.last_job_id ?? ''),
      skipped: ev.type === 'schedule.run_skipped',
    }
  })
}
