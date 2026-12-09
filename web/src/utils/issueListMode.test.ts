import { describe, expect, it } from 'vitest'
import { ALL_ISSUES_LIMIT, ALL_TRACKERS, allIssuesQuery, pickTracker, resolveIssueListMode, truncationNote } from './issueListMode'

describe('resolveIssueListMode', () => {
  it('separates the "all projects" choice from a real repository', () => {
    expect(resolveIssueListMode(ALL_TRACKERS)).toEqual({ all: true, trackerId: '' })
    expect(resolveIssueListMode('gofer-repo')).toEqual({ all: false, trackerId: 'gofer-repo' })
    expect(resolveIssueListMode('')).toEqual({ all: false, trackerId: '' })
  })
})

describe('pickTracker', () => {
  it('keeps an explicit "all projects" choice instead of resetting it', () => {
    expect(pickTracker(ALL_TRACKERS, ['a', 'b'], 'b')).toBe(ALL_TRACKERS)
  })

  it('keeps a repository that still exists and falls back to the recent one', () => {
    expect(pickTracker('a', ['a', 'b'], 'b')).toBe('a')
    expect(pickTracker('gone', ['a', 'b'], 'b')).toBe('b')
    expect(pickTracker('', ['a'], 'a')).toBe('a')
  })
})

describe('allIssuesQuery', () => {
  it('sends only the keyword and the limit', () => {
    expect(allIssuesQuery('  crash  ')).toEqual({ q: 'crash', limit: ALL_ISSUES_LIMIT })
    expect(allIssuesQuery('   ')).toEqual({ limit: ALL_ISSUES_LIMIT })
  })
})

describe('truncationNote', () => {
  it('flags a truncated cross-repository list', () => {
    expect(truncationNote(1200, 200)).toEqual({ truncated: true, total: 1200, shown: 200 })
    expect(truncationNote(12, 12)).toEqual({ truncated: false, total: 12, shown: 12 })
  })
})
