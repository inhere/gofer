// 文档阅读页的返回按钮（views/DocReader.vue）：站内有来源时 router.back()，否则去项目页。
// 项目里没有 DOM 测试环境（只有 SSR），所以跳转分支用纯函数验，按钮存在与接线按源码断言。
import { afterEach, describe, expect, it } from 'vitest'
import { createSSRApp, h } from 'vue'
import { createMemoryHistory, createRouter } from 'vue-router'
import { renderToString } from 'vue/server-renderer'
import DocReader from './DocReader.vue'
import { docBackAction } from '../utils/docBack'
import { setLocale } from '../store/locale'

const raw = (glob: Record<string, unknown>): string => Object.values(glob)[0] as string
const source = raw(
  import.meta.glob('./DocReader.vue', { eager: true, query: '?raw', import: 'default' }),
)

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

describe('docBackAction', () => {
  it('falls back to the flow page when the reader was opened for a flow (work=<id>)', () => {
    expect(docBackAction(null, 'w-1')).toEqual({ kind: 'project', to: '/flows/w-1' })
    expect(docBackAction('/flows/w-1', 'w-1')).toEqual({ kind: 'back' })
    expect(docBackAction(undefined, '  ')).toEqual({ kind: 'project', to: '/projects' })
  })


  it('goes back when the reader was opened from inside the app', () => {
    expect(docBackAction('/plans/p-1')).toEqual({ kind: 'back' })
    expect(docBackAction('http://localhost:8080/plans/p-1?tab=handoff')).toEqual({ kind: 'back' })
  })

  it('falls back to the projects page when there is no in-app source', () => {
    // 直接打开链接 / 刷新 / 空串都是「没有来处」
    for (const value of [null, undefined, '', '   ']) {
      expect(docBackAction(value), String(value)).toEqual({ kind: 'project', to: '/projects' })
    }
  })
})

describe('DocReader 的返回按钮', () => {
  it('renders the button in the page head in both locales', async () => {
    setLocale('zh-CN')
    const zh = await render('/projects/demo/doc?path=docs/a.md')
    expect(zh).toContain('data-test="doc-back"')
    expect(zh).toContain('>返回<')
    setLocale('en-US')
    const en = await render('/projects/demo/doc?path=docs/a.md')
    expect(en).toContain('data-test="doc-back"')
    expect(en).toContain('>Back<')
  })

  it('wires both branches through router.back / router.push', () => {
    expect(source).toContain("import { docBackAction } from '../utils/docBack'")
    expect(source).toMatch(/function goBack\(\): void \{\n\s*const action = docBackAction\(window\.history\.state\?\.back, workItemId\.value\)\n\s*if \(action\.kind === 'back'\) router\.back\(\)\n\s*else void router\.push\(action\.to\)/)
  })
})
