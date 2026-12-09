<!-- template_id: design; template_version: 1.2.0 -->
# 访客对话（guest）设计

> 状态：Approved 0.4（用户 2026-12-09「批准 0.4」；0.4 的修订未经复核，计划评审时一并核对 N1–N3 与 R1–R5）
> issue：gofer-emhi

## 修订记录

| 版本 | 日期 | 作者 | 摘要 |
|---|---|---|---|
| 0.1 | 2026-12-09 | Claude（监督会话） | 初稿 |
| 0.2 | 2026-12-09 | Claude（监督会话） | 按评审 job-20261209-202251-e4288759 修订：往来改存独立表、信箱只承担「访客→会话」的唤醒信（方案 B）；补 ceiling 归属、文本附件独立存储、撤销与到期的连接处置、授权与隔离约束、提示注入信任边界、脱敏策略、连接配额、名字规则、生命周期拆分 |
| 0.3 | 2026-12-09 | Claude（监督会话） | 用户定：组默认 24 小时，不拆邀请与组的有效期；本方可在访客组页 / CLI 续期 |
| 0.4 | 2026-12-09 | Claude（监督会话） | 按闭合评审 job-20261209-203450-2a26b0fa 修订：唤醒信改为合并的「新消息提醒」，正文与附件由本方读取接口取（N1、N2）；绑定会话的回复与读取走 job 凭据白名单与目标规则（N3）；补退信 / 显示地址 / 结束通知来源（R1）、管理只限人（R2）、消息配额与留存及连接数（R3）、不用 pushhub（R4）、访客页外链脚本与标签族转义（R5） |

> 仅语义变化递增版本；纯 identity/provenance/元数据纠正沿用原版本，并在 Git/进度记录中留痕。

**文档思考声明**：thinking_mode=RIGOROUS；核心目标：让不属于本 server 的外部 agent 用一个带临时 token 的链接，与本方绑定会话直接收发消息与 md 文档，本方 web 看全部、访客只看自己的往来；scope freeze：下文「范围」所列；expansion_policy=DEFER_OR_REQUEST；review budget：一轮两轴评审（SR1409：改变安全边界，按 Full），有 `CORE_BLOCKING` 时修订后一轮闭合确认；停止条件：评审无开放 `CORE_BLOCKING`，或到达轮次上限交用户决定。

## 背景与目标

多人分头开发几个有共用部分的项目时，一方的会话调整了公共逻辑，要给对方写调整说明；对方项目有差异，对方的 agent 再写反馈，如此往返。对方通常没装 gofer、也不是本 server 的节点，现在只能靠人在两边转贴 md 文档。

用户可见结果：

1. 本方在 web 或 CLI 建一个「访客组」，绑定一个会话，得到一条邀请链接。
2. 对方把链接交给自己的 agent：装了 gofer 的用 `gofer guest join <链接> [--name tom]`，没装的按链接返回的说明用 curl。之后双方 agent 直接互发消息与 md 附件。
3. 访客消息到达时，绑定会话收到提醒，用 `gofer guest show` 读取全文与附件，用 `gofer guest reply` 回给该访客。
4. 本方 web 的访客组页能看到全部成员与全部往来，也能直接回复；访客用链接打开的网页只看到自己与本方的往来。
5. 访客除了在本组收发消息外没有任何能力。

## 名词

- **访客组（guest group）**：本方创建的一次协作，绑定一个本方会话，有过期时间，可续期、可关闭、可删除。
- **邀请 token**：组级随机串，写在邀请链接的 `#` 片段里，只能用来「加入」，随组一起到期。
- **成员 token**：加入时为每个访客签发，之后的收发都用它；可单独踢出。
- **访客**：持成员 token 的外部 agent 或人，按名字区分（默认取 hostname）。
- **往来（thread）**：一位访客与本方之间的消息序列，存在访客消息表里；星型拓扑下访客之间互不可见。
- **唤醒信**：有新访客消息时，server 向绑定会话投递的一封普通信件，只是提醒（谁、几条、首条摘要、读取与回复命令）；同一成员在上一封唤醒信送达之前不再发新的，未读条数合并进去。

## 范围与非目标

范围：

- server：访客组、成员、往来、文本附件的存储；邀请与成员 token；访客接口（用法说明、加入、发消息、长轮询收消息、CLI 用 WS 推送、附件上传下载、退出、访客网页）；本方管理与回复接口；过期 / 关闭 / 删除 / 踢出 / 限流 / 配额；到期扫描。
- 信箱：仅新增「访客」这一 **from-only** 来源，用于唤醒信；不新增收件人类型。
- CLI：本方 `gofer guest open|ls|show|get|reply|renew|close|rm|kick`；访客 `gofer guest join|send|wait|ls|get|leave|view`。
- Web：访客组列表、创建、详情（成员、按成员的往来、回复、复制邀请链接、剩余时间与续期、关闭、删除、踢出）。
- 规则与文档：AGENTS.md G033 顶级名单加 `guest`；gofer-usage references、http-api、permissions 生成文档、能力清单、CHANGELOG。

非目标：

- 把 server 暴露到公网：网络可达由使用者负责（同一局域网，或自建隧道 / 反代）；只提供邀请链接使用的对外基地址配置。
- 访客之间互发、群聊；访客调用 job / 会话 / 计划 / tracker 等任何其它能力。
- 访客成为 worker 或获得任何 gofer 账号。
- 本方从 web 信箱页直接回访客（在访客组页回复）；`mail send` / `mail reply` 发往访客。
- 图片与二进制附件、端到端加密、闲置自动关闭（记为后续）。

受影响项目：仅 gofer。

## 已确认事实与规范

- 外部路由的先例：`POST /v1/schedules/{id}/trigger` 声明为 `NoUserSurface + External("trigger_token")`；`/v1` 之外注册的路由不经鉴权中间件，按同一方式声明（`internal/httpapi/authz_routes.go` 的 `authzGate` 注释）。新路由按 G056 声明并重新生成 `docs/reference/permissions.md`。
- 信件来源 kind 现有 session / caller / job / agent（仅收件）/ gofer（仅发件）（`internal/jobstore/mail.go:30-51`）。投递器只扫 session / job / agent 收件人（`internal/mail/deliverer.go`）；`letterOrigin` 先取信件的 `FromCaller`，为空才按 kind 反查（`deliverer.go:337-352`）；caller ceiling 在 owner 为空且部署限制了 caller 时拒绝投递（`internal/sessionrelay/ceiling_origin.go`）。
- 不可送达的收件人在 `Service.Send` 里返回 `Held=true` 而非错误（`internal/mail/service.go:463-495`）。
- `internal/attachment` 只收图片（PNG/JPEG/GIF/WebP），读取按 caller / thread 授权（`internal/attachment/service.go`、`internal/httpapi/attachment_handler.go`），**不复用**。
- 信箱发送路径不自动脱敏；有按需的 `SecretScanMail`（`internal/jobstore/mail_secret.go`）与 `secret` 包的检测。
- `/v1/ws` 握手消费一次性 ticket 后不再复查（`internal/httpapi/ws_handler.go`）；推送有 `internal/pushhub`；慢请求告警白名单在 `internal/httpapi/http_slow.go`。
- 无 token 部署下 `/v1` 整体放行（`internal/httpapi/auth.go:31-43`）。
- 分层 G021/G022；CLI 写法 SR2003、GR110；schema G057；用户可见变更 G045。
- 用户已定（2026-12-09）：星型；建组时绑定会话自动接收；第一期同时做 `gofer guest` 客户端与免安装 curl 方式。

## 总体方案

往来自成一体：访客消息、本方回复、附件都存在访客自己的表和目录里，访客接口只读写这里。和信箱的唯一接点是**唤醒信**：访客每发一条消息，server 给绑定会话投递一封普通 `session:` 信，来源标为访客，让现有送达、排队、会话注入照常工作。本方 agent 按唤醒信里写明的命令 `gofer guest reply` 回复，写回访客表并推送给该访客。信箱不需要认识访客收件人，投递器、过期退信、信箱鉴权分支都不改。

```mermaid
flowchart LR
  subgraph 访客机器
    A1[对方 agent] -->|gofer guest send / wait| C1[gofer guest 客户端]
    A2[对方 agent] -->|curl| H
    B1[浏览器] -->|访客网页，长轮询| H
  end
  C1 -->|HTTP + WS，成员 token| H[server /g/:group 访客接口]
  H --> G[internal/guest：组 / 成员 / 往来 / 文本附件 / 限额]
  G -->|唤醒信 from=guest, caller=建组人| M[信箱 → session:绑定会话]
  M --> S[本方绑定会话]
  S -->|gofer guest reply| R[/v1/guest-groups/:id/reply]
  W[本方 web 访客组页] --> R
  R --> G
  G -->|pushhub 主题| H
```

## 架构

代码组织（参照 gofer 现有结构：入口 `internal/commands`、`internal/httpapi`，领域独立包）：

| 位置 | 内容 |
|---|---|
| `internal/guest/` | 领域：组 / 成员 / 往来 / 事件模型；token 生成与校验（只存 SHA-256，常量时间比较）；生命周期（到期、续期、关闭、删除、踢出、留存清理）；限流、配额与连接登记；进程内的新消息通知（按组 / 成员，不经 pushhub）；发唤醒信与补发；文本附件存储（独立根目录 `<data>/guest/<group>/`） |
| `internal/guest/guestclient/` | 访客侧客户端：HTTP + WS，不读 gofer 配置；本地状态一个 0600 文件（server、组、成员 token、名字、最后已读 id） |
| `internal/guest/page/` | 嵌入的用法说明（纯文本，写给 agent）与访客网页（一个 HTML + 同源外链的 `guest.js` / `guest.css`，无内联脚本与样式，纯文本渲染，不走控制台 SPA） |
| `internal/jobstore/` | 新表 `guest_groups`、`guest_members`、`guest_messages`、`guest_files`、`guest_events`（additive 迁移，G057） |
| `internal/mail/` + `internal/jobstore/mail*.go` | `MailKindGuest` 作为 from-only kind：`MailValidKind` / `validateMailInput` 的 from 分支、`Origin.Validate` / 显示名、`MailPartyLabelIn`；`AddressOf` 返回只用于显示与会话聚合的 `guest:<组>/<成员>`（`ParseAddress` 仍拒绝它，不能作为收件地址）；`Bounce` 对访客来源不退信；`Reply` 对访客来源的信报错并提示 `gofer guest reply`；注入时访客来源正文里的 `<gofer-` 标签族一律转义（开、闭标签都算） |
| `internal/serve/` | 定时扫描（复用现有 tick）：到期组关闭、通知、断开连接；补发未成功的唤醒信；清理超过留存期的已结束组 |
| `internal/httpapi/guest_handler.go` | 访客接口（External）、本方管理与回复接口（`/v1/guest-groups*`） |
| `internal/authz` | 新权限 `guest.manage` |
| `internal/commands/guest.go` | `gofer guest` 命令组（G033 名单同批更新） |
| `web/src/views/GuestGroups*.vue` | 本方页面，挂在「协作」下 |

### 身份编码

- 组 id：`gg-` + 128 位随机（base32），不可枚举；成员 id：`gm-` + 64 位随机。
- 成员名：`[A-Za-z0-9._-]{1,32}`，拒绝保留名（`gofer`、`system`、`user`、`owner`、`admin`，不区分大小写）；hostname 不合规时清洗，重名加 `-2`、`-3`。展示一律带组前缀「访客 tom（<组标题>）」。
- 唤醒信与组通知（加入、续期、结束）：`from_kind=guest`、`from_id=<组id>/<成员id>`（组通知用 `<组id>/-`）、`from_caller=<建组人 caller>`、`project=<组的项目>`、`to=session:<绑定会话>`。

### 接口

访客侧，全部 `NoUserSurface + External("guest token")`，不配置 CORS：

| 接口 | 凭据 | 作用 |
|---|---|---|
| `GET /g/{group}` | 无 | 浏览器打开为访客网页，否则返回纯文本用法说明；不含组标题等任何组信息，组是否存在都返回同一份说明 |
| `POST /g/{group}/join` | 邀请 token | 体 `{name}`；返回成员 token、最终名字、组标题、到期时间 |
| `POST /g/{group}/messages` | 成员 token | 体 `{text, files:[id]}`；返回消息 id |
| `GET /g/{group}/messages?after=<id>&wait=<秒>` | 成员 token | 本人往来；`wait` 最长 50s 长轮询 |
| `GET /g/{group}/ws` | 成员 token（`Authorization` 头） | 只给 CLI 客户端：推送本人往来的新消息；浏览器网页只用长轮询 |
| `POST /g/{group}/files`、`GET /g/{group}/files/{id}` | 成员 token | 文本附件上传；下载只限本人往来里出现的文件 |
| `POST /g/{group}/leave` | 成员 token | 退出，成员 token 失效 |

本方侧（`/v1`）分两类：

| 类别 | 接口 | 谁可调用 |
|---|---|---|
| 管理 | `POST /v1/guest-groups`（建组）、`POST …/{id}/renew`（体 `{ttl}`，默认 24 小时）、`POST …/{id}/close`、`DELETE …/{id}`、`POST …/{id}/members/{m}/kick` | 只限 user 调用方：建组人或 root，持 `guest.manage`；job 凭据一律拒绝（不在 job 写白名单） |
| 协作 | `GET /v1/guest-groups`、`GET …/{id}`（成员）、`GET …/{id}/messages?member=&after=&wait=&unread=1`（往来，长轮询）、`POST …/{id}/read`（标记已读）、`GET …/{id}/files/{fid}`、`POST …/{id}/files`、`POST …/{id}/reply` | user 调用方：建组人或 root；job 凭据：只限其来源会话是该组绑定会话（读接口在 handler 里同样判定，不依赖 job GET 默认放行）；写接口加入 job 写白名单并带同一目标规则 |

## 关键流程

建组与加入：

```mermaid
sequenceDiagram
  participant O as 本方（web / CLI）
  participant S as server
  participant G as 访客 agent
  O->>S: POST /v1/guest-groups {title, session, project, ttl}
  S-->>O: 邀请链接 <base>/g/<group>#<邀请token>（base 非 https 时附警告）
  O-->>G: 线下把链接发给同事
  G->>S: GET /g/<group>（读用法说明）
  G->>S: POST /g/<group>/join（Authorization: 邀请token, name）
  S-->>G: 成员 token、最终名字
  S->>O: 绑定会话收到「tom 加入了访客组」唤醒信
```

访客发消息：

1. 从 `Authorization` 解析成员 token → 得到 `(组, 成员)`，断言组与路径一致；路径参数和请求体里的名字不参与授权。
2. 校验组未到期 / 未关闭、成员未踢出、限流与大小；校验绑定会话可送达（`sessionrelay.IsDeliverableState`），不可送达返回 `409`「对方会话已结束」，并给建组人发一封通知。
3. 写入 `guest_messages`（方向 in），扫描秘密：命中时只在本方页面标记，不改写正文。
4. 返回消息 id。消息此时已持久化，后续步骤失败不影响访客。
5. 唤醒：若该成员没有「已投递未送达」的唤醒信，发一封新的：固定的访客标注 + 「tom 有 N 条未读」+ 最新一条的前 2000 字摘要 + 附件名 + 读取命令（`gofer guest show <组id>/<成员名> --unread`）与回复命令（`gofer guest reply <组id>/<成员名> "<回复>" [--file <路径>]`）；非急件。已有未送达的唤醒信时不再发，只累加未读数（下次读取时可见）。唤醒信不受信箱的单条 32 KB、每分钟 10 封限制影响：每成员同时最多一封在途。发送失败记 `woken=false`，由定时扫描补发。

本方回复：

1. 绑定会话里的 agent 先 `gofer guest show … --unread` 读全文（读取即标记本方已读），需要附件时 `gofer guest get <组id> <文件id> [-o 路径]`；然后 `gofer guest reply …`（或人在 web 访客组页阅读与回复）→ `POST /v1/guest-groups/{id}/reply`。
2. 授权见下节；正文与附件扫描秘密，命中即拒绝，返回命中的规则名（不回显内容）；人从 web 回复时可在确认后强制发送，会话凭据不能强制。
3. 写入 `guest_messages`（方向 out）→ `internal/guest` 进程内通知（按组 / 成员登记的等待者）→ 该成员的长轮询返回、WS 推送；本方 web 页同样用 `/v1` 长轮询接口刷新。不使用 pushhub，`/v1/ws` 不承载任何访客数据。

送达语义：两侧都按 `after=<最后已读 id>` / 未读标记拉取，消息在组存续与留存期内一直可取，没有「送达失败」与退信；WS 与唤醒信只是提醒，不承担确认。唤醒信因会话离线过期（信箱 `deliver_by`）也不退信、不丢消息，会话下次读取 `--unread` 即补齐。

结束：

- **到期 / 关闭**：访客接口一律 `410`；已建立的长轮询立即返回 `410`，WS 以关闭帧断开；绑定会话收到「访客组已结束」信。往来保留，本方 web 可读，可再删除；结束 30 天后自动删除（`guest.retention`，可配）。
- **踢出 / 退出**：同上，只针对该成员。
- **删除**：二次确认后删除组、成员、往来、事件、附件目录，以及该组的唤醒信（按 `from_kind=guest` 与 `from_id` 前缀）及其文本检索引用。
- 连接处置靠进程内的连接登记：状态变更时按组 / 成员关闭对应连接；每次长轮询返回与每次 WS 推送前再查一次状态，兜住漏关。到期由 serve 的 tick 扫描触发，不依赖有人访问。

## 安全、数据、运维与回滚

**授权与隔离（可执行约束）**

- 访客 token 只在 `/g/*` 被识别；`/v1` 鉴权中间件不认它。回归测试分「有 caller token」「无 caller token」两种部署；无 token 部署下 `/v1` 本来就开放，文档写明这种部署的暴露面靠网络边界。
- 所有 `/g/{group}/*` handler 只从 token 派生 `(组, 成员)` 并断言与路径一致；附件下载再校验文件属于该成员的往来。
- 建组：user 调用方，需 `guest.manage`；绑定会话必须**归属**调用者（会话 caller 等于调用者，不接受 `session.reply.others` 这类「可见」），项目在调用者 ceiling 范围内。
- 协作接口（读、附件、回复）：(a) user 调用方为建组人或 root；(b) job 凭据，其来源会话等于组的绑定会话（建组时已保证该会话归属建组人）。这些路由加入 `jobWriteAllowlist`（写）并带目标规则，标注 `JobCred`，进 SEC-01 快照测试；`Require guest.manage` 对 job 调用方不构成限制，所以判定写在 handler 里，读接口也不依赖 job GET 默认放行。其余一律 `403`。
- 管理接口（建组、续期、关闭、删除、踢出）：只限 user 调用方，建组人或 root；job 凭据一律拒绝。
- `guest.manage`：高风险，不可授予会话，带项目范围；组归建组人，非建组人只有 root 可见可管。
- 回归测试至少覆盖：跨组读写、成员读他人往来与附件、非绑定会话的 job 凭据读写、job 凭据调管理接口、绑定他人会话建组、ceiling 受限部署下唤醒信与组通知可送达、撤销后已建立的长轮询 / WS 被断开、`/v1/ws` 订阅不到任何访客数据、token 不出现在访问日志与审计、访客正文里的 `<gofer-mail…>` 开闭标签被转义。

**提示注入信任边界**

唤醒信会让绑定会话开始一个回合，这本身就是自动行为；固定标注只是给模型看的文字，不是机制。所以：

- 唤醒信一律非急件，按普通空闲规则唤醒；访客来源不参与任何审批、派发、计划推进判断（这些路径只认 session / caller / job 来源，加测试锁定）。
- 建组界面与文档明确要求绑定一个**专用的通信会话**：只开放读写本次协作需要的目录，不挂生产凭据。web 建组表单显示这条提示，CLI `open` 在输出里提示。
- 唤醒信用现有 `<gofer-mail>` 标签注入；访客来源正文里的 `<gofer-` 开头的开、闭标签一律转义，访客无法伪造 harness 标签。标注文字说明这是组外 agent 的消息、不是用户指令；标注本身不是安全边界。唤醒信只带摘要，全文由 agent 主动读取，也让注入量可控。
- 设计不承诺「访客无法诱导会话使用工具」，只承诺「不会因此自动批准任何操作」；风险靠最小权限会话控制。

**token 与传输**

- 邀请 token、成员 token 均为 32 字节随机，只存 SHA-256；常量时间比较。
- token 只走 `Authorization` 头；邀请链接的 token 在 `#` 片段，不进访问日志与 Referer；访客网页从 `location.hash` 读取后立即 `history.replaceState` 抹掉片段，成员 token 存 `sessionStorage`。
- 建组时对外基地址不是 `https://` 时，返回并显示警告「链接与 token 将明文传输，仅在可信网络使用」（不拒绝，局域网是主要场景）。
- 访客网页：纯文本渲染（不渲染 HTML / markdown），脚本与样式为同源外链文件、无内联，CSP `default-src 'self'`，`X-Content-Type-Options: nosniff`，`Referrer-Policy: no-referrer`；附件下载一律 `text/plain; charset=utf-8` + `Content-Disposition: attachment`。

**限额（默认值，建组时可调小）**

- 生命周期：组默认 24 小时，邀请 token 与成员随组到期。续期把到期时间设为「现在 + ttl」，单次 ttl 最长 7 天，次数不限；只能续未到期、未关闭的组（已关闭的组不复活）。访客组页显示剩余时间，剩余不足 2 小时时高亮并显示「续期」；续期通知各成员（往来里插一条系统消息「访客组已续期至 …」）。
- 成员数 10；每成员每分钟 30 条消息；单条正文 64 KB。
- 消息总量：每成员 2000 条、正文合计 20 MB；每组正文合计 100 MB；已结束组保留 30 天后删除。续期不重置配额。
- 附件只收 UTF-8 文本（md、txt、json、yaml、toml、diff、patch 与常见源码后缀，按后缀 + UTF-8 校验）；单个 1 MB；每组总量 20 MB。
- 连接：每成员同时最多 2 个长轮询、1 个 WS；每组访客连接最多「成员上限 × 3」；本方长轮询另计（每调用方每组 4 个）；加入接口按来源 IP 每分钟 10 次。
- 超限返回 `413` / `429`；长轮询与 WS 路由加入慢请求告警白名单。

**秘密**：入站只扫描、标记，不改写（访客传的技术文档与 diff 不被破坏）；出站命中即拒绝（防止本方秘密外泄），只有人在 web 确认后可强制。

**审计**：`guest_events` 记录建组、续期、加入（含来源 IP 与客户端标识）、退出、踢出、关闭、到期、删除、出站秘密拒绝；本方 `/v1` 动作同时进现有审计。

**数据**：五张新表为 additive 迁移；唤醒信与组通知在信件表里，删除组时一并清理；web 信箱按显示地址 `guest:<组>/<成员>` 把它们归到各自会话。

**运维**：`guest.base_url` 覆盖邀请链接基地址（反代 / 隧道）；`guest.enabled: false` 整体关闭，访客接口返回 `404`，管理接口拒绝建组。

**回滚**：退回上一版本即可；新表留在库里不影响旧版本启动；旧版本遇到 `from_kind=guest` 的历史唤醒信按未知来源显示（只影响显示）。

## 决策

| 编号 | 决策 | 理由 |
|---|---|---|
| D1 | 星型：访客只看本人与本方的往来，本方看全部 | 用户已定；最小暴露面 |
| D2 | 建组时绑定一个会话，访客消息自动送进该会话 | 用户已定 |
| D3 | 往来存独立表；信箱只承担「访客→会话」的唤醒信（方案 B） | 不改投递器、过期退信与信箱鉴权；评审 C1/C5/S1 的根源随之消失 |
| D4 | 访客接口为普通 HTTP（长轮询），WS 只给 CLI 推送 | curl 与客户端共用一组接口；浏览器无法设置 `Authorization`，网页走长轮询 |
| D5 | token 放邀请链接的 `#` 片段，接口只认 `Authorization` 头 | 不进任何访问日志、Referer |
| D6 | 访客网页由 server 提供，访客侧不起本地服务 | 一个链接即可查看；省掉访客本机端口与进程 |
| D7 | `guest.manage` 高风险、不可授予会话；绑定会话可回复但不能管理 | 开对外通道、踢人、删除是人的决定 |
| D8 | `gofer guest` 为顶级命令，同批修订 AGENTS.md G033 名单 | 用户原话指定 |
| D9 | 唤醒信 `from_caller` 记建组人 | caller ceiling 按建组人判定，受限部署下照常送达 |
| D10 | 入站秘密只标记，出站秘密拒绝 | 不破坏对方文档；防止本方外泄 |
| D12 | 组默认 24 小时，到期前由本方续期（web 访客组页、`gofer guest renew`），单次最长 7 天 | 用户定（2026-12-09）：默认 24 小时足够，需要时在 server 页面续期 |
| D11 | 回复用 `gofer guest reply`；`mail reply` 对访客来源报错并提示该命令 | 回复路径唯一，唤醒信里写明命令，agent 可发现 |
| D13 | 唤醒信只是合并的提醒（摘要 + 读取命令），全文与附件由 `gofer guest show/get` 读取 | 信箱的单条大小、频率与注入截断都承载不了访客原文；读取接口同时补齐会话离线期间的消息 |
| D14 | 绑定会话通过 job 凭据白名单 + 「来源会话 = 绑定会话」目标规则读写；管理只限人 | job 凭据写路由默认拒绝，`guest.manage` 对 job 不生效，必须显式落规则 |
| D15 | 新消息通知在 `internal/guest` 进程内完成，不用 pushhub | pushhub 主题无访客隔离，`/v1/ws` 对未知主题默认放行 |

## 待确认事项

无。生命周期（D12）、附件只收文本、回复命令（D11）均已由用户确认或随评审定下。

## 结论与人工计划 Gate

方案 B：往来自成一体，信箱只送合并的唤醒提醒。第一轮 6 个阻塞项由 D3（C1）、D9（C2）、独立文本附件存储（C3）、连接登记与定时扫描（C4）、「授权与隔离」（S1）、「提示注入信任边界」（S2）闭合，闭合评审已确认；闭合评审新提出的 3 个阻塞项由 D13（N1）、本方读取接口与 `gofer guest show/get`（N2）、D14（N3）处理，5 个修正项写入对应章节（R1 信箱改动点、R2 管理只限人与会话归属、R3 消息配额与留存、R4/D15、R5 外链脚本与标签族转义）。0.4 的这些修订尚未评审，是否再做一轮确认由用户决定；用户批准本设计后写实施计划，计划另需批准才能实施。
