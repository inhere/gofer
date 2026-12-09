<script setup lang="ts">
// markdown 渲染块：marked 渲染 → DOMPurify.sanitize → v-html。
// XSS 安全核心：内容是不可信的 agent 产出（产物文件 / job 汇报），绝不裸注入未
// sanitize 的 HTML。FilePreview（.md 产物预览）与验收面板「汇报」共用这一条路径。
// docContext 开启时，消毒后的 DOM 会额外改写项目内 Markdown 链接。
//
// 不设自身高度/滚动：容器（.fp-md / 验收面板）决定，块内只负责排版。
// 溢出（长行 / 代码块 / 宽表格）统一交给全局的 .msg-body（styles/msg.css、issue gofer-ndub）。
import { computed } from 'vue'
import { useRouter } from 'vue-router'
import { marked } from 'marked'
import DOMPurify from 'dompurify'
import { docReaderLocation, isDocPath, resolveDocHref, type DocContext } from '../utils/docPath'
import { findRefs, refRoute, stripForgedRefLinks } from '../utils/refs'
import { t } from '../i18n'

// 两个可选渲染开关，默认都关——其它用法（产物预览、汇报）行为不变：
//  - breaks：源码里的单个换行渲染成 <br>。标准 markdown 会把它们并成一段，而「一行一条」
//    的字段（如待办备注，--append-note 每次追加一行、服务端用换行连接）需要保住换行。
//  - externalLinks：链接在新标签页打开（备注里的缺陷系统等外部链接会把当前页顶掉）。
//    target / rel 在 sanitize 之后追加：只补两个常量属性，不放松白名单。
// docContext / docDir：见文件头；不传时输出与原来逐字相同。
const props = defineProps<{
  text: string
  breaks?: boolean
  externalLinks?: boolean
  docContext?: DocContext
  docDir?: string
}>()

const router = useRouter()
const EXTERNAL = '<a target="_blank" rel="noopener noreferrer" '

function readerHref(context: DocContext, path: string, line?: number, anchor?: string): string {
  const location = docReaderLocation(context, { path, line, anchor }) as { path: string; query?: Record<string, unknown> }
  const query = new URLSearchParams()
  for (const [key, value] of Object.entries(location.query ?? {})) {
    if (typeof value === 'string') query.set(key, value)
  }
  return `${location.path}${query.toString() ? `?${query.toString()}` : ''}`
}

function isExternal(href: string): boolean {
  return /^https?:\/\//i.test(href)
}

// 引用改写：消毒后的 DOM 上把文本节点里的 `@…` 换成 <a data-ref-link>。文本节点与地址都经
// createElement / textContent 生成，原文不进 HTML；<a>、<code>、<pre> 里的不动。
function replaceRefsInText(text: Text): void {
  const value = text.nodeValue ?? ''
  const matches = findRefs(value)
  if (!matches.length) return
  const fragment = document.createDocumentFragment()
  let cursor = 0
  for (const match of matches) {
    if (match.start > cursor) fragment.appendChild(document.createTextNode(value.slice(cursor, match.start)))
    const anchor = document.createElement('a')
    anchor.setAttribute('href', refRoute(match))
    anchor.setAttribute('data-ref-link', 'true')
    anchor.textContent = value.slice(match.start, match.end)
    fragment.appendChild(anchor)
    cursor = match.end
  }
  if (cursor < value.length) fragment.appendChild(document.createTextNode(value.slice(cursor)))
  text.replaceWith(fragment)
}

function rewriteRefs(root: DocumentFragment): void {
  const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT)
  const nodes: Text[] = []
  for (let node = walker.nextNode(); node; node = walker.nextNode()) {
    const text = node as Text
    if (!text.nodeValue?.includes('@')) continue
    const parent = text.parentElement
    if (parent?.closest('a, code, pre')) continue
    nodes.push(text)
  }
  for (const text of nodes) replaceRefsInText(text)
}

function rewrite(clean: string): string {
  const context = props.docContext
  // 不可信内容可以自己写一个带 data-ref-link 的 <a>：先摘掉这个属性，只认自己生成的。
  const sanitized = stripForgedRefLinks(clean)
  // 没有 DOM（SSR）时与原来逐字相同：引用链接只在浏览器里生成。
  if (typeof document === 'undefined') return props.externalLinks ? sanitized.replace(/<a\s/g, EXTERNAL) : sanitized
  const template = document.createElement('template')
  template.innerHTML = sanitized
  const root = template.content
  // 字符串层的摘除按「标签到第一个 >」切分，属性值里带 > 时会漏；DOM 上再按属性摘一次，
  // 浏览器里以这一步为准。
  root.querySelectorAll('[data-ref-link]').forEach((el) => el.removeAttribute('data-ref-link'))
  rewriteRefs(root)
  // 下面都是 docContext 的文档阅读增强：没传时（产物预览、汇报）与原来一样不动 DOM。
  if (context) root.querySelectorAll('img').forEach((img) => {
    const placeholder = document.createTextNode(`${t('docReader.imagePlaceholder')}: ${img.getAttribute('src') ?? ''}`)
    img.replaceWith(placeholder)
  })
  root.querySelectorAll('a').forEach((link) => {
    const href = link.getAttribute('href') ?? ''
    // 引用链接自己管跳转：不当外部链接、不当文档链接（否则 /ref/… 会被降成文字）。
    if (link.hasAttribute('data-ref-link')) return
    if (isExternal(href)) {
      if (!props.externalLinks && !context) {
        return
      }
      link.setAttribute('target', '_blank')
      link.setAttribute('rel', 'noopener noreferrer')
      return
    }
    if (!context) return
    if (href.startsWith('#')) {
      if (props.docDir !== undefined && context.path) {
        try {
          const anchor = decodeURIComponent(href.slice(1))
          link.setAttribute('href', readerHref(context, context.path, undefined, anchor))
          link.setAttribute('data-doc-link', 'true')
          return
        } catch {
          // Keep malformed anchors as plain text below.
        }
      }
      const span = document.createElement('span')
      span.setAttribute('title', href)
      span.textContent = link.textContent ?? ''
      link.replaceWith(span)
      return
    }
    const base = props.docDir ?? context.base ?? ''
    const resolved = resolveDocHref(base, href)
    if (resolved && isDocPath(resolved)) {
      const lineMark = resolved.match(/:(\d+)$/)
      const withoutLine = lineMark ? resolved.slice(0, -lineMark[0].length) : resolved
      const anchorMark = withoutLine.indexOf('#')
      const path = anchorMark >= 0 ? withoutLine.slice(0, anchorMark) : withoutLine
      const anchor = anchorMark >= 0 ? withoutLine.slice(anchorMark + 1) : undefined
      link.setAttribute('href', readerHref({ projectKey: context.projectKey, worktreeBranch: context.worktreeBranch }, path, lineMark ? Number(lineMark[1]) : undefined, anchor))
      link.setAttribute('data-doc-link', 'true')
    } else {
      const span = document.createElement('span')
      span.setAttribute('title', href)
      span.textContent = link.textContent ?? ''
      link.replaceWith(span)
    }
  })
  if (context) root.querySelectorAll('code').forEach((code) => {
    if (code.parentElement?.closest('pre')) return
    const value = code.textContent ?? ''
    if (!isDocPath(value)) return
    const anchor = document.createElement('a')
    anchor.setAttribute('href', readerHref(context, value))
    anchor.setAttribute('data-doc-link', 'true')
    anchor.textContent = value
    code.replaceWith(anchor)
  })
  const container = document.createElement('div')
  container.appendChild(template.content.cloneNode(true))
  return container.innerHTML
}

const html = computed(() => {
  const parsed = marked.parse(props.text, props.breaks ? { async: false, breaks: true } : { async: false })
  return rewrite(DOMPurify.sanitize(parsed))
})

function onClick(event: MouseEvent): void {
  if (event.defaultPrevented || event.button !== 0 || event.ctrlKey || event.metaKey || event.shiftKey || event.altKey) return
  const target = event.target instanceof Element ? event.target.closest<HTMLAnchorElement>('a[data-ref-link], a[data-doc-link]') : null
  if (!target) return
  const href = target.getAttribute('href')
  if (!href) return
  // 引用链接不依赖 docContext，但只接受解析页地址。
  if (target.hasAttribute('data-ref-link')) {
    if (!href.startsWith('/ref/')) return
    event.preventDefault()
    void router.push(href)
    return
  }
  if (!props.docContext || !href.startsWith('/projects/')) return
  event.preventDefault()
  void router.push(href)
}
</script>

<template>
  <!-- eslint-disable-next-line vue/no-v-html -->
  <div class="md msg-body" v-html="html" @click="onClick"></div>
</template>

<style scoped>
/* scoped 不穿透动态 HTML，故用 :deep() 给常见元素补排版。
   不撑宽容器的规则（min-width / overflow-wrap / pre 与 table 横滚）在 styles/msg.css 的
   .msg-body 里统一处理，这里只管排版，不再各写一份 word-break。 */
.md {
  font-size: 13px;
  line-height: 1.6;
  color: var(--ink);
}
.md :deep(h1),
.md :deep(h2),
.md :deep(h3),
.md :deep(h4) {
  color: var(--ink);
  margin: 1em 0 0.5em;
  line-height: 1.3;
}
.md :deep(h1) {
  font-size: 1.5em;
}
.md :deep(h2) {
  font-size: 1.3em;
}
.md :deep(h3) {
  font-size: 1.15em;
}
.md :deep(a) {
  color: var(--accent);
}
.md :deep(p),
.md :deep(ul),
.md :deep(ol) {
  margin: 0.5em 0;
}
.md :deep(code) {
  font-family: var(--font-mono, monospace);
  font-size: 0.92em;
  background: var(--sunken);
  padding: 1px 5px;
  border-radius: 3px;
}
.md :deep(pre) {
  background: var(--sunken);
  border: 1px solid var(--line);
  border-radius: var(--r-chip);
  padding: 10px 12px;
  overflow: auto;
}
.md :deep(pre code) {
  background: none;
  padding: 0;
}
.md :deep(blockquote) {
  margin: 0.5em 0;
  padding-left: 12px;
  border-left: 2px solid var(--line);
  color: var(--ink-3);
}
.md :deep(table) {
  border-collapse: collapse;
  margin: 0.5em 0;
}
.md :deep(th),
.md :deep(td) {
  border: 1px solid var(--line);
  padding: 4px 10px;
  text-align: left;
}
.md :deep(img) {
  max-width: 100%;
}
.md :deep(hr) {
  border: none;
  border-top: 1px solid var(--line);
  margin: 1em 0;
}
</style>
