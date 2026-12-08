<!-- template_id: design; template_version: 1.2.0 -->
# job 允许脱离管控运行（--allow-detach）设计

> 状态：Draft 0.1 / 待人工计划批准
> issue：gofer-q0cj（关联 gofer-jj6h：Windows 上 job 的进程管控收紧）
> 思考模式：RIGOROUS。核心目标：job 可显式声明「它起的进程可以在 job 结束后继续运行」，默认仍全部受管控。scope freeze：一个布尔开关贯通 CLI / HTTP / MCP / 存储 / worker 派发 / 显示 / 文档；不做进程跟踪、租约、到期清理（属 gofer-ad2u）。review budget：一轮合并轴评审，无 `CORE_BLOCKING` 即停。

## 修订记录

| 版本 | 日期 | 作者 | 摘要 |
|---|---|---|---|
| 0.1 | 2026-12-08 | Claude | 初稿 |

> 仅语义变化递增版本；纯 identity/provenance/元数据纠正沿用原版本，并在 Git/进度记录中留痕。

## 背景与目标

gofer-jj6h 之后，job 起的所有进程都随 job 超时 / 取消（Windows 上还包括正常结束时）被结束，残留的开发服务器不再占端口。但有正当需求：用 gofer job 起一个**要在 job 之后继续运行**的独立后台服务（本机预览服务、临时代理等）。用户 2026-12-08 定：加参数 `--allow-detach`，默认受管控，不设权限。

用户结果：`gofer job run --allow-detach -- bash -lc "nohup <服务> > svc.log 2>&1 &"` 之后 job 结束，服务继续运行；不带参数时行为与现在一致。

## 名词

- **进程管控（containment）**：local runner 把 job 命令放进的进程树容器（`internal/proctree`）：Windows 是作业对象（`KILL_ON_JOB_CLOSE`），unix 是进程组。超时 / 取消时整树结束；Windows 上关闭句柄时剩余成员也结束。
- **脱离（detach）**：本设计中指 job 不建进程管控，后代进程不随 job 结束。

## 范围与非目标

范围：
1. `JobRequest.AllowDetach`：CLI `gofer job run --allow-detach`、HTTP / MCP 字段 `allow_detach`、`-f` 任务文件同名字段。
2. 存储与读出：jobs 表增列（additive），`job show` 一行 `allow_detach: true`，HTTP 读接口带字段，web 任务详情概览显示。
3. 执行：local runner（server 本机）与 worker 上的 local runner 都生效；worker 派发帧带字段，协议版本门槛。
4. 续接（`job resume`）继承该值。
5. 文档：skill `references/job-advanced.md`、`docs/reference/http-api.md`、CHANGELOG、能力清单（发版时）。

非目标（deferred）：
- 跟踪脱离出去的进程、租约 / 到期结束、web 一键停止（gofer-ad2u）。
- 交互 pty job、ACP 持续会话（`--session`）、ACP 一次性 job：它们的进程由各自 runner 管理，本期**拒绝** `allow_detach`（400，说明只支持非交互执行），不改它们的管控。
- 权限：不新增（用户定；能提交 exec job 即能在主机执行任意命令，开关不扩大能力）。

## 已确认事实与规范

- local runner 的管控在 `internal/runner/local/runner.go`（`proctree.New` / `NewAllowBreakaway` + `Configure` / `Attach` / `Kill` / `Release`），`stdioWaitDelay = 2s` 限制等待继承了 stdout/stderr 管道的后代。
- 现有布尔 job 字段 `hosted` 的贯通路径可作参照：`internal/job/{model,submit,persistence,resume,forward}.go`、`internal/runner/runner.go`、`internal/runner/worker/runner.go`、`internal/wsproto/frames.go`（`HostedMinProtocolVersion` / `SupportsHosted`）、`internal/worker/dispatch.go`、`internal/job/hosted_worker.go`、`internal/mcpserver/server.go`、`internal/commands/job.go`。
- 受管 Windows server 运行在任务计划程序的作业对象里（`internal/serve/update_apply.go` 注释：该作业拒绝 breakaway）。不建自有管控时，脱离出去的进程仍属于该作业；server 进程退出（升级重启）时它们是否存活，**待实施时在主机实测**（见待确认）。
- 规范：G021–G024 分层、G032（worker 协议门槛只拒绝、不做降级兼容）、G045/G046 文档、G056（不新增路由，无需登记权限）、G057（增列要能升级旧库）、GR109、GR110。

## 总体方案

一个开关，在 local runner 一处生效：

```
gofer job run --allow-detach ─┐
POST /v1/jobs {allow_detach} ─┼─▶ JobRequest.AllowDetach ─▶ 校验（agent 非交互 / 非会话）─▶ 存库
MCP gofer_job_run            ─┘                                    │
                                     ┌─────────────── 派发 ─────────┴──────────┐
                                     ▼                                          ▼
                          server 本机 local runner                 worker（协议 ≥ N，否则拒绝）
                                     └──── runner.Request.AllowDetach ──────────┘
                                                      ▼
                          AllowDetach=false：现状（proctree 管控，超时/取消整树结束）
                          AllowDetach=true ：不建 proctree；超时/取消只结束直接子进程
```

## 架构

代码组织沿用现有分层（G021–G024），不新增包：

| 位置 | 改动 |
|---|---|
| `internal/job` | `JobRequest.AllowDetach`（json `allow_detach`）；`Validate` 拒绝交互 / 会话 / ACP；持久化、读出、resume 继承；派发到 worker 前查协议门槛（同 `hosted_worker.go`） |
| `internal/jobstore` | jobs 增列 `allow_detach INTEGER NOT NULL DEFAULT 0`（迁移；G057 升级用例） |
| `internal/runner` | `Request.AllowDetach`；`local` runner：为 true 时跳过 proctree（`Configure` / `Attach` / `Kill` / `Release` 全不调用） |
| `internal/wsproto` | Dispatch 帧 `allow_detach`；`AllowDetachMinProtocolVersion` = 当前版本 + 1，`CurrentProtocolVersion` 同步 +1 |
| `internal/worker` | 派发帧 → `runner.Request.AllowDetach` |
| `internal/commands` | `job run --allow-detach`；`job show` 显示行 |
| `internal/httpapi` / `internal/mcpserver` | 请求 / 响应字段透传（入口层只绑定，G021） |
| `web/src` | 任务详情概览显示「允许脱离」 |

## 关键流程

1. **提交**：带 `allow_detach=true` → 校验：agent 为交互 pty、`--session`、ACP 类 → 400 `allow_detach is only supported for non-interactive commands`；其余入库，记 job 事件 `job.submitted` 的详情带 `allow_detach`。
2. **派发到 worker**：worker 协议低于门槛 → 提交时拒绝（与 hosted 同一处、同一文案风格），不静默降级为受管控。
3. **执行**：local runner 见 `AllowDetach` → 不建管控。命令正常结束：后代继续运行。超时 / 取消：`exec.CommandContext` 只结束直接子进程，后代继续运行。继承了 job stdout/stderr 管道的后代：`WaitDelay` 2s 后管道关闭，之后它的输出写不进 job 日志（文档要求后台服务自行重定向输出）。
4. **显示**：`job show` 多一行 `allow_detach: true`；web 任务详情概览一项；`GET /v1/jobs/{id}` 带字段（false 时省略）。
5. **续接**：`job resume` 继承源 job 的值。

## 安全、数据、运维与回滚

- **安全边界**：不改变权限模型。能提交 exec job 的调用方本来就能在主机执行任意命令（包括 `schtasks` / `systemd-run` 等脱离方式），开关不扩大能力；默认值保持受管控。
- **运维风险**：脱离出去的进程 gofer 不再跟踪，残留与端口占用由使用者负责；靠 `job show` / web 的标记追溯来源。
- **server 重启**：脱离进程仍在 server 所在服务的进程容器里（Windows 任务计划程序作业、systemd cgroup）；服务停止时可能被一并结束——实测后写进文档。
- **数据**：一列 additive，默认 0；旧版本读新库忽略该列。
- **暴露度**：Full（gofer 有公开发布）；本候选不涉及 Secret、出机器动作或权限变化。
- **回滚**：revert 即恢复；已入库的 `allow_detach` 列被旧代码忽略。

## 决策

- D1 参数名 `--allow-detach` / `allow_detach`；不设权限（用户 2026-12-08）。
- D2 脱离 = 不建进程管控（而非「只放行请求 breakaway 的子进程」）：`cmd /c start`、`nohup … &` 等写法都要能留下来，语义在 Windows / unix 一致。
- D3 只支持非交互执行；pty / 会话 / ACP 拒绝，不静默忽略。
- D4 worker 协议门槛只拒绝不降级（G032）。

## 待确认事项

- Q1（实施时实测，不阻塞设计）：受管 Windows server 升级重启后，脱离进程是否存活；结论写进 skill 文档。

## 结论与人工计划 Gate

本设计确立 `--allow-detach` 的语义与改动面，不授权实施。经一轮评审、用户批准后写实施计划（预计：runner / job 校验与 worker 协议由 sonnet，CLI / HTTP / MCP 透传、web、文档由 suga），计划批准后实施。
