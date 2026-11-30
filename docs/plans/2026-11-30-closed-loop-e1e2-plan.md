# 闭环主干 E1 + E2 实施计划（外部线程与调度、PR 跟到合并）

> issue：gofer-eeod
> 设计：`docs/design/2026-11-30-closed-loop-backbone-design.md` 0.2（Q1–Q6 用户 2026-11-30 定：全部按推荐）
> 状态：**已批准**（用户 2026-11-30：「计划批准，按推荐，D2 只做模拟测试」）

## 0. 计划级决定（2026-11-30 已定：D1、D3 按推荐，D2 只做模拟测试）

1. **D1 分两次发版**：推荐 E1（线程与调度、触发接线）先发，跑几天后再发 E2（PR 跟到合并）。备选：E1 + E2 一起发（少一次发版，但两块新机制同时上线，出问题难分辨）。
2. **D2 E2 的真实验收用什么 PR**：推荐**自动化测试用假平台服务（httptest 模拟 GitHub REST）全覆盖**，真实环境只在一个你指定的私有沙箱仓库上开一个 PR 走一遍（开 PR、CI 失败唤醒、合并后待办完成）。备选：只做假平台测试，不碰真实仓库。
3. **D3 承接方先支持哪几种**：推荐 E1 只做 `job`（现状语义）、`seat`、`session` 三种；`team` 承接放 E4（设计已列）。

固定做法（沿用前几批）：核心改动给 sonnet，其余给 suga（opencode-go / command-code 交替）；每个任务一个 worktree，审查后 `--no-ff` 合入；schema 只做追加迁移（G057），发版后补 `schema-v*.sql`；新路由按 G056 声明与登记权限，跑 `go generate ./internal/httpapi/...` 与 httpapi 全包；**没配 `thread:` / `pr_follow:` 的部署行为不变**是每个任务的硬门槛。

## 1. 现状要点（2026-11-30 代码，详见设计 §2）

- 触发：`internal/trigger/trigger.go` 每个事件组一个 `JobRequest`（`Channel: trigger`、`OriginCaller: owner`）；IM 信封有 `ConversationID`（`im.go`），不持久化。
- 工作项：`work_links.kind ∈ issue/plan/todo/job/doc`（`jobstore/work.go`），无外部引用列。
- job 终态钩子：`job.Service.OnTerminal`（`internal/job/onterminal.go`，终态落库后在独立 goroutine 调用）——线程调度「在途结束」的接入点。
- 会话输入：`SaySession` 只在 `awaiting_input` 时收，忙时 `ErrSessionTurnBusy`。
- 交付：`internal/delivery/provider.go` 能开 PR / 查已开 PR（GitHub / GitLab / Gitea REST），没有查 PR 状态、check-runs、评审的函数；`gofer/wait-ci` 步骤（`step.go`）有 check-runs 轮询实现可复用。
- 待办 `complete_on=merge`：认交付 `merged` 或 `worktree merge`（`internal/job/todo_completion.go`），push / pr 模式停 `awaiting_merge`（`internal/today/awaiting_merge.go`）。

## 2. 任务

| # | 内容 | 执行方 | 依赖 | 期 |
|---|---|---|---|---|
| T1 | **存储**：`threads`（`(source, external_key)` 唯一）、`thread_events`（`(thread_id, seq)`，`pending/dispatched/done/dropped`）两张表与 jobstore API（建 / 命中线程、入队、原子认领「本线程无在途时取全部 pending 成一批」、标记完成、按 owner / 状态列出）；工作项新增 link kind `thread`、`pr`；表分类守护测试登记 | sonnet | — | E1 |
| T2 | **调度器** `internal/thread`（编排层，G022：jobstore 之上、job 经接口注入）：合批窗口、单在途、运行中入队与结束后合批重放、冷却、每日上限（超限出「等我」卡、事件保留 pending）；派送适配：`job`（沿用触发模板与变量）、`session` / `seat`（等输入时 `SaySession`，否则等本轮结束）；在途结束信号：`OnTerminal` + 会话回合结束；serve 启动扫描恢复；承接方失效降级为 job 并在 journal 留痕；外部内容加来源标注 | sonnet | T1 | E1 |
| T3 | **触发接线与配置**：`server.triggers[].thread`（`key` 模板、`owner`、`idle_close_hours`、`merge_window_sec`、`cooldown_sec`、`max_dispatch_per_day`）与校验、字段策略（触发本就只在文件）；有 `thread:` 的触发事件改走线程（建线程 + 工作项 + link），没有的完全不变；`GET /v1/threads`、`GET /v1/threads/{id}`（含事件）与权限 `thread.read` / `thread.manage`（G056 登记、`go generate`） | sonnet | T1、T2 | E1 |
| T4 | **CLI / web / 文档（E1）**：`gofer thread ls|show`；工作项详情显示线程与事件流；skill references（触发、工作项）、`docs/reference/http-api.md`、`config/gofer.example.yaml` 的 `thread:` 示例、CHANGELOG | suga（oc-go） | T3 | E1 |
| T5 | **E1 验收与发版**（我）：verify；真实环境用 generic 触发（本机 curl）验：同线程 20 秒内三条 → 一次派送；派送中再来两条 → 结束后一批重放；承接方为 seat 时送进会话；server 重启不丢 pending；没配 `thread:` 的触发行为不变 | 我 | T1–T4 | E1 |
| T6 | **PR 绑定**：交付 `pr` 模式成功后建 `source=delivery` 线程（键为 PR 坐标）、挂 `pr` link，承接方取该 job 的会话（无则 job）；`gofer work link <工作项> --pr <url>` 与 job 自报结果里的 `pr_url` 也能绑定 | sonnet | E1 | E2 |
| T7 | **PR 轮询与事件**：provider 增加查 PR 状态 / check-runs / 评审与评论（GitHub 必做，GitLab / Gitea 同口径能做就做、做不了在文档写明）、ETag 与 since 游标、按状态指纹去重；事件 `ci_failed`（失败 check 名 + 日志尾 4KB，每 PR 自动唤醒上限 3、超限出卡）、`review`（可信评审人：缺省仓库有写权限的人，`pr_follow.trusted_reviewers` 覆盖）、`merged`（交付结果改 `merged` 并记合并提交 → 现有 `complete_on=merge` 完成待办、清 `awaiting_merge` 卡、线程关闭）、`closed`（出卡）；webhook 命中同一 PR 线程时入队、轮询兜底；配额不足降频并进运行健康 | sonnet | T6 | E2 |
| T8 | **CLI / web / 文档（E2）**：工作项详情显示 PR 状态与最近事件；「今天」卡（PR 被关、唤醒超限）；`pr_follow:` 配置示例与 skill references、http-api、CHANGELOG | suga（cmdc） | T7 | E2 |
| T9 | **E2 验收与发版**（我）：假平台（httptest 模拟 GitHub REST）全流程自动化测试；按 D2 不碰真实仓库 | 我 | T6–T8 | E2 |

## 3. 每个任务的共同验收

- 没配 `thread:` / `pr_follow:` 时，触发、交付、待办完成的既有测试断言一条不改且全过。
- 状态全部落库，重启测试覆盖（G051 停组件顺序、G052 计时用 `testutil/wait`）。
- 反向验证：去掉核心判定（单在途、合批、去重、合并检测）各一次，对应新用例失败。
- 用户可见变化写 CHANGELOG「[未发布]」；配置与命令按 G045 同步 skill references。

## 4. 风险与应对

- **调度与会话回合的竞态**（会话刚结束一轮、事件同时到达）：在途判定与认领在同一事务里做，T2 必须有并发测试（`-race`）。
- **PR 轮询打满 API 配额**：只查 `open` 线程、ETag 条件请求、间隔可配；T7 有配额耗尽的降频测试。
- **外部内容注入**：外部正文进 agent 输入前统一加来源标注，T2 有用例断言标注存在。
