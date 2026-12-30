<!-- template_id: review; template_version: 1.2.0 -->
# 决策 Hook D2/D3、Shadow 试跑与交互防过期锁设计 评审（Round 2 · Spec/Executability）

## 评审目标与范围

- 目标: [2026-12-30-decision-hooks-d2-d3-design.md](../../design/2026-12-30-decision-hooks-d2-d3-design.md)
- 候选身份:
  - Git root: `<WP>/inhere-tools/gofer`
  - 上轮 candidate commit: `fedcb41a1fc09c4fcdc98c8057555de17197d88c`（`0.1`）
  - 本轮 candidate commit: `ebc5cc87d25c10187fc53de75fcff197b1d56fcf`（`0.2`）
  - Subject path: [docs/design/2026-12-30-decision-hooks-d2-d3-design.md](../../design/2026-12-30-decision-hooks-d2-d3-design.md)
  - Document revision: `0.2`
- 评审轴: `Spec/Executability`（第 2 轮闭合复审，`REPORT_ONLY`）
- 评审者: 独立只读子代理 `spec-executability-reviewer`（session `e01ee8b0-6c93-4aab-aeb1-7ce074d20651`，未参与设计起草或修订）
- 日期: 2026-12-30
- 排除项: 静态只读代码核验，未执行编译/单测与宿主机 Claude Code 实测；不修改被评设计文档。

## 输入与方法

1. 读取 `git diff fedcb41a..ebc5cc87` 与修订后 [2026-12-30-decision-hooks-d2-d3-design.md](../../design/2026-12-30-decision-hooks-d2-d3-design.md) 全文。
2. 对照真实 Go 源码复核全部 R1 阻断/纠正闭合与 `0.2` 新增机制的可执行性（本轮实际读取清单）：
   - [docs/design/2026-12-30-decision-hooks-d2-d3-design.md](../../design/2026-12-30-decision-hooks-d2-d3-design.md)
   - `internal/job/remote_interaction.go`、`internal/job/adopt.go`、`internal/job/interaction.go`
   - `internal/jobstore/interactions.go`、`internal/jobstore/sessions.go`
   - `internal/runner/peerhttp/runner.go`
   - `internal/sessionrelay/service.go`、`internal/sessionrelay/permission.go`
   - `internal/httpapi/session_handler.go`

## 验收标准

- **R1 发现逐项闭合核验**：
  - `SPEC-01`（远程移出 `wshub` 读循环 + `reject` 无显式拒绝项退回 `ask`）：原问题已闭合，新增异步握手缺陷转列 `SPEC-11`
  - `SPEC-02`（D3 `DeferPermissionAttention` + `RecordHookPermission` + `MarkPermissionWaiting` + `c.Req.Context()` 取消防孤儿卡）：**CLOSED**（细节补充见 `SPEC-12`）
  - `SPEC-03`（原子 `InsertAnsweredDecision` + 大写 `ANSWERED`/`OPEN`/`ASK` + `session.permission_hook_shadow`）：**CLOSED**
  - `SPEC-04`（全 4 点 `on_error` 禁配矩阵 + 全点 `mode: shadow` 先校验后分支且出错不生效）：**CLOSED**
  - `SPEC-05`（`AnswerInteractionIf` 驱逐/终态顺序 + `AnswerPermissionIf` 原子化 + `errorBody.params` 与前端 `today.ts`）：**CLOSED**（符号小修正见 `SPEC-13`）
  - `SPEC-06`（`approvalSink` 仅 `InteractionPending` 调 `OnRaised` + `Auto: true` 透传）：**CLOSED**
  - `SPEC-07`、`SPEC-08`、`SPEC-09`：**CLOSED**；`SPEC-10`：已登记在非目标（Deferred）。

## 发现

### SPEC-11 [BLOCKER] `0.2` 新增的远程异步 `injectInteraction` 未建立 `WaitAnswer` 等待句柄即返回，导致 `WaitAnswer` 确定性报 `ErrUnknownInteraction` 并永久丢失远程应答

- Disposition: `CORE_BLOCKING`（分类：`[BUG]`）
- 证据: 设计 `0.2` §总体方案(3) L188–194、§架构表 L251；源码 `internal/job/remote_interaction.go:37-47`、`internal/job/adopt.go:439-451`、`internal/job/interaction.go:669-673`、`internal/runner/peerhttp/runner.go:313`。
- 影响: `[BUG]` `remoteInteractionSink.Open` 与 `AdoptedJob.OnInteraction` 在 `injectInteraction` 返回 `nil` 后立刻调 `WaitAnswer`，而此时异步 hook goroutine 尚未向 `entry.interactions` 写入 `rec`，`WaitAnswer` 立刻返回 `ErrUnknownInteraction` 并关闭回答通道，导致无论 hook 自动应答还是人工后续作答，答案永远不会回发给 worker / peer。
- Necessity Proof:
  - `core_acceptance`: D2 远程 worker 路径在 `enforce` 命中与未命中转人工两种情况下均须正常将答案回传 worker。
  - `necessary_causal_chain`: 照 `0.2` 实施异步 `injectInteraction` 而不协调 `WaitAnswer` → `injectInteraction` 返回时 `entry.interactions` 尚无 `rec` → 紧随调用的 `WaitAnswer` 返回 `ErrUnknownInteraction` 并退出监听 → 后续 hook 或人工应答永久丢失，worker 必然挂起至超时 → D2 远程核心功能 100% 不可用。
  - `minimal_owner`: `internal/job/interaction.go`、`internal/job/remote_interaction.go`。
  - `deletion_alternative`: `FAIL`
  - `scope_effect`: `state`（仅 `internal/job` 内部同步句柄，零协议与 schema 变动）。
- 建议: `entry.inFlightHooks` 存 `map[string]chan struct{}`，后台 goroutine 在同一把 `entry.mu.Lock()` 内先追加 `rec`（或确认 job 已终态）再 `delete` 并 `close(ready)`；`WaitAnswer` 在 `rec == nil` 时发现 `ready := entry.inFlightHooks[interactionID]` 则释放锁等待 `ready`/`ctx.Done()` 后重新查 `rec`。

### SPEC-12 [MEDIUM] D3 `DeferPermissionAttention` 需同时跳过写 `LastMessage` 并明确 `ProjectKey` 预读来源；`OpenPermission` 补发通知须防无 hook 场景重复推送

- Disposition: `CORE_CORRECTIVE`（`user_visible_effect: true`）
- 证据: 设计 `0.2` §总体方案(4) L222–230；源码 `internal/jobstore/sessions.go:854-857`、`internal/httpapi/session_handler.go:960-976`、`internal/sessionrelay/service.go:778-784`。
- 影响: `TouchAgentSession` 传空串不清空旧 `last_message`；`handleSessionHeartbeat` 调 `HeartbeatForOwner` 前尚未拿到 `a.ProjectKey`；未配置 hook 时心跳已发一次 `NotifySessionAttention`，若 `OpenPermission` 无条件再发会造成双倍通知。
- 建议: (1) `DeferPermissionAttention` 同时跳过写入本次待授权 `LastMessage`；(2) 通过 `DeferPermissionAttentionFor func(projectKey string) bool` 回调由 `Heartbeat` 在读到 session 后按 `ProjectKey` 判定；(3) `OpenPermission` 补发 `NotifySessionAttention` 复用 `service.go:779-782` 去重条件（仅当会话此前未处于同消息 `SessionNeedsAttention` 且 `WaitReason(a) != ""` 时触发）。

### SPEC-13 [LOW] 两处源码契约细节需精确对齐（`jobstore` 无 `GetInteraction`；`acp/runner.go` `pauseTurnClock` 需移入 `OnRaised`）

- Disposition: `CORE_CORRECTIVE`（`user_visible_effect: false`）
- 证据: 设计 `0.2` §总体方案(5) L235、§总体方案(3) L186；源码 `internal/jobstore/interactions.go:166`、`internal/runner/acp/runner.go:1114-1143`。
- 影响: `jobstore` 仅有 `ListInteractions(jobID)`；`pauseTurnClock("approval")` 当前位于 `RequestApproval` 调用之前，仅跳过 `OnRaised` 仍会发一对 `turn_timeout_paused`/`resumed` 事件。
- 建议: 驱逐回退改写为复用 `s.interactionSnapshot(jobID, interactionID)`（经 `ListInteractions(jobID)`）；将 `pauseTurnClock("approval")` 移入 `OnRaised` 回调并在仅当暂停过时调用 `resumeClock`。

## 覆盖缺口与限制

- 静态只读闭合复审，重点核验 `0.1..0.2` diff 与对应源码调用链，未执行编译与单测。

## 结论

**`BLOCKED`** — R1 全部 6 条阻断项与 3 条纠正项均已干净闭合，目前仅剩 `0.2` 新引入的 1 条 `CORE_BLOCKING`（`SPEC-11`），补齐 `inFlightHooks` `ready chan` 与 `WaitAnswer` 握手（并吸收 `SPEC-12`/`SPEC-13`）升至 `0.3` 即可闭合通过。

## 剩余风险与后续

- 实施 `SPEC-11` 须单测覆盖三类时序：`WaitAnswer` 先到 + hook `enforce` 唤醒、`WaitAnswer` 先到 + hook `ask` 转人工唤醒、hook 跑动期间 job 终态取消零泄漏。
- 须回归验证旧版 `gofer hook` CLI 连新版 server（开启 `session.permission` hook）时的双向兼容性。
