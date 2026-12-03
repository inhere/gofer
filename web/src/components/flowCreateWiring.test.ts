// 新建流程对话框与 /flows 入口的接线（设计 2026-12-03 §3.1 / §7）：请求编排只走 utils/flowCreate.ts，
// 组件不自己拼请求；列表页的两个入口都开同一个对话框。
import { describe, expect, it } from 'vitest'

const mods = import.meta.glob(['./FlowCreateDialog.vue', '../views/Flows.vue', '../api/stage.ts'], {
  eager: true,
  query: '?raw',
  import: 'default',
}) as Record<string, string>
const src = (n: string): string => {
  const k = Object.keys(mods).find((x) => x.endsWith(n))
  if (!k) throw new Error(`missing ${n}`)
  return mods[k]
}

describe('new flow dialog wiring', () => {
  it('the dialog hands the whole orchestration to utils/flowCreate', () => {
    const v = src('FlowCreateDialog.vue')
    expect(v).toContain('createFlow(')
    expect(v).toContain('flowDetailLink(res.workItemId, form.after)')
    expect(v).toContain('createIssue: (id, body) => createTrackerIssue(id, body)')
    expect(v).toContain('startByIssue: startFlowByIssue')
    expect(v).toContain('startOnItem: startFlowOnItem')
    // 开流程失败但 issue 已建好：切来源 + 选中它 + 提示
    expect(v).toContain('if (res.issueId) {')
    expect(v).toContain("form.source = 'issue'")
    expect(v).toContain("notice.value = t('flows.create.issueCreated', { id: res.issueId })")
    expect(v).toContain('data-test="flow-notice"')
  })

  it('offers the three sources, the template and where to go after the start', () => {
    const v = src('FlowCreateDialog.vue')
    expect(v).toContain('v-for="s in FLOW_SOURCES"')
    expect(v).toContain(':data-test="`flow-source-${s}`"')
    expect(v).toContain('v-for="v in FLOW_TEMPLATES"')
    expect(v).toContain('v-for="v in FLOW_AFTERS"')
    expect(v).toContain('issueRepos(repos.value)')
    expect(v).toContain('issueRepoLabel(')
    expect(v).toContain('listTrackerIssues(')
    expect(v).toContain('listWorkItems(')
    expect(v).toContain('<ProjectFilter')
    expect(v).toContain('data-test="flow-submit"')
  })

  it('/flows has the header button and the empty state button, the command moved to a hint', () => {
    const v = src('Flows.vue')
    expect(v).toContain('data-test="flow-create"')
    expect(v).toContain('data-test="flow-empty-create"')
    expect(v).toContain('<FlowCreateDialog v-if="showCreate" :project="project" @close="showCreate = false" />')
    expect(v).toContain("t('flows.list.emptyHintCmd')")
    expect(v).toContain("t('flows.list.create')")
  })

  it('the stage api exposes both start routes', () => {
    const v = src('stage.ts')
    expect(v).toContain("'/v1/work-items/stage'")
    expect(v).toContain('`/v1/work-items/${encodeURIComponent(id)}/stage`')
    expect(v).toContain('export function startFlowByIssue')
    expect(v).toContain('export function startFlowOnItem')
  })
})
