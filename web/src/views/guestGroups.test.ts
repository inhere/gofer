// 访客组列表页（/guests，设计 2026-12-09-guest-chat-design.md T5）：
// 页头与建组表单能 SSR 渲染的直接渲染；点击 / 请求 / 一次性状态用 ?raw 读源码断言接线；
// 纯逻辑（邀请链接只显示一次、有效期、剩余时间、状态、422 规则名）另有直接用例。
import { describe, expect, it } from 'vitest'
import { createSSRApp, h } from 'vue'
import { createMemoryHistory, createRouter } from 'vue-router'
import { renderToString } from 'vue/server-renderer'
import GuestGroups from './GuestGroups.vue'
import GuestGroupRow from '../components/GuestGroupRow.vue'
import { guestGroups as dict } from '../i18n/pages/guestGroups'
import { routes } from '../router.routes'
import { SHELL_NAV_GROUPS } from '../utils/shell'
import {
  GUEST_TTL_MAX_SEC,
  guestExpiringSoon,
  guestMemberStateKey,
  guestRemainingSec,
  guestStateKey,
  guestTTLSeconds,
  guestTTLValid,
  secretRulesOf,
  useInviteReveal,
} from '../utils/guestGroups'
import { ApiError } from '../api/client'
import type { GuestGroupView } from '../api/types'

const raw = (glob: Record<string, unknown>): string => Object.values(glob)[0] as string
const pageSrc = raw(import.meta.glob('./GuestGroups.vue', { eager: true, query: '?raw', import: 'default' }))
const rowSrc = raw(import.meta.glob('../components/GuestGroupRow.vue', { eager: true, query: '?raw', import: 'default' }))

async function render(comp: unknown, route = '/guests', props: Record<string, unknown> = {}): Promise<string> {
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

function group(over: Partial<GuestGroupView> = {}): GuestGroupView {
  return {
    id: 'gg-abc',
    title: 'feedback',
    project: 'p-one',
    session_id: 'sess-1',
    owner: 'kzl',
    status: 'open',
    open: true,
    created_at: 1_760_000_000,
    expires_at: 1_760_086_400,
    limits: {
      max_members: 10,
      per_minute: 30,
      max_body: 65536,
      max_msgs_member: 2000,
      max_body_member: 20971520,
      max_body_group: 104857600,
      max_file: 1048576,
      max_files_member: 10485760,
      max_files_group: 20971520,
      polls_member: 2,
      sockets_member: 1,
      joins_minute: 10,
      owner_polls_per_group: 4,
    },
    members: 2,
    ...over,
  } as GuestGroupView
}

describe('/guests 页头与建组表单', () => {
  it('renders the header, the dedicated-session hint and the form fields from the page dictionary', async () => {
    const html = decode(await render(GuestGroups))
    expect(html).toContain(dict.zh['guests.list.title'])
    expect(html).toContain(dict.zh['guests.list.subtitle'])
    // 建组表单正上方的固定提示：绑定的会话以你的身份运行。
    expect(html).toContain('data-test="guest-form-hint"')
    expect(html).toContain(dict.zh['guests.form.hint'])
    for (const key of ['guests.form.session', 'guests.form.titleField', 'guests.form.project', 'guests.form.ttl']) {
      expect(html).toContain(dict.zh[key])
    }
    expect(html).toContain(dict.zh['guests.form.submit'])
    // 有效期默认 24 小时，最长 7 天。
    expect(html).toContain(dict.zh['guests.form.ttlHint'])
    expect(html).toMatch(/<option[^>]*value="24h"[^>]*>/)
    expect(html).toContain(dict.zh['guests.ttl.7d'])
  })

  it('leaves the invite link out of server rendering (it only exists after a create)', async () => {
    const html = decode(await render(GuestGroups))
    expect(html).not.toContain('data-test="guest-invite"')
    expect(html).not.toContain('data-test="guest-warnings"')
  })

  it('is reachable at /guests and in the 协作 sidebar group', () => {
    const route = routes.find((r) => r.path === '/guests')
    expect(route?.name).toBe('guests')
    expect(route?.component).toBeTypeOf('function')
    const detail = routes.find((r) => r.path === '/guests/:id')
    expect(detail?.name).toBe('guest-group-detail')
    const collab = SHELL_NAV_GROUPS.find((g) => g.key === 'nav.group.collab')
    const item = collab?.items.find((i) => i.to === '/guests')
    expect(item?.key).toBe('nav.guests')
    expect(item?.icon).toBe('guests')
  })
})

describe('/guests 一行访客组', () => {
  it('shows title, project, bound session, member count, remaining time and state', async () => {
    const now = 1_760_000_000
    const out = decode(await render(GuestGroupRow, '/guests', { group: group(), nowSec: now }))
    expect(out).toContain('feedback')
    expect(out).toContain('p-one')
    expect(out).toContain('sess-1')
    expect(out).toContain(`${dict.zh['guests.detail.members']} 2`)
    expect(out).toContain(dict.zh['guests.state.open'])
    // 剩余 24 小时（fmtDuration 是语言中立的 24h00m）
    expect(out).toContain('24h00m')
    // 行链到详情
    expect(out).toContain('href="/guests/gg-abc"')
  })

  it('renders a guest-supplied title as text, never as markup', async () => {
    const out = await render(GuestGroupRow, '/guests', { group: group({ title: '<b>x</b>' }), nowSec: 1_760_000_000 })
    expect(out).not.toContain('<b>x</b>')
    expect(out).toContain('&lt;b&gt;x&lt;/b&gt;')
  })

  it('marks an expired group and one that closed', async () => {
    const now = 1_760_100_000
    expect(guestStateKey(group({ open: false, status: 'open' }), now)).toBe('guests.state.expired')
    expect(guestStateKey(group({ open: false, status: 'closed' }), now)).toBe('guests.state.closed')
  })
})

describe('建组结果的邀请链接只显示一次', () => {
  it('reveals the URL once and has no way back after dismiss', () => {
    const invite = useInviteReveal()
    expect(invite.shown.value).toBe(false)
    invite.reveal('http://host/g/gg-abc#gi_secret')
    expect(invite.shown.value).toBe(true)
    expect(invite.url.value).toBe('http://host/g/gg-abc#gi_secret')
    invite.dismiss()
    expect(invite.shown.value).toBe(false)
    expect(invite.url.value).toBe('')
    // 再 dismiss 也不会把旧链接找回来；唯一的来源是服务端的下一次响应。
    invite.dismiss()
    expect(invite.url.value).toBe('')
  })

  it('wires the create response into that one-time state and keeps it out of storage / URL', () => {
    expect(pageSrc).toContain('useInviteReveal()')
    expect(pageSrc).toContain('revealInvite(resp.invite_url)')
    expect(pageSrc).toContain('dismissInvite()')
    expect(pageSrc).toContain('{{ inviteUrl }}')
    expect(pageSrc).toContain("t('guests.invite.once')")
    // 链接不进地址栏，也不进浏览器存储
    expect(withoutComments(pageSrc)).not.toContain('localStorage')
    expect(withoutComments(pageSrc)).not.toContain('sessionStorage')
    expect(pageSrc).not.toContain('router.push({ path: invite')
    expect(withoutComments(rowSrc)).not.toContain('localStorage')
    expect(withoutComments(rowSrc)).not.toContain('sessionStorage')
  })
})

describe('建组表单：服务端 warnings 与报错', () => {
  it('shows the warnings the server returned, each as plain text', () => {
    expect(pageSrc).toContain('warnings.value = resp.warnings ?? []')
    expect(pageSrc).toContain('v-for="(w, i) in warnings"')
    expect(pageSrc).toContain('{{ w }}')
    expect(pageSrc).toContain("t('guests.warn.title')")
    // 建组失败（含 403 / 400）走一句可读的错误
    expect(pageSrc).toContain("t('guests.form.err'")
    expect(pageSrc).toContain("t('guests.form.sessionRequired'")
  })

  it('reads 422 rule names out of the error body without any content', () => {
    const err = new ApiError(422, 'refused', 'guest: the message contains a secret')
    err.body = { error: 'refused', detail: 'guest: the message contains a secret', rules: ['aws-key', 'ssh-private'] }
    expect(secretRulesOf(err)).toEqual(['aws-key', 'ssh-private'])
    expect(secretRulesOf(new ApiError(500, 'boom'))).toEqual([])
    expect(secretRulesOf(null)).toEqual([])
    expect(secretRulesOf({ body: { rules: 'not-a-list' } })).toEqual([])
  })
})

describe('有效期与剩余时间', () => {
  it('reads the server TTL syntax and refuses anything above 7 days', () => {
    expect(guestTTLSeconds('24h')).toBe(86_400)
    expect(guestTTLSeconds('90m')).toBe(5_400)
    expect(guestTTLSeconds('2d')).toBe(172_800)
    expect(guestTTLSeconds('')).toBe(0)
    expect(guestTTLSeconds('soon')).toBe(0)
    expect(guestTTLValid('24h')).toBe(true)
    expect(guestTTLValid('7d')).toBe(true)
    expect(guestTTLValid('8d')).toBe(false)
    expect(GUEST_TTL_MAX_SEC).toBe(7 * 24 * 3600)
  })

  it('highlights the renew button when under two hours are left', () => {
    const now = 1_760_000_000
    expect(guestExpiringSoon(group({ expires_at: now + 3600 }), now)).toBe(true)
    expect(guestExpiringSoon(group({ expires_at: now + 2 * 3600 }), now)).toBe(false)
    expect(guestExpiringSoon(group({ expires_at: now + 60, open: false }), now)).toBe(false)
    expect(guestRemainingSec(now + 90, now)).toBe(90)
    expect(guestRemainingSec(now - 90, now)).toBe(0)
    expect(guestStateKey(group({ expires_at: now + 3600 }), now)).toBe('guests.state.expiring')
    expect(guestStateKey(group({ expires_at: now + 3600 * 5 }), now)).toBe('guests.state.open')
  })

  it('names the three member states the server uses', () => {
    expect(guestMemberStateKey('active')).toBe('guests.member.active')
    expect(guestMemberStateKey('left')).toBe('guests.member.left')
    expect(guestMemberStateKey('kicked')).toBe('guests.member.kicked')
  })
})

describe('安全：访客内容只按纯文本渲染', () => {
  it('never uses v-html, innerHTML or a markdown renderer on this page', () => {
    for (const src of [pageSrc, rowSrc].map(withoutComments)) {
      expect(src).not.toContain('v-html')
      expect(src).not.toContain('innerHTML')
      expect(src).not.toContain('marked')
      expect(src).not.toContain('MarkdownBlock')
      expect(src).not.toContain('DocLinkText')
    }
  })
})
