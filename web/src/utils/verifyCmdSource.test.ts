import { beforeEach, describe, expect, it } from 'vitest'
import { setLocale } from '../store/locale'
import type { WorkStageView } from '../api/types'
import { verifyCmdLine, verifyCmdVisible } from './verifyCmdSource'

function view(over: Partial<WorkStageView> = {}): WorkStageView {
  return {
    work_item_id: 'w-1',
    template: 'feature',
    steps: ['design', 'review', 'plan', 'doing', 'verify', 'done'],
    step: 'verify',
    step_index: 4,
    step_entered_at: 1000,
    status: 'active',
    level: 'record',
    review_max: 2,
    ...over,
  }
}

beforeEach(() => {
  setLocale('zh-CN')
})

describe('verifyCmdVisible', () => {
  it('shows the line on the verify step and on every step after it', () => {
    expect(verifyCmdVisible(view())).toBe(true)
    expect(verifyCmdVisible(view({ step: 'done', step_index: 5 }))).toBe(true)
    // 走完 / 放弃的流程已经过了 verify
    expect(verifyCmdVisible(view({ step: 'done', step_index: 5, status: 'done' }))).toBe(true)
    expect(verifyCmdVisible(view({ step: 'verify', step_index: 4, status: 'blocked' }))).toBe(true)
  })

  it('hides it before the verify step', () => {
    expect(verifyCmdVisible(view({ step: 'doing', step_index: 3 }))).toBe(false)
    expect(verifyCmdVisible(view({ step: 'design', step_index: 0 }))).toBe(false)
  })

  it('hides it when the template has no verify step', () => {
    expect(verifyCmdVisible(view({ steps: ['doing', 'done'], step: 'done', step_index: 1 }))).toBe(false)
  })
})

describe('verifyCmdLine', () => {
  it('names the server configuration as the source', () => {
    expect(verifyCmdLine(view({ verify_cmd_source: 'config' }))).toEqual({ text: '检查命令：server 配置', muted: false })
  })

  it('shows the repository-declared source as it comes from the server', () => {
    const line = verifyCmdLine(view({ verify_cmd_source: 'web/.gofer/stage.yaml@b3968697' }))
    expect(line).toEqual({ text: '检查命令：web/.gofer/stage.yaml@b3968697', muted: false })
    // 项目根本身的 .gofer/stage.yaml 没有子目录前缀
    expect(verifyCmdLine(view({ verify_cmd_source: '.gofer/stage.yaml@b3968697' })).text)
      .toBe('检查命令：.gofer/stage.yaml@b3968697')
  })

  it('says no command is declared (in grey) when the field is missing or empty', () => {
    const none = { text: '未声明检查命令', muted: true }
    expect(verifyCmdLine(view())).toEqual(none)
    expect(verifyCmdLine(view({ verify_cmd_source: '' }))).toEqual(none)
    expect(verifyCmdLine(view({ verify_cmd_source: '   ' }))).toEqual(none)
  })

  it('speaks the interface language', () => {
    setLocale('en-US')
    expect(verifyCmdLine(view({ verify_cmd_source: 'config' })).text).toBe('Check command: server config')
    expect(verifyCmdLine(view({ verify_cmd_source: '.gofer/stage.yaml@b3968697' })).text)
      .toBe('Check command: .gofer/stage.yaml@b3968697')
    expect(verifyCmdLine(view())).toEqual({ text: 'No check command declared', muted: true })
  })
})
