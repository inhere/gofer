# Gofer 项目规则

> 本项目稳定开发约定（避免重蹈）；详情见对应 design/plan，本处不赘述。

## 三项目分工（xhen / gofer / suga）

按“谁替你做事、谁承载流程、谁执行”切分，主链 xhen → gofer → suga（用户 2026-11-02 定，2026-11-11 修订）。

- xhen：在 super-agent 之上、替你做事的产品——替代你的一部分工作与能力。意图与人设、原话约束、记忆、委托语义（边界、报告、账本、授权依据）、替你决策（决策台账、打扰策略）、个人日程与提醒、与你本人对话的通道（终端、桌面通知）。
- gofer：super-agent 式工作流的周边能力，xhen 可用之前由人直接使用，让人能轻松管理、跟进更多的事。来源接入（入站事件、轮询外部状态）、准入（确定性规则、权限上限、只记录模式）、工单与跟进（工作项 / plan / todo 订阅外部线程，后续消息接回原工作，跟到 PR 合并等结束条件）、执行编排（job、执行槽位与排队、跨机器 worker、定时、worktree 与交付）、回报（出站通知、回复到原线程）、注意力面（「等我」、今天、收件箱）、运行健康与审计、控制台。需要模型判断的环节（如是否接活）由 gofer 派 suga job 完成，gofer 不内置模型。
- suga：执行引擎。会话与回合、工具执行与审批回调（审批策略由宿主决定）、skills、子 agent、trace。
- 三条连接：
  - xhen → suga：进程内 SDK（`pkg/sugasdk` 等 suga 公开包），xhen 自己思考与对话的大脑（主题会话、轻量委托）；
  - xhen → gofer：提交 job / 工单并回收结果（HTTP/MCP），用于需要真正干活、耗时、换机器、要跟进或要看日志的工作；契约待定；
  - gofer → suga：agent 接入（CLI/ACP，`gofer job -a suga`）。
- 新功能先按上面归属落到对应项目；跨项目需要时扩展连接上的契约，不在另一侧复制一套。xhen 上线后替人使用 gofer 的同一套能力，不另建一套工单与跟进。

## 项目规则

- **G031**: 这是独立工具库，**不要** 将任何业务相关的信息写入提交、文档、代码或配置里
- **G033 CLI 分组（2026-09-20）**：新增的**小工具类命令**一律放在 `gofer tool <name>` 组下（如 `gofer tool cp`、`gofer tool xfer`），不新增顶级命令；只有核心资源名词（job / plan / session / seat / work / steward / agent / worker / template / schedule / wf / tun / project / config / settings / init / guest）保持顶级组。
- **G032 兼容策略（2026-09-18，项目仍在 1.0 前）**：不积累永久兼容层。仍需保留的兼容分支（旧配置键、旧 wire 字段、一次性迁移读取）必须打移除标记 `// DEPRECATED(v<引入版本>): remove in v<+3>`，并在 design/docs 记一笔，几个版本后删除；**没人用或不重要的兼容路径直接剔除**（旧别名、预发布行为回退、已不再部署的 worker 版本容忍），不要为用户不运行的组合设计"老 server/老 worker 也能跑"。additive schema 迁移与可选协议字段照常允许。

### 配置与路径

- **G001 单机部署收敛**：一台机一个 `serve`，项目映射收敛全局 `~/.config/gofer/config.yaml`（`GOFER_CONFIG` 锁定、`project add` 默认写全局）；项目目录可放 `.gofer.project.yaml` 瘦配置（仅偏好，**无 server/storage、准入字段留全局**）。详见 `docs/design/2026-06-22-config-simplification-design.md`。
- **G002 执行路径视角**：gofer 进程侧一切路径（执行 cwd / 读 overlay / 扫描）统一走 `Config.ExecPath(proj)`，由 `server.path_view: host|container`（默认 host）决定取 `host_path` 或 `container_path`；**不做容器自检**。主机侧动作（编辑器打开等）恒用 `host_path`。
- **G003 配置目录 ENV**：用户级配置目录环境变量是 `GOFER_CONFIG_DIR`（常量 `config.EnvConfigDir`）；代码引用常量、勿写死字面量。

### CLI

- **G011 `-c` 统一绑定**：`-c/--config` 经公共 `bindConfigFlag(c)` 绑 `config.InputCfgFile`，命令前后均可放；新增子命令一律调它、**勿各自重复绑定 `-c`**。worker 配置独立用 `--worker-config`（worker.yaml，语义不同，不走 app `-c`）。
- **G012 gcli 行为坑**：gcli 无 App 级 PersistentFlags——app 级 flag 只在命令名**之前**消费、不下放子命令；要"命令后也可用"须命令级绑定（即 G011 的 helper）。shell 补全是 gcli 内置 `--gen-completion`（**非** `completion` 子命令）。
- **G013 daemon 模式（`-d/--daemon`）**：serve/worker 后台化用 env-sentinel **re-exec 自身**（Go 不能安全 fork），编排在 `internal/daemon`（`Setsid` 真 detach，unix 实现/windows 报不支持）；`commands` 入口**只**判断 `-d` 并调 `daemon.Spawn`/转发（G021）。运行时文件统一 `<config-dir>/run/`（serve.{pid,log} / worker-`<id>`.{pid,log}），经 `config.RuntimeFilePath` 解析；停机是启动命令的子命令 `gofer serve stop` / `gofer worker stop [<id>]`（worker 省略 `<id>` 时取 worker.yaml 的 `worker_id`），读 pidfile 发 SIGTERM，共用 `stop.go` 的 `stopDaemon`。serve 优雅停机靠 `httpapi.Server.RunCtx`(ctx 取消→`Shutdown`)，worker 靠既有 `worker.Serve`。

### 代码分层（重构后基线，B 组 2026-06-25）

- **G021 入口只做绑定/校验/转发**：`commands`/`httpapi`/`mcp/server` 三入口层不放业务/编排逻辑；编排放 `internal/core`(组装)/`serve`(进程编排)/`streaming`(流式)，业务放 `internal/job` 等。非命令入口（组装、健康探针等）**不放 `commands`**。
- **G022 依赖单向、防环**：入口 → 编排(core/serve/streaming) → job → 数据层(jobstore/project/agent/runner/store/config…)；底层/业务层**绝不**反向 import 入口/编排层。新增包后以 `go build`/`go vet`/`go list -deps` 验环。详见 `docs/design/2026-06-25-code-layering-refactor-design.md`。
- **G023 重构铁律**：搬迁/拆分代码**零行为变化**（函数体逐字，仅改包/导出性/import），每步全量 `go test ./...` 绿背书；专属测试随逻辑迁移、覆盖不降。
- **G024 子域升包判据 + 依赖倒置**：拆文件改善阅读、**升包改善边界**；一个子域满足「域自洽 + 反向 seam 够窄 + 正向可接口化 + 收益>代价」(D-B8) 才升为子包，否则留包内按文件聚合。已落地：`internal/job/workflow`（链编排引擎，design §13）——`job` 经 `WorkflowAdvancer` 接口反向回调（job 不 import workflow），`workflow.Engine` 经 `JobOps` 接口取宿主能力；共享类型（`RetryPolicy` 等 `JobRequest` 字段类型）留 `job`。新子域抽取沿用此「双接口依赖倒置」模式。

### 公共 util（CodeQL 基线，2026-09-20）

- **G041 分配容量提示走 `util.CapSum/CapMul`**：`make([]T, 0, n)` / `make(map[K]V, n)` 的容量提示一律经 `internal/util`（`CapSum(len(a), len(b))`、`CapMul(len(m), 2)`），**不要**在 `make` 里写 `len(a)+len(b)`、`len(m)*2` 这类算式——GitHub CodeQL `go/allocation-size-overflow` 会报「分配大小计算可能溢出」（回绕成负数后 `make` 直接 panic）。CapSum/CapMul 先把每个入参 clamp 到 `MaxHint`(1<<20) 再在 int64 上运算，任何入参（含 `math.MaxInt`）都不可能回绕；容量只是提示，clamp 最多多一次扩容、不改变可观察行为。
- **G042 env 合并走 `util.Environ/MergeEnv/EnvWith`**：进程 env 与 job env 的合并一律用 `internal/util`——`Environ(extra)`（`cmd.Env` / pty `Spec.Env`；extra 覆盖继承值）、`MergeEnv(base, extra)`（extra 覆盖 base，空 extra 返回 base 不拷贝）、`EnvWith(base, overrides)`（总是新 map，gofer 自有 key 压过调用方 key）。**不要**再各自写 `mergedEnv` / `mergeEnv` 副本（曾有三份 mergedEnv + 两个 map 合并 helper，口径已漂移）。
- **G043 内置 runner 两个拼写只有一个归一化入口**：server 本机内置 runner 有 `local`（canonical：wire / DB `jobs.runner` / `/v1/runners` / Web 一律这个）与 `server`（CLI 对外拼写，`--runner` 默认值）两个拼写，常量在 `internal/config`（`BuiltinLocalRunner` / `BuiltinLocalRunnerAlias`）。**所有输入边界**（`Submit`/`Validate`/`resumeJob`/任务书模板的 runner 默认值、`allowed_runners` 校验）必须经 `config.NormalizeRunnerName`（唯一入口，纯拼写映射、大小写不敏感，无 declare-wins 分支）；**`server` / `local` 是保留名**：自定义 runner、worker id（`worker add` / `POST /v1/workers` / `init worker` / worker.yaml `worker_id` / `server.workers` 键）都不得使用，`runners:` 里唯一合法的声明是 `local`（或同义 `server`）+ `type: local`，由 `config.validate` 在加载/校验/控制台写接口统一拒绝（`config.CheckWorkerID` / `ReservedRunnerName`）；**不要**再在某个入口各写一份 switch——曾只有 CLI 翻译 `server`，于是 HTTP/SDK/MCP/`-f` 任务文件/模板一律报 `runner "server" is not allowed in project`，而 `allowed_runners: [server]` 连 `config validate` 都过不去。 **Web 显示统一用 `server`**（前端 `web/src/utils/runnerDisplay.ts` 的 `runnerLabel`，必要时括注“本机”）：只改显示，提交值与比较仍用规范名 `local`，不改内部/wire/DB；因为保留名规则，显示映射没有任何例外。
- **G044 内置 agent 模板要能自证来源**：`agent.Resolve` 从内置模板注入的 agent 必须带 `injected` 标记（`config.MarkInjectedAgents` → `Registry.Injected()`），列表类读路径（`GET /v1/agents` 的 `injected` 字段、Web Agents 页的「内置」徽标）要把它显示出来。否则 Web 上会出现"config.yaml 里根本没写却在列表里"的 agent（如 `claude-acp`/`omp-acp`），用户无法判断来源。注入是 detect-gated 的（本机 PATH 上装了该 CLI 才注入），操作员显式声明的同名 agent 整条覆盖模板。**项目同理**：config 没声明 `default` 项目时，server 在 agent resolve 之后注入内置 `default`（指向默认工作空间 `~/.gofer/workspace` / `GOFER_WORKSPACE`，`config.InjectDefaultProject`，定义与 `gofer init` 共用 `config.DefaultWorkspaceProject`），带 `injected` 标记（`GET /v1/projects` 的 `injected` 列表、`/v1/config` 与 `/v1/meta` 的项目 `injected` 字段、Web Projects 页与 `gofer project ls` 的「内置」），保存配置时剥掉；编辑内置项目（写入后）即成为声明项目，删除内置项目被拒（409），显式声明的 `default` 整条覆盖。

### HTTP 路由与权限（2026-10-15）

- **G056 路由必须声明、权限必须登记**：新增或修改 `/v1` 路由，必须在 `internal/httpapi/authz_routes.go` 的 `routeDecls` 里写明声明类别与权限（`Require` / `InHandler(deny|filter)` / `Public` / `NoUserSurface`，以及 `JobCred` / `WorkerSelf` / `External` / `Static` 标注）；没声明的路由 `buildRouter` 直接 panic（`wrapRoutes`），覆盖测试 `TestEveryRouteIsDeclaredOrPending` 也会红。新增权限要在 `internal/authz` 的 `catalog` 登记说明、风险、可否授予会话、范围、来源与种入版本，判定只走 `s.can`——**不要**在 handler 里再读配置的能力位或 governance 开关（旧判定已删）。改完这两处必须重跑 `go generate ./internal/httpapi/...` 更新 `docs/reference/permissions.md`：过期检查测试 `TestAuthzReferenceIsUpToDate` 会让不一致的提交失败；这份生成文档是权限的对外权威参考（设计稿附录 A 只是当时的冻结快照，不再维护）。用户可见的权限变化按 G045 同步 skill references。

### 测试稳定性（2026-10-10，gofer-r7am）

> 背景：全量负载下的「偶发失败」根治后，Windows 全量 ×3 + Linux race 全量 ×2 零失败；过程中揪出 10 个生产 bug。设计与根因表：`docs/design/2026-10-10-flaky-tests-root-cause.md`。

- **G051 测试生命周期**：测试里启动的组件（job 服务、work / steward、worker client、pty 中继、HTTP server、子进程）必须在关库和 TempDir 清理**之前**停止并等待。job 服务用 `job.Service.Drain`（测试）/ `Shutdown`（生产），worker 测试用 `worker.StartClient` + `worker.DrainJobsOnCleanup`，work / steward 用 `Close`。`t.Cleanup` 后注册先执行：先 `t.TempDir()`，再注册关库，最后注册停组件。**不要**把 `Get().Status` 是终态当成 job 已结束——终态先于落库与收尾，要等 `jobs.Wait(id)`。
- **G052 计时**：成功路径的等待一律用 `internal/testutil/wait`（`wait.For` / `wait.Until` / `wait.Timeout`，deadline 按 `GOFER_TEST_TIMEOUT_SCALE` 伸缩），给足 5–10s，满足条件立即返回；只有断言「应当超时」的用例才用短 deadline。测试里设置的生产计时阈值（fastFailure、budget、idle）要远大于测试实际耗时。新测试不写「固定 sleep 后断言」。
- **G053 隔离与封闭**：改环境变量用 `t.Setenv`；写全局状态的生产代码在测试里要复位（commands 包有 TestMain 与 flag 快照复位，新增 `*Opts` 全局变量要登记，否则 `TestFlagGlobalsRegistryComplete` 失败；CI 以 `-shuffle=on` 跑 commands）。测试不执行 PATH 上的 gofer、不连真实 server，子进程用 testcmd，且在计时开始前取 `testcmd.Path`。stub handler 里不用 `t.Fatalf`（用 `t.Errorf` + `http.Error` + `return`）。
- **G054 失败不默认是偶发**：全量失败先保存完整输出，按 A（后台活过测试）/ B（计时）/ C（生产时序 bug）/ D（隔离）归类查根因；C 类单独提交并带「修复前失败」的回归测试。加压复现时同一时刻最多一个加压脚本、忙循环 ≤ nproc/2、单次 ≤ 120s，用完确认退出（机器与 Windows 主机共享 CPU）。

- **G057 schema 改动要能升级旧库**（2026-10-28）：jobstore 的基础 schema 在迁移**之前**执行，里面的语句（索引、视图等）不能引用只有迁移才会加上的列——新建库上没问题，旧库上会直接启动失败（v0.202.0 / v0.202.1 因 `idx_workflows_project` 起不来，受管升级自动回滚）。`TestOpenUpgradesPreviousReleaseSchema` 用 `internal/jobstore/testdata/schema-v*.sql`（上一个发布版本的建表语句）建库再用当前代码打开；改 schema 时它必须通过，发布了改过 schema 的版本后把该版本的 schema 导出补进去（导出方法见测试文件头注释）。

### 文档与 Skill 同步（2026-10-02，2026-10-11 修订）

- **G045 用户可见功能必须同步 gofer-usage skill 的对应 references**：新增或修改用户 / agent 可见的功能（CLI 命令与 flag、HTTP 接口、job / 会话行为、配置项、协议门槛、默认行为变化）时，同一批提交里同步更新 `skills/gofer-usage/` 中**对应主题的 `references/` 文件**；`SKILL.md` 只在**入口层**有变化（最常用命令、自检、★ 开发流程速查）时才改。删掉或改正被推翻的旧说法；内容以代码和 `--help` 为准，不写尚未实现的功能。HTTP 接口 / 字段细节写进 `docs/reference/http-api.md`，不写进 skill。原因：skill 是 Claude / codex 等 agent 了解 gofer 的入口，曾落后两周导致 agent 不知道 `worker reload`、持续会话、web 传话等功能；各机器的 skill 已改为链接到仓库源文件，仓库一更新即全局生效。汇报里列出 skill / references 改了哪些文件；没有用户可见变化时写明"skill 无需更新"。
- **G046 对外产物按通用平台视角写**：gofer 是通用 agent 任务控制平台，主要用户是**其他项目**，本仓库只是用户之一。对外产物——`skills/gofer-usage/`、`gofer repo prime` 注入文案、job prompt 注入段、内置 / 示例 / 工作流模板（`docs/examples/templates`、`internal/job/workflow` 内置模板）、`gofer init` 生成的配置与 `config/*.example.yaml`、默认 rules、README——一律按「任意项目怎么用 gofer」来写：
  - gofer 自身的开发约定（本仓库的 worktree / `web/node_modules`、发版流程、验证命令、设计稿命名等）放 `AGENTS.md`、`docs/runbook/`、项目记忆，**不进**对外产物；gofer 自用的任务书模板放本仓库 `.gofer/templates/`。
  - `SKILL.md` 只放最常用的简明入口（自检、project key、job 速查、★ 开发流程速查等）；进阶与运维细节放 `references/`；HTTP API 放 `docs/reference/`。
  - 不写路线图编号（JOB-xx / PLAN-xx 之类）、issue id、实测日期、协议版本考古和 `DEPRECATED` 历史；不出现个人环境信息（本机路径、内网 IP、个人容器布局、特定 worker 名），示例用 `<project>` / `<server-ip>` 之类占位。
  - 示例不绑定某种语言或某个 agent；验证命令写成变量或「按项目 rule 记忆」。
  - 语言：一个模板 / prompt 内部不要中英混杂。
  - 原因：2026-10-11 用户指出 gofer-usage skill 偏向 gofer 自身细节，干扰其他项目使用（gofer-8g1t）。

### 能力清单

- **G058 能力清单随发版更新**（2026-10-29）：[`docs/capabilities.md`](docs/capabilities.md) 按整体 / 板块 / 子项列出 gofer 当前能做什么、入口与文档去向、稳定程度，是了解「gofer 有什么」的首选入口。每次发版对照 CHANGELOG 同步：新增能力加行、行为变更改描述、移除删行、「开发中」一节里发版的条目迁入对应板块；文首「适用版本」改成本次版本号。

### gofer 仓库自身开发约定

- **并行 worktree**：并行的子 agent / 分支各用一个 worktree，目录 `.worktrees/<name>`（`git worktree add .worktrees/<name> -b <branch>`，该目录已被忽略），合并用 `--no-ff`，合并后删 worktree 与分支。worktree 里跑前端要把主 checkout 的 `web/node_modules` 链接过去（`ln -s <主 checkout>/web/node_modules web/node_modules`）。
- **开 worktree 前先提交 tracker**：worktree 里的 `.gofer/tracker` 是建分支那一刻的副本，之后新建 / 修改的 issue 它看不到。tracker 的 jsonl 合并靠合并驱动（`gofer repo merge-driver --install`），合并后用 `gofer repo status --changed` 核对。
- **容器与主机**：在容器里 `git worktree add` 的 worktree，`.git` 指向容器路径，主机上的 git 在里面会失败；要在主机跑依赖 git 的 job，就在主机建 worktree 或在主 checkout 里跑。
- **设计稿**：放 `docs/design/YYYY-MM-DD-<主题>-design.md`，**文档头写 issue id**；issue 的 `--design` 写设计稿路径；实施后在设计稿末尾补「实施记录」。`gofer issue brief` 靠这三点找回设计。
- **发版 / 换二进制**：见 [`docs/runbook/release-and-binary-swap.md`](docs/runbook/release-and-binary-swap.md) 与项目记忆 `gofer-release-flow`；受管 server 的操作见 [`docs/runbook/2026-10-08-serve-management-runbook.md`](docs/runbook/2026-10-08-serve-management-runbook.md)。
- **发布前查私有名（G031 的执行手段）**：发版 / 对外发布前跑 `sh scripts/check-private-names.sh`——它读**不入库**的 `.private-names`（格式见 `.private-names.example`，一行一个 ERE），扫 `git ls-files`，命中私有项目名 / 主机名 / worker 名 / 内网地址就非零退出并列出命中的行。名单本身不得提交。
- **G055 Go 版本跟进**：`go.mod` 的 `go` 行跟最近两个 Go 大版本里**较旧**的那个（当前 1.26），CI 矩阵里 **Ubuntu 跑 `[较旧版本, stable]`，Windows 与 macOS 只跑 `stable`**（发布用的二进制本来就是 stable 构建的）：Go 版本差异由 Ubuntu 的两个版本覆盖，平台差异与 Go 版本无关，而「Windows + 较旧版本」由发版前的本地 Windows 全量覆盖（见记忆 `gofer-dev-verify`）；Windows 每多一个版本就是整组 5 个分片多排 5 个 job，是排队时间的主要来源。`release.yml` 用 `stable`；**不写 `toolchain` 行**——写了会让 CI 的旧版本那一路被自动换成更新工具链，等于没测。Go 每次发新大版本（每年 2 月、8 月）后跟进一次：`go.mod` / CI 矩阵 / `README.md` + `README.zh-CN.md` 的「Go x.y+」一起改，改完验 `go build ./...` 与 `go vet`（linux / windows / darwin）。
