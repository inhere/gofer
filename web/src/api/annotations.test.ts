import { afterEach, describe, expect, it, vi } from 'vitest'

const calls: Array<{ url: string; init?: RequestInit }> = []
vi.mock('./client', () => ({
  request: vi.fn(async (url: string, init?: RequestInit) => {
    calls.push({ url, init })
    return {}
  }),
}))

import {
  createAnnotation,
  deleteAnnotation,
  docDiffBetweenRounds,
  listAnnotations,
  listReviewRounds,
  setAnnotationState,
} from './annotations'

afterEach(() => {
  calls.length = 0
})

describe('annotations api', () => {
  it('lists the annotations of one document with its base', async () => {
    await listAnnotations('p 1', { path: 'docs/a.md', base: 'repo', state: 'open', workItem: 'w-1', round: 2 })
    expect(calls[0].url).toBe('/v1/projects/p%201/annotations?path=docs%2Fa.md&base=repo&state=open&work_item=w-1&round=2')
    expect(calls[0].init?.method).toBeUndefined()
  })

  it('lists the whole project when no document is given', async () => {
    await listAnnotations('p')
    expect(calls[0].url).toBe('/v1/projects/p/annotations')
  })

  it('creates an annotation with the quote, the context and the work item', async () => {
    await createAnnotation('p', {
      path: 'docs/a.md', base: 'repo', quote: 'the store', prefix: 'a ', suffix: ' b',
      kind: 'change', replacement: 'the cache', work_item_id: 'w-1',
    })
    expect(calls[0].url).toBe('/v1/projects/p/annotations')
    expect(calls[0].init?.method).toBe('POST')
    expect(JSON.parse(String(calls[0].init?.body))).toEqual({
      path: 'docs/a.md', base: 'repo', quote: 'the store', prefix: 'a ', suffix: ' b',
      kind: 'change', replacement: 'the cache', work_item_id: 'w-1',
    })
  })

  it('resolves and deletes by id', async () => {
    await setAnnotationState('p', 'a/1', 'resolved')
    await deleteAnnotation('p', 'a/1')
    expect(calls.map((c) => `${c.init?.method} ${c.url}`)).toEqual([
      'POST /v1/projects/p/annotations/a%2F1/state',
      'DELETE /v1/projects/p/annotations/a%2F1',
    ])
    expect(JSON.parse(String(calls[0].init?.body))).toEqual({ state: 'resolved' })
  })

  it('reads the review rounds of a work item', async () => {
    await listReviewRounds('w 1')
    expect(calls[0].url).toBe('/v1/work-items/w%201/review-rounds')
  })

  it('asks for the diff between two rounds, leaving to out when it is the current text', async () => {
    await docDiffBetweenRounds('w-1', 'docs/a.md', 1, 2)
    await docDiffBetweenRounds('w-1', 'docs/a.md', 2)
    expect(calls.map((c) => c.url)).toEqual([
      '/v1/work-items/w-1/doc-diff?path=docs%2Fa.md&from=1&to=2',
      '/v1/work-items/w-1/doc-diff?path=docs%2Fa.md&from=2',
    ])
  })
})
