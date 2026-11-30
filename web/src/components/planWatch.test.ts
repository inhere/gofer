// 计划页头的观察期条（components/PlanWatch.vue）：三种文案形态、到期高亮、只读 / 已结束的计划
// 不摆操作，以及表单（天数快捷 3 / 7 / 14、日期、原因）提交走 pause。
// 没有 DOM 环境，所以用 SSR 渲染断言可见文字 + 源码断言接线。
import { describe, expect, it } from 'vitest'
import { createSSRApp, h } from 'vue'
import { renderToString } from 'vue/server-renderer'
import type { Plan } from '../api/types'
import { fmtWatchDate } from '../utils/planWatch'
import PlanWatch from './PlanWatch.vue'

const raw = (glob: Record<string, unknown>) => Object.values(glob)[0] as string
const watchSrc = raw(import.meta.glob('./PlanWatch.vue', { eager: true, query: '?raw', import: 'default' }))
const detailSrc = raw(import.meta.glob('../views/PlanDetail.vue', { eager: true, query: '?raw', import: 'default' }))

const NOW = Math.floor(Date.now() / 1000)
const DAY = 86400

function plan(over: Partial<Plan> = {}): Plan {
  return { plan_id: 'p-1', status: 'open', created_at: NOW - DAY, updated_at: NOW, ...over }
}

function decode(html: string): string {
  return html.replace(/&#39;/g, "'").replace(/&quot;/g, '"').replace(/&lt;/g, '<').replace(/&gt;/g, '>').replace(/&amp;/g, '&')
}

async function render(props: { plan: Plan; writeBlock?: string }): Promise<string> {
  return decode(await renderToString(createSSRApp({ render: () => h(PlanWatch, props) })))
}

describe('PlanWatch banner', () => {
  it('shows 「观察中 · 到 <date> · <reason>」 with 修改 / 结束观察并继续', async () => {
    const html = await render({ plan: plan({ paused: true, paused_until: NOW + 3 * DAY, paused_reason: '看线上表现' }) })
    expect(html).toContain(`观察中 · 到 ${fmtWatchDate(NOW + 3 * DAY)} · 看线上表现`)
    expect(html).toContain('data-test="plan-watch-edit"')
    expect(html).toContain('结束观察并继续')
    // 已经在观察，就不再给「设置观察期」
    expect(html).not.toContain('data-test="plan-watch-set"')
  })

  it('drops the missing part when only a date or only a reason is set', async () => {
    const dateOnly = await render({ plan: plan({ paused: true, paused_until: NOW + 3 * DAY }) })
    expect(dateOnly).toContain(`观察中 · 到 ${fmtWatchDate(NOW + 3 * DAY)}<`)
    const reasonOnly = await render({ plan: plan({ paused: true, paused_reason: '等反馈' }) })
    expect(reasonOnly).toContain('观察中 · 等反馈')
  })

  it('highlights 「观察期已到，待决定」 once the deadline passed', async () => {
    const html = await render({ plan: plan({ paused: true, paused_until: NOW - 3600, paused_reason: '看线上表现' }) })
    expect(html).toContain('观察期已到，待决定')
    expect(html).not.toContain('观察中 ·')
    // 到期用醒目色：条与文字都挂上 due 的 class
    expect(html).toContain('plan-watch--due')
    expect(html).toContain('pw-line--due')
  })

  it('offers 「设置观察期」 on a plan that is not watching (plain pause included)', async () => {
    for (const p of [plan(), plan({ paused: true })]) {
      const html = await render({ plan: p })
      expect(html).toContain('data-test="plan-watch-set"')
      expect(html).toContain('设置观察期')
      // 没有观察期就没有横幅那句话
      expect(html).not.toContain('data-test="plan-watch-text"')
    }
  })

  it('keeps a read-only caller and a finished plan without any action', async () => {
    const readOnly = await render({ plan: plan({ paused: true, paused_until: NOW + DAY }), writeBlock: '只读' })
    expect(readOnly).toContain('观察中')
    expect(readOnly).not.toContain('data-test="plan-watch-edit"')
    expect(readOnly).not.toContain('data-test="plan-watch-end"')
    expect(readOnly).not.toContain('data-test="plan-watch-set"')
    // done / archived 只在横幅里留着观察信息，不再摆操作
    const done = await render({ plan: plan({ status: 'done', paused: true, paused_until: NOW + DAY }) })
    expect(done).toContain('data-test="plan-watch-text"')
    expect(done).not.toContain('data-test="plan-watch-edit"')
    expect(done).not.toContain('data-test="plan-watch-set"')
    // 既不在观察又不能再动（只读 / 已结束）时整条不渲染（SSR 只留一个空注释位）
    expect(await render({ plan: plan({ status: 'done' }) })).not.toContain('plan-watch')
  })
})

describe('PlanWatch form wiring', () => {
  it('offers the 3 / 7 / 14 quick days plus a date and a reason', () => {
    expect(watchSrc).toMatch(/const DAYS_QUICK = \[3, 7, 14\]/)
    expect(watchSrc).toContain('data-test="plan-watch-days"')
    expect(watchSrc).toMatch(/type="number"[\s\S]*?min="1"[\s\S]*?max="3650"/)
    expect(watchSrc).toMatch(/type="date"/)
    expect(watchSrc).toContain('data-test="plan-watch-reason"')
  })

  it('submits through planPause with the days / date / reason body', () => {
    // 表单 -> pauseBody -> planPause(id, body)：日期按浏览器本地当天 09:00 换算
    expect(watchSrc).toMatch(/await planPause\(props\.plan\.plan_id, body\)/)
    expect(watchSrc).toMatch(/watchUntilFromDate\(dateDraft\.value\)/)
    // 原因留空也照发，用来清掉旧原因
    expect(watchSrc).toMatch(/reason: reasonDraft\.value\.trim\(\)/)
    // 天数与日期互斥：填了一个就清掉另一个
    expect(watchSrc).toMatch(/function onDaysInput\(\): void \{[\s\S]*?dateDraft\.value = ''/)
    expect(watchSrc).toMatch(/function onDateInput\(\): void \{[\s\S]*?daysDraft\.value = ''/)
    // 修改时预填当前的日期与原因
    expect(watchSrc).toMatch(/dateDraft\.value = watchDateInput\(props\.plan\.paused_until\)/)
    expect(watchSrc).toMatch(/reasonDraft\.value = props\.plan\.paused_reason \?\? ''/)
    // 结束观察 = resume（服务端一并清掉原因与到期时间）
    expect(watchSrc).toMatch(/await planResume\(props\.plan\.plan_id\)/)
  })

  it('sits in the plan detail header and refreshes it after every write', () => {
    const card = detailSrc.indexOf('<div v-if="plan" class="head-card">')
    const watch = detailSrc.indexOf('<PlanWatch')
    const progress = detailSrc.indexOf('class="head-progress"')
    expect(watch).toBeGreaterThan(card)
    expect(progress).toBeGreaterThan(watch)
    expect(detailSrc).toMatch(/<PlanWatch :plan="plan" :write-block="planWriteBlock\(\)" @changed="onWatchChanged" \/>/)
    expect(detailSrc).toMatch(/function onWatchChanged\(toastKey: string\): void \{\s*void fetchPlan\(\)/)
  })
})
