// 「新建流程」的纯逻辑（utils/flowCreate.ts，设计 2026-12-03 §3.1）：三种来源的请求顺序、
// 建 issue 成功但开流程失败时不重复建、必填校验、详情页地址与搜索候选。
import { describe, expect, it, vi } from 'vitest'
import { translate } from '../i18n'
import type { TrackerIssue, TrackerRepo, WorkItem, WorkStageView } from '../api/types'
import type { StartFlowOnItemRequest, StartFlowRequest } from '../api/stage'
import type { NewIssueRequest } from './dispatch'
import {
  createFlow,
  EMPTY_FLOW_CREATE_FORM,
  flowDetailLink,
  issueOptions,
  relativeRepo,
  validateFlowCreate,
  workItemOptions,
  type FlowCreateDeps,
  type FlowCreateForm,
} from './flowCreate'

const zh = (key: string, params?: Record<string, string | number>): string => translate(key, params, 'zh-CN')

const repo = (over: Partial<TrackerRepo> = {}): TrackerRepo => ({
  tracker_id: 't1',
  project_key: 'self',
  rel_path: '',
  prefix: 'zz',
  last_sync_at: 0,
  sync_summary: '',
  ...over,
})

const form = (over: Partial<FlowCreateForm> = {}): FlowCreateForm => ({
  ...EMPTY_FLOW_CREATE_FORM,
  project: 'self',
  ...over,
})

const view = (id: string): WorkStageView => ({ work_item_id: id } as WorkStageView)

function recorder(over: Partial<FlowCreateDeps> = {}): FlowCreateDeps {
  return {
    repos: over.repos ?? [repo()],
    createIssue: over.createIssue ?? vi.fn(async (_trackerId: string, _body: NewIssueRequest) => ({ issue: { id: 'zz-1' } })),
    startByIssue: over.startByIssue ?? vi.fn(async (_req: StartFlowRequest) => view('w-1')),
    startOnItem: over.startOnItem ?? vi.fn(async (_id: string, _req: StartFlowOnItemRequest) => view('w-2')),
  }
}

describe('create flow request order per source', () => {
  it('new issue: creates the issue first, then starts the flow with it', async () => {
    const createIssue = vi.fn(async (_id: string, _body: NewIssueRequest) => ({ issue: { id: 'zz-7' } }))
    const startByIssue = vi.fn(async (_req: StartFlowRequest) => view('w-7'))
    const res = await createFlow(
      recorder({ createIssue, startByIssue }),
      form({ source: 'new', trackerId: 't1', title: '导出 CSV', description: '按筛选导出', repo: 'web', template: 'small', after: 'dispatch' }),
    )
    expect(res).toEqual({ ok: true, error: '', issueId: 'zz-7', workItemId: 'w-7' })
    expect(createIssue).toHaveBeenCalledTimes(1)
    expect(createIssue.mock.calls[0][0]).toBe('t1')
    expect(createIssue.mock.calls[0][1]).toEqual({ title: '导出 CSV', description: '按筛选导出', priority: 2, type: 'task' })
    expect(startByIssue.mock.calls[0][0]).toEqual({
      issue: 'zz-7',
      template: 'small',
      project: 'self',
      title: '导出 CSV',
      repo: 'web',
    })
  })

  it('existing issue: no issue is created and the server keeps the issue title', async () => {
    const createIssue = vi.fn(async (_id: string, _body: NewIssueRequest) => ({ issue: { id: 'zz-9' } }))
    const startByIssue = vi.fn(async (_req: StartFlowRequest) => view('w-1'))
    const res = await createFlow(recorder({ createIssue, startByIssue }), form({ source: 'issue', issueId: 'zz-3' }))
    expect(res).toEqual({ ok: true, error: '', issueId: '', workItemId: 'w-1' })
    expect(createIssue).not.toHaveBeenCalled()
    expect(startByIssue.mock.calls[0][0]).toEqual({ issue: 'zz-3', template: 'feature', project: 'self' })
  })

  it('existing work item: starts on that item, the project comes from the item', async () => {
    const startOnItem = vi.fn(async (_id: string, _req: StartFlowOnItemRequest) => view('w-5'))
    const d = recorder({ startOnItem })
    const res = await createFlow(d, form({ source: 'item', workItemId: 'w-5', template: 'small', repo: 'api' }))
    expect(res).toEqual({ ok: true, error: '', issueId: '', workItemId: 'w-5' })
    expect(d.createIssue).not.toHaveBeenCalled()
    expect(startOnItem.mock.calls[0]).toEqual(['w-5', { template: 'small', repo: 'api' }])
  })
})

describe('a created issue survives a failed flow start', () => {
  it('keeps the issue id and does not create a second issue when retried', async () => {
    const createIssue = vi.fn(async (_id: string, _body: NewIssueRequest) => ({ issue: { id: 'zz-9' } }))
    const startByIssue = vi
      .fn()
      .mockRejectedValueOnce(new Error('stage already active'))
      .mockResolvedValueOnce(view('w-9'))
    const d = recorder({ createIssue, startByIssue })
    const f = form({ source: 'new', trackerId: 't1', title: '登录页' })

    const first = await createFlow(d, f)
    expect(first.ok).toBe(false)
    expect(first.issueId).toBe('zz-9')
    expect(first.workItemId).toBe('')
    expect(first.error).toBe(zh('flows.create.err.startFailed', { reason: 'stage already active' }))

    // 表单据 issueId 切到「选已有 issue」并选中它，重试只开流程
    const retry = await createFlow(d, { ...f, source: 'issue', issueId: first.issueId })
    expect(retry.ok).toBe(true)
    expect(retry.workItemId).toBe('w-9')
    expect(createIssue).toHaveBeenCalledTimes(1)
    expect(startByIssue).toHaveBeenCalledTimes(2)
    expect(startByIssue.mock.calls[1][0]).toMatchObject({ issue: 'zz-9' })
  })

  it('does not touch the flow when creating the issue fails', async () => {
    const createIssue = vi.fn(async (_id: string, _body: NewIssueRequest) => {
      throw new Error('repo zz has no id prefix')
    })
    const startByIssue = vi.fn(async (_req: StartFlowRequest) => view('w-9'))
    const res = await createFlow(recorder({ createIssue, startByIssue }), form({ source: 'new', trackerId: 't1', title: '登录页' }))
    expect(res.ok).toBe(false)
    expect(res.issueId).toBe('')
    expect(res.error).toBe(zh('flows.create.err.issueFailed', { reason: 'repo zz has no id prefix' }))
    expect(startByIssue).not.toHaveBeenCalled()
  })

  it('does not create an issue for a form that fails validation', async () => {
    const d = recorder()
    const res = await createFlow(d, form({ source: 'new', trackerId: 't1', title: '' }))
    expect(res).toEqual({ ok: false, error: zh('util.dispatch.err.emptyTitle'), issueId: '', workItemId: '' })
    expect(d.createIssue).not.toHaveBeenCalled()
    expect(d.startByIssue).not.toHaveBeenCalled()
  })
})

describe('required fields', () => {
  it('wants a project for the issue sources', () => {
    expect(validateFlowCreate(form({ source: 'new', project: '', trackerId: 't1', title: 'x' }), [repo()])).toBe(zh('flows.create.err.project'))
    expect(validateFlowCreate(form({ source: 'issue', project: '', issueId: 'zz-1' }), [repo()])).toBe(zh('flows.create.err.project'))
    expect(validateFlowCreate(form({ source: 'new', trackerId: 't1', title: 'x' }), [repo()])).toBe('')
  })

  it('wants an issue repository with an id prefix, and a title', () => {
    expect(validateFlowCreate(form({ source: 'new', title: 'x' }), [repo()])).toBe(zh('util.dispatch.err.pickRepo'))
    expect(validateFlowCreate(form({ source: 'new', trackerId: 't1', title: 'x' }), [repo({ prefix: '' })])).toBe(
      zh('util.dispatch.err.noRepoPrefix'),
    )
    expect(validateFlowCreate(form({ source: 'new', trackerId: 't1', title: '  ' }), [repo()])).toBe(zh('util.dispatch.err.emptyTitle'))
  })

  it('wants the picked issue or work item', () => {
    expect(validateFlowCreate(form({ source: 'issue', issueId: ' ' }), [repo()])).toBe(zh('flows.create.err.issue'))
    expect(validateFlowCreate(form({ source: 'item', workItemId: '' }), [repo()])).toBe(zh('flows.create.err.workItem'))
    expect(validateFlowCreate(form({ source: 'issue', issueId: 'zz-1' }), [repo()])).toBe('')
    // 已有工作项：项目取自工作项本身，不要求先选项目
    expect(validateFlowCreate(form({ source: 'item', project: '', workItemId: 'w-1' }), [repo()])).toBe('')
  })

  it('rejects an absolute repository sub-directory and an unknown template', () => {
    expect(validateFlowCreate(form({ source: 'issue', issueId: 'zz-1', repo: '/abs' }), [repo()])).toBe(zh('flows.create.err.repo'))
    expect(validateFlowCreate(form({ source: 'issue', issueId: 'zz-1', repo: 'C:\\native' }), [repo()])).toBe(zh('flows.create.err.repo'))
    expect(relativeRepo('./web')).toBe('web')
    expect(relativeRepo('web/api')).toBe('web/api')
    expect(relativeRepo('~/x')).toBe('')
    expect(validateFlowCreate(form({ source: 'issue', issueId: 'zz-1', template: 'huge' as never }), [repo()])).toBe(
      zh('flows.create.err.template'),
    )
  })
})

describe('where the dialog goes afterwards', () => {
  it('opens the detail page and marks a hand-over with ?dispatch=1', () => {
    expect(flowDetailLink('w-1', 'stop')).toBe('/flows/w-1')
    expect(flowDetailLink('w/1', 'dispatch')).toBe('/flows/w%2F1?dispatch=1')
  })

  it('lists search hits for issues and work items, skipping id-less rows', () => {
    const issues = [
      { id: 'zz-1', body: { title: '导出 CSV' }, rev: 1, updated_at: '' },
      { id: '', body: { title: 'no id' }, rev: 1, updated_at: '' },
    ] as TrackerIssue[]
    expect(issueOptions(issues)).toEqual([{ value: 'zz-1', label: 'zz-1', hint: '导出 CSV' }])
    const items = [
      { id: 'w-1', title: '登录页', project_key: 'self', status: 'todo' },
      { id: 'w-2', title: '', project_key: '', status: 'doing' },
    ] as unknown as WorkItem[]
    expect(workItemOptions(items)).toEqual([
      { value: 'w-1', label: '登录页', hint: 'self · todo' },
      { value: 'w-2', label: 'w-2', hint: 'doing' },
    ])
  })
})
