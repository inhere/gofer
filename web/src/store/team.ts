// 团队页 /team?id= 的数据层（计划 2026-11-26-team-plan.md §2.6）：团队详情（花名册）与时间线的
// 第一页 / 更早一页，以及「发给团队」那一封信。
//
// 时间线是分页的（GET /v1/teams/{id}/timeline 的 next_before 游标）：换团队时整份重来，
// 「更早」把上一页的 next_before 填进 before 追加到列表尾部（服务端最新在前，所以更早的在后面）。
// 团队页只是一个视图，状态放模块级 ref，页面与单测读同一份（与 store/inbox.ts 同法）。
import { ref } from 'vue'
import { ApiError, sendMail } from '../api/client'
import { getTeam, getTeamTimeline, listTeams } from '../api/teams'
import type { TeamTimelineItem, TeamView } from '../api/types'
import { teamAddress } from '../utils/team'

// PAGE_SIZE 是一页取多少条时间线（服务端上限 200）。
export const TEAM_PAGE_SIZE = 50

export const teamView = ref<TeamView | null>(null)
export const teamItems = ref<TeamTimelineItem[]>([])
// teamNext 是下一页的游标（空 = 已经到底）。
export const teamNext = ref('')
export const teamLoading = ref(false)
export const teamMoreLoading = ref(false)
export const teamSending = ref(false)
// teamError 是读不出来的原因（网络 / 5xx）；teamForbidden / teamMissing 是两种要单独说话的失败。
export const teamError = ref('')
export const teamForbidden = ref(false)
export const teamMissing = ref(false)

// resetTeam: 换团队（或离开页面）时把整份状态清掉，别让上一个团队的花名册 / 记录留在屏幕上。
export function resetTeam(): void {
  teamView.value = null
  teamItems.value = []
  teamNext.value = ''
  teamError.value = ''
  teamForbidden.value = false
  teamMissing.value = false
  teamLoading.value = false
  teamMoreLoading.value = false
  teamSending.value = false
}

// teamFailure 把一次请求的失败归类：403 是别人的团队（要权限），404 是团队不存在或已归档，
// 其余按普通错误显示。
function teamFailure(e: unknown): void {
  if (e instanceof ApiError && e.status === 403) {
    teamForbidden.value = true
    return
  }
  if (e instanceof ApiError && e.status === 404) {
    teamMissing.value = true
    return
  }
  teamError.value = e instanceof Error ? e.message : String(e)
}

// loadTeam 读一个团队的第一页：详情（含花名册）与最新的时间线。id 为空时清空状态。
export async function loadTeam(id: string): Promise<void> {
  const teamID = (id ?? '').trim()
  resetTeam()
  if (!teamID) return
  teamLoading.value = true
  try {
    const [view, page] = await Promise.all([
      getTeam(teamID),
      getTeamTimeline(teamID, { limit: TEAM_PAGE_SIZE }),
    ])
    teamView.value = view
    teamItems.value = page.items ?? []
    teamNext.value = page.next_before ?? ''
  } catch (e) {
    teamFailure(e)
  } finally {
    teamLoading.value = false
  }
}

// loadMoreTimeline 追加更早的一页；没有更多（next_before 为空）时什么都不做。
export async function loadMoreTimeline(id: string): Promise<void> {
  const teamID = (id ?? '').trim()
  if (!teamID || !teamNext.value || teamMoreLoading.value) return
  teamMoreLoading.value = true
  try {
    const page = await getTeamTimeline(teamID, { limit: TEAM_PAGE_SIZE, before: teamNext.value })
    // 翻页期间换了团队：这份结果不是这个团队的，丢掉
    if ((teamView.value?.id ?? '') !== teamID) return
    teamItems.value = [...teamItems.value, ...(page.items ?? [])]
    teamNext.value = page.next_before ?? ''
  } catch (e) {
    teamError.value = e instanceof Error ? e.message : String(e)
  } finally {
    teamMoreLoading.value = false
  }
}

// refreshTimeline 重拉最新的一页（发完信之后）：列表回到第一页，游标重置。
export async function refreshTimeline(): Promise<void> {
  const id = teamView.value?.id ?? ''
  if (!id) return
  try {
    const page = await getTeamTimeline(id, { limit: TEAM_PAGE_SIZE })
    if ((teamView.value?.id ?? '') !== id) return
    teamItems.value = page.items ?? []
    teamNext.value = page.next_before ?? ''
  } catch (e) {
    teamError.value = e instanceof Error ? e.message : String(e)
  }
}

// sayToTeam 就是 team say：往 `team:<名字>@<项目>` 发一封普通信件，由服务端按路由规则决定
// 谁收（没点名只送 leader，@成员名 只送被点名的成员）。发完重拉时间线。
// 返回空串 = 发出去了；否则是失败原因（页面显示在输入框下面，不把整页变成错误状态）。
export async function sayToTeam(team: Pick<TeamView, 'id' | 'name' | 'project_key'>, text: string): Promise<string> {
  const body = (text ?? '').trim()
  const to = teamAddress(team)
  if (!body || !to) return ''
  teamSending.value = true
  try {
    await sendMail({ to, body })
    await refreshTimeline()
    return ''
  } catch (e) {
    return e instanceof Error ? e.message : String(e)
  } finally {
    teamSending.value = false
  }
}

// ---- 团队列表（/team 不带 id） ----
//
// GET /v1/teams 只给团队行，不带花名册（见 internal/httpapi/team_handler.go 的 teamViewOf），
// 所以拿到列表后逐个补一次单团队详情，只为把 leader 座位名与成员数填上；某一行读不到就留着
// 回落显示（座位 id 短写 / 成员数未知），不影响整张列表。不新增接口。
export const teamList = ref<TeamView[]>([])
export const teamListLoading = ref(false)
export const teamListError = ref('')

// teamListSeq 是列表请求的序号：换了项目或离开页面后，旧请求的回包一律丢掉。
let teamListSeq = 0

// resetTeamList: 离开页面时清空，下次进来重新读（与 resetTeam 同法）。
export function resetTeamList(): void {
  teamListSeq++
  teamList.value = []
  teamListError.value = ''
  teamListLoading.value = false
}

// loadTeamList 读团队列表；project 为空 = 所有项目（服务端按项目上限过滤）。
export async function loadTeamList(project = ''): Promise<void> {
  const seq = ++teamListSeq
  teamListLoading.value = true
  teamListError.value = ''
  try {
    const rows = await listTeams({ project: (project ?? '').trim() })
    if (seq !== teamListSeq) return
    teamList.value = rows
    void fillTeamRosters(seq, rows)
  } catch (e) {
    if (seq !== teamListSeq) return
    teamList.value = []
    teamListError.value = e instanceof Error ? e.message : String(e)
  } finally {
    if (seq === teamListSeq) teamListLoading.value = false
  }
}

// fillTeamRosters 把每行的花名册补上（并行，失败的行保留列表接口给的那份）。
async function fillTeamRosters(seq: number, rows: readonly TeamView[]): Promise<void> {
  if (rows.length === 0) return
  const details = await Promise.all(rows.map((row) => getTeam(row.id).catch(() => null)))
  if (seq !== teamListSeq) return
  const byID = new Map<string, TeamView>()
  for (const detail of details) {
    if (detail?.id) byID.set(detail.id, detail)
  }
  teamList.value = rows.map((row) => {
    const detail = byID.get(row.id)
    return detail?.roster ? { ...row, roster: detail.roster } : row
  })
}
