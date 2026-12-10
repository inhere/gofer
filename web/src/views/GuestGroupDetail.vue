<script setup lang="ts">
// 访客组详情（/guests/:id，设计 2026-12-09-guest-chat-design.md）：成员与未读、按成员的往来、
// 回复（可带附件）、入站「疑似含秘密」标记、出站被拒时只显示命中的规则名、剩余时间与续期、
// 改绑会话、重置邀请链接（同样只显示一次）、关闭、删除二次确认、踢出。
//
// 刷新用 /v1/guest-groups/{id}/messages?wait= 长轮询：一条在途请求，组件卸载即停。
// 安全：往来正文、成员名、文件名一律按纯文本渲染（插值，不解析 HTML / markdown）；
// 邀请链接只在内存里显示一次——不进 URL、浏览器存储。
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import { RouterLink, useRouter } from 'vue-router'
import GuestConversation from '../components/GuestConversation.vue'
import {
  ApiError,
  closeGuestGroup,
  deleteGuestGroup,
  fetchGuestFile,
  getGuestGroup,
  kickGuestMember,
  listGuestMessages,
  markGuestRead,
  rebindGuestGroup,
  renewGuestGroup,
  replyGuestGroup,
  resetGuestInvite,
  uploadGuestFile,
} from '../api/client'
import { fmtDateTime, fmtDuration } from '../api/time'
import { t } from '../i18n'
import type { GuestFileRef, GuestGroupView, GuestMemberView, GuestOwnerMessage } from '../api/types'
import { useWhoami } from '../store/whoami'
import { pageWriteBlock } from '../utils/pageGate'
import { copyText } from '../utils/sessionMessaging'
import {
  GUEST_TTL_OPTIONS,
  guestExpiringSoon,
  guestMemberStateKey,
  guestMessageKey,
  guestRemainingSec,
  guestStateKey,
  secretRulesOf,
  useDeleteConfirm,
  useInviteReveal,
} from '../utils/guestGroups'

const props = defineProps<{ id: string }>()
const router = useRouter()
const { whoami } = useWhoami()
// 所有写操作都是 guest.manage（本人或 root 的 user 凭据）；只读上限一律灰显。
const writeBlock = computed(() => pageWriteBlock(whoami.value, { perms: ['guest.manage'] }))

const group = ref<GuestGroupView | null>(null)
const members = ref<GuestMemberView[]>([])
const messages = ref<GuestOwnerMessage[]>([])
// selected 是正在看 / 正在回复的成员 id；空 = 全部成员的往来。
const selected = ref('')
const loading = ref(false)
const error = ref('')
const missing = ref(false)
const actionError = ref('')
// secretRules 只在出站被拒（422）时有值：命中的规则名，不回显内容。
const secretRules = ref<string[]>([])
// busy 是正在跑的动作（renew / rebind / reset / close / delete / kick / reply），同一时刻只允许一个。
const busy = ref('')
const nowSec = ref(Math.floor(Date.now() / 1000))

const renewTTL = ref('24h')
const rebindInput = ref('')
const replyText = ref('')
const replyFile = ref<File | null>(null)
const uploading = ref(false)
const copied = ref(false)

const { url: inviteUrl, shown: inviteShown, reveal: revealInvite, dismiss: dismissInvite } = useInviteReveal()
const { asking: deleteAsking, ask: askDelete, cancel: cancelDelete } = useDeleteConfirm()

const renewOptions = computed(() => GUEST_TTL_OPTIONS.map((value) => ({ value, label: t(`guests.ttl.${value}`) })))
const activeMembers = computed(() => members.value.filter((m) => m.status === 'active'))
const target = computed(() => members.value.find((m) => m.id === selected.value) ?? null)
const remainingSec = computed(() => (group.value ? guestRemainingSec(group.value.expires_at, nowSec.value) : 0))
const expiringSoon = computed(() => (group.value ? guestExpiringSoon(group.value, nowSec.value) : false))
const stateKey = computed(() => (group.value ? guestStateKey(group.value, nowSec.value) : 'guests.state.open'))
const stateSlug = computed(() => stateKey.value.replace('guests.state.', ''))
const remainingText = computed(() =>
  remainingSec.value > 0 ? t('guests.remaining.label', { text: fmtDuration(remainingSec.value) }) : t('guests.remaining.none'),
)

function reason(e: unknown): string {
  return e instanceof Error ? e.message : String(e)
}

// ---- 读取 ----

async function load(): Promise<void> {
  loading.value = true
  nowSec.value = Math.floor(Date.now() / 1000)
  try {
    const resp = await getGuestGroup(props.id)
    group.value = resp.group
    members.value = resp.members ?? []
    // 选中的成员不在（被踢 / 退出 / 换组）时回到第一个在组里的成员；没有就显示全部。
    if (!members.value.some((m) => m.id === selected.value && m.status === 'active')) {
      selected.value = activeMembers.value[0]?.id ?? ''
    }
    error.value = ''
    missing.value = false
  } catch (e) {
    if (e instanceof ApiError && e.status === 404) {
      missing.value = true
    } else {
      error.value = t('guests.detail.err', { reason: reason(e) })
    }
  } finally {
    loading.value = false
  }
}

function lastMessageID(): number {
  return messages.value.reduce((max, m) => (m.id > max ? m.id : max), 0)
}

function mergeIncoming(list: GuestOwnerMessage[]): void {
  const seen = new Set(messages.value.map((m) => guestMessageKey(m)))
  const fresh = list.filter((m) => !seen.has(guestMessageKey(m)))
  if (fresh.length > 0) messages.value = [...messages.value, ...fresh]
}

// 已读只由人显式标记：未读是留给绑定会话的 agent 的（唤醒信让它用 gofer guest show --unread
// 读取），页面开着时自动标已读会让 agent 读不到这条消息。
const unreadShown = computed(() =>
  members.value.filter((m) => selected.value === '' || m.id === selected.value).reduce((n, m) => n + (m.unread ?? 0), 0),
)

function markReadNow(): void {
  void run('read', async () => {
    await markGuestRead(props.id, selected.value)
    await load()
  })
}

// refreshMessages 拉当前筛选下的全部往来（切换成员 / 刚回复后用）。
async function refreshMessages(): Promise<void> {
  try {
    const resp = await listGuestMessages(props.id, { member: selected.value })
    messages.value = resp.messages ?? []
  } catch (e) {
    if (!(e instanceof ApiError && (e.status === 404 || e.status === 410))) {
      actionError.value = t('guests.detail.errAction', { reason: reason(e) })
    }
  }
}

function sleep(ms: number): Promise<void> {
  return new Promise((resolve) => setTimeout(resolve, ms))
}

// 长轮询：一次一条在途请求；选中成员换了就当这条旧响应作废（下一轮按新成员拉）。
let stopped = false
let polling = false

async function pollLoop(): Promise<void> {
  if (polling) return
  polling = true
  try {
    while (!stopped && group.value?.open) {
      const member = selected.value
      try {
        const resp = await listGuestMessages(props.id, { member, after: lastMessageID(), wait: 25 })
        const incoming = resp.messages ?? []
        if (member === selected.value && incoming.length > 0) {
          mergeIncoming(incoming)
          await load() // 成员的未读数随之更新；不标已读（见 markReadNow）
        }
      } catch (e) {
        if (e instanceof ApiError && (e.status === 404 || e.status === 410)) break
        await sleep(2000)
      }
    }
  } finally {
    polling = false
  }
}

// ---- 写操作 ----

async function run(name: string, fn: () => Promise<void>): Promise<void> {
  if (busy.value) return
  busy.value = name
  actionError.value = ''
  secretRules.value = []
  try {
    await fn()
  } catch (e) {
    actionError.value = t('guests.detail.errAction', { reason: reason(e) })
  } finally {
    busy.value = ''
  }
}

function renew(): void {
  void run('renew', async () => {
    group.value = await renewGuestGroup(props.id, renewTTL.value)
    nowSec.value = Math.floor(Date.now() / 1000)
    await load()
  })
}

function rebind(): void {
  void run('rebind', async () => {
    group.value = await rebindGuestGroup(props.id, rebindInput.value.trim())
    rebindInput.value = ''
    await load()
  })
}

function resetInvite(): void {
  void run('reset', async () => {
    const resp = await resetGuestInvite(props.id)
    copied.value = false
    revealInvite(resp.invite_url)
  })
}

function closeGroup(): void {
  void run('close', async () => {
    await closeGuestGroup(props.id)
    await load()
  })
}

function removeGroup(): void {
  void run('delete', async () => {
    await deleteGuestGroup(props.id)
    cancelDelete()
    void router.push('/guests')
  })
}

function kick(m: GuestMemberView): void {
  void run('kick', async () => {
    await kickGuestMember(props.id, m.id)
    await load()
  })
}

function selectMember(id: string): void {
  if (selected.value === id) return
  selected.value = id
}

async function copyInvite(): Promise<void> {
  copied.value = await copyText(inviteUrl.value)
}

function dismissInvitePanel(): void {
  dismissInvite()
  copied.value = false
}

function onFilePick(ev: Event): void {
  const input = ev.target as HTMLInputElement | null
  replyFile.value = input?.files?.[0] ?? null
}

// sendReply 先传附件再发正文；出站被拒（422）时把命中的规则名摆出来，绝不回显内容。
async function sendReply(): Promise<void> {
  const member = target.value
  if (!member) {
    actionError.value = t('guests.detail.replyNeedMember')
    return
  }
  const text = replyText.value.trim()
  if (!text && !replyFile.value) return
  if (busy.value) return
  actionError.value = ''
  secretRules.value = []
  busy.value = 'reply'
  try {
    const files: string[] = []
    if (replyFile.value) {
      uploading.value = true
      try {
        const ref = await uploadGuestFile(props.id, member.id, replyFile.value, replyFile.value.name)
        files.push(ref.id)
      } catch (e) {
        actionError.value = t('guests.detail.errUpload', { reason: reason(e) })
        return
      } finally {
        uploading.value = false
      }
    }
    try {
      await replyGuestGroup(props.id, { member: member.id, text, files })
    } catch (e) {
      const rules = secretRulesOf(e)
      if (rules.length > 0) {
        secretRules.value = rules
      } else {
        actionError.value = t('guests.detail.errAction', { reason: reason(e) })
      }
      return
    }
    replyText.value = ''
    replyFile.value = null
    await refreshMessages()
  } finally {
    busy.value = ''
  }
}

// 附件下载要带 Authorization：取字节转 blob，再走一次临时 <a download>。
async function download(file: GuestFileRef): Promise<void> {
  try {
    const blob = await fetchGuestFile(props.id, file.id)
    const url = URL.createObjectURL(blob)
    try {
      const a = document.createElement('a')
      a.href = url
      a.download = file.name
      a.click()
    } finally {
      URL.revokeObjectURL(url)
    }
  } catch (e) {
    actionError.value = t('guests.detail.errAction', { reason: reason(e) })
  }
}

// 换成员：清掉旧往来、立刻拉新的，长轮询自己会换到新成员。
watch(selected, () => {
  messages.value = []
  void refreshMessages()
})

onMounted(async () => {
  await load()
  await refreshMessages()
  void pollLoop()
})

onUnmounted(() => {
  stopped = true
})
</script>

<template>
  <main class="page guest-detail" data-test="guest-detail">
    <header class="page-head">
      <div class="head-main">
        <RouterLink class="back" to="/guests" data-test="guest-detail-back">{{ t('guests.detail.back') }}</RouterLink>
        <h1 class="page-title" data-test="guest-detail-title">{{ group?.title || id }}</h1>
        <p v-if="group" class="meta mono">
          <span>{{ t('guests.detail.project') }} {{ group.project || '—' }}</span>
          <span>{{ t('guests.detail.session') }} {{ group.session_id }}</span>
          <span>{{ t('guests.detail.expires') }} {{ fmtDateTime(group.expires_at) }}</span>
        </p>
        <p v-if="group && !group.open && group.close_reason" class="meta">
          {{ t('guests.detail.closeReason', { reason: group.close_reason }) }}
        </p>
      </div>
      <div v-if="group" class="head-actions">
        <span class="state" :class="`state--${stateSlug}`" data-test="guest-detail-state">{{ t(stateKey) }}</span>
        <span class="remaining mono" :class="{ 'remaining--soon': expiringSoon }" data-test="guest-detail-remaining">
          {{ remainingText }}
        </span>
        <select v-model="renewTTL" class="input input--sm" data-test="guest-renew-ttl" :aria-label="t('guests.form.ttl')">
          <option v-for="opt in renewOptions" :key="opt.value" :value="opt.value">{{ opt.label }}</option>
        </select>
        <button
          class="btn renew"
          :class="{ 'renew--soon': expiringSoon }"
          type="button"
          :disabled="!group.open || busy === 'renew' || !!writeBlock"
          :title="writeBlock || t('guests.detail.renewTitle')"
          data-test="guest-renew"
          @click="renew"
        >
          {{ busy === 'renew' ? t('guests.detail.renewing') : t('guests.remaining.renew') }}
        </button>
      </div>
    </header>

    <p v-if="error" class="err" role="alert" data-test="guest-detail-error">{{ error }}</p>
    <p v-else-if="loading && !group" class="dim" data-test="guest-detail-loading">{{ t('guests.detail.loading') }}</p>
    <p v-if="missing" class="dim" data-test="guest-detail-missing">{{ t('guests.detail.missing') }}</p>
    <p v-if="actionError" class="err" role="alert" data-test="guest-action-error">{{ actionError }}</p>

    <!-- 重置邀请链接的结果：与建组同一个「只显示一次」规则。 -->
    <section v-if="inviteShown" class="panel invite" data-test="guest-invite">
      <h2 class="panel-title">{{ t('guests.invite.title') }}</h2>
      <p class="invite-url mono" data-test="guest-invite-url">{{ inviteUrl }}</p>
      <p class="hint" data-test="guest-invite-once">{{ t('guests.invite.once') }}</p>
      <p class="hint">{{ t('guests.invite.resetHint') }}</p>
      <div class="row">
        <button class="btn" type="button" data-test="guest-invite-copy" @click="copyInvite">
          {{ copied ? t('guests.invite.copied') : t('guests.invite.copy') }}
        </button>
        <button class="btn" type="button" data-test="guest-invite-dismiss" @click="dismissInvitePanel">
          {{ t('guests.invite.dismiss') }}
        </button>
      </div>
    </section>

    <template v-if="group">
      <section class="panel" data-test="guest-members">
        <h2 class="panel-title">{{ t('guests.detail.members') }}</h2>
        <p v-if="members.length === 0" class="dim" data-test="guest-members-empty">{{ t('guests.detail.noMembers') }}</p>
        <ul v-else class="member-list">
          <li v-for="m in members" :key="m.id" class="member" :class="{ 'member--sel': m.id === selected }">
            <button
              class="member-main"
              type="button"
              :class="{ 'member-main--off': m.status !== 'active' }"
              data-test="guest-member-select"
              @click="selectMember(m.id)"
            >
              <span class="member-name">{{ m.name }}</span>
              <span class="chip">{{ t(guestMemberStateKey(m.status)) }}</span>
              <span v-if="m.unread > 0" class="chip chip--need" data-test="guest-member-unread">
                {{ t('guests.detail.unread', { n: m.unread }) }}
              </span>
            </button>
            <button
              class="btn btn--danger"
              type="button"
              :disabled="m.status !== 'active' || busy === 'kick' || !!writeBlock"
              :title="writeBlock || t('guests.detail.kickTitle')"
              data-test="guest-member-kick"
              @click="kick(m)"
            >
              {{ t('guests.detail.kick') }}
            </button>
          </li>
        </ul>
      </section>

      <section class="panel" data-test="guest-convo-panel">
        <div class="panel-head">
          <h2 class="panel-title">{{ t('guests.detail.conversation') }}</h2>
          <div class="row">
            <button class="chip chip--btn" :class="{ 'chip--on': selected === '' }" type="button" data-test="guest-convo-all" @click="selectMember('')">
              {{ t('guests.detail.memberAll') }}
            </button>
            <button
              v-if="unreadShown > 0"
              class="btn"
              type="button"
              :disabled="busy === 'read' || !group.open"
              :title="t('guests.detail.markReadTitle')"
              data-test="guest-mark-read"
              @click="markReadNow"
            >
              {{ t('guests.detail.markRead', { n: unreadShown }) }}
            </button>
          </div>
        </div>
        <GuestConversation v-if="messages.length > 0" :messages="messages" :now-sec="nowSec" @download="download" />
        <p v-else class="dim" data-test="guest-convo-empty">{{ t('guests.detail.emptyConversation') }}</p>
      </section>

      <section class="panel" data-test="guest-reply">
        <h2 class="panel-title">
          {{ target ? t('guests.detail.replyTo', { name: target.name }) : t('guests.detail.replyNeedMember') }}
        </h2>
        <p class="hint">{{ t('guests.detail.replyHint') }}</p>
        <textarea v-model="replyText" class="input" rows="3" :placeholder="t('guests.detail.replyPlaceholder')" data-test="guest-reply-text" />
        <div class="row">
          <label class="file-pick">
            <span class="label">{{ t('guests.detail.attach') }}</span>
            <input type="file" data-test="guest-reply-file" @change="onFilePick" />
          </label>
          <span class="hint">{{ replyFile ? t('guests.detail.attachSelected', { name: replyFile.name }) : t('guests.detail.attachNone') }}</span>
          <button v-if="replyFile" class="btn" type="button" data-test="guest-reply-file-clear" @click="replyFile = null">
            {{ t('guests.detail.attachClear') }}
          </button>
        </div>
        <p class="hint">{{ t('guests.detail.attachHint') }}</p>
        <p v-if="uploading" class="hint" data-test="guest-reply-uploading">{{ t('guests.detail.uploading') }}</p>
        <p v-if="secretRules.length > 0" class="err" role="alert" data-test="guest-secret-blocked">
          {{ t('guests.detail.secretBlocked', { rules: secretRules.join(', ') }) }}
        </p>
        <div class="row row--end">
          <button
            class="btn btn--primary"
            type="button"
            :disabled="!target || busy === 'reply' || !!writeBlock"
            :title="writeBlock || t('guests.detail.replyNeedMember')"
            data-test="guest-reply-send"
            @click="sendReply"
          >
            {{ busy === 'reply' ? t('guests.detail.replying') : t('guests.detail.reply') }}
          </button>
        </div>
      </section>

      <section class="panel" data-test="guest-acts">
        <h2 class="panel-title">{{ t('guests.detail.rebind') }}</h2>
        <div class="row">
          <input v-model="rebindInput" class="input mono" :placeholder="t('guests.detail.rebindPlaceholder')" data-test="guest-rebind-input" />
          <button class="btn" type="button" :disabled="busy === 'rebind' || !!writeBlock" :title="writeBlock" data-test="guest-rebind" @click="rebind">
            {{ busy === 'rebind' ? t('guests.detail.rebinding') : t('guests.detail.rebindSubmit') }}
          </button>
        </div>
        <div class="row row--wrap">
          <button class="btn" type="button" :disabled="busy === 'reset' || !!writeBlock" :title="writeBlock" data-test="guest-reset-invite" @click="resetInvite">
            {{ busy === 'reset' ? t('guests.detail.resetting') : t('guests.detail.resetInvite') }}
          </button>
          <button class="btn" type="button" :disabled="!group.open || busy === 'close' || !!writeBlock" :title="writeBlock" data-test="guest-close" @click="closeGroup">
            {{ busy === 'close' ? t('guests.detail.closing') : t('guests.detail.close') }}
          </button>
          <!-- 删除要二次确认：先问一次，确认按钮才出现。 -->
          <button class="btn btn--danger" type="button" :disabled="!!writeBlock" :title="writeBlock" data-test="guest-delete" @click="askDelete">
            {{ t('guests.detail.delete') }}
          </button>
        </div>
        <div v-if="deleteAsking" class="confirm" data-test="guest-delete-confirm">
          <p class="hint">{{ t('guests.detail.deleteAsk') }} {{ t('guests.detail.deleteHint') }}</p>
          <div class="row">
            <button class="btn btn--danger" type="button" :disabled="busy === 'delete' || !!writeBlock" data-test="guest-delete-yes" @click="removeGroup">
              {{ t('guests.detail.deleteYes') }}
            </button>
            <button class="btn" type="button" data-test="guest-delete-no" @click="cancelDelete">{{ t('guests.detail.deleteNo') }}</button>
          </div>
        </div>
      </section>
    </template>
  </main>
</template>

<style scoped>
.page-head { display: flex; flex-wrap: wrap; align-items: flex-start; justify-content: space-between; gap: var(--s2); margin-bottom: var(--s3); }
.head-main { min-width: 0; }
.back { font-size: var(--fs-sm); color: var(--ink-3); }
.back:hover { color: var(--accent); }
.page-title { margin: var(--s1) 0 0; font-size: var(--fs-xl); font-weight: 600; color: var(--ink); overflow-wrap: anywhere; }
.meta { display: flex; flex-wrap: wrap; gap: var(--s2); margin: var(--s1) 0 0; font-size: var(--fs-xs); color: var(--ink-3); overflow-wrap: anywhere; }
.head-actions { display: flex; flex-wrap: wrap; align-items: center; gap: var(--s2); }
.state { padding: 1px 8px; border: 1px solid var(--line-strong); border-radius: var(--r-chip); font-size: var(--fs-xs); color: var(--ink-2); }
.state--open { color: var(--done); border-color: var(--done); }
.state--expiring { color: var(--need-ink); border-color: var(--need); }
.state--expired, .state--closed { color: var(--ink-3); }
.remaining { font-size: var(--fs-sm); color: var(--ink-2); }
.remaining--soon { color: var(--need-ink); }
.panel { border: 1px solid var(--line); border-radius: var(--r-panel); background: var(--surface); padding: var(--s3); margin-bottom: var(--s3); }
.panel-head { display: flex; flex-wrap: wrap; align-items: center; justify-content: space-between; gap: var(--s2); }
.panel-title { margin: 0 0 var(--s2); font-size: var(--fs-md); color: var(--ink); }
.hint { margin: 0 0 var(--s2); font-size: var(--fs-sm); color: var(--ink-3); }
.dim { color: var(--ink-3); font-size: var(--fs-sm); }
.err { color: var(--fail); font-size: var(--fs-sm); margin: 0 0 var(--s3); overflow-wrap: anywhere; }
.invite { border-color: var(--accent); }
.invite-url { margin: 0 0 var(--s2); padding: 6px var(--s2); background: var(--surface-2); border: 1px dashed var(--line-strong); border-radius: var(--r-ctl); font-size: var(--fs-sm); overflow-wrap: anywhere; }
.row { display: flex; flex-wrap: wrap; align-items: center; gap: var(--s2); }
.row--wrap { flex-wrap: wrap; margin-top: var(--s2); }
.row--end { justify-content: flex-end; margin-top: var(--s2); }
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
  cursor: pointer;
}
.btn:hover:not(:disabled) { border-color: var(--accent); color: var(--accent); }
.btn:disabled { opacity: 0.5; cursor: default; }
.btn--primary { background: var(--accent); color: var(--accent-ink); border-color: var(--accent); }
.btn--primary:hover:not(:disabled) { color: var(--accent-ink); background: var(--accent-hover); }
.btn--danger { color: var(--fail); border-color: var(--fail); }
.renew--soon { border-color: var(--need); color: var(--need-ink); }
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
.input--sm { min-height: 28px; }
textarea.input { width: 100%; resize: vertical; }
.label { font-size: var(--fs-xs); color: var(--ink-3); }
.file-pick { display: inline-flex; align-items: center; gap: var(--s2); font-size: var(--fs-sm); color: var(--ink-3); }
.member-list { display: flex; flex-direction: column; gap: var(--s2); margin: 0; padding: 0; list-style: none; }
.member { display: flex; align-items: center; justify-content: space-between; gap: var(--s2); padding: 6px var(--s2); border: 1px solid var(--line); border-radius: var(--r-panel); background: var(--surface-2); }
.member--sel { border-color: var(--accent); }
.member-main { display: flex; flex-wrap: wrap; align-items: center; gap: var(--s2); flex: 1 1 auto; padding: 0; background: none; border: 0; color: var(--ink); font: inherit; font-size: var(--fs-sm); text-align: left; cursor: pointer; }
.member-main--off { color: var(--ink-3); }
.member-name { overflow-wrap: anywhere; }
.chip { padding: 1px 6px; border: 1px solid var(--line-strong); border-radius: var(--r-chip); font-size: var(--fs-xs); color: var(--ink-2); }
.chip--need { color: var(--need-ink); border-color: var(--need); }
.chip--btn { background: var(--surface-2); cursor: pointer; font: inherit; font-size: var(--fs-xs); padding: 2px 8px; }
.chip--on { border-color: var(--accent); color: var(--accent); }
.confirm { margin-top: var(--s2); padding: var(--s2); border: 1px solid var(--fail); border-radius: var(--r-panel); }
@media (max-width: 760px) {
  .page-head { flex-direction: column; }
  .btn { min-height: 40px; }
}
</style>
