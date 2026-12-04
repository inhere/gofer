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
