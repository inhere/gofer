<!-- template_id: plan; template_version: 1.3.1 -->
# job 允许脱离管控运行（--allow-detach）实施计划

> 状态：Draft 0.1 / 待人工计划批准
> issue：gofer-q0cj；设计：[2026-12-08-job-allow-detach-design.md](../design/2026-12-08-job-allow-detach-design.md)（0.2，已批准）
> 思考模式：RIGOROUS。核心目标：按设计 0.2 交付 `allow_detach`。scope freeze：设计 0.2 的范围与非目标，不扩展到进程跟踪 / 租约（gofer-ad2u）。review budget：一轮合并轴评审，无 `CORE_BLOCKING` 即停。

## 修订记录

| 版本 | 日期 | 作者 | 摘要 |
|---|---|---|---|
| 0.1 | 2026-12-08 | Claude | 初稿 |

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

- 文件: `internal/job/{model.go,submit.go,persistence.go,resume.go,hosted_worker.go 或同目录新文件}`；`internal/runner/runner.go`；`internal/runner/local/runner.go`；`internal/runner/worker/runner.go`；`internal/runner/peerhttp/runner.go`；`internal/wsproto/frames.go` 与钉住版本 33 的 6 个测试（credential / file_xfer / messenger / policy / session / skills）；`internal/worker/dispatch.go`；`internal/commands/job.go`（`--allow-detach` 选项与 `job show` 行）；`internal/mcpserver/server.go`（工具参数）；对应 `_test.go`。
- 动作:
  1. `JobRequest.AllowDetach bool` — `json:"allow_detach,omitempty" yaml:"allow_detach,omitempty"`；`JobResult.AllowDetach bool`（`json:"allow_detach,omitempty"`），`fromRecord` 与内存结果从请求读回。
  2. `Submit` 中与 hosted / session 同段：`AllowDetach && (Interactive || Session || Worktree)` → `ErrInvalidRequest`，文案 `allow_detach is only supported for non-interactive commands without --session or --worktree`；本机（`!remote`）且解析出的 agent 为 ACP 类 → 同一错误族，文案 `allow_detach is not supported for ACP agents`。
  3. `runner.Request.AllowDetach`；local runner：Windows 上 `AllowDetach` 时不建 proctree；unix 上照常 `Configure` / `Attach`，`ctx.Err()!=nil` 时不 `tree.Kill()`。用一个小函数 `containment(req) (tree *proctree.Tree, kill bool)` 收口，不在多处分支。`ErrWaitDelay` 提示行在 `AllowDetach` 时改为说明「后台进程仍持有 job 的输出管道，请把它的输出重定向到文件」。
  4. wsproto：Dispatch 帧加 `allow_detach`；`AllowDetachMinProtocolVersion = 34`、`SupportsAllowDetach`；`CurrentProtocolVersion = 34`，6 个钉版本测试改为 34 并改说明。
  5. 提交时提前拒绝（同 `hosted_worker.go` 的检查处）+ `internal/runner/worker/runner.go` 的 `lacks` 加 `allow_detach`、组帧带字段；`internal/worker/dispatch.go` 重建 `JobRequest` 带字段。
  6. peerhttp `Forward` 重建请求带 `AllowDetach`。
  7. resume 继承源 job 的 `AllowDetach`。
  8. CLI：`job run --allow-detach`（Execution 分类，帮助说明「job 起的进程在 job 结束 / 超时 / 取消后继续运行；后台服务须自行重定向输出」）；`job show` 在 true 时输出 `allow_detach: true`。MCP `gofer_job_run` 加同名布尔参数。
- 验证: 在 worktree 根运行 `go build ./cmd/... ./internal/...`；`GOOS=windows go vet ./internal/runner/... ./internal/job/... ./internal/worker/...`；focused：`go test ./internal/runner/local/ -run AllowDetach`、`go test ./internal/job/ -run AllowDetach`、`go test ./internal/runner/worker/ -run AllowDetach`、`go test ./internal/wsproto/`、`go test ./internal/commands/ -run 'JobRun.*AllowDetach|JobShow'`。新增用例至少：(a) unix：`AllowDetach` 时取消后孙进程仍存活（复用 `spawn-child` + `waitChildPID`，结束时由测试按 pid 清理），不带时被结束（已有用例）；(b) Windows 版同 (a)（`_windows_test.go`）；(c) Submit 拒绝 interactive / session / worktree / 本机 ACP；(d) 旧协议 worker 被拒（提交时与派发时各一）；(e) `request_json` 往返后 `JobResult.AllowDetach` 为 true；(f) CLI 经 `app.Run` 分发（GR110）提交带 `--allow-detach` 的请求体含字段；(g) resume 继承。
- 完成标准: 上述命令全部通过；`git diff --stat` 无无关文件、无注释删除；未改 jobstore schema、未新增路由或权限。
- 依赖: 无。
- 推荐执行者: sonnet 子 agent（进程管控与协议门槛属核心）。

### T2 显示与文档

- 文件: `web/src/api/types.ts`（job 类型加 `allow_detach?: boolean`）；`web/src/views/JobDetail.vue`（概览徽标，参照 `hosted-badge`）；`web/src/i18n/pages/*.ts`（中英成对）；对应 web 测试；`skills/gofer-usage/references/job-advanced.md`（替换 jj6h 时加的「超时 / 取消会结束 job 起的全部进程」段，补 `--allow-detach` 用法、输出重定向硬性要求、适用范围、与 `--worktree` 不可组合、重启边界占位待 T4 填）；`docs/reference/http-api.md`（`allow_detach` 请求 / 响应字段、400 文案）；`CHANGELOG.md`「[未发布] / 新增」一条。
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
- 动作: 用合并后构建的 `gofer.exe`，在主机以临时配置起一个测试 server（临时端口、临时数据目录，前台进程，不动生产服务）：(1) 提交 `--allow-detach` 的 `bash -lc "nohup python -m http.server <port> > svc.log 2>&1 < /dev/null &"`，job 结束后端口仍在监听；(2) 不带参数同样提交，job 结束后端口不在；(3) 带参数且 `--timeout 10` 让 job 超时，服务仍在；(4) 停掉测试 server，看 (1)(3) 的服务是否仍在；全部完成后按 PID 结束测试进程。受管 Windows server（任务计划程序作业）下的重启行为：只读核查生产 server 进程是否在作业对象里（`IsProcessInJob`），并在文档中按结论写明边界，不重启生产服务。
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
| local runner 不结束后代；unix 保留进程组（D2） | T1-3 | T1 (a)(b)、T3 反向验证、T4 (1)–(3) |
| 拒绝 pty / 会话 / worktree / ACP（D3、D6） | T1-2 | T1 (c) |
| worker 协议门槛提前 + 兜底（D4） | T1-4、T1-5 | T1 (d) |
| peer 转发 | T1-6 | T1 build + 字段往返（在 T1 测试里覆盖 Forward 重建） |
| resume 继承 | T1-7 | T1 (g) |
| 显示（job show / web） | T1-8、T2 | T1 (f)、T2 web 测试 |
| 输出重定向硬性要求、重启边界（Q1） | T1-3、T2、T4 | T4 结论回填文档 |

## 完成 Gate 与剩余工作

- 完成 Gate：T1–T4 完成标准满足、verify 通过、issue gofer-q0cj 评论写明提交区间与实测结论后关闭；计划状态改 COMPLETE 并写 ≤8 行完成总结。
- 剩余工作：安装 / 发版另行请求；gofer-ad2u（租约式预览）不受影响。
