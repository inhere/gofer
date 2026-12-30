# gofer 能力清单

> 一句话定位：把 codex / claude 等 agent 与普通命令桥接成可追踪、可验收的异步任务（job）的控制平面，提供 CLI / HTTP / MCP / Web 四种入口；自身不内置模型。
>
> **适用版本：截至 v0.235.0**（CHANGELOG 最新已发布版本，2026-12-16）。

## 维护说明

- 每次发版对照 [CHANGELOG.md](../CHANGELOG.md) 更新本文：新增能力加条目，行为变更改描述，被移除的能力删条目。
- 稳定程度以 README「稳定性速览」与 [docs/guide/stability.md](guide/stability.md) 为准；它们变化时同步更新本文各行的「稳定程度」。
- 已发布能力写在「开发中」之前的各板块；尚未发布的只放「开发中」一节，发版后再迁入对应板块。
- 命令的完整 flag 以 `gofer <cmd> -h` 为准；本文只列入口名称与文档去向。
- 文中路径均相对本文件所在的 `docs/` 目录，或以 `skills/`、`internal/` 开头的仓库根相对路径。

稳定程度含义：**稳定** = README 稳定性速览列为可依赖；**变化中** = 速览列为仍在快速变化或 stability.md 标为实验性 / 默认关闭；**实验** = 明确标注实验；**新** = 已合入、本文发版后新增（发版时按上面「维护说明」改回正常档位，并更新文首适用版本）。速览未覆盖的子项标「未标注」。

## 整体

### 运行模式

| 模式 | 启动 | 作用 |
|---|---|---|
| server | `gofer serve`（`-d` 后台；`serve register` 注册为受管服务） | 唯一的策略与数据权威：项目与准入规则、job 存储、调度、API、Web 控制台 |
| worker | `gofer worker`（`worker init` / `worker join` 接入） | 远程执行机，主动连入 server（WebSocket），无需开入站端口 |
| client | `gofer init client`（生成 `.env`，`GOFER_RUN_MODE=client`） | 纯命令行节点，所有命令转发给 server |

### 入口

| 入口 | 说明 | 文档 |
|---|---|---|
| CLI | `gofer <group> <cmd>`，顶级命令分组见命令参考 | [skills/gofer-usage/references/commands.md](../skills/gofer-usage/references/commands.md) |
| HTTP | `/v1/*`，Bearer token 鉴权 | [reference/http-api.md](reference/http-api.md)；直接调用：`gofer tool api` |
| MCP | `gofer mcp`（stdio），工具名均以 `gofer_` 开头 | commands.md「mcp」一节 |
| Web | `serve` 内嵌 SPA（默认 `:8765`），release 包自带，`go install` 版为占位页 | [reference/web-console.md](reference/web-console.md) |

### 数据存放

| 数据 | 位置 | 说明 |
|---|---|---|
| job / plan / 会话 / 信件 / 工作项 / 设置 / 授权 | server 的数据库（jobstore） | 由 server 管理；`gofer settings`、`gofer auth` 等经 HTTP 读写 |
| issue / memory | 仓库内 `.gofer/tracker/*.jsonl`（tracker） | 随代码提交；用 `gofer repo status --changed` 看变化，不要直接 diff jsonl |
| 配置 | `<config-dir>/config.yaml`（server）、`worker.yaml`（worker）、`.env`（client） | 默认目录 `~/.config/gofer`；server 配置条目可以存数据库，见「配置存储模式」 |

## 任务执行（job）

| 子项 | 说明 | 主要入口 | 稳定程度 | 文档 |
|---|---|---|---|---|
| 提交与生命周期 | 提交命令或 agent 任务，状态机、日志、diff 与提交采集、用量成本、取消 / 重跑。未显式配置存储路径时，job 结果默认写入项目根 `.gofer/jobs/<job-id>`（由 gofer 维护的 `.gofer/.gitignore` 忽略），已有 job 不迁移 | CLI `job run`（`add`）/ `logs` / `show` / `watch` / `list` / `cancel` / `rerun` / `set`；HTTP `/v1/jobs`；MCP `gofer_run_job` / `gofer_get_job` / `gofer_list_jobs` / `gofer_tail_log` / `gofer_cancel_job`；Web「任务」 | 稳定 | [../skills/gofer-usage/SKILL.md](../skills/gofer-usage/SKILL.md)、[guide/en/features.md](guide/en/features.md#job) |
| 记录按回合查看 | 长 job 的记录按回合读：默认概要，可看指定几轮的全文、首尾 N 行、字面搜索与导出到本地文件；来源是执行时写的逐回合记录与 ACP 结构化记录（含远程 worker 上的 ACP job），其他 agent 回退为整份 stdout；多回合 job 的 `job show` / `job logs` 末尾提回合数 | CLI `job transcript <id>`（`--turns A-B` / `--head` / `--tail` / `--search` / `--cursor` / `--out`）；HTTP `GET /v1/jobs/{id}/transcript`；MCP `gofer_get_job_transcript` | 变化中（v0.214.0） | job-advanced.md「按回合读长 job 的记录」 |
| agent 类型 | 三类：cli（claude / codex 等）、acp、exec（运行 `--` 之后的 argv，不经 shell）；按项目 `allowed_agents` 准入 | CLI `agent list` / `show` / `detect` / `status` / `probe`；MCP `gofer_list_agents` | 稳定 | [../skills/gofer-usage/references/server-config.md](../skills/gofer-usage/references/server-config.md) |
| runner | 在 server 本机（`--runner server`，`local` 同义）或某台 worker 上执行 | CLI `job run --runner <id>`；`worker ls` | 稳定 | [../skills/gofer-usage/SKILL.md](../skills/gofer-usage/SKILL.md) |
| 同步 / 异步与超时 | `--sync` 等待终态，长任务异步 + `watch`；`--timeout` 受上限截断，`--strict-timeout` | CLI `job run --sync --wait-timeout --timeout` | 稳定 | [../skills/gofer-usage/references/job-advanced.md](../skills/gofer-usage/references/job-advanced.md) |
| worktree 隔离与交付 | `--worktree` 在独立 git worktree 与分支中运行；合并 / 推分支 / 开 PR 三种交付；目录锁；同一 checkout 改不同目录时可用 `--scope` 收窄目录锁，scope 不相交即可并行。默认位置为 `<git 顶层>/.worktrees/<name>`（未给 name 时为 job id），并写入仓库本地 `info/exclude`；显式 `worktree.dir` 不变，旧位置的 worktree 仍可列出、合并与清理；登记的目录还在但已不是该分支的 checkout 时按「已失效」说明（`state: "gone"`），不再当作 checkout 读 git 状态（v0.214.0） | CLI `job run --worktree`、`job run --scope`、`job worktree ls\|merge\|rm`、`job deliver`；Web 任务详情 | 稳定（worktree 与合并）；交付 push / PR 见 stability.md 实验性说明 | [runbook/parallel-jobs-with-worktree.md](runbook/parallel-jobs-with-worktree.md) |
| 只读 job | 只读审查模式 | CLI `job run --read-only` | 未标注 | job-advanced.md「只读 job」 |
| 只读参考目录 | 给 job 挂只读参考目录，提交时做路径与符号链接范围校验（v0.203.0 新增） | CLI `job run --read-dir`；项目 `read_dirs`；计划待办目录字段 | 未标注（较新） | job-advanced.md「只读参考目录」 |
| 续接 | 中断后续跑同一 agent 会话；继承旧会话开新会话；运行中追加需求；worktree 已失效时续跑（含自动续跑、待办接续、故障转移与重试）被拒绝、不回落主 checkout，`job rerun` 续跑类 job 沿用其 worktree（v0.214.0）；自动续跑与故障转移的任务书带「中断现场」行，指出上一轮停在哪个未完成的工具调用（ACP job，v0.230.0） | CLI `job resume`、`job run --from-session`；`job follow-up` 相关命令；MCP `gofer_job_follow_up` | 稳定 | job-advanced.md「中断后续跑」「继承旧会话」 |
| ACP 持续会话 | `--session` 持续对话，下一轮 `job say`、结束 `job end`；结束后可在 Web 找到并接着对话（会话页 ACP 页签按会话列出，进工作台回看与续接，v0.213.0）；worker 进程重启（含升级）后用原 job id 接回，serve 重启时停在提问上的会话接回到等待输入、旧提问记为已失效（v0.216.0） | CLI `job say` / `job end`；MCP `gofer_job_say` / `gofer_job_end`；Web 会话页 ACP 页签、工作台 | 未标注 | job-advanced.md「ACP 持续会话」 |
| 托管常驻会话 | `--hosted` 的持续会话不因空闲结束、没有最长时限，只在 `job end` 或出错时结束；需要协议 ≥ v32 的 worker | CLI `job run --session --hosted`；HTTP / MCP 字段 `hosted`；Web 新建会话「托管」、job 详情与工作台线程「托管」标记 | 实验（v0.216.0） | job-advanced.md「ACP 持续会话」 |
| 常驻会话（seat） | 给长期会话一个稳定身份：名字、用途、章程（charter）、当前绑定的会话与历史；章程在每次 SessionStart 注入，新会话坐上去时注入一次续接告知；`seat open` 打印回到该会话的命令（不带 job 全局参数、写明执行机器），已结束的 ACP seat 可重启；附流程约定章程模板；ACP job 失败结束时状态为「失败」；把在跑的 ACP job 绑进 seat 时补送一次章程，坐着的 job 被删除后 seat 回到空位；`GET /v1/seats/{id}/history` 给绑定与章程历史；Web 工作台侧栏「常驻会话」名册（按项目分组、实时状态点、在终端继续 / 打开线程 / 编辑 / 归档），会话行可「设为常驻」，`?seat=<id>` 直接定位名册里那一行；名册行显示当前流程步 | CLI `seat ls\|add\|show\|set\|rm\|bind\|unbind\|open`；HTTP `/v1/seats*`；Web 工作台名册 | 实验（v0.217.0，名册 v0.218.0，定位 v0.219.0，流程步 v0.220.0） | sessions-relay.md「常驻会话（seat）」 |
| 交互 pty | agent 以交互 pty 方式启动，可在 Web 附着终端 | CLI `job run --interactive`（以 `--help` 为准）；Web 工作台 | 未标注 | job-advanced.md「agent 的两种启动方式与交互 pty job」 |
| 人工验收（needs_review） | `--review` 使 job 停在待验收，一屏看汇报、验收标准、提交、diff、越界文件、发现；通过或打回（可自动续跑） | CLI `job review` / `accept` / `reject --note [--resume]` / `findings [--create-issues]`；Web「待验收」`/review` | 稳定 | [guide/en/features.md](guide/en/features.md#review-and-quality-gates) |
| 验收标准与范围 | `--acceptance` / `--scope` 注入验收标准与交付约定；独占 job 的目录锁会由 `--scope` 收窄，汇报按约定回写发现与经验 | CLI `job run --acceptance --scope` | 稳定 | job-advanced.md「人工验收、验收标准与改动范围」 |
| verify | `--verify` 在 job 结束后跑校验命令，结果进入验收面板 | CLI `job run --verify`；`workflow init verify` | 稳定 | job-advanced.md；[design/2026-10-21-verify-and-release-templates-design.md](design/2026-10-21-verify-and-release-templates-design.md) |
| 待批 job（hold） | `--hold` 提交后等人批准才执行，agent 自己不可批准；待批与已决（批准 / 拒绝 / 过期 / 撤回）的审批记录可列出（v0.213.0） | CLI `job run --hold --hold-reason`、`job approve` / `reject`、`job list --hold pending\|decided\|any`；Web 任务详情「等你批准」、审批页 `/approvals` | 稳定 | [../skills/gofer-usage/references/hold-approval.md](../skills/gofer-usage/references/hold-approval.md) |
| 工具调用审批 | ACP agent 的 edit / execute 等调用等人批准，只读工具放行 | CLI `job interactions` / `job answer`；MCP `gofer_get_interactions` / `gofer_answer_interaction`；Web 今天 | 未标注 | job-advanced.md「工具调用审批」；[runbook/2026-07-02-web-interaction-answer-runbook.md](runbook/2026-07-02-web-interaction-answer-runbook.md) |
| 任务书模板 | `-t` / `--var` 渲染模板，项目级或全局 | CLI `template ls` / `template show`、`job run -t` | 未标注 | job-advanced.md「任务书模板」 |
| 预算、故障转移与重试 | 预算熔断、停滞看门狗、供应商故障转移（继承源 job 的 worktree，被跳过的候选记 `job.fallback_skipped` 事件，v0.214.0）、`--retry` 重试链 | CLI `job retry ls\|cancel`、`agent status` | 未标注 | [runbook/2026-09-22-job-retry-runbook.md](runbook/2026-09-22-job-retry-runbook.md) |
| 结束通知提交会话 | 长 job 结束时经传话人通知提交方；`--notify-session <job-id>` 把结果作为自己某个进行中 ACP 会话的下一轮送达（v0.216.0） | CLI `job run --notify` / `--notify-session`；Web 新建任务「完成后通知」 | 未标注 | job-advanced.md「job 结束时通知提交会话」 |
| 评论 | 在 job 上留痕；人的评论中 `@agent` 会真的派出 job | CLI `job comment` / `job comments`；MCP `gofer_comment` / `gofer_list_comments` | 未标注 | [runbook/2026-09-23-comments-runbook.md](runbook/2026-09-23-comments-runbook.md) |
| 凭据与 job 环境 | job 用仅作用于本 job 的凭据，默认清洗父环境中的 token | 配置 `job_env_denylist` / `job_env_allow` | 未标注 | [../skills/gofer-usage/references/operations.md](../skills/gofer-usage/references/operations.md)「job 的环境清洗」；[runbook/2026-09-23-job-credentials-runbook.md](runbook/2026-09-23-job-credentials-runbook.md) |
| 交付核验 | 启用 `server.delivery_check` 后，job 正常结束且 `--verify` 未失败时，由只读、无工具的核验 agent 对照要求判定；要求来自 `--check-prompt`、prompt 中独占一行的 `<delivery-check>…</delivery-check>` 块、`--acceptance`；不合格按条目自动续接（`max_auto_resumes` 默认 2），用完停在 `needs_review`；核验 agent 出错则保持原状态并记 `check_error`。结论写入 job 评论与事件 `job.delivery_check.*`，`job show` 显示结果；HTTP / MCP / 任务书模板 / 计划待办均可携带要求。默认关闭 | CLI `job run --check-prompt`、`plan add-todo` / `set-todo --check-prompt`；配置 `server.delivery_check` | 实验（v0.204.0 新增，默认关闭） | [job-advanced.md](../skills/gofer-usage/references/job-advanced.md)、[design/2026-10-30-job-check-agent-design.md](design/2026-10-30-job-check-agent-design.md) |
| job 预览 | 启用 `server.preview` 后，为运行中的 job（server 本机或协议 ≥ v29 的 worker）申请短期端口租约；预览端口只反向代理到 `127.0.0.1:<port>`，支持 HTTP / WebSocket；首次访问用一次性 token 换只对该预览有效的 cookie，转发时剥掉 gofer 自己的凭据；租约到期、撤销或 job 终态自动关闭，server 重启关闭遗留租约。旧协议 worker 返回 409 提示升级。默认关闭 | CLI `job preview open\|ls\|close\|renew`；HTTP；MCP `gofer_job_preview_*`；Web 任务详情「预览」；配置 `server.preview` | 实验（v0.204.0 新增，v0.207.0 支持 worker 与 Web / MCP；默认关闭） | [server-config.md](../skills/gofer-usage/references/server-config.md)、[design/2026-10-28-job-preview-design.md](design/2026-10-28-job-preview-design.md) |
| 自报终态 | job 里的 agent 用 MCP 工具 `gofer_submit_result`（没有 gofer MCP 时用 `gofer job result`）报一次结论（pass / rework / fail / human、理由、需人处理、发现）；只有本 job 的凭据能写，每 job 一次；不改变 job 自身状态，但计划链按它判定 todo（fail 置计划 blocked，human / rework 出「等我」卡 `todo_self_report`），计划 todo 的 job 缺结论时续会话补问一次（v0.226.0）；被停滞检测中止但已有新提交的 job 先续一轮确认结论再决定是否续做（v0.227.0） | MCP `gofer_submit_result`；CLI `job result`；HTTP `POST /v1/jobs/{id}/result`；CLI `job show`（`reported:`）；Web 任务详情「自报终态」 | 实验（v0.215.0） | job-advanced.md |
| job 诊断 | 一句话回答 job 为何结束：终止原因枚举（含 `interrupted` = 被 gofer 重启中断）、续跑链与最早出错的 job、排队 / 开始 / 末输出 / 结束时间线、证据 / 未知 / 下一步 | CLI `job diagnose <id> [--json]`；HTTP `GET /v1/jobs/{id}/diagnosis`；Web 任务详情「诊断」 | 变化中（v0.215.0） | job-advanced.md、troubleshooting.md |
| job 进程管控与脱离 | job 起的进程默认随 job 结束（超时 / 取消时整树结束，Windows 上正常结束也结束，经 Git Bash 启动的也不例外）；`--allow-detach` 让非交互 job 起的后台服务活过 job 结束 / 超时 / 取消（不跟踪、不到期，须自行重定向输出与停止；不能与 worktree 组合；worker 需协议 v34） | CLI `job run --allow-detach`；HTTP / MCP / 任务文件 `allow_detach`；Web 任务详情「允许脱离」 | 新增（v0.231.0） | job-advanced.md、[design/2026-12-08-job-allow-detach-design.md](design/2026-12-08-job-allow-detach-design.md) |

## 编排（plan / workflow / schedule）

| 子项 | 说明 | 主要入口 | 稳定程度 | 文档 |
|---|---|---|---|---|
| plan 与 todo | 计划与待办；todo 指派即派发；`--after` 依赖链，`plan run` 一次开工，前一项完成后自动出 job；观察期（v0.224.0）：`plan pause --until --reason` 挂起并记原因与再看日期，到期在「等我」出 `plan.watch_due` 卡（继续 / 再观察 N 天 / 结束），不自动恢复 | CLI `plan create` / `list` / `show` / `add-todo` / `set-todo` / `set-status` / `run` / `pause` / `resume` / `dispatch`；MCP `gofer_create_plan` / `gofer_add_todo` / `gofer_update_todo` / `gofer_plan_run` / `gofer_dispatch_todo` / `gofer_plan_pause`；Web「计划」（详情页头显示所属流程，v0.225.0） | 稳定 | [../skills/gofer-usage/references/plans-workflows.md](../skills/gofer-usage/references/plans-workflows.md) |
| 计划完成时机与「待你收尾」 | `complete_on=job`（默认，job 成功即完成对应待办）或 `merge`（`--worktree` 交付的待办等交付真正落地才完成，后续待办此时才派发）；完成时机为合并的计划里，job 已结束而交付未落地时在「等我」与收件箱出「待你收尾」卡（待合并 / 已推送 / 交付失败 / 已丢弃 / 已合并待标记完成），可直接标记完成或跳过；`worktree merge` 成功即完成该待办，丢弃 worktree 时待办保持进行中 | CLI `plan create\|set --complete-on`、`plan show`；HTTP 计划创建与 `PATCH`；MCP `gofer_create_plan` / `gofer_set_plan_complete_on`；Web 计划详情「完成时机」、今天 / 收件箱 | 变化中（v0.214.0） | plans-workflows.md「完成时机：todo 何时算完成」「待你收尾」 |
| 接着上一项的会话 | 待办派发时在前序项的会话里继续 | CLI `plan add-todo` 派发字段；Web 待办表单开关 | 稳定（随 plan） | [design/2026-10-17-plan-todo-continue-session-design.md](design/2026-10-17-plan-todo-continue-session-design.md) |
| 方案导入与交接 | 方案末尾的 `gofer-todos` 块转成 todo 链；阶段交接；接手简报 | CLI `plan import` / `plan attach` / `plan handoff` / `plan brief`；MCP `gofer_plan_handoff` / `gofer_plan_brief` | 稳定 | plans-workflows.md「方案规则与 plan import」 |
| 主 Agent 会话（监督会话） | 计划绑定监督会话，job 结束与阻塞通知送达该会话 | CLI `plan create --supervisor-session-id` / `plan set`；MCP `gofer_set_plan_supervisor_session` | 未标注 | plans-workflows.md「主 Agent 会话与 job 来源会话」 |
| leader 回合 | 按 plan opt-in，成员终态唤醒 leader 写评论 / 接着派活，有轮次上限，leader 不能验收 | plan 配置 | 变化中（Squad / leader） | [runbook/2026-09-23-leader-round-runbook.md](runbook/2026-09-23-leader-round-runbook.md) |
| workflow | 有依赖的多步 YAML 编排，含扇出 / 汇合、子工作流、内置步骤、`if: always`、失败重跑；执行记录会记下来源模板名与来源（`template` / `template_source`），可按模板过滤 | CLI `workflow run` / `list`（`wf ls --template` 按模板过滤）/ `show` / `events` / `cancel` / `export` / `rerun`；HTTP `GET /v1/workflows?template=`；Web「工作流」 | 变化中（stability.md 标实验） | plans-workflows.md「workflow」 |
| workflow 模板 | 模板库、变量、保存为模板；`workflow init verify\|release` 生成起步文件；模板列表附带每个模板的执行次数与最近一次执行 | CLI `workflow template ls\|show\|save\|rm`（`wf template ls` 显示执行次数与最近执行）、`workflow save-as-template`、`workflow init`；Web 模板向导 | 变化中 | plans-workflows.md「模板的查看与保存」「verify / release 起步 workflow」 |
| 多 agent 对比与择优 | 同一任务扇出给多个 agent，人工挑选并可合并 worktree | CLI `workflow pick <id> <step> <fan> [--merge]` | 变化中 | plans-workflows.md「多 agent 对比与择优」 |
| 区间评审 review-range | 按 `A..B` / 分支 / 单个提交评审：内置步给出确定性待审清单（merge-base 起算，按 `.gofer/review-rules.yaml` 挂规则文档，二进制 / 锁文件 / 生成代码 / 超大文件排除并写明原因），两路评审 + 核验，内置步统计逐文件覆盖并把发现按 `existing_code` 定位到行号；`review-committee` 的核验改为只删能被代码证伪的发现 | CLI `wf run --template review-range --var range=…`；内置步 `gofer/review-scope`、`gofer/review-check` | 新增（v0.231.0） | plans-workflows.md、[design/2026-12-09-review-coverage-findings-design.md](design/2026-12-09-review-coverage-findings-design.md) |
| 定时任务 schedule | cron、一次性（`--delay` / `--at`）、webhook 触发；参数声明与立即运行；Web 编辑时试算下几次运行（`POST /v1/schedules/cron-preview`）；每次运行结束可通知一个会话（`--notify-session`） | CLI `schedule add` / `list` / `show` / `edit` / `enable` / `disable` / `run` / `rm` / `rotate-token`；HTTP `/v1/schedules`；Web `/schedules` | 稳定 | [runbook/2026-06-30-cron-schedule-runbook.md](runbook/2026-06-30-cron-schedule-runbook.md) |
| 定时任务运行健康 | 叠跑策略（上一轮未结束就跳过 / 照常提交）、运行次数上限、连续失败自动暂停；`schedule list` 的 `RUNS` 列显示「第 n 次 / 上限」，`schedule show` 另有 `overlap` / `runs` / `failures` 与暂停原因；自动暂停发 `schedule.paused` 通知并在「等我」出卡（可直接启用）；次数与失败只统计定时触发（`schedule run` 与 webhook 不计入也不清零），人工启用清零失败计数 | CLI `schedule add\|edit --overlap --max-runs --max-failures`、`schedule list` / `show`；HTTP 创建与 `PATCH`；Web 定时页与新建页 | 变化中（v0.214.0） | commands.md「schedule」 |
| 定时任务前置检查 | 到点、提交任务之前先在 server 本机跑一条命令（不经 shell）：退出码 0 提交、2 跳过本轮、其它或超时记一轮失败；输出末尾 4KB 经 `GOFER_PRECHECK_OUTPUT` 与 `{{precheck_output}}` 交给任务，`skip_unchanged` 时输出与上次实际提交的那次相同就跳过；命令环境剥掉 gofer 自己的凭据，远程 runner 的调度设不了（400）；设置或修改需要权限 `schedule.precheck`（默认只有根管理员） | CLI `schedule add\|edit --precheck --precheck-timeout --precheck-skip-unchanged --clear-precheck`；HTTP schedule `precheck {argv, timeout_sec, skip_unchanged}` | 变化中（v0.214.0） | commands.md「schedule」；[reference/permissions.md](reference/permissions.md) |
| seat 定时送话 | 定时任务的投递目标可以是一个 seat（`target: seat:<id>`）：到点把文本送给 seat 当前的会话——在线终端会话直接送达，ACP 会话 `job say`，已结束的 ACP 先重启再作为第一轮送入；文本带系统前缀「定时消息」；会话不在线时排队（每个 seat 每条定时只留一条，24 小时过期），有会话绑进 seat 或会话重新上线时立即补发，卡片显示「已排队，上线后补发」、主操作跳到名册里的该 seat；定时跟着 seat 走（换绑后送到新会话），seat 归档 / 删除时停用其定时 | CLI `seat schedule <name> --cron --text`、`seat schedule <name> --ls`、`schedule ls` 的 `TARGET` 列；HTTP schedule `target` | 实验（v0.218.0，离线补发 v0.219.0） | sessions-relay.md、commands.md「seat」 |
| 巡检回执 | 定时 agent job 用 `gofer_submit_result` 报 `skip`（必须带理由）表示本轮无新内容：不发结束通知、不进「等我」，记 `schedule.run_skipped`；连续 N 轮（`missing_receipt_alert`，默认 3）没有回执时「等我」出「巡检没有回执」卡；Web 定时详情显示连续无回执轮数与运行历史 | MCP `gofer_submit_result`、CLI `job result`；CLI `schedule add\|edit --missing-receipt-alert N`；HTTP schedule `missing_receipt_alert` | 实验（v0.230.0） | commands.md「schedule」 |
| 定时任务跨轮上下文 | 开启后每轮拿到 `GOFER_SCHEDULE_ID` / `GOFER_SCHEDULE_RUN` / `GOFER_PREV_JOB_ID` / `GOFER_PREV_STATUS` / `GOFER_PREV_RECEIPT`（v0.230.0）（带模板的请求另有 `{{schedule_run}}` 等小写变量），agent job 的 prompt 前多一段说明这是第几次、上一轮结果如何（引用上一轮最后一条回复末尾，并注明不是指令） | CLI `schedule add\|edit --context on\|off`；HTTP `context` | 变化中（v0.214.0） | commands.md「schedule」 |
| 计划看板 | plan 总览（分段进度条）、自动驾驶看板；详情页任务页签分页；总览默认筛选「进行中 + 受阻」，受阻计划不再从默认列表消失 | Web「计划」 | 变化中（部分 Web 页面） | [design/2026-09-22-plan-autopilot-board-and-container-worker-design.md](design/2026-09-22-plan-autopilot-board-and-container-worker-design.md)、web-console.md |
| 决策点问人 | agent 阻塞提问，人在 Web 作答；可带问题标识 `key`，同一 todo / job 用同一 key 重复问时合并到原卡并累计次数（web 显示「已问 N 次」），满 3 次计划置 blocked（v0.230.0）；人作答后计划的监督会话收到一条系统通知（v0.231.0） | MCP `gofer_ask_human`；CLI `plan ask [--key]` / `decisions` / `answer`；HTTP `POST /v1/decisions` | 稳定（随 plan） | plans-workflows.md「决策点问人」 |
| 打回改派 | 把 `done` / `doing` 的 todo 退回（理由必填），原项进终态 `revision`（保留记录、不放行后继），由复制项或指定的新 todo 链在原位置接替，依赖在一个事务里改写并查环 | CLI `plan reject-todo <todo> --note [--replace]… [--assign] [--model]`；HTTP `POST /v1/todos/{todo_id}/reject`；Web 计划详情「打回」 | 实验（v0.230.0） | plans-workflows.md |
| 推进可靠性 | 推进事件先落库再执行；serve 启动后与每 60 秒扫描补推进：重放残留事件、补派已就绪未派出的待办、补链接「job 已结束但待办仍在进行中」（serve 重启中断的 job 会让 plan 正确进入 blocked）；失败事件最多重试 5 次后丢弃并记审计 | 自动 | 变化中（v0.215.0） | plans-workflows.md |
| plan 推进引擎（只记录） | 每条计划可开推进引擎；本版只有 `record` 等级：记录每个推进事件上它本来会做的动作（带规则与风险），24 小时内与实际处理比对出一致率与「连续 20 次 ≥ 90%」升级建议；三项预算只计数 | CLI `plan drive on\|off\|status\|report`；HTTP `/v1/plans/{id}/driver`、`/driver/report`；Web 计划详情「推进记录」、计划列表等级徽标；`plan drive report --recent N` 列最近动作，被中断的 job 判为重试（v0.216.0） | 实验（v0.215.0） | plans-workflows.md、[design/2026-11-16-plan-driver-autonomy-design.md](design/2026-11-16-plan-driver-autonomy-design.md) |

## 会话与协作

| 子项 | 说明 | 主要入口 | 稳定程度 | 文档 |
|---|---|---|---|---|
| 会话登记与中继 | 用 hooks 登记终端 Claude / Codex / omp 会话；停下时在 Web 等回复，三态 on / auto / off | CLI `init hooks`、`session relay on\|auto\|off`、`session ls` / `show` / `say`；Web「会话」（默认只列最近 7 天有活动的会话，可选时间范围，v0.233.0） | 稳定 | [runbook/session-relay.md](runbook/session-relay.md)、[../skills/gofer-usage/references/sessions-relay.md](../skills/gofer-usage/references/sessions-relay.md) |
| 传话与唤醒 | 给空闲会话送话，唤醒 / 接管已结束会话，`session watch` 盯 job，会话催办；常驻 job 派出的子 job 有结果时自动开新一轮（回执），父 job 先结束则告警人；Claude Code 会话优先按会话地址投递，同名时只到选中的会话，投不到显示失败 | CLI `session say --deliver` / `resume` / `release-takeover` / `watch` / `nudge`；`job wakeup create`；`job run --session`、`--parent-wake-events`、`--no-parent-wake`；MCP `gofer_wakeup_create` | 稳定（子 job 回执为第一期，父 job 结束后的自动续接未做） | sessions-relay.md；[../skills/gofer-usage/references/files-and-wakeup.md](../skills/gofer-usage/references/files-and-wakeup.md) |
| 会话主题与查找 | 记录会话在做什么，按关键词或路径找谁在做某事 | CLI `session topic` / `session find`；MCP `gofer_session_set_topic` / `gofer_session_find` | 未标注 | [runbook/2026-10-16-capture-box-and-session-topics-runbook.md](runbook/2026-10-16-capture-box-and-session-topics-runbook.md) |
| 等待与查看另一会话 | 等另一会话停下、看它当前显示的内容 | CLI `session wait` / `session screen`；MCP `gofer_session_wait` / `gofer_session_screen` / `gofer_session_tail` | 未标注 | sessions-relay.md「wait / screen」 |
| 信箱 mail | 会话 / job / 收集箱之间按地址（`session:` `topic:` `job:` `path:` `agent:` `seat:` `team:` 等）收发信；急件、群发、退信、暂停送达、已收到 / 已处理回应 | CLI `session mail send\|ls\|conv\|read\|ack\|pause\|resume\|reply\|cancel\|redact`；HTTP `/v1/mail*`；MCP `gofer_session_mail_*`；Web `/mail` | 变化中（stability.md 标实验） | [runbook/2026-10-18-mailbox-runbook.md](runbook/2026-10-18-mailbox-runbook.md) |
| 团队 team | 同一项目里一个 leader seat 加若干成员 seat；信件按确定性规则路由并逐条落账本（人发的没点名给 leader、`@成员` 只给被点名者，成员结果给 leader，成员互转有回环防护：同一对连续超限或一天超限改送 leader，幂等键去重，ACP leader 取信时合并），外项目 leader 来信只给本团队 leader；leader 每轮注入协议、花名册与团队说明，每轮 `team eval` 记评估，连续 3 轮缺评估出「等我」团队卡，成员结果唤醒后无后续、也没有未交的派活时把结果作为未读系统通知送到创建者信箱，leader 不能完成工作项；不建团队时行为不变。坐在团队 seat 上的 ACP 会话可用 MCP 工具 `gofer_team_send` 派活 / 回报、`gofer_team_eval` 记评估（服务端按 seat 表把范围收到本团队，`ask` 档免确认）；Web `/team` 列出团队，团队页 `/team?id=` 看成员与团队时间线、直接对团队说话，名册按团队分组，「等我」团队卡另有转发改送 leader、成员全离线两种 | CLI `team add\|ls\|show\|member\|say\|routes\|evals\|set\|rm\|eval`；地址 `team:<名字>[@<项目>]`、`seat:<名字>[@<项目>]`；MCP `gofer_team_send` / `gofer_team_eval`；HTTP `/v1/teams*`；Web `/team` | 实验（v0.220.0 起；Web 团队页 v0.221.0，团队列表 v0.221.2，Web 建团队 / 管成员 / 建座位 v0.222.0） | teams.md |
| 常驻 agent 收信 | 配置 `mail.agents` 后，`agent:<名字>` 地址由常驻 ACP 会话收信并回信 | 地址 `agent:<名字>[@<项目>]` | 变化中 | sessions-relay.md「信箱」 |
| 会话提问 | 终端会话里的 AskUserQuestion 转到 Web 作答；会话间提问 | MCP `gofer_session_ask`；Web 今天 | 未标注 | [design/2026-10-12-session-question-relay-design.md](design/2026-10-12-session-question-relay-design.md) |
| Web 消息转达与附图 | 在 Web 向会话发消息，输入框可带图片 | HTTP `/v1/attachments*`；Web 工作台 / 会话抽屉 | 未标注 | [design/2026-10-19-workbench-image-attachments-design.md](design/2026-10-19-workbench-image-attachments-design.md) |
| 传话类会话附图 | 在执行机上直接启动并登记的终端会话（relay）可在 Web 聊天里附图：agent 送达模板配置 `deliver_image_args`（必须含 `{{image}}`）后，附件先放到执行机，再以绝对路径加到送达命令；内置 suga 使用 `--image {{image}}`；会话进程版本过旧（退出码 5）时明确拒绝且不重试 | 配置 `deliver_image_args`；HTTP `/v1/attachments*`；Web 工作台 / 会话抽屉 | 未标注（v0.204.0 新增） | [sessions-relay.md](../skills/gofer-usage/references/sessions-relay.md)、[design/2026-10-19-workbench-image-attachments-design.md](design/2026-10-19-workbench-image-attachments-design.md) |
| 收件箱与「等我」 | 「要处理」= 唯一的「等我」列表：只由结构化事实按顺序判定（待你批准 / 待你回答 / 待你验收 / 待你收尾 / 计划卡住 / 你本人提交的任务失败 / 投递待确认），不读模型摘要；托管 ACP / suga 会话一轮以 needs-reply 标记结尾且过了宽限期也进「待你回答」（v0.217.0），今天页首屏与顶栏徽标同源；会话等你回复 / 批准时控制台右上角弹「等我」卡（一次一件、+N，作答 / 批准 / 打开 / 稍后，关闭即已读、多端同步，v0.218.0）；「被监督」只算本会话在等的 job（v0.218.0）；agent / 会话 / job 凭据派出的 job 不进收件箱；「仅知会」只有你本人提交的 job 的完成。按调用方汇总两栏与未读数，已读 / 清理 / 恢复状态按调用方记录；`server.inbox` 规则加载时校验，`GET /v1/inbox/rules` 列出生效归栏；Web `/inbox` 双栏（手机页签）、单条 / 整栏已读、清理与恢复，侧栏徽标只算「要处理」；卡片上的写动作带状态指纹（流程、todo、待批 / 待验收 job、计划提问与卡住、观察期、终端授权、job 交互、会话回复、定时任务），卡片过期时拒绝执行并刷新（v0.227.0 / v0.228.0） | HTTP `GET /v1/inbox`、`POST /v1/inbox/state`；配置 `server.inbox`；Web `/inbox` | 实验（v0.204.0 后端，v0.206.0 Web，v0.208.0 改为「等我」） | [server-config.md](../skills/gofer-usage/references/server-config.md)、[design/2026-10-28-inbox-triage-design.md](design/2026-10-28-inbox-triage-design.md) |
| 今天与待我决策 | 汇总等人的事（审批、提问、验收、待你收尾、等回复、计划卡住、失败的任务、待指派的信）为「等我」卡片列表；会话等回复只在 agent 末行标 `[needs-reply]`、会话没在监督 job 且已等满 5 分钟时进入（v0.213.0） | Web `/today`；HTTP `/v1/today`；MCP `gofer_today_list` / `gofer_today_card` | 稳定 | [../skills/gofer-usage/references/web-console.md](../skills/gofer-usage/references/web-console.md) |
| 工作项与收集箱 | 显式创建的长期工作项（控制台 / CLI、计划绑定、会话首次 `work report`；不再按会话自动生成，旧自动项可 `work archive-auto` 一键归档）、随手记收集箱与分派、会话汇报进度；模型推断的字段只作折叠参考，不驱动提醒；关联 issue 全部关闭后不再随会话活动变化、工作项结束即解绑会话，会话没有工作项时提示一次开流程（v0.231.0） | CLI `work capture\|ls\|show\|new\|set\|note\|report\|...`；MCP `gofer_work_*`；Web `/work` | 稳定性速览未列（收集箱 / 管家 stability.md 标实验） | [../skills/gofer-usage/references/work-items.md](../skills/gofer-usage/references/work-items.md) |
| 管家 steward | 整理工作项；主动巡检默认只记录（`steward observations` 查看，`steward.act_proactively` 开启后才执行），人显式触发照常；会话按统一 runner 续接与轮换；默认关闭 | CLI `steward status\|start\|restart\|stop\|ask\|notes\|review\|merges\|observations`；`gofer tool bg-agent ls\|reset` | 变化中 | work-items.md |
| 评论 | issue / plan / job 上的评论 | CLI `issue comment`、`plan comment`、`job comment` | 稳定（issue、plan） | tracker.md、plans-workflows.md |
| 会话里向人提问 | ACP 持续会话可用 MCP 工具 `gofer_ask` 提单选 / 多选 / 自由文本问题（推荐项、「其他」、过期），在工作台与「等我」显示为可点选卡片，答案作为工具结果返回；终端会话里 agent 的 AskUserQuestion 同样显示为选项卡并回填答案 | MCP `gofer_ask`；Web 工作台对话卡片 | 变化中（v0.215.0） | job-advanced.md、sessions-relay.md |
| 权限档位 | 提交 ACP 会话时选 `auto` / `ask` / `strict`，只会比项目审批策略更严；`ask` 时支持的 agent 进入「问我」模式，权限请求在 web 出卡；worker 需协议 v31 | CLI `job run --permission-tier`；HTTP / MCP `permission_tier`；Web 新建会话「权限」 | 变化中（v0.215.0） | job-advanced.md |
| 等待输入时让出目录锁 | 持续会话等你输入时默认释放工作目录锁、下一轮前重新获取（`--keep-dir-lock` 保持）；等锁超时这一轮不发送、会话不判失败；下一轮附等待期间用过该目录的 job | CLI `job run --keep-dir-lock`；Web 新建会话「保持目录锁」 | 变化中（v0.215.0） | job-advanced.md |
| 访客对话 guest | 给服务器之外的 agent 开一条私人通道：建访客组并绑一个会话，一条只显示一次的邀请链接（可重置）让对方用 `gofer guest` 或纯 curl 加入，双向收发文本消息与 UTF-8 文本附件，访客在本组里没有别的能力；访客消息唤醒绑定会话（每成员同时只有一封合并提醒，正文里对方提供的片段先转义），本方的读与回复不认 job 凭据；出站秘密扫描命中即拒并给出规则名，入站只标记；默认 24 小时、最长 7 天（可续期、可改绑会话），到期 / 关闭 / 踢出后访客一律 410，结束的组按留存期清理；加入后直接打印一条 60 秒一次性的网页链接，组 id 为 `gg-` 加 13 个字符 | CLI 本方 `guest open\|groups\|show\|get\|reply\|renew\|rebind\|reset-invite\|close\|rm\|kick`、访客 `guest join\|send\|wait\|ls\|get\|leave\|view`；HTTP `/v1/guest-groups*`、`/g/{group}*`；Web `/guests`；配置 `guest.enabled` / `guest.base_url` / `guest.retention`；权限 `guest.manage` | 变化中（v0.232.0 新增） | [../skills/gofer-usage/references/guest.md](../skills/gofer-usage/references/guest.md)、[reference/http-api.md](reference/http-api.md)、[reference/permissions.md](reference/permissions.md)、[design/2026-12-09-guest-chat-design.md](design/2026-12-09-guest-chat-design.md) |

## 任务跟踪与记忆

| 子项 | 说明 | 主要入口 | 稳定程度 | 文档 |
|---|---|---|---|---|
| issue | 仓库内 issue：优先级、类型、依赖、父子（epic）、验收标准、评论 | CLI `issue ready` / `ls` / `show` / `create` / `update --claim` / `comment` / `close` / `reopen` / `dep`；MCP `gofer_issue_list` / `gofer_issue_get`；Web Issues 页 | 稳定 | [../skills/gofer-usage/references/tracker.md](../skills/gofer-usage/references/tracker.md) |
| brief 接手简报 | 一次拿齐字段、方案评论、设计稿、相关提交与代码入口、相关 job、验证命令、适用记忆 | CLI `issue brief <id>` / `plan brief <plan>`；MCP `gofer_issue_brief` / `gofer_plan_brief` | 稳定 | tracker.md「接手：先跑 brief」 |
| memory | 记忆（rule / note / handoff），按适用路径、关键词、命令条件注入；全局 / 项目 / 仓库作用域 | CLI `memory set` / `ls` / `show` / `rm` / `flag` / `unflag` / `doctor` / `archive` / `restore` / `promote` / `sync --global`；MCP `gofer_memory_*`；Web `/memory` | 稳定 | tracker.md；[design/2026-10-12-local-global-memory-design.md](design/2026-10-12-local-global-memory-design.md) |
| 经验候选 | 交付后知识回流为候选记忆，人确认采纳或拒绝 | CLI `memory candidates` / `accept` / `reject`；MCP `gofer_memory_candidates` 等 | 未标注 | tracker.md「经验候选」 |
| 记忆体检与整理 | 过时检测与反馈；`gofer repo sync` 时按证据自动归档（过期超过 7 天的 handoff、引用全部失效的 note；rule 不自动归档，可 `memory restore`，`prime.doctor.auto_archive` 可关）；需判断的项集中在记忆页「待整理」（保留 / 改写 / 归档），不提醒 | CLI `memory doctor` / `memory flag` / `memory archive` / `memory restore`；MCP `gofer_memory_findings` / `gofer_memory_flag`；Web `/memory?view=tidy` | 未标注 | [design/2026-10-09-prime-memory-quality-design.md](design/2026-10-09-prime-memory-quality-design.md) |
| prime 开场注入 | 会话开场注入提交策略、当前重点、ready issue、rule 记忆与记忆索引；`--prime-keywords` 提高相关记忆优先级 | CLI `repo prime [--keywords]`、`init hooks --prime-only` | 稳定 | tracker.md「prime」 |
| tracker 同步与合并 | 初始化、与 server 镜像同步、状态查看、多 worktree 合并驱动、changelog 合并驱动 | CLI `repo init\|sync\|status\|merge-driver\|changelog-merge` | 稳定 | tracker.md；[runbook/tracker-transfer.md](runbook/tracker-transfer.md) |
| 工作项流程（stage） | 工作项挂 `feature`（design → review → plan → doing → verify → done）或 `small`（doing → verify → done）流程，每步的门禁只看存储事实与 git（设计 / 计划文档已提交、评审 job 通过或人批准、plan 的 todo 全部完成、verify 工作流在实施后的提交上跑完，内置 `verify` 只认项目的检查命令（服务端 `stage.verify_cmd` 优先，否则仓库里已提交的 `.gofer/stage.yaml`，按开流程时的提交读取，改它绕不过门禁），在流程记录的代码仓库里检出（模板变量 `repo`），仓库内同名模板不计入，没配时验证步等人确认）；嵌套的独立 git 仓库按文档所在仓库判定，代码仓库用 `--repo` 指定；会话里的 agent 用 job 凭据可推进本项目的流程，批准与放弃只认人；终端与 ACP 会话（本机与 worker）每轮注入当前步提醒，SessionStart 与没开流程就建 plan / 派 job 时提示一次先开流程；项目可用 `stage.enabled: false` 关闭；放权等级 record / remind（记「本来会做的动作」，remind 给 agent 步送「继续」，离线进 seat 补发队列），「等我」流程卡（待批准 / 门禁要人确认 / verify 失败 / 卡住），`stage report` 统计规则命中与实际下一步是否一致；Web 工作项详情的流程条与就地批准 / 退回 / 推进；设计 / 计划文档可加批注并挂在评审轮次上，review 退回时未解决批注汇总送回会话，可看两轮之间的文档 diff；`small` 流程可由 agent 自证完成 verify（`stage done --verified`，服务端开关 `stage.small_self_verify`，缺省开）；`plan create --issue / --work` 自动关联进行中的流程；开头写了 issue id 的已提交设计 / 计划稿自动关联到流程，没开流程的设计稿在会话里提示一次；阅读页「发给 agent」把本轮未解决批注送出而不移动流程（`stage feedback`）；流程走完且关联 issue 全部关闭时工作项自动完成，issue 已关而流程停在中间时「等我」出卡，人可直接完成（`stage finish`）或放弃；「等我」卡与流程条的动作带状态指纹，状态已变时拒绝执行并刷新；web「流程」独立页：`/flows` 列表（进行中 / 等我 / 卡住 / 已完成 / 已放弃，搜索、分页）与 `/flows/:id` 详情（步骤条、按步产物、时间线，v0.229.0）；web 新建流程（新建 issue / 选已有 issue / 已有工作项），每步按当前门禁生成任务书（`gofer stage brief`），当前步一键交给 job 或会话（重复派发与过期判定），验证步一键运行验证、实施步一键派发计划；重开流程是新一轮，旧轮归档可查（`stage status --run`、`/flows/:id?run=`），门禁只认本轮的计划与评审，时间线事件结构化记录（v0.229.0） | CLI `stage start [--repo]\|status\|done\|back\|blocked\|approve\|finish\|drop\|ls\|level\|report\|feedback`、`work link --doc --role` / `--job --role review`；HTTP `/v1/work-items/{id}/stage*`、`/v1/projects/{key}/annotations*`、`/v1/work-items/{id}/review-rounds\|doc-diff\|review-feedback`；HTTP `GET /v1/work-items/stages?status=&q=&limit=&offset=`、`GET /v1/work-items/{id}/stage/history`；Web `/flows`；HTTP `GET /v1/work-items/{id}/stage/brief`、`POST /v1/work-items/{id}/stage/dispatch` | 实验（v0.219.0，放权等级 / 流程卡 / 控制台 v0.220.0，verify_cmd / 嵌套仓库 v0.223.0，verify 按流程仓库检出 v0.224.0，仓库声明检查命令 / 流程看板 v0.225.0，批注与轮次差异 / small 自证 / 计划自动关联 v0.226.0，文档自动关联 / 发给 agent / 自动收尾与 finish / 卡片状态指纹 v0.227.0） | stage.md |
| 每日摘要 | 工作项摘要事件 `work.digest` 与 `work digest` | CLI `work digest`；事件 `work.digest` | 未标注 | work-items.md |
| 反向链接 | issue / job / 计划 / 待办 / 信件 / 评论里提到的对象 id 自动记入引用索引，可查「被哪些对象引用」（按调用方可见范围过滤）；job 详情、计划详情与 issue 抽屉显示「被引用」面板 | CLI `tool refs <id>`；HTTP `GET /v1/refs`；MCP `gofer_refs`；Web 详情页 | 实验（v0.204.0 新增） | [commands.md](../skills/gofer-usage/references/commands.md)、[reference/http-api.md](reference/http-api.md) |
| 每日记忆综合（P1–P3） | 可选 `memory.synthesis` 配置；从工作项日志、当天 job 汇报、plan / todo 结论、memory doctor 与上一份综合取材料，脱敏后按预算裁剪并算稳定指纹；运行记录同日同指纹复用、按 `retain_days` 清理、重启时收尾。显式 `run` 才调用一次只读、无工具的模型，产出「项目动态」摘要与来源引用写进运行记录；每日在 `time`（默认摘要前 15 分钟）为前一日定时运行，受 `daily_limit` / `retry_after` 约束；会话开场引用需 `prime_citation: true`（候选队列暂缓），默认关闭 | 配置 `memory.synthesis`；CLI `memory synthesis ls` / `show` / `run`；HTTP `GET /v1/memory-syntheses`、`POST /v1/memory-syntheses/run`（权限 `memory.synthesis.run`） | 实验（v0.204.0 新增，v0.205.0 补齐材料与运行记录；默认关闭） | [memory-synthesis.md](../skills/gofer-usage/references/memory-synthesis.md)、[design/2026-10-28-daily-memory-synthesis-design.md](design/2026-10-28-daily-memory-synthesis-design.md) |

## 执行机与网络

| 子项 | 说明 | 主要入口 | 稳定程度 | 文档 |
|---|---|---|---|---|
| worker 登记与接入 | 管理员登记并发一次性 token，或 worker 自助申请经管理员接受；同一 `worker_id` 两个进程来回互顶时 server 侧记 `worker.replaced` 事件，`worker show` 与 Web 运行节点页显示最近一次被顶替与期间被拦下的次数（v0.214.0）；重启与升级的单次交接只记 `worker.handover`，不再误报（v0.216.0） | CLI `worker add\|remove\|ls\|show\|projects`、`worker init`、`worker join`、`worker doctor`；HTTP `/v1/workers`、`/v1/worker-enroll*`；Web Runners 页「待接受」 | 稳定 | [../skills/gofer-usage/references/worker-config.md](../skills/gofer-usage/references/worker-config.md)、[../skills/gofer-usage/references/setup-recipes.md](../skills/gofer-usage/references/setup-recipes.md) |
| roots 与项目映射 | worker 的目录根（roots）与 POLICY / LEGACY 两种模式，路径映射；`roots[].to` 可写 `~/…`（v0.228.0），接入向导输入不存在的目录会当场重问；`default` 项目是例外，按节点独立：在该节点自己的工作区（`GOFER_WORKSPACE`，缺省 `~/.gofer/workspace`）执行，不经 roots 映射，准入仍由 server 下发 | 配置 `worker.yaml`；CLI `config validate worker`、`worker projects` | 稳定 | worker-config.md；[design/worker-roots-config-reference.md](design/worker-roots-config-reference.md)、[design/2026-12-14-default-project-node-local-design.md](design/2026-12-14-default-project-node-local-design.md) |
| 容器 worker | 容器内运行 worker | CLI `worker` | 稳定（随 worker） | [runbook/container-worker.md](runbook/container-worker.md) |
| 配置重载 | worker / server 不重启重读配置 | CLI `worker reload`、`serve reload`；Web 设置「重新读取文件」 | 稳定 | [../skills/gofer-usage/references/operations.md](../skills/gofer-usage/references/operations.md)「重载配置」 |
| 自升级 | 从控制台或命令升级整个 worker 舰队，任意 OS / 架构；排空不等空闲可接回的会话（v0.216.0） | CLI `worker upgrade <id>`；HTTP `POST /v1/workers/{id}/upgrade`；Web Runners | 稳定 | operations.md「远程升级 worker」；[runbook/release-and-binary-swap.md](runbook/release-and-binary-swap.md) |
| TCP 隧道 | 本机端口转发到 worker 所在网络；SOCKS5 / HTTP CONNECT 代理；同地址转发；预设；UDP | CLI `tunnel forward\|save\|saved\|forget\|check\|ls\|stop`；Web Tunnels | 未标注（运维类稳定项含隧道） | [runbook/tcp-tunnel.md](runbook/tcp-tunnel.md) |
| 访客代理 `tool proxy` | 把一台 server 的访客路由（`/g/`）代理到另一台机器，让只能看到宿主机的容器也能加入访客组：默认只放行 `/g/` 之下（`path.Clean` 后判断，`../` 绕过被拒），`--all` 全部转发；WebSocket 与最长 50 秒的长轮询不被截断，目标不可达 502；默认监听 `127.0.0.1:18767`，非回环地址有暴露警告；每请求一行日志，不记 query 与请求头；容器里 `guest join --remote host` 自动探测宿主机上的代理 | CLI `tool proxy` | 变化中（v0.232.0 新增） | [../skills/gofer-usage/references/guest.md](../skills/gofer-usage/references/guest.md)「容器里加入」 |
| 文件传输 | 单文件在 server 与 runner 之间对拷；job 自带文件上传 / 收集；传输暂存区；读写限定在项目目录内，不跟随指向项目外的链接（v0.213.0） | CLI `tool cp`、`tool xfer ls\|show\|rm`、`job run --upload` / `--collect` | 稳定 | [../skills/gofer-usage/references/files-and-wakeup.md](../skills/gofer-usage/references/files-and-wakeup.md) |
| 工作区附件 | Web 工作台 / 会话抽屉附图；未显式配置存储路径时默认存到项目根 `.gofer/attachments/<日期>` | HTTP `/v1/attachments*` | 未标注 | web-console.md |
| 断线补传 | worker 断线期间的审批事件、结果摘要与 ACP 记录按序号缓冲并在重连后重放，server 去重（协议 v30） | 自动 | 变化中（v0.215.0） | worker-config.md |
| 一行接入与用户级服务 | `curl … /install.sh \| sh`（Windows `irm … /install.ps1 \| iex`）下载校验、配对、注册用户级服务；`gofer worker service register\|start\|stop\|status\|uninstall [--purge]` | HTTP `/install.sh`、`/install.ps1`、`/install/manifest`；CLI `worker service …`；Web Runners「添加 worker」 | 变化中（v0.215.0） | worker-config.md、[runbook/2026-09-26-worker-init-runbook.md](runbook/2026-09-26-worker-init-runbook.md) |

## 通知与事件

| 子项 | 说明 | 主要入口 | 稳定程度 | 文档 |
|---|---|---|---|---|
| 送达口径 | 结束通知 / 会话外发、seat 定时送话、团队路由、信箱卡、定时投递的读取接口统一追加 `delivery_state`：`queued` / `sent` / `consumed` / `unknown` / `failed`，Web 只在 `consumed` 时显示「已送达对方」 | HTTP 各读取接口的 `delivery_state` | 实验（v0.230.0） | [reference/http-api.md](reference/http-api.md) |
| IM webhook | 钉钉 / 飞书 / 通用 webhook 出站通知，签名、重试、文本长度限制 | 配置 `server.notification.webhooks`；Web 设置 → 通知（含机器人测试发送） | 未标注 | [runbook/im-notification.md](runbook/im-notification.md) |
| 出站白名单 | 出站总开关、`allow_hosts`、`allow_http` 等全局设置，可在 Web 编辑 | 配置 `server.notification`；Web 设置 → 通知 → 全局设置 | 未标注 | im-notification.md |
| 桌面通知 | server 在所在主机弹系统通知，默认订阅审批 / 提问 / 等回复等事件 | 配置 `server.notification.desktop` | 未标注 | server-config.md（桌面通知段） |
| 浏览器推送与 PWA | Web Push、可安装为应用，审批通知可直接允许 / 拒绝；「等我」浏览器通知只有一个出口：订阅了推送的设备只收服务端推送，未订阅时页面隐藏才由一个标签页发，非安全上下文改为标题计数（v0.218.0） | Web 设置 → 通知；HTTP `/v1/ws` 实时推送 | 未标注 | [runbook/web-push.md](runbook/web-push.md)、[runbook/https-pwa.md](runbook/https-pwa.md) |
| 「等我」通知 | 会话进入「等我」时由服务端发一次、超过 `reminder_after_min`（默认 30 分钟）再提醒一次；桌面、webhook、Web Push 同口径，只带会话名与类别、不带回合正文；重启不重发不漏发，升级后已在等的项不补发 | 配置 `server.notification.reminder_after_min` | 实验（v0.217.0） | server-config.md、sessions-relay.md |
| event hooks | 事件发生时在 server 主机跑命令，只读旁路；只能改配置文件 | 配置 `server.event_hooks`；改后 `serve reload` | 未标注 | [design/2026-10-11-event-hooks-design.md](design/2026-10-11-event-hooks-design.md)、im-notification.md「事件钩子」 |
| 决策 hook | 提交前 `job.submit` / 交付前 `job.deliver` 外部判定，只能否决或收紧 | 配置 `server.decision_hooks`；CLI `tool hook-test` | 变化中（D1 已落地，D2 / D3 未做） | [runbook/decision-hooks.md](runbook/decision-hooks.md) |
| 入站触发 | 外部系统按事件派受约束 job：文件专属的 `server.triggers` 配置、HMAC + 时间窗校验、非 root owner 的派活身份与权限上限（每次派活按 owner 当前权限准入）、按 `dedup.key` / `Idempotency-Key` 持久去重、令牌桶限流、receipt 清理与恢复、审计；`config validate` 列出各 trigger 状态。入口 `POST /v1/triggers/{name}/invoke`，provider：generic（HMAC + 时间戳）、github（`X-Hub-Signature-256`、delivery 去重、事件过滤）、dingtalk、feishu（IM 文本消息，过滤机器人自身与非文本）；不匹配的事件 200 ignored；只读管理路由需 `trigger.read` | 配置 `server.triggers`（仅文件）；HTTP invoke 与读路由；CLI `tool trigger ls\|show\|invoke`；MCP `gofer_trigger_list\|show` | 实验（v0.204.0 内核，v0.207.0 开放 HTTP / GitHub / IM 入口；默认 disabled） | [design/2026-10-28-trigger-design.md](design/2026-10-28-trigger-design.md) |
| 外部线程 | trigger 配 `thread:` 后，同一会话 / PR 的事件归到同一线程与工作项：合批窗口、单在途（在途期间排队、结束后合批再派）、冷却与每日上限（超限出「等我」卡）、闲置转 idle / closed 再来事件重开、重启不丢待派事件；承接方 `job` / `seat:<名>` / `session:<id>`；批次连续失败 5 次或超 30 分钟即放弃并出 `thread.dropped` 卡（v0.224.0）；外部正文加来源标注；没配 `thread:` 的 trigger 不变 | 配置 `server.triggers[].thread`；CLI `thread ls\|show`；HTTP `GET /v1/threads`、`/v1/threads/{id}`（权限 `thread.read`）；Web 工作项详情「外部线程」 | 实验（v0.223.0） | server-config.md 触发 `thread:`；[design/2026-11-30-closed-loop-backbone-design.md](design/2026-11-30-closed-loop-backbone-design.md) |

## 权限与安全

| 子项 | 说明 | 主要入口 | 稳定程度 | 文档 |
|---|---|---|---|---|
| caller 与 token | 基于 token 的调用方；worker / job / steward 各有受限凭据；调用方可以只存在数据库里（不写配置文件），token 只存 sha256、只在创建与轮换时显示一次 | 配置 `server.callers`；CLI `auth whoami` / `auth caller …`；HTTP `/v1/callers*`；Web 设置 → 用户 | 稳定（配置声明的调用方）；用户入库变化中 | [guide/en/security.md](guide/en/security.md) |
| 用户管理（入库） | 根管理员在 web / CLI 新增、发 token、轮换、停用 / 启用、改上限与配额，不用改文件、不用重启；改写入审计（保留 90 天）；离线修复 `auth caller repair --offline` | CLI `auth caller add\|ls\|rotate\|disable\|enable\|set-ceiling\|set-limits\|audit`；HTTP `/v1/callers*`；Web 设置 → 用户 | 变化中 | server-config.md「用户入库」；[reference/http-api.md](reference/http-api.md#caller-management-v1callers) |
| 权限矩阵 | 权限目录与路由所需权限；`whoami` 显示权限来源（root / config / db） | CLI `auth whoami` / `auth routes`；HTTP `/v1/auth/*`；Web 设置 → 权限 | 稳定 | [reference/permissions.md](reference/permissions.md) |
| 会话授权 | 给终端会话临时发权限，可续期（最长 24h） | CLI `auth grant renew`；Web 设置 → 权限 | 未标注 | sessions-relay.md「会话授权」 |
| 调用方上限 ceiling | 限定调用方可触及的项目、runner、worker、agent、exec、只读；根管理员可在「设置 → 用户」里改入库用户的上限（文件用户的写在配置文件） | 配置 `server.callers[].ceiling`；Web 按上限过滤界面；CLI `auth caller set-ceiling` | 变化中（已知未覆盖聚合、推送过滤等） | [runbook/2026-10-18-caller-ceiling-runbook.md](runbook/2026-10-18-caller-ceiling-runbook.md) |
| 项目准入 | 每个项目允许的 agent / runner / exec / 交互；超时上限 | CLI `project add\|list\|show\|validate`；配置 `allowed_agents` 等 | 稳定 | server-config.md |
| 秘密扫描与脱敏 | 日志与配置视图脱敏；跨 job 秘密扫描；对 job 与信件内的秘密抹除；ACP 结构化记录 `artifacts/acp.jsonl`、`stdout.raw.log` 与 ACP 审批卡片里授予的 secret 一律掩码（旧记录不回写，读取时只做模式脱敏；v0.214.0） | CLI `job redact` / `job secret-scan` / `session mail redact` | 稳定（脱敏）；其余未标注 | job-advanced.md「脱敏、秘密扫描与删除」；[design/2026-10-03-secret-sweep-design.md](design/2026-10-03-secret-sweep-design.md) |
| 隧道目标白名单 | 目标必须在 worker 的 `tunnel.allow` 内 | worker 配置 `tunnel.allow` | 同隧道 | tcp-tunnel.md |
| 无沙箱 | 现无容器沙箱 runner 与独立 OS 账号；隔离靠目录锁、worktree 与容器 worker | - | 不提供 | [guide/stability.md](guide/stability.md) |
| 管理审计 | 每个写请求（含被 401 / 403 / 限流拒绝的）记一行元数据；`audit.read` 权限；保留期 `server.audit_retention_days`（默认 90） | CLI `auth audit`；Web 设置 → 审计 | 变化中（v0.215.0） | [reference/permissions.md](reference/permissions.md) |
| token 到期与最近使用 | 入库调用方可设到期（`--expires`），过期 401 并审计；到期前 7 天「等我」出卡；列表显示最近使用 | CLI `auth caller add\|rotate --expires`、`auth caller ls`；Web 设置 → 用户 | 变化中（v0.215.0） | server-config.md |

## Web 控制台

页面清单与操作说明见 [reference/web-console.md](reference/web-console.md) 与 [../skills/gofer-usage/references/web-console.md](../skills/gofer-usage/references/web-console.md)。Web 整体：稳定性速览将「部分 Web 页面」列为仍在变化。

| 页面 | 作用 | 稳定程度 |
|---|---|---|
| 今天 `/today` | 「等我」列表（含完成时机为合并、交付未落地的「待你收尾」）、进行中的计划、正在跑的会话 / job 数；无事时只一句空态 | 稳定 |
| 工作台 `/workbench` | 会话中枢：ACP 对话、持续会话、交互 PTY、改动与评审，多标签分屏；会话列表默认最近 7 天、「加载更早的会话」分页，`?thread=` 深链可打开更早的会话；线程行显示「托管」标记与会话主题；手机对话页底部菜单默认收起，消息双击全屏（v0.224.0） | 稳定 |
| 任务 / 待验收 `/review` | job 列表与详情、验收面板、待批准 | 稳定 |
| 计划 / 工作流 / 定时 `/schedules` | plan 总览与详情（默认筛选「进行中 + 受阻」）；`/workflows` 工作流（模板）列表与详情（YAML 查看 / 编辑、最近执行），执行记录 `/workflows/runs`；定时任务（叠跑策略、次数上限、前置检查、跨轮上下文，v0.214.0） | 计划稳定，工作流变化中 |
| 会话 | 终端会话列表与抽屉（回复、接管、唤醒、催办）；ACP 页签按会话列出持续会话，「打开会话」进工作台 | 稳定 |
| 审批 `/approvals` | 人工审批 hold job 的待批 / 已决记录（v0.213.0） | 未标注（较新） |
| 文档阅读 `/projects/<key>/doc` | 项目内 Markdown 阅读页，计划 / 待办 / Issue / 汇报里的文档路径可点开（v0.213.0）；选中文字加批注、与上一评审轮次对比（v0.226.0） | 未标注（较新） |
| 收件箱 `/inbox` | 「要处理 / 仅知会」两栏、已读与清理 | 变化中 |
| 信箱 `/mail` | 按对话显示的信件、写信、待指派 | 变化中 |
| 工作项 `/work` | 工作项与收集箱；「流程」视图按 design / review / plan / doing / verify 分列显示进行中的流程（停留过久标黄，v0.225.0） | 变化中 |
| Issues / 记忆 `/memory` | tracker 的 issue 与记忆浏览编辑，跨项目搜索；记忆「待整理」视图 | 稳定 |
| Issue 详情 `/issues/:id` 与 `@引用` 链接 | 独立 issue 详情页（查看 / 编辑 / 评论，带版本号防覆盖）；Issues 页「全部项目」跨仓库列表；计划、待办、issue 与 markdown 内容里的 `@job-…` / `@plan-…` / `@issue:<id>` 等变成跳转链接（v0.231.0） | 新增 |
| 统计 `/dashboard` | 任务、耗时、用量等统计 | 未标注 |
| Runners / Agents / 项目 / Tunnels | 执行机（同一 `worker_id` 被顶替时提示）、agent 健康度与探针、项目表单、隧道 | 稳定 |
| 设置 | 配置编辑与重读 / 重启 server、用户、通知、权限、扩展（菜单隐藏 `web.nav_hidden`） | 稳定 |

## 运维

| 子项 | 说明 | 主要入口 | 稳定程度 | 文档 |
|---|---|---|---|---|
| init | 生成 server / worker / client 配置；安装 hooks 与 skill。默认写到用户级全局位置（`<config-dir>/`、`~/`），`-p/--project` 写到当前目录（v0.227.0 起；此前默认当前目录、`-g` 写全局） | CLI `init [server\|worker\|client]`、`init hooks`、`init skill`；缺失 agent CLI 时给出安装提示 | 稳定 | [guide/en/getting-started.md](guide/en/getting-started.md) |
| doctor | `worker doctor` 自检；`doctor --bundle` 导出脱敏诊断包（版本、运行模式、脱敏配置、日志尾部、worker / agent 状态） | CLI `doctor --bundle [-o] [--lines]` / `doctor --print`；`worker doctor` | 稳定 | [../skills/gofer-usage/references/troubleshooting.md](../skills/gofer-usage/references/troubleshooting.md) |
| config | 查看、校验、编辑、拆分、lint 配置；运行时扩展设置存数据库 | CLI `config info\|show\|validate\|edit\|split\|lint`、`settings ls\|get\|set\|reset\|export\|import`；Web 配置管理页 | 稳定 | [runbook/config-split-and-lint.md](runbook/config-split-and-lint.md)、[runbook/2026-07-03-web-config-edit-runbook.md](runbook/2026-07-03-web-config-edit-runbook.md) |
| 配置热重载 | 见「执行机与网络」配置重载；server 也可 `SIGHUP` | CLI `serve reload`、`worker reload` | 稳定 | operations.md |
| 配置存储模式 | 配置文件带 `config_store: {id}` 标记时，条目（项目、agent、runner、role、MCP 注册表）存在 server 数据库里、启动时叠到文件上；文件优先，被文件遮蔽的库副本可清理；会执行命令的字段（hooks、triggers、`verify` 等）只能改文件；没有标记的部署与以前完全一样 | 标记由 `init server` / `config migrate` 写入；HTTP `GET /v1/config` 的 `store` / `entry_sources`、`DELETE /v1/config/entries/{path}`；Web 配置页的模式、来源徽标与「清理库里的值」 | 变化中 | [../skills/gofer-usage/references/server-config.md](../skills/gofer-usage/references/server-config.md)、[reference/http-api.md](reference/http-api.md) |
| 配置迁移与导出 | `config migrate` 把文件模式部署迁入数据库（条目改立即生效的入库、重启级与高危项留文件、非根管理员迁入用户表、先备份、读回核对不一致就整体回滚）；`config export` 导出合并后的配置 YAML（默认按字段表打码） | CLI `config migrate [--dry-run] [--root-admin <id>]`、`config export [--include-secrets] [-o <file>] [--offline]`；HTTP `POST /v1/config/migrate`、`GET /v1/config/export` | 变化中 | [../skills/gofer-usage/references/server-config.md](../skills/gofer-usage/references/server-config.md)、[reference/http-api.md](reference/http-api.md) |
| 配置存储的高危项与需重启项 | 条目内会执行命令 / 带凭据的字段与整条高危条目（hooks、triggers、`update`、`mcp_servers`、`http_proxy`、`peer-http` runner、项目的 `verify` 等）只能在数据库里改，且需权限 `config.exec.write`（危险级、默认只给根管理员、不能授给会话）；启动时才读的条目（`schedule`、`pty`、`server.governance`、`web_base_url` …）写入后只存库，重启才生效（`pending_restart`）；读视图统一打码（秘密为 `***`，worker token 只存哈希） | HTTP `GET/PUT/DELETE /v1/config/exec[/{path}]`、`GET /v1/config` 的 `pending_restart` / `restart_entries`；Web 设置「高危配置」页、配置页字段级「改后需重启 / 重启后生效」标记 | 新 | [../skills/gofer-usage/references/server-config.md](../skills/gofer-usage/references/server-config.md)、[reference/http-api.md](reference/http-api.md)、[design/2026-11-03-config-into-db-design.md](design/2026-11-03-config-into-db-design.md) |
| 配置存储的离线修复 | server 起不来时先停 server、直接读写库：看库摘要（id / 条目数 / 用户数）、给空库换新 id 并改文件标记、逐条严格校验并列出坏条目、删单条坏条目、配置文件丢了时用 `--adopt-store` 接回库并重发根管理员 token | CLI `config store show\|rebuild --offline`、`config doctor --offline`、`config entry rm <path> --offline`、`init server --adopt-store <id> --db <库>`；`auth caller repair --offline` | 变化中 | [../skills/gofer-usage/references/server-config.md](../skills/gofer-usage/references/server-config.md) |
| 受管 server 服务 | Windows 登录任务 / Linux systemd 注册、启停、状态、日志、升级二进制；`serve status` 按真实状态返回退出码（0 正常、1 检查本身出错、3 未运行、4 部件故障、5 待配置），`--json` 带 `state` 与 `exit_code`，文本输出末行 `state=…`（v0.214.0） | CLI `serve register\|start\|stop\|restart\|status\|logs\|uninstall\|upgrade`；Web 设置「重启 server」 | 稳定 | [runbook/2026-10-08-serve-management-runbook.md](runbook/2026-10-08-serve-management-runbook.md) |
| 一键更新 | 检查并应用更新，等待空闲后升级 | CLI `serve upgrade`、`worker upgrade`（更新检查与应用的具体命令以设计稿为准） | 未标注 | [design/2026-10-13-update-apply-design.md](design/2026-10-13-update-apply-design.md)、[design/2026-10-14-update-wait-idle-design.md](design/2026-10-14-update-wait-idle-design.md) |
| 日志 | server 日志 `<config-dir>/run/serve.log`（可按 job / 信件 / 会话 id 查经过）；CLI 请求失败日志 `run/client.log`；hook 日志 `run/hook.log`；job 的 stdout / stderr 分流 | CLI `serve logs`、`job logs` | 稳定 | troubleshooting.md；job-advanced.md「日志」 |
| 直接调 API | 用同一套地址与 token 调任意 `/v1` 路由 | CLI `tool api` | 稳定 | commands.md「tool」 |
| 指标与统计 | `/metrics`、`/v1/stats`、Dashboard | HTTP `/metrics`、`/v1/stats` | 稳定 | [guide/stability.md](guide/stability.md) |
| 证书 | 本地 CA 与 HTTPS 证书（手机 PWA 需要 HTTPS） | CLI `tool cert` | 未标注 | [runbook/https-pwa.md](runbook/https-pwa.md) |
| server 自检 | 每 60 秒检存储 / 磁盘 / 定时扫描 / 出站通知，连续失败达阈值算故障：`/health` 的 `degraded`、`/v1/stats` 的 `health_failing`、「等我」卡、`serve status` 返回 4；超过 1 秒的慢请求按阶段记耗时（`today.slow`、`workflow.detail_slow` 等），数据库写锁等待 / 持有过久记 `store.lock_wait_slow` / `store.lock_hold_slow`（v0.228.0） | HTTP `GET /v1/health/checks`；Web 设置 → 自检 | 变化中（v0.215.0） | operations.md |

## i18n

| 子项 | 说明 | 主要入口 | 稳定程度 | 文档 |
|---|---|---|---|---|
| 生成文本语言 | `server.language` / 项目 `language`（`auto` 或不配置 = 按 server 机器系统语言，探测不到用 en）决定注入 agent 的提示词、交付正文、信件提示、通知正文与落库说明的语言 | 配置 `server.language`、项目 `language` | 稳定（v0.205.0 缺省改为 auto） | [../skills/gofer-usage/references/server-config.md](../skills/gofer-usage/references/server-config.md) |
| 服务端显示文本语言 | web 请求带 `Accept-Language`，今天页、工作项、会话页、权限目录、设置说明与已迁移的 HTTP 错误 `detail` 按它出中英文；通知、Web Push 与落库说明按项目语言，否则用 `server.language`；错误体带稳定 `code`，web 按 `err.<code>` 本地化 | Web 界面语言；HTTP 头 `Accept-Language` | 阶段 3 基本完成（v0.207.0；少量业务层错误未迁移） | [design/2026-10-27-i18n-design.md](design/2026-10-27-i18n-design.md) |
| CLI 语言 | `--help` 与提示按调用方语言显示：`GOFER_LANG` > 系统语言 > 缺省 | 环境变量 `GOFER_LANG` | 阶段 3（server 与 web 文本）仍在变化 | [design/2026-10-27-i18n-design.md](design/2026-10-27-i18n-design.md) |
| Web 界面 | 中文 / 英文切换 | Web 设置 | 变化中 | web-console.md |

## 开发中（未发布）

以下均为「开发中，未发布」，不属于上面的已发布能力。已合并但未发版的改动见 CHANGELOG「未发布」段。

| 能力 | 状态 | 说明 | 设计稿 |
|---|---|---|---|
| 决策 hook D2/D3、`shadow` 试跑与交互/权限卡防过期锁 | 开发中 | 决策 hook 新增 `job.interaction`（托管 ACP 交互）与 `session.permission`（终端工具权限）裁决点；全点支持 `mode: shadow` 试跑、`allow_persistent` 护栏、按点 `on_error` 矩阵；交互/权限卡原子防过期锁（`409 stale_card` 回传 `answered_by`）与 Web 归因展示；`gofer tool hook-test` 支持 D2/D3 离线自测 | [design/2026-12-30-decision-hooks-d2-d3-design.md](design/2026-12-30-decision-hooks-d2-d3-design.md) |
| IM 入站的自动回复 | 未排期 | 入站只派一次性 job，结果经已有出站通知反馈；回复会话、回答交互、发信另立设计 | [design/2026-10-28-trigger-design.md](design/2026-10-28-trigger-design.md) |
