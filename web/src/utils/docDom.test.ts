// utils/docDom.ts 的纯样式逻辑：正文分块 → 纯文本、选区换算、按区间加底色 / 清底色。
// 项目里没有 DOM 测试环境（也没装 jsdom），所以这里用一个只实现用到的那几个 API 的小替身
// 节点树（querySelectorAll / createTreeWalker / insertBefore …）；生产代码正因为它只用这几个
// 通用 API 才能在浏览器与替身上表现一致（不用 Range，跨元素边界时它没有替身可写）。
import { describe, expect, it } from 'vitest'
import { blockTextsOf, clearHighlights, highlightOffsets, rangeOffsets } from './docDom'


class FakeNode {
  nodeType: number
  tagName = ''
  className = ''
  data = ''
  parentNode: FakeNode | null = null
  childNodes: FakeNode[] = []
  ownerDocument: FakeDocument

  constructor(doc: FakeDocument, nodeType: number) {
    this.ownerDocument = doc
    this.nodeType = nodeType
  }

  get textContent(): string {
    if (this.nodeType === 3) return this.data
    return this.childNodes.map((n) => n.textContent).join('')
  }

  set textContent(value: string) {
    // 只有文本节点会被赋值（highlightOffsets 里裁前段）；元素赋值为整段替换。
    this.childNodes = []
    if (this.nodeType === 3) {
      this.data = value
    } else if (value) {
      this.appendChild(this.ownerDocument.createTextNode(value))
    }
  }

  get firstChild(): FakeNode | null {
    return this.childNodes[0] ?? null
  }

  // 文本节点的 parentElement 是它的元素父节点（DOM 的同类属性）。
  get parentElement(): FakeNode | null {
    return this.parentNode
  }

  get nextSibling(): FakeNode | null {
    if (!this.parentNode) return null
    const i = this.parentNode.childNodes.indexOf(this)
    return i >= 0 ? this.parentNode.childNodes[i + 1] ?? null : null
  }

  appendChild(node: FakeNode): FakeNode {
    this.insertBefore(node, null)
    return node
  }

  insertBefore(node: FakeNode, ref: FakeNode | null): FakeNode {
    if (node.parentNode) node.parentNode.removeChild(node)
    const at = ref ? this.childNodes.indexOf(ref) : this.childNodes.length
    this.childNodes.splice(at < 0 ? this.childNodes.length : at, 0, node)
    node.parentNode = this
    return node
  }

  removeChild(node: FakeNode): FakeNode {
    const i = this.childNodes.indexOf(node)
    if (i >= 0) this.childNodes.splice(i, 1)
    node.parentNode = null
    return node
  }

  contains(node: FakeNode | null): boolean {
    for (let cur = node; cur; cur = cur.parentNode) {
      if (cur === this) return true
    }
    return false
  }

  querySelectorAll(selector: string): FakeNode[] {
    const out: FakeNode[] = []
    const byClass = selector.startsWith('.')
    const className = byClass ? selector.slice(1) : ''
    const tags = byClass ? new Set<string>() : new Set(selector.split(',').map((s) => s.trim().toUpperCase()))
    const walk = (node: FakeNode): void => {
      for (const child of node.childNodes) {
        if (child.nodeType !== 1) continue
        if (byClass ? child.className.split(/\s+/).includes(className) : tags.has(child.tagName)) out.push(child)
        walk(child)
      }
    }
    walk(this)
    return out
  }

  querySelector(selector: string): FakeNode | null {
    return this.querySelectorAll(selector)[0] ?? null
  }
}

class FakeTreeWalker {
  private nodes: FakeNode[]
  private index = -1
  constructor(root: FakeNode) {
    this.nodes = []
    const walk = (node: FakeNode): void => {
      for (const child of node.childNodes) {
        if (child.nodeType === 3) this.nodes.push(child)
        else walk(child)
      }
    }
    walk(root)
  }
  nextNode(): FakeNode | null {
    this.index++
    return this.nodes[this.index] ?? null
  }
}

class FakeDocument {
  createElement(tag: string): FakeNode {
    const node = new FakeNode(this, 1)
    node.tagName = tag.toUpperCase()
    return node
  }
  createTextNode(text: string): FakeNode {
    const node = new FakeNode(this, 3)
    node.data = text
    return node
  }
  createTreeWalker(root: FakeNode): FakeTreeWalker {
    return new FakeTreeWalker(root)
  }
}

const doc = new FakeDocument()

function el(tag: string, ...children: Array<FakeNode | string>): FakeNode {
  const node = doc.createElement(tag)
  for (const child of children) node.appendChild(typeof child === 'string' ? doc.createTextNode(child) : child)
  return node
}

// root 是阅读页的正文容器（.md），里面按 marked 的样子放块。
function root(...children: FakeNode[]): HTMLElement {
  const container = el('div', ...children)
  return container as unknown as HTMLElement
}

describe('blockTextsOf', () => {
  it('joins block texts with newlines and keeps inline markup inside its block', () => {
    const box = blockTextsOf(root(
      el('h1', 'Title'),
      el('p', 'one ', el('code', 'two')),
      el('p', 'three'),
    ))
    expect(box.blocks).toHaveLength(3)
    expect(box.text).toBe('Title\none two\nthree\n')
    expect(box.starts).toEqual([0, 6, 14])
  })

  it('counts only the innermost block of a nested list item', () => {
    const box = blockTextsOf(root(el('ul', el('li', el('p', 'only once')))))
    expect(box.blocks.map((b) => b.textContent)).toEqual(['only once'])
  })

  it('is empty without a container', () => {
    expect(blockTextsOf(null)).toEqual({ text: '', starts: [], blocks: [] })
  })
})

describe('rangeOffsets', () => {
  it('maps a selection across inline elements to plain-text offsets', () => {
    const first = el('p', 'one ', el('code', 'two'))
    const box = blockTextsOf(root(first, el('p', 'three')))
    // 从第一个块的第一段文字开头，到 <code> 里第 1 个字
    const range = {
      startContainer: first.childNodes[0] as unknown as Node,
      startOffset: 0,
      endContainer: first.childNodes[1].firstChild as unknown as Node,
      endOffset: 1,
    }
    expect(rangeOffsets(box, range)).toEqual({ start: 0, end: 5 })
  })

  it('spans two blocks and refuses a collapsed or foreign selection', () => {
    const first = el('p', 'one')
    const second = el('p', 'two')
    const box = blockTextsOf(root(first, second))
    expect(rangeOffsets(box, {
      startContainer: first.firstChild as unknown as Node,
      startOffset: 0,
      endContainer: second.firstChild as unknown as Node,
      endOffset: 2,
    })).toEqual({ start: 0, end: 6 })
    // 同一个位置：不是一次选区
    expect(rangeOffsets(box, {
      startContainer: first.firstChild as unknown as Node,
      startOffset: 1,
      endContainer: first.firstChild as unknown as Node,
      endOffset: 1,
    })).toBeNull()
    // 正文外的节点
    expect(rangeOffsets(box, {
      startContainer: doc.createTextNode('x') as unknown as Node,
      startOffset: 0,
      endContainer: second.firstChild as unknown as Node,
      endOffset: 1,
    })).toBeNull()
  })
})

describe('highlightOffsets / clearHighlights', () => {
  // 替身 DOM 的 querySelectorAll 返回数组；浏览器的 NodeList 没有 map。
  const markTexts = (container: HTMLElement): string[] =>
    (container.querySelectorAll('mark') as unknown as Array<{ textContent: string }>).map((m) => m.textContent)

  it('wraps the selected text in a mark without changing the text', () => {
    const container = root(el('p', 'one ', el('code', 'two'), ' end'))
    expect(highlightOffsets(container, 4, 7)).toBe(true)
    expect(markTexts(container)).toEqual(['two'])
    expect(container.querySelectorAll('mark')[0].className).toBe('doc-hl')
    expect(container.textContent).toBe('one two end')
  })

  it('marks each block it spans and can be cleared again', () => {
    const container = root(el('p', 'alpha'), el('p', 'beta'))
    const box = blockTextsOf(container)
    // 跨两块：'pha\nbe'
    expect(highlightOffsets(container, 2, box.starts[1] + 2)).toBe(true)
    expect(markTexts(container)).toEqual(['pha', 'be'])
    clearHighlights(container)
    expect(container.querySelectorAll('mark')).toHaveLength(0)
    expect(container.textContent).toBe('alphabeta')
  })

  it('marks part of a mixed inline run at its edges', () => {
    const container = root(el('p', 'ab', el('code', 'cd'), 'ef'))
    expect(highlightOffsets(container, 1, 5)).toBe(true)
    expect(markTexts(container)).toEqual(['b', 'cd', 'e'])
    expect(container.textContent).toBe('abcdef')
  })

  it('does nothing for an empty or out-of-range span', () => {
    const container = root(el('p', 'abc'))
    expect(highlightOffsets(container, 2, 2)).toBe(false)
    expect(highlightOffsets(container, 5, 9)).toBe(false)
    expect(highlightOffsets(null, 0, 1)).toBe(false)
  })
})
