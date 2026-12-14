# gofer 配置配方（分步，照做即可）

> 常见配置任务的可照抄步骤。字段细节见 [server-config.md](server-config.md) / [worker-config.md](worker-config.md)，命令见 [operations.md](operations.md)。
> 全部 `<占位符>`。改 server config 后 `gofer serve reload -c <config>`（或 Unix SIGHUP）生效；改 worker.yaml 后 `gofer worker reload` 或重启 worker。

## 配方 1：加一个 project 并让它能跑

**只在 server 本机跑**（最简单）：

```yaml
# server config.yaml → projects:
app-new:
  host_path: D:/projects/app-new
  container_path: /work/projects/app-new
  allowed_agents: [exec, claude]
  allowed_runners: [local]
  allow_exec: true
```

`gofer config validate server` → `gofer serve reload -c <config>` → `gofer project list --remote` 确认。也可以用 `gofer project add` 或 web Projects 页。

> 配置在数据库里（配置文件带 `config_store` 标记）时不需要改文件：`gofer project add` 经 server 写库，改完立即生效。两种模式的区别见 [server-config.md](server-config.md)「配置存储模式」。

**要派给某台 worker `builder-1`**：

- ① 上面 `allowed_runners` 加该 worker 的 runner 名：`allowed_runners: [local, builder]`。
- ② 确认该 worker：**POLICY** → 它的 `roots` 覆盖 `D:/projects/app-new`（不覆盖就加一条 root，见配方 3）；**LEGACY** → 在它的 worker.yaml 同名再定义一遍（`allowed_runners: [local]`）。
- ③ 重载 server（POLICY worker 会自动收到新 project，无需上机器）。

## 配方 2：接一台新 worker 节点

**最省事：一行安装（server 里自带的脚本）**

在要接入的机器上，以将要跑 worker 的那个普通用户（不要 root / sudo）执行：

```bash
curl -fsSL <server>/install.sh | sh             # Linux / macOS
```

```powershell
irm <server>/install.ps1 | iex                   # Windows
```

它装二进制（校验 sha256）→ `worker join`（屏幕显示配对码，管理员在 web Runners 页输入接受）→ `worker service register --start`，完事后就是一个登录即起的用户级服务。前提是 server 开了 `server.worker_enrollment.enabled`。

> 安装取的是 **server 自己那个版本**的二进制与校验值（`GET <server>/install/manifest`）：mirror 已经发布了新版本、server 还没升级的那段时间，安装会因为取不到对应版本的校验值而失败——先把 server 更新到那个版本（或等它发布）再装。以 root 运行会直接退出。

**推荐：一步接入向导（已经装了 gofer、要手工指定 id / 项目 / token 时）**

```bash
# 管理员（任意能连 server 的机器）：
gofer worker add builder-1 --labels linux --project app-new      # 输出一次性 worker token 与下一步命令
# worker 机器上：
gofer worker init --server <server-addr> --id builder-1 --token <worker token> --project app-new --yes
#   或直接用管理员 token 一步登记：--admin-token <管理员 token>（只用于本次，不写盘）
gofer worker -d                 # 后台起；停用 gofer worker stop
```

向导会向 server 要项目、推断 roots、探测 agent、写 worker.yaml、跑 doctor。

**手工配置**：同一 `worker_id`（下例 `builder-1`）三处对齐：

① server config.yaml：

```yaml
server:
  workers:
    builder-1: { token_env: GOFER_WORKER_BUILDER1_TOKEN, labels: [linux] }
runners:
  builder: { type: worker, worker_id: builder-1 }
# 要跑的 project 的 allowed_runners 加上 "builder"
```

② worker 机器：

```bash
gofer init worker               # 生成 worker.yaml 骨架(默认写到 <config-dir>/worker.yaml，gofer worker 自动发现)
# 编辑 worker.yaml: worker_id: builder-1; server_link.urls 指向 server; 加 roots(见配方 3)
export GOFER_WORKER_TOKEN=<与 server.workers.builder-1 同一 token>
gofer config validate worker    # 自检
gofer worker doctor             # 连通 / agent / 注册握手
gofer worker -d
```

③ 验证：`gofer worker ls` / `gofer worker show builder-1`，或 web Runners 页看到 builder-1 在线。

> 连不上 / 看不到 → 查三处对齐（[worker-config.md](worker-config.md)「worker_id 三处对齐」）：注册被拒 = `server.workers` 缺或 token 不符；名册看不到 = `runners` 缺。

**另一种接入：自助注册（worker 机器发起，管理员在 web 接受）**

不想在两台机器之间转手 token 时走这条：worker 机器自己申请，管理员只在 web 上核对并接受，token 由 server 直接交给发起申请的那台机器。

① server 打开总开关（默认关闭）：

```yaml
# server config.yaml
server:
  worker_enrollment:
    enabled: true      # 其余字段与默认值见 server-config.md「worker 自助注册」
```

`gofer config validate server` → `gofer serve reload -c <config>`。

② worker 机器（不需要任何 token）：

```bash
gofer worker join --server <server-addr> [--id <提议 id>] [--labels <标签>] [--roots <from>=<to>] [--start]
#   屏幕上给出配对码（形如 K7QX-M3PA）与决定截止时间（默认 2 分钟）
```

③ 管理员：web → Runners 页「待接受」区核对来源与主机信息 → 输入 worker 终端上的配对码 → 定 worker id、项目、标签 → 接受。接受后 join 自动领取 token、写 `worker.yaml` 与 `<config-dir>/.env`、跑 doctor；带 `--start` 时接着在后台启动 worker（Windows 上改为打印前台命令）。

- 配对码只在 worker 终端上显示（web 不显示），这正是防冒名的一步：以终端上的码为准。
- 输出不是终端时（装机器人的脚本经 job / 管道运行 join）不刷倒计时：只在开始等时说一次、等到结果时说一次，日志不会堆成几百行。
- 项目由接受时的人选择（发送方没有 `--project`）。
- 被拒绝 / 超时 / 被同一来源的新申请顶替 / Ctrl-C 放弃都会打印原因并非零退出，重新接入再跑一次即可。
- 接受后 worker 机器上的后续步骤（写配置、doctor）失败时 token 已在 `.env`、worker 已在 server 上登记，按提示跑 `gofer worker init --server <server-addr> --id <worker-id> --yes` 收尾。
- 接受后想常驻就 `gofer worker service register --start`（用户级：Linux systemd --user、Windows 登录任务；macOS 暂不支持，用 `gofer worker -d`）；删干净用 `gofer worker service uninstall --purge`。详见 [worker-config.md](worker-config.md)「常驻为系统服务」。
- 超过 2 分钟无人处理即过期；接受后一直没被领取（默认 60 秒）的登记会被 server 自动撤销，不会留下没人拿 token 的 worker。

## 配方 3：把一台 worker 从 LEGACY 迁到 POLICY（加 roots，可回滚）

**目标**：worker 不再本机定义 projects，改由 server 下发。**两阶段、逐台、随时可回滚**。

**① 加 roots + guards，暂留 projects**（roots 非空即进 POLICY）：

```yaml
# worker.yaml
roots:
  - { from: D:/work/x, to: <本机对应前缀> }        # 覆盖 server 下发 project 的 host_path
  # 末段不一致的加更具体 root: { from: D:/work/x/proj-a, to: <本机 proj-b> }
guards: { allow_exec: true, allow_interactive: true }   # 显式声明, 保持现有能力
# projects: 段【暂时保留】(此刻被忽略, 会告警) —— 为了能回滚
```

**🔴 路径核对表（必做，别想当然）**：对 server 下发的每个 project，逐条核对「`host_path` 经 roots 映射后」== 你要的本机目录。不一致就加更具体的 root。（`gofer config validate worker` 会校验 `to` 目录存在并提示重叠。）

**② 重启 worker 应用**（LEGACY → POLICY 需重连拿 server 的策略，不是 reload）：

```bash
gofer worker stop && gofer worker -d
gofer project list        # 确认: 列出 server 下发的 project 及【映射后本机路径】, 无被拒项
```

**③ 观察期**：projects 段仍保留 = 可安全回滚。稳定后才删 projects 段、再重启。

**回滚**（随时，配置级）：删 `roots`（或恢复备份）→ 重启 → 立刻回 LEGACY。

## 配方 4：加一个 agent

server 侧定义 + 探测（config.yaml → agents:）：

```yaml
agents:
  myagent:
    type: cli-agent
    command: myagent
    args: [run, "{{prompt}}"]        # {{prompt}}/{{cwd}}/{{job_id}}/{{result_dir}}
    interactive_args: []             # 要支持 --interactive 时写
    detect: { command: myagent, args: [--version] }
```

- 允许某 project 用它：该 project `allowed_agents` 加 `myagent`，然后重载 server。
- **在 worker 上跑**：那台机器得**本机装了** `myagent` 并在 worker.yaml `agents:` 里定义（同样的写法）——否则提交报 `unknown agent`。
- 验活：`gofer agent probe myagent -p <project>`。

## 配方 5：诊断「project / agent 不能跑」

```bash
gofer worker projects <id>        # 该 worker 实际生效的 project（被拒收的另列在 rejected:）
gofer config validate worker      # 模式? roots 对不对? to 目录在不在?（在 worker 机器上）
gofer project list                # POLICY: 当前生效 project + 映射路径
```

- **project 不在 worker**：POLICY → ① server 侧该 project `allowed_runners` 含这台的 runner？② worker `roots` 覆盖其 `host_path`？（不覆盖 = `path_outside_roots`）③ 重连窗口内会短暂 `policy_pending`。LEGACY → worker.yaml 里定义了吗？
- **`unknown agent`**：该 agent 本机没装 / 没定义 → 换已装的或装上后重载。
- **`path_outside_roots`**：加一条覆盖该 `host_path` 的 root（配方 3）。`default` 不需要：它在每个节点各自的工作区执行，不经 roots。

更多现象见 [troubleshooting.md](troubleshooting.md)。
