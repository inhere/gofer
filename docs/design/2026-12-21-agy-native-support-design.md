<!-- template_id: design; template_version: 1.2.0 -->
# Antigravity CLI（agy / agy-acp）原生支持设计

> 状态：Draft 0.2 / 已批准（用户 2026-12-21「Q1 按建议，Q2 选轻量 ProjectorAgy，更新设计并开始编写实施计划」）
> issue：gofer-5fi3
> 思考模式：RIGOROUS。核心目标：在 gofer 中原生支持 Antigravity CLI（`agy` / `agy-acp`），覆盖内置模板、轻量 `ProjectorAgy`、hook 协议（`gofer hook agy`）、hook 安装（`gofer init hooks --agent agy`）、repo prime 输出（`gofer repo prime --hook-json --agent agy`）、transcript 解析（`transcript_dialect: agy` + 末条助手消息 + 会话增量用量）及 `ANTIGRAVITY_CONVERSATION_ID` 会话自动识别与环境隔离，替代外部适配脚本。scope freeze：仅限上述 6 项原生接入及对应测试、i18n、`skills/gofer-usage/` 与 `CHANGELOG.md` 同步；不新增 HTTP 路由、不改 DB schema、不改动 Web 控制台专属界面、不实现 `PreToolUse` 上下文注入（上游协议不支持）、`gofer repo init` 不自动写 `.agents/hooks.json`。review budget：Full 暴露度，按 ledger 2.2.0 规则（第 1 轮全 PASS 且无 `CORE_BLOCKING` 即停；第 2 轮起逐轮对应开放 blocker，上限 8 轮）。

## 修订记录

| 版本 | 日期 | 作者 | 摘要 |
|---|---|---|---|
| 0.1 | 2026-12-21 | Antigravity | 初稿：完成代码审计与 6 项原生接入设计 |
| 0.2 | 2026-12-21 | Antigravity | 按用户确认收敛 Q1/Q2：Q1 确认 `gofer repo init` 不自动写 `.agents/hooks.json`；Q2 采纳轻量 `ProjectorAgy`（过滤 `ACTIVE` `step_update` 逐 token 碎片、`init` 行实时提取 `conversation_id` 触发 `OnSession`、流中断时回退已积累文本、未知事件原样透传） |

> 仅语义变化递增版本；纯 identity/provenance/元数据纠正沿用原版本，并在 Git/进度记录中留痕。

## 背景与目标

目前在 gofer 中使用 Antigravity CLI（`agy`）需要手工在配置中维护 `agy` / `agy-acp` 两个 agent 定义，并依赖外部 Python 适配脚本把 Antigravity 的 camelCase protojson hook 协议转换为 `gofer hook generic` 与 `gofer repo prime --hook-json` 的 Claude snake_case 格式。该方式维护成本高、缺少内置模板自检（G044），且无法复用 gofer 的会话用量增量采集与工作项 transcript 整理。

用户可见目标：
1. 主机 PATH 上存在 `agy` 时，gofer 自动注入内置 `agy`（CLI）与 `agy-acp`（ACP）两个模板并标记 `injected`（G044），可直接执行 `gofer job run -a agy` / `agy-acp`、续跑、只读模式（`--read-only`）与模型切换（`--model`），且两者共享 `session_family: agy`。
2. 执行 `gofer init hooks --agent agy`（默认用户级 `~/.gemini/config/hooks.json`，`-p` 项目级 `.agents/hooks.json`，`--agent all` 纳入 `agy`）即可完成幂等安装/卸载，仅增删顶层 `"gofer"` 命名块，不破坏同文件其他工具的 hook 块。
3. `gofer hook agy` 原生解析 Antigravity camelCase protojson 并输出严格合法的 protojson（`injectSteps` / `{"decision":"continue","reason":...}` / `{}`），支持会话登记、中继等待与 web 续接、信箱投递、关键词记忆注入、进度汇报与增量 token 用量采集。
4. `gofer repo prime --hook-json --agent agy` 按 stdin `cwd`（而非 hook 进程 cwd）定位仓库 tracker，并输出 `injectSteps` 格式，在 gofer 派发的 job 内自动静默避免重复注入。
5. `transcript_dialect: agy` 支持工作项整理（`internal/work/transcript`）、hook 末条助手回复提取与会话增量用量采集。
6. 在 Antigravity 会话内执行 gofer CLI 时自动识别 `ANTIGRAVITY_CONVERSATION_ID`（如 `plan create`、`job run --notify`、`gofer mcp` 等）；同时将该变量加入 job 默认环境清洗名单，防止子 job 冒用父终端会话授权。

## 名词

- **Antigravity CLI（`agy`）**：支持非交互流式输出（`--output-format stream-json`）、交互 TUI 及 `agy acp`（stdio JSON-RPC）的 CLI agent。
- **命名 hook 组（named hook group）**：Antigravity `hooks.json` 的顶层结构，每个顶层键是一个具名插件块（如 `"gofer": { ... }`），多块合并执行；与 Claude / Codex 顶层单一 `"hooks"` 对象不同。
- **严格 protojson**：Antigravity hook stdout 解析规则——任何未知字段或格式错误都会导致整条 hook 反序列化失败并 fail-open 丢弃输出。
- **transcript dialect**：gofer 解析不同 agent 会话日志（jsonl）的方言标识（`claude` / `codex` / `omp` / `agy` / `generic`），供工作项整理、hook 末条回复提取与会话用量统计共用。

## 范围与非目标

范围：
1. 内置 `agy` / `agy-acp` agent 模板与默认表（模板、session 默认、轻量 `ProjectorAgy` NDJSON 投影、read-only/model 参数、session family）。
2. `gofer hook agy` 原生协议解析与严格 protojson 输出（`SessionStart` / `PreInvocation(invocationNum==0)` / `PostToolUse` / `Stop` / `PreToolUse` 安全放行）。
3. `gofer init hooks --agent agy`（含 `--remove`、`--prime-only`、`--agent all`、安装后提示与中英 i18n）及嵌入模板 `hooks/agy.hooks.json`。
4. `gofer repo prime --hook-json --agent agy`（读取 stdin `cwd`/`conversationId`、按该目录发现 tracker 与服务端上下文、输出 `injectSteps`、job 内静默）。
5. `transcript_dialect: agy`（配置校验、`internal/work/transcript` 轮次解析、`internal/hookrelay` 末条助手消息提取与会话增量用量统计）。
6. `ANTIGRAVITY_CONVERSATION_ID` 加入 `client.AgentSessionEnvKeys` 与 `job.DefaultJobEnvDeny`，更新 CLI 帮助文本及 golden 测试。
7. 文档与 Skill 同步（G045 / G046）：`skills/gofer-usage/references/`、`CHANGELOG.md`（未发布节）。

非目标（deferred）：
- `PreToolUse` 命令级记忆与急件信箱注入：Antigravity `PreToolUse` 协议仅接受 `decision`/`reason`/`permissionOverrides`/`overwrite`，不支持 `injectSteps` / `additionalContext`。
- `gofer repo init` 自动创建 `.agents/hooks.json`：已确认保持 `repo init` 只写 `.claude/settings.json` / `.codex/hooks.json`，由用户显式通过 `gofer init hooks --agent agy` 安装。
- `SessionEnd` 事件：Antigravity 无此 hook 事件，沿用服务端 `session.offline_after_sec` 兜底。
- `PostToolUse` 基于命令 stdout 的自动 `job watch` 登记：Antigravity `PostToolUse` 输入不含工具输出（仅含 `toolCall.name` / `toolCall.args` / `error`），用户与 agent 使用 `--notify` 或 `gofer job watch`。
- `agy` 瞬态错误正则（`builtinTransientAgents`）与 `deliver_command`（活跃终端进程注入）：尚未实测对应上游能力，不猜测。
- HTTP 路由、DB schema 与 Web 控制台专属界面改动：本次不涉及。

## 已确认事实与规范

已确认的代码与协议事实：
- `agy 1.6.1` 实测（`gofer agent probe agy` 与 `agy-acp` 均 exit 0，成功捕获 `session_id`、最终文本与 usage）：
  - `-p` / `--print` / `--prompt` 为带值参数，必须紧跟 `"{{prompt}}"`；`internal/agent/template.go` 的 `WithModelArgs` 已将 `--model {{model}}` 插在 `-p` 之前，不会拆散 `-p` 参数对。
  - stream-json 顶层事件键为 `"event"`（`init` / `step_update` / `result`），最终文本在 `result.response`，用量在 `result.usage`，会话 ID 在 `"conversation_id":"<uuid>"`。
  - `--mode plan` 为只读模式；`--add-dir {{dir}}` 不带 `:ro` 后缀；`--conversation {{session_id}}` 用于续接；退出支持 `/exit`。
  - `agy acp` 支持 `modes.read_only: plan`。
- Antigravity Hook 协议（上游 `hooks.md` 与 live `transcript.jsonl` 采样核验）：
  - 配置文件路径：用户级 `~/.gemini/config/hooks.json`，项目级 `<repo>/.agents/hooks.json`；顶层按命名组组织。
  - `SessionStart` / `PreInvocation` / `PostInvocation` / `Stop` 为扁平 handler 数组；`PreToolUse` / `PostToolUse` 为 `{"matcher":"...","hooks":[...]}` 分组数组。
  - hook 进程工作目录为 `hooks.json` 所在目录而非项目目录，实际工作目录在 stdin JSON 的 `cwd`（或 `workspacePaths[0]`）。
  - `PreInvocation` 在单轮每次调用模型前都会触发，需按 `invocationNum == 0` 门控回合首帧。
  - `Stop` 阻塞续跑使用 `{"decision":"continue","reason":"..."}`（非 `"block"`），允许结束输出 `{"decision":""}`；`terminationReason == "USER_CANCELED"` 按中断处理，其他非 `NO_TOOL_CALL` 原因不阻塞。
  - `transcript.jsonl` 行格式：`USER_INPUT`（`source: "USER_EXPLICIT"`，`content` 可能带 `<USER_REQUEST>...</USER_REQUEST>` 与 `<ADDITIONAL_METADATA>` 包装）；`PLANNER_RESPONSE`（`source: "MODEL"`，含 `step_index`、`model`、`input_tokens`、`cache_read_tokens`、`output_tokens`、可选 `tool_calls` 与最终回复 `content`）；`GENERIC`（工具结果）；`SYSTEM_MESSAGE`。
- 现行 gofer 代码关键落点与坑点：
  - `internal/agent/templates.go` 规定内置模板不写 `Detect`（默认 PATH 查找 + `<command> --version`），且 session / ndjson / model / read_only 字段放在各自内置默认表（`registry.go` / `config/readonly.go`），确保用户自定义包装名也能继承。
  - `internal/hookrelay/install.go` 中 `InstallTrackerPrime` 目前内部调用 `ConfigFileFor(agent, root)`，假设用户级与项目级相对路径一致；`agy` 两级路径不同（`~/.gemini/config/hooks.json` vs `<repo>/.agents/hooks.json`），必须提供显式路径入口 `InstallTrackerPrimeAt` / `RemoveTrackerPrimeAt` / `HasTrackerPrimeAt`。
  - `internal/commands/repo.go` 中 `repo prime --hook-json` 当前先 `tracker.Discover(".", "")` 再读 stdin，且内部多处调用 `os.Getwd()`；接入 `agy` 须先读 stdin 提取 `cwd`，并显式透传给发现与服务端上下文函数（避免修改进程全局 cwd 影响测试隔离）。
  - `internal/hookrelay/transcript.go` 的 `LastAssistantTextIn` 当前仅解析 Claude 格式，`run.go` 须改为按 `r.p.dialect()` 分发。
  - `internal/hookrelay/usage.go` 的 `agy` 行没有顶层 `"usage"` 键，须按 `"PLANNER_RESPONSE"` 快速过滤并按 `step_index` 走 `claimUsage` 去重。
  - `internal/job/credential.go` 的 `DefaultJobEnvDeny` 显式清洗全部终端会话环境变量（防止子 job 冒用父终端会话授权），新增 `ANTIGRAVITY_CONVERSATION_ID` 必须同步加入。

适用规范（仅引编号，正文见已加载标准与项目 [AGENTS.md](../../AGENTS.md)）：
- 中央规范：SR1101–SR1108、SR1137、SR1204、SR1206、SR1211、SR1301、SR1401–SR1413、GR104、GR107–GR110、SR2002、SR2003、LR001。
- 项目规则：G021–G024、G031、G041–G042、G044–G046、G051–G054。

## 总体方案

复用 gofer 既有 agent 模板、hookrelay、transcript 与会话环境识别扩展点，按职责内聚落地 6 个模块，不引入新包：

```text
Antigravity CLI (agy / agy-acp)
  ├── Job 执行路径：internal/agent（builtinTemplates + defaults + session_family）
  │                 + internal/config（readonly / model / transcript_dialect）
  ├── 会话识别与隔离：internal/client（AgentSessionEnvKeys）
  │                   + internal/job（DefaultJobEnvDeny）
  ├── Hook 接入路径：hooks/agy.hooks.json + internal/hookrelay（install / payload / transcript / usage / run）
  │                 + internal/commands（hook agy / init hooks / repo prime --hook-json）
  └── 工作项整理路径：internal/work/transcript（DialectAgy 解析与嗅探）
```

## 架构

代码组织沿用本仓库既有分层（G021–G024，参照本仓库 `suga`、`omp`、`jcode` 既有实现路径），不新增顶层包，全部落入现有包内：

| 包 / 路径 | 职责与改动 |
|---|---|
| `internal/agent/templates.go` | 新增 `builtinTemplates["agy"]` 与 `builtinTemplates["agy-acp"]`（不写 `Detect`，session/ndjson 由默认表补齐，G044） |
| `internal/agent/registry.go` | 新增 `builtinSessionDefaults["agy"]` 与 `builtinNDJSON["agy"]`（`projector: ndjsonfilter.ProjectorAgy`，`keep: nil` 由投影器自身过滤 `ACTIVE` 逐 token 行） |
| `internal/runner/ndjsonfilter/projector.go` & `meter.go` | 新增 `ProjectorAgy = "agy"` 与 `agyProjector`：`init` 实时提取 `conversation_id` 触发 `OnSession`；`step_update` 丢弃 `ACTIVE` 逐 token 碎片同时缓存 `agent_response` 文本作中断回退，保留 `DONE` 摘要；`result` 提取 `result.response` 与 `result.usage`（source `ndjson:agy`）；未知 `event` 走 `Verbatim` 原样透传；`meterEvent` 同步喂入运行中 `step_update(DONE).usage` 与最终 `result.usage` |
| `internal/agent/session_family.go` | `builtinSessionFamilies` 新增 `"agy": "agy"`、`"agy-acp": "agy"` |
| `internal/config/readonly.go` | `builtinReadOnlyArgs["agy"] = ["--mode", "plan"]`、`builtinModelArgs["agy"] = ["--model", "{{model}}"]` |
| `internal/config/agent_integration.go` | `TranscriptDialects` 新增 `"agy"` |
| `internal/client/plan_autobind.go` | `AgentSessionEnvKeys` 新增 `"ANTIGRAVITY_CONVERSATION_ID"` |
| `internal/job/credential.go` | `DefaultJobEnvDeny` 新增 `"ANTIGRAVITY_CONVERSATION_ID"`（安全边界隔离） |
| `hooks/agy.hooks.json` & `hooks/embed.go` | 新增嵌入模板 `AgyHooks`（顶层 `"gofer"` 命名块：`SessionStart` / `PreInvocation` / `PostToolUse[run_command]` / `Stop`） |
| `internal/hookrelay/agy.go`（新文件） | `ParseAgyPayload`（camelCase 解析与事件映射）、`AgyInjectJSON` / `AgyStopJSON` / `AgyPreToolJSON` 严格 protojson 编码、`installAgy` / `hasAgyRelayHooks` / `agyTrackerPrime` 读写逻辑 |
| `internal/hookrelay/payload.go` & `run.go` | 新增 `AgentAgy = "agy"`、`ValidAgent` / `CatchUpAgent` 纳入 `AgentAgy`、`Payload.RawEvent` 记录原始事件名、`peerIdentity` 跳过非 Claude 探查、`lastMessage`/`postToolUse` 按 dialect 读 transcript |
| `internal/hookrelay/transcript.go` | 新增 `LastAssistantTextForDialectIn`，`AgentAgy` 逆序提取 `source=="MODEL" && type=="PLANNER_RESPONSE"` 非空 `content` |
| `internal/hookrelay/usage.go` | `usageSupported` 纳入 `AgentAgy`，新增 `agyLine` 增量统计 `PLANNER_RESPONSE` 顶层 token 字段并按 `step_index` 走 `claimUsage` |
| `internal/hookrelay/install.go` & `install_command.go` | `TemplateFor` / `ConfigFileFor`（`.agents/hooks.json`）/ `GlobalConfigFileFor`（`.gemini/config/hooks.json`）/ `Install` / `HasRelayHooks` / `SessionRelayInstalled` / `PostInstallNotesIn` 纳入 `AgentAgy`；补充显式路径 `InstallTrackerPrimeAt` / `RemoveTrackerPrimeAt` / `HasTrackerPrimeAt` |
| `internal/commands/hook.go` | 入口分派 `AgentAgy` 到 `ParseAgyPayload`；按 `AgentAgy` 严格输出 protojson（`injectSteps` / `{"decision":"continue",...}` / `{"decision":""}` / `{}`），含 `hookInsideJob` / no-op / no-client 兜底 |
| `internal/commands/config.go` | `gofer init hooks` 支持 `--agent agy` 与 `--agent all`；使用已解析 `path` 调用 `*TrackerPrimeAt`；`hookAgentDir` 识别 `~/.gemini/config` 归属 `~/.gemini` |
| `internal/commands/repo.go` | `repo prime --hook-json` 先读 stdin（兼容 `conversationId` / `cwd` / `workspacePaths`），将 `cwd` 显式透传到 tracker 发现与服务端上下文；`--agent agy` 时在 job 内静默输出 `{}`、否则输出 `injectSteps` |
| `internal/work/transcript/transcript.go` | 新增 `DialectAgy = "agy"`、`Resolve`/`DialectFor`/`sniff`/`parseAgy`（解析 `USER_INPUT` 去包装与 `PLANNER_RESPONSE` 文本及 `tool_calls`） |
| `internal/i18n/lang/{zh-CN,en}/` & `internal/commands/testdata/*.golden` | 补充 `agy` 安装提示与 CLI 帮助文本及 golden 更新 |
| `skills/gofer-usage/references/` & `CHANGELOG.md` | 同步命令参考、会话中继、配置文档与未发布变更日志（G045 / G046） |

## 关键流程

### 1. 内置模板解析与 Job 执行

```text
agent.Resolve(cfg, detector)
  ├─ PATH 检测到 agy -> 注入 agy (cli-agent) 与 agy-acp (acp-agent)，标记 injected
  ├─ 用户显式声明同名 key -> 整条覆盖（G044）
  └─ Registry.Get("agy") -> applySessionDefaults + applyOutputDefaults
       ├─ model_args: [--model {{model}}]（WithModelArgs 自动插在 -p 之前）
       ├─ read_only_args: [--mode plan]
       ├─ add_dir_args: [--add-dir {{dir}}]
       └─ ndjson: ProjectorAgy（init 实时提取 conversation_id、丢弃 ACTIVE step_update、result.response / result.usage 提取、未知事件 Verbatim 透传）
```

### 2. `gofer hook agy` 事件与严格 protojson 输出

1. 入口检查 `hookInsideJob()`（`GOFER_JOB_ID` / `GOFER_MESSENGER=1`）：命中直接输出 `{}` 并退出 0（不触发二次中继/注入）。
2. `ParseAgyPayload` 解析 stdin camelCase JSON，`cwd = firstNonEmpty(cwd, workspacePaths[0])`：
   - `SessionStart` → `Event="SessionStart", Source="startup"` → 登记会话并输出 `injectSteps`（有上下文）或 `{}`。
   - `PreInvocation`：
     - `invocationNum == 0` → `Event="UserPromptSubmit", Prompt=lastUserInput` → 心跳、信箱/关键词记忆/catch-up → 输出 `injectSteps` 或 `{}`。
     - `invocationNum > 0` → `Event=""` → 直接输出 `{}` 立即返回（零网络调用）。
   - `PostToolUse` → `Event="PostToolUse", ToolName=toolCall.name, ToolCommand=toolCall.args.CommandLine` → 节流进度与用量上报 → 输出 `{}`。
   - `PreToolUse` → 直接输出 `{"decision":"allow"}` 立即返回。
   - `Stop`：
     - `terminationReason == "USER_CANCELED"` → `Event="Interrupt"` → 上报中断 → 输出 `{"decision":""}`。
     - 其他非 `NO_TOOL_CALL`（且非空）→ `Event=""` → 直接输出 `{"decision":""}`。
     - `NO_TOOL_CALL` 或空 → `Event="Stop", StopHookActive=continuationActive` → 从 `transcriptPath` 按 `agy` 方言读取最后一条 `PLANNER_RESPONSE` 文本与增量用量 → 若 `res.Blocked` 输出 `{"decision":"continue","reason":res.Reason}`，否则输出 `{"decision":""}`。
3. hub 不可达或 `IgnoredCwd` 时仍按事件类型输出合法空 JSON（`Stop` 输出 `{"decision":""}`，其余 `{}`），确保 Antigravity 侧零反序列化告警。

### 3. `gofer init hooks --agent agy` 合并与卸载

- 目标文件：默认 `<home>/.gemini/config/hooks.json`；`-p` 为 `<cwd>/.agents/hooks.json`；`-o <dir>` 为 `<dir>/.agents/hooks.json`。
- 读取现有 JSON，**仅**操作顶层 `"gofer"` 键，保留同文件所有其他顶层命名组。
- 全量安装：写入 `hooks/agy.hooks.json` 的 `"gofer"` 块，并调用 `InstallTrackerPrimeAt(AgentAgy, path)` 确保 `gofer.SessionStart` 含 `gofer repo prime --hook-json --agent agy`（位于 `gofer hook agy` 之前，幂等不重复）。
- `--prime-only`：仅在 `gofer.SessionStart` 中增删 `gofer repo prime --hook-json --agent agy`，跳过 `InstallCommandMemory`（`PreToolUse` 不支持注入）。
- `--remove`：删除 `"gofer"` 块（若 `"gofer"` 内无非 gofer 条目则删键，文档为空时保留 `{}`，不删文件）。

### 4. `gofer repo prime --hook-json --agent agy`

1. 若 `--hook-json` 且 `agent == agy` 且 `hookInsideJob()` → 输出 `{}` 并退出 0。
2. 先读取 stdin JSON（支持 `conversationId` / `session_id`、`source`、`cwd` / `workspacePaths[0]`）；若解析出有效目录 `hookCwd`，以该目录作为 `root` 传给 `tracker.Discover(root, "")` 及全部服务端上下文查询函数（`primeWithServerContext`、`primeRefocusSection`、`primeSynthesisSection`、`primeGlobalSection`）。
3. 组装完成后，若 `--agent agy`：非空输出 `{"injectSteps":[{"systemMessage":{"systemMessage":body}}]}`，空或错误输出 `{}`；其他 agent 保持既有 `hookSpecificOutput` 不变。

## 安全、数据、运维与回滚

- **安全边界（SR1301）**：
  - 将 `ANTIGRAVITY_CONVERSATION_ID` 加入 `job.DefaultJobEnvDeny`，防止从 Antigravity 终端提交的子 job 继承父终端会话 ID 从而冒用父会话权限授予（session grants）。
  - 所有命令行参数渲染沿用 `agent.Render` 逐元素 argv 替换，不拼 shell 字符串，无命令注入面。
  - hook 安装仅改写顶层 `"gofer"` 键，不越权修改或破坏用户其他 hook 组；不涉及新鉴权逻辑、不新增 HTTP 路由（G056 不适用）。
  - 严格遵守 G031：模板、测试夹具与文档不含任何本机路径、私有项目名或个人环境标识。
- **数据与兼容**：不改数据库 schema（G057 不适用）；不改变既有 agent（claude / codex / omp / jcode / suga）的 hook 协议与输出格式；用户已手写的 `agents.agy` / `agents.agy-acp` 按 G044 整条覆盖内置模板，升级平滑无破坏。
- **运维与真实验证（SR1402.1）**：涉及外部进程（`agy` CLI、`agy acp`）与真实 hook 协议交互，实施完成后需在本机用真实 `agy` 验证 `agent probe agy` / `agy-acp`、`gofer hook agy` 与 `gofer repo prime --hook-json --agent agy` 管道输出。
- **暴露度（SR1409）**：Full（gofer 通过 GitHub Releases 公开发布且本次改动涉及 `DefaultJobEnvDeny` 安全隔离名单，不入低暴露/本机工具档）。
- **回滚**：纯增量特性，revert 提交即可完全恢复；用户侧执行 `gofer init hooks --remove --agent agy` 即可干净移除 `"gofer"` 块。

## 决策

- **D1 模板与默认表分离**：`builtinTemplates` 只放最小启动定义（`agy` / `agy-acp`，不写 `Detect`），`SessionCapture`/`SessionResume`/`AddDirArgs`/`ExitKeys`/`NDJSON`/`ReadOnlyArgs`/`ModelArgs`/`SessionFamily` 分别落入既有默认表，使自定义包装名也能继承。
- **D2 轻量 `ProjectorAgy`**：`builtinNDJSON["agy"]` 使用新增的 `ndjsonfilter.ProjectorAgy`（不配置 `ndjson_keep`，投影器按 `event` 字段分发：`init` 实时提取 `conversation_id` 触发 `OnSession`；`step_update` 丢弃 `ACTIVE` 逐 token 碎片并缓存 `agent_response` 文本用于中断回退，仅输出 `DONE` 紧凑摘要；`result` 提取 `result.response` 作 stdout 与 `result.usage` 作权威用量；其他未知 `event` 按 `Verbatim` 有界透传），并同步接入 `meterEvent` 支持运行中预算统计。
- **D3 显式路径 `TrackerPrimeAt`**：不修改 `ConfigFileFor` 既有语义，新增 `*TrackerPrimeAt(agent, path)` 解决 `agy` 用户级（`~/.gemini/config/hooks.json`）与项目级（`.agents/hooks.json`）相对路径不同的问题。
- **D4 `repo prime` 显式传 `root` 而非 `os.Chdir`**：读取 stdin `cwd` 后作为参数透传，避免进程全局工作目录变更破坏并行测试与包隔离（G053）。
- **D5 `ANTIGRAVITY_CONVERSATION_ID` 同步进 `DefaultJobEnvDeny`**：与 `CLAUDE_CODE_SESSION_ID` / `CODEX_SESSION_ID` / `SUGA_SESSION_ID` 同等待遇，补齐会话授权安全隔离。
- **D6 `agy` hook 永远输出合法 protojson**：所有退出路径（含 `hookInsideJob`、no-op、hub 不可达、`invocationNum > 0`、`PreToolUse`）均输出对应事件合法 JSON（`{}` / `{"decision":""}` / `{"decision":"allow"}`），杜绝 Antigravity 日志报错。
- **D7 `gofer repo init` 不自动写 `.agents/hooks.json`**：保持 `repo init` 只写 `.claude/settings.json` 与 `.codex/hooks.json`，Antigravity hook 由用户通过 `gofer init hooks --agent agy`（用户级或 `-p`）显式安装。

## 待确认事项

无未决设计阻塞项（Q1 / Q2 均已由用户 2026-12-21 确认）。

## 结论与人工计划 Gate

本设计 0.2 已获用户批准（2026-12-21）进入实施计划编写阶段；计划文档完成后仍须经人工计划批准方可开始代码实施。

## 实施记录

- **完成日期**：2026-12-21（issue `gofer-5fi3`）
- **核心提交**：
  - `004af276`：`docs(agent): add agy native support design and plan (gofer-5fi3)`
  - `b7182603`：`feat(agent): add built-in agy/agy-acp templates, ProjectorAgy and session env isolation (gofer-5fi3)`
  - `8499855d`：`feat(transcript): add agy transcript dialect, last reply and usage parsing (gofer-5fi3)`
  - `fea2ac97`：`feat(hook): add native gofer hook agy protocol and strict protojson output (gofer-5fi3)`
  - `f763fcd3`：`feat(hooks): add agy init hooks template, install/remove and repo prime support (gofer-5fi3)`
  - `d4eb3a3d`：`docs(skill): document native agy/agy-acp support and changelog entry (gofer-5fi3)`
- **验证摘要**：
  - `go build ./...` 及 `linux` / `darwin` / `windows` 三平台 `go vet ./...` 全通过。
  - 全量测试通过：`ndjsonfilter`、`agent`、`config`、`client`、`work/transcript`、`hookrelay`、`mcpserver`、`changelog`、`i18n`、`i18n/prompts`，以及 `internal/commands -shuffle=on`（含 CLI help golden 与 flag globals 检查）。
  - SR1433 反向验证通过：临时破坏 `DefaultJobEnvDeny`（去掉 `ANTIGRAVITY_CONVERSATION_ID`）与 `AgyStopJSON`（`"continue"` 改为 `"block"`），对应测试均按预期 `FAIL`（非编译错误），还原后全绿。
  - 本机编译产物 `gofer.exe` 实测通过：`agent detect` 识别内置 `agy` / `agy-acp` (`1.6.1`)、`init hooks --agent agy` 与 `--remove` 产出符合 Antigravity schema、`repo prime --hook-json --agent agy` 在非项目目录按 stdin `cwd` 正确发现仓库 tracker 并输出 `injectSteps`、`hook agy` 严格 protojson 输出通过。
