// 调用方改动审计行的差异摘要（设置 → 用户 → 改动审计）：后端写入的改前 / 改后值是一整段
// 文本（internal/core/callers.go 的 callerAuditValue：`name="…" hint="…" ceiling_yaml="…"
// limits_json="…" disabled=false`），整段带转义地摆在列表里看不出改了什么。这里只做显示：
// 两端都能解析成对象时逐字段比较（ceiling_yaml / limits_json 这种字段本身就装着 YAML / JSON
// 文档，再往里展开一层），解析不了就交给页面显示原文。
//
// 纯函数，组件只负责渲染。
import { load as loadYaml } from 'js-yaml'

export type AuditDiffKind = 'changed' | 'added' | 'removed'

export interface AuditDiffLine {
  // 字段路径；展开过的嵌套字段用点号（`ceiling_yaml.projects`）。
  field: string
  kind: AuditDiffKind
  // 新增行的 before、删除行的 after 为空串（页面按 kind 决定显示哪一半）。
  before: string
  after: string
}

export interface AuditDiffResult {
  // ok=false 表示至少一端解析不出来：页面照旧显示原文。
  ok: boolean
  lines: AuditDiffLine[]
}

// isPlainObject 只认「键值对」对象：数组是叶子值，Date 之类不会出现在审计值里。
function isPlainObject(v: unknown): v is Record<string, unknown> {
  return typeof v === 'object' && v !== null && !Array.isArray(v)
}

// renderValue 把一个叶子值显示成一行文本：数组用逗号连起来（上限的四个 glob 列表就是这样
// 读起来最顺），对象退回 JSON。
function renderValue(v: unknown): string {
  if (v === null || v === undefined) return ''
  if (Array.isArray(v)) return v.length === 0 ? '[]' : v.map((x) => renderValue(x)).join(', ')
  if (isPlainObject(v)) return JSON.stringify(v)
  return String(v)
}

// readQuoted 读一个 Go %q 风格的带引号字符串（"…"，反斜杠转义），返回解码结果与下一个位置。
function readQuoted(text: string, start: number): { value: string; next: number } | null {
  let out = ''
  let i = start + 1 // 跳过开引号
  while (i < text.length) {
    const ch = text[i]
    if (ch === '"') return { value: out, next: i + 1 }
    if (ch !== '\\') {
      out += ch
      i++
      continue
    }
    const esc = text[i + 1]
    if (esc === undefined) return null
    switch (esc) {
      case 'n':
        out += '\n'
        break
      case 't':
        out += '\t'
        break
      case 'r':
        out += '\r'
        break
      case '"':
      case '\\':
      case '/':
        out += esc
        break
      case 'b':
        out += '\b'
        break
      case 'f':
        out += '\f'
        break
      case 'u': {
        const hex = text.slice(i + 2, i + 6)
        if (!/^[0-9a-fA-F]{4}$/.test(hex)) return null
        out += String.fromCharCode(parseInt(hex, 16))
        i += 4
        break
      }
      case 'x': {
        const hex = text.slice(i + 2, i + 4)
        if (!/^[0-9a-fA-F]{2}$/.test(hex)) return null
        out += String.fromCharCode(parseInt(hex, 16))
        i += 2
        break
      }
      default:
        return null
    }
    i += 2
  }
  return null // 引号没收口
}

const KEY_CHAR = /[A-Za-z0-9_.\-]/

// parseAuditText 解析 `key=value` 形式的审计值。值要么是带引号的字符串，要么是一个裸词；
// 每一段都必须认得，认不得就整段放弃（宁可显示原文，也不猜）。
function parseAuditText(text: string): Record<string, unknown> | null {
  const out: Record<string, unknown> = {}
  let i = 0
  while (i < text.length) {
    while (i < text.length && /\s/.test(text[i])) i++
    if (i >= text.length) break
    const keyStart = i
    while (i < text.length && KEY_CHAR.test(text[i])) i++
    if (i === keyStart || text[i] !== '=') return null
    const key = text.slice(keyStart, i)
    i++ // 跳过 '='
    if (text[i] === '"') {
      const q = readQuoted(text, i)
      if (!q) return null
      out[key] = q.value
      i = q.next
      continue
    }
    const valStart = i
    while (i < text.length && !/\s/.test(text[i])) i++
    if (i === valStart) return null
    out[key] = text.slice(valStart, i)
  }
  return Object.keys(out).length > 0 ? out : null
}

// parseAuditValue 把一端（改前或改后）解析成字段表：先按整段 JSON 对象认（`{"a":1}`），
// 再按审计行的 `key=value` 文本认。空值与两样都不像的值返回 null。
export function parseAuditValue(text: string | undefined): Record<string, unknown> | null {
  const raw = (text ?? '').trim()
  if (raw === '') return null
  if (raw.startsWith('{')) {
    try {
      const j: unknown = JSON.parse(raw)
      if (isPlainObject(j)) return j
    } catch {
      // 不是 JSON：往下按文本认
    }
  }
  return parseAuditText(raw)
}

// decodeDoc 试著把字符串字段解码成对象：先 JSON，再 YAML（ceiling_yaml 存的是 YAML，
// limits_json 存的是 JSON，两边都试省得按字段名写死）。解出来不是对象就当普通字符串。
function decodeDoc(value: unknown): Record<string, unknown> | null {
  if (isPlainObject(value)) return value
  if (typeof value !== 'string') return null
  const raw = value.trim()
  if (!raw) return null
  try {
    const j: unknown = JSON.parse(raw)
    if (isPlainObject(j)) return j
  } catch {
    // 不是 JSON：按 YAML 试
  }
  try {
    const y: unknown = loadYaml(raw)
    if (isPlainObject(y)) return y
  } catch {
    // 不是 YAML：当普通字符串
  }
  return null
}

// flattenDoc 把嵌套对象摊平成 `a.b` 形式的路径表；数组与标量是叶子。
function flattenDoc(value: unknown, prefix: string, out: Map<string, string>): void {
  if (isPlainObject(value)) {
    const keys = Object.keys(value)
    if (keys.length === 0) {
      out.set(prefix, '{}')
      return
    }
    for (const k of keys) flattenDoc(value[k], prefix ? `${prefix}.${k}` : k, out)
    return
  }
  out.set(prefix, renderValue(value))
}

// flatFields 把一端的字段表摊平，装着文档的字段往里展开一层。
function flatFields(fields: Record<string, unknown>): Map<string, string> {
  const out = new Map<string, string>()
  for (const [key, value] of Object.entries(fields)) {
    const doc = decodeDoc(value)
    if (doc) flattenDoc(doc, key, out)
    else out.set(key, renderValue(value))
  }
  return out
}

// auditDiff 比较一条审计行的改前 / 改后值，只留变化的字段。两端都解析成功时 ok=true
// （lines 为空表示看不出差异）；任何一端解析失败就 ok=false，页面显示原文。
export function auditDiff(before: string | undefined, after: string | undefined): AuditDiffResult {
  const b = parseAuditValue(before)
  const a = parseAuditValue(after)
  if (!b || !a) return { ok: false, lines: [] }
  const bf = flatFields(b)
  const af = flatFields(a)
  const lines: AuditDiffLine[] = []
  // 顺序按改前的字段顺序，新增的接在后面：同一份审计行每次渲染都同一顺序。
  for (const [field, bv] of bf) {
    if (!af.has(field)) {
      lines.push({ field, kind: 'removed', before: bv, after: '' })
      continue
    }
    const av = af.get(field) ?? ''
    if (av !== bv) lines.push({ field, kind: 'changed', before: bv, after: av })
  }
  for (const [field, av] of af) {
    if (!bf.has(field)) lines.push({ field, kind: 'added', before: '', after: av })
  }
  return { ok: true, lines }
}
