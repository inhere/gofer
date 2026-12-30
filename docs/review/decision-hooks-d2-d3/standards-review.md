<!-- template_id: review; template_version: 1.2.0 -->
# 决策 Hook D2/D3、Shadow 试跑与交互防过期锁设计 评审（Round 3 · Standards/Governance）

## 评审目标与范围

- 目标: [2026-12-30-decision-hooks-d2-d3-design.md](../../design/2026-12-30-decision-hooks-d2-d3-design.md)
- 候选身份:
  - Git root: `<WP>/inhere-tools/gofer`
  - 上轮 candidate commit: `ebc5cc87d25c10187fc53de75fcff197b1d56fcf`（`0.2`）
  - 本轮 candidate commit: `4ff3253431f4b633d319596e7c20a184c0fdba11`（`0.3`）
  - Subject path: [docs/design/2026-12-30-decision-hooks-d2-d3-design.md](../../design/2026-12-30-decision-hooks-d2-d3-design.md)
  - Document revision: `0.3`
- 评审轴: `Standards/Governance`（第 3 轮闭合复审，`REPORT_ONLY`，用户已明确批准续审）
- 评审者: 独立只读子代理 `standards-governance-reviewer`（session `89141334-41e7-4f60-a6f2-6b00830116d6`，未参与设计起草或修订）
- 日期: 2026-12-30
- 排除项: 静态只读闭合复审，未执行编译/单测与前端 `vitest`；不修改被评设计文档。

## 输入与方法

1. 读取 `git diff ebc5cc87..4ff32534` 与修订后 [2026-12-30-decision-hooks-d2-d3-design.md](../../design/2026-12-30-decision-hooks-d2-d3-design.md) 相关章节全文。
2. 核对 `internal/job/shutdown.go`（`Shutdown`/`Drain` 停机收尾），重核 SR1301 安全五项与 G021–G058 / GR104 / GR107–GR110（本轮实际读取清单）：
   - [docs/design/2026-12-30-decision-hooks-d2-d3-design.md](../../design/2026-12-30-decision-hooks-d2-d3-design.md)
   - `internal/job/shutdown.go`

## 验收标准

- **R2 发现逐项闭合核验**：
  - `STD-08`（`entry.inFlightHooks` `ready chan` ↔ `WaitAnswer` 握手 + `Service.hookWG` 收尾）：**CLOSED**
  - `STD-09`（`AnswerInteractionIf` 驱逐回退复用 `s.interactionSnapshot`）：**CLOSED**
- **SR1301 安全核对清单（Round 3 全部通过）**：
  - 鉴权（认证与授权）：**已核对（通过）**
  - 注入防护（SQL/命令参数化）：**已核对（通过）**
  - 秘密不进日志/输出/仓库：**已核对（通过）**
  - 入参校验：**已核对（通过）**
  - 资源归属校验（防越权访问他人资源）：**已核对（通过）**
- **结构与分层核验**：`DeferPermissionAttentionFor` 回调由 `httpapi` 注入给 `sessionrelay`，零新增包依赖、零环（G022）且保持入口薄（G021/GR104）；`acp/runner.go` `pauseTurnClock` 移入 `OnRaised` 仅在既有单向依赖内。

## 发现

无新发现（R1 与 R2 全部阻断项和纠正项均已完整闭合）。

## 覆盖缺口与限制

- 静态只读闭合复审，聚焦 `0.2..0.3` diff、R2 发现闭合与停机生命周期，未执行编译与测试。

## 结论

**`PASS`** — 候选 `0.3`（`4ff3253431f4b633d319596e7c20a184c0fdba11`）满足 Standards/Governance 轴全部安全、分层与规范要求，无开放阻断项，可进入人工设计批准 Gate。

## 剩余风险与后续

- 实施计划阶段建议将 `Service.hookWG` 复用既有 `Service.bg`（`bgGroup`）并同时监听 `s.bg.closingCh()` 与 `entry.done`，防止优雅热重启 `Shutdown(ctx)` 被在途远程 hook 拖满停机窗口。
- Runbook 与测试持续强调 D3 规则脚本保持百毫秒级纯本地判断与 `shadow` 耗时监控。
