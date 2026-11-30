import { describe, expect, it } from 'vitest'
import { auditDiff, parseAuditValue } from './auditDiff'

// 调用方改动审计行的差异摘要：字段变化 / 新增 / 删除 / 解析失败回退原文。
// 改前改后的形状取自 internal/core/callers.go 的 callerAuditValue（Go %q 的带引号字符串）。

const before =
  'name="ci" hint="gct_1" ceiling_yaml="projects:\n    - app-*\nread_only: false" limits_json="{\\"max_concurrent_jobs\\":2}" disabled=false'
const after =
  'name="ci" hint="gct_1" ceiling_yaml="projects:\n    - app-*\n    - docs\nread_only: true" limits_json="{\\"max_concurrent_jobs\\":4}" disabled=false'

describe('parseAuditValue', () => {
  it('认出审计行的 key=value 文本（含 %q 转义）', () => {
    expect(parseAuditValue('name="ci" disabled=false')).toEqual({ name: 'ci', disabled: 'false' })
    expect(parseAuditValue('x="a\\"b"')?.['x']).toBe('a"b')
    expect(parseAuditValue('x=""')).toEqual({ x: '' })
  })

  it('也认 JSON 对象，空值和乱码返回 null', () => {
    expect(parseAuditValue('{"a":1}')).toEqual({ a: 1 })
    expect(parseAuditValue('')).toBeNull()
    expect(parseAuditValue('   ')).toBeNull()
    expect(parseAuditValue('not a field list')).toBeNull()
    expect(parseAuditValue('broken="unterminated')).toBeNull()
  })
})

describe('auditDiff', () => {
  it('只列出变化的字段，装着文档的字段往里展开一层', () => {
    const d = auditDiff(before, after)
    expect(d.ok).toBe(true)
    expect(d.lines).toEqual([
      { field: 'ceiling_yaml.projects', kind: 'changed', before: 'app-*', after: 'app-*, docs' },
      { field: 'ceiling_yaml.read_only', kind: 'changed', before: 'false', after: 'true' },
      { field: 'limits_json.max_concurrent_jobs', kind: 'changed', before: '2', after: '4' },
    ])
  })

  it('没有变化时 ok 为真、行为空（页面可以只说「无变化」）', () => {
    expect(auditDiff(before, before)).toEqual({ ok: true, lines: [] })
  })

  it('新增与删除的字段分开标明', () => {
    const d = auditDiff('name="ci" expires_at=1700000000', 'name="ci" hint="gct_1"')
    expect(d.ok).toBe(true)
    expect(d.lines).toEqual([
      { field: 'expires_at', kind: 'removed', before: '1700000000', after: '' },
      { field: 'hint', kind: 'added', before: '', after: 'gct_1' },
    ])
  })

  it('改前为空（新建）时整段都算新增', () => {
    const d = auditDiff('', 'name="ci"')
    expect(d.ok).toBe(false) // 空串解析不出对象 -> 回退原文
    const created = auditDiff('{}', 'name="ci" disabled=false')
    expect(created.ok).toBe(true)
    expect(created.lines).toEqual([
      { field: 'name', kind: 'added', before: '', after: 'ci' },
      { field: 'disabled', kind: 'added', before: '', after: 'false' },
    ])
  })

  it('上限里某个键整个消失时按删除显示', () => {
    const d = auditDiff('ceiling_yaml="agents:\n    - codex"', 'ceiling_yaml="projects:\n    - app-*"')
    expect(d.ok).toBe(true)
    expect(d.lines).toEqual([
      { field: 'ceiling_yaml.agents', kind: 'removed', before: 'codex', after: '' },
      { field: 'ceiling_yaml.projects', kind: 'added', before: '', after: 'app-*' },
    ])
  })

  it('任何一端解析不出来就回退原文', () => {
    expect(auditDiff('superseded_at=1 disabled_at=0', 'a plain sentence that is not a field list')).toEqual({
      ok: false,
      lines: [],
    })
    expect(auditDiff(undefined, after).ok).toBe(false)
  })

  it('不是文档的字符串字段原样比较', () => {
    const d = auditDiff('ceiling_yaml="true"', 'ceiling_yaml="false"')
    expect(d.ok).toBe(true)
    expect(d.lines).toEqual([{ field: 'ceiling_yaml', kind: 'changed', before: 'true', after: 'false' }])
  })
})
