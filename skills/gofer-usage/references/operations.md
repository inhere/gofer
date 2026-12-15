# 运维：worker、受管 server、HTTPS、job 环境

> 管理员 / 运维向命令。AI agent 日常一般只用到「看 worker」；其余在用户要求时照做。完整 flag 以 `gofer worker|serve <子命令> --help` 为准。配置字段见 [server-config.md](server-config.md) / [worker-config.md](worker-config.md)，分步配方见 [setup-recipes.md](setup-recipes.md)。

## 目录

- [看 worker](#看-worker)
- [登记 / 移除 worker](#登记--移除-worker)
- [重载配置（不重启）](#重载配置不重启)
- [远程升级 worker](#远程升级-worker)
- [worker 断线后补传哪些东西](#worker-断线后补传哪些东西)
- [受管 server 服务](#受管-server-服务)
- [同一 worker_id 的两个进程互顶](#同一-worker_id-的两个进程互顶)
- [server 自检与健康](#server-自检与健康)
- [重启 / 升级 server 前](#重启--升级-server-前)
- [HTTPS 入口（手机 PWA）](#https-入口手机-pwa)
- [job 的环境清洗](#job-的环境清洗)
- [默认工作空间](#默认工作空间)

## 看 worker

```bash
gofer worker ls                       # server 上登记的 worker（被拒收的 project 在行尾 rejected= 段）
gofer worker show <id>                # 连接状态、版本、在跑 job 数、projects / agents、声明的工具（-v 带说明）、传话进程状态、默认工作空间、策略状态、被拒 / 降级项、最近升级
gofer worker projects <id>            # 该 worker 实际生效的 project 清单 + rejected: 被拒收的（带原因）；`default` 标成「本节点工作区」并带实际路径；排查「project 不在该 worker」先看它
gofer worker doctor                   # 在 worker 机器本机自检：配置、地址解析与连通、token、roots、agent 是否装了、注册握手
```

## 登记 / 移除 worker

```bash
gofer worker add <id> [--labels l] [--project key]   # 管理员：登记并输出一次性 worker token 与下一步命令
gofer worker remove <id>                              # 移除 runner、项目允许列表，并断开在线连接
gofer worker init --server <addr> --admin-token <管理员 token> --id <id> --project <key> --yes   # 在 worker 机器上一步接入
gofer worker stop [<id>]                              # 停本机后台 worker
```

- 向导（`gofer worker init`）向 server 要项目、推断 roots、探测 agent、写 worker.yaml、跑 doctor。管理员 token 只用于本次登记、不写盘；server 返回的 worker token 写进 `<config-dir>/.env`，worker.yaml 只保留 `token_env`。已有 token 时可省略 `--admin-token`。
- **worker token 只能用于 worker 自己**：它只能调工作进程自用的 HTTP 路由（自己的升级包、分配给自己的传输内容、自己的 assignable 项目），其它接口（job / 会话 / 配置 / 项目管理）一律 403 `worker credentials cannot call this endpoint`。运维操作用持有相应 `worker.manage` / `worker.upgrade` 权限的人的 token；job 的日志 / 状态 / 心跳走 worker 连接本身，不靠这个 token。
- web Runners 页「添加 worker」完成同一操作。
- `server` / `local` 是保留名，不能用作 worker id 或自定义 runner 名。

## 重载配置（不重启）

```bash
gofer worker reload <id> [--reason "新增隧道白名单"] [--timeout 秒]   # 远程：经 server 让已连接的 worker 重读配置（Windows 也行，需管理员）
gofer worker reload --local [<id>] [--timeout 秒]                       # 本机：信号 / Windows 命名事件，等待回执文件
gofer serve reload -c <config> [--timeout 秒]                           # 本机 server 重读配置
```

- `serve reload` 先按 pidfile（`<config-dir>/run/serve.pid`）发信号；pidfile 缺失 / 读不了 / 指向的进程已不在（崩溃或受管服务重启后留下的过期 pidfile）时，改走 `POST /v1/config/reload`（用配置里的 server 地址与 token）并打印同样的回执。两条路都不通才报错，报错里说明 pidfile 缺失还是已过期、读的是哪个配置目录，并给出替代 `gofer tool api config/reload -X POST`。在 gofer job 里运行时环境没有 `$GOFER_CONFIG_DIR`，要带 `-c <server 的 config.yaml>`，否则读的是默认配置目录。

- worker 热生效：agents / roots / guards / labels / tools / max_concurrent / 隧道白名单；`worker_id`、`server_link`、storage、`xfer_timeout_sec` 要重启。结果：成功（打印新能力摘要）/ worker 的拒绝原因 / `offline` / 版本太旧（需升级重启）/ 超时（可能已应用，稍后 `worker show`）。
- server 也可 Unix `SIGHUP` 或 web 设置页「重新读取文件」。`server.workers` 与 type=worker 的 runner 增删改热生效；`server.addr`、token、tls、callers、session_messaging、agent_fallback、xfer 等改动列在 `restart_required` 里，需要重启。
- 同一页「重新读取文件」旁还有「**重启 server**」：只对受管服务（`gofer serve register` 注册过）可点，未注册时灰显并说明原因。它用的是与一键更新同一套受管交接（套接字先停放新 job、等机器空闲，再交给 `serve upgrade` 换二进制），不下载任何东西；确认框会写清影响（在跑的 job 先结束、新提交的 job 排队、控制台断几秒）并可选「最多等空闲」或随时「取消等待」。等空闲期间机器上仍在跑的 job 就是挡住重启的那几个，页面会逐个列出。接口是 `POST/GET/DELETE /v1/server/restart`（字段见 `docs/reference/http-api.md`）。
- 主机新装了某个 agent CLI，想让探测可见：重载对应的 server 或 worker 一次。

## 远程升级 worker

```bash
gofer worker upgrade <id> [--source auto|server|mirror] [--version <X.Y.Z>] [--file <worker 二进制>] [--force] [--drain-timeout 秒] [--no-wait] [--timeout 秒]   # 需管理员
```

- 二进制去哪取（`--source`）：`auto`（默认）——与 server 同 os / arch 用 server 自己的可执行文件，其他平台从下载源（配置里的 `server.update`：mirror 的 `url_template` 或 GitHub release）取该平台的发布包；`server` 强制用 server 自身二进制（平台不同直接报错）；`mirror` 强制从下载源取。`--file` 时先上传到 server 暂存（优先于 `--source`），worker 下载后校验 sha256 并试跑 `--version`。
- `--version` 指定下载哪个发布版本（默认跟 server 同版本；server 本身是开发构建时用下载源的最新版）。下载的二进制**必须**有 sha256 才安装：mirror 取该版本目录下的 `latest.yaml`（版本号要与所取的版本一致），GitHub 取该 tag 的 release 里的 `latest.yaml`；取不到就报「更新源缺少校验值」并失败。
- 其它平台的 worker 不需要再手工找二进制：下载源没配好（检查失败 / 平台没有对应包 / 缺校验值）时命令直接报原因，可回退 `--file`。
- worker 先排空（不再接新 job，在途 job 做完，默认最多等 600 秒，超时放弃升级并恢复接单；`--force` 不等），再切换二进制、拉起新进程；新进程注册成功后旧进程退出，60 秒内没注册则还原旧二进制，记为 `rolled_back`。
- CLI 默认等最终结果，打印「已升级到 vX（耗时）」或「已回滚：原因」，失败时退出码非 0。升级期间向该 worker 提交 job 会失败（`worker is being upgraded`）。
- 太旧的 worker 不支持远程升级，会提示手动升级一次。`gofer worker show <id>` 与 web Runners 卡片显示最近 5 次升级记录（带时间）。旧二进制保留为 `<exe>.old` 供手动回退。

## worker 断线后补传哪些东西

worker 连着 server 时把 job 的审批事件镜像、结果摘要（Outcome）与 ACP 记录（`acp.jsonl` 镜像）发给 server；断线时这几类以前是丢掉的，现在**重连后补回来**（协议 v30，两端都够新才启用）：

- worker 给每个 job 的镜像事件编号，发出去后先留在本地的未确认缓冲里（每个 job 最多 256 条、整台 worker 最多 4096 条，超出丢最旧的并计数）。server 按编号去重（`jobs.worker_event_seq`），所以重放**不会**多出事件行、不会重复发 webhook 与通知。
- 重连握手时 server 回已应用的进度（`event_seq` 与 ACP 已写字节数 `acp_off`），worker 丢掉已确认的、按序重放其余，ACP 记录像 stdout / stderr 一样从字节偏移重发；断开期间 job 结束的，顺序是「事件 → Outcome → Result」。
- 真的溢出丢了事件时，重连后补一条 `job.events_lost {count}` 事件，job 时间线上能看到缺口（不是静默丢失）。
- 两边有一端旧（协议 < 30）时照旧：连接内的重复仍按旧 FIFO 去重，断线期间的镜像事件与 ACP 记录仍可能丢——所以派活机器与 server 一起升级才能真正不掉东西。

## 受管 server 服务

把 server 登记成系统原生服务（Linux systemd、Windows 计划任务），由系统负责开机启动与崩溃重启：

```bash
gofer serve register -c <config.yaml> [--name gofer-serve] [--exe <binary>] [--work-dir <dir>] [--start]
gofer serve start|stop|restart|status|uninstall [--name <name>]
gofer serve status --json                 # 原生入口、受管进程身份、端口归属、健康、运行版本、auth_token（token 来源与掩码）、config_files / dotenv_files、last_exit
gofer serve logs [--lines N] [--follow] [--journal]
gofer serve upgrade --binary <预构建二进制> [--name <name>] [--no-wait] [--drain-timeout 5m]
gofer serve upgrade status <upgrade_id> [--json]
```

- 登记默认不启动，`--start` 登记后启动并核对进程、端口与健康。
- **`serve status` 的退出码**（可直接用在脚本与监控里，参照 LSB status）：`0` 正常（登记、进程活、端口属于它、健康、运行版本与登记版本一致；或**没有受管登记但 `serve -d` 的 pidfile 指向活着的后台进程**，此时输出标 `mode: 后台进程（非托管服务）` 并给出 pid、日志路径、监听地址与版本（`/health` / `/v1/stats` 能取到就取））、`1` 检查本身出错（读配置 / spec 失败，也是通用的错误码）、`3` 未运行（已登记但进程不在或端口没人监听；或 pidfile 残留但进程已不在，会提示 pidfile 已过期，`serve stop` 可清理）、`4` 部件故障（进程在但健康是 `unreachable` / `http_<code>` / `unverified`，端口被别的进程占，`/v1/stats` 鉴权不符，运行版本与登记版本不一致，或 **server 自检有故障项**——这时文本输出会列出项名，如 `health_failing: storage`）、`5` 待配置（连 spec 都没有且没有 pidfile，即从未登记受管 server 也没起过后台进程）。`--json` 多两个字段：`state`（`running` / `stopped` / `degraded` / `unconfigured`）与 `exit_code`，背景进程还多 `background`、`daemon_stale`、`pidfile`、`listen_addr`（additive）；文本输出最后一行是 `state=…`。`config:` 行列出本次 CLI 按查找链（`-c` / `$GOFER_CONFIG` / 当前目录 / `<config-dir>/config.yaml`）实际解析到的配置文件，默认识别到的也会显示，不再在有配置时说 none。老脚本把 `serve status` 当「总是成功」的探针时要改：现在它按真实状态返回非零。
- **token 从哪来（注册后登录 401 先看这里）**：服务方式运行时不继承注册终端的环境，只读 `<config-dir>/.env` 与 config.yaml；Windows 上还会继承启动账户的持久环境变量（用户级 / 机器级），而它压过 `.env`——旧的 `GOFER_TOKEN` 留在用户级环境里时，改 `.env` 完全无效。因此注册前在终端 `export` 的 token 服务看不到——`register` 会比对并警告（不阻止注册；持久环境变量压过 `.env` 时单独一段并给出删除 / 改值命令），`serve status` / `--json` 的 `auth_token`（`service` / `current_process` / `match`，以及 `persistent_env` / `unread_dotenv`）给出来源与掩码（`len=<长度> <前两位>**<末位>`，不含 token 值），版本查询 401 时直接告诉你 CLI 用的 `GOFER_SERVER_TOKEN` 与服务端那份不一致。要两边一致就把 token 写进 `<config-dir>/.env`（并清掉持久环境里的旧值）；细则见 [server-config.md](server-config.md) 的 server 一节。
- **「serve 刚重启过，为什么」看 `last_exit`**：受管 server 的 supervisor 在进程**非正常退出**（退出码非 0，且没人要求停）时记一条 `last_exit: <时间> exit_code=<十进制> (0x<十六进制>) uptime=<活了多久>`（`--json` 字段 `last_exit`，带 `at` / `exit_code` / `pid` / `uptime_sec`），下一次 `serve status` 直接给出来；主动 `stop` / 升级重启不算。Windows 计划任务由 supervisor 记；Linux 由 systemd 重启，这条不填（看 `serve logs --journal`）。supervisor 自己的日志仍在 `<config-dir>/run/<name>.supervisor.log`。
- Linux：默认 `--scope system`，必须显式 `--run-as <user>`；`--scope user` 用当前账号的 user manager。不会自动 sudo、开 linger 或提权。
- Windows：用当前交互账号的登录计划任务；`--elevated`（需已提权）与 `--adopt`（接管已验证的旧任务）仅 Windows 可用。受管进程不保留 cmd 窗口，日志用 `gofer serve logs` 看。
- 受管 server 始终以配置文件路径启动，pid 与默认日志在配置文件所在目录的 `run/`。具名实例（`--name`）用于隔离测试或迁移，要分开配置目录和端口。
- `uninstall` 停止并移除原生入口，保留程序、配置和数据。没有受管登记的实例仍可用 `gofer serve stop`（pidfile）。
- `serve upgrade`：校验预构建二进制，由独立的升级执行者在 server 排空后切换、核对健康，失败时恢复旧程序并重新启动服务；发起时先加载一次配置文件，配置读不通（如改到一半）直接拒绝、不排空不停机；默认等最终结果，`upgrade status` 读跨重启的回执（执行者已不在且非终态时显示 `interrupted`，不代表成功）。候选可以是 UPX 压缩包。
  - 排空等的是**还没做完的活**：本机（`local`）的排队 / 运行中 / 等输入 / 等应答 / 等目录锁的 job，以及 worker 类型 runner 上**还没交给 worker** 的 job（`queued`、下发前的 `waiting_dir`——重启会让它们变成 worker lost）。已在 worker 上跑的 job **不挡**：旧 server 把它记为 `recovering`，worker 连回来、新 server 接管后继续跑。空闲的 ACP 持续会话（`awaiting_input`、没有排队的消息）也不挡：本机会话在重启后用 `session/load` 恢复。排空上限用 `--drain-timeout <dur>` 指定（默认 `5m`，如 `90s` / `2m`），超时则升级失败、旧服务照常运行；server 日志的 `upgrade.drain_waiting` 事件列出排空在等的 job。
  - 命令开始时先打印 `upgrade_id=… phase=draining`，排空期间每 30 秒打印一行进度；`--no-wait` 在排空完成、升级被接受后返回。
  - 从 job 里发起时：命令本身必须是 exec job 的进程（`-a exec -- <gofer 绝对路径> serve upgrade …`，不要包在 shell 脚本里，否则排空会等发起 job 自己结束直至超时）；job 不继承 `GOFER_CONFIG_DIR`，用 `--env GOFER_CONFIG_DIR=<config-dir>` 传入。
- 平台细节见 <https://github.com/inhere/gofer/blob/main/docs/runbook/serve-managed-internals.md>。

## 同一 worker_id 的两个进程互顶

一个 `worker_id` 只能有一个活连接。同一台机器上起了两个 worker 进程（旧后台进程没停、`-d` 又起了一个、容器里起了一份而宿主也在跑），或者两处机器用了同一个 `worker_id` 时，新注册会**顶掉**旧连接，旧进程随即重连、再顶回来，两边反复互顶，表现是 job 时快时慢甚至时断时续。

- **server 侧怎么看**：`gofer worker show <id>` 有一行 `last_replaced`（时刻、新旧 instance_id、新旧远端地址）；web 运行节点页该 worker 的卡上也有「最近一次被同名进程顶替：<时间>」与一句「请只保留一个」。同一 worker 的 `worker.replaced` 事件 10 分钟内只写一条，`suppressed` 是期间被拦下的次数；serve 日志里同样有一条 `worker.replaced`（带 worker_id、新旧 instance_id 与远端地址）。同一进程重连（instance_id 相同，例如网络抖动）不会报这个；重启或升级时新进程赶在旧连接断开前连上，这种一次性交接也不报（serve 日志只记一条 `worker.handover`），只有被挤下线的进程 30 分钟内又连回来才算互顶。最后一次互顶超过 24 小时后，`last_replaced` 与 web 上的提示自动不再显示（互顶还在继续时，至少每 10 分钟会记一条新事件，提示不会消失）。
- **worker 侧怎么看**：被顶替的进程会打一条错误日志 `worker.replaced`（写明「another process is connected with the same worker_id」与自己的 instance_id）；5 分钟内被顶替 3 次会再来一条 `worker.replaced_backoff` 并退避 5 分钟再连，**不退出进程**。
- **处理**：只留一个进程——`gofer worker stop [<id>]` 停本机后台那个，或 `ps` / 任务管理器找到多余的进程结束掉；两台机器共用一个 id 时给其中一台换 id（`worker_id` 三处对齐，见 [worker-config.md](worker-config.md)「worker_id 三处对齐」）。改完看 `last_replaced` 不再刷新。

## server 自检与健康

server 自己每 60 秒检几项关键部件，**连续失败达到阈值**才算故障，一次成功就恢复（一次慢查询不会弹卡）：

| 项名 | 检什么 |
|---|---|
| `storage` | 数据库能不能**写**（往库里写一行探针，只读文件 / 磁盘满 / WAL 坏在这里暴露） |
| `disk` | 数据库所在卷剩余空间：低于 **1 GiB 或卷容量的 5%**（谁先到）即失败 |
| `sweep` | 定时扫描是否卡住：距上一次**完整**扫过超过 3 个扫描周期 |
| `notification` | 出站通知：某个通道连续投递失败达到阈值（错误里会点名是哪个通道） |

- 阈值是 `server.health.fail_threshold`（默认 3，即约 3 分钟），改完 `gofer serve reload` 生效。没接通知通道时 `notification` 项不报错。
- **看结果**：`GET /v1/health/checks`（登录就能读：每项 `name` / `ok` / `consecutive_failures` / `failing` / `last_error` / `checked_at`）、web「设置 → 自检」页、`gofer doctor` 的诊断包（`health-checks.json`）。`ok=false` 只是最近一次没过，`failing=true` 才是达到阈值的故障。
- **机器可读的那个信号**：公开的 `/health` 多一个 `degraded: true|false`（不带细节，保持公开）；`/v1/stats` 多 `health_failing`（故障项名字数组，健康时不出现）。`serve status` 有故障项时归 4 并列出项名，可直接拿去监控。
- **通知与卡片**：某项**转为故障**时在 server 自己那条事件流（作用域 `server:gofer`，不带项目，所以没配项目过滤的 webhook 都会收到）写一条 `server.health_failing`（带 `check` / `failures` / `error`），「等我」出一张「需要你处理」类的卡片（带项名、连续失败次数与最近一次错误，「看详情」落到设置 › 自检）；**同一个故障期间只发一次**，第一次成功时写 `server.health_recovered` 并收卡。卡片是现算的（读最新一次自检结果），不存库，所以不会残留过期状态。

## 重启 / 升级 server 前

- **server 本机 runner 上有 job 在跑时不要直接重启**：本机 job 是 server 的子进程，重启后它们被判 `failed: orphaned: serve restarted…`（只有 worker 上的 job 能经 `recovering` 等新 server 接管）。先 `gofer job list --status running` 确认。
- 优雅停机时 server 先停止接新 job、取消本机执行的 job 并杀掉其进程树，再关库。
- server 启动时对 `<db_path>.lock` 取独占锁、持有到退出；旧进程还没退出时新进程最多等 30 秒。同一个库起第二个 server 会因「库被占用」失败，不要靠删 `.lock` 文件绕过（锁在进程退出时由系统释放，文件本身留着无妨）。
- CLI、server、web 要升级到同一版本（CLI 比 server 旧会缺命令 / 字段）。
- 配置在数据库里（配置文件带 `config_store` 标记）时，升级前先做一份 SQLite 一致性备份（`.backup` / `VACUUM INTO`），不要直接拷库文件；回退到旧版本前先恢复迁移前的 `.bak` 配置文件（见 [server-config.md](server-config.md)「配置存储模式」）。
- 用 `serve upgrade`（受管）或 `worker upgrade`（远程 worker），比手工换二进制安全。

## HTTPS 入口（手机 PWA）

```bash
gofer tool cert [--out-dir <dir>] --hosts <DNS 或 IP,…>   # 生成本地 CA + 服务器证书（ca.crt / ca.key / server.crt / server.key；已有 CA 则复用）
```

- server 配置加 `server.tls: {addr, cert_file, key_file}`：在原 HTTP 监听之外**另开**一个 HTTPS 监听（同路由同鉴权；CLI / worker 继续走 HTTP），改它需重启。路径可写 `{config_dir}/certs/server.crt`。
- 访问用的 IP / 主机名必须在 `--hosts` 里。Android 把 `ca.crt` 装成「CA 证书」后用 `https://<server-ip>:<port>` 打开，「安装应用」即得独立窗口 PWA 与 Web Push。
- 证书与私钥别入库、别进日志、别贴进汇报。完整步骤见 <https://github.com/inhere/gofer/blob/main/docs/runbook/https-pwa.md>、<https://github.com/inhere/gofer/blob/main/docs/runbook/web-push.md>。

## job 的环境清洗

gofer 起的 job / 子进程默认剔除：`GOFER_TOKEN` / `GOFER_SERVER_TOKEN` / `GOFER_WORKER_TOKEN`、`GOFER_CONFIG_DIR`（否则 job 里的 gofer 会读到 server 的 `.env` 里的操作员 token），以及 Claude Code 会话标记（`CLAUDECODE`、`CLAUDE_CODE_ENTRYPOINT`、`CLAUDE_CODE_SESSION_ID` 等——job 里的 claude 不会误当成上级会话的子进程）。用户自己的设置类变量（如 `CLAUDE_CODE_MAX_RETRIES`）照常传。

- 因此 job 里的 `gofer` 用 gofer 注入的 `GOFER_JOB_TOKEN`（只作用于本 job，不是用户身份），**不要指望从父环境继承配置目录或用户 token**。
- 额外剔除清单：server `job_env_denylist`；放行：项目 `job_env_allow`。
- `--env K=V` 的值会随 job 记录保存，别放密钥。

## 默认工作空间

每台机器有一个默认工作空间：`GOFER_WORKSPACE`，缺省 `~/.gofer/workspace`（`gofer init worker` 会创建，serve 与 worker 启动时不存在也会自动创建）。server 配置没声明 `default` 项目时会自动注入一个指向它的内置 `default` 项目（列表标「内置」，不能删；在 web 里编辑保存后成为声明项目；显式声明 `default` 则整条覆盖）。`job run` 不带 `-p` 且 cwd 匹配不到项目时回落到它。web Runners 卡片的「工作目录」区显示它。
