import { describe, expect, it } from 'vitest'
import { settings as settingsDict } from '../i18n/pages/settings'

// 配置入库 P2 T8：配置页显示条目来源、存储模式状态、agent 表单的 can_submit /
// submit_agents / env，以及 role 的增删改。页面依赖 GET /v1/config 的实时数据，这里
// 断言「接口契约 + 源码 pin」：字段名与后端一致、env 只发变动过的键（绝不回送读不到的值）、
// 被遮蔽的条目才给清理按钮。
const raw = (glob: Record<string, unknown>) => Object.values(glob)[0] as string
const configSrc = raw(import.meta.glob('./Config.vue', { eager: true, query: '?raw', import: 'default' }))
const clientSrc = raw(import.meta.glob('../api/client.ts', { eager: true, query: '?raw', import: 'default' }))
const typesSrc = raw(import.meta.glob('../api/types.ts', { eager: true, query: '?raw', import: 'default' }))
const zh = settingsDict.zh
const en = settingsDict.en

function bothLanguages(key: string): void {
  expect(zh[key], `zh is missing ${key}`).toBeTruthy()
  expect(en[key], `en is missing ${key}`).toBeTruthy()
}

describe('配置页：存储模式与条目来源（config-into-db T8）', () => {
  it('GET /v1/config 的新字段进了类型', () => {
    expect(typesSrc).toContain('export interface ConfigStoreView')
    expect(typesSrc).toMatch(/store\?: ConfigStoreView/)
    expect(typesSrc).toMatch(/entry_sources\?: Record<string, string>/)
  })

  it('顶部显示模式，存储模式带库 id 前 8 位；文件模式只给迁移说明', () => {
    expect(configSrc).toMatch(/data-test="cfg-store-mode"/)
    expect(configSrc).toContain('shortStoreID')
    expect(configSrc).toMatch(/t\('settings\.config\.store\.modeStore', \{ id: storeShortID \}\)/)
    bothLanguages('settings.config.store.modeFile')
    bothLanguages('settings.config.store.modeStore')
    bothLanguages('settings.config.store.fileHint')
    // 迁移只说明，不在 web 上执行。
    expect(zh['settings.config.store.fileHint']).toContain('gofer config migrate --dry-run')
    expect(en['settings.config.store.fileHint']).toContain('gofer config migrate --dry-run')
    expect(clientSrc).not.toMatch(/config\/migrate/)
  })

  it('存储模式列出条目来源，被遮蔽的才给清理按钮', () => {
    expect(configSrc).toMatch(/data-test="cfg-entry-sources"/)
    expect(configSrc).toMatch(/v-if="storeMode"/)
    expect(configSrc).toMatch(/row\.source === 'shadowed' && can\('config\.write'\)/)
    expect(configSrc).toMatch(/await deleteConfigEntry\(path\)/)
    // 删除前二次确认，成功后刷新。
    expect(configSrc).toMatch(/window\.confirm\(t\('settings\.config\.src\.cleanupConfirm'/)
    expect(configSrc).toMatch(/await loadConfig\(true\)/)
    expect(clientSrc).toMatch(/export function deleteConfigEntry\(path: string\)/)
    expect(clientSrc).toContain('`/v1/config/entries/${path}`')
    for (const key of ['src.title', 'src.path', 'src.source', 'src.file', 'src.db', 'src.shadowed', 'src.cleanup', 'src.cleanupConfirm']) {
      bothLanguages(`settings.config.${key}`)
    }
  })

  it('需重启字段：库里已改、重启后才生效的条目显示「重启后生效」', () => {
    expect(typesSrc).toMatch(/pending_restart\?: string\[\]/)
    expect(configSrc).toMatch(/config\.value\?\.pending_restart/)
    expect(configSrc).toMatch(/data-test="cfg-pending-restart"/)
    expect(configSrc).toMatch(/v-if="isPendingRestart\(row\.path\)"/)
    bothLanguages('settings.config.src.pendingRestart')
    bothLanguages('settings.config.src.pendingRestartTitle')
    expect(zh['settings.config.src.pendingRestart']).toBe('重启后生效')
  })

  it('文件模式下不渲染来源徽标', () => {
    // rowSource 在非存储模式恒为空串 → 徽标 v-if 为假，页面与今天一致。
    expect(configSrc).toMatch(/if \(!storeMode\.value\) \{\s*return ''/)
  })
})

describe('agent 表单：can_submit / submit_agents / env', () => {
  it('两个 SEC-01 字段进了视图类型与表单', () => {
    expect(typesSrc).toMatch(/can_submit: boolean\n {2}submit_agents: string\[\]/)
    expect(configSrc).toContain("agentPolicy['can_submit']?.editable")
    expect(configSrc).toContain("agentPolicy['submit_agents']?.editable")
    expect(configSrc).toMatch(/body\.can_submit = agentForm\.canSubmit/)
    expect(configSrc).toMatch(/body\.submit_agents = agentForm\.submitAgents/)
    bothLanguages('settings.config.f.canSubmit')
    bothLanguages('settings.config.f.submitAgents')
  })

  it('env 只发变动过的键：留空 = 不改、null = 删除', () => {
    // 读视图只有 env_keys，所以基底里不能整条回发 env（缺省 = 不改）。
    expect(configSrc).toMatch(/if \(name === 'env'\) \{\s*continue/)
    // patch 由 envPatchOf 折出来：值填了才发字符串，标记删除的发 null，没动就不发。
    expect(configSrc).toMatch(/out\[key\] = row\.value/)
    expect(configSrc).toMatch(/out\[key\] = null/)
    expect(configSrc).toMatch(/const envPatch = envPatchOf\(agentEnv\.value\)/)
    expect(configSrc).toMatch(/body\.env = envPatch/)
    // 已配置的键初始值是空的（不回送任何值）。
    expect(configSrc).toMatch(/value: '', delete: false, fresh: false/)
    bothLanguages('settings.config.f.env')
    bothLanguages('settings.config.envSet')
    bothLanguages('settings.config.hintEnv')
  })

  it('写接口的错误字段显示在对应表单项旁', () => {
    expect(configSrc).toMatch(/fieldBad\('env'\)/)
    expect(configSrc).toMatch(/class="field-err mono">\{\{ formError \}\}/)
  })
})

describe('roles 编辑（config-into-db T8）', () => {
  it('新建 / 编辑 / 删除都走 roles 接口', () => {
    expect(clientSrc).toMatch(/export function putConfigRole\(key: string, body: Record<string, unknown>\)/)
    expect(clientSrc).toMatch(/export function deleteConfigRole\(key: string\)/)
    expect(configSrc).toMatch(/await putConfigRole\(key, buildRoleWrite\(\)\)/)
    expect(configSrc).toMatch(/await deleteConfigRole\(r\.key\)/)
    expect(configSrc).toMatch(/openRoleEditor\(null\)/)
    expect(configSrc).toMatch(/data-test="cfg-role-editor"/)
    expect(configSrc).toContain(':key="`role-agent:${k}`"')
    bothLanguages('settings.config.addRole')
    bothLanguages('settings.config.roleEditTitle')
    bothLanguages('settings.config.removeRole')
    bothLanguages('settings.config.needRoleKey')
  })

  it('role 视图带 can_submit / submit_agents，env 同样按键 patch', () => {
    expect(typesSrc).toMatch(/export interface ConfigRoleView[\s\S]*can_submit: boolean\n {2}submit_agents: string\[\]/)
    expect(configSrc).toMatch(/can_submit: roleForm\.canSubmit/)
    expect(configSrc).toMatch(/submit_agents: roleForm\.submitAgents/)
    expect(configSrc).toMatch(/const envPatch = envPatchOf\(roleEnv\.value\)/)
    expect(configSrc).toMatch(/body\.env = envPatch/)
  })
})