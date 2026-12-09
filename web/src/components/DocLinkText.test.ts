import { describe, expect, it } from 'vitest'
import { createSSRApp, h } from 'vue'
import { renderToString } from 'vue/server-renderer'
import { createMemoryHistory, createRouter } from 'vue-router'
import DocLinkText from './DocLinkText.vue'

async function render(text: string, context?: { projectKey: string }, stopPropagation = false): Promise<string> {
  const app = createSSRApp({ render: () => h(DocLinkText, { text, docContext: context, stopPropagation }) })
  const router = createRouter({ history: createMemoryHistory(), routes: [] })
  app.use(router)
  return renderToString(app)
}

describe('DocLinkText', () => {
  it('keeps text plain when no project context is available', async () => {
    const html = await render('<b>docs/a.md</b>')
    expect(html).toContain('&lt;b&gt;docs/a.md&lt;/b&gt;')
    expect(html).not.toContain('href=')
  })

  it('escapes markup-looking text while still linking its document path', async () => {
    const html = await render('<b>docs/a.md</b>', { projectKey: 'demo' })
    expect(html).toContain('&lt;b&gt;')
    expect(html).not.toContain('<b>')
    expect(html).toContain('href="/projects/demo/doc?path=docs/a.md"')
  })

  it('renders links with the button-safe propagation option', async () => {
    const html = await render('docs/a.md', { projectKey: 'demo' }, true)
    expect(html).toContain('href="/projects/demo/doc?path=docs/a.md"')
  })

  it('links recognised paths through the reader route', async () => {
    const html = await render('see docs/a.md:3。', { projectKey: 'demo' })
    expect(html).toContain('href="/projects/demo/doc?path=docs/a.md&amp;line=3"')
    expect(html).toContain('see ')
  })

  it('links references even without a document context', async () => {
    const html = await render('依赖 @issue:gofer-c0vi 先合')
    expect(html).toContain('href="/ref/issue/gofer-c0vi"')
    expect(html).toContain('依赖 ')
    expect(html).toContain(' 先合')
  })

  it('mixes reference links and document path links in one line', async () => {
    const html = await render('见 @job-20261209-155400-b7f4b5c8 与 docs/a.md:3', { projectKey: 'demo' })
    expect(html).toContain('href="/ref/job/job-20261209-155400-b7f4b5c8"')
    expect(html).toContain('href="/projects/demo/doc?path=docs/a.md&amp;line=3"')
    expect(html.indexOf('/ref/job/')).toBeLessThan(html.indexOf('/projects/demo/doc'))
  })
})
