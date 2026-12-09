// issue 的保存与评论（列表页的抽屉与独立详情页共用）。保存一律带 expected_rev：两个人同时
// 编辑时后写的拿到 409，而不是静默盖掉前一个人的改动。错误交给调用方显示（两页的错误区不同），
// 调用方成功后自己决定怎么刷新（列表页重拉列表、详情页重拉这一条）。
import { ref } from 'vue'
import { commentTrackerIssue, updateTrackerIssue } from '../api/client'

export interface IssueEditTarget {
  trackerId: string
  id: string
  rev: number
}

export interface IssueSaveValue {
  title: string
  status: string
  priority: number
  description: string
}

// useIssueEditing 只做写与错误上报：target 为 null（还没选中 / 仓库未知）时什么都不做。
export function useIssueEditing(onError: (message: string) => void) {
  const saving = ref(false)
  async function saveIssue(value: IssueSaveValue, target: IssueEditTarget | null): Promise<boolean> {
    if (!target || saving.value) return false
    saving.value = true
    try {
      await updateTrackerIssue(target.trackerId, target.id, { ...value, expected_rev: target.rev })
      return true
    } catch (e) {
      onError(e instanceof Error ? e.message : String(e))
      return false
    } finally {
      saving.value = false
    }
  }
  async function addComment(text: string, target: IssueEditTarget | null): Promise<boolean> {
    if (!target) return false
    try {
      await commentTrackerIssue(target.trackerId, target.id, text)
      return true
    } catch (e) {
      onError(e instanceof Error ? e.message : String(e))
      return false
    }
  }
  return { saving, saveIssue, addComment }
}
