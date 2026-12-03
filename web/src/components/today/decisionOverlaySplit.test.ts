// 「待我决策」浮层的分项口径（issue gofer-jlrc ③）：浮层列的是今天队列，顶栏徽标只算收件箱
// 「要处理」未读——两个数字不同时，浮层里把两件事分别写出来。派生规则见 utils/shell.test.ts，
// 这里只看浮层真的按它渲染。
import { afterEach, describe, expect, it } from 'vitest'
import { createSSRApp, h } from 'vue'
import { createMemoryHistory, createRouter } from 'vue-router'
import { renderToString } from 'vue/server-renderer'
import DecisionOverlay from './DecisionOverlay.vue'
import { overlayOpen, todayData } from '../../store/today'
import { inboxData } from '../../store/inbox'
import { emptyInbox } from '../../utils/inbox'

const overlayBefore = overlayOpen.value
const todayBefore = todayData.value
const inboxBefore = inboxData.value

afterEach(() => {
  overlayOpen.value = overlayBefore
  todayData.value = todayBefore
  inboxData.value = inboxBefore
})

async function render(unread: number | null): Promise<string> {
  overlayOpen.value = true
  todayData.value = { waiting: [] } as never
  inboxData.value = unread === null ? null : { ...emptyInbox(), total_unread: unread }
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [{ path: '/:p(.*)*', component: { render: () => null } }],
  })
  const app = createSSRApp({ render: () => h(DecisionOverlay) })
  app.use(router)
  await router.push('/today')
  return renderToString(app)
}

describe('DecisionOverlay split line', () => {
  it('shows the today queue count and the inbox unread side by side', async () => {
    const html = await render(3)
    expect(html).toContain('data-test="overlay-split"')
    expect(html).toContain('今天队列 0 件')
    expect(html).toContain('收件箱待处理未读 3 条')
    // 收件箱那条能点过去
    expect(html).toContain('/inbox')
  })

  it('says so when the inbox is unavailable instead of inventing a number', async () => {
    const html = await render(null)
    expect(html).toContain('收件箱未启用')
    expect(html).not.toContain('收件箱待处理未读')
  })
})
