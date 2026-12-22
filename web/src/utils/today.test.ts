import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { TodayCard } from '../api/today'
import { setLocale } from '../store/locale'

const calls: string[] = []
vi.mock('../api/client', () => {
  const rec = (name: string) => (...args: unknown[]) => {
    calls.push(`${name}(${args.map((a) => JSON.stringify(a)).join(',')})`)
    return Promise.resolve({})
  }
  return {
    ackSessionTurn: rec('ackSessionTurn'),
    acceptJob: rec('acceptJob'),
    acceptWorkSuggestion: rec('acceptWorkSuggestion'),
    addWorkNote: rec('addWorkNote'),
    answerDecision: rec('answerDecision'),
    answerInteraction: rec('answerInteraction'),
    answerSessionPermission: rec('answerSessionPermission'),
    approveJob: rec('approveJob'),
    dismissWorkSuggestion: rec('dismissWorkSuggestion'),
    patchWorkItem: rec('patchWorkItem'),
    planResume: rec('planResume'),
    rejectJob: rec('rejectJob'),
    requestWorkReport: rec('requestWorkReport'),
    updateTodoStatus: rec('updateTodoStatus'),
    saySession: rec('saySession'),
    sendSessionMessage: rec('sendSessionMessage'),
    // 设计 2026-11-12 §1：定时任务被暂停的卡用「启用」动作
    setScheduleEnabled: rec('setScheduleEnabled'),
  }
})
vi.mock('../api/steward', () => ({
  acceptMergeSuggestion: (id: number) => {
    calls.push(`acceptMergeSuggestion(${id})`)
    return Promise.resolve({})
  },
  dismissMergeSuggestion: (id: number) => {
    calls.push(`dismissMergeSuggestion(${id})`)
    return Promise.resolve({})
  },
}))
vi.mock('../api/inbox', () => ({
  postInboxState: (body: unknown) => {
    calls.push(`postInboxState(${JSON.stringify(body)})`)
    return Promise.resolve({ updated: 1, action: 'clear' })
  },
}))

const {
  actionLabel,
  actionLink,
  adviceAction,
  blockShort,
  cardLink,
  createChordDetector,
  doneLabel,
  groupByTier,
  handledActionLabel,
  isLinkAction,
  isLocalAction,
  isTypingTarget,
  runCardAction,
  selfReportLabel,
  sendImmediately,
  settleHidden,
  tierOf,
  waitingCards,
} = await import('./today')

function card(over: Partial<TodayCard>): TodayCard {
  return {
    key: 'k',
    kind: 'interaction',
    tag: '提问',
    urgency: 'normal',
    blocks: { score: 0, items: 0 },
    title: 't',
    waiting_since: 0,
    activity_at: 0,
    summary: '',
    refs: {},
    actions: [],
    advice: null,
    ...over,
  }
}

describe('today helpers', () => {
  beforeEach(() => {
    calls.length = 0
  })

  it('groups into 会超时 / 卡住别人 / 可稍后 and labels 「卡住 N」', () => {
    const cards = [
      card({ key: 'a', urgency: 'now' }),
      card({ key: 'b', urgency: 'blocking', blocks: { score: 4, items: 2 } }),
      card({ key: 'c', urgency: 'blocking', blocks: { score: 2, items: 1 } }),
      card({ key: 'd' }),
    ]
    expect(cards.map(tierOf)).toEqual(['now', 'block', 'block', 'normal'])
    expect(groupByTier(cards).map((g) => [g.label, g.cards.length])).toEqual([
      ['会超时', 1],
      ['卡住别人', 2],
      ['可稍后', 1],
    ])
    expect(blockShort(cards[1])).toBe('卡住 2')
    expect(blockShort(cards[3])).toBe('')
  })

  it('answers a permission card through the session permission endpoint', async () => {
    calls.length = 0
    const c = card({ kind: 'permission', refs: { session_id: 's', decision_id: 'd', thread_id: 'r:s' } })
    await runCardAction(c, { id: 'answer', label: '允许', value: 'allow' })()
    await runCardAction(c, { id: 'answer', label: '总是允许', value: 'always:0' })()
    await runCardAction(c, { id: 'deny_note', label: '附原因拒绝', needs_text: true }, '别删')()
    expect(calls).toEqual([
      'answerSessionPermission("s","d","allow")',
      'answerSessionPermission("s","d","always:0")',
      'answerSessionPermission("s","d","deny:别删")',
    ])
    expect(cardLink(c)).toBe('/workbench?thread=r%3As')
  })

  it('links cards to the page that owns them', () => {
    expect(cardLink(card({ kind: 'relay', refs: { thread_id: 'r:s1' } }))).toBe('/workbench?thread=r%3As1')
    expect(cardLink(card({ kind: 'interaction', refs: { job_id: 'j1' } }))).toBe('/jobs/j1')
    expect(cardLink(card({ kind: 'review', refs: { job_id: 'j2', thread_id: 's:x' } }))).toBe('/jobs/j2')
    expect(cardLink(card({ kind: 'work', refs: { work_item_id: 'w1' } }))).toBe('/work?id=w1')
    expect(cardLink(card({ kind: 'merge', refs: { work_item_id: 'w2', merge_id: 3 } }))).toBe('/work?id=w2')
    expect(cardLink(card({ kind: 'plan_blocked', refs: { plan_id: 'p1' } }))).toBe('/plans/p1')
  })

  it('opens the work item of a thread.limited card, never the workbench thread of its thread_id', () => {
    expect(cardLink(card({ kind: 'thread.limited', refs: { thread_id: 'th-1', work_item_id: 'w9' } }))).toBe('/work?id=w9')
    expect(cardLink(card({ kind: 'thread.limited', refs: { thread_id: 'th-1' } }))).toBe('/today')
  })

  it('approval cards call approve / reject directly; the reject reason may be empty', async () => {
    calls.length = 0
    const c = card({
      kind: 'approval',
      key: 'approval:j9',
      refs: { job_id: 'j9', plan_id: 'p1' },
      actions: [
        { id: 'approve', label: '批准', style: 'ok' },
        { id: 'reject', label: '拒绝', style: 'bad', optional_text: true },
        { id: 'open', label: '看详情', style: 'link' },
      ],
    })
    await runCardAction(c, c.actions[0])()
    await runCardAction(c, c.actions[1])()
    await runCardAction(c, c.actions[1], '  先别推  ')()
    // 「看详情」是纯跳转：不进撤销窗口、不调写接口
    expect(isLocalAction(c, c.actions[2])).toBe(true)
    await runCardAction(c, c.actions[2])()
    expect(calls).toEqual(['approveJob("j9")', 'rejectJob("j9","",false)', 'rejectJob("j9","先别推",false)'])
    // 标题跳 job 详情（待批面板在那里），不跳 plan
    expect(cardLink(c)).toBe('/jobs/j9')
    expect(doneLabel(c.actions[0])).toBe('已批准')
    expect(doneLabel(c.actions[1])).toBe('已拒绝')
  })

  it('finds the advice action by id or answer value', () => {
    const c = card({
      actions: [
        { id: 'answer', label: '批准', value: 'allow' },
        { id: 'answer', label: '拒绝', value: 'reject' },
      ],
      advice: { text: 'x', action_id: 'answer:allow' },
    })
    expect(adviceAction(c)?.label).toBe('批准')
    expect(adviceAction({ ...c, advice: { text: 'x' } })).toBeNull()
    expect(doneLabel(c.actions[0], true)).toBe('已按建议批准')
    expect(doneLabel(c.actions[0])).toBe('已批准')
  })

  it('maps every card action onto the existing write API', async () => {
    const run = (c: TodayCard, a: { id: string; label?: string; value?: string }, text = '') =>
      runCardAction(c, { label: '', ...a }, text)()
    await run(card({ kind: 'interaction', refs: { job_id: 'j', interaction_id: 'i' } }), { id: 'answer', value: 'allow' })
    await run(card({ kind: 'decision', refs: { decision_id: 'd' } }), { id: 'reply' }, '选 A')
    await run(card({ kind: 'relay', refs: { session_id: 's', decision_id: 'd' } }), { id: 'reply' }, 'push')
    await run(card({ kind: 'relay', refs: { session_id: 's', decision_id: 'd' } }), { id: 'ack' })
    await run(card({ kind: 'relay', refs: { session_id: 's', decision_id: 'd1', decision_ids: ['d1', 'd2'] } }), { id: 'ack' })
    await run(card({ kind: 'review', refs: { job_id: 'j' } }), { id: 'accept' })
    await run(card({ kind: 'review', refs: { job_id: 'j' } }), { id: 'rerun', value: '1' }, '补测试')
    await run(card({ kind: 'work', refs: { work_item_id: 'w', session_id: 's' } }), { id: 'reply' }, '先做 iframe')
    await run(card({ kind: 'work', refs: { work_item_id: 'w' } }), { id: 'report' })
    await run(card({ kind: 'work', refs: { work_item_id: 'w' } }), { id: 'adopt:goal' })
    await run(card({ kind: 'suggestion', refs: { work_item_id: 'w', field: 'status_hint' } }), { id: 'adopt' })
    await run(card({ kind: 'suggestion', refs: { work_item_id: 'w', field: 'goal' } }), { id: 'dismiss' })
    await run(card({ kind: 'merge', refs: { merge_id: 7 } }), { id: 'adopt' })
    await run(card({ kind: 'plan_blocked', refs: { plan_id: 'p' } }), { id: 'resume' })
    expect(calls).toEqual([
      'answerInteraction("j","i","allow")',
      'answerDecision("d","选 A")',
      'saySession("s","push")',
      'ackSessionTurn("s","d")',
      'ackSessionTurn("s","d1")',
      'ackSessionTurn("s","d2")',
      'acceptJob("j")',
      'rejectJob("j","补测试",true)',
      'addWorkNote("w","先做 iframe")',
      'sendSessionMessage("s","先做 iframe")',
      'requestWorkReport("w")',
      'acceptWorkSuggestion("w","goal")',
      'acceptWorkSuggestion("w","status_hint")',
      'dismissWorkSuggestion("w","goal")',
      'acceptMergeSuggestion(7)',
      'planResume("p")',
    ])
    calls.length = 0
    await run(card({ kind: 'work', refs: { work_item_id: 'w' } }), { id: 'park' })
    expect(calls[0]).toMatch(/^patchWorkItem\("w",\{"status":"parked","park_until":\d+\}\)$/)
  })

  it('sends the card fingerprint with the remaining writing cards, and the action\'s own when it has one', async () => {
    calls.length = 0
    // 每种卡的指纹字段不同（internal/jobstore/card_fingerprint.go），控制台只负责原样带回。
    const cases: Array<{ kind: TodayCard['kind']; refs: TodayCard['refs']; action: { id: string; value?: string }; want: string }> = [
      { kind: 'interaction', refs: { job_id: 'j', interaction_id: 'i' }, action: { id: 'answer', value: 'allow' }, want: 'answerInteraction("j","i","allow","fp-1")' },
      { kind: 'decision', refs: { decision_id: 'd' }, action: { id: 'answer', value: 'A' }, want: 'answerDecision("d","A","fp-1")' },
      { kind: 'permission', refs: { session_id: 's', decision_id: 'd' }, action: { id: 'answer', value: 'allow' }, want: 'answerSessionPermission("s","d","allow","fp-1")' },
      { kind: 'approval', refs: { job_id: 'j' }, action: { id: 'approve' }, want: 'approveJob("j","fp-1")' },
      { kind: 'review', refs: { job_id: 'j' }, action: { id: 'accept' }, want: 'acceptJob("j",,false,"fp-1")' },
      { kind: 'plan_blocked', refs: { plan_id: 'p' }, action: { id: 'resume' }, want: 'planResume("p","fp-1")' },
      { kind: 'plan.watch_due', refs: { plan_id: 'p' }, action: { id: 'resume' }, want: 'planResume("p","fp-1")' },
      { kind: 'schedule.paused', refs: { schedule_id: 'sch' }, action: { id: 'enable' }, want: 'setScheduleEnabled("sch",true,"fp-1")' },
    ]
    for (const tc of cases) {
      await runCardAction(card({ kind: tc.kind, refs: tc.refs, fingerprint: 'fp-1' }), { label: '', ...tc.action })()
    }
    expect(calls).toEqual(cases.map((tc) => tc.want))

    // 观察期到期卡的另两个动作（planPause / updatePlan）在 todayPlanWatch.test.ts 里验。

    // relay 卡代表多条 turn：动作自带的指纹优先于卡片的。
    calls.length = 0
    await runCardAction(
      card({ kind: 'relay', refs: { session_id: 's', decision_id: 'd1', decision_ids: ['d1', 'd2'] }, fingerprint: 'card-fp' }),
      { id: 'ack', label: '已读', fingerprint: 'ack-fp' },
    )()
    expect(calls).toEqual(['ackSessionTurn("s","d1","ack-fp")', 'ackSessionTurn("s","d2","ack-fp")'])

    // 同一张卡的「回复」也带同一份指纹（它答的是会话最新的 turn）。
    calls.length = 0
    await runCardAction(
      card({ kind: 'relay', refs: { session_id: 's', decision_id: 'd1', decision_ids: ['d1'] } }),
      { id: 'reply', label: '回复', fingerprint: 'ack-fp' },
      '先做这个',
    )()
    expect(calls).toEqual(['saySession("s","先做这个","ack-fp")'])
  })

  it('sends the card fingerprint with todo and flow card actions, none when the card has none', async () => {
    calls.length = 0
    const todo = card({ kind: 'todo_self_report', fingerprint: 'doing|j1|9', refs: { todo_id: 't1', plan_id: 'p1', job_id: 'j1' } })
    await runCardAction(todo, { id: 'todo_done', label: '标记完成' })()
    await runCardAction(todo, { id: 'todo_skip', label: '跳过' })()
    // 没有备注参数：记录里 undefined 是空位
    expect(calls).toEqual(['updateTodoStatus("t1","done",,"doing|j1|9")', 'updateTodoStatus("t1","skipped",,"doing|j1|9")'])
  })

  it('marks awaiting-merge todos done or skipped through the todo API and opens their plan', async () => {
    const c = card({ kind: 'todo_awaiting_merge', refs: { todo_id: 't1', plan_id: 'p1', job_id: 'j1' } })
    await runCardAction(c, { id: 'todo_done', label: '标记完成' })()
    await runCardAction(c, { id: 'todo_skip', label: '跳过' })()
    expect(calls).toEqual(['updateTodoStatus("t1","done")', 'updateTodoStatus("t1","skipped")'])
    expect(cardLink(c)).toBe('/plans/p1')
  })
  it('says what an agent self-reported and closes the todo the same way, opening its plan', async () => {
    // 计划 todo 的 job 正常结束但 agent 自报 human / rework（internal/today/self_report.go）：
    // subtype 是结论，卡上的收尾动作与待收尾的 todo 一样。
    const c = card({
      kind: 'todo_self_report',
      key: 'todo_self_report:t1',
      subtype: 'human',
      refs: { todo_id: 't1', plan_id: 'p1', job_id: 'j1' },
    })
    expect(selfReportLabel(c.subtype)).toBe('需要你决定')
    expect(selfReportLabel('rework')).toBe('需要返工')
    expect(selfReportLabel(undefined)).toBe('agent 请你处理')
    await runCardAction(c, { id: 'todo_done', label: '标记完成' })()
    await runCardAction(c, { id: 'todo_skip', label: '跳过' })()
    expect(calls).toEqual(['updateTodoStatus("t1","done")', 'updateTodoStatus("t1","skipped")'])
    expect(cardLink(c)).toBe('/plans/p1')
  })
  it('no longer offers 交给管家 (punt only marked the interaction needs_human)', () => {
    expect(doneLabel({ id: 'ack', label: '已读' })).toBe('已标已读')
    calls.length = 0
    void runCardAction(card({ kind: 'interaction', refs: { job_id: 'j', interaction_id: 'i' } }), { id: 'answer', label: '', value: 'x' })()
    expect(calls.some((c) => c.startsWith('punt'))).toBe(false)
  })

  it('enables a paused schedule from its card and links to the schedule page', async () => {
    calls.length = 0
    const c = card({
      kind: 'schedule.paused',
      key: 'schedule.paused:sch-1',
      refs: { schedule_id: 'sch-1' },
      actions: [
        { id: 'enable', label: '启用', style: 'primary', value: 'sch-1' },
        { id: 'open', label: '看详情', style: 'link', value: '/schedules' },
      ],
    })
    // 「启用」走现有的启用接口（服务端同时清零连续失败数与暂停原因）
    await runCardAction(c, c.actions[0])()
    expect(calls).toEqual(['setScheduleEnabled("sch-1",true)'])
    // 「看详情」是纯跳转：不调写接口，目标就是 /schedules
    expect(isLocalAction(c, c.actions[1])).toBe(true)
    await runCardAction(c, c.actions[1])()
    expect(calls).toHaveLength(1)
    expect(cardLink(c)).toBe('/schedules')
    expect(actionLink(c, c.actions[1])).toBe('/schedules')
    // 服务端中文动作名对到本页 i18n（换成英文界面也能读）
    expect(actionLabel(c.actions[0])).toBe('启用')
  })

  it('clears a job.failed card through POST /v1/inbox/state', async () => {
    calls.length = 0
    const c = card({
      kind: 'job.failed',
      key: 'job.terminal:j-timeout',
      refs: { job_id: 'j-timeout' },
      actions: [
        { id: 'clear', label: '清理' },
        { id: 'open', label: '看详情', style: 'link', value: '/jobs/j-timeout' },
      ],
    })
    await runCardAction(c, c.actions[0])()
    expect(calls).toEqual(['postInboxState({"action":"clear","keys":["job.terminal:j-timeout"]})'])
    expect(actionLabel(c.actions[0])).toBe('清理')
    expect(doneLabel(c.actions[0])).toBe('已清理')
  })

  it('marks link actions: diff / open anywhere, and rotate on an expiring-token card', () => {
    const act = (id: string, value?: string) => ({ id, label: '', value })
    const token = card({ kind: 'caller.token_expiring', refs: { caller_id: 'alice' } })
    expect(isLinkAction(token, act('diff'))).toBe(true)
    expect(isLinkAction(token, act('open'))).toBe(true)
    // 卡片上的轮换只跳转：新 token 只在轮换响应里出现一次，在卡片上换掉就丢了
    expect(isLinkAction(token, act('rotate', 'alice'))).toBe(true)
    // 其它卡上叫 rotate 的动作（若有）仍当作写操作处理
    expect(isLinkAction(card({ kind: 'schedule.paused' }), act('rotate'))).toBe(false)
    expect(isLinkAction(token, act('ack'))).toBe(false)
    // 跳转类不进撤销窗口、不记审计
    expect(isLocalAction(token, act('rotate', 'alice'))).toBe(true)
    expect(isLocalAction(token, act('ack'))).toBe(false)
  })

  it('settles hidden cards: in-flight stay hidden, committed reappear on a later refresh', () => {
    const committed = new Map<string, number>()
    // a: in the undo window; b: write in flight; c: committed at seq 3; d: committed at seq 5.
    committed.set('c', 3)
    committed.set('d', 5)
    const hidden = new Set(['a', 'b', 'c', 'd', 'gone'])
    const next = settleHidden(hidden, committed, new Set(['a', 'b', 'c', 'd']), 'a', 5)
    // c's write finished before refresh #5 started: shown again although the server still has it.
    // d's write finished after refresh #5 started: that response may predate it, keep hiding.
    expect([...next].sort()).toEqual(['a', 'b', 'd'])
    expect([...committed.keys()]).toEqual(['d'])
    // The next refresh (#6) settles d too; the server dropped it, so it just goes away.
    expect([...settleHidden(next, committed, new Set(['a', 'b']), 'a', 6)].sort()).toEqual(['a', 'b'])
    expect(committed.size).toBe(0)
  })

  it('sends immediately when the card times out within 30s', () => {
    expect(sendImmediately(card({ expires_at: 1020 }), 1000)).toBe(true)
    expect(sendImmediately(card({ expires_at: 1100 }), 1000)).toBe(false)
    expect(sendImmediately(card({}), 1000)).toBe(false)
  })
})

describe('g d shortcut', () => {
  it('opens on g then d within 800ms, never while typing', () => {
    let t = 0
    const chord = createChordDetector(800, () => t)
    expect(chord('g', false)).toBe(false)
    t = 300
    expect(chord('d', false)).toBe(true)
    // d alone does nothing
    expect(chord('d', false)).toBe(false)
    chord('g', false)
    t = 2000
    expect(chord('d', false)).toBe(false)
    chord('g', true)
    expect(chord('d', true)).toBe(false)
  })

  it('treats inputs, textareas, selects and contenteditable as typing', () => {
    expect(isTypingTarget({ tagName: 'INPUT' } as unknown as EventTarget)).toBe(true)
    expect(isTypingTarget({ tagName: 'textarea' } as unknown as EventTarget)).toBe(true)
    expect(isTypingTarget({ tagName: 'DIV', isContentEditable: true } as unknown as EventTarget)).toBe(true)
    expect(isTypingTarget({ tagName: 'BUTTON' } as unknown as EventTarget)).toBe(false)
    expect(isTypingTarget(null)).toBe(false)
  })
})

// 服务端下发的动作名是固定中文（internal/today 的 Action.Label）：界面按动作类型本地化，
// 未知类型才显示原文（截图检查 P6-2：英文界面曾出现「Suggested: 忽略」。
describe('action labels follow the interface language', () => {
  beforeEach(() => setLocale('zh-CN'))

  it('maps the known server labels to i18n keys', () => {
    expect(actionLabel({ id: 'adopt', label: '采纳' })).toBe('采纳')
    expect(actionLabel({ id: 'dismiss', label: '忽略' })).toBe('忽略')
    expect(actionLabel({ id: 'accept', label: '通过' })).toBe('通过')
    expect(actionLabel({ id: 'reject', label: '拒绝' })).toBe('拒绝')
    expect(actionLabel({ id: 'open', label: '去整理' })).toBe('去整理')
  })

  it('localizes them in English instead of showing the server text', () => {
    setLocale('en-US')
    expect(actionLabel({ id: 'adopt', label: '采纳' })).toBe('Accept')
    expect(actionLabel({ id: 'dismiss', label: '忽略' })).toBe('Ignore')
    expect(actionLabel({ id: 'accept', label: '通过' })).toBe('Accept')
    expect(actionLabel({ id: 'reject', label: '拒绝' })).toBe('Reject')
    expect(actionLabel({ id: 'resume', label: '继续' })).toBe('Resume')
    // 同一 id、不同卡片的文案（open 的四种）分别对到各自的 key，不互相覆盖。
    expect(actionLabel({ id: 'open', label: '看详情' })).toBe('Open details')
    expect(actionLabel({ id: 'open', label: '去指派' })).toBe('Assign it')
    expect(actionLabel({ id: 'open', label: '打开 plan' })).toBe('Open the plan')
    setLocale('zh-CN')
  })

  it('keeps unknown labels (answer options and new server actions) as they are', () => {
    expect(actionLabel({ id: 'answer', label: '允许' })).toBe('允许')
    expect(actionLabel({ id: 'answer', label: 'Yes, deploy it' })).toBe('Yes, deploy it')
    expect(actionLabel({ id: 'brand-new', label: '新动作' })).toBe('新动作')
  })

  it('re-reads the label of an already handled suggestion in the current language', () => {
    setLocale('en-US')
    // 点的时候按当时语言记下的 label（中文）不能直接展示。
    expect(handledActionLabel('dismiss:goal', '忽略建议')).toBe('Ignore the suggestion')
    expect(handledActionLabel('adopt:next_step', '采纳建议')).toBe('Accept the suggestion')
    // 其它动作走同一张表；都不认识就原样显示。
    expect(handledActionLabel('approve', '批准')).toBe('Approve')
    expect(handledActionLabel('whatever', '原文')).toBe('原文')
    setLocale('zh-CN')
  })
})

describe('the one waiting list', () => {
  it('reads waiting only: an empty or a missing list is empty', () => {
    const waiting = [card({ key: 'approval:j1', kind: 'approval', waiting: 'approval', waiting_label: '待你批准' })]
    expect(waitingCards({ waiting })).toEqual(waiting)
    expect(waitingCards({ waiting: [] })).toEqual([])
    expect(waitingCards({})).toEqual([])
  })

  it('tolerates no data', () => {
    expect(waitingCards(null)).toEqual([])
    expect(waitingCards(undefined)).toEqual([])
  })

  it('links a failed own job to its job page', () => {
    expect(cardLink(card({ kind: 'job.failed', refs: { job_id: 'j 1' } }))).toBe('/jobs/j%201')
  })
})
