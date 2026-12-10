# 稳定性、发版与升级

gofer 现在处于 **1.0 之前**：核心的那条线（提交 job、远程执行、验收、日志与用量）已经稳定，用在你真正在意的工作上没问题；但外围功能还在长，**minor 版本也可能带不兼容变化**。这一页说明哪些可以放心依赖、哪些还在演进，以及怎么升级和退回。

判断依据始终是**代码与 [CHANGELOG](../../CHANGELOG.md)**——本页只是给一个当前的概览，有出入时以那两处为准。

## 可以放心依赖的部分

这些是主干，接口与行为变化会走 CHANGELOG 的「变更 / 移除」，并尽量保持兼容：

| 部分 | 说明 |
|---|---|
| job 生命周期 | 提交（CLI / HTTP / MCP / Web）、状态机、日志与事件、diff 与提交、用量与成本、取消 / 续跑 / 重跑 |
| project / agent / runner 三元组 | 项目准入（`allowed_agents` / `allowed_runners` / `allow_exec` / `allow_interactive`）、三种 agent 类型（cli / acp / exec）、本机与 worker runner |
| worker | 登记、连入、心跳与断线恢复（`recovering`）、POLICY 模式的项目下发与路径映射、`worker doctor` |
| 验收与质量关口 | `--verify`、`--review` + accept / reject、`--acceptance` / `--scope`、`--hold` 待批 |
| plan 与 todo | todo 链（`--after`）、按指派人自动派发、`plan run / pause / resume`、决策点问人（`plan ask` / `decisions` / `answer`） |
| 定时任务 | cron、一次性、webhook 触发、参数与立即运行；叠跑策略、次数上限、前置检查等进阶调度见下表 |
| 今天与待我决策 | 「今天」页把等你处理的事汇成一个队列：待你批准 / 待你回答 / 待你验收 / 待你收尾 / 等回复 / 计划卡住 / 你本人提交的任务失败 / 待指派的信；收件箱的归栏规则与卡片种类仍在下表 |
| 终端会话中继 | `init hooks`、`session relay`、`say` / `resume` / `nudge`、Web 工作台 |
| 仓库 tracker | `.gofer/tracker/*.jsonl`、`repo prime`、`issue` / `memory`、`issue brief` / `plan brief` |
| 权限与调用方 | 权限目录与每条路由所需的权限、`auth whoami` 显示权限来源（根管理员 / 配置 / 库）、配置文件里声明的调用方与 token；入库用户见下表 |
| 指标与统计 | `/metrics`、`/v1/stats`、控制台「统计」页 |
| Web 控制台与 HTTP `/v1` | 稳定的是这几页：今天、工作台、任务与验收台、会话、Issues 与记忆、运行节点、Agents、项目、设置；工作项、流程、信箱、收件箱、工作流等页见下表 |
| 运维 | 受管 server（Windows 登录任务 / Linux systemd）、`serve reload` 热重载、远程升级 worker、隧道、`tool cp` |

## 标为实验性 / 默认关闭的部分

用之前知道它在演进：接口可能变、默认值可能调、边界条件可能还有没覆盖到的角落。

| 部分 | 现状 | 提示 |
|---|---|---|
| **workflow 模板** | 步骤链、扇出 / 汇合、子工作流、多 agent 对比与 `join: pick`、内置步骤（含 `gofer/review-scope` / `gofer/review-check` 的区间评审）、`if: always`、失败重跑都已可用；模板库与 Web 模板向导较新 | 按 hunk 合并、`join: judge`（裁判择优）还没做；对比与区间评审建议先在小任务上跑通 |
| **leader 回合** | 按 plan opt-in（默认关），成员终态唤醒 leader 写评论 / 接着派活，有轮次上限，leader **不能** accept / reject；`leader.wake_on: exceptions` 时只在成员异常或计划末项时唤醒 | 只在信任的 agent 上开；人的评论里出现 `@agent` 会真的派 job |
| **信箱** | `session mail` 发信 / 读信 / 回信、Web `/mail`、投递器与保存期都已落地；地址支持 `session:` / `topic:` / `job:` / `path:` / `agent:` / `seat:` / `team:` | 送达依赖收件方的能力（hook 注入、ACP `job say`、终端送话），不是每条路径都即时；投不出去的信会进「待指派」 |
| **送达口径** | 任务结束通知、会话外发、seat 定时送话、团队路由、信箱、「等我」卡与定时投递的读取接口统一追加 `delivery_state`（`queued` / `sent` / `consumed` / `unknown` / `failed`），只有 `consumed` 显示「已送达对方」 | 有的通道拿不到对方开始处理的证据，只能停在 `sent` / `unknown`；各通道原有的状态字段不变，脚本照旧可用 |
| **决策 hook** | `server.decision_hooks` 的 D1（提交前 `job.submit` / 交付前 `job.deliver`）已落地，只能否决或收紧 | D2（ACP 交互自动应答）、D3（会话授权自动应答）未做；出错默认按“否决”处理，别指望它兜底 |
| **交付（`job deliver`）** | merge / push / PR 三种交付已可用 | `push` 是不可逆操作，配合 `--hold` 与人的授权；容器里建的 worktree 在主机上跑 git 会出问题 |
| **收集箱 / 管家** | 随手记与分派、显式创建的工作项、会话汇报进度、steward 都已落地；工作项不再按会话自动生成，旧自动项可 `work archive-auto` 归档 | steward 默认关闭（会消耗模型额度）；主动巡检默认只记录（`steward observations` 查看），`steward.act_proactively` 开启后才动手；整理器需要一台装了只读 CLI agent 的机器 |
| **工作项流程（stage）** | `feature`（design → review → plan → doing → verify → done）与 `small`（doing → verify → done）两条流程，门禁只看存储事实与 git；每轮向终端 / ACP 会话注入当前步，放权等级 `record` / `remind`，「等我」里的流程卡，Web `/flows` 列表与详情页 | 门禁口径与放权等级还在调；verify 步没配检查命令时等人确认，配了 `stage.verify_cmd` / `.gofer/stage.yaml` 就按流程开出时的提交计；`small` 可由 agent 自证完成 verify（`stage.small_self_verify` 缺省开），介意就关掉 |
| **常驻会话（seat）** | 给长期会话一个稳定身份（名字、用途、章程、当前绑定会话与历史），章程每次 SessionStart 注入，`seat open` 给出回到该会话的命令，Web 工作台有名册；`--hosted` 的持续会话不因空闲结束 | 名册、`seat schedule` 定时送话、名册里的流程步都还新；托管会话要协议 ≥ v32 的 worker；离开前记得 `job end`，长会话会一直占着执行目录 |
| **团队（team）** | 同一项目里一个 leader seat 加若干成员 seat，信件按确定性规则路由并逐条落账本（回环防护、幂等去重、ACP leader 取信时合并），每轮 `team eval` 记评估，`/team` 页看成员与时间线 | 还在演进：连续 3 轮缺评估、成员全离线、需要转发改送时都会出「等我」卡；它是协作层的补充，不替代计划与验收 |
| **收件箱 / 「等我」** | 按 `server.inbox` 规则把事分成「要处理 / 仅知会」两栏，已读 / 清理 / 恢复按调用方记录，卡片上的写动作带状态指纹、状态已变时拒绝执行并刷新 | 规则与卡片种类还在增补；今天页首屏那一列（要处理）是稳定的，收件箱的细分与规则不是 |
| **用户与配置入库** | 根管理员在 Web / CLI 新增用户、发 token、轮换、停用启用、改上限与配额，写入审计；`config_store` 标记让项目 / agent / runner 等条目存进数据库；`config migrate` / `config export` 与离线修复（`config store rebuild --offline`、`config doctor --offline`、`auth caller repair --offline`） | 入库用户、配置存储与迁移的输出还在调；会执行命令的字段（hooks、triggers、`verify`）只能改文件；动之前先备份配置与库 |
| **入站触发与外部线程** | `server.triggers` 按事件派受约束 job（HMAC + 时间窗、按 owner 当时权限准入、幂等去重、限流、审计），provider 支持 generic / github / 钉钉 / 飞书；配 `thread:` 后同一会话 / PR 的事件归到同一线程与工作项（合批、单在途、冷却与每日上限） | trigger 默认关闭、只有配置文件能写；外部线程的合批与放弃口径还在调，超限或连续失败会出「等我」卡 |
| **定时任务的进阶调度** | 叠跑策略、运行次数上限、连续失败自动暂停、前置检查（`precheck`）、跨轮上下文、巡检回执（`skip`）、把 seat 作为投递目标都已落地 | 字段随时可能加改；前置检查要 `schedule.precheck` 权限（默认只有根管理员），给远程 runner 的调度设不了；回执只认 `gofer_submit_result`，不从回复正文推断 |
| **job 诊断、按回合记录与进程管控** | `job diagnose` 一句话回答 job 为何结束（终止原因、续跑链与最早出错的 job、时间线），`job transcript` 按回合读长记录；job 起的进程默认随 job 结束，`--allow-detach` 可以放过 | 终止原因枚举与证据还在补；脱离的进程 gofer 不跟踪、不到期，残留与端口要自己停，且不能与 `--worktree` 组合 |
| **会话权限档位与目录锁** | 提交 ACP 会话时可选 `auto` / `ask` / `strict`（只比项目策略更严）；等你输入时默认释放工作目录锁、下一轮前重新获取（`--keep-dir-lock` 保持） | `ask` 需要支持的 agent 与协议 ≥ v31 的 worker；目录锁行为还在调，卡在锁上先看 `job show` 里的持锁 job |
| **调用方上限 `ceiling`** | 提交与路由判定已覆盖 | 已知未覆盖：聚合与计数（today / stats / digest）、`/v1/ws` 推送主题过滤、上限收紧后已打开的长连接 |
| **沙箱 / 多用户** | 没有 | 容器沙箱 runner（一次性容器、默认断网）与 agent 独立 OS 账号都还没做。现在执行隔离靠目录锁 + worktree + 容器 worker |

不确定某个功能算哪一档：看 `gofer <命令> -h`、CHANGELOG 里它第一次出现的条目，以及 [`docs/gofer-enhancements-roadmap.md`](../gofer-enhancements-roadmap.md) 的状态标记（✅ 已落地 · 🚧 部分 · ⏳ 待做 · ❄ 暂缓）。

## 版本与兼容策略

- 版本号遵循语义化版本。**1.0 之前 minor 版本也可能含不兼容变化**，每个版本的不兼容点写在 CHANGELOG 的「变更 / 移除」里；发版前值得扫一眼。
- 不积累永久兼容层：仍需保留的兼容分支会打 `// DEPRECATED(v<引入版本>): remove in v<+3>` 标记并在文档记一笔，几个版本后删除。老别名、预发布行为回退这类“没人用”的路径会被直接剔除。
- 数据库是 SQLite，schema 变更走增量迁移；升级不需要手工操作，**回退**时新版本写过的数据旧版本会忽略（新功能的数据会留在库里）。
- server 与 worker 之间有协议版本：worker 版本过旧时，server 会拒绝它不支持的请求（错误里写明协议门槛），升级 server 后记得把 worker 一起升级。

## 三种装法

| 方式 | 含 Web 控制台 | 适用 |
|---|---|---|
| Release 包（`eget install inhere/gofer`、GitHub Releases 归档） | **有**（内嵌） | 正常使用，推荐 |
| `go install github.com/inhere/gofer/cmd/gofer@latest` | **没有**（控制台只显示占位页） | 只要 CLI / API / MCP，或自己带前端 |
| 源码构建 `make web build` | 有 | 改 gofer 本身 |

三种方式装出来的二进制是同一个 CLI，区别只在有没有内嵌前端。

## 升级

**受管 server（推荐）**

- Web：设置 → 关于 → 检查更新 → 更新。server 先排空（在跑的 job 跑完；期间新提交的 job 停在 `paused_for_update`），再换二进制重启，失败自动回滚。
- CLI：`gofer serve upgrade --binary <新二进制>`（`--drain-timeout` 控制排空等待），结果看 `gofer serve upgrade status`。
- 只更新配置不换二进制：`gofer serve reload`（热重载；runner 实例、retention 启停这类需要重启的键会被提示）。

**worker**

- `gofer worker upgrade <worker-id>`：与 server 同 os / arch 时用 server 自己的二进制，其他平台由 server 从下载源（`server.update`）取该平台的发布包；也可以 `--file <路径>` 直接上传，`--source` / `--version` 指定来源与版本；排空、交接、失败回滚。`--force` 不等在跑的 job。

**自己起的进程**

停掉（`gofer serve stop` / Ctrl+C）、换二进制、重新启动；配置不用动。

## 回滚

- 留着上一版的二进制文件：受管 server 用 `gofer serve upgrade --binary <旧二进制>` 换回去；worker 用 `gofer worker upgrade <id> --file <旧二进制>`。
- 升级执行器本身有回滚：新二进制起不来或注册失败时会自动退回到旧二进制，并把结果持久化（`gofer serve upgrade status` 可查）。
- 配置是纯文本、升级不改它；改坏了直接改回，再 `gofer serve reload`。
- 关于发版与换二进制的完整步骤，见 [`docs/runbook/release-and-binary-swap.md`](../runbook/release-and-binary-swap.md)。
