<!-- template_id: design; template_version: 1.2.0 -->
# 决策 Hook D2/D3（ACP 交互与终端会话授权自动应答）、Shadow 试跑与交互防过期锁 设计

> 状态：Draft 0.3 / 待人工设计批准
> issue：`gofer-t28g`（主项）；关联 `gofer-ds7i`（交互卡与终端权限卡原子防过期锁）、`gofer-8jqg`（借鉴 `shadow` 试跑模式）；前置设计：[2026-10-12-decision-hooks-design.md](2026-10-12-decision-hooks-design.md)（D1 已随 v0.149.0 落地）
> 思考模式：`RIGOROUS` · `expansion_policy=DEFER_OR_REQUEST`
> 核心目标：在 `inhere-tools/gofer` 中补齐决策 hook 的 **D2（`job.interaction`）** 与 **D3（`session.permission`）** 两个同步裁决点，并配套全点统一的 `mode: shadow/enforce` 试跑、`allow_persistent` 持久化放行护栏与交互/权限卡原子防过期锁（消除 `AnswerInteraction` 与 `AnswerPermissionIf` 的 TOCTOU 竞态），让高频安全工具审批可由运维脚本在 server 侧安全自动放行或拒绝，其余照常交回人工。
> scope freeze：仅覆盖 `inhere-tools/gofer` 单仓库；不改 DB schema；不接入模型/LLM 路由（`gofer-9dbh`/`gofer-8jqg` 继续挂起）；不处理 `AskUserQuestion`、自由文本 `question` 与多选 `multi: true` 自动作答，不自动批 job/验收；不并入 workflow 返工/预检（`gofer-5hdh`/`gofer-psf5` 归下一批）。
> review budget：因触及权限自动放行安全边界，按 `SR1409` 归为 **Full 暴露度**（不降级至本机工具档）；按 ledger 2.2.0 规则，每轮须对应开放 `CORE_BLOCKING`，第 3 轮起需用户逐轮批准，最多 8 轮。停止条件：出现未决安全边界分叉、需改动 DB schema 或越出非目标时立即停止。

## 修订记录

| 版本 | 日期 | 作者 | 摘要 |
|---|---|---|---|
| 0.1 | 2026-12-30 | Antigravity | 初稿：收敛 Q1–Q3 取舍，补齐决策 hook D2/D3、`mode: shadow/enforce`、`allow_persistent` 护栏与 `AnswerInteractionIf` 原子防过期锁 |
| 0.2 | 2026-12-30 | Antigravity | 闭合 R1 全部阻断与纠正项（按类自查覆盖全 4 决策点 `on_error`/`shadow` 矩阵、全入口脱敏与准入、本地/远程通知与状态恢复、落库与 `409 stale_card` 契约、GR104 拆分及前端展示）：收紧 `on_error` 禁配矩阵；D1/D2/D3 统一支持 `mode: shadow` 且先校验再分支、出错永不生效；D3 服务端强制二次脱敏/会话准入/延迟心跳通知/原子 `InsertAnsweredDecision`/大写 `ANSWERED`/`ASK`/20s 硬预算/取消防孤儿卡；D2 远程异步移出 `wshub` 读循环且无显式拒绝项退回 `ask`、本地跳过 `OnRaised` 并标 `auto: true`；修正 `AnswerInteractionIf` 驱逐/终态顺序、`sessionrelay.AnswerPermissionIf` 原子化与 `errorBody.params` 契约；按 GR104 拆文件并补全前端与文档清单 |
| 0.3 | 2026-12-30 | Antigravity | 闭合 R2 `STD-08`/`SPEC-11` 及纠正项 `STD-09`/`SPEC-12`/`SPEC-13`（按类自查覆盖远程交互等待句柄与关闭收尾、心跳延迟去重与 `LastMessage` 写入、驱逐回退读法与 ACP 时钟事件）：明确 `entry.inFlightHooks` 保存 `ready chan struct{}` 与 `WaitAnswer` 握手及 `Service.Drain`/`Shutdown` 等待（G051）；D3 心跳改用 `DeferPermissionAttentionFor` 回调按 `ProjectKey` 延迟且跳过写 `LastMessage`，`OpenPermission` 补发通知沿用去重条件；`AnswerInteractionIf` 驱逐回退复用 `s.interactionSnapshot`；`acp/runner.go` 将 `pauseTurnClock` 移入 `OnRaised` |

> 仅语义变化递增版本；纯 identity/provenance/元数据纠正沿用原版本，并在 Git/进度记录中留痕。

## 背景与目标

### 背景

1. [AUTO-04b 决策 hook 设计](2026-10-12-decision-hooks-design.md) 已在 D1（v0.149.0）落地了 `job.submit` 与 `job.deliver` 两个裁决点，但实际日常使用中最高频打断人的是**工具权限请求与交互确认**——包括托管 ACP 会话的 `session/request_permission`（D2）与终端会话的 Claude Code `PermissionRequest`（D3）。
2. 此前盘点生产待答数据（见 [待答问题的判定建议设计](2026-12-07-decision-suggest-design.md)）发现几乎全部高频待答都来自终端权限与交互，而大量只读检查（如 `git status`、`go test`）或明确禁令（如 `rm -rf`、`git push --force`）完全可以通过确定性规则脚本自动裁决，无需每次弹窗打扰人。
3. 直接开启自动放行存在两类现实风险：
   - **规则误判风险**：运维在规则上线初期需要“先看会怎么判、再真正生效”的观察期；
   - **并发与过期卡片风险**：当 hook 自动应答（或多端并发操作）已关闭一张交互/权限卡时，Web 端已打开的旧卡片点击必须原子拒绝并清晰展示已被哪个 hook 处理，而现有 `handleAnswerInteraction` 与 `sessionrelay.AnswerPermissionIf` 的 `expect` 校验均在锁/原子更新之外，存在 TOCTOU 窗口。

### 用户可见目标

- 运维可在 `server.decision_hooks` 中配置 `job.interaction` 与 `session.permission` 规则脚本，且**全部 4 个决策点**（D1/D2/D3）均支持先以 `mode: shadow` 试跑观察事件/审计与日志，再切换 `mode: enforce` 实际生效；
- 默认阻断自动勾选持久化放行（如 ACP `allow_always` 类选项或终端 `always:<i>`），除非该 hook 显式开启 `allow_persistent: true`，且该护栏绝不可被错误回退路径绕过；
- 终端会话无论是否开启 Web 中继，只要当前项目配置了 `session.permission` hook，权限弹窗先经 hub 裁决：命中即自动放行/拒绝、写入已答审计并直接关闭弹窗（零待答通知噪声），未命中或出错（默认 `on_error: ask`）则无缝退回现有 Web 卡或终端原生弹窗；
- 控制台交互/权限卡与事件时间线准确区分 `allow`/`deny`/`answer`/`reject`/`ask` 与 `shadow` 试跑，显示「由决策 hook `<name>` 放行/拒绝」归因；旧卡片误点原子拦截并返回 `409 stale_card`（在 `errorBody.params` 携带 `fingerprint`/`status`/`answered_by` 供前端提示）；
- `gofer tool hook-test` 支持离线解析样本 JSON 自测 `job.interaction` 与 `session.permission`（含 `option_id`/`suggestion_index`/`allow_persistent` 校验）。

## 名词

- **决策点（Decision Point）**：server 在同步请求路径上调用 `server.decision_hooks` 的位置；本设计在既有 `job.submit`、`job.deliver`（D1）基础上新增 `job.interaction`（D2）与 `session.permission`（D3）。
- **Shadow 模式（`mode: shadow`）**：完整运行 hook 并执行输出解析与 `allow_persistent` 护栏校验，记录「若生效将作何裁决或何处出错」的事件/审计/日志，但**无论返回何种裁决或发生何种错误（即便 `on_error: deny`），均不改变实际执行结果、不短路**。
- **Enforce 模式（`mode: enforce`，默认）**：按 hook 裁决实际执行阻断/改写/自动应答/放行/拒绝。
- **持久化放行项（Persistent Allow）**：会永久/跨轮次扩大 agent 权限的选项——ACP `InteractionOption.Kind == "allow_always"`，或终端权限应答 `always:<i>`（携带非空 `suggestion_index`）。
- **卡片指纹（Card Fingerprint / `expect`）**：控制面在「等我」/详情视图下发的乐观锁标记（见 [http-api.md](../reference/http-api.md)），提交作答时带回 `expect`，状态已变时返回 `409 stale_card`（参数位于 `errorBody.params`）。

## 范围与非目标

### 范围（受影响项目：仅 `inhere-tools/gofer`）

1. **配置与校验（`internal/config`）**：
   - `server.decision_hooks[]` 新增支持 `points`：`job.interaction`、`session.permission`；
   - 新增可选字段：`mode`（`enforce` 默认 | `shadow`）、`allow_persistent`（`bool`，默认 `false`），均带 `yaml`/`json` 标签并纳入 `PUT /v1/config/exec/server.decision_hooks`（`internal/config/exec_write.go`）与 `gofer config validate` 校验；
   - `on_error` 严格按决策点矩阵校验：含 D1（`job.submit`/`job.deliver`）禁显式 `ask`；含 D2/D3（`job.interaction`/`session.permission`）禁 `allow`；留空时由 `EffectiveOnErrorFor(point)` 按点取默认（D1=`deny`，D2/D3=`ask`）；
   - `timeout_sec` 校验：默认 `5` 秒；含 `session.permission` 上限收紧为 `15` 秒，其余上限维持 `30` 秒。
2. **D1/D2 `shadow` 统一与 D2 `job.interaction` 裁决（`internal/job`、`internal/runner/acp`）**：
   - D1（`decideSubmit`、`decideDeliver`）同步支持 `mode: shadow`（记录 `job.decision_hook` `mode=shadow` + 日志，不拒绝、不应用 patch、出错不生效）；
   - D2 统一接入本地（`CreateInteraction`）与远程 worker 桥接（`injectInteraction`）：本地在 `entry.mu` 锁外执行；远程**异步移出 `wshub` 单连接读循环**（`entry.inFlightHooks` 存 `ready chan struct{}` 与 `WaitAnswer` 握手 + 单飞去重 + 绑定 `entry.done` 取消上下文与 `Service.hookWG` 关闭等待）；
   - 仅处理 `type` 为 `permission`、`choice`（且 `!Multi`）、`confirmation`（明确跳过自由文本 `question` 与多选 `multi: true`）；遵守 `include_internal`（传 `hiddenJobTag(snap.Tags)`）；输入受 64 KiB 上限与脱敏约束；
   - 支持返回 `answer`（带 `option_id`）、`reject`（带 `reason`）、`ask`；默认拒绝选中 `Kind == "allow_always"` 除非 `allow_persistent: true`；`reject` 仅映射非持久化拒绝选项（如 `reject_once` 或 `confirmation` 的 `no`），无显式非持久化拒绝项时退回 `ask` 交人（绝不静默落 `cancelled`）；
   - 命中 `enforce` 自动应答时直接以 `status="answered"`、`answered_by="hook:<name>"` 落库并记录 `job.decision_hook` 事件，不置 `pending_interaction`、不推通知；本地 `approvalSink.RequestApproval` 仅在 `it.Status == InteractionPending` 时调 `req.OnRaised`，并向 `acp/runner.go` 透传 `Auto: true`。
3. **D3 `session.permission` 同步裁决（`internal/jobstore`、`internal/job`、`internal/sessionrelay`、`internal/httpapi`、`internal/client`、`internal/hookrelay`）**：
   - `httpapi.sessionView` / `client.AgentSession` 增量返回 `has_permission_hooks: bool`（按 `a.ProjectKey` 过滤：`cfg.DecisionHooksFor(DecisionPointSessionPermission, a.ProjectKey, false)`，未命中项目的终端零额外开销）；
   - `httpapi.openPermissionReq` / `client.SessionPermission` 增量支持 `decide_only: bool`（人在终端前、未进 Web 中继时仅做 hook 裁决）；
   - 当会话项目启用了 `session.permission` hook 时，`sessionrelay.Heartbeat`（经 `DeferPermissionAttentionFor` 按 `ProjectKey` 判定）对 `EventPermissionRequest` 延迟注意力状态切换、跳过写待授权 `LastMessage` 并抑制 `NotifySessionAttention`，消除命中自动放行前的提前推送与文案残留；
   - 仅对工具权限请求（`len(Questions) == 0`）运行 hook；进入 `DecideSessionPermission` 前**强制**在服务端执行公共清洗与准入守卫（`ToolName` 非空、`redactPermissionText` 二次脱敏、长度截断、`maxPermissionSuggestions=4` 裁剪、拒绝 `SessionHandedOff`/`SessionEnded`）；多 hook 串联共享 **20s 硬总预算**（严格低于 `client.Client` 默认 30s HTTP 超时）并绑定 `c.Req.Context()`；
   - 命中 `enforce` 的 `allow`/`deny`/`always:<i>` 时，经 `jobstore.InsertAnsweredDecision` 单语句原子落库（`state="ANSWERED"`, `answered_by="hook:<name>"`，零瞬态 `OPEN` 行、零 schema 变更），`RecordHookPermission` 维持/恢复 `SessionRunning` 并记审计，首包返回 `state: "ANSWERED"` 供 `hookrelay` 立即输出 `PermissionJSON` 关闭弹窗；
   - 未命中（`ask`/`shadow`/error）时先检查 `c.Req.Context().Err() != nil` 防终端取消后建孤儿卡：`decide_only=true` 置 `SessionNeedsAttention`（不推通知，保留 `Notification(permission_prompt)` 去重）并返回 `state: "ASK"` 留给终端弹窗；`decide_only=false` 调 `OpenPermission` 开 `state: "OPEN"` Web 卡并沿用去重条件触发一次 `NotifySessionAttention`（防无 hook 场景双倍推送）；`shadow` 独立记录审计事件 `session.permission_hook_shadow`。
4. **交互卡与终端权限卡原子防过期锁及前端展示（`internal/job`、`internal/sessionrelay`、`internal/httpapi`、`internal/i18n`、`web/`）**：
   - `internal/job` 新增 `AnswerInteractionIf(jobID, interactionID, answer, by, expect string)`：在 `entry == nil && expect != ""` 时回退查 DB 交互指纹返回 `ErrStaleCard`（保持既有回归测试全绿）；在 `entry.mu.Lock()` 内**先核对 `expect` 再判 `IsTerminal`**，闭合 TOCTOU；
   - `internal/sessionrelay.AnswerPermissionIf` 同步切换至原子 `s.store.AnswerDecisionIf` 并回传当前快照的真实 `fingerprint`/`status`/`answered_by`；
   - `writeStaleCard` 通过 `writeErrorKey` 将 `fingerprint`/`status`/`answered_by` 写入 `errorBody.params`，同步 `err.ini`、`web/src/i18n/pages/errors.ts` 与 `web/src/store/today.ts`（消费 `errParams`）；
   - 更新 `web/src/views/Config.vue`（`on_error` 三态 `allow`/`deny`/`ask`/`default`、`mode`、`allow_persistent`）与 `web/src/utils/eventMeta.ts`（正确渲染 `job.decision_hook` 的 `answer`/`reject`/`ask`/`shadow`）。
5. **离线自测与文档/Skill 同步**：
   - `TryDecisionHook`（`internal/job`）与 `gofer tool hook-test`（`internal/commands`）支持解析 `--point job.interaction` / `--point session.permission` 样本 JSON，离线校验 `option_id`/`suggestion_index`/`allow_persistent` 并返回 `mode`/`would_decide`；
   - 同步 [docs/runbook/decision-hooks.md](../runbook/decision-hooks.md)、[docs/reference/http-api.md](../reference/http-api.md)、[docs/runbook/im-notification.md](../runbook/im-notification.md)、[docs/capabilities.md](../capabilities.md)（G058）、[skills/gofer-usage/references/server-config.md](../../skills/gofer-usage/references/server-config.md)、`config/gofer.example.yaml`、`CHANGELOG.md`（未发布）。

### 非目标（Deferred）

- 不改 SQLite schema（复用现有 `interactions.answered_by`、`plan_decisions.answered_by`、`job_events` 与 `audit_events`）；
- 不允许 `job.interaction` hook 回答自由文本 `question` 或 `multi: true` 多选交互，也不允许 `session.permission` hook 回答 `AskUserQuestion`；
- 不自动批准待批 job（`awaiting_approval`）或自动通过人工验收（`needs_review`）；
- 不在 gofer 内置 LLM/模型调用；
- 不包含 workflow 返工与模板预检（`gofer-5hdh`、`gofer-psf5` 及 `gofer-ds7i` 的返工轮次部分留待下一批）；
- 不重启已挂起的 `gofer-9dbh` 与 `gofer-8jqg`；
- **延后增强（R1 `SPEC-10`）**：D3 高频自动放行写入 `plan_decisions` 可能占满会话抽屉默认 `limit=10` 历史记录，留待后续在抽屉层做折叠/分流展示。

## 已确认事实与规范

- **前置设计基线**：[2026-10-12-decision-hooks-design.md](2026-10-12-decision-hooks-design.md) 已确定 `server.decision_hooks` 拒绝普通 `config.write`（仅配置文件或高危 `config.exec.write` 可写）、不经 shell、环境变量经 `effectiveJobEnvDeny` 清洗、stdout 上限 64 KiB + `DisallowUnknownFields` 严格解析、stderr 脱敏后记日志。
- **既有代码锚点**：
  - 配置：`internal/config/decision_hooks.go`（180L）、`internal/config/editable.go`、`internal/config/exec_write.go`；
  - 执行器与交互：`internal/job/decision_hooks.go`（637L）、`internal/job/interaction.go`（800L）、`internal/job/remote_interaction.go`（140L）、`internal/job/approval.go`（111L）、`internal/runner/acp/runner.go`；
  - 终端权限与存储：`internal/jobstore/decisions.go`（`DecisionOpen="OPEN"` / `DecisionAnswered="ANSWERED"` / `AnswerDecisionIf`）、`internal/sessionrelay/service.go`（`EventPermissionRequest` 心跳通知与 `Notification(permission_prompt)` 去重）、`internal/sessionrelay/permission.go`（`OpenPermission`、`AnswerPermissionIf`）、`internal/hookrelay/permission.go`、`internal/client/client.go`（`AgentSession`、30s 默认超时）、`internal/client/session_permission.go`（`SessionPermission`）；
  - HTTP 与前端：`internal/httpapi/session_handler.go`（1585L）、`internal/httpapi/session_permission_handler.go`（153L）、`internal/httpapi/interaction_handler.go`（246L）、`internal/httpapi/stale_card.go`（`writeStaleCard` → `errorBody.params`）、`internal/httpapi/config_handler.go`（935L）、`web/src/store/today.ts`、`web/src/views/Config.vue`、`web/src/utils/eventMeta.ts`。
- **适用规范**：[AGENTS.md](../../AGENTS.md) 中的 G021–G024（单向分层、入口薄、零环）、G031（无私有信息）、G032（增量可选协议字段）、G045/G046（通用平台视角同步 skill，示例禁用个人账号名，统一用 `<caller>`）、G053（全局 `*Opts` 登记 `internal/commands/flagreset_test.go`）、G056（路由权限登记）、G057（无破坏性 schema 变更）、G058（发版同步 [docs/capabilities.md](../capabilities.md)）；中央规范 `SR1301`、`SR1409`、`GR104`（单 Go 文件 ≤1000 行）、`GR107`–`GR110`（入口薄、不吞写/审计错误、CLI 真实分发测试）、`SR2002`（`goutil/x/assert`）。

## 总体方案

### 1. 配置扩展与严格校验矩阵（`server.decision_hooks`）

```yaml
server:
  decision_hooks:
    - name: auto-readonly-perm
      points: [job.interaction, session.permission]
      command: ["python3", "/opt/ops/perm_policy.py"]
      projects: [demo]
      mode: shadow              # 可选：enforce（默认）| shadow（全点支持，只记录永不生效）
      allow_persistent: false   # 可选：默认 false，禁止自动选择 allow_always / always:<i>
      timeout_sec: 5            # 默认 5；含 session.permission 上限 15，其余上限 30
      on_error: ask             # 按点校验矩阵见下表
      enabled: true
```

#### `on_error` 合法矩阵（配置加载、`gofer config validate`、`PUT /v1/config/exec/server.decision_hooks` 统一强制）

| hook 所含 `points` 组合 | 允许的 `on_error` 值 | 留空 `""` 时由 `EffectiveOnErrorFor(point)` 解析的默认值 |
|---|---|---|
| 仅 D1（`job.submit` / `job.deliver`） | `""`、`deny`、`allow`（**禁止 `ask`**） | `deny` |
| 仅 D2/D3（`job.interaction` / `session.permission`） | `""`、`ask`、`deny`（**禁止 `allow`**） | `ask` |
| 混合 D1 + D2/D3 | `""`、`deny`（**禁止 `ask` 与 `allow`**） | D1 取 `deny`；D2/D3 取 `ask` |

- `mode` 仅允许 `""`（默认 `enforce`）、`"enforce"`、`"shadow"`，**D1/D2/D3 全部支持**。
- 含 `session.permission` 的 hook，`timeout_sec` 上限 `15` 秒（默认 `5` 秒）；其余上限 `30` 秒。
- `allow_persistent: false` 触发越界拦截时，按当前点的 `EffectiveOnErrorFor(point)` 处理；因 D2/D3 禁止 `on_error: allow`，越界拦截**永远只可能是 `ask`（默认）或 `deny`，绝不可转为自动放行**。
- 只读视图（`GET /v1/config`）：新增返回 `mode` 与 `allow_persistent`（仍不暴露 `env` 值）；若某 hook 混合挂载 D1 + D2/D3 且未显式配置 `on_error`，视图返回 `"default"`（前端明确展示「按决策点默认：提交拒绝 / 交互交人」），单类决策点按 `EffectiveOnErrorFor` 展示实际默认值（不再错把 D2/D3 默认显示为 `deny`）。

### 2. 全点统一的 `mode: shadow` 执行顺序

所有 4 个决策点均严格遵循**“执行 → 校验 → 护栏 → 分支 `shadow`”**顺序：
1. 执行 hook 子进程（argv 直调，环境变量脱敏，stdout 限 64 KiB + `DisallowUnknownFields` 严格解析）；
2. 执行该点合法裁决与 `allow_persistent` 护栏校验；
3. **若 `hook.Mode == "shadow"`**：
   - 无论合法产出（`deny`/`patch`/`answer`/`reject`/`allow`/`ask`）还是运行/解析/越界错误（**即使同时配置了 `on_error: deny`**），均**只记录**事件/审计（含 `mode: "shadow"`, `would_decide`, `error`）与 `slog.Info`，**绝不拦截、绝不改写、绝不自动应答、绝不短路**，继续执行后续 hook；
4. 若 `hook.Mode == "enforce"`：按各点语义生效或按 `EffectiveOnErrorFor(point)` 处理错误。

### 3. D2（`job.interaction`）协议、选项规则与本地/远程执行边界

#### stdin JSON（`version: 1`）

```json
{
  "version": 1,
  "point": "job.interaction",
  "hook": "auto-readonly-perm",
  "mode": "enforce",
  "project": "demo",
  "job": {
    "id": "job-2612300930-a1b2c3",
    "agent": "claude-acp",
    "runner": "local",
    "title": "运行测试",
    "tags": ["ci"]
  },
  "interaction": {
    "id": "int-1234",
    "type": "permission",
    "prompt": "Allow Bash: go test ./...?",
    "policy_hint": "ask: kind=execute",
    "options": [
      {"id": "allow_once", "value": "allow_once", "label": "Allow once", "kind": "allow_once"},
      {"id": "allow_always", "value": "allow_always", "label": "Always allow", "kind": "allow_always"},
      {"id": "reject_once", "value": "reject_once", "label": "Reject", "kind": "reject_once"}
    ],
    "tool_call": {
      "id": "tc-1",
      "kind": "execute",
      "title": "Bash",
      "locations": ["internal/job"],
      "raw_input_summary": "{\"command\":\"go test ./...\"}"
    }
  }
}
```

> 说明：
> - `job` 字段全部来自真实 `JobResult` 快照，并传 `hiddenJobTag(snap.Tags)` 给 `DecisionHooksFor` 遵守 `include_internal`；
> - 跳过 `type == "question"` 与 `multi == true` 的多选 `choice`；对无显式 `options` 的 `confirmation` 交互，向 hook 暴露默认候选 `[{id:"yes",value:"yes",label:"Yes"},{id:"no",value:"no",label:"No"}]`；
> - 进入 hook stdin 前对 `prompt`、`options` 与 `raw_input_summary` 执行 `redactHookText` 脱敏与 64 KiB 总长截断，覆盖 HTTP 注入交互路径。

#### stdout JSON（退出码为 0，`DisallowUnknownFields`）

- `{"decision": "ask", "reason": "..."}`：本 hook 不拍板，继续后续 hook。
- `{"decision": "answer", "option_id": "allow_once", "reason": "..."}`：
  1. `option_id` 必须精确匹配 `interaction.options` 中某项的 `id` 或 `value`；落库答案统一取命中项的规范 `Value`（空则取 `ID`）；
  2. 若命中项 `kind == "allow_always"` 且 `!hook.AllowPersistent`，判为越界输出，按 `EffectiveOnErrorFor("job.interaction")` 处理（`ask` 或 `deny`，在 `shadow` 下仅记录不生效）。
- `{"decision": "reject", "reason": "..."}`：
  - 优先匹配 `options` 中第一个 `kind == "reject_once"`（**绝不自动选择 `reject_always`**）；对 `confirmation` 匹配 `"no"`；
  - 若不存在任何显式非持久化拒绝选项（例如无拒绝项的 `choice` 或缺少 `reject_once` 的远程 `permission`）：**退回 `ask` 交人**（记录事件/日志原因），**绝不静默落 `cancelled`**（防止远程 worker 收不到取消帧而在超时后触发 `on_timeout: allow` 反向放行）。

#### 执行上下文与本地/远程差异

- **取消上下文**：由 `entry.done` 派生可取消 `context.Context`（`entry.done` 关闭即取消子 ctx，立刻终止在途 hook 进程树）。
- **本地路径（`CreateInteraction` + `approvalSink`）**：
  - 在 `entry.mu` 锁外执行 `decideInteraction`；`enforce` 命中时直接以 `Status = InteractionAnswered`、`AnsweredBy = "hook:<name>"`、`AnsweredAt = now` 落库并关闭 `answered` 通道，不置 `StatusPendingInteraction`、不发 `EventInteractionCreated`；
  - `approvalSink.RequestApproval` 仅在 `it.Status == InteractionPending` 时调用 `req.OnRaised(it.ID)`；`acp/runner.go` 将 `pauseTurnClock("approval")` 移入 `OnRaised` 回调内（并在 `RequestApproval` 返回后仅当暂停过才调用 `resumeClock`），彻底抑制 `job.permission_requested` 通知与无意义的 `turn_timeout_paused`/`resumed`；`runner.ApprovalOutcome` 透传 `Auto: strings.HasPrefix(ans.AnsweredBy, "hook:")`，供 `acp/runner.go` 在 `acp.jsonl` 与统计中准确记录 `auto: true`。
- **远程 Worker 路径（`injectInteraction` ↔ `WaitAnswer` 异步握手）**：
  - `wshub` 读循环调用的 `injectInteraction` **绝不同步跑 hook**（避免阻塞单连接读循环与 45s `ReadDeadline`）；
  - 当该项目存在启用的 `job.interaction` hook 且交互属于可裁决类型时，`injectInteraction` 在 `entry.mu.Lock()` 内先检查 `findInteraction` 与 `entry.inFlightHooks[it.ID]`（幂等去重，防重连重发 `open` 帧跑两次），不存在时登记 `ready := make(chan struct{})` 到 `entry.inFlightHooks[it.ID]`（类型为 `map[string]chan struct{}`）并登记至 `Service.hookWG`（供 `Drain`/`Shutdown` 等待退出，遵守 G051），解锁立即返回，并在独立 goroutine 中以 `entry.done` 派生 ctx 执行 `decideInteraction`：
    - 后台 goroutine 结束时在**同一把 `entry.mu.Lock()` 内**执行：① 若 job 尚未终态，写入 `interactionRec`（`enforce` 命中为已答且关闭 `answered` chan；未命中为 `pending` 并置 `StatusPendingInteraction` + `pauseStall`）；② 无论命中、未命中还是 job 已终态/取消，均通过 `defer` 保证 `delete(entry.inFlightHooks, it.ID)` 并 `close(ready)`，随后释放锁并在锁外持久化/发事件（命中仅记 `job.decision_hook` 不推通知；未命中执行 `UpsertInteraction` + `recordInteractionCreatedOnce`）；
    - **`WaitAnswer` 握手**：`WaitAnswer(ctx, jobID, interactionID)` 在 `entry.mu.Lock()` 内查 `findInteraction(entry.interactions, interactionID)` 为 `nil` 时，检查 `ready := entry.inFlightHooks[interactionID]`；若 `ready != nil`，释放锁等待 `select { case <-ready: case <-ctx.Done(): return Interaction{}, ctx.Err() }`，待 `ready` 关闭后重新加锁重查 `findInteraction`（命中即刻返回答案帧，未命中转入等待人工应答，job 已终态则按终态/未知错误退出；未决 hook 绝不暴露给 `GetInteractions`/`hasPendingInteraction`）。

### 4. D3（`session.permission`）协议、服务端护栏与通知协调

#### 心跳与请求协议（增量可选字段，G032 向后兼容）

- `POST /v1/sessions/{sid}/heartbeat` 响应（`httpapi.sessionView` / `client.AgentSession`）：新增可选字段 `has_permission_hooks: bool`，服务端按 `len(cfg.DecisionHooksFor(DecisionPointSessionPermission, a.ProjectKey, false)) > 0` 计算。
- `POST /v1/sessions/{sid}/permissions` 请求（`httpapi.openPermissionReq` / `client.SessionPermission`）：新增可选字段 `decide_only: bool`。
- 响应契约（统一大写 `state`，与 `jobstore.DecisionState` 及既有 `client.Decision` 一致）：
  - `enforce` 命中：`200` `decisionView`，`state: "ANSWERED"`、`answer: "allow" | "deny" | "deny:<reason>" | "always:<i>"`、`answered_by: "hook:<name>"`；
  - `decide_only: true` 未命中：`200` `{"state": "ASK"}`（`hookrelay` 识别后空 stdout 正常退出，保留终端原生弹窗）；
  - `decide_only: false` 未命中：`200` `decisionView`，`state: "OPEN"`（`hookrelay` 写 pending marker 并长轮询，同既有逻辑）。

#### 服务端清洗、准入守卫与硬超时预算

1. `handleOpenSessionPermission` 先完成 `relayReady` 与 `permissionCallerIsOwner` 鉴权，随后调用 `sessionrelay.PreparePermission(sid, in)`：校验 `ToolName` 非空、对 `ToolName`/`Summary`/`Input`/`Suggestions[].Label` 执行服务端 `redactPermissionText` 二次脱敏与长度截断、将 `Suggestions` 裁剪至 `maxPermissionSuggestions=4`，并校验会话存在且非 `SessionHandedOff`/`SessionEnded`。
2. `job.DecideSessionPermission(ctx, req)` 接收已清洗数据（`session.cwd` 优先 `LastCwd` 否则 `Cwd`；`permission.suggestions[].index` 由服务端按数组下标补齐），绑定 HTTP 请求 `c.Req.Context()` 并施加 **20s 硬总预算**（严格低于 `client.Client` 默认 30s HTTP 超时），按剩余预算逐个串行调用 hook。

#### stdin JSON（`version: 1`）

```json
{
  "version": 1,
  "point": "session.permission",
  "hook": "auto-readonly-perm",
  "mode": "enforce",
  "project": "demo",
  "session": {
    "id": "sess-abc",
    "agent": "claude",
    "cwd": "/path/to/repo",
    "caller_id": "<caller>"
  },
  "permission": {
    "kind": "permission",
    "tool_name": "Bash",
    "summary": "Bash `git status`",
    "input": "{\"command\":\"git status\"}",
    "suggestions": [
      {"index": 0, "label": "Allow Bash(git status) in session"}
    ]
  }
}
```

#### stdout JSON（退出码为 0，`DisallowUnknownFields`）

- `{"decision": "ask", "reason": "..."}`：不自动裁决，继续下一 hook 或退回人工。
- `{"decision": "allow", "reason": "...", "suggestion_index": null}`：单次放行（`"allow"`）；若提供非空整数 `0 <= i < len(suggestions)`，映射为 `"always:<i>"`，但**必须** `hook.AllowPersistent == true`，否则判越界输出按 `EffectiveOnErrorFor("session.permission")`（仅允许 `ask`/`deny`）处理。
- `{"decision": "deny", "reason": "..."}`：拒绝（`"deny"` 或经脱敏与 `maxPermissionDenyMessage` 截断的 `"deny:<reason>"`）。

#### 延迟通知、原子落库与取消防孤儿卡

- **延迟心跳通知**：`httpapi/session_handler.go` 向 `sessionrelay.HeartbeatForOwner` / `Heartbeat` 传入回调 `DeferPermissionAttentionFor func(projectKey string) bool`（绑定 `s.jobs.HasPermissionHooks`）。当 `Event == EventPermissionRequest` 且读取会话后 `DeferPermissionAttentionFor(a.ProjectKey)` 为真时，本次心跳**不**抢先置 `SessionNeedsAttention`、**不**触发 `NotifySessionAttention`，并且**跳过将待授权提示写入 `LastMessage`**（避免 hook 命中后 `TouchAgentSession` 残留「需要授权：…」文案）。
- **`enforce` 命中**：通过 `jobstore.InsertAnsweredDecision`（新增单语句 INSERT，零 schema 变更，直接写入 `state="ANSWERED"`, `answer`, `answered_at`, `answered_by="hook:<name>"`）原子持久化，零瞬态 `OPEN` 卡；`sessionrelay.RecordHookPermission` 保持/恢复会话态为 `SessionRunning` 并记录 `AuditPermissionAnswered`（错误记录 `slog.Warn`，遵守 `GR109`），零通知推送。
- **`shadow` 留痕**：记录独立审计事件 `AuditPermissionHookShadow = "session.permission_hook_shadow"`（含 `hook`/`mode`/`would_decide`/`reason`/`error`/`tool_name`）与 `slog.Info`，不复用 `session.permission_answered`，不落已答权限行。
- **未命中回退与防孤儿卡**：进入回退分支前先检查 `c.Req.Context().Err() != nil`（若用户在慢 hook 期间已在终端按 Esc 取消，直接返回，不建孤儿卡）：
  - `decide_only == true`：通过 `sessionrelay.MarkPermissionWaiting` 将会话置为 `SessionNeedsAttention`（`LastEvent = EventPermissionRequest`, `LastMessage = summary`，保留 `service.go:707` `Notification(permission_prompt)` 去重，因未中继不推 `NotifySessionAttention`），返回 `{"state": "ASK"}`；
  - `decide_only == false`：调 `OpenPermission` 开 `state: "OPEN"` Web 卡、置 `SessionNeedsAttention`（`LastEvent = EventPermissionRequest`, `LastMessage = summary`），并沿用 `service.go:779-782` 去重条件（仅当 `WaitReason(a) != ""` 且会话此前未处于同消息 `SessionNeedsAttention` 时）触发一次 `NotifySessionAttention`（防止未配 hook 的常规路径双倍通知）。

### 5. 交互卡与权限卡原子防过期锁（`gofer-ds7i` 交互/权限闭环）

- **`job.Service.AnswerInteractionIf(jobID, interactionID, answer, by, expect string) (Interaction, error)`**：
  1. 若 `entry == nil && expect != ""`：复用既有 `s.interactionSnapshot(jobID, interactionID)`（内部经 `s.meta.ListInteractions(jobID)` 按 `(job_id, id)` 查回快照），若存在且 `InteractionFingerprint` 与 `expect` 不一致，返回 `jobstore.ErrStaleCard` 与当前快照（保持 `TestInteractionAnswerChecksTheCardFingerprint` 及已终结/驱逐作业旧卡 409 语义）；
  2. 若 `entry != nil`：在 `entry.mu.Lock()` 内查 `rec`，**先于 `IsTerminal(entry.result.Status)` 检查** `expect != "" && InteractionFingerprint(rec) != expect`；不匹配则在锁内零副作用返回 `jobstore.ErrStaleCard` 与当前 `rec.data` 快照；匹配后再走既有终态与落库逻辑。
- **`sessionrelay.AnswerPermissionIf`**：改用原子 `s.store.AnswerDecisionIf(did, answer, by, expect)` 闭合既有锁外 `GetDecision` + `AnswerDecision` TOCTOU 窗口，并在 `ErrStaleCard` 时回传当前决策快照供 handler 输出真实 `fingerprint`/`status`/`answered_by`。
- **`409 stale_card` 协议与前端消费**：
  - `writeStaleCard` 延续既有 `errorBody{error, detail, code: "stale_card", params}` 结构（通过 `writeErrorKey`），在 **`params`** 内返回 `fingerprint`、`status` 与可选 `answered_by`（不破坏既有顶层结构）；
  - 同步 `internal/i18n/lang/zh-CN/err.ini`、`web/src/i18n/pages/errors.ts` 与 `web/src/store/today.ts`（`isStaleCard` 分支消费 `e.errParams.answered_by` / `e.errParams.status`，当 `answered_by` 以 `hook:` 开头时清晰提示「该请求已由决策 hook `<name>` 处理」）。

## 架构

### 代码组织（严格遵循 G021–G024 与 GR104 ≤1000 行）

参照本仓库 `inhere-tools/gofer` D1 既有布局，无结构偏离；为避免触发 `GR104`（`decision_hooks.go` 现状 637L、`interaction.go` 800L、`config_handler.go` 935L、`session_handler.go` 1585L），将 D2/D3 裁决器拆分到独立文件，并严格控制既有大文件增量：

| 层级 / 包 | 文件与职责 | 依赖方向与 GR104 控制 |
|---|---|---|
| `internal/config` | `decision_hooks.go`（180L）：新增点常量、`Mode`、`AllowPersistent`、`on_error` 严格矩阵校验、`EffectiveOnErrorFor`/`EffectiveTimeoutFor`、Clone；`exec_write.go` 校验覆盖新字段 | 零业务依赖叶包；不动 `model.go`（4203L） |
| `internal/jobstore` | `decisions.go`：新增单语句原子 `InsertAnsweredDecision` | 零 schema 变更（G057） |
| `internal/job` | `decision_hooks.go`（D1 `shadow` 改造、通用 runner 与 `TryDecisionHook` 输入解析扩展）；**新建** `decision_hooks_interaction.go`（D2 裁决器）；**新建** `decision_hooks_permission.go`（D3 裁决器 + 20s 硬总预算 + `HasPermissionHooks`）；`interaction.go`（本地接入、`AnswerInteractionIf` 与 `WaitAnswer` 等待 `inFlightHooks` `ready chan`）；`remote_interaction.go`（异步派发 + `inFlightHooks` `ready chan` 单飞去重 + `hookWG` 收尾）；`approval.go`（仅 `InteractionPending` 调 `OnRaised`，透传 `Auto`） | 仅依赖 `config`/`jobstore`/`util`；单文件全部 ≤1000 行；不依赖 `sessionrelay` |
| `internal/runner/acp` | `runner.go`：将 `pauseTurnClock("approval")` 移入 `OnRaised`（仅暂停过才 `resumeClock`）；`askApprover` 识别 `ApprovalOutcome.Auto`，准确写 `auto: true` 且免写无意义暂停事件 | 单向依赖 `runner` |
| `internal/sessionrelay` | `permission.go`：抽离 `PreparePermission`（服务端二次脱敏/校验/准入）、新增 `RecordHookPermission`、`MarkPermissionWaiting`、`AuditPermissionHookShadow`；`OpenPermission` 补发通知沿用去重条件；将 `AnswerPermissionIf` 切到 `store.AnswerDecisionIf`；`service.go`：`HeartbeatInput.DeferPermissionAttentionFor`（按 `ProjectKey` 延迟置态/通知与 `LastMessage`） | 依赖 `jobstore`/`i18n`，零依赖 `job`（G022） |
| `internal/httpapi` | `session_handler.go`（仅增 `has_permission_hooks` 与 `DeferPermissionAttentionFor` 薄连线）；`session_permission_handler.go`（薄装配：`PreparePermission` → `DecideSessionPermission` → `RecordHookPermission`/`OpenPermission`/`MarkPermissionWaiting` + `ctx.Err()` 检查）；`interaction_handler.go`（切到 `AnswerInteractionIf`）；`stale_card.go`（`params` 增 `status`/`answered_by`）；`config_handler.go`（或新建 `config_decision_hooks_view.go` 拆出 `buildDecisionHookViews` 防超 1000 行） | 入口层薄装配（G021） |
| `internal/client` & `internal/hookrelay` | `client`：`AgentSession.HasPermissionHooks`、`SessionPermission.DecideOnly`；`hookrelay/permission.go`：按 `HasPermissionHooks` 走 `decide_only` 或常规 open，识别大写 `ANSWERED`/`ASK`/`OPEN` | 单向依赖 `client` |
| `internal/commands` | `tool.go`：`hook-test` 扩展支持 D2/D3 样本校验（新增全局 opts 须按 G053 登记 `flagreset_test.go`，按 GR110 经真实 CLI 分发测试） | 入口层薄绑定（G021/GR107） |
| `web/` & `internal/i18n` | `err.ini`、`errors.ts`、`store/today.ts`（`stale_card` `errParams` 归因提示）；`views/Config.vue`（`on_error` 三态/默认与 `mode`/`allow_persistent`）；`utils/eventMeta.ts`（`job.decision_hook` 全裁决值与 `shadow` 渲染）；交互/权限卡 `hook:<name>` 徽标 | 消费既有读接口 |

## 关键流程

### 1. D2：`job.interaction` 裁决流程（本地同步锁外 + 远程异步移出读循环）

```mermaid
flowchart TD
    A["本地 CreateInteraction 或 远程 injectInteraction"] --> B{"question 或 multi:true?"}
    B -- 是 --> P["按原链路置 pending_interaction 并通知人"]
    B -- 否 --> C{"存在启用的 job.interaction hook?"}
    C -- 否 --> P
    C -- 是 --> D["本地: entry.mu 锁外执行<br/>远程: 登记 inFlightHooks ready chan 后转 goroutine 移出读循环<br/>WaitAnswer 见 ready chan 则等待关闭后重查（均绑 entry.done）"]
    D --> E["执行 hook → 64KiB/严格JSON解析 → allow_persistent 护栏校验"]
    E --> F{"hook.mode == shadow?"}
    F -- 是 --> G["记 job.decision_hook(mode=shadow, would_decide/error) + slog<br/>绝不生效/不短路（含出错+on_error:deny）"]
    G --> K{"还有后续 hook?"}
    F -- 否 --> H{"结果类别?"}
    H -- 越界/出错 --> I["按 EffectiveOnErrorFor(job.interaction)<br/>仅 ask(继续) 或 deny(转 reject)"]
    I --> K
    H -- ask --> K
    H -- reject --> R{"存在非持久化拒绝项(reject_once/no)?"}
    R -- 否 --> K
    R -- 是 --> J["落库 status=answered, answered_by=hook:<name><br/>记 job.decision_hook，不置 pending，不推通知<br/>本地跳过 OnRaised 标 auto=true；远程回传答案帧"]
    H -- answer --> J
    K -- 是 --> E
    K -- 否 --> P
```

### 2. D3：`session.permission` 裁决流程（延迟通知 + 服务端清洗 + 原子落库）

```mermaid
flowchart TD
    A["Claude Code 触发 PermissionRequest"] --> B{"是 AskUserQuestion?"}
    B -- 是 --> Q["走原问答中继链路（不调 decision_hooks）"]
    B -- 否 --> C["hookrelay 发 heartbeat(Event=PermissionRequest)"]
    C --> D["Hub 经 DeferPermissionAttentionFor(ProjectKey) 判定 has_permission_hooks<br/>为真时跳过提前置态/LastMessage/通知"]
    D --> E{"has_permission_hooks?"}
    E -- 否 --> F["原逻辑：无 wait_reason 退出交终端；有 wait_reason 开 Web 卡"]
    E -- 是 --> G["POST /v1/sessions/{sid}/permissions (decide_only = wait_reason为空)"]
    G --> H["鉴权(permissionCallerIsOwner) → 服务端 PreparePermission<br/>(ToolName校验 + 二次脱敏/截断 + 拒 HandedOff/Ended)"]
    H --> I["Hub 串行执行 hook（绑定 c.Req.Context，20s 硬总预算，单 hook ≤15s）<br/>校验+护栏后再分支 shadow（shadow 记 session.permission_hook_shadow 且不生效）"]
    I --> J{"enforce 命中 allow/deny/always:<i>?"}
    J -- 是 --> K["InsertAnsweredDecision 原子落库(state=ANSWERED, answered_by=hook:<name>)<br/>RecordHookPermission 保持 SessionRunning，零待答通知"]
    K --> L["hookrelay 收到 state=ANSWERED，立即打印 PermissionJSON 关闭终端弹窗"]
    J -- 否 --> M{"c.Req.Context().Err() != nil?"}
    M -- 是 --> X["终端已取消，直接返回（不建孤儿卡）"]
    M -- 否 --> N{"decide_only?"}
    N -- 是 --> O["MarkPermissionWaiting（不推通知，保留去重）<br/>返回 state=ASK → hookrelay 空输出退出留给终端弹窗"]
    N -- 否 --> S["OpenPermission 开 state=OPEN Web 卡并推一次 NotifySessionAttention<br/>hookrelay 写 pending marker 长轮询"]
```

### 3. 交互卡与权限卡原子防过期锁

```mermaid
sequenceDiagram
    participant Web as Web 控制台（旧卡片）
    participant API as POST /interactions/{iid}/answer
    participant Job as job.Service (entry.mu)
    Web->>API: {answer: "allow_once", expect: "fp_pending"}
    API->>Job: AnswerInteractionIf(jobID, iid, answer, caller, expect)
    alt entry == nil 且 expect != ""
        Job->>Job: 回退查 DB InteractionRecord 指纹
        Job-->>API: 若不匹配返回 ErrStaleCard + 当前快照
    else entry != nil
        Job->>Job: Lock entry.mu，先于 IsTerminal 核对 expect 指纹
        alt 已被 hook 或他人应答
            Job-->>API: ErrStaleCard + 当前快照(status, answered_by)
        else 仍匹配 pending
            Job->>Job: 原子写入 answer, close(rec.answered), Unlock
        end
    end
    API-->>Web: 409 errorBody{code: "stale_card", params: {fingerprint, status, answered_by}} 或 200
```

## 安全、数据、运维与回滚

- **SR1301 安全核对**：
  1. **鉴权**：`session.permission` 沿用 `POST /v1/sessions/{sid}/permissions` 的 `permissionCallerIsOwner` + `Resource("session")`；不新增对外路由与权限位（G056）；`server.decision_hooks` 拒绝普通 `config.write`，仅配置文件与高危 `config.exec.write`（强制走完整校验矩阵）可写；
  2. **注入防护**：argv 切片直调 `exec.CommandContext`（不经 shell），`effectiveJobEnvDeny` 剥离凭据，超时杀整棵进程树；`option_id`/`suggestion_index` 严格限于原始候选集，`deny:<reason>` 经脱敏与 `maxPermissionDenyMessage` 截断；
  3. **秘密不进日志/输出**：服务端 `PreparePermission` 对 D3 入参强制 `redactPermissionText` 二次脱敏与截断（不信任客户端）；D2 交互输入在入 stdin 前执行 `redactHookText` 与 64 KiB 截断；stderr 经 `redactHookText` 脱敏；`GET /v1/config` 不暴露 `env` 值；文档与 skill 示例不写个人账号名（G046）；
  4. **入参校验**：stdout 限 64 KiB + `DisallowUnknownFields`；`on_error` 禁配矩阵彻底堵死 fail-open（D2/D3 禁 `allow`、D1 禁 `ask`）；`allow_persistent` 越界永不转放行；`mode: shadow` 先校验再分支且出错永不生效；
  5. **资源归属**：`AnswerInteractionIf` 沿用 `Require(interaction.answer)` + `Resource("job")` + 锁内指纹核对；`AnswerPermissionIf` 切到 `store.AnswerDecisionIf` 原子核对；`PreparePermission` 拒绝 `SessionHandedOff`/`SessionEnded`。
- **数据模型**：**零 DB schema 迁移**（G057）。复用 `interactions.answered_by`、`plan_decisions`（新增单语句 `InsertAnsweredDecision` 避免瞬态 `OPEN` 行）、`job_events` 与 `audit_events`（新增 `session.permission_hook_shadow` 事件名）；写库/审计错误按 `GR109` 显式处理或记 `slog.Warn`。
- **性能与超时**：本地 D2 在锁外执行，远程 D2 异步移出 `wshub` 读循环；D3 按 `ProjectKey` 过滤 `has_permission_hooks`（无 hook 项目零开销），单 hook 上限 15s（默认 5s），多 hook 共享 **20s 硬总预算**（低于 30s client 超时）；runbook 明确建议 D3 规则脚本保持百毫秒级纯本地判断。
- **回滚策略**：纯增量开关能力——将 hook `enabled: false` 或删掉配置段后 `gofer serve reload` 即可秒级回滚至纯人工审批，零不可逆状态。

## 决策

| 编号 | 决策项 | 结论 | 依据 / 批准 |
|---|---|---|---|
| D-01 | 本批合并范围（Q1） | `gofer-t28g`（D2/D3）+ 全点 `mode: shadow/enforce` + 交互与终端权限卡原子防过期锁（`gofer-ds7i`）；workflow 返工/预检留下一批 | 用户 2026-12-30 确认按推荐 |
| D-02 | 自动放行安全边界（Q2） | 支持 `answer`/`allow`/`deny` + `shadow` 试跑；默认禁止持久化放行（`allow_always`/`always:<i>`）；收紧 `on_error` 矩阵（D2/D3 禁 `allow`，D1 禁 `ask`）确保永不 fail-open | 用户 2026-12-30 确认 + R1 `STD-01`/`SPEC-04` 收敛 |
| D-03 | 终端权限介入时机（Q3） | 仅当会话项目存在启用 `session.permission` hook 时（`has_permission_hooks` 按 `ProjectKey` 过滤），终端弹窗先经 hub 裁决（20s 硬总预算，单 hook ≤15s），并延迟心跳注意力通知消除噪声 | 用户 2026-12-30 确认 + R1 `SPEC-02`/`SPEC-08` 收敛 |
| D-04 | `decide_only` 与大写状态契约 | 复用 `POST /v1/sessions/{sid}/permissions` 增可选 `decide_only`，统一响应 `state: "ANSWERED"/"OPEN"/"ASK"` 与单语句 `InsertAnsweredDecision`；兼容旧 CLI 与 G056 | R1 `STD-04`/`SPEC-03` 收敛 |
| D-05 | D2 远程异步与无拒绝项保守退回 | 远程 `injectInteraction` 经 `inFlightHooks` `ready chan` 与 `WaitAnswer` 握手并异步移出 `wshub` 读循环（`entry.done` 取消 + `hookWG` 收尾）；`reject` 无显式非持久化拒绝项时退回 `ask` 交人（绝不静默 `cancelled`）；本地仅 `InteractionPending` 调 `OnRaised`、`pauseTurnClock` 入 `OnRaised` 并透传 `Auto` | R1 `SPEC-01`/`SPEC-06` + R2 `STD-08`/`SPEC-11`/`SPEC-13` 收敛 |
| D-06 | 两端原子防过期锁与 `errorBody.params` | `AnswerInteractionIf` 保留驱逐/终态指纹语义并锁内先于 `IsTerminal` 校验；`sessionrelay.AnswerPermissionIf` 切到 `store.AnswerDecisionIf`；`409 stale_card` 经 `errorBody.params` 传 `fingerprint`/`status`/`answered_by` 并由前端 `today.ts` 消费 | R1 `SPEC-05`/`STD-06` 收敛 |

## 待确认事项

当前全部核心架构、安全边界与 R1/R2 阻断项均已收敛，无阻塞进入第 3 轮闭合复审与后续实施计划的未决事项。

## 结论与人工计划 Gate

本设计 `0.3` 已完整吸收第 1–2 轮两轴独立评审（[standards-review.md](../review/decision-hooks-d2-d3/standards-review.md)、[spec-review.md](../review/decision-hooks-d2-d3/spec-review.md)）的全部阻断与纠正发现，保持零 DB schema 变更、单向无环分层与秒级回滚能力。

- **当前 Gate（人工设计批准）**：本文档处于 `Draft 0.3`，用于确立架构与安全决策，**不授权**进入实施计划编写或代码修改。
- **下一步**：按用户批准对候选 `0.3` 执行第 3 轮独立闭合复审；两轴全 `PASS` 且经用户明确批准设计 `0.3` 后，再进入实施计划（`docs/plans/`）起草与人工计划批准 Gate。
