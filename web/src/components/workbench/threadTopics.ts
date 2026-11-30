// 工作台侧栏每行的会话主题：线程投影（GET /v1/workbench/threads）里没有主题，但线程 id 上带着
// 会话 id（s: / r: 前缀），所以由页面已经拿到的会话数据（GET /v1/sessions）按会话 id 补，
// 不新增接口、不改后端。显示规则复用 utils/sessionTopic 的 topicDisplay（推断来的主题灰显）。
// 纯函数 + 一个取数 composable，便于单测。
import { ref, type Ref } from 'vue'
import type { AgentSession } from '../../api/types'
import { listAgentSessions } from '../../api/client'
import { topicDisplay, type TopicDisplay } from '../../utils/sessionTopic'
import { useLiveTopic } from '../../utils/useLiveTopic'
import { sessionIDOfThread } from './seatRoster'

// SessionTopic 是主题那一行要读的两列（topicDisplay 只读这两个字段）。
export type SessionTopic = Pick<AgentSession, 'topic' | 'topic_source'>

// 一次要多少条会话：与常驻名册的 seatTopics 同一个量级（会话总量不大，一次拉全）。
export const TOPIC_SESSION_LIMIT = 300

// threadTopicOf：这一行的主题怎么显示。没有主题（job 线程、查不到会话、会话也没主题）时
// text 为空串，调用方就不渲染那一行——行高与以前一致。
export function threadTopicOf(
  threadID: string,
  topics: Readonly<Record<string, SessionTopic>> | undefined,
): TopicDisplay {
  const sid = sessionIDOfThread(threadID)
  const session = sid ? topics?.[sid] : undefined
  return topicDisplay(session ?? {})
}

// threadTopicsOf：会话列表 → 会话 id 的主题表。只收真正有主题的会话（空主题不进表），
// 于是「没有主题」与「查不到这个会话」在显示上走同一条路。
export function threadTopicsOf(
  sessions: readonly (SessionTopic & Pick<AgentSession, 'session_id'>)[],
): Record<string, SessionTopic> {
  const out: Record<string, SessionTopic> = {}
  for (const session of sessions) {
    if (!(session.topic ?? '').trim()) continue
    out[session.session_id] = { topic: session.topic, topic_source: session.topic_source }
  }
  return out
}

// useThreadTopics：页面的主题来源（会话列表随 sessions 推送重拉）。拉不到就保持上一帧，
// 侧栏回到「没有主题」的行，不影响列表本身。
export function useThreadTopics(): Ref<Record<string, SessionTopic>> {
  const topics = ref<Record<string, SessionTopic>>({})
  let seq = 0
  async function refresh(): Promise<void> {
    const mine = ++seq
    try {
      const resp = await listAgentSessions({ all: true, limit: TOPIC_SESSION_LIMIT })
      // 后发的请求先回来：旧结论不要
      if (mine !== seq) return
      topics.value = threadTopicsOf(resp.sessions ?? [])
    } catch {
      // 主题是附加信息：拉不到就不显示主题那一行
    }
  }
  useLiveTopic('sessions', { initial: true, fetch: refresh })
  return topics
}
