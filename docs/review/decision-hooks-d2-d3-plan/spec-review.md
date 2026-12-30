<!-- template_id: review; template_version: 1.2.0 -->
# 决策 Hook D2/D3、Shadow 试跑与交互防过期锁实施计划 评审（Round 1 · Spec/Executability）

## 评审目标与范围

- 目标: [2026-12-30-decision-hooks-d2-d3-plan.md](../../plans/2026-12-30-decision-hooks-d2-d3-plan.md)
- 候选身份:
  - Git root: `<WP>/inhere-tools/gofer`
  - Candidate commit: `4bf8c09da7e48e7eccbef59d1db79fc4e22c1e7e`
  - Subject path: [docs/plans/2026-12-30-decision-hooks-d2-d3-plan.md](../../plans/2026-12-30-decision-hooks-d2-d3-plan.md)
  - Document revision: `0.1`
- 评审轴: `Spec/Executability`（第 1 轮全量评审，`REPORT_ONLY`）
- 评审者: 独立只读子代理 `plan-spec-executability-reviewer`（session `736e52c6-1b8b-4e42-a6bf-5db0d7b9ac3a`，未参与设计或计划起草）
- 日期: 2026-12-30
- 排除项: 静态只读源码与测试守卫核验，未执行编译/测试；不修改被评实施计划。

## 输入与方法

1. 全量通读候选计划 [2026-12-30-decision-hooks-d2-d3-plan.md](../../plans/2026-12-30-decision-hooks-d2-d3-plan.md) 与已批准设计 [2026-12-30-decision-hooks-d2-d3-design.md](../../design/2026-12-30-decision-hooks-d2-d3-design.md)（`0.3`）。
2. 逐任务（T01–T08）核验仓库真实 Go/TS 源码、测试守卫与文档存在性（本轮实际读取清单）：
   - 配置与存储：`internal/config/decision_hooks.go`、`internal/config/exec_write.go`、`internal/config/field_placement_test.go`、`internal/jobstore/decisions.go`、`internal/jobstore/decision_permission.go`、`internal/jobstore/card_fingerprint.go`
   - 作业/ACP/中继：`internal/job/decision_hooks.go`、`internal/job/interaction.go`、`internal/job/interaction_ext.go`、`internal/job/remote_interaction.go`、`internal/job/approval.go`、`internal/job/service.go`、`internal/job/shutdown.go`、`internal/runner/runner.go`、`internal/runner/acp/runner.go`、`internal/sessionrelay/permission.go`、`internal/sessionrelay/service.go`
   - HTTP/客户端/CLI：`internal/httpapi/session_handler.go`、`internal/httpapi/session_permission_handler.go`、`internal/httpapi/interaction_handler.go`、`internal/httpapi/stale_card.go`、`internal/httpapi/respond.go`、`internal/httpapi/config_handler.go`、`internal/httpapi/decision_handler.go`、`internal/httpapi/card_fingerprint_cards_test.go`、`internal/httpapi/err_key_test.go`、`internal/client/client.go`、`internal/client/session_permission.go`、`internal/hookrelay/permission.go`、`internal/commands/tool.go`、`internal/commands/flagreset_test.go`
   - i18n/前端：`internal/i18n/lang/zh-CN/err.ini`、`internal/i18n/lang/en/err.ini`、`internal/i18n/lang/zh-CN/hook.ini`、`internal/i18n/lang/en/hook.ini`、`web/package.json`、`web/src/i18n/i18n.test.ts`、`web/src/i18n/pages/errors.ts`、`web/src/store/today.ts`、`web/src/views/Config.vue`、`web/src/utils/eventMeta.ts`、`web/src/utils/sessionPermissionCard.ts`、`web/src/components/InteractionCard.vue`、`web/src/components/SessionPermissionPrompt.vue`

## 验收标准

- **Scope Necessity 检验**：通过。T01–T08 完整覆盖设计 `0.3` D-01～D-06，复用 `Service.bg`、`web/package.json` 脚本及客户端协议解析兼容均已核实。
- **可执行性与源码契约核验**：在 T02/T03/T05/T08 发现 5 处接口签名、状态顺序、字段写入或强校验字典路径的实质性阻塞缺陷（`PSPEC-01`–`PSPEC-05`），另附 3 条 `CORE_CORRECTIVE`（`PSPEC-06`–`PSPEC-08`）。

## 发现

### PSPEC-01 [HIGH] T02/T05 `InsertAnsweredDecision` 值类型签名无法回写字段、遗漏 `ChangeDecision` 事件，且单测引用不存在方法

- Disposition: `CORE_BLOCKING`（分类：`[BUG]`）
- 证据: 计划 T02/T05；源码 `internal/jobstore/decisions.go:180`（`InsertDecision(d *PlanDecision) error` 接收指针并 `defer s.emit(Change{Kind: ChangeDecision})`）、`internal/sessionrelay/permission.go:275-289`（直接 `return d, nil`）；`internal/jobstore` 无 `ListOpenDecisions`，真实方法为 `ListDecisions(DecisionOpen, "")` / `ListOpenSessionPermissions`。
- 影响: `[BUG]` 值接收无法回写 `d.ID`/`d.State`/`d.AskedAt`/`d.AnsweredAt`，调用方返回 `d` 时 `state` 为空导致 `hookrelay` 无法识别 `"ANSWERED"`；漏发 `ChangeDecision` 导致 Web 抽屉不刷新；单测引用不存在方法编译失败。
- Necessity Proof:
  - `core_acceptance`: D3 命中 `enforce` 原子落库并在首包返回 `state: "ANSWERED"` 给 `hookrelay` 关闭终端弹窗。
  - `necessary_causal_chain`: 照 T02 实现值类型 `InsertAnsweredDecision(d PlanDecision)` 且漏 `emit(ChangeDecision)` → 调用方返回的 `d.State` 为空、`toDecisionView(d)` 响应缺少 `"ANSWERED"` 且单测编译失败 → 终端自动放行失效、T02/T05 核心验收失败。
  - `minimal_owner`: 计划 T02（`internal/jobstore/decisions.go`、`internal/jobstore/decisions_test.go`）。
  - `deletion_alternative`: `FAIL`
  - `scope_effect`: `interface`（改为指针签名与 `InsertDecision` 对称）。
- 建议: 改为 `func (s *Store) InsertAnsweredDecision(d *PlanDecision) error`（支持空 `ID` 自动生成、校验 `Title`/`Question`/`Answer`/`AnsweredBy`、回写字段并 `defer s.emit(Change{Kind: ChangeDecision})`），单测改用 `ListDecisions(DecisionOpen, "")` / `ListOpenSessionPermissions`。

### PSPEC-02 [HIGH] T05 `OpenPermission` 遗漏写回 `LastEvent`/`LastMessage`，且 `MarkPermissionWaiting` 文案未走 `PermissionMessage`

- Disposition: `CORE_BLOCKING`（分类：`[BUG]`）
- 证据: 计划 T05 动作 2–3；源码 `internal/sessionrelay/permission.go:286-288`（`OpenPermission` 当前仅调 `SetSessionState`，不写 `LastEvent`/`LastMessage`）、`internal/sessionrelay/service.go:707, 779-782`、`internal/i18n/lang/zh-CN/hook.ini`。
- 影响: `[BUG]` 心跳按 `DeferPermissionAttentionFor` 跳过写 `LastMessage` 后，若 `OpenPermission` 仍只调 `SetSessionState`，会导致会话列表丢失「需要授权：…」文案且破坏 `service.go:707` `Notification(permission_prompt)` 去重；`MarkPermissionWaiting` 写裸 `prep.Summary` 与无 hook 路径不一致。
- Necessity Proof:
  - `core_acceptance`: D-03 要求未命中回退 Web 卡或终端弹窗时准确展示「需要授权：…」且保持 `Notification(permission_prompt)` 去重、不触发二次推送。
  - `necessary_causal_chain`: 照 T05 实施 `DeferPermissionAttentionFor` 跳过写 `LastMessage` 而 `OpenPermission` 仅调 `SetSessionState` → 回退 Web 卡后会话缺少待授权文案，数秒后 Claude Code 发 `Notification` 无法命中 `service.go:707` 去重并触发二次通知 → D-03 核心验收失败。
  - `minimal_owner`: 计划 T05（`internal/sessionrelay/permission.go`）。
  - `deletion_alternative`: `FAIL`
  - `scope_effect`: `state`
- 建议: 明确 `OpenPermission` 与 `MarkPermissionWaiting` 均在读 `prev` 后经 `s.store.TouchAgentSession` 写入 `Event: EventPermissionRequest`、`State: SessionNeedsAttention`、`LastMessage: PermissionMessage(lang, prep.Summary)`（`Questions` 场景走 `QuestionMessage`），再由 `OpenPermission` 按 `service.go:779-782` 去重条件触发一次 `NotifySessionAttention`。

### PSPEC-03 [HIGH] T05 `AnswerPermissionIf` 未指明调整 `expect` 预检返回值与 `d.State != DecisionOpen` 判断顺序

- Disposition: `CORE_BLOCKING`（分类：`[BUG]`）
- 证据: 计划 T05 动作 2；源码 `internal/sessionrelay/permission.go:329-370`（L334 返回空 `PlanDecision{}` + `ErrStaleCard`，L340 在调库前先判 `d.State != DecisionOpen → ErrNoOpenTurn`）。
- 影响: `[BUG]` 若去掉 L334 会先命中 L340 返回 `ErrNoOpenTurn` 而非 `409 stale_card`；若保留 L334 返回空 `PlanDecision{}` 则 T06 拿不到 `status`/`answered_by` 无法在前端展示 hook 归因。
- Necessity Proof:
  - `core_acceptance`: D-06 要求旧权限卡在被 hook 应答后带 `expect` 点击返回 `409 stale_card` 并附真实 `fingerprint`/`status`/`answered_by`。
  - `necessary_causal_chain`: 照 T05 仅把末行改为 `AnswerDecisionIf` 而不调整 L334/L340 → 旧卡被 hook 应答后误报 `ErrNoOpenTurn` 或返回空快照导致前端拿不到 `answered_by` → D-06 核心用户可见验收失败。
  - `minimal_owner`: 计划 T05（`internal/sessionrelay/permission.go`）。
  - `deletion_alternative`: `FAIL`
  - `scope_effect`: `state`
- 建议: 明确 `AnswerPermissionIf` 顺序：① `!ok || d.SessionID != sid || d.Kind != DecisionKindPermission` → `ErrUnknownTurn`；② `expect != "" && DecisionFingerprint(d) != expect` → 返回 `(d, jobstore.ErrStaleCard)`；③ `d.State != DecisionOpen` → `ErrNoOpenTurn`；④ 调原子 `s.store.AnswerDecisionIf`，若竞态返回 `ErrStaleCard` 则再查 `GetDecision(id)` 返回最新 `(cur, jobstore.ErrStaleCard)`。

### PSPEC-04 [HIGH] T03 `runDecisionHook`/`decisionFailure`/`TryDecisionHook` 遗漏切换按点方法及 `shadow` 出错输出

- Disposition: `CORE_BLOCKING`（分类：`[BUG]`）
- 证据: 计划 T03 动作 1–4；源码 `internal/job/decision_hooks.go:110, 131, 631`（现状仍调无参 `EffectiveTimeout()` 与 `EffectiveOnError()`，空值默认 `deny`）。
- 影响: `[BUG]` 不迁移至 `EffectiveTimeoutFor(point)` / `EffectiveOnErrorFor(point)` 会导致 D2/D3 省略 `on_error` 失败时错判为 `deny` 而非 `ask`，且 `shadow` 下出错时 `TryDecisionHook` 未返回 `Outcome: "shadow"`。
- Necessity Proof:
  - `core_acceptance`: D-01/D-02 要求 D2/D3 省略 `on_error` 默认 `ask`、`session.permission` 单 hook 上限 15s、`shadow` 失败亦不生效。
  - `necessary_causal_chain`: 照 T03 未将 `runDecisionHook`/`decisionFailure`/`TryDecisionHook` 切至按点方法 → D2/D3 省略 `on_error` 出错时 `TryDecisionHook` 与共用路径错按 `deny` 裁决 → 违背核心配置语义与离线自测验收。
  - `minimal_owner`: 计划 T03（`internal/job/decision_hooks.go`）。
  - `deletion_alternative`: `FAIL`
  - `scope_effect`: `state`
- 建议: T03 明确 `runDecisionHook` 改调 `hook.EffectiveTimeoutFor(point)`、`decisionFailure` 与 `TryDecisionHook` 改调 `hook.EffectiveOnErrorFor(point)`，且 `TryDecisionHook` 在 `hook.IsShadow()` 时无论成功或出错均返回 `Outcome: "shadow"` 与 `WouldDecide`。

### PSPEC-05 [HIGH] T08 i18n 文件清单遗漏 `en/err.ini` 且误写不存在的 `web/src/i18n/pages/config.ts`，将直接挂断既有强校验测试

- Disposition: `CORE_BLOCKING`（分类：`[BUG]`）
- 证据: 计划 T08 与 `Expected paths`；源码 `internal/httpapi/err_key_test.go:234`（`TestWebErrorDictMatchesCatalog`）、`internal/i18n/lang/en/err.ini`、`web/src/i18n/pages/{errors.ts,settings.ts,shared.ts,today.ts}`、`web/src/i18n/i18n.test.ts`（以及 `noHardcodedCjk.test.ts`）。
- 影响: `[BUG]` 漏改 `en/err.ini` 必挂 `TestWebErrorDictMatchesCatalog`；`web/src/i18n/pages/config.ts` 不存在；直接给共用的 `err.stale_card` 加 `{answered_by}` 会让 6 个不传该参数的旧写接口露出未替换占位符。
- Necessity Proof:
  - `core_acceptance`: T08 要求全量 `go test ./...` 与 `pnpm --dir web test` 全绿且无硬编码中文。
  - `necessary_causal_chain`: 照 T08 仅改 `zh-CN/err.ini` 与 `errors.ts` 且按不存在的 `config.ts` 路径修改 → `TestWebErrorDictMatchesCatalog` 与前端 `i18n.test.ts`/`noHardcodedCjk.test.ts` 必然失败 → T08 全量验证 Gate 阻断。
  - `minimal_owner`: 计划 T08 与 `Expected paths`。
  - `deletion_alternative`: `FAIL`
  - `scope_effect`: `interface`
- 建议: 修正文件清单为 `zh-CN/err.ini`、`en/err.ini`、`errors.ts`、`settings.ts`、`shared.ts`、`today.ts` 与 `Inbox.vue`；保持 `err.stale_card` 原 `{status}` 模板不变，在 `web/src/i18n/pages/today.ts` 新增双语 key（如 `today.card.staleByHook`）消费 `e.errParams.answered_by`。

### PSPEC-06 [MEDIUM] T06 `handleOpenSessionPermission` 未说明 `permissionCallerIsOwner` 返回会话对象，且热重载禁 hook 时 `decide_only: true` 会穿透 `OpenPermission`

- Disposition: `CORE_CORRECTIVE`（`user_visible_effect: true`）
- 证据: 计划 T06 动作 5；源码 `internal/httpapi/session_permission_handler.go:62-97`。
- 影响: `permissionCallerIsOwner` 现状只返 `bool` 拿不到 `a.ProjectKey`；热重载禁用 hook 后在途 `decide_only: true` 请求可能穿透建 Web 卡或漏调 `MarkPermissionWaiting`。
- 建议: 改 `permissionCallerIsOwner` 返回 `(jobstore.AgentSession, bool)`；只要 `len(body.Questions) == 0 && (body.DecideOnly || (s.jobs != nil && s.jobs.HasPermissionHooks(a.ProjectKey)))` 即进 `PreparePermission`，无 hook 或未命中且 `body.DecideOnly` 统一 `MarkPermissionWaiting` 并返 `200 {"state":"ASK"}`。

### PSPEC-07 [MEDIUM] T04 锁外 `decideInteraction` 后须复核 `IsTerminal`，且 `shadow`/未命中分支须落盘 `outcome.records` 及懒初始化 `inFlightHooks`

- Disposition: `CORE_CORRECTIVE`（`user_visible_effect: true`）
- 证据: 计划 T04 动作 3 & 5；源码 `internal/job/interaction.go`、`internal/job/remote_interaction.go`。
- 影响: 重加锁不复核 `IsTerminal` 可能把交互写入终态作业；未命中/`shadow` 漏调 `s.recordDecisions` 会导致 `shadow` 试跑在时间线不可见；未懒初始化 `entry.inFlightHooks` 写 map 会 panic。
- 建议: 在 T04 动作 3/5 明确重加锁复核 `IsTerminal`、无论命中或 `shadow`/未命中只要 `len(outcome.records) > 0` 均调 `s.recordDecisions`（命中同时 `UpsertInteraction`），并懒初始化 `entry.inFlightHooks`。

### PSPEC-08 [LOW] T01 `exec_write_test.go` 标注与 `SetExecValue` 调用 `Validate()`、Wave 2 并行表述及基线 HEAD 细微校准

- Disposition: `CORE_CORRECTIVE`（`user_visible_effect: false`）
- 证据: 计划 T01、波次与依赖、Workspace Baseline；源码 `internal/config/exec_write.go:134`（`SetExecValue` 不调 `Validate()`）。
- 影响: 避免实施期误以为 `SetExecValue` 自动校验或对 T04/T05 并行度产生歧义。
- 建议: T01 标注 **新建** `internal/config/exec_write_test.go`（或并入 `decision_hooks_test.go`）且在 `SetExecValue` 后显式调 `cfg.Validate()`；波次写明“T05 的 `sessionrelay` 可与 T04 并行，`interaction.go` 收口在 T04 后串行”。

## 覆盖缺口与限制

- 静态只读源码与测试守卫核验，未执行编译/测试。

## 结论

**`BLOCKED`** — 存在 5 条开放 `CORE_BLOCKING`（`PSPEC-01`–`PSPEC-05`），须修订计划至 `0.2` 闭合全部阻断项（建议一并吸收 `PSPEC-06`–`PSPEC-08` 及 `PSTD-01`–`PSTD-04`）后进入第 2 轮闭合复审。

## 剩余风险与后续

- Windows 本机无 `-race` 环境时，建议在 Wave 4 通过 Linux/Docker 容器补跑一次 `go test -race ./internal/job ./internal/sessionrelay ./internal/httpapi`。
- 宿主机 Claude Code 真实终端弹窗联调保持 `UNVERIFIED_REAL_ENV` 披露，待获批安装/重启后再做实机冒烟。
