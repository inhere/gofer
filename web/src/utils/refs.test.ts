import { describe, expect, it } from 'vitest'
import { findRefs, isRefType, refRoute, refTarget, stripForgedRefLinks } from './refs'

function values(text: string): string[] {
  return findRefs(text).map((m) => `${m.type}:${m.value}`)
}

describe('findRefs', () => {
  it('recognises every typed form', () => {
    const text = 'a @job:job-20261209-155400-b7f4b5c8 b @plan:p-1 c @wf:wf-1 d @todo:todo-1 e @dec:dec-1 f @work:w-0a1b2c3d4e g @flow:f-1 h @issue:gofer-c0vi i @session:sg_abc j @memory:repo/key'
    expect(values(text)).toEqual([
      'job:job-20261209-155400-b7f4b5c8',
      'plan:p-1',
      'wf:wf-1',
      'todo:todo-1',
      'dec:dec-1',
      'work:w-0a1b2c3d4e',
      'flow:f-1',
      'issue:gofer-c0vi',
      'session:sg_abc',
      'memory:repo/key',
    ])
  })

  it('recognises the untyped forms whose prefix already names the type', () => {
    expect(values('见 @job-2612261015-b7f4b5')).toEqual(['job:job-2612261015-b7f4b5'])
    expect(values('见 @job-20261209-155400-b7f4b5c8')).toEqual(['job:job-20261209-155400-b7f4b5c8'])
    expect(values('见 @plan-2612091414-47c371')).toEqual(['plan:plan-2612091414-47c371'])
    expect(values('见 @todo-2612091414-67cca5')).toEqual(['todo:todo-2612091414-67cca5'])
    expect(values('见 @wf-2612091414-47c371')).toEqual(['wf:wf-2612091414-47c371'])
    expect(values('见 @dec-2612091414-47c371')).toEqual(['dec:dec-2612091414-47c371'])
    expect(values('见 @w-0a1b2c3d4e')).toEqual(['work:w-0a1b2c3d4e'])
  })

  it('leaves emails alone', () => {
    expect(values('writer a@example.com and user+tag@b.example.test')).toEqual([])
    expect(values('a@job:job-20261209-155400-b7f4b5c8')).toEqual([])
  })

  it('does not treat worker names as references', () => {
    expect(values('跑在 @w-docker-claude 上')).toEqual([])
    // w- 只认恰好 10 位十六进制
    expect(values('@w-0a1b2c3d4')).toEqual([])
    expect(values('@w-0a1b2c3d4e5')).toEqual([])
    expect(values('@w-zzzzzzzzzz')).toEqual([])
  })

  it('requires a type for issue, session and memory', () => {
    expect(values('@gofer-c0vi')).toEqual([])
    expect(values('@sg_abc')).toEqual([])
    expect(values('@foo:bar')).toEqual([])
  })

  it('drops trailing punctuation but keeps the value', () => {
    expect(values('见 @plan-2612091414-47c371。')).toEqual(['plan:plan-2612091414-47c371'])
    expect(values('见 @plan-2612091414-47c371.')).toEqual(['plan:plan-2612091414-47c371'])
    expect(values('(@job-20261209-155400-b7f4b5c8)')).toEqual(['job:job-20261209-155400-b7f4b5c8'])
    expect(values('见 @issue:gofer-c0vi; 一下')).toEqual(['issue:gofer-c0vi'])
  })

  it('recognises references wrapped in markdown emphasis and brackets', () => {
    expect(values('**@issue:gofer-c0vi**')).toEqual(['issue:gofer-c0vi'])
    expect(values('[见 @todo-2612091414-67cca5]')).toEqual(['todo:todo-2612091414-67cca5'])
    expect(findRefs('**@issue:gofer-c0vi**')[0]).toEqual({ start: 2, end: 19, type: 'issue', value: 'gofer-c0vi' })
  })

  it('keeps slashes inside typed values', () => {
    const [match] = findRefs('@memory:proj/scope/key')
    expect(match).toEqual({ start: 0, end: 22, type: 'memory', value: 'proj/scope/key' })
    expect(refRoute(match)).toBe('/ref/memory/proj/scope/key')
  })

  it('recognises references right next to CJK text', () => {
    const text = '依赖@job-20261209-155400-b7f4b5c8需要先合并'
    const [match] = findRefs(text)
    expect(match?.type).toBe('job')
    expect(text.slice(match.start, match.end)).toBe('@job-20261209-155400-b7f4b5c8')
  })

  it('returns matches in order without overlaps', () => {
    const matches = findRefs('@plan-1 与 @todo:todo-2')
    expect(matches.map((m) => m.start)).toEqual([0, 10])
    expect(matches.every((m, i) => i === 0 || m.start >= matches[i - 1].end)).toBe(true)
  })
})

describe('refRoute', () => {
  it('builds a path string the resolver route accepts', () => {
    expect(refRoute({ type: 'issue', value: 'gofer-c0vi' })).toBe('/ref/issue/gofer-c0vi')
    expect(refRoute({ type: 'work', value: 'w-0a1b2c3d4e' })).toBe('/ref/work/w-0a1b2c3d4e')
  })

  it('encodes each segment but keeps the slashes', () => {
    expect(refRoute({ type: 'memory', value: 'proj/scope/key' })).toBe('/ref/memory/proj/scope/key')
    expect(refRoute({ type: 'memory', value: 'a b/c' })).toBe('/ref/memory/a%20b/c')
  })
})

describe('refTarget', () => {
  it('maps every known type to its page', () => {
    expect(refTarget('job', 'job-1')).toBe('/jobs/job-1')
    expect(refTarget('plan', 'plan-1')).toBe('/plans/plan-1')
    expect(refTarget('wf', 'wf-1')).toBe('/workflows/wf-1')
    expect(refTarget('work', 'w-0a1b2c3d4e')).toBe('/flows/w-0a1b2c3d4e')
    expect(refTarget('flow', 'w-0a1b2c3d4e')).toBe('/flows/w-0a1b2c3d4e')
    expect(refTarget('issue', 'gofer-c0vi')).toBe('/issues/gofer-c0vi')
    expect(refTarget('session', 'sg_abc')).toBe('/sessions?sid=sg_abc')
    expect(refTarget('memory', 'proj/key')).toBe('/memory?memory=proj%2Fkey&memory_scope=all')
    expect(refTarget('dec', 'dec-1')).toBe('/today?notice=dec-no-detail')
  })

  it('leaves todo to a lookup and unknown types unresolved', () => {
    expect(refTarget('todo', 'todo-1')).toBeNull()
    expect(refTarget('nope', 'x')).toBeNull()
  })
})

describe('isRefType', () => {
  it('accepts the known types only', () => {
    expect(isRefType('issue')).toBe(true)
    expect(isRefType('nope')).toBe(false)
  })
})

describe('stripForgedRefLinks', () => {
  it('removes the attribute a sanitized document tried to forge', () => {
    const html = '<p><a href="/ref/issue/x" data-ref-link="true">@issue:x</a> <a data-ref-link href="/y">y</a></p>'
    expect(stripForgedRefLinks(html)).toBe('<p><a href="/ref/issue/x">@issue:x</a> <a href="/y">y</a></p>')
  })

  it('keeps the same words in plain text', () => {
    expect(stripForgedRefLinks('<p>说明 data-ref-link 的用法</p>')).toBe('<p>说明 data-ref-link 的用法</p>')
  })
})
