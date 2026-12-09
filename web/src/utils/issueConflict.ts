// GET /v1/issues/{id} 在「同一个 id 存在于多个仓库」时返回 409，detail 是
// `issue id exists in several repos; pass tracker_id: <a>, <b>`。这里把它拆成仓库列表，
// 让详情页让用户选；解析不出来（服务端换了说法）返回空数组，调用方显示原始错误。
const MARKER = 'pass tracker_id:'

export function parseIssueConflict(message: string): string[] {
  if (!message) return []
  const at = message.indexOf(MARKER)
  if (at < 0) return []
  return message
    .slice(at + MARKER.length)
    .split(/[,;]\s*/)
    .map((value) => value.trim())
    .filter(Boolean)
}
