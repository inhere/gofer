// 文档阅读页的批注与「与上一轮相比」接线（设计 2026-12-01 第 1 部分）：
// 按钮画得出来（SSR），以及取数 / 提交调的是哪个接口、带哪些参数（没有 DOM 环境，按源码断言）。
import { afterEach, describe, expect, it } from 'vitest'
import { createSSRApp, h } from 'vue'
import { createMemoryHistory, createRouter } from 'vue-router'
import { renderToString } from 'vue/server-renderer'
import DocReader from './DocReader.vue'
import { setLocale } from '../store/locale'

const raw = (glob: Record<string, unknown>): string => Object.values(glob)[0] as string
const source = raw(import.meta.glob('./DocReader.vue', { eager: true, query: '?raw', import: 'default' }))

afterEach(() => setLocale('zh-CN'))

async function render(route: string): Promise<string> {
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [
      { path: '/projects', component: { render: () => null } },
      { path: '/projects/:key/doc', component: { render: () => null } },
    ],
  })
  const app = createSSRApp({ render: () => h(DocReader) })
  app.use(router)
  await router.push(route)
  await router.isReady()
  return renderToString(app)
}

describe('DocReader annotations', () => {
  it('renders the annotation panel of the document', async () => {
    setLocale('zh-CN')
    // 文档没读到（这里没有 server）时页面显示错误，不渲染批注列：面板文案走 i18n 字典
    const html = await render('/projects/demo/doc?path=docs/a.md')
    expect(html).toContain('data-test="doc-reader"')
    expect(html).not.toContain('data-test="ann-list"')
  })

  it('does not show the compare toggle without a work item', async () => {
    const html = await render('/projects/demo/doc?path=docs/a.md')
    expect(html).not.toContain('data-test="doc-diff-toggle"')
  })

  it('lists, creates, resolves and deletes annotations through the annotation api', () => {
    expect(source).toContain("from '../api/annotations'")
    expect(source).toContain('listAnnotations(projectKey.value, {')
    // 列的是本文档（解析后的项目根相对路径），带工作项时只要该工作项的
    expect(source).toContain('path: doc.value.path')
    expect(source).toContain('workItem: workItemId.value')
    expect(source).toContain('createAnnotation(projectKey.value, {')
    expect(source).toContain('setAnnotationState(projectKey.value, a.id, next)')
    expect(source).toContain('deleteAnnotation(projectKey.value, a.id)')
  })

  it('sends the selected text with its context and the current path / base', () => {
    expect(source).toContain('contextAround(blockText.value.text, offsets.start, offsets.end)')
    expect(source).toContain('quote: sel.quote')
    expect(source).toContain('prefix: sel.prefix')
    expect(source).toContain('suffix: sel.suffix')
    expect(source).toContain("...(base.value ? { base: base.value } : {})")
    // 从工作项流程条打开时批注挂到该工作项的评审轮次
    expect(source).toContain("...(workItemId.value ? { work_item_id: workItemId.value } : {})")
  })

  it('offers the three kinds and requires the matching text', () => {
    expect(source).toContain("const ANNOTATION_KINDS: AnnotationKind[] = ['comment', 'change', 'question']")
    expect(source).toContain("formKind.value === 'change' ? !!formReplacement.value.trim() : !!formBody.value.trim()")
  })

  it('compares the document with the round before the newest one', () => {
    expect(source).toContain('listReviewRounds(workItemId.value)')
    expect(source).toContain('docDiffBetweenRounds(workItemId.value, path, diffBaseRound.value, diffRound.value)')
    // 第一轮没有基线、两轮里没记这份文档时都不显示开关
    expect(source).toContain('if (rounds.value.length < 2) return 0')
    expect(source).toContain('return !!base?.docs?.[path] && !!head?.docs?.[path]')
    // diff 复用现有组件
    expect(source).toContain("import UnifiedDiff from '../components/UnifiedDiff.vue'")
  })

  it('highlights the annotated text and marks a lost quote', () => {
    expect(source).toContain('locateQuote(blockText.value.text, a)')
    expect(source).toContain('highlightOffsets(root, at.start, at.end)')
    expect(source).toContain("t('docReader.ann.lost')")
  })
})
