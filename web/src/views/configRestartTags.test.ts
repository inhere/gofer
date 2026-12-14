import { describe, expect, it } from 'vitest'
import { settings as settingsDict } from '../i18n/pages/settings'

// 需重启标记下沉到字段（配置入库 P3 T11/T12）：GET /v1/config 的 restart_entries（写入会被
// 暂存到下次重启的条目）与 pending_restart（库里已改、运行值还是启动值）落到配置页的
// 字段 / 行上，而不是只有「条目来源」表里那一个徽标。
const raw = (g: Record<string, unknown>): string => Object.values(g)[0] as string
const configSrc = raw(import.meta.glob('./Config.vue', { eager: true, query: '?raw', import: 'default' }))
const typesSrc = raw(import.meta.glob('../api/types.ts', { eager: true, query: '?raw', import: 'default' }))
const zh = settingsDict.zh
const en = settingsDict.en

function bothLanguages(key: string): void {
  expect(zh[key], `zh is missing ${key}`).toBeTruthy()
  expect(en[key], `en is missing ${key}`).toBeTruthy()
}

describe('配置页：字段级需重启标记', () => {
  it('读视图带来需重启类的条目，进了类型', () => {
    expect(typesSrc).toMatch(/restart_entries\?: string\[\]/)
    expect(configSrc).toMatch(/config\.value\?\.restart_entries/)
  })

  it('一个条目只摆一个标记：待重启 > 改后需重启；文件模式一律不摆', () => {
    expect(configSrc).toMatch(/function restartNote\(path: string\): 'pending' \| 'restart' \| ''/)
    expect(configSrc).toMatch(/if \(!storeMode\.value \|\| path === ''\)/)
    expect(configSrc).toMatch(/if \(isPendingRestart\(path\)\) \{\s*return 'pending'/)
    expect(configSrc).toMatch(/restartEntries\.value\.includes\(path\)/)
  })

  it('server 编辑表单的字段名旁有标记', () => {
    expect(configSrc).toContain('serverFieldNote(')
    expect(configSrc).toMatch(/data-test="cfg-field-restart-max_job_timeout_sec"/)
    expect(configSrc).toMatch(/data-test="cfg-field-restart-stall_timeout_sec"/)
  })

  it('只读分组的行也带标记（顶层段与 server 成员块按整块归属）', () => {
    expect(configSrc).toMatch(/function rowNote\(sectionKey: string, label: string\)/)
    expect(configSrc).toMatch(/restartNote\('server\.' \+ label\.split\('\.'\)\[0\]\)/)
    expect(configSrc).toMatch(/data-test="`cfg-row-restart-\$\{sec\.key\}-\$\{row\.label\}`"/)
  })

  it('两个文案中英都有', () => {
    bothLanguages('settings.config.restartClass')
    bothLanguages('settings.config.restartTagTitle')
    expect(zh['settings.config.restartClass']).toBe('改后需重启')
  })
})
