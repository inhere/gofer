<!-- template_id: design; template_version: 1.2.0 -->
# 配置入库与最小配置文件设计

> 状态：Draft 0.11 / 待确认项已定（2026-11-29）。P1 按 0.10 批准并已实施、发版（用户 2026-11-03：“配置接受 0.10，先做 P1”）；用户 2026-11-29 定：P2/P3 先收掉 0.10 未复核的审核问题再写实施计划。0.11 吸收第 9 轮（0.10 复核 + 对照现有代码）意见，只做一轮小复核即可写计划；计划另需批准。
> issue：gofer-nhh7（P1，已关）；P2/P3 为 gofer-jdbo

## 修订记录

| 版本 | 日期 | 作者 | 摘要 |
|---|---|---|---|
| 0.1 | 2026-11-03 | Claude（gofer 监督会话） | 初稿 |
| 0.2 | 2026-11-03 | Claude（gofer 监督会话） | 按用户决定：`event_hooks`、`decision_hooks`、`triggers` 入库并有 web 入口，专用高危权限与审计；env、proxy_url 入库打码；手动迁移 |
| 0.3 | 2026-11-03 | Claude（gofer 监督会话） | 按第一轮审核修订（8 阻塞、17 重要）：根只由文件判定；用户物化进配置快照；按条目来源写入；校验拆两段；坏条目进安全模式；迁移放 server；存 YAML；独立审计表；扩大高危字段范围；新用户须明确上限 |
| 0.4 | 2026-11-03 | Claude（gofer 监督会话） | 按第二轮审核修订（3 阻塞、9 重要）：文件模式与存储模式；坏条目改为拒绝启动加离线修复；存储标记带 id；需重启字段单独暂存；写入事务；停用用户语义 |
| 0.5 | 2026-11-03 | Claude（gofer 监督会话） | 按 0.4 改动项复核修订（4 阻塞、4 纠正）：未绑定标记解决新装建库；升级预检用只读开库；写入先写齐临时文件再 rename；停用在准入公共点判断；离线修复去掉 `entry disable`、补用户修复；P1 见到标记拒绝启动 |
| 0.6 | 2026-11-03 | Claude（gofer 监督会话） | 按确认轮修订（2 阻塞、5 纠正）：去掉未绑定状态，由 `init` 建库；判空不改用用户数；明确最严上限，补 `auth caller enable`；取到槽位后重判停用；更正崩溃窗口的说法 |
| 0.7 | 2026-11-03 | Claude（gofer 监督会话） | 按确认轮修订（1 阻塞、2 纠正）：重建空库用专门的离线命令，不复用 `init --force`；`init` 建库列为例外并要求 server 未运行；停用重判落在目录锁之后 |
| 0.8 | 2026-11-03 | Claude（gofer 监督会话） | 按确认轮修订（1 阻塞、2 纠正）：`init server` 以目标库为准判断，不靠 pid 文件；例外范围限定为用户和配置的写入；停用拒绝不进重试 |
| 0.9 | 2026-11-03 | Claude（gofer 监督会话） | 按确认轮修订（1 阻塞）：`init server` 遇到已绑定且有数据的库时拒绝，不写文件 |
| 0.10 | 2026-11-03 | Claude（gofer 监督会话） | 未复核修订，关闭第 8 轮阻塞项：现有文件带标记时 `init` 一律拒绝；目标库按现有文件解析；探测失败拒绝且不写文件；空库无 id 按库不存在处理 |
| 0.11 | 2026-11-29 | Claude（gofer 监督会话） | 含第 10 轮小复核修正（加载顺序按现有代码重写并拆出 `ApplyDefaults`/`validate`、字段例外分两类与合并语义、守护测试改表驱动、库锁与受管升级 / Probe / daemon 的关系、符号链接与 adopt-store 细节）。按第 9 轮（0.10 复核 + 对照 11-29 代码，2 阻塞、12 重要）修订：`init` 的目标库按将写出的文件解析并与现有文件比对，标记检测含 include 且读不了即拒绝；`config_store_id` 存单行表，「有数据」按表清单判定；只读探测函数；库锁替代 pid 文件判断 server 是否运行；丢文件的接回路径；init 原子写；高危字段按字段逐项归类并补漏；条目内字段级例外写成规则；补 `server.health`、`server.audit_retention_days`，`tools` 留文件；注入的 `default` 项目与加载顺序；事实与表结构按 P1 后的代码刷新；状态收口 |

> 仅语义变化递增版本；纯 identity/provenance/元数据纠正沿用原版本，并在 Git/进度记录中留痕。

思考模式：RIGOROUS。核心目标：配置文件只留启动必需项，其余在 web / CLI 改、不用碰文件。Scope freeze：只做下文“范围”所列。Review budget：两轮独立审核已完成并吸收；0.4 只复核改动项。停止条件：待确认项由用户定下、审核无阻塞项。

## 背景与目标

用户要求（2026-11-03）：“扫一遍配置，把可以提的都往 db 里提，配置文件只留核心必要的配置，减少上手难度。”用户身份暂定继续用 token。

现在的问题：
- 新增用户要改 `server.callers` 并重启。
- 新手面对的是一份 941 行说明的配置参考。
- 有些设置 API 能写，web 上却没入口（`agents.*.can_submit`、`roles`），只能改文件。

用户可见结果：
- 新装只需写地址和 token 就能启动，其余在 web 上配。
- 新增用户、发 token、改权限和上限，都不用改文件，不用重启。
- 已有部署的文件继续有效，想迁时执行一条命令。

## 名词

- caller（用户）：一个 token 对应的身份。
- 根管理员：配置文件里的身份，权限最高，不依赖 DB。
- 核心配置：DB 打开之前就要用到的，或用来兜底恢复的配置。
- 条目：配置的归属单位。map 类按键算（`agents.<key>`、`projects.<key>`），其余按字段路径算（`server.retry`）。
- 文件优先：同一条目两边都有时，用文件的值。

## 范围与非目标

范围：
1. 用户入库：web / CLI 新增、发 token、轮换、停用、改上限。
2. 配置入库：通用存储，复用现有写入事务和字段策略表。
3. 迁移与备份：`config migrate`、`config export`。
4. 最小配置：`gofer init` 只生成核心配置。
5. 补 web 入口：`can_submit` / `submit_agents`、roles，以及迁移后没有入口的字段。

非目标：
- 密码登录、多人账号（用户已定：暂用 token）。
- worker 自身的 `worker.yaml`：它是 worker 连上 server 之前就要用的。
- 改变权限模型（`auth_grants` 不动）。
- 配置的多版本回滚 UI（本次只记审计，能导出）。

## 已确认事实与规范

| 事实 | 证据 |
|---|---|
| 授权已入库，web 可管、即时生效 | `auth_grants`；`/v1/auth/grants` |
| （P1 后）用户可入库：`auth_callers` 存 sha256 与 `token_hint`，另有 `expires_at`、`last_used_at`、`superseded_at` 等列；`server.callers` 已标热载；文件用户仍明文比对 | `jobstore/callers.go`；`editable.go` `server.callers`；`httpapi/auth.go` |
| （P1 后）`config_audit` 已建好（90 天保留），P2 直接复用；另有 `admin_audit` 记写路由审计。分工：配置条目的前后值进 `config_audit`，路由调用进 `admin_audit`，同一次写两边各记一行、互不替代 | `jobstore/callers.go`、`jobstore/admin_audit.go` |
| 被注入的 `default` 项目（`injectedProjects`）被编辑后转为声明项目；`gofer init` 的 `applyDefaultWorkspace` 现在把 `default` 写进文件 | `config/default_project.go`、`commands/config.go` |
| `agents.*.can_submit`、`submit_agents` 写接口已有（`Editable`），web 仍无字段；`agents.*.env` 仍不可写 | `editable.go` |
| 字段策略表的 `RestartRequired` 现在的含义是「控制台不可写」，不是「重启后生效」 | `editable.go` 文件头注释 |
| job token 已按 sha256 哈希存储，有先例 | `jobstore` `job_tokens.token_hash` |
| ceiling 按当时决定只写文件 | `editable.go` 注释 |
| 所有配置写入走同一事务 `Core.Update → saveConfig → reloadLocked`，已有串行锁、失败不生效、向 worker 广播 | `core/core.go` |
| 字段策略表已区分可写、需重启、可热载，且被写接口和 `GET /v1/config` 共用 | `config/editable.go` |
| roles 只有读取视图，没有写接口 | `httpapi/config_handler.go`、`config_write_handler.go`、`web/src` |
| 已有 DB 设置表，但只放措辞、阈值、列表 | `internal/settings` |
| 根管理员判定依赖 `len(Callers)==0`，用户集合一变就可能翻转 | `config/model.go` `HasRootAdmin` |
| ceiling、配额、trigger 所有者都只读 `cfg.Server.Callers`；查不到 ceiling 等于无上限 | `config/ceiling.go`、`httpapi/authz_ceiling.go`、`job/ceiling.go` |
| 用户集合缩小时授权被标孤儿，id 回来也不恢复 | `httpapi/authz_resolve.go` |
| `require_admin_capability` 未开时，`config.write` 默认发给所有用户 | `authz/derive.go` |
| 校验在 `loadFile` 内、开 DB 之前；`core.Build` 在开 DB 前就用了 agents、projects、runners | `config/loader.go`、`core/core.go` |
| 开库失败进程退出；库文件缺失时静默建空库 | `core/core.go`、`jobstore/store.go` |
| `token_env` 的值只在 server 进程环境里 | `httpapi/server.go`、`serve/serve.go` |
| 多数配置结构只有 yaml tag，`ArgList`、`extends` 依赖 YAML 语义 | `config/model.go`、`config/extends.go` |
| `Clone` 共享 `Roles`、`Runners`、`Leader`、`Schedule` | `config/model.go` |
| 非测试代码约 48 处直接 `config.Load`（约 28 个文件，含 `servicemgr` 受管升级预检、`configlint`、`serve_token`），迁移后多数会静默答错（如 cwd 匹配不到项目，job 落到 `default`） | 清单在计划 T1 用 grep 重新列，不写行号 |

**与既有决定的冲突（SR1413）：**
- 2026-10-20 设计划的界是“影响启动、安全边界、连通性、权限的留文件”，非目标里写了不把 config.yaml 的项搬进数据库。本设计经用户要求改变这条界：只有“启动、兜底、密钥来源”留文件。批准后要在那份设计里加指向本稿的说明。
- 2026-10-14 权限设计把“web 新建调用方”列为暂不做；`server.callers.*.ceiling` 定为只写文件。本设计取代这两条，用户已同意 ceiling 入库。

规范：G021–G024 分层；G056 路由登记；SR1301 安全；SR1402.1 真实验证；GR107–GR110。

## 总体方案

配置 = 文件 + DB 叠加。文件只负责启动和兜底，日常设置在 DB。

**字段归属（全量）：**

| 去向 | 字段 |
|---|---|
| 留文件：启动必需 | `server.addr`、`server.tls`、`server.token` / `token_env`、`server.allow_empty_token`、`server.web_enabled`、`server.web_dir`、`server.path_view`、`storage`、`log`、`include` |
| 留文件：密钥来源 | `secrets`（只存“去哪读”，且由执行机解析）、`server.metrics.token`、`projects.*.secrets`（按字段例外，见下） |
| 留文件：描述本机 | `tools`（描述 server 本机装了什么，字段表注明控制台不写；0.10 误列入 DB） |
| 留文件：根管理员 | `server.callers` 中 `can_admin` 的项，以及 `server.token` |
| 进用户表 | `server.callers`（根管理员除外）及其 ceiling、限流、并发 |
| 进 DB：可热载 | `agents`、`roles`、`projects`、`runners`（`worker` 类型）、`leader`、`wakeup`、`session`、`work`、`steward`、`memory`、`mail`、`pricing`、`server.notification`、`server.audit_retention_days`、`inbox`、`retry`、`skills`、`mcp`、`skill_limits`、`rules`、`rules_max_bytes`、`runner_probe`（`interval_seconds` 除外，探测周期启动时固定，单列为需重启）、`comment_trigger`、`dir_lock*`、`agent_health`、`job_env_denylist`、`tunnel`、`language`、`read_dir_allow`、`max_job_timeout_sec`、`auto_resume_max`、`stall_timeout_sec`、`worker_enrollment`（除 `trusted_proxies`）、`hold`、`attachments`、`workers`（token 改存哈希，P3） |
| 进 DB：高危，专用权限 `config.exec.write` | `server.event_hooks`、`server.decision_hooks`、`server.triggers`、`server.update`、`mcp_servers`、`http_proxy`、`server.worker_enrollment.trusted_proxies`、`server.session_messaging.messenger_command`（在 server 上起进程）、`session.inject_commands`、`projects.*.verify` 及其他会在 server / worker 上执行命令的 project 字段（计划 T1 按字段列全）、`runners` 的 `peer-http` 条目（带 URL 与 token） |
| 进 DB：改了要重启 | `schedule`、`pty`、`runners`（`peer-http`）、`server.session_messaging`、`governance`、`metrics`、`web_base_url`、`job_recover_window_sec`、`policy_repush`、`agent_fallback`、`push`、`xfer`、`preview`、`delivery_check`、`background_agents`、`worker_queue_max_wait_sec`、`server.health`。入库不要求热载：启动时读 DB，界面标“需重启”。`session_messaging.messenger_command` 虽在本节，权限按高危 |

判断依据：DB 打开前要用的不能进；坏了要靠它恢复的不进；其余都进。**归类按字段逐项判，不按整节**：一节里只要有会在 server / worker 上执行命令、授予能力或带凭据的字段，该字段单独归高危（或留文件）。守护测试两条：反射遍历 `Config`、`ServerConfig` 及各节结构的 yaml 键，每个键都必须在归属表里出现；键名匹配 `command|exec|secret|token|url|hook|env|verify` 的字段必须在一张显式评估表里有一行（高危 / 留文件 / 「普通，已评估」三选一并写一句理由，例如 `agents.*.command` 为「普通，已评估：现在就能经 API 写，进 DB 不扩大暴露面」），没有就失败。分类由表驱动，正则只用来逼出评估。

**条目内的字段级例外**（0.10 的「整条目归属」与表里几处拆分矛盾，0.11 定为规则）：条目仍按整条归属，字段策略表新增「字段例外」一列，取值两类：
  - **只从文件读**：`server.metrics.token`、`runner_probe.interval_seconds`、`server.worker_enrollment.trusted_proxies`、`projects.*.secrets`。条目在 DB 时，`ApplyEntries` 先取 DB 值，再用文件里同名条目的这些字段覆盖（文件里没有该条目就为空）；`SplitForStore` 回写 DB 时剔除这些字段；普通写入带它们时拒绝。
  - **条目内高危**：`session.inject_commands`、`server.session_messaging.messenger_command`、`projects.*.verify` 及计划 T1 列出的其他执行类 project 字段。值随条目存 DB，但只有 `/v1/config/exec/*`（`config.exec.write`）能改；普通 `config.write` 的写入里这些字段与现值不同则整次拒绝，读视图照常显示（secret 类打码）。
  - 守护测试：两类共用这一列。`agents.*.command` 这类已经能经 API 写，进 DB 不扩大暴露面；原本只写文件的项按高危处理，因为入库后普通 `config.write` 不该能碰。

hooks 和 triggers 原定只写文件，用户决定入库，理由是：有权限的人改文件也一样能配，走 API 还多一条审计记录。

**两种模式，由标记决定：**

| | 文件模式（无标记） | 存储模式（有标记） |
|---|---|---|
| 谁在用 | 已有部署升级后，未执行迁移 | 新装（`gofer init`）、已执行 `config migrate` |
| 配置读写 | 和今天完全一样，新条目也写文件 | 文件里没有的条目读写 DB |
| 用户 | 文件用户 + DB 用户（用户表两种模式都可用，这是 P1 的价值） | 同左 |
| 高危字段 | web 只读（今天就是只写文件） | 经 `config.exec.write` 写 DB |

**优先级：文件优先。** 存储模式下，条目文件里有就用文件的值，写入也写文件，界面标“来自文件”。文件和 DB 都有时，界面标“被文件遮蔽”，并提供清理 DB 值的入口，否则从文件删掉后旧值会复活。

文件来源的用户：`rotate`、`disable` 拒绝并提示迁移（轮换会把明文写进文件，`token_env` 也轮换不了）；`set-ceiling` 写文件。

**新旧部署：**
- 新装：`gofer init server` 建库并写入 `config_store_id`，再原子写核心配置和标记 `config_store: {id: <uuid>}`，其余默认值 + DB。这样没有“未绑定”状态，serve 也不用回写文件（文件和 DB 无法同时提交，回写会出现崩溃后永久起不来）。崩溃在两步之间时，重跑 init 复用库里已有的 id；库里已有其他数据时的处理见“代码组织”。
- 已有部署：不自动迁移，升级后一切照旧；想迁就执行 `gofer config migrate`。

## 架构

代码组织：
- `internal/jobstore`：P2 新增 `config_entries(path PK, value_yaml, generation, updated_by, updated_at)` 与单行表 `config_store_meta(id TEXT NOT NULL, created_at)`（`config_store_id` 只存这里，一库至多一行，写入用 `INSERT … WHERE NOT EXISTS`）；`auth_callers`、`config_audit` 是 P1 已有的表，按现有列使用（不再按 0.10 的列清单）。增量加表（G057），发版后补 `schema-v*.sql`。
- **「库里有数据」的判据**：`jobstore` 维护一份表分类清单——用户数据表（jobs、auth_callers、auth_grants、config_entries、schedules、plans、work_items、mail、sessions、issues 等）与簿记表（迁移版本、`config_store_meta`、建库时写入的种子行所在表）。有任一用户数据表非空即「有数据」。守护测试：`sqlite_master` 里每张表都必须在两类之一，新增表不归类就失败。
- **只读探测** `jobstore.Probe(path)`：`mode=ro` 打开、不跑迁移；缺表按「无 id、无数据」处理（升级前的旧库没有 P1 的表）；返回 `{exists, store_id, has_data}`。WAL 模式下只读打开也可能生成 `-shm`，这个副作用接受。P1 的 `OpenExistingForRepair` 是读写打开且缺 `auth_callers` 即报错，不能用来探测。
- **库锁**：server 启动时对 `<db_path>.lock` 取独占锁（Unix `flock`，Windows `LockFileEx`），持有到退出；锁在开库与合并之前取，daemon 模式在被 re-exec 的子进程里取。`init server`、所有 `--offline` 命令在整个探测→建库→写文件期间也取这把锁，取不到即报「server 正在使用这个库」并退出。这替代 0.10 里靠 pid 文件判断 server 是否运行（pid 路径跟 `-c`，库路径不跟），也消除了 init 探测后、建库前 server 启动的竞态。
  - **不取锁的**：`jobstore.Probe`、受管升级预检、`config validate` 的只读合并校验。它们只读、不迁移，与运行中的 server 并存。
  - **受管升级**：旧进程退出与新进程启动之间有窗口，serve 取锁带有界重试（30 秒）；超时报「库被占用」并按现有回滚路径处理（视为可恢复，不覆盖旧二进制）。
  - **文件系统**：取锁本身出错（网络盘、部分 WSL 挂载上 flock 不可用）时拒绝启动，提示把库放到本地盘，不静默降级为无锁。
  - **现有直接开库的 CLI**：`agent skill`、`agent rule` 等命令今天直接 `jobstore.Open`（读写 + 迁移），server 运行时也能执行。计划 T1 逐个定：改走 server API，或改只读。
- 值存 YAML 文本，走现有解码、严格校验和已移除键检查。`encoding/json` 会改键名、丢 `ArgList` 的 `[]` 语义和 `extends` 差异。
- `internal/config`：`validate` 加 `refs` 开关，只跳过跨条目引用类检查（fallback、leader、memory、mcp、triggers、能力位），CLI 路径关闭，合并后打开；`extends` 引用缺失推迟到合并后判断；能调 `agent.ValidateConfig` 的完整校验放编排层。`config validate` 优先调 server，server 不在时只读开库合并校验。加载顺序（第 9 轮复核纠正 0.11 初稿）：
  - 现状：`config.Load` 内部 `decodeConfig` → `applyConfigExtends` → `ApplyDefaults`（首次调用时把 `authored` 取成快照，之后不再刷新）→ `validate`；之后 `ApplyProjectOverlays`（启动在 `serve.go`、reload 在 `core.go`，两处）→ `ApplyStoredCallers` → `agent.Resolve` → `InjectDefaultProject`（必须在 `Resolve` 之后，`allowed_agents` 跟着检测到的 agent）。
  - 目标：`decodeConfig` → `applyConfigExtends` → **`ApplyEntries`** → `ApplyDefaults`（取 `authored`）→ 跨条目 `validate`（`refs` 打开）→ `ApplyProjectOverlays` → `ApplyStoredCallers` → `agent.Resolve` → `InjectDefaultProject`。即把 `ApplyDefaults` 与 `validate` 从 `loadFile` 拆出，由一个新的 `config.LoadMerged(path, entries)` 串起来；纯文件模式与 CLI 走同一函数、`entries` 为空。DB 条目因此进 `authored`（它们是作者写的），默认值、overlay、注入项仍不进。启动与 reload 两条路径同步改为调用它。计划 T1 先用测试钉住现有顺序与 `authored` 内容，再改。存储模式下被注入的 `default` 项目一经编辑即成为 DB 条目，不写回文件；文件模式下照旧写文件。来源标记用未导出字段加访问器（与 `injectedAgents` 同款），条目来源 map 放 `Config` 并在 `Clone` 复制。新增 `ApplyEntries`（叠加，记录来源）和 `SplitForStore`（走 `authored` 投影，默认值、overlay、未编辑的注入项不入库）。字段策略表拆成三列：「归属」（文件 / DB / DB 高危）、「是否可写」、「生效时机」（即时 / 重启后），外加 secret 标记与字段级例外标记；现在的 `RestartRequired`（意思是不可写）按新列逐项改写，覆盖全部顶层节，用反射测试守护。`Clone` 先对所有入库字段做深拷贝，加 race 测试。config 不依赖 jobstore（G021–G024）。
- `internal/serve`、`internal/core`：`serve.Start` 开头先开库、合并，再 `core.WithStore` 注入；叠加是显式选项，worker 不启用，standalone mcp 走合并。`saveConfig` 只写本次 diff 出的条目，并按来源分流：开 DB 事务写入和审计，文件先写齐所有临时文件（复制原权限，符号链接写到其目标），保留旧字节，全部 rename 后才提交事务；任一步失败，已 rename 的用旧字节恢复，事务回滚。include 拆分时 `saveSplit` 同样整批处理。进程在 rename 和提交之间崩溃的窗口不覆盖：新文件和旧 DB 各自合法时不会被发现，也没有审计行。这个窗口接受，不加写入意图记录。`reloadFromPathLocked` 也走同样的合并。写文件用新的 `fileProjection()`（按来源过滤），`CanonicalConfig` 保留全部；有 DB 用户时 Save 不改变文件字节。`server.callers` 改标热载。
- 需重启的字段：不走 `Core.Update`（它存和发布的是同一个对象，保留旧值会让下一次写入改回去）。新增 `StagePending`：持 `updateMu` 只写 DB、不发布；reload 合并时这批路径用进程启动时的值；界面对比 DB 值和启动值，显示“重启后生效”。来源是文件的继续拒绝 web 写入。`server.governance` 现在实际写入即生效，归入这一类后要一并修正。
- `internal/httpapi`：
  - 用户物化进 `cfg.Server.Callers`（带来源标记），ceiling、限流、授权声明不用改。要改的读取方：`TokenSet` 增加哈希判断；`callerCeilingWarnings` 改在合并后生成，`caller add` 也返回；并发上限信号量按 callerID 缓存、容量固定，取用时比较容量，否则改上限要重启。
  - `callerEntry` 增加哈希字段，比较保持恒定时间。长连接指纹改由哈希推出（等于 `token_hash[:16]`），否则 DB 用户会在巡检时被断开。所有 DB 用户都停用后也不能算“没有用户”，否则 `allow_empty_token` 部署会回到匿名。判空改为“`callerEntries` 为空且停用用户数为 0”，不能换成用户数：今天 `callerEntries` 还含 worker 条目和旧版 `server.token`，只数用户会放开匿名。`authMiddleware`、`tunnelAuth`、`liveCallerIdentity`、`UserCallerIDs`（回落到 `default` 的分支）四处共用这个判断。`UserCallerIDs` 和 `sessionCallerKnown` 不含停用用户（不能把新东西归给它）。
  - 根判定只看文件：`HasRootAdmin` 只数文件来源的用户。
  - 读 `auth_callers` 失败时整次 reload 失败、保留旧快照，绝不当作空集；孤儿扫描只在拿到完整用户集时运行。
  - 新路由登记 `routeDecls`（G056）：`/v1/callers*`（根）、roles、`/v1/config/exec/*`（`config.exec.write`）。高危字段不进通用 `PUT /v1/config/server` 词表，预览和校验接口也不接收。
- `internal/commands`：`gofer auth caller …` 已在 P1 交付；`config migrate`、`config export` 都是瘦客户端，经 server 执行。用户和配置的写入，“CLI 不直接写库”只有两个例外。`init server` 建库（全程持库锁，见上）：
  1. **先定目标库**：把「将要写出的文件内容」用 init 进程当前的环境（`GOFER_CONFIG_DIR`、HOME、`-c`）走与 serve 相同的 `ResolveDBPathChecked` 解析出库路径 B。目标文件已存在时，再按现有文件（含 include）解析出库路径 A；A ≠ B 时拒绝，提示两边的路径。现有文件写了自定义 `storage` 节时 `--force` 拒绝（模板会丢掉它），提示手改或先 export。
  2. **标记检测**：解析现有文件及其全部 include 片段；任一处读不了、权限不足、YAML 解析失败，或任一处出现 `config_store` 键（含空值），一律拒绝，`--force` 也一样，指向 `config store rebuild --offline`。只 `os.Stat` 不算检测。
  3. **探测目标库 B**（`jobstore.Probe`）：探测失败（损坏、不可读）拒绝且不写文件。不存在，或存在但无 id 且无数据 → 建库、写 id；有 id 且无数据 → 复用该 id；无 id 但有数据（旧库）→ 不碰库，只写不带标记的文件模式配置并提示可用 `config migrate`；有 id 且有数据 → 拒绝且不写文件（`--force` 也一样），提示若是配置文件丢了用接回路径（见启动一节）。
  4. **写文件**：先写同目录临时文件（权限 0600，或沿用原文件权限），fsync 后 rename；目标是符号链接时写到链接目标所在目录并 rename 到目标，不替换链接本身。无 `--force` 而目标文件已存在时沿用现状（拒绝并提示 `--force`）。崩溃在「建库后、rename 前」：文件不变，库里有 id 无数据，重跑 init 复用该 id；崩溃在 rename 之后：文件完整。现在的 `os.WriteFile` 直接覆盖，计划里改掉。
  5. 最小 init 不再往文件写 `default` 项目：运行时已由 `InjectDefaultProject` 注入，文件里只留核心项。
另一个是离线修复：`config doctor --offline`、`config entry rm <path> --offline`（先打印旧值）、`auth caller repair <id> --offline`（用户行字段损坏时：停用该用户，坏的 `ceiling_yaml` 改成最严上限（空列表表示不限，不能用零值：`projects`、`runners`、`workers`、`agents` 都放一个保留的不匹配 glob，`read_only: true`，`allow_exec`、`global_memory` 为 false），坏的 `limits_json` 清空，不删行）、`config store rebuild --offline`、`config store show --offline`、`config export --offline`，用库锁确认 server 未运行，写 `config_audit`，actor 记 `offline:<用户>`。
- 非 serve 的 `config.Load` 调用：必须叠加的（serve 启动、`core`、standalone mcp、`servicemgr` 受管升级预检）走合并；会静默答错的（job / hook / repo / project / agent 类命令等）改为经 server 读，读不到就明确报错。`gofer project add` 改走 API。计划 T1 用 grep 列全（约 48 处）并逐项定去向，这是工作量最大的部分。
- `internal/settings` 保留：放提示词、阈值这类有注册表的值；`config_entries` 放配置结构。修改其包注释，写清边界。
- web：用户管理；agent 表单补 `can_submit`；roles 编辑；高危配置页；所有字段显示来源。打码字段 PUT 时能保留原值。

```mermaid
flowchart LR
  F[配置文件 核心项] --> M[合并 文件优先 记录来源]
  D[(config_entries)] --> M
  C[(auth_callers)] --> M
  M --> V[合并后完整校验]
  V --> S[配置快照]
  S --> W[worker 策略广播]
  U[web / CLI / API] --> T[Core.Update]
  T -->|来源=文件| F
  T -->|其他| D
  T --> S
```

## 关键流程

新增用户：
1. 根管理员 `gofer auth caller add ci --ceiling-project p1`（或 `--no-ceiling` 明确不设），或在 web 上操作。未开 `require_admin_capability` 时，无上限的新用户能写 `agents.*.command`，界面和 CLI 都要提示。
2. server 生成带固定前缀的 token，只显示这一次，DB 存哈希。
3. 即时可用；权限照旧用 grants 发。
4. 轮换或停用时断开长连接（复用 `authz_live_conn`），记审计。

用户生命周期：不做硬删除，id 永不复用。停用的用户留在快照里（ceiling 继续约束它在跑的 job），但不能认证；`effective` 对它返回空权限；它名下的 job 不再起，判断放在 `admitCeiling`，且在“没有 ceiling 就跳过”之前，否则无上限的用户会漏判。这样 trigger、schedule、retry、计划派发、leader 轮次、@ 触发、续跑、接管、放行 hold 都覆盖。两个缺口单独补：取到所有并发槽位和目录锁之后、开始执行之前重判停用，拒绝时 `finish(StatusFailed)`，并用结构化标记跳过 `maybeRetryJob`（`finish` 只留错误字符串，包装错误判断不了；否则停用前已排队的 job 之后仍会启动）；已转发到 worker 本地队列的 job 重判不到，这个残留接受；`inheritCeilingOwner` 也判停用（源 job 已清理时它可能返回空 owner，job 变成无主）。拒绝用 `ErrCeilingDenied`（永久，不重试）。系统 job 没有 owner，不受影响；带 owner 的内部 exec 里，只放行交付收尾类（具体清单在计划里列）。`default` 等 id 保留。文件后来新增同 id 时，DB 条目整体隐藏（含 token），合并后校验报告。

鉴权：保持现有匹配优先级，DB 用户排在文件用户之后。

迁移（server 侧事务，持 `updateMu`，根权限）：
1. `gofer config migrate --dry-run`：列出每项去向、每个文件的结果、会丢的注释、重复 token、弱 token，高危项单独列。
2. 前置检查，不满足就拒绝：
   - 迁移前有根管理员（否则要求操作者明确指定）。
   - 打开了 `require_*_capability` 的旧能力位已转成 `caller:<id>` 授权。
3. 用户的哈希在 server 进程内计算，因此 `token_env` 能取到值；取不到的留在文件。提示：迁移后改环境变量不再能轮换 token。
4. 同一事务写 DB 条目和 `config_store_meta` 的 id（uuid v4 字符串），核对后改写文件（临时文件 + rename），并写入标记 `config_store: {id: <uuid>}`。标记格式校验：必须是 uuid 字符串，否则启动拒绝（P1 测试里的整数 id 改成 uuid）。崩溃在两步之间时文件没有标记，仍是文件模式，重跑 migrate 覆盖这批条目。备份文件权限收紧，含明文 token，提示用户保管或销毁。
5. 对比前后有效配置（排除 token，单独核对身份集合、能力位、ceiling），不一致就回滚。

启动：
- 有标记时，开库之前先 stat 库文件（`Open` 会静默建空库）；开库后比对 `config_store_id`。库丢失或路径写错都拒绝启动，不以空配置运行。挂载空数据卷也算库丢失，确认是新卷时用 `gofer config store rebuild --offline`：按现有文件算出库路径，建库换新 id，只改标记，其余字节不动；文件无标记或库里已有数据就拒绝。不能用 `init --force`，它用模板覆盖整个文件，`storage`、`tls`、根管理员都会丢。
- **配置文件丢了、库还在**（0.10 没有出路：init 见有 id 有数据拒绝，rebuild 要求文件带标记）：`gofer config store show --offline --db <path>` 打印库的 id 与摘要；`gofer init server --adopt-store <id> --db <path>` 持库锁、要求库里 `has_data` 为真且 id 与参数一致，然后写出带该标记的最小配置（仍走 init 的第 1、4 步；`--db` 与第 1 步按默认环境解析出的库路径不同时，文件里写入 `storage.db_path`），根管理员 token 重新生成并只显示一次。能执行它的人本来就能读写配置目录和库文件，不扩大权限。
- 开库失败：进程退出（现状）。
- DB 条目非法（写入时已校验，通常来自版本变化或手动改库）：退出非零，打印坏条目路径，用 `config doctor --offline`、`config entry rm --offline`、`auth caller repair --offline` 修复。不做在线安全模式，也不跳过坏条目：跳过 `governance`、`job_env_denylist`、`decision_hooks` 等于放开限制。worker 断线会一直重连，所以 server 短暂起不来不影响 worker。
- 受管升级：旧 server 还活着时，用当前运行的升级助手（不是候选二进制）先做一次只读合并校验，拦下坏配置；要校验候选二进制特有的新字段，需要真的执行候选二进制做 `config validate --offline`，计划里定是否做。现有 `Open` 必跑迁移，这时跑会改线上库，所以新增只读开库（不迁移）。预检用 `jobstore.Probe` 同款的只读打开；查询只用 `config_entries(path, value_yaml)`、`config_store_meta(id)` 和 `auth_callers` 在 P1 首版就有的列（以 `schema-v*.sql` 里首个含该表的版本为准），后续版本加列不影响；现在的 `servicemgr` 预检只做文件加载、不合并入库用户，P2 一并改；缺表时无标记按空集，有标记报错。配置路径由 `spec.ConfigFile`、`spec.ConfigDir` 算出。

## 安全、数据、运维与回滚

- 权限：用户管理只限根管理员；上限只能由根管理员改。
- 高危字段：持有者能在 server 上执行命令或换二进制来源。专用权限 `config.exec.write`（风险“危险”），默认只有根管理员有，要显式授予，通配符不匹配，不能授给会话。每次改动进 `config_audit`：谁、何时、哪一项、打码后的前后值。读视图 env 只显示键。
- 剩余风险：能写 DB 文件或拿到该权限的人可以在 server 上执行命令；hook 执行本身不经过 job 审计；未开 `require_admin_capability` 时，普通用户的 `config.write` 仍能改 `agents.*.command`（现状如此，本设计不改权限模型）。
- 明文：DB 不存用户 token；worker token P3 改哈希。其余 secret 字段（`agents.*.env`、`roles.env`、hook env、MCP env 与 headers、`proxy_url`、webhook URL）入库，由字段策略表的 secret 标记统一打码，读接口和导出都打码，只有根管理员加 `--include-secrets` 才能看原值。`agents.*.env` 现在不可写，补写接口。
- token 强度：无盐 sha256 适合系统生成的随机 token；迁移时检查人工设的弱 token，提示轮换。
- 恢复：DB 条目坏了或库打不开时 server 都起不来，靠离线命令和恢复备份，需要能登录主机。不承诺在线恢复。
- 备份：配置进 DB 后，备份 DB 就等于备份配置；用 SQLite 一致性备份，不要直接拷文件（WAL）。发版说明要提示。
- 损失：DB 里的配置不能用 git 管、不能直接 diff，靠审计和 export 补；要版本管理的条目可以留在文件。
- 版本回退：旧版本解码不严格，读到迁移后的文件不会报错，会以“只有核心项”静默启动，hooks、`governance` 全部消失，DB 用户的授权被标孤儿（读代码所得，未实跑）。所以回退必须先用迁移前备份恢复文件；回退目标不低于首个支持标记的版本（P1）：P1 不懂合并，见到标记就拒绝启动，提示恢复备份或升级。迁移后新建的 DB 用户只有哈希，回退后要重新发 token。未迁移部署只有 DB 用户受影响。计划里要做真实回退测试。
- 跨进程：用户和配置的写入都只经 server，CLI 不直接写库（`init server` 和离线修复除外，两者都持库锁），撤销即时生效。
- `workers` token 改存哈希（P3）：worker 认证比对、`serve/worker_enroll.go` 经 `core.Update` 写入登记两处要同时改，计划里单列任务。

## 决策

- 复用 `Core.Update` 和字段策略表，不另建配置系统：已有串行、失败回退、广播。
- 文件优先：升级零影响，且有救援通道。
- 用户单独建表，不放通用条目：哈希查找和停用都是身份语义。`token_hash` 不设唯一约束：今天同 token 配置是合法的，迁移前报告重复。
- 坏条目拒绝启动，不跳过，也不做在线安全模式：跳过安全类条目等于放开。安全模式要给启动流程约 28 个副作用加门（估算），受管升级还会把它判成成功而不回滚，修好后仍要重启；收益不抵代价。
- 无标记即文件模式：否则未迁移部署也会变成混合存储，丢库或回退时丢数据。
- 整条目归属，不做字段级合并：同一个 agent 一部分在文件、一部分在 DB 很难看懂。例外只有字段策略表点名的几个字段（见「总体方案」），它们只从文件读，不参与合并。
- 旧配置不自动迁移，由用户执行 `config migrate`（用户已批准）：自动迁移一旦判断错，升级时文件就被改了。
- 迁移放 server 侧：CLI 改文件时，运行中的 server 可能把配置写回文件。
- 分阶段：P1 用户入库（价值最大，独立可发），含“见到标记拒绝启动”；P2 存储、迁移、最小 init、补 web 入口；P3 把“进 DB：改了要重启”这批和 hooks、triggers 搬完并清理文档。

## 待确认事项

第 8 轮阻塞项（`init --force` 抹标记、探测失败无分支）由 0.10 修订、0.11 按第 9 轮复核补全（目标库判定、标记检测口径、库锁、接回路径），状态见修订记录。

0.11 新定（用户 2026-11-29 确认：7 项都按推荐）：
1. `config_store_id` 存单行表 `config_store_meta`；「有数据」按表分类清单判定，守护测试保证新表必须归类。
2. 用库锁（server 持有到退出）判断 server 是否在运行，`init` 与离线命令共用；不再用 pid 文件。
3. 高危字段按字段逐项归类，新增 `messenger_command`、`session.inject_commands`、`projects.*.verify` 类执行字段、`peer-http` runner；`projects.*.secrets` 留文件。
4. 条目内字段例外分两类：「只从文件读」四个字段；「条目内高危」执行类字段只能经 `config.exec.write` 改。
5. `tools` 留文件（描述本机）。
6. 最小 init 不写 `default` 项目，靠运行时注入。
7. `refs` 开关的范围：只在不合并 DB 的路径（CLI 离线校验、P1 遗留的 trigger owner 检查）跳过跨条目引用检查；合并后的校验一律打开。P2 起 trigger owner 可以是入库用户。`config validate` 优先走 server API；server 连不上时用只读探测合并校验（不取库锁），不会只校验文件。

已确认（2026-11-03）：高危权限范围、新增用户必须明确上限、DB 有非法条目时拒绝启动。

## 结论与人工计划 Gate

0.11 做一轮小复核（只看 0.11 改动项），无阻塞即写 P2/P3 实施计划；计划另需用户批准，批准设计不等于授权实施。

验收：
- 新装：只写核心配置启动，web 上完成新增用户、发 token、开 `can_submit`，全程不改文件、不重启。
- 已有部署：升级后不迁移，有效配置与升级前逐项一致。
- 迁移：前后有效配置一致；文件只剩核心项；回退按文档能恢复；迁移期间控制台写入不会写回文件。
- init：现有文件带标记（含在 include 里）、读不了或解析失败时，含 `--force` 一律拒绝；现有文件与将写出的文件解析出不同库路径时拒绝；init 与 serve 的 `GOFER_CONFIG_DIR` 不同时按 init 的解析结果判定并在输出里写明库路径；server 在运行时 init 与离线命令因库锁拒绝；配置文件丢失后能用 `--adopt-store` 接回。
- 启动：新装 init 后首次 serve 能起来；库丢失或路径写错时拒绝启动；坏条目和损坏的用户行拒绝启动并能离线修好；DB 用户读失败时授权不被标孤儿。
- 写入：跨 DB 和文件的写入失败时两边都不生效（含 include 拆分，进程崩溃窗口除外），文件权限不变；需重启字段重启后才生效，其间其他写入不会把它改回去。
- 停用：停用后 trigger、schedule、计划派发、leader 轮次不再起 job；改并发上限不用重启。
- 安全：DB 和日志里查不到用户 token；普通用户调用用户管理接口被拒；停用后长连接断开；无专用权限的调用方改高危字段被拒，且不能经通用接口绕过；改动在审计里可查且不含密钥；DB 用户的 ceiling、配额生效，长连接不被误断。

## 实施记录（P1）

> 本节按计划 T1–T9 的实际交付写；T10 的真实环境验收与发版另记。
>
> T10 已于 2026-11-04 完成：13 项真实验收通过，回退目标实测为 v0.210.0。回退后入库用户名下的 schedule 继续触发且没有上限（D18 成立），授权变孤儿，升级回来后要逐条恢复。发版另记。

已落地（实现位置）：

- 存储（T1）：`auth_callers`（token 只存 sha256 + `token_hint`）与 `config_audit` 两张表，`init()` 追加 schema；`OpenExistingForRepair` 只打开已存在的库；`RepairCaller` 只把行改得更严。
- 合并（T2/T3）：`ApplyStoredCallers` 把入库用户追加进配置快照并带来源标记；`HasRootAdmin` 只数文件来源；`fileProjection` 让配置写回不落入库用户；接管（见 D10）与写入事务在 `internal/core/callers.go`。
- 鉴权与停用（T4/T5）：`callerEntry` 加哈希，判空改为「无条目且无停用用户」；停用在准入公共点判断，排队 job 拿到槽位后重新判定、失败不重试。
- 接口与命令（T6/T7）：`/v1/callers*`（全部 `auth.manage` + `grantAdminOnly`）；`gofer auth caller add|ls|rotate|disable|enable|set-ceiling|set-limits|audit` 与离线修复 `repair --offline`。
- 控制台（T8）：`web/src/views/settings/Callers.vue`（设置 → 用户，只对根管理员显示）、`web/src/api/callers.ts`、`web/src/utils/callers.ts`；配置页的用户表补来源与状态。
- 文档（T9）：`skills/gofer-usage/references/{server-config,web-console,commands}.md`、`docs/reference/http-api.md`、`docs/capabilities.md`、`docs/guide/en/security.md`、`config/gofer.example.yaml`、`CHANGELOG.md`。

对设计说法的收窄（实现比设计稿更窄的地方，以本节为准）：

- **D1（trigger owner）**：P1 里 trigger 的 owner 只能是配置文件里的用户；错误文案写明原因。P2 用 `refs` 开关解除。
- **D3（工作流重试）**：设计说「停用用户的 job 跳过重试」，但工作流 job 不走 `maybeRetryJob`。P1 不为它加逻辑：下一步 `Submit` 被准入拒绝，工作流失败；会多跑一轮退避，但能终止。
- **D10（文件接管入库行）**：入库行被同 id 的文件用户接管时**不拒绝启动**，而是标 `superseded_at` + 停用、`caller:<id>` 授权标孤儿、写审计（`system:file-takeover`），与合并同一步做；启用被接管的行要求先轮换（`rotated_at` 晚于 `superseded_at`），时间戳写入时保证先后；与 worker 同 id 的 id 进快照的「封锁 owner」集合，准入按停用拒绝。被文件用户接管期间，该 id 名下的 schedule 按文件用户的上限运行。
- **D18（回退）**：回退到不认识入库用户的版本时，这些用户名下的自动化（schedule、计划派发、排队 job）仍会照跑，但**不再受上限约束**（旧版本查不到用户，上限判定直接跳过，已发布的旧版改不了）。发版说明要求：回退前先取消它们名下的 schedule、计划与排队 job。回退后这些用户的 token 401、授权被标孤儿，重新升级后用 `activate` 恢复。「回退目标不低于首个支持标记的版本」从 P2 起才适用。


## 实施记录（P2）

2026-11-29～30 按计划 `docs/plans/2026-11-29-config-into-db-p2p3-plan.md` 实施，T1–T9 与 T7b 全部合入 main；T10 真实环境验收报告见验收目录（不入库），结论：新装、升级不迁移（新旧二进制有效配置逐项一致）、迁移、回退、init 各分支、库锁（同一操作系统内）通过。

与设计的出入与补充：
- **迁移时含条目内高危字段的条目整条留文件**（如带 `verify` / `allow_exec` / `delivery` 的项目）：只把该字段留文件会让文件里的残段遮蔽库里的整条，P3 开放 `config.exec.write` 后再入库。dry-run 标「stays in the file」。
- **迁移的提交顺序**：先提交事务（条目、用户、库 id、审计），再 rename 文件、发布快照；核对在提交前用「内存里的新文件 + 事务里的行」做。崩溃在提交后、改写文件前时文件无标记，仍是文件模式，重跑迁移复用库 id 并覆盖条目。
- **存储模式的拒绝范围**：「只从文件读」与条目内高危字段的拒绝只针对这次会写进库的条目；文件来源与被遮蔽条目照旧可写（写文件）。删除被遮蔽条目时文件与库里的一起删。
- **agent / role 的 env 可写**，按键 PATCH（缺省不改、`null` 删除、字符串设值），读视图仍只给键名。
- **只改库条目时文件字节不变**：以「当前配置的渲染」与「新配置的渲染」比较决定是否写文件，而不是与磁盘字节比较（验收发现 init 模板的注释与空顶层键会让首次写入重写整个文件）。
- **Windows 上的私密文件**（迁移备份、`config export -o`、init / adopt 写出的配置）用 icacls 收紧为仅当前用户（`internal/privfile`，与证书私钥共用）。
- **已知限制**：库锁只在同一操作系统内互斥（Windows 主机与挂载同一目录的容器之间不互斥）；受管升级预检的只读合并校验只有单元测试覆盖，没有独立命令行入口。
- **受管升级时序**：新进程等库锁最多 30 秒，健康检查窗口 20 秒；旧进程拖过 20 秒未退出时走现有回滚，不是新失败类别。

## 实施记录（新装默认文件模式）

2026-12：高危写入路径（`config.exec.write`、`/v1/config/exec/*`，计划 T12）尚未实现，存储模式下新用户无法设置 `allow_exec`，且 `project add` 必须经运行中的 server。T12 落地前 `gofer init server` 新装默认写文件模式配置（无 `config_store` 标记、不建库），存储模式用 `gofer init server --store` 选择加入；已有部署与 `config migrate` 不变，存储模式的拒绝范围不变。T12 落地后再评估是否恢复默认入库。
