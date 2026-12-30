<!-- template_id: plan; template_version: 1.3.1 -->
# 决策 Hook D2/D3、Shadow 试跑与交互防过期锁 实施计划

> 状态：Draft 0.2 / 待人工计划批准
> 思考模式：`RIGOROUS` · `expansion_policy=DEFER_OR_REQUEST`
> 核心目标：严格按已批准设计 `0.3`（[2026-12-30-decision-hooks-d2-d3-design.md](../design/2026-12-30-decision-hooks-d2-d3-design.md)）在 `inhere-tools/gofer` 中分波次落地 D2（`job.interaction`）、D3（`session.permission`）、全点 `mode: shadow/enforce`、`allow_persistent` 护栏、交互/权限卡原子防过期锁与前端/CLI/文档同步，零 DB schema 变更、零包环、全量回归通过。
> scope freeze：仅覆盖 `inhere-tools/gofer` 单仓库内本计划 T01–T08；不改 DB schema；不引入新外部依赖；不接 LLM 路由与 workflow 返工/预检；不执行 `git push`、本地二进制安装、服务重启或版本发布。
> review budget：因属 `SR1409` Full 暴露度（触及权限自动放行安全边界），实施计划须经独立评审（ledger 2.2.0：首轮两轴全 PASS 即停，存在开放 blocker 时最多 8 轮且第 3 轮起需用户逐轮批准）并获人工计划批准后才解除实施 Gate。停止条件：出现 `Semantic Amendment`、`Ownership Conflict`、GR104 无法拆解超限或未授权外部动作时立即停止。

## 修订记录

| 版本 | 日期 | 作者 | 摘要 |
|---|---|---|---|
| 0.1 | 2026-12-30 | Antigravity | 初稿：基于已批准设计 `0.3`（`4ff32534`）编制 4 波次 8 任务可执行实施计划，纳入两轴评审建议（复用 `Service.bg` 与 `closingCh`、三类远程握手单测与 D3 去重联调） |
| 0.2 | 2026-12-30 | Antigravity | 闭合计划 R1 全部阻断项（`PSPEC-01`–`PSPEC-05`）与纠正项（`PSTD-01`–`PSTD-04`、`PSPEC-06`–`PSPEC-08`），按类自查覆盖存储签名、中继状态机、按点配置方法、全部既有 >1000 行 Go 文件、测试过滤器与双语 i18n 守卫：`InsertAnsweredDecision` 改为指针签名并 `emit(ChangeDecision)`；`OpenPermission`/`MarkPermissionWaiting` 统一 `TouchAgentSession` + `PermissionMessage`；明确 `AnswerPermissionIf` 四步顺序；`runDecisionHook`/`decisionFailure`/`TryDecisionHook` 切按点方法；修正 T08 真实双语 i18n 路径与 `Inbox.vue`；登记 4 个既有 >1000 行文件的 `SR1413` 薄改动上限（后续专项 `gofer-7s4q`）并修正 T06/T07 测试过滤器 |

> 仅语义变化递增版本；纯 identity/provenance/元数据纠正沿用原版本，并在 Git/进度记录中留痕。

## 目标与完成定义

### 目标

1. 补齐 `server.decision_hooks` 的 D2（`job.interaction`）与 D3（`session.permission`）同步裁决能力，且 D1/D2/D3 全 4 决策点统一支持 `mode: shadow/enforce` 与严格 `on_error` 禁配矩阵；
2. 守住权限安全边界：`allow_persistent: false` 默认阻断 `allow_always` 与 `always:<i>`（且永不可被 `on_error` 绕过），D3 服务端强制 `PreparePermission` 二次脱敏与准入校验，D2 远程异步移出 `wshub` 读循环并经 `inFlightHooks` `ready chan` 与 `WaitAnswer` 握手；
3. 闭合 `AnswerInteractionIf` 与 `sessionrelay.AnswerPermissionIf` 两端 TOCTOU 竞态，经 `errorBody.params` 回传 `fingerprint`/`status`/`answered_by` 供 Web 控制台清晰提示；
4. 同步 `gofer tool hook-test`、Web 控制台展示、i18n 文案与 runbook/API/Skill/能力清单文档。

### 完成定义（DoD）

- T01–T08 全部验收命令通过，且 `go test ./...`、`go vet ./...`、分层依赖守卫测试与前端 `pnpm --dir web test` / `pnpm --dir web build` 全绿；
- `idevstd lint --staged` **无新增 error**（所有新增与其他修改 Go 文件均 ≤1000 行；4 个既有 >1000 行文件 `internal/runner/acp/runner.go`、`internal/sessionrelay/service.go`、`internal/httpapi/session_handler.go`、`internal/client/client.go` 仅作极小薄连线并按 `SR1413` 逐提交如实披露，专项拆分已记入 `gofer-7s4q`）；
- 每个任务独立本地 atomic commit（`SR1211`），`gofer-t28g` 进展与关闭记录同步更新；
- 真实宿主 Claude Code CLI 实机弹窗交互按 `SR1402.1` 如实披露 `UNVERIFIED_REAL_ENV`（本计划离线自动测试以真实子进程 hook + HTTP/SSE + `hookrelay` 端到端链路覆盖协议边界）。

## 范围、排除项与授权

- **纳入范围**：`inhere-tools/gofer` 内 T01–T08 涉及的 `internal/config`、`internal/jobstore`、`internal/job`、`internal/runner/acp`、`internal/sessionrelay`、`internal/httpapi`、`internal/client`、`internal/hookrelay`、`internal/commands`、`internal/i18n`、`web/`、`docs/`、`skills/gofer-usage/`、`config/gofer.example.yaml`、`CHANGELOG.md`。
- **明确排除**：SQLite schema 迁移；`AskUserQuestion`/自由文本 `question`/多选 `multi: true` 自动作答；待批 job/验收自动通过；LLM 路由（`gofer-9dbh`/`gofer-8jqg`）；workflow 返工/预检（`gofer-5hdh`/`gofer-psf5`）；会话抽屉 `limit=10` 折叠（`SPEC-10` deferred）；`git push`、本地构建安装 `gofer.exe`、重启 `gofer-serve` 与发版打 tag。
- **授权边界**：本计划用于评审与人工计划批准，**不授权**直接修改业务代码或执行任何外部/生命周期动作；实施须待本计划获批且收到用户明确执行指令后再启动。
- `host_or_non_offline_action=NOT_APPLICABLE`

## 输入与批准证据

- **已批准设计**：[2026-12-30-decision-hooks-d2-d3-design.md](../design/2026-12-30-decision-hooks-d2-d3-design.md)（Revision `0.3`，candidate commit `4ff3253431f4b633d319596e7c20a184c0fdba11`）
- **设计独立评审证据（两轴全 `PASS`）**：[standards-review.md](../review/decision-hooks-d2-d3/standards-review.md)、[spec-review.md](../review/decision-hooks-d2-d3/spec-review.md)、[review-ledger.json](../review/decision-hooks-d2-d3/review-ledger.json)（commit `0cb2d8fd`，`status: PASS`，`open_core_blockers: []`，3 轮 `ceremony: {rounds: 3, report_lines: 539, subject_lines: 395}`）
- **用户设计批准证据**：用户于 `2026-12-30 10:46` 明确回复：`批准设计 0.3 并进入实施计划`
- **关联议题与前置设计**：`gofer-t28g`（主项）、`gofer-ds7i`（交互/权限卡原子防过期锁）、[2026-10-12-decision-hooks-design.md](../design/2026-10-12-decision-hooks-design.md)（D1 基线）、[AGENTS.md](../../AGENTS.md)

## Capability Discovery

### Capability decisions

| capability_id | required_capability | searched_candidates | direct_reuse | thin_adapter_or_owner_extension | decision | proven_gap | duplication_and_lifecycle_risk |
|---|---|---|---|---|---|---|---|
| CAP-01 | 同步决策 hook 执行器、环境剥离、进程树强杀与脱敏 | `internal/job/decision_hooks.go` (`runHookCommand`, `redactHookText`), `internal/config/decision_hooks.go`, `internal/proctree` | 是 | 原位扩展 `internal/config/decision_hooks.go` 并在 `internal/job/` 按决策点拆文件（`decision_hooks_interaction.go`, `decision_hooks_permission.go`） | OWNER_EXTENSION | none（复用既有子进程 runner 与配置模型，仅扩展 D2/D3 协议与 `shadow`/`allow_persistent`） | 低：按决策点拆独立文件避开 GR104，共享唯一 `runHookCommand` 无重复实现 |
| CAP-02 | 远程异步后台任务停机等待与取消收尾（G051） | `internal/job/shutdown.go` (`Service.bg` `bgGroup`: `tryAdd`/`done`/`closingCh`), `sync.WaitGroup` | 是 | 直接复用既有 `Service.bg`（`bgGroup`）并联合监听 `entry.done` 与 `s.bg.closingCh()` | DIRECT_REUSE | none | 无：复用唯一后台计数器，消除裸 `WaitGroup` `Add`/`Wait` 竞态且兼容 `Shutdown`/`Drain` |
| CAP-03 | 交互与终端权限卡乐观锁及 `409 stale_card` 响应 | `internal/jobstore/decisions.go` (`AnswerDecisionIf`), `internal/jobstore/card_fingerprint.go` (`InteractionFingerprint`, `ErrStaleCard`), `internal/httpapi/stale_card.go` (`writeStaleCard`) | 是 | 原位扩展 `job.Service.AnswerInteractionIf`、将 `sessionrelay.AnswerPermissionIf` 切到 `store.AnswerDecisionIf` 并扩展 `writeStaleCard` `params` | OWNER_EXTENSION | none | 无：复用既有唯一指纹算法与 `stale_card` 错误码 |
| CAP-04 | 终端权限服务端脱敏、准入校验与已答落库 | `internal/sessionrelay/permission.go` (`OpenPermission`, `redactPermissionText`), `internal/jobstore/decisions.go` (`InsertDecision`) | 否（`InsertDecision` 硬编码 `NULL`，`OpenPermission` 耦合建卡） | 抽离 `sessionrelay.PreparePermission` 并在 `jobstore/decisions.go` 新增单语句 `InsertAnsweredDecision` | OWNER_EXTENSION | `InsertDecision` 写死 `answer/answered_at/answered_by=NULL` 且 `OpenPermission` 与清洗耦合 | 无：零 DB schema 迁移，复用同一 `plan_decisions` 表与脱敏规则 |

### New module candidates

| candidate_id | capability_id | proposed_module | searched_candidates | direct_reuse_gap | thin_adapter_or_owner_extension_gap | proven_gap | unique_owner_and_lifecycle | deletion_or_merge_handling |
|---|---|---|---|---|---|---|---|---|
| NONE | none | none | none | none | none | none | none | none |

### Rejected new tools

| rejected_candidate | capability_id | deletion_test_and_reason |
|---|---|---|
| NONE | none | none |

## 前置检查与 fail-closed 条件

### Workspace Baseline

- **Git root**：`<WP>/inhere-tools/gofer`
- **Branch**：`main`
- **HEAD**：`01f6c721`（已批准设计 `0.3` 位于 `4ff32534`，设计 R3 PASS 位于 `0cb2d8fd`，计划 R1 评审位于 `01f6c721`）
- **Working tree**：clean（`git status --short` 为空；无 in-scope/unrelated dirty work）
- **Expected paths**：`internal/config/{decision_hooks.go,exec_write.go,exec_write_test.go}`、`internal/jobstore/decisions.go`、`internal/job/{decision_hooks.go,decision_hooks_interaction.go,decision_hooks_permission.go,interaction.go,remote_interaction.go,approval.go,service.go}`、`internal/runner/{runner.go,acp/runner.go}`、`internal/sessionrelay/{permission.go,service.go}`、`internal/httpapi/{session_handler.go,session_permission_handler.go,interaction_handler.go,stale_card.go,config_handler.go,config_decision_hooks_view.go}`、`internal/client/{client.go,session_permission.go}`、`internal/hookrelay/permission.go`、`internal/commands/{tool.go,flagreset_test.go,testdata/cli-help-zh-CN.rest.golden}`、`internal/i18n/lang/{zh-CN/err.ini,en/err.ini}`、`web/src/{i18n/pages/errors.ts,i18n/pages/settings.ts,i18n/pages/shared.ts,i18n/pages/today.ts,store/today.ts,views/Inbox.vue,views/Config.vue,utils/eventMeta.ts,components/InteractionCard.vue,components/SessionPermissionPrompt.vue,api/types.ts}`、`docs/{runbook/decision-hooks.md,reference/http-api.md,runbook/im-notification.md,capabilities.md}`、[skills/gofer-usage/references/server-config.md](../../skills/gofer-usage/references/server-config.md)、`config/gofer.example.yaml`、`CHANGELOG.md`
- **环境假设**：本机已安装 Go 1.26+（与 `go.mod` 一致）、Node/pnpm、`idevstd`；测试全部离线运行，不依赖远端服务或外部模型 API。

### Fail-closed 条件

1. 实施前必须确认本计划已通过独立评审且收到用户明确批准与当前执行请求，否则停在 Gate；
2. 实施中若发现需改 DB schema、新增 `/v1` 权限位、改变 `job`/`sessionrelay` 依赖方向（G022）或触发无关 dirty work 冲突（`Ownership Conflict`），立即停止并回报；
3. 任意新增或既有 ≤1000 行的 Go 文件（尤其 `internal/job/interaction.go` 现状 800 行，叠加 T04/T05 若逼近上限须先拆出 `interaction_answer.go`）不得突破 1000 行（GR104）；4 个既有 >1000 行文件按 `SR1413` 严格限制薄改动上限（`acp/runner.go` 1569L ≤15 行、`sessionrelay/service.go` 1621L ≤15 行、`httpapi/session_handler.go` 1585L ≤15 行、`client/client.go` 3604L ≤5 行），不触发越界大重构，拆分留待 `gofer-7s4q`。

## 波次与依赖

```mermaid
flowchart LR
    W1A["Wave 1: T01 config 扩展"] --> W2A["Wave 2: T03 D1 shadow & 泛化 runner"]
    W1A --> W2B["Wave 2: T04 D2 裁决 + 远程握手 + ACP"]
    W1B["Wave 1: T02 jobstore InsertAnsweredDecision"] --> W2C["Wave 2: T05 原子锁 + sessionrelay D3 原语"]
    W2A --> W2B
    W2A --> W3A["Wave 3: T06 D3 裁决器 + httpapi 装配"]
    W2C --> W3A
    W2B --> W3A
    W3A --> W3B["Wave 3: T07 client + hookrelay + hook-test CLI"]
    W3A --> W4["Wave 4: T08 Web UI + i18n + 文档/Skill + 全量验证"]
    W3B --> W4
```

- **Wave 1（T01、T02，可并行）**：配置校验矩阵与存储层单语句已答写入；
- **Wave 2（T03 → T04；T05 的 `sessionrelay` 改动可与 T04 并行，`interaction.go` 收口在 T04 之后串行）**：D1 `shadow`/通用 runner、D2 本地+远程+ACP 完整闭环、两端防过期锁与 `sessionrelay` D3 服务端原语；
- **Wave 3（T06 → T07）**：D3 裁决器 + `httpapi` 装配、客户端/`hookrelay`/CLI `hook-test`；
- **Wave 4（T08）**：前端 UI/i18n、文档/Skill 同步与包级/全量回归 Gate。

## 任务

### T01 扩展 `internal/config` 决策 hook 配置模型与 `on_error` 严格校验矩阵

- 文件: `internal/config/decision_hooks.go`、`internal/config/decision_hooks_test.go`、**新建** `internal/config/exec_write_test.go`（不动 `internal/config/model.go`）
- 动作:
  1. 在 `internal/config/decision_hooks.go` 新增常量：`DecisionPointInteraction = "job.interaction"`、`DecisionPointSessionPermission = "session.permission"`、`DecisionOnErrorAsk = "ask"`、`DecisionModeEnforce = "enforce"`、`DecisionModeShadow = "shadow"`、`MaxSessionPermissionHookTimeoutSec = 15`，并将两新点加入 `decisionPoints`；
  2. 在 `DecisionHookConfig` 新增字段 `Mode string \`yaml:"mode,omitempty" json:"mode,omitempty"\`` 与 `AllowPersistent bool \`yaml:"allow_persistent,omitempty" json:"allow_persistent,omitempty"\``（确认现有字段与新字段均兼容 `PUT /v1/config/exec/server.decision_hooks` 解析与校验）；
  3. 新增辅助方法：`EffectiveMode() string`（空→`enforce`）、`IsShadow() bool`、`EffectiveOnErrorFor(point string) string`（空时 D1=`deny`、D2/D3=`ask`）、`EffectiveTimeoutFor(point string) time.Duration`（含 `session.permission` 上限 15s，其余 30s）；更新 `cloneDecisionHooks` 保留新字段；
  4. 按设计 §1 严格矩阵升级 `validateDecisionHooks`：校验 `mode ∈ {"", enforce, shadow}`；含 `session.permission` 时 `timeout_sec <= 15`；仅 D1 禁 `ask`、仅 D2/D3 禁 `allow`、混合 D1+D2/D3 禁 `ask` 与 `allow`；
  5. 补全单测（使用 `github.com/gookit/goutil/x/assert`，SR2002）：覆盖三类点组合 × 四种 `on_error` 全矩阵、`mode`、`allow_persistent`、`timeout_sec` 15s/30s 边界、深拷贝，以及新建 `internal/config/exec_write_test.go` 在 `SetExecValue` 解析新字段后显式调用 `cfg.Validate()` 验证合法通过、非法矩阵被拒绝。
- 验证: 运行目录 `inhere-tools/gofer`：`go test -count=1 -run 'Test.*DecisionHook' ./internal/config`
- 完成标准: 三类点组合的合法/非法 `on_error`、`mode`、`allow_persistent`、`timeout_sec` 与 `config.exec.write` 校验单测全部 PASS，`decision_hooks.go` ≤400 行。
- 依赖: 无
- 推荐执行者: 高推理或标准实现 Agent（顺序/Wave 1 并行）

### T02 在 `internal/jobstore` 新增单语句原子 `InsertAnsweredDecision`

- 文件: `internal/jobstore/decisions.go`、`internal/jobstore/decisions_test.go`
- 动作:
  1. 在 `internal/jobstore/decisions.go` 新增指针签名方法 `func (s *Store) InsertAnsweredDecision(d *PlanDecision) error`（与 `InsertDecision(d *PlanDecision) error` 对称）：若 `d.ID == ""` 自动生成 `util.ShortID("dec-", ...)`，校验 `strings.TrimSpace(d.Title) != ""`、`strings.TrimSpace(d.Question) != ""`、`strings.TrimSpace(d.Answer) != ""`、`strings.TrimSpace(d.AnsweredBy) != ""`，回写 `d.State = DecisionAnswered`（`"ANSWERED"`）、补全 `d.AskedAt`/`d.AnsweredAt`（默认 `s.unixNow()`）；
  2. 使用单条参数化 `INSERT INTO plan_decisions (...) VALUES (...)` 一次写入 `answer`、`state='ANSWERED'`、`answered_at`、`answered_by`（零 DB schema 迁移），加 `s.writeMu.Lock()`，并在写入成功后 `defer s.emit(Change{Kind: ChangeDecision})`；
  3. 编写单测验证：`InsertAnsweredDecision` 自动回写 `ID`/`State="ANSWERED"`/`AskedAt`/`AnsweredAt`，`GetDecision` 读回完整字段且不出现在 `ListDecisions(DecisionOpen, "")` 与 `ListOpenSessionPermissions(sid, 20)` 中，空 `title`/`question`/`answer`/`answered_by` 均报错拒绝，且触发 `ChangeDecision` 广播。
- 验证: 运行目录 `inhere-tools/gofer`：`go test -count=1 -run 'TestInsertAnsweredDecision' ./internal/jobstore`
- 完成标准: 单语句落库与广播单测 PASS，零 schema 改动，`decisions.go` ≤1000 行。
- 依赖: 无
- 推荐执行者: 标准实现 Agent（Wave 1 并行）

### T03 泛化 `internal/job/decision_hooks.go` 支持全点 `mode: shadow` 与 `TryDecisionHook` 样本校验

- 文件: `internal/job/decision_hooks.go`、`internal/job/decision_hooks_test.go`
- 动作:
  1. 泛化 `decisionAnswer` 与 `runDecisionHook(ctx, cfg, hook, point, payload)`：兼容 D1（`allow`/`deny` + `patch`）、D2（`answer` + `option_id` / `reject` / `ask`）与 D3（`allow` + `*int` `suggestion_index` / `deny` / `ask`），保持 64 KiB stdout 上限与 `DisallowUnknownFields` 严格解析，按点白名单校验合法 `decision` 枚举；**将 `runDecisionHook` 迁移至 `hook.EffectiveTimeoutFor(point)`**，**将 `decisionFailure` 迁移至 `hook.EffectiveOnErrorFor(point)`**；
  2. 抽取通用输入脱敏截断辅助（`clipDecisionText` + `redactHookText`，64 KiB 上限）供 D2/D3 复用；
  3. 升级 `decideSubmit` 与 `decideDeliver` 支持 `mode: shadow`：严格遵循“执行 → 解析与 patch 校验 → 分支 `hook.IsShadow()`”；`shadow` 命中时在 `job.decision_hook` 记录 `mode: "shadow"`, `would_decide`, `would_patch`, `error` 与 `slog.Info`，无论返回 `deny`/`patch` 或出错（即使 `on_error: deny`）均绝不拒绝、绝不改写、绝不短路；
  4. 扩展 `DecisionTrial`（新增 `Mode`、`OptionID`、`SuggestionIndex`、`WouldDecide`）与 `TryDecisionHook`：对 `job.interaction` 解析样本 JSON 的 `interaction.options` 校验 `option_id` 存在性与 `allow_persistent`；对 `session.permission` 解析 `permission.suggestions` 校验 `suggestion_index` 边界与 `allow_persistent`；失败/越界路径切至 `hook.EffectiveOnErrorFor(point)`；**在 `hook.IsShadow()` 时无论成功还是失败/越界均返回 `Outcome: "shadow"` 并将若生效裁决（或按点 `on_error` 结果）写入 `WouldDecide`**；
  5. 补全单测：D1 `submit`/`deliver` 在 `shadow` 下返回 `deny`/改写/超时的不生效验证，及 `TryDecisionHook` 对 D2/D3 省略 `on_error`（默认 `ask`）、合法/越界/`shadow`（含出错）样本的离线验证。
- 验证: 运行目录 `inhere-tools/gofer`：`go test -count=1 -run 'TestDecisionHook|TestTryDecisionHook' ./internal/job`
- 完成标准: D1 既有测试全绿，新增 D1 `shadow` 与 `TryDecisionHook` D2/D3 校验单测 PASS，`decision_hooks.go` ≤850 行（不触碰 GR104）。
- 依赖: T01
- 推荐执行者: 高推理实现 Agent

### T04 实现 D2 `job.interaction` 裁决器、本地 ACP 抑制与远程 `injectInteraction` ↔ `WaitAnswer` 异步握手

- 文件: **新建** `internal/job/decision_hooks_interaction.go`、**新建** `internal/job/decision_hooks_interaction_test.go`、`internal/job/interaction.go`、`internal/job/remote_interaction.go`、`internal/job/remote_interaction_test.go`、`internal/job/approval.go`、`internal/job/service.go`、`internal/runner/acp/runner.go`、`internal/runner/runner.go`
- 动作:
  1. 新建 `internal/job/decision_hooks_interaction.go` 实现 `decideInteraction(ctx, jobSnap, it) (interactionHookOutcome, bool)`：
     - 跳过 `type == InteractionTypeQuestion` 与 `it.Multi == true`；遵守 `include_internal`（传 `hiddenJobTag(jobSnap.Tags)`）；
     - 无显式 `options` 的 `confirmation` 构造合成选项 `[{id:"yes",value:"yes",label:"Yes"},{id:"no",value:"no",label:"No"}]`；入 stdin 前对 `prompt`/`options`/`raw_input_summary` 执行脱敏与 64 KiB 截断；
     - 严格按“执行 → 解析与选项校验 → `allow_persistent` 护栏（拦 `kind == "allow_always"`）→ 分支 `shadow`”串行执行；
     - `answer` 匹配 `id`/`value` 后统一取规范 `opt.Value`（空取 `opt.ID`）；`reject` 仅匹配非持久化拒绝项（`kind == "reject_once"` 或 `confirmation` 的 `"no"`），无显式非持久化拒绝项时退回 `ask`（绝不落 `cancelled`）；
     - `enforce` 命中返回 `{answered: true, answer, by: "hook:<name>", records}` 并记录 `job.decision_hook` 事件；
  2. 在 `internal/job/service.go`（`jobEntry`）新增 `inFlightHooks map[string]chan struct{}`，并编写辅助 `entryHookContext(entry *jobEntry)`：联合监听 `entry.done` 与 `s.bg.closingCh()` 派生可取消 `context.Context`（保证 job 取消、完成或优雅重启 `Shutdown(ctx)` 时立刻终止在途 hook 进程树）；
  3. 改造本地 `CreateInteraction`（`internal/job/interaction.go`）：在 `entry.mu` 锁外执行 `decideInteraction`；重新加锁后**必须复核 `IsTerminal(entry.result.Status)`**（已终态则返回 `ErrJobTerminal` 不落库）；`enforce` 命中时直接写 `Status=InteractionAnswered`, `AnsweredBy="hook:<name>"`, `AnsweredAt=now` 且关闭 `answered` 通道，不置 `StatusPendingInteraction`、不发 `EventInteractionCreated`，锁外持久化 `UpsertInteraction`；无论命中还是 `shadow`/未命中，只要 `len(outcome.records) > 0` 均在锁外调用 `s.recordDecisions(jobID, outcome.records)` 保证时间线留痕；
  4. 改造 `internal/job/approval.go`、`internal/runner/runner.go`（`ApprovalOutcome` 增 `Auto bool`）与 `internal/runner/acp/runner.go`（既有 1569L，按 `SR1413` 严格 ≤15 行薄改动）：`approvalSink.RequestApproval` 仅在 `it.Status == InteractionPending` 时调 `req.OnRaised(it.ID)`，返回 `Auto: strings.HasPrefix(ans.AnsweredBy, "hook:")`；`acp/runner.go` 将 `pauseTurnClock("approval")` 移入 `OnRaised` 回调且仅暂停过才调用 `resumeClock`，命中 `out.Auto` 时 `recordPermission` 与 `EventPermissionAnswered` 记 `auto: true`；
  5. 改造远程 `injectInteraction`（`internal/job/remote_interaction.go`）与 `WaitAnswer`（`internal/job/interaction.go`）：
     - 项目启用了 `job.interaction` hook 且可裁决时，`injectInteraction` 在 `entry.mu.Lock()` 内检查 `findInteraction` 与 `entry.inFlightHooks[it.ID]`（幂等去重；懒初始化 `if entry.inFlightHooks == nil` 防 nil map 写入 panic），调用 `s.bg.tryAdd()`（若服务正在关闭则直接回退原同步 `pending` 或报错不漏 goroutine），登记 `ready := make(chan struct{})` 后立即解锁返回（零阻塞 `wshub` 读循环）；
     - 后台 goroutine 执行 `defer s.bg.done()` 与 `decideInteraction(hookCtx, snap, it)`，结束时在**同一把 `entry.mu.Lock()` 内**按终态判定写入已答或 `pending` `interactionRec`，并由 `defer` 保证 `delete(entry.inFlightHooks, it.ID)` + `close(ready)`；锁外若 `len(outcome.records) > 0` 均调用 `s.recordDecisions(jobID, outcome.records)`，命中时调 `UpsertInteraction`、未命中转 `pending` 时执行 `persist` + `UpsertInteraction` + `recordInteractionCreatedOnce`；
     - `WaitAnswer` 在 `findInteraction == nil` 时检查 `ready := entry.inFlightHooks[interactionID]`，非 nil 则解锁等待 `select { case <-ready: case <-ctx.Done(): return Interaction{}, ctx.Err() }` 后重新加锁重查；
  6. 编写聚焦测试（遵守 G052：使用通道/信号或 `internal/testutil/wait`，禁用固定 `time.Sleep`）：覆盖 D2 `answer`/`reject`/`ask`/`shadow`（含时间线记录验证）/`allow_persistent`/无拒绝项退回 `ask`/本地零 `OnRaised`+`auto:true`，及远程握手三类并发时序（① `WaitAnswer` 先阻塞 + hook 命中回传、② `WaitAnswer` 先阻塞 + hook `ask` 转人工回传、③ hook 运行中 job 取消/`Finish`/`Shutdown` 零泄漏）。
- 验证: 运行目录 `inhere-tools/gofer`：`go test -count=1 -race -run 'TestDecisionHookInteraction|TestRemoteInteraction.*Hook|TestApproval.*Hook' ./internal/job ./internal/runner/acp`（Windows 无 `-race` 时改跑 `-count=1` 并在 Wave 4 补 Docker Linux `-race` 或完整 `-count=1`）
- 完成标准: 本地与远程 D2 全部单测 PASS；`interaction.go` ≤950 行、`decision_hooks_interaction.go` ≤500 行、无 goroutine 泄漏（G051）。
- 依赖: T01、T03
- 推荐执行者: 高推理实现 Agent（核心并发握手逻辑）

### T05 实现交互/权限卡原子防过期锁与 `internal/sessionrelay` D3 服务端原语

- 文件: `internal/job/interaction.go`、`internal/job/interaction_test.go`、`internal/sessionrelay/permission.go`、`internal/sessionrelay/service.go`、`internal/sessionrelay/permission_test.go`
- 动作:
  1. 在 `internal/job/interaction.go` 新增 `func (s *Service) AnswerInteractionIf(jobID, interactionID, answer, by, expect string) (Interaction, error)`：
     - 当 `entry == nil && expect != ""` 时复用 `s.interactionSnapshot(jobID, interactionID)`，若存在且 `InteractionFingerprint != expect` 返回 `(cur, jobstore.ErrStaleCard)`；
     - 当 `entry != nil` 时在 `entry.mu.Lock()` 内查找 `rec`，**先于 `IsTerminal(entry.result.Status)`** 校验 `expect != "" && InteractionFingerprint(rec) != expect`，不匹配返回 `(rec.data, jobstore.ErrStaleCard)` 零副作用；匹配后走既有应答与落库逻辑；
     - 保留 `AnswerInteractionByHuman` 委托 `AnswerInteractionIf(..., "")` 以零破坏兼容旧调用；
  2. 在 `internal/sessionrelay/permission.go` 抽离并实现：
     - `PreparePermission(sid string, in PermissionInput) (PreparedPermission, error)`：校验 `ToolName` 非空、`redactPermissionText` 二次脱敏与 `clip` 长度截断、`maxPermissionSuggestions=4` 裁剪、校验会话存在且非 `SessionHandedOff`/`SessionEnded`；`OpenPermission` 复用 `PreparePermission` 消除重复逻辑；
     - `AuditPermissionHookShadow = "session.permission_hook_shadow"` 及 `RecordPermissionHookShadow(sid string, detail map[string]any)`（审计写失败记 `slog.Warn`，遵守 `GR109`）；
     - `RecordHookPermission(sid string, prep PreparedPermission, answer, hookName string) (jobstore.PlanDecision, error)`：构造 `PlanDecision` 并调用 `s.store.InsertAnsweredDecision(&d)` 原子写入 `state="ANSWERED"`, `answered_by="hook:"+hookName`，保持/恢复会话态为 `SessionRunning`，记录 `AuditPermissionAnswered`（错误记 `slog.Warn`，不发待答通知），返回已回写的 `d`；
     - `MarkPermissionWaiting(sid string, prep PreparedPermission) error`：经 `s.store.TouchAgentSession` 写入 `Event: EventPermissionRequest`、`State: SessionNeedsAttention`、`LastMessage: PermissionMessage(lang, prep.Summary)`（与无 hook 心跳路径文案一致，保留 `service.go:707` `Notification(permission_prompt)` 去重，不推 `NotifySessionAttention`）；
     - 升级 `OpenPermission`：在建卡前后读 `prev`（保存 `prevState`/`prevMsg`），改由 `s.store.TouchAgentSession` 写入 `Event: EventPermissionRequest`、`State: SessionNeedsAttention`、`LastMessage: PermissionMessage(lang, prep.Summary)`（`len(Questions) > 0` 走 `QuestionMessage`），再沿用 `service.go:779-782` 去重条件（仅当 `WaitReason(a) != ""` 且 `prevState != SessionNeedsAttention || (msg != "" && msg != prevMsg)`）触发一次 `NotifySessionAttention`（防止无 hook 场景双倍通知，且确保延迟心跳后文案与去重完整）；
     - 升级 `AnswerPermissionIf` 明确四步顺序：① 读 `d, ok, err := s.store.GetDecision(id)`，若 `!ok || d.SessionID != sid || d.Kind != DecisionKindPermission` 返回 `ErrUnknownTurn`（避免泄露非本会话记录）；② 若 `expect != "" && jobstore.DecisionFingerprint(d) != expect` 立即返回 `(d, jobstore.ErrStaleCard)`（返回非空快照）；③ 若 `d.State != DecisionOpen` 返回 `ErrNoOpenTurn`；④ 解析答案后调原子 `s.store.AnswerDecisionIf(id, stored, by, expect)`，若竞态返回 `ErrStaleCard` 则重读 `GetDecision(id)` 返回最新 `(cur, jobstore.ErrStaleCard)`；
  3. 在 `internal/sessionrelay/service.go`（既有 1621L，按 `SR1413` 严格 ≤15 行薄改动）的 `HeartbeatInput` 新增 `DeferPermissionAttentionFor func(projectKey string) bool`：当 `in.Event == EventPermissionRequest` 且读取会话后回调返回 `true` 时，跳过置 `SessionNeedsAttention`、跳过写待授权 `LastMessage`、跳过 `NotifySessionAttention`。
  4. 编写单测：覆盖 `AnswerInteractionIf` 并发/终态/驱逐 `ErrStaleCard`、`AnswerPermissionIf` 原子 `ErrStaleCard` 快照、`PreparePermission` 二次脱敏与拒绝 `HandedOff`/`Ended`、`RecordHookPermission` 原子落库+保持 `running`、`DeferPermissionAttentionFor` 跳过 `LastMessage` 与 `OpenPermission` 防双倍通知。
- 验证: 运行目录 `inhere-tools/gofer`：`go test -count=1 -run 'TestAnswerInteractionIf' ./internal/job && go test -count=1 -run 'TestPermission|TestHeartbeat.*Defer' ./internal/sessionrelay`
- 完成标准: 两包聚焦单测 PASS，零依赖环（`sessionrelay` 仍零依赖 `job`），`interaction.go` ≤1000 行、`permission.go` ≤750 行。
- 依赖: T02（与 T04 修改 `interaction.go` 需顺序合并，由 T05 共享文件负责人统一收口或先后串行）
- 共享文件负责人: `internal/job/interaction.go` 按 T04 → T05 顺序修改，零并行写冲突
- 推荐执行者: 高推理实现 Agent

### T06 实现 D3 `session.permission` 裁决器与 `internal/httpapi` 薄装配

- 文件: **新建** `internal/job/decision_hooks_permission.go`、**新建** `internal/job/decision_hooks_permission_test.go`、`internal/httpapi/session_handler.go`、`internal/httpapi/session_permission_handler.go`、`internal/httpapi/session_permission_test.go`、`internal/httpapi/interaction_handler.go`、`internal/httpapi/stale_card.go`、`internal/httpapi/card_fingerprint_cards_test.go`、`internal/httpapi/config_handler.go`、**新建** `internal/httpapi/config_decision_hooks_view.go`
- 动作:
  1. 新建 `internal/job/decision_hooks_permission.go` 实现：
     - `HasPermissionHooks(projectKey string) bool`（调用 `cfg.DecisionHooksFor(config.DecisionPointSessionPermission, projectKey, false)`）；
     - `DecideSessionPermission(ctx context.Context, req SessionPermissionHookRequest) SessionPermissionHookOutcome`：在内部施加 **20s 硬总预算**（`const SessionPermissionHookTotalBudget = 20 * time.Second`，与传入 `ctx` 取较短截止时间），按剩余预算逐个串行调用 hook；stdin 组装 `session.cwd`（优先 `LastCwd`）与 `permission.suggestions[].index`；严格按“执行 → 解析与 `suggestion_index` 边界/`allow_persistent` 护栏校验 → 分支 `shadow`”执行；返回 `Matched`, `Answer`（`allow` / `always:<i>` / `deny` / 脱敏截断的 `deny:<reason>`）, `HookName`, `ShadowRecords`；
  2. 在 `internal/httpapi/stale_card.go` 扩展 `writeStaleCardDetail(c, what, fingerprint, status, answeredBy string)`（通过 `writeErrorKey` 写入 `errorBody.params` 的 `fingerprint`、`status`、`answered_by` 键，保持既有 `writeStaleCard` 兼容）；
  3. 改造 `internal/httpapi/interaction_handler.go`：移除锁外预检，直接调用 `s.jobs.AnswerInteractionIf(id, iid, req.Answer, caller, req.Expect)`；命中 `ErrStaleCard` 时调用 `writeStaleCardDetail` 回传当前 `fingerprint`、`status`、`answered_by`；
  4. 改造 `internal/httpapi/session_handler.go`（严格 ≤15 行薄连线）：`sessionView` 增 `HasPermissionHooks bool \`json:"has_permission_hooks,omitempty"\``（按 `a.ProjectKey` 调 `s.jobs.HasPermissionHooks` 填充）；`handleSessionHeartbeat` 向 `HeartbeatForOwner` 传 `DeferPermissionAttentionFor: s.jobs.HasPermissionHooks`；
  5. 改造 `internal/httpapi/session_permission_handler.go`：
     - 将 `permissionCallerIsOwner(c, sid, action)` 签名调整为返回 `(jobstore.AgentSession, bool)`，供 `handleOpenSessionPermission` 直接读取 `a.ProjectKey`；
     - `openPermissionReq` 增 `DecideOnly bool \`json:"decide_only,omitempty"\``；
     - `handleOpenSessionPermission`：当 `len(body.Questions) == 0 && (body.DecideOnly || (s.jobs != nil && s.jobs.HasPermissionHooks(a.ProjectKey)))` 时先调 `s.relay.PreparePermission` 完成服务端清洗与准入；若 `s.jobs != nil && s.jobs.HasPermissionHooks(a.ProjectKey)` 则调 `s.jobs.DecideSessionPermission(c.Req.Context(), ...)` 并把全部 `ShadowRecords` 记入 `s.relay.RecordPermissionHookShadow`；若 `Matched` 则调 `s.relay.RecordHookPermission` 并返回 `200` `toDecisionView(d)`（`state: "ANSWERED"`）；否则先检查 `c.Req.Context().Err() != nil` 直接返回防孤儿卡，若 `body.DecideOnly`（含热重载刚好禁用 hook 的在途请求）则统一调 `s.relay.MarkPermissionWaiting` 并返回 `200 {"state": "ASK"}`，否则继续 `OpenPermission`；
     - `handleAnswerSessionPermission`：命中 `ErrStaleCard` 时从返回的非空快照计算当前 `fingerprint`/`status`/`answered_by` 并调 `writeStaleCardDetail`；
  6. 拆出 `buildDecisionHookViews` 至新建 `internal/httpapi/config_decision_hooks_view.go`（防止 `config_handler.go` 超 1000 行）：新增输出 `mode`、`allow_persistent`，对混合点省略 `on_error` 返回 `"default"`，单类点按 `EffectiveOnErrorFor` 返回真实默认；
  7. 编写聚焦测试：覆盖 D3 20s 硬预算、`allow`/`deny`/`always:<i>`/`allow_persistent`/`shadow`、取消防孤儿卡、`decide_only`（含热重载关 hook）返回 `ASK`、`has_permission_hooks` 按项目过滤、`TestInteractionAnswerChecksTheCardFingerprint` 与 `TestPermissionAnswerChecksTheCardFingerprint` 及 `stale_card` `params.answered_by` 回归、`GET /v1/config` 只读视图。
- 验证: 运行目录 `inhere-tools/gofer`：`go test -count=1 -run 'TestDecideSessionPermission' ./internal/job && go test -count=1 -run 'TestSessionPermission|TestInteractionAnswer|ChecksTheCardFingerprint|TestConfigDecisionHooks' ./internal/httpapi`
- 完成标准: 上述聚焦测试与 `TestInteractionAnswerChecksTheCardFingerprint` 全部 PASS；新增文件全部 ≤500 行，`config_handler.go` <950 行。
- 依赖: T03、T04、T05
- 推荐执行者: 高推理实现 Agent

### T07 升级 `internal/client`、`internal/hookrelay` 与 `internal/commands`（`gofer tool hook-test`）

- 文件: `internal/client/client.go`（既有 3604L，按 `SR1413` 仅增 1 字段 ≤5 行）、`internal/client/session_permission.go`、`internal/hookrelay/permission.go`、`internal/hookrelay/permission_test.go`、`internal/commands/tool.go`、`internal/commands/tool_test.go`、`internal/commands/flagreset_test.go`、`internal/commands/testdata/cli-help-zh-CN.rest.golden`（若修改 `hook-test` Help/flag 则同步更新）
- 动作:
  1. 在 `internal/client/client.go` 的 `AgentSession` 新增 `HasPermissionHooks bool \`json:"has_permission_hooks,omitempty"\``；在 `internal/client/session_permission.go` 的 `SessionPermission` 新增 `DecideOnly bool \`json:"decide_only,omitempty"\``（并在 `OpenSessionPermission` 透传）；
  2. 升级 `internal/hookrelay/permission.go`：
     - `AskUserQuestion`（`len(Questions) > 0`）维持原路径不改；
     - 普通 `PermissionRequest` 发完 heartbeat 后，若 `sess.HasPermissionHooks` 为真：即使 `waitReason == ""` 也调用 `OpenSessionPermission`（此时 `DecideOnly: true`；有 `waitReason` 时 `DecideOnly: false`）；
     - 收到响应 `d.State == "ANSWERED"`（大写，复用 `jobstore.DecisionAnswered` 等价常量）时立即打印 `PermissionJSON` 到 stdout 并退出（不写 pending marker、不轮询）；收到 `d.State == "ASK"` 时空 stdout 正常退出留给终端弹窗；收到 `d.State == "OPEN"` 时走既有 pending marker + 长轮询；出错时沿用降级退出留给终端弹窗；
  3. 升级 `internal/commands/tool.go` 中的 `hook-test` 子命令：支持 `--point job.interaction` 与 `--point session.permission`（提供内置默认样本 JSON 以便用户零准备试跑，同时支持 `--input` 自定义样本 JSON），打印 `mode`、`decision`、`option_id`/`suggestion_index`、`would_decide`、`outcome`；若新增任何包级 flag opts 须按 G053 同步登记 `internal/commands/flagreset_test.go`，若调整 Help/flag 文案须同步更新 `internal/commands/testdata/cli-help-zh-CN.rest.golden`；
  4. 编写聚焦单测：
     - `internal/hookrelay/permission_test.go`：模拟真实 hub HTTP（`httptest`），覆盖 `has_permission_hooks=false` 零额外请求、`has_permission_hooks=true` + `decide_only=true` 命中 `ANSWERED` 输出 `PermissionJSON`、未命中 `ASK` 空输出、中继模式命中零轮询、未命中转 `OPEN` 长轮询、以及旧版 CLI 无 `decide_only` 走 `WaitTurn` 兼容；
     - `internal/commands/tool_test.go`：经由真实 CLI 分发（`app.Run([]string{"tool", "hook-test", ...})`，满足 GR110）测试 `job.interaction` 与 `session.permission` 离线自测。
- 验证: 运行目录 `inhere-tools/gofer`：`go test -count=1 -run 'TestPermission.*Hook' ./internal/hookrelay && go test -count=1 -shuffle=on -run 'TestToolHookTest|TestFlagGlobalsRegistryComplete|TestZhRestCliHelpIsUnchanged' ./internal/commands`
  - 真实环境披露（`SR1402.1`）：Claude Code 宿主机实机弹窗联调在本离线计划中标记 `UNVERIFIED_REAL_ENV`（已通过真实子进程 hook + `httptest` server + `hookrelay` 全链路覆盖 `PermissionJSON` stdout 协议）。
- 完成标准: `hookrelay` 与 `commands` 聚焦单测 PASS，GR110 真实 CLI 分发测试、G053 `TestFlagGlobalsRegistryComplete` 与 `TestZhRestCliHelpIsUnchanged` 黄金文件门禁通过。
- 依赖: T06
- 推荐执行者: 标准实现 Agent

### T08 更新前端归因/配置展示、双语 i18n 与文档/Skill 并执行全量验证 Gate

- 文件: `internal/i18n/lang/zh-CN/err.ini`、`internal/i18n/lang/en/err.ini`、`web/src/i18n/pages/errors.ts`、`web/src/i18n/pages/settings.ts`、`web/src/i18n/pages/shared.ts`、`web/src/i18n/pages/today.ts`、`web/src/store/today.ts`、`web/src/views/Inbox.vue`、`web/src/views/Config.vue`、`web/src/utils/eventMeta.ts`、`web/src/components/InteractionCard.vue`、`web/src/components/SessionPermissionPrompt.vue`、`web/src/api/types.ts`、[docs/runbook/decision-hooks.md](../runbook/decision-hooks.md)、[docs/reference/http-api.md](../reference/http-api.md)、[docs/runbook/im-notification.md](../runbook/im-notification.md)、[docs/capabilities.md](../capabilities.md)、[skills/gofer-usage/references/server-config.md](../../skills/gofer-usage/references/server-config.md)、`config/gofer.example.yaml`、`CHANGELOG.md`
- 动作:
  1. **双语 i18n 与 `stale_card` 前端消费**：
     - 保持 `err.stale_card` 原有 `{status}` 模板不变（防止 6 个不传 `answered_by` 的旧写接口露出未替换占位符）；若新增错误码词条须同时逐字同步 `zh-CN/err.ini`、`en/err.ini` 与 `web/src/i18n/pages/errors.ts`（满足 `TestWebErrorDictMatchesCatalog`）；
     - 在 `web/src/i18n/pages/today.ts` 新增双语 key（如 `today.card.staleByHook`），并在 `web/src/store/today.ts` **与** `web/src/views/Inbox.vue` 两处 `isStaleCard(e)` 分支消费 `e.errParams?.answered_by`（以 `hook:` 开头时提示「该请求已由决策 hook `<name>` 处理」；严禁硬编码中文，满足 `i18n.test.ts` 与 `noHardcodedCjk.test.ts`）；
  2. **配置页与事件时间线修复**：
     - 更新 `web/src/api/types.ts`、`web/src/i18n/pages/settings.ts`（双语）与 `web/src/views/Config.vue`：展示 `mode`（`shadow` 试跑徽标 / `enforce`）、`allow_persistent` 与 `on_error` 全值（`deny` / `allow` / `ask` / `default`，修正原先三元把 `ask` 错显为拒绝的问题）；
     - 更新 `web/src/i18n/pages/shared.ts`（双语）与 `web/src/utils/eventMeta.ts`：修正 `job.decision_hook` 二元渲染，准确区分 `allow`、`deny`、`answer`、`reject`、`ask` 以及 `mode: "shadow"`（试跑标蓝/灰，绝不把 `reject`/`shadow` 错显示为“放行”）；
     - 在 `InteractionCard.vue` 与 `SessionPermissionPrompt.vue` 对 `answered_by` 为 `hook:<name>` 的已答卡显示「由决策 hook `<name>` 处理」归因徽标（词条入 `shared.ts`）；
     - 补充前端 Vitest 单测覆盖 `eventMeta` 新裁决值/`shadow` 与 `stale_card` `answered_by` 提示；
  3. **文档、配置示例与 Skill 同步（G031/G045/G046/G058）**：
     - 同步更新 [docs/runbook/decision-hooks.md](../runbook/decision-hooks.md)（D2/D3 stdin/stdout 协议、`mode: shadow` 试跑流程、`allow_persistent` 护栏、百毫秒级脚本建议与 `gofer tool hook-test` 示例，全部示例用 `<caller>` 通用占位符）；
     - 同步更新 [docs/reference/http-api.md](../reference/http-api.md)（`has_permission_hooks`、`decide_only`、`state: ANSWERED/OPEN/ASK`、`stale_card` `params.status`/`params.answered_by`）、[docs/runbook/im-notification.md](../runbook/im-notification.md)（D2/D3 自动放行零通知说明）、[docs/capabilities.md](../capabilities.md)（按 G058 **仅在「开发中（未发布）」节登记，不改文首适用版本号**）、[skills/gofer-usage/references/server-config.md](../../skills/gofer-usage/references/server-config.md)、`config/gofer.example.yaml`、`CHANGELOG.md`（Unreleased）；
  4. **全量验证 Gate**：运行 Go 全量测试（含 `TestWebErrorDictMatchesCatalog`）、`go vet`、分层依赖守卫、前端单测（含 `i18n.test.ts` 与 `noHardcodedCjk.test.ts`）与构建、以及 `idevstd lint --staged`（可选在 Linux Docker 补跑 `go test -race ./internal/job ./internal/sessionrelay ./internal/httpapi`）。
- 验证: 运行目录 `inhere-tools/gofer`：
  - `pnpm --dir web test && pnpm --dir web build`
  - `go vet ./... && go test -count=1 ./...`
  - `idevstd lint --staged`
- 完成标准: 前端单测与生产构建 PASS；Go 全量 `go vet` 与 `go test -count=1 ./...` 全绿；文档与 Skill 链接/脱敏（G031/G046）检查通过，`idevstd lint --staged` 无新增 error（4 个既有 >1000 行文件的存量 GR104 按 `SR1413` 披露并跟踪于 `gofer-7s4q`）。
- 依赖: T06、T07
- 推荐执行者: 标准实现 Agent

## 回滚与恢复

- **运行期秒级回滚**：本批能力为纯增量文件配置开关，运维将 `server.decision_hooks` 中 D2/D3 条目设为 `enabled: false` 或删除后执行 `gofer serve reload`，即可秒级回退至纯人工审批，不遗留任何脏表或不可逆数据。
- **代码回滚**：按 T01–T08 每任务一本地 atomic commit；任意波次出现异常可直接 `git revert` 对应提交范围，零数据库回滚风险（G057）。
- **恢复点**：每个任务完成后在 `gofer-t28g` 评论与 `gofer plan` todo 中更新进度；若采用 SUPMODE，按阶段写 `progress.json` 恢复检查点。

## 人工 Gate

1. **计划评审与批准 Gate（当前 Gate）**：本计划 `0.2` 须经独立评审并获用户明确批准（`批准计划 0.2`），批准本身**不授权**实施；
2. **实施执行 Gate**：需用户明确下达当前执行请求（如 `批准计划 0.2 并开始实施` 或启动 SUPMODE），才开始修改代码；
3. **外部/生命周期动作 Gate（如后续需要）**：`git push`、本地构建安装 `gofer.exe`、重启 `gofer-serve` 与发版均不在本计划授权内，完成后另行请求确认。

## 可追溯性

| 设计需求 / 决策 | 对应任务 | 验证证据 |
|---|---|---|
| D-01 / D-02：`on_error` 严格矩阵、`mode: shadow/enforce`、`allow_persistent`、`config.exec.write` | T01、T03 | `go test -run 'Test.*DecisionHook' ./internal/config`；`go test -run 'TestDecisionHook' ./internal/job` |
| D-02 / D-05：D2 `job.interaction` 本地锁外 + `OnRaised`/`pauseTurnClock`/`Auto` | T04 | `go test -run 'TestDecisionHookInteraction|TestApproval.*Hook' ./internal/job ./internal/runner/acp` |
| D-05：D2 远程 `injectInteraction` ↔ `WaitAnswer` 异步握手 + `Service.bg` 零泄漏 + `reject` 保守退回 `ask` | T04 | `go test -run 'TestRemoteInteraction.*Hook' ./internal/job` |
| D-03 / D-04：D3 服务端 `PreparePermission` + 延迟心跳通知（含 `LastMessage`）+ `InsertAnsweredDecision` + `RecordHookPermission` + 20s 硬预算 + 取消防孤儿卡 | T02、T05、T06 | `go test -run 'TestInsertAnsweredDecision' ./internal/jobstore`；`go test -run 'TestPermission|TestHeartbeat.*Defer' ./internal/sessionrelay`；`go test -run 'TestDecideSessionPermission' ./internal/job`；`go test -run 'TestSessionPermission' ./internal/httpapi` |
| D-03 / D-04：`hookrelay` 按 `has_permission_hooks` 走 `decide_only` + 大写 `ANSWERED`/`ASK`/`OPEN` + `hook-test` 离线自测 | T07 | `go test -run 'TestPermission.*Hook' ./internal/hookrelay`；`go test -shuffle=on -run 'TestToolHookTest|TestFlagGlobalsRegistryComplete|TestZhRestCliHelpIsUnchanged' ./internal/commands` |
| D-06：`AnswerInteractionIf`（含驱逐/终态）+ `AnswerPermissionIf` 原子化 + `409 stale_card` `errorBody.params` + 前端归因与展示修复 | T05、T06、T08 | `go test -run 'TestAnswerInteractionIf' ./internal/job`；`go test -run 'TestInteractionAnswer|ChecksTheCardFingerprint' ./internal/httpapi`；`pnpm --dir web test && pnpm --dir web build` |
| G031/G045/G046/G058 文档、配置示例与 Skill 同步 + 全量回归 | T08 | `go vet ./... && go test -count=1 ./...`；`idevstd lint --staged` |

## 完成 Gate 与剩余工作

- **完成条件**：T01–T08 全部本地原子提交，Go 全量测试 + `go vet` + Web 测试/构建 + `idevstd lint --staged` 全绿，且在 `gofer-t28g` 留痕；
- **剩余工作（延期项，不阻塞关闭 `gofer-t28g`）**：
  - `gofer-7s4q`：按职责拆分 4 个既有 >1000 行 Go 文件（GR104 技术债）；
  - `SPEC-10`：会话抽屉对高频自动放行权限记录的折叠/分流展示；
  - `gofer-5hdh`、`gofer-psf5` 及 `gofer-ds7i` 的 workflow 返工轮次部分（留待下一批）；
  - 实机 Claude Code 宿主机弹窗端到端人工冒烟（待用户授权本地构建安装与重启 `gofer-serve` 后进行）。
