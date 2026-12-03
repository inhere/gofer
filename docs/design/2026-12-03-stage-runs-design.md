# 流程轮次与结构化时间线设计

- issue：gofer-adsa
- 日期：2026-12-03
- 批次：第 30 批

## 1. 问题

流程挂在工作项上，`work_stages` 以 `work_item_id` 为主键。一个工作项的流程结束（done / dropped）后再开，`StartWorkStage` 用 `INSERT OR REPLACE` 整行覆盖，于是：

1. **旧流程消失**：`/flows` 的「已完成 / 已放弃」里查不到，`doing_done_sha`、模板、开始 / 结束时间都没了。
2. **时间线混在一起**：`History` 读工作项全部 `stage` 日志行，两轮的换步、退回、派发交错显示。
3. **关联分不清轮次**：
   - job 链接（review 与 B2 派发的 design / plan / doing）只靠 `created_at >= step_entered_at` 粗分；
   - 计划链接没有轮次：第二轮的 plan / doing 门禁会直接被第一轮已完成的计划满足；
   - `stage_review_rounds` 主键 `(work_item_id, round)`，第二轮从 round 1 开始会撞上第一轮的记录。
4. **旧卡片可能作用到新一轮**：指纹是 `s<step>.r<rev>`，新一轮 `rev` 从 0 重来，第一轮第 0 步 rev 0 时的卡片（「等我」、web 详情）在第二轮的同一位置会被当作有效。
5. **时间线靠解析文本**：事件是 `work_journal` 里带前缀的文本行（`stage step:`、`stage dispatch:` …），`internal/stage/history.go` 用正则拆字段。能用，但加字段、做统计都要改正则，旧行与新行格式靠约定维持。

## 2. 决定

1. **轮次（run）是流程的一次完整运行**：工作项上第 n 次 `stage start` 是第 n 轮。同一时刻最多一轮进行中（不变）。
2. **`work_stages` 仍只放当前轮**（主键不变，现有查询与接口全部照旧），加一列 `run`；结束的轮次在重开时整行归档到新表 `work_stage_runs`。
3. **与轮次相关的事实都记轮次号**：日志行、job / 计划链接、评审轮次。门禁只看本轮的计划与派发；文档链接仍是工作项级事实（第二轮可以沿用设计稿，评审会强制重新评审，见 §5）。
4. **指纹带轮次**：`r<run>.s<step>.r<rev>`，旧轮卡片一律 stale。
5. **时间线事件结构化**：新写的 `stage` 日志行带一份结构化数据（JSON 列），`History` 优先读它，旧行回退到现有的文本解析——旧库不迁移数据。

## 3. 存储

### 3.1 表与列（全部 additive，迁移里 ALTER / CREATE，G057：基础 schema 不引用新列）

| 表 | 变更 |
|---|---|
| `work_stages` | `run INTEGER NOT NULL DEFAULT 1` |
| `work_stage_runs`（新） | 与 `work_stages` 同列 + `run`，主键 `(work_item_id, run)`；归档的结束轮次 |
| `work_journal` | `stage_run INTEGER NOT NULL DEFAULT 0`（非流程行为 0）；`data TEXT NOT NULL DEFAULT ''`（结构化事件 JSON） |
| `work_links` | `stage_run INTEGER NOT NULL DEFAULT 0`（建链接时工作项有进行中的流程就记当前轮，否则 0） |
| `stage_review_rounds` | `run INTEGER NOT NULL DEFAULT 1`；`round` 改为**工作项内单调递增**（第二轮接着上一轮的编号），主键不变，避免重建表；「本轮第几次评审」按 `run` 过滤后计数 |

旧数据：`run` 缺省 1、`stage_run` 缺省 0（读的时候 0 视为「第 1 轮或无轮次」，见 §3.3）。

### 3.2 开新一轮

`StartWorkStage`（同一事务）：

- 上一轮仍进行中 → `ErrStageActive`（不变）；
- 上一轮已结束 → 把该行插入 `work_stage_runs`，新行 `run = 上一轮 + 1`、`rev` 接着上一轮的 rev 继续递增（双保险，配合 §4 的指纹）；
- 没有上一轮 → `run = 1`。

删除工作项（`work_delete.go`）同时删 `work_stage_runs` 的行。

### 3.3 读

- 当前轮：`GetWorkStage` 不变。
- 历史轮：`ListWorkStageRuns(id)`（归档轮 + 当前轮，按 run 升序）。
- 流程列表 `ListStageRows`：`status` 为 `done` / `dropped` / `all` 时**并上** `work_stage_runs` 的行，每行带 `run`；行 id 仍是工作项 id，`/flows/:id?run=n` 打开指定轮。总数 `total` 同口径。进行中（`open`）只看 `work_stages`，不变。
- 旧数据兼容：`stage_run = 0` 的日志 / 链接，在工作项只有 1 轮时归第 1 轮；有多轮时（只可能出现在本版本之后）0 只会是非流程行。

## 4. 指纹

`Fingerprint(ws) = "r<run>.s<step>.r<rev>"`。所有带 `expect` 的写接口（approve / done / back / drop / finish / dispatch、「等我」卡片）照旧比对整串；web 与 CLI 只透传，不解析。旧格式的 `expect`（没有 `r<run>.` 前缀）一律视为 stale（G032：不留兼容分支，卡片刷新即可）。

## 5. 门禁的轮次口径

| 步 | 现在 | 改为 |
|---|---|---|
| design | 文档链接（工作项级）+ 已提交 + 开头写 issue | 不变：设计稿是工作项的事实，第二轮可沿用或改写 |
| review | role=review 的 job 链接，`created_at >= step_entered_at` | 加 `stage_run = 当前轮`；评审轮数按本轮计 |
| plan | 任一计划链接有 todo；计划稿链接 | 计划链接只认 `stage_run = 当前轮` 的（第二轮要新建或重新关联计划）；计划稿同 design 不变 |
| doing | 所有计划链接的 todo 都完成 | 只看本轮的计划链接 |
| verify | `doing_done_sha` 之后的验证运行 | 不变（`doing_done_sha` 本来就是行内、按轮） |

重新关联同一个计划（`work link --plan` 已存在）时更新其 `stage_run` 为当前轮（主键冲突时 UPDATE），这样第二轮可以显式沿用旧计划。

`plan_flow.go`（计划 ↔ 流程的反查）与一期的 `StagePlans` 取「最近关联的那个」改为优先当前轮。

## 6. 结构化时间线

### 6.1 写

`AppendStageJournal` 增加结构化参数：`StageEvent{Kind, Step, From, To, Reason, OK, Missing, Job, Session, Level, Template}`（字段按需，`omitempty`），序列化进 `work_journal.data`；`text` 仍写现在的可读文本（人与 agent 读日志不受影响）。所有现有写点（`service.go` 的 start / advance / back / blocked / drop / approve / finish / level、`gateJournal`、`dispatch.go`、`selfverify.go`、`action.go` 的 would）改为同时给出事件；事件种类与 `history.go` 现有 `kind` 一一对应，不新增种类。

### 6.2 读

`History(id, run)`：取 `stage_run = run` 的行（旧行按 §3.3 归属），每行有 `data` 就解码，没有就走现有 `ParseHistoryLine`。HTTP：`GET /v1/work-items/{id}/stage/history?run=`（缺省当前轮）。响应结构不变，加顶层 `run` 与 `runs`（该工作项共几轮）。

## 7. 接口与前端

- `GET /v1/work-items/stages`：每行加 `run`；`done` / `dropped` / `all` 包含归档轮。
- `GET /v1/work-items/{id}/stage?run=`：缺省当前轮；指定历史轮时返回归档行的视图（无门禁、无操作）。
- `GET /v1/work-items/{id}/stage/history?run=`：见 §6.2。
- CLI：`gofer stage status <id> [--run n]`、`gofer stage ls` 已结束的显示轮次；`gofer stage start` 在已有结束轮次的工作项上开新一轮时提示「第 n 轮」。
- web：`/flows` 列表行显示「第 n 轮」（只在 n > 1 时）；详情页标题旁轮次切换（只读查看历史轮，操作只在当前轮）；时间线按所选轮。
- 文档：`docs/reference/http-api.md`、`skills/gofer-usage/references/stage.md` 与 `web-console.md`（重开流程是新一轮、旧轮可查、第二轮要重新关联计划）。

## 8. 验收

- 同一工作项：开 → 完成 → 再开，`/flows?status=done` 能找到第 1 轮且详情 / 时间线只含第 1 轮；第 2 轮时间线只含第 2 轮；
- 第 2 轮的 plan / doing 门禁不被第 1 轮的计划满足；重新关联同一计划后满足；
- 第 2 轮 review 需要新的评审（第 1 轮的评审 job 不计），评审轮数按本轮计；批注挂到新的 round 编号；
- 第 1 轮的指纹在第 2 轮任何写接口上都是 409 stale；
- 旧库升级（`TestOpenUpgradesPreviousReleaseSchema` 加 v0.229.0 结构样本后通过）；旧库里的单轮流程历史照常显示（文本解析回退）；
- 新写的每类事件 `data` 可解码，与文本解析结果一致（同一事件两条路径对比测试）；
- 删除工作项清掉归档轮；
- httpapi 全包、stage / jobstore 全包、web `vue-tsc` + `vitest` 通过。

## 9. 不做

- 从中间某步开新一轮（`start --at <step>`）：先观察第二轮从头走（设计步沿用旧稿时可很快通过）是否够用；
- 把非流程的工作日志也结构化；
- 轮次之间的对比视图。

## 10. 实施拆分（建议）

| 项 | 内容 | 执行方 |
|---|---|---|
| S1 | 存储：§3 全部、指纹 §4、门禁口径 §5、结构化事件写读 §6、HTTP 与 CLI §7 的后端部分、结构样本与升级测试 | sonnet（库表与门禁判定） |
| S2 | web：列表轮次、详情轮次切换与只读历史轮、时间线按轮 | suga（依赖 S1） |
| T | 前几批小尾巴：上游交接预跑、leader 启用提示在 `wake_on: exceptions` 下的文案、数字键只移焦点的测试、`gofer-zimu` 慢日志观察 | 主会话 + suga |
| R | 验收合并、全量 gofer-verify（不发版） | 主会话 |
