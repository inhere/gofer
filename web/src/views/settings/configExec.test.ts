import { describe, expect, it } from 'vitest'
import { maskedCount, parseValueText, restartLabelKey, valueText } from './configExec'

// 高危配置页的纯函数（配置入库 P3 T12）：显示 → 编辑 → 提交的全部取值逻辑。
describe('config exec values', () => {
  it('renders the masked value as the JSON text the editor shows', () => {
    expect(valueText({ url: 'http://x.example:1', env: { TOK: '***' } })).toBe(
      '{\n  "url": "http://x.example:1",\n  "env": {\n    "TOK": "***"\n  }\n}',
    )
    expect(valueText(null)).toBe('null')
    expect(valueText(undefined)).toBe('null')
  })

  it('parses the editor text and keeps the mask: *** goes back untouched', () => {
    const parsed = parseValueText('{"env": {"TOK": "***"}}')
    expect(parsed.ok).toBe(true)
    if (parsed.ok) {
      // 原样发回 = 服务端保留库里的值（不做任何替换，这正是契约）。
      expect(parsed.value).toEqual({ env: { TOK: '***' } })
      expect(maskedCount(parsed.value)).toBe(1)
    }
  })

  it('refuses empty text and broken JSON instead of sending them', () => {
    expect(parseValueText('').ok).toBe(false)
    expect(parseValueText('   ').ok).toBe(false)
    expect(parseValueText('{oops}').ok).toBe(false)
  })

  it('counts the masks anywhere in the value', () => {
    expect(maskedCount('***')).toBe(1)
    expect(maskedCount(['***', 'plain', '***'])).toBe(2)
    expect(maskedCount({ a: '***', b: { c: '***', d: 'x' } })).toBe(2)
    expect(maskedCount(1)).toBe(0)
    expect(maskedCount(null)).toBe(0)
  })

  it('prefers the pending mark over the restart-class note', () => {
    expect(restartLabelKey({ pending_restart: true, restart: true })).toBe('settings.configExec.pendingRestart')
    expect(restartLabelKey({ restart: true })).toBe('settings.configExec.restartClass')
    expect(restartLabelKey({})).toBe('')
  })
})
