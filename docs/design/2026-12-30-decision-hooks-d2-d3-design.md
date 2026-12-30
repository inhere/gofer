<!-- template_id: design; template_version: 1.2.0 -->
# 决策 Hook D2/D3（ACP 交互与终端会话授权自动应答）、Shadow 试跑与交互防过期锁 设计

> 状态：Draft 0.1 / 待人工设计批准
> issue：`gofer-t28g`（主项）；关联 `gofer-ds7i`（交互卡原子防过期锁）、`gofer-8jqg`（借鉴 `shadow` 试跑模式）；前置设计：[2026-10-12-decision-hooks-design.md](2026-10-12-decision-hooks-design.md)（D1 已随 v0.149.0 落地）
> 思考模式：`RIGOROUS` · `expansion_policy=DEFER_OR_REQUEST`
> 核心目标：在 `inhere-tools/gofer` 中补齐决策 hook 的 **D2（`job.interaction`）** 与 **D3（`session.permission`）** 两个同步裁决点，并配套 `mode: shadow|enforce` 试跑、`allow_persistent` 持久化放行护栏与交互卡原子防过期锁（消除 `AnswerInteraction` 的 TOCTOU 竞态），让高频安全工具审批可由运维脚本在 server 侧安全自动放行或拒绝，其余照常交回人工。
> scope freeze：仅覆盖 `inhere-tools/gofer` 单仓库；不改 DB schema；不接入模型/LLM 路由（`gofer-9dbh`/`gofer-8jqg` 继续挂起）；不处理 `AskUserQuestion` 自动作答与待批 job/验收的自动通过；不并入 workflow 返工/预检（`gofer-5hdh`/`gofer-psf5` 归下一批）。
> review budget：因触及权限自动放行安全边界，按 `SR1409` 归为 **Full 暴露度**（不降级至本机工具档）；按 ledger 2.2.0 规则，首轮评审全 PASS 且无 `CORE_BLOCKING` 即停，存在开放 blocker 时最多 8 轮且第 3 轮起需逐轮确认。停止条件：出现未决安全边界分叉、需改动 DB schema 或越出非目标时立即停止。

## 修订记录

| 版本 | 日期 | 作者 | 摘要 |
|---|---|---|---|
| 0.1 | 2026-12-30 | Antigravity | 初稿：收敛 Q1–Q3 取舍，补齐决策 hook D2/D3、`mode: shadow/enforce`、`allow_persistent` 护栏与 `AnswerInteractionIf` 原子防过期锁 |

> 仅语义变化递增版本；纯 identity/provenance/元数据纠正沿用原版本，并在 Git/进度记录中留痕。

## 背景与目标

### 背景

1. [AUTO-04b 决策 hook 设计](2026-10-12-decision-hooks-design.md) 已在 D1（v0.149.0）落地了 `job.submit` 与 `job.deliver` 两个裁决点，但实际日常使用中最高频打断人的是**工具权限请求与交互确认**——包括托管 ACP 会话的 `session/request_permission`（D2）与终端会话的 Claude Code `PermissionRequest`（D3）。
2. 此前盘点生产待答数据（见 [待答问题的判定建议设计](2026-12-07-decision-suggest-design.md)）发现几乎全部高频待答都来自终端权限与交互，而大量只读检查（如 `git status`、`go test`）或明确禁令（如 `rm -rf`、`git push --force`）完全可以通过确定性规则脚本自动裁决，无需每次弹窗打扰人。
3. 直接开启自动放行存在两类现实风险：
   - **规则误判风险**：运维在规则上线初期需要“先看会怎么判、再真正生效”的观察期；
   - **并发与过期卡片风险**：当 hook 自动应答（或多端并发操作）已关闭一张交互/权限卡时，Web 端已打开的旧卡片点击必须原子拒绝并清晰展示已被哪个 hook 处理，而现有 `handleAnswerInteraction` 的 `expect` 校验位于 `entry.mu` 锁外，存在 TOCTOU 窗口。

### 用户可见目标

- 运维可在 `server.decision_hooks` 中配置 `job.interaction` 与 `session.permission` 规则脚本，支持先以 `mode: shadow` 试跑观察日志与时间线记录，再切换 `mode: enforce` 自动放行/拒绝；
- 默认阻断自动勾选持久化放行（如 ACP `allow_always` 类选项或终端 `always:<i>`），除非该 hook 显式开启 `allow_persistent: true`；
- 终端会话无论是否开启 Web 中继，只要配置了 `session.permission` hook，权限弹窗先经 hub 裁决：命中即自动放行/拒绝并留痕，未命中或出错（默认 `on_error: ask`）则无缝退回现有 Web 卡或终端弹窗；
- 控制台交互/权限卡显示「由 hook `<name>` 放行/拒绝」归因，且旧卡片误点在锁内原子拦截并返回 `409 stale_card`（附当前状态与处理者提示）；
- `gofer tool hook-test` 支持离线本地自测 `job.interaction` 与 `session.permission` 两个新决策点及 `allow_persistent` 校验。

## 名词

- **决策点（Decision Point）**：server 在同步请求路径上调用 `server.decision_hooks` 的位置；本设计在既有 `job.submit`、`job.deliver` 基础上新增 `job.interaction`（D2）与 `session.permission`（D3）。
- **Shadow 模式（`mode: shadow`）**：只运行 hook、校验输出并记录「若生效将作何裁决」的审计/事件/日志，但**不改变实际执行结果**（强制等价于 `ask` 交回人工）。
- **Enforce 模式（`mode: enforce`，默认）**：按 hook 裁决实际执行自动应答、拒绝或放行。
- **持久化放行项（Persistent Allow）**：会永久/跨轮次扩大 agent 权限的选项——ACP `InteractionOption.Kind == "allow_always"`（以及非 `allow_once` 的持久化允许类别），或终端权限应答 `always:<i>`。
- **卡片指纹（Card Fingerprint / `expect`）**：控制面在「等我」/详情视图下发的乐观锁标记（见 [http-api.md](../reference/http-api.md)），提交作答时带回 `expect`，状态已变时返回 `409 stale_card`。

## 范围与非目标

### 范围（受影响项目：仅 `inhere-tools/gofer`）

1. **配置与校验（`internal/config`）**：
   - `server.decision_hooks[]` 新增支持 `points`：`job.interaction`、`session.permission`；
   - 新增可选字段：`mode`（`enforce` 默认 | `shadow`）、`allow_persistent`（`bool`，默认 `false`）；
   - `on_error` 新增支持 `ask`，且按决策点区分默认值（`job.submit`/`job.deliver` 维持默认 `deny`；`job.interaction`/`session.permission` 默认 `ask`）；
   - `timeout_sec` 校验：默认 `5` 秒；含 `session.permission` 的 hook 上限收紧为 `15` 秒（防止拖垮终端 `PermissionRequest` 弹窗体验），纯 `job.interaction` 上限维持 `30` 秒（与 D1 一致，如需更长再评估）。
2. **D2：`job.interaction` 同步裁决（`internal/job`）**：
   - 统一接入本地（`CreateInteraction`）与远程 worker 桥接（`injectInteraction`）两条交互入口，在加锁前/外执行，零持锁阻塞；
   - 支持 `type` 为 `permission`、`choice`、`confirmation`（明确跳过自由文本 `question`）；
   - 支持返回 `answer`（带 `option_id`）、`reject`（带 `reason`）、`ask`；默认拒绝选中 `Kind == "allow_always"` 除非 `allow_persistent: true`；
   - 命中 `enforce` 自动应答时直接以 `status="answered"`、`answered_by="hook:<name>"` 落库并记录 `job.decision_hook` 事件，**不**将 job 置为 `pending_interaction`、**不**发送桌面/IM/Web Push 通知。
3. **D3：`session.permission` 同步裁决（`internal/job`、`internal/sessionrelay`、`internal/httpapi`、`internal/hookrelay`、`internal/client`）**：
   - `SessionHeartbeatAck` 增量返回 `has_permission_hooks: bool`（向后兼容旧客户端与未配置 hook 的零开销路径）；
   - `POST /v1/sessions/{sid}/permissions` 增量支持 `decide_only: bool`（用于人在终端前、未进 Web 中继时仅做 hook 裁决而不开 Web 卡）；
   - 仅对真正的工具权限请求（`len(Questions) == 0`）运行 `session.permission` hook；`AskUserQuestion`（`len(Questions) > 0`）直接走既有问答链路；
   - 命中 `enforce` 的 `allow` / `deny`（以及显式允许时的 `always:<i>`）时直接写入已答权限审计记录（`state="answered"`, `answered_by="hook:<name>"`）并在首包响应中返回给 `hookrelay`，`hookrelay` 立即向 Claude Code stdout 输出 `PermissionJSON` 关闭弹窗，不写 pending marker、不长轮询、不推通知。
4. **交互卡原子防过期锁与归因展示（`internal/job`、`internal/httpapi`、`web/`）**：
   - `internal/job` 新增 `AnswerInteractionIf(jobID, interactionID, answer, by, expect string)`，将 `expect` 指纹核对移入 `entry.mu.Lock()` 内原子执行，彻底消除 `handleAnswerInteraction` 的 TOCTOU 窗口；
   - 确认 `stale_card` 错误体与前端交互/权限卡展示 `answered_by` 为 `hook:<name>` 时的清晰文案（「由决策 hook `<name>` 放行/拒绝」）。
5. **离线自测与文档/Skill 同步**：
   - `gofer tool hook-test` 支持 `--point job.interaction` 与 `--point session.permission`；
   - 同步 [docs/reference/http-api.md](../reference/http-api.md)、[docs/runbook/im-notification.md](../runbook/im-notification.md)、[skills/gofer-usage/references/server-config.md](../../skills/gofer-usage/references/server-config.md)、`config/gofer.example.yaml`、`CHANGELOG.md`（未发布）。

### 非目标（Deferred）

- 不改 SQLite schema（复用现有 `interactions.answered_by`、`plan_decisions.answered_by`、`job_events` 与审计表）；
- 不允许 `job.interaction` hook 回答自由文本 `question`，也不允许 `session.permission` hook 回答 `AskUserQuestion`；
- 不自动批准待批 job（`awaiting_approval`）或自动通过人工验收（`needs_review`）；
- 不在 gofer 内置 LLM/模型调用（需要模型判断仍由运维脚本自行决定，且受 `mode`/`allow_persistent`/`on_error` 护栏约束）；
- 不包含 workflow 返工与模板预检（`gofer-5hdh`、`gofer-psf5` 及 `gofer-ds7i` 的返工轮次部分留待下一批）；
- 不重启已挂起的 `gofer-9dbh`（`suga decide` 建议档）与 `gofer-8jqg`（入站触发器准入）。

## 已确认事实与规范

- **前置设计基线**：[2026-10-12-decision-hooks-design.md](2026-10-12-decision-hooks-design.md) 已确定 `server.decision_hooks` 为只读文件配置（配置写接口拒绝，见 `internal/config` 与 `internal/httpapi`）、不经 shell、环境变量经 `effectiveJobEnvDeny` 清洗、stdout 上限 64 KiB + `DisallowUnknownFields` 严格解析、stderr 脱敏后记日志。
- **既有代码锚点**：
  - 配置：`internal/config/decision_hooks.go`（当前仅放行 `job.submit`、`job.deliver` 与 `on_error: deny|allow`）。
  - 执行器：`internal/job/decision_hooks.go`（复用 `runHookCommand`、`redactHookText`、`EventJobDecisionHook = "job.decision_hook"`）。
  - 交互入口：`internal/job/interaction.go`（`CreateInteraction`、`AnswerInteractionByHuman`、`InteractionOption{ID, Value, Label, Kind}`）与 `internal/job/remote_interaction.go`（`injectInteraction`）。
  - 终端权限入口：`internal/hookrelay/permission.go`（`permissionRequest` → `heartbeat` → `OpenSessionPermission` → `PermissionJSON`）与 `internal/httpapi/session_permission_handler.go`（`handleOpenSessionPermission`、`handleAnswerSessionPermission`）及 `internal/sessionrelay/permission.go`（`OpenPermission`、`AnswerPermissionIf`、`AuditPermissionAnswered`）。
  - 防过期锁：`internal/httpapi/stale_card.go`（`409 stale_card`）、`internal/httpapi/interaction_handler.go`（当前 `req.Expect` 检查在锁外，存在竞态）。
- **适用规范**：[AGENTS.md](../../AGENTS.md) 中的 G021–G024（单向分层与零环）、G031（无私有信息）、G045/G046（通用平台视角同步 skill）、G053（全局 flag 复位登记）、G056（新增/变更路由与权限登记）、G057（无破坏性 schema 变更）、G058（发版同步能力清单）；中央规范 `SR1301`（安全核对）、`SR1402.1`（真实边界验证）、`SR1409`（Full 暴露度）。

## 总体方案

### 1. 配置扩展（`server.decision_hooks`）

```yaml
server:
  decision_hooks:
    - name: auto-readonly-perm
      points: [job.interaction, session.permission]
      command: ["python3", "/opt/ops/perm_policy.py"]
      projects: [demo]
      mode: shadow              # 可选：enforce（默认）| shadow（只记录不生效）
      allow_persistent: false   # 可选：默认 false，禁止自动选择 allow_always / always:<i>
      timeout_sec: 5            # 默认 5；含 session.permission 上限 15，其余上限 30
      on_error: ask             # job.submit/deliver 默认 deny；interaction/permission 默认 ask
      enabled: true
```

校验规则（加载与 `gofer config validate`）：
- `mode` 仅允许 `""`（默认 `enforce`）、`"enforce"`、`"shadow"`。
- `on_error` 允许 `""`、`"deny"`、`"allow"`、`"ask"`；但仅含 `job.submit`/`job.deliver` 的 hook 若显式写 `on_error: ask` 报错（提交/交付点无“交回交互卡”语义）；同时挂载提交/交付与交互/授权点的 hook 须显式配置合理 `on_error` 或按点取默认（`EffectiveOnErrorFor(point)`：提交/交付默认 `deny`，交互/授权默认 `ask`）。
- 含 `session.permission` 的 hook，`timeout_sec` 最大 `15`（超限配置校验报错，避免阻塞 Claude Code 权限 hook）。
- 写接口继续拒绝 `server.decision_hooks`（仅高危 `config.exec.write` 路径或配置文件可改，延续既有安全策略）；`GET /v1/config` 只读视图新增展示 `mode` 与 `allow_persistent`（仍不暴露 `env` 值）。

### 2. D2（`job.interaction`）协议与语义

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
    "kind": "submit"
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

#### stdout JSON（退出码必须为 0，`DisallowUnknownFields`）

- `{"decision": "ask", "reason": "..."}`：本 hook 不拍板，继续下一个 hook；全部为 `ask` 则按原链路开卡问人。
- `{"decision": "answer", "option_id": "allow_once", "reason": "..."}`：选中给定选项。校验规则：
  1. `option_id` 必须精确匹配 `interaction.options` 中某一项的 `id` 或 `value`（防止幻觉或注入任意文本）；
  2. 若命中项的 `kind` 属于持久化放行（`kind == "allow_always"`）且 `!hook.AllowPersistent`，判定为**越界输出**，按 `on_error` 处理（默认 `ask` 并记 `decision_hook.failed`）。
- `{"decision": "reject", "reason": "..."}`：拒绝该交互。
  - 对 `type == "permission"`：优先匹配 `options` 中第一个 `kind == "reject_once"`（不自动选择 `reject_always` 持久化拒绝项）；若无 `reject_once` 但存在其他非持久化拒绝项则选之，否则按 `cancelled` 取消交互并带 `reason`；
  - 对 `choice`/`confirmation`：若无对应拒绝选项则以 `cancelled` 结束，原因记入事件。
- 多 hook 串行执行：
  - `mode: shadow` 的 hook 无论返回 `answer`/`reject`/`ask`，只记录 `job.decision_hook` 事件（带 `"mode": "shadow", "would_decide": ...`）与 `slog.Info`，**不短路、不生效**，继续执行后续 hook；
  - `mode: enforce` 的 hook 首个返回非 `ask`（且校验合法）的结果生效并短路；若某 hook 失败且 `on_error == "deny"`，等价于 `reject` 并短路；若 `on_error == "ask"`（默认），记录错误并继续后续 hook（全无决定则交人）。

### 3. D3（`session.permission`）协议与语义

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
    "caller_id": "inhere"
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

> 说明：`input` 沿用 `hookrelay.PermissionView` 已脱敏并截断的摘要文本（不含凭据）；`AskUserQuestion`（`len(Questions) > 0`）不触发 `session.permission` hook，直接沿用原链路交人。

#### stdout JSON（退出码必须为 0，`DisallowUnknownFields`）

- `{"decision": "ask", "reason": "..."}`：不自动裁决，继续下一 hook 或交回人工/Web 卡。
- `{"decision": "allow", "reason": "...", "suggestion_index": null}`：单次放行（映射为 `sessionrelay.PermissionAllow = "allow"`）。
  - 若提供非空 `suggestion_index`（整数 `0 <= i < len(suggestions)`），映射为 `"always:<i>"`，但**必须**满足 `hook.AllowPersistent == true`，否则判定越界输出并按 `on_error`（默认 `ask`）处理。
- `{"decision": "deny", "reason": "..."}`：拒绝（映射为 `"deny"` 或 `"deny:<reason>"`）。
- `mode: shadow` 语义与 D2 一致：完整执行并记审计/日志（`mode=shadow`），但不截断、不落已答结果，继续交回人工或后续 `enforce` hook。

### 4. 交互卡原子防过期锁（`gofer-ds7i` 交互侧闭环）

- 在 `internal/job/interaction.go` 新增 `AnswerInteractionIf(jobID, interactionID, answer, by, expect string) (Interaction, error)`：
  - 将 `jobstore.InteractionFingerprint(jobstore.InteractionRecord{Status: rec.data.Status, CreatedAt: rec.data.CreatedAt}) != expect` 的核对**放入 `entry.mu.Lock()` 临界区内**；
  - 不匹配时在锁内零副作用返回 `jobstore.ErrStaleCard`（并携带当前 `Interaction` 快照供 handler 计算最新 `fingerprint` 与 `answered_by`）；
  - `handleAnswerInteraction` 统一改调 `AnswerInteractionIf`；当返回 `ErrStaleCard` 时，响应 `409` JSON 保持既有 `{error, code: "stale_card", fingerprint}` 兼容结构，并可附带非破坏字段 `answered_by` / `status`，使控制台直接提示「该请求已由决策 hook `<name>` 处理」而非笼统报错。
- `sessionrelay.AnswerPermissionIf` 已在锁内校验 `expect`，本设计仅补齐对 `answered_by = "hook:<name>"` 场景的端到端竞态测试与控制台归因展示。

## 架构

### 代码组织

严格遵循 [AGENTS.md](../../AGENTS.md) G021–G024 与现有仓库分层（参照本仓库 `inhere-tools/gofer` D1 既有布局，无偏离）：

| 层级 / 包 | 职责与改动 | 依赖方向 |
|---|---|---|
| `internal/config` | `decision_hooks.go`：新增 `DecisionPointInteraction`、`DecisionPointSessionPermission`、`DecisionOnErrorAsk`、`Mode`、`AllowPersistent`、`EffectiveOnErrorFor(point)`、`EffectiveTimeoutFor(point)` 与校验/深拷贝 | 零业务依赖叶包 |
| `internal/job` | `decision_hooks.go`：泛化 `runDecisionHook` 以支持不同裁决点的合法 `decision` 集与 `option_id`/`suggestion_index` 解析；新增 `decideInteraction` 与 `DecideSessionPermission`（纯业务裁决器，暴露给 `httpapi` 装配调用，不反向依赖 `sessionrelay` 或 `httpapi`） | 仅依赖 `config`/`jobstore`/`util` |
| `internal/job` | `interaction.go`、`remote_interaction.go`：在 `CreateInteraction` 与 `injectInteraction` 中接入 `decideInteraction`（锁外执行、绑 job ctx 防泄漏）；新增原子 `AnswerInteractionIf` | 同层协作，无环 |
| `internal/sessionrelay` | `permission.go`：新增 `RecordHookPermission(sid, in, answer, hookName)`（写入已答审计记录且不推待答通知）与 `DecisionView` 归因兼容 | 依赖 `jobstore`/`i18n`，不依赖 `job` |
| `internal/httpapi` | `session_handler.go`（heartbeat 增 `has_permission_hooks`）、`session_permission_handler.go`（`handleOpenSessionPermission` 先调 `s.jobs.DecideSessionPermission` 并支持 `decide_only: true`）、`interaction_handler.go`（切到 `AnswerInteractionIf`）、`config_handler.go`（只读视图补 `mode`/`allow_persistent`） | 入口层仅装配/转发（G021） |
| `internal/client` & `internal/hookrelay` | `client`：`SessionHeartbeatAck` 增 `HasPermissionHooks`，`OpenPermissionReq` 增 `DecideOnly`；`hookrelay/permission.go`：心跳命中 `HasPermissionHooks` 时，在终端前走 `decide_only=true`，在 Web 中继时走常规 open，首包即 `answered` 则直接输出 `PermissionJSON` | 单向依赖 `client` |
| `internal/commands` | `tool.go` / `tool_hook_test`：支持 `--point job.interaction` 与 `--point session.permission` 离线自测 | 入口层仅绑定转发（G021） |
| `web/` | 会话时间线与交互记录展示 `answered_by` 为 `hook:<name>` 时的徽标/文案；设置页只读列表补充 `mode` 与 `allow_persistent` 展示 | 消费既有读接口 |

> 装配解耦（G022）：`httpapi` 同时持有 `s.jobs` 与 `s.relay`，由 `handleOpenSessionPermission` 调用 `s.jobs.DecideSessionPermission(...)`，命中后调用 `s.relay.RecordHookPermission(...)`，`job` 与 `sessionrelay` 之间**零新增依赖**。

## 关键流程

### 1. D2：`job.interaction` 裁决流程（本地 ACP + 远程 Worker 统一）

```mermaid
flowchart TD
    A["ACP/Worker 触发 CreateInteraction 或 injectInteraction"] --> B{"type 是 question?"}
    B -- 是 --> P["按原链路创建 pending 交互并通知人"]
    B -- 否 --> C["读取 job.interaction 启用 hook 列表"]
    C -- 空 --> P
    C -- 非空 --> D["锁外串行执行 hook（绑 job ctx，超时上限 30s）"]
    D --> E{"mode == shadow?"}
    E -- 是 --> F["记 job.decision_hook(mode=shadow) + slog，不生效，继续下个 hook"]
    F --> G{"还有 hook?"}
    E -- 否 --> H{"校验输出 + allow_persistent 护栏"}
    H -- 越界/出错 --> I["按 on_error（默认 ask）记录 decision_hook.failed"]
    I --> G
    H -- ask --> G
    H -- answer/reject --> J["直接落库 status=answered, answered_by=hook:<name><br/>记 job.decision_hook 事件，不置 pending_interaction，不发通知"]
    J --> K["关闭 answered chan，立即返回给 ACP/Worker"]
    G -- 是 --> D
    G -- 否 --> P
```

### 2. D3：`session.permission` 裁决流程（Q3-A 全路径先裁决）

```mermaid
flowchart TD
    A["Claude Code 触发 PermissionRequest"] --> B{"是 AskUserQuestion?"}
    B -- 是 --> Q["走原问答中继链路（不调 decision_hooks）"]
    B -- 否 --> C["hookrelay 发 heartbeat，读取 wait_reason 与 has_permission_hooks"]
    C --> D{"has_permission_hooks?"}
    D -- 否 --> E["原逻辑：无 wait_reason 退出交终端；有 wait_reason 开 Web 卡轮询"]
    D -- 是 --> F["POST /v1/sessions/{sid}/permissions<br/>(decide_only = wait_reason为空)"]
    F --> G["Hub 串行执行 session.permission hook（超时上限 15s）"]
    G --> H{"enforce 命中 allow/deny?"}
    H -- 是 --> I["Hub 写已答审计记录(answered_by=hook:<name>)，不发待答通知，返回 state=answered"]
    I --> J["hookrelay 立即打印 PermissionJSON 到 stdout 关闭终端弹窗"]
    H -- 否(ask/shadow/error) --> K{"decide_only?"}
    K -- 是 --> L["Hub 不开 Web 卡，返回 status=ask"]
    L --> M["hookrelay 无输出退出，留给终端原生弹窗"]
    K -- 否 --> N["Hub 开 Web 权限卡(state=open)并推通知"]
    N --> O["hookrelay 写 pending marker 并长轮询等待 Web 回答或终端先决"]
```

### 3. 交互卡原子防过期锁（`AnswerInteractionIf`）

```mermaid
sequenceDiagram
    participant Web as Web 控制台（旧卡片）
    participant API as POST /interactions/{iid}/answer
    participant Job as job.Service (entry.mu)
    Web->>API: {answer: "allow_once", expect: "fp_pending"}
    API->>Job: AnswerInteractionIf(jobID, iid, answer, caller, expect)
    Job->>Job: Lock entry.mu
    Job->>Job: 检查 rec.data.Status 与 InteractionFingerprint == expect
    alt 已被 hook 或他人应答
        Job-->>API: ErrStaleCard + 当前快照(status=answered, answered_by=hook:xxx)
        API-->>Web: 409 {code: "stale_card", fingerprint, status, answered_by}
    else 仍匹配 pending
        Job->>Job: 原子写入 answer, close(rec.answered), Unlock
        API-->>Web: 200 updated Interaction
    end
```

## 安全、数据、运维与回滚

- **SR1301 安全核对**：
  1. **鉴权**：`session.permission` 沿用 `POST /v1/sessions/{sid}/permissions` 的 `permissionCallerIsOwner`（拒绝 worker/job 凭据，仅会话 owner 或根管理员）；不新增对外开放接口，故 `authz_routes.go` 无需新增权限位。
  2. **注入防护**：决策 hook 命令为 argv 切片直接 `exec.CommandContext`（不经 shell），环境变量经 `effectiveJobEnvDeny` 剥离 `GOFER_TOKEN` 等凭据，超时强制杀整棵进程树（`proctree` + `gookit/ext/procattr`）。
  3. **凭据不外泄**：`session.permission` 传入的 `input` 与 `summary` 已由 `hookrelay.PermissionView` 脱敏；hook `stderr` 经 `redactHookText` 脱敏；`GET /v1/config` 不暴露 `env` 值；`decision_hooks` 仍为文件/高危写保护配置，拒绝普通 `config.write`。
  4. **入参/出参护栏**：stdout 限 64 KiB + `DisallowUnknownFields` 严格解析；`option_id` 必须在原始候选集中；默认阻断 `allow_always` / `always:<i>`（除非显式 `allow_persistent: true`）；失败与越界默认 `on_error: ask` 退回人工。
  5. **资源归属**：`AnswerInteractionIf` 沿用 `Require(interaction.answer)` 与锁内指纹核对；`RecordHookPermission` 绑定到请求所属 `sid`。
- **数据模型**：**零 DB schema 迁移**（G057 零风险）。已答交互复用 `interactions.answered_by = "hook:<name>"`；已答终端权限复用 `plan_decisions`（`kind="permission"`, `state="answered"`, `answered_by="hook:<name>"`）与 `audit` 事件 `session.permission_answered`。
- **性能与超时**：hook 全部在锁外执行；`session.permission` 单 hook 上限 15s（默认 5s），且多 hook 共享请求级总超时预算（如 20s 上限），避免 Claude Code `PermissionRequest` 长时间卡死；未配置 `session.permission` hook 时 `has_permission_hooks=false`，零额外 HTTP 往返。
- **回滚策略**：纯增量开关能力——运维将 hook `enabled: false` 或删掉配置段后 `gofer serve reload` 即可秒级回滚到纯人工审批，不遗留任何脏表或不可逆状态。

## 决策

| 编号 | 决策项 | 结论 | 依据 / 批准 |
|---|---|---|---|
| D-01 | 本批合并范围（Q1） | `gofer-t28g`（D2/D3）+ `mode: shadow/enforce` + 交互卡原子防过期锁（`gofer-ds7i` 交互侧）；workflow 返工/预检留下一批 | 用户 2026-12-30 确认按推荐 |
| D-02 | 自动放行安全边界（Q2） | 支持 `answer`/`allow`/`deny` + `shadow` 试跑；默认禁止自动选持久化放行（`allow_always`/`always:<i>`），须显式 `allow_persistent: true`；错误默认 `on_error: ask` | 用户 2026-12-30 确认按推荐 |
| D-03 | 终端权限介入时机（Q3） | 只要配置了 `session.permission` hook，终端弹窗即先经 hub 裁决（有界超时 5s 默认 / 15s 上限）；未配 hook 时零额外请求 | 用户 2026-12-30 确认按推荐 |
| D-04 | `decide_only` 与协议兼容 | 复用 `POST /v1/sessions/{sid}/permissions` 增可选字段 `decide_only` 与响应态，并在 heartbeat 增 `has_permission_hooks`；旧版 CLI/server 互操作完全向后兼容，不增新权限位 | G056、最小接口变更（SR1403） |
| D-05 | D2 执行时机与防通知噪声 | 在写入 `pending` 状态和发送 `interaction.created` 通知之前（锁外）裁决；`enforce` 命中直接落 `answered` 并记 `job.decision_hook`，避免无意义弹窗与推送风暴 | 避免持 `entry.mu` 跑子进程及假告警 |
| D-06 | `AnswerInteractionIf` 原子化 | 将 `expect` 校验下沉到 `entry.mu.Lock()` 内，统一 `409 stale_card` 行为并附带 `status`/`answered_by` 供前端提示 | 闭合既有 TOCTOU 竞态 |

## 待确认事项

当前核心架构与安全边界已在前置澄清（Q1–Q3）全部收敛，无阻塞规划的未决事项。

（非阻塞实现细节，在实施计划中固定即可：`session.permission` 多 hook 串联时的总请求超时上限建议固定为 20s；`decide_only=true` 且全部 hook 为 `ask`/`shadow` 时返回 `{state: "ask"}` 供 `hookrelay` 明确识别。）

## 结论与人工计划 Gate

本设计将 [2026-10-12-decision-hooks-design.md](2026-10-12-decision-hooks-design.md) 的 D2/D3 决策点与 `shadow` 试跑、`allow_persistent` 护栏及交互卡原子防过期锁整合为一个内聚、零 schema 变更、可秒级回滚的增量方案。

- **当前 Gate（人工设计批准）**：本文档处于 `Draft 0.1`，用于确立架构与安全决策，**不授权**进入实施计划编写或代码修改。
- **下一步**：按 `SR1409`（Full 暴露度，ledger 2.2.0）可先做一轮独立设计评审，或在用户明确批准设计 `0.1` 后再进入实施计划（`docs/plans/`）起草与人工计划批准 Gate。
