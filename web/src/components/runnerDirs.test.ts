// default 是每个节点自己的项目（本节点工作区）：worker 上报的解析路径就是它自己的工作区，
// 面板上要标明这一点，别让读者以为那是 server 上的路径（2026-12-14 default 按节点独立）。
import { describe, expect, it } from 'vitest'
import { createSSRApp, h } from 'vue'
import { renderToString } from 'vue/server-renderer'
import RunnerDirs from './RunnerDirs.vue'
import type { Runner } from '../api/types'

function workerRunner(projects: { key: string; path: string; exists: boolean }[]): Runner {
  return {
    name: 'w-linux',
    type: 'worker',
    status: 'connected',
    dirs: { workspace: { path: '/home/w/.gofer/workspace', exists: true }, projects },
  } as unknown as Runner
}

const render = (r: Runner): Promise<string> =>
  renderToString(createSSRApp({ render: () => h(RunnerDirs, { runner: r }) }))

describe('RunnerDirs node-local default', () => {
  it('marks default as this node workspace and shows the reported path', async () => {
    const html = await render(
      workerRunner([
        { key: 'default', path: '/home/w/.gofer/workspace', exists: true },
        { key: 'svc', path: '/srv/svc', exists: true },
      ]),
    )
    expect(html.match(/data-test="dirs-node-local"/g)).toHaveLength(1) // only the default row
    expect(html).toContain('/home/w/.gofer/workspace')
    expect(html).toContain('/srv/svc')
  })

  it('leaves ordinary projects unlabelled', async () => {
    const html = await render(workerRunner([{ key: 'svc', path: '/srv/svc', exists: true }]))
    expect(html).not.toContain('data-test="dirs-node-local"')
  })
})
