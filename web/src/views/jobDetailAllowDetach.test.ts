// 概览里的「允许脱离」徽标（`job run --allow-detach`）：只有开了这个开关的 job 才显示，
// false / 缺省（老服务端没有该字段）整行不渲染。文案走 i18n，中英成对。
// 与同目录其它 jobDetail*.test.ts 同法：按 ?raw 钉接线（详情页很重，不挂载）。
import { describe, expect, it } from 'vitest'
import jobDetail from './JobDetail.vue?raw'
import { dicts } from '../i18n'

// types.ts 用 ?raw 读源文本，与同目录测试读 .vue 同法（没有 .ts?raw 的模块声明）。
const types = Object.values(
  import.meta.glob('../api/types.ts', { eager: true, query: '?raw', import: 'default' }),
)[0] as string

// interfaceBlock 取 types.ts 里某个 interface 的正文（到行首的 `}` 为止）。
function interfaceBlock(name: string): string {
  const at = types.indexOf(`export interface ${name} {`)
  if (at < 0) return ''
  const end = types.indexOf('\n}', at)
  return end < 0 ? '' : types.slice(at, end)
}

describe('job detail allow_detach badge', () => {
  it('renders the badge only when the job allows detach', () => {
    // 显示条件就是字段本身：true 显示，false / 缺省不显示。
    expect(jobDetail).toMatch(/v-if="job\.allow_detach"/)
    expect(jobDetail).toContain('data-test="allow-detach-badge"')
    expect(jobDetail).toContain('class="allow-detach-badge"')
    // 徽标样式与「托管」同一个药丸规则，不另写一套颜色。
    expect(jobDetail).toMatch(/\.hosted-badge,\n\.allow-detach-badge \{/)
  })

  it('explains what the badge means in its title', () => {
    expect(jobDetail).toMatch(/:title="t\('jobs\.detail\.allowDetachHint'\)"/)
    expect(jobDetail).toMatch(/\{\{ t\('jobs\.detail\.allowDetach'\) \}\}/)
  })

  it('has both languages for the badge text and its title', () => {
    for (const key of ['jobs.detail.allowDetach', 'jobs.detail.allowDetachHint']) {
      expect(dicts['zh-CN'][key], `zh-CN 缺 ${key}`).toBeTruthy()
      expect(dicts['en-US'][key], `en-US 缺 ${key}`).toBeTruthy()
    }
  })

  it('types the field on the job view and on the submit payload', () => {
    expect(interfaceBlock('Job')).toContain('allow_detach?: boolean')
    expect(interfaceBlock('SubmitJobReq')).toContain('allow_detach?: boolean')
  })
})
