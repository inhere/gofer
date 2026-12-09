<!-- template_id: plan; template_version: 1.3.1 -->
# 访客对话（guest）实施计划

> 状态：Approved 0.2（用户 2026-12-09「批准」；执行分工：核心 T1–T3、T4a 由 sonnet 子 agent，其余交替派 suga opencode-go / command-code 的 deepseek-v4.1-flash）
> issue：gofer-emhi

## 修订记录

| 版本 | 日期 | 作者 | 摘要 |
|---|---|---|---|
| 0.1 | 2026-12-09 | Claude（监督会话） | 初稿 |
| 0.2 | 2026-12-09 | Claude（监督会话） | 随设计 0.5 修订（计划评审 B1、B2、C1–C10 与采纳的建议）：本方接口拒绝 job 凭据、去掉 job 白名单与强制发送；附件归属与随机 id；转义改在 guest 包；过期唤醒信作废；路由逐条声明；改绑、重置邀请、查看票据；访客页 token 处理与 guestclient 改由 sonnet 做；T7 用例重写；剩余工作加 schema 导出 |

> 仅语义变化递增版本；纯 identity/provenance/元数据纠正沿用原版本，并在 Git/进度记录中留痕。

**文档思考声明**：thinking_mode=RIGOROUS；核心目标：按设计 0.5 落地访客对话（访客接口、本方接口、CLI 两侧、web、文档）；scope freeze：设计 0.5「范围」；expansion_policy=DEFER_OR_REQUEST；review budget：计划一轮评审（已完成，见输入）；本版由用户决定是否再审；停止条件：评审无开放 `CORE_BLOCKING`，或交用户决定。

## 目标与完成定义

目标：设计 0.5 的用户可见结果 1–5 全部可用。

完成定义：

1. 本方能建组、得到邀请链接（只显示一次，可重置）、续期、改绑会话、关闭、删除、踢人；绑定会话收到唤醒提醒，能用 `gofer guest show/get/reply` 读与回。
2. 访客用 `gofer guest join|send|wait|ls|get|leave|view` 或纯 curl（按 `GET /g/<组>` 的说明）完成加入、收发、附件。
3. 本方 web 访客组页可建组、看全部往来、回复、续期、关闭、删除、踢人；访客网页可看本人往来。
4. 设计「安全」一节列出的回归测试全部存在并通过；完成 Gate 的全量验证全绿。
5. 文档与 skill 同步（G045、G058、G033 名单）。

## 范围、排除项与授权

范围：设计 0.5「范围」全部条目。排除项：设计 0.5「非目标」全部条目。

授权边界：

- 计划批准只授权按本计划在 worktree 内修改、提交到 feature 分支、在容器 / 主机跑测试；合并到 main 由监督会话在评审通过后进行（本地默认授权）。
- 安装到受管 server 与 worker、push、打 tag、发版：每项需要用户另行授权。
- 真实环境冒烟（T8）依赖安装，安装授权后才执行。

- `host_or_non_offline_action=REQUIRED`

## 输入与批准证据

- 设计：`docs/design/2026-12-09-guest-chat-design.md`。0.4 经用户 2026-12-09「批准 0.4」；0.5 为计划评审引出的授权模型修订，**需与本计划一并批准**。
- 计划评审：监督会话子 agent 只读评审（报告 `/tmp/gofer-gotmp/guest-plan-review-subagent.md`，结论 CHANGES_REQUIRED：B1、B2 与 C1–C10），已逐条处理进设计 0.5 与本版计划；B1 的关键事实已对代码核实（`internal/job/model.go` `SourceSessionID` 注释、`internal/job/credential.go` `DefaultJobEnvDeny`、`internal/httpapi/authz_resolve.go` `requestSessionID`）。
- 评审：job-20261209-202251-e4288759（第一轮）、job-20261209-203450-2a26b0fa（闭合确认）。
- 工作区规则：AGENTS.md G021/G022/G033/G045/G051–G058；idevstd SR2003、GR107–GR110。

## Capability Discovery

### Capability decisions

| capability_id | required_capability | searched_candidates | direct_reuse | thin_adapter_or_owner_extension | decision | proven_gap | duplication_and_lifecycle_risk |
|---|---|---|---|---|---|---|---|
| CAP-01 | 访客往来存储与生命周期 | `internal/mail`（信件表）、`internal/thread` | 否 | 否：信箱投递器只扫 session/job/agent，过期退信与鉴权分支都按收件人 kind（评审 C1/C5） | MINIMAL_NEW_MODULE | 信箱无外部收件人模型 | 新包 `internal/guest` 唯一 owner；与信箱只经唤醒信接点 |
| CAP-02 | 文本附件存储 | `internal/attachment` | 否 | 否：只收图片、按 caller/thread 授权（评审 C3）；改为在 NEW-01 内实现 | OWNER_EXTENSION | 类型与授权模型不同 | 放在 `internal/guest` 内，随组删除 |
| CAP-03 | 新消息通知（长轮询 / WS 唤醒） | `internal/pushhub` | 否 | 否：主题无访客隔离，`/v1/ws` 对未知主题放行（评审 R4）；改为在 NEW-01 内实现 | OWNER_EXTENSION | 隔离不可得 | `internal/guest` 进程内等待者登记 |
| CAP-04 | 唤醒提醒送达会话 | `internal/mail` Service.Send + Deliverer | 是 | 原位扩展：from-only kind `guest` | OWNER_EXTENSION | none | 改动点清单见 T2 |
| CAP-05 | WS | `github.com/coder/websocket` | 是 | 否 | DIRECT_REUSE | none | 无 |
| CAP-06 | 限流 | `golang.org/x/time/rate`（`internal/httpapi/ratelimit.go` 已用） | 是 | 否 | DIRECT_REUSE | none | 无 |
| CAP-07 | 秘密检测 | `internal/secret` | 是 | 否 | DIRECT_REUSE | none | 无 |
| CAP-08 | 定时扫描 | `internal/serve` 现有 tick 模式（如 `audit_prune.go`） | 是 | 原位扩展：新增一个 loop 文件 | OWNER_EXTENSION | none | 随 serve 生命周期 |
| CAP-09 | 路由声明与权限 | `internal/httpapi/authz_routes.go`、`internal/httpapi/authz_ceiling.go`（`resourceKinds`）、`internal/authz` catalog | 是 | 原位扩展 | OWNER_EXTENSION | none | G056 生成文档同步 |
| CAP-10 | CLI | `internal/commands`（gcli） | 是 | 原位扩展：新命令组文件 | OWNER_EXTENSION | none | G033 名单同步 |

### New module candidates

| candidate_id | capability_id | proposed_module | searched_candidates | direct_reuse_gap | thin_adapter_or_owner_extension_gap | proven_gap | unique_owner_and_lifecycle | deletion_or_merge_handling |
|---|---|---|---|---|---|---|---|---|
| NEW-01 | CAP-01 | `internal/guest`（含 `guestclient/`、`page/` 子包） | `internal/mail`、`internal/thread`、`internal/attachment`、`internal/pushhub` | 见 CAP-01–03 | 扩展信箱需改投递器、退信与 8+ 处鉴权分支，风险高于新包 | 外部访客身份、往来、文本附件、隔离通知在现有包里都没有承载者 | `internal/guest` 由访客功能独占；表由 `internal/jobstore` 迁移创建 | 功能下线时删除包、路由与表（additive 表可留） |

### Rejected new tools

| rejected_candidate | capability_id | deletion_test_and_reason |
|---|---|---|
| 独立的访客中继服务 / 二进制 | CAP-01 | 删掉它用户结果不受影响：server 本身已能承载；多一个进程与部署面 |
| pushhub 新主题 `guest:` | CAP-03 | 隔离不可得（评审 R4），删掉改用进程内等待者即可 |
| 复用 `internal/attachment` | CAP-02 | 类型与授权模型不符（评审 C3） |

## 前置检查与 fail-closed 条件

Workspace baseline（2026-12-09）：

- Git root：`inhere-tools/gofer`；branch `main`；HEAD `0f1cc1b8`。
- `git status --short`：`M .gofer/tracker/issues.jsonl`（tracker，随功能提交）；`?? deliverBatch`、`?? package.json`、`?? package-lock.json`（归属不明，非本计划，保留不动）。
- expected paths/symbols：见各任务「文件」；依赖已在 go.mod（coder/websocket、x/time）。

前置：

- worktree 在主机用 cmd 脚本创建（`.worktrees/emhi`，分支 `feat/emhi`），不在容器里 `git worktree add`；开 worktree 前先提交 tracker。
- 测试 `TMPDIR=/tmp/gofer-gotmp`；不带 `GIT_DIR` / `GIT_WORK_TREE` 环境。
- fail-closed：任一任务发现需要改变设计 0.4 的产品行为、接口、授权或数据模型（Semantic Amendment），停止并回到设计 / 计划评审；命中归属不明的 dirty 路径（Ownership Conflict）停止。

## 波次与依赖

| 波次 | 任务 | 执行方 | 并行 |
|---|---|---|---|
| W1 核心 | T1 存储与领域 → T2 信箱接点 → T3 HTTP 接口与授权 | sonnet 子 agent（鉴权、协议、核心库表） | 顺序，同一 worktree |
| W1 核心（续） | T4a 访客客户端与访客页的 token 处理 | sonnet 子 agent | T3 之后，同一 worktree |
| W2 外围 | T4b CLI 命令与文案、T5 web 本方页、T6 文档 | suga（opencode-go / command-code 交替） | T4b、T5 各自 worktree 并行；T6 在 T4b、T5 之后；T5 合并前由监督会话做安全审查 |
| W3 验收 | T7 端到端集成测试、T8 真实环境冒烟 | 监督会话 | T8 待安装授权 |

## 任务

### T1 存储与领域（internal/guest、jobstore）

- 文件: `internal/jobstore/guest*.go`（新：五张表 `guest_groups`、`guest_members`、`guest_messages`、`guest_files`、`guest_events` 的建表与 CRUD；迁移按现有 additive 方式，基础 schema 不引用迁移列，G057）；`internal/guest/*.go`（新：模型、token、生命周期、配额、名字、连接登记与等待者、文本附件、唤醒生产者）；`internal/serve/guest_loop.go`（新）及 `internal/serve/serve.go` 装配一行。
- 动作:
  - token：`NewToken(prefix string) (plain string, hash [32]byte)`，32 字节随机，base64url，邀请 `gi_`、成员 `gm_`、查看票据 `gv_`；只存 SHA-256；校验用 `subtle.ConstantTimeCompare`。组 id `gg-`+128 位 base32，成员 id `gm-`+64 位，文件 id `gf-`+128 位；消息 id 为组内序号。
  - 领域服务 `guest.Service`，主要方法（签名为约定，错误类型在 `internal/guest/errors.go` 定义并带 i18n key）：`Open(ctx, OpenInput{Owner, Project, SessionID, Title, TTL, Limits}) (Group, inviteToken string, err)`；`Join(ctx, groupID, inviteToken, name, clientInfo, ip) (Member, memberToken string, err)`；`Authenticate(ctx, groupID, memberToken) (Group, Member, err)`（只从 token 派生并断言 group）；`PostIn(ctx, g, m, text, fileIDs) (Message, err)`；`PostOut(ctx, g, memberID, text, fileIDs, by Actor, force bool) (Message, err)`；`List(ctx, g, memberID, after int64, unreadOnly bool) ([]Message, err)`；`Wait(ctx, g, memberID, after, d) ([]Message, err)`；`MarkRead`；`Renew(ctx, g, ttl, by)`（往来里给各成员插系统消息）；`Rebind(ctx, g, sessionID, by)`；`ResetInvite(ctx, g, by) (inviteToken string, err)`；`IssueViewTicket(ctx, g, memberID) (ticket string, err)`（60 秒一次性）/ `RedeemViewTicket`；`Close`；`Delete`；`Kick`；`Leave`；`SaveFile` / `OpenFile`（UTF-8 + 后缀白名单 + 单个 / 每成员 / 每组配额；`PostIn` 只接受本成员上传、未挂出的文件）。建组人与会话归属的复查经接口 `OwnerChecker`（由 httpapi 侧注入，`guest` 不 import 入口层，G022），失败即关组并通知。写入、加入、踢出按成员加锁，库操作用事务。错误：`ErrNotFound`、`ErrGone`（到期 / 关闭 / 踢出，HTTP 410）、`ErrForbidden`、`ErrQuota`（413）、`ErrRateLimited`（429）、`ErrSessionUnavailable`（409）、`ErrSecretOutbound`（422，带规则名）。
  - 名字规则、保留名、重名后缀（组内永久唯一，含已退出 / 被踢的名字）、限额默认值与「建组时只可调小」按设计 0.5「身份编码」「限额」。
  - 连接登记：按 `(group, member)` 记录长轮询与 WS，超配额拒绝；状态变更（关闭、到期、踢出、退出、删除）立即唤醒并让其返回 `ErrGone`；每次返回前再查状态。
  - 唤醒生产者：设计 0.5「访客发消息」第 5 步；正文里访客提供的片段先转义 `<gofer-` 标签族；每成员至多一封在途唤醒信（按 `from_kind/from_id` + 送达状态判定，按成员加锁），失败记 `woken=false`；会话不可送达的通知每组每小时最多一封。唤醒信经 T2 的接点发出。
  - serve loop（每 30s）：到期关闭 + 组通知 + 断连；补发 `woken=false`；删除 1 小时未挂出的文件；删除结束超过 `guest.retention`（默认 30 天）的组。
  - 配置：`guest.enabled`（默认 true）、`guest.base_url`、`guest.retention`，放 `internal/config` 现有 server 配置段。
- 验证（运行目录 `inhere-tools/gofer`）: `go test -count=1 ./internal/guest/... ./internal/jobstore/ -run 'Guest|TestOpenUpgradesPreviousReleaseSchema'`；`go vet ./internal/guest/...`。
- 完成标准: 单测覆盖 token 不可复用到其他组、邀请 / 成员 / 票据前缀不可混用、重置邀请后旧 token 失效、名字规则与组内永久唯一、引用他人或已挂出文件被拒、配额与 413/429、续期规则（未到期才可续、单次 ≤7 天）与系统消息、改绑、票据一次性与过期、状态变更唤醒等待者并返回 `ErrGone`、唤醒合并、唤醒正文转义、`OwnerChecker` 失败即关组、孤儿文件与留存删除；旧库升级测试通过。
- 依赖: 无。
- 推荐执行者: sonnet 子 agent

### T2 信箱接点（from-only kind guest）

- 文件: `internal/jobstore/mail.go`、`internal/jobstore/mail_secret.go`、`internal/mail/origin.go`（`AddressOf`、显示）、`internal/mail/address.go`（拒绝 `guest:`）、`internal/mail/bounce.go`、`internal/mail/hold.go`（过期作废）、`internal/mail/service.go`（`Reply`）、`internal/httpapi/mail_handler.go`（访客来源信的可见性），对应测试。
- 动作: `MailKindGuest="guest"` 只允许作为 from；`validateMailInput` 拒绝 `to_kind=guest`；`Origin.Validate` / 显示名 / `MailPartyLabelIn` 认识 guest（显示「访客 <名字>（<组标题>）」）；`AddressOf(guest, "<组>/<成员>")` 返回 `guest:<组>/<成员>` 仅用于显示与会话聚合，`ParseAddress` 对 `guest:` 返回明确错误；访客来源的信过期时直接作废（不建收件箱条目、不进 steward 事件、不退信）；`Reply` 对访客来源返回错误并提示 `gofer guest reply`；访客来源的信只对建组人与 root 可读（`session.reply.others` 不适用）；提供 `guest` 包调用的发送入口（`from_caller` = 建组人，`project` = 组项目），唤醒信不受信箱的每分钟 / 每小时发件限额与 32 KB 上限影响（唤醒信正文本身 ≤ 4 KB）。
- 验证（`inhere-tools/gofer`）: `go test -count=1 ./internal/mail/ ./internal/jobstore/ ./internal/sessionrelay/ -run 'Guest|Bounce|Reply|Ceiling'`。
- 完成标准: 测试证明：ceiling 受限部署下唤醒信与组通知可送达（`sessionrelay` 回归）；唤醒信过期不产生退信也不产生收件箱条目；`mail send guest:…` 与 `mail reply` 对访客来源都被拒并给出提示；持 `session.reply.others` 的非建组人读不到唤醒信；web 信箱会话列表按 `guest:<组>/<成员>` 分开。
- 依赖: T1。
- 推荐执行者: sonnet 子 agent

### T3 HTTP 接口与授权

- 文件: `internal/httpapi/guest_handler.go`、`guest_page.go`（新）；`internal/httpapi/authz_routes.go`、`internal/httpapi/authz_ceiling.go`（`resourceKinds` 登记 `guest_group`）、`internal/httpapi/http_slow.go`、`internal/httpapi/server.go`（注册、`ReadHeaderTimeout`）；`internal/authz/catalog.go`；`docs/reference/permissions.md`（`go generate ./internal/httpapi/...`）；`internal/guest/page/`（嵌入的说明文本与访客网页三文件：html / js / css，内容先放最小可用版，T4a 完善网页、T4b 完善说明文案）；测试。
- 动作: 按设计 0.5「接口」两张表实现。访客路由在 `/v1` 外注册，声明 `NoUserSurface + External("guest token")`；不设 CORS；访客页与附件响应头按设计「token 与传输」。本方路由：管理与协作两类都只认 user 调用方为建组人或 root，job 凭据在 handler 内一律 403（读接口同样，不依赖 job GET 默认放行），不进 `jobWriteAllowlist`；逐条声明：列表 `Filter`，单组 `Resource("guest_group")`；`/g/*` 发消息、长轮询、WS 用 `NoAudit`。建组校验绑定会话归属调用者、项目在 ceiling 内；对外基地址非 https、建组人是 root 或持派 job / 执行类权限时，响应带 `warnings`。`OwnerChecker` 在 httpapi 侧实现（caller 有效且持 `guest.manage`、会话 caller 等于建组人）并注入 `guest.Service`。加入限流按 `RemoteAddr` 与组，不用 `clientIP`；所有请求体 `MaxBytesReader`。长轮询与 WS 路由加入 `neverSlowRoutes`。`guest.manage`：RiskHigh、不可授予会话、项目范围、种入版本为下一个版本号。
- 验证（`inhere-tools/gofer`）: `go generate ./internal/httpapi/...` 后 `go test -count=1 ./internal/httpapi/ -run 'Guest|TestEveryRouteIsDeclaredOrPending|TestAuthzReferenceIsUpToDate|SEC01|JobCredential'`；改了 authz 声明，按记忆要求再跑 `go test -count=1 ./internal/httpapi/` 全包一次（波次末）。
- 完成标准: 设计「授权与隔离」列出的回归测试全部存在并通过，另含：访客 token 调 `/v1` 被拒（有 token 与无 token 两种部署）、任何 job 凭据调本方任一接口 403、`/v1/ws` 订阅不到访客数据、访问日志与审计里没有 token、伪造 `X-Forwarded-For` 不能绕过加入限流、附件下载响应头正确、`GET /g/{group}` 对存在与不存在的组返回同一份说明、受限 caller（项目范围）能访问自己的组。
- 依赖: T2。
- 推荐执行者: sonnet 子 agent

### T4a 访客客户端与访客页的 token 处理

- 文件: `internal/guest/guestclient/`（新）、`internal/guest/page/guest.js`、`guest.html`、`guest.css`、测试。
- 动作: `guestclient`：`Join(url, name)`（解析链接、取 `#` 片段、调 join、写状态文件）、`Send`、`Wait`（WS 优先，失败回退长轮询）、`List`、`Get`、`Leave`、`ViewURL`（向 server 换查看票据，返回 `<base>/g/<组>#<票据>`）；状态文件 `<用户配置目录>/gofer-guest/<组id>.json` 用 `privfile` 写。访客页：读 `location.hash` 后立即 `history.replaceState` 抹掉；邀请 token 显示加入表单（不自动加入），票据换成员会话；成员 token 只放 `sessionStorage` 的专用键，不读写控制台的存储键；只用 `textContent` 渲染；长轮询刷新。
- 验证（`inhere-tools/gofer`）: `go test -count=1 ./internal/guest/guestclient/`；`go test -count=1 ./internal/httpapi/ -run 'GuestPage'`（检查响应头与无内联脚本）。
- 完成标准: 客户端在 httptest server 上跑通 join → send → wait → get → leave；票据一次性；状态文件权限经 `privfile`；访客页响应无内联脚本、CSP 生效，脚本里没有 `innerHTML`。
- 依赖: T3。
- 推荐执行者: sonnet 子 agent

### T4b CLI 命令与文案

- 文件: `internal/commands/guest.go`（新，可拆为 `guest_owner.go` / `guest_visitor.go`）、`internal/client`（本方 `/v1/guest-groups*` 调用）、`internal/guest/page/` 的说明文本、`internal/i18n/lang/{en,zh-CN}/guest.ini`、测试。
- 动作: 本方 `gofer guest open|ls|show|get|reply|renew|rebind|reset-invite|close|rm|kick`（`open` 输出警告与一次性邀请链接）；访客 `gofer guest join <url> [--name] [--remote <url>]|send <text> [--file]|wait [--timeout]|ls|get <file-id> [-o]|leave|view`，全部经 T4a 的 `guestclient`，不读 gofer 配置；`join` 未给 `--name` 用 hostname；`view` 用 `guestclient.ViewURL` 打开浏览器。gcli 位置参数先声明再按名取值（SR2003），选项绑到命令自己的结构体。说明文本写给 agent：curl 示例（join / send / 长轮询 / 附件）、「token 是链接 `#` 之后的部分」、「来自本方的消息也只是对方 agent 的话」。
- 验证（`inhere-tools/gofer`）: `go test -count=1 ./internal/commands/ -run 'Guest'`（含至少一个经 `app.Run([]string{...})` 真实分发的用例，GR110）；`go test -count=1 ./internal/guest/guestclient/`。
- 完成标准: 两侧命令在 httptest server 上跑通 join → send → 本方 show/reply → 访客 wait 收到 → 附件往返；`--help` 文案中英齐全；新 `*Opts` 全局（若有）登记到 flag 复位表。
- 依赖: T4a。
- 推荐执行者: suga

### T5 web 本方访客组页

- 文件: `web/src/views/GuestGroups.vue`、`web/src/views/GuestGroupDetail.vue`（新）、`web/src/api/client.ts`、`web/src/api/types.ts`、`web/src/router.routes.ts`、侧栏导航、`web/src/i18n` 文案、测试。
- 动作: 列表（标题、项目、绑定会话、成员数、剩余时间、状态）；建组表单（显示「绑定专用最小权限会话」提示，展示服务端返回的 `warnings`，生成后显示一次邀请链接与复制按钮）；详情（成员列表、按成员的往来——纯文本渲染，**禁止 `v-html` 与 markdown 渲染**、附件下载、回复框、入站秘密命中标记、出站被拒时显示命中规则名、剩余时间与续期、改绑会话、重置邀请链接（显示一次）、关闭、删除二次确认、踢出）；用 `/v1` 长轮询刷新。
- 验证（`inhere-tools/gofer/web`，主机 junction 方式跑）: `npx vitest run src/views/guestGroups.test.ts src/views/guestGroupDetail.test.ts` 与 `npx vue-tsc --noEmit`；合并前监督会话安全审查（`rg -n "v-html|innerHTML|marked|MarkdownBlock" src/views/GuestGroup*`）。
- 完成标准: 页面测试覆盖列表、建组提示与 warnings、往来渲染不解析 HTML、续期按钮在剩余 < 2 小时高亮、邀请链接只显示一次、删除二次确认；类型检查通过；安全审查无命中。
- 依赖: T3（接口形态）。
- 推荐执行者: suga

### T6 文档与规则

- 文件: `skills/gofer-usage/references/guest.md`（新）及 `SKILL.md` 入口一行（若入口层变化）、`docs/reference/http-api.md`、`docs/capabilities.md`、`CHANGELOG.md`「未发布」、`AGENTS.md` G033 名单加 `guest`、`README.md` / `README.zh-CN.md`（若有功能列表）、设计稿末尾「实施记录」。
- 动作: references 按通用平台视角写（G046）：建组、邀请链接（只显示一次、可重置）、专用会话与受限 caller 做法、新开对话后用 `rebind` 改绑、访客两种接入、命令速查、限额与续期、网络可达由使用者负责；http-api 写两组接口与错误码；能力清单加行（「新」）。
- 验证（`inhere-tools/gofer`）: `go test -count=1 ./internal/changelog/`；`sh scripts/check-private-names.sh`。
- 完成标准: 文档与 `--help` 一致；无私有名命中。
- 依赖: T4b、T5。
- 推荐执行者: suga

### T7 端到端集成测试

- 文件: `internal/guest/e2e_test.go` 或 `internal/httpapi/guest_e2e_test.go`（新）。
- 动作: 一个用例起完整 server（httptest + 临时库），走：建组 → curl 风格 HTTP join → 发 64 KB 消息与 1 MB 附件 → 绑定会话收到唤醒信（摘要 + 命令）→ 连发 40 条只有一封在途唤醒信 → 建组人 token（带绑定会话头）读与回复成功；由绑定会话派出的 job 凭据读、回复均 403 → 成员 B 在消息里引用 A 的文件 id 被拒 → 访客长轮询收到回复 → 关闭组后长轮询返回 410。
- 验证（`inhere-tools/gofer`）: `go test -count=1 -race ./internal/httpapi/ -run TestGuestEndToEnd`。
- 完成标准: 用例通过；反向验证三处（去掉 job 凭据拒绝 → 403 断言失败；去掉文件归属校验 → 引用他人文件断言失败；去掉唤醒合并 → 单封断言失败），记录在提交说明。
- 依赖: T3（可与 T4a–T6 并行）。
- 推荐执行者: 监督会话

### T8 真实环境冒烟（需安装授权）

- 文件: 无代码；记录写进 issue 评论与设计稿实施记录。
- 动作: 安装后在受管 server 建组，绑定一个专用测试会话；容器内用 `gofer guest join`、主机上用 curl 各加入一个访客；往返消息与 md 附件；web 两侧查看；续期、踢出、关闭各一次。
- 验证: 人工 / 无头浏览器截图与命令输出。
- 完成标准: 设计用户结果 1–5 在真实部署上成立；`gofer-verify` 工作流全绿。
- 依赖: T1–T7 合并、用户安装授权。
- 推荐执行者: 监督会话

## 回滚与恢复

- 全部改动在 `feat/emhi` 分支；合并前可整体丢弃。合并后回滚 = revert 合并提交；新表留在库里不影响旧版本。
- 恢复点：每个任务一个提交（T1、T2、T3 可多个），worktree 中断后从最后提交继续。
- 已安装版本出问题：按发版 runbook 退回上一版本二进制；`guest.enabled: false` 可立即关闭访客接口。

## 人工 Gate

1. 本计划批准（当前）。
2. 安装到受管 server / worker（T8 前），与 push、tag、发版合并为一次外部动作授权，批准时列出目标。

## 可追溯性

| 设计条目 | 任务 | 验证 |
|---|---|---|
| 用户结果 1（建组、链接、续期） | T1、T3、T4b、T5 | T1 单测、T4b CLI 用例、T5 页面测试 |
| 用户结果 2（客户端与 curl 接入） | T3、T4a、T4b | T4a 客户端用例、T4b 真实分发用例、T7 |
| 用户结果 3（唤醒提醒、读取、回复）/ N1、N2、D13 | T1、T2、T3、T4b | T2 测试、T7 唤醒合并与 64 KB 用例 |
| 用户结果 4（web 两侧） | T4a（访客页）、T5 | T4a 页面检查、T5 页面测试、T8 |
| 用户结果 5（无额外能力）/ S1、R2、D14、B1、B2 | T1、T3 | T3 回归测试、T7 job 凭据与文件归属用例 |
| D16 权限过宽警告 | T3、T4b、T5、T6 | T3 warnings 用例、T5 测试 |
| D17 改绑、重置邀请 | T1、T3、T4b、T5 | T1 单测、T5 测试 |
| 查看票据、访客页 token 处理 | T1、T4a | T4a 用例 |
| C2 / D9 ceiling | T2 | sessionrelay 回归 |
| C4 撤销与到期 | T1、T3 | T1 等待者测试、T7 410 用例 |
| S2 提示注入 / R5 标签族 | T1、T5、T6 | T1 唤醒正文转义测试、T5 建组提示 |
| R1 退信与显示地址 | T2 | T2 测试 |
| R3 配额与留存 | T1 | T1 单测 |
| R4 / D15 不用 pushhub | T3 | `/v1/ws` 隔离测试 |
| D8 / G033 | T4b、T6 | AGENTS.md 更新 |
| D12 续期 | T1、T4b、T5 | T1 单测、T5 测试 |

## 完成 Gate 与剩余工作

- 波次末：W1 后 `go vet ./...` 与 `go test -count=1 ./internal/httpapi/ ./internal/guest/... ./internal/mail/ ./internal/jobstore/ ./internal/sessionrelay/`；W2 后 web `vitest` + `vue-tsc`。
- 合并后：`gofer wf run --template gofer-verify -p my-tools-dev --var commit=<sha8>` 全绿。
- 剩余：安装、T8、push / 发版按人工 Gate 2 另行授权；发版后按 G057 把该版本 schema 导出到 `internal/jobstore/testdata`；图片附件、闲置自动关闭等设计非目标记为后续 issue。
