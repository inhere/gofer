<!-- template_id: plan; template_version: 1.3.1 -->
# Antigravity CLI（agy / agy-acp）原生支持实施计划

> 状态：Draft 0.1 / 已批准（用户 2026-12-21「批准计划 0.1 并开始实施」）
> issue：gofer-5fi3；设计：[2026-12-21-agy-native-support-design.md](../design/2026-12-21-agy-native-support-design.md)（0.2，已批准）
> 思考模式：RIGOROUS。核心目标：按设计 0.2 在 `inhere-tools/gofer` 中落地 `agy` / `agy-acp` 原生支持，完整覆盖内置模板与轻量 `ProjectorAgy`、`transcript_dialect: agy` 与用量采集、`gofer hook agy`、`gofer init hooks --agent agy`、`gofer repo prime --hook-json --agent agy`、`ANTIGRAVITY_CONVERSATION_ID` 识别与隔离，以及文档/skill 同步。scope freeze：严格冻结在设计 0.2 范围与非目标内，不新增 HTTP 路由、不改 DB schema、不改 `gofer repo init`、不改 Web 专属 UI、不实现 `PreToolUse` 注入。review budget：Full 暴露度，按 ledger 2.2.0 规则（第 1 轮全 PASS 且无 `CORE_BLOCKING` 即停；第 2 轮起逐轮对应开放 blocker，上限 8 轮）。

## 修订记录

| 版本 | 日期 | 作者 | 摘要 |
|---|---|---|---|
| 0.1 | 2026-12-21 | Antigravity | 初稿：按设计 0.2 拆分为 6 个原子任务与验证门禁 |

> 仅语义变化递增版本；纯 identity/provenance/元数据纠正沿用原版本，并在 Git/进度记录中留痕。

## 目标与完成定义

目标：在 `inhere-tools/gofer` 交付原生 Antigravity CLI（`agy` / `agy-acp`）支持，使本机无需手写 agent 配置与外部 Python hook 适配脚本即可完成 job 执行、会话中继、记忆注入、transcript 整理与用量统计。

完成定义：T1–T6 全部完成标准满足；相关包测试、`go build ./...`、`go vet ./...`（linux/windows/darwin）、`internal/changelog` 与 CLI golden 测试全绿；SR1433 反向验证通过；本机真实 `agy` 边界验证（SR1402.1）通过；`skills/gofer-usage/`、`CHANGELOG.md`（未发布节）与设计稿实施记录同步完成。

## 范围、排除项与授权

范围：设计 0.2「范围」1–7 项（内置 `agy` / `agy-acp` 模板与默认表、轻量 `ProjectorAgy`、`transcript_dialect: agy` 与末条回复/增量用量、`gofer hook agy`、`gofer init hooks --agent agy`、`gofer repo prime --hook-json --agent agy`、`ANTIGRAVITY_CONVERSATION_ID` 识别与环境隔离、文档与 skill 同步）。

排除项：设计 0.2「非目标」全部（`PreToolUse` 上下文注入、`gofer repo init` 自动写 `.agents/hooks.json`、`SessionEnd`、`PostToolUse` 基于 stdout 的自动 job watch、`agy` 瞬态错误模式与 `deliver_command`、HTTP 路由 / DB schema / Web 专属界面）。

授权边界：本计划获批并收到明确执行请求后，仅在 `inhere-tools/gofer` 本地仓库按功能点原子提交（SR1211）；**不** push 远端、**不**打 tag/发版、**不**替换生产 `gofer` 二进制或重启生产 server/worker、**不**修改用户 `~/.gemini/config/hooks.json`（实测统一使用临时目录与隔离配置）。

- `host_or_non_offline_action=REQUIRED`

## 输入与批准证据

- 设计 0.2：[2026-12-21-agy-native-support-design.md](../design/2026-12-21-agy-native-support-design.md)（用户 2026-12-21 回复「Q1 按建议，Q2 选轻量 ProjectorAgy，更新设计并开始编写实施计划」批准进入规划）。
- Issue：`gofer-5fi3`（`inhere-tools/gofer/.gofer/tracker/issues.jsonl`）。
- 上游参考：Antigravity `hooks.md` 协议说明与本机 `agy 1.6.1` / `transcript.jsonl` 采样事实。

## Capability Discovery

### Capability decisions

| capability_id | required_capability | searched_candidates | direct_reuse | thin_adapter_or_owner_extension | decision | proven_gap | duplication_and_lifecycle_risk |
|---|---|---|---|---|---|---|---|
| CAP-01 | 内置 `agy`/`agy-acp` 模板与 NDJSON 投影 | `internal/agent/{templates,registry,session_family}.go`、`internal/config/readonly.go`、`internal/runner/ndjsonfilter/{projector,meter}.go` | 否 | 在既有 `builtinTemplates`/默认表及 `ndjsonfilter` 扩展 `ProjectorAgy` | OWNER_EXTENSION | 现有 `genericProjector` 不识别 `event`/`conversation_id` 且无法过滤 `ACTIVE` `step_update` 逐 token 碎片 | 无：全部在既有 owner 包内扩展，复用 `Filter` 管线与 `Resolve` 机制 |
| CAP-02 | `agy` hook 协议收发与安装卸载 | `internal/hookrelay/{payload,run,install,install_ext,transcript,usage}.go`、`hooks/embed.go`、`internal/commands/{hook,config,repo}.go` | 否 | 在 `internal/hookrelay` 新增 `agy.go` 与 `hooks/agy.hooks.json`，扩展 `repo prime` cwd 透传与 `*TrackerPrimeAt` | OWNER_EXTENSION | Antigravity 使用 camelCase 严格 protojson、顶层命名 hook 组及双级不同路径，无法直接复用 Claude snake_case 读写 | 无：复用 `hookrelay.Run` 全量中继/信箱/记忆引擎，仅在边界做协议编解码 |
| CAP-03 | `transcript_dialect: agy` 工作项整理与会话用量 | `internal/config/agent_integration.go`、`internal/work/transcript/transcript.go`、`internal/hookrelay/{transcript,usage}.go` | 否 | 在既有方言表与解析器增加 `agy` 分支 | OWNER_EXTENSION | 现有方言仅覆盖 `claude`/`codex`/`omp`/`generic`，不识别 `USER_INPUT`/`PLANNER_RESPONSE` 顶层 token 字段 | 无：复用 `ReadTail`/`Format`/`usageCollector` 偏移与去重框架 |
| CAP-04 | `ANTIGRAVITY_CONVERSATION_ID` 会话自动识别与 job 隔离 | `internal/client/plan_autobind.go`、`internal/job/credential.go` | 是 | 原位追加切片常量元素 | DIRECT_REUSE | none | 无：沿用既有 `AgentSessionEnvKeys` 与 `DefaultJobEnvDeny` 列表 |

### New module candidates

| candidate_id | capability_id | proposed_module | searched_candidates | direct_reuse_gap | thin_adapter_or_owner_extension_gap | proven_gap | unique_owner_and_lifecycle | deletion_or_merge_handling |
|---|---|---|---|---|---|---|---|---|
| NONE | none | none | none | none | none | none | none | none |

### Rejected new tools

| rejected_candidate | capability_id | deletion_test_and_reason |
|---|---|---|
| NONE | none | none |

## 前置检查与 fail-closed 条件

- **Workspace baseline**：
  - Git root：`inhere-tools/gofer`
  - Branch：`main`
  - HEAD：`d5e9d493`（`test(seat): reset the flag globals in seatTestStub`）
  - Working tree status：`M .gofer/tracker/issues.jsonl`（本会话创建的 `gofer-5fi3`）、`?? docs/design/2026-12-21-agy-native-support-design.md`、`?? docs/plans/2026-12-21-agy-native-support-plan.md`；无他人在途修改。
  - 环境依赖：Go `1.26.0`；T6 真实验证需本机 PATH 上存在 `agy` 可执行文件。
  - Expected paths/symbols：见下方 T1–T5 精确文件列表与接口签名。
- **Fail-closed 条件**：
  1. 实施前先执行 `idevstd load --delivery semantic ... --task implement --task test --task git --mutating` 并通过 `resolve --response verify` fingerprint Gate；任一失败即停。
  2. 开始前若发现预期外 dirty 文件（不属于本会话 `gofer-5fi3` 及本设计/计划文档），按 `Ownership Conflict` 立即停止。
  3. 实施中若发现需要改 DB schema、新增 HTTP 路由/权限或修改非目标模块，按 `Semantic Amendment` 停止并回到设计/计划评审 Gate。
  4. T1–T5 每完成一个原子任务先跑聚焦验证再创建本地原子提交（SR1211 / SR1206），暂存前核对 `git diff --cached --name-only` 仅含该任务 owner 文件。

## 波次与依赖

- **波次 1（基础与数据层）**：T1（内置模板、`ProjectorAgy`、`transcript_dialect` 校验、环境变量识别与隔离）与 T2（`transcript` 轮次解析 + `hookrelay` 末条回复/增量用量），T2 依赖 T1 的 `TranscriptDialects` 与 `AgentAgy` 常量约定（单 Agent 顺序执行：T1 → T2）。
- **波次 2（Hook 协议与 CLI 入口）**：T3（`gofer hook agy` 原生解析与严格 protojson 输出）依赖 T2；T4（`hooks/agy.hooks.json`、`gofer init hooks --agent agy`、`gofer repo prime --hook-json --agent agy`、i18n 与 golden）依赖 T3。
- **波次 3（文档与终验）**：T5（`skills/gofer-usage/` 与 `CHANGELOG.md` 同步）依赖 T4；T6（全量测试、跨平台 vet、SR1433 反向验证、SR1402.1 真实 `agy` 边界验证与 issue 收尾）依赖 T5。

## 任务

### T1 内置 `agy` / `agy-acp` 模板、轻量 `ProjectorAgy` 与会话环境变量隔离

- 文件: `internal/runner/ndjsonfilter/{projector.go,meter.go,agy_projector_test.go}`；`internal/agent/{templates.go,registry.go,session_family.go,templates_test.go,session_family_test.go,agy_test.go}`；`internal/config/{readonly.go,agent_integration.go,readonly_test.go,agent_integration_test.go}`；`internal/client/{plan_autobind.go,suga_session_test.go}`；`internal/job/{credential.go,credential_env_test.go}`；`internal/mcpserver/backend_client_test.go`。
- 动作:
  1. `internal/runner/ndjsonfilter/projector.go`：新增常量 `ProjectorAgy = "agy"` 与 `agyProjector`（接入 `newProjector`）：
     - 按 `firstString(ev.obj, "event", "type")` 分发；
     - `"init"`：提取 `conversation_id`（优先顶层，次选 `init.conversation_id`）置 `em.Session` 触发 `OnSession`，输出紧凑 `eventLine("init")`（含 `conversation_id`/`cwd`/`permission_mode`/`tool_count`）；
     - `"step_update"`：读取 `step_update` 子对象；`state == "ACTIVE"` 时若 `step_type == "agent_response"` 且 `text_delta != ""` 则按 `step_index` 累加到 `lastBuf` 并返回空 `emission{}` 丢弃噪声行；非 `ACTIVE`（如 `"DONE"`）时追加尾部 `text_delta`（若 `agent_response` 更新 `lastText`），输出紧凑 `eventLine("step_update")`（含 `step_index`/`state`/`step_type`/`duration_seconds`/`usage`）；
     - `"result"`：提取 `result.response` 置 `finalText`、`result.conversation_id`（或顶层）作兜底 `Session`、`usageAt(ev.obj, runner.UsageSourceNDJSONPrefix+"agy", "result", "usage")` 置 `Usage`，输出紧凑 `eventLine("result")`（含 `status`/`duration_seconds`/`num_turns`/`usage`）；
     - 其他未知事件：返回 `emission{Verbatim: ev.raw}`；
     - `final()`：优先 `finalText`，否则回退 `lastText`（处理超时/中断未吐 `result` 行场景）。
  2. `internal/runner/ndjsonfilter/meter.go`：`meterEvent` 增加 `ProjectorAgy` 分支——`step_update` 且 `state == "DONE"` 带 `step_update.usage` 时 `f.meter.AddTurn()` 并累加运行中 tally；`result` 行用 `result.usage` 调用 `f.meter.SetTally`。
  3. `internal/agent/templates.go`：新增 `builtinTemplates["agy"]`（`cli-agent`，`Command: "agy"`，`Args` 为 `--output-format stream-json --dangerously-skip-permissions -p <prompt 占位符>`，`InteractiveArgs: []string{}`，`OutputFormat: config.OutputFormatNDJSON`，不设 `Detect`）与 `builtinTemplates["agy-acp"]`（`acp-agent`，`Command: "agy"`，`Args: ["acp"]`，`ACP: &config.ACPConfig{Modes: map[string]string{"read_only": "plan"}}`，不设 `Detect`）。同步更新 `templates_test.go` 的 `TestBuiltinTemplatesTable` 与 `TestInteractiveCapableTemplatesPassJobGate`。
  4. `internal/agent/registry.go`：新增 `builtinSessionDefaults["agy"]`（`SessionCapture: ` + "`\"conversation_id\":\"([0-9a-f-]+)\"`" + `、`SessionResume` 使用 `--output-format stream-json --dangerously-skip-permissions --conversation <session_id 占位符> -p <prompt 占位符>`、`SessionResumeInteractive` 使用 `--conversation <session_id 占位符>`、`AddDirArgs` 使用 `--add-dir <dir 占位符>` 不带 `:ro` 后缀、`ExitKeys: ["/exit", "enter"]`）与 `builtinNDJSON["agy"]`（`projector: ndjsonfilter.ProjectorAgy`）。
  5. `internal/agent/session_family.go`：`builtinSessionFamilies` 新增 `"agy": "agy"` 与 `"agy-acp": "agy"`；更新 `session_family_test.go`。
  6. `internal/config/readonly.go`：`builtinReadOnlyArgs["agy"] = ["--mode", "plan"]`、`builtinModelArgs["agy"]` 使用 `--model <model 占位符>`；`internal/config/agent_integration.go`：`TranscriptDialects` 增加 `"agy"`；补全单测。
  7. `internal/client/plan_autobind.go`：`AgentSessionEnvKeys` 末尾追加 `"ANTIGRAVITY_CONVERSATION_ID"`；`internal/job/credential.go`：`DefaultJobEnvDeny` 追加 `"ANTIGRAVITY_CONVERSATION_ID"`；更新 `suga_session_test.go`、`credential_env_test.go`、`mcpserver/backend_client_test.go`（与环境变量清空列表）。
  8. 补充 `internal/agent/agy_test.go`（覆盖 `Resolve` 注入与 `injected` 标记、`WithModelArgs` 插在 `-p` 之前、`read_only_args`/`add_dir_args`/`session_resume`/`agy-acp` read_only mode）与 `internal/runner/ndjsonfilter/agy_projector_test.go`（覆盖 `init` `OnSession`、`ACTIVE` 丢弃、`DONE` 保留、`result.response` + `result.usage`、中断回退 `lastText`、未知事件透传、`meterEvent`）。
- 验证: 在 `inhere-tools/gofer` 运行：
  - `go test -count=1 ./internal/runner/ndjsonfilter -run Agy`
  - `go test -count=1 ./internal/agent -run 'TestAgy|TestBuiltinTemplates|TestSessionFamily|TestInteractiveCapable'`
  - `go test -count=1 ./internal/config -run 'TestBuiltinReadOnly|TestAgentIntegration'`
  - `go test -count=1 ./internal/client -run 'TestAgentSessionEnvKeys|TestSuga'`
  - `go test -count=1 ./internal/job -run 'TestDefaultJobEnvDeny|TestCredentialEnv'`
  - `go test -count=1 ./internal/mcpserver -run 'TestBackendClient'`
- 完成标准: 上述聚焦测试全绿；`agy` / `agy-acp` 模板与默认表完整且不写 `Detect`；`ANTIGRAVITY_CONVERSATION_ID` 同时在 `AgentSessionEnvKeys` 与 `DefaultJobEnvDeny` 生效；本地原子提交。
- 依赖: 无。

### T2 `transcript_dialect: agy` 轮次解析、hook 末条回复与会话增量用量

- 文件: `internal/work/transcript/{transcript.go,agy_test.go}`；`internal/hookrelay/{payload.go,transcript.go,usage.go,run.go,agy_transcript_usage_test.go}`。
- 动作:
  1. `internal/work/transcript/transcript.go`：
     - 新增常量 `DialectAgy = "agy"`；
     - `Resolve` 接受 `DialectAgy`；`DialectFor` 增加 `strings.HasPrefix(a, "agy") -> DialectAgy`；
     - `sniff(o)` 识别 `type == "USER_INPUT"`（`source == "USER_EXPLICIT"`）或 `type == "PLANNER_RESPONSE"`（`source == "MODEL"`）返回 `DialectAgy`；
     - 新增 `parseAgy(o)`：
       - `type == "USER_INPUT"` 且 `source == "USER_EXPLICIT"`：提取 `content`；若含 `<USER_REQUEST>...</USER_REQUEST>` 则截取其内部正文（过滤 `<ADDITIONAL_METADATA>` / `<USER_SETTINGS_CHANGE>`），再经 `injected()` 判定后输出 `RoleUser`；
       - `type == "PLANNER_RESPONSE"` 且 `source == "MODEL"`：对 `tool_calls` 数组中每项 `{name, args}` 输出 `RoleTool`（复用 `toolNote`）；对非空 `content` 输出 `RoleAssistant`；
       - `GENERIC` / `SYSTEM_MESSAGE` 等其余类型忽略。
  2. `internal/hookrelay/payload.go`：先声明常量 `AgentAgy = "agy"`（供 `transcript.go` / `usage.go` / `run.go` 引用）。
  3. `internal/hookrelay/transcript.go`：
     - 新增导出函数 `LastAssistantTextForDialectIn(lang i18n.Lang, dialect, path string, maxBytes int) (string, error)`；既有 `LastAssistantText` / `LastAssistantTextIn` 保持签名不变并委托 `DialectClaude`（兼容无破坏）；
     - 当 `dialect == AgentAgy` 时逆序扫描尾部行，匹配 `source == "MODEL" && type == "PLANNER_RESPONSE"` 且 `strings.TrimSpace(content) != ""`，按 `truncate(lang, text, maxBytes)` 返回；
     - 更新 `internal/hookrelay/run.go` 中 `lastMessage()` 与 `postToolUse()` 进度汇报两处改调 `LastAssistantTextForDialectIn(r.lang(), r.p.dialect(), r.p.TranscriptPath, ...)`。
  4. `internal/hookrelay/usage.go`：
     - `usageSupported(dialect)` 纳入 `AgentAgy`；
     - `scanFile` 增加 `case AgentAgy: c.agyLine(line, sub, delta)`；
     - 实现 `agyLine`：先按 `bytes.Contains(line, []byte("PLANNER_RESPONSE"))` 快速过滤（**不**要求 `"usage"` 键）；解析 `step_index`、`source`、`type`、`model`、`input_tokens`、`cache_read_tokens`、`output_tokens`；仅处理 `type == "PLANNER_RESPONSE"` 且 `(source == "" || source == "MODEL")`；若三项 token 均为 0 则跳过；构造 `rusage.Usage`（`TotalTokens = Input + CacheRead + Output`，`Source = sourceFor(AgentAgy)`），以 `fmt.Sprintf("step:%d", row.StepIndex)` 经 `claimUsage` 去重/增量化后调用 `addUsage(delta, sub, row.Model, u)`。
  5. 编写 `internal/work/transcript/agy_test.go` 与 `internal/hookrelay/agy_transcript_usage_test.go` 覆盖上述全部路径与重复 `step_index` 增长、增量偏移重启不重计场景。
- 验证: 在 `inhere-tools/gofer` 运行：
  - `go test -count=1 ./internal/work/transcript -run Agy`
  - `go test -count=1 ./internal/hookrelay -run 'TestAgyTranscript|TestAgyUsage'`
- 完成标准: 工作项 transcript 正确解析与嗅探 `agy`；`LastAssistantTextForDialectIn` 在工具调用步之后仍能定位最近一条非空 `PLANNER_RESPONSE` 正文；`agyLine` 增量统计准确且重复扫描不双算；本地原子提交。
- 依赖: T1。

### T3 `gofer hook agy` 原生协议解析与严格 protojson 输出

- 文件: `internal/hookrelay/{payload.go,run.go,agy.go,agy_test.go}`；`internal/commands/{hook.go,hook_agy_test.go}`。
- 动作:
  1. `internal/hookrelay/payload.go`：`ValidAgent` 纳入 `AgentAgy`（更新错误提示文案含 `agy`）；`Payload` 增加字段 `RawEvent string`（保存调用方原始事件名如 `PreInvocation` / `Stop`，供输出侧判断严格 protojson 形态）。
  2. `internal/hookrelay/run.go`：`CatchUpAgent` 纳入 `AgentAgy`；`peerIdentity()` 对非 Claude dialect（含 `AgentAgy`）跳过 `~/.claude/sessions` 读盘。
  3. 新建 `internal/hookrelay/agy.go`：
     - `ParseAgyPayload(r io.Reader) (Payload, error)`：读取上限 `maxStdin` 的 camelCase JSON（`conversationId`, `workspacePaths`, `transcriptPath`, `lastUserInput`, `hookEventName`, `cwd`, `invocationNum`, `toolCall{id, name, args}`, `terminationReason`, `continuationActive`）；`cwd` 为空回退 `workspacePaths[0]`；
       - `SessionStart` → `Event="SessionStart", Source="startup"`；
       - `PreInvocation`：`invocationNum == 0` → `Event="UserPromptSubmit", Prompt=lastUserInput`；`invocationNum > 0` → `Event=""`（no-op）；
       - `PostToolUse` → `Event="PostToolUse", ToolName=toolCall.name, ToolInput=toolCall.args, ToolCommand=extractCommandLine(toolCall.args)`（支持 `CommandLine` 与 `command`）；
       - `PreToolUse` → `Event=""`（`RawEvent="PreToolUse"`，由入口直接输出 `{"decision":"allow"}`）；
       - `Stop`：`terminationReason == "USER_CANCELED"` → `Event="Interrupt"`；其他非空且非 `"NO_TOOL_CALL"` → `Event=""`（不阻塞）；`"NO_TOOL_CALL"` 或空 → `Event="Stop", StopHookActive=continuationActive`；
       - 缺失 `conversationId` 或 `hookEventName` 返回明确错误。
     - 严格 protojson 渲染函数（无多余键）：
       - `AgyInjectJSON(ctx string) []byte`：空串返回 `{}`，非空返回 `{"injectSteps":[{"systemMessage":{"systemMessage":ctx}}]}`；
       - `AgyStopJSON(blocked bool, reason string) []byte`：`blocked && reason != ""` 返回 `{"decision":"continue","reason":reason}`，否则返回 `{"decision":""}`；
       - `AgyPreToolJSON() []byte`：返回 `{"decision":"allow"}`；
       - `AgyEmptyJSON(rawEvent string) []byte`：`Stop` 返回 `{"decision":""}`，`PreToolUse` 返回 `{"decision":"allow"}`，其余返回 `{}`。
  4. `internal/commands/hook.go`：
     - 更新 `NewHookCmd` 参数说明加入 `agy`；
     - `hookInsideJob()` 命中且 `agent == hookrelay.AgentAgy` 时先输出 `{}` 再返回 nil（避免 Antigravity 对空 stdout 报解析错误）；
     - `agent == hookrelay.AgentAgy` 分支调用 `hookrelay.ParseAgyPayload(os.Stdin)`；
     - 对 `p.Event == ""` / `IgnoredCwd` / `no client` 等提前返回分支，当 `agent == hookrelay.AgentAgy` 时均写入 `hookrelay.AgyEmptyJSON(p.RawEvent)` + `\n`；
     - `hookrelay.Run` 完成后，当 `agent == hookrelay.AgentAgy` 时按 `p.RawEvent` 输出严格 protojson（`Stop` → `AgyStopJSON(res.Blocked, res.Reason)`；`SessionStart` / `PreInvocation` → `AgyInjectJSON(res.Context)`；其余 → `AgyEmptyJSON(p.RawEvent)`），绝不输出 `hookSpecificOutput` 或 `"decision":"block"`。
  5. 编写 `internal/hookrelay/agy_test.go` 与 `internal/commands/hook_agy_test.go`（经真实 `app.Run([]string{"hook", "agy"})` 分发测试 GR110，断言所有事件输出均为严格合法 protojson、无未知字段）。
- 验证: 在 `inhere-tools/gofer` 运行：
  - `go test -count=1 ./internal/hookrelay -run 'TestParseAgy|TestAgyHook|TestCatchUp'`
  - `go test -count=1 ./internal/commands -run 'TestHookAgy'`
- 完成标准: `gofer hook agy` 全部事件及异常/旁路分支均输出严格合法 protojson；`PreInvocation(invocationNum>0)` 零网络请求秒返 `{}`；`Stop` 阻塞输出 `"continue"`；本地原子提交。
- 依赖: T2。

### T4 `gofer init hooks --agent agy`、`hooks/agy.hooks.json` 与 `gofer repo prime --hook-json --agent agy`

- 文件: `hooks/{agy.hooks.json,embed.go}`；`internal/hookrelay/{install.go,install_command.go,agy.go,agy_install_test.go}`；`internal/commands/{config.go,repo.go,hook_init_agy_test.go,repo_prime_agy_test.go}`；`internal/i18n/lang/{zh-CN,en}/{cli_setup.ini,cli_job.ini}`；`internal/commands/testdata/cli-help-zh-CN*.golden`。
- 动作:
  1. 新增 `hooks/agy.hooks.json` 并在 `hooks/embed.go` 嵌入 `var AgyHooks []byte`（顶层 `"gofer"` 对象：`SessionStart` 含 `gofer hook agy`、`PreInvocation` 含 `gofer hook agy`、`PostToolUse` 含 `matcher: "run_command"` 分组、`Stop` 含 `gofer hook agy --wait 7140` timeout 7200）。
  2. `internal/hookrelay/install.go` & `agy.go` & `install_command.go`：
     - `TemplateFor(AgentAgy)` 返回 `hooks.AgyHooks`；
     - `ConfigFileFor(AgentAgy, dir)` 返回 `filepath.Join(dir, ".agents", "hooks.json")`；
     - `GlobalConfigFileFor(AgentAgy, home)` 返回 `filepath.Join(home, ".gemini", "config", "hooks.json")`；
     - 新增显式路径入口 `InstallTrackerPrimeAt(agent, path string) (bool, error)`、`RemoveTrackerPrimeAt(agent, path string) (bool, error)`、`HasTrackerPrimeAt(agent, path string) bool`，既有 `InstallTrackerPrime`/`RemoveTrackerPrime`/`HasTrackerPrime` 委托之；
     - 实现 `installAgy(path, remove, force)`、`hasAgyRelayHooksAt(path)`、`installAgyTrackerPrime(path)`、`removeAgyTrackerPrime(path)`、`hasAgyTrackerPrime(path)`：
       - 只读写顶层 `"gofer"` 命名块，原样保留同文件其他顶层键；
       - 全量安装写入 `"gofer"` 块后，`InstallTrackerPrimeAt(AgentAgy, path)` 将 `gofer repo prime --hook-json --agent agy` 写入 `gofer.SessionStart` 扁平数组首位（幂等不重复）；
       - `--remove` 清除 `"gofer"` 中 gofer 自有条目，块空则删 `"gofer"` 键，文档空留 `{}` 不删文件；
       - `--prime-only` 仅管理 `gofer.SessionStart` 的 prime 命令，跳过 `InstallCommandMemory` / `RemoveCommandMemory`；
     - `SessionRelayInstalled` 纳入 `AgentAgy`（项目 `.agents/hooks.json` 与用户 `~/.gemini/config/hooks.json`）；
     - `PostInstallNotesIn` 增加 `AgentAgy` 分支（中英成对 i18n key：`cli.setup.hooks.hook_note_agy_scope`、`cli.setup.hooks.hook_note_agy_limits`）。
  3. `internal/commands/config.go`：
     - `NewInitCmd` 帮助文本及 `runInitHooks` `switch` 增加 `hookrelay.AgentAgy` 与 `--agent all` 纳入 `AgentAgy`；
     - `runInitHooks` 中 `--prime-only` 与全量安装后的 prime 写入改调 `InstallTrackerPrimeAt(agent, path)` / `RemoveTrackerPrimeAt(agent, path)`，且对 `AgentAgy` 跳过 `InstallCommandMemory` / `RemoveCommandMemory`；
     - `hookAgentDir(path)` 识别 `<home>/.gemini/config/hooks.json` 时返回 `<home>/.gemini`（避免新装 Antigravity 仅有 `~/.gemini` 尚未建 `config/` 时被 `--agent all` 误跳过）。
  4. `internal/commands/repo.go`：
     - `parsePrimeHookStdin(data []byte) (sid, source, cwd string)` 同时兼容 `session_id`/`conversationId`、`source`、`cwd`/`workspacePaths[0]`；
     - `repo prime` 当 `asJSON` 时：
       - 若 `strings.EqualFold(primeAgent, hookrelay.AgentAgy)` 且 `hookInsideJob()` → 输出 `{}` 直接返回；
       - **先**读 stdin（在 `tracker.Discover` 之前），得到有效目录 `hookCwd` 时作为 `root` 显式透传给 `tracker.Discover(root, "")`、`primeWithServerContext`、`primeRefocusSection`、`primeSynthesisSection`、`primeGlobalSection`（不改全局 `os.Chdir`）；
       - 输出阶段若 `strings.EqualFold(primeAgent, hookrelay.AgentAgy)`：非空正文输出 `{"injectSteps":[{"systemMessage":{"systemMessage":body}}]}`，空或错误输出 `{}`；其他 agent 输出保持原样。
  5. 更新 `internal/i18n/lang/{zh-CN,en}/{cli_setup.ini,cli_job.ini}` 与 `internal/commands/testdata/cli-help-zh-CN*.golden`（若帮助文案变更），保证 `TestCLIHelpGolden` 与 i18n 一致性测试全绿。
  6. 编写 `internal/hookrelay/agy_install_test.go`、`internal/commands/hook_init_agy_test.go`、`internal/commands/repo_prime_agy_test.go`（含经 `app.Run` 的 GR110 测试、非项目 cwd 跑 `repo prime --hook-json --agent agy`、保留同文件其他命名组测试）。
- 验证: 在 `inhere-tools/gofer` 运行：
  - `go test -count=1 ./internal/hookrelay -run 'TestAgyInstall|TestAgyPrime|TestSessionRelayInstalled'`
  - `go test -count=1 ./internal/commands -run 'TestInitHooksAgy|TestRepoPrimeAgy|TestCLIHelp|TestCLII18n'`
- 完成标准: 用户级/项目级安装卸载、`--prime-only`、`--agent all` 均幂等且不破坏同文件其他命名组；非项目 cwd 下的 `repo prime --hook-json --agent agy` 能准确找到 stdin `cwd` 的 tracker 并输出严格 `injectSteps` JSON；golden 与 i18n 测试全绿；本地原子提交。
- 依赖: T3。

### T5 文档与 Skill 同步（G045 / G046）与私有名检查（G031）

- 文件: `skills/gofer-usage/references/{commands.md,sessions-relay.md,server-config.md}`；`CHANGELOG.md`。
- 动作:
  1. [skills/gofer-usage/references/commands.md](../../skills/gofer-usage/references/commands.md)：补充 `gofer init hooks --agent agy`、`gofer hook agy`、`gofer repo prime --hook-json --agent agy` 与 `ANTIGRAVITY_CONVERSATION_ID` 说明（通用平台视角，G046）。
  2. [skills/gofer-usage/references/sessions-relay.md](../../skills/gofer-usage/references/sessions-relay.md)：补充 Antigravity (`agy`) hook 安装路径（`~/.gemini/config/hooks.json` / `.agents/hooks.json`）、支持事件与协议限制（不支持 `PreToolUse` 注入、无 `SessionEnd`、依赖 `offline_after_sec`）。
  3. [skills/gofer-usage/references/server-config.md](../../skills/gofer-usage/references/server-config.md)：补充内置 `agy` / `agy-acp` 模板、`session_family: agy` 与 `transcript_dialect: agy` 说明。
  4. [CHANGELOG.md](../../CHANGELOG.md)：在 `## [未发布]` → `### 新增` 下新增一条用户可见条目（引用 `gofer-5fi3`，按既有文风）。
  5. 检查无个人路径、私有项目名或内部环境信息（G031 / G046）。
- 验证: 在 `inhere-tools/gofer` 运行：
  - `go test -count=1 ./internal/changelog/...`
  - `idevstd lint`（工作区根目录运行，确认无新增 error/warn）
- 完成标准: skill references 与 CHANGELOG 同步完成且无私有信息；changelog 与 lint 检查通过；本地原子提交。
- 依赖: T4。

### T6 全量验证、反向验证（SR1433）与本机真实 `agy` 边界验证（SR1402.1）

- 文件: [2026-12-21-agy-native-support-design.md](../design/2026-12-21-agy-native-support-design.md)（末尾补「实施记录」）；`.gofer/tracker/issues.jsonl`（更新 `gofer-5fi3` 评论与关闭）。
- 动作:
  1. 跨平台构建与静态检查：`go build ./...`、`go vet ./...`、`GOOS=linux go vet ./...`、`GOOS=darwin go vet ./...`、`GOOS=windows go vet ./...`。
  2. 受影响全部包测试：`go test -count=1 ./internal/runner/ndjsonfilter/... ./internal/agent/... ./internal/config/... ./internal/client/... ./internal/job/... ./internal/work/transcript/... ./internal/hookrelay/... ./internal/commands/... ./internal/mcpserver/... ./internal/changelog/...`。
  3. **反向验证（SR1433）**：临时破坏两处关键不变量——(a) 从 `DefaultJobEnvDeny` 临时移除 `ANTIGRAVITY_CONVERSATION_ID`，运行对应隔离测试确认 `FAIL`（非编译错误）；(b) 将 `AgyStopJSON` 的 `"continue"` 临时改为 `"block"`，运行对应 hook 测试确认 `FAIL`——随后立即还原并复跑变绿。
  4. **本机真实 `agy` 边界验证（SR1402.1）**：使用分支级缓存目录 `tmp/_cache/main/build/gofer.exe` 构建二进制，在隔离临时配置目录（不碰生产配置与 `~/.gemini/config/hooks.json`）实测：
     - `gofer.exe agent detect` 识别本机 `agy` 与 `agy-acp` 为内置 `injected` 且可用；
     - 用真实 `agy --output-format stream-json --mode plan -p "reply OK"` 输出喂过 `ProjectorAgy` / 验证真实输出格式匹配；
     - 在非项目目录（模拟 `~/.gemini/config`）通过管道喂真实 camelCase `SessionStart` / `PreInvocation(0)` / `PreInvocation(1)` / `Stop` JSON 给 `gofer.exe repo prime --hook-json --agent agy` 与 `gofer.exe hook agy`，确认输出严格合法 protojson 且准确发现 `inhere-tools/gofer` tracker；
     - 若本机无法连通外部模型导致某项真实验证受限，按 SR1402.1 写明 `UNVERIFIED_REAL_ENV` 披露。
  5. 在设计文档末尾补写「实施记录」，评论并关闭 `gofer-5fi3`，精确提交 tracker 与实施记录更新。
- 验证: 上述构建、跨平台 vet、测试、反向验证与真实 `agy` 管道命令全部通过；`git status --short` 干净；`idevstd lint --staged` 通过。
- 完成标准: 全部验证命令通过并留痕；设计稿实施记录与 `gofer-5fi3` 状态同步；仓库工作树干净且未执行 push/发版/生产覆盖。
- 依赖: T5。

## 回滚与恢复

- 按 T1 → T2 → T3 → T4 → T5 → T6 逐任务本地原子提交，恢复点为 `d5e9d493`（或任一已完成任务 commit）。
- 本次改动不涉及数据库 schema 变更与配置迁移，回退仅需 `git revert <commit-range>`，零数据残留。
- 用户若曾执行 `gofer init hooks --agent agy`，运行 `gofer init hooks --remove --agent agy` 即可干净移除 `"gofer"` 命名块而不影响同文件其他配置。

## 人工 Gate

- **计划批准与执行授权 Gate（当前停留点）**：本计划当前为 `Draft 0.1`，仅代表规划完成，**不授权代码实施**。需用户明确批准本计划并下达执行请求后，再加载 `--task implement --task test --task git --mutating` 开始 T1 实施。
- **外部动作 Gate**：本次不涉及 push / 发版 / 替换生产二进制 / 改用户全局 `~/.gemini/config/hooks.json`；如实施完成后需 push、发版或安装到本机环境，另行请求明确授权。

## 可追溯性

| 设计目标 / 决策 | 对应任务 | 验证证据 |
|---|---|---|
| 内置 `agy` / `agy-acp` 模板、session/model/read_only/family 默认（D1） | T1 | `go test ./internal/agent ./internal/config` + T6 `gofer.exe agent detect` |
| 轻量 `ProjectorAgy` 与 `meterEvent`（D2） | T1 | `go test ./internal/runner/ndjsonfilter -run Agy` + T6 真实 `agy` 输出核验 |
| `ANTIGRAVITY_CONVERSATION_ID` 自动识别与 `DefaultJobEnvDeny` 安全隔离（D5） | T1 | `go test ./internal/client ./internal/job` + T6 反向验证 (a) |
| `transcript_dialect: agy`、末条助手消息与会话增量用量 | T2 | `go test ./internal/work/transcript ./internal/hookrelay` |
| `gofer hook agy` 原生解析与严格 protojson 输出（D6） | T3 | `go test ./internal/hookrelay ./internal/commands -run HookAgy` + T6 反向验证 (b) |
| `gofer init hooks --agent agy`、`*TrackerPrimeAt` 与 `repo init` 不改动（D3 / D7） | T4 | `go test ./internal/hookrelay ./internal/commands -run InitHooksAgy` |
| `gofer repo prime --hook-json --agent agy` stdin `cwd` 透传与 job 内静默（D4） | T4 | `go test ./internal/commands -run RepoPrimeAgy` + T6 非项目目录管道实测 |
| Skill / CHANGELOG 同步与 G031 检查（G045 / G046 / G031） | T5 | `go test ./internal/changelog` + `idevstd lint` |

## 完成 Gate 与剩余工作

- 全部 T1–T6 验收通过、设计文档实施记录已回填、`gofer-5fi3` 已关闭、工作树干净后，本计划进入 `COMPLETE`，并在汇报中给出 ≤8 行完成总结（主旨、最终状态、自主决策、commit 区间、耗时、剩余项）。
- 已知延期项（留待后续独立需求）：`agy` 瞬态错误正则、`deliver_command` 实时进程投递、以及未来上游若支持 `PreToolUse` 上下文注入后的命令记忆接入。
