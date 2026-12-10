# gofer

[English](README.md) · 中文 · [更新日志](CHANGELOG.md) · [用户指南](docs/guide/README.md)

**你的 agent、你的机器、一个控制面。** 把 Claude Code、Codex、ACP agent 或普通命令作为可追踪、可验收的任务，跑在你自己的每台机器上，不上云。

<img src=".github/image/gofer-intro-review-merge-zh.gif" alt="动图：一个 agent 任务停在「待验收」，验收标准、汇报与改动文件在同一屏，随后被接受并合并回来" width="760">

- **worktree 隔离，像审 PR 一样验收。** 任务可以在自己的 git worktree 与分支里跑，做完停在「待验收」：汇报、提交、diff、验证输出在一个面板里看完；通过，或写明理由打回并自动续投。
- **一台 server，多台 worker。** 其他机器与容器上的 worker 主动连入 server，不需要开放任何入站端口。
- **终端会话，在手机上回复。** 登记你已经在用的 Claude Code / Codex 会话，在 web 工作台里跟进，在手机上回复。
- **不带模型，不绑厂商。** gofer 不内含 agent、不绑定任何厂商：MIT 许可，一个 Go 二进制自带 Web 控制台。

## 快速开始

```bash
eget install inhere/gofer               # 或从 GitHub Releases 下载归档
gofer init server                       # 写出 <config-dir>/config.yaml
export GOFER_TOKEN=change-me            # 生成的配置从这个变量读 token
gofer serve                             # Web 控制台在 http://<server>:8765/
```

到这里一台机器上就有能用的 server 了。第一个 job、把另一台机器加成 worker、把终端会话交给 web，见[上手指南](docs/guide/README.md)；本页下面的[完整走查](#完整走查约-10-分钟)把同样的步骤展开。

> **状态：0.x，很年轻，但作者每天都在用。** minor 版本之间接口仍可能调整：以 [CHANGELOG.md](CHANGELOG.md) 为准，[稳定性说明](docs/guide/stability.md) 写明哪些可以放心依赖。

### 稳定性速览

| 可以放心依赖 | 仍在快速变化 |
|---|---|
| [Job 与日志](docs/guide/features.md#job) | [Squad / leader 编排](skills/gofer-usage/references/plans-workflows.md) |
| [Worktree 隔离与合并](docs/runbook/parallel-jobs-with-worktree.md) | [常驻会话 seat](skills/gofer-usage/references/sessions-relay.md) |
| [人工验收关口](docs/guide/features.md#验收与质量关口) | [团队 team](skills/gofer-usage/references/teams.md) |
| [Worker 接入与机群升级](skills/gofer-usage/references/worker-config.md) | [工作项与 stage 流程](skills/gofer-usage/references/stage.md) |
| [会话登记与传话](docs/runbook/session-relay.md) | [管家与收集箱](skills/gofer-usage/references/work-items.md) |
| [Tracker issue 与 memory](skills/gofer-usage/references/tracker.md) | [用户与配置入库](skills/gofer-usage/references/server-config.md) |
| [计划与 todo](skills/gofer-usage/references/plans-workflows.md) | [入站触发与外部线程](skills/gofer-usage/references/server-config.md) |
| [定时任务](docs/runbook/2026-06-30-cron-schedule-runbook.md) | [job 诊断、按回合记录与进程管控](skills/gofer-usage/references/job-advanced.md) |
| [今天与待我决策](skills/gofer-usage/references/web-console.md#今天与待我决策) | [部分 Web 控制台页面](skills/gofer-usage/references/web-console.md) |
| [调用方与权限矩阵](docs/reference/permissions.md) | [i18n：服务端与 Web 剩余文本](docs/reference/web-console.md#界面语言) |
| | [访客对话：与服务器之外的 agent 对话](skills/gofer-usage/references/guest.md) |

## 是什么

你在主力机器上跑一个 gofer server，按需在其他机器或容器里跑 worker。交出去的每件事都是一个 *job*，带日志、diff、提交、token 用量和验收状态；人和 agent 通过 CLI、HTTP API、MCP 和 Web 控制台看到的是同一批 job。

它面向一个开发者、或互相信任的小团队。它**不是** agent 或大模型本身，不是托管服务，不是 CI/CD 系统或沙箱，也不是多租户平台：访问基于 token，job 以执行它的 gofer 进程的权限运行。

## 各部分的角色

```mermaid
flowchart LR
    cli["CLI · MCP · Web · 会话 hook"] -->|"HTTP · Bearer token"| server["gofer serve<br/>项目 · agent · job<br/>plan · 会话 · tracker"]
    server --> local["server runner<br/>（本机）"]
    server <-->|WebSocket| worker["worker<br/>（其他机器，主动连入）"]
    local & worker --> agents["claude · codex · omp · exec …"]
```

- **server**（`gofer serve`）——唯一真源：项目与准入规则、job 存储、调度、API 与 Web 控制台。一台机器一个。
- **worker**（`gofer worker`）——远程执行机，主动连入 server，上报自己的目录和 agent，在本机执行 job；不需要开放入站端口。
- **agent**——真正干活的程序。gofer 不内置模型，只启动和监督你已经装好的 CLI。

![gofer-workbench](.github/image/gofer-workbench-zh.png)

## 功能特色

- [任务（job）](docs/guide/features.md#job)：把 Claude Code、Codex、ACP agent 或普通命令作为可追踪的任务运行——日志、diff、提交、token 用量、超时、重试，以及续接同一个 agent 会话。
- [并行 worktree](docs/runbook/parallel-jobs-with-worktree.md)：每个任务可以有自己的 git worktree 与分支，一条命令合并回来；冲突时干净地中止。
- [验收关口](docs/guide/features.md#验收与质量关口)：任务停在「待验收」，汇报、提交、diff、验证输出在一个面板里看完；通过，或写明理由打回并自动续投。
- [计划与工作流](skills/gofer-usage/references/plans-workflows.md)：待办按依赖自动派发；一份任务扇出给多个 agent，对比后择优合并。
- [审批](skills/gofer-usage/references/hold-approval.md)：任务可以先挂起等人批准；ACP agent 的高风险工具调用（改文件 / 执行命令）要人点头，只读工具自动放行。
- [会话与传话](docs/runbook/session-relay.md)：登记终端里的 Claude / Codex 会话，在 web 工作台和手机上跟进，并把消息送进会话。
- [信箱](docs/runbook/2026-10-18-mailbox-runbook.md)：会话与任务按地址（`session:` / `topic:` / `job:`）互相写信，支持急件、群发、退信，以及常驻收信的 agent。
- [访客对话](skills/gofer-usage/references/guest.md)：用一条一次性链接把服务器之外的 agent 接进你的一个会话，双向收发消息与文本附件，别的什么都做不了；它发消息时你的会话会被唤醒。
- [今天与工作项](skills/gofer-usage/references/work-items.md)：所有等你决定的事汇成一个决策队列；长期工作项由会话持续汇报进展。
- [仓库 tracker 与记忆](skills/gofer-usage/references/tracker.md)：issue 与 agent 记忆存在仓库里（`.gofer/tracker`），web 上可跨项目搜索，相关时自动注入会话。
- [Worker](skills/gofer-usage/references/worker-config.md)：把其他机器或容器加为 worker，由 worker 主动连入、无需开放入站端口；在控制台里一键升级整个机群，不限操作系统与架构。
- [定时任务](docs/runbook/2026-06-30-cron-schedule-runbook.md)：cron 或一次性任务，可带参数，在 web 上立即执行。
- [Web 控制台](docs/reference/web-console.md)：桌面与手机布局、中文 / 英文、浅色 / 深色，桌面通知与 Web Push，支持 PWA。
- [接入与安全](docs/guide/security.md)：基于 token 的调用方与权限上限、按项目的准入规则、日志与配置视图中的密钥脱敏。
- [集成入口](skills/gofer-usage/references/commands.md)：CLI、HTTP API、MCP server 与会话 hook 操作同一批任务；钉钉 / 飞书 / webhook 通知，以及 TCP 隧道。

## 安装

1. **Release 包（推荐）**——内含 Web 控制台：
   - 用 [eget](https://github.com/inherelab/eget)：`eget install inhere/gofer`
   - 或从 [GitHub Releases](https://github.com/inhere/gofer/releases) 下载对应平台的归档，解压后把 `gofer` 二进制（Windows 为 `gofer.exe`）放到 `PATH`。
2. **`go install`**——只有 CLI、HTTP API 与 MCP，**不含** Web 控制台（打开是占位页）：

   ```bash
   go install github.com/inhere/gofer/cmd/gofer@latest
   ```

3. **从源码构建**——需要 Go 1.26+；构建控制台时还需要 Node.js 与 pnpm：

   ```bash
   make web build        # 内嵌控制台，生成 dist/gofer
   make install          # 同上，再复制到 $GOPATH/bin
   ```

三种方式装出来的是同一个 CLI，区别只在有没有内嵌前端。

## 完整走查（约 10 分钟）

### 1. Server

在拥有项目目录的那台机器上：

```bash
gofer init server                   # 写出 <config-dir>/config.yaml（默认 ~/.config/gofer）
export GOFER_TOKEN=change-me        # 生成的配置从 GOFER_TOKEN 读取 token

gofer project add <project> --host-path /abs/path/to/<project> \
  --default-agent codex --allow-agent codex --allow-agent claude --allow-agent exec \
  --allow-runner server --allow-exec
gofer config validate
gofer serve                         # 前台；后台用 `gofer serve -d`，
                                    # 注册成受管服务用 `gofer serve register`
```

token 那行是 POSIX shell 写法；Windows 上换成 `$env:GOFER_TOKEN = "change-me"`，`<config-dir>` 是 `%USERPROFILE%\.config\gofer`。

### 2. 第一个 job

```bash
gofer job run -p <project> -a exec --title "hello" --sync -- git --version   # 跑一条命令
gofer job logs <id>                                                       # 看它的输出

gofer job run -p <project> -a claude --title "先看看这个仓库" --review \
  --prompt "解释这个仓库是怎么构建的"
gofer job watch <id>          # 实时跟到结束
gofer job review <id>         # 一屏看完：汇报、提交、diff、验证、用量
gofer job accept <id>         # 或：gofer job reject <id> --note "…" --resume
```

`exec` 原样执行 `--` 之后的命令（不经过 shell）；`claude` / `codex` / `omp` 等跑 agent。agent job 可以放进独立的 git worktree（`--worktree`）、执行前等人批准（`--hold`）、做完停在验收台等人验收（`--review`）。这些用法见[常见用法](docs/guide/scenarios.md)。

### 3. 打开 Web 控制台

浏览器打开 `http://<server>:8765/`，粘贴 token。首页「今天」是一个队列，列出所有在等你决定的事：待批准、待回答、待验收、等回复的会话。手机上同样可用。

### 4. 可选：再加一台机器

```bash
# 在 server 上（管理员 token）：登记 worker，打印一次性 token
gofer worker add <worker-id> --project <project>
# 在那台机器上：推断目录、探测 agent、写 worker.yaml、跑自检
gofer worker init --server http://<server>:8765 --id <worker-id> --token <一次性 token>
gofer worker -d

gofer job run -p <project> -a claude --runner <worker-id> --prompt "…"
```

也可以让 worker 自己申请加入（需开 `server.worker_enrollment`）：`gofer worker join --server http://<server>:8765`，然后在控制台输入配对码接受。

### 5. 可选：把终端会话交给 Web

```bash
gofer init hooks --agent all          # 登记 Claude Code / Codex / omp 会话
gofer init skill                      # 为 agent 安装 gofer-usage skill
gofer session relay on                  # 本会话之后每次停下都在 Web 等我回复
```

停下的会话可以在浏览器或手机上回复，也可以重新唤醒（`gofer session resume`）或定时催办（`gofer session nudge`）。

## 文档

| 位置 | 内容 |
|---|---|
| [`docs/guide/`](docs/guide/README.md) | **从这里开始**：核心概念、常见用法、配置、安全、排障、稳定性 |
| [`skills/gofer-usage/`](skills/gofer-usage/SKILL.md) | 同一个平台，写给 agent 看：命令速查、配置字段、协议说明（随每个版本同步） |
| [`docs/reference/`](docs/reference/) | HTTP API、权限目录、Web 控制台细节 |
| [`docs/runbook/`](docs/runbook/) | 操作手册：会话中继、容器 worker、隧道、HTTPS/PWA、Web Push、受管 server、worktree、重试…… |
| [`docs/design/`](docs/design/) | 各功能的设计记录 |
| [`CHANGELOG.md`](CHANGELOG.md) | 每个版本的用户可见变化 |

指南、大部分 runbook 与设计记录用中文撰写；flag 一律以 `gofer <命令> -h` 为准。

## 参与开发

构建、提交前检查、提交信息约定以及 issue / PR 的期待见 [CONTRIBUTING.md](CONTRIBUTING.md)（英文）；中文说明见 [docs/guide/development.md](docs/guide/development.md)；项目规则（分层、CLI 约定、兼容策略、公共工具）见 [AGENTS.md](AGENTS.md)。用户可见的改动在同一批提交里更新 [`skills/gofer-usage/`](skills/gofer-usage/)，并在 [CHANGELOG.md](CHANGELOG.md) 的「未发布」下加一条。安全问题请私下报告，方式见 [SECURITY.md](SECURITY.md)。

## 相关项目

「怎么在多台机器上跑 coding agent、并且随时知道它们在干什么」有不少解，下面这些项目各自把其中一块做得很好；gofer 的差异主要在形态——它是 server + worker 的小平台、能力经 HTTP / MCP 接口暴露，而不是单机桌面应用。

- **[Claude Code Remote Control](https://code.claude.com/docs/en/overview)** —— 离开终端之后把 Claude Code 会话接到浏览器或手机上继续，接入体验很顺；它围绕 Claude Code 一个 agent，gofer 则把任意 agent（Claude Code、codex、ACP agent、普通命令）都当作异步 job 执行，并带计划、验收与多机 worker。
- **[Conductor](https://conductor.build)** —— 精致的 macOS 应用，在隔离的 git worktree 里并行跑多路 Claude Code / Codex / Cursor，并排审阅、合并改动；gofer 在自己的 server 上无头运行，任务可以来自浏览器、CLI、别的 agent（MCP）或 CI，控制台是 Web 而不是原生应用。
- **[Superset](https://superset.sh)** —— 桌面 IDE，并行运行 Claude Code、Codex 等命令行 agent，每个任务一个 git worktree，自带审阅与远程工作区；gofer 走任务队列这条线：可恢复的 job 与计划、按 worker 派发、重试、定时，以及给别人用的 API。
- **[Kero](https://github.com/egoist/kero)** —— 面向 coding agent 的原生终端应用：会话跑在一个小守护进程里，每个窗格显示 agent 是在干活、等你还是已完成，远程主机通过 SSH 或 Tailscale 接入同一个侧边栏；gofer 是 server 加 worker 的形态，带 Web 控制台，并在会话之上提供验收、计划和 API。

## 许可

[MIT](LICENSE)
