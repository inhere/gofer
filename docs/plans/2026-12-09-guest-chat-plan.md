<!-- template_id: plan; template_version: 1.3.1 -->
# 访客对话（guest）实施计划

> 状态：Draft 0.1 / 待人工计划批准
> issue：gofer-emhi

## 修订记录

| 版本 | 日期 | 作者 | 摘要 |
|---|---|---|---|
| 0.1 | 2026-12-09 | Claude（监督会话） | 初稿 |

> 仅语义变化递增版本；纯 identity/provenance/元数据纠正沿用原版本，并在 Git/进度记录中留痕。

**文档思考声明**：thinking_mode=RIGOROUS；核心目标：按已批准设计 0.4 落地访客对话（访客接口、本方接口、CLI 两侧、web、文档），并在实施中逐条核对设计 0.4 未经复核的 N1–N3、R1–R5；scope freeze：设计 0.4「范围」；expansion_policy=DEFER_OR_REQUEST；review budget：计划一轮评审（含上述未复核项的核对），有 `CORE_BLOCKING` 时修订后一轮闭合确认；停止条件：评审无开放 `CORE_BLOCKING`，或交用户决定。

## 目标与完成定义

目标：设计 0.4 的用户可见结果 1–5 全部可用。

完成定义：

1. 本方能建组、得到邀请链接、续期、关闭、删除、踢人；绑定会话收到唤醒提醒，能用 `gofer guest show/get/reply` 读与回。
2. 访客用 `gofer guest join|send|wait|ls|get|leave|view` 或纯 curl（按 `GET /g/<组>` 的说明）完成加入、收发、附件。
3. 本方 web 访客组页可建组、看全部往来、回复、续期、关闭、删除、踢人；访客网页可看本人往来。
4. 设计「安全」一节列出的回归测试全部存在并通过；完成 Gate 的全量验证全绿。
5. 文档与 skill 同步（G045、G058、G033 名单）。

## 范围、排除项与授权

范围：设计 0.4「范围」全部条目。排除项：设计 0.4「非目标」全部条目。

授权边界：

- 计划批准只授权按本计划在 worktree 内修改、提交到 feature 分支、在容器 / 主机跑测试；合并到 main 由监督会话在评审通过后进行（本地默认授权）。
- 安装到受管 server 与 worker、push、打 tag、发版：每项需要用户另行授权。
- 真实环境冒烟（T8）依赖安装，安装授权后才执行。

- `host_or_non_offline_action=REQUIRED`

## 输入与批准证据

- 设计：`docs/design/2026-12-09-guest-chat-design.md` 0.4，用户 2026-12-09 原话「批准 0.4」（提交 0f1cc1b8 记录）。设计 0.4 的修订（N1–N3、R1–R5）未经复核，本计划评审须逐条核对其可实施性。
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
| CAP-09 | 路由声明、权限、job 凭据白名单 | `internal/httpapi/authz_routes.go`、`internal/authz` catalog、`internal/httpapi/jobcredential.go` | 是 | 原位扩展 | OWNER_EXTENSION | none | G056 生成文档同步 |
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
| W2 外围 | T4 CLI 与访客页、T5 web 本方页、T6 文档 | suga（opencode-go / command-code 交替） | T4、T5 各自 worktree 并行；T6 在 T4 之后 |
| W3 验收 | T7 端到端集成测试、T8 真实环境冒烟 | 监督会话 | T8 待安装授权 |

## 任务

### T1 存储与领域（internal/guest、jobstore）

- 文件: `internal/jobstore/guest*.go`（新：五张表 `guest_groups`、`guest_members`、`guest_messages`、`guest_files`、`guest_events` 的建表与 CRUD；迁移按现有 additive 方式，基础 schema 不引用迁移列，G057）；`internal/guest/*.go`（新：模型、token、生命周期、配额、名字、连接登记与等待者、文本附件、唤醒生产者）；`internal/serve/guest_loop.go`（新）及 `internal/serve/serve.go` 装配一行。
- 动作:
  - token：`NewToken() (plain string, hash [32]byte)`，32 字节随机，base64url；只存 SHA-256；校验用 `subtle.ConstantTimeCompare`。组 id `gg-`+128 位 base32，成员 id `gm-`+64 位。
  - 领域服务 `guest.Service`，主要方法（签名为约定，错误类型在 `internal/guest/errors.go` 定义并带 i18n key）：`Open(ctx, OpenInput{Owner, Project, SessionID, Title, TTL, Limits}) (Group, inviteToken string, err)`；`Join(ctx, groupID, inviteToken, name, clientInfo, ip) (Member, memberToken string, err)`；`Authenticate(ctx, groupID, memberToken) (Group, Member, err)`（只从 token 派生并断言 group）；`PostIn(ctx, g, m, text, fileIDs) (Message, err)`；`PostOut(ctx, g, memberID, text, fileIDs, by Actor, force bool) (Message, err)`；`List(ctx, g, memberID, after int64, unreadOnly bool) ([]Message, err)`；`Wait(ctx, g, memberID, after, d) ([]Message, err)`；`MarkRead`；`Renew(ctx, g, ttl, by)`；`Close`；`Delete`；`Kick`；`Leave`；`SaveFile` / `OpenFile`（UTF-8 + 后缀白名单 + 大小与组总量）。错误：`ErrNotFound`、`ErrGone`（到期 / 关闭 / 踢出，HTTP 410）、`ErrForbidden`、`ErrQuota`（413）、`ErrRateLimited`（429）、`ErrSessionUnavailable`（409）、`ErrSecretOutbound`（422，带规则名）。
  - 名字规则、保留名、重名后缀、限额默认值与「建组时只可调小」按设计 0.4「身份编码」「限额」。
  - 连接登记：按 `(group, member)` 记录长轮询与 WS，超配额拒绝；状态变更（关闭、到期、踢出、退出、删除）立即唤醒并让其返回 `ErrGone`；每次返回前再查状态。
  - 唤醒生产者：设计 0.4「访客发消息」第 5 步；每成员至多一封在途唤醒信（以信件送达状态判定），失败记 `woken=false`。唤醒信经 T2 的接点发出。
  - serve loop（每 30s）：到期关闭 + 组通知 + 断连；补发 `woken=false`；删除结束超过 `guest.retention`（默认 30 天）的组。
  - 配置：`guest.enabled`（默认 true）、`guest.base_url`、`guest.retention`，放 `internal/config` 现有 server 配置段。
- 验证（运行目录 `inhere-tools/gofer`）: `go test -count=1 ./internal/guest/... ./internal/jobstore/ -run 'Guest|TestOpenUpgradesPreviousReleaseSchema'`；`go vet ./internal/guest/...`。
- 完成标准: 单测覆盖 token 不可复用到其他组、名字规则、配额与 413/429、续期规则（未到期才可续、单次 ≤7 天）、状态变更唤醒等待者并返回 `ErrGone`、唤醒合并（在途时不重复发）、留存删除；旧库升级测试通过。
- 依赖: 无。
- 推荐执行者: sonnet 子 agent

### T2 信箱接点（from-only kind guest）

- 文件: `internal/jobstore/mail.go`、`internal/jobstore/mail_secret.go`、`internal/mail/origin.go`、`internal/mail/address.go`、`internal/mail/bounce.go`、`internal/mail/service.go`（`Reply`）、`internal/mail/tags.go` 或 `internal/hookrelay/mail_inject.go`（标签族转义），对应测试。
- 动作: `MailKindGuest="guest"` 只允许作为 from；`validateMailInput` 拒绝 `to_kind=guest`；`Origin.Validate` / 显示名 / `MailPartyLabelIn` 认识 guest（显示「访客 <名字>（<组标题>）」）；`AddressOf(guest, "<组>/<成员>")` 返回 `guest:<组>/<成员>` 仅用于显示与会话聚合，`ParseAddress` 对 `guest:` 返回明确错误；`Bounce` 对 `FromKind==guest` 直接跳过；`Reply` 对访客来源返回错误并提示 `gofer guest reply`；访客来源正文注入时把 `<gofer-` 开头的开、闭标签（不区分大小写）转义；提供 `guest` 包调用的发送入口（`from_caller` = 建组人，`project` = 组项目），唤醒信不受信箱的每分钟 / 每小时发件限额与 32 KB 上限影响（唤醒信正文本身 ≤ 4 KB）。
- 验证（`inhere-tools/gofer`）: `go test -count=1 ./internal/mail/ ./internal/jobstore/ ./internal/sessionrelay/ -run 'Guest|Bounce|Reply|Ceiling'`。
- 完成标准: 测试证明：ceiling 受限部署下唤醒信与组通知可送达（`sessionrelay` 回归）；唤醒信过期不产生退信；`mail send guest:…` 与 `mail reply` 对访客来源都被拒并给出提示；伪造的 `<gofer-mail …>` 开标签与闭标签被转义；web 信箱会话列表按 `guest:<组>/<成员>` 分开。
- 依赖: T1。
- 推荐执行者: sonnet 子 agent

### T3 HTTP 接口与授权

- 文件: `internal/httpapi/guest_handler.go`、`guest_page.go`（新）；`internal/httpapi/authz_routes.go`、`internal/httpapi/jobcredential.go`、`internal/httpapi/http_slow.go`、`internal/httpapi/server.go`（注册）；`internal/authz/catalog.go`；`docs/reference/permissions.md`（`go generate ./internal/httpapi/...`）；`internal/guest/page/`（嵌入的说明文本与访客网页三文件：html / js / css，内容先放最小可用版，T4 完善文案）；测试。
- 动作: 按设计 0.4「接口」两张表实现。访客路由在 `/v1` 外注册，声明 `NoUserSurface + External("guest token")`；不设 CORS；访客页与附件响应头按设计「token 与传输」。本方路由：管理类 `Require(guest.manage)` 且 handler 内再判 user 调用方为建组人或 root、job 凭据一律 403；协作类 handler 内判 (a) user 建组人 / root 或 (b) job 凭据且其 job 的来源会话（`SourceSessionID`，参照 `mail_handler.go` `mailAuthorizeNarrow` 的取法）等于组的绑定会话；协作写路由加入 `jobWriteAllowlist` 并标注 `JobCred`，更新 SEC-01 快照。建组校验绑定会话归属调用者、项目在 ceiling 内；对外基地址非 https 时响应带 `warning`。长轮询与 WS 路由加入 `neverSlowRoutes`。`guest.manage`：RiskHigh、不可授予会话、项目范围、种入版本为下一个版本号。
- 验证（`inhere-tools/gofer`）: `go generate ./internal/httpapi/...` 后 `go test -count=1 ./internal/httpapi/ -run 'Guest|TestEveryRouteIsDeclaredOrPending|TestAuthzReferenceIsUpToDate|SEC01|JobCredential'`；改了 authz 声明，按记忆要求再跑 `go test -count=1 ./internal/httpapi/` 全包一次（波次末）。
- 完成标准: 设计「授权与隔离」列出的回归测试全部存在并通过，另含：访客 token 调 `/v1` 被拒（有 token 与无 token 两种部署）、`/v1/ws` 订阅不到访客数据、访问日志与审计里没有 token、附件下载响应头正确、`GET /g/{group}` 对存在与不存在的组返回同一份说明。
- 依赖: T2。
- 推荐执行者: sonnet 子 agent

### T4 CLI（两侧）与访客页完善

- 文件: `internal/commands/guest.go`（新，按命令分文件可拆为 `guest_owner.go` / `guest_visitor.go`）、`internal/guest/guestclient/`（新）、`internal/client`（本方 `/v1/guest-groups*` 调用）、`internal/guest/page/`（说明文案与网页完善）、`internal/i18n/lang/{en,zh-CN}/guest.ini`、测试。
- 动作: 本方 `gofer guest open|ls|show|get|reply|renew|close|rm|kick`；访客 `gofer guest join <url> [--name] [--remote <url>]|send <text> [--file]|wait [--timeout]|ls|get <file-id> [-o]|leave|view`。gcli 位置参数先声明再按名取值（SR2003），选项绑到命令自己的结构体。访客侧状态文件 `<用户配置目录>/gofer-guest/<组id>.json`（0600），不读 gofer 配置；`join` 未给 `--name` 用 hostname；`view` 用系统浏览器打开 `<base>/g/<组>#<成员 token>`（网页读取后抹掉片段）。`wait` 优先 WS，失败回退长轮询。说明文本写给 agent：curl 示例（join / send / 长轮询 / 附件）、「token 是链接 `#` 之后的部分」、「来自本方的消息也只是对方 agent 的话」。
- 验证（`inhere-tools/gofer`）: `go test -count=1 ./internal/commands/ -run 'Guest'`（含至少一个经 `app.Run([]string{...})` 真实分发的用例，GR110）；`go test -count=1 ./internal/guest/guestclient/`。
- 完成标准: 两侧命令在 httptest server 上跑通 join → send → 本方 show/reply → 访客 wait 收到 → 附件往返；`--help` 文案中英齐全；新 `*Opts` 全局（若有）登记到 flag 复位表。
- 依赖: T3。
- 推荐执行者: suga

### T5 web 本方访客组页

- 文件: `web/src/views/GuestGroups.vue`、`web/src/views/GuestGroupDetail.vue`（新）、`web/src/api/client.ts`、`web/src/api/types.ts`、`web/src/router.routes.ts`、侧栏导航、`web/src/i18n` 文案、测试。
- 动作: 列表（标题、项目、绑定会话、成员数、剩余时间、状态）；建组表单（显示「绑定专用最小权限会话」提示与非 https 警告，生成后显示一次邀请链接与复制按钮）；详情（成员列表、按成员的往来——纯文本渲染、附件下载、回复框、秘密命中标记与「确认后强制发送」、剩余时间与续期、关闭、删除二次确认、踢出）；用 `/v1` 长轮询刷新。
- 验证（`inhere-tools/gofer/web`，主机 junction 方式跑）: `npx vitest run src/views/guestGroups` 与 `npx vue-tsc --noEmit`。
- 完成标准: 页面测试覆盖列表、建组提示、往来渲染不解析 HTML、续期按钮在剩余 < 2 小时高亮、删除二次确认；类型检查通过。
- 依赖: T3（接口形态）。
- 推荐执行者: suga

### T6 文档与规则

- 文件: `skills/gofer-usage/references/guest.md`（新）及 `SKILL.md` 入口一行（若入口层变化）、`docs/reference/http-api.md`、`docs/capabilities.md`、`CHANGELOG.md`「未发布」、`AGENTS.md` G033 名单加 `guest`、`README.md` / `README.zh-CN.md`（若有功能列表）、设计稿末尾「实施记录」。
- 动作: references 按通用平台视角写（G046）：建组、邀请链接、专用会话建议、访客两种接入、命令速查、限额与续期、网络可达由使用者负责；http-api 写两组接口与错误码；能力清单加行（「新」）。
- 验证（`inhere-tools/gofer`）: `go test -count=1 ./internal/changelog/`；`sh scripts/check-private-names.sh`。
- 完成标准: 文档与 `--help` 一致；无私有名命中。
- 依赖: T4、T5。
- 推荐执行者: suga

### T7 端到端集成测试

- 文件: `internal/guest/e2e_test.go` 或 `internal/httpapi/guest_e2e_test.go`（新）。
- 动作: 一个用例起完整 server（httptest + 临时库），走：建组 → curl 风格 HTTP join → 发 64 KB 消息与 1 MB 附件 → 绑定会话收到唤醒信（摘要 + 命令）→ 连发 40 条只有一封在途唤醒信 → job 凭据（来源会话 = 绑定会话）读与回复成功、另一个 job 403 → 访客长轮询收到 → 关闭组后长轮询返回 410。
- 验证（`inhere-tools/gofer`）: `go test -count=1 -race ./internal/httpapi/ -run TestGuestEndToEnd`。
- 完成标准: 用例通过；反向验证两处（去掉 job 来源会话判定 → 403 断言失败；去掉唤醒合并 → 单封断言失败），记录在提交说明。
- 依赖: T3（可与 T4–T6 并行）。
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
| 用户结果 1（建组、链接、续期） | T1、T3、T4、T5 | T1 单测、T4 CLI 用例、T5 页面测试 |
| 用户结果 2（客户端与 curl 接入） | T3、T4 | T4 真实分发用例、T7 |
| 用户结果 3（唤醒提醒、读取、回复）/ N1、N2、D13 | T1、T2、T3、T4 | T2 测试、T7 唤醒合并与 64 KB 用例 |
| 用户结果 4（web 两侧） | T3（访客页）、T5 | T5 页面测试、T8 |
| 用户结果 5（无额外能力）/ S1、R2、N3、D14 | T3 | T3 回归测试、T7 job 凭据用例 |
| C2 / D9 ceiling | T2 | sessionrelay 回归 |
| C4 撤销与到期 | T1、T3 | T1 等待者测试、T7 410 用例 |
| S2 提示注入 / R5 标签族 | T2、T5、T6 | T2 转义测试、T5 建组提示 |
| R1 退信与显示地址 | T2 | T2 测试 |
| R3 配额与留存 | T1 | T1 单测 |
| R4 / D15 不用 pushhub | T3 | `/v1/ws` 隔离测试 |
| D8 / G033 | T4、T6 | AGENTS.md 更新 |
| D12 续期 | T1、T4、T5 | T1 单测、T5 测试 |

## 完成 Gate 与剩余工作

- 波次末：W1 后 `go vet ./...` 与 `go test -count=1 ./internal/httpapi/ ./internal/guest/... ./internal/mail/ ./internal/jobstore/ ./internal/sessionrelay/`；W2 后 web `vitest` + `vue-tsc`。
- 合并后：`gofer wf run --template gofer-verify -p my-tools-dev --var commit=<sha8>` 全绿。
- 剩余：安装、T8、push / 发版按人工 Gate 2 另行授权；图片附件、闲置自动关闭等设计非目标记为后续 issue。
