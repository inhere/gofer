import { describe, expect, it } from 'vitest'
import { entrySourceOf, shortStoreID } from './configSource'

describe('entrySourceOf', () => {
  it('reads the three known sources', () => {
    const sources = { 'agents.a': 'file', 'agents.b': 'db', 'agents.c': 'shadowed' }
    expect(entrySourceOf(sources, 'agents.a')).toBe('file')
    expect(entrySourceOf(sources, 'agents.b')).toBe('db')
    expect(entrySourceOf(sources, 'agents.c')).toBe('shadowed')
  })

  it('returns empty for a path without a source and for a missing table', () => {
    expect(entrySourceOf({}, 'agents.a')).toBe('')
    expect(entrySourceOf(undefined, 'agents.a')).toBe('')
    // 服务端将来加了新的来源值时，不把它当已知来源渲染。
    expect(entrySourceOf({ 'agents.a': 'coldcopy' }, 'agents.a')).toBe('')
  })
})

describe('shortStoreID', () => {
  it('keeps the first 8 characters of a uuid', () => {
    expect(shortStoreID('0f8c1d2e-3a4b-5c6d-7e8f-9a0b1c2d3e4f')).toBe('0f8c1d2e')
  })

  it('leaves a short or empty id alone', () => {
    expect(shortStoreID('ci')).toBe('ci')
    expect(shortStoreID('')).toBe('')
    expect(shortStoreID(undefined)).toBe('')
    expect(shortStoreID('  abcdefghij  ')).toBe('abcdefgh')
  })
})
