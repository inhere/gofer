// 高危配置页的纯函数（配置入库 P3 T12，设计 docs/design/2026-11-03-config-into-db-design.md
// §路由 /v1/config/exec/*）。
//
// 服务端只收 `{"value": <JSON>}`，所以编辑框里一律是 JSON 文本（不是 YAML）；读视图里的
// `***` 是打码占位符，服务端见到它就保留库里原来的值——所以解析与回发都不做任何替换，
// 原样发回去就是「这条秘密不改」。这两个函数因此就是「显示 → 编辑 → 提交」的全部取值逻辑，
// 单独测。

// valueText 是编辑框里的初始文本：读视图的值（已打码）按 JSON 渲染。
export function valueText(value: unknown): string {
  return JSON.stringify(value ?? null, null, 2)
}

// ParsedValue 是编辑框文本的解析结果；空文本与坏 JSON 都算失败（服务端把空值当「没给值」，
// 在这里先拦住，错误就落在编辑框上而不是请求上）。
export type ParsedValue = { ok: true; value: unknown } | { ok: false }

export function parseValueText(text: string): ParsedValue {
  const trimmed = text.trim()
  if (trimmed === '') {
    return { ok: false }
  }
  try {
    return { ok: true, value: JSON.parse(trimmed) }
  } catch {
    return { ok: false }
  }
}

// maskedCount 数一个值里有几个 `***`：保存前提示「这些打码值会原样保留」，操作人才能分清
// 「我把秘密删了」和「我没动它」。
export function maskedCount(value: unknown): number {
  if (typeof value === 'string') {
    return value === '***' ? 1 : 0
  }
  if (Array.isArray(value)) {
    return value.reduce((n: number, v) => n + maskedCount(v), 0)
  }
  if (value && typeof value === 'object') {
    return Object.values(value as Record<string, unknown>).reduce((n: number, v) => n + maskedCount(v), 0)
  }
  return 0
}

// restartLabelKey 选一条条目要显示的标记：库里已改、等重启的优先（那是「事实」），其次是
// 这一类写入会被暂存（restart）的说明。
export function restartLabelKey(item: { pending_restart?: boolean; restart?: boolean }): string {
  if (item.pending_restart) {
    return 'settings.configExec.pendingRestart'
  }
  if (item.restart) {
    return 'settings.configExec.restartClass'
  }
  return ''
}
