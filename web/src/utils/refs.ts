// 文本里的引用（`@job-…`、`@issue:xyz`）识别。
//
// 两个渲染组件共用本文件：DocLinkText（计划描述、todo 标题、issue 备注 / 评论）与
// MarkdownBlock（todo 备注、会话 / 记忆 / 验收等 markdown 内容）。结构与 utils/docPath.ts 的
// findDocPaths 一致（带位置的片段），便于两者合并切片。
//
// 文法以服务端 internal/refs/refs.go 为准，另加 dec- 与 w-<10hex>；issue / session / memory
// 必须带类型（issue 的值可以是任意仓库前缀，服务端只认 gofer- 见 web-console 参考文档）。

export type RefType = 'job' | 'plan' | 'wf' | 'todo' | 'dec' | 'work' | 'flow' | 'issue' | 'session' | 'memory'

export interface RefMatch {
  start: number
  end: number
  type: RefType
  value: string
}

const REF_TYPES = ['job', 'plan', 'wf', 'todo', 'dec', 'work', 'flow', 'issue', 'session', 'memory'] as const

// 候选：`@` 后面一串可能属于引用的字符；是否算引用由带类型 / 省类型两套规则定。
const CANDIDATE_RE = /@([A-Za-z0-9._:/-]+)/g

// 带类型写法：`@<类型>:<值>`。
const TYPED_RE = /^(job|plan|wf|todo|dec|work|flow|issue|session|memory):(.+)$/

// `@` 前一个字符是邮箱本地部分的字符时不算引用（a@b.com、user+tag@b.com）。
const EMAIL_BEFORE = /[A-Za-z0-9._%+-]/

// 省类型时认的形态：前缀已经能说明类型的 id。
const UNTYPED: Array<{ type: RefType; re: RegExp }> = [
  { type: 'job', re: /^job-(?:\d{10}-[0-9a-f]{6}|\d{8}-\d{6}-[A-Za-z0-9]{8})$/i },
  { type: 'plan', re: /^plan-[A-Za-z0-9_-]+$/ },
  { type: 'wf', re: /^wf-[A-Za-z0-9_-]+$/ },
  { type: 'todo', re: /^todo-[A-Za-z0-9_-]+$/ },
  { type: 'dec', re: /^dec-[A-Za-z0-9_-]+$/ },
  // w- 也是 worker 名的常用前缀（w-docker-claude），所以只认恰好 10 位十六进制。
  { type: 'work', re: /^w-[0-9a-f]{10}$/i },
]

// 紧跟在引用后面、不属于值的标点（`见 @plan-x.`、`(@job-y;` 里的句读）。
const TRAILING = /[.,;:]+$/

function candidateAt(text: string, index: number, token: string): RefMatch | null {
  if (index > 0 && EMAIL_BEFORE.test(text[index - 1])) return null
  const typed = TYPED_RE.exec(token)
  if (typed) {
    const value = typed[2].replace(TRAILING, '')
    if (!value) return null
    return { start: index, end: index + 1 + typed[1].length + 1 + value.length, type: typed[1] as RefType, value }
  }
  const value = token.replace(TRAILING, '')
  for (const rule of UNTYPED) {
    if (!rule.re.test(value)) continue
    return { start: index, end: index + 1 + value.length, type: rule.type, value }
  }
  return null
}

// findRefs 返回文本里所有引用片段（按位置升序、互不重叠）。
export function findRefs(text: string): RefMatch[] {
  if (!text || !text.includes('@')) return []
  const out: RefMatch[] = []
  for (const match of text.matchAll(CANDIDATE_RE)) {
    const token = match[1]
    if (!token) continue
    const found = candidateAt(text, match.index ?? 0, token)
    if (!found) continue
    if (out.length && found.start < out[out.length - 1].end) continue
    out.push(found)
  }
  return out
}

// refRoute 是解析页地址（路由 /ref/:type/:value(.*)）。返回路径字符串而不是命名路由：
// SSR 单测的路由表不必注册 ref；值逐段编码（`/` 保留，其余编码）。
export function refRoute(m: { type: RefType; value: string }): string {
  const value = m.value
    .split('/')
    .map((part) => encodeURIComponent(part))
    .join('/')
  return `/ref/${encodeURIComponent(m.type)}/${value}`
}

// refTarget 是引用最终要去的页面地址；null 表示没有直接地址（todo 要先查所属计划，
// 未知类型同样为 null）。
export function refTarget(type: string, value: string): string | null {
  const id = encodeURIComponent(value)
  switch (type) {
    case 'job':
      return `/jobs/${id}`
    case 'plan':
      return `/plans/${id}`
    case 'wf':
      return `/workflows/${id}`
    case 'work':
    case 'flow':
      return `/flows/${id}`
    case 'issue':
      return `/issues/${id}`
    case 'session':
      return `/sessions?sid=${id}`
    case 'memory':
      return `/memory?memory=${id}&memory_scope=all`
    // 决策没有详情页：落到今天页并提示（设计待确认 2）。
    case 'dec':
      return '/today?notice=dec-no-detail'
    default:
      return null
  }
}

export function isRefType(value: string): value is RefType {
  return (REF_TYPES as readonly string[]).includes(value)
}

// stripForgedRefLinks 去掉消毒后 HTML 里已有的 data-ref-link 属性：内容是可信度不一的 agent
// 产出，自己写一个带这个属性的 <a> 就会被点击处理当成引用链接。只处理标签内部，正文里出现
// 的同名字样不动。返回字符串，没有 DOM 的单测也能验证。
const REF_LINK_ATTR = /\s+data-ref-link(?:\s*=\s*(?:"[^"]*"|'[^']*'|[^\s>]+))?/gi

export function stripForgedRefLinks(html: string): string {
  return html.replace(/<[a-z][^>]*>/gi, (tag) => tag.replace(REF_LINK_ATTR, ''))
}
