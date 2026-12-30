<!-- template_id: review; template_version: 1.2.0 -->
# 决策 Hook D2/D3、Shadow 试跑与交互防过期锁设计 评审（Standards/Governance）

## 评审目标与范围

- 目标: [2026-12-30-decision-hooks-d2-d3-design.md](../../design/2026-12-30-decision-hooks-d2-d3-design.md)
- 候选身份:
  - Git root: `<WP>/inhere-tools/gofer`
  - Candidate commit: `fedcb41a1fc09c4fcdc98c8057555de17197d88c`
  - Subject path: [docs/design/2026-12-30-decision-hooks-d2-d3-design.md](../../design/2026-12-30-decision-hooks-d2-d3-design.md)
  - Document revision: `0.1`
- 评审轴: `Standards/Governance`（第 1 轮全量评审，`REPORT_ONLY`）
- 评审者: 独立只读子代理 `standards-governance-reviewer`（session `89141334-41e7-4f60-a6f2-6b00830116d6`，未参与设计起草）
- 日期: 2026-12-30
- 排除项: 不执行代码编译/测试；不评审未纳入本批范围的 workflow 返工/预检与 LLM 路由；不修改被评设计文档。

## 输入与方法

1. 全量通读候选设计 [2026-12-30-decision-hooks-d2-d3-design.md](../../design/2026-12-30-decision-hooks-d2-d3-design.md)、前置基线 [2026-10-12-decision-hooks-design.md](../../design/2026-10-12-decision-hooks-design.md) 与项目规范 [AGENTS.md](../../../AGENTS.md)。
2. 逐项核查目标仓库真实源码与文件规模（实际读取清单）：
   - `internal/config/decision_hooks.go`、`internal/config/editable.go`、`internal/config/exec_write.go`、`internal/config/model.go`
   - `internal/job/decision_hooks.go`、`internal/job/interaction.go`、`internal/job/interaction_ext.go`、`internal/job/remote_interaction.go`、`internal/job/approval.go`、`internal/job/adopt.go`、`internal/job/service.go`
   - `internal/runner/acp/runner.go`、`internal/sessionrelay/permission.go`、`internal/sessionrelay/service.go`
   - `internal/jobstore/card_fingerprint.go`、`internal/jobstore/decisions.go`
   - `internal/httpapi/session_handler.go`、`internal/httpapi/session_permission_handler.go`、`internal/httpapi/interaction_handler.go`、`internal/httpapi/stale_card.go`、`internal/httpapi/respond.go`、`internal/httpapi/decision_handler.go`、`internal/httpapi/config_handler.go`、`internal/httpapi/config_exec_handler.go`、`internal/httpapi/authz_routes.go`
   - `internal/hookrelay/permission.go`、`internal/client/session.go`、`internal/client/session_permission.go`、`internal/client/client.go`、`internal/commands/tool.go`、`internal/commands/flagreset_test.go`
3. 先对全部 6 项新增机制逐一做 Scope Necessity 检验，通过后再执行 `SR1301` 安全核对、G021–G058 与 GR104/GR107–GR110/SR2002–SR2004 结构核查。

## 验收标准

- **Scope Necessity 检验**：6 项机制（D2 `job.interaction`、D3 `session.permission`、`mode: shadow/enforce`、`allow_persistent`、`has_permission_hooks` + `decide_only`、`AnswerInteractionIf`）均为核心目标必需，无过度设计。
- **SR1301 安全核对清单**：
  - 鉴权（认证与授权）：**已核对（存在阻塞项：`STD-01`、`STD-02`）** — 复用路由均受既有 `permissionCallerIsOwner`/`Require(interaction.answer)`/`config.exec.write` 保护，但 `on_error` 组合校验存在 fail-open 绕过，`mode: shadow` 未覆盖 D1。
  - 注入防护（SQL/命令参数化）：**已核对（通过）** — 复用 `runHookCommand`（argv 切片直调，不经 shell）；零新增 SQL/schema；`option_id`/`suggestion_index` 限于原始候选集。
  - 秘密不进日志/输出/仓库：**已核对（存在阻塞项：`STD-03`）** — `effectiveJobEnvDeny`、`redactHookText`、`GET /v1/config` 隐藏 `env` 与 G031 均合规，但 D3 信任客户端脱敏未在服务端入参前强制二次脱敏。
  - 入参校验：**已核对（存在阻塞项：`STD-01`、`STD-03`、`STD-04`）** — stdout 64 KiB + `DisallowUnknownFields` 延续，但缺少服务端 D3 `ToolName`/长度/会话状态守卫与 `state` 契约统一。
  - 资源归属校验（防越权访问他人资源）：**已核对（通过）** — 沿用 `Resource("session")` + `permissionCallerIsOwner` 与 `Resource("job")` + `Require(interaction.answer)` + 锁内指纹核对。
- **代码组织与结构核查**：G022 零环、G056 路由权限与 G057 零 schema 迁移合规；GR104（单文件 ≤1000 行）存在多处已超限/必超限风险（见 `STD-05`），G021/GR109/G053/G058/G046 需补充明确约束（见 `STD-05`、`STD-07`）。

## 发现

### STD-01 [HIGH] `on_error` 跨决策点校验与默认值存在两处 fail-open 安全漏洞

- Disposition: `CORE_BLOCKING`（分类：`[SECURITY]`）
- 证据: 设计文档 §1 L111、§2 L155–161、§3 L199–201；源码 `internal/config/decision_hooks.go:142-146`、`internal/job/decision_hooks.go:132-140, 331-355, 470-486`。同类穷尽：已查全 4 个决策点及 2 类 `allow_persistent` 越界点。
- 影响: `[SECURITY]` (1) 仅禁止“仅含 `job.submit`/`job.deliver`”写 `on_error: ask`，混合挂载 `[job.submit, job.interaction]` 显式写 `on_error: ask` 时 `decideSubmit`/`decideDeliver` 将 fail-open 放行；(2) 允许 D2/D3 配置 `on_error: allow`，使 hook 故障或越权返回持久化选项（被 `allow_persistent: false` 拦下）时反被自动放行，且 D2 无 `allow` 语义。
- Necessity Proof:
  - `core_acceptance`: D-02 与 SR1301 要求默认禁止自动持久化放行且故障/越界安全退回人工或拒绝。
  - `necessary_causal_chain`: 照设计 §1–§3 实施 → 混合 hook 配 `on_error: ask` 击穿 `job.submit`/`job.deliver`，或 D3 配 `on_error: allow` 在 hook 故障/越界持久化放行时反向自动批准工具调用 → 安全越权放行、核心验收失败。
  - `minimal_owner`: 设计 §1 配置校验表与 §2/§3 越界处理规则（`internal/config/decision_hooks.go`）。
  - `deletion_alternative`: `FAIL`
  - `scope_effect`: 无新增 scope，纯收紧校验矩阵。
- 建议: 任何含 `job.submit`/`job.deliver` 的 hook 禁止显式写 `on_error: ask`；任何含 `job.interaction`/`session.permission` 的 hook 禁止写 `on_error: allow`；`allow_persistent` 越界在任何配置下均不得转为自动放行。

### STD-02 [HIGH] `mode: shadow` 放行全部决策点却未定义 D1（`job.submit`/`job.deliver`）语义，导致试跑静默按 enforce 生效

- Disposition: `CORE_BLOCKING`（分类：`[BUG]`）
- 证据: 设计文档 §名词 L40、§1 L102/L110、§2 L160、§3 L201；源码 `internal/job/decision_hooks.go:316-360, 443-490`。同类穷尽：已查全 4 个决策点及 `TryDecisionHook`。
- 影响: `[BUG]` `mode: shadow` 允许配置在任意 `points` 上，但设计仅覆盖 D2/D3，未改 `decideSubmit`/`decideDeliver` 也未在配置校验拒绝 D1，导致 D1 试跑静默真实拦截/改写任务。
- Necessity Proof:
  - `core_acceptance`: 用户可见目标与名词表承诺 `mode: shadow` 只记录不改变实际执行结果。
  - `necessary_causal_chain`: 照文档实施 → 运维在 `job.submit`/`job.deliver` 或多点 hook 上配 `mode: shadow` → `decideSubmit`/`decideDeliver` 忽略 `mode` 直接拒绝提交或应用 patch → 试跑静默影响生产任务，用户可见结果错误。
  - `minimal_owner`: 设计 §1 配置校验与 `internal/job/decision_hooks.go`。
  - `deletion_alternative`: `FAIL`
  - `scope_effect`: 统一在 D1/D2/D3 全部支持 `mode: shadow`（或在配置校验明确拒绝 D1 使用 `shadow`）。
- 建议: 推荐在 `decideSubmit`/`decideDeliver` 同步支持 `mode: shadow`（记录 `job.decision_hook` `mode=shadow` 与日志，不拒绝、不改写），并确保 `shadow` 下出错也不生效。

### STD-03 [HIGH] D3 `POST /v1/sessions/{sid}/permissions` 在进入 `DecideSessionPermission` 前缺少服务端入参校验、二次脱敏与会话状态守卫

- Disposition: `CORE_BLOCKING`（分类：`[SECURITY]`）
- 证据: 设计文档 §3 L196、§架构 L226、§安全 L303；源码 `internal/sessionrelay/permission.go:192-235`、`internal/httpapi/session_permission_handler.go:88-107`。同类穷尽：已同步核查 D2 HTTP 注入交互的 `Prompt`/`Options` 上限与脱敏边界。
- 影响: `[SECURITY]` 信任客户端 `hookrelay` 已脱敏并绕过 `OpenPermission` 清洗，导致直调 HTTP API 可把明文凭据、超大 payload 注入 hook stdin，或对空 `tool_name` / `SessionHandedOff` / `SessionEnded` 会话触发 hook 执行与落库。
- Necessity Proof:
  - `core_acceptance`: SR1301（秘密不进日志/输出 + 入参校验）及设计 §安全“凭据不外泄、入参护栏”。
  - `necessary_causal_chain`: 照文档在 `handleOpenSessionPermission` 先调 `DecideSessionPermission` 而不经服务端清洗 → 直调 API 传入未脱敏凭据、超大 `suggestions` 或已接管会话 → 明文凭据进入 hook 子进程/日志或越态写入权限记录 → 违反 SR1301。
  - `minimal_owner`: 设计 §3 与 `internal/sessionrelay/permission.go`（抽离公共服务端清洗与会话准入守卫）。
  - `deletion_alternative`: `FAIL`
  - `scope_effect`: 复用既有 `OpenPermission` 清洗逻辑，不扩大范围。
- 建议: 抽离 `sessionrelay` 公共服务端入参校验/二次脱敏（`redactPermissionText` + `clip` + `maxPermissionSuggestions=4`）与会话准入守卫，在 `DecideSessionPermission` 之前强制执行；同时约定 D2 交互输入总长上限与脱敏。

### STD-04 [HIGH] D2/D3 状态枚举、原子落库与“不推通知”保证与现有代码生命周期冲突

- Disposition: `CORE_BLOCKING`（分类：`[BUG]`）
- 证据: 设计文档 §范围 2–3（L58, L63）、§关键流程 1–2（L245, L269–271）、§安全/数据 L306、§待确认事项 L325；源码 `internal/jobstore/decisions.go:20-23, 221-225`、`internal/job/approval.go:41-43`、`internal/runner/acp/runner.go:1122-1139`、`internal/hookrelay/permission.go:445`、`internal/sessionrelay/service.go:607, 777-783`。同类穷尽：已核查 D2 本地/远程与 D3 全部状态和通知触发点。
- 影响: `[BUG]` (1) `Decision.State` 实为全大写 `"OPEN"|"ANSWERED"|"EXPIRED"` 且 `InsertDecision` 写死 `answer/answered_by=NULL`，与设计小写 `"answered"`/`status=ask` 冲突；(2) D2 `approvalSink.RequestApproval` 仍无条件调 `req.OnRaised` 推 `job.permission_requested` 通知；(3) D3 `heartbeat(PermissionRequest)` 提前将 session 置为 `needs_attention` 并触发 `NotifySessionAttention`，且 `RecordHookPermission` 未恢复 `running`。
- Necessity Proof:
  - `core_acceptance`: 核心目标与 §范围 2–3 要求命中 `enforce` 时首包关闭弹窗、零通知噪声并正确归因。
  - `necessary_causal_chain`: 照文档实施 → D3 大小写失配/`NULL` 写库导致首包自动放行失效，D2 `OnRaised` 与 D3 `heartbeat` 仍持续推送审批通知且会话卡在 `needs_attention` → 核心验收失败。
  - `minimal_owner`: 设计 §范围 2–3、§架构与 §关键流程 1–2（对应 `jobstore`、`job/approval.go`、`sessionrelay`、`httpapi`）。
  - `deletion_alternative`: `FAIL`
  - `scope_effect`: 仅补齐精确状态契约与通知抑制条件，零 DB schema 变更。
- 建议: 统一使用大写 `ANSWERED`/`ASK` 并新增单语句已答写入 helper；`approvalSink` 仅在 `InteractionPending` 时调 `OnRaised`；D3 在 `has_permission_hooks` 为真时推迟 `PermissionRequest` 心跳的注意力通知至真正开卡，且 `RecordHookPermission` 维持/恢复 `SessionRunning`。

### STD-05 [MEDIUM] GR104 文件规模超限/将超限预警与拆分规划缺失，且 `handleOpenSessionPermission` 需防越界 G021

- Disposition: `CORE_CORRECTIVE`（`user_visible_effect: false`）
- 证据: 设计文档 §架构「代码组织」L216–231；源码实测行数：`internal/config/model.go`（4203）、`internal/httpapi/session_handler.go`（1585）、`internal/httpapi/authz_routes.go`（1164）、`internal/httpapi/config_handler.go`（935）、`internal/job/interaction.go`（800）、`internal/job/decision_hooks.go`（637）。
- 影响: 直接把 D2/D3 堆进 `decision_hooks.go` 会触发 GR104 error 阻断提交；把清洗/准入/总超时预算堆进 `handleOpenSessionPermission` 会偏离 G021 入口薄原则。
- 建议: 在“代码组织”明确拆分 `internal/job/decision_hooks_interaction.go` 与 `internal/job/decision_hooks_permission.go`，控制 `config_handler.go`/`session_handler.go` 增量，清洗准入下沉 `sessionrelay`、总超时预算下沉 `job.DecideSessionPermission`。

### STD-06 [MEDIUM] `409 stale_card` 响应体结构与 `errorBody` 不符，且 `sessionrelay.AnswerPermissionIf` 现状描述失实

- Disposition: `CORE_CORRECTIVE`（`user_visible_effect: true`）
- 证据: 设计文档 §4 L211–212、§关键流程 3 L287；源码 `internal/httpapi/respond.go:16-25, 62`、`internal/httpapi/stale_card.go:21-23`、`internal/sessionrelay/permission.go:318-346`、`internal/jobstore/decisions.go:316-355`。
- 影响: `writeStaleCard` 通过 `writeErrorKey` 将字段放入 `params` 而非顶层；且 `sessionrelay.AnswerPermissionIf` 当前实为锁外 `GetDecision` + 调 `AnswerDecision`（未调 `AnswerDecisionIf`），仍存在 TOCTOU 窗口且未传最新 `fingerprint`。
- 建议: 明确将 `fingerprint`/`status`/`answered_by` 放入 `errorBody.params`，并把 `sessionrelay.AnswerPermissionIf` 切换为 `s.store.AnswerDecisionIf` 原子闭环。

### STD-07 [MEDIUM] 代码类型锚点、多点配置只读视图、内部 job 过滤及项目规范条目（G058/G053/GR109/G046/`config.exec.write`）缺口

- Disposition: `CORE_CORRECTIVE`（`user_visible_effect: false`）
- 证据: 设计文档 §范围 3/5、§1、§2、§3 L182、§架构；源码 `internal/client/client.go:2848`、`internal/client/session_permission.go:19`、`internal/httpapi/config_handler.go:351-352`、`internal/config/exec_write.go:128-160`、`internal/commands/flagreset_test.go:136`。
- 影响: 符号名偏差（`client.AgentSession`/`client.SessionPermission`）、多点只读视图 `on_error` 展示口径不清、未明确 D2 `include_internal` 过滤与 `PUT /v1/config/exec/server.decision_hooks` 校验、漏记 G058（[docs/capabilities.md](../../capabilities.md)）、G053、GR109 与 G046（L182 `"caller_id": "inhere"` 应改为通用占位符 `<caller>`）。
- 建议: 修订设计时一并校准符号名、补充多点只读视图与 `include_internal` / `config.exec.write` 口径，并补齐 G058/G053/GR109/G046 约束。

## 覆盖缺口与限制

- 本轮为静态只读评审，未运行 `go test` / `go vet` / 前端 `vitest`。
- 未逐行通读 `internal/config/model.go`（4203 行，仅定点核对相关结构）及 `web/src/` 全量页面组件。

## 结论

**`BLOCKED`** — 存在 4 条开放 `CORE_BLOCKING`（`STD-01`、`STD-02`、`STD-03`、`STD-04`），须先修订设计至 `0.2` 并闭合全部阻断项及 `STD-05`–`STD-07` 后再进入下一轮复审。

## 剩余风险与后续

- 慢 D3 脚本会增加终端每次 `PermissionRequest` 的同步往返延迟，runbook 需强调 D3 规则脚本保持百毫秒级纯本地判断。
- 远程 worker 重连重发 `open` 帧时，`injectInteraction` 需对同一 `interaction.id` 做单飞去重保护。
