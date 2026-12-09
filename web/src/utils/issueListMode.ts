// issue 列表的「全部项目」模式（设计 2026-12-09 §0.4）：选它时列表来自 GET /v1/issues
// （跨仓库，上限 200），不再是某个仓库的完整列表。模式判断、请求参数与截断提示放在这里，
// 页面只负责渲染。
export const ALL_TRACKERS = 'all'

// GET /v1/issues 的单次上限（服务端 issueListMax）。
export const ALL_ISSUES_LIMIT = 200

// resolveIssueListMode 把选择器的值拆成「是否全部项目」与「仓库 id」。
export function resolveIssueListMode(value: string): { all: boolean; trackerId: string } {
  return value === ALL_TRACKERS ? { all: true, trackerId: '' } : { all: false, trackerId: value }
}

// pickTracker 决定仓库列表加载完后选哪个：显式选的「全部项目」保持不动，仍存在的仓库保持，
// 否则回落到最近同步的那个。
export function pickTracker(current: string, trackerIds: string[], recent: string): string {
  if (current === ALL_TRACKERS) return ALL_TRACKERS
  if (current && trackerIds.includes(current)) return current
  return recent
}

// allIssuesQuery 是「全部项目」发给服务端的参数：只透传关键词与上限；状态 / 类型 / 标签仍在
// 前端筛（服务端的这几个参数只认单值，与页面的多选语义不同）。
export function allIssuesQuery(keyword: string): { q?: string; limit: number } {
  const trimmed = keyword.trim()
  return { ...(trimmed ? { q: trimmed } : {}), limit: ALL_ISSUES_LIMIT }
}

// truncationNote 说清「共 N 条，显示前 M 条」；没被截断时为 truncated=false。
export function truncationNote(total: number, shown: number): { truncated: boolean; total: number; shown: number } {
  return { truncated: total > shown, total, shown }
}
