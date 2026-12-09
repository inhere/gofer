import { describe, expect, it } from 'vitest'
import { parseIssueConflict } from './issueConflict'

// GET /v1/issues/{id} 的 409：同一 id 在多个仓库里，detail 后半段列仓库。
describe('parseIssueConflict', () => {
  it('lists the repositories after the tracker_id marker', () => {
    const message = 'get issue failed: issue id exists in several repos; pass tracker_id: gofer-repo, suga-repo'
    expect(parseIssueConflict(message)).toEqual(['gofer-repo', 'suga-repo'])
  })

  it('handles the API error prefix and a single repository', () => {
    expect(parseIssueConflict('409 get issue failed: pass tracker_id: gofer-repo')).toEqual(['gofer-repo'])
  })

  it('returns nothing for other errors (the page shows them as they are)', () => {
    expect(parseIssueConflict('404 get issue failed: issue not found')).toEqual([])
    expect(parseIssueConflict('')).toEqual([])
  })
})
