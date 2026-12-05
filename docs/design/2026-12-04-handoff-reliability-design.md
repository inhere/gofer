# 任务流转可靠性：打回改派、送达口径、巡检回执、中断现场、反复追问

> 状态：已批准（2026-12-04，Q1–Q4 按推荐）。issue：gofer-n5h4（隶属 gofer-0py5 常驻会话与团队的后续增量）。
> 来源：WP `docs/refer/2026-12-03-agentteams-analysis.md` §3.2 / 3.4 / 3.5 / 3.6 / 3.7。§3.1、§3.3 已在第 28 批落地（leader.wake_on、上游交接），§3.8（team apply）依赖本稿的 R3，放下一轮。

## 0. 目标与边界

五项都围绕同一个问题：**任务在 agent、计划和人之间流转时，状态要说得准、能留痕，出问题能被发现**。每项单独成本小到中，合成一批做。

不做：
- 不做自由群聊、不做后台 reconcile 循环。
- 不在平台内置模型判断：所有判定都是确定性规则，模型只通过已有工具（submit_result、ask）报告。
- 不放宽任何权限；改派和返工仍走现有派发与审批路径。

下文每条都标「约定」（靠提示词 / 文档，代码不拦）或「强制」（代码拒绝不合规的写入），对应调研 §3.9 的习惯。

## R1 打回与返工：绑定确切结果，原项留痕，返工项接在原位置

### 现状
- 验收卡指纹 `jobstore.JobFingerprint` = `status|updated_at`，不含结果提交；验收后有人往分支再推提交，卡片不会过期。
- 打回 = `RejectJob`（可 `resume` 续跑同一 agent）。plan 里没有「这一项被打回、改由别的 agent 或拆成修复项」的结构；被打回的那次只在 job 事件和评论里。
- todo 状态五种：pending / ready / doing / done / skipped。

### 设计
1. **指纹含结果**（强制）：验收卡指纹加上 job 的结果提交（worktree 分支 head，无则空）与汇报摘要（submit_result 的 decision+reason 的短哈希）。卡片带着的指纹与当前不符 → 409 `stale_card`，web 提示「结果已变化，请重新查看」。只改指纹计算与卡片下发，路由不变。
2. **todo 打回**（新命令，强制）：
   ```
   gofer plan reject-todo <todo> --note "<理由>" [--replace "T05a 修复…" [--assign <agent>] [--model …]]…
   ```
   - 原 todo 进新终态 `revision`（保留 job、汇报、note；不再派发，不能改回其他状态）。`revision` 对后继的依赖判定**不等于** done/skipped。
   - 不带 `--replace`：原 todo 复制成一个新 todo（同标题加「（返工）」、同派发字段、note 带上打回理由），占原位置。
   - 带 `--replace`（可多个，按顺序串成链）：新 todo 依赖原 todo 的前驱；原 todo 的后继改为依赖链尾。
   - 守卫：原 todo 必须是 done 或 doing（doing 时先取消其 job）；任一后继已在 doing/done → 拒绝（不静默改写已开始的工作），提示先处理后继；依赖改写在一个事务里完成并检查无环。
   - 新 todo 的任务书「上游交接」多一行「上一版被打回：<理由>，结果见 <job>」。
3. **与续跑的分工**（约定）：同 agent 小修用现有 `job reject --resume`；改派、拆分、要保留上一版记录的用 `reject-todo`。文档写进 gofer-usage 的 plan reference。

### 待定
- Q1：`revision` 是新状态值，还是 skipped + 标记字段？推荐新状态（web、brief、gate 都能直接区分；旧客户端把未知状态显示为原文即可）。

## R2 送达口径统一

### 现状
job 结束通知（`--notify-session`）、seat 定时送话 / flush、team 路由、leader 唤醒、信箱各自有状态词（claimed、confirm、pending flush、unknown…），web 时间线显示不一致，「已入队」常被读成「对方已看到」。

### 设计
1. 共用枚举（强制，类型层面）：`queued`（已写入待发）/ `sent`（已交给传输层，有对方回执 id）/ `consumed`（对方确实开始处理：hook 注入成功或 ACP 回合真的开始）/ `unknown`（发出后拿不到证据）/ `failed`（确定没送出）。只在拿到对应证据时前进，**不伪造成功**。
2. 各通道映射到这五个值，存原状态词的地方保留原字段、新增 `delivery_state`（或在读取层映射，见 Q2）。web 时间线与「等我」卡统一按枚举显示，文案「已送达对方」只用于 consumed。
3. 实施第一步是**逐通道核对**现有状态与能拿到的证据，写成表放进计划附录；核对不出 consumed 证据的通道最高只到 sent。

### 待定
- Q2：存储层加列，还是只在 API/读取层映射？推荐先读取层映射（无 schema 变更），发现查询需要再加列。

## R3 定时巡检的「发送 / 跳过」回执

### 现状
schedule 有 shell 前置检查与 `skip_unchanged`（按输出判断）、跨轮上下文 `GOFER_PREV_*`。agent 自己判断「没有新东西」时，只能写在汇报正文里，人每轮仍被通知。

### 设计
1. `gofer_submit_result` 的 decision 增加 `skip`（强制：必须带非空 reason）。只对 schedule 触发的 job 有意义；其他 job 报 skip 按 pass 处理并在 job 上标一行提示。
2. schedule 侧：
   - skip 的轮次：不发结束通知、不进「等我」，schedule 历史里记一行「跳过：<reason>」。
   - 有内容（pass/rework/fail/human）：照旧。
   - 连续 N 轮（默认 3，schedule 可设 `missing_receipt_alert`）**没有任何 submit_result** → 出一张「巡检没有回执」卡。不从汇报正文推断结果。
3. 检查点（约定 + 数据）：跨轮上下文增加 `GOFER_PREV_RECEIPT`（上一轮的 decision 与 reason），agent 自己在 reason 或汇报里写「上次检查到哪」；gofer 不解析内容。
4. web schedule 详情：每轮一行，跳过的轮次灰显可展开理由，便于抽查模型是否滥用 skip。

### 待定
- Q3：N 的默认值 3 是否合适？

## R4 续跑时告知中断现场

### 现状
自动续跑、故障转移、worker 重启接回时，续跑任务书只说「被什么错误打断」（`autoResumePrompt`），不说上一轮停在哪个工具调用上；agent 可能重复一条已经生效的写操作。

### 设计（最小版，约定）
1. 续跑前读源 job 的 `artifacts/acp.jsonl`，找最后一个**只有开始、没有结果**的工具调用（按 tool call id 配对）。
2. 有 → 续跑任务书多一行：「上一轮在执行 `<工具名> <参数摘要，单行，限 200 字>` 时中断，结果未知；先核查它是否已生效，再继续。」无记录或读失败 → 不加，不影响续跑。
3. 只读已有记录，不挡住续跑（硬围栏等出过重复副作用的事故再议）。参数摘要过 secret 脱敏（复用现有 redact）。
4. 终端会话（非 ACP）没有结构化记录，不做。

## R5 同一问题被反复追问

### 现状
`gofer_ask_human` / plan decision 有过期和一次提醒；agent 反复问同一件事不累计，plan 也不会因此卡住。

### 设计
1. ask 增加可选 `key`（agent 自己给的问题标识，约定：同一问题用同一 key；不做文本相似度）。
2. 同一 job（或同一 todo 的各次 job）用同一 key 再问、且上一问仍未回答或刚被回答过：不新建卡，在原卡上 `repeat_count+1`、刷新时间，卡片显示「已问 N 次」（强制）。
3. `repeat_count` 达到阈值（默认 3）：所属 todo 置 blocked（复用 plan 的 block 机制），推送一次「卡住：同一问题已问 N 次」，人回答或 `plan resume` 解开。
4. 没给 key 的 ask 行为不变。

### 待定
- Q4：阈值 3、范围按 todo 累计（跨续跑）是否合适？推荐按 todo 累计。

## 6. 分期与执行方（草案）

| 项 | 内容 | 执行方 | 依赖 |
|---|---|---|---|
| A1 | R1 指纹含结果 + `revision` 状态 + reject-todo 存储与依赖改写 | sonnet（库表核心判定、事务） | — |
| A2 | R1 CLI / HTTP / web / 交接行 / 文档 | suga | A1 |
| B1 | R2 逐通道核对表 + 读取层映射 + web 时间线 | suga（核对表我审） | — |
| C1 | R3 submit_result skip + schedule 侧处理 + 缺回执卡 | sonnet（通知/等我判定） | — |
| C2 | R3 web schedule 历史与文档 | suga | C1 |
| D1 | R4 中断现场行 | suga | — |
| E1 | R5 ask key + 计数 + 置 blocked | sonnet（decision 判定与 plan 状态） | — |
| F | 合并、全量验证、本机验收（各项按 §7 场景） | 我 | 全部 |

A、B、C、D、E 互不依赖，可并行。改发给模型的文字（R1 交接行、R3 工具说明、R4 续跑行、R5 ask 参数）按规则先预跑一轮查 trace。

## 7. 验收场景

- R1：done 的 todo 打回带两个 replace → 原项 revision，链 T→a→b→原后继；后继已 doing 时拒绝；验收卡在分支被再推一次后点「通过」返回 409。
- R2：每个通道各造一次「发出但对方未开始」→ 显示 sent 而非已送达；拿不到证据 → unknown。
- R3：schedule 连续 2 轮 skip → 无通知、历史有理由；连续 3 轮无回执 → 一张卡。
- R4：杀掉一个正在执行写文件工具的 ACP job 后续跑 → 任务书含中断现场行。
- R5：同 key 问三次 → 一张卡显示「已问 3 次」，todo blocked；回答后解开。

## 8. 反例编号（易回归，验收按编号打勾）

- HR-01 reject-todo 改写了已开始的后继。
- HR-02 revision 的 todo 被当作 done，后继提前放行。
- HR-03 queued 被显示成「已送达」。
- HR-04 skip 不带理由被接受。
- HR-05 汇报正文里写了「无新内容」被推断成 skip。
- HR-06 续跑行把 secret 参数原样写进任务书。
- HR-07 不同 key 的问题被合并计数。

## 9. 决策（2026-12-04 用户定，全部按推荐）

- Q1：`revision` 是新的 todo 终态（不复用 skipped）。
- Q2：送达口径先在读取层映射，不改 schema。
- Q3：连续 3 轮无回执出卡，schedule 可调。
- Q4：同 key 追问阈值 3，按 todo 累计（跨续跑）。

## 附录 R2 通道核对（2026-12-04，B1 第一步）

五值口径见 §R2：`queued`（已写入待发）/ `sent`（已交给传输层，但无对方已开始的证据）/ `consumed`（对方确实开始处理）/ `unknown`（发出后拿不到证据）/ `failed`（确定没送出）。**只在拿到对应证据时前进，`consumed` 必须由对方一侧的写路径产生**；拿不到 `consumed` 证据的通道最高只到 `sent`。

映射实现集中在 `internal/delivery/state.go`（纯函数，表驱动测试 `internal/delivery/state_test.go`）；读取层只追加字段，各通道原有状态词一字不改（Q2：不改 schema）。

### 1. job 结束通知 / 会话外发消息（`--notify-session`、web 送话）

原状态存在会话 outbox（`jobstore.SessionMessage.Status`，JSONL 追加 `sessions/<sid>.outbox.jsonl`）。

| 原状态词 | 写入点（证据） | 映射 |
|---|---|---|
| `queued` | `sessionrelay/message.go:131`：记录已追加到 outbox，尚未发 | `queued` |
| `delivering` | `message.go:176-179`：内部投递 job **已开始**但未结束，等 job 终态回写 | `sent` |
| `delivered`（channel `turn`） | `message.go:155`：回答了会话**自己的 open turn**，被堵住的那一轮带着这句话继续 | `consumed` |
| `delivered`（channel `tmux` / `command` / `takeover` / `messenger`） | `message.go:222/261/330`：投递路径返回成功，只证明传输层收下 | `sent` |
| `undelivered` | `message.go:411` + `deliver_reconcile.go:179`：投递阶梯根本没开始（可安全重试） | `failed` |
| `failed` | `failMessage`：路径跑过但失败，可能已送达 | `failed` |

读接口：`GET /v1/sessions/{sid}/outbox`（另 `POST /v1/sessions/{sid}/messages` 的应答）→ `sessionMessageView.DeliveryState`（`internal/httpapi/attachment_history.go`）。

### 2. seat 定时送话与 flush

原状态存在 `schedules.last_result`（`jobstore.ScheduleResult*`，`internal/jobstore/schedule_target.go:27-38`）；排队中的文字在 `seat_pending_messages` 活行（`jobstore/seat_pending.go`）。

| 原状态词 | 证据 | 映射 |
|---|---|---|
| `delivered` | `seat/schedule.go:78`：坐着的那条会话的传输层收下（`Messenger.SendMessage` / `Sayer.SaySession` 返回 nil） | `sent` |
| `restarted:<job id>` | `seat/schedule.go:87-91`：ACP 会话已结束，重启并把这段文字作为开场轮提交成功 | `sent` |
| `offline` | `seat/schedule.go:48-53`：没人能收，文字进 `seat_pending_messages` 队列 | `queued` |
| `failed:<reason>` | 投递路径返回错误 | `failed` |
| （无） | 从未投递过（重定向到新 seat 时清空） | `""` |

队列侧证据：`SeatPendingCount(scheduleID) > 0` 表示还有待发文字（`FromSeatScheduleEvidence` 用它压过 last_result）。**没有任何 consumed 证据**：会话是否真的读了那段文字 gofer 不知道。

读接口：`GET /v1/schedules`、`GET /v1/schedules/{id}` → `scheduleView.DeliveryState`；「等我」卡 `seat_schedule` → `inbox.Item.DeliveryState`（`internal/inbox/delivery_state.go`）。

### 3. team 路由账本

原状态存在 `team_routes.outcome`（`jobstore.TeamOutcome*`，`internal/jobstore/teams.go:44-57`），同时时间线条目还带信件自己的 `state`（`jobstore.Mail*`，`mail.go:65-74`）。

| 原状态词 | 证据 | 映射 |
|---|---|---|
| `pending` | `mail/team_route.go:281`：账本行已写、结局未落 | `queued` |
| `queued` | `team_route.go:194-204`：信件已落库（`Mail.ID != 0`），等投递路径 | `queued` |
| `delivered` | `mail.go:578-584`：信件进入 delivered 时 store 顺带结算账本。触发者是 `ConfirmMail`（投递路径确认）或 `MarkMailRead`（hook 取走，「reading IS delivery」）或 `DeliverNotice`（caller 信箱直接落） | `sent` |
| `merged` | `mail/deliverer.go:588-593`：同一次 say 里被并进头信的轮次 | `sent` |
| `held` | `team_route.go:198`：进搪获箱等指派，没人能收 | `failed` |
| `unknown` | 三处：信件插入失败（`team_route.go:249-254`）、`team_system.go:63/122`、扫尾 `MarkStaleTeamRoutesUnknown`（`teams.go:628`） | `unknown` |
| `dropped_self` | `team_route.go:196`：自己的信，规则有意不投 | `""`（不是投递尝试） |
| `dup` | `team_route.go:342`：同 route key 重复，没有再发 | `""` |
| `handed_to_leader` | `team_route.go:200`：改送 leader seat，后果由信件状态结算 | `""` |

信件状态（时间线 `letter` 条目优先用它）：`pending` → `queued`；`delivering` → `sent`；`delivered` → `sent`；`answered` → `consumed`（对方**回了**这封信，是唯一对方侧证据）；`held` / `expired` / `failed` → `failed`；`cancelled` → `""`。

读接口：`GET /v1/teams/{id}/routes` → `teamRouteView.DeliveryState`；`GET /v1/teams/{id}/timeline` → `teamTimelineItem.DeliveryState`（letter 与 ledger 有，eval 无）。团队「等我」卡只有 `members_offline` 这一类与投递有关 → `queued`。

### 4. leader 唤醒

原状态存在 `plan_leader_wakes.state`（`jobstore.LeaderWake*`，`internal/jobstore/leaderwakes.go:18-37`）。

| 原状态词 | 证据 | 映射 |
|---|---|---|
| `pending` | 队列表行已写，等到点 | `queued` |
| `firing` | sweep 抢到行，submit 在飞 | `sent` |
| `fired` | `leader_job_id` 有值：leader job 已提交 | `sent` |
| `cancelled` | 有人说话 / 计划暂停 | `""`（不投递） |

**没有 consumed 证据**：真正的会话投递在 `job_wakeups.continuation_job_id` 的 `await_input` 哨兵与进程内 batch 里，leader 表只证明「job 起了」。因此 `GET /v1/plans/{id}` 的 `leader_round` **不加**新枚举：计划视图里 `todos[].jobs[].delivery_state` 已经是 job 交付动作的另一套值（pending/merged/pushed/pr_opened/failed/skipped），同名不同义会误导。

### 5. 信箱（`internal/inbox` / 「等我」）

inbox 自己没有投递状态：它只有 (a) item `kind`（这是什么卡）和 (b) 收件人本地 UI 状态 `state`（`unread` / `seen` / `cleared`，`internal/jobstore/inbox_state.go` —— 是「我读没读」，与对方是否收到无关）。投递进度分散在上游来源里，读取层按卡片种类映射：

| 卡种类 | 依据 | 映射 |
|---|---|---|
| `seat_schedule` | 卡片只在 `last_result=offline` 且 `SeatPendingCount > 0` 时出现（`inbox/seat_schedule.go:46-73`） | `queued` |
| `team`（`members_offline`） | 成员席位全离线、信件在等（`inbox/team_cards.go:18-23`） | `queued` |
| `mail_held` | 信件进搪获箱，没人能收 | `failed` |
| `job.child_wake_failed` | 子 job 回执完全送不到 | `failed` |
| 其余（interaction / decision / review / job.terminal / stage …） | 没有投递含义 | `""` |

没有任何卡出 `consumed`：对方已经开始处理的文字不会再产生「等我」卡。

### 通道核对结论

- `consumed` 目前只有一个来源：**会话自己的 open turn 被回上**（outbox channel `turn`）与**信件被答复**（mail `answered`）。其余通道一律最高 `sent`。
- `unknown` 只有一个来源：team 账本的 `unknown`（账本行可能没落库，或过期无人结算）。
- 因此 web 上的「已送达对方」只能出现在 `consumed`；`sent` 显示「已送达」但有「对方未确认处理」的语义，「queued」显示「排队中 / 待发」。

## 实施记录

第 33 批（plan-20261204-221735-6ba3c83e）实施，随 v0.230.0 发布（2026-12-05）。

| 项 | 内容 | 合并提交 |
|---|---|---|
| A1 | `revision` 终态、`ReviseTodo` 事务（依赖改写 + 查环）、`RejectTodo`、交接行「上一版被打回」、审阅指纹 `JobReviewFingerprint` | 89ca6685 |
| A2 | `POST /v1/todos/{todo_id}/reject`、`gofer plan reject-todo`、根项重建自动派发、web「打回」 | 69d49c4a |
| B1 | `internal/delivery` 五值映射，各读取接口追加 `delivery_state`；通道核对见上文附录 | 8fb6dbd6 |
| C1 | `skip` 回执、`missing_receipt_alert` 与「巡检没有回执」卡、`GOFER_PREV_RECEIPT` | d94fb2a7 |
| C2 | web 定时详情的回执与运行历史 | cc9f7b5d |
| D1 | 续跑 / 故障转移任务书的「中断现场」行；自动续跑任务书改走 i18n 模板 | f309b255 |
| E1 | 决策 `key` / `repeat_count`，满 3 次计划 blocked，web「已问 N 次」 | ea41206e |

合并后修复：286b232d（web 类型）、7777e106（三个 linux-race 失败：pty 审计缓冲竞争、投递重试计时、CJK 计数）。全量验证 wf-20261205-014706-9aa428aa 四路通过。

发版后预跑（真实 job）：

- 打回改派端到端：一次性计划里把已完成项打回并指定接替项，接替项任务书「上游交接」带「上一版被打回：<理由>，结果见 <原 job>」，后继改为等接替项、未被提前放行；模型按新要求完成。
- 「中断现场」行：用真实 ACP 记录截到一个未完成的工具调用，渲染出的中英文行正确。
- 工具说明：发现 suga 等没有 gofer MCP 的 agent 只从注入的自报提示得知结论取值，而它不含 `skip`，定时巡检无法报跳过。已修（ab7e1d69）：定时任务触发的 job 在提示后多一句 `skip` 的用法，同在 v0.230.0。
- `gofer_ask_human` 的 `key` 只对带 gofer MCP 的会话可见，本轮未用真实会话预跑，由描述 golden 测试覆盖。
