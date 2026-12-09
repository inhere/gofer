<script setup lang="ts">
import { RouterLink } from 'vue-router'
import { docReaderLocation, findDocPaths, type DocContext } from '../utils/docPath'
import { findRefs, refRoute, type RefMatch } from '../utils/refs'

// 正文里的文档路径（需要 docContext 才能指到阅读页）与 @引用（不需要 docContext）都成链：
// 两者各自识别后合并切片，重叠时取先开始、较长者。
const props = defineProps<{ text: string; docContext?: DocContext; stopPropagation?: boolean }>()

type DocMatch = ReturnType<typeof findDocPaths>[number]
type Span = { start: number; end: number; doc?: DocMatch; ref?: RefMatch }

function onLinkClick(event: MouseEvent): void {
  if (props.stopPropagation) event.stopPropagation()
}

function spans(): Span[] {
  const found: Span[] = findRefs(props.text).map((ref) => ({ start: ref.start, end: ref.end, ref }))
  if (props.docContext) {
    for (const doc of findDocPaths(props.text)) found.push({ start: doc.start, end: doc.end, doc })
  }
  found.sort((a, b) => a.start - b.start || b.end - a.end)
  const out: Span[] = []
  for (const span of found) {
    if (out.length && span.start < out[out.length - 1].end) continue
    out.push(span)
  }
  return out
}

function chunks(): Array<{ text: string; doc?: DocMatch; ref?: RefMatch }> {
  const out: Array<{ text: string; doc?: DocMatch; ref?: RefMatch }> = []
  let cursor = 0
  for (const span of spans()) {
    if (span.start > cursor) out.push({ text: props.text.slice(cursor, span.start) })
    out.push({ text: props.text.slice(span.start, span.end), doc: span.doc, ref: span.ref })
    cursor = span.end
  }
  if (cursor < props.text.length) out.push({ text: props.text.slice(cursor) })
  return out
}
</script>

<template>
  <span class="doc-link-text">
    <template v-for="(chunk, index) in chunks()" :key="index">
      <RouterLink v-if="chunk.ref" :to="refRoute(chunk.ref)" @click="onLinkClick">{{ chunk.text }}</RouterLink>
      <RouterLink v-else-if="chunk.doc && docContext" :to="docReaderLocation(docContext, chunk.doc)" @click="onLinkClick">{{ chunk.text }}</RouterLink>
      <span v-else>{{ chunk.text }}</span>
    </template>
  </span>
</template>
