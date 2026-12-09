<script setup lang="ts">
// 访客组列表 + 建组（/guests，设计 2026-12-09-guest-chat-design.md「接口」「授权与隔离」）。
//
// 两条安全约束（T5）：
//  - 建组响应里的 invite_url 只显示一次：拿到后放在 useInviteReveal 的内存状态里，关掉就没了，
//    要看只能重置（旧链接随即失效）。不写进浏览器存储，也不进地址栏。
//  - 标题、项目名、警告文案都是服务端 / 访客内容，一律按纯文本渲染（插值），不解析 HTML。
import { computed, onMounted, ref } from 'vue'
import { RouterLink } from 'vue-router'
import GuestGroupRow from '../components/GuestGroupRow.vue'
import { listGuestGroups, openGuestGroup } from '../api/client'
import { t } from '../i18n'
import { useWhoami } from '../store/whoami'
import { pageWriteBlock } from '../utils/pageGate'
import { copyText } from '../utils/sessionMessaging'
import { GUEST_TTL_DEFAULT, GUEST_TTL_OPTIONS, guestTTLValid, useInviteReveal } from '../utils/guestGroups'
import type { GuestGroupView } from '../api/types'

const { whoami } = useWhoami()
// 建组是 guest.manage（只属于本人或 root 的 user 凭据）；只读上限一律灰显。
const writeBlock = computed(() => pageWriteBlock(whoami.value, { perms: ['guest.manage'] }))

const groups = ref<GuestGroupView[]>([])
const loading = ref(false)
const error = ref('')
const nowSec = ref(Math.floor(Date.now() / 1000))

// 建组表单：会话必填，其余留空由服务端取默认（项目 = 会话所在项目，有效期 = 24h）。
const form = ref({ session: '', title: '', project: '', ttl: GUEST_TTL_DEFAULT })
const submitting = ref(false)
const formError = ref('')
const warnings = ref<string[]>([])
const created = ref<GuestGroupView | null>(null)

// 邀请链接只显示一次：reveal 之后才有值，dismiss 之后没有再看一次的入口。
const { url: inviteUrl, shown: inviteShown, reveal: revealInvite, dismiss } = useInviteReveal()
const copied = ref(false)

const ttlOptions = computed(() => GUEST_TTL_OPTIONS.map((value) => ({ value, label: t(`guests.ttl.${value}`) })))
const summary = computed(() => (groups.value.length > 0 ? t('guests.list.summary', { n: groups.value.length }) : ''))

function reason(e: unknown): string {
  return e instanceof Error ? e.message : String(e)
}

async function load(): Promise<void> {
  loading.value = true
  nowSec.value = Math.floor(Date.now() / 1000)
  try {
    const resp = await listGuestGroups()
    groups.value = resp.groups ?? []
    error.value = ''
  } catch (e) {
    error.value = t('guests.list.err', { reason: reason(e) })
  } finally {
    loading.value = false
  }
}

async function submit(): Promise<void> {
  formError.value = ''
  const session = form.value.session.trim()
  if (!session) {
    formError.value = t('guests.form.sessionRequired')
    return
  }
  submitting.value = true
  try {
    const resp = await openGuestGroup({
      session,
      title: form.value.title.trim(),
      project: form.value.project.trim(),
      ttl: guestTTLValid(form.value.ttl) ? form.value.ttl : GUEST_TTL_DEFAULT,
    })
    created.value = resp.group
    warnings.value = resp.warnings ?? []
    revealInvite(resp.invite_url)
    copied.value = false
    form.value = { session: '', title: '', project: '', ttl: GUEST_TTL_DEFAULT }
    await load()
  } catch (e) {
    formError.value = t('guests.form.err', { reason: reason(e) })
  } finally {
    submitting.value = false
  }
}

async function copyInvite(): Promise<void> {
  copied.value = await copyText(inviteUrl.value)
}

// 关掉邀请链接面板：链接与这次的警告一起收起，之后没有再看一次的入口。
function dismissInvite(): void {
  dismiss()
  copied.value = false
  created.value = null
  warnings.value = []
}

onMounted(() => {
  void load()
})
</script>

<template>
  <div class="page guests">
    <header class="page-head">
      <div>
        <h1 class="page-title">{{ t('guests.list.title') }}</h1>
        <p class="page-sub">{{ t('guests.list.subtitle') }}</p>
      </div>
      <div class="head-actions">
        <span v-if="summary" class="summary mono" data-test="guests-summary">{{ summary }}</span>
        <button class="btn" type="button" :disabled="loading" data-test="guests-refresh" @click="load">
          {{ t('guests.list.refresh') }}
        </button>
      </div>
    </header>

    <p v-if="error" class="err" role="alert" data-test="guests-error">{{ error }}</p>

    <form class="panel form" data-test="guest-form" @submit.prevent="submit">
      <h2 class="panel-title">{{ t('guests.form.title') }}</h2>
      <!-- 固定提示：绑定的会话会以建组人的身份运行，所以必须专用、权限最小。 -->
      <p class="hint hint--strong" data-test="guest-form-hint">{{ t('guests.form.hint') }}</p>
      <div class="fields">
        <label class="field">
          <span class="label">{{ t('guests.form.session') }}</span>
          <input v-model="form.session" class="input mono" :placeholder="t('guests.form.sessionPlaceholder')" data-test="guest-form-session" />
        </label>
        <label class="field">
          <span class="label">{{ t('guests.form.titleField') }}</span>
          <input v-model="form.title" class="input" :placeholder="t('guests.form.titlePlaceholder')" data-test="guest-form-title" />
        </label>
        <label class="field">
          <span class="label">{{ t('guests.form.project') }}</span>
          <input v-model="form.project" class="input mono" :placeholder="t('guests.form.projectPlaceholder')" data-test="guest-form-project" />
        </label>
        <label class="field">
          <span class="label">{{ t('guests.form.ttl') }}</span>
          <select v-model="form.ttl" class="input" data-test="guest-form-ttl">
            <option v-for="opt in ttlOptions" :key="opt.value" :value="opt.value">{{ opt.label }}</option>
          </select>
          <span class="field-hint">{{ t('guests.form.ttlHint') }}</span>
        </label>
      </div>
      <div class="form-actions">
        <button
          class="btn btn--primary"
          type="submit"
          :disabled="submitting || !!writeBlock"
          :title="writeBlock"
          data-test="guest-form-submit"
        >
          {{ submitting ? t('guests.form.submitting') : t('guests.form.submit') }}
        </button>
      </div>
      <p v-if="formError" class="err" role="alert" data-test="guest-form-error">{{ formError }}</p>
    </form>

    <!-- 建组结果：服务端 warnings + 只显示一次的邀请链接。 -->
    <section v-if="created && inviteShown" class="panel invite" data-test="guest-invite">
      <h2 class="panel-title">{{ t('guests.invite.title') }}</h2>
      <p v-if="warnings.length" class="warn-title">{{ t('guests.warn.title') }}</p>
      <ul v-if="warnings.length" class="warn-list" data-test="guest-warnings">
        <li v-for="(w, i) in warnings" :key="i" class="warn-item">{{ w }}</li>
      </ul>
      <p class="invite-url mono" data-test="guest-invite-url">{{ inviteUrl }}</p>
      <p class="hint" data-test="guest-invite-once">{{ t('guests.invite.once') }}</p>
      <div class="invite-actions">
        <button class="btn" type="button" data-test="guest-invite-copy" @click="copyInvite">
          {{ copied ? t('guests.invite.copied') : t('guests.invite.copy') }}
        </button>
        <RouterLink class="btn" :to="`/guests/${encodeURIComponent(created.id)}`" data-test="guest-invite-open">
          {{ t('guests.invite.openDetail') }}
        </RouterLink>
        <button class="btn" type="button" data-test="guest-invite-dismiss" @click="dismissInvite">
          {{ t('guests.invite.dismiss') }}
        </button>
      </div>
    </section>

    <p v-if="loading && groups.length === 0" class="dim" data-test="guests-loading">{{ t('guests.list.loading') }}</p>

    <div v-else-if="groups.length === 0" class="empty" data-test="guests-empty">
      <p class="empty-main">{{ t('guests.list.empty') }}</p>
      <p class="empty-hint">{{ t('guests.list.emptyHint') }}</p>
    </div>

    <ul v-else class="rows" data-test="guests-rows">
      <GuestGroupRow v-for="g in groups" :key="g.id" :group="g" :now-sec="nowSec" />
    </ul>
  </div>
</template>

<style scoped>
.page-head { display: flex; flex-wrap: wrap; align-items: flex-start; justify-content: space-between; gap: var(--s2); margin-bottom: var(--s3); }
.page-title { margin: 0; font-size: var(--fs-xl); font-weight: 600; color: var(--ink); }
.page-sub { margin: 2px 0 0; font-size: var(--fs-sm); color: var(--ink-3); }
.head-actions { display: flex; align-items: center; gap: var(--s2); }
.summary { font-size: var(--fs-sm); color: var(--ink-3); }
.panel { border: 1px solid var(--line); border-radius: var(--r-panel); background: var(--surface); padding: var(--s3); margin-bottom: var(--s3); }
.panel-title { margin: 0 0 var(--s2); font-size: var(--fs-md); color: var(--ink); }
.hint { margin: 0 0 var(--s2); font-size: var(--fs-sm); color: var(--ink-3); }
.hint--strong { color: var(--need-ink); }
.fields { display: flex; flex-wrap: wrap; gap: var(--s3); }
.field { display: flex; flex-direction: column; gap: 4px; flex: 1 1 200px; min-width: 0; }
.label { font-size: var(--fs-xs); color: var(--ink-3); }
.field-hint { font-size: var(--fs-xs); color: var(--ink-3); }
.input {
  min-height: 32px;
  padding: 4px var(--s2);
  font: inherit;
  font-size: var(--fs-sm);
  color: var(--ink);
  background: var(--surface-2);
  border: 1px solid var(--line);
  border-radius: var(--r-ctl);
}
.form-actions { display: flex; justify-content: flex-end; margin-top: var(--s3); }
.btn {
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
  text-decoration: none;
  cursor: pointer;
}
.btn:hover:not(:disabled) { border-color: var(--accent); color: var(--accent); }
.btn:disabled { opacity: 0.5; cursor: default; }
.btn--primary { background: var(--accent); color: var(--accent-ink); border-color: var(--accent); }
.btn--primary:hover:not(:disabled) { color: var(--accent-ink); background: var(--accent-hover); }
.invite { border-color: var(--accent); }
.invite-url { margin: 0 0 var(--s2); padding: 6px var(--s2); background: var(--surface-2); border: 1px dashed var(--line-strong); border-radius: var(--r-ctl); font-size: var(--fs-sm); overflow-wrap: anywhere; }
.invite-actions { display: flex; flex-wrap: wrap; gap: var(--s2); }
.warn-title { margin: 0 0 4px; font-size: var(--fs-sm); color: var(--need-ink); }
.warn-list { margin: 0 0 var(--s2); padding-left: 18px; font-size: var(--fs-sm); color: var(--need-ink); }
.warn-item { overflow-wrap: anywhere; }
.err { color: var(--fail); font-size: var(--fs-sm); margin: 0 0 var(--s3); overflow-wrap: anywhere; }
.dim { color: var(--ink-3); font-size: var(--fs-sm); }
.empty { border: 1px solid var(--line); border-radius: var(--r-panel); padding: 28px 14px; text-align: center; color: var(--ink-2); font-size: var(--fs-sm); }
.empty-main { margin: 0 0 var(--s2); }
.empty-hint { margin: 0; font-size: var(--fs-xs); color: var(--ink-3); }
.rows { display: flex; flex-direction: column; gap: var(--s2); margin: 0; padding: 0; list-style: none; }
@media (max-width: 760px) {
  .page-head { flex-direction: column; }
  .field { flex: 1 1 100%; }
}
</style>
