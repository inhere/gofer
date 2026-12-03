// 文档阅读页（views/DocReader.vue）的返回按钮：站内点进来（计划 / 待办里的 docs/... 链接）时
// 回到来处，保留当时的列表筛选与滚动位置；直接打开链接或刷新时来处为空，回落到项目页
// （项目在 /projects 里选，路由没有按项目分的详情页）；带 work=<id> 打开的（流程的设计 / 计划文档）回落到该流程页。
// 分支抽成纯函数：window.history.state 只有浏览器里有，测试里直接喂值即可。
export type DocBackAction = { kind: 'back' } | { kind: 'project'; to: string }

export function docBackAction(historyBack: unknown, work = ''): DocBackAction {
  // vue-router 在站内跳转时把来源 URL 写进 history.state.back；空串 / null / undefined 都是没有来处。
  const hasSource = typeof historyBack === 'string' ? historyBack.trim() !== '' : Boolean(historyBack)
  if (hasSource) return { kind: 'back' }
  const w = work.trim()
  return { kind: 'project', to: w ? `/flows/${encodeURIComponent(w)}` : '/projects' }
}
