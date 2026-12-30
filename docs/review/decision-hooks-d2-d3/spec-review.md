<!-- template_id: review; template_version: 1.2.0 -->
# 决策 Hook D2/D3、Shadow 试跑与交互防过期锁设计 评审（Round 3 · Spec/Executability）

## 评审目标与范围

- 目标: [2026-12-30-decision-hooks-d2-d3-design.md](../../design/2026-12-30-decision-hooks-d2-d3-design.md)
- 候选身份:
  - Git root: `<WP>/inhere-tools/gofer`
  - 上轮 candidate commit: `ebc5cc87d25c10187fc53de75fcff197b1d56fcf`（`0.2`）
  - 本轮 candidate commit: `4ff3253431f4b633d319596e7c20a184c0fdba11`（`0.3`）
  - Subject path: [docs/design/2026-12-30-decision-hooks-d2-d3-design.md](../../design/2026-12-30-decision-hooks-d2-d3-design.md)
  - Document revision: `0.3`
- 评审轴: `Spec/Executability`（第 3 轮闭合复审，`REPORT_ONLY`，用户已明确批准续审）
- 评审者: 独立只读子代理 `spec-executability-reviewer`（session `e01ee8b0-6c93-4aab-aeb1-7ce074d20651`，未参与设计起草或修订）
- 日期: 2026-12-30
- 排除项: 静态只读闭合复审，未执行编译/测试与宿主机 Claude Code 实测；不修改被评设计文档。

## 输入与方法

1. 读取 `git diff ebc5cc87..4ff32534` 与修订后 [2026-12-30-decision-hooks-d2-d3-design.md](../../design/2026-12-30-decision-hooks-d2-d3-design.md) 变更涉及章节。
2. 对照真实源码核验停机与并发握手路径（本轮实际读取清单）：
   - [docs/design/2026-12-30-decision-hooks-d2-d3-design.md](../../design/2026-12-30-decision-hooks-d2-d3-design.md)
   - `internal/job/shutdown.go`
   - `internal/job/session_shutdown.go`

## 验收标准

- **R2 发现逐项闭合核验**：
  - `SPEC-11`（`entry.inFlightHooks` `ready chan` ↔ `WaitAnswer` 握手、同一锁内写入 `rec` 后 `defer delete`+`close(ready)`、job 终态/取消退出、`Service` 收尾）：**CLOSED**（覆盖 `WaitAnswer` 先到、hook 先完、重发 `open` 去重与 job 终态/取消四类并发时序，无空窗）
  - `SPEC-12`（`DeferPermissionAttentionFor` 回调按 `ProjectKey` 延迟并跳过写 `LastMessage`，`OpenPermission` 补发通知沿用去重条件防无 hook 场景双倍通知）：**CLOSED**
  - `SPEC-13`（驱逐回退复用 `s.interactionSnapshot`，`acp/runner.go` 将 `pauseTurnClock` 移入 `OnRaised` 且仅暂停过才 `resumeClock`）：**CLOSED**

## 发现

无新发现（R1 与 R2 全部阻断项和纠正项均已完整闭合）。

## 覆盖缺口与限制

- 静态只读闭合复审，聚焦 `0.2..0.3` diff、并发握手与停机生命周期，未执行编译与测试。

## 结论

**`PASS`** — 候选 `0.3`（`4ff3253431f4b633d319596e7c20a184c0fdba11`）在 Spec/Executability 轴具备完整可执行性、并发闭环与协议一致性，无阻断项，可进入人工设计批准 Gate。

## 剩余风险与后续

- 实施计划阶段建议复用既有 `Service.bg`（`bgGroup`，`internal/job/shutdown.go:24-75`）替代裸 `sync.WaitGroup`，并同时监听 `entry.done` 与 `s.bg.closingCh()` 保障热重启停机不阻塞。
- 实施时在 `internal/job/remote_interaction_test.go` 重点覆盖三类并发握手单测（`WaitAnswer` 先阻塞 + hook 命中、`WaitAnswer` 先阻塞 + hook 退回人工、运行中 job 取消/`Finish`/`Drain` 零泄漏），并回归验证旧版 `gofer hook` CLI 与去重联调。
