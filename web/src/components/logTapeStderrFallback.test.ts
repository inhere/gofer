// 打开 job 的日志时 stdout 是空的、stderr 有内容，就直接显示 stderr（所有 agent，不只 exec）：
// 打开时（挂载）、日志整段加载后（stdoutReset / stderrReset）、实时首行三处同一条规则。
import { describe, expect, it } from 'vitest'
import tape from './LogTape.vue?raw'
import detail from '../views/JobDetail.vue?raw'

describe('log tape falls back to stderr when stdout is empty', () => {
  it('the job page no longer limits the fallback to exec jobs', () => {
    expect(detail).not.toContain(':auto-stderr="job?.agent === \'exec\'"')
  })

  it('re-applies the rule when a whole log arrives, unless the user picked a tab', () => {
    const fn = tape.slice(tape.indexOf('function fallBackToStderr'), tape.indexOf('function fallBackToStderr') + 260)
    expect(fn).toContain('if (userTouchedTabs.value) return')
    expect(fn).toContain('defaultLogStream(')
    for (const w of ['watch(() => props.stdoutReset, () => {\n  fallBackToStderr()', 'watch(() => props.stderrReset, () => {\n  fallBackToStderr()']) {
      expect(tape).toContain(w)
    }
  })
})
