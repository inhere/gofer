import type { RouteLocationRaw } from 'vue-router'

export interface DocRef {
  path: string
  line?: number
  anchor?: string
}

export interface DocContext {
  projectKey: string
  base?: string
  worktreeBranch?: string
  path?: string
  // 工作项上下文（阅读页从流程条打开时带 work=<id>）：文档里的链接带上它，批注继续挂
  // 同一个工作项的评审轮次。
  work?: string
}

export function parseDocRef(raw: string): DocRef | null {
  const value = raw.trim().replace(/^`+|`+$/g, '')
  if (!value || value.includes('://') || value.includes('\\') || value.startsWith('/') || value.startsWith('~')) {
    return null
  }
  const hash = value.indexOf('#')
  const beforeAnchor = hash >= 0 ? value.slice(0, hash) : value
  const anchor = hash >= 0 ? value.slice(hash + 1) : undefined
  const lineMatch = beforeAnchor.match(/:(\d+)$/)
  const path = (lineMatch ? beforeAnchor.slice(0, -lineMatch[0].length) : beforeAnchor)
  if (!path || (anchor !== undefined && !anchor)) return null
  return { path, ...(lineMatch ? { line: Number(lineMatch[1]) } : {}), ...(anchor ? { anchor } : {}) }
}

export function normalizeDocBase(base: string | undefined): string | undefined {
  if (!base || base.includes('\\')) return undefined
  const value = base
  if (!value || value === '.') return undefined
  if (value.startsWith('/') || /^[A-Za-z]:\//.test(value) || value.includes(':')) return undefined
  const parts = value.split('/')
  if (parts.some((part) => !part || part === '.' || part === '..' || part.startsWith('.'))) return undefined
  return value
}

// 计划级文本（计划描述、交接说明）里的 docs/... 路径按哪个目录解析：项目根常常是个工作
// 空间，仓库在它的子目录里，描述里写的是仓库内路径。①描述里显式写了「仓库 <目录>」/
// 「repo <目录>」就用它；②所有带 cwd 的待办一致时才用那个 cwd；③都没有回落项目根。
// 两种来源都要过 normalizeDocBase：取不合法（..、绝对路径、反斜杠等）就当没写。
const REPO_DIR_RE = /(?:^|[^A-Za-z0-9_-])(?:仓库|repo)\s+([^\s；;，,]+)(?=[\s；;，,]|$)/i

export function planDocBase(description: string | undefined, todos: Array<{ cwd?: string }> | undefined): string | undefined {
  const named = REPO_DIR_RE.exec(description ?? '')
  if (named) {
    const base = normalizeDocBase(named[1])
    if (base) return base
  }
  const cwds = Array.from(new Set((todos ?? []).map((todo) => (todo.cwd ?? '').trim()).filter(Boolean)))
  if (cwds.length === 1) return normalizeDocBase(cwds[0])
  return undefined
}

export function projectRelativeBase(cwd: string, roots: string[]): string | undefined {
  const normalizedCwd = cwd.replace(/\\/g, '/').replace(/\/+$/, '')
  if (!normalizedCwd) return undefined
  for (const root of roots) {
    const normalizedRoot = root.replace(/\\/g, '/').replace(/\/+$/, '') || '/'
    const windowsPath = /^[A-Za-z]:\//.test(normalizedRoot) || /^[A-Za-z]:\//.test(normalizedCwd)
    const comparableCwd = windowsPath ? normalizedCwd.toLowerCase() : normalizedCwd
    const comparableRoot = windowsPath ? normalizedRoot.toLowerCase() : normalizedRoot
    if (comparableCwd === comparableRoot) return undefined
    const prefix = comparableRoot === '/' ? '/' : `${comparableRoot}/`
    if (!comparableCwd.startsWith(prefix)) continue
    const relative = normalizedCwd.slice(normalizedRoot === '/' ? 1 : normalizedRoot.length + 1)
    return normalizeDocBase(relative)
  }
  return undefined
}

export function isDocPath(path: string): boolean {
  const ref = parseDocRef(path)
  if (!ref || /\s/.test(path) || ref.path.includes(':')) return false
  const parts = ref.path.split('/')
  if (parts.some((part) => !part || part === '..' || part.startsWith('.'))) return false
  return /\.(?:md|markdown)$/i.test(ref.path)
}

export function findDocPaths(text: string): Array<DocRef & { start: number; end: number }> {
  const out: Array<DocRef & { start: number; end: number }> = []
  const tokenRe = /(?<![A-Za-z0-9_./~:-])(?:[A-Za-z0-9_-]+\/)*[A-Za-z0-9_.-]+\.(?:md|markdown)(?::\d+|#[^\s`"'()[\]{}<>，。；：！？、]*)?/gi
  for (const match of text.matchAll(tokenRe)) {
    const token = match[0]
    const ref = parseDocRef(token)
    if (!ref || !isDocPath(token)) continue
    const start = match.index ?? 0
    out.push({ ...ref, start, end: start + token.length })
  }
  return out
}

export function resolveDocHref(fromDir: string, href: string): string | null {
  if (!href || href.startsWith('#') || href.includes('://') || href.startsWith('/') || href.startsWith('~')) return null
  const ref = parseDocRef(href)
  if (!ref || /\s/.test(href) || ref.path.includes(':') || ref.path.split('/').some((part) => part.startsWith('.') && part !== '..') || !/\.(?:md|markdown)$/i.test(ref.path)) return null
  const segments = [...(fromDir ? fromDir.split('/') : []), ...ref.path.split('/')]
  const resolved: string[] = []
  for (const segment of segments) {
    if (!segment || segment === '.') continue
    if (segment === '..') {
      if (!resolved.length) return null
      resolved.pop()
    } else {
      resolved.push(segment)
    }
  }
  const path = resolved.join('/')
  if (!isDocPath(path)) return null
  return `${path}${ref.anchor ? `#${ref.anchor}` : ''}${ref.line !== undefined ? `:${ref.line}` : ''}`
}

export function docReaderLocation(ctx: DocContext, ref: DocRef | string): RouteLocationRaw {
  const parsed = typeof ref === 'string' ? parseDocRef(ref) : ref
  if (!parsed) return { path: `/projects/${encodeURIComponent(ctx.projectKey)}/doc` }
  const query: Record<string, string> = { path: parsed.path }
  if (ctx.base && ctx.base !== '.') query.base = ctx.base
  if (parsed.line !== undefined) query.line = String(parsed.line)
  if (parsed.anchor) query.anchor = parsed.anchor
  if (ctx.worktreeBranch) query.wtb = ctx.worktreeBranch
  if (ctx.work) query.work = ctx.work
  return { path: `/projects/${encodeURIComponent(ctx.projectKey)}/doc`, query }
}

// docReaderHref 是阅读页链接的可点地址（href）：文档里的链接、流程条里的设计 / 计划文档都用
// 它，带不带 work= 由 ctx 决定。
export function docReaderHref(ctx: DocContext, ref: DocRef | string): string {
  const location = docReaderLocation(ctx, ref) as { path: string; query?: Record<string, unknown> }
  const query = new URLSearchParams()
  for (const [key, value] of Object.entries(location.query ?? {})) {
    if (typeof value === 'string') query.set(key, value)
  }
  return `${location.path}${query.toString() ? `?${query.toString()}` : ''}`
}

// 阅读页里渲染文档时的链接上下文。文档里常把路径写成相对仓库根（`docs/plans/x.md`），而
// 项目根常是工作空间、仓库在子目录里：打开这篇文档时用的 base（「仓库 <目录>」）要一路带给
// 文档里的链接，服务端先找 base/路径、找不到再找项目根下的路径。
export function readerDocContext(projectKey: string, docPath: string | undefined, base: string, worktreeBranch: string, work = ''): DocContext {
  const ctx: DocContext = { projectKey, path: docPath }
  const b = normalizeDocBase(base)
  if (b) ctx.base = b
  if (worktreeBranch) ctx.worktreeBranch = worktreeBranch
  if (work) ctx.work = work
  return ctx
}
