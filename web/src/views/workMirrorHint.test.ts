// 工作项详情里的 tracker 镜像提示（issue 不在镜像里时服务端给出的建议）
// 与「等我」里新增的 work.mirror_missing 卡：kind 清单、两种语言的文案、抽屉里的渲染位置。
import { describe, expect, it } from 'vitest'
import { TODAY_CARD_KINDS } from '../api/today'
import { dicts } from '../i18n'
import { INBOX_KINDS, kindLabelKey } from '../utils/inbox'

const raw = (glob: Record<string, unknown>): string => Object.values(glob)[0] as string
const drawer = raw(import.meta.glob('../components/WorkDrawer.vue', { eager: true, query: '?raw', import: 'default' }))

describe('work item tracker mirror hint', () => {
  it('is a known today card and inbox kind in both locales', () => {
    expect(TODAY_CARD_KINDS).toContain('work.mirror_missing')
    expect(INBOX_KINDS).toContain('work.mirror_missing')
    expect(kindLabelKey('work.mirror_missing')).toBe('inbox.kind.work.mirror_missing')
    for (const key of ['inbox.kind.work.mirror_missing', 'today.kind.work.mirror_missing']) {
      expect(dicts['zh-CN'][key]).toBeTruthy()
      expect(dicts['en-US'][key]).toBeTruthy()
    }
  })

  it('shows the hint the server wrote in the work drawer', () => {
    // 提示语由服务端按请求语言生成（issue_mirror_hint），前端只负责显示，不再拼文案。
    expect(drawer).toContain('detail.issue_mirror_hint')
    expect(drawer).toContain('data-test="issue-mirror-hint"')
  })
})
