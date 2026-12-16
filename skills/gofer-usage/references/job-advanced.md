# job 进阶用法

> SKILL.md 只讲最常用的 `gofer job run` / `logs` / `watch`。这里是其余 job 能力：续跑、持续会话、只读、模型、预算、验收、并行、故障转移、模板、日志等。完整 flag 以 `gofer job <子命令> --help` 为准。

## 目录

- [等待方式与超时](#等待方式与超时)
- [job 结束时通知提交会话（--notify）](#job-结束时通知提交会话--notify)
- [job 状态速览](#job-状态速览)
- [自报终态（gofer_submit_result）](#自报终态gofer_submit_result)
- [诊断：job 为何结束（job diagnose）](#诊断job-为何结束job-diagnose)
- [agent 的两种启动方式与交互 pty job](#agent-的两种启动方式与交互-pty-job)
- [ACP 持续会话（--session）](#acp-持续会话--session)
- [中断后续跑（job resume）](#中断后续跑job-resume)
- [继承旧会话开新会话（--from-session）](#继承旧会话开新会话--from-session)
- [只读 job（--read-only）](#只读-job--read-only)
- [指定模型（--model）](#指定模型--model)
- [预算熔断（--max-tokens / --max-cost / --max-turns）](#预算熔断)
- [agent 软预算（--agent-budget-tokens / --agent-budget-cost-usd）](#agent-软预算)
- [验证步骤（--verify）](#验证步骤--verify)
- [人工验收、验收标准与改动范围](#人工验收验收标准与改动范围)
- [并行：--worktree 与目录锁](#并行--worktree-与目录锁)
- [交付：合并 / 推分支 / 开 PR](#交付合并--推分支--开-pr)
- [停滞看门狗、故障转移与重试](#停滞看门狗故障转移与重试)
- [任务书模板（-t / --var）](#任务书模板-t----var)
- [提交与 diff 采集](#提交与-diff-采集)
- [工具调用审批（pending_interaction）](#工具调用审批pending_interaction)
- [日志：stdout / stderr 的分工](#日志stdout--stderr-的分工)
- [按回合读长 job 的记录（job transcript）](#按回合读长-job-的记录job-transcript)
- [规则、skill 与角色](#规则skill-与角色)
- [脱敏、秘密扫描与删除](#脱敏秘密扫描与删除)
- [派活给主机 agent 的注意事项](#派活给主机-agent-的注意事项)
- [在 job 上留评论](#在-job-上留评论)
- [交付核验（--check-prompt）](#交付核验--check-prompt)

## 等待方式与超时

- `--sync`：server 阻塞到终态再返回；默认只等约 30 秒，`--wait-timeout <秒>` 放宽（上限 60 秒）。等不到时转异步返回、job 继续跑。返回里只有状态，输出用 `gofer job logs <id>` 取。
- `--wait`：客户端轮询到终态（适合比 60 秒长、又想阻塞等的场景）。
- 异步（默认）：立刻返回 job id，再 `gofer job watch <id>` 跟随或 `gofer job show <id>` 轮询。
- `--timeout <秒>` 限执行时长，有上限（server `max_job_timeout_sec`，默认 3600，项目可用 `max_timeout_sec` 覆盖）。超出会被截到上限并打印 `warning: --timeout … exceeds the project ceiling`，`job show` 显示生效值并在下一行写出请求值与封顶的配置键（web 任务详情概览的 duration 行同样）。超 1 小时的活：请管理员提高上限，或拆成多个 job。
- **超时 / 取消会结束 job 起的全部进程（默认）**：命令拉起的子孙进程（含经 `bash -lc` / `cmd /c` 启动的开发服务器）随 job 一起结束——超时、取消时都结束，Windows 上正常结束也结束——不会留下占着端口的残留。要在 job 结束后继续跑的服务用 `--allow-detach`（见下）。Windows 上另有一条既有例外：命令本身是 `gofer`（如 `gofer serve upgrade`、`gofer worker -d`）时，它的后台进程能脱离 job 继续运行。
- **`--allow-detach`：让 job 起的进程活过 job 结束**（HTTP / MCP / 任务文件同名字段 `allow_detach`）。默认关闭；不带它时与上一条一致。

  ```bash
  gofer job run -p <project> -a exec --allow-detach \
    -- bash -lc "nohup <服务命令> > svc.log 2>&1 < /dev/null &"
  ```

  - **后台服务必须自己重定向 stdin / stdout / stderr**（上面那条 `> svc.log 2>&1 < /dev/null &`，`cmd /c start /b … > svc.log 2>&1`，或交给系统服务管理器）。继承了 job 输出管道的进程会让 job 结束多等两秒（`wait delay`），之后它再写输出就会出事：unix 上收到 SIGPIPE 直接退出，Windows 上写入报错。只有输出落到自己的文件或 `/dev/null`，服务才不会因为 job 结束而把自己写死。
  - **只适用于非交互执行**：`exec` 命令与一次性的 cli agent job。`--interactive`（pty）、`--session`（ACP 持续会话）与本机 ACP agent 一律 `400` 拒绝，不静默忽略。
  - **不能与 worktree 组合**：带 `--worktree`，或项目配置了 `worktree_default`，都是 `400`（仓库没有 `--no-worktree`，所以开了默认 worktree 的项目暂时用不了它）——worktree 会在 job 后清理或交付，留在里面跑的服务会让清理失败或失去 cwd。
  - **gofer 不跟踪这些进程**：没有租约、没有到期清理、也没有「一键停止」。`job show` 与 web 任务详情概览只标一行「允许脱离」（`allow_detach: true`），残留、端口占用与停止都由你负责——用自己的 pid 文件或服务管理器，**不要按进程名结束进程**（会连带杀掉同机的其它 job）。
  - **存活边界**：job 正常结束、超时、取消后都继续运行，gofer server 进程退出也不会带走它们；但它们仍在 server / worker 所在服务的进程容器里（Windows 任务计划程序的作业对象、systemd 的 cgroup 等），服务被停止或重启时可能被一并结束。要活过服务重启，请交给系统自带的服务管理器。
  - 跑在 worker 上需要该 worker 协议 **v34** 及以上；旧 worker 在提交时被拒并提示升级，不会静默降级成受管控。
- **agent 知道自己的时限**：有时限的 job 在环境里能读到 `GOFER_JOB_TIMEOUT_SEC`（生效秒数，已截到上限）与 `GOFER_JOB_DEADLINE`（RFC3339，带时区）；两者都从**真正开始执行**那一刻算起（排队等并发槽位 / 目录锁的时间不计入），排队很久的 job 也不会误以为只剩几分钟。一次性的 cli / acp agent job（非 exec）的 prompt 末尾还会多一行「本 job 时限 N 分钟，从开始执行算起（排队等锁的时间不计入）；截止时刻与环境变量 `$GOFER_JOB_DEADLINE` 一致，也可运行 `gofer job show $GOFER_JOB_ID` 查看。接近时限时先提交已完成的部分，汇报里写清未完成项」。续接 job 按它自己生效的时限算（继承源 job 的超时），持续会话（`--session`）带 `max_session` 时按它算；没带时只注入每一轮的 `GOFER_JOB_TIMEOUT_SEC`，不注入 `GOFER_JOB_DEADLINE`；完全没有时限的 job（如没显式给 `--timeout` 的交互 pty job）两个变量都不注入。`gofer job show` 的 `queued_at` / `started_at` 与「排队 X」可看出排了多久、跑了多久。
- `-f task.md`：任务文件（YAML frontmatter 给参数 + 正文即 prompt）。
- `gofer job set <id> --title "…"` 补改标题（`--title ""` 清空）。

## job 结束时通知提交会话（--notify）

```bash
gofer job run -p <p> -a claude --notify --prompt "…"          # 结束时通知「提交这个 job 的会话」
gofer job run -p <p> -a exec --notify-session <sid> -- <命令>  # 结束时通知指定会话
```

- **`--notify`**：job 到终态（done / failed / timeout / cancelled / rejected，以及停在 `needs_review` 时）经**传话人**（web「发消息」同一套）给目标会话发一条**系统通知**，不必等那个会话自己停下来才发现。
- **默认关闭**，因为每条通知都要起一次传话人进程（本机常驻进程或一次性 job）——长 job、要离开一会儿时才加。
  - 例外：在 agent 会话里提交的 `--hold` 待批 job 默认通知该会话（不论 job 的项目 / runner 与会话是否一致），`--no-notify` 关掉；见 [hold-approval.md](hold-approval.md)。
  - 这个**隐式默认**通知若被服务端拒绝（例如会话属于另一个调用方），CLI 不让整条提交失败：去掉通知、打印一行警告、再提交一次；显式给了 `--notify` / `--notify-session` 的仍按原样报错，其它错误不重试。
- 目标会话：`--notify-session <sid>` 显式指定（隐含开启）；`--notify` 用提交方——有 `--source-session-id` 就用它，否则从 `$GOFER_SESSION_ID` / `$CLAUDE_CODE_SESSION_ID` / `$CODEX_THREAD_ID` 认出当前会话（会话只是通知地址，**不按 job 的项目过滤**，会话属于别的项目也能识别）；都认不出来时**直接报错**（不会静默不通知）。提交成功后 CLI 会打印一行 `notify: job 结束时通知会话 <sid>`。
- 通知内容一行，以 `[gofer · job 完成]` 开头（gofer 系统消息的固定前缀是 `[gofer · <类型>]`，与用户本人的 `[来自 web，…]` 区分开），含 job id、标题、状态、退出码、耗时、agent 自述的收尾原因（`wrap_up=`，有则带）、`gofer job show/logs <id>` 的提示，并注明「这是 gofer 系统通知，不是用户消息」；消息来源（operator）记为 `gofer`。
- 与 `session watch` / Stop hook 的关系：送达**成功**后对应的 job watch 被消费，Stop hook 与下一次输入的补发**不会再发一次**；送达失败则保留 watch，仍由补发兜底（两边都不会漏）。同一个 job 只通知一次，server 重启也不会重发。
- **送达失败会自动重试，重启后补发**：传话人 job 没送出去（例如 server 正在升级排空、执行机暂时不在）时，server 按 5 秒 / 30 秒 / 2 分钟 / 5 分钟的退避最多再试 4 次（日志 `sessionrelay.job_end_retry_scheduled`，不算警告）；全部失败、会话已结束才放弃（`WARN … job_end_retry_gave_up`，写明原因，watch 仍在，下次输入时补发兜底）。server 重启时会扫描 watch，把「job 已结束且当初要求通知」的重新排上（`job_end_recovered`），所以升级窗口里结束的 job 也会在重启后通知到。重试与补发共用同一个 watch 认领，同一条通知不会发两遍；会话期间已被 Stop hook / 补发送达的，重试直接作罢。升级排空只等**已开始**的传话人 job；还在排队的传话人 job（执行机迟迟不接）不再拖住升级，由重启后的补发接手。
- **目标会话失效时**：你直接指定的 `--notify` / `--notify-session` 若指不到会话（不存在、属于别的 caller）或根本没给，**提交前就会报错**；而 **gofer 自己发起的 job**（定时任务 / plan 派发 / workflow 步 / wakeup / 自动续跑 / rerun）一律**丢弃通知、照常执行**，并在 job 时间线记一条 `job.notify_dropped` 事件（写明目标与原因）——没人过问的活不应该因为通知找不到收件人而失败。
- HTTP / MCP 同名可选字段 `notify` / `notify_session`（见 <https://github.com/inhere/gofer/blob/main/docs/reference/http-api.md>）；plan 级开关 `plan create --notify` / `plan set <plan> --notify on|off` 让该 plan 的 job（含 `--plan` / `--todo` 手动提交、自己没写 `--notify` 的）都通知它的主 Agent 会话（没绑定时不通知任何人，`plan show` 会提示），见 [plans-workflows.md](plans-workflows.md)。

## job 状态速览

| 状态 | 含义 |
|---|---|
| `queued` / `waiting_dir` | 排队；`waiting_dir` = 在等目录锁（`job show` 打出持有者） |
| `running` | 执行中 |
| `awaiting_input` | ACP 持续会话一轮结束，等下一条 `job say`（此时目录锁已让出，见「ACP 持续会话」） |
| `pending_interaction` | 工具调用等人批准或等人回答问题（见「工具调用审批」） |
| `needs_review` | 正常完成，等人验收 |
| `awaiting_approval` | `--hold` 待批，人批准才执行（见 [hold-approval.md](hold-approval.md)） |
| `paused_for_update` | 一键更新在等机器空闲期间停住的新 job；更新完成 / 失败 / 取消时自动开跑（不用重新提交、不用批准） |
| `recovering` | 执行它的 worker 断线，server 在恢复窗口内（默认 120 秒）等它重连；**不要重派** |
| `done` / `failed` / `timeout` / `cancelled` / `rejected` | 终态 |

`gofer job list --status <状态>` 过滤；`--all` 连内部传话 job 一起列。

## 自报终态（gofer_submit_result）

job 里的 agent 可以在结束时**自报**这次跑得怎么样，让跟进的人不用读完整份汇报就能判断该看哪里。它是**陈述，不是判定**：不改变 job 自己的状态，也不会判它失败——job 的状态仍来自退出码、`--verify`、交付核验与人的验收；自报只影响它挂着的计划 todo 算不算交付（见下面「计划 todo 怎么读自报」）。

```text
# job 内的 MCP 工具（完整面与 leader 面都有，管家面没有）：
gofer_submit_result {decision: "human", reason: "两处接口取舍要人拍板",
                     action_required: "选 A 还是 B", findings: ["A 改动小但慢", "B 快但要改调用方"]}

# 会话里没有这个 gofer MCP 工具时（suga / codex / exec 包装脚本等）：
gofer job result --decision human --reason "两处接口取舍要人拍板" \
    --action-required "选 A 还是 B" --finding "A 改动小但慢"
# job id 省略时取 $GOFER_JOB_ID（运行环境自带）；也可显式给 <job-id>

# 人这一侧（看）：
gofer job show <id>    # 有自报时多几行：reported: human — 两处接口取舍要人拍板
```

| decision | 含义 |
|---|---|
| `pass` | 按要求做完了 |
| `rework` | 还有一趟返工要做（reason 说清还差什么） |
| `fail` | 做不了 / 没做成（reason 说清卡在哪） |
| `human` | 要人拍板（`action_required` 写清要定什么） |
| `skip` | 仅定时巡检：查过了、没有新内容，不要通知任何人。`reason` 必填（写查到了哪，下一轮读 `GOFER_PREV_RECEIPT`）；定时启动的 job 才保留 `skip`，别的 job 报 `skip` 按 `pass` 记录并留一行提示 |

- `decision` 与 `reason` 必填（reason 最多 2000 字），`action_required` 最多 1000 字，`findings` 最多 20 条、每条最多 1000 字。
- 定时巡检用 `skip` 的完整行为（不通知、历史记一行、连续多轮没有回执出卡）见 `commands.md` 的 schedule 一节。
- **每个 job 只报一次**：同一 job 第二次提交被拒（HTTP 409）。续跑 / 重试 / 续接是新 job，各报各的。
- 只能用该 job 自己的凭据写：`POST /v1/jobs/{id}/result` 只认本 job 的 job 凭据，人的 token 与别的 job 的凭据都 403——所以没人能替它自报。`gofer job result` 用的是运行环境里的 `GOFER_JOB_TOKEN`，所以两种写法适用完全相同的规则。
- job 注入的规则段开头有一行提示，让它结束前报一次；写哪种取决于 agent 有没有 gofer MCP：常驻 ACP 会话（`--session`）与收件会话写 `gofer_submit_result`，其余 job（含 suga / codex）两种写法都写、管家会话两种都不写（它的 MCP 面没有这个工具，凭据也不允许这个路由）。agent 不报也不算错，只是 job 上没有这份自报。
- 同一段还有一条通用约束：**不要按进程名结束进程**（`taskkill /IM`、`Get-Process -Name … | Stop-Process`、`pkill` / `killall`），只按 pid 结束自己启动的进程；尤其是 gofer 自己的进程——按名字杀会连带杀掉同一台机上其它 job（gofer-opre）。
- **计划 todo 怎么读自报**：挂在计划 todo 上的 job 正常结束（`done`）后，`pass` 或没报：todo 照旧标完成；`fail`：todo 不标完成，计划置为 blocked，原因写 agent 的理由（`plan resume` 或 `plan set-todo` 处理）；`human` / `rework`：todo 不标完成，「等我」里出现一张卡（带结论、理由、需要做的事），用 `plan set-todo <todo> --status done|skipped|ready` 或对它再跑一次后卡消失。
- **缺结论时补问一次**：挂在计划 todo 上的 job（管家会话除外）正常结束却没报时，gofer 续同一会话一轮，只要求提交结论；每个原 job 最多一次（事件 `job.result_followup`），补问期间 todo 不判定，那一轮仍没报就按没报处理。补问这一轮是原 job 的续做，仍挂在同一个 todo 上。常驻会话的补问提示只给 `gofer_submit_result`，其余 job 的提示同时给工具与 `gofer job result` 两种写法；不挂 todo 的独立 job 不补问。
- 哪里看：`job show` 的 `reported:` 行（带理由、`action required` 与 findings），web 任务详情概览的「自报终态」块（决策徽标、理由、「需人处理」、发现与「第 n 次运行上报」），job 事件 `job.result_reported`，HTTP job 字段 `result_decision` / `result_reason` / `result_report_json` / `result_attempt`（见 `docs/reference/http-api.md`）。

## 诊断：job 为何结束（job diagnose）

```bash
gofer job diagnose <id> [--json]
```

一份确定的解释，不用翻日志猜。它全部由 job 已有的行与事件推导，不重跑、不新增存储，所以重启后、CLI 与网页看到的都一致：

- **终止原因**：`reason:` 是稳定枚举加一句中文标签——`ok`（正常结束）/ `agent_error`（活本身没做成）/ `transient`（供应商侧瞬时错误）/ `stalled`（无输出被看门狗杀掉）/ `interrupted`（gofer 服务重启时被中断，不是活本身失败）/ `timeout`（时限用尽）/ `budget`（预算封顶）/ `cancelled`（被人或会话取消）/ `worktree_gone`（续跑时 worktree 已失效被拒）/ `caller_disabled`（提交方已停用被拒）/ `session_ended`（持续会话自身到期）/ `unknown`（还没结束，或没有字段能解释）。
- **续跑链**：沿续跑、自动续投、来源 job、故障转移与 `--retry` 的关系一路走出来，按发生时间排序并标出关系；**首错**指明链上最早结束得不好的那个 job（自己不算首错），一眼看出后面几次是在替谁收拾。
- **阶段时间线**：排队、开始、首个输出、最后输出、结束五个时刻；gofer 没有记录的那一段写「未知」并说明原因——「首个输出」历来不记录（只有「最后输出」能从日志文件的修改时间得出），其它没落库的时刻也不拿相邻时间凑。
- **证据 / 未知 / 下一步**：证据是 job 行自己证明的事实（状态、退出码、失败分类、收尾原因 `wrap_up`、停止原因、会话结束原因、超时与封顶的配置键、worker、worktree、错误首行）；未知列出这份诊断回答不了的部分；下一步是按终止原因给出的固定建议。
- `--json` 输出原始结构（`GET /v1/jobs/{id}/diagnosis` 同一份），字段名见 `docs/reference/http-api.md`。
- web：任务详情底部「诊断」按钮，点开右侧抽屉（终止原因、续跑链与首错、时间线、证据 / 未知 / 下一步），点开才请求。

## agent 的两种启动方式与交互 pty job

- agent 定义里 `args` 是批处理 argv（`job run`），`interactive_args` 是 pty argv（`job run --interactive`，`[]` = 裸 TUI）。`gofer agent list` 的 batch / interactive 两列就是能力位。
- 被拒时的含义：`has no batch mode` = 该定义只写了 `interactive: true`，只能 `--interactive`；`has no interactive mode` = 没写 `interactive_args`；`project "p" does not allow interactive jobs` = 项目没开 `allow_interactive`。
- `--interactive --prompt "…"`：prompt 作为 pty 的首条输入（自动补回车）；不带就是裸 TUI 等人 attach。`--cols/--rows` 设初始大小。
- 交互 job 的输出写进去 ANSI 的文本转录 `pty.txt`（默认保留尾部 4MB，`pty.transcript_max_bytes` 可调），`gofer job logs` 自动读它。
- 会话 id：带 `session_inject` 的 agent（内置 claude）提交时就知道 id；其它 agent 在退出横幅或会话文件里捕获。拿到 `session_id` 后可 `gofer job resume <id>` 重新进入。取消时 gofer 先发 agent 配的 `exit_keys` 让 TUI 打出退出横幅再收尾。相关配置见 [server-config.md](server-config.md)「agents」。

## ACP 持续会话（--session）

同一个 ACP agent 进程里多轮对话（先用 `gofer agent list` 找 `type=acp-agent`）：

```bash
gofer job run -p <project> -a <acp-agent> --session \
  --prompt "第一轮消息" --timeout 90 --idle-timeout 1800 [--max-session 7200] [--lock <子目录> | --worktree]
gofer job run -p <project> -a <acp-agent> --session --hosted --prompt "第一轮消息"   # 托管：不按空闲结束
gofer job say <job-id> "下一轮消息"      # 同一个 job 再发一轮，不产生新 job
gofer job end <job-id>                   # 结束会话并释放目录锁
```

- 状态：一轮结束停在 `awaiting_input`，`say` 回到 `running`；`end` 或空闲到期为 `done`，`cancel` 为 `cancelled`，agent 进程异常退出为 `failed`。
- **需要人回复的约定**：会话的第一轮 gofer 会在 prompt 前带一行约定——需要人回答才能继续时，在该轮最后一条消息的末行单独写 `[needs-reply]`（大小写敏感、整行匹配）；只是汇报完成时不要写。标记不会出现在会话输出里，服务端把它记在该轮的 `job.awaiting_input` 事件上（`needs_reply: true`）；带标记、停在 `awaiting_input` 且等满 5 分钟的会话才进入 web 的「等我」，没带标记的只是汇报，不算。
- **流程提醒**：会话所在的工作项有进行中的流程（`gofer stage`）时，会话的**每一轮**（含第一轮）在 prompt 前多一行带 `[gofer · 流程]` 前缀的提醒：当前第几步、做完执行 `gofer stage done`、回退执行 `gofer stage back --reason`、卡住执行 `gofer stage blocked --reason`；没有流程就没有这一行。跑在 worker 上的会话同样有：这一行由 server 拼进每轮下发的文本（第一轮的 prompt 与之后的每条 say），worker 自己的服务不再重复加；需要人回复的约定则由 worker 自己的服务在它的第一轮加，同样只出现一次。
- 超时：`--timeout` 限每一轮；`--idle-timeout` 限等下一条消息（0 = 1800 秒）；`--max-session` 限整个会话（0 = 不限）。`--prompt` 可省，直接等第一条 `say`。
- **托管（`--hosted`，HTTP / MCP 同名字段 `hosted`）**：要长期挂着的会话（一直开着的终端、监督别的 job 的会话、收结果的会话）加它 —— 不按空闲结束、不限最长时长，只在 `job end`、agent 自己退出或出错时结束。它与 `--idle-timeout` / `--max-session` 同用会被拒（`400`，`--idle-timeout 0` 仍然只是默认 1800 秒）。状态里记 `hosted`，`job show` 多一行 `hosted: true`，web 任务详情显示「托管」；`job resume` 续接时继承托管。web「新建会话」默认勾选托管，取消勾选才按空闲时限结束。
- 每轮计时会为人工审批让路：一轮里停下等人作答（工具调用审批，job 处于 `pending_interaction`）的时间**不计入**这一轮的 `--timeout`，答完继续计时，所以开了 `approval` 的会话不会因为人回得慢被判 turn timed out。暂停 / 恢复各记一条 job 事件（`job.turn_timeout_paused` / `job.turn_timeout_resumed`，详情带本轮预算 `timeout_sec`、已用 `used_sec`、剩余 `remaining_sec`、欠着的 `interaction_id`）。审批自己的 `timeout_sec` + `on_timeout` 仍然兜底，等待有上限；`--max-session` 与 job 总时限按墙上时间算，不暂停。
- 占用：整个会话期间（含 `awaiting_input`）都占一个 agent 的**并发名额**；**目录锁只在跑一轮时持有**——等你输入期间默认让出，下一轮开始前重新抢回。仍建议配 `--lock <子目录>` 或 `--worktree`，用完及时 `end`。
- **等你输入时让出目录锁**：一轮结束进入 `awaiting_input` 就释放工作目录锁，同目录的可写 job 立刻能跑；你发下一条消息时它按普通 job 的方式排队拿锁，拿到才开始这一轮（状态仍是 `awaiting_input`；事件 `job.dir_wait` 记下持有者与目录，web 时间线可见）。
  - 等锁有上限（`--lock-wait` / `server.dir_lock_max_wait_sec`），超时这一轮**不发送**：会话回到 `awaiting_input`，对话里显示「未发送：目录被 <holder> 占用，请稍后再发」（ACP 流里是 `turn_unsent` 事件，带原消息可重发），不会把会话判失败。等锁期间 `job end` / `job cancel` 立即生效。
  - 拿回锁后若等待期间有别的 job 用过该目录，下一轮的 prompt 前会带一段「目录变化」说明（列出 job id 与标题），它在 web 里按注入规则折叠显示。
  - 需要独占整段会话就在提交时加 `--keep-dir-lock`（web 新建会话表单的「保持目录锁」），行为同旧版。
- **权限档位**（`--permission-tier auto|ask|strict`，HTTP / MCP 同名字段 `permission_tier`；只对 acp-agent 生效，其它 agent 带 `ask` / `strict` 就是 400）：`ask` = 项目已自动放行的种类照旧，其余都出审批卡，并把 agent 切到它自己的「问我」模式（`acp.modes.ask`，内置 `claude-acp` 映射到 `default`）；`strict` = 每个权限请求都出卡；`auto`（默认）= 按项目策略。**只收紧不放宽**：项目已是 `strict` 时请求 `ask` 仍按 `strict`，请求方的宽松设置不会盖过项目或 agent 的审批策略。agent 没配 `acp.modes.ask` 时只收紧 gofer 这道闸门（不报错），时间线上记 `job.permission_tier` 写明生效档位与到底切没切 agent 模式。会话的审批策略仍由 server 决定，请求体直接带 `session_approval` 一律 400。跑在 worker 上需要该 worker 协议 **v31** 及以上，旧 worker 在提交时被拒并提示升级（不会静默按它自己的、可能更宽的闸门跑）。
- **提问工具 `gofer_ask`**：只有持续会话（`--session`）的 ACP job 会拿到这个工具（单轮 / 批处理 job 不注入——没人看着的时候提问只会把它挂到超时），这类会话的 gofer MCP 只带它和 `gofer_submit_result`（报告本 job 的结论）；管家会话与收件会话的工具面里也有它。它对自己所在的这个 job 开一个交互，问题以可点选卡片出现在工作台对话、「等我」页与手机宽度下，你点选后答案作为工具返回值交给 agent 继续：

  ```jsonc
  // gofer_ask 的输入：不带 options 就是自由文本提问
  {"question": "用哪个方案？", "options": [{"label": "A", "description": "…"}, {"label": "B"}],
   "multi": false, "allow_other": false, "recommended": "A", "timeout_sec": 1800}
  // 返回：{state: "answered", answer: "A"}（multi 时另有 answers: ["A","B"]）/ {state: "expired", recommended} / {state: "cancelled"}
  ```

  - `multi` 允许选多个（答案是选中 label 的 JSON 数组字符串），`allow_other` 允许在选项之外自由填写，`recommended` 标出提问方的推荐项（必须是某个选项的 label），`description` 是选项下面的一行说明。`multi` / `allow_other` / `recommended` 都必须配 `options`。
  - `timeout_sec` 默认 1800 秒、上限 86400 秒。到点没人答就返回 `expired`（附上提问方的推荐项），工具说明要求 agent 按推荐项继续，所以不会永久挂住；`cancelled` = 提问被撤回（job 已 `end` 或取消）。等作答期间 job 处于 `pending_interaction`，回合计时暂停，与工具审批同口径。
  - 它走的还是 job 交互：卡片在「等我」页与对话里都出现，作答留下只读记录；`job` 凭据只能对**本 job** 开 / 读交互，且不能开 `permission` 类型（那是 runner 的事）。
- 在哪跑：server 本机或较新的 worker；太旧的 worker 提交时被拒并提示升级。`--interactive` 与 `--session` 互斥，非 acp-agent 带 `--session` 被拒。server 重启 / worker 断线后用协议的会话载入恢复，agent 不支持就 `failed`，改开新会话。
- 内置 `claude-acp` / `codex-acp` 用 `npx -y @agentclientprotocol/claude-agent-acp`、`npx -y @agentclientprotocol/codex-acp` 适配器（在 config 里自定义过的，确认用的是这两个包）；`claude-acp` 额外优先：PATH 上有 `claude-agent-acp` 时直接启动它（镜像 / 容器预装即秒起，不经 npx 首次下载），没有才回落 npx。codex-acp 认证读 `~/.codex/auth.json` 或 `CODEX_API_KEY` / `OPENAI_API_KEY`，`CODEX_PATH` 可指向别的 codex。
- web 工作台里 ACP 会话的输入直发同一 job；`say` / `end` 与 `cancel` 同一套权限。
- **把别的 job 的结果送进会话**：`job run --notify-session <会话 job-id>` 在该会话里开下一轮，内容是该 job 的结果摘要（job id、状态、退出码、`gofer job logs` 命令）；会话正在跑一轮时先停放，回到等输入时送达，会话被续接（job id 不变）也照常送达。目标不是持续会话或已经结束会被拒（`400`）。不给 `--notify-session` 时用 `--notify` 通知提交方的 agent 会话（另一条通路，经信使进程）。
- 偶尔追问又不想占锁和名额：用不带 `--session` 的 job + `job resume`（一轮一个 job）。

## 中断后续跑（job resume）

codex / claude 因供应商容量错误、网络抖动或超时中断时，**不要重派整份任务书**（新会话要重读上下文），续跑同一个会话：

```bash
gofer job show <源 job-id> | grep session_id     # 有 session_id 才能续
gofer job resume <源 job-id> \
  --prompt "上一次运行因 <原因> 中断。先 git status / git log --oneline -5 判断进度，只完成剩余项，不要重做已提交部分；汇报格式同前。"
```

- 前提：源 job 已终态、捕获到 `session_id`、agent 有续接模板（内置 claude / codex / suga）、同一 runner。产生**新 job id**。
- 如果源 job 是 worktree job，续跑前还必须确认 worktree 仍有效且续跑目录位于该 worktree 内。worktree 已删除或失效（例如目录残留但不再是 git checkout、分支已删除）时，手动 resume 报错，自动续跑不再进行并在源 job 记录 `job.continuation_skipped`；不会回落到主 checkout，需要时另起新 job。
- plan：默认**继承**源 job 的 plan（提交时的 `--plan`、plan 自动派发、`gofer plan attach` 都算）；`--plan <plan-id>` 挂到别的 plan，`--no-plan` 不挂任何 plan（同时丢弃继承的 checklist 挂接，因为 todo 属于创建它的那个 plan）。`gofer job show` 会列出 `plan:` / `todo:`。
- acp-agent 的 resume 不需要模板：新开一个持续会话并载入源会话，`--prompt` 可省（直接进 `awaiting_input` 等 `say`）。agent 不支持载入会话（或配了 `acp.load_session: false`）时报不支持。
- `--mode session|interactive|batch` 显式选续接形态：`session` = 持续 ACP（需本机或较新 worker）；`interactive` = pty（需项目 `allow_interactive` 且 agent 有交互续接模板）；`batch` = 一次性，必须带 `--prompt`。
- `--agent` 只能换**同会话族**的 agent（共用同一份会话存储）：`claude` ↔ `claude-acp`，`codex` ↔ `codex-acp`，`suga` ↔ `suga-acp`。ACP agent 没有同族 CLI 时不能续成 CLI job。
- 环境：续接按源 agent 处理输出与环境，叠加顺序（低到高）`env_files` < 源 agent 的 `env` < 源 job 的 `env` < 本次 `--env K=V`。`--env` 的值会随新 job 记录保存，**别放密钥**（密钥用 `--secret <名字>`，见 [server-config.md](server-config.md#job-密钥--secret)）。worker 上的续接只继承源 agent 的 env。
- `--model`、`--max-*` 覆盖源 job 的设置；只读、budget、model、plan 默认沿用源 job。
- `--lock <子目录>` 覆盖继承的目录锁：续接默认照抄源 job 的 `lock_paths`（没有就是锁整个 cwd），而持续会话一旦落在项目根就**锁住整个项目根**，别的子目录 job 只能排队等锁（表现为新建 job 停在 `waiting_dir`）。只想动某个子模块时 `gofer job resume <id> --lock gookit/ini` 把锁换到那个子目录（可重复）；声明锁也会同时要求独占（源 job 是 `--shared-dir` 时同样生效）。cwd 不能改：ACP 的 `session/load` 必须在同一 cwd 加载会话，要换目录请新开 job。
- 结束通知默认**继承**：源 job 用 `--notify` / `plan create --notify` 开了通知时，续跑结束也通知**同一个会话**（续跑的 request 没有源会话可依靠，所以目标会话被显式带过来）；不想被通知加 `--no-notify`。
- 命中瞬时错误时 gofer 会自动续跑一次（`auto_resume_max`）。哪些错误算瞬时、哪些 agent 默认带内置模式（claude / codex / omp / suga），见 [server-config.md](server-config.md#故障转移与健康度)。 agent 自带 `error_kind` 时以它为准：只有 `provider_transient` 续投，额度 / 被拒 / 非法响应与未知取值都不续投（额度类错误会在 job 错误里写出重置时间）。
- 续接类提示语（自动续投、上一轮有未提交改动时的续投、plan 单项接着上一项会话的衔接语）按**该 job 的语言**输出：`projects.<key>.language` → `server.language`，以源 job 提交时固定的语言为准（见 [server-config.md](server-config.md)）。它们都带上一条要求：先核对远端与外部状态（已推送的分支、已开的 PR、已发出的消息），不重复已完成的外部动作。自己写 `--prompt` 时用什么语言随意，那是你的文本。
- **自动续投与故障转移的任务书带「中断现场」**：源 job 是 ACP agent 时，gofer 读它的结构化记录（结果目录的 `artifacts/acp.jsonl`，只读尾部 1 MiB），按 tool call id 配对，找最后一个只有开始、没有结果的工具调用，在任务书末尾补一行「上一轮在执行 `<工具> <参数摘要>` 时中断，结果未知；先核查它是否已生效，再继续。」——免得新的一轮重复一个其实已经生效的写操作。参数摘要折成单行、去控制字符、最多 200 字，并按既有规则脱敏。没有结构化记录（exec / 普通 CLI agent、非 ACP job）、读不到文件、所有调用都已完成时不加这一行，**不影响续跑本身**（不会因为读不到记录而不续）。
- `job rerun <id>` = 原请求重提，**新会话**，agent 重读全部上下文。若源 job 本身是续跑 / 故障转移出来的 job，rerun 会继续用它那份 worktree；worktree 已失效（已清理、分支已删、目录不再是 git checkout）时直接返回 `409`，不会落回主 checkout，也不会落到一个随便的目录里跑。

## 继承旧会话开新会话（--from-session）

`job run --from-session <会话id>`：开一个**新**会话，继承源会话的上下文（源会话只读、不被续写）。与 `resume`（接着跑同一个会话）互补：上下文太长、想换方向但保留结论时用。

- 只对配了 `from_session_args`（含 `{{from_session}}`）的 cli-agent 有效。内置 claude 默认已带 `[--resume, "{{from_session}}", --fork-session]`（分叉源会话）；其他支持从旧会话分叉的 agent 自己配，如 `from_session_args: [--from, "{{from_session}}"]`。显式配置优先于内置。
- 新会话 id 照常由 gofer 注入或捕获；`job show` 的 `session_id:` 是新会话，`from_session:` 是源会话。
- 被拒（400）：agent 没配该片段、exec / acp-agent、`--session`、与 resume 混用。源 id 若是 gofer 记录过的会话，须同 agent 或同会话族。
- web：job 详情页（已结束且有 `session_id`）和会话抽屉有「从此会话新开」按钮。

## 只读 job（--read-only）

审查 / 分析类任务不让 agent 改文件：

```bash
gofer job run -p <project> -a codex --read-only --prompt "只做审查：列出这次改动的问题，不要修改任何文件"
```

- cli-agent 追加 agent 的 `read_only_args`（内置 codex `-s read-only`、claude `--permission-mode plan`、suga `--read-only`）；acp-agent 用 `acp.modes.read_only` 切到只读模式，agent 不支持就失败（不会在可写模式下跑完）。
- exec agent 与没配只读模式的 agent 提交即被拒，错误会点名要配哪个键。
- 只读随 job 记录（`job show` 的 `read_only: true`、列表 `[ro]`），resume 继承只读；想改成可写只能新开 job。
- 只读 job 不抢目录锁；可写 job 等锁时显示 `waiting_dir`，见下「目录锁」。

## 只读参考目录（--read-dir）

给 cli-agent 追加仅用于读取的外部目录：

```bash
gofer job run -p <project> -a claude --read-dir ../reference --read-dir D:/docs --prompt "阅读参考资料后完成任务"
```

- 路径可为项目执行根下的相对路径或绝对路径；目录必须存在，且不能通过 `..` 或符号链接逃出项目根。
- `server.read_dir_allow` 可列出额外允许的绝对目录。项目配置 `projects.<key>.read_dirs` 会对该项目的每个 job 默认追加，job 自身的 `--read-dir` 再追加。
- 每个目录用 agent 的 `add_dir_args` 渲染，并强制按只读模板传入（内置 claude / suga 为 `--add-dir {{dir}}:ro`）。没有该能力的 cli-agent、所有 acp-agent 和 exec-agent 都会在提交时拒绝。
- `read_dirs` 会出现在 job 详情、HTTP/MCP 请求与 plan todo 中；resume 会继承源 job 的目录。远程 worker 会在本机再次进行范围校验；协议低于 v28 的 worker 会在派发前拒绝并提示升级，避免静默忽略目录。


`job run --model <id>`（也可写在任务书 frontmatter、`plan add-todo|set-todo --model`、web 表单）：

- cli-agent 用 agent 的 `model_args`（内置 claude `--model {{model}}`、codex `-m {{model}}`、suga `--model {{model}}`）；acp-agent 经协议选模型，agent 不支持该 id 时 job 失败并列出可选值。
- 建议写**完整模型 ID**（CLI 的短别名不一定生效）。不指定 = agent 自身默认、argv 不变。
- 没有 `model_args` 的 agent、exec agent 带 `--model` 提交即 400。resume 沿用源 job 的 model，`--model` 覆盖。

## 预算熔断

给 job 设花费上限，越线即终止：`--max-tokens 50000|50k|1.5m`、`--max-cost 2.5`（美元）、`--max-turns 20`（模型请求次数）。同名 flag 也可用于 `plan add-todo|set-todo` 与 `job resume`，任务书 frontmatter 写 `budget:`。

- 默认值层级：agent `budget:` < 项目 `budget:` < 任务书 < 请求，按维度覆盖；各维 0 / 不给 = 不限。`job show` 的 `budget:` 行显示上限与已用。
- 超限：杀进程树，job `failed`、失败类别 `budget`（不自动续投、不故障转移、不重试），事件 `job.budget_exceeded` 在默认通知集。
- 计量来源：claude stream-json、omp、配了 `ndjson_usage_path` 的 ndjson agent、acp-agent、codex。codex 只在结束时报用量、claude 只在结尾报费用，所以这两项是事后判定（job 已跑完但仍判超预算失败）。
- 用量口径：omp 每次模型请求各报一份，gofer 逐次相加；`ndjson_usage_path` 指向的对象应是本次 run 的**累计值**，以最后一次出现的为准——agent 每轮都输出累计值时，预算能在运行中途生效，只在结尾输出则只能事后判定。usage 对象里带 `tool_calls`（工具调用次数）时一并记录，`job show` / web 显示为 `tools N`。
- exec、交互 pty、文本输出的 cli-agent **显式**带预算提交即 400；只靠 agent / 项目默认值合并进来的预算对它们不生效（不报错）。
- 目标是较旧的 worker 时，带预算的提交被拒并提示升级。

### agent 软预算

`--max-*` 是 gofer 杀 job 的**硬**上限；另有一层**软**预算交给 agent 自己执行：`--agent-budget-tokens 200k`、`--agent-budget-cost-usd 2`（`plan add-todo|set-todo`、`job resume`、MCP / HTTP `budget` 里的 `agent_tokens` / `agent_cost_usd`、任务书 `budget:` 同名字段）。agent 用到这个量就自己收尾并给出汇报，job 正常结束（`done`），不被杀。

- 只对在配置里声明了 `agent_budget` 映射的 agent 有效（内置 `suga`：argv `--budget-tokens` / `--budget-cost-usd`，同时映射环境变量 `SUGA_BUDGET_TOKENS` / `SUGA_BUDGET_COST_USD`，cli 走 argv、acp-agent 走环境变量）。**没有映射的 agent 带软预算提交即 400**（`does not support budgets`），不会静默忽略；只靠 agent / 项目默认值合并进来的软预算对它们不生效（不报错）。
- 软预算要设得**低于**硬上限：硬上限到了 gofer 直接杀进程，agent 来不及软收尾。
- resume 沿用源 job 的软预算，显式 flag 按维度覆盖；目标 agent 不支持时，继承来的被丢弃，显式给的报 400。较旧（协议 < v24）的 worker 会拒收带软预算的 job。
- 用尽的判定来自 agent 自己上报的快照（acp 的 `usage_update._meta` 预算字段、stream-json 用量 / result 行的 `budget` 对象）：`job show` 打 `agent_budget: 51k/50k tokens (turn) - exhausted, agent wrapped up`，并把 `wrap_up` 标成 `budget`（预算耗尽收尾，区别于步数上限 / 时限，也区别于硬上限的 `failure_class=budget`），时间线有 `job.agent_budget_exhausted` 事件，web 详情的用量区显示「预算 已用 / 上限」和「预算耗尽收尾」徽标。agent 没报快照就没有这些（gofer 不推算）。

### agent 自己的收尾原因（`wrap_up`）

预算熔断是 **gofer** 杀 job（status=failed）；agent 自己撞上限则是 agent **自己**收尾：`suga` 的 stream-json 在步数 / 用量 / 时限到顶时 result 行带 `wrap_up=max_steps|max_tokens|timeout`，软预算用尽记为 `wrap_up=budget`（正常回答不带），旧版 suga 撞步数上限时最后一行是 `{"type":"error","error":"max steps exceeded: 100"}`，也算同一种。

- gofer 把这两种都识别为 `wrap_up`，写在 job 上：`job show` / `job review` 打一行 `wrap_up: 步数上限（agent 自己收尾，任务可能未完成）`，web 详情有「收尾原因」，`GET /v1/jobs/{id}` 带 `wrap_up` 字段。
- 这种 job 的 status **仍是 done**、汇报也在（汇报本身是真实产出），所以不看这一行就与做完的任务分不开。要续跑用 `gofer job resume <id> --prompt "…"`。
- 只识别 agent 自己说的，gofer 不推算：流里没有这个信息就不标（别的 agent 方言多数不报）。


### 运行中追加需求（follow-up）

任务运行时可以把下一步排进同一会话：`gofer job follow-up <job-id> "完成后再检查一遍"`。多条需求会按顺序合并，在源任务结束后自动续接；源 job 开启人工验收时，普通追加需求会先完成再和源任务一起进入验收，`--review-each` 才会在该条续接完成后停在人审。失败、取消或超时不会自动续接，通知会提示未执行条数；`--list` 查看队列，`--drop <n>` 撤回第 n 条。HTTP 使用 `/v1/jobs/{id}/follow-ups`，MCP 使用 `gofer_job_follow_up`。


`job run --verify '<命令>'`：agent **正常结束**后在同一台执行机、同一 cwd / env 跑这条命令（按 shell-words 拆分，不经 shell；要 shell 就写 `bash -lc '…'`），独立超时 `--verify-timeout`（缺省项目 `verify_timeout_sec`，再缺省 600 秒）。

- 通过 → job 按原逻辑结束；失败 / 超时 → job `failed`（不触发自动续投与故障转移）；开了 `--review` 则停在 `needs_review` 留人裁决；agent 自己失败时不跑。
- 输出合并写进本 job 的 stderr（带横幅），`job show` 打 `verify: failed (exit 1, 12.3s)`。
- 需要项目 `allow_exec`；不想跑项目默认的验证用 `--no-verify`。

## 人工验收、验收标准与改动范围

```bash
gofer job run … --review                                 # 正常完成后停在 needs_review 等人验收
gofer job run … --acceptance $'- 测试通过\n- 文档已更新'  # prompt 末尾追加「## 验收标准」
gofer job run … --scope 'src/api/**,web/src/x.vue'       # 声明改动范围（可重复）
gofer job review <id> [--tail N] [--diff] [--json]   # 验收材料一屏
gofer job findings <id> [--create-issues] [-p 2] [--tag discovered]
gofer job accept <id> [--note "…"]                       # needs_review → done（只有人能做）
gofer job reject <id> --note "…" [--resume]              # → rejected；--resume 以 note 为 prompt 续投
gofer job list --status needs_review                     # 谁在等验收
```

- `reject --resume` 会新建续接 job，除验收权限 `job.review` 外还要 `job.submit`；缺 `job.submit` 返回 403，退回不会被记录。
- 开 review：`--review`、项目 `require_review: true` 或 workflow 步骤 `review:`。`needs_review` 不能 `cancel`（用 reject），也要先裁决才能 resume。MCP 只有 reject 工具，没有 accept。
- `--worktree` job 被 `reject --resume` 退回返工时，续接 job 在**同一个 worktree 和分支**上接着做，并沿用源 job 的交付设置（`--deliver` 等）与验收要求；返工后 accept 即按原方式交付整条分支，PR 标题与任务说明仍取最初的任务，不是退回理由。只限 server 本机执行的 job。
- `job review` 内容：状态、验收标准、提交、`diff --stat`、越界文件、**审阅提示**、汇报尾部（默认 60 行）、「发现但不碰」；`--diff` 追加完整 patch。web 的验收面板是同一份材料（见 [web-console.md](web-console.md)「验收台」）。
- 「审阅提示」（review hints）是服务端现算的几小节，空则整块省略：**删除热点**（该 job 的 diff 里删除 ≥10 行的文件，按删除行数取前 5；每行有新增 / 删除 / `net` 净变化，删除 ≥ 2× 新增的标 ⚠「删除显著多于新增」；改名按新路径列，二进制文件不计行）、**被删注释**（diff 删掉、同文件新增行里没有原样出现的注释行，最多 20 行，带旧文件行号）、**验证结果行**（从汇报里抽出的 `ok  <pkg>` / `FAIL` / `--- FAIL:` / `PASS` / `*_EXIT=n` / `exit=n` / `tsc=n` / `Test Files … passed` / `Tests … passed`，最多 30 行）、**汇报里的验证代码块**（汇报「验证」/ Verification 标题下的 ``` 块，最多 3 块，明确标 `来源: agent 自述`——job 没有 verify 步骤时只能当参考）。作用是先看哪里可疑（顺手删注释、大段删除、汇报里到底贴了哪几行验证），不是裁决依据。`--json` 打 `{id, status, review_hints}`，字段见 `docs/reference/http-api.md`。
- 验收标准随活走：非 exec 的 agent job，prompt 末尾追加「## 验收标准」并要求汇报逐条答「满足 / 未满足 / 无法验证 + 依据」；exec job 只记录、照样在面板显示。plan todo 用 `--acceptance` 或 `--acceptance-from-issue <issue-id>`（从当前仓库 tracker 读该 issue 的验收标准）。
- 交付约定：项目 `scope_discipline: auto|on|off`（默认 `auto` = plan todo 派出的、要人验收的、带验收标准或 scope 的 job；`on` = 所有非 exec 批处理 agent job；交互与 `--session` 不加）会追加「## 交付约定」：只改与任务相关的内容，范围外问题写进汇报的「## 发现但不碰」（`- <位置>：<问题>`），发现注入的记忆与实际不符用 `gofer memory flag` 上报。单次关闭 `--no-scope-discipline`。
- 越界文件只是提示，不挡 accept；已提交的文件也算，共享 checkout 里他人同期的提交可能造成误报。
- 经验候选：项目 `knowledge_capture: auto|on|off`（口径同上）开启时，「## 交付约定」还要求把可复用经验写进「## 可复用经验」。交付时记成候选，**不自动入库**：`gofer memory candidates` / `accept <id> --key k` / `reject <id>`，见 [tracker.md](tracker.md)「经验候选」。
- 裁决前自己核验（跑测试、看 diff）——汇报是 agent 自己说的。

## 并行：--worktree 与目录锁

**--worktree**：多个 agent job 在同一 checkout 里并行改代码会互相踩（`.git/index.lock` 残留、互相覆盖）。加 `--worktree` 让每个 job 在 `<仓库顶层>/.worktrees/<job-id>` 的独立 worktree 里跑，提交落在分支 `gofer/<job-id>`，主 checkout 不动。`--cwd` 仍相对项目根；父检出里还不存在的子目录也行（只是在 worktree 里按需创建，`--worktree-base` 所指提交里才有这个子目录时同样可用）。`--worktree-base <ref>` 指定基线。项目可设 `worktree_default: true`。任务书里提醒 agent：不要切分支、不要 push。

位置与分支可以按项目配置改（模板 `{name}` / `{job_id}`），单个 job 也能覆盖：

```bash
gofer job run -p <project> -a <agent> --worktree --worktree-name <名> --branch <分支名> --prompt "…"
# 项目配置（见 server-config.md「项目」）：
#   worktree:
#     dir: ".worktrees/{name}"     # 默认 `.worktrees/{name}`
#     branch: "{name}"             # 默认 gofer/{job_id}
#     links: [web/node_modules]    # 从主 checkout 链接进 worktree 的目录
#     add_timeout_sec: 600         # `git worktree add` 的超时（默认 600s，上限 3600）
```

- `worktree add` 单独算超时：它要 checkout 整棵树，冷缓存 / 慢盘上要几分钟，所以默认 600s，项目可用 `worktree.add_timeout_sec` 调大；定位仓库、删登记、remove 等其它 git 动作仍是内部的短超时。超时报错会写明本次预算是多少、靠哪个配置项调大。add 失败或超时后会自己收拾：用 `git worktree remove -f -f`（被打断的 checkout 带 initializing 锁，单个 `--force` 拒删）删掉半截目录与 `.git/worktrees` 登记，删不掉就兜底删目录再删掉这一条登记（只删目标自己的 `.git/worktrees/<名字>`，不用 `git worktree prune`：它删的是本文件系统里目录不存在的全部登记，容器里的 worker 会把主机建的 worktree 登记一并删掉），不会把半截 worktree 留给下一个 job 撞名。
- `--worktree-name` 只允许字母、数字、`.`、`_`、`-`；没给时 `{name}` = job id，所以默认布局不变。
- 同名 worktree 目录或同名分支已存在时**提交失败**（不复用：两个 job 共用一个 worktree 就会抢同一个 index）。
- `--branch` 覆盖项目的 `worktree.branch` 模板。
- 其它入口用同名字段：HTTP `POST /v1/jobs` 与 MCP `gofer_run_job` 的 `worktree` / `worktree_base` / `worktree_name` / `worktree_branch_name`，校验与 CLI 是同一套。
- `links`：worktree 建好后，在执行机上从主 checkout 的同路径建链接（Windows 目录联接、其它平台符号链接），让 job 用上没人提交的依赖目录。源不存在、worktree 里已有同路径、建链接失败都只记一条事件（`job.worktree_links`）并继续执行，不会卡住 job。**实际建成的链接会记在 job 上**（`worktree_links`）；`job worktree rm` / `--cleanup` 按这份记录逐个删链接，再扫一遍 worktree 顶层与已知路径删掉残留的链接 / 联接，最后才删 worktree —— 事后把某条 `links` 从配置里删掉也不会顺着残留链接删掉主 checkout 里的内容。
- worker 上的 job 由那台 worker 建 worktree 与链接（它执行、它拥有 checkout）。

```bash
gofer job worktree ls [-p <project>]                       # 分支 / 领先提交 / 是否脏 / 是否已合并
gofer job worktree merge <job-id> [--squash] [--cleanup-others] \
      [--todo-done [--note <说明>]] [--comment <评论>] [--cleanup]
gofer job worktree rm <job-id> [--force] [--delete-branch]  # 清理；分支默认保留
```

`rm` 的边界：**正在被 job 使用**（含自动续接出来的新 job —— 它承接源 job 的同一个目录）时一律拒绝（409）并指明是哪个 job，`--force` 也不覆盖；git 已经把登记和文件清掉、只剩目录删不掉（Windows 上有进程占着）时照常删完分支并返回成功，用 `warning:` 列出残留目录；目录还被锁住什么都没能删时返回 409 说明原因，不留「目录在、分支没删」的半状态。

```bash
gofer job wait <id>... [--any] [--timeout 30m]             # 等到终态，输出状态 / 退出码 / 标题
```

合并规则：只支持 server 本机 runner（远程 worker 的返回 409）；主 checkout 不能有未提交的**已跟踪**改动且须在命名分支——但改动若只在 `.gofer/tracker/` 下则放行（其它文件会在 409 里列出文件名）；`.git/index.lock` 被占用时每秒检查、最多等 60 秒，超时 409 且不删锁；冲突时自动 abort 复原并列出冲突文件，**不做任何收尾**；worktree 上有仍在使用它的 job（包括被合并 job 自身仍在运行）时 merge 返回 409，并列出这些 job；从不 push。

合并成功后的收尾（都可省略，失败只给 warning，不影响已完成的合并）：

- `--todo-done [--note <说明>]`：把该 job 所属 plan todo 标 done，说明默认 `<分支> 合入 <主线短 sha>`；job 不属 todo 时忽略并提示。
- `--comment <评论>`：在 job 上留一条评论（按当前凭据身份，`@` 照现有规则处理）。
- `--cleanup`：删依赖链接 → 删 worktree → `git branch -d` 删已合并分支。若合并后、清理前有 job 开始使用该 worktree，合并照常成功但跳过清理，并在结果 `warnings` 中写一条以 `cleanup skipped:` 开头的警告。

`job wait` 用来代替手写轮询：默认等到全部 job 终态，`--any` 任一终态即返回；`--timeout` 到点非零退出并列出还在跑的 job。

**目录锁**：同一工作目录（含祖先 / 子目录）上不许两个**可写 agent job** 同时跑，后来的停在 `waiting_dir`（不占执行位，可取消），`job show` 打出持有者。提交时就已经排上锁的，`gofer job run` 在 `submitted` 那行之后直接打出持锁 job、锁住的路径与建议，不用再跑 `job show` 才发现。exec 与只读 job 默认共享。持续会话只在**跑一轮**时占锁，等输入期间让出（见「ACP 持续会话」的 `--keep-dir-lock`）。

- **首选 `--scope '<glob>,…'`**：同一 checkout 改不同目录时，独占 job 会把目录锁收窄到 scope 推出的路径；声明多大就锁多大，scope 不相交的 job 可以并行。空前缀（如 `**/*.go`）、不在 git 仓库内或推导路径越出项目根时，退回锁 cwd，并记录 `job.lock_scope_fallback` 事件。
- **需要独立提交或同一处并行改，用 `--worktree`**：同一 checkout 的并行提交仍可能争用 `.git/index.lock`，worktree 能隔离分支与索引。`--worktree` job 不取目录锁；`--lock` 与 `--worktree` 同用时，锁声明不生效。
- `--lock <子目录>`（可重复）作为显式进阶选项把锁收窄到指定目录——顶层目录包含多个仓库时可用；项目开 `dir_lock_mode: repo` 后，cwd 下有嵌套仓库的可写 job 必须声明 `--lock`（能推出锁路径的 `--scope` 也算）或显式 `--shared-dir` / `--exclusive-dir`，否则提交被拒并列出可选仓库；**续接**（`job resume --lock`）同样能换锁，见上「中断后续跑」。
- `--shared-dir` 放弃独占（自担风险）；`--exclusive-dir` 强制独占（exec 也独占）。
- `--lock-wait <秒>` 限等锁时长（0 = 不限，是否允许由 server 决定）；超时报错写出实际锁路径与持有者。串联多个长 job 时显式设值。
- agent 的 `max_concurrent` 另限单个 agent 的并发，超出停在 `queued`。
- **远端 worker 的 `max_concurrent` 也一样排队不失败**：派到一台已满载 worker 的 job 停在 `queued`，记一条事件 `job.waiting_worker`（带 worker id 与 `in_flight` / `max`），共 worker 空出名额后按提交顺序派发；排队时间不计入 job 自己的超时，上限由 server 的 `worker_queue_max_wait_sec` 控制（默认 30 分钟），超时才失败并写明原因。`gofer job show <id>` 的事件里能看到它到底在等什么。

## 交付：合并 / 推分支 / 开 PR

`--worktree` job 结束后可以自动把分支交出去，按项目配置 `delivery` 或 job 的 `--deliver`：

| 方式 | 做什么 |
|---|---|
| `merge` | 合进仓库主 checkout 当前分支（同 `job worktree merge`：主 checkout 要干净、冲突就中止复原）；`push_base: true` 时再推基线分支 |
| `push` | 把分支推到 remote（分支名按 `delivery.branch` 模板，默认 `gofer/<job-id>`），不开 PR |
| `pr` | 推分支并开 PR / MR：GitHub（含企业版）、GitLab（含自托管）、Gitea / Forgejo，按 remote 地址识别平台 |

- **什么时候**：没开验收的 job 在 done 且有新提交时交付；开了验收的在 Accept 后交付（`gofer job accept <id> --no-deliver` / web 勾「本次不交付」则不交付）。没有新提交、失败或取消的 job 不交付。
- **worktree 仍有别的 job 在用**：merge（以及带清理的交付）要求同一 worktree 里除本 job 外没有未结束的 job（例如续跑、在同一 worktree 派的 job）；有则不合并，交付结果为 `failed`，原因里写明占用的 job。自动交付遇到这种情况会记下来，占用它的 job 全部结束后自动再交付一次，最多重试 3 次；超过次数后保持 `failed`，用 `gofer job deliver <job-id>` 手动重试即可（server 重启后不再自动重试）。交付在 worker 机器上执行时同样先做这个检查，但跨机器不自动重试。
- **推送许可**：`push` / `pr`（以及 merge 的 `push_base`）要求项目配置 `delivery.allow_push: true`，job 上不能临时打开；从不 force push。
- **平台 token**：只在执行交付的机器上读环境变量（GitHub `GITHUB_TOKEN` / `GH_TOKEN`，GitLab `GITLAB_TOKEN`，Gitea `GITEA_TOKEN` / `FORGEJO_TOKEN`，或 `delivery.token_env` 指定的名字）；GitHub / GitLab 没有时尝试已登录的 `gh` / `glab`。没有 token 时只推分支，结果里给出平台「新建 PR」的链接。推送用 git 自己的凭据。
- **代理**：执行交付的机器只能经代理访问平台时，配 `delivery.proxy`（推送与平台 API 都走它）；不配时推送用 git 自己的 `http.proxy`，平台 API 也跟随 git 对该 remote 的 `http.proxy`，再退到 `HTTPS_PROXY` 等环境变量。
- **PR 内容**：标题取 job 标题，正文带任务说明（提交时写的 prompt，不含 gofer 注入的规则与约定段）、验收标准、提交列表、改动统计、verify 结果、用量、验收结论和 job id；回到 gofer web 的 job 链接默认不放（web 地址常是内网，PR 可能公开），要放就开 `delivery.job_link: true`。同一分支已有打开的 PR 时直接复用。仓库公开时注意 prompt 本身别写内部信息。
- **worker 上的 job**：在那台 worker 上执行（内部 job，`--all` 才列出），那台机器要有推送凭据和平台 token。
- **预览**：`job deliver <id> --dry-run` 只打印将要用的模式、分支、目标分支、PR 标题与正文，不执行、不记录；`needs_review` 的 job 也能预览，accept 前先看一眼 PR 会写什么。
- **结果**：`job show` 的 `delivery:` 行、web job 详情的「delivery」（含 PR 链接，done 后可选方式手动交付 / 重试）；交付失败会通知（`job.delivery_failed`）。

```bash
gofer job run -p <project> -a <agent> --worktree --deliver pr --prompt "…"   # 本次覆盖项目的交付方式
gofer job deliver <job-id> [--mode merge|push|pr] [--draft|--ready] [--branch <名>] [--dry-run]   # 交付 / 重试；--dry-run 只预览，不执行
gofer job accept <job-id> --no-deliver                                         # 通过但不交付
```

配置见 [server-config.md](server-config.md#交付worktree-job)。

## 停滞看门狗、故障转移与重试

- **停滞**：非交互 job 若 N 秒内 stdout / stderr 都没有新输出，判停滞、杀进程、`failed: stalled: no output for Ns`；该错误按瞬时错误处理，自动续投 / 故障转移会接管。已提交的停滞 job（开始之后仓库有新提交）不直接续投，先续同一会话一轮只问结论（事件 `job.stalled_confirm`，每个原 job 一次，不接管、不重试）：`pass` 记 `job.stalled_confirmed`、原 job 仍是 failed、挂的 todo 按完成；`rework` 走一次自动续投（受次数上限）；`fail` / `human` 按自报规则；没结论或这一轮失败则记 `job.stalled_unconfirmed`、todo 保持进行中并在「等我」出一张卡（`subtype: stalled_unconfirmed`）。没有新提交的停滞 job 照旧自动续投。N = `--stall-timeout` > agent `stall_timeout_sec` > server `stall_timeout_sec`（默认 900）。exec job 默认不判停滞，交互 job 恒不判；等人作答与 verify 期间不计时。`--no-stall` 关掉。
- **故障转移**：agent 因供应商错误（rate limit、at capacity、429、stream disconnected 等）挂掉、自己也续不了时，server 用候选 agent 以原请求重提一个新 job（同一 cwd，prompt 前加「上一次由 X 执行、只做剩余部分」，标题加 `(→omp)`），继承 plan / tags / review / verify 等。候选来源 `--fallback a,b` > 项目 `agent_fallbacks` > agent `fallback_agents`，提交时冻结；`--no-fallback` 关掉。配置见 [server-config.md](server-config.md)「故障转移与健康度」。候选被跳过（项目不允许该 agent、或轮到时重提被拒）不再只剩一行 server 日志：job 上记 `job.fallback_skipped` 事件（`agent` + `reason`），`job show` 的事件里能看到为什么没换成它。
- **重试**：`--retry <n>[:<退避秒列表>]` 失败后按退避重跑（n 含首次），`--retry-on <退出码>` 限定只在这些退出码时重跑，`--no-retry` 关掉。`gofer job retry ls <id>` 看重试链、`job retry cancel` 取消某次待重试。
- 故障转移出的 job 继承源 job 的 worktree。worktree 失效时不转移、不重试；若 job 在开跑前复查发现 worktree 已失效，会以失败类 `worktree-gone` 结束，不会被续跑、转移或重试。

## 任务书模板（-t / --var）

把每天重复的「通用约束 + 交付要求」写成**模板**（server 上的 md 文件：frontmatter 给 job 默认值 + 正文即 prompt），提交时只给模板名和变量：

```bash
gofer template ls [-p <project>]                              # 能用哪些模板
gofer template show <name> [-p <project>] --var tasks="…"     # 预览：来源 + 变量表 + 服务端渲染后的正文
gofer job run -p <project> -t impl-batch --var tasks="1. 加 foo 子命令" --prompt "补充：不要动 web/"   # --prompt 追加在正文之后
gofer job run -p <project> -t impl-batch --var task=@brief.md    # 变量值从文件读
gofer job run -p <project> -t impl-batch --var task=@- --prompt "补充"  # 从 stdin 读
```

- 变量值的 `@` 形式：`--var k=@file` 读文件内容、`--var k=@-` 读 stdin、`--var k=@@text` 表示字面量 `@text`。值在 **CLI 侧**读取（server 只收到解析后的值）；文件不存在 / 是目录 / 超过 1 MB 时报错并指明是哪个变量。

- 位置：项目的 `<项目根>/.gofer/templates/<name>.md` 优先，其次 server 的 `<config-dir>/templates/<name>.md`。模板在 **server** 那台机器上，`template show` 是问 server。worker-only 项目只能用全局目录。
- frontmatter 白名单：`desc`、`agent`、`runner`、`model`、`timeout_sec`、`tags`、`verify`、`verify_timeout_sec`、`review`、`read_only`、`worktree`、`fallback_agents`、`budget`、`vars`（`{name: {default, required, desc}}`）；其它键解析即报错。**显式 flag > 模板默认 > 项目默认**。
- 正文变量：`{{name}}` 取 `--var`（没给用 `default`，`required` 缺值 → 400 列出缺项）；内置 `{{project}}` `{{cwd}}` `{{date}}` `{{head}}`，挂 plan todo 时还有 `{{plan_title}}` `{{plan_description}}` `{{todo_title}}` `{{todo_note}}` `{{todo_id}}`；`{{include: common.md}}` 拼同目录片段（只一层）。没人给值的未声明变量原样保留并告警。
- job 记录里存渲染后的 prompt 与模板名 / 变量，重跑不再渲染。`-t` 与 `-f`、与 `--` 后的 argv 互斥。
- 写项目自己的模板：把本项目的验证命令、禁区、汇报格式写进去，放在项目的 `.gofer/templates/`。示例见 <https://github.com/inhere/gofer/tree/main/docs/examples/templates>（参考写法后按本项目改）。

## 提交与 diff 采集

- 提交采集：job 开跑时记 `base_sha`，终态时把 `base..HEAD` 的提交（最多 50 个）写进 `commits`，`job show` 与 web「提交」块可见；worker 上的 job 同样回传。
- 带 `--todo <todo-id>` 时终态自动写回该 todo：成功 → todo `done`，备注追加 `<job-id> ✓ N commits: <sha> <subject>; …`；`needs_review` → 追加「待验收」（accept 后补 done）；失败 → 状态不动，追加 `<job-id> ✗ <status>: <原因>`。
- 项目 `capture_diff: auto|on|off`（默认 auto：cli-agent 与要验收的 job 采集未提交改动与本 job 的提交，存 `changes.diff`；普通 exec 跳过）。exec 也要审计时设 `on`；超大 diff 截断时附文件清单。采集失败不影响 job 终态。

## 工具调用审批（pending_interaction）

acp-agent 的工具调用若被项目 `approval` 策略（`mode: ask|strict`）拦住，job 停在 `pending_interaction`：

```bash
gofer job interactions <id>                         # 被求批的调用与可选 optionId
gofer job answer <id> <interaction-id> <optionId>   # 作答（web 交互面板 / 「待我决策」同样可答）
```

无人作答到 `timeout_sec` 按 `on_timeout` 兜底（默认 reject）。

等人作答的时间**不计入** job 的每轮超时：job 停在 `pending_interaction` 期间，这一轮的计时暂停（答完恢复），所以人回得慢不会让 job 以 "turn timed out" 失败。暂停 / 恢复各记一条 job 事件（`job.turn_timeout_paused` / `job.turn_timeout_resumed`，详情带本轮预算 `timeout_sec`、已用 `used_sec`、剩余 `remaining_sec` 与 `interaction_id`）。审批自己的 `timeout_sec` 照旧兜底，因此等待仍有上限；会话 / job 的总时长上限（`--max-session`、`--timeout` 的整体上限）不暂停，照旧按墙上时间算。

`mode: ask` 下，agent 调用 **gofer 自己的工具**时按**工具名**放行，不看它报的 `kind`（ACP agent 常把 MCP 工具报成 `other`，而 `other` 在默认 `ask_kinds` 里）：默认名单 `auto_allow_tools` 是 gofer 的只读 MCP 工具（`gofer_work_list`、`gofer_today_list`、`gofer_get_job`、`gofer_list_*` …）加**只写建议、不改状态**的几个（`gofer_today_advise`、`gofer_work_merge_suggest`、`gofer_memory_suggest`——它们只写一条建议，由人采纳或忽略），名单唯一来源是 `internal/mcptools`。放行原因记在 `artifacts/acp.jsonl`：只读工具 `reason=gofer_readonly_tool`、建议类 `gofer_advice_tool`、管家本职写工具（见下一行的 `steward.approval`）`gofer_steward_tool`、名单里的其他工具 `auto_allow_tool`。

- **配置**：`approval.auto_allow_tools`（放行名单）/ `ask_tools`（永远问人，优先）。两者都按工具名匹配，可写裸名或 MCP 限定名（`mcp__gofer__gofer_today_advise`）、大小写不敏感，也可以写别的 MCP server 的工具名（如 `mcp__docs__search`）。写了 `auto_allow_tools` 就**替换**默认名单（含 gofer 只读工具，想保留请一并列出）；不写 = 默认名单；写 `auto_allow_tools: []` = 只按 kind 判。项目 `approval`、`mail.agents.<名字>.approval` 与 `steward.approval` 都用这几个字段（结构相同）。
- **管家有自己的策略**（`steward.approval`，缺省 `mode: ask`）：管家的本职就是 gofer 写工具（记备注、设提醒、请会话汇报、维护自己的笔记），所以它这一条会话额外放行这几个写工具（`reason=gofer_steward_tool`），否则每次整理都停下来等人、超时被拒后整轮以 refusal 结束。这条策略只作用于管家 job（随 job 保存的 `session_approval`），项目里其他 ACP 会话照旧按项目策略问人；写文件 / 执行命令 / 其他 MCP server 的工具、以及 `mode: strict` 下的一切仍问人。细节见 [work-items.md](work-items.md) 的「管家」一节。
- **伪造不了**：权限请求里可用的身份只有工具标题（`title`）：`mcp__<server>__<tool>` 必须限定在 gofer 自己的 MCP server（gofer 注入的名字固定是 `gofer`；若你把同一个 gofer 二进制绑在别的名字下，该名字也算），裸工具名只在这个会话**确实拿到过** gofer MCP 时才算。所以别的 MCP server 的同名工具、没注入 gofer MCP 时的冒名裸名、名字前缀像 `gofer_` 的工具，都照旧按策略审批（`rawInput` 是 agent 自己填的参数，不能作为身份依据）。
- **其余照旧**：写文件、执行命令、提交 job、改状态、写记忆等写类工具仍逐次问人；`mode: strict` 每个工具都问人。（两条例外都是“这一个 job 的活就是调这个工具”：收件会话回信 `gofer_session_mail_reply`、管家用上面那几个写工具。）

## 日志：stdout / stderr 的分工

- `gofer job logs <id>` 读 stdout / stderr；交互 job 读 `pty.txt`。
- 配了 `output_format: ndjson` 的 agent（claude stream-json、omp json 等）：**stdout = 最终答复，stderr = 过程事件**（逐 token 增量在采集时丢弃，单行事件过长会截断）。`job show` 的 `ndjson_kept` / `ndjson_dropped` / `ndjson_truncated` 是保留 / 丢弃 / 截断行数；agent 定义开 `ndjson_raw: true` 才另存未过滤的 `stdout.raw.log`。
- 看不到输出时先分清「agent 没输出」还是「被过滤了」：开 `ndjson_raw` 重跑一次对照。
- acp-agent：`stdout.log` 是 agent 文本，`stderr.log` 是紧凑事件行，`artifacts/acp.jsonl` 是完整结构化记录（按授予的 `--secret` 值掩码后写入；修复前写下的旧记录没有这层掩码，读取时只做模式脱敏）。
- `job show` 还打出 dir（独占 / 共享、等锁时的持有者）、todo、`base_sha`、commits、verify、usage（用量与成本）、xfer 计数。
- 时间按服务端本地时区渲染并带偏移。
- 多回合的 job（多轮 `say` 的持续会话、ACP job）只看 logs 会丢掉前面的回合：`job show` / `job logs` 末尾会多一行「共 N 回合」，用 `job transcript` 逐回合读（下一节）；`job logs` 的这行打在 stderr，不影响脚本读 stdout。

## 按回合读长 job 的记录（job transcript）

一个 job 可能有很多回合：持续会话里每轮 `say`、ACP job 的每次 prompt。stdout 只留最后一轮回复，所以要回看某几轮或找一句话时用 `job transcript`：

```bash
gofer job transcript <id>                       # 概要：每回合一行（回合号、角色、字数、工具、用量、错误、开头预览）；默认就是它
gofer job transcript <id> --turns 2-3           # 第 2–3 回合全文（--turns 2 = 只第 2 回合）
gofer job transcript <id> --head 2 | --tail 2   # 头 / 尾 N 回合全文
gofer job transcript <id> --search "<关键词>"   # 哪些回合包含这个词，及其前后片段
gofer job transcript <id> --out notes.md        # 自动翻页，把全部结果写成客户端本地文件（server 不写文件）
```

- **一次只取一个模式**：`--outline` / `--turns` / `--head` / `--tail` / `--search` 互斥（都不给 = 概要）；`--search` 是字面子串（不分词、不调外部命令），最长 200 字符。参数不合法一律 `400`。
- **分页**：一次响应最多 64KB 正文。被截断时命令末尾打印 `-- more: --cursor <回合:偏移>`，带这个 `--cursor` 再请一次就从断点接着取——一个很大的回合也能分几次取完。`--out` 自己跟着游标翻到底。
- **数据来源**（按顺序取到哪个用哪个）：
  - claude / suga 这类 stream-json agent：执行时就写好的逐回合记录（每回合正文有上限，超出标 truncated）；正文写入前已按该 job 授予的 secret 值掩码。
  - ACP job（含跑在远程 worker 上的 ACP job）：该 job 的结构化事件记录 `artifacts/acp.jsonl`，按 prompt 切成回合，带工具计数。
  - 其他 agent（codex exec 等纯文本日志）：没有回合概念，整份 stdout 当一个回合返回。
- 权限与读日志相同（别人的 job 需要相应的读权限）；接口只读。HTTP `GET /v1/jobs/{id}/transcript`（参数与游标同上），MCP `gofer_get_job_transcript`。
- 远程非 ACP job 目前只回传 stdout / stderr 到 server，所以它的转录就是那份 stdout（一个回合）。`job show` / `job logs` 里的回合数是同一套判定。

## 规则、skill 与角色

`job run` 还有：`--rule "<强制规则>"`（注入到 prompt 顶部，可重复）、`--skill <名>`（给本 job 挂载 skill，可重复）、`--no-rules` / `--no-skills`（不注入任何绑定）、`--role <预设>`（填 agent / system prompt / project / tags）、`--system-prompt`。server 侧的规则库 / skill 库用 `gofer agent rule …` / `gofer agent skill …` 管理。细节见 `--help`。

`--prime-keywords "子系统,语言,模块"` 给注入的 tracker-prime 选材：命中的记忆 / 规则在里面注入全文、排最前并标「（相关）」，未命中的照常按 cwd 列出（预算不够时先截掉）。缺省读环境变量 `GOFER_PRIME_KEYWORDS`，显式 flag 优先。派活时建议给出任务涉及的子系统 / 语言 / 模块名（如 `"job, rules"`），理由是选材命中。详情见 [tracker.md](tracker.md)「prime：会话开场注入什么」。

## 脱敏、秘密扫描与删除

- 提交时 `job run` 对命令 / prompt / 标题 / tags 做常见秘密形态扫描，命中只在 stderr 提示位置、不阻止；`--no-secret-check` 关闭。
- `gofer job redact <id> --literal-from-stdin`（或重复 `--pattern <RE2>`）：从终态 job 的记录与结果文件里抹掉秘密，原文只从 stdin 进入，输出只有计数。只限 job owner / 管理员；远程缓存、已发通知和外部日志不在范围内。带该 `job_id` 的信件（以及收集箱条目里引用它们的摘要）一并处理。
- `gofer job secret-scan --literal-from-stdin [--pattern <RE2>] [-p <project>] [--since <dur>]`：跨终态 job 查同一秘密，输出 job id、掩码标题、位置与计数，另有一段 `mail` 列出命中的信件（id、对话串、收发显示名、状态、项目、位置与计数；不回显正文）；加 `--redact --yes` 逐个脱敏（job 与信件都算），`--vacuum` 额外压缩数据库（可能持锁）。普通 caller 只看自己的 job 与它自己收发（含自己会话 / job 收到）的信件。
- `gofer job delete <id>... --yes`：删除终态 job 的记录与结果目录，保留删除审计。

## 派活给主机 agent 的注意事项

- **主机是 Windows 时反引号会被 PowerShell 吃掉**：agent 用 PowerShell 双引号字符串写文件时，`` `t `` `` `n `` 等会变成制表符、换行，Markdown 行内代码和注释被悄悄改坏，编译测试照样通过。任务书写明：改文件用 apply_patch，不要用 PowerShell 双引号字符串（含 `@"..."@`），非用不可时只用 `@'...'@`；提交前 `git grep -nP "[\x00-\x08\x0b\x0c\x0e-\x1f]" -- <改动的文件>` 无输出。
- 主机命令用 `cmd /c "…"` 包（PowerShell 会吞 git 输出）。
- **Windows 写出的文件常是 CRLF**：与容器共用的仓库最好有 `.gitattributes`（`* text=auto eol=lf`），否则容器侧会看到大批「已修改但 diff 为空」。
- **agent 的汇报不能当验收依据**：关键结论自己 grep 源码、自己跑测试；必要时要求它贴出指定命令的原始输出。

## 在 job 上留评论

```bash
gofer job comment <job-id> "验收：全量测试通过；我补了 abc1234（修 X）；已发布。"
gofer job comment <job-id> "退回：发现 Y 回归，续接修复见 job <新 id>。"
gofer job comments <job-id>
```

- 写：结论（通过 / 退回）、自己做的修改（附提交）、发现的问题、返工的后续 job id、验收与发布结果。几行事实即可。
- 不必评：很简单的 exec / 检测类 job（构建、查版本、读配置）。实施、方案候选、返工这类实质性 job 才评。
- **不要写 `@名字`**：人的评论里出现 `@agent` / `@role` 会真的派出一个 job。在 job 内部（设了 `GOFER_JOB_ID`）发的评论记为该 agent 的发言，不会派活。

## 交付核验（--check-prompt）

交付核验是 server 在 job 结束后做的**语义检查**：用它准备的材料（验证要求、汇报末尾、提交列表与 diff 统计、未提交文件、`--verify` 结果）请一个只读、无工具、单轮的核验 agent 判断交付是否满足要求。三者分工不同：

| 机制 | 谁做 | 判断什么 |
|---|---|---|
| `--verify` | 执行机上跑命令 | 命令（构建、测试）的退出码 |
| 交付核验 | server 请核验 agent | 汇报、提交与 diff 是否满足书面要求 |
| `needs_review` | 人 | 最终 accept / reject |

**验证要求有三种来源，合并使用（不是互相覆盖）：**

1. **显式**：`gofer job run --check-prompt "…"`（任务书模板、计划待办 `plan add-todo --check-prompt`、HTTP / MCP 的 `check_prompt` 字段同义）。
2. **任务书里的标记块**：prompt 或 `-f` 任务文件正文里写

   ```
   <delivery-check>
   - 至少 3 个 git commit，每块一个
   - 汇报列出未完成项
   </delivery-check>
   ```

   块可以有多个（按出现顺序拼接）；标记必须各自**独占一行**；代码围栏（``` / ~~~）里的同名标记不算；未闭合的块忽略。块**保留在发给 agent 的 prompt 里**（让 agent 知道会被怎样核验），同时被摘出来交给核验 agent。
3. **验收标准 `--acceptance`**：当 `server.delivery_check.include_acceptance`（默认 true）打开时，验收标准作为第三节进入核验材料，核验 agent 对照汇报里的逐条回答与提交证据判定。

显式与标记块都有时，`check_prompt` 里分为 `### explicit` / `### prompt_block` 两节，`check_prompt_source` 记为 `merged`（只有一种时为 `explicit` / `prompt_block`）；核验材料再加 `### acceptance` 节。长度上限（16 KiB）对合并后的整体生效，超出时提交被拒。

**触发条件**：`server.delivery_check.enabled` 为 true，且 job 有任一来源的要求（只有 `--acceptance` 且 `include_acceptance: false` 时不核验）。时序：agent 正常结束 → 先跑 `--verify`（失败则不核验，沿用原有路径）→ 核验。

- **合格**：照常 `done`，或按 `--review` / 项目 `require_review` 进入 `needs_review`。
- **不合格**：自动续接同一会话（job 评论里写结论，续接提示按条列出不合格项并标注来源节），最多 `max_auto_resumes` 轮（默认 2，0 表示不自动续接）；用完仍不合格则停在 `needs_review`，结论留在 job 上。核验续接的轮数独立计数，不占用瞬时错误的自动续投预算；续接期间计划待办保持 `doing`。
- **续接提交失败**：核验不合格、该自动续接却没能提交（会话不可用、被项目 / 上限拒绝等）时，job 转 `needs_review`（不是 `failed`，也不补发 `job.terminal`），原因写进 `check_error` 和 job 评论。
- **核验 agent 自己出错**（超时、不可用、输出不是合法 JSON、达到 `daily_limit`）：fail-open，job 保持原状态，记 `check_error` 与 `job.delivery_check.error` 事件，不会自动改代码。

**server 强制无工具**：核验 job 固定只读，并在 `server.delivery_check.args` 之后追加对应 agent 的无工具参数，管理员的 args 覆盖不了（claude `--tools ""`；codex 关 shell 工具；suga `--read-only`）。`agent` 不是 claude / codex / suga（含按命令名识别的改名）时，核验报错并 fail-open（记 `check_error`），不会带工具运行。

`gofer job show` 显示 `check_req`（是否带要求及来源）、`check`（裁决、轮次与不合格条目）、`check_resumes`、`check_error`，以及由核验触发的续接 job id（`continued by:`）。事件：`job.delivery_check.started|passed|failed|auto_resumed|error`。

配置在 `server.delivery_check`（默认关闭）：`agent`（需是带只读模式的 cli-agent）、`model`、`args`、`timeout_sec`、`max_auto_resumes`、`daily_limit`、`input_max_bytes`、`report_tail_bytes`、`include_acceptance`。`daily_limit` 是每天最多跑几次核验，按 UTC 天计数且**落库**（serve 重启不清零，负数 = 不限）。核验以隐藏的只读 job 运行（`gofer job ls --all` 可见）。要求写成可观测的条件（数量、文件、汇报内容），不要写成模糊的评价。后台 agent 的会话轮换与硬停见下一节。

### 后台 agent 的会话轮换与硬停

工作项整理器和管家共用一个会话 runner：每类按「类型 + 项目 + 工作目录 + agent + model」各记一个会话，**类型之间绝不复用**，同一类型内只有键完全一致才续用；换 agent / model 就开新会话。每次运行前按固定顺序决定：

1. 上下文用量占比达到 `max_context_ratio`（主规则，默认 0.7），或本会话已运行 `max_runs` 次（辅规则，默认 20，也覆盖不报告用量的 agent）：换新会话；
2. 显式配置了 `max_age` 且会话已超时：同样换新会话（兜底，默认关闭，未配置时**不按时间轮换**）；
3. 其余情况续用（agent 自己的 resume / load）；续用失败（会话没了、agent 拒绝）回退成新会话并记原因，不算这次运行失败。

上下文占比来自 agent 在 NDJSON 里报告的数据：suga 的 `turn_end.context`（`est_tokens` / `window` / `ratio`）、claude 的 `result.modelUsage.<model>.contextWindow`、ACP 的 `usage_update`（`used` / `size`）、以及通用的 `context_used_tokens` / `context_limit_tokens`；取流里最后一个合法值。agent 没有报告窗口（如 omp、codex）时占比是「未知」而不是 0，只按次数轮换，不会从模型名猜窗口。

```yaml
server:
  background_agents:
    session:
      max_context_ratio: 0.7   # 0~1，主规则
      max_runs: 20             # 辅规则
      max_age: ""              # 如 "24h"；空 = 不按时间轮换
    daily_cost_usd: 0          # 每类后台 agent 当天（UTC）累计花费上限，0 = 不限
    daily_tokens: 0            # 同上，按 token
```

**硬停**：整理器与管家当天（UTC）已报告的花费 / token 达到 `daily_cost_usd` / `daily_tokens`，新的运行被拒绝（整理器本次整理失败并说明原因，管家本次唤醒失败并显示原因；没有报告用量的运行不计入预算）；整理器原有的每日整理次数上限 `work.summarize_daily` 照旧。轮换与硬停都写审计事件（`background_agent.rotated`、`background_agent.hard_stop`），详情含类型、项目、原因与阈值。整理器的 `work.summarizer_session_max_runs` / `summarizer_session_max_age` 显式写了仍优先于统一值。

**查看与手动新开会话**：`gofer tool bg-agent ls [--json]` 列出每类后台 agent（整理器 `summarizer`、管家 `steward`、交付核验 `job_check`）当前的会话（项目、agent、运行次数、上下文占比；agent 没报告窗口时显示「未知」而不是 0%）和当天的运行 / 拒绝 / token / 花费；没有会话的类型显示为空。`gofer tool bg-agent reset <kind>` 结束该类型已记录的会话（所有项目），下一次运行新开会话；它不改配置、不删历史与用量、不中断正在进行的运行。两者只对人的凭据开放（读需要 `settings.read`，reset 需要 `settings.write`），job 凭据、worker token 与带项目 ceiling 的调用者被拒绝；reset 写审计。接口见 `docs/reference/http-api.md` 的 Background agents 一节。
