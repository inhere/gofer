// 计划列表的观察期：行上的「观察中」徽标（到期用醒目色）、状态筛选里的第四个 chip，
// 以及前端过滤（请求仍只发真正的状态）。
import { describe, expect, it } from 'vitest'
import { createSSRApp, h } from 'vue'
import { renderToString } from 'vue/server-renderer'
import type { Plan } from '../api/types'
import { fmtWatchDate } from '../utils/planWatch'
import PlanOverviewRow from './PlanOverviewRow.vue'

const raw = (glob: Record<string, unknown>) => Object.values(glob)[0] as string
const plansSrc = raw(import.meta.glob('../views/Plans.vue', { eager: true, query: '?raw', import: 'default' }))

const NOW = Math.floor(Date.now() / 1000)
const DAY = 86400

function plan(over: Partial<Plan> = {}): Plan {
  return { plan_id: 'p-1', status: 'open', created_at: NOW - DAY, updated_at: NOW, ...over }
}

async function render(p: Plan): Promise<string> {
  return renderToString(createSSRApp({ render: () => h(PlanOverviewRow, { plan: p }) }))
}

describe('plan row watch badge', () => {
  it('badges a watching plan and replaces the plain 「已暂停」 chip', async () => {
    const html = await render(plan({ paused: true, paused_until: NOW + 3 * DAY, paused_reason: '看线上表现' }))
    expect(html).toContain('data-test="plan-watch-chip"')
    expect(html).toContain('观察中')
    // 观察中本身就是挂起，不再重复一个「已暂停」
    expect(html).not.toContain('已暂停')
    expect(html).toContain(`title="观察中 · 到 ${fmtWatchDate(NOW + 3 * DAY)} · 看线上表现"`)
  })

  it('uses the alarm tone once the watch period ended', async () => {
    const html = await render(plan({ paused: true, paused_until: NOW - DAY }))
    expect(html).toContain('prow-chip--watch-due')
    expect(html).not.toContain('prow-chip--watch"')
    expect(html).toContain('观察期已到，待决定')
  })

  it('keeps 「已暂停」 for a plain pause and no badge at all when not paused', async () => {
    const plain = await render(plan({ paused: true }))
    expect(plain).toContain('已暂停')
    expect(plain).not.toContain('data-test="plan-watch-chip"')
    expect(await render(plan())).not.toContain('data-test="plan-watch-chip"')
  })
})

describe('plans list filter', () => {
  it('adds the 「观察中」 chip after the status chips', () => {
    expect(plansSrc).toMatch(/chipItems\(\[\.\.\.statusOptions, \{ value: WATCHING, label: t\('plans\.list\.watching'\) \}\]\)/)
    expect(plansSrc).toMatch(/const WATCHING = 'watching'/)
  })

  it('keeps the URL value but sends the server only real statuses', () => {
    // URL 里仍然写 status=open,watching
    expect(plansSrc).toMatch(/return raw\.split\(',\'\)\.filter\(\(s\) => s === WATCHING \|\| PLAN_STATUS_VALUES\.includes\(s as PlanStatus\)\)/)
    // 请求只发真正的状态；只选「观察中」时不限状态
    expect(plansSrc).toMatch(/statuses: serverStatuses\.value/)
    expect(plansSrc).toMatch(/statusFilter\.value\.filter\(\(s\): s is PlanStatus => s !== WATCHING\)/)
    // 结果再按 paused + reason / until 过滤
    expect(plansSrc).toMatch(/plans\.value = watchingOnly\.value \? onlyWatching\(rows\) : rows/)
    // 默认「进行中 + 受阻」不受影响：观察中的计划照常出现（带徽标）
    expect(plansSrc).toMatch(/const DEFAULT_PLAN_STATUSES: PlanStatus\[\] = \['open', 'blocked'\]/)
  })
})
