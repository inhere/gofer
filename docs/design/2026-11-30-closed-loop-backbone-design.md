# super-agent 闭环主干：外部线程、线程调度、PR 跟到合并、回复原线程（总设计）

> issue：gofer-eeod（关联 gofer-rztq 入站触发、gofer-759l IM 入站控制、gofer-ayas Squad / leader）
> 状态：**方向已批准**（2026-11-30，Q1–Q6 按推荐）；先做 E1 + E2，计划见 `docs/plans/2026-11-30-closed-loop-e1e2-plan.md`
> 参考：`docs/refer/2026-11-11-super-agent-workflow-survey.md` 环节 ①⑤⑥⑦⑪⑫⑬（参考材料，不是事实源）；自主推进总设计 `docs/design/2026-11-16-plan-driver-autonomy-design.md` 的 P5。

| 版本 | 日期 | 作者 | 说明 |
|---|---|---|---|
| 0.1 | 2026-11-30 | Claude | 初稿：现状核查、四块方案、分期、决策点 Q1–Q6 |
| 0.2 | 2026-11-30 | Claude | 用户批准 Q1–Q6 全按推荐；进入 E1 + E2 计划 |

## 1. 问题

gofer 已经能「接一件事、派出去、跟到 job 结束」，但闭环在两头断开：

- **进来的事没有归属**：入站触发每个事件独立派一个 job。同一个 IM 群里连着说的三句话、同一个 PR 上先后来的 CI 失败与评审意见，会变成三个互不相识的 job，没有人记得「这是同一件事」。
- **出去的事没人跟**：交付开出 PR 后状态停在 `pr_opened`，CI 红了、评审提了意见、PR 被合并，gofer 都不知道；`complete_on=merge` 的待办只能等人手动合并或点卡片。
- **结果回不到原处**：触发来自 IM 群或 PR，结果只发到配置里固定的 webhook，提问的人要去 web 上找。

目标：**外部线程（IM 会话、PR、generic 事件流）在 gofer 里有唯一的归属（工作项 + 承接方），同一线程的事件按顺序交给同一个承接方；gofer 开出的 PR 跟到合并或关闭；结果按用途回复到原线程。** 全程确定性规则，需要判断的环节派 suga job（三项目分工）。

## 2. 现状（代码核查，main 2026-11-30）

| 环节 | 已有 | 缺口 |
|---|---|---|
| 入站 | 触发 P0–P2 已实施：generic / GitHub / 钉钉 / 飞书（`internal/trigger`），事件去重表 `trigger_receipts (trigger_name, external_event_id)`，每个事件派一个 job（`trigger.go` 组 `JobRequest`，`Channel: trigger`）；IM 信封有 `ConversationID`（`im.go`），只用于 `allow_conversations` 过滤与模板变量 | 没有线程概念，不建工作项、不找会话；线程 id 不持久化 |
| 归属 | 工作项 `work_items` + `work_links (kind ∈ issue/plan/todo/job/doc)` + `work_item_sessions (current/past)` | 工作项没有外部引用列、没有唯一映射；link 不能挂 PR 或外部线程 |
| 调度 | 目录锁 FIFO（`dirlock.go`）；`session say` 只在 `awaiting_input` 时收、忙时拒绝（`ErrSessionTurnBusy`）；信箱 mail 有租约与至少一次投递、团队 `merge_window_sec` 合批；wakeup 槽占用时合并计数；触发按名字限流 | 没有「按线程键串行、运行中到达的事件暂存后重放、合批与冷却」的通用机制 |
| PR / CI | 交付 `pr` 模式经平台 REST 开 PR（GitHub / GitLab / Gitea），结果 `PRURL / PRNumber / pr_opened`；workflow 步骤 `gofer/wait-ci` 轮询 check-runs；`complete_on=merge` 认交付 `merged` 或 `worktree merge`，push / pr 模式下待办停在 `awaiting_merge` 并出「今天」卡 | 没有 PR 状态轮询、远端合并检测、评论读写 |
| 回报 | 出站 webhook（generic / 钉钉 / 飞书）+ 桌面通知 + webpush；`event_deliveries` 队列带重试与退避；job 结束通知会话 | 投递目标只有配置里固定的 webhook；不能按线程定址；触发设计明确「不回 IM」 |
| 承接方 | 常驻会话 seat、团队（leader 默认收人发的信、`@成员` 点名）、plan driver（事件 advance / block / sweep / observe）、stage（done / back / approve） | 外部事件进不了信箱 / 团队；driver 与 stage 没有外部事件入口 |

## 3. 范围与非目标

范围：外部线程实体与映射（§4）、线程调度（§5）、PR 跟到合并（§6）、回复原线程（§7）、与 driver / stage / team 的接缝（§8）。

非目标：

- 平台内置模型路由（插话分类器、LLM 主会话）。判断不了的事件按规则交给承接方或派 suga 评估 job。
- 外部 issue 单向同步为 tracker issue（survey ②），另立。
- 运行中插话 steering（survey ⑨），需 suga 先支持；本设计里运行中到达的事件一律暂存、本轮结束后重放。
- IM 入站控制通道（主人在 IM 里批准 hold、回答决策，gofer-759l）：复用本设计的线程与出站，但身份绑定与命令集另立设计。
- 放宽权限换无人值守：外部线程派出的活仍受触发 `owner_caller` 上限约束。

## 4. A 外部线程与映射

### 4.1 实体

新表 `threads`：

| 列 | 说明 |
|---|---|
| `id` | `th-…` |
| `source` | 触发名（`server.triggers[].name`）或内置来源 `delivery`（gofer 自己开的 PR） |
| `external_key` | 线程键，`(source, external_key)` 唯一。PR：`<host>/<owner>/<repo>#<n>`；IM：`<provider>:<conversation_id>`（话题 / 回复链可选细化，见 Q2）；generic：触发配置里 `thread.key` 模板渲染的值 |
| `project_key` | 归属项目 |
| `work_item_id` | 归属工作项（Q1：一个线程归一个工作项） |
| `owner` | 承接方地址：`seat:<名>` / `team:<名>` / `session:<id>` / `job`（每批事件派一次性 job，即现状）|
| `state` | `open` / `idle` / `closed`（PR 合并或关闭、IM 线程超过 `idle_close_hours`）|
| `reply_target` | 回复定址（不含秘密）：IM 的会话 id、PR 的 API 坐标 |
| `last_event_at` / `last_dispatch_at` / `cursor` | 调度用（§5）|

工作项新增 link kind：`thread`（ref = 线程 id）与 `pr`（ref = PR 坐标）。`work_items` 不加外部列，外部唯一性只在 `threads` 上。

### 4.2 建立与命中

- 触发配置新增 `thread:` 块：`key`（模板，默认按 provider 取：IM 用会话 id、GitHub 用 PR / issue 号）、`owner`（承接方地址，缺省 `job` = 现状）、`idle_close_hours`。**不配 `thread:` 的触发行为完全不变**（每个事件一个 job）。
- 事件到达：按 `(source, key)` 找线程；没有就建线程 + 工作项（标题取事件摘要，`source=auto`，journal 记来源）并绑定承接方；有就把事件挂到该线程（§5）。`closed` 线程再来事件：重新打开并在 journal 记一笔，不新建。
- gofer 自己开的 PR：交付 `pr` 模式成功后，以 `source=delivery` 建线程（键为 PR 坐标），归属触发该交付的 job 所在工作项（没有就新建），承接方取该 job 的会话（§6）。
- 承接方失效（seat 空位、会话结束且无法续接）：降级为派一次性 job，并在工作项 journal 与线程上留痕「承接方 X 不可用，改派 job」；不静默丢弃。

## 5. B 线程调度

新表 `thread_events`：`(thread_id, seq)` 主键、事件摘要与原始引用、`state ∈ pending/dispatched/done/dropped`。规则（确定性）：

1. **同一线程同时只有一次在途派送**。在途 = 派出的 job 未结束，或承接会话这一轮未结束。
2. **运行中到达的事件只入队**，在途派送结束后，把这期间累积的 pending 事件**合成一批**重放（按 seq 顺序拼成一条输入，带「这期间又来了 N 条」说明）。
3. **合批窗口**：线程空闲时首个事件到达后等 `merge_window_sec`（默认 20 秒，复用团队合批的口径）再派，窗口内的事件合并。
4. **冷却与上限**：同一线程两次派送间隔不小于 `cooldown_sec`（默认 0）；每线程每天派送上限 `max_dispatch_per_day`（默认 20），超限出「等我」卡、事件保留 pending。
5. **派送方式按承接方**：`seat` / `session` 走会话输入（会话在等输入就直接送；忙就等本轮结束——由规则 1 保证不撞 `ErrSessionTurnBusy`）；`team` 走信箱（`team:<名>` 地址，按团队路由交给 leader 或被点名成员）；`job` 派一次性 job（模板与变量同现状）。
6. 调度器是 serve 里的一个扫描 + 事件驱动（job 结束、会话回合结束时唤醒对应线程），状态全部落库，重启后从表里恢复，不丢 pending。

## 6. C PR 跟到合并

- **绑定 PR**：交付 `pr` 模式开出的 PR 自动绑定（§4.2）；agent 自己 `gh pr create` 的 PR 可经 `gofer work link <工作项> --pr <url>` 或 job 自报结果里的 `pr_url` 绑定。
- **轮询**（Q3）：serve 对 `open` 的 PR 线程每 `poll_interval_sec`（默认 120）查一次状态、check-runs 与新评审 / 评论，复用交付的平台适配（`internal/delivery/provider.go`，GitHub / GitLab / Gitea）与 token 解析；带 ETag / since 游标，只把**变化**写成线程事件。配置了 GitHub 触发的项目，webhook 事件命中同一 PR 线程时直接入队，轮询只兜底。
- **事件与默认动作**：
  - `ci_failed`：把失败的 check 名与日志尾（截断 4KB）作为一批事件交给承接方（原会话 / 原 job 的续跑）。每 PR 自动唤醒上限 `max_ci_wakes`（默认 3，Q4），超限出「等我」卡。
  - `review`：只有可信评审人（项目配置 `pr_follow.trusted_reviewers`，缺省 = PR 所在仓库有写权限的人，Q5）的「请求修改」与行内评论入队；其余只记 journal。
  - `merged`：交付结果改为 `merged`（记合并提交）→ 现有 `complete_on=merge` 逻辑完成待办、清掉 `awaiting_merge` 卡；线程 `closed`。
  - `closed`（未合并）：线程 `closed`，出「等我」卡（PR 被关，待办怎么办由人定）。
- 跟踪评论（survey ⑬）：PR 上只留一条 gofer 跟踪评论，原地更新（状态、最近一次唤醒、关联工作项），归 §7 出站。

## 7. D 回复原线程

- 新表 `thread_outbox`：`(thread_id, seq)`、`purpose ∈ ack/answer/result/needs_human`、正文、`state` 与重试列；投递沿用 `event_deliveries` 的认领 / 退避模型，但定址取线程的 `reply_target`。同一线程按 seq 顺序投递。
- **按用途过闸**：`ack`（已收到 / 已排队，默认只对 IM 发、合批内只发一次）、`answer` 与 `result`（承接方本轮的结论，取 job 自报结果或会话本轮末尾，截断并附 web 链接）、`needs_human`（进入「等我」时）。触发配置 `thread.reply: [ack, result, needs_human]` 选择发哪些；缺省不回复（现状）。
- **通道**：
  - PR：评论（跟踪评论原地更新；`answer` / `result` 另发一条）。
  - IM（Q6）：用平台机器人 API 按会话 id 发消息，凭据放配置文件的 secrets（只从文件读的字段）；不用消息里带的临时 `sessionWebhook`（会过期、不能离线补发）。
  - generic：线程上配置的回调 URL（复用出站 webhook 的签名）。
- 回复正文只含结论与链接，不回显 secrets；IM 群里不贴日志全文。

## 8. 与现有构件的接缝

- **工作项**：线程是工作项的一个 link；工作项详情显示线程、事件流与出站记录。工作项的「完成」仍由人或现有回写规则决定，线程关闭只给建议。
- **plan driver**：新增事件 kind `external`（`observe` 语义：只通知 driver、不推进），记录「本来会做什么」，供 P3 决策点使用；本设计不让外部事件直接推进 plan。
- **stage**：不新增推进入口；PR `merged` 让交付结果变为 `merged`，stage 的 verify / done 照旧判定。
- **团队**：`owner=team:<名>` 时事件以信件进团队，leader 承接（Squad 重做 gofer-ayas 的外部来源部分由此落地）。信件发送方新增 `thread` 类，路由规则按「外部人」处理。
- **权限**：线程派出的 job / 信件的身份是触发的 `owner_caller`（或交付 job 的原调用方），上限照旧；新增 `thread.read` / `thread.manage` 权限（G056 登记），PR 轮询与 IM 出站的凭据只在 server 进程读取。

## 9. 决策点（2026-11-30 用户定：全部按推荐）

- **Q1 线程归属单位**：推荐**一个线程归一个工作项**，承接方挂在线程上（工作项是「一件事」，可能先后换承接方）。备选：线程直接归会话（简单，但会话结束就失去归属）。
- **Q2 IM 线程粒度**：推荐默认**按会话（群 / 单聊）一个线程**，可配置按话题 / 回复链细分。备选：默认按回复链（群里并行话题多时更准，但钉钉 / 飞书的回复链字段不稳定）。
- **Q3 PR 状态来源**：推荐**轮询为主、webhook 加速**（本机常在 NAT 后，webhook 需要公网入口）。备选：只靠 GitHub webhook 触发（实时，但要求公网可达、只覆盖 GitHub）。
- **Q4 CI 失败的默认动作**：推荐**自动唤醒原承接方，每 PR 最多 3 次**，超限出卡。备选：只出卡，人决定是否唤醒。
- **Q5 可信评审人缺省**：推荐缺省为**仓库有写权限的人**，可配置名单覆盖。备选：缺省为空（只记 journal，必须显式配名单才唤醒）。
- **Q6 IM 回复通道**：推荐**机器人 API + 文件里的凭据**。备选：用消息里的 `sessionWebhook`（零配置，但约 2 小时过期、离线后无法补发）。

## 10. 分期

| 期 | 内容 | 依赖 | 规模 |
|---|---|---|---|
| E1 | 线程实体与映射、`thread_events` 调度、触发 `thread:` 配置（承接方 job / seat / session）、工作项 link 与详情展示 | 无 | 中到大 |
| E2 | PR 跟到合并：交付自动绑定、手动绑定、轮询与事件、`merged` 完成待办、CI 失败唤醒、评审入队 | E1 | 中到大 |
| E3 | 回复原线程：outbox、按用途过闸、PR 跟踪评论、IM 机器人 API、generic 回调 | E1（PR 部分依赖 E2）| 中 |
| E4 | 团队承接（`team:` 承接方、信件 `thread` 发送方）、driver `external` 事件 | E1、团队 | 小到中 |

推荐先做 **E1 + E2**：gofer 自身开发最常用的就是「派活 → 开 PR → 等 CI → 合并」，E2 立刻省掉人工盯 PR；IM 线程（E1 的触发部分）与回复（E3）随后。每期单独计划、单独发版。

## 11. 风险

- **轮询成本与限流**：PR 多时 API 配额。ETag 条件请求、只查 `open` 线程、间隔可配；配额不足时降频并在运行健康里报告。
- **重复唤醒**：webhook 与轮询同一变化各来一次。线程事件按「来源事件 id 或状态指纹」去重。
- **承接会话卡住**：在途派送一直不结束，线程事件堆积。在途派送沿用 job 超时 / 停滞判定；会话回合超过 `thread_turn_timeout_min` 出卡，不自动抢占。
- **外部内容注入**：外部事件正文进入 agent 输入前加来源标注（`[来自外部线程 …]`），与 job 注入的规则段区分；不当作用户本人指令。
- **回退**：所有新行为都挂在 `thread:` / `pr_follow:` 配置上，不配则与现状一致；新表 additive（G057）。

## 12. 验收（总设计层面，阶段计划细化）

- E1：同一 IM 会话连续三条消息在 20 秒内到达 → 一个线程、一次派送；派送进行中再来两条 → 结束后一批重放；server 重启不丢 pending。
- E2：交付开出 PR → CI 失败唤醒原会话一次，修好后 CI 绿 → 人在平台上合并 → 待办自动完成、`awaiting_merge` 卡消失、线程关闭。
- E3：IM 触发的工作完成 → 原群收到一条结论 + 链接；PR 上只有一条原地更新的跟踪评论。

## 13. 实施记录

- **E1（v0.223.0，2026-11-30）**：存储 `internal/jobstore/threads.go`（表 `threads`、`thread_events`，原子认领一批 + 去重键）；调度器 `internal/thread`（合批窗口、单在途、冷却、每日上限出 `thread.limited` 卡、闲置 idle / closed 与重开、重启补派）；trigger `thread:` 配置与接线（`internal/config/trigger_thread.go`、`internal/trigger/thread*.go`）；工作项链接类型 `thread` / `pr`；只读接口 `/v1/threads*`（权限 `thread.read`）、CLI `gofer thread ls|show`、Web 工作项详情「外部线程」。主机真实环境验收 9 个场景（合批、在途排队重放、不同键、去重、重启不丢、不配不变、权限、每日上限、seat 承接）全部通过。与设计一致，无偏离。
- **E2**：按计划在 E1 运行一段时间后开始（PR 绑定、轮询、验收只用模拟平台）。
