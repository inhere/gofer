# 「流程」二期实施计划

- issue：gofer-elg4
- 设计：[docs/design/2026-12-03-flows-page-phase2-design.md](../design/2026-12-03-flows-page-phase2-design.md)（2026-12-03 评审通过）
- 批次：第 29 批

| 项 | 内容 | 依赖 | 执行方 |
|---|---|---|---|
| B1 | `internal/stage/brief.go`（按步 + 门禁缺项 + 退回原因 / 批注生成任务书，verify 步附 `workflow: {template, vars}`）、i18n `stage.brief.*`（中英）、`GET /v1/work-items/{id}/stage/brief`（jobCred 可读）、CLI `gofer stage brief [<id>]`、http-api.md / stage.md | — | suga |
| B2 | `POST /v1/work-items/{id}/stage/dispatch`：指纹校验、只允许当前步、agent 步 + review、重复派发判定（`again`）、to=job 走 `job.Service.Submit`（提交者 = 调用方）、to=session 走现有工作项会话投递；job 链接 role 扩展到 design / plan / doing；`stage dispatch:` 日志前缀与 `History` 的 `dispatch` 事件；authz 声明 + permissions.md | B1（任务书生成函数） | sonnet |
| W1 | `FlowCreateDialog.vue`（新建 issue / 选已有 issue / 已有工作项，失败不重复建 issue）、`/flows` 入口与空状态按钮、`api/stage.ts createFlow` | — | suga |
| W2 | `StageDispatchDialog.vue`（新 job / 交给会话、任务书预览可编辑、重复派发提示、stale 处理）、`FlowDetail.vue` 每步主按钮（§4，verify 运行验证、doing 派发计划）、进行中派发卡、时间线 `dispatch` 渲染；web-console.md | B1、B2 | suga |
| R | 验收合并、全量 gofer-verify | 全部 | 主会话 |

验收口径见设计稿 §8。各项在独立 worktree 实施，`--no-ff` 合入 main。
