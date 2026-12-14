import { describe, expect, it } from 'vitest'
import { settings as settingsDict } from '../../i18n/pages/settings'

// 高危配置页（配置入库 P3 T12）：列表、403 / 文件模式两个分支、编辑提交体、删除确认、
// 需重启提示。页面依赖 GET /v1/config/exec 的实时数据，所以按仓库惯例断言「接口契约 +
// 源码 pin」：字段名与后端一致、提交体是 {value}、打码值原样回发。
const raw = (g: Record<string, unknown>): string => Object.values(g)[0] as string
const page = raw(import.meta.glob('./ConfigExec.vue', { eager: true, query: '?raw', import: 'default' }))
const util = raw(import.meta.glob('./configExec.ts', { eager: true, query: '?raw', import: 'default' }))
const layout = raw(import.meta.glob('./SettingsLayout.vue', { eager: true, query: '?raw', import: 'default' }))
const router = raw(import.meta.glob('../../router.routes.ts', { eager: true, query: '?raw', import: 'default' }))
const api = raw(import.meta.glob('../../api/client.ts', { eager: true, query: '?raw', import: 'default' }))
const types = raw(import.meta.glob('../../api/types.ts', { eager: true, query: '?raw', import: 'default' }))
const zh = settingsDict.zh
const en = settingsDict.en

function bothLanguages(key: string): void {
  expect(zh[key], `zh is missing ${key}`).toBeTruthy()
  expect(en[key], `en is missing ${key}`).toBeTruthy()
}

describe('高危配置页（config-into-db P3 T12）', () => {
  it('设置菜单与路由都能到达', () => {
    // 入口只给根管理员（config.exec.write 只有根管理员持有），两侧的可见性见 settingsLayout /
    // configExecNavRoot 两个测试。
    expect(layout).toContain("{ to: '/settings/config-exec', key: 'settings.nav.configExec', rootOnly: true }")
    expect(router).toContain("path: 'config-exec'")
    expect(router).toContain("import('./views/settings/ConfigExec.vue')")
    bothLanguages('settings.nav.configExec')
  })

  it('三个接口都在 client 里，路径与契约一致', () => {
    expect(api).toContain("request<ConfigExecView>('/v1/config/exec')")
    expect(api).toContain('`/v1/config/exec/${path}`')
    expect(api).toContain('JSON.stringify({ value })')
    expect(api).toMatch(/export function deleteConfigExec\(path: string\)/)
    // 视图类型与后端 ExecItem 一致（字段名一个不差）。
    for (const field of ['path: string', "kind: 'entry' | 'field'", 'entry: string', 'writable: boolean', 'restart?: boolean', 'pending_restart?: boolean', 'value: unknown']) {
      expect(types).toContain(field)
    }
  })

  it('列表按条目渲染：路径、种类、来源、打码值、需重启标记', () => {
    expect(page).toContain('v-for="item in items"')
    expect(page).toContain('data-test="cfg-exec-table"')
    expect(page).toContain('valueText(item.value)')
    expect(page).toContain('restartLabelKey(item)')
    expect(page).toContain("t('settings.configExec.kindEntry')")
    expect(page).toContain("t('settings.configExec.kindField')")
    // 来源徽标复用配置页的词汇（文件 / 数据库 / 被文件遮蔽）。
    expect(page).toContain("return 'settings.config.src.db'")
    expect(page).toContain("return 'settings.config.src.file'")
    expect(page).toContain("return 'settings.config.src.shadowed'")
    for (const key of ['title', 'path', 'kind', 'kindEntry', 'kindField', 'source', 'value', 'empty', 'readOnlyItem', 'intro']) {
      bothLanguages(`settings.configExec.${key}`)
    }
  })

  it('403 时整页只给无权限说明，不报错', () => {
    expect(page).toMatch(/e instanceof ApiError && e\.status === 403/)
    expect(page).toMatch(/forbidden\.value = true/)
    expect(page).toContain('data-test="cfg-exec-forbidden"')
    expect(page).toContain("t('settings.configExec.noPermission')")
    expect(page).toContain("t('settings.configExec.noPermissionHint')")
    bothLanguages('settings.configExec.noPermission')
    bothLanguages('settings.configExec.noPermissionHint')
    // 没有权限就没有写入口。
    expect(page).toContain("can('config.exec.write')")
  })

  it('文件模式（store.mode != store）说明需先迁移，条目只读', () => {
    expect(page).toMatch(/cfg\.store\?\.mode !== 'store'/)
    expect(page).toContain('data-test="cfg-exec-file-mode"')
    expect(page).toContain("t('settings.configExec.fileModeHint')")
    expect(zh['settings.configExec.fileModeHint']).toContain('gofer config migrate --dry-run')
    expect(en['settings.configExec.fileModeHint']).toContain('gofer config migrate --dry-run')
    // 文件的条目、文件模式的写入（409）都指回配置文件。
    expect(page).toContain("t('settings.configExec.readOnlyItem')")
    expect(page).toMatch(/e\.status === 409[\s\S]{0,80}errFileMode/)
    bothLanguages('settings.configExec.errFileMode')
    // 写入按钮只看 writable + 权限 + 非文件模式。
    expect(page).toMatch(/item\.writable && canWrite\.value && !fileMode\.value/)
  })

  it('编辑提交体是 {value: <JSON>}，打码值原样保留', () => {
    expect(page).toContain('putConfigExec(item.path, parsed.value)')
    expect(page).toContain("t('settings.configExec.invalidJson')")
    expect(page).toContain("t('settings.configExec.maskedKeep', { n: maskedInEditor })")
    // 取值逻辑在 configExec.ts 里，单独测（不许替换 ***）。
    expect(util).toContain('export function parseValueText')
    expect(util).not.toContain('replace(')
    for (const key of ['invalidJson', 'maskedHint', 'maskedKeep', 'editorTitle', 'danger', 'saveConfirm']) {
      bothLanguages(`settings.configExec.${key}`)
    }
    expect(zh['settings.configExec.saveConfirm']).toContain('审计')
  })

  it('删除要二次确认，需重启的条目提示重启后生效', () => {
    expect(page).toContain("window.confirm(t('settings.configExec.deleteConfirm', { path: item.path }))")
    expect(page).toContain('deleteConfigExec(item.path)')
    expect(page).toContain("t('settings.configExec.deletedRestart', { path: item.path })")
    expect(page).toContain("res.restart_required")
    expect(page).toContain("t('settings.configExec.savedRestart', { path: item.path })")
    for (const key of ['deleteConfirm', 'deleted', 'deletedRestart', 'saved', 'savedRestart', 'pendingRestart', 'restartClass']) {
      bothLanguages(`settings.configExec.${key}`)
    }
    expect(zh['settings.configExec.pendingRestart']).toBe('重启后生效')
  })

  it('页面里的文案全部走字典（无硬编码中文由 noHardcodedCjk 守）', () => {
    expect(page).toContain("import { t } from '../../i18n'")
    expect(page).not.toMatch(/>[^<>{}\n]*[\u4e00-\u9fff][^<>{}\n]*</)
  })
})
