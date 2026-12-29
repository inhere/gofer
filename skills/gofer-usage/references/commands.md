# gofer 命令参考

> 每组命令「是什么 + 常用写法 + 去哪看细节」。完整 flag 一律以 `gofer <cmd> [<sub>] --help` 为准。连接、project key、agent / runner 的通用规则见 SKILL.md。
> 顶级命令分组：配置（`init` `config` `settings` `project` `agent` `mcp` `hook` `doctor`）· 仓库跟踪（`issue` `memory` `repo`）· 控制面（`serve` `worker` `tunnel` `auth`）· 任务（`job` `plan` `workflow` `schedule` `session` `seat` `team` `work` `thread` `steward` `template`）· 工具（`tool`）。

## 目录

- [job](#job)
- [plan](#plan)
- [workflow（别名 wf）](#workflow别名-wf)
- [issue / memory / repo](#issue--memory--repo)
- [session（别名 sess）与 hook](#session别名-sess与-hook)
- [seat](#seat)
- [team](#team)
- [work（别名 wk）/ steward（别名 stw）](#work别名-wk-steward别名-stw)
- [thread](#thread)
- [schedule（别名 sch）](#schedule别名-sch)
- [template](#template)
- [agent](#agent)
- [project（别名 p / proj）](#project别名-p--proj)
- [config（别名 cfg）](#config别名-cfg)
- [settings](#settings)
- [init](#init)
- [worker（别名 w）](#worker别名-w)
- [serve（别名 s）](#serve别名-s)
- [auth](#auth)
- [tunnel（别名 tun）](#tunnel别名-tun)
- [doctor](#doctor)
- [tool](#tool)
- [mcp](#mcp)

## job

| 命令 | 用途 | 细节 |
|---|---|---|
| `job run`（别名 `add`） | 提交 | SKILL.md；进阶 flag 见 [job-advanced.md](job-advanced.md) |
| `tool refs <id>` | 列出引用该 issue / job / plan / todo / workflow 的可见对象 | `gofer tool refs gofer-abcd`；也可用 MCP `gofer_refs` |
| `job logs <id>` / `show <id>` / `watch <id>` | 读输出 / 查状态（含 agent 自报的 `reported:` 行）/ 跟随到结束 | 「自报终态」 |
| `job diagnose <id> [--json]` | 为何结束：终止原因、续跑链与首错、阶段时间线、证据 / 未知 / 下一步 | [job-advanced.md](job-advanced.md)「诊断」 |
| `job result --decision pass\|rework\|fail\|human\|skip --reason "…" [<job-id>]` | agent 自报本次 job 的结局（没有 gofer MCP 时用它；job id 默认取 `$GOFER_JOB_ID`） | 「自报终态」 |
| `job list`（`ls`） | 列 job：`-p` `--status` `--hold pending\|decided\|any` `--tag` `--agent` `--runner` `--plan` `--session` `--since <unix秒>` `--limit` `--all` | |
| `job cancel <id>` | 取消 | `needs_review` 用 reject |
| `job set <id> --title "…"` | 改 / 清空标题 | |
| `job rerun <id>` | 原请求重提（新会话） | |
| `job resume <id> --prompt "…" [--mode …] [--agent …] [--env K=V] [--model …]` | 续跑同一个 agent 会话 | [job-advanced.md](job-advanced.md)「续跑」 |
| `job say <id> "…"` / `job end <id>` | ACP 持续会话下一轮 / 结束 | 「ACP 持续会话」 |
| `job review <id> [--tail N] [--diff]` | 验收材料一屏 | 「人工验收」 |
| `job accept <id> [--no-deliver]` / `job reject <id> --note … [--resume]` | 人工验收（`--no-deliver`：通过但不交付 worktree 分支） | |
| `job findings <id> [--create-issues]` | 汇报里「发现但不碰」各条，可逐条建 issue（web 验收面板「发现」页签也可逐条「建 issue」，建到 server 的 tracker 镜像，下次 `repo sync` 进仓库） | |
| `job approve <id>` / `job reject <id> [--reason …]` | 待批 job（`--hold`）的批准 / 拒绝，只给人用 | [hold-approval.md](hold-approval.md) |
| `job interactions <id>` / `job answer <id> <iid> <optionId>` | 工具调用审批 | 「工具调用审批」 |
| `job comment <id> "…"` / `job comments <id>` | 留评论 / 看评论（别写 `@名字`） | 「在 job 上留评论」 |
| `job worktree ls / merge <id> / rm <id>` | `--worktree` job 的 worktree | 「并行」 |
| `job deliver <id> [--mode merge\|push\|pr] [--draft\|--ready] [--branch] [--dry-run]` | 交付 `--worktree` job（合并 / 推分支 / 开 PR）或预览交付计划，也用于重试 | 「交付」 |
| `job wakeup create / list / show / enable / disable / rm` | 登记唤醒 | [files-and-wakeup.md](files-and-wakeup.md) |
| `job retry ls <id>` / `job retry cancel …` | `--retry` 的重试链 | 「故障转移与重试」 |
| `job redact` / `job secret-scan` / `job delete` | 脱敏、跨 job 秘密扫描、删除终态 job | 「脱敏」 |

`job run --timeout` 超过上限（项目 `max_timeout_sec`，否则 `server.max_job_timeout_sec`，默认 3600）会被截断：stdout 的 `submitted` 行末尾带 `timeout=3600s (clamped from 10800s)`，stderr 写明 `timeout 10800s clamped to 3600s by server.max_job_timeout_sec`（来源是项目时写 `projects.<key>.max_timeout_sec`），`job show` 的 `timeout:` 行下面是 `(timeout 14400s clamped to 5400s by server.max_job_timeout_sec)`；web 任务详情概览的 duration 行同样在生效值旁写「请求 4h00m，被 server.max_job_timeout_sec 封顶」。事后再查详情也能看出被截短过。不想被静默截断就加 `--strict-timeout`，超限时直接报错（400，写明上限与配置键）。MCP 提交结果带 `timeout_sec` / `requested_timeout_sec` / `timeout_clamped` / `timeout_limit_source` / `timeout_limit_key`，`gofer_run_job` 可传 `strict_timeout`。
`job run` 常用 flag：`-p` `-a` `--runner` `--cwd` `--title` `--prompt` `-f` `--sync` `--wait` `--wait-timeout` `--timeout` `--strict-timeout` `--plan` `--todo` `--issue` `--tags` `--env`；进阶：`--session` `--hosted` `--allow-detach` `--permission-tier` `--keep-dir-lock` `--interactive` `--read-only` `--read-dir` `--model` `--from-session` `--max-tokens/--max-cost/--max-turns` `--agent-budget-tokens/--agent-budget-cost-usd` `--verify` `--review` `--acceptance` `--scope` `--prime-keywords` `--worktree` `--lock` `--lock-wait` `--shared-dir/--exclusive-dir` `--stall-timeout` `--fallback` `--retry` `-t/--var` `--upload` `--collect` `--hold` `--source-session-id` `--rule` `--skill` `--mcp/--no-mcp` `--deliver/--deliver-branch` `--role`。`--read-dir` 可重复，目录在提交时校验为项目内或 `server.read_dir_allow` 中的只读目录。`--permission-tier auto|ask|strict`、`--keep-dir-lock` 与 `--hosted` 只对 ACP 持续会话有意义，见 [job-advanced.md](job-advanced.md)「ACP 持续会话」。

## plan

```bash
gofer plan create --title "…" [--desc …] [--project p] [--tags …] [--supervisor-session-id <sid> | --no-supervisor] [--issue <id> | --work <work-id>] [--no-stage-hint]
gofer plan list / show <id> / archive <id> / set-status <id> <status>
gofer plan set <id> [--supervisor-session-id <sid> | --clear-supervisor-session] [--tags …]
gofer plan add-todo <plan> "…" [派发字段] / set-todo <todo> [--status …] [--note …] [--append-note …] [派发字段]
gofer plan run / pause [--until <YYYY-MM-DD|Nd>] [--reason <文本>] / resume <plan>   # pause 带参数 = 观察期，到期出「等我」卡
gofer plan dispatch <todo>
gofer plan import <plan> (-f plan.md | --from-job <id>) [--assign <agent>] [--dry-run]
gofer plan attach <plan> <job-id>
gofer plan handoff <plan> [--set … | -f …] [--history] [--version N]
gofer plan brief <plan> [--json]
gofer plan ask / decisions / answer          # 决策点（人这一侧）
gofer plan comment <plan> "…" [--todo <todo>] / comments <plan>
gofer plan drive on <plan> [--level record] [--max-jobs N --max-rework N --max-hours H]   # 推进引擎（本版只有只记录）
gofer plan drive status / off <plan>                                                       # 状态 / 关闭
gofer plan drive report <plan> [--recent N]                                                # 一致率报告 + 最近动作明细（默认 20 条，0 = 不印）
```

细节（派发字段、依赖链、方案规则、决策点、自主推进、主 Agent 会话）见 [plans-workflows.md](plans-workflows.md)。

## workflow（别名 wf）

```bash
gofer workflow run <file.yaml> [-w] | run --template <name> --var k=v [-w]
gofer workflow init verify|release [--dir <仓库目录>] [--force]   # 生成起步文件
gofer workflow template ls | show <name> [-p <project>] [--source]   # ls 另显示执行次数与最近一次状态
gofer workflow template save <name> -f <file> | rm <name> [--global | --project <p>]
gofer workflow save-as-template <wf-id> <name> [--global | --project <p>]
gofer workflow list [--status …] [--template <name>] / show <id> / events <id> / cancel <id> / export <id>
gofer workflow rerun <id> --failed | --from <step> [-w]
gofer workflow pick <id> <step> <fan> [--merge [--squash] [--cleanup-others]]
```

细节见 [plans-workflows.md](plans-workflows.md)「workflow」「verify / release 起步 workflow」「内置步骤」「多 agent 对比与择优」。

## issue / memory / repo

```bash
gofer issue ready | ls [-l tag] [--stale] | show <id>... | brief <id>
gofer issue create "标题" [--type …] [-p 0-4] [-l a,b] [-d …] [--design …] [--acceptance …] [--parent <epic>] [--from <id>]
gofer issue update <id>... [--claim] [--status …] [--acceptance …] [--clear field,…]
gofer issue comment <id> "…" | close <id>... --reason "…" | reopen <id> | dep add|rm|ls …
gofer memory set <key> "…" [--kind rule|note|handoff] [--title …] [--summary …] [--tags …] [--when-*] [--global | --project <p>]
gofer memory sync --global                                 # 本机全局记忆副本与 server 双向同步（写后会自动同步）
gofer memory ls [关键字] | show <key>... | rm <key> | flag / unflag <key> | doctor | archive / restore / promote
gofer memory candidates | accept <id> --key k | reject <id>
gofer repo init | sync | status [--changed] | prime [--keywords a,b] | merge-driver [--install] | changelog-merge [--install [--file f]]
```

细节见 [tracker.md](tracker.md)。

## session（别名 sess）与 hook

```bash
gofer init hooks [--agent claude|codex|omp|jcode|agy|all] [-p] [-o <dir>] [--remove] [--prime-only] [--force]
gofer init skill [-a all] [-p] [-o <dir>] [--force]   # 默认写 ~/.claude/skills 与 ~/.agents/skills；-p 写当前目录的两处；-a all 只写已存在的 .claude / .agents，其余跳过并列出
gofer session ls | show <id> | relay on|auto|off [--session <id>] | say <id> "…" [--deliver [--takeover]]
gofer session resume <id> [--input …] [--plan] | release-takeover <id> | watch <job-id> | rm <id> | owner <id> <caller>
gofer session topic "<一句话主题>" [--scope <子路径>]… [--clear-scope] [--session <id>] | find <关键词|路径> [--path <p>] [-p <project>] [--limit n]
gofer session nudge <id> (--every <dur> | --when-stalled <dur>) -m "…" [--until …] | nudge ls / rm / pause / resume
gofer hook claude|codex|omp|jcode|agy|generic [--agent <key>] [--wait N]   # hook 执行体，由 hooks 配置调用，人不直接用；日志 <config-dir>/run/hook.log
```

细节见 [sessions-relay.md](sessions-relay.md)。

## seat

```bash
gofer seat ls [-p <project>] [--archived] [--all]                 # --all 列全部调用方的位置（需 seat.manage.others）
gofer seat add <name> [--purpose "…"] [--charter "正文" | --charter '@<仓库相对路径>' | --charter-template flow]
                     [--kind terminal|acp] [-a <agent>] [--cwd <目录>] [-p <project>]
gofer seat show <name>
gofer seat set <name> [--purpose …] [--charter … | --charter-template …] [-a <agent>]   # 值为 - 表示清空
```

```bash
gofer seat bind <name> [--ref <会话 id>] [--replace]        # 省略 --ref 用当前目录的会话
gofer seat unbind <name>
gofer seat rm <name>                                        # 归档：名字重新可用，历史保留
gofer seat open <name> [--shell sh|ps] [--restart]           # 打印回这个位置要敲的命令（acp 类给工作台线程）
gofer seat schedule <name> --cron '<表达式>' --text '<话>' [--title <名>]   # 按 cron 定时给这个位置送一段话；--ls 列出它的定时，删除用 schedule rm <id>
```

一个 seat 是项目里长期的工作位置（名字、用途、章程、目录），坐进去的会话会换，位置不变。`<name>` 在当前项目直接写名字，跨项目写 `name@project`。坐在里面的会话每次 SessionStart（启动 / 续接 / 压缩）都收到一节「常驻会话：名字（用途）」加章程正文；路径型章程由 hook 按项目根现读，改文件即生效。位置换到新会话后，新会话第一次启动额外收到一次续接告知（含最近的 work report 或计划交接）。章程只有装了 relay hook（`gofer init hooks`）的 agent 才注得进去，`bind` 会提示。`--kind acp` 的位置绑上时，若那个 job 还在跑就**立刻**送一次章程（say，带 gofer 系统前缀，命令提示「已向会话送去章程」）；已结束的 job 不送，它的 restart 会把章程放进开口 prompt。位置坐着的 job 被删除（或旧数据里指向已不存在的 job）时位置自动回到空位。细节见 [sessions-relay.md](sessions-relay.md)「常驻会话（seat）」。

## team

```bash
gofer team add <name> --leader <seat> [--brief "…" | --brief @<文件>] [-p <project>]
gofer team ls [-p <project>] [--json] / show <team> [--json]
gofer team member add|rm <team> <seat>
gofer team say <team> "…"                                   # 人发给团队（发到 team:<名字>[@<项目>] 地址）
gofer team routes|evals <team> [--limit n] [--json]         # 服务端判定记录 / leader 每轮评估
gofer team eval --outcome dispatched|idle|failed [--reason "…"]   # leader 每轮结束前记评估（只认 leader 位置上的会话 / job；idle 之后同轮不能再发团队信）
gofer team set <team> [--leader <seat>] [--brief "…" | --brief -]   # - 清空说明
gofer team rm <team>                                        # 归档：名字与位置重新可用，历史保留
```

一个团队是同一项目里一个 leader 位置加若干成员位置，靠信箱通信：人发的信点名 `@成员` 只给这些成员、没点名给 leader；成员的结果给 leader。`team show` 读花名册（leader 在前：状态、当前步骤、最近活动）与最近 10 条路由判定。`<team>` 写 id 或名字（名字按 `-p`，跨项目写 `name@project`）。细节见 [teams.md](teams.md)。

## stage

```bash
gofer stage start <issue> [--size feature|small] [--work <id>] [--repo <子目录>]
gofer stage status | done | back --reason "…" | blocked --reason "…" | approve | drop | ls   # status 等可带位置参数 <work-id>
```

一项实现类工作先开流程：当前步、步骤条、门禁缺项、退出码见 [stage.md](stage.md)。

## work（别名 wk）/ steward（别名 stw）

```bash
gofer work ls | show <id> | new | capture | set | note | park | remind | report | link | to-todo | merge | split | summarize | accept | dismiss | requests | digest | rm
gofer steward status | start | restart | stop | ask "…" | notes | review | merges | merge-accept <n> | merge-dismiss <n>
```

细节见 [work-items.md](work-items.md)。

## thread

```bash
gofer thread ls [-p <项目>] [--owner <承接方>] [--state open|idle|closed] [--source <触发名>] [--limit N] [--json]
gofer thread show <线程 id> [--events N] [--json]
```

外部线程：配了 `thread:` 块的 trigger 把同一会话 / PR 的事件归到一个线程，`ls` 看线程的来源、线程键、状态、承接方、最近事件时间和归属工作项，`show` 看它的字段与最近事件（seq / 状态 / 批次 / 摘要 / 时间）。只读；触发配置与调度规则见 [server-config.md](server-config.md)「触发」里的 `thread:` 一节。需要 `thread.read`（root 默认有；job 凭据读不到）。Web 的工作项详情同样显示这节。

## schedule（别名 sch）

```bash
gofer schedule add <job 请求 flag…> (--cron '*/5 * * * *' | --delay 30m | --at <RFC3339|unix秒>) [--webhook] [--param-def … | --params-file <yaml>] [--overlap skip|allow] [--max-runs N] [--max-failures N] [--missing-receipt-alert N] [--context on|off] [--precheck "<命令> <参数…>"] [--precheck-timeout 秒] [--precheck-skip-unchanged]
gofer schedule list / show <id> / enable <id> / disable <id> / run <id> [--param K=V …] / events <id> / rm <id>
gofer schedule edit <id> [--cron … | --at …] [--title …] [--param-def … | --params-file <yaml>] [--timeout <sec>] [--enable|--disable] [--overlap …] [--max-runs …] [--max-failures …] [--missing-receipt-alert …] [--context …] [--precheck … | --clear-precheck] [--precheck-timeout …] [--precheck-skip-unchanged] [--notify | --notify-session <sid> | --no-notify]
gofer schedule rotate-token <id>        # 换 webhook 触发 token（旧的立即失效）；没开 webhook 的计划也可用它开启
```

- **参数**：`--param-def 'NAME[:type]=default[#说明]'`（可重复，type = `string`（默认）/ `int` / `bool`），`choice` 这类带可选值列表的用 `--params-file <yaml>`（格式是 `[{name, type, default, desc, choices}]`）。两种写法互斥。名字必须是环境变量名（`^[A-Z_][A-Z0-9_]*$`，不能以 `GOFER_` 开头），最多 20 个。
- **参数的传递方式**：值只作为 job 的环境变量传入（不拼进命令行、不替换 prompt），脚本自己读 `$env:NAME` / `$NAME`。叠加顺序：计划里存的 env < 参数默认值 < `schedule run --param` 给的值；cron 触发与 webhook 触发用默认值。一次性临时改参数：`gofer schedule run <id> --param CLEAN_APPLY=1`（给未声明的键会 400 并列出可用参数）。`schedule show` 列出参数声明。
- **每次运行结束通知会话**：`schedule add` 带 `--notify`（当前 agent 会话）或 `--notify-session <sid>`，每次运行结束都通过 messenger 告诉那个会话；已有调度用 `schedule edit --notify-session <sid>` 打开、`--no-notify` 关掉。会话届时已不在只丢弃这条通知（job 上记 `job.notify_dropped`），运行照常。
- **`schedule edit` 只能改调度自身的设置**：cron / 一次性时间（改了会重算下次触发）、标题、参数声明、启停、超时、叠跑策略 / 运行上限 / 失败暂停 / 跨轮上下文与前置检查。命令 / agent / runner / project 不能在这里改——那算另一个任务，删掉重建（webhook token 会换）。
- `--webhook`：给计划一个外部触发入口（不需要 gofer 的 bearer token）：
  `curl -X POST -H 'X-Gofer-Trigger-Token: <token>' 'http://<server>/v1/schedules/<id>/trigger'`（也可 `?token=<token>`）。语义同 `schedule run`（立即跑一次、不改下次触发时间）；token 错 → 401，同一计划 10 秒内重复触发 → 429。
- **token 归属**：计划属于创建它的 caller。别人（非 owner、无 `schedule.manage.others`）`list` / `show` 时只看到 `trigger_token` 的前 4 位、其余打 `*`，`rotate-token` 的响应同样掩码。
- **`schedule run` 用当前调用方的身份**提交（job 的 caller 就是执行 `run` 的人，并发 / 限流按该 caller 算）；计划里存的请求仍归属创建者，cron 与 webhook 触发的按创建者提交。
- 定时与唤醒的时刻按服务端本地时区显示并带偏移。

### 运行健康：叠跑、次数、失败暂停

- **叠跑（`--overlap`）**：`skip` = 上一轮还没结束就跳过这一轮；`allow` = 照常提交。判定看同一调度下有没有未结束的 job（排队中、执行中、断线恢复中、等目录锁、等输入、等批准、等作答、因升级而停放）；`needs_review` 算已结束（活干完了，只差人验收），job 记录已被清理也算已结束。立即运行与 webhook 触发同样受这条策略约束：`schedule run` 在上一轮没结束时被服务端拒绝（退出码非零，消息写明是哪个 job 还没结束）。
- **最多运行次数（`--max-runs N`）**：定时触发累计满 N 次后自动停用（`0` = 不限）。
- **连续失败自动暂停（`--max-failures N`）**：定时触发连续失败满 N 次后自动停用（`0` = 不暂停），并进「等我」（标「定时任务已暂停」，可直接「启用」）。
- **巡检回执（`--missing-receipt-alert N`，新建默认 3，`0` = 关）**：定时跑的 agent job 结束前应调 `gofer_submit_result`（没有 gofer MCP 时用 `gofer job result`）。这一轮没有新内容就报 `skip` 并写明理由（必填，写「查到了哪、依据是什么」，下一轮能从 `GOFER_PREV_RECEIPT` 读到）：这一轮不发结束通知（webhook、桌面、web 推送、`--notify` 的会话通知）、不进「等我」，`schedule events <id>` 里记一条 `schedule.run_skipped`（原因 `receipt_skip`，带它写的理由）。有内容就照旧报 `pass` / `rework` / `fail` / `human`。连续 N 轮定时运行结束（`done`）却**没有调用过**回执，「等我」出一张「巡检没有回执」卡（同时记 `schedule.receipt_missing`），计数清零重来；之后任一轮报了任何结论，卡就消失。gofer 只认 `gofer_submit_result` 的结果，**不会**从回复正文里猜（正文写「无新内容」但没报回执，照样算没有回执）；exec job 不能报，不计入；非定时启动的 job 报 `skip` 按 `pass` 记录并在 job 上留一行提示。`schedule show` 的 `receipts` 行显示当前连续未报轮数与阈值。
- **只统计定时触发**：次数与连续失败只算 cron 到点的那些运行；`schedule run` 与 webhook 是人工 / 外部行为，不计入也不清零。`failed` / `timeout` 让连续失败加一（提交就被拒、前置检查失败也算一次），`done` / `needs_review` 清零，`cancelled` / `rejected` 不算。一次性（`once`）调度不使用这三个计数。
- **人工切开关清零**：手动切一次启停（`schedule enable` / `disable`、`schedule edit --enable/--disable`、web 上的开关、今天页卡片的「启用」）会把连续失败数与暂停原因清零；已经跑掉的次数 `runs` 不清——要继续跑就调大 `--max-runs`。
- **新建与已有调度的默认值不同**：新建的调度默认 `overlap=skip`、`max_failures=3`、`context=on`；升级前就存在的调度在升级后保持原行为（`overlap=allow`、不因失败暂停、`context=off`），要这些保护就逐个 `schedule edit` 打开。
- **投递到 seat 的定时**：`gofer seat schedule <name> --cron … --text …` 建的定时，目标是 `seat:<id>`，到点把话送给**那一刻**坐在位置里的会话（`schedule list` 的 `TARGET` 列、`show` 的 `target` / `last_result` 可见；`delivery_state` 是同一个结果的新口径：`offline` = `queued`，`delivered` / `restarted` = `sent`，`failed` = `failed`）；它不提交 job，沿用 cron、catch_up、失败计数与自动暂停。会话离线 / 已结束、位置空着时话排进队列（每位置每定时只留一条），绑进会话或会话重新上线时立即补送（周期扫描兜底），超过 24 小时丢弃。靠周期扫描补发时，同一位置因同一原因（如 `no_tmux`）持续发不出去会退避：间隔从 30 秒起逐次翻倍、最长 10 分钟，只记 DEBUG；会话重新上线或重新绑定会立即重试一次。seat 归档或删除后，指向它的定时被停用（`paused: seat_archived` / `seat_deleted`），不会静默删除。
- **`schedule list` / `show` 看到什么**：列表的 `RUNS` 列是「n / 上限」（没设上限只写 n）；`show` 另有 `overlap`、`context`、`runs`、`failures`（`3 consecutive (pauses at 5)` / `0 consecutive (never pauses)`）、`precheck`，以及 `enabled` 上的暂停原因（`false (paused: failures)` / `false (paused: max_runs)`）。发生了什么看 `schedule events <id>`：`schedule.run_skipped`（这次没提交、不是失败；原因 `receipt_skip` 是这一轮跑完后自己报了 skip）、`schedule.receipt_missing`（连续多轮没有回执）、`schedule.run_failed`（这次没能提交）、`schedule.paused`（gofer 自己停的）、`schedule.run_now`（有人手动立即运行）。

### 前置检查（到点先跑一遍再决定）

`--precheck "<命令> <参数…>"` 让 server 在每次到点、提交 job 之前先跑一条命令（`--precheck-timeout` 秒，默认 60、上限 300；`--precheck-skip-unchanged` 输出没变就跳过）。

- **结局看退出码**：`0` = 正常提交；`2` = 这一轮跳过（不算失败，也不会触发补跑）；其它退出码或超时 = 这一轮算失败（计入连续失败，可能因此自动暂停）。检查还在跑时 server 关机 / 停机，这一轮记一条 `schedule.run_skipped`（原因 `server_stopped`），既不算失败也不计运行次数。
- **不经 shell**：argv 直接执行，`argv[0]` 按 server 进程的 PATH 解析，命令里的 `>`、`|`、变量展开都不会生效（要 shell 就自己写个脚本再调它）。CLI 的 `--precheck` 按空格切参数，参数里带空格时改用 web 表单（一行一个参数）或 HTTP 的 `precheck.argv` 数组。
- **只在 server 本机执行**，cwd 是项目的执行目录；runner 是 worker / 对端的调度不能设置（会 400）。
- **输出怎么用**：stdout 末尾 4KB 作为环境变量 `GOFER_PRECHECK_OUTPUT` 传给 job；任务书模板可用 `{{precheck_output}}`。stderr 不保留、正文不进日志与事件（只记退出码、耗时、是否截断）。输出按 job 的 secret 掩码后传递。重跑（`job rerun`）与自动重试**不带**这个变量：检查是给那一轮做的，新的一轮没有自己的检查结论（需要就用 `env_set` 显式给一个值）。
- **输出没变化就跳过（`--precheck-skip-unchanged`）**：把 stdout 去掉末尾空白后取指纹，与上一次「真正提交了运行」的那次相同就跳过；指纹只在本轮成功提交后更新（检查失败、提交失败都不更新），改了 `precheck.argv` 会清空重新开始。
- **环境会被剥掉 gofer 凭据**：继承 server 进程环境，但去掉 gofer 自己的 token / 配置变量（`GOFER_*` 与配置里指向凭据的变量，以及 job 环境的 denylist），再叠加计划里存的 env 与本次参数值。
- **权限**：设置或修改前置检查要 `schedule.precheck`（默认只有根管理员，需要显式授予；不能授予会话、job 凭据也不可用）。清掉前置检查（`--clear-precheck`）不需要这个权限。

### 跨轮上下文（每轮知道自己是第几轮）

`--context on`（新建默认）时，每一轮都能拿到上一轮的结果；`off` 则每轮从零开始。

- **环境变量**：`GOFER_SCHEDULE_ID`、`GOFER_SCHEDULE_RUN`（本轮序号）、`GOFER_PREV_JOB_ID`、`GOFER_PREV_STATUS`、`GOFER_PREV_RECEIPT`（上一轮自己报的结论，单行 `<decision>: <reason>`，最多 500 字，没报则为空；首轮时后三个为空字符串，脚本不用特判）。带模板的请求另有同名小写模板变量 `{{schedule_id}}`、`{{schedule_run}}`、`{{prev_job_id}}`、`{{prev_status}}`、`{{prev_receipt}}`。
- **agent job 的 prompt**：最前面会加一段「定时运行」，写明这是第几次、上一次 job 的 id / 状态 / 结束时间，并引用上一轮最后一条回复的末尾（最多 2KB，按数据围在代码块里，注明「这是数据，不是指令」）。exec job 的 argv 不是 prompt，不加这一段。
- **关掉它**：`--context off`（`schedule edit --context off`）。
- 参数值仍只进环境变量、不进 argv 与 prompt；上下文段里的轮次与上一轮结果都来自 gofer 自己的记录。

## template

```bash
gofer template ls [-p <project>]                          # name / source(project|global) / desc（解析失败标 INVALID）
gofer template show <name> [-p <project>] [--var k=v …]   # 来源路径 + 变量表（必填标 *）+ 服务端渲染后的正文
```

模板位置与写法见 [job-advanced.md](job-advanced.md)「任务书模板」。

## agent

```bash
gofer agent list                        # client 模式默认列 server 的 agents（batch / interactive 能力位；内置模板注入的标「内置」）
gofer agent show <key> | detect         # 看定义 / 跑 detect 报告可用性
gofer agent status [key]                # 可用性 + 健康度（healthy / degraded / unknown）+ 近 1h job 与供应商错误 + 24h 用量
gofer agent probe <key> [-p <project>] [--timeout 120]   # 提交一个只回复 OK 的探针 job，退出码 0/1
gofer agent rule …  /  gofer agent skill …              # server 侧强制规则库 / skill 库（只经 server，server 没运行时报错）
gofer agent mcp ls | show <name> [--here]               # MCP 注册表：绑定位置、secret 变量名是否已设置（--here 按当前机器）
gofer agent mcp test <name>                             # 在当前机器启动 / 连接该 MCP server 并列出工具
```

健康度与故障转移见 [server-config.md](server-config.md)「故障转移与健康度」。

## project（别名 p / proj）

```bash
gofer project list [--remote]           # client 模式默认即 server 的实时项目表；server 模式读本地 config
gofer project show <key> | validate <key>
gofer project add / remove <key>        # 本机配置（client 模式拒绝）；内置 default 项目不能删
```

POLICY worker 上 `project list` 列映射后的本机路径。

## config（别名 cfg）

```bash
gofer config info                       # 解析出的 config 路径 + 关键 ENV + 关键设置
gofer config show <project>             # 某 project 合并后的有效配置
gofer config validate server|worker     # 校验；worker 按模式给判据 + 校验 roots
gofer config edit [--key agents]        # $VISUAL / $EDITOR 打开；--key 打开该段所在的文件（配置拆分后）
gofer config split [--keys agents,projects] [--dir config.d] [--dry-run]   # 把大段搬到单独文件并 include
gofer config lint [server|worker] [--fix]  # 找出删掉也不影响生效配置的键（--fix 删除）与可改写成 extends: builtin 的 agent；worker 查 worker.yaml
gofer config migrate [--dry-run] [--root-admin <id>]        # 把文件模式部署迁入数据库（server 执行，根管理员）
gofer config export [--include-secrets] [-o <file>] [--offline]   # 导出合并后的配置 YAML（默认打码）
gofer config store show|rebuild --offline  /  config doctor --offline  /  config entry rm <path> --offline [--yes]   # 离线修复（先停 server）
```

`migrate` / `export` / `store` / `doctor` / `entry` 与 `config_store` 标记的关系见 [server-config.md](server-config.md)「配置存储模式」；没有标记的部署不需要它们。

## settings

运行时可在数据库里调的扩展设置（降噪阈值与排除名单、提示词覆盖）。存在 **server 的数据库**里，所以这些命令走 HTTP，对 server 所在机器生效、对每台客户端同样可见；改完立刻生效（本进程即时，别的进程 5 秒内）。

```bash
gofer settings ls [--json]                        # 键、类型、是否改过、当前值（--json 给完整条目：默认值、上下限、谁改的）
gofer settings get <key> [--json]                 # 打印当前值：字符串原样、列表一行一个
gofer settings set <key> <value>                  # 列表用逗号分隔："demo,sandbox"
gofer settings set <key> --file <path|->          # 多行值（提示词），- 读 stdin
gofer settings reset <key>                        # 删掉存储值，回到内置默认
gofer settings export [-o <file>]                 # 只导出「改过」的键（YAML），用于备份 / 搬到别的机器
gofer settings import <file|-> [--yes]            # 默认预览：逐键 新增/修改/不变/拒绝及原因；--yes 才写
```

- 读要 `settings.read`（默认给 users），写要 `settings.write`（不默认授予）；受限调用方能读不能写。
- 值按键注册的类型校验，越界 / 类型不符 / 正则不合法都会被拒（非零退出，带原因）。
- 写入记入审计（`gofer auth audit`）：键 + 新旧值摘要。

## init

```bash
gofer init [server|worker|client]       # 从内置模板生成配置（默认 server），默认写到用户级全局位置；client 只生成 <config-dir>/.env
gofer init server --store                            # 新装进存储模式（默认是文件模式，不写标记）
gofer init server --adopt-store <id> --db <库文件>   # 配置文件丢了、库还在：接回并重新生成根管理员 token（见 server-config.md）
gofer init -p worker                    # -p/--project：写到当前目录（./worker.yaml），而不是全局 config 目录
gofer init [-p] skill [-o <dir>] [--force]   # 装本 skill：默认写 ~/.claude/skills 与 ~/.agents/skills；-p 写当前目录的两处
gofer init hooks …                      # 见 session
gofer worker init --server <addr> --id <id> [--admin-token …] --yes   # worker 接入向导，见 operations.md
```

`init server` 写在默认查找路径（`<config-dir>/config.yaml`，或 `$GOFER_CONFIG` 指向的文件）时不打印 `GOFER_CONFIG` 提示——任意目录都能找到它；写到别处（`-p` 的 `./.gofer.yaml`、`-o <其它路径>`，或不在默认查找链上的路径）才打印 `tip: run export GOFER_CONFIG=…`。

## worker（别名 w）

```bash
gofer worker ls | show <id> | projects <id>
gofer worker add <id> | remove <id>
gofer worker join --server <addr> [--id <提议 id>] [--labels a,b] [--roots from=to]… [--start] [--yes]   # 自助注册（需 server 开启 worker_enrollment）
gofer worker reload <id> [--reason …] | reload --local [<id>]
gofer worker upgrade <id> [--source auto|server|mirror] [--version <X.Y.Z>] [--file …] [--force] [--no-wait]
gofer worker [-d] [--worker-config <path>] | init | doctor | stop [<id>]   # 在 worker 机器本机用
gofer worker service register [--id <id>] [--start] | start | stop | status [--json] | uninstall [--purge]
```

`worker show` 除了连接状态、版本、在跑 job 数，还有一行 `last_replaced`：同一个 `worker_id` 被**另一个进程**（instance_id 不同）顶替掉连接的时刻、新旧 instance_id 与远端地址（重启、升级的一次性交接不算）。看到它基本就是两个进程用同一个 worker_id 在互顶，处理办法见 [operations.md](operations.md)「同一 worker_id 的两个进程互顶」。

`worker service` 把本机这个 worker 登记成**用户级**系统服务（Linux systemd `--user`、Windows 登录任务；macOS 暂不支持，用 `worker -d`）：`register` 只登记（`--start` 登完就起）、`status` 退出码同 `serve status`（未登记但 `run/worker-<id>.pid` 指向活着的 `worker -d` 后台进程时报 `running`/0 并标 `mode: 后台进程`，残留 pidfile 报 `stopped`/3 并提示已过期，两者都无才是 `unconfigured`/5）、`uninstall` 只摘登记而 `--purge` 连 worker.yaml 与 `.env` 里的 token 一起删。它管的就是 `<config-dir>/worker.yaml`，所以没有 `--worker-config`；`worker stop` 停的是 daemon 模式的后台进程，不是它。详见 [worker-config.md](worker-config.md)「常驻为系统服务」。

细节见 [operations.md](operations.md)、[worker-config.md](worker-config.md)。

## serve（别名 s）

```bash
gofer serve [-d] [-c <config>] [--addr …] [--no-web]   # 起 server（-d 后台，日志 <config-dir>/run/serve.log）
gofer serve stop | reload -c <config>
gofer serve register -c <config> [--start] | start | stop | restart | status [--json] | logs | uninstall | upgrade --binary <file>
```

`serve status` 的退出码可直接用于脚本与监控：`0` 正常、`1` 检查本身出错、`3` 未运行、`4` 部件故障、`5` 待配置（各档判据见 [operations.md](operations.md)「受管 server 服务」）。没有受管登记时，它会看 `serve -d` 的 pidfile（`<config-dir>/run/serve.pid`）：指向活着的后台进程报 `running`/0 并给出 `mode: 后台进程（非托管服务）`、pid、日志路径、监听地址与版本（能取到就取）；残留 pidfile 报 `stopped`/3 并提示已过期；两者都无才是 `unconfigured`/5。`--json` 额外给 `state`（`running` / `stopped` / `degraded` / `unconfigured`）、`exit_code` 与（有过异常退出时）`last_exit`，以及后台进程时的 `background` / `daemon_stale` / `pidfile` / `listen_addr`；文本输出末行是 `state=…`，`config:` 行给出本次 CLI 按查找链实际解析到的配置文件（默认查找路径上的也会列出来）。`doctor` 复用同一份检查但行为不变。

受管服务与升级见 [operations.md](operations.md)「受管 server 服务」。

## auth

```bash
gofer auth whoami [--json]     # 本 token 是哪个调用方、是否根管理员、持有哪些权限及来源
gofer auth routes [--json]     # 服务端每条路由的声明与需要的权限
gofer auth grant renew <grant-id> --for 4h   # 把一条仍然生效的会话授权往后延（最长 24h）
gofer auth audit [--caller <id>] [--route <text>] [--status ok|fail]   # 管理操作审计：谁调了哪条写路由、结果如何
                 [--since 24h|2026-11-01] [--until …] [--cursor N] [--limit 50] [--json]

gofer auth caller add <id> (--ceiling-* … | --no-ceiling) [--expires 90d|2026-12-31|never]   # 新增用户，token 只打印一次
gofer auth caller ls [--json]                               # 来源 / 状态 / token 提示 / 到期 / 最近使用 / 上限 / 配额
gofer auth caller rotate <id> [--expires …]                 # 换 token（旧 token 立刻失效；不写到到期就保留原值）
gofer auth caller disable <id> | enable <id>                # 停用 / 启用
gofer auth caller set-ceiling <id> (--ceiling-* … | --no-ceiling)
gofer auth caller set-limits <id> [--max-concurrent-jobs N] [--rate-limit N] [--rate-burst N]
gofer auth caller audit [--limit 20]                        # 谁改了什么（打码后的前后值）
gofer auth caller repair <id> --offline [--force]           # server 起不来时修坏行（先停 server；持数据库锁）
```

- `whoami` 报的是**服务端**的判定结果：每项权限的来源是 `root`（根管理员）/ `config`（由配置推出，只读）/ `db`（数据库授权，并给出是哪条授权给的）；`--json` 给脚本用。权限不够时的 403 正文让人跑的就是它。它还会打印这个请求附带的**会话 id 与来源环境变量**（`GOFER_SESSION_ID` 或唯一那个 agent 会话变量；多个不一致就不带），靠会话授权拿到的权限就在同一份列表里（见 [sessions-relay.md](sessions-relay.md)「会话授权」）。
- `routes` 与生成文档 `docs/reference/permissions.md` 同一份数据，但来自正在跑的那个二进制。详见 [server-config.md](server-config.md) 末尾的权限段。
- `auth audit` 是**管理操作审计**（与 `auth caller audit` 那张调用方改动表不是一回事），需 `audit.read`（默认只有根管理员）：每行是时间 / 调用方 / 状态码 / 路由模板 / 资源 id / 错误摘要，**被拒的写请求也在里面**。筛选项：`--caller` 精确、`--route` 是子串、`--status` 只收 `ok` / `fail`、`--since` / `--until` 接 `24h` 这类时长或日期，分页把上一页打印的 `--cursor` 填回去。保留期是 `server.audit_retention_days`。详见 [server-config.md](server-config.md)「管理操作审计」。
- `grant renew` 是这组里唯一的授权**写**操作（新增与撤销授权在 web 上做）：授权快到期时把同一条授权的到期时间往后挪，不重新发一条，所以范围不会变。用法与生效条件见 [sessions-relay.md](sessions-relay.md)「会话授权」。
- `auth caller` 是**瘦客户端**，全部经 server（不直接写库、不改配置文件），需根管理员；新用户下一个请求就能用，不用重启。`add` / `set-ceiling` 必须给一块 `--ceiling-project` / `--ceiling-runner` / `--ceiling-worker` / `--ceiling-agent`（可重复，glob）加上 `--ceiling-allow-exec` / `--ceiling-global-memory` / `--ceiling-read-only`，或明确 `--no-ceiling`；给空上限块或两样都给都报错。**不写 `--ceiling-runner` = 不允许本机 runner**（只允许远程 worker）。`--expires` 只对入库用户有效（配置文件里的用户不会过期）：`90d` / 时长 / `2026-12-31` / RFC 3339 或 `never`（默认），`rotate` 不写就保留原到期；到期的 token 一律 401，到期前 7 天在「等我」出卡。`auth caller ls` 的状态列会对过期用户显示 `expired`（web 用户页同口径显示「已过期」），而不是 `active`；过期与 `disabled` 的区别：轮换一个新 token 并给新的到期时间就恢复可用，不用先启用。`repair` 必须带 `--offline`，且只在 server 停着时用：它只把这一行改得更严（坏上限 —— 最严上限、坏配额清空、坏名字清空、行转停用），不删行、不动 token 哈希。详见 [server-config.md](server-config.md)「用户入库」。

## tunnel（别名 tun）

```bash
gofer tunnel forward -w <worker> [udp/][bind:]lport:host:port …   # 本机端口 → worker 所在网络的目标；可多条（逗号或空格分隔）
gofer tunnel forward -w <worker> socks/1080                       # 本机 SOCKS5 / HTTP CONNECT 代理：目标按连接选，浏览器 / curl 直接用原地址
gofer tunnel forward -w <worker> =<ip>:<port>                     # 同地址转发：本机 <ip>:<port> → 远端同一地址（先把 <ip> 挂到本机环回网卡）
gofer tunnel forward --name <preset>                              # 用保存的预设
gofer tunnel save <name> -w <worker> <spec…> [--note …] | saved | forget <name>
gofer tunnel check -w <worker> [udp/]host:port                    # 只验 worker 能否建到目标的连接
gofer tunnel ls                                                   # 在线转发进程 + 活动隧道
gofer tunnel stop <forwarder-id>                                  # 让任意机器上的 forward 进程退出（下次心跳内，≤30 秒）
```

- 目标必须在 worker 的 `tunnel.allow` 白名单内。web Tunnels 页可启动 / 停止 server 预设（server 本机托管转发，`autostart: true` 随 server 恢复监听；停一个正在跑的托管预设只有它的**启动者本人或根管理员**可以，升级前的存量 autostart 预设按它的 `updated_by` 算启动者、那个调用方已不在配置里时只有根管理员能停），也可远程停止外部 forward（只有登记者本人或管理员；旧版 forward 只能去那台机器 Ctrl+C）。
- `socks/` 只能绑环回地址；每条连接仍按真实目标受 worker 白名单约束，被拒时客户端收到 SOCKS5 回复码 / HTTP 状态。只支持 CONNECT（无 UDP、无普通 HTTP 代理）；域名目标由 worker 解析，白名单的 CIDR 条目只匹配 IP。浏览器并发连接多，worker 的 `tunnel.max_conns`（默认 8）建议调到 32 以上。
- `=<ip>:<port>` 让本地服务按真实地址连接；启动前检查监听地址是否属于本机，不在会报错并给出添加环回地址的命令。
- 日志与「慢在哪」的判读见 [troubleshooting.md](troubleshooting.md)「隧道慢 / 不通」。

## doctor

```bash
gofer doctor --bundle [-o <path>] [--lines 500]   # 导出脱敏诊断 zip（默认日志尾部 500 行）
gofer doctor --print                              # 只打印清单与摘要，不创建文件
```

诊断包只包含版本 / 系统 / 运行模式、脱敏配置与 `.env` 路径、日志尾部、worker / agent 状态、受管服务状态与 server 自检结果（`health-checks.json`）；不会收集 token 原值、对话、信件或记忆。上传前仍应检查清单和内容。

## tool

```bash
gofer tool cp <src> <dst> [--force] [--timeout 600]      # 单文件对拷，恰一端是 <runner>:<project>/<路径>
gofer tool xfer ls | show <id> | rm <id>                 # 传输暂存区
gofer tool cert [--out-dir <dir>] --hosts <DNS或IP,…>     # 本地 CA + HTTPS 证书
gofer tool stats-backfill [--since 30d] [--force]        # 给老 job 补算 Dashboard 指标（管理员）
gofer tool hook-test <name> [--point job.submit|job.deliver] [--input sample.json]   # 用样例输入试跑一个决策 hook（本机配置，不提交任何东西）
gofer tool trigger ls | show <name> [-n 5]               # 入站触发器的脱敏视图与最近投递（需要 trigger.read；也可用 MCP gofer_trigger_list / gofer_trigger_show）
gofer tool trigger invoke <name> --body <file|-> [--id <事件号>] (--secret-env <变量名> | --secret-stdin) [-H Name=Value]…   # 给请求体签名并调 invoke 入口自测（密钥不进参数、不回显）
gofer tool delivery <id> [--json]                           # 按投递 ID（GOFER_DELIVERY_ID）查询一条出站通知投递状态（job/会话/工作项，不含正文，需要 config.read）
gofer tool bg-agent ls [--json] | reset <summarizer|steward|job_check>   # 后台 agent 的会话与当日统计（需要 settings.read）；reset 让下一次运行新开会话（需要 settings.write，不改配置、不中断进行中的运行）
gofer tool api [-X METHOD] <path> [-f key=value]… [-F key=@file]… [--input file|-] [-q <路径>] [-i]   # 直接调 server 的 HTTP API
gofer tool proxy --to <server-url> [--listen 127.0.0.1:18767] [--all]   # 单目标反向代理，默认只放行 /g/ 访客路由（容器里加入用，见 [guest.md](guest.md)）
```

`tool api` 用和其他命令同一套地址与 token，`path` 写 `jobs` 或 `/v1/jobs` 都行：`-f` 组 body（GET 时变 query，值能当 JSON 解析就按 JSON 发），`-F key=@file` 把文件内容作为字符串值，`--input` 给原始 body；`-q 'jobs.*.id'` 取响应里的值（路径语法 `top.sub` / `jobs.0.id` / `jobs.*.id`，字符串原样、其余 JSON），`-i` 打状态行与响应头；非 2xx 退出码非零、错误体打到 stderr。

传文件见 [files-and-wakeup.md](files-and-wakeup.md)；HTTPS 见 [operations.md](operations.md)「HTTPS 入口」。

## mcp

- `gofer mcp [--project <key>|auto] [--standalone]`：stdio MCP server，给 agent 用 gofer 的工具（`gofer_run_job`、`gofer_get_job`、`gofer_add_todo`、`gofer_ask_human`、`gofer_ask`、`gofer_issue_brief`、`gofer_memory_flag`、`gofer_work_report`、`gofer_wakeup_create` 等）。连着 server 时走 server 的鉴权；`--project` 把工具收窄到一个项目；`--standalone` 强制进程内模式（client 模式下拒绝）。
- `gofer_ask` 不在操作者面里，只出现在**持续会话**（`--session`）的 ACP job 工具面（只注册它一个，环境标记 `GOFER_ASK`；管家会话、收件会话的工具面也带它），见 [job-advanced.md](job-advanced.md)「ACP 持续会话」。
