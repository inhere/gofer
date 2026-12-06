// 手机底部标签栏的通用开关（设计稿 §6.3：≤760px 底部 5 标签）。
//
// 页面只「登记」自己要收起底栏（例如工作台打开某个会话的对话页），外壳只管显示与折叠，
// 不在 AppShell 里写死任何路由判断。收起后右下角留一个浮动的展开按钮（ui/AppShell.vue 的 tabs-handle）：
// 点它临时展开菜单，选中某项（换路由）或点空白处再收起。
//
// 纯判定 + 一个共享 store：页面侧用 useCollapsedTabBar，外壳读 useTabBar。
import { computed, onUnmounted, ref, watch, type ComputedRef, type Ref } from 'vue'

// barHidden：底栏是不是收起状态。有页面登记收起、且用户没有手动展开时收起。
export function barHidden(requesters: number, opened: boolean): boolean {
  return requesters > 0 && !opened
}

export interface TabBarStore {
  // owners 是登记收起底栏的页面 key（同一页面重复登记只算一次）。
  owners: Ref<readonly string[]>
  // opened 是用户这次手动展开（点空白处、换路由或离开对话页后复位）。
  opened: Ref<boolean>
  // hidden 为真时底栏不渲染，右下角显示浮动的展开按钮。
  hidden: ComputedRef<boolean>
  request(owner: string): void
  release(owner: string): void
  open(): void
  close(): void
}

export function createTabBarStore(): TabBarStore {
  const owners = ref<string[]>([])
  const opened = ref(false)
  return {
    owners,
    opened,
    hidden: computed(() => barHidden(owners.value.length, opened.value)),
    request(owner: string): void {
      if (owners.value.includes(owner)) return
      owners.value = [...owners.value, owner]
    },
    release(owner: string): void {
      if (owners.value.length === 0) return
      const next = owners.value.filter((it) => it !== owner)
      if (next.length === owners.value.length) return
      owners.value = next
      // 没有页面再要求收起了：手动展开的状态也复位，下次进对话页仍是默认收起
      if (next.length === 0) opened.value = false
    },
    open(): void {
      opened.value = true
    },
    close(): void {
      opened.value = false
    },
  }
}

let shared: TabBarStore | null = null

// useTabBar 返回整个页面共用的那一个 store（外壳与页面都读它）。
export function useTabBar(): TabBarStore {
  if (!shared) shared = createTabBarStore()
  return shared
}

// setTabBarForTest 替换单例（测试用；null 让下次 useTabBar 重新建）。
export function setTabBarForTest(s: TabBarStore | null): void {
  shared = s
}

// useCollapsedTabBar：页面在条件成立期间登记收起底栏（条件常是「手机宽度且打开了对话页」）。
// 卸载时自动撤销登记，换页面不会留下一个空的底栏。
export function useCollapsedTabBar(owner: string, when: () => boolean): void {
  const bar = useTabBar()
  watch(when, (on) => { if (on) bar.request(owner); else bar.release(owner) }, { immediate: true })
  onUnmounted(() => bar.release(owner))
}
