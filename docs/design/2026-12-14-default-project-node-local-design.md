# default 项目按节点独立（设计稿）

> issue：gofer-b6ow　状态：已批（2026-12-14，两项待批均按推荐）　日期：2026-12-14

## 1. 问题

POLICY 模式下（worker 配了 `roots`），server 把可达该 worker 的项目整套下发，worker 用 `roots` 把 server 的 `host_path` 映射成本机路径，映射不到的拒收（`path_outside_roots`）。

`default` 项目也走这条路：

- server 的 `default`（声明的，或内置注入的）`host_path` 是 **server 本机**的工作区，例如 Windows 上的 `~/.gofer/workspace`；
- 只要它的 `allowed_runners` 里有能到达某 worker 的 runner，就会下发；
- worker 的 `roots` 通常不覆盖 server 的工作区，于是被拒收；
- worker 本机又按内置规则注入了自己的 `default`（指向 worker 的 `~/.gofer/workspace`），两份 `default` 同时出现在 `worker show` / `worker projects` 里，派过去的 job 行为不清楚（12-11 mac worker 实例，gofer-l1kn 已把报错改清楚，但根子没解决）。

用户 2026-12-11 定的方向：**每个节点都有 default，它们应该是独立的。**

## 2. 决定

`default`（键 `config.DefaultProjectKey`）是**节点内置项目**：派往某个节点执行时，一律用**该节点自己的工作区**，不经 `roots` 映射，也不继承 server 的 `host_path`。

| 项 | 来源 |
|---|---|
| 执行目录 | 执行节点自己的工作区：`config.WorkspaceDir("")`（`GOFER_WORKSPACE`，缺省 `~/.gofer/workspace`），启动时已自动创建 |
| 准入策略（`allowed_agents`、`allow_exec`、`allow_interactive`、`approval`、`max_concurrent_jobs`、`max_timeout_sec`、`capture_diff`、未提交改动处理） | 仍由 server 下发，worker 的 `guards` 照旧只收紧 |
| 是否下发给某 worker | 不变：`allowed_runners` 里有可达该 worker 的 runner 才下发（`projectReachesWorker`） |

理由：

- 准入是 server 的职责（谁能在 default 里跑什么 agent、能否 exec），换节点不该换规则；
- 路径是节点的事实，server 无从知道各节点的工作区在哪，`roots` 映射对 default 没有意义；
- 一个节点上永远只有一个 `default`，`worker show` 不再出现两份。

## 3. 改动

### 3.1 worker 侧（核心）

`internal/commands/worker.go` 的 `projectPolicy`（按 G021，这段投影逻辑顺带移到 worker 编排层，例如 `internal/worker` 下的 policy 投影文件；commands 只调用）：

- 对 `pp.Key == config.DefaultProjectKey`：不调 `wc.MapRoot`，`HostPath` 取 worker 本机的 `config.WorkspaceDir("")`；其余字段与普通项目同样投影；
- 下发了 `default` 时，它就是该节点唯一的 `default`：worker 侧随后的内置注入（`InjectDefaultProject`）看到已有 `default` 不再注入（现有逻辑即如此，补测试钉住）；
- 没下发 `default`（server 没让它可达该 worker）：worker 保持现状——本机注入的 `default` 只供本机 CLI 查看，server 不会往这个 worker 派 default 的 job（路由本来就只按下发的策略）。

### 3.2 server 侧

- `computePolicy` 不变（仍下发 server 的 `HostPath`，worker 对 default 忽略它）。不新增 wire 字段：判断只靠键名，新 worker + 任意 server 都成立；旧 worker 维持现状（拒收），不做兼容层（G032）。
- 派 job 到 worker 时，server 端对 default 的路径相关预检（若有用 server 本机 `host_path` 做存在性检查的地方）要跳过或改按「执行节点决定」处理；实施时用 `grep ExecPath / HostPath` 在 job 提交链路里逐处核对并列清单。
- Web 集群页 / `worker projects`：default 项的路径显示为「本节点工作区」，并显示 worker 上报的实际路径（worker 已在 applied 回报里带项目列表，按需加路径字段）。

### 3.3 文档

- `skills/gofer-usage/references/` 里 worker / roots 相关篇：说明 default 按节点独立、不经 roots；
- CHANGELOG「未发布」变更条目；
- `docs/capabilities.md` 对应行。

## 4. 测试

- `projectPolicy`：策略里有 default（host_path 为任意不在 roots 下的路径）→ 被接受，HostPath = worker 工作区，准入字段照搬、guards 收紧生效；普通项目映射与拒收行为不变。
- worker 最终配置里只有一个 `default`，且是下发版本（不是注入版本）。
- 策略里没有 default → worker 仍有注入的 default（标 injected），与现状一致。
- 端到端（容器 worker，POLICY 模式）：server 的 default 加上 worker runner，提交 `-p default --runner <worker>` 的 exec job，cwd 落在 worker 的工作区。

## 5. 不做

- 不让 default 以外的项目按节点独立（其他项目照旧经 `roots` 映射）。
- 不新增「节点内置项目」的通用配置机制；以后若有第二个这类项目再抽象。

## 6. 决定（已批）

1. 准入策略仍由 server 下发，worker guards 只收紧。
2. 把 `projectPolicy` 从 commands 移到 worker 编排层（G021；纯搬迁零行为变化，单独一个提交，先于功能改动）。
