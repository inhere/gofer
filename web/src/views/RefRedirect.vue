<script setup lang="ts">
// 引用解析页 /ref/:type/:value(.*)：把文本里的 `@job-…` / `@issue:xyz` 这类链接换成真正的
// 页面地址。除 todo 之外的类型都能直接拼目标地址（utils/refs.ts 的 refTarget）；todo 要先查
// 一次所属计划（GET /v1/todos/{id}）。查不到或类型不认识时只显示「找不到 <引用>」与返回按钮。
import { onMounted, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { ApiError, getTodo } from '../api/client'
import { refTarget } from '../utils/refs'
import { t } from '../i18n'

const route = useRoute()
const router = useRouter()
const missing = ref('')
const error = ref('')

// value 是路由里的 `.*` 段，vue-router 已经解码过；引用值不再二次解码。
function param(name: string): string {
  const raw = route.params[name]
  return Array.isArray(raw) ? raw.join('/') : (raw ?? '')
}

// 回显给人看：省类型写法（值就是 `<类型>-…`，work 的前缀是 `w-`）不加类型，其余用 `@类型:值`。
function refText(): string {
  const type = param('type')
  const value = param('value')
  if (!value) return `@${type}`
  const prefix = type === 'work' ? 'w-' : `${type}-`
  return value.startsWith(prefix) ? `@${value}` : `@${type}:${value}`
}

async function resolveRef(): Promise<void> {
  const type = param('type')
  const value = param('value')
  if (!type || !value) {
    missing.value = refText()
    return
  }
  const target = refTarget(type, value)
  if (target) {
    await router.replace(target)
    return
  }
  if (type !== 'todo') {
    missing.value = refText()
    return
  }
  try {
    const todo = await getTodo(value)
    await router.replace({ path: `/plans/${encodeURIComponent(todo.plan_id)}`, query: { todo: todo.todo_id } })
  } catch (e) {
    error.value = e instanceof Error ? e.message : String(e)
    if (e instanceof ApiError && e.status === 404) missing.value = refText()
  }
}

onMounted(() => {
  void resolveRef()
})
</script>

<template>
  <div class="ref-redirect page">
    <template v-if="missing">
      <p class="ref-missing" data-test="ref-missing">{{ t('refs.notFound', { ref: missing }) }}</p>
      <button class="ref-back" type="button" data-test="ref-back" @click="router.back()">{{ t('refs.back') }}</button>
    </template>
    <p v-else-if="error" class="ref-error mono">{{ error }}</p>
  </div>
</template>

<style scoped>
.ref-redirect {
  display: flex;
  flex-direction: column;
  align-items: flex-start;
  gap: var(--s2);
}
.ref-missing {
  margin: 0 0 var(--s3);
  color: var(--ink);
}
.ref-error {
  margin: 0 0 var(--s3);
  color: var(--fail);
  font-size: var(--fs-sm);
}
.ref-back {
  display: inline-flex;
  align-items: center;
  min-height: 32px;
  padding: 0 var(--s3);
  background: var(--surface-2);
  color: var(--ink);
  border: 1px solid var(--line-strong);
  border-radius: var(--r-ctl);
  font: inherit;
  font-size: var(--fs-sm);
  cursor: pointer;
}
@media (max-width: 760px) {
  .ref-back {
    min-height: 40px;
  }
}
</style>
