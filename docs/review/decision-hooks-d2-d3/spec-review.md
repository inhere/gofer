<!-- template_id: review; template_version: 1.2.0 -->
# 决策 Hook D2/D3、Shadow 试跑与交互防过期锁设计 评审（Spec/Executability）

## 评审目标与范围

- 目标: [2026-12-30-decision-hooks-d2-d3-design.md](../../design/2026-12-30-decision-hooks-d2-d3-design.md)
- 候选身份:
  - Git root: `<WP>/inhere-tools/gofer`
  - Candidate commit: `fedcb41a1fc09c4fcdc98c8057555de17197d88c`
  - Subject path: [docs/design/2026-12-30-decision-hooks-d2-d3-design.md](../../design/2026-12-30-decision-hooks-d2-d3-design.md)
  - Document revision: `0.1`
- 评审轴: `Spec/Executability`（第 1 轮全量评审，`REPORT_ONLY`）
- 评审者: 独立只读子代理 `spec-executability-reviewer`（session `e01ee8b0-6c93-4aab-aeb1-7ce074d20651`，未参与设计起草）
- 日期: 2026-12-30
- 排除项: 静态只读核验，未执行编译/测试与宿主机 Claude Code 实测；不修改被评设计文档。

## 输入与方法

1. 全量通读设计文档 [2026-12-30-decision-hooks-d2-d3-design.md](../../design/2026-12-30-decision-hooks-d2-d3-design.md)、[decision-hooks.md](../../runbook/decision-hooks.md)、[http-api.md](../../reference/http-api.md) 与 `hooks/claude.settings.json`。
2. 逐项对照仓库真实代码核验协议字段、锁模型、并发时序、存储写入、前端消费与兼容性（实际读取清单）：
   - 配置与作业：`internal/config/decision_hooks.go`、`internal/config/editable.go`、`internal/config/exec_write.go`、`internal/job/decision_hooks.go`、`internal/job/interaction.go`、`internal/job/interaction_ext.go`、`internal/job/remote_interaction.go`、`internal/job/approval.go`、`internal/job/adopt.go`、`internal/job/service.go`、`internal/job/execute.go`、`internal/job/events.go`、`internal/job/model.go`
   - Worker/ACP：`internal/wshub/sink.go`、`internal/wshub/hub.go`、`internal/runner/acp/runner.go`、`internal/runner/worker/runner.go`、`internal/runner/peerhttp/runner.go`、`internal/worker/dispatch.go`、`internal/worker/client.go`
   - 存储/中继/HTTP/CLI：`internal/jobstore/decisions.go`、`internal/jobstore/card_fingerprint.go`、`internal/sessionrelay/service.go`、`internal/sessionrelay/permission.go`、`internal/httpapi/session_handler.go`、`internal/httpapi/session_permission_handler.go`、`internal/httpapi/session_permission_test.go`、`internal/httpapi/interaction_handler.go`、`internal/httpapi/stale_card.go`、`internal/httpapi/respond.go`、`internal/httpapi/decision_handler.go`、`internal/httpapi/config_handler.go`、`internal/httpapi/config_exec_handler.go`、`internal/httpapi/card_fingerprint_test.go`、`internal/httpapi/card_fingerprint_cards_test.go`、`internal/today/cards.go`、`internal/client/client.go`、`internal/client/session_permission.go`、`internal/hookrelay/permission.go`、`internal/hookrelay/question.go`、`internal/hookrelay/run.go`、`internal/hookrelay/install.go`、`internal/commands/tool.go`、`internal/commands/hook.go`、`internal/i18n/lang/zh-CN/err.ini`
   - Web 前端：`web/src/api/client.ts`、`web/src/api/errorText.ts`、`web/src/api/types.ts`、`web/src/store/today.ts`、`web/src/components/InteractionCard.vue`、`web/src/components/SessionDrawer.vue`、`web/src/components/SessionPermissionPrompt.vue`、`web/src/utils/sessionPermissionCard.ts`、`web/src/utils/eventMeta.ts`、`web/src/views/Config.vue`

## 验收标准

- **Scope Necessity 检验**：5 块能力均直接服务用户确认的 Q1–Q3 目标，零 DB schema 迁移，无内置 LLM 或 workflow 返工越界，范围必要性通过。
- **可执行性与代码契约核验**：逐一核对本地 ACP、远程 Worker `wshub` 读循环、`hookrelay` ↔ `httpapi` ↔ `sessionrelay` ↔ `jobstore` 全链路、`AnswerInteractionIf` 与 `409 stale_card` 既有回归测试、以及前端配置页/时间线/过期卡提示的端到端一致性。

## 发现

### SPEC-01 [BLOCKER] D2 远程 Worker 路径同步运行 hook 会阻塞 `wshub` 单连接读循环，且 `reject → cancelled` 无法回传导致挂起或被 `on_timeout: allow` 反向放行

- Disposition: `CORE_BLOCKING`（分类：`[BUG]`）
- 证据: 设计文档 §范围(2)、§总体方案(2)、§架构、§关键流程(1)；源码 `internal/wshub/hub.go:30-37, 735-738, 844-854`、`internal/wshub/sink.go:18-35`、`internal/runner/worker/runner.go:1176-1180, 1295-1350`、`internal/job/adopt.go:417-451`、`internal/job/remote_interaction.go:24-47, 68-117`、`internal/runner/peerhttp/runner.go:322`、`internal/worker/client.go:1384`。同类穷尽：已覆盖远程 worker runner、`AdoptedJob` 与 `peerhttp` 全部交互桥接点。
- 影响: `[BUG]` (1) `wshub` 在单连接读循环同步调 `OnInteraction` → `injectInteraction`（默认 `ReadDeadline=45s`），同步跑 30s hook 会冻结同连接所有作业甚至断连；(2) hub→worker 无 cancel 协议，仅 `InteractionAnswered` 回传答案，回退 `cancelled` 会让 worker 交互挂死，若 ACP 配了 `on_timeout: allow` 还会自动放行被 hook 拒绝的工具调用。
- Necessity Proof:
  - `core_acceptance`: D2 承诺统一接入本地与远程 worker 交互，且 `reject` 安全拒绝交互、不阻塞系统。
  - `necessary_causal_chain`: 照文档在 `injectInteraction` 同步跑 hook 且对无显式拒绝项的 `reject` 落 `cancelled` → worker WS 读循环冻结/断连，且 worker 侧收不到取消帧在超时后按 `on_timeout: allow` 自动放行被拒工具 → 核心验收失败且策略被绕过。
  - `minimal_owner`: `internal/job/remote_interaction.go`、`internal/job/adopt.go`、`internal/runner/worker/runner.go`。
  - `deletion_alternative`: `FAIL`
  - `scope_effect`: 仍在 `inhere-tools/gofer` 单仓内，零 schema 变更。
- 建议: 远程 `injectInteraction` 的 hook 裁决放入非读循环 goroutine（带单飞去重与 job 终态保护）；当 `reject` 无法映射到显式非持久化拒绝选项时，在远程路径（或统一）退回 `ask` 交人，绝不静默落 `cancelled`。

### SPEC-02 [BLOCKER] D3 先发 `PermissionRequest` 心跳即置 `needs_attention` 并推通知，命中后状态未恢复；慢 hook 期间终端取消存在孤儿 Web 卡竞态

- Disposition: `CORE_BLOCKING`（分类：`[BUG]`）
- 证据: 设计文档 §范围(3)、§关键流程(2)；源码 `internal/hookrelay/permission.go:467-504`、`internal/sessionrelay/service.go:607-608, 701-725, 778-784`、`internal/sessionrelay/permission.go:262-264, 355-357`、`internal/commands/hook.go:180-183`。
- 影响: `[BUG]` (1) `heartbeat(PermissionRequest)` 在 hook 执行前已置 `SessionNeedsAttention` 并触发 `NotifySessionAttention`；(2) `RecordHookPermission` 未将状态恢复为 `SessionRunning`（`deny` 时无后续 `PostToolUse`，长期卡在红点）；(3) `decide_only=false` 跑慢 hook 期间用户按 Esc 终止 `gofer hook`，若未透传/检查 `c.Req.Context()` 会继续创建孤儿 `OPEN` 卡。
- Necessity Proof:
  - `core_acceptance`: D3 要求命中即自动放行/拒绝且不推通知，终端先决/取消不遗留死卡片。
  - `necessary_causal_chain`: 照文档先心跳再调 `permissions` 且不调整心跳通知与取消检测 → 每次自动放行仍推送审批通知、自动拒绝让会话卡在 `needs_attention`、慢 hook 期间按 Esc 泄漏孤儿 `OPEN` 卡 → 直接违背 D3 核心验收。
  - `minimal_owner`: `internal/httpapi/session_handler.go`、`internal/sessionrelay/service.go`、`internal/sessionrelay/permission.go`、`internal/httpapi/session_permission_handler.go`。
  - `deletion_alternative`: `FAIL`
  - `scope_effect`: 仅改既有中继/HTTP 逻辑，零 schema 变更。
- 建议: 当会话项目存在启用 `session.permission` hook 时，`PermissionRequest` 心跳抑制提前 `NotifySessionAttention` 与抢先置 `needs_attention`，改由真正 `OpenPermission`（或 `decide_only=true` 未命中回退）时置态/通知；`RecordHookPermission` 维持/恢复 `SessionRunning`；`DecideSessionPermission` 绑定 `c.Req.Context()` 并在 `OpenPermission` 前检查 `ctx.Err() != nil`。

### SPEC-03 [BLOCKER] `RecordHookPermission` 与 `jobstore.InsertDecision` 硬编码 `NULL` 冲突，且 D3 响应状态自相矛盾、`shadow` 落盘未定义

- Disposition: `CORE_BLOCKING`（分类：`[DATA]`）
- 证据: 设计文档 §范围(3)、§总体方案(3)、§关键流程(2)、§安全/数据、§待确认事项；源码 `internal/jobstore/decisions.go:21-24, 193-199, 225-232`、`internal/client/session_permission.go:47-55`、`internal/client/client.go:2497-2523`、`internal/httpapi/decision_handler.go:22-79`。
- 影响: `[DATA]` (1) `InsertDecision` 写死 `answer/answered_at/answered_by=NULL` 且仅接受大写 `OPEN|ANSWERED|EXPIRED`；(2) 文档混写 `state="answered"`、`status=ask`、`{state: "ask"}`，而真实 `decisionView`/`client.Decision` 仅含大写 `state`；(3) D3 `shadow` 审计事件名与载荷未定义（复用 `session.permission_answered` 会污染真实作答审计）。
- Necessity Proof:
  - `core_acceptance`: D3 命中 `enforce` 需零 schema 变更持久化已答记录并在首包返回给 `hookrelay` 输出 `PermissionJSON`。
  - `necessary_causal_chain`: 照文档调现有 `InsertDecision` 且不统一大小写与响应结构 → 写库失败或写入 `answer/answered_by=NULL` 损坏行，`hookrelay` 无法识别已答响应 → 终端自动应答彻底失效。
  - `minimal_owner`: `internal/jobstore/decisions.go`、`internal/sessionrelay/permission.go`、`internal/httpapi/session_permission_handler.go`、`internal/hookrelay/permission.go`。
  - `deletion_alternative`: `FAIL`
  - `scope_effect`: 复用现有 `plan_decisions` 与 `audit_events`，零 schema 变更。
- 建议: 在 `jobstore` 新增原子 `InsertAnsweredDecision`；统一接口响应使用大写 `state: "ANSWERED" | "OPEN" | "ASK"`；为 D3 `shadow` 明确独立审计事件名 `session.permission_hook_shadow`（含 `hook`/`mode`/`would_decide`/`reason`/`error`）。

### SPEC-04 [BLOCKER] `on_error` 策略组合与 `mode: shadow` 存在安全边界漏洞（`on_error: allow` 故障/越权放行，D1 未覆盖，流程图绕过校验）

- Disposition: `CORE_BLOCKING`（分类：`[SECURITY]`）
- 证据: 设计文档 §名词、§总体方案(1)(2)(3)、§关键流程(1)；源码 `internal/config/decision_hooks.go:24-27, 87-92, 145-149`、`internal/job/decision_hooks.go:130-138, 370-417, 523-563`。同类穷尽：已查全 4 个决策点、`on_error` 四值矩阵及 `shadow` 出错路径。
- 影响: `[SECURITY]` (1) D2/D3 放行 `on_error: allow` 使脚本故障或 `allow_persistent` 越界反被自动放行，且 D2 无选项语义；(2) 混合点 `[job.submit, job.interaction]` 写 `on_error: ask` 绕过 D1；(3) D1 未覆盖 `mode: shadow` 会静默生效；(4) 流程(1) 将 `mode == shadow` 置于输出+护栏校验之前，且未明示 `shadow` 下出错 + `on_error: deny` 亦绝不生效。
- Necessity Proof:
  - `core_acceptance`: Full 暴露度安全基线要求 `allow_persistent` 不可被错误路径绕过、`shadow` 校验输出但不改变执行结果。
  - `necessary_causal_chain`: 照文档实现配置校验与流程图 → D3 `on_error: allow` 在脚本崩溃或越权时自动放行命令；D1 `mode: shadow` 真实拦截任务；`shadow` 出错按 `on_error: deny` 意外拒绝交互 → 违反安全边界与 `shadow` 核心承诺。
  - `minimal_owner`: `internal/config/decision_hooks.go`、`internal/job/decision_hooks.go`。
  - `deletion_alternative`: `FAIL`
  - `scope_effect`: 收紧配置校验矩阵与执行分支，零范围扩张。
- 建议: 禁止含 D2/D3 的 hook 配置 `on_error: allow`；禁止含 D1 的 hook 显式写 `on_error: ask`；D1/D2/D3 统一支持 `mode: shadow`；执行顺序强制为“解析+护栏校验 → 分支 `mode == shadow`”，且 `shadow` 下无论结果或错误均只记录、不生效、不短路。

### SPEC-05 [HIGH] `AnswerInteractionIf` 遗漏已驱逐/终态作业的 `expect` 校验，且 `409 stale_card` 协议格式与 `errorBody.Params` 及前端不匹配

- Disposition: `CORE_BLOCKING`（分类：`[BUG]`）
- 证据: 设计文档 §总体方案(4)、§关键流程(3)；源码 `internal/httpapi/card_fingerprint_cards_test.go:308-329`、`internal/httpapi/interaction_handler.go:194-213`、`internal/httpapi/stale_card.go:19-33`、`internal/httpapi/respond.go:15-26, 40-72`、`internal/i18n/lang/zh-CN/err.ini:83`、`internal/job/interaction.go:577-645`、`web/src/store/today.ts:241-246`。
- 影响: `[BUG]` (1) 若先判 `entry == nil`/`IsTerminal` 再查 `expect`，将直接破坏既有回归测试 `TestInteractionAnswerChecksTheCardFingerprint` 及终态作业旧卡 409 语义；(2) `writeStaleCard` 字段位于 `errorBody.params` 而非顶层，`err.ini:83` 已有 `{status}` 占位符但未传，`web/src/store/today.ts:241-244` 当前丢弃了 `errParams`。
- Necessity Proof:
  - `core_acceptance`: 旧卡片误点原子返回 `409 stale_card` 并展示当前状态与处理者，且既有回归测试全绿。
  - `necessary_causal_chain`: 照文档仅在 `entry.mu` 内校验 `expect` 并以顶层 JSON 返回 → `TestInteractionAnswerChecksTheCardFingerprint` 失败、终态旧卡误报 404/terminal，前端 `ApiError.errParams` 读不到 `answered_by`/`status` → 核心验收与回归测试失败。
  - `minimal_owner`: `internal/job/interaction.go`、`internal/httpapi/stale_card.go`、`web/src/store/today.ts`。
  - `deletion_alternative`: `FAIL`
  - `scope_effect`: 仍在交互防过期锁既定范围内。
- 建议: `AnswerInteractionIf` 在 `entry == nil && expect != ""` 时回退查 DB 交互指纹并在不匹配时返回 `ErrStaleCard`+快照，锁内先比指纹再判 `IsTerminal`；`writeStaleCard` 将 `fingerprint`/`status`/`answered_by` 统一写入 `params`；`web/src/store/today.ts` 消费 `errParams` 展示归因提示。

### SPEC-06 [HIGH] D2 本地 ACP 路径在 hook 已自动应答时仍无条件执行 `req.OnRaised` 发送 `job.permission_requested` 通知，且 `askApprover` 错标 `auto: false`

- Disposition: `CORE_BLOCKING`（分类：`[BUG]`）
- 证据: 设计文档 §范围(2)、§关键流程(1)、§决策 D-05；源码 `internal/job/approval.go:25-58`、`internal/runner/acp/runner.go:1118-1166`、`internal/job/events.go:355-430`。
- 影响: `[BUG]` `approvalSink.RequestApproval` 在 `CreateInteraction` 返回已答交互后仍调用 `req.OnRaised`，触发 `job.permission_requested` 通知并写 `turn_timeout_paused`/`resumed`；`acp/runner.go:1159` 硬编码 `auto: false` 使 `acp.jsonl` 与统计把 hook 自动放行错记为人工审批。
- Necessity Proof:
  - `core_acceptance`: D2 要求命中 `enforce` 时不推通知并准确归因为 hook 自动应答。
  - `necessary_causal_chain`: 照文档仅改 `CreateInteraction` 不改 `approvalSink`/`askApprover` → 本地 ACP 自动放行仍触发 `job.permission_requested` 通知并在 `acp.jsonl` 错标 `auto: false` → 核心验收失败。
  - `minimal_owner`: `internal/job/approval.go`、`internal/runner/acp/runner.go`。
  - `deletion_alternative`: `FAIL`
  - `scope_effect`: 仅少量状态判断，零依赖变化。
- 建议: `approvalSink.RequestApproval` 仅在 `it.Status == InteractionPending` 时调用 `req.OnRaised`；通过 `ApprovalOutcome.Auto`（或识别 `hook:` 前缀）让 `askApprover` 准确标记 `auto: true` 且免写 `turn_timeout_paused`/`resumed`。

### SPEC-07 [MEDIUM] D2 `job.interaction` 三处输入/选项边界未定义（`jobEntry` 无 `ctx`、`JobResult` 无 `Kind`、`multi: true` 与空 `options` 的 `confirmation`）

- Disposition: `CORE_CORRECTIVE`（`user_visible_effect: true`）
- 证据: 设计文档 §总体方案(2)、§架构；源码 `internal/job/service.go:449-560`、`internal/job/model.go:775+`、`internal/job/interaction.go:180-182`、`internal/job/interaction_ext.go:88-107`。
- 影响: job 取消时需从 `entry.done` 派生可取消 ctx；`job.kind` 需明确来源或移除；`multi: true` 交互与无显式 `options` 的 `confirmation` 按单 `option_id` 校验会失败。
- 建议: 明确基于 `entry.done` 派生 hook ctx；明确 `job` 快照字段及 `include_internal` 过滤；跳过 `multi: true` 交互，对无显式 `options` 的 `confirmation` 自动补齐 `yes`/`no` 候选或明确跳过，落库统一取匹配项的 `Value`（空则取 `ID`）。

### SPEC-08 [MEDIUM] 协议结构体名与真实代码不符、`has_permission_hooks` 缺项目过滤、D3 总超时预算未定为硬约束

- Disposition: `CORE_CORRECTIVE`（`user_visible_effect: true`）
- 证据: 设计文档 §范围(3)、§总体方案(3)、§架构、§待确认事项；源码 `internal/httpapi/session_handler.go:254, 349, 960`、`internal/client/session_permission.go:18`、`internal/client/client.go:142`、`internal/sessionrelay/permission.go:59-61`。
- 影响: 类型名应为 `sessionView`/`client.AgentSession`、`openPermissionReq`/`client.SessionPermission`；未按 `a.ProjectKey` 过滤会拖慢无 hook 项目的终端弹窗；未固定 20s 硬总预算会导致多 hook 串联触发 30s HTTP 客户端断连。
- 建议: 校准类型名与 `session.cwd`（优先 `LastCwd`）/`suggestions[].index`（服务端补下标）；按 `a.ProjectKey` 过滤 `has_permission_hooks`；将 20s 请求级总预算写入规范硬约束并逐 hook 递减传递。

### SPEC-09 [MEDIUM] 前端既有三元逻辑误渲染 `on_error: ask` 与新裁决值；`hook-test` 需解析样本输入；漏列主手册 [decision-hooks.md](../../runbook/decision-hooks.md)

- Disposition: `CORE_CORRECTIVE`（`user_visible_effect: true`）
- 证据: 设计文档 §范围(4)(5)、§架构；源码 `web/src/views/Config.vue:1986`、`web/src/utils/eventMeta.ts:260-265`、`internal/httpapi/config_handler.go:313`、`internal/job/decision_hooks.go:595-645`、`internal/commands/tool.go:634-679`。
- 影响: `Config.vue:1986` 将 `on_error: ask` 错显为“拒绝”；`eventMeta.ts:260-265` 将 `reject`/`ask`/`shadow` 全部错显为“放行”；`TryDecisionHook` 当前不解析样本 `input`，无法离线测 `option_id`/`allow_persistent`。
- 建议: 明确改造 `Config.vue`、`eventMeta.ts`、`TryDecisionHook`（解析样本 `input` 并扩展 `DecisionTrial`）及同步 [decision-hooks.md](../../runbook/decision-hooks.md)，并统一 `config.exec.write` 描述。

### SPEC-10 [LOW] D3 高频自动放行写入 `plan_decisions` 可能挤占会话抽屉默认 `limit=10` 对话历史

- Disposition: `DEFERRED_ENHANCEMENT`（`user_visible_effect: true`）
- 证据: 设计文档 §范围(3)、§安全/数据；源码 `internal/httpapi/session_handler.go:730-750`、`web/src/components/SessionDrawer.vue:1360-1390`。
- 影响: 高频只读命令自动放行后可能占满首屏 10 条历史记录，但不破坏功能正确性。
- 建议: 列为后续增强（在抽屉侧折叠或分流自动放行记录），不阻塞本设计落地。

## 覆盖缺口与限制

- 静态只读代码核验，未执行编译/单测及宿主机真实 Claude Code `PermissionRequest` 联调。
- 未展开检查全部 `web/` i18n 键名与 `config validate` 命令探测分支。

## 结论

**`BLOCKED`** — 存在 6 条开放 `CORE_BLOCKING`（`SPEC-01` 至 `SPEC-06`），须修订设计文档至 `0.2` 闭合全部阻断项（建议一并吸收 `SPEC-07`–`SPEC-09`）后再进入第 2 轮复审。

## 剩余风险与后续

- 远程 worker 异步化 `injectInteraction` 须防与 `Finish` 帧的并发竞态。
- D3 推迟 `NotifySessionAttention` 时须保持与 `Notification(permission_prompt)` 既有去重逻辑兼容（`sessionrelay/service.go:707-709`）。
- 须补齐旧版 `gofer hook` CLI 连新版 server（无 `decide_only`）时的双向兼容回归测试。
