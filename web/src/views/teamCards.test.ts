// 「等我」里的团队卡（计划 2026-11-26-team-plan.md §2.6，3b）：kind=team 的三种 subtype
// （leader 连续缺评估 / 转发被回环防护改送 leader / 成员全部离线而还有信待送）在三个注意力面
// （今天页决策卡、收件箱条目、顶部弹卡）上要能分辨，点开都跳团队页 /team?id=。
//
// 卡片文案与标题摘要由服务端按语言给出；前端只补「哪一类」的标签与跳转目标。
import { describe, expect, it } from 'vitest'
import { createSSRApp, h } from 'vue'
import { createMemoryHistory, createRouter } from 'vue-router'
import { renderToString } from 'vue/server-renderer'
import type { InboxItem } from '../api/inbox'
import type { TodayCard } from '../api/today'
import { dicts, t } from '../i18n'
import DecisionCard from '../components/today/DecisionCard.vue'
import { itemLink } from '../utils/inbox'
import { cardLink } from '../utils/today'
import { popLink } from '../utils/waitingPop'
import { TEAM_SUBTYPES, teamCardLabel, teamSubtypeOfKey } from '../utils/team'

const raw = (glob: Record<string, unknown>): string => Object.values(glob)[0] as string
const cardSrc = raw(import.meta.glob('../components/today/DecisionCard.vue', { eager: true, query: '?raw', import: 'default' }))
const inboxSrc = raw(import.meta.glob('./Inbox.vue', { eager: true, query: '?raw', import: 'default' }))
const popSrc = raw(import.meta.glob('../ui/WaitingPopCard.vue', { eager: true, query: '?raw', import: 'default' }))

function teamCard(over: Partial<TodayCard> = {}): TodayCard {
  return {
    key: 'team:t1',
    kind: 'team',
    tag: '',
    urgency: 'normal',
    blocks: { score: 0, items: 0 },
    title: 'team "crew" needs you',
    waiting_since: 1_760_000_000,
    activity_at: 1_760_000_000,
    summary: 'leader missed its evaluation',
    refs: { team_id: 't1' },
    actions: [{ id: 'open', label: 'open', style: 'link', value: '/team?id=t1' }],
    advice: null,
    waiting: 'attention',
    ...over,
  }
}

async function renderCard(card: TodayCard): Promise<string> {
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [{ path: '/:p(.*)*', component: { render: () => null } }],
  })
  const app = createSSRApp({ render: () => h(DecisionCard, { card, nowSec: 1_760_000_100 }) })
  app.use(router)
  return renderToString(app)
}

function inboxItem(over: Partial<InboxItem> = {}): InboxItem {
  return {
    key: 'team:t1',
    column: 'action',
    kind: 'team',
    title: 'team "crew" needs you',
    summary: 'leader missed its evaluation',
    source_revision: 'r1',
    state: 'unread',
    actions: [],
    refs: { team_id: 't1' },
    activity_at: 1_760_000_000,
    waiting: 'attention',
    ...over,
  }
}

describe('the three team card subtypes', () => {
  it('gives each subtype its own label in both languages', () => {
    for (const subtype of TEAM_SUBTYPES) {
      for (const loc of ['zh-CN', 'en-US'] as const) {
        expect(dicts[loc][`today.team.${subtype}`], `${loc} ${subtype}`).toBeTruthy()
        expect(dicts[loc]['today.kind.team'], `${loc} kind`).toBeTruthy()
      }
      expect(teamCardLabel('team', subtype)).toBe(t(`today.team.${subtype}`))
      // 三种互不相同（界面上能分辨）
      expect(new Set(TEAM_SUBTYPES.map((s) => teamCardLabel('team', s))).size).toBe(3)
    }
  })

  it('falls back to the generic team label for an unknown subtype', () => {
    expect(teamCardLabel('team', 'brand_new')).toBe(t('today.kind.team'))
    expect(teamCardLabel('team', undefined)).toBe(t('today.kind.team'))
    // 其它 kind 不接管
    expect(teamCardLabel('review', 'missing_eval')).toBe('')
  })

  it('reads the subtype back out of the card key when the item does not carry it', () => {
    // 收件箱条目没有 subtype 字段：服务端的 key 是 team:<id>（missing_eval）或 team:<id>:<kind>
    expect(teamSubtypeOfKey(undefined, 'team:t1')).toBe('')
    expect(teamSubtypeOfKey(undefined, 'team:t1:relay_handed')).toBe('relay_handed')
    expect(teamSubtypeOfKey(undefined, 'team:t1:members_offline')).toBe('members_offline')
    expect(teamSubtypeOfKey(undefined, 'team:t1:brand_new')).toBe('')
    expect(teamSubtypeOfKey('missing_eval', 'team:t1')).toBe('missing_eval')
  })
})

describe('opening a team card', () => {
  it('sends every subtype to the team page of its own team', () => {
    for (const subtype of TEAM_SUBTYPES) {
      const card = teamCard({ key: `team:t1:${subtype}`, subtype, waiting_label: t(`today.team.${subtype}`) })
      expect(cardLink(card)).toBe('/team?id=t1')
      expect(itemLink(inboxItem({ key: card.key }))).toBe('/team?id=t1')
    }
    // 没有团队 id 时打开团队页自己的空状态
    expect(cardLink(teamCard({ refs: {} }))).toBe('/team')
    expect(itemLink(inboxItem({ refs: {} }))).toBe('/team')
  })

  it('encodes the id and prefers the team page over the generic refs fallbacks', () => {
    expect(cardLink(teamCard({ refs: { team_id: 'a b/c', plan_id: 'p1' } }))).toBe('/team?id=a%20b%2Fc')
    expect(itemLink(inboxItem({ refs: { team_id: 'a b/c', job_id: 'j1' } }))).toBe('/team?id=a%20b%2Fc')
  })

  it('opens the team page from the top-bar pop card, even before its card arrives', () => {
    expect(popLink({ key: 'team:t1' }, null)).toBe('/team?id=t1')
    expect(popLink({ key: 'team:t1:members_offline' }, null)).toBe('/team?id=t1')
    expect(popLink({ key: 'team:t1' }, teamCard({ refs: { team_id: 't9' } }))).toBe('/team?id=t9')
  })
})

describe('the three attention surfaces show the subtype', () => {
  it('today page: the decision card pill uses the subtype label', async () => {
    const html = await renderCard(teamCard({ subtype: 'members_offline', key: 'team:t1:members_offline' }))
    expect(html).toContain('data-test="dc-kind"')
    expect(html).toContain(t('today.team.members_offline'))
    // 标题链接指向团队页
    expect(html).toContain('href="/team?id=t1"')
    expect(cardSrc).toContain("props.card.kind === 'team'")
    expect(cardSrc).toContain('teamCardLabel(props.card.kind, props.card.subtype)')
  })

  it('inbox: the item pill uses the subtype read from the key', () => {
    expect(inboxSrc).toContain('teamSubtypeOfKey(undefined, it.key)')
    expect(inboxSrc).toContain("teamCardLabel(it.kind, teamSubtypeOfKey(undefined, it.key))")
  })

  it('top-bar pop card: the pill follows the subtype of the waiting card', () => {
    expect(popSrc).toContain("item.value?.kind === 'team'")
    expect(popSrc).toContain("teamCardLabel('team', card.value?.subtype)")
  })
})
