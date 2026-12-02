// 阅读页「把 N 条未解决批注发给 agent」（计划 2026-12-02 batch 25 §0 第 3 条）：
// 按钮只在带 work= 且本轮有未解决批注时出现，点了调 stage 的 review-feedback 接口并说出送到了哪里；
// 本次会话里发过之后改口成「再发一次」。页面没有 DOM 测试环境，接线按源码断言。
import { describe, expect, it } from 'vitest'

const raw = (glob: Record<string, unknown>): string => Object.values(glob)[0] as string
const source = raw(import.meta.glob('./DocReader.vue', { eager: true, query: '?raw', import: 'default' }))

describe('DocReader send feedback', () => {
  it('offers the button only on a document opened from a flow with unresolved annotations', () => {
    expect(source).toContain('const canSendFeedback = computed(() => !!workItemId.value && openCount.value > 0)')
    expect(source).toContain('v-if="canSendFeedback"')
    expect(source).toContain("t('docReader.feedback.send', { count: openCount })")
    // 没有 work=（直接打开的文档）或本轮没有未解决批注都不出现
    expect(source).not.toContain('data-test="ann-send" v-if')
  })

  it('sends through the stage endpoint and says where the annotations went', () => {
    expect(source).toContain("import { sendReviewFeedback } from '../api/stage'")
    expect(source).toContain('sendReviewFeedback(workItemId.value)')
    expect(source).toContain('t(`docReader.feedback.sent.${res.sent_to}`')
  })

  it('switches to 「再发一次」 once this visit sent them', () => {
    expect(source).toContain('feedbackSent.value = true')
    expect(source).toContain("t('docReader.feedback.again', { count: openCount })")
    // 换一篇文档（load 重置）后回到第一次的说法
    expect(source).toMatch(/feedbackSent\.value = false/)
  })
})
