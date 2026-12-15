# 排障

> 先按现象查表；需要看日志时看「日志在哪」。worker 相关的判断先分清它是 LEGACY 还是 POLICY（见 [worker-config.md](worker-config.md)「模式」）。

## 目录

- [现象 → 处理](#现象--处理)
- [project 不在 worker 上](#project-不在-worker-上)
- [日志在哪](#日志在哪)
- [隧道慢 / 不通](#隧道慢--不通)

## 现象 → 处理

| 现象 | 处理 |
|---|---|
| `gofer job list` 连不上 / 401 | 主机 server 没起，或 `$GOFER_CONFIG_DIR/.env` 的 `GOFER_SERVER_ADDR` / `GOFER_SERVER_TOKEN` 与 server 不一致。`gofer config info` 看解析结果。 |
| 在某个目录执行 gofer 连到了 127.0.0.1 | 当前目录（或上级）有 gofer 的 `config.yaml`，被当成本地 server 配置；cd 回工作区再提交。 |
| `unknown project "xxx"` | project 没在**主机 server** 注册；用 `gofer project list` 确认正确 key。 |
| 不带 `-p` 却跑进了 `default` 项目 | cwd 匹配不到任何项目时回落到内置 `default`（默认工作空间）；显式带 `-p`。 |
| `unknown agent` | 该 agent 没在这台机器（server 或 worker）定义 / 安装；换已装的 agent，或去那台机器装上后重载。 |
| job 失败，错误里有 `executable file not found` / `找不到可执行文件` | 执行这个 job 的机器（server 或对应 worker）PATH 上没有该 agent CLI。job 的 error 末尾会附上官方安装提示（如 `install with: npm install -g @openai/codex (official docs: …)`，与 `gofer init server` / `config validate` 的 `[INFO] agent/<key>` 同一份）；装好后重投。 |
| `agent "x" is interactive-only` / `has no batch mode` | agent 定义误加了 `interactive: true`（= 仅 pty）。批处理 + pty 两用应写 `args` + `interactive_args`，删掉 `interactive: true` 后重载 server。 |
| `has no interactive mode` | agent 没写 `interactive_args`。 |
| `project "x" does not allow interactive jobs` | 项目没开 `allow_interactive: true`（config 或 web 项目表单）。 |
| 提交后 `warning: --timeout … exceeds the project ceiling` | 超时被截到上限（默认 3600 秒）。拆 job，或请管理员改 `server.max_job_timeout_sec` / 项目 `max_timeout_sec`。 |
| `--sync` 返回了但看不到输出 | `--sync` 只回状态；输出用 `gofer job logs <id>`。默认只等约 30 秒，长任务加 `--wait-timeout` 或改异步 + `job watch`。 |
| job 状态 `recovering` | worker 断线，server 在恢复窗口内等它重连；**不要重派**，等它回到 running 或 `failed (worker lost)`。 |
| job 停在 `waiting_dir` | 目录被另一个可写 job 占着（`job show` 打出持有者）。等它、`--lock <子目录>` 收窄、`--worktree`，或只读任务加 `--read-only`。 |
| job 停在 `paused_for_update` | 管理员正在一键更新，server 在等机器空闲；更新完成后它自动开跑，不要重新提交。 |
| job 停在 `pending_interaction` | 工具调用等人批准：`gofer job interactions <id>` / `job answer`，或 web 作答。 |
| job 中途失败（`at capacity`、`rate limit` 等） | `gofer job resume <id> --prompt "…"` 续跑同一会话，不要重派整份任务书（见 [job-advanced.md](job-advanced.md)「续跑」）。 |
| 不知道 job 为什么结束（失败 / 超时 / 取消 / 看着像偶发） | 先 `gofer job diagnose <id>`：终止原因、续跑链与首错、阶段时间线、证据与下一步（web 任务详情的「诊断」同一份）。先看判定，再翻日志，见 [job-advanced.md](job-advanced.md)「诊断」。 |
| `failed: stalled: no output for Ns` | 输出停滞被看门狗杀掉；会自动续投 / 故障转移。确实会长时间无输出的活加 `--stall-timeout` 或 `--no-stall`。 |
| `budget exceeded: …` | 超出预算上限；调大 `--max-*` 或拆小任务。 |
| `worker … is being upgraded` | 该 worker 正在远程升级（排空中），稍后再提交或换 runner。 |
| plan 卡住不动，没人碰它也不往前走 | 推进事件是先落库再执行的，serve 启动后与每 60 秒扫描一次会补推进（含中断在「已就绪未派发」的待办）；等过一分钟仍不动，用 `gofer plan show <plan>` 确认它是 blocked / 暂停 / 等验收，再看 server 日志的 `plan event:` 与审计事件 `plan.event_dropped`（同一事件连续失败 5 次被丢弃），见 [plans-workflows.md](plans-workflows.md)「推进的可靠性」。 |
| agent 第二次 `gofer_submit_result`（或 `gofer job result`）被拒（409） | 每个 job 只能自报一次；续跑 / 重试 / 续接是新 job，让它自己报。自报只记录与展示、不改变 job 状态，要改结论走验收、续跑或评论。 |
| `gofer job result` 报 403 | 它只接受本 job 自己的凭据：人的 token 与别的 job 的凭据都不行。在 job 进程里跑（`GOFER_JOB_TOKEN` / `GOFER_JOB_ID` 在环境里），别显式传别的 job 的 id 或 `--token`。 |
| `gofer project list` 报 `worker.yaml: no such file` | 纯客户端节点却设了 `GOFER_RUN_MODE=worker`；改为 `client`（见 [client-config.md](client-config.md)）。 |
| `serve` 启动报 `the database … is in use` | 同一个数据库已被另一个 server 占着（或某个离线命令正持有库锁）；锁文件是 `<db_path>.lock`。先 `gofer serve stop` / 停掉那个进程再启动；启动时最多等 30 秒，受管升级的交接间隙在这段时间内自动衔接。 |
| `serve` 启动报 `cannot take the database lock` | 库所在文件系统不支持文件锁（网络盘、部分 WSL 挂载）；gofer 不会无锁运行，把 `storage.db_path` 放到本地盘。 |
| 存储模式下某条命令报「server 不可达 / 拿不到配置」 | 配置文件带 `config_store` 标记时，条目在库里、只有 server 能合并；命令不回落到文件。先把 server 起起来；起不来就按 [server-config.md](server-config.md)「配置存储模式」里的离线修复排查。 |
| `serve` 起不来，报某个入库条目不合法 / 库 id 与标记不一致 | 先停 server，运行 `gofer config doctor --offline` 列出坏条目路径，坏条目用 `config entry rm <path> --offline` 删掉；库与标记对不上时先 `config store show --offline` 看库里 id，再按情况用 `config store rebuild --offline`（空库换新 id）或 `init server --adopt-store` 接回。 |
| `run mode is client: …` | client 模式下执行了 `serve` / `worker` / `project add` 等本机命令；到 server / worker 那台机器上执行。 |
| 送话失败 `no_runner` / `no_tmux` / `pane_busy` | 见 [sessions-relay.md](sessions-relay.md)「送话」。 |
| agent 改出的文件混进制表符 / 空字符，Markdown 行内代码或注释被吃掉 | Windows 主机上 agent 用 PowerShell 双引号字符串写文件，反引号被当成转义符。任务书要求用 apply_patch，提交前 `git grep -nP "[\x00-\x08\x0b\x0c\x0e-\x1f]"` 自查。 |
| 容器里建的 worktree 在主机上 git 报错 | worktree 的 `.git` 文件指向容器路径。要在主机跑依赖 git 的 job，就在主机建 worktree 或在主 checkout 里跑。 |
| `worktree add` 报 `failed to read .git/worktrees/<id>/commondir`（或 `gitdir`） | 同一仓库正被另一台机器 / 容器并发建 worktree，读到了刚建一半的登记。gofer 会自动退避重试几次；反复出现说明那条登记真坏了：在拥有那些 worktree 的那台机器上跑 `git worktree prune` 后重投（不要在容器里跑：它删的是「本文件系统里目录不存在」的全部登记，会把主机上仍在的 worktree 登记一起删掉）。 |
| 子 agent 在 worktree 里 `issue brief <新 id>` 找不到 | worktree 里的 tracker 是建分支时的副本；先提交 tracker 再开 worktree。 |
| 看不到 ndjson agent 的输出 | stdout 只留最终答复、过程事件在 stderr；开 agent 的 `ndjson_raw: true` 重跑对照。 |
| 偶发失败 | 先单独重跑确认；连续出现或「单跑也挂」的不要当偶发，查根因。 |
| 定时任务某些轮次没跑 | 新建调度默认「上一轮未结束时跳过」：`gofer schedule show <id>` 看 `overlap`，`schedule events <id>` 里的 `schedule.run_skipped` 写原因（`previous_running` / `precheck` / `unchanged` / `check_running`）；要叠跑就 `schedule edit <id> --overlap allow`。 |
| 定时任务不再触发 | 先看是不是 gofer 自己停的：`schedule show <id>` 的 `enabled` 行会写 `false (paused: failures)` / `false (paused: max_runs)`，`schedule events <id>` 有 `schedule.paused`；修好后 `schedule enable <id>`（连续失败计数与暂停原因清零）。 |
| `worker show` 有 `last_replaced`、worker 日志反复 `worker.replaced` | 同一个 `worker_id` 有两个进程在连（旧后台进程没停、两台机器同 id），只留一个进程或换 id，见 [operations.md](operations.md)「同一 worker_id 的两个进程互顶」。 |

## project 不在 worker 上

`gofer worker projects <id>` 看该 worker **实际生效**的 project 清单（`projects:` 只列能跑的；被拒收的另列在 `rejected:` 段并带原因），`gofer worker ls` 的 `projects=` 同样只列生效的、被拒收的写在行尾 `rejected=` 段，再分模式：

- **LEGACY**（worker.yaml 有 `projects:`、没有 `roots:`）：该 project 要在 worker.yaml 里也定义（`allowed_runners: [local]`）。
- **POLICY**（有 `roots:`）：project 来自 server，检查 ① server 侧该 project 的 `allowed_runners` 是否含这台 worker 的 runner 名；② worker 的 `roots` 是否覆盖该 project 的 `host_path`（不覆盖 → `path_outside_roots` 被拒）；③ worker 是否已应用策略（重连窗口内会短暂 `policy_pending`）。
- **`default` 是例外**：它每个节点各自一份，始终在该节点的工作区（`GOFER_WORKSPACE`，缺省 `~/.gofer/workspace`）执行，不经 `roots` 映射，也不会因 server 的 `host_path` 不在本机 roots 内被拒；`worker projects` 把它标成「本节点工作区」并列出实际路径。只在 server 侧 `allowed_runners` 里没有能到这台的 runner 时才不下发（那时用本机内置的 `default`，server 也不会往这台派 `default` 的 job）。
- 自检：worker 机器上 `gofer config validate worker` + `gofer project list`（列映射后的本机路径）；`gofer worker doctor` 还查连通性、agent 是否真装了、注册握手。
- 提交直接报 `project <key> is rejected on worker ...` / `项目 <key> 在 worker ... 上被拒收`：这不是 agent 白名单问题。worker 已上报该项目被拒（原因常见 `path_outside_roots`，信息里带 server 侧该 project 的 `host_path`），按上面 POLICY 的 ② 修 roots 后重投，或换一个该 worker 收的 project。server 未在提交时拦下的 dispatch，worker 侧也会报同一条（写 `on this worker`，不带 `host_path`），看 `worker show <id>` 的 `rejected:` 即可。
- worker 连不上 / Web 看不到：`worker_id` 三处没对齐（见 [worker-config.md](worker-config.md)「worker_id 三处对齐」）。

## 日志在哪

- server：`<config-dir>/run/serve.log`；worker：`<config-dir>/run/worker-<id>.log`（JSONL，轮转、敏感键脱敏）。用 `-c` 指定配置启动时，`run/` 跟随该配置所在目录。
- 后台运行（`-d`）另有 `.out.log`（如 `run/worker-<id>.out.log`），只承接 panic 和非结构化输出；worker 远程升级后新进程继续追加它。排障时与结构化 `.log` 分开看。
- 受管服务：`gofer serve logs [--lines N] [--follow]`（Linux `--journal` 读 systemd 日志）。
- hook：`<config-dir>/run/hook.log`（中继、记忆注入命中都记在这里）。
- CLI：`<config-dir>/run/client.log`（JSONL）。只记请求失败（网络错误、超时、5xx、401/403），字段有路径、状态、耗时、错误摘要，不含 token、请求体和 query；`GOFER_LOG_LEVEL=debug` 时成功请求也记。job 里的 CLI 读不到 `GOFER_CONFIG_DIR`，日志在该机器用户目录的 `~/.config/gofer/run/client.log`，要两处都看。
- server 日志按 id 查经过（`msg` 即事件名）：
  - 信件：按 `mail_id` 查 `mail.sent` / `mail.delivered` / `mail.claim_released` / `mail.held` / `mail.bounced` / `mail.expired`。信迟迟没到，按 `session` 查 `mail.wake_waiting`，`reason` 是等待原因，`earliest_wake_at` 是预计最早唤醒时间（被心跳推后时会再记一条）。
  - 会话：按 `session` 查 `session.state_changed`、`session.deliver`（投递路径与失败原因）。
  - job：按 `job_id` 查 `job.submitted` / `job.terminal` / `job.say` / `job.turn_ended` / `job.awaiting_input` / `wakeup.*`。`duration_ms` 精度到秒。
  - 慢请求：`server.http_slow`（超过 2 秒；流式、长轮询和同步提交不计）。
- 日志里不记信件正文、prompt 和回复内容；内容看信箱或 job 记录。tunnel 的建连过程事件是 DEBUG，平时只有 `tunnel.opened` / `tunnel.closed`，查建连问题时设 `GOFER_LOG_LEVEL=debug`。
- worker 日志按 `event` 字段筛：`worker.registered` / `worker.reconnecting` / `worker.policy_applied` / `worker.job_started|finished|rejected` / `worker.job_recovering|resumed` / `tunnel.*`。`worker.registered` 带 `attempts`、`downtime_ms`，`worker.disconnected` 带 `reason`、`close_code`。
- Windows 上 `-d` 后台进程有一个隐藏的控制台，它启动的子进程（含孙子进程）都不会弹出控制台窗口。

## 隧道慢 / 不通

- `gofer tunnel check -w <worker> [udp/]host:port` 先验 worker 能否建到目标的连接（UDP 通不代表设备会应答）；目标必须在 worker 的 `tunnel.allow` 白名单内。
- forward 日志默认 `<config-dir>/run/tunnels/forward-<时间>-<pid>.log`（`--log-file` / `--log-dir` 改，`--quiet` 只静默终端）。一次隧道在 forward、server、worker 三端共用同一个 `tunnel_id`，按它搜三份日志即可重建全链路。
- 判断慢在哪：看 `first_byte_ms`、`bytes_up|down`、`packets_up|down`、`close_reason`；`duration_ms / packets_up` 接近 ping RTT 说明是协议逐包往返。`GOFER_TUNNEL_TRACE=1` 逐报文记录。
- 详见 <https://github.com/inhere/gofer/blob/main/docs/runbook/tcp-tunnel.md>。
