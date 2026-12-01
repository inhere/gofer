// 阅读页正文（v-html 渲染出的 DOM）上的几件小事，供批注的定位与标亮使用：
// 把正文拆成「块 → 纯文本」、按区间给正文加底色。
//
// 判定规则（选区上下文怎么截、批注怎么排序、原文在渲染文本里怎么找）都在 utils/annotations.ts
// ——那里是纯文本逻辑、可单测。这里只做取样式的工作：没有 DOM 时（SSR）一律返回空、不抛；
// 只用 createTreeWalker / insertBefore 这类所有实现都有的 API（不用 Range，跨元素边界时它
// 会抛、也不好替身），所以 test 里能用一个小替身 DOM 覆盖。
import { plainTextOf } from './annotations'

// BLOCK_SELECTOR 是参与定位的块级元素，与 marked 渲染结果的实际结构对应。
const BLOCK_SELECTOR = 'p, li, h1, h2, h3, h4, h5, h6, blockquote, pre, td, th, dt, dd, figcaption'

// SHOW_TEXT 是 NodeFilter.SHOW_TEXT 的值：写成常量免得依赖全局 NodeFilter（SSR / 测试里没有）。
const SHOW_TEXT = 4

export interface BlockText {
  // 各块文本用 '\n' 连接的纯文本（与浏览器选区跨块时的换行一致）
  text: string
  // 每块在 text 里的起始下标
  starts: number[]
  blocks: HTMLElement[]
}

// leafBlocks 是正文里最内层的块级元素：li > p 这类嵌套只算最内层，避免同一段文字数两遍。
function leafBlocks(root: HTMLElement): HTMLElement[] {
  const all = Array.from(root.querySelectorAll<HTMLElement>(BLOCK_SELECTOR))
  return all.filter((el) => !el.querySelector(BLOCK_SELECTOR))
}

// blockTextsOf 把正文拆成块与纯文本。
export function blockTextsOf(root: HTMLElement | null): BlockText {
  if (!root) return { text: '', starts: [], blocks: [] }
  const blocks = leafBlocks(root)
  const { text, starts } = plainTextOf(blocks.map((el) => el.textContent ?? ''))
  return { text, starts, blocks }
}

// textNodesOf 是块内按文档顺序排列的文本节点。
function textNodesOf(block: HTMLElement): Node[] {
  const doc = block.ownerDocument
  if (!doc) return []
  const walker = doc.createTreeWalker(block, SHOW_TEXT)
  const out: Node[] = []
  for (let node = walker.nextNode(); node; node = walker.nextNode()) out.push(node)
  return out
}

// RangeLike 是一次选区端点（浏览器的 Range 就是这个形状；写成结构类型，测试里也能给替身）。
export interface RangeLike {
  startContainer: Node
  startOffset: number
  endContainer: Node
  endOffset: number
}

// blockOfNode 是某个 DOM 节点所在的块（选区端点换算用）；不在任何块里时 -1。
function blockOfNode(node: Node | null, blocks: HTMLElement[]): number {
  if (!node) return -1
  const el = node.nodeType === 1 ? (node as HTMLElement) : node.parentElement
  if (!el) return -1
  for (let i = 0; i < blocks.length; i++) {
    if (blocks[i] === el || blocks[i].contains(el)) return i
  }
  return -1
}

// offsetInBlock 是一个端点在其块文本里的下标（按块内文本节点顺序累加）。
function offsetInBlock(block: HTMLElement, node: Node, offset: number): number {
  if (node === block) {
    // 端点落在块元素本身：取前 offset 个子节点的文本长度。
    let total = 0
    for (let i = 0; i < Math.min(offset, block.childNodes.length); i++) total += block.childNodes[i].textContent?.length ?? 0
    return total
  }
  let total = 0
  for (const current of textNodesOf(block)) {
    if (current === node) return total + Math.min(offset, current.textContent?.length ?? 0)
    total += current.textContent?.length ?? 0
  }
  return total
}

// rangeOffsets 把一次选区换算成纯文本里的 [start, end)；选区不在正文里 / 是空的时 null。
export function rangeOffsets(box: BlockText, range: RangeLike): { start: number; end: number } | null {
  const startBlock = blockOfNode(range.startContainer, box.blocks)
  const endBlock = blockOfNode(range.endContainer, box.blocks)
  if (startBlock < 0 || endBlock < 0) return null
  const start = box.starts[startBlock] + offsetInBlock(box.blocks[startBlock], range.startContainer, range.startOffset)
  const end = box.starts[endBlock] + offsetInBlock(box.blocks[endBlock], range.endContainer, range.endOffset)
  return end > start ? { start, end } : null
}

// HIGHLIGHT_CLASS 标在加了底色的元素上：重新标亮前先把旧的拆掉。
const HIGHLIGHT_CLASS = 'doc-hl'

// clearHighlights 去掉正文里所有批注底色（把标记里的文字摊回父节点）。
export function clearHighlights(root: HTMLElement | null): void {
  if (!root) return
  root.querySelectorAll<HTMLElement>(`.${HIGHLIGHT_CLASS}`).forEach((mark) => {
    const parent = mark.parentNode
    if (!parent) return
    while (mark.firstChild) parent.insertBefore(mark.firstChild, mark)
    parent.removeChild(mark)
  })
}

// highlightOffsets 给纯文本 [start, end) 对应的正文加底色（跨块、跨行内元素时逐段各包一层
// mark），返回是否标上了。用在「点一条批注，正文里对应的文字亮一下」。
export function highlightOffsets(root: HTMLElement | null, start: number, end: number): boolean {
  if (!root || start < 0 || end <= start) return false
  const box = blockTextsOf(root)
  const doc = root.ownerDocument
  if (!doc) return false
  let marked = 0
  box.blocks.forEach((block, i) => {
    const blockStart = box.starts[i]
    const blockText = block.textContent ?? ''
    const from = Math.max(start, blockStart) - blockStart
    const to = Math.min(end, blockStart + blockText.length) - blockStart
    if (to <= from) return
    // 从后往前切：切过的节点被替换成 [前段][mark][后段]，前面的下标不受影响。
    let cursor = blockText.length
    const nodes = textNodesOf(block)
    for (let n = nodes.length - 1; n >= 0; n--) {
      const node = nodes[n]
      const length = node.textContent?.length ?? 0
      cursor -= length
      const nodeStart = cursor
      const nodeEnd = cursor + length
      if (nodeEnd <= from || nodeStart >= to) continue
      const cutFrom = Math.max(from, nodeStart) - nodeStart
      const cutTo = Math.min(to, nodeEnd) - nodeStart
      const value = node.textContent ?? ''
      const parent = node.parentNode
      if (!parent) continue
      const mark = doc.createElement('mark') as HTMLElement
      mark.className = HIGHLIGHT_CLASS
      const mid = doc.createTextNode(value.slice(cutFrom, cutTo))
      mark.appendChild(mid)
      if (cutTo < value.length) parent.insertBefore(doc.createTextNode(value.slice(cutTo)), node.nextSibling)
      parent.insertBefore(mark, node.nextSibling)
      if (cutFrom > 0) {
        node.textContent = value.slice(0, cutFrom)
      } else {
        parent.removeChild(node)
      }
      marked++
    }
  })
  return marked > 0
}
