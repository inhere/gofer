<!-- template_id: plan; template_version: 1.3.1 -->
# gofer internal/ 包目录整理与 gookit/ext 等价复用 实施计划

> 状态：Draft 0.1 / 待人工计划批准
> 关联 Issue：`gofer-hn6l`

## 修订记录

| 版本 | 日期 | 作者 | 摘要 |
|---|---|---|---|
| 0.1 | 2026-12-26 | AI | 初稿：两阶段三波次整理 `internal/`（90 → 72 顶级 Go 包）并等价复用 `github.com/gookit/ext@v0.3.0` 零差异能力 |

> 仅语义变化递增版本；纯 identity/provenance/元数据纠正沿用原版本，并在 Git/进度记录中留痕。

## 目标与完成定义

### 严谨规划声明（RIGOROUS）

- `thinking_mode`: `RIGOROUS`（实施计划强制严谨模式，不发散、不静默扩围）
- `core_objective`: 在**零功能变化、零行为回退、零循环依赖**前提下，分两阶段完成 `gofer` 的 `internal/` 目录收敛（Wave 1–2 纯结构归并，Wave 3 仅迁移与 `github.com/gookit/ext@v0.3.0` 100% 等价的能力），消除目录碎片与跨仓库重复原语。
- `allowed_scope`: 仅限 `<WP>/inhere-tools/gofer` 仓库内的包目录迁移、import 路径与极少量下沉符号更新、`go.mod`/`go.sum` 引入 `github.com/gookit/ext@v0.3.0`、`internal/procattr` 替换、`internal/notify` 纯协议原语薄代理、守卫测试迁移、characterization 等价验证、`AGENTS.md`/分层说明中旧路径修正与 `gofer-hn6l` tracker 状态更新。
- `non_goals`:
  - 不新增/变更任何 CLI 命令、HTTP API、MCP 工具、配置键、DB schema、wire 协议或用户可见行为；
  - 不修改 `<WP>/gookit2/ext` 仓库代码（跨仓库演进延后）；
  - 不迁移存在实测行为差异的 `internal/daemon`（`ext/daemon@v0.3.0` 硬编码 Windows 命名事件前缀 `Global\gokit-stop-` / `Global\gokit-reload-`，与 gofer 线上受管服务 `Global\gofer-stop-` / `Global\gofer-reload-` 不兼容，且缺 i18n `ExitedError`）；
  - 不迁移存在功能回退的 `internal/desktop` 到 `ext/desknotify@v0.3.0`（`ext/desknotify` 缺少 `Notification.Link` 的 Windows Toast 点击打开控制台动作及 `i18n.Lang` 多语言合并标题）；
  - 不触碰 `internal/servicemgr`（3029 LOC，含受管升级/supervisor/drain，超出 `ext/servicemgr` 定位）；
  - 不拆分/重排高耦合核心域包（`job`、`httpapi`、`commands`、`serve`、`worker`、`jobstore`、`sessionrelay`、`hookrelay`、`messenger`、`seat`）及跨层共享叶包（`wsproto`、`pushhub`、`proctree`、`privfile`、`dblock`、`buildinfo`、`secret`、`refs`、`config`、`i18n`、`util`）；
  - 本次暂不下沉 `commands` 专属工具包 `certutil`（193 LOC）、`focusremote`（184 LOC）、`proxy`（322 LOC）（留在剩余工作供按需后续处理）。
- `expansion_policy`: `DEFER_OR_REQUEST`
- `review_budget`: 内部等价重构（满足 `SR1409`：无外部接口/Schema/数据/安全/行为变化，且 Wave 3 含 characterization 基线回放），最多 1 轮合并轴复核，随后进入人工计划批准 Gate。
- `stop_conditions`: 命中循环依赖（G022）、任何现有单测行为变化、Wave 3 characterization 基线回放失败、跨仓库修改诉求、`go get` 离线阻断、或未预期的外部接口变更时立即停止。

### 完成定义（DoD）

1. `internal/` 顶层 Go 包从 **90 个**收敛至 **72 个（-18）**，顶层目录从 **90 个**收敛至 **73 个（-17，新增纯父目录 `internal/mcp/` 承载 3 个子包）**，零空残留目录。
2. Phase 1（Wave 1–2）完全独立于 `go.mod` 变更，每任务均按 G023 零行为变化原则原子提交，并通过 `go build ./...`、`go vet ./...`、`go list -deps` 环路/分层守卫检查及受影响包 `go test -count=1`。
3. Phase 2（Wave 3）引入 `github.com/gookit/ext@v0.3.0`，完成 `internal/procattr` 替换（Windows 防闪窗 AST 守卫测试迁至 `internal/util/procattr_guard_test.go` 且不降级）与 `internal/notify` 纯协议原语薄代理，且 characterization 基线回放（`git archive 8aea6087`）与迁移后测试全部原断言通过。
4. 全量 `go test ./...`、跨平台 `GOOS=linux` / `GOOS=darwin` / `GOOS=windows` `go build ./...` + `go vet ./...`、`idevstd lint --staged` 全绿，且 `gofer-hn6l` 关闭。

## 范围、排除项与授权

- **操作仓库**：仅 `<WP>/inhere-tools/gofer`（单仓库改动）。
- **为什么本次无需出设计文档**：用户已明确要求「先落个调整计划即可，无功能变动无需出设计」；Phase 1 属 `SR1137` `simple_move_gate`（纯路径搬迁与微包下沉），Phase 2 仅替换 100% 行为等价的内部实现依赖，无外部契约、架构分层或产品行为变更，且已沿用 [分层重构设计](../design/2026-06-25-code-layering-refactor-design.md) 既定 G022/G023/G024 边界。
- **授权边界**：
  - 本计划的创建与本地提交**不授权**实施代码改动；实施需用户明确批准本计划并给出当前执行请求（`SR1411`）。
  - 获批实施后，按任务/波次创建本地 atomic commit 属默认授权（`SR1211`）；`git push`、构建安装本地二进制、重启/升级受管 `gofer-serve` 均不在本计划授权内。
- `host_or_non_offline_action=REQUIRED`
  - 说明：Wave 3 `T08` 需要执行 `go get github.com/gookit/ext@v0.3.0`（若本机 Go module cache 未命中，将访问网络 `GOPROXY`/sumdb 拉取公开 tag `v0.3.0`）；Phase 1（Wave 1–2）全程完全离线。

## 输入与批准证据

- 用户当前请求（2026-12-26）：评估是否在 `gofer-hn6l` 中一并迁移复用 `gookit/ext`，要求先落调整计划、无功能变动无需出设计。
- 项目规则与分层基线：[AGENTS.md](../../AGENTS.md)（G021–G024、G031、G051–G055、GR104）与 [代码分层重构设计](../design/2026-06-25-code-layering-refactor-design.md)。
- 关联 Issue：`gofer-hn6l`（`internal/` 包目录整理：90 顶层包 + 26 子包 = 116 包审计基线）。
- 外部复用库核验事实：`<WP>/gookit2/ext` 已发布 `v0.3.0`（HEAD `bea8733`，Go 1.23），已通过 `go doc` 与 `git diff --no-index` 逐项核对 `procattr`、`imbot`、`daemon`、`desknotify`、`servicemgr`。
- 批准证据：`待人工计划批准`（提交候选后由用户显式批准，本节不预填批准）。

## Capability Discovery

### Capability decisions

| capability_id | required_capability | searched_candidates | direct_reuse | thin_adapter_or_owner_extension | decision | proven_gap | duplication_and_lifecycle_risk |
|---|---|---|---|---|---|---|---|
| CAP-01 | Windows 非交互子进程防闪窗属性 `Background(*exec.Cmd)` | `internal/procattr`、`github.com/gookit/ext/procattr@v0.3.0` | 是 | 直接复用 `ext/procattr`，并将仓库级 AST 守卫测试迁至 `internal/util/procattr_guard_test.go` | DIRECT_REUSE | none | 消除与 `gookit/ext` 的重复维护；守卫测试留在 gofer 保证全仓不回退 |
| CAP-02 | IM 机器人纯协议原语（HMAC `Sign`、钉钉/飞书 `ApplyProviderAuth`、HTTP 200 业务拒收解析 `CheckProviderResponse`/`ProviderError`、`NormalizeKind`/`ValidKind`） | `internal/notify`（`provider.go`/`render.go`/`webhook.go`）、`github.com/gookit/ext/imbot@v0.3.0` | 否 | 薄代理复用：`internal/notify` 保留 `HostNotAllowedError`/`ValidateWebhookURL`/i18n `RenderMessage`/`PostWebhook`/`catalog`/`match`/`streaks`，将 5 个纯原语与 `type ProviderError = imbot.ProviderError` 委托给 `imbot` | THIN_ADAPTER | `imbot.ValidateWebhookURL` 不返回 `*HostNotAllowedError`（`internal/httpapi/notify_handler.go` 精确断言）；`imbot.CheckProviderResponse` 对未知 kind 落入飞书分支；`imbot` 渲染无 i18n | 去除约 200 行重复签名/错误码解析实现，且保持 `internal/notify` 对外签名与错误类型不变 |
| CAP-03 | 本地桌面弹窗通知（含点击直达控制台 URL 与 i18n 合并标题） | `internal/desktop`、`github.com/gookit/ext/desknotify@v0.3.0` | 否 | 原位归并至 `internal/notify/desktop`（不迁 `ext/desknotify`） | OWNER_EXTENSION | `ext/desknotify@v0.3.0` 的 `Notification` 仅含 `{Title, Body, Kind}`，缺失 `Link`（Windows Toast `activationType="protocol"` 点击跳转）与 `i18n.Lang`（多语言合并标题与按钮文案） | 避免功能回退与二次搬迁；待未来 `gookit/ext` 补齐扩展点后再评估替换 |
| CAP-04 | 后台化 daemon 启动/PID 文件/信号与 Windows 命名事件停止重载 | `internal/daemon`、`github.com/gookit/ext/daemon@v0.3.0` | 是 | 维持既有 `internal/daemon` 不迁移（延后至 `gookit/ext` 支持自定义 Windows 事件前缀） | DIRECT_REUSE | `ext/daemon@v0.3.0` 硬编码 `Global\gokit-stop-` / `Global\gokit-reload-` 与运行中 gofer 的 `Global\gofer-stop-` 不兼容且无 i18n `ExitedError`，故继续直接复用既有 `internal/daemon` | 保持 Windows 受管服务与在位升级零中断；待 `gookit/ext` 支持自定义事件前缀后另立任务迁移 |
| CAP-05 | 域内子包目录收敛与单/双调用方微包整理 | 现有 `internal/` 90 顶层包 + 26 子包（`go list -json ./internal/...` 全量依赖图） | 是 | 纯包移动与既有 owner 吸收，不新建工具或框架 | DIRECT_REUSE | none | 零新模块引入，严格维持 G022 单向依赖 |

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

- `git_root`: `<WP>/inhere-tools/gofer`
- `branch`: `main`
- `HEAD`: `8aea6087`（领先 `origin/main` `861e4d7c` 1 个本地已提交的 `gofer-zszn` commit）
- `git status --short`: clean（无未提交改动，无 preserved unrelated dirty paths）
- 工具链环境：Go `1.26.x`（`go.mod` 为 `go 1.26.0`，无 `toolchain` 行，遵守 G055）
- 依赖边界：当前 `go.mod` 不依赖 `github.com/gookit/ext`；仓库无 `go.work`。
- 基线预期包规模：`go list ./internal/...` 共 116 个包（90 个顶层 Go 包 + 26 个嵌套子包）。
- 基线关键约束符号：
  - `internal/procattr/guard_test.go#TestExecCallsUseBackground`（AST 检查 `procattr.Background`）
  - `internal/httpapi/notify_handler.go` 断言 `*notify.HostNotAllowedError`
  - `internal/job/delivery.go` 与 `internal/httpapi/notify_handler_test.go` 断言 `*notify.ProviderError`
  - `internal/config` 依赖 `internal/mcptools`（`mcp/tools` 必须维持 0 依赖叶包）

### Fail-Closed 条件与实施期发现规则

- 任何任务开始前核对 `git status --short` 干净；命中非本任务路径或归属不清的 dirty work（`Ownership Conflict`）立即停止。
- 若发现未列出的额外调用方文件（`Operational Discovery`），仅更新 import/符号并在进度中记录后继续；若发现隐藏循环依赖、需改动外部接口/错误类型、或需修改 `gookit/ext` 源码（`Semantic Amendment`），立即停止并返回计划评审与人工 Gate。
- 每个修改后的 Go 文件均须满足 `GR104`（≤ 1000 行）并通过 `idevstd lint --staged`（禁止 `--no-verify`）。
- 任一 `go build` / `go vet` / 守卫测试 / characterization 回放失败即停，不得通过放宽断言绕过。

## 波次与依赖

```text
Phase 1（纯结构归并，零 go.mod 改动，完全离线）
  Wave 1：子域目录归位（-12 顶层 Go 包 / -11 顶层目录）
    T01 (worker 域) -> T02 (mcp 域) -> T03 (stage 域) -> T04 (notify 域) -> T05 (workflow + ptyrelay 域)
  Wave 2：微包整理与下沉（-5 顶层 Go 包 / -5 顶层目录）
    T06 (oneshot/install 子包归位) -> T07 (netproxy/waitgate/needsreply 微包下沉)

Phase 2（gookit/ext@v0.3.0 等价复用，独立 go.mod 变更波次）
  Wave 3：零差异外部库复用与收尾（-1 顶层 Go 包 / -1 顶层目录，~200 LOC 去重）
    T08 (procattr -> ext/procattr + 守卫迁移) -> T09 (notify 原语 -> ext/imbot + 基线回放) -> T10 (全量跨平台验证 + 文档与 tracker 收尾)
```

- **总计收敛**：顶层 Go 包 `90 → 72`（`-18`）；顶层目录 `90 → 73`（`-17`）。
- **波次隔离价值**：若 `go get` 网络受限或希望先合入纯结构调整，Phase 1（Wave 1–2）已完全自洽、可独立交付与回滚；Phase 2（Wave 3）不触碰已归位目录，零二次搬迁。

## 任务

### T01 归位 worker 子域包（enroll / provision / upgrade）

- 文件: `internal/workerenroll/**` → `internal/worker/enroll/**`、`internal/workerprovision/**` → `internal/worker/provision/**`、`internal/workerupgrade/**` → `internal/worker/upgrade/**`，以及引用这 3 个包的调用方（预期分布于 `internal/httpapi/`、`internal/serve/`、`internal/commands/` 等）
- 动作:
  1. 用 `git mv` 将上述 3 个目录分别迁至 `internal/worker/enroll`、`internal/worker/provision`、`internal/worker/upgrade`；保持包名不变（`workerenroll` / `workerprovision` / `workerupgrade` 或统一短包名？按 G023 最小改动：**保持包目录与短包名一致：`enroll`、`provision`、`upgrade`**，若调用方存在局部同名变量冲突则用导入别名或显式调整，不改变任何函数体与导出签名）。
  2. 全仓搜索旧 import 路径 `"github.com/inhere/gofer/internal/worker(enroll|provision|upgrade)"` 并更新为新路径，确认无残留引用与空目录。
  3. 同步更新 `internal/procattr/guard_test.go` 或注释中的旧包路径（如有）。
- 验证:
  - 运行目录：`.`（相对 `<WP>/inhere-tools/gofer`）
  - `rg -n 'internal/worker(enroll|provision|upgrade)\b' .`（源码与测试 0 命中）
  - `go list -deps ./internal/worker/... | Select-String -Pattern 'internal/(httpapi|serve|commands)$'`（0 命中，G022 无环）
  - `go test -count=1 ./internal/worker/enroll ./internal/worker/provision ./internal/worker/upgrade ./internal/httpapi ./internal/serve ./internal/commands`
- 完成标准: 旧 3 个顶层目录已删除，新子包与全部直接调用方构建、测试全绿，无循环依赖，并完成本地原子提交。
- 依赖: 无

### T02 归位 mcp 子域包（server / probe / tools）

- 文件: `internal/mcpserver/**` → `internal/mcp/server/**`、`internal/mcpprobe/**` → `internal/mcp/probe/**`、`internal/mcptools/**` → `internal/mcp/tools/**`，以及引用方（预期：`internal/config/`、`internal/commands/`、`internal/httpapi/`、`internal/runner/acp/`、`internal/mcp/server/`）
- 动作:
  1. 用 `git mv` 将 3 个目录分别迁至 `internal/mcp/server`、`internal/mcp/probe`、`internal/mcp/tools`。
  2. 包名保持为 `mcpserver`、`mcpprobe`、`mcptools`（避免 `internal/commands` / `internal/httpapi` 中 `server` / `tools` / `probe` 局部标识符冲突，确保零函数体改动、最小 diff）。
  3. 严格保持 `internal/mcp/tools` 为 **0 内部依赖叶包**（因 `internal/config` 依赖它，绝不并入 `mcp/server`）。
  4. 更新全部 import 路径及 `AGENTS.md` 中如涉及旧路径的注释（文档路径统一放 T10 或本任务同步，避免遗漏）。
- 验证:
  - 运行目录：`.`
  - `rg -n 'internal/mcp(server|probe|tools)\b' internal/ cmd/`（0 命中）
  - `go list -f '{{.Imports}}' ./internal/mcp/tools`（仅 stdlib，0 个 `github.com/inhere/gofer/internal/` 依赖）
  - `go test -count=1 ./internal/mcp/... ./internal/config ./internal/runner/acp ./internal/httpapi ./internal/commands`
- 完成标准: 3 个旧顶层目录已删除，`internal/mcp/tools` 保持 0 内部依赖，受影响包测试全绿，完成本地原子提交。
- 依赖: T01

### T03 归位 stage 子域包（note / docreview）

- 文件: `internal/stagenote/**` → `internal/stage/note/**`、`internal/docreview/**` → `internal/stage/docreview/**`，以及引用方（预期：`internal/stage/`、`internal/httpapi/`、`internal/team/`、`internal/hookrelay/`、`internal/job/`、`internal/worker/` 等）
- 动作:
  1. 用 `git mv` 将 `internal/stagenote` 迁至 `internal/stage/note`（保持包名 `stagenote`），将 `internal/docreview` 迁至 `internal/stage/docreview`（保持包名 `docreview`）。
  2. 严格保持 `internal/stage/note` 仅依赖 `internal/i18n` 与 `internal/msgprefix`，不导入 `internal/stage`（避免 `team`/`hookrelay` 产生新依赖链或环）。
  3. 全仓更新旧 import 路径并验证无残留。
- 验证:
  - 运行目录：`.`
  - `rg -n 'internal/(stagenote|docreview)\b' internal/ cmd/`（0 命中）
  - `go list -f '{{.Imports}}' ./internal/stage/note`（不含 `internal/stage`、`internal/job`、`internal/jobstore`）
  - `go test -count=1 ./internal/stage/... ./internal/httpapi ./internal/team ./internal/hookrelay`
- 完成标准: 旧 2 个顶层目录已删除，`stage/note` 保持轻量叶包约束，受影响包测试全绿，完成本地原子提交。
- 依赖: T02

### T04 归位 notify 子域包（desktop / webpush）

- 文件: `internal/desktop/**` → `internal/notify/desktop/**`、`internal/webpush/**` → `internal/notify/webpush/**`，以及引用方（预期：`internal/httpapi/`、`internal/job/`、`internal/serve/` 等）
- 动作:
  1. 用 `git mv` 将 `internal/desktop` 迁至 `internal/notify/desktop`（保持包名 `desktop`，保留 `Notification.Link` 与 `i18n.Lang` 完整功能），将 `internal/webpush` 迁至 `internal/notify/webpush`（保持包名 `webpush`）。
  2. 严格保持 `desktop` 与 `webpush` 为独立子包，**不**并入 `internal/notify` 根包，避免 `job`/`work`/`inbox` 等 `notify` 调用方被迫拉入 `webpush` 或平台 Toast 依赖。
  3. 全仓更新旧 import 路径并确认 `internal/notify` 自身依赖不变。
- 验证:
  - 运行目录：`.`
  - `rg -n 'internal/(desktop|webpush)\b' internal/ cmd/`（0 命中）
  - `go list -f '{{.Imports}}' ./internal/notify`（不含 `desktop`、`webpush`、`job`、`jobstore`）
  - `go test -count=1 ./internal/notify/... ./internal/httpapi ./internal/serve`
- 完成标准: 旧 2 个顶层目录已删除，`internal/notify` 保持轻量叶包，受影响包测试全绿，完成本地原子提交。
- 依赖: T03

### T05 归位 job/workflow 与 ptyrelay 子域包（step / review / castrec）

- 文件: `internal/workflowstep/**` → `internal/job/workflow/step/**`、`internal/review/**` → `internal/job/workflow/review/**`、`internal/castrec/**` → `internal/ptyrelay/castrec/**`，以及引用方（预期：`internal/commands/`、`internal/job/workflow/`、`internal/httpapi/`、`internal/serve/`）
- 动作:
  1. 用 `git mv` 将 `internal/workflowstep` 迁至 `internal/job/workflow/step`（保持包名 `workflowstep`）、`internal/review` 迁至 `internal/job/workflow/review`（保持包名 `review`）、`internal/castrec` 迁至 `internal/ptyrelay/castrec`（保持包名 `castrec`）。
  2. 确认 `internal/ptyrelay` 仍保持 0 内部依赖叶包，不反向导入 `castrec`。
  3. 全仓更新旧 import 路径；检查 Wave 1 末包级编译与测试。
- 验证:
  - 运行目录：`.`
  - `rg -n 'internal/(workflowstep|review|castrec)\b' internal/ cmd/`（0 命中）
  - `go list -f '{{.Imports}}' ./internal/ptyrelay`（0 个 `github.com/inhere/gofer/internal/` 依赖）
  - `go build ./... && go vet ./...`
  - `go test -count=1 ./internal/job/workflow/... ./internal/ptyrelay/... ./internal/commands ./internal/httpapi ./internal/serve`
- 完成标准: Wave 1 全部 12 个原顶层 Go 包归位完成，`go build ./...` 与 `go vet ./...` 零报错，受影响包测试全绿，完成本地原子提交。
- 依赖: T04

### T06 单调用方子域子包归位（oneshot / install）

- 文件: `internal/oneshot/**` → `internal/job/oneshot/**`、`internal/install/**` → `internal/updatecheck/install/**`，以及引用方（预期：`internal/job/`、`internal/httpapi/`）
- 动作:
  1. 用 `git mv` 将 `internal/oneshot` 迁至 `internal/job/oneshot`（保持包名 `oneshot` 及既有 G024 `JobRunner` 依赖倒置接口，避免 `Request`/`Result`/`JobSpec` 符号冲突）。
  2. 用 `git mv` 将 `internal/install` 迁至 `internal/updatecheck/install`（保持包名 `install`，保留 `Manifest`/`Request`/`Resolver` 清晰边界）。
  3. 更新全部 import 路径并核查无循环依赖。
- 验证:
  - 运行目录：`.`
  - `rg -n 'internal/(oneshot|install)\b' internal/ cmd/`（0 命中）
  - `go list -deps ./internal/job/oneshot | Select-String -Pattern 'internal/job$'`（0 命中，G022 无环）
  - `go test -count=1 ./internal/job/oneshot ./internal/updatecheck/... ./internal/httpapi`
- 完成标准: `internal/oneshot` 与 `internal/install` 顶层目录已删除，G024 seam 完整保留，测试全绿，完成本地原子提交。
- 依赖: T05

### T07 极小单/双调用方微包下沉（netproxy / waitgate / needsreply）

- 文件:
  - `internal/netproxy/**` → `internal/serve/netproxy.go` + `internal/serve/netproxy_test.go`（唯一调用方 `internal/serve/serve.go`）
  - `internal/waitgate/**` → `internal/waitnotice/gate.go` + `internal/waitnotice/gate_test.go`（调用方 `internal/today/`、`internal/workbench/`、`internal/inbox/surfaces_test.go`）
  - `internal/needsreply/**` → `internal/msgprefix/needsreply.go` + `internal/msgprefix/needsreply_test.go`（调用方 `internal/runner/acp/`、`internal/job/`、`internal/hookrelay/`、`internal/worker/*_test.go`）
- 动作:
  1. `netproxy`（53 LOC）：将 `For`/`Install`/`Proxy` 及对应单测迁入 `internal/serve/netproxy.go` 与 `netproxy_test.go`（包内非导出 `netProxyFor`/`installNetProxy`/`netProxy`），更新 `internal/serve/serve.go` 调用，删除 `internal/netproxy/`。
  2. `waitgate`（22 LOC）：将 `GraceSec`/`Ripe` 及对应单测迁入 `internal/waitnotice/gate.go` 与 `gate_test.go`，导出固定签名：
     - `const GateGraceSec = 300`
     - `func GateRipe(now, askedAt int64) (ripe bool, recheckAt int64)`
     函数体逐字保留，更新 `today`、`workbench`、`inbox/surfaces_test.go` 调用，删除 `internal/waitgate/`。
  3. `needsreply`（38 LOC）：将 `Marker`/`Reminder`/`Split` 及对应单测迁入 `internal/msgprefix/needsreply.go` 与 `needsreply_test.go`，导出固定签名：
     - `const NeedsReplyMarker = "[needs-reply]"`
     - `var NeedsReplyReminder = Format(Hint, "", ...)`（文本逐字保持）
     - `func SplitNeedsReply(msg string) (body string, needs bool)`
     函数体逐字保留，更新 `runner/acp`、`job`、`hookrelay`、`worker/*_test.go` 调用，删除 `internal/needsreply/`。
  4. 检查并确保迁入后无文件超过 1000 行（GR104），且 `msgprefix` 仍仅依赖 `internal/i18n`。
- 验证:
  - 运行目录：`.`
  - `rg -n 'internal/(netproxy|waitgate|needsreply)\b' internal/ cmd/`（0 命中）
  - `go list -f '{{.Imports}}' ./internal/msgprefix`（仅 `internal/i18n` 与 stdlib）
  - `go build ./... && go vet ./...`
  - `go test -count=1 ./internal/serve ./internal/waitnotice ./internal/today ./internal/workbench ./internal/inbox ./internal/msgprefix ./internal/runner/acp ./internal/hookrelay`
- 完成标准: 3 个极小顶层目录全部删除，原有专属单测全部随逻辑迁移且零断言修改全绿；Phase 1 全量编译与相关测试全绿，完成本地原子提交。
- 依赖: T06

### T08 引入 gookit/ext@v0.3.0 并迁移 internal/procattr

- 文件: `go.mod`、`go.sum`、`internal/procattr/**`（删除）、`internal/util/procattr_guard_test.go`（由 `internal/procattr/guard_test.go` 迁入），以及全仓引用 `internal/procattr` 的 24 个包
- 动作:
  1. 执行 `go get github.com/gookit/ext@v0.3.0`（注意：`go.mod` 不引入 `replace` 且不改动 `go 1.26.0` 行或添加 `toolchain` 行，遵守 G055/GR101）。
  2. 将全仓 `"github.com/inhere/gofer/internal/procattr"` 替换为 `"github.com/gookit/ext/procattr"`（调用点仍为 `procattr.Background(cmd)`，零函数体改动）。
  3. 将 `internal/procattr/guard_test.go` 迁至 `internal/util/procattr_guard_test.go`（`package util`，保持 `root := filepath.Join("..", "..")`、完整 `execAllow` 表与 `TestExecCallsUseBackground` AST 检查逻辑，核实 `x.Name == "procattr" && sel.Sel.Name == "Background"` 仍精确校验 `ext/procattr` 调用；并顺便核查 `execAllow` 中无因 Wave 1–2 改名而失效的路径条目）。
  4. 删除 `internal/procattr/` 目录，执行 `go mod tidy`。
- 验证:
  - 运行目录：`.`
  - `rg -n 'internal/procattr\b' internal/ cmd/`（0 命中）
  - `go test -count=1 -v -run TestExecCallsUseBackground ./internal/util`
  - `go build ./... && go vet ./...`
  - 跨平台编译：`GOOS=linux go build ./...`、`GOOS=darwin go build ./...`、`GOOS=windows go build ./...`
- 完成标准: `internal/procattr` 已删除，全仓 24 处调用全部切换至 `github.com/gookit/ext/procattr`，Windows 防闪窗 AST 守卫测试在 `internal/util` 下通过，三平台构建全绿，完成本地原子提交。
- 依赖: T07

### T09 internal/notify 纯协议原语薄代理复用 gookit/ext/imbot（含基线回放）

- 文件: `internal/notify/provider.go`、`internal/notify/render.go`、`internal/notify/webhook.go`、`internal/notify/imbot_equiv_test.go`（新增 characterization 用例）
- 动作:
  1. **Characterization 先行与基线回放**：编写 `internal/notify/imbot_equiv_test.go`，仅经由基线已有导出入口覆盖：
     - `NormalizeKind` / `ValidKind`（空串、空白、大小写、generic/dingtalk/feishu、未知 kind `"slack"`）；
     - `Sign`（空 secret、非空 secret 确定性 `sha256=<hex>`）；
     - `ApplyProviderAuth`（generic 原样返回、空 secret 原样返回、DingTalk 固定时间 `timestamp`+`sign` query、Feishu 固定时间 JSON body `timestamp`+`sign`、非法 JSON/非对象 body 报错）；
     - `CheckProviderResponse`（generic 忽略、未知 kind `"slack"` 返回 `nil`、DingTalk 310000/300001 永久拒收 vs 130101 可重试、Feishu `code` 与 `StatusCode` 双拼写含字符串数字编码 19001/19021/19024 永久拒收 vs 11232 可重试、合法 `0`/无 code 返回 `nil`、返回错误可 `errors.As` 为 `*notify.ProviderError` 且 `Error()` 文案一致）；
     - `ValidateWebhookURL` 仍返回 `*notify.HostNotAllowedError`（确认不退化）。
     使用 `git archive 8aea6087` 导出改动前基线到 `tmp/hn6l-base-replay/`，拷入 `imbot_equiv_test.go` 跑 focused 回放，确认基线 commit 上 100% 通过后清理临时目录。
  2. **薄代理切换**（保持 `internal/notify` 全部导出类型、签名、错误类型与行为 100% 不变）：
     - `internal/notify/provider.go`：改为 `type ProviderError = imbot.ProviderError`（类型别名，`*notify.ProviderError` 与 `*imbot.ProviderError` 完全同一类型，零调用方改动）；`CheckProviderResponse(kind string, body []byte) error` 保留 2 行守卫 `kind = imbot.NormalizeKind(kind); if kind != KindDingTalk && kind != KindFeishu { return nil }` 后直接 `return imbot.CheckProviderResponse(kind, body)`；删除重复的 `providerEnvelope`/`providerCode`/`providerPermanentCodes`。
     - `internal/notify/webhook.go`：`Sign(body []byte, secret string) string` 委托 `return imbot.Sign(body, secret)`；**完整保留** `HostNotAllowedError`、`ValidateWebhookURL`、`PostWebhook`。
     - `internal/notify/render.go`：`NormalizeKind` / `ValidKind` / `ApplyProviderAuth` 分别委托 `imbot.NormalizeKind` / `imbot.ValidKind` / `imbot.ApplyProviderAuth`；**完整保留** `RenderMessage` / `RenderMessageWithLimit`（含 i18n）及全部领域消息构造器。
  3. 迁移后用**原断言零放宽**重跑 `imbot_equiv_test.go` 及全部 `notify`/`job`/`httpapi` 相关测试。
- 验证:
  - 运行目录：`.`
  - 基线回放（改动前）：`git archive 8aea6087 | tar -x -C tmp/hn6l-base-replay` → 拷入 `internal/notify/imbot_equiv_test.go` → 在 `tmp/hn6l-base-replay` 运行 `go test -count=1 -v -run TestImbotEquiv ./internal/notify`（PASS 后删除 `tmp/hn6l-base-replay`）
  - 迁移后 focused：`go test -count=1 -v -run TestImbotEquiv ./internal/notify`
  - 相关包回归：`go test -count=1 ./internal/notify/... ./internal/job -run TestDeliverDueProviderErrorIsFinal`、`go test -count=1 ./internal/httpapi -run TestNotifyTestWebhook`
- 完成标准: 基线回放与迁移后测试使用完全相同的断言全部通过；`internal/notify` 重复协议解析/签名代码消除；`*notify.ProviderError` 与 `*notify.HostNotAllowedError` 契约完全保持；完成本地原子提交。
- 依赖: T08

### T10 全量跨平台验证、文档路径同步与 gofer-hn6l 收尾

- 文件: `AGENTS.md`（仅修正其中提及的已移动包名，如 `mcpserver`→`mcp/server`，若有）、`.gofer/tracker/issues.jsonl`（经 `gofer issue close gofer-hn6l` 生成）
- 动作:
  1. 统计最终 `internal/` 顶层包与总包数，核对与计划一致（90 → 72 顶层 Go 包，无残留空目录）。
  2. 检查 `AGENTS.md` 等仓库稳定文档中是否存在已失效的旧 `internal/<old>` 路径引用（仅做事实路径同步；`docs/design/` 历史设计稿保持历史快照不改写；用户可见功能无变化，按 G045 `skills/gofer-usage/` 无需更新）。
  3. 运行完整构建、vet、全量 `go test ./...`（覆盖 Windows 本地与三平台交叉编译/vet）与 `idevstd lint --staged`。
  4. 通过 `gofer issue close gofer-hn6l --reason "..."` 关闭 issue，并随收尾提交一起提交 `.gofer/tracker/issues.jsonl`。
- 验证:
  - 运行目录：`.`
  - `go test -count=1 ./...`（全量绿）
  - `GOOS=linux go vet ./... && GOOS=darwin go vet ./... && GOOS=windows go vet ./...`
  - `go list ./internal/...`（核对顶层包数量 = 72，零循环依赖）
  - `idevstd lint --staged`（0 errors）
  - `gofer repo status --changed`（核对 tracker 变更）
- 完成标准: 全量测试与三平台 vet 全绿，lint PASS，无残留旧路径与空目录，`gofer-hn6l` 关闭，完成收尾本地原子提交；输出 ≤8 行完成总结。
- 依赖: T09

## 回滚与恢复

- **原子提交边界**：T01–T10 每个任务独立一个本地 atomic commit，按波次严格分离 Phase 1（纯目录整理）与 Phase 2（`go.mod` 引入 `github.com/gookit/ext@v0.3.0`）。
- **单步回滚**：任一任务验证失败时，直接回退该任务未提交改动或 `git revert <commit>`，不影响前面已绿波次。
- **Phase 2 独立回退**：若 Wave 3（T08/T09）因网络、依赖或未知平台差异受阻，可直接保留 T01–T07 成果（已达成 90 → 73 顶层 Go 包收敛），完整跳过或回退 Wave 3 而不造成任何半成品状态。
- **共享工作区保护**：禁止 `git stash`、`git reset --hard`、`git checkout -- <非本任务路径>`。

## 人工 Gate

1. **计划批准 Gate（当前暂停点）**：本计划提交候选后立即停止，等待用户明确批准本计划（及确认是否调整可选范围，如 `commands` 专属 3 个包是否保持延后）。
2. **当前执行请求 Gate**：进入实施前须获得用户的明确执行指令（可与计划批准在同一回复中给出）。
3. **外部动作 Gate**：
   - Wave 3 `T08` 若需联机执行 `go get github.com/gookit/ext@v0.3.0`，属出机器网络拉取（公开只读模块），需用户批准本计划（含 `host_or_non_offline_action=REQUIRED`）后执行；
   - `git push`、构建安装本地 `gofer` 二进制、升级/重启本地受管 `gofer-serve` 均未获授权，完成全部本地提交后停在推送前等待用户另行指令。

## 可追溯性

| 目标 / 规则 / 需求来源 | 对应任务 | 验证证据 |
|---|---|---|
| `gofer-hn6l`：`worker` / `mcp` / `stage` / `notify` / `workflow` / `ptyrelay` 子域目录收敛 | T01–T05 | 各任务 `rg` 旧路径清零 + `go list -deps` 无环 + 受影响包 `go test -count=1` |
| G024：单/双调用方微包整理与下沉（`oneshot`/`install`/`netproxy`/`waitgate`/`needsreply`） | T06–T07 | `go list -deps` seam 无环 + `msgprefix` 叶包检查 + 原单测随迁零修改全绿 |
| 用户请求 + CAP-01：`procattr` 等价复用 `github.com/gookit/ext/procattr@v0.3.0` | T08 | `TestExecCallsUseBackground` 在 `internal/util` 通过 + 三平台 `go build ./...` |
| 用户请求 + CAP-02：`notify` 纯协议原语等价复用 `github.com/gookit/ext/imbot@v0.3.0` | T09 | `git archive 8aea6087` 基线回放 + 迁移后 `TestImbotEquiv` 原断言全绿 + `ProviderError`/`HostNotAllowedError` 回归 |
| CAP-03 / CAP-04：零功能回退（保留 `notify/desktop` Link+i18n；延后 `daemon` 防 Windows 命名事件失配） | T04、非目标声明 | `internal/notify/desktop` 全量测试绿；`internal/daemon` 零改动 |
| G022 / G023 / GR104 / G045 / G055 全量收尾与关闭 `gofer-hn6l` | T10 | 全量 `go test -count=1 ./...` + 三平台 `go vet ./...` + `idevstd lint --staged` + `gofer issue close gofer-hn6l` |

## 完成 Gate 与剩余工作

### 完成 Gate

- 全部任务 T01–T10 状态 `DONE` 且各自拥有独立本地 atomic commit；
- 全量 `go test -count=1 ./...` 与 `linux/darwin/windows` `go vet ./...` 全部通过；
- `internal/` 顶层 Go 包确认降至 72 个，无空目录与旧路径残留；
- `gofer-hn6l` 已关闭，skill 无需更新（无用户可见行为变化，G045）；
- 进入 `COMPLETE` 后在进度记录 ≤8 行完成总结，不自动 `git push` 或重启服务。

### 剩余工作（Deferred，不进入本次范围）

1. **`internal/daemon` → `gookit/ext/daemon`**：待 `<WP>/gookit2/ext` 增加自定义 Windows 命名事件前缀（如 `Options.EventPrefix` / `SetEventPrefix("gofer")`）并发布新 tag 后，另立任务迁移，确保 Windows 受管服务在位升级/停止/重载零中断。
2. **`internal/notify/desktop` → `gookit/ext/desknotify`**：待 `gookit/ext/desknotify` 支持点击跳转 `Link`（Windows Toast `activationType="protocol"`）与自定义/i18n 合并标题后，再评估是否替换。
3. **`commands` 专属工具包收敛（可选）**：`internal/certutil`（193 LOC）、`internal/focusremote`（184 LOC）、`internal/proxy`（322 LOC）均仅被 `internal/commands` 引用，本次保持原位以控制范围，后续按需可一键归位 `internal/commands/` 子包。
