import { describe, expect, it } from 'vitest'
import { createSSRApp, h } from 'vue'
import { createMemoryHistory, createRouter } from 'vue-router'
import { renderToString } from 'vue/server-renderer'
import type { TodayCard } from '../../api/today'
import DecisionCard from './DecisionCard.vue'
import DecisionQueue from './DecisionQueue.vue'

const source = Object.values(import.meta.glob('./DecisionCard.vue', { eager: true, query: '?raw', import: 'default' }))[0] as string

const NOW = 1_760_000_000

function card(over: Partial<TodayCard> = {}): TodayCard {
  return {
    key: 'interaction:j1/i1',
    kind: 'interaction',
    tag: '工具审批',
    urgency: 'now',
    blocks: { score: 5, items: 2, text: '占着 codex 会话 6 分钟；plan 导出改造 后面 1 项在等' },
    title: 'codex 请求执行命令',
    project_key: 'orders-api',
    waiting_since: NOW - 360,
    expires_at: NOW + 720,
    activity_at: NOW - 360,
    summary: '要在仓库根执行 go test ./... -race',
    refs: { job_id: 'j1', interaction_id: 'i1', thread_id: 's:abc' },
    actions: [
      { id: 'answer', label: '批准', value: 'allow', style: 'ok' },
      { id: 'answer', label: '拒绝', value: 'reject', style: 'bad' },
    ],
    advice: null,
    ...over,
  }
}

async function render(component: unknown, props: Record<string, unknown>): Promise<string> {
  const router = createRouter({ history: createMemoryHistory(), routes: [{ path: '/:p(.*)*', component: { render: () => null } }] })
  const app = createSSRApp({ render: () => h(component as never, props) })
  app.use(router)
  await router.push('/today')
  return renderToString(app)
}

describe('DecisionCard', () => {
  it('renders the fixed 4-line skeleton: source line, title, one-line summary, actions', async () => {
    const html = await render(DecisionCard, { card: card(), nowSec: NOW })
    const lines = ['dc-line-source', 'dc-line-title', 'dc-line-summary', 'dc-line-actions']
    let last = -1
    for (const l of lines) {
      const at = html.indexOf(`data-test="${l}"`)
      expect(at).toBeGreaterThan(last)
      last = at
    }
    for (const s of ['工具审批', 'orders-api', '等了 6 分钟', '12 分钟后超时', '卡住 2', 'codex 请求执行命令', 'go test ./... -race', '批准', '拒绝']) {
      expect(html).toContain(s)
    }
    // 标题跳工作台对应会话
    expect(html).toContain('href="/workbench?thread=s%3Aabc"')
    // 详情默认收起，回复框不常驻；所有卡都有「稍后」，菜单点了才出现（T3）
    expect(html).toContain('data-test="dc-info-toggle"')
    expect(html).not.toContain('data-test="dc-info"')
    expect(html).not.toContain('data-test="dc-reply"')
    expect(html).toContain('data-test="dc-snooze"')
    expect(html).not.toContain('data-test="dc-snooze-menu"')
    expect(html).not.toContain('data-test="dc-woke"')
  })

  it('turns the steward advice action into the leading 「按建议：X」 primary button', async () => {
    const withAdvice = await render(DecisionCard, {
      card: card({ advice: { text: '只读源码、只写 tmp/', action_id: 'answer:allow' } }),
      nowSec: NOW,
    })
    expect(withAdvice).toContain('data-test="dc-advice"')
    expect(withAdvice).toContain('按建议：批准')
    // 主按钮在最前，原「批准」不再重复出现
    expect(withAdvice.indexOf('按建议：批准')).toBeLessThan(withAdvice.indexOf('拒绝'))
    expect(withAdvice.match(/>批准</g)).toBeNull()

    const textOnly = await render(DecisionCard, { card: card({ advice: { text: '由你决定' } }), nowSec: NOW })
    expect(textOnly).not.toContain('data-test="dc-advice"')
  })

  it('详情 shows blocking detail, steward reasoning and review facts', async () => {
    const html = await render(DecisionCard, {
      card: card({
        kind: 'review',
        key: 'review:j2',
        tag: '待验收',
        urgency: 'normal',
        expires_at: 0,
        advice: { text: 'diff 与汇报一致' },
        review: { commits: 3, adds: 214, dels: 37, verify: 'passed' },
        refs: { job_id: 'j2' },
        actions: [
          { id: 'accept', label: '通过', style: 'ok' },
          { id: 'rerun', label: '附意见重跑' },
          { id: 'diff', label: '看 diff', style: 'link' },
        ],
      }),
      nowSec: NOW,
      initialInfoOpen: true,
    })
    expect(html).toContain('data-test="dc-info"')
    expect(html).toContain('占着 codex 会话 6 分钟')
    expect(html).toContain('diff 与汇报一致')
    expect(html).toContain('3 个提交')
    expect(html).toContain('+214')
    expect(html).toContain('−37')
    expect(html).toContain('verify passed')
    expect(html).toContain('看全部待验收')
    expect(html).toContain('href="/jobs/j2"')
    expect(html).toContain('收起')
  })

  it('approval cards show the reason and the shell-quoted command in 详情; reject may go out empty', async () => {
    const html = await render(DecisionCard, {
      card: card({
        kind: 'approval',
        key: 'approval:j7',
        tag: '待批准',
        title: '推送发布分支',
        summary: '推送 · git push origin main',
        refs: { job_id: 'j7' },
        approval: { reason: 'agent 被拦下的 push', origin: 'agent-session:s1', command: ['git', 'push', 'origin', 'a b'] },
        actions: [
          { id: 'approve', label: '批准', style: 'ok' },
          { id: 'reject', label: '拒绝', style: 'bad', optional_text: true },
          { id: 'open', label: '看详情', style: 'link' },
        ],
      }),
      nowSec: NOW,
      initialInfoOpen: true,
    })
    expect(html).toContain('data-test="dc-approval-reason"')
    expect(html).toContain('agent 被拦下的 push')
    expect(html).toContain('agent 会话 s1')
    expect(html).toContain('git push origin &#39;a b&#39;')
    expect(html).toContain('href="/jobs/j7"')
    // optional_text：展开输入框，但空着也能发
    expect(source).toMatch(/if \(a\.needs_text \|\| a\.optional_text\) \{/)
    expect(source).toContain(':disabled="!replyText.trim() && !replyAction.optional_text"')
  })

  it('says what an agent self-reported on a plan todo and links its job and plan', async () => {
    // 计划 todo 的 job 正常结束但 agent 自报 human / rework（internal/today/self_report.go）：
    // 类型 pill 按结论说清（不是笼统的「计划卡住」），摘要带理由与需要做的事，详情里给 job / plan。
    const html = await render(DecisionCard, {
      card: card({
        kind: 'todo_self_report',
        key: 'todo_self_report:t1',
        tag: 'agent 请你处理',
        urgency: 'normal',
        expires_at: 0,
        blocks: { score: 0, items: 0 },
        title: '数据导出 · 选哪份数据',
        summary: 'job j1 自报需要人处理：要先定哪份数据 需要：确认数据源',
        subtype: 'human',
        refs: { job_id: 'j1', plan_id: 'p1', todo_id: 't1' },
        actions: [
          { id: 'todo_done', label: '标记完成', style: 'ok' },
          { id: 'todo_skip', label: '跳过' },
          { id: 'open', label: '打开 plan', style: 'link' },
        ],
      }),
      nowSec: NOW,
      initialInfoOpen: true,
    })
    expect(html).toContain('data-test="dc-kind"')
    expect(html).toContain('需要你决定')
    expect(html).toContain('agent 请你处理')
    expect(html).toContain('要先定哪份数据')
    expect(html).toContain('需要：确认数据源')
    expect(html).toContain('data-test="dc-self-report-links"')
    expect(html).toContain('href="/jobs/j1"')
    expect(html).toContain('href="/plans/p1"')
    expect(html).toContain('标记完成')
    expect(html).toContain('跳过')

    const rework = await render(DecisionCard, {
      card: card({ kind: 'todo_self_report', subtype: 'rework', refs: { job_id: 'j1', plan_id: 'p1', todo_id: 't1' } }),
      nowSec: NOW,
    })
    expect(rework).toContain('需要返工')
  })

  it('详情 carries the steward digest: under the review facts on a review card, after the reasoning elsewhere', async () => {
    const reviewCard = card({
      kind: 'review',
      key: 'review:j3',
      tag: '待验收',
      urgency: 'normal',
      expires_at: 0,
      advice: { text: '改动集中、verify 通过', action_id: 'accept', digest: '改动：导出逐行写\n风险：低' },
      review: { commits: 1, adds: 10, dels: 2, verify: 'passed', digest: '改动：导出逐行写\n风险：低' },
      refs: { job_id: 'j3' },
      actions: [
        { id: 'accept', label: '通过', style: 'ok' },
        { id: 'rerun', label: '附意见重跑' },
        { id: 'diff', label: '看 diff', style: 'link' },
      ],
    })
    const html = await render(DecisionCard, { card: reviewCard, nowSec: NOW, initialInfoOpen: true })
    // 「按建议：通过」排最前，原「通过」不重复
    expect(html.indexOf('按建议：通过')).toBeLessThan(html.indexOf('附意见重跑'))
    expect(html.match(/>通过</g)).toBeNull()
    expect(html).toContain('data-test="dc-review-digest"')
    expect(html).not.toContain('data-test="dc-advice-digest"')
    expect(html.match(/风险：低/g)?.length).toBe(1)
    expect(html.indexOf('改动集中、verify 通过')).toBeLessThan(html.indexOf('data-test="dc-review-digest"'))

    const other = await render(DecisionCard, {
      card: card({ advice: { text: '只读命令', digest: '背景：上次同样的命令已批准' } }),
      nowSec: NOW,
      initialInfoOpen: true,
    })
    expect(other).toContain('data-test="dc-advice-text"')
    expect(other).toContain('data-test="dc-advice-digest"')
    expect(other).toContain('背景：上次同样的命令已批准')
    // 没有建议动作时不出「按建议」
    expect(other).not.toContain('data-test="dc-advice"')
  })

  it('「按建议：附意见重跑」 goes through the dialog and still counts as following the advice', () => {
    expect(source).toContain('rerunViaAdvice.value = viaAdvice')
    expect(source).toContain("note, rerunViaAdvice.value)")
  })

  it('toggles 详情 and only opens the reply box when 「回复」 is clicked', () => {
    expect(source).toContain('@click="infoOpen = !infoOpen"')
    expect(source).toContain("{{ infoOpen ? t('today.card.collapse') : t('today.card.info') }}")
    expect(source).toMatch(/if \(a\.needs_text \|\| a\.optional_text\) \{\s*replyAction\.value = a/)
    expect(source).toContain('<div v-if="replyAction" class="dc-reply"')
    // 「附意见重跑」复用验收台的 RejectDialog
    expect(source).toContain('<RejectDialog v-if="rerunOpen"')
  })
})

describe('DecisionCard snooze', () => {
  it('flags a card back from 「稍后」 on its source line', async () => {
    const html = await render(DecisionCard, { card: card({ woke: true, woke_reason: 'activity' }), nowSec: NOW })
    expect(html).toContain('data-test="dc-woke"')
    expect(html).toContain('有新动静')
  })

  it('opens the snooze menu with the options and hints, and emits snooze', () => {
    expect(source).toContain('@click="snoozeOpen = !snoozeOpen"')
    expect(source).toContain('v-for="(o, i) in snoozeOpts"')
    expect(source).toContain('v-for="t in snoozeTips"')
    expect(source).toContain("emit('snooze', opt)")
  })

  it('takes the design §10 shortcuts only while the card itself has focus', () => {
    expect(source).toContain('tabindex="0"')
    expect(source).toContain('@keydown="onKey"')
    expect(source).toContain('cardKeyFromEvent(ev)')
    // 处理掉的键不再往上冒（专注模式 / 全局 z 撤销收不到）
    expect(source).toContain('ev.stopPropagation()')
    // 数字键复用同一套操作顺序（稍后菜单打开时选的是稍后选项）
    expect(source).toContain('runAction: runActionIndex')
  })
})

describe('DecisionQueue', () => {
  it('shows the top N grouped by tier and folds the rest into 「还有 N 张」', async () => {
    const cards = [
      card({ key: 'a', urgency: 'now' }),
      card({ key: 'b', urgency: 'blocking', expires_at: 0 }),
      card({ key: 'c', urgency: 'normal', expires_at: 0, blocks: { score: 0, items: 0 } }),
      card({ key: 'd', urgency: 'normal', expires_at: 0, blocks: { score: 0, items: 0 } }),
    ]
    const html = await render(DecisionQueue, { cards, nowSec: NOW, limit: 2 })
    expect(html).toContain('会超时')
    expect(html).toContain('卡住别人')
    expect(html).not.toContain('可稍后')
    expect(html.match(/data-test="decision-card"/g)?.length).toBe(2)
    expect(html).toContain('还有 2 张')
    expect(html).toContain('data-test="dq-focus"')

    const all = await render(DecisionQueue, { cards, nowSec: NOW })
    expect(all.match(/data-test="decision-card"/g)?.length).toBe(4)
    expect(all).not.toContain('data-test="dq-more"')

    const empty = await render(DecisionQueue, { cards: [], nowSec: NOW, emptyText: '没有等你的事 · 今天处理了 3 张' })
    expect(empty).toContain('今天处理了 3 张')
  })
})
