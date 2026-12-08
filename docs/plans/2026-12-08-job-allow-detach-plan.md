<!-- template_id: plan; template_version: 1.3.1 -->
# job 允许脱离管控运行（--allow-detach）实施计划

> 状态：Draft 0.2 / 已批准（用户 2026-12-08「已批」，回复「批准计划 0.2 并开始实施」与放行评审的请求）
> issue：gofer-q0cj；设计：[2026-12-08-job-allow-detach-design.md](../design/2026-12-08-job-allow-detach-design.md)（0.2，已批准）
> 思考模式：RIGOROUS。核心目标：按设计 0.2 交付 `allow_detach`。scope freeze：设计 0.2 的范围与非目标，不扩展到进程跟踪 / 租约（gofer-ad2u）。review budget：一轮合并轴评审，无 `CORE_BLOCKING` 即停。

## 修订记录

| 版本 | 日期 | 作者 | 摘要 |
|---|---|---|---|
| 0.1 | 2026-12-08 | Claude | 初稿 |
| 0.2 | 2026-12-08 | Claude | 按评审（无阻断，5 条纠正）：worktree / ref 拒绝挪到 worktree 判定之后（含项目默认 worktree）；补 `runner.Forward` 与 `job/forward.go`、`runReq` 赋值、`job.submitted` 两处事件；钉版本测试 7 个；resume 只在非交互续接继承；MCP 工具名改正；测试补「正常退出后孙进程存活」；T4 第 (4) 项结论限定为嵌套作业内，Q1 以作业核查为准 |

> 仅语义变化递增版本；纯 identity/provenance/元数据纠正沿用原版本，并在 Git/进度记录中留痕。

## 目标与完成定义

目标：`gofer job run --allow-detach`（HTTP / MCP / 任务文件 `allow_detach`）提交的非交互 job，其后代进程在 job 结束、超时、取消后继续运行；默认行为不变。

完成定义：T1–T4 完成标准全部满足；`gofer-verify` 四路通过；主机实测（T4）结论写入 skill 文档；CHANGELOG「[未发布]」有条目。

## 范围、排除项与授权

范围：设计 0.2「范围」1–5 项。排除：设计 0.2「非目标」全部（进程跟踪 / 租约、pty / 会话 / ACP、权限、`--worktree` 组合、工作流步骤）。

授权：计划批准后在 gofer 仓库 worktree 实施与本地提交、合并到本地 main；不 push、不发版、不安装（安装另行请求）。T4 的主机实测只起停测试自己的进程（按 PID），不重启生产 server / worker——「服务重启后是否存活」用一个测试用的独立 `gofer serve`（临时配置、临时端口）在主机验证。

- `host_or_non_offline_action=REQUIRED`

## 输入与批准证据

- 设计 0.2：用户 2026-12-08「批准设计 0.2」。
- 设计评审：一轮合并轴评审，无 CORE_BLOCKING，7 条 CORE_CORRECTIVE 已并入 0.2。
- 前置修复 gofer-jj6h（facb0080：普通 job 作业对象不再允许 breakaway）已在 main。

## Capability Discovery

### Capability decisions

| capability_id | required_capability | searched_candidates | direct_reuse | thin_adapter_or_owner_extension | decision | proven_gap | duplication_and_lifecycle_risk |
|---|---|---|---|---|---|---|---|
| CAP-01 | job 请求布尔字段贯通（存储 / 派发 / 显示） | `hosted`、`ReadDirs`、`Notify` 的既有路径；`request_json` 持久化 | 是 | 在既有 owner 内加字段 | DIRECT_REUSE | none | 无：沿用 `request_json` 与 worker 协议门槛模式 |

### New module candidates

| candidate_id | capability_id | proposed_module | searched_candidates | direct_reuse_gap | thin_adapter_or_owner_extension_gap | proven_gap | unique_owner_and_lifecycle | deletion_or_merge_handling |
|---|---|---|---|---|---|---|---|---|
| NONE | none | none | none | none | none | none | none | none |

### Rejected new tools

| rejected_candidate | capability_id | deletion_test_and_reason |
|---|---|---|
| NONE | none | none |

## 前置检查与 fail-closed 条件

- workspace baseline：Git root `inhere-tools/gofer`，branch `main`，HEAD `641db22f`（含 facb0080），`git status` 仅 tracker 变化（本会话）；worktree `.worktrees/q0cj-allow-detach`（分支 `feat/q0cj-allow-detach`）在主机创建。
- 开 worktree 前提交 tracker（AGENTS.md）。
- fail-closed：facb0080 的 verify（wf-2612082206-a383ff）未通过则先修它，再开 worktree；T1 发现需要改 jobs 表 schema、新增路由或权限 → 属 Semantic Amendment，停下回到计划评审。

## 波次与依赖

- 波次 1：T1（后端，sonnet 子 agent）。
- 波次 2：T2（CLI 显示、web、文档，suga）依赖 T1 的字段名与 JSON 形态；T3（反向验证与全量）在 T1、T2 合并后。
- 波次 3：T4（主机实测，Claude 本人）依赖 T3。

## 任务

### T1 后端：字段、校验、runner、worker 协议、peer 转发

- 文件: `internal/job/{model.go,submit.go,hold.go,forward.go,persistence.go,resume.go,hosted_worker.go 或同目录新文件}`；`internal/runner/runner.go`（`Request` 与 `Forward`）；`internal/testutil/testcmd`（`spawn-child` 加「父进程立即退出、子进程长睡并写 pid」模式）；`internal/runner/local/runner.go`；`internal/runner/worker/runner.go`；`internal/runner/peerhttp/runner.go`；`internal/wsproto/frames.go` 与钉住版本 33 的 7 个测试；`internal/worker/dispatch.go`；`internal/commands/job.go`（`--allow-detach` 选项与 `job show` 行）；`internal/mcpserver/server.go`（工具参数）；对应 `_test.go`。
- 动作:
  1. `JobRequest.AllowDetach bool` — `json:"allow_detach,omitempty" yaml:"allow_detach,omitempty"`；`JobResult.AllowDetach bool`（`json:"allow_detach,omitempty"`），`fromRecord` 与内存结果从请求读回。
  2. 校验分两处：(i) `Submit` 中与 hosted / session 同段（submit.go 约 286–306）：`AllowDetach && (Interactive || Session)` → `ErrInvalidRequest`，文案 `allow_detach is only supported for non-interactive commands without --session`；本机（`!remote`）且 `agent.ResolveAgent` 得到 `TypeACPAgent` → `allow_detach is not supported for ACP agents`。(ii) worktree 判定（`worktreeRequested`，submit.go 约 477，含项目 `worktree_default`）之后、workDir 解析之前：`AllowDetach && (Worktree || Ref != "" || WorktreeFrom != "")` → `allow_detach cannot be combined with a worktree (including the project's worktree_default)`。开了 `worktree_default` 的项目因此一律拒绝 allow_detach（仓库没有 `--no-worktree`），T2 文档写明。
  3. `runner.Request.AllowDetach`；local runner：Windows 上 `AllowDetach` 时不建 proctree；unix 上照常 `Configure` / `Attach`，`ctx.Err()!=nil` 时不 `tree.Kill()`。用一个小函数 `containment(req) (tree *proctree.Tree, kill bool)` 收口，不在多处分支；不建管控时返回对 nil 安全的 tree（`Configure` / `Attach` / `Kill` / `Release` 在各平台都容忍 nil 接收者，补测试固定）。`ErrWaitDelay` 提示行在 `AllowDetach` 时改为说明「后台进程仍持有 job 的输出管道，请把它的输出重定向到文件」。
  4. wsproto：Dispatch 帧加 `allow_detach`；`AllowDetachMinProtocolVersion = 34`、`SupportsAllowDetach`；`CurrentProtocolVersion = 34`，7 个钉版本测试（credential / file_xfer / messenger / policy / session / skills / image_say）改为 34 并改说明。
  5. `runner.Forward` 加 `AllowDetach`，`internal/job/forward.go` 的 `remoteForward` 赋值（同 `Hosted: req.Hosted`）；提交时提前拒绝（照 `checkHostedWorker` 新增一个 check，在 submit.go 约 466 同处调用）；派发时 `internal/runner/worker/runner.go` 的 `unsupportedDispatchFields` 的 `lacks` 加 `allow_detach`、组帧带字段；`internal/worker/dispatch.go` 的 `JobRequest{...}` 字面量显式带字段。submit.go 组装 `runReq` 处（约 813 起）显式 `runReq.AllowDetach = req.AllowDetach`；`job.submitted` 事件详情在 submit.go（约 1345）与 hold.go（约 528，held 路径）两处都带 `allow_detach`。
  6. peerhttp（runner.go 约 70 起，由 `runner.Forward` 重建 `JobRequest`）带 `AllowDetach`。
  7. resume：只在 CLI 非交互续接时继承源 job 的 `AllowDetach`；交互续接与 ACP 会话续接不继承（否则会被新的 Submit 校验拒绝）。
  8. CLI：`job run --allow-detach`（Execution 分类，帮助说明「job 起的进程在 job 结束 / 超时 / 取消后继续运行；后台服务须自行重定向输出」）；`job show` 在 true 时输出 `allow_detach: true`。MCP `gofer_run_job`：`runJobInput` 结构加 `allow_detach` 字段，handler（server.go 约 945）手写映射到 `JobRequest`。
- 验证: 在 worktree 根运行 `go build ./cmd/... ./internal/...`；`GOOS=windows go vet ./internal/runner/... ./internal/job/... ./internal/worker/...`；focused：`go test ./internal/runner/local/ -run AllowDetach`、`go test ./internal/job/ -run AllowDetach`、`go test ./internal/runner/worker/ -run AllowDetach`、`go test ./internal/runner/peerhttp/ ./internal/worker/ ./internal/mcpserver/ -run AllowDetach`、`go test ./internal/wsproto/`、`go test ./internal/commands/ -run 'JobRun.*AllowDetach|JobShow'`；Windows 侧由 Claude 在主机跑 `./internal/runner/local/`。新增用例至少：(a) `AllowDetach` 时取消后孙进程仍存活，Run 返回后立即断言 `proctree.Alive(pid)`（`tree.Kill` 在 Run 返回前同步执行，无需 sleep）；不带时被结束（已有用例）；(b) `AllowDetach` 时命令正常退出后孙进程仍存活（Windows 默认在此时结束后代，是关键差异）；(a)(b) 同一测试文件两端都跑，清理按 G051：在所有 `t.TempDir()` 之后注册 `t.Cleanup` 按 pid 结束孙进程并 `wait.For(!proctree.Alive(pid))`；(c) Submit 拒绝 interactive / session / `--worktree` / 项目 `worktree_default` / 本机 ACP；(d) 旧协议 worker 被拒（提交时与派发时各一）；(e) `request_json` 往返后 `JobResult.AllowDetach` 为 true；(f) CLI 经 `app.Run` 分发（GR110）提交带 `--allow-detach` 的请求体含字段；(g) 非交互 resume 继承、交互续接不继承；(h) `job.submitted` 事件详情带 `allow_detach`（普通与 held 两条路径）。
- 完成标准: 上述命令全部通过；`git diff --stat` 无无关文件、无注释删除；未改 jobstore schema、未新增路由或权限。
- 依赖: 无。
- 推荐执行者: sonnet 子 agent（进程管控与协议门槛属核心）。

### T2 显示与文档

- 文件: `web/src/api/types.ts`（job 类型加 `allow_detach?: boolean`）；`web/src/views/JobDetail.vue`（概览徽标，参照 `hosted-badge`）；`web/src/i18n/pages/*.ts`（中英成对）；对应 web 测试；`skills/gofer-usage/references/job-advanced.md`（替换 jj6h 时加的「超时 / 取消会结束 job 起的全部进程」段，补 `--allow-detach` 用法、输出重定向硬性要求、适用范围（exec 与一次性 cli agent）、与 `--worktree` / 项目 `worktree_default` 不可组合、重启边界占位待 T4 填）；`docs/reference/http-api.md`（`allow_detach` 请求 / 响应字段、400 文案）；`CHANGELOG.md`「[未发布] / 新增」一条。
- 动作: 按上列逐项修改；文档示例用通用占位（G046），不写个人环境。
- 验证: 主机运行 `cd web && npx vue-tsc --noEmit && npx vitest run`（Claude 在主机跑）；`go test ./internal/changelog/`。
- 完成标准: web 详情页对 `allow_detach: true` 的 job 显示徽标、false 不显示（测试覆盖）；文档三处更新。
- 依赖: T1（字段名与 JSON 形态）。
- 推荐执行者: suga。

### T3 合并、反向验证与全量

- 文件: 无新增（仅合并）。
- 动作: 合并 T1、T2 到本地 main（`--no-ff`，主机脚本）；反向验证：把 local runner 的 `AllowDetach` 分支短路为受管控，确认 (a)/(b) 用例失败后还原；跑 `gofer-verify`。
- 验证: `gofer wf run --template gofer-verify -p my-tools-dev --var commit=<合并后 HEAD>` 四路通过；反向验证输出含 FAIL 且非 `[build failed]`。
- 完成标准: verify 通过；反向验证记录在 issue 评论。
- 依赖: T1、T2。
- 推荐执行者: Claude。

### T4 主机实测（Windows）

- 文件: `tmp/q0cj/`（WP 根，测试脚本与临时配置）；结论回填 `skills/gofer-usage/references/job-advanced.md`。
- 动作: 用合并后构建的 `gofer.exe`，在主机以临时配置起一个测试 server（`GOFER_CONFIG` 与 `GOFER_CONFIG_DIR` 都指向 `tmp/q0cj/`，临时端口、临时数据目录、不配 workers，前台进程，不动生产服务；脚本先探测 python 可用（排除 Windows Store 占位程序）与端口空闲，不满足直接报环境不满足而非 FAIL）。注意：该测试本身作为 gofer job 运行在生产 server 的作业对象内，T4 job 结束时作业对象会兜底清掉所有测试进程（安全网），因此第 (4) 项结论只代表「嵌套作业内」：(1) 提交 `--allow-detach` 的 `bash -lc "nohup python -m http.server <port> > svc.log 2>&1 < /dev/null &"`，job 结束后端口仍在监听；(2) 不带参数同样提交，job 结束后端口不在；(3) 带参数且 `--timeout 10` 让 job 超时，服务仍在；(4) 停掉测试 server，看 (1)(3) 的服务是否仍在（结论标注为嵌套作业内）；全部完成后按 PID 结束测试进程。Q1 的文档结论以此为准：只读核查生产 server 进程是否在作业对象里（`IsProcessInJob`）及该作业的限制（是否 KILL_ON_JOB_CLOSE / 拒绝 breakaway），结合升级路径（`internal/serve/update_apply.go`）写明「脱离进程存活到受管服务重启为止」或实测更宽的边界；不重启生产服务。
- 验证: 脚本输出逐项 PASS / 实测结论；残留核查脚本确认测试端口全部释放。
- 完成标准: (1)(2)(3) 符合预期；(4) 与受管作业核查的结论写入 skill 文档；无残留进程。
- 依赖: T3。
- 推荐执行者: Claude。

## 回滚与恢复

- 每个任务在独立 worktree / 分支，合并前 main 不受影响；合并后出问题 `git revert -m 1 <merge>`。
- 无 schema 变更；协议版本 34 的 worker 与 33 的 server 互通（server 不发该字段时 worker 忽略）。
- 恢复点：T1、T2 各自分支 HEAD；main 合并前 HEAD 记录在 issue 评论。

## 人工 Gate

- 本计划批准（实施授权需同一句或另行明确，例如「批准计划 0.1 并开始实施」）。
- 安装到生产 server / worker、push、发版：均不在本计划授权内，另行请求。

## 可追溯性

| 需求（设计 0.2） | 任务 | 验证 |
|---|---|---|
| 字段贯通 CLI / HTTP / MCP / 任务文件 | T1-1、T1-8 | T1 (f)、HTTP 经 BindJSON 自动透传（T1 (e) 往返） |
| 存储读出不改 schema（D5） | T1-1 | T1 (e) |
| local runner 不结束后代（正常结束 / 超时 / 取消）；unix 保留进程组（D2） | T1-3 | T1 (a)(b)、T3 反向验证、T4 (1)–(3) |
| 拒绝 pty / 会话 / worktree（含项目默认）/ ACP（D3、D6） | T1-2 | T1 (c) |
| worker 协议门槛提前 + 兜底（D4） | T1-4、T1-5 | T1 (d) |
| worker / peer 转发 | T1-5、T1-6 | T1 (d) 与 peerhttp / worker 字段测试 |
| `job.submitted` 事件带字段 | T1-5 | T1 (h) |
| resume 非交互继承 | T1-7 | T1 (g) |
| 显示（job show / web） | T1-8、T2 | T1 (f)、T2 web 测试 |
| 输出重定向硬性要求、重启边界（Q1） | T1-3、T2、T4 | T4 结论回填文档 |

## 完成 Gate 与剩余工作

- 完成 Gate：T1–T4 完成标准满足、verify 通过、issue gofer-q0cj 评论写明提交区间与实测结论后关闭；计划状态改 COMPLETE 并写 ≤8 行完成总结。
- 剩余工作：安装 / 发版另行请求；gofer-ad2u（租约式预览）不受影响。

## 完成记录（COMPLETE，2026-12-09）

- 主旨：`--allow-detach` 让 job 起的进程活过 job 结束 / 超时 / 取消，默认仍受管控。
- 状态：COMPLETE；合并 ba9e141e，文档补记一提交；verify wf-2612090014-32abdb 四路通过。
- 自主决策：两轮评审各 7 / 5 条纠正全部采纳；T4 第 (4) 项结论限定为嵌套作业内。
- 提交：T1 3 个（sonnet）、T2 2 个（suga）、合并 1 个、文档 1 个。
- 耗时：首个实施提交至合并约 1 小时。
- 剩余：受管服务重启后脱离进程是否存活，待下次安装时观察；未安装、未推送。

