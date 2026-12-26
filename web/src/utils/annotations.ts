// 文档阅读页批注的纯逻辑（设计 2026-12-01-stage-review-and-visibility 第 1 部分；
// 计划 2026-12-01-review-annotations M3）：选区上下文截取、批注排序、在渲染文本里定位。
//
// 一条批注靠「原文 + 前后文」重新定位（服务端同样按这三段找），所以这里做的都是在渲染后的
// 纯文本里截取与查找——与人在页面上选中的文字同一口径。DOM 归组件管，本文件不碰。
import { t } from '../i18n'
import type { AnnotationKind, DocAnnotation } from '../api/types'

// CONTEXT_MAX 是选区前后各留的字符数上限（与服务端 prefix / suffix 的 64 字节口径一致；
// 这里按 UTF-16 码元计，CJK 时字节数可能更多，服务端会按自己的上限截断）。
export const CONTEXT_MAX = 64

export interface SelectionContext {
  // 选中的原文（原样，含选区内部的换行）
  quote: string
  // 选区之前 / 之后的各至多 CONTEXT_MAX 个字符
  prefix: string
  suffix: string
}

// contextAround 从整段渲染文本里截出选区前后的上下文。
// start / end 是选区在 text 里的下标（end 不含），越界按边界收；空选区返回 null。
export function contextAround(text: string, start: number, end: number): SelectionContext | null {
  if (!Number.isFinite(start) || !Number.isFinite(end)) return null
  const from = Math.max(0, Math.min(Math.floor(start), text.length))
  const to = Math.max(from, Math.min(Math.floor(end), text.length))
  const quote = text.slice(from, to)
  if (!quote.trim()) return null
  return {
    quote,
    prefix: text.slice(Math.max(0, from - CONTEXT_MAX), from),
    suffix: text.slice(to, Math.min(text.length, to + CONTEXT_MAX)),
  }
}

// 批注排序：未解决的在前，同组里按在文档里的位置（服务端定位到的行号）从前往后，定位不到的
// 排在同组末尾（「已失位」），最后按创建时间稳住顺序。列表因此与正文自下而上读的顺序一致。
export function sortAnnotations(list: readonly DocAnnotation[]): DocAnnotation[] {
  const rank = (a: DocAnnotation): number => (a.state === 'open' ? 0 : 1)
  const line = (a: DocAnnotation): number => (a.located?.found && a.located.line ? a.located.line : Number.MAX_SAFE_INTEGER)
  return [...list].sort((a, b) => (
    rank(a) - rank(b)
    || line(a) - line(b)
    || a.created_at - b.created_at
    || a.id.localeCompare(b.id)
  ))
}

// annotationKindLabel 是批注类型的中英文案（comment = 意见、change = 建议改成、question = 问题）。
export function annotationKindLabel(kind: AnnotationKind): string {
  if (kind === 'change') return t('docReader.ann.kind.change')
  if (kind === 'question') return t('docReader.ann.kind.question')
  return t('docReader.ann.kind.comment')
}

// 定位结果：在渲染文本里找到的位置（找不到时带 lost）；line 是第几个块，用于滚动与高亮。
export interface LocatedQuote {
  // 原文在纯文本里的下标；找不到时 -1
  start: number
  end: number
  // 找不到（已失位）
  lost: boolean
}

// plainTextOf 把一组块的文本拼成一段纯文本，并记下每块在其中的起始下标，供定位后回查块。
// 块之间用 '\n' 连接（与 markdown 的块级渲染一致）。
export function plainTextOf(blocks: readonly string[]): { text: string; starts: number[] } {
  const starts: number[] = []
  let text = ''
  for (const block of blocks) {
    starts.push(text.length)
    text += block
    text += '\n'
  }
  return { text, starts }
}

// locateQuote 在渲染出来的纯文本里找一条批注的原文：先按原文找，多处命中时用前后文挑最合适
// 的那处（与服务端同一套打分）；原文找不到就试规范化后的比较（空白合一、去掉行内标记的
// 残留），还找不到就是已失位。返回的是纯文本里的区间，块下标由 blockAt 换算。
export function locateQuote(text: string, a: Pick<DocAnnotation, 'quote' | 'prefix' | 'suffix'>): LocatedQuote {
  const quote = a.quote ?? ''
  if (!quote.trim()) return { start: -1, end: -1, lost: true }
  const exact = bestIndex(text, quote, a.prefix ?? '', a.suffix ?? '')
  if (exact >= 0) return { start: exact, end: exact + quote.length, lost: false }
  // 宽松：两边同样规范化（连续空白合一、取掉 markdown 行内标记残留）后再找一次。
  const hay = flatten(text)
  const target = flatten(quote)
  if (!target.text) return { start: -1, end: -1, lost: true }
  const at = bestIndex(hay.text, target.text, flatten(a.prefix ?? '').text, flatten(a.suffix ?? '').text)
  if (at < 0) return { start: -1, end: -1, lost: true }
  const start = hay.at[at]
  const lastAt = hay.at[Math.min(at + target.text.length, hay.at.length) - 1]
  return { start, end: lastAt + 1, lost: false }
}

// blockAt 把纯文本下标换算成「第几块 + 块内偏移」；starts 来自 plainTextOf。越界时返回最后一块。
export function blockAt(starts: readonly number[], index: number): { block: number; offset: number } {
  if (!starts.length) return { block: -1, offset: 0 }
  let block = 0
  for (let i = 0; i < starts.length && starts[i] <= index; i++) block = i
  return { block, offset: index - starts[block] }
}

interface FlatText {
  text: string
  // 每个字符在原文里的下标（末位补 text.length，方便取区间末尾）
  at: number[]
}

const INLINE_MARKERS = '`*_~'

// flatten 去掉 markdown 行内标记、把 [文字](地址) 缩成文字、连续空白合一，并记下每个字符
// 在原文里的下标——与服务端 internal/stage/docreview 的宽松匹配同一口径。
function flatten(s: string): FlatText {
  let text = ''
  const at: number[] = []
  for (let i = 0; i < s.length; ) {
    const c = s[i]
    if (c === ' ' || c === '\t' || c === '\n' || c === '\r') {
      const start = i
      while (i < s.length && (s[i] === ' ' || s[i] === '\t' || s[i] === '\n' || s[i] === '\r')) i++
      text += ' '
      at.push(start)
      continue
    }
    if (c === '[') {
      const closeText = s.indexOf(']', i + 1)
      if (closeText > i + 1 && s[closeText + 1] === '(') {
        const closeLink = s.indexOf(')', closeText + 1)
        if (closeLink > 0) {
          for (let k = i + 1; k < closeText; k++) {
            text += s[k]
            at.push(k)
          }
          i = closeLink + 1
          continue
        }
      }
    }
    if (INLINE_MARKERS.includes(c)) {
      i++
      continue
    }
    text += c
    at.push(i)
    i++
  }
  at.push(s.length)
  return { text, at }
}

// bestIndex 在 hay 里找 quote 的每一处，用前后文打分挑最好的一处（同分取靠前的）。
// 与服务端 docreview 的 bestOffset 同一套规则，保证两边挑到的是同一处。
export function bestIndex(hay: string, quote: string, prefix: string, suffix: string): number {
  if (!quote) return -1
  let best = -1
  let bestScore = -1
  for (let from = 0; from <= hay.length; ) {
    const i = hay.indexOf(quote, from)
    if (i < 0) break
    let score = 0
    if (prefix && hay.slice(0, i).endsWith(prefix)) score++
    if (suffix && hay.startsWith(suffix, i + quote.length)) score++
    if (score > bestScore) {
      best = i
      bestScore = score
    }
    from = i + 1
  }
  return best
}

// quoteSummary 是列表里显示的原文摘要：换行与连续空白折成一个空格，过长时截断加省略号。
export function quoteSummary(quote: string, max = 80): string {
  const flat = quote.replace(/\s+/g, ' ').trim()
  return flat.length > max ? `${flat.slice(0, max - 1)}…` : flat
}
