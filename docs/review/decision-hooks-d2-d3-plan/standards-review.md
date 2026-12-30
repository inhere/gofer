<!-- template_id: review; template_version: 1.2.0 -->
# 决策 Hook D2/D3、Shadow 试跑与交互防过期锁实施计划 评审（Round 1 · Standards/Governance）

## 评审目标与范围

- 目标: [2026-12-30-decision-hooks-d2-d3-plan.md](../../plans/2026-12-30-decision-hooks-d2-d3-plan.md)
- 候选身份:
  - Git root: `<WP>/inhere-tools/gofer`
  - Candidate commit: `4bf8c09da7e48e7eccbef59d1db79fc4e22c1e7e`
  - Subject path: [docs/plans/2026-12-30-decision-hooks-d2-d3-plan.md](../../plans/2026-12-30-decision-hooks-d2-d3-plan.md)
  - Document revision: `0.1`
- 评审轴: `Standards/Governance`（第 1 轮全量评审，`REPORT_ONLY`）
- 评审者: 独立只读子代理 `plan-standards-governance-reviewer`（session `5de023b8-f0c7-4064-b3ae-f4ab4cd8b758`，未参与设计或计划起草）
- 日期: 2026-12-30
- 排除项: 静态只读评审，未运行 `go test` / `pnpm test` / `pnpm build`；不修改被评实施计划。

## 输入与方法

1. 全量通读候选计划 [2026-12-30-decision-hooks-d2-d3-plan.md](../../plans/2026-12-30-decision-hooks-d2-d3-plan.md)、已批准设计 [2026-12-30-decision-hooks-d2-d3-design.md](../../design/2026-12-30-decision-hooks-d2-d3-design.md)（`0.3`）、[standards-review.md](../decision-hooks-d2-d3/standards-review.md)、[docs/capabilities.md](../../capabilities.md)、[AGENTS.md](../../../AGENTS.md) 与 `go.mod`。
2. 对照真实 Go/TS 源码与 `idevstd lint --rule GR104` 核验文件行数、分层依赖、测试守卫与治理条款（本轮实际读取清单）：
   - 后端：`internal/config/decision_hooks.go`、`internal/config/exec_write.go`、`internal/jobstore/decisions.go`、`internal/job/decision_hooks.go`、`internal/job/interaction.go`、`internal/job/remote_interaction.go`、`internal/job/approval.go`、`internal/job/service.go`、`internal/job/shutdown.go`、`internal/runner/acp/runner.go`、`internal/sessionrelay/permission.go`、`internal/sessionrelay/service.go`、`internal/httpapi/session_handler.go`、`internal/httpapi/session_permission_handler.go`、`internal/httpapi/interaction_handler.go`、`internal/httpapi/stale_card.go`、`internal/httpapi/respond.go`、`internal/httpapi/config_handler.go`、`internal/httpapi/config_exec_handler.go`、`internal/httpapi/authz_routes.go`、`internal/httpapi/card_fingerprint_cards_test.go`、`internal/httpapi/err_key_test.go`、`internal/client/client.go`、`internal/client/session_permission.go`、`internal/hookrelay/permission.go`、`internal/commands/tool.go`、`internal/commands/tool_test.go`、`internal/commands/flagreset_test.go`、`internal/commands/cli_rest_i18n_test.go`、`internal/i18n/lang/zh-CN/err.ini`、`internal/i18n/lang/en/err.ini`、`internal/i18n/coded_test.go`、`internal/i18n/i18n_test.go`
   - 前端：`web/src/i18n/pages/errors.ts`、`web/src/utils/eventMeta.ts`、`web/src/store/today.ts`、`web/src/views/Inbox.vue`

## 验收标准

- **Scope Necessity 检验**：通过。T01–T08 与已批准设计 `0.3` 决策 D-01～D-06 一一对应，零 DB schema 迁移、零新外部依赖、零新模块。
- **SR1301 安全核对清单（五项全部通过）**：
  - 鉴权（认证与授权）：**已核对（通过）** — 零新增 `/v1` 路由与权限位（G056），复用既有权限与 `config.exec.write` 严格校验。
  - 注入防护（SQL/命令参数化）：**已核对（通过）** — `InsertAnsweredDecision` 参数化单语句；`runHookCommand` argv 直调不经 shell；候选白名单与脱敏截断。
  - 秘密不进日志/输出/仓库：**已核对（通过）** — D2/D3 入 stdin 前二次脱敏截断，`GET /v1/config` 不暴露 `env` 值，G031/G046/LR001 合规。
  - 入参校验：**已核对（通过）** — `on_error` 三类禁配矩阵、`timeout_sec` 15s/30s 上限、20s 硬总预算、`allow_persistent` 不可绕过、`shadow` 先校验再分支。
  - 资源归属校验：**已核对（通过）** — `AnswerInteractionIf` 锁内原子指纹、`AnswerPermissionIf` 切 `store.AnswerDecisionIf`、`PreparePermission` 拒绝 `HandedOff`/`Ended` 与 `permissionCallerIsOwner`。
- **治理与结构核查**：`Capability Discovery`、`host_or_non_offline_action=NOT_APPLICABLE`、人工 Gate、回滚与可追溯性完备；G021–G024 零环、G051 复用 `Service.bg`、GR109/GR110/SR1402.1 到位；4 处治理/结构细节记 `CORE_CORRECTIVE`。

## 发现

### PSTD-01 [MEDIUM] GR104 / SR1413 遗漏 3 个既有 >1000 行 Go 文件，且与 `idevstd lint --staged 0 error` 门禁矛盾

- Disposition: `CORE_CORRECTIVE`（`user_visible_effect: false`）
- 证据: 计划 DoD L36、Fail-closed #3 L80、T04/T05/T07/T08；`idevstd lint --rule GR104` 实测：`internal/runner/acp/runner.go`（1569L）、`internal/sessionrelay/service.go`（1621L）、`internal/httpapi/session_handler.go`（1585L）、`internal/client/client.go`（3604L）均为既有 >1000 行文件。
- 影响: 计划仅披露了 `session_handler.go`，遗漏另外 3 个既有超限文件的 SR1413 披露与薄改动上限，会导致实施时与 Fail-closed #3 及 `idevstd lint --staged 0 error` 冲突。
- 建议: 在 DoD、Fail-closed #3 与 T04/T05/T07 同步披露全部 4 个既有 >1000 行文件的 SR1413 薄改动上限，将门禁口径明确为“无新增 error（存量 GR104 按 SR1413 披露，其余新增/修改 Go 文件均 ≤1000 行）”，并监控 `internal/job/interaction.go`（800L）≤1000 行。

### PSTD-02 [MEDIUM] T08 i18n 文件清单有误/缺失，且未纳入 `Inbox.vue` 的 `isStaleCard` 一致性提示

- Disposition: `CORE_CORRECTIVE`（`user_visible_effect: true`）
- 证据: 计划 Workspace Baseline L70、T08 L211–218；源码 `internal/httpapi/err_key_test.go:234`（`TestWebErrorDictMatchesCatalog`）、`internal/i18n/lang/en/err.ini`、`web/src/i18n/pages/settings.ts`、`web/src/i18n/pages/shared.ts`、`web/src/views/Inbox.vue:99`。
- 影响: 漏列 `en/err.ini`、误列不存在的 `web/src/i18n/pages/config.ts`，且未覆盖 `Inbox.vue` 的 `isStaleCard` 分支。
- 建议: 修正 T08 文件清单为 `zh-CN/err.ini`、`en/err.ini`、`errors.ts`、`settings.ts`、`shared.ts`、`today.ts` 与 `Inbox.vue`，并注明须满足 `TestWebErrorDictMatchesCatalog`。

### PSTD-03 [MEDIUM] T06/T07 聚焦测试 `-run` 过滤器名不匹配，且 T07 遗漏 CLI Help 黄金文件门禁

- Disposition: `CORE_CORRECTIVE`（`user_visible_effect: false`）
- 证据: 计划 T06 L187、T07 L203–204；源码 `internal/commands/flagreset_test.go:191`（`TestFlagGlobalsRegistryComplete`）、`internal/commands/cli_rest_i18n_test.go:36`（`TestZhRestCliHelpIsUnchanged`）、`internal/httpapi/card_fingerprint_cards_test.go:193`（`TestPermissionAnswerChecksTheCardFingerprint`）。
- 影响: `TestFlagReset` 与 `TestCardFingerprint` 无法匹配真实测试函数名，且改动 `hook-test` Help/flag 未提同步更新 `testdata/cli-help-zh-CN.rest.golden`。
- 建议: T07 改用 `-run 'TestToolHookTest|TestFlagGlobalsRegistryComplete|TestZhRestCliHelpIsUnchanged'` 并注明同步更新 golden；T06 改用 `ChecksTheCardFingerprint` 覆盖权限卡指纹回归测试；T04 并发单测按 G052 禁用固定 `time.Sleep`。

### PSTD-04 [LOW] G058 [docs/capabilities.md](../../capabilities.md) 未发布分区口径、T01 新建测试文件标注与 Go 版本基线细微偏差

- Disposition: `CORE_CORRECTIVE`（`user_visible_effect: false`）
- 证据: 计划 L71、L103、L222；源码 `go.mod`（`go 1.26.0`）、[docs/capabilities.md](../../capabilities.md) L10。
- 影响: 避免实施时误改已发布板块/版本号、误判 `exec_write_test.go` 是否已存在或错写 Go 版本。
- 建议: 明确 [docs/capabilities.md](../../capabilities.md) 仅登记「开发中（未发布）」节不改版本号；T01 将 `exec_write_test.go` 标为新建或合并至既有测试文件；环境假设改为 `Go 1.26+`。

## 覆盖缺口与限制

- 静态只读评审，未运行 `go test` / `pnpm test` / `pnpm build`；仅对计划文件与拟改文件运行了只读 `idevstd lint`。

## 结论

**`PASS`** — 0 条 `CORE_BLOCKING`，SR1301 安全五项与核心治理条款均满足；建议在修订 `0.2` 时一并吸收 `PSTD-01`–`PSTD-04`。

## 剩余风险与后续

- `internal/job/interaction.go`（现状 800 行）经 T04 + T05 叠加后接近 1000 行上限，实施时需严控并在超限前拆出 `interaction_answer.go`。
- Claude Code 宿主机实机弹窗联调属 `SR1402.1` `UNVERIFIED_REAL_ENV`，待离线测试全绿且获用户授权本地构建安装与重启 `gofer-serve` 后补做实机冒烟。
