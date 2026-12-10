// 访客组详情页（/guests/:id，设计 2026-12-09-guest-chat-design.md T5）：
// 往来渲染（纯文本、秘密标记、附件）用 GuestConversation 直接 SSR 断言；页面接线（长轮询、
// 续期高亮、删除二次确认、422 只显示规则名）用 ?raw 读源码断言；一次性状态另有直接用例。
import { describe, expect, it } from 'vitest'
import { createSSRApp, h } from 'vue'
import { createMemoryHistory, createRouter } from 'vue-router'
import { renderToString } from 'vue/server-renderer'
import GuestGroupDetail from './GuestGroupDetail.vue'
import GuestConversation from '../components/GuestConversation.vue'
import { guestGroups as dict } from '../i18n/pages/guestGroups'
import { ApiError } from '../api/client'
import type { GuestOwnerMessage } from '../api/types'
import { guestDirKey, guestExpiringSoon, guestMessageKey, secretRulesOf, useDeleteConfirm, useInviteReveal } from '../utils/guestGroups'

const raw = (glob: Record<string, unknown>): string => Object.values(glob)[0] as string
const pageSrc = raw(import.meta.glob('./GuestGroupDetail.vue', { eager: true, query: '?raw', import: 'default' }))
const convoSrc = raw(import.meta.glob('../components/GuestConversation.vue', { eager: true, query: '?raw', import: 'default' }))

async function render(comp: unknown, props: Record<string, unknown> = {}, route = '/guests/gg-abc'): Promise<string> {
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [{ path: '/:p(.*)*', component: { render: () => null } }],
  })
  const app = createSSRApp({ render: () => h(comp as never, props as never) })
  app.use(router)
  await router.push(route)
  await router.isReady()
  return renderToString(app)
}

function decode(html: string): string {
  return html
    .replace(/&#39;/g, "'")
    .replace(/&quot;/g, '"')
    .replace(/&lt;/g, '<')
    .replace(/&gt;/g, '>')
    .replace(/&amp;/g, '&')
}

// withoutComments 去掉注释再看：注释里写「不许 v-html」这类说明是给人看的，不是渲染路径。
function withoutComments(src: string): string {
  return src
    .replace(/<!--[\s\S]*?-->/g, '')
    .replace(/\/\*[\s\S]*?\*\//g, '')
    .replace(/^\s*\/\/.*$/gm, '')
}

function msg(over: Partial<GuestOwnerMessage> = {}): GuestOwnerMessage {
  return {
    id: 3,
    member: 'gm-1',
    member_name: 'ann',
    dir: 'in',
    text: 'hello',
    at: 1_760_000_000,
    ...over,
  } as GuestOwnerMessage
}

describe('往来渲染（访客内容是纯文本）', () => {
  it('shows text containing markup as the literal characters', async () => {
    const out = await render(GuestConversation, {
      messages: [msg({ text: '<b>x</b> <img src=x onerror=alert(1)>' })],
      nowSec: 1_760_000_100,
    })
    // 原样显示成文字：出现转义后的尖括号，绝不出现真标签
    expect(out).toContain('&lt;b&gt;x&lt;/b&gt;')
    expect(out).toContain('&lt;img src=x onerror=alert(1)&gt;')
    expect(out).not.toContain('<b>x</b>')
    expect(out).not.toContain('<img src=x')
    expect(decode(out)).toContain('<b>x</b>')
  })

  it('escapes a guest-supplied member name and file name too', async () => {
    const out = await render(GuestConversation, {
      messages: [msg({ member_name: '<i>eve</i>', files: [{ id: 'gf-1', name: '<svg onload=x>.md', size: 12 }] })],
      nowSec: 1_760_000_100,
    })
    expect(out).not.toContain('<i>eve</i>')
    expect(out).toContain('&lt;i&gt;eve&lt;/i&gt;')
    expect(out).not.toContain('<svg')
    expect(out).toContain('&lt;svg onload=x&gt;.md')
  })

  it('labels the direction, the time and the attachments, and flags an incoming secret hit', async () => {
    const out = decode(
      await render(GuestConversation, {
        messages: [
          msg({ id: 1, dir: 'in', secret_hit: ['aws-key', 'ssh-private'], files: [{ id: 'gf-1', name: 'notes.md', size: 12 }] }),
          msg({ id: 2, dir: 'out', member_name: undefined }),
          msg({ id: 3, dir: 'sys', text: 'extended' }),
        ],
        nowSec: 1_760_000_100,
      }),
    )
    expect(out).toContain(dict.zh['guests.dir.in'])
    expect(out).toContain(dict.zh['guests.dir.out'])
    expect(out).toContain(dict.zh['guests.dir.sys'])
    // 入站「疑似含秘密」只列规则名
    expect(out).toContain('aws-key, ssh-private')
    expect(out).toContain('data-test="guest-msg-secret"')
    expect(out).toContain(dict.zh['guests.msg.files'])
  })

  it('uses one key per member-scoped message id and a key per direction', () => {
    expect(guestMessageKey({ member: 'gm-1', id: 4 })).toBe('gm-1:4')
    expect(guestMessageKey({ member: 'gm-2', id: 4 })).toBe('gm-2:4')
    expect(guestDirKey('in')).toBe('guests.dir.in')
    expect(guestDirKey('out')).toBe('guests.dir.out')
    expect(guestDirKey('sys')).toBe('guests.dir.sys')
  })
})

describe('/guests/:id 页面骨架', () => {
  it('renders the back link and falls back to the id as the title before the group loads', async () => {
    const out = decode(await render(GuestGroupDetail, { id: 'gg-abc' }))
    expect(out).toContain('data-test="guest-detail"')
    expect(out).toContain(dict.zh['guests.detail.back'])
    expect(out).toContain('href="/guests"')
    expect(out).toContain('gg-abc')
  })

  it('refreshes with the long poll on the messages route', () => {
    expect(pageSrc).toContain('listGuestMessages(props.id, { member, after: lastMessageID(), wait: 25 })')
    expect(pageSrc).toContain('mergeIncoming(incoming)')
    expect(pageSrc).toContain('onUnmounted(() => {')
    expect(pageSrc).toContain('stopped = true')
  })

  it('offers every action the owner side has', () => {
    for (const marker of [
      'data-test="guest-renew"',
      'data-test="guest-rebind"',
      'data-test="guest-reset-invite"',
      'data-test="guest-close"',
      'data-test="guest-delete"',
      'data-test="guest-member-kick"',
      'data-test="guest-reply-send"',
      'data-test="guest-reply-file"',
    ]) {
      expect(pageSrc, marker).toContain(marker)
    }
    // 未读数与成员状态直接来自 GET /v1/guest-groups/{id}
    expect(pageSrc).toContain("t('guests.detail.unread', { n: m.unread })")
    expect(pageSrc).toContain('guestMemberStateKey(m.status)')
  })
})

describe('剩余时间与续期', () => {
  it('highlights the remaining time and the renew button when under two hours are left', () => {
    const now = 1_760_000_000
    expect(guestExpiringSoon({ open: true, expires_at: now + 3599 }, now)).toBe(true)
    expect(guestExpiringSoon({ open: true, expires_at: now + 7200 }, now)).toBe(false)
    expect(guestExpiringSoon({ open: false, expires_at: now + 3599 }, now)).toBe(false)
    // 页面把同一个判定绑到剩余时间的文字与续期按钮上
    expect(pageSrc).toContain(":class=\"{ 'remaining--soon': expiringSoon }\"")
    expect(pageSrc).toContain(":class=\"{ 'renew--soon': expiringSoon }\"")
    expect(pageSrc).toContain('renewGuestGroup(props.id, renewTTL.value)')
  })
})

describe('删除要二次确认', () => {
  it('only exposes the confirm button after the first click', () => {
    const confirm = useDeleteConfirm()
    expect(confirm.asking.value).toBe(false)
    confirm.ask()
    expect(confirm.asking.value).toBe(true)
    confirm.cancel()
    expect(confirm.asking.value).toBe(false)
  })

  it('wires the first click to ask and the confirm panel to the real delete', () => {
    expect(pageSrc).toContain('@click="askDelete"')
    expect(pageSrc).toContain('v-if="deleteAsking"')
    expect(pageSrc).toContain('data-test="guest-delete-confirm"')
    expect(pageSrc).toContain('@click="removeGroup"')
    expect(pageSrc).toContain('deleteGuestGroup(props.id)')
    expect(pageSrc).toContain("t('guests.detail.deleteHint')")
  })
})

describe('出站被拒（422）只显示规则名', () => {
  it('reads the rules of the error body and never the content', () => {
    const err = new ApiError(422, 'refused')
    err.body = { error: 'refused', rules: ['aws-key'] }
    expect(secretRulesOf(err)).toEqual(['aws-key'])
    expect(pageSrc).toContain('const rules = secretRulesOf(e)')
    expect(pageSrc).toContain('secretRules.value = rules')
    expect(pageSrc).toContain("t('guests.detail.secretBlocked', { rules: secretRules.join(', ') })")
    // 不回显正文：报错里只有规则名
    expect(pageSrc).not.toContain('secretRules.value = [e.message]')
    expect(pageSrc).not.toContain('replyText.value = e.message')
  })
})

describe('邀请链接（详情页重置）', () => {
  it('reuses the one-time reveal state for the reset response', () => {
    const invite = useInviteReveal()
    invite.reveal('http://host/g/gg-abc#gi_new')
    expect(invite.shown.value).toBe(true)
    invite.dismiss()
    expect(invite.url.value).toBe('')
    expect(pageSrc).toContain('revealInvite(resp.invite_url)')
    expect(pageSrc).toContain('{{ inviteUrl }}')
    expect(pageSrc).toContain("t('guests.invite.once')")
    // 链接不进地址栏与浏览器存储
    expect(withoutComments(pageSrc)).not.toContain('localStorage')
    expect(withoutComments(pageSrc)).not.toContain('sessionStorage')
  })

  it('keeps the attachment download behind an authorized fetch', () => {
    expect(pageSrc).toContain('fetchGuestFile(props.id, file.id)')
    expect(pageSrc).toContain('URL.createObjectURL(blob)')
    expect(pageSrc).toContain('a.download = file.name')
  })
})

describe('安全：不解析 HTML / markdown', () => {
  it('never uses v-html, innerHTML or a markdown renderer in the page or the conversation', () => {
    for (const src of [pageSrc, convoSrc].map(withoutComments)) {
      expect(src).not.toContain('v-html')
      expect(src).not.toContain('innerHTML')
      expect(src).not.toContain('marked')
      expect(src).not.toContain('MarkdownBlock')
      expect(src).not.toContain('DocLinkText')
    }
  })
})

// 未读是留给绑定会话的 agent 的（唤醒信让它 gofer guest show --unread）：页面开着时不能自动
// 标已读，否则 agent 读不到这条消息。只有人点「标为已读」才标。
describe('guest group detail: read marks', () => {
  const code = pageSrc.replace(/\/\/[^\n]*/g, '')
  const fnBody = (name: string): string => {
    const start = code.indexOf(`function ${name}(`)
    expect(start, name).toBeGreaterThanOrEqual(0)
    const next = code.indexOf('\nfunction ', start + 1)
    const nextAsync = code.indexOf('\nasync function ', start + 1)
    const ends = [next, nextAsync].filter((i) => i > 0)
    return code.slice(start, ends.length ? Math.min(...ends) : undefined)
  }

  it('polling and refreshing never mark messages read', () => {
    expect(fnBody('pollLoop')).not.toContain('markGuestRead')
    expect(fnBody('refreshMessages')).not.toContain('markGuestRead')
    expect(fnBody('pollLoop')).not.toContain('markRead')
    expect(fnBody('refreshMessages')).not.toContain('markRead')
  })

  it('a person marks read with the button', () => {
    expect(fnBody('markReadNow')).toContain('markGuestRead(props.id, selected.value)')
    expect(pageSrc).toContain('data-test="guest-mark-read"')
    expect(pageSrc).toContain('@click="markReadNow"')
  })
})

// 本方回复的名字是收信人：写成「发给 <名字>」，不能紧跟在「你」后面像是你的名字。
describe('guest conversation: who a reply went to', () => {
  it('names the recipient of an outgoing message', async () => {
    const out = decode(
      await render(GuestConversation, {
        messages: [msg({ id: 1, dir: 'in', member_name: 'tom' }), msg({ id: 2, dir: 'out', member_name: 'tom' })],
        nowSec: 1_760_000_100,
      }),
    )
    const want = dict.zh['guests.msg.to'].replace('{name}', 'tom')
    expect(out).toContain(want)
    expect(out.split(want).length - 1).toBe(1) // only the reply, not the visitor's own message
  })
})
