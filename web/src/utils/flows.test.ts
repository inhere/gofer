// 「流程」页的纯逻辑（utils/flows.ts，设计 2026-12-03 §4）：筛选值 ↔ 请求 / URL、等我计数、
// 详情步骤条与主体步、时间线文案。
import { afterEach, describe, expect, it } from 'vitest'
import { setLocale } from '../store/locale'
import type { StageHistoryEvent, WorkStageView } from '../api/types'
import {
  FLOW_FILTERS,
  flowAge,
  flowBodyStep,
  flowClientPage,
  flowEndEvent,
  flowEventActor,
  flowEventKind,
  flowEventText,
  flowFilterFromQuery,
  flowFilterLabel,
  flowHistoricRun,
  flowLate,
  flowLink,
  flowMatchesFilter,
  flowPageQuery,
  flowPlanLinkOf,
  flowPlanProgress,
  flowRowKey,
  flowRowLink,
  flowRestartConfirm,
  flowRestartRequest,
  flowRuns,
  flowRunFromQuery,
  flowRunLabel,
  flowRunMatches,
  flowRunOf,
  flowRunOptionLabel,
  flowRunQueryValue,
  flowRunsOf,
  flowStatusText,
  flowStepBar,
  flowWaitingCount,
  flowWaitingLabel,
  flowsOf,
} from './flows'

function stage(over: Partial<WorkStageView> = {}): WorkStageView {
  return {
    work_item_id: 'w-1',
    template: 'feature',
    steps: ['design', 'review', 'plan', 'doing', 'verify', 'done'],
    step: 'review',
    step_index: 1,
    step_entered_at: 1000,
    status: 'active',
    level: 'record',
    review_max: 2,
    ...over,
  }
}

function event(over: Partial<StageHistoryEvent> = {}): StageHistoryEvent {
  return { at: 1000, kind: 'step', ...over }
}

afterEach(() => setLocale('zh-CN'))

describe('filter values', () => {
  it('reads ?status= and falls back to the default in-progress filter', () => {
    expect(flowFilterFromQuery('done')).toBe('done')
    expect(flowFilterFromQuery('waiting')).toBe('waiting')
    for (const raw of ['', undefined, null, 42, 'nope']) expect(flowFilterFromQuery(raw)).toBe('open')
    expect(FLOW_FILTERS).toEqual(['open', 'waiting', 'blocked', 'done', 'dropped', 'all'])
  })

  it('labels every filter in both languages', () => {
    expect(FLOW_FILTERS.map(flowFilterLabel)).toEqual(['进行中', '等我', '卡住', '已完成', '已放弃', '全部'])
    setLocale('en-US')
    expect(flowFilterLabel('waiting')).toBe('Needs me')
  })

  it('asks the server for the open list when the filter is a subset of it', () => {
    expect(flowPageQuery('waiting', { limit: 50, offset: 100 })).toEqual({
      status: 'open',
      project: undefined,
      q: undefined,
      limit: undefined,
      offset: undefined,
    })
    expect(flowPageQuery('blocked', { limit: 50, offset: 100 }).status).toBe('open')
    // 真正的状态筛选项照常分页，空项目 / 空搜索不带参数
    expect(flowPageQuery('done', { limit: 50, offset: 100, project: 'p', q: '导出' })).toEqual({
      status: 'done',
      project: 'p',
      q: '导出',
      limit: 50,
      offset: 100,
    })
    expect(flowPageQuery('open', { limit: 20 }).status).toBe('open')
  })

  it('narrows the answer for the two local filters and leaves the rest alone', () => {
    const rows = [
      stage(),
      stage({ work_item_id: 'w-2', status: 'blocked', waiting: 'review' }),
      stage({ work_item_id: 'w-3', status: 'done', step: 'done', step_index: 5 }),
      stage({ work_item_id: 'w-4', status: 'active', waiting: 'needs_human' }),
    ]
    expect(flowsOf(rows, 'open').map((v) => v.work_item_id)).toEqual(['w-1', 'w-2', 'w-4'])
    expect(flowsOf(rows, 'waiting').map((v) => v.work_item_id)).toEqual(['w-2', 'w-4'])
    expect(flowsOf(rows, 'blocked').map((v) => v.work_item_id)).toEqual(['w-2'])
    expect(flowsOf(rows, 'done').map((v) => v.work_item_id)).toEqual(['w-3'])
    expect(flowsOf(rows, 'dropped')).toEqual([])
    expect(flowsOf(rows, 'all')).toHaveLength(4)
    // 直接判定一行也一致（两处只走这一个函数）
    expect(flowMatchesFilter(rows[1], 'waiting')).toBe(true)
    expect(flowMatchesFilter(rows[1], 'open')).toBe(true) // blocked 也是进行中
  })

  it('pages the locally narrowed rows', () => {
    const rows = [1, 2, 3, 4, 5]
    expect(flowClientPage(rows, 0, 2)).toEqual([1, 2])
    expect(flowClientPage(rows, 4, 2)).toEqual([5])
    expect(flowClientPage(rows, 9, 2)).toEqual([])
    // 负数 / 非法 offset 当 0
    expect(flowClientPage(rows, -3, 2)).toEqual([1, 2])
  })
})

describe('rows', () => {
  it('counts the flows that wait for a person (the sidebar badge)', () => {
    expect(flowWaitingCount([])).toBe(0)
    expect(flowWaitingCount([stage(), stage({ waiting: 'review' }), stage({ waiting: 'orphan' })])).toBe(2)
  })

  it('links to the flow page and escapes the id', () => {
    expect(flowLink('w-1')).toBe('/flows/w-1')
    expect(flowLink('w/1')).toBe('/flows/w%2F1')
    expect(flowLink('')).toBe('')
    expect(flowLink(undefined)).toBe('')
  })

  it('names the waiting kinds and the plan progress', () => {
    expect(flowWaitingLabel('review')).toBe('等你批准')
    expect(flowWaitingLabel('verify_failed')).toBe('验证失败')
    expect(flowWaitingLabel(undefined)).toBe('')
    expect(flowPlanProgress({ id: 'p-1', title: 'T', status: 'open', done: 3, total: 8 })).toBe('计划 3/8')
    // 没有可衡量的条目时不给「0/0」这种噪音
    expect(flowPlanProgress({ id: 'p-1', title: 'T', status: 'open', done: 0, total: 0 })).toBe('')
    expect(flowPlanProgress(undefined)).toBe('')
  })

  it('speaks the flow status, not the job status', () => {
    expect(flowStatusText('active')).toBe('进行中')
    expect(flowStatusText('done')).toBe('已走完')
    expect(flowStatusText('dropped')).toBe('已放弃')
    setLocale('en-US')
    expect(flowStatusText('blocked')).toBe('Blocked')
    expect(flowWaitingLabel('needs_human')).toBe('Waits for your confirmation')
  })

  it('keeps the work-board overdue threshold for the current step', () => {
    // design / review 是 2 天，verify 是 1 天，其它步不过期（utils/flowBoard.FLOW_STALE_DAYS）
    expect(flowAge(1000, 1060)).toBe(60)
    expect(flowAge(1000, 500)).toBe(0)
    expect(flowLate('review', 2 * 86400 + 1)).toBe(true)
    expect(flowLate('review', 2 * 86400)).toBe(false)
    expect(flowLate('verify', 86400 + 1)).toBe(true)
    expect(flowLate('doing', 365 * 86400)).toBe(false)
  })
})

describe('detail step bar and body', () => {
  it('marks passed / current / blocked / future cells', () => {
    const bar = flowStepBar(stage())
    expect(bar.map((c) => c.state)).toEqual(['passed', 'current', 'future', 'future', 'future', 'future'])
    expect(bar.map((c) => c.label)).toEqual(['设计', '评审', '计划', '实施', '验证', '完成'])
    expect(flowStepBar(stage({ status: 'blocked' })).map((c) => c.state)[1]).toBe('blocked')
    // 自定义模板的步名原样保留，不猜当前步
    expect(flowStepBar(stage({ steps: ['kick-off'], step: 'kick-off', step_index: 0 })).map((c) => c.label)).toEqual(['kick-off'])
  })

  it('treats a finished flow as wholly passed', () => {
    const bar = flowStepBar(stage({ status: 'done', step: 'done', step_index: 5 }))
    expect(bar.every((c) => c.state === 'passed')).toBe(true)
  })

  it('shows the picked step, else the current one, else the last step of a finished flow', () => {
    expect(flowBodyStep(stage(), '')).toBe('review')
    expect(flowBodyStep(stage(), 'design')).toBe('design')
    // 不在模板里的步名不认（否则主体会切到一步不存在的产物）
    expect(flowBodyStep(stage(), 'nope')).toBe('review')
    expect(flowBodyStep(stage({ status: 'done', step: 'done', step_index: 5 }), '')).toBe('done')
    // 结束时点的最后一步（自定义模板里也不写死 done）
    const custom = stage({ steps: ['a', 'b'], step: 'b', step_index: 1, status: 'dropped' })
    expect(flowBodyStep(custom, '')).toBe('b')
  })
})

describe('timeline text', () => {
  it('writes every event kind in words', () => {
    expect(flowEventText(event({ kind: 'start', to: 'design' }))).toBe('流程开始，第一步：设计')
    expect(flowEventText(event({ from: 'design', to: 'review' }))).toBe('设计 → 评审')
    expect(flowEventText(event({ kind: 'finished', from: 'verify' }))).toBe('走完流程（验证 → 完成）')
    expect(flowEventText(event({ kind: 'back', from: 'review', to: 'design', reason: '缺验收标准' }))).toBe(
      '退回 评审 → 设计；原因：缺验收标准',
    )
    expect(flowEventText(event({ kind: 'approve', step: 'review' }))).toBe('批准了 评审')
    expect(flowEventText(event({ kind: 'gate', step: 'verify', ok: false, text: '没有检查命令' }))).toBe('验证 的门禁没过：没有检查命令')
    expect(flowEventText(event({ kind: 'blocked', step: 'doing', reason: '设备不在' }))).toBe('实施 被阻塞；原因：设备不在')
    expect(flowEventText(event({ kind: 'dropped', step: 'design', reason: '不做了' }))).toBe('放弃流程（设计）；原因：不做了')
    expect(flowEventText(event({ kind: 'level', from: 'record', to: 'remind' }))).toBe('放权等级 record → remind')
    expect(flowEventText(event({ kind: 'doc_linked', text: '' }))).toBe('关联了文档')
    expect(flowEventText(event({ kind: 'feedback' }))).toBe('把批注发给 agent')
  })

  it('keeps the raw line of an event it cannot place (never loses it)', () => {
    expect(flowEventText(event({ kind: 'other', text: '手写的一行日志' }))).toBe('手写的一行日志')
    // 空原文也不显示空白串
    expect(flowEventText(event({ kind: 'other', text: '' }))).toBe('其它记录')
    expect(flowEventText(event({ kind: 'other', text: undefined }))).toBe('其它记录')
  })

  it('labels the event kind and who did it', () => {
    expect(flowEventKind(event({ kind: 'gate' }))).toBe('门禁')
    expect(flowEventKind(event({ kind: 'other' }))).toBe('记录')
    expect(flowEventActor('human')).toBe('你')
    expect(flowEventActor('system')).toBe('系统')
    expect(flowEventActor('agent:session-abcdef123')).toBe('agent 会话 session-')
    expect(flowEventActor('agent:abc')).toBe('agent 会话 abc')
    expect(flowEventActor('')).toBe('')
    // 不认识的来源原样显示（不吞掉信息）
    expect(flowEventActor('worker:w-1')).toBe('worker:w-1')
    setLocale('en-US')
    expect(flowEventActor('human')).toBe('You')
    expect(flowEventText(event({ kind: 'approve', step: 'review' }))).toBe('Approved Review')
  })

  it('finds the event that ended the flow', () => {
    expect(flowEndEvent([])).toBeNull()
    const events = [
      event({ kind: 'start' }),
      event({ kind: 'dropped', reason: '不做了' }),
      event({ kind: 'other', text: '之后的一行' }),
    ]
    expect(flowEndEvent(events)?.reason).toBe('不做了')
    const finished = [event({ kind: 'finished', reason: 'issue 已关' })]
    expect(flowEndEvent(finished)?.kind).toBe('finished')
  })
})

describe('runs of a flow', () => {
  it('reads the run and the run count, first run when the server says nothing', () => {
    expect(flowRunOf({})).toBe(1)
    expect(flowRunOf({ run: 3 })).toBe(3)
    expect(flowRunOf({ run: 0 })).toBe(1)
    expect(flowRunsOf({ run: 2, runs: 3 })).toBe(3)
    // 只有 run 没有 runs 时至少是它自己（旧服务端）
    expect(flowRunsOf({ run: 2 })).toBe(2)
    expect(flowRunsOf({})).toBe(1)
    // runs 比 run 小不可能，按 run 算（不画出轮次比自己还少的切换）
    expect(flowRunsOf({ run: 4, runs: 2 })).toBe(4)
  })

  it('reads ?run= and leaves the current run unparameterised', () => {
    expect(flowRunFromQuery('2')).toBe(2)
    expect(flowRunFromQuery(['3'])).toBe(3)
    for (const raw of ['', '0', '-1', 'nope', undefined, null, 1.5]) expect(flowRunFromQuery(raw)).toBe(raw === 1.5 ? 1 : 0)
    expect(flowRunQueryValue(1, 3)).toBe('1')
    expect(flowRunQueryValue(2, 3)).toBe('2')
    // 当前轮不带参数
    expect(flowRunQueryValue(3, 3)).toBe('')
    expect(flowRunQueryValue(0, 3)).toBe('')
  })

  it('labels only the later runs and lists every run for the switch', () => {
    expect(flowRunLabel(1)).toBe('')
    expect(flowRunLabel(2)).toBe('第 2 轮')
    expect(flowRuns(3)).toEqual([1, 2, 3])
    expect(flowRuns(0)).toEqual([1])
    expect(flowRunOptionLabel(1, 3)).toBe('第 1 轮')
    expect(flowRunOptionLabel(3, 3)).toBe('第 3 轮（当前）')
    setLocale('en-US')
    expect(flowRunLabel(2)).toBe('Run 2')
    expect(flowRunOptionLabel(2, 2)).toBe('Run 2 (current)')
  })

  it('keeps the rows of two runs of one work item apart and opens the row\u2019s own run', () => {
    const first = stage({ status: 'dropped', run: 1, runs: 2 })
    const second = stage({ run: 2, runs: 2 })
    expect(flowRowKey(first)).not.toBe(flowRowKey(second))
    expect(flowRowKey(first)).toBe('w-1#1')
    expect(flowRowKey(second)).toBe('w-1#2')
    // 已结束的行带上自己那一轮（归档的第 1 轮与当前轮是同一个工作项）；进行中的不带
    expect(flowRowLink(first)).toBe('/flows/w-1?run=1')
    expect(flowRowLink({ ...second, status: 'done', run: 2 })).toBe('/flows/w-1?run=2')
    expect(flowRowLink(second)).toBe('/flows/w-1')
    // 没有比它新的轮次才是当前轮
    expect(flowHistoricRun(first)).toBe(true)
    expect(flowHistoricRun(second)).toBe(false)
    expect(flowHistoricRun({ run: 1 })).toBe(false)
  })

  it('counts only the plan of the run it reads (stamp 0 belongs to the first run)', () => {
    expect(flowRunMatches(2, 2)).toBe(true)
    expect(flowRunMatches(1, 2)).toBe(false)
    // 轮次出现之前写的链接只算第 1 轮（与服务端 jobstore.RunMatches 同口径）
    expect(flowRunMatches(0, 1)).toBe(true)
    expect(flowRunMatches(0, 2)).toBe(false)
    expect(flowRunMatches(undefined, 1)).toBe(true)

    const links = [
      { kind: 'plan' as const, ref: 'p-old', created_at: 10, stage_run: 1 },
      { kind: 'plan' as const, ref: 'p-new', created_at: 20, stage_run: 2 },
      { kind: 'doc' as const, ref: 'docs/design.md', role: 'design' },
    ]
    expect(flowPlanLinkOf(links, 1)).toBe('p-old')
    expect(flowPlanLinkOf(links, 2)).toBe('p-new')
    // 这一轮没关联计划：不给旧轮的（“旧轮的计划不算本轮的产物”）
    expect(flowPlanLinkOf(links, 3)).toBe('')
    expect(flowPlanLinkOf(undefined, 1)).toBe('')
    // 同一轮关联了两个时取最新的那个
    const again = [...links, { kind: 'plan' as const, ref: 'p-newer', created_at: 30, stage_run: 2 }]
    expect(flowPlanLinkOf(again, 2)).toBe('p-newer')
  })

  it('asks before another run and reuses the template and the repository', () => {
    const done = stage({ status: 'done', step: 'done', step_index: 5, run: 2, runs: 2, repo: 'inner/app' })
    const ask = flowRestartConfirm(done)
    // 说清开的是第几轮（第 3 轮）、第 2 轮完整保留、新一轮要重新关联计划
    expect(ask).toContain('第 3 轮')
    expect(ask).toContain('第 2 轮完整保留')
    expect(ask).toContain('重新关联')
    expect(flowRestartRequest(done)).toEqual({ template: 'feature', repo: 'inner/app' })
    // 项目根仓库（没有 repo）时留空，不把 undefined 发出去
    expect(flowRestartRequest({ template: 'small' })).toEqual({ template: 'small', repo: '' })
    setLocale('en-US')
    expect(flowRestartConfirm(done)).toContain('run 3')
  })
})
