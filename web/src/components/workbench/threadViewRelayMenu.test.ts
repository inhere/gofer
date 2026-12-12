// 终端会话（kind=relay）是本机 agent 会话的中继，不是 gofer 派的 job：手机菜单与桌面头部都
// 不该出现「停止」与「打开 job 详情」；手机菜单里要能看到会话 ID。渲染 ThreadView 需要一整套
// context 注入，这里按本目录既有口径读源码断言（同 threadViewPin.test.ts）。
import { describe, expect, it } from 'vitest'

const thread = Object.values(import.meta.glob('./ThreadView.vue', { eager: true, query: '?raw', import: 'default' }))[0] as string
const shell = Object.values(import.meta.glob('../../ui/AppShell.vue', { eager: true, query: '?raw', import: 'default' }))[0] as string

describe('终端会话的头部操作', () => {
  it('有 isRelay 判定', () => {
    expect(thread).toContain("const isRelay = computed(() => thread.value?.kind === 'relay')")
  })

  it('桌面的 job 详情按钮与停止图标对终端会话隐藏', () => {
    expect(thread).toMatch(/<button v-if="!isRelay" class="btn sm desk-only"[^>]*@click="openDetails">/)
    expect(thread).toMatch(/<button\s+v-if="!isRelay"\s+class="icon-btn stop"/)
  })

  it('手机菜单的停止与 job 详情包在 !isRelay 里', () => {
    expect(thread).toMatch(/<template v-if="!isRelay">\s*<button type="button" data-test="menu-stop"[\s\S]*?data-test="menu-detail"[\s\S]*?<\/template>/)
  })

  it('手机菜单显示会话 ID（中继给 agent 会话 ID，其余给线程 ID）', () => {
    expect(thread).toContain('data-test="menu-session-id"')
    expect(thread).toContain("thread.value?.relay?.session_id || thread.value?.id || '—'")
    expect(thread).toContain("t('workbench.head.sessionId')")
  })
})

describe('底栏收起后的展开按钮', () => {
  it('水平居中，不再贴右', () => {
    const rule = shell.match(/\.tabs-handle \{[^}]*\}/)?.[0] ?? ''
    expect(rule).toContain('left: 50%')
    expect(rule).toContain('transform: translateX(-50%)')
    expect(rule).not.toMatch(/\bright:/)
  })
})
