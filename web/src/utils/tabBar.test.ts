// 手机底部标签栏的通用开关（utils/tabBar.ts）：页面登记收起，外壳只管显示与折叠。
// 纯逻辑在这里穷举；外壳模板与工作台接线做 SSR 渲染 / 源码断言（本仓库没有 DOM 测试环境）。
import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { createSSRApp, h } from 'vue'
import { createMemoryHistory, createRouter } from 'vue-router'
import { renderToString } from 'vue/server-renderer'
import { setLiveClientForTest } from '../api/live'
import AppShell from '../ui/AppShell.vue'
import { barHidden, createTabBarStore, setTabBarForTest } from './tabBar'

const workbench = Object.values(
  import.meta.glob('../views/Workbench.vue', { eager: true, query: '?raw', import: 'default' }),
)[0] as string

// 视口宽度只在 setup 里读一次（onMounted 在 SSR 不跑），给全局 window 一个最小替身即可。
async function render(width: number): Promise<string> {
  ;(globalThis as { window?: unknown }).window = {
    innerWidth: width,
    addEventListener() {},
    removeEventListener() {},
  }
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [{ path: '/:p(.*)*', component: { render: () => null } }],
  })
  const app = createSSRApp({
    render: () => h(AppShell, null, { default: () => h('div', { 'data-test': 'slot' }) }),
  })
  app.use(router)
  await router.push('/workbench')
  await router.isReady()
  return renderToString(app)
}

beforeEach(() => {
  setTabBarForTest(null)
  setLiveClientForTest({ subscribe: () => () => {}, noteSeq: () => {}, status: () => 'connected', close: () => {} })
})

afterEach(() => {
  setTabBarForTest(null)
  setLiveClientForTest(null)
  delete (globalThis as { window?: unknown }).window
})

describe('tab bar store', () => {
  it('hides the bar only while a page asks for it and the user has not opened it', () => {
    expect(barHidden(0, false)).toBe(false)
    expect(barHidden(0, true)).toBe(false)
    expect(barHidden(1, false)).toBe(true)
    // 手动展开后不再隐藏
    expect(barHidden(1, true)).toBe(false)
  })

  it('keeps one registration per page, even if it asks twice', () => {
    const store = createTabBarStore()
    store.request('workbench-chat')
    store.request('workbench-chat')
    expect(store.owners.value).toEqual(['workbench-chat'])
    expect(store.hidden.value).toBe(true)
    // 别的页面也登记时才多个
    store.request('other')
    expect(store.hidden.value).toBe(true)
    // 撤销一个还有另一个：仍然收起；全撤销才恢复
    store.release('other')
    expect(store.hidden.value).toBe(true)
    store.release('workbench-chat')
    expect(store.hidden.value).toBe(false)
  })

  it('forgets the manual open once nobody asks for the collapsed bar any more', () => {
    const store = createTabBarStore()
    store.request('workbench-chat')
    store.open()
    expect(store.hidden.value).toBe(false)
    store.release('workbench-chat')
    // 离开对话页：下次再进来恢复成默认收起
    expect(store.opened.value).toBe(false)
    store.request('workbench-chat')
    expect(store.hidden.value).toBe(true)
  })

  it('ignores a release from a page that never registered', () => {
    const store = createTabBarStore()
    store.request('workbench-chat')
    store.release('somewhere-else')
    expect(store.owners.value).toEqual(['workbench-chat'])
  })
})

describe('AppShell tab bar', () => {
  it('renders the 5 tabs when no page asks for the collapsed bar (unchanged)', async () => {
    const html = await render(390)
    expect(html).toContain('data-test="tab-more"')
    expect(html).not.toContain('data-test="tabs-handle"')
    expect(html).not.toContain('data-test="tabs-scrim"')
  })

  it('keeps only the bottom-centre handle while a page keeps the bar collapsed', async () => {
    const store = createTabBarStore()
    setTabBarForTest(store)
    store.request('workbench-chat')
    const html = await render(390)
    // 底栏整条不渲染，只剩右下角一个浮动的展开按钮（不占页面高度）
    expect(html).not.toContain('data-test="tab-more"')
    expect(html).toContain('data-test="tabs-handle"')
    expect(html).toContain('展开底部菜单')
    // 4 个标签也不再出现
    expect(html.match(/class="tab-label"/g) ?? []).toHaveLength(0)
  })

  it('brings the bar back when the user opens the menu from the handle, with a blank scrim to close it', async () => {
    const store = createTabBarStore()
    setTabBarForTest(store)
    store.request('workbench-chat')
    store.open()
    const html = await render(390)
    expect(html).toContain('data-test="tab-more"')
    expect(html).not.toContain('data-test="tabs-handle"')
    // 点空白处收起
    expect(html).toContain('data-test="tabs-scrim"')
  })

  it('leaves desktop widths alone even when a page asks for the collapsed bar', async () => {
    const store = createTabBarStore()
    setTabBarForTest(store)
    store.request('workbench-chat')
    const html = await render(1440)
    // 桌面本来就没有底栏，也不该冒出展开按钮
    expect(html).not.toContain('data-test="tab-more"')
    expect(html).not.toContain('data-test="tabs-handle"')
  })
})

describe('workbench wiring', () => {
  it('collapses the phone tab bar only on the conversation page, and is a generic switch', () => {
    expect(workbench).toContain("useCollapsedTabBar('workbench-chat', () => mobileLayout.value && mobilePane.value === 'main')")
    // 通用开关：外壳里没有工作台路由判断
    expect(workbench).not.toContain("route.path === '/workbench'")
  })
})
