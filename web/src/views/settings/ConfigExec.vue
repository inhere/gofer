<script setup lang="ts">
// 高危配置（配置入库 P3 T12）：/v1/config/exec 的脱敏视图 + 按条目编辑 / 删除。
//
// 这一页上的东西都是「能在 server / worker 上执行命令或带凭据」的配置（事件与决策 hook、
// triggers、update、MCP、代理、peer-http runner，以及条目内的执行类字段），所以：
// - 读要 config.exec.write，写同样（服务端 403，本页不自己判断能不能写）；
// - 值只按服务端给的打码文本显示，秘密是 `***`，原样发回即保留；
// - 文件模式没有写入口（接口 409），文件声明的条目也只能改配置文件；
// - 改动进审计（服务端记 config_audit），需重启类的条目写入后要重启才生效。
import { computed, onMounted, ref } from 'vue'
import { t } from '../../i18n'
import { useWhoami } from '../../store/whoami'
import { ApiError, deleteConfigExec, getConfig, getConfigExec, putConfigExec } from '../../api/client'
import type { ConfigExecItem } from '../../api/types'
import { maskedCount, parseValueText, restartLabelKey, valueText } from './configExec'

const { can } = useWhoami()
// 没有这个权限连读都不行（服务端拒绝），所以整页显示说明；写控件也据此隐藏。
const canWrite = computed(() => can('config.exec.write'))

const items = ref<ConfigExecItem[]>([])
const loading = ref(false)
const loaded = ref(false)
const loadError = ref('')
const forbidden = ref(false)
const fileMode = ref(false)
const notice = ref('')
const writeError = ref('')

// 编辑弹窗：editing 是正在改的那一条，editorText 是编辑框里的 JSON 文本。
const editing = ref<ConfigExecItem | null>(null)
const editorText = ref('')
const editorError = ref('')
const saving = ref(false)
// 编辑框里还剩几个打码值：>0 就提示「原样保留」。
const maskedInEditor = computed(() => {
  const parsed = parseValueText(editorText.value)
  return parsed.ok ? maskedCount(parsed.value) : 0
})

onMounted(() => {
  void load()
})

async function load(): Promise<void> {
  loading.value = true
  loadError.value = ''
  forbidden.value = false
  try {
    // 存储模式与否决定「文件模式」说明；取不到就按文件模式说明（那是最保守的提示）。
    try {
      const cfg = await getConfig()
      fileMode.value = cfg.store?.mode !== 'store'
    } catch {
      fileMode.value = true
    }
    const res = await getConfigExec()
    items.value = res.items ?? []
  } catch (e) {
    if (e instanceof ApiError && e.status === 403) {
      forbidden.value = true
      items.value = []
    } else {
      loadError.value = errorText(e)
    }
  } finally {
    loading.value = false
    loaded.value = true
  }
}

function errorText(e: unknown): string {
  if (e instanceof ApiError) {
    if (e.status === 403) {
      return t('settings.configExec.errForbidden')
    }
    if (e.status === 409) {
      return t('settings.configExec.errFileMode')
    }
    if (e.status === 400) {
      return t('settings.configExec.errInvalid', { err: e.detail || e.message })
    }
    return e.detail || e.message
  }
  return e instanceof Error ? e.message : String(e)
}

function sourceKey(item: ConfigExecItem): string {
  if (item.source === 'db') {
    return 'settings.config.src.db'
  }
  if (item.source === 'shadowed') {
    return 'settings.config.src.shadowed'
  }
  if (item.source === 'file') {
    return 'settings.config.src.file'
  }
  return ''
}

// canEdit：存储模式、库里拥有这一条、有权限——三者都成立才摆编辑按钮。
function canEdit(item: ConfigExecItem): boolean {
  return item.writable && canWrite.value && !fileMode.value
}

function openEditor(item: ConfigExecItem): void {
  writeError.value = ''
  notice.value = ''
  editorError.value = ''
  editing.value = item
  editorText.value = valueText(item.value)
}

function closeEditor(): void {
  editing.value = null
  editorText.value = ''
  editorError.value = ''
}

// saveEditor：解析 JSON → 二次确认（这类配置能执行命令 / 带凭据，改动进审计）→ 提交
// `{value}`。打码值不做任何替换：原样发回 = 保留库里的值。
async function saveEditor(): Promise<void> {
  const item = editing.value
  if (!item || saving.value) {
    return
  }
  const parsed = parseValueText(editorText.value)
  if (!parsed.ok) {
    editorError.value = t('settings.configExec.invalidJson')
    return
  }
  if (!window.confirm(t('settings.configExec.saveConfirm', { path: item.path }))) {
    return
  }
  saving.value = true
  editorError.value = ''
  try {
    const res = await putConfigExec(item.path, parsed.value)
    notice.value = res.restart_required
      ? t('settings.configExec.savedRestart', { path: item.path })
      : t('settings.configExec.saved', { path: item.path })
    closeEditor()
    await load()
  } catch (e) {
    editorError.value = errorText(e)
  } finally {
    saving.value = false
  }
}

// removeEntry：删除前二次确认（删掉的是库里那一条，重启后不再生效）。
async function removeEntry(item: ConfigExecItem): Promise<void> {
  writeError.value = ''
  notice.value = ''
  if (!window.confirm(t('settings.configExec.deleteConfirm', { path: item.path }))) {
    return
  }
  try {
    const res = await deleteConfigExec(item.path)
    notice.value = res.restart_required
      ? t('settings.configExec.deletedRestart', { path: item.path })
      : t('settings.configExec.deleted', { path: item.path })
    await load()
  } catch (e) {
    writeError.value = errorText(e)
  }
}
</script>

<template>
  <div class="config-exec-page">
    <div class="toolbar">
      <h1 class="title">{{ t('settings.configExec.title') }}</h1>
      <button class="mini-btn mono" type="button" :disabled="loading" data-test="cfg-exec-refresh" @click="load()">
        {{ loading ? t('settings.config.refreshing') : t('settings.config.refresh') }}
      </button>
    </div>
    <p class="hint mono">{{ t('settings.configExec.intro') }}</p>

    <!-- 没有 config.exec.write：接口 403，整页只给说明（不报错、不显示空列表）。 -->
    <div v-if="forbidden" class="panel" data-test="cfg-exec-forbidden">
      <h2 class="panel-title mono">{{ t('settings.configExec.noPermission') }}</h2>
      <p class="hint mono">{{ t('settings.configExec.noPermissionHint') }}</p>
    </div>

    <template v-else>
      <div v-if="fileMode" class="panel" data-test="cfg-exec-file-mode">
        <h2 class="panel-title mono">{{ t('settings.configExec.fileModeTitle') }}</h2>
        <p class="hint mono">{{ t('settings.configExec.fileModeHint') }}</p>
      </div>

      <p v-if="loadError" class="error mono">{{ loadError }}</p>
      <p v-if="notice" class="notice mono" data-test="cfg-exec-notice">{{ notice }}</p>
      <p v-if="writeError" class="error mono">{{ writeError }}</p>
      <p v-if="loading && !loaded" class="placeholder mono">{{ t('settings.configExec.loading') }}</p>

      <div v-if="loaded && !loadError" class="table-wrap">
        <table class="table mono" data-test="cfg-exec-table">
          <thead>
            <tr>
              <th>{{ t('settings.configExec.path') }}</th>
              <th>{{ t('settings.configExec.kind') }}</th>
              <th>{{ t('settings.configExec.source') }}</th>
              <th>{{ t('settings.configExec.value') }}</th>
              <th></th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="item in items" :key="item.path" :data-test="`cfg-exec-row-${item.path}`">
              <td>
                <span class="row-path">{{ item.path }}</span>
                <span v-if="restartLabelKey(item)" class="tag tag--warn" :data-test="`cfg-exec-restart-${item.path}`">{{
                  t(restartLabelKey(item))
                }}</span>
              </td>
              <td>{{ item.kind === 'entry' ? t('settings.configExec.kindEntry') : t('settings.configExec.kindField') }}</td>
              <td>
                <span
                  v-if="sourceKey(item)"
                  class="tag"
                  :class="item.source === 'db' ? 'tag--store' : item.source === 'shadowed' ? 'tag--warn' : 'tag--builtin'"
                  >{{ t(sourceKey(item)) }}</span
                >
              </td>
              <td class="value-cell">
                <pre class="value-preview">{{ valueText(item.value) }}</pre>
              </td>
              <td class="row-actions">
                <template v-if="canEdit(item)">
                  <button class="mini-btn mono" type="button" :data-test="`cfg-exec-edit-${item.path}`" @click="openEditor(item)">
                    {{ t('settings.config.edit') }}
                  </button>
                  <button class="mini-btn mono" type="button" :data-test="`cfg-exec-delete-${item.path}`" @click="removeEntry(item)">
                    {{ t('settings.config.delete') }}
                  </button>
                </template>
                <span v-else class="muted" data-test="cfg-exec-readonly">{{ t('settings.configExec.readOnlyItem') }}</span>
              </td>
            </tr>
            <tr v-if="items.length === 0">
              <td colspan="5">{{ t('settings.configExec.empty') }}</td>
            </tr>
          </tbody>
        </table>
      </div>
    </template>

    <!-- 编辑弹窗：JSON 文本（提交体是 {value: <JSON>}），打码值原样保留。 -->
    <div v-if="editing" class="scrim" data-test="cfg-exec-editor" @click.self="closeEditor()">
      <div class="modal" role="dialog" aria-modal="true">
        <div class="modal-head">
          <h2 class="modal-title mono">{{ t('settings.configExec.editorTitle', { path: editing.path }) }}</h2>
          <button class="mini-btn mono" type="button" @click="closeEditor()">{{ t('settings.config.close') }}</button>
        </div>
        <div class="modal-body">
          <p class="warn mono" data-test="cfg-exec-danger">{{ t('settings.configExec.danger') }}</p>
          <p class="hint mono">{{ t('settings.configExec.maskedHint') }}</p>
          <p v-if="maskedInEditor > 0" class="hint mono" data-test="cfg-exec-masked-keep">
            {{ t('settings.configExec.maskedKeep', { n: maskedInEditor }) }}
          </p>
          <textarea v-model="editorText" class="input textarea mono" rows="14" data-test="cfg-exec-editor-text"></textarea>
          <p v-if="editorError" class="error mono" data-test="cfg-exec-editor-error">{{ editorError }}</p>
          <div class="form-actions">
            <button class="mini-btn mono" type="button" :disabled="saving" data-test="cfg-exec-save" @click="saveEditor()">
              {{ saving ? t('settings.config.saving') : t('settings.config.save') }}
            </button>
            <button class="mini-btn mono" type="button" :disabled="saving" @click="closeEditor()">{{ t('settings.config.close') }}</button>
          </div>
        </div>
      </div>
    </div>
  </div>
</template>

<style scoped>
.toolbar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  margin-bottom: 8px;
}
.title {
  margin: 0;
  font-size: var(--fs-xl);
  color: var(--ink);
}
.hint,
.notice,
.error,
.placeholder {
  font-size: var(--fs-sm);
  margin: 6px 0;
}
.notice {
  color: var(--accent);
}
.placeholder,
.muted {
  color: var(--ink-3);
}
.error {
  color: var(--fail);
}
.panel {
  border: 1px solid var(--line);
  border-radius: var(--r-ctl);
  background: var(--surface);
  padding: 10px 12px;
  margin: 10px 0;
}
.panel-title {
  margin: 0 0 4px;
  font-size: var(--fs-md);
  color: var(--ink);
}
.table-wrap {
  overflow-x: auto;
}
.table {
  width: 100%;
  border-collapse: collapse;
  font-size: var(--fs-sm);
}
.table th,
.table td {
  text-align: left;
  padding: 6px 8px;
  border-bottom: 1px solid var(--line);
  vertical-align: top;
}
.row-path {
  word-break: break-all;
}
.tag {
  display: inline-block;
  margin-left: 6px;
  padding: 1px 6px;
  border-radius: 999px;
  font-size: var(--fs-xs);
  box-shadow: inset 0 0 0 1px var(--line);
  color: var(--ink-2);
}
.tag--warn,
.warn {
  color: var(--need-ink);
}
.tag--store {
  color: var(--accent);
}
.value-cell {
  max-width: 420px;
}
.value-preview {
  margin: 0;
  max-height: 140px;
  overflow: auto;
  white-space: pre-wrap;
  word-break: break-all;
  color: var(--ink-2);
}
.row-actions {
  white-space: nowrap;
}
.mini-btn {
  border: 1px solid var(--line);
  border-radius: var(--r-ctl);
  background: var(--surface);
  color: var(--ink);
  padding: 3px 8px;
  margin-right: 6px;
  cursor: pointer;
  font-size: var(--fs-sm);
}
.mini-btn:disabled {
  opacity: 0.55;
  cursor: default;
}
.scrim {
  position: fixed;
  inset: 0;
  background: rgba(0, 0, 0, 0.35);
  display: flex;
  align-items: center;
  justify-content: center;
  z-index: 40;
  padding: 16px;
}
.modal {
  background: var(--surface);
  border-radius: var(--r-ctl);
  box-shadow: var(--shadow-1);
  width: min(720px, 100%);
  max-height: 90vh;
  overflow: auto;
}
.modal-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 10px 12px;
  border-bottom: 1px solid var(--line);
}
.modal-title {
  margin: 0;
  font-size: var(--fs-md);
  word-break: break-all;
}
.modal-body {
  padding: 12px;
}
.warn {
  font-size: var(--fs-sm);
  margin: 0 0 8px;
}
.input.textarea {
  width: 100%;
  box-sizing: border-box;
  font-size: var(--fs-sm);
  border: 1px solid var(--line);
  border-radius: var(--r-ctl);
  background: var(--sunken);
  color: var(--ink);
  padding: 8px;
}
.form-actions {
  display: flex;
  gap: 8px;
  margin-top: 10px;
}
</style>
