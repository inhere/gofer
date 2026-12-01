import { describe, expect, it } from 'vitest'
import { docReaderHref, docReaderLocation, findDocPaths, isDocPath, normalizeDocBase, parseDocRef, planDocBase, projectRelativeBase, readerDocContext, resolveDocHref } from './docPath'

describe('docPath', () => {
  it('parses paths and optional line or anchor suffixes', () => {
    expect(parseDocRef('docs/design/a.md:42')).toEqual({ path: 'docs/design/a.md', line: 42 })
    expect(parseDocRef('AGENTS.md#配置')).toEqual({ path: 'AGENTS.md', anchor: '配置' })
  })

  it('finds markdown paths without consuming adjacent punctuation', () => {
    expect(findDocPaths('见 docs/a.md。以及 `docs/b.markdown:3`')).toEqual([
      { start: 2, end: 11, path: 'docs/a.md' },
      { start: 16, end: 33, path: 'docs/b.markdown', line: 3 },
    ])
  })

  it('recognises paths after a plain arrow prefix', () => {
    expect(findDocPaths('->docs/a.md')).toEqual([{ start: 2, end: 11, path: 'docs/a.md' }])
  })

  it('rejects unsafe or non-markdown paths', () => {
    for (const value of ['/a.md', '~/a.md', 'C:/a.md', 'a\\b.md', '../a.md', '.env.md', 'docs/.x/a.md', 'secret:x.md', 'a.txt', 'my doc.md', 'https://x/a.md']) {
      expect(isDocPath(value), value).toBe(false)
    }
  })

  it('resolves relative links without leaving the project root', () => {
    expect(resolveDocHref('docs/design', '../plans/a.md')).toBe('docs/plans/a.md')
    expect(resolveDocHref('docs/design', '../../../a.md')).toBeNull()
    expect(resolveDocHref('docs/design', '#heading')).toBeNull()
    expect(resolveDocHref('docs/design', 'https://example.test/a.md')).toBeNull()
  })

  it('maps absolute job directories to safe project-relative bases', () => {
    expect(projectRelativeBase('d:\\Work\\Proj\\Sub\\x', ['D:/work/proj'])).toBe('Sub/x')
    expect(projectRelativeBase('/srv/proj2/sub', ['/srv/proj'])).toBeUndefined()
    expect(projectRelativeBase('/srv/proj', ['/srv/proj'])).toBeUndefined()
    expect(projectRelativeBase('/srv/proj/.worktrees/a/sub', ['/srv/proj'])).toBeUndefined()
    expect(projectRelativeBase('/srv/proj/sub/x', ['/srv/proj'])).toBe('sub/x')
  })

  it('validates relative bases before sending them to the server', () => {
    expect(normalizeDocBase('.')).toBeUndefined()
    expect(normalizeDocBase('.worktrees/a')).toBeUndefined()
    expect(normalizeDocBase('sub\\x')).toBeUndefined()
    expect(normalizeDocBase('sub/x')).toBe('sub/x')
  })

  it('builds a shareable reader location', () => {
    expect(docReaderLocation({ projectKey: 'demo', base: 'repo', worktreeBranch: 'feature/x' }, { path: 'docs/a.md', line: 3 })).toEqual({
      path: '/projects/demo/doc',
      query: { path: 'docs/a.md', base: 'repo', line: '3', wtb: 'feature/x' },
    })
  })

  it('takes the base of plan-level text from the repo named in the description', () => {
    // 项目根是工作空间，仓库在它的子目录里：描述里的 docs/... 是仓库内路径。
    const desc = '仓库 gofer；设计 docs/design/x.md；计划 docs/plans/y.md'
    expect(planDocBase(desc, [{ cwd: 'other/repo' }])).toBe('gofer')
    expect(planDocBase('repo gofer，设计 docs/design/x.md', [])).toBe('gofer')
  })

  it('accepts every separator the description may use after the repo directory', () => {
    // 中英文分隔符与换行都要认（目录名到分隔符为止，不吃进后面的正文）。
    for (const sep of ['；', ';', '，', ',', ' ', '\n']) {
      expect(planDocBase(`仓库 inhere-tools/gofer${sep}设计 docs/design/x.md`, [])).toBe('inhere-tools/gofer')
      expect(planDocBase(`repo inhere-tools/gofer${sep}see docs/design/x.md`, [])).toBe('inhere-tools/gofer')
    }
    expect(planDocBase('见仓库 inhere-tools/gofer 一节 docs/a.md', [])).toBe('inhere-tools/gofer')
  })

  it('uses the only todo cwd when the description names no repo', () => {
    expect(planDocBase('设计 docs/design/x.md', [{ cwd: 'repo-a' }, { cwd: 'repo-a' }, {}])).toBe('repo-a')
    // 没有待办 cwd / 多个不同 cwd 都说不准，交给项目根（undefined）。
    expect(planDocBase('设计 docs/design/x.md', [])).toBeUndefined()
    expect(planDocBase(undefined, undefined)).toBeUndefined()
    expect(planDocBase('设计 docs/design/x.md', [{ cwd: 'repo-a' }, { cwd: 'repo-b' }])).toBeUndefined()
  })

  it('falls back to the project root for unsafe repo directories', () => {
    for (const dir of ['../outside', '/abs/repo', 'C:/repo', 'sub\\repo', '.worktrees/a', '.']) {
      expect(planDocBase(`仓库 ${dir}；设计 docs/a.md`, []), dir).toBeUndefined()
      // 非法时再往下看待办 cwd，而不是直接给一个坏 base
      expect(planDocBase(`仓库 ${dir}；设计 docs/a.md`, [{ cwd: 'repo-b' }]), dir).toBe('repo-b')
    }
    expect(planDocBase(`repo ${'../x'} and docs/a.md`, [{ cwd: '../x' }])).toBeUndefined()
  })
})

describe('readerDocContext', () => {
  it('carries the base the document was opened with to the links inside it', () => {
    const ctx = readerDocContext('p', 'inhere-tools/gofer/docs/design/a.md', 'inhere-tools/gofer', '')
    expect(ctx).toEqual({ projectKey: 'p', path: 'inhere-tools/gofer/docs/design/a.md', base: 'inhere-tools/gofer' })
    expect(docReaderLocation(ctx, 'docs/plans/b.md')).toEqual({
      path: '/projects/p/doc',
      query: { path: 'docs/plans/b.md', base: 'inhere-tools/gofer' },
    })
  })
  it('drops an empty or unsafe base and keeps the worktree branch', () => {
    expect(readerDocContext('p', 'docs/a.md', '', 'feat/x')).toEqual({ projectKey: 'p', path: 'docs/a.md', worktreeBranch: 'feat/x' })
    expect(readerDocContext('p', 'docs/a.md', '../x', '')).toEqual({ projectKey: 'p', path: 'docs/a.md' })
  })

  it('carries the work item of the review context into every link inside the document', () => {
    const ctx = readerDocContext('p', 'docs/design/a.md', '', '', 'w-1')
    expect(ctx).toEqual({ projectKey: 'p', path: 'docs/design/a.md', work: 'w-1' })
    expect(docReaderLocation(ctx, 'docs/plans/b.md')).toEqual({
      path: '/projects/p/doc',
      query: { path: 'docs/plans/b.md', work: 'w-1' },
    })
    // 没有工作项上下文时不带 work=（直接打开的文档）
    expect(docReaderLocation(readerDocContext('p', 'docs/a.md', '', ''), 'docs/b.md')).toEqual({
      path: '/projects/p/doc',
      query: { path: 'docs/b.md' },
    })
  })
})

describe('docReaderHref', () => {
  it('builds a clickable reader url with the same query as the route location', () => {
    expect(docReaderHref({ projectKey: 'proj a', work: 'w-1' }, 'docs/design/x.md')).toBe(
      '/projects/proj%20a/doc?path=docs%2Fdesign%2Fx.md&work=w-1',
    )
    expect(docReaderHref({ projectKey: 'p' }, { path: 'docs/a.md', line: 3 })).toBe('/projects/p/doc?path=docs%2Fa.md&line=3')
    // 解析不出来的引用只给阅读页本身
    expect(docReaderHref({ projectKey: 'p' }, 'http://x/a.md')).toBe('/projects/p/doc')
  })
})
