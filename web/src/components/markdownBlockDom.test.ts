// @vitest-environment jsdom
// 真实 DOM 环境（jsdom）下的 MarkdownBlock 测试（gofer-zszn）：
// 选用 jsdom 而非 happy-dom（实测 happy-dom 21 与 DOMPurify 3.4 存在 DOMParser/NodeIterator 兼容缺陷，
// 会吞掉首行 <h1> 与 <img> 清理）；按文件启用 @vitest-environment，不拖慢现有 node 单测。
// 覆盖浏览器路径上的 DOMPurify 真消毒、消毒后 DOM 链接 / 引用改写、根目录锚点保留、
// 伪造 data-ref-link 清除以及 XSS 反向验证（确保永远先 sanitize 再 rewrite）。
import { afterEach, describe, expect, it } from 'vitest'
import { createApp, h, nextTick } from 'vue'
import { createMemoryHistory, createRouter, RouterView } from 'vue-router'
import DOMPurify from 'dompurify'
import { marked } from 'marked'
import MarkdownBlock from './MarkdownBlock.vue'

interface Mounted {
  host: HTMLElement
  router: ReturnType<typeof createRouter>
  unmount: () => void
}

const cleanups: Array<() => void> = []

afterEach(() => {
  while (cleanups.length) cleanups.pop()?.()
  document.body.innerHTML = ''
})

async function mountMarkdown(props: Record<string, unknown>, initialPath = '/'): Promise<Mounted> {
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [
      { path: '/:pathMatch(.*)*', component: { render: () => h(MarkdownBlock, props as never) } },
    ],
  })
  await router.push(initialPath)
  await router.isReady()
  const host = document.createElement('div')
  document.body.appendChild(host)
  const app = createApp({ render: () => h(RouterView) })
  app.use(router)
  app.mount(host)
  await nextTick()
  const unmount = () => {
    app.unmount()
    host.remove()
  }
  cleanups.push(unmount)
  return { host, router, unmount }
}

describe('MarkdownBlock real DOM rewriting & XSS (jsdom)', () => {
  it('rewrites relative doc links, root-dir anchors, inline code doc paths, images, and external links', async () => {
    const md = [
      '看 [设计稿](docs/design.md:12) 与 [同目录](guide.md#sec-1) 与 [本页锚点](#方案)',
      '',
      '坏链接：[越界](../secret.md) 与 [代码](main.go)',
      '',
      '行内 `docs/plan.md` 与代码块：',
      '',
      '```txt',
      'docs/not-a-link.md',
      '```',
      '',
      '![示意图](arch.png) 与 [外链](https://example.test/doc)',
    ].join('\n')

    const { host, router } = await mountMarkdown({
      text: md,
      docContext: { projectKey: 'demo', path: 'README.md' },
      docDir: '',
    })

    const docLinks = Array.from(host.querySelectorAll<HTMLAnchorElement>('a[data-doc-link="true"]'))
    const hrefs = docLinks.map((a) => a.getAttribute('href'))
    expect(hrefs).toContain('/projects/demo/doc?path=docs%2Fdesign.md&line=12')
    expect(hrefs).toContain('/projects/demo/doc?path=guide.md&anchor=sec-1')
    // 根目录（docDir === ""）的页内锚点必须保留并指向当前文档（验收曾漏网的回归）
    expect(hrefs).toContain('/projects/demo/doc?path=README.md&anchor=%E6%96%B9%E6%A1%88')
    // 行内 code 的 .md 路径被改写为文档链接
    expect(hrefs).toContain('/projects/demo/doc?path=docs%2Fplan.md')

    // 代码块里的路径保持纯文本，不改写为链接
    expect(host.querySelector('pre code')?.textContent).toContain('docs/not-a-link.md')
    expect(hrefs.some((h) => h?.includes('not-a-link'))).toBe(false)

    // 越界 / 非 .md 链接降级为 span，不是 <a>
    expect(host.querySelector('a[href*="secret.md"]')).toBeNull()
    expect(host.querySelector('a[href*="main.go"]')).toBeNull()
    expect(host.querySelector('span[title="../secret.md"]')?.textContent).toBe('越界')
    expect(host.querySelector('span[title="main.go"]')?.textContent).toBe('代码')

    // 图片替换为占位文本节点
    expect(host.querySelector('img')).toBeNull()
    expect(host.textContent).toContain('arch.png')

    // 外链加 target="_blank" rel="noopener noreferrer"
    const ext = host.querySelector<HTMLAnchorElement>('a[href="https://example.test/doc"]')
    expect(ext?.getAttribute('target')).toBe('_blank')
    expect(ext?.getAttribute('rel')).toBe('noopener noreferrer')

    // 点击文档链接走 vue-router 站内跳转
    const anchorLink = docLinks.find((a) => a.getAttribute('href')?.includes('anchor=%E6%96%B9%E6%A1%88'))!
    anchorLink.click()
    await new Promise((r) => setTimeout(r, 0))
    await nextTick()
    expect(router.currentRoute.value.fullPath).toBe('/projects/demo/doc?path=README.md&anchor=%E6%96%B9%E6%A1%88')
  })

  it('rewrites @references in text nodes while leaving code/pre/existing links untouched', async () => {
    const md = [
      '追踪 @job-2612261015-b7f4b5 与 @job-20261209-155400-b7f4b5c8 和 @issue:gofer-c0vi',
      '',
      '不改写：`@issue:gofer-code` 和 [外链 @issue:gofer-link](https://example.test)',
      '',
      '```',
      '@issue:gofer-pre',
      '```',
    ].join('\n')

    const { host, router } = await mountMarkdown({ text: md })

    const refLinks = Array.from(host.querySelectorAll<HTMLAnchorElement>('a[data-ref-link="true"]'))
    expect(refLinks.map((a) => a.getAttribute('href'))).toEqual([
      '/ref/job/job-2612261015-b7f4b5',
      '/ref/job/job-20261209-155400-b7f4b5c8',
      '/ref/issue/gofer-c0vi',
    ])
    expect(host.querySelector('a[href*="gofer-code"]')).toBeNull()
    expect(host.querySelector('a[href*="gofer-link"]')).toBeNull()
    expect(host.querySelector('a[href*="gofer-pre"]')).toBeNull()

    // 点击引用链接走 router.push('/ref/...')
    refLinks[0].click()
    await new Promise((r) => setTimeout(r, 0))
    await nextTick()
    expect(router.currentRoute.value.fullPath).toBe('/ref/job/job-2612261015-b7f4b5')
  })

  it('strips forged data-ref-link attributes even when an earlier attribute contains ">"', async () => {
    const md = '<a title="a>b" data-ref-link="true" href="https://evil.test">伪造</a>'
    const { host } = await mountMarkdown({ text: md })
    const link = host.querySelector('a')
    expect(link).not.toBeNull()
    expect(link?.hasAttribute('data-ref-link')).toBe(false)
  })

  it('sanitizes XSS payloads with real DOMPurify before DOM rewriting (including reverse proof)', async () => {
    const xssPayload = [
      '<script>window.__xss = 1</script>',
      '<img src="x" onerror="window.__xss = 2">',
      '<svg onload="window.__xss = 3"></svg>',
      '<a href="javascript:alert(1)" data-ref-link="true">@issue:gofer-c0vi</a>',
      '[点我](javascript:alert(2))',
    ].join('\n\n')

    // 反向证明：不经 DOMPurify 直接把 marked 产出塞进 DOM，危险节点与事件属性会真实残留；
    // 若改写发生在消毒之前或跳过消毒，下面的断言就会捕获漏洞。
    const rawHtml = marked.parse(xssPayload, { async: false }) as string
    const unsanitized = document.createElement('div')
    unsanitized.innerHTML = rawHtml
    expect(
      unsanitized.querySelector('script') !== null ||
      unsanitized.querySelector('[onerror]') !== null ||
      unsanitized.querySelector('[onload]') !== null,
    ).toBe(true)

    // 正向验证：经 MarkdownBlock（DOMPurify.sanitize → rewrite）渲染的真实 DOM 无任何 XSS 向量
    for (const extra of [{}, { docContext: { projectKey: 'demo', path: 'README.md' }, docDir: '' }]) {
      const { host } = await mountMarkdown({ text: xssPayload, ...extra })
      expect(host.querySelector('script')).toBeNull()
      expect(host.querySelector('[onerror]')).toBeNull()
      expect(host.querySelector('[onload]')).toBeNull()
      for (const a of Array.from(host.querySelectorAll('a'))) {
        expect((a.getAttribute('href') ?? '').toLowerCase()).not.toContain('javascript:')
      }
      expect(host.innerHTML.toLowerCase()).not.toContain('javascript:')
      // 合法文本引用被真实 DOMPurify 清理危险 href 后，仍不会残留伪造的 data-ref-link
      const forged = host.querySelector('a[href*="javascript"]')
      expect(forged).toBeNull()
    }

    // 确认使用的是真实 DOMPurify（而非桩）
    expect(DOMPurify.isSupported).toBe(true)
  })
})
