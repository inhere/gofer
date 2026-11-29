<script setup lang="ts">
// 「常驻会话」名册的取数层：拉 GET /v1/seats，在 sessions / jobs 主题变化时重拉（座位的状态由
// 坐在里面的会话推出来，会话或 job 一变它就可能变），「等我」用全页面共用的 useWaiting。
// 渲染与行菜单在 SeatRoster.vue。
// 取数层还负责 `?seat=<id>` 的定位：名册落到手之后才能判断那一行在不在，所以判断放在这里，
// 高亮与滚动交给 SeatRoster（它知道分组与 DOM）。
// 标题旁的「新建座位」也在这里接：表单是 components/seat/SeatFormDialog.vue（与团队对话框
// 共用同一个），建完就重拉名册。
import { ref, watch } from 'vue'
import type { SeatView, TeamView } from '../../api/types'
import { listSeats, patchSeat, seatHistory, seatOpenPlan } from '../../api/seats'
import { listTeams, getTeam } from '../../api/teams'
import { listAgentSessions } from '../../api/client'
import { useLiveTopic } from '../../utils/useLiveTopic'
import { useWaiting } from '../../composables/useWaiting'
import SeatFormDialog from '../seat/SeatFormDialog.vue'
import { seatSessionIDs, seatTopics, seatWaitingKey } from './seatRoster'
import SeatRoster from './SeatRoster.vue'

const props = defineProps<{
  project?: string
  // 父组件递增这个数就重拉（会话行上绑定成功后）
  reload?: number
  // 要定位的常驻会话 id（工作台 ?seat=，卡片「打开 seat」带过来的）
  focusSeat?: string
}>()

const emit = defineEmits<{
  // 定位有结果：找到并已高亮（ok），或名册里没有这一行（已归档 / 已删除）
  (e: 'located', result: { seatID: string; ok: boolean }): void
}>()

const seats = ref<SeatView[]>([])
// 团队（计划 2026-11-26 §2.6）：名册里属于某团队的座位按团队分组显示。拉不到就当没有团队
// （名册照旧按项目分组），不占侧栏的错误位。
const teams = ref<TeamView[]>([])
// 当前这份名册是按哪个项目筛选拉到的（null = 还没拉到）：换筛选后旧列表不能用来下结论。
const listProject = ref<string | null>(null)
// 这一次要定位的座位；有值时等名册落地后再判断。
const pendingFocus = ref('')
// 交给 SeatRoster 去滚动 / 高亮的那一行（空 = 不高亮）。
const highlightSeat = ref('')
// 新建座位表单的开关（标题旁的加号）；建完就重拉名册。
const createSeatOpen = ref(false)
const waiting = useWaiting()
const waitingKeys = ref<string[]>([])
// 坐在里面的会话的主题（会话 id → 一句话）：GET /v1/seats 的视图不带它，也不能按会话逐个拉，
// 所以拉到名册后向会话列表要一次（限量）；拉不到就不显示主题那一行。
const topics = ref<Record<string, string>>({})
// 同一份名册只需要问一次：坐着的会话集合不变时不重拉；sessions 推送（主题可能改了）时强制再问一次。
let topicsKey = ''
let topicsStale = false

async function refreshTopics(force = false): Promise<void> {
  const ids = seatSessionIDs(seats.value)
  if (!ids.length) {
    topicsKey = ''
    topics.value = {}
    return
  }
  const key = ids.join(',')
  if (!force && key === topicsKey) return
  try {
    const resp = await listAgentSessions({ all: true, limit: 300 })
    // 等回来的期间名册可能已经换了（换项目筛选 / 重拉）：旧结论不要
    if (key !== seatSessionIDs(seats.value).join(',')) return
    topicsKey = key
    topics.value = seatTopics(seats.value, resp.sessions ?? [])
  } catch {
    // 主题是附加信息：拉不到就回到两行名册，不影响名册本身
  }
}

function syncWaitingKeys(): void {
  const keys = new Set(waiting.items.value.map((item) => item.key))
  waitingKeys.value = seats.value.map((seat) => seatWaitingKey(seat)).filter((key) => key && keys.has(key))
}

async function refresh(): Promise<void> {
  try {
    seats.value = await listSeats({ project: props.project || undefined })
    syncWaitingKeys()
    listProject.value = props.project || ''
  } catch {
    // 名册是附加信息：拉不到就保留上一帧，不占侧栏的错误位
  } finally {
    tryLocate()
  }
  await refreshTeams()
  await refreshTopics(topicsStale)
  topicsStale = false
}

// refreshTeams 拉团队列表与它们的花名册（分组需要知道哪些座位属于哪个团队）：
// 列表接口不带花名册，所以每个团队再读一次详情；数量很少（一个项目几个团队）。
// 团队接口只对 user 调用方开放，失败（旧 server / 权限）时清空团队分组、名册回到按项目分。
async function refreshTeams(): Promise<void> {
  try {
    const rows = await listTeams({ project: props.project || undefined })
    const details = await Promise.all(
      rows.map((team) =>
        getTeam(team.id).then(
          (full) => full,
          // 单个团队读不到（已归档 / 权限变了）就跳过，不影响其它团队的分组
          () => null,
        ),
      ),
    )
    teams.value = details.filter((team): team is TeamView => !!team)
  } catch {
    teams.value = []
  }
}

// tryLocate 定位一个座位：名册里这一行在就高亮（找不到 = 已归档 / 已删除，回一条结果，由
// 工作台给轻提示）。只在对某一次请求有结论时回话，之后的定时重拉不再重复回。
// 名册还按旧的项目筛选拉过时不下结论——定位时筛选已被放开，那一行可能就在新列表里。
function tryLocate(): void {
  const seatID = pendingFocus.value
  if (!seatID || listProject.value === null || listProject.value !== (props.project || '')) return
  pendingFocus.value = ''
  if (!seats.value.some((seat) => seat.id === seatID)) {
    highlightSeat.value = ''
    emit('located', { seatID, ok: false })
    return
  }
  highlightSeat.value = seatID
  emit('located', { seatID, ok: true })
}

watch(
  () => props.focusSeat,
  (value) => {
    pendingFocus.value = (value ?? '').trim()
    // 定位成功后父组件会立即把这个值清空（参数已用掉）：高亮留在那一行上，不跟着闪掉
    if (!pendingFocus.value) return
    tryLocate()
  },
  { immediate: true },
)

// 快照型主题（waiting）由 useWaiting 订阅；这里只跟着它换 key 集合。
useLiveTopic('waiting', { initial: false, fetch: syncWaitingKeys, onSnap: syncWaitingKeys })
useLiveTopic('sessions', {
  initial: true,
  // 主题只在会话这一侧变：sessions 推送时把主题一并重问（jobs 推送只重拉名册）
  fetch: () => {
    topicsStale = true
    return refresh()
  },
})
useLiveTopic('jobs', { fetch: refresh, initial: false })

watch(() => props.project, () => { void refresh() })
watch(() => props.reload, () => { void refresh() })
</script>

<template>
  <SeatRoster
    :seats="seats"
    :teams="teams"
    :project="project"
    :waiting-keys="waitingKeys"
    :topics="topics"
    :highlight="highlightSeat"
    can-create
    :fetch-open-plan="seatOpenPlan"
    :patch-seat="patchSeat"
    :fetch-history="seatHistory"
    @refresh="refresh"
    @create="createSeatOpen = true"
  />
  <!-- 新建座位：项目跟名册的项目筛选（没筛选就自己选），建完重拉名册 -->
  <SeatFormDialog v-model="createSeatOpen" :project="project" @created="refresh" />
</template>
