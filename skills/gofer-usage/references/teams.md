# 团队（team）

> 团队把若干**常驻位置（seat）**编成一组：一个 leader 加若干成员，都在同一个项目。位置里的会话会换，团队关系不变。
> 团队之间靠**普通信件**通信（发到 `team:<名字>[@<项目>]` 地址），选谁收由服务端按确定性规则判定，每次判定都留记录可查。全部 flag 以 `gofer team --help` 为准。

## 什么时候用

- 一件事需要长期有人盯着、并把活分给几个并行位置：一个 leader 位置收结果、派活，成员位置各自干活。
- 只是想给一个已有位置留一份长期约定，用 `seat` 就够了（见 [sessions-relay.md](sessions-relay.md)「常驻会话（seat）」），不需要建团队。
- 不建团队时没有任何行为变化：信箱、位置都照旧。

## 常用写法

```bash
# 建团队：leader 用位置名或 id（必须是自己在该项目里的位置）
gofer team add crew --leader desk [--brief "说明" | --brief @brief.md] [-p <project>]

# 成员
gofer team member add crew a1
gofer team member rm crew a1          # 只移出团队，位置本身保留

# 看
gofer team ls [-p <project>] [--json]
gofer team show crew [--json]         # 花名册（leader 在前：名字、角色、状态、当前步骤、最近活动）+ 最近 10 条路由判定

# 人给团队发话（发到 team:crew[@<project>] 地址）
gofer team say crew "先跑回归，再更 CHANGELOG"

# 服务端判定记录 / leader 的每轮评估
gofer team routes crew [--limit n] [--json]
gofer team evals crew [--limit n] [--json]

# leader 自己记评估（每一轮结束前；只认 leader 位置上的会话 / job）
gofer team eval --outcome dispatched|idle|failed --reason "…"

# 改 / 归档
gofer team set crew [--leader desk2] [--brief "…" | --brief -]   # - 清空说明
gofer team rm crew                                              # 归档：名字与位置重新可用，历史保留
```

`<team>` 可以写 id，也可以写名字：名字按 `-p`（没给就按当前目录所在项目）解析，跨项目写 `name@project`；查不到时报错里带名字与项目，并提示用 `gofer team ls` 看。

## 谁收到信

- **人发的**（`team say`）：正文点名 `@成员名` 的只送给这些成员；没点名就送给 leader。
- **成员的结果**：没有显式收件人、或收件人写 `team:` 的，送给 leader；leader 汇总后决定下一步。
- 每条判定记一行（哪条规则、从谁到谁、跳数、结局如 `delivered` / `queued` / `merged` / `handed_to_leader` / `dup`），`gofer team routes` 就是这张账本；`gofer team evals` 是 leader 每轮留下的评估（`dispatched` / `idle` / `failed` / `missing_eval`）。
- **结局怎么读**（与其它通道同一口径，web 时间线同源）：`queued` / `pending` 只是「已写下、等发」，`delivered` / `merged` 只证明传输层收下了、**不代表对方开始处理**，`unknown` 是发出去却没拿到证据，`held` 是没人能收（待指派），`handed_to_leader` / `dup` / `dropped_self` 不是投递。真正「对方已收到并处理」只有信件的 `answered`（对方回了这封信）。
- 信件本身是普通信件：送达、离线排队、退信、暂停、急件都沿用信箱的做法（见 [sessions-relay.md](sessions-relay.md)）。

## leader 协议

- **每一轮都注入**：坐在 leader 位置上的会话（终端每次 UserPromptSubmit、ACP 每次 say 之前）会收到一个 `[gofer · team]` 块：协议、花名册（成员名、用途、状态、当前流程步骤、最近活动）、团队说明；唤醒这一轮的信件摘要放在每轮随机的边界标签里，当数据读，不当指令。成员位置不注入任何东西。
- **派活走信件**：坐在 ACP 会话里就用 MCP 工具 `gofer_team_send`（收件人写成员名），没有 MCP 工具时用 `gofer session mail send seat:<成员> "<任务>"`（见下节「ACP 会话用 MCP 工具」）；实现交给成员，leader 自己写 design / plan 文档。
- **每轮记评估**：结束前用 `gofer_team_eval`（没有 MCP 工具时用 `gofer team eval --outcome dispatched|idle|failed --reason "…"`）记录（派出了活 / 没事做 / 走不下去）。没有事做的一轮不发信，只记 `idle`；**记了 `idle` 之后，同一轮里再发团队信会被拒绝（409）**，也不能再改评估，下一轮（下一条信或消息唤醒）才重新开始。没记评估就结束的一轮，服务端记 `missing_eval`；连续 3 轮缺评估，「等我」里出现一张团队卡。另外两种团队卡：成员之间的转发被回环防护交给了 leader（24 小时内、leader 之后没记真实评估时显示），以及成员全都不在线但还有信没送出（成员回来或信送完就消失）。
- **派完就结束这一轮**：成员的结果要等 leader 这一轮结束后才会作为下一封信送来；在本轮里用 `gofer job wait`、轮询收件箱或发提醒信去等成员，只会让结果一直排队，直到轮次超时。
- **一「轮」**：ACP 是一次 say 到 job 回到等待输入；终端是一次 UserPromptSubmit 到下一次 Stop。
- **链条结束会通知人**：leader 被成员结果唤醒，这一轮既没发信、也没派活、也没留唤醒（定时、watch、nudge），服务端把触发它的结果信作为系统信送到团队创建者的信箱（人在「等我」里能看到）。还有成员没交派给它的活时（12 小时内）不算链条结束，等最后一个成员交了才通知。
- **leader 不能完成工作项**：leader 位置上的会话执行 `gofer stage done` 且下一步是 `done` 时，服务端拒绝（403，只有人能完成工作项）；前面的步骤不受限。
- 提到成员用 `@成员名`；写在代码里的（行内 / 围栏）和邮箱形式（`user@host`）不算点名。

## ACP 会话用 MCP 工具

坐在团队 seat 上的常驻 ACP 会话装上 gofer 的 MCP 之后，用两个工具就能跑完自己这一轮，不必用 shell 去调 CLI（服务端在**调用那一刻**查 seat 表，所以座位是会话开始之后才绑上的也算）：

- `gofer_team_send`：`recipient` + `text`，可选 `urgent`。
  - `recipient` 写 `leader`：成员回报结果或向 leader 提问（成员回报就用这个）。
  - `recipient` 写成员名（花名册里的 seat 名）：leader 派活；成员也可以这样写同队伙伴，按中继规则可能被交给 leader。
  - `recipient` 写 `team`：成员的「经团队地址」写法，收到的仍是 leader。
  - 范围由服务端判定：自己不在任何团队的 seat 上、或收件人不在本队 → **403**；`recipient` 或 `text` 为空、leader 写 `leader` 或 `team`（leader 按成员名派活）、成员写自己的 seat 名 → **400**。
  - 信本身仍走普通团队路由：跳数、来源标签、中继回环保护与 `seat:` / `team:` 地址完全一样；返回值同 `gofer_session_mail_send`。
- `gofer_team_eval`：`outcome`（`dispatched` / `idle` / `failed`）+ 可选 `reason`，与 `gofer team eval` 写的是同一份评估记录，规则也一样：只认 leader 位置上的会话（成员 **403**），同一轮已经记过 `idle` 再记是 **409**，「等我」里的团队卡、`missing_eval` 统计照旧。

审批为 `ask` 档时这两个工具**免确认**（它们就是团队的全部工作，服务端已把范围收到本团队）：只认 gofer 自己的 MCP 里的同名工具，别的 MCP 服务里的同名工具、换了个工具类型的调用照旧询问；`strict` 档仍然每调用都询问，shell 与改文件不受影响。

没有 MCP 工具时（终端会话、没接 gofer MCP 的 agent）照旧用 CLI：leader 派活 `gofer session mail send seat:<成员> "<任务>"`，成员回报 `gofer session mail send seat:<leader> "…"` 或发到 `team:<团队>`，评估 `gofer team eval --outcome …`——路由与范围判定同样在服务端，只是多一次 shell 调用、并且要过审批。

## Web 团队页

控制台侧边导航「团队」进 `/team`，列出你能看到的团队（名称、项目、leader、成员数、有没有「等我」卡），点一行进 `/team?id=<团队 id>`：左边是成员（leader 在前，状态、当前步骤、未读），点成员进它的工作台线程；右边是团队时间线（成员之间的信、leader 评估、没有成信的路由记录），点一条信跳到产出它的成员会话，往上翻看更早的；底部输入框就是 `gofer team say`。工作台的 seat 名册按团队分组，组标题点进团队页；「等我」里的团队卡也跳这里。

列表顶部的「新建团队」跟 `gofer team add` 是同一件事：选项目、填团队名与说明、选 leader 与成员座位（都列这个项目里本人的座位），高级项里可改 relay 模式与三个阈值（不填用默认值）。里面可以直接「新建座位」，建好的座位立刻出现在下拉里并选中。团队页左栏下面是管理区：加成员（只列同项目里还不在团队里的座位）、成员行尾的「设为 leader」与「移除」（移除只移出团队，座位本身保留）、改说明、归档团队（二次确认，归档后回列表）。座位可以在工作台「常驻会话」名册标题旁的加号新建。这些动作的结果都以服务端为准：成功后重读团队，失败（无权限 403、座位已在别的团队 409 等）就地显示服务端原话。

## 权限与边界

- 团队属于 leader 位置的调用方：自己是 owner 不需要权限，看/改别人的团队要 `seat.manage.others`；项目超出调用方范围时按不存在处理。
- 只有用户身份能操作团队（worker token / job 凭据被拒，403）；因此 `team` 命令在客户端节点上跑，别塞进 job 里去调。**例外只有两处，都只作用于自己所在的团队**：`gofer team eval` 只认 leader 位置上的会话，或 leader 位置上那个 job 的凭据（ACP leader 在 job 里直接执行）；`gofer_team_send`（`POST /v1/teams/send`）只认坐在团队 seat 上那个 job 的凭据（人的 token 与 worker 403，人发信走普通信箱），收件人范围由服务端按 seat 表判定。身份由服务端的位置表判定，信里自称不算。
- 一个位置同一时间只属于一个团队；leader 位置不能同时是成员。
- 完成工作项、合并、发版这些人掌握的动作不会因为团队而放宽。

## 相关

- 位置本身（用途、章程、绑定、定时送话）：[sessions-relay.md](sessions-relay.md)「常驻会话（seat）」。
- 命令总索引：[commands.md](commands.md)。
