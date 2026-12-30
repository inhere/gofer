<!-- template_id: review; template_version: 1.2.0 -->
# 决策 Hook D2/D3、Shadow 试跑与交互防过期锁实施计划 评审（Round 2 · Spec/Executability）

## 评审目标与范围

- 目标: [2026-12-30-decision-hooks-d2-d3-plan.md](../../plans/2026-12-30-decision-hooks-d2-d3-plan.md)
- 候选身份:
  - Git root: `<WP>/inhere-tools/gofer`
  - 上轮 candidate commit: `4bf8c09da7e48e7eccbef59d1db79fc4e22c1e7e`（`0.1`）
  - 本轮 candidate commit: `96a50d1ec1577b254f02935e63089f5f5d083f3f`（`0.2`）
  - Subject path: [docs/plans/2026-12-30-decision-hooks-d2-d3-plan.md](../../plans/2026-12-30-decision-hooks-d2-d3-plan.md)
  - Document revision: `0.2`
- 评审轴: `Spec/Executability`（第 2 轮闭合复审，`REPORT_ONLY`）
- 评审者: 独立只读子代理 `plan-spec-executability-reviewer`（session `736e52c6-1b8b-4e42-a6bf-5db0d7b9ac3a`，未参与设计或计划起草/修订）
- 日期: 2026-12-30
- 排除项: 静态只读源码与测试锚点核验，未执行编译与测试；不修改被评实施计划。

## 输入与方法

1. 读取 `git diff 4bf8c09d..96a50d1e` 与修订后 [2026-12-30-decision-hooks-d2-d3-plan.md](../../plans/2026-12-30-decision-hooks-d2-d3-plan.md) 全文。
2. 对照真实源码核验 `0.2` 新增锚点与测试过滤器（本轮实际读取清单）：
   - [docs/plans/2026-12-30-decision-hooks-d2-d3-plan.md](../../plans/2026-12-30-decision-hooks-d2-d3-plan.md)
   - `web/src/views/Inbox.vue`
   - `internal/commands/cli_rest_i18n_test.go`、`internal/commands/flagreset_test.go`、`internal/commands/testdata/cli-help-zh-CN.rest.golden`
   - `internal/httpapi/card_fingerprint_test.go`、`internal/httpapi/card_fingerprint_cards_test.go`

## 验收标准

- **R1 发现逐项闭合核验**：
  - `PSPEC-01`（`InsertAnsweredDecision(d *PlanDecision) error` 指针签名、字段校验/回写、`defer s.emit(ChangeDecision)` 与真实单测查询方法）：**CLOSED**
  - `PSPEC-02`（`OpenPermission` 与 `MarkPermissionWaiting` 统一经 `TouchAgentSession` 写入 `EventPermissionRequest`/`SessionNeedsAttention`/`PermissionMessage` 与去重发通知）：**CLOSED**
  - `PSPEC-03`（`AnswerPermissionIf` 四步顺序：归属校验 → `expect` 非空快照 `ErrStaleCard` → `DecisionOpen` → 原子 `AnswerDecisionIf` + 竞态重查）：**CLOSED**
  - `PSPEC-04`（`runDecisionHook`/`decisionFailure`/`TryDecisionHook` 切按点方法 + `shadow` 全路径输出 `"shadow"` 与 `WouldDecide`）：**CLOSED**
  - `PSPEC-05`（真实双语 i18n 路径、`Inbox.vue`、保持 `err.stale_card` 原模板不变并新增 `today.card.staleByHook` 满足强校验守卫）：**CLOSED**
  - `PSPEC-06`（`permissionCallerIsOwner` 返回 `(AgentSession, bool)` 与热重载关 hook 时 `decide_only` 兜底 `ASK`）：**CLOSED**
  - `PSPEC-07`（T04 重加锁复核 `IsTerminal`、全分支非空 `outcome.records` 调 `recordDecisions`、懒初始化 `inFlightHooks`）：**CLOSED**
  - `PSPEC-08`（T01 新建 `exec_write_test.go` + 显式 `cfg.Validate()` 与 Wave 2 串并行清晰化）：**CLOSED**

## 发现

无新发现（0 条开放 `CORE_BLOCKING`，0 条开放 `CORE_CORRECTIVE`）。

## 覆盖缺口与限制

- 静态只读闭合复审，修订涉及的全部任务、接口签名、测试过滤器与文件锚点均已核实。

## 结论

**`PASS`** — 计划候选 `0.2`（`96a50d1ec1577b254f02935e63089f5f5d083f3f`）在 Spec/Executability 轴具备完整规格一致性与可执行性，无阻断项，准予放行至人工计划批准 Gate。

## 剩余风险与后续

- Windows 本机无 `-race` 环境，建议在 Wave 4 通过 Linux/Docker 补跑 `go test -race ./internal/job ./internal/sessionrelay ./internal/httpapi`。
- 宿主机 Claude Code 实机弹窗联调按 `SR1402.1` 保持 `UNVERIFIED_REAL_ENV`，待后续获批安装/重启后补做实机冒烟。
