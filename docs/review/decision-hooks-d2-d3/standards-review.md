<!-- template_id: review; template_version: 1.2.0 -->
# 决策 Hook D2/D3、Shadow 试跑与交互防过期锁设计 评审（Round 2 · Standards/Governance）

## 评审目标与范围

- 目标: [2026-12-30-decision-hooks-d2-d3-design.md](../../design/2026-12-30-decision-hooks-d2-d3-design.md)
- 候选身份:
  - Git root: `<WP>/inhere-tools/gofer`
  - 上轮 candidate commit: `fedcb41a1fc09c4fcdc98c8057555de17197d88c`（`0.1`）
  - 本轮 candidate commit: `ebc5cc87d25c10187fc53de75fcff197b1d56fcf`（`0.2`）
  - Subject path: [docs/design/2026-12-30-decision-hooks-d2-d3-design.md](../../design/2026-12-30-decision-hooks-d2-d3-design.md)
  - Document revision: `0.2`
- 评审轴: `Standards/Governance`（第 2 轮闭合复审，`REPORT_ONLY`）
- 评审者: 独立只读子代理 `standards-governance-reviewer`（session `89141334-41e7-4f60-a6f2-6b00830116d6`，未参与设计起草或修订）
- 日期: 2026-12-30
- 排除项: 静态只读复审，未执行编译/测试与前端 `vitest`；未重复通读未变动旧文件；不修改被评设计文档。

## 输入与方法

1. 读取 `git diff fedcb41a..ebc5cc87` 与修订后 [2026-12-30-decision-hooks-d2-d3-design.md](../../design/2026-12-30-decision-hooks-d2-d3-design.md) 全文。
2. 对照真实源码复核 R1 发现闭合情况及 `0.2` 新增设计细节（本轮实际读取清单）：
   - [docs/design/2026-12-30-decision-hooks-d2-d3-design.md](../../design/2026-12-30-decision-hooks-d2-d3-design.md)
   - `internal/jobstore/interactions.go`
   - `internal/job/remote_interaction.go`、`internal/job/adopt.go`、`internal/job/interaction.go`
   - `web/src/api/client.ts`

## 验收标准

- **R1 发现逐项闭合核验**：
  - `STD-01`（`on_error` 三类禁配矩阵与 `allow_persistent` 不可绕过）：**CLOSED**
  - `STD-02`（D1/D2/D3 全点 `mode: shadow`、先校验后分支、出错永不生效）：**CLOSED**
  - `STD-03`（D3 服务端 `PreparePermission` 二次脱敏/准入守卫与 D2 stdin 截断脱敏）：**CLOSED**
  - `STD-04`（大写 `ANSWERED`/`OPEN`/`ASK`、`InsertAnsweredDecision`、本地 `OnRaised` 与 D3 `DeferPermissionAttention` 通知抑制）：**CLOSED**
  - `STD-05`（GR104 拆文件与 G021 入口薄）：**CLOSED**
  - `STD-06`（`errorBody.params` 契约与 `sessionrelay.AnswerPermissionIf` 原子化）：**CLOSED**
  - `STD-07`（类型名校准、多点视图 `"default"`、`include_internal`、`config.exec.write`、G058/G053/GR109/GR110/G046）：**CLOSED**
  - 无 R1 同类问题再现。
- **SR1301 安全核对清单（Round 2 重核全部通过）**：
  - 鉴权（认证与授权）：**已核对（通过）**
  - 注入防护（SQL/命令参数化）：**已核对（通过）**
  - 秘密不进日志/输出/仓库：**已核对（通过）**
  - 入参校验：**已核对（通过）**
  - 资源归属校验（防越权访问他人资源）：**已核对（通过）**

## 发现

### STD-08 [HIGH] `0.2` 新增的远程异步 `injectInteraction` 导致既有 `WaitAnswer` 调用方必现 `ErrUnknownInteraction` 提前退出

- Disposition: `CORE_BLOCKING`（分类：`[BUG]`）
- 证据: 设计 `0.2` §3 L198–202；源码 `internal/job/remote_interaction.go:36-45`、`internal/job/adopt.go:439-448`、`internal/job/interaction.go:633-641`。
- 影响: `[BUG]` `injectInteraction` 登记 `entry.inFlightHooks[it.ID]` 后立即返回并在后台 goroutine 跑完 hook 后再写 `entry.interactions`，而 `remoteInteractionSink.Open` 与 `AdoptedJob.OnInteraction` 在 `injectInteraction` 返回 `nil` 后立刻调 `WaitAnswer`，`WaitAnswer` 命中 `findInteraction == nil` 立即以 `ErrUnknownInteraction` 退出并关闭回传通道，导致无论 hook 命中还是转人工补答，答案都无法回传 worker。
- Necessity Proof:
  - `core_acceptance`: D2 统一接入本地与远程 worker 桥接，命中自动回传答案帧、未命中转人工后同样能回传答案帧。
  - `necessary_causal_chain`: 照 `0.2` 实施异步 `injectInteraction` 而不协调 `WaitAnswer` → 远程调用方立即调 `WaitAnswer` 返回 `ErrUnknownInteraction` 并放弃监听 → 后续 hook 或人工应答永远丢失无法回传 worker → 远程 worker D2 全部交互失效。
  - `minimal_owner`: 设计 §3 远程 Worker 路径与 `internal/job/interaction.go`、`internal/job/remote_interaction.go`。
  - `deletion_alternative`: `FAIL`
  - `scope_effect`: `state`（仅 `internal/job` 内部 `inFlightHooks` 就绪通道与 `WaitAnswer` 衔接，零协议/schema 改动）。
- 建议: 令 `entry.inFlightHooks[it.ID]` 保存 `ready chan struct{}`（后台 goroutine 在同一把 `entry.mu.Lock()` 内先写 `interactionRec` 或确认 job 终态，再 `delete` 并 `close(ready)`）；`WaitAnswer` 在 `findInteraction == nil` 时检查 `entry.inFlightHooks[interactionID]`，解锁等待 `ready`/`ctx.Done()` 后再重查 `entry.interactions`。

### STD-09 [LOW] `AnswerInteractionIf` 驱逐回退引用了不存在的 `s.meta.GetInteraction(interactionID)` 签名

- Disposition: `CORE_CORRECTIVE`（`user_visible_effect: false`）
- 证据: 设计 `0.2` §5 L265；源码 `internal/jobstore/interactions.go:100, 165`（复合主键 `(job_id, id)`，仅有 `ListInteractions(jobID)`，无 `GetInteraction`）。
- 影响: 实施时需按既有方法复用或显式新增。
- 建议: 改为复用既有 `s.interactionSnapshot(jobID, interactionID)`（内部经 `s.meta.ListInteractions(jobID)` 按 `jobID` + `interactionID` 查询），或在 `internal/jobstore/interactions.go` 明确新增 `GetInteraction(jobID, interactionID)` 并在 §架构同步登记。

## 覆盖缺口与限制

- 静态只读复审，未执行 `go test` / `go vet` / `vitest`。
- 重点核查 `0.1..0.2` diff、R1 7 条闭合、SR1301 五项与新增异步机制契约。

## 结论

**`BLOCKED`** — R1 全部 7 条发现与 SR1301 五项安全核对已全部闭合，仅剩 `0.2` 新引入的 1 条 `CORE_BLOCKING`（`STD-08`），最小化补齐 `inFlightHooks` `ready chan` 与 `WaitAnswer` 衔接（顺带修正 `STD-09`）即可闭合放行。

## 剩余风险与后续

- 远程异步 hook goroutine 须在 `job.Service.Drain()`/`Shutdown()` 期间可等待退出（满足 G051 零泄漏）。
- 慢 D3 脚本会增加终端每次 `PermissionRequest` 的同步往返延迟，runbook 须强调百毫秒级纯本地规则与 `shadow` 耗时监控。
