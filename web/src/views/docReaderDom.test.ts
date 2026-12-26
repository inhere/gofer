// @vitest-environment jsdom
// 真实 DOM 环境（jsdom）下的 DocReader 测试（gofer-zszn）：
// 覆盖标题编号与目录生成、点目录只滚页内不重载路由、?anchor= 初始滚动、根目录文档锚点跳转、
// 以及真实 DOM 上的批注文本定位与高亮（blockTextsOf / highlightOffsets / clearHighlights）。
import { afterEach, describe, expect, it, vi } from 'vitest'
import { createApp, h, nextTick } from 'vue'
import { createMemoryHistory, createRouter, RouterView } from 'vue-router'
import type { ProjectDoc } from '../api/types'
import { blockTextsOf, clearHighlights, highlightOffsets } from '../utils/docDom'

const getProjectDocMock = vi.fn<(...args: unknown[]) => Promise<ProjectDoc>>()
const listAnnotationsMock = vi.fn().mockResolvedValue({ annotations: [] })
const listReviewRoundsMock = vi.fn().mockResolvedValue({ rounds: [] })

vi.mock('../api/client', () => ({
  ApiError: class ApiError extends Error {
    status: number
    constructor(status: number, msg: string) {
      super(msg)
      this.status = status
    }
  },
  getProjectDoc: (...args: unknown[]) => getProjectDocMock(...args),
}))

vi.mock('../api/annotations', () => ({
  createAnnotation: vi.fn(),
  deleteAnnotation: vi.fn(),
  docDiffBetweenRounds: vi.fn(),
  listAnnotations: (...args: unknown[]) => listAnnotationsMock(...args),
  listReviewRounds: (...args: unknown[]) => listReviewRoundsMock(...args),
  setAnnotationState: vi.fn(),
}))

vi.mock('../api/stage', () => ({
  sendReviewFeedback: vi.fn(),
}))

import DocReader from './DocReader.vue'

const cleanups: Array<() => void> = []

afterEach(() => {
  while (cleanups.length) cleanups.pop()?.()
  document.body.innerHTML = ''
  getProjectDocMock.mockReset()
  listAnnotationsMock.mockClear()
  listReviewRoundsMock.mockClear()
})

async function flush(): Promise<void> {
  await new Promise((r) => setTimeout(r, 0))
  await nextTick()
  await new Promise((r) => setTimeout(r, 0))
  await nextTick()
}

async function mountDocReader(initialUrl: string) {
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [
      { path: '/projects/:key/doc', name: 'project-doc', component: DocReader },
      { path: '/projects', name: 'projects', component: { render: () => null } },
    ],
  })
  await router.push(initialUrl)
  await router.isReady()
  const host = document.createElement('div')
  document.body.appendChild(host)
  const app = createApp({ render: () => h(RouterView) })
  app.use(router)
  app.mount(host)
  await flush()
  cleanups.push(() => {
    app.unmount()
    host.remove()
  })
  return { host, router }
}

const SAMPLE_DOC: ProjectDoc = {
  path: 'README.md',
  content: [
    '# 总览',
    '',
    '见 [跳转到方案](#实现方案)。',
    '',
    '## 实现方案',
    '',
    '这里包含**加粗关键词**与普通文字。',
    '',
    '### 细节一',
    '',
    '更多说明。',
  ].join('\n'),
  size: 120,
  truncated: false,
}

describe('DocReader TOC, anchor scroll, and DOM highlights (jsdom)', () => {
  it('numbers h1-h3 headings, builds TOC, and scrolls in-page on TOC click without reloading', async () => {
    getProjectDocMock.mockResolvedValue(SAMPLE_DOC)
    const scrollSpy = vi.fn()
    HTMLElement.prototype.scrollIntoView = scrollSpy

    const { host, router } = await mountDocReader('/projects/demo/doc?path=README.md')

    // 标题编号正确落到 DOM
    expect(host.querySelector('#doc-h-1')?.textContent).toBe('总览')
    expect(host.querySelector('#doc-h-2')?.textContent).toBe('实现方案')
    expect(host.querySelector('#doc-h-3')?.textContent).toBe('细节一')

    // 目录渲染全部 3 项，带层级 class
    const tocLinks = Array.from(host.querySelectorAll<HTMLAnchorElement>('.doc-toc a'))
    expect(tocLinks.map((a) => a.textContent)).toEqual(['总览', '实现方案', '细节一'])
    expect(tocLinks.map((a) => a.className)).toEqual(['doc-toc-l1', 'doc-toc-l2', 'doc-toc-l3'])

    // 点击目录项只调用目标标题的 scrollIntoView，不改变路由、不重新拉文档
    expect(getProjectDocMock).toHaveBeenCalledTimes(1)
    tocLinks[1].click()
    await flush()
    expect(scrollSpy).toHaveBeenCalledWith({ block: 'start' })
    expect(router.currentRoute.value.fullPath).toBe('/projects/demo/doc?path=README.md')
    expect(getProjectDocMock).toHaveBeenCalledTimes(1)
  })

  it('scrolls to matching heading on initial ?anchor= and supports root-dir in-doc anchor links', async () => {
    getProjectDocMock.mockResolvedValue(SAMPLE_DOC)
    const scrolledIds: string[] = []
    HTMLElement.prototype.scrollIntoView = function (this: HTMLElement) {
      scrolledIds.push(this.id)
    }

    // 1) 初始带 ?anchor=实现方案：挂载后自动滚到 #doc-h-2
    await mountDocReader('/projects/demo/doc?path=README.md&anchor=%E5%AE%9E%E7%8E%B0%E6%96%B9%E6%A1%88')
    expect(scrolledIds).toContain('doc-h-2')

    // 2) 根目录文档内的 [跳转到方案](#实现方案) 被改写为文档锚点链接，点击后跳到带 anchor 的 URL 并滚动
    scrolledIds.length = 0
    const { host, router } = await mountDocReader('/projects/demo/doc?path=README.md')
    const inDocAnchor = host.querySelector<HTMLAnchorElement>('a[data-doc-link="true"]')
    expect(inDocAnchor?.getAttribute('href')).toBe('/projects/demo/doc?path=README.md&anchor=%E5%AE%9E%E7%8E%B0%E6%96%B9%E6%A1%88')
    inDocAnchor!.click()
    await flush()
    expect(router.currentRoute.value.query.anchor).toBe('实现方案')
    expect(scrolledIds).toContain('doc-h-2')
  })

  it('highlights and clears cross-element ranges in rendered markdown DOM', async () => {
    getProjectDocMock.mockResolvedValue(SAMPLE_DOC)
    const { host } = await mountDocReader('/projects/demo/doc?path=README.md')
    const mdRoot = host.querySelector<HTMLElement>('.md')!
    const box = blockTextsOf(mdRoot)
    const target = '包含加粗关键词与'
    const start = box.text.indexOf(target)
    expect(start).toBeGreaterThan(-1)

    const beforeText = mdRoot.textContent
    expect(highlightOffsets(mdRoot, start, start + target.length)).toBe(true)
    const marks = Array.from(mdRoot.querySelectorAll('mark.doc-hl'))
    expect(marks.length).toBeGreaterThanOrEqual(2) // 跨普通文本与 <strong>
    expect(marks.map((m) => m.textContent).join('')).toBe(target)

    clearHighlights(mdRoot)
    expect(mdRoot.querySelectorAll('mark.doc-hl').length).toBe(0)
    expect(mdRoot.textContent).toBe(beforeText)
  })
})
