# worker.yaml 配置参考（含 roots 全场景）

> 配一台 worker 节点。字段跟操作系统无关。全部 `<占位符>`（`D:/work/x`、`/host/projects/x`、`builder-1` 等），按实际替换。
> 脚手架：`gofer worker init`（一步接入向导）；`gofer init worker` 只生成 worker.yaml 模板；也可由本机发起自助注册 `gofer worker join --server <addr>`（管理员在 web 接受后自动写好本文件与 `.env`，见 [setup-recipes.md](setup-recipes.md)）。校验：`gofer config validate worker`（按模式给判据 + 校验 roots）；`gofer worker doctor`（再查连通、agent、注册握手）。脚手架写出的注释跟随 CLI 语言（`GOFER_LANG` / 系统语言；英文环境整份英文，zh-CN 保持中文）。
> 运维命令（show / projects / reload / upgrade）见 [operations.md](operations.md)。热生效：agents / roots / guards / labels / tools / max_concurrent / 隧道白名单；`worker_id`、`server_link`、storage、`xfer_timeout_sec` 要重启。部分能力（ACP 持续会话、web 转达的常驻传话进程、读取会话记录、在线送话走 stdin、模型 / 预算 / 从旧会话分叉）需要较新的 worker；旧 worker 会被明确拒绝或降级，`gofer worker show <id>` 可看版本。

## 通过 SSH / WSL 一键接入

在 server 上登记并配置远程 worker：

```bash
gofer worker add <worker-id> --ssh <user@host> --project <project>
# Windows 主机上的 WSL 发行版
gofer worker add <worker-id> --wsl <distro> --project <project>
```

命令默认把 worker 安装到用户可写目录：Linux/macOS 为 `~/.local/bin/gofer`，Windows 为 `%LOCALAPPDATA%\gofer\bin\gofer.exe`。自升级需要在运行中可执行文件所在目录创建临时文件并原子替换；系统目录（如 `/usr/local/bin`）通常由 root 拥有，普通 worker 无法写入。worker 必须有自己的程序文件副本：若它与受管 server 共用同一个 `gofer` 可执行文件，自升级会被拒绝（`worker init` / `worker -d` 会给出警告），请单独放一份再从该副本重启 worker。

## 一行接入（server 自带安装脚本）

在要接入的机器上以**将要跑 worker 的那个普通用户**执行（不要用 root / sudo）：

```bash
# Linux / macOS
curl -fsSL <server>/install.sh | sh
```

```powershell
# Windows（PowerShell）
irm <server>/install.ps1 | iex
```

- 脚本里只有 server 地址，**没有任何 token**；它做四件事：装二进制 → `worker join --server <addr>`（屏幕显示配对码，管理员在 web Runners 页接受后写本地 token）→ `worker service register --start`（用户级常驻：Linux systemd --user、Windows 登录任务）。
- 二进制取 server 自己的版本，地址与 sha256 来自 `GET <server>/install/manifest?os=&arch=`（由 `server.update` 的 mirror / GitHub 发布物提供）；**校验值缺失或对不上就失败**，不会装未校验的二进制。
- server 地址取 `server.web_base_url`，没配则用请求的 Host（含协议）。以 root 运行会直接退出。
- **安装取 server 自己版本的校验值**：mirror 已经发了新版本、server 还没升级的那段时间，安装会因取不到对应版本的校验值被拒——先把 server 更新到那个版本再装。
- 已有现成配置的机器仍可用 `gofer worker init` / `worker add --ssh`；要重来一次先 `gofer worker service uninstall --purge`。

## 常驻为系统服务（worker service）

把本机这个 worker 登记成**用户级**系统服务，登录后自动拉起，不用守着终端：

```bash
gofer worker service register [--id <worker-id>] [--start]   # 登记（默认 id 取 worker.yaml 的 worker_id；--start 登完就起）
gofer worker service start | stop
gofer worker service status [--json]                       # 退出码同 serve status：0 在跑 / 3 未运行 / 4 有故障 / 5 未配置
gofer worker service uninstall [--purge]                   # 摘掉登记；--purge 连身份一起删
```

- **`status` 也认 `worker -d`**：没登记系统服务时，`<config-dir>/run/worker-<id>.pid` 指向活着的后台进程报 `running`/0（标 `mode: 后台进程（非托管服务）`，给 pid 与日志路径）；残留 pidfile 报 `stopped`/3 并提示已过期；两者都无才是 `unconfigured`/5。

- **平台**：Linux 是 systemd `--user` 单元（要在未登录时常驻，另需 `loginctl enable-linger <user>`）；Windows 是登录触发的计划任务，以**最低权限**运行；**macOS 暂不支持**，用 `gofer worker -d` 后台跑（由登录项 / launchd 自己拉起）。
- **不要在 root 下登记**（Linux 直接拒绝）：登记属于某个登录用户，root 的 systemd 实例做出来的单元没人能起——要跑 worker 的那个用户自己执行。Windows 不拒绝管理员身份，但任务仍以最低权限跑。
- **只服务这一份文件**：登记管的就是 `<config-dir>/worker.yaml`（所以这组命令没有 `--worker-config`）；一个配置目录一个 worker。
- **`--purge` 删什么**：不写时只摘服务登记（配置与 token 留着，还能用 `start` 或前台跑）；写了额外删除 worker.yaml、`.env` 里的 `GOFER_WORKER_TOKEN` 一行与运行时文件 `run/worker-<id>.*`。用于「这台机器不再接入」。
- **`worker stop` 不是它**：`gofer worker stop [<id>]` 停的是 daemon 模式（`-d`）起的后台进程，注册成服务后要停服务用 `worker service stop`。
- 回退到不认识 `worker service` 的旧版本前先 `gofer worker service uninstall`（否则旧版本管不了这个登记）。


## 目录

- [一行接入（server 自带安装脚本）](#一行接入server-自带安装脚本)
- [常驻为系统服务（worker service）](#常驻为系统服务worker-service)
- [结构总览](#结构总览)
- [模式：LEGACY vs POLICY](#模式legacy-vs-policy)
- [roots（POLICY 核心）](#rootspolicy-核心)
- [guards（本地收紧）](#guards本地收紧)
- [tools（本机可用工具）](#tools本机可用工具)
- [worker_id 三处对齐](#worker_id-三处对齐)
- [agents（本机 agent 定义）](#agents本机-agent-定义)
- [projects（仅 LEGACY）](#projects仅-legacy)
- [log / storage（可选）](#log--storage可选)
- [容器 worker](#容器-worker)
- [常见坑](#常见坑)

## 结构总览

```yaml
worker_id: builder-1                      # ★ 必须与 server 对齐(见「worker_id 三处对齐」)
server_link:
  urls: [ws://<server-host>:8765/v1/workers/connect]   # 连哪个 server(容器里写宿主 IP)
  token_env: GOFER_WORKER_TOKEN           # token 从 env 读, 不写进文件
labels: [linux, gpu]                      # 展示 / 按标签选 worker
max_concurrent: 4                         # 本机同时在跑上限（满了 server 侧排队，见下）
# xfer_timeout_sec: 600                   # 文件传输单次超时

# —— 二选一决定模式 ——
roots: [...]                              # 有 roots ⇒ POLICY(server 下发 project)
projects: {...}                           # 无 roots + 有 projects ⇒ LEGACY(本机定义)

guards: {...}                             # 本地能力收紧(可选)
agents: {...}                             # 本机 agent 定义（可写 extends: builtin / "builtin:<模板>" / <另一个 agent>，只列差异）
tools: [...]                              # 本机装了哪些外部工具(写进 agent job 的 prompt)
tunnel: { allow: [...], max_conns: 8 }   # 隧道目标白名单：host:port / CIDR:端口列表或区间 / udp/ 前缀；
                                          # 多网段建议按「网段:端口」写，不写「网段:*」；SOCKS 访问网页时 max_conns 调到 32+
storage: {...}                            # 结果落盘(可选)
```

- **满载时排队，不失败**：派发到这台 worker 的 job 数超过 `max_concurrent` 时，server 不会把多出来的 job 判失败：job 保持 `queued`，时间线上记一条 `job.waiting_worker`（带 worker id 与当时的 `in_flight` / `max`），worker 空出名额（某个 job 结束、升了 `max_concurrent`、重连回来）后按**提交顺序**派发。排队时间**不计入 job 自己的超时**（超时从 worker 报 `started` 才算起）。排队上限是 server 侧的 `server.worker_queue_max_wait_sec`（默认 1800 秒，0 = 不限），超时才失败并写明「一直在满载」；worker 断线 / 下线的排队 job 立即按 `worker offline` 失败。`gofer worker show <id>` / Runners 页的 in-flight 数就是这里用的计数。

## 模式：LEGACY vs POLICY

| 模式 | worker.yaml | project 来源 |
|---|---|---|
| **LEGACY** | 有 `projects:`、**无** `roots:` | worker **本机这份文件** |
| **POLICY** | 有 `roots:` | **server 下发**（本机 `projects:` 被忽略，有则告警） |
| EMPTY | 两者都无 | 无（doctor 判 FAIL） |

🔴 **全有或全无**：POLICY 下 project 集合**完全**由 server 下发（完整替换，**不与本地 projects 合并**）。一台 worker 要么整台 LEGACY、要么整台 POLICY。想让某 project 只在某台跑，用下面的场景 E（server 侧指定），不是在 worker.yaml 保留它。

## roots（POLICY 核心）

`roots` = 把 **server 下发的逻辑路径** 映射到 **本机真实路径** 的前缀规则表。

- `from` = **server 眼里的路径**（server config 里该 project 的 `host_path` 前缀）。
- `to` = **这台机器上的真实路径**。可写 `~` / `~/…`（Windows 也可 `~\…`）：加载时展开成家目录，`~user` 不支持（原样保留）。配置文件里保留原写法，只在内存展开。
- project 的本机目录 = 用**最长命中**的 root 把 `from` 前缀换成 `to`。

```text
host_path = D:/work/x/my-service   +   root {from: D:/work/x, to: /host/projects/x}
⟶ 本机目录 = /host/projects/x/my-service
```

### 配置场景速查

| 场景 | 何时 | roots |
|---|---|---|
| **A 恒等** | worker 与 server 同机 / 同布局 | `{from: D:/work/x, to: D:/work/x}` |
| **B 跨盘 / 跨路径** | 项目在别的盘 / 目录 | `{from: D:/work/x, to: E:/projects}` |
| **C Linux / 容器** | server 逻辑是 Windows 风格、worker 是 Linux | `{from: D:/work/x, to: /host/projects/x}` |
| **D 末段不一致** | project 末段名与本机不同 | 通配根 + 更长 `from` 的例外（见下） |
| **E worker 独有** | 某 project 只此机跑 | server 侧 `allowed_runners: [本机 runner]` + 本机对应 root |
| **F 纯本地** | project 不想上 server | 别加 roots，保持 LEGACY |

**场景 D（更具体的 root 覆盖）**：

```yaml
roots:
  - { from: D:/work/x,        to: /host/projects/x }        # 通配根
  - { from: D:/work/x/proj-a, to: /host/projects/proj-b }   # 例外: from 更长 → 命中它(子路径一起映射)
```

**场景 E（worker 独有）**：server 定义 project + `allowed_runners: [w-a]` 只推给 w-a；w-a 的 worker.yaml 加覆盖其 `host_path` 的 root（逻辑路径可直接用本机真实路径 → 恒等）。

> ⚠️ 恒等（`from == to`）**也必须写**——roots 是进 POLICY 的开关，且 host_path 要过映射校验。

### 映射规则

1. **最长 `from` 优先**（场景 D 靠它）。
2. **边界对齐**：`/a/b` 不匹配 `/a/bc`。
3. **归一化**：`\` → `/`、去尾斜杠；Windows 盘符大小写不敏感，Linux 敏感。
4. **不许逃出**：`..` / symlink 逃出 `to` 一律拒。
5. **映射不到 = 拒**：该 project 被拒（`path_outside_roots`），不进配置（绝不落到进程当前目录）。被拒的 project 上报给 server，`gofer worker show` / `worker projects` 的 `rejected:` 段可查；派往它的 job 在提交时就被拒并说明原因（见 [troubleshooting.md](troubleshooting.md)「project 不在 worker 上」）。
6. **`to` 必须是本机存在的目录**：`gofer worker doctor` / `gofer config validate worker` 都会验，`gofer worker init` 向导里改路径时当场重问（不存在最多重输 3 次，之后报错让你改用 `--roots from=to`）。
7. **`default` 不走 roots**：`default` 是**每个节点自己的项目**——派到哪个节点就在**该节点的工作区**（`GOFER_WORKSPACE`，缺省 `~/.gofer/workspace`，启动时自动建）执行，server 下发的 `host_path`（那是 server 本机的路径）被忽略，因此也不会因「不在 roots 内」被拒。准入（`allowed_agents`、`allow_exec`、`allow_interactive`、`approval`、并发 / 超时上限、未提交改动处理）仍由 server 下发，本机 `guards` 只能收紧。一个节点上永远只有一个 `default`（server 下发了就用下发的，没下发才用本机内置的那个）。`gofer worker projects` 会把它标成「本节点工作区」并列出实际路径。

### roots 是「能力」、只在本机配

加 root = 扩大该机可执行范围，**故意**要求机器访问权、不能远程改。worker = 能力提供方（roots / guards）；server = 策略权威（谁派给谁、允许哪些 agent）。所以把 project 加到已有 root 下 = server 改一行 + 重载，worker 零改动。

## guards（本地收紧）

```yaml
guards:
  allow_exec: true          # false = 本机拒所有 exec job
  allow_interactive: true   # false = 本机拒所有 pty / 交互 job
```

- 缺省（字段未写）= 不额外收紧；迁移时建议显式声明（doctor 未设会 WARN）。
- 只减不增：server 说 `allow_exec: false`，guards 写 `true` 也没用。

## tools（本机可用工具）

告诉跑在这台机器上的 agent「这里装了什么」，省得它 `which` 乱试：

```yaml
tools:
  - name: ffmpeg                     # 必填，agent 看到的名字；[A-Za-z0-9._-]，≤64，不区分大小写不可重名
    desc: 音视频转码，支持硬件编码     # 可选，一句话用途 / 注意事项，≤200 字符
  - name: <tool>
    bin: /opt/<tool>/bin/<tool>      # 可选，可执行文件名或绝对路径，缺省 = name
```

- 派到本机的 agent job，prompt 里规则段、技能清单之后会多一段「本机可用工具」，并注明 worker id；exec job、续接（resume）、`--no-rules` 的 job 不加。
- 只是说明：不改 PATH、不代调用、**不参与调度**（选机器仍用 labels / projects）。
- 最多 50 条、清单总长 ≤ 4 KiB，超了加载报错并点出最长的几条。
- `bin` 在本机找不到时 `gofer config validate worker` / `gofer worker doctor` 只 WARN。
- 上报给 server：`gofer worker show <id>`（`-v` 带说明）、web Runners 卡片、`GET /v1/runners` 可见。
- job 进程环境另有 `GOFER_WORKER_ID=<worker_id>`，脚本可据此知道自己跑在哪台 worker。

### MCP server 的凭据

server 的 MCP 注册表（`mcp_servers`，见 [server-config.md](server-config.md#mcp-注册表)）绑定到派给本 worker 的 job 时，server 只发来声明和**环境变量名**，值由本 worker 进程的环境提供；缺了 job 会被拒并写明变量名。在 worker 机器上 `gofer agent mcp ls --here` 查哪些变量还没设置，`gofer agent mcp test <名字>` 实测能否启动。本机 agent 定义决定注入方式（`mcp_format`，内置 claude / codex 已带）。

## worker_id 三处对齐

一个 worker 真正连上并可派发，**同一个 `worker_id`** 必须三处一致：

1. **server** 的 `server.workers` 段的 **KEY**（并配 token）。
2. **worker** 的 `worker_id`（本文件）。
3. **server** 的 `runners.<name>.worker_id`（名册 / 派发用）。

且 worker 端 token（`token_env` 解析出的）必须 = server 侧该 worker 绑定的 token。

- 缺 `server.workers` 段 → 注册被拒（日志 `worker_id not bound to this token`）。
- 缺 `runners` 段 → 连上了但 web Runners 看不到、不能被 `--runner <name>` 派发。
- `server` / `local` 是保留名，不能用作 `worker_id`。

## agents（本机 agent 定义）

POLICY 下允许哪些 agent 由 server 下发，但 **agent 怎么执行**由本机 `agents:` 定义（加上内置模板的探测）：

```yaml
agents:
  claude:
    type: cli-agent
    command: claude
    args: ["-p", "--output-format", "stream-json", "--verbose", "{{prompt}}"]  # {{prompt}}/{{cwd}}/{{job_id}}/{{result_dir}}
    output_format: ndjson    # 按事件流读：stdout=最终答复、stderr=过程事件，job 才有用量、才能设预算；内置 claude 模板已默认如此
    interactive_args: []     # 同一个 claude 也能 pty 交互(job run -a claude --interactive，空 = 裸 TUI)
  # exec 是内置, 无需定义
```

- server 白名单里有、但本机没定义 / 没装的 agent（如容器没装 codex）→ 提交时报 `unknown agent`。
- 字段与 server 端 agent 定义相同，见 [server-config.md](server-config.md)「agents」。

## projects（仅 LEGACY）

LEGACY 模式的本机 project 定义（POLICY 下被忽略）：

```yaml
projects:
  app-a:
    host_path: /host/projects/app-a   # 本机执行目录(worker 视角)
    allowed_agents: [exec, claude]
    allow_interactive: true            # pty / 交互 job 的项目开关
    allowed_runners: [local]           # worker 内部用 local 真执行
    allow_exec: true
    default_agent: exec
```

## log / storage（可选）

- 日志：默认 `<config-dir>/run/worker-<worker_id>.log`（JSONL，按 `max_size_mb` / `max_age_days` / `max_backups` 轮转，敏感键脱敏）；`log.file` / `log.dir` 显式指定时打不开即启动失败。`-d` 后台模式另有 `run/worker-<id>.out.log` 承接 panic 等非结构化输出。排障时按 `event` 字段筛，见 [troubleshooting.md](troubleshooting.md)「日志在哪」。

```yaml
storage:
  default_exchange_subdir: tmp      # 交换目录默认 tmp；留空也会使用此默认
  # default_result_subdir: gofer    # 显式设置时结果沿用旧布局 <项目>/tmp/gofer
  # 未设置结果子目录时，默认结果目录为 <项目根>/.gofer/jobs/<job-id>；显式
  # storage.root / 项目 exchange_subdir / result_subdir 不受影响。
  # root: <某挂载路径>              # 设了则结果落 <root>/<project>/<job>, 容器只能经 HTTP 取回
```

## 容器 worker

容器里跑 worker（Linux 复核、让容器里的会话能被 web 送话）时有三处与主机不同：

```yaml
server_link:
  urls: [ws://<server-ip>:8765/v1/workers/connect]   # ★ 宿主 IP；Linux 容器可能解析不了 host.docker.internal
roots:
  - { from: D:/work/x, to: /d/work/x }               # bind mount 的整段前缀映射；to 必须存在且可读
```

- `.env`（与 worker.yaml 同目录）：`GOFER_WORKER_TOKEN`（worker 连 server）、`GOFER_SERVER_ADDR`（容器里 CLI / hook 连 server）、`GOFER_HOOK_RUNNER=<worker_id>`（会话登记到本 worker，web 才能送话到容器里的 tmux pane；缺了报 `no_runner`）。会话要在 `tmux new -A -s claude` 里起才有 pane。
- **预装 ACP 适配器**（可选但强烈建议）：容器里 `npm i -g @agentclientprotocol/claude-agent-acp`。PATH 上有 `claude-agent-acp` 时内置 `claude-acp` 模板直接启动它，不经过 `npx -y` 的首次下载——这是会话「几秒就绪」与「先等一次下载」的区别；没装就照旧回落，不影响可用性。
- **时区**：容器里设 `TZ=<时区>`（如 `TZ=Asia/Shanghai`），否则 job 日志、会话时间与主机差几小时。
- 自检：`gofer worker doctor`（`--json` / `--timeout 5s` / `--connect=false`）；本机已有该 worker 在跑时会跳过注册探测（探测会顶掉在跑的连接）。
- 完整操作手册见 <https://github.com/inhere/gofer/blob/main/docs/runbook/container-worker.md>。

## 常见坑

| 坑 | 现象 | 处理 |
|---|---|---|
| 忘写恒等 root | 以为进了 POLICY，其实 roots 空 → 仍 LEGACY | 恒等也要写 `{from: X, to: X}` |
| `from` / `to` 写反 | project 全被拒 / 映射到怪路径 | `from` = server 逻辑路径、`to` = 本机 |
| 独有 project 想混本地 | 加了 roots 又想留某本地 project | 不行（全有或全无）→ 场景 E 上 server |
| worker_id 没三处对齐 | 注册被拒 / web 看不到 | 见「worker_id 三处对齐」 |
| Linux worker 的 host_path 写成 Windows 路径 | LEGACY 遗留，job 落到错误目录 | 迁到 roots 顺带修 |
| 两个进程用了同一个 `worker_id` | 反复互顶，job 时断时续；`worker show` 有 `last_replaced`、worker 日志有 `worker.replaced` | 只留一个进程或给其中一台换 id，见 [operations.md](operations.md)「同一 worker_id 的两个进程互顶」 |
| worker 版本落后于 server | 需要较新协议的功能（如 `--permission-tier` 需协议 v31）提交时被拒 | 能力是按协议版本逐项开口的，不是全有全无：升 worker 后再提交，见 [operations.md](operations.md)「远程升级 worker」 |

---

- LEGACY → POLICY 迁移（含回滚 + 路径核对表）见 [setup-recipes.md](setup-recipes.md)「配方 3」。
- server 侧怎么配 project / runner 让它能派到本 worker 见 [server-config.md](server-config.md)。
