// 「交给 agent」的纯逻辑（utils/stageDispatch.ts，设计 2026-12-03-flows-page-phase2 §4 / §5）：
// 去向、请求体（任务书编辑后 + 补充说明）、worktree 的口径、409 的两种含义、各步主按钮、
// 进行中的派发筛选、?dispatch=1 只开一次。
import { afterEach, describe, expect, it } from 'vitest'
import { setLocale } from '../store/locale'
import { translate } from '../i18n'
import type { StageBrief } from '../api/stage'
import type { MetaAgent, MetaProject, StageHistoryEvent, WorkLink, WorkStageView } from '../api/types'
import { flowEventLink, flowEventText } from './flows'
import {
  briefRefreshAction,
  buildStageDispatchRequest,
  dispatchQueryRequested,
  EMPTY_STAGE_DISPATCH_FORM,
  inflightDispatches,
  shouldAutoDispatch,
  stageActions,
  stageAgentOptions,
  stageDestinations,
  stageDispatchErrorView,
  stageDispatchJobIds,
  stageDispatchText,
  stageDispatchable,
  stageWorktreeDefault,
  stageWorktreeOffered,
  withoutDispatchQuery,
  type StageDispatchForm,
} from './stageDispatch'

const zh = (key: string, params?: Record<string, string | number>): string => translate(key, params, 'zh-CN')

const form = (over: Partial<StageDispatchForm> = {}): StageDispatchForm => ({ ...EMPTY_STAGE_DISPATCH_FORM, ...over })

function stage(over: Partial<WorkStageView> = {}): WorkStageView {
  return {
    work_item_id: 'w-1',
    template: 'feature',
    steps: ['design', 'review', 'plan', 'doing', 'verify', 'done'],
    step: 'design',
    step_index: 0,
    step_entered_at: 1000,
    status: 'active',
    level: 'record',
    review_max: 2,
    ...over,
  }
}

function brief(over: Partial<StageBrief> = {}): StageBrief {
  return {
    step: 'verify',
    text: '任务书',
    gate: { step: 'verify', ok: false, missing: [] },
    expect: 'fp-1',
    workflow: { template: 'verify', vars: { project: 'p', commit: 'abc1234' } },
    ...over,
  }
}

afterEach(() => setLocale('zh-CN'))

describe('destinations and the worktree switch', () => {
  it('sends design / plan / doing to a job or a session, review to a job only', () => {
    expect(stageDestinations('design')).toEqual(['job', 'session'])
    expect(stageDestinations('plan')).toEqual(['job', 'session'])
    expect(stageDestinations('doing')).toEqual(['job', 'session'])
    expect(stageDestinations('review')).toEqual(['job'])
    // verify 走验证运行，done 没有活
    expect(stageDestinations('verify')).toEqual([])
    expect(stageDestinations('done')).toEqual([])
    expect(stageDispatchable('review')).toBe(true)
    expect(stageDispatchable('verify')).toBe(false)
  })

  it('offers a worktree on the doing step only, on by default for the small template', () => {
    expect(stageWorktreeOffered('doing')).toBe(true)
    for (const s of ['design', 'review', 'plan', 'verify']) expect(stageWorktreeOffered(s)).toBe(false)
    expect(stageWorktreeDefault('doing', 'small')).toBe(true)
    expect(stageWorktreeDefault('doing', 'feature')).toBe(false)
    expect(stageWorktreeDefault('design', 'small')).toBe(false)
  })
})

describe('the request body', () => {
  it('sends the edited task book with the extra note appended', () => {
    expect(stageDispatchText('原文', '')).toBe('原文')
    expect(stageDispatchText('改过的一行\n第二行', '  补一句  ')).toBe('改过的一行\n第二行\n\n补一句')
    // 尾部空白先收掉，免得正文与补充说明之间空出一堆行
    expect(stageDispatchText('正文  \n\n', '补充')).toBe('正文\n\n补充')
    expect(stageDispatchText('   ', '')).toBe('')
  })

  it('builds a job dispatch with only the fields that were filled in', () => {
    const built = buildStageDispatchRequest(
      'design',
      'fp-1',
      form({ text: '服务端任务书', extra: '按现有分支提交', agent: ' claude ', model: ' ', runner: 'w-1', timeoutSec: '600' }),
    )
    expect(built.error).toBe('')
    expect(built.req).toEqual({
      step: 'design',
      expect: 'fp-1',
      text: '服务端任务书\n\n按现有分支提交',
      to: 'job',
      job: { agent: 'claude', runner: 'w-1', timeout_sec: 600 },
    })
    // 只填 agent 时其余字段不出现（服务端用项目默认）
    expect(buildStageDispatchRequest('plan', '', form({ text: 't', agent: 'claude' })).req).toEqual({
      step: 'plan',
      text: 't',
      to: 'job',
      job: { agent: 'claude' },
    })
  })

  it('drops the worktree outside the doing step and passes it inside', () => {
    const doing = buildStageDispatchRequest('doing', '', form({ text: 't', agent: 'a', worktree: true }))
    expect(doing.req?.job?.worktree).toBe(true)
    const design = buildStageDispatchRequest('design', '', form({ text: 't', agent: 'a', worktree: true }))
    expect(design.req?.job).not.toHaveProperty('worktree')
  })

  it('carries again only when asked', () => {
    expect(buildStageDispatchRequest('design', '', form({ text: 't', agent: 'a' })).req?.again).toBeUndefined()
    expect(buildStageDispatchRequest('design', '', form({ text: 't', agent: 'a' }), { again: true }).req?.again).toBe(true)
  })

  it('sends to a session without job fields', () => {
    const built = buildStageDispatchRequest('plan', 'fp', form({ text: 't', to: 'session', sessionId: ' s-1 ', agent: 'claude' }))
    expect(built.req).toEqual({ step: 'plan', expect: 'fp', text: 't', to: 'session', session_id: 's-1' })
  })

  it('refuses locally what the server would refuse anyway', () => {
    expect(buildStageDispatchRequest('design', '', form({ text: '  ', agent: 'a' }))).toEqual({
      req: null,
      error: zh('flows.dispatch.err.emptyText'),
    })
    expect(buildStageDispatchRequest('design', '', form({ text: 't', agent: ' ' })).error).toBe(zh('flows.dispatch.err.agent'))
    expect(buildStageDispatchRequest('design', '', form({ text: 't', to: 'session', sessionId: '' })).error).toBe(
      zh('flows.dispatch.err.session'),
    )
    // review 不能交给会话（服务端 400，这里不给按钮也不发）
    expect(buildStageDispatchRequest('review', '', form({ text: 't', to: 'session', sessionId: 's-1' })).error).toBe(
      zh('flows.dispatch.err.to', { step: '评审' }),
    )
  })
})

describe('the two 409 answers', () => {
  it('names the job already working on the step and drops the error once again is on', () => {
    const v = stageDispatchErrorView({
      status: 409,
      message: 'stage dispatch failed - stage design already has an unfinished dispatch: job j-9',
      body: { job_id: 'j-9', step: 'design' },
    })
    expect(v).toEqual({ kind: 'busy', text: zh('flows.dispatch.busy', { job: 'j-9' }), jobId: 'j-9' })
  })

  it('tells a stale flow apart and asks for a fresh task book', () => {
    const v = stageDispatchErrorView({ status: 409, errCode: 'stale_card', message: 'stage dispatch failed - stale' })
    expect(v).toEqual({ kind: 'stale', text: zh('flows.dispatch.stale'), jobId: '' })
    // 该步已不是当前步 / 流程已结束也是 409（没有 job_id）：同样当作流程变了，重新取任务书
    expect(stageDispatchErrorView({ status: 409, detail: 'the flow is at plan, not design' }).kind).toBe('stale')
  })

  it('falls back to the server detail, and to the permission hint on 403', () => {
    expect(stageDispatchErrorView({ status: 400, detail: 'text is required' })).toEqual({
      kind: 'other',
      text: zh('flows.dispatch.err.failed', { reason: 'text is required' }),
      jobId: '',
    })
    expect(stageDispatchErrorView({ status: 403, message: 'forbidden' })).toEqual({
      kind: 'forbidden',
      text: zh('flows.dispatch.err.forbidden'),
      jobId: '',
    })
    expect(stageDispatchErrorView(new Error('boom')).text).toBe('boom')
  })
})

describe('the main button of each step', () => {
  it('dispatches the task book on design / plan and a job on review', () => {
    expect(stageActions(stage({ step: 'design', step_index: 0 })).actions.map((a) => a.kind)).toEqual(['dispatch'])
    expect(stageActions(stage({ step: 'design' })).actions[0].label).toBe('交给 agent 写设计稿')
    expect(stageActions(stage({ step: 'plan', step_index: 2 })).actions[0].label).toBe('交给 agent 拆计划')
    const review = stageActions(stage({ step: 'review', step_index: 1 })).actions
    expect(review.map((a) => a.kind)).toEqual(['review'])
    expect(review[0].label).toBe('派评审 job')
  })

  it('dispatches each linked plan on doing, and the task book when there is none', () => {
    const withPlans = stageActions(stage({ step: 'doing', step_index: 3 }), {
      plans: [{ id: 'p-1', title: '导出' }, { id: 'p-2' }],
    })
    expect(withPlans.actions.map((a) => [a.kind, a.planId])).toEqual([['plan', 'p-1'], ['plan', 'p-2']])
    expect(withPlans.actions[0].label).toBe(zh('flows.action.planRun', { plan: '导出' }))
    // 没有标题就用 id，不出现「派发计划 」
    expect(withPlans.actions[1].label).toBe(zh('flows.action.planRun', { plan: 'p-2' }))

    const noPlan = stageActions(stage({ step: 'doing', step_index: 3 }), { plans: [] })
    expect(noPlan.actions.map((a) => a.kind)).toEqual(['dispatch'])
    expect(noPlan.actions[0].label).toBe('交给 agent 实现')
  })

  it('runs the verification from the brief and says why when there is no workflow', () => {
    const at = stage({ step: 'verify', step_index: 4 })
    expect(stageActions(at, { brief: brief() }).actions.map((a) => a.kind)).toEqual(['verify'])
    // 还没读到任务书：不给结论（按钮与原因都先空着）
    expect(stageActions(at, { brief: undefined })).toEqual({ actions: [], note: '' })
    expect(stageActions(at, { brief: brief({ workflow: undefined }) })).toEqual({
      actions: [],
      note: zh('flows.action.verifyNoWorkflow'),
    })
  })

  it('offers nothing on done and on a finished flow', () => {
    expect(stageActions(stage({ step: 'done', step_index: 5 }))).toEqual({ actions: [], note: '' })
    expect(stageActions(stage({ step: 'design', status: 'done' }))).toEqual({ actions: [], note: '' })
    expect(stageActions(stage({ step: 'design', status: 'dropped' }))).toEqual({ actions: [], note: '' })
  })

  it('hides the dispatch entry without job.submit, but keeps the plan run and the verification', () => {
    expect(stageActions(stage({ step: 'design' }), { canDispatch: false })).toEqual({ actions: [], note: '' })
    expect(stageActions(stage({ step: 'review', step_index: 1 }), { canDispatch: false }).actions).toEqual([])
    expect(stageActions(stage({ step: 'doing', step_index: 3 }), { canDispatch: false }).actions).toEqual([])
    // 计划派发与验证运行不需要 job.submit：照常给按钮
    const plans = stageActions(stage({ step: 'doing', step_index: 3 }), { canDispatch: false, plans: [{ id: 'p-1' }] })
    expect(plans.actions.map((a) => a.kind)).toEqual(['plan'])
    expect(stageActions(stage({ step: 'verify', step_index: 4 }), { canDispatch: false, brief: brief() }).actions.map((a) => a.kind)).toEqual(
      ['verify'],
    )
  })
})

describe('the in-flight dispatch card', () => {
  const link = (over: Partial<WorkLink> = {}): WorkLink => ({ kind: 'job', ref: 'j-1', role: 'design', created_at: 1200, ...over })

  it('keeps the job links of the current role entered after the step began and still running', () => {
    const links = [
      link(),
      link({ ref: 'j-old', created_at: 900 }), // 上一步（或上一轮）的链接
      link({ ref: 'j-review', role: 'review' }), // 别的步
      link({ ref: 'j-done' }),
      link({ kind: 'doc', ref: 'docs/design/x.md', role: 'design' }),
    ]
    const jobs = {
      'j-1': { status: 'running' as const, agent: 'claude', started_at: 1300 },
      'j-old': { status: 'running' as const },
      'j-review': { status: 'running' as const },
      'j-done': { status: 'done' as const },
    }
    expect(inflightDispatches(links, 'design', 1000, jobs)).toEqual([
      { id: 'j-1', agent: 'claude', status: 'running', startedAt: 1300 },
    ])
    // 读不到状态（job 已被删）不显示，也不崩
    expect(inflightDispatches(links, 'design', 1000, {})).toEqual([])
    // 没有 links 时为空
    expect(inflightDispatches(undefined, 'design', 1000, jobs)).toEqual([])
  })

  it('collects the ids to read first without duplicates', () => {
    const links = [link(), link(), link({ ref: 'j-2' }), link({ ref: 'j-old', created_at: 10 }), link({ role: 'doing' })]
    expect(stageDispatchJobIds(links, 'design', 1000)).toEqual(['j-1', 'j-2'])
  })
})

describe('?dispatch=1 opens the dialog once', () => {
  it('reads the flag in its several spellings', () => {
    for (const raw of ['1', 'true', ' yes ']) expect(dispatchQueryRequested(raw)).toBe(true)
    for (const raw of ['0', '', undefined, null, 1]) expect(dispatchQueryRequested(raw)).toBe(false)
    expect(dispatchQueryRequested(['1'])).toBe(true)
  })

  it('opens for a running flow on a dispatchable step, and only the first time', () => {
    expect(shouldAutoDispatch('1', stage(), false)).toBe(true)
    expect(shouldAutoDispatch('1', stage(), true)).toBe(false)
    expect(shouldAutoDispatch('0', stage(), false)).toBe(false)
    expect(shouldAutoDispatch('1', null, false)).toBe(false)
    // 结束了 / 这一步不派（verify、done）都不自动开
    expect(shouldAutoDispatch('1', stage({ status: 'done' }), false)).toBe(false)
    expect(shouldAutoDispatch('1', stage({ step: 'verify', step_index: 4 }), false)).toBe(false)
  })

  it('drops the parameter from the address and keeps everything else', () => {
    expect(withoutDispatchQuery({ dispatch: '1', tab: 'timeline' })).toEqual({ tab: 'timeline' })
    expect(withoutDispatchQuery({})).toEqual({})
  })
})

describe('agent candidates', () => {
  const agent = (key: string, over: Partial<MetaAgent> = {}): MetaAgent => ({ key, type: 'cli-agent', ...over })

  it('narrows to the project allowlist and drops interactive-only agents', () => {
    const agents = [agent('b'), agent('a'), agent('exec', { type: 'exec' }), agent('pty', { interactive: true }), agent('both', { interactive: true, batch: true })]
    const project = { key: 'p', allowed_agents: ['a', 'pty', 'both'], allowed_runners: [] } as MetaProject
    expect(stageAgentOptions(agents, project).map((a) => a.key)).toEqual(['a', 'both'])
    // 空名单 = 不限项目，但仍去掉只能交互启动的 agent
    expect(stageAgentOptions(agents, undefined).map((a) => a.key)).toEqual(['a', 'b', 'both', 'exec'])
  })
})

describe('the dispatch event on the timeline', () => {
  const event = (over: Partial<StageHistoryEvent> = {}): StageHistoryEvent => ({ at: 1000, kind: 'dispatch', ...over })

  it('names the job or the session it handed the step to', () => {
    expect(flowEventText(event({ step: 'design', job: 'j-1' }))).toBe('派给 job j-1')
    expect(flowEventText(event({ step: 'plan', session: 's-1' }))).toBe('交给会话 s-1')
    setLocale('en-US')
    expect(flowEventText(event({ job: 'j-1' }))).toBe('Handed to job j-1')
  })

  it('links the job / the session, and nothing else', () => {
    expect(flowEventLink(event({ job: 'j/1' }))).toBe('/jobs/j%2F1')
    expect(flowEventLink(event({ session: 's 1' }))).toBe('/sessions?sid=s%201')
    expect(flowEventLink(event({}))).toBe('')
    expect(flowEventLink({ at: 1, kind: 'approve', step: 'review' })).toBe('')
  })
})

describe('briefRefreshAction', () => {
  const prev = { text: '服务端任务书', expect: 'fp-1' }
  it('keeps what the user is typing when the page re-fetches an unchanged gate', () => {
    expect(briefRefreshAction(prev, '服务端任务书 + 我写了一半', { text: '服务端任务书', expect: 'fp-1' })).toBe('keep')
    expect(briefRefreshAction(prev, '服务端任务书', { text: '服务端任务书', expect: 'fp-1' })).toBe('keep')
  })
  it('replaces an untouched text when the gate moved', () => {
    expect(briefRefreshAction(prev, '服务端任务书', { text: '新任务书', expect: 'fp-2' })).toBe('replace')
  })
  it('only flags an edited text when the gate moved', () => {
    expect(briefRefreshAction(prev, '我改过', { text: '新任务书', expect: 'fp-2' })).toBe('notify')
  })
  it('loads the first brief', () => {
    expect(briefRefreshAction(null, '', { text: 't', expect: 'fp' })).toBe('replace')
  })
})
