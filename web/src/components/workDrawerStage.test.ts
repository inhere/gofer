import { describe, expect, it } from 'vitest'

function raw(value: object): string {
  return Object.values(value)[0] as string
}

const drawer = raw(import.meta.glob('./WorkDrawer.vue', { eager: true, query: '?raw', import: 'default' }))

// 详情页流程区的接线（计划 2026-11-26 F5）：读哪个接口、三个动作调哪个接口、门禁没过怎么显示。
// 画出来的样子由 WorkStage.vue 的 SSR 用例覆盖，接口与参数由 api/stage.test.ts 覆盖。
describe('work drawer stage wiring', () => {
  it('reads the flow of the item together with the detail', () => {
    expect(drawer).toContain('getWorkStage(props.id)')
    // 没有流程是 404，只当「不显示」，不让详情报错
    expect(drawer).toContain('await getWorkStage(props.id).catch(() => null)')
  })

  it('renders the flow block only when the item has one', () => {
    expect(drawer).toContain('<WorkStage\n          v-if="stage"')
    expect(drawer).toContain(':stage="stage"')
    expect(drawer).toContain("@level=\"setStageLevel\"")
  })

  it('calls done and approve, and shows what the gate still wants instead of an error', () => {
    expect(drawer).toContain("kind === 'done' ? await stageDone(d.id, fp) : await stageApprove(d.id, fp)")
    expect(drawer).toContain('notice.value = stageDoneNotice(res.gate)')
  })

  it('sends the typed reason with the flow when sending it back', () => {
    expect(drawer).toContain('await stageBack(d.id, reason.trim(), stage.value?.fingerprint ?? \'\')')
    // 空理由不发（服务端 400）
    expect(drawer).toContain('!reason.trim()')
  })

  it('switches the level and explains a refused approval', () => {
    expect(drawer).toContain('await stageSetLevel(d.id, level)')
    expect(drawer).toContain("e.status === 403")
    expect(drawer).toContain("t('work.stage.err.forbidden')")
  })

  it('finishes or abandons an orphan flow from the flow bar', () => {
    expect(drawer).toContain('@finish="stageFinishNow"')
    expect(drawer).toContain('@drop="stageDropFlow"')
    // 两个动作都带流程条的指纹，过期时提示并重拉（与批准 / 退回同一口径）
    expect(drawer).toContain("await stageFinish(d.id, reason.trim(), stage.value?.fingerprint ?? '')")
    expect(drawer).toContain("await stageDrop(d.id, reason.trim(), stage.value?.fingerprint ?? '')")
  })

  it('opens a linked document in the reader with the work item, from the links list', () => {
    // 关联项里的 doc 路径做成阅读页链接，带 work=<id>：在那里加的批注挂到本流程的评审轮次。
    expect(drawer).toContain(`l.kind === 'doc' && docLinkHref(l.ref)`)
    expect(drawer).toContain('docReaderHref({ projectKey: key, work: detail.value?.id ?? \'\' }, path)')
  })

  it('sends the flow view fingerprint with its buttons and refreshes when it is stale', () => {
    expect(drawer).toContain("const fp = stage.value?.fingerprint ?? ''")
    expect(drawer).toContain('else if (isStaleCard(e)) await staleStageRefresh(d.id)')
    expect(drawer).toContain("notice.value = t('today.card.stale')")
    expect(drawer).toContain('stage.value = await getWorkStage(id)')
  })

  it('labels the flow lines of the journal timeline', () => {
    expect(drawer).toContain("stage: 'work.d.kindStage'")
    expect(drawer).toContain("stage_action: 'work.d.kindStageAction'")
  })
})
