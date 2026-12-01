// 流程条上「检查命令」那一行的展示逻辑：什么时候显示、显示什么、是否用灰字。
// 服务端流程视图的可选字段 verify_cmd_source（docs/reference/http-api.md「流程推进（stage）」）：
// "config" = server 配置的 stage.verify_cmd，"<仓库子目录>/.gofer/stage.yaml@<起点提交>" = 代码仓库
// 自己声明，没有命令时省略。这里只做纯函数，组件只管画，便于穷举单测。
import { t } from '../i18n'
import type { WorkStageView } from '../api/types'

export interface VerifyCmdLine {
  text: string
  // 没有声明检查命令：灰字提示，不当成正常信息
  muted: boolean
}

// verifyCmdVisible：流程处于 verify 步或已经过它（含走完 / 放弃的流程）时才显示；模板里没有
// verify 步（自定义模板）或还没到 verify 的步骤：不显示。
export function verifyCmdVisible(v: Pick<WorkStageView, 'steps' | 'step' | 'step_index'>): boolean {
  const at = v.steps.indexOf('verify')
  if (at < 0) return false
  return v.step === 'verify' || v.step_index >= at
}

// verifyCmdLine：来源是 server 配置时说「server 配置」，是代码仓库里声明的就把子目录与提交号直接
// 显示出来（省得再去翻配置文件）；没有来源时说一句「未声明检查命令」。
export function verifyCmdLine(v: Pick<WorkStageView, 'verify_cmd_source'>): VerifyCmdLine {
  const source = (v.verify_cmd_source ?? '').trim()
  if (!source) return { text: t('work.stage.verifyCmd.none'), muted: true }
  if (source === 'config') return { text: t('work.stage.verifyCmd.config'), muted: false }
  return { text: t('work.stage.verifyCmd.source', { source }), muted: false }
}
