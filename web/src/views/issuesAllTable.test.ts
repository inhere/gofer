// issue 页「全部项目」表格（gofer-unrt）：选「全部项目」时多出一列仓库，9 个单元格
// 挤进 8 条网格轨道 —— 多出来的单元格落到隐式行，表头 UPDATED 换到第二行，日期与 ID
// 被压成一个字符一行。修法是整张表横向滚动、短列不换行、标题照旧可换行。
//
// 口径与 pageWidth.test.ts 一致：按 ?raw 读源码断言样式规则（SSR 渲染量不到宽度，
// 断不出「挤成竖排」这种布局结果），外加模板里的列类名。
import { describe, expect, it } from 'vitest'

const source = import.meta.glob('./Issues.vue', { eager: true, query: '?raw', import: 'default' })[
  './Issues.vue'
] as string
const css = source.slice(source.indexOf('<style')).replace(/^<style[^>]*>/, '').replace(/\/\*[\s\S]*?\*\//g, '')
const template = source.slice(source.indexOf('<template>'), source.indexOf('<style'))

/** 拆出样式块里的每条规则（@media 条件本身跳过，里面的规则照收）。 */
function cssRules(block: string): Array<{ selector: string; body: string }> {
  const rules: Array<{ selector: string; body: string }> = []
  const stack: string[] = []
  let buf = ''
  for (const ch of block) {
    if (ch === '{') {
      stack.push(buf.trim())
      buf = ''
    } else if (ch === '}') {
      const selector = stack.pop() ?? ''
      if (selector && !selector.startsWith('@')) rules.push({ selector, body: buf })
      buf = ''
    } else {
      buf += ch
    }
  }
  return rules
}

const rules = cssRules(css)

/** 按单个选择器取规则体（同一条规则里的选择器用逗号分组）。 */
function bodyOf(ruleset: Array<{ selector: string; body: string }>, selector: string): string {
  const found = ruleset.filter((r) => r.selector.split(',').map((s) => s.trim()).includes(selector))
  expect(found.length, `没有找到 ${selector} 的样式规则`).toBeGreaterThan(0)
  return found.map((r) => r.body).join('\n')
}

/** 一条 grid-template-columns 的轨道列表（minmax(a, b) 括号内的空格不算分隔）。 */
function tracks(value: string): string[] {
  const out: string[] = []
  let depth = 0
  let cur = ''
  for (const ch of value) {
    if (ch === '(') depth++
    else if (ch === ')') depth--
    if (/\s/.test(ch) && depth === 0) {
      if (cur) out.push(cur)
      cur = ''
      continue
    }
    cur += ch
  }
  if (cur) out.push(cur)
  return out
}

function columns(selector: string): string[] {
  const m = /grid-template-columns:([^;]+);/.exec(bodyOf(rules, selector))
  expect(m, `${selector} 没有 grid-template-columns`).not.toBeNull()
  return tracks(m![1])
}

function px(selector: string): number {
  const m = /min-width:\s*(\d+)px/.exec(bodyOf(rules, selector))
  expect(m, `${selector} 没有 px 最小宽度`).not.toBeNull()
  return Number(m![1])
}

describe('「全部项目」表格的列（gofer-unrt）', () => {
  it('多出仓库列时网格轨道同步加一条，不再有单元格落到隐式行', () => {
    const single = columns('.thead')
    const all = columns('.table--all .thead')
    expect(single.length).toBe(8)
    expect(all.length).toBe(9)
    // 仓库列插在标题（第 3 条轨道）之后，其余列顺序不变。
    expect(all.slice(0, 3)).toEqual(single.slice(0, 3))
    expect(all.slice(4)).toEqual(single.slice(3))
  })

  it('列放不下时整张表横向滚动，而不是压窄每一列', () => {
    expect(bodyOf(rules, '.table')).toContain('overflow-x: auto')
    expect(px('.thead')).toBeGreaterThanOrEqual(820)
    expect(px('.table--all .thead')).toBeGreaterThan(px('.thead'))
    // 表格本体只有横向滚动：其它方向溢出（比如圆角裁切）保持原来的行为。
    expect(bodyOf(rules, '.table')).not.toMatch(/overflow:\s*hidden/)
  })

  it('ID、仓库、更新时间不换行，标题仍可换行', () => {
    for (const selector of ['.idcell', '.repo-cell', '.updated-col']) {
      expect(bodyOf(rules, selector), selector).toContain('white-space: nowrap')
    }
    expect(bodyOf(rules, '.thead')).toContain('white-space: nowrap')
    expect(bodyOf(rules, '.titlecell')).not.toContain('white-space: nowrap')
  })

  it('仓库列在表头与每一行都带 repo-cell', () => {
    expect(template).toContain('<span v-if="isAllMode" class="repo-cell">{{ t(\'issues.col.repo\') }}</span>')
    expect(template).toContain('v-if="isAllMode" class="repo-cell dim" data-test="issue-row-repo"')
    expect(template).toContain(':class="{ \'table--all\': isAllMode }"')
  })

  it('手机卡片布局不受影响：不横向滚动、也不保留桌面最小宽度', () => {
    const mobile = cssRules(css.slice(css.indexOf('@media (max-width: 760px)')))
    expect(bodyOf(mobile, '.trow')).toContain('min-width: 0')
    expect(bodyOf(mobile, '.thead')).toContain('display: none')
  })
})
