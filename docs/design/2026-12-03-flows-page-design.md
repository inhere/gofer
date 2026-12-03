# 「流程」独立页（一期）设计

- issue：gofer-9xoy
- 日期：2026-12-03
- 范围：一期——流程列表（含已结束）、整页详情、时间线；二期（web 新建流程、每步「交给 agent」）另写设计稿

## 1. 问题

流程（stage：design → review → plan → doing → verify → done）挂在工作项上，web 上只有两处：

- 工作项页的「流程」视图（`web/src/views/Work.vue` 的 `view === 'flow'`，按当前步分列），只列进行中的（`ListOpenWorkStages` 只取 `active` / `blocked`）；
- 工作项抽屉里的一块（`components/WorkStage.vue`：步骤条、门禁、推进 / 退回 / 批准 / 完成 / 放弃）。

于是：开了流程后在工作项里很难一眼找到；进度看不全（设计稿、评审批注、计划、验证运行散在各处）；完成或放弃后在 web 上无处可查。对比「计划」：有独立列表和整页详情，一眼能找到、能看全。

数据其实都在：`work_stages` 结束后行仍保留（`status` = `done` / `dropped`）；每次换步、批准、退回、卡住、放弃、门禁结果都写进工作项日志（`work_journal`，kind `stage`，文本前缀 `stage step:` / `stage approve:` / `stage back:` / `stage blocked` / `stage dropped` 等，`internal/stage/report.go` 的 `transitionOf` 已在按前缀读）；计划与流程的关联在 `work_links`（`internal/jobstore/plan_flow.go`）。

## 2. 决定

- 「流程」做成侧栏一级入口，与「计划」并列（名称定为「流程」，与 CLI `stage` 对应）。
- 数据模型不拆：流程仍是工作项的一部分，`work_item_id` 就是流程 id。
- 工作项页的「流程」视图保留（按步分列的看板），列表 / 详情 / 历史在新页面；工作项抽屉的流程块缩成一条简版步骤条 +「打开流程」链接（操作按钮保留在抽屉里不动，避免一期改动面过大）。
- 计划详情里已显示所属流程（`PlanWorkItem`）的地方，链到 `/flows/:id`。

## 3. 后端（一期新增 / 扩展）

### 3.1 `GET /v1/work-items/stages` 扩展

现有：`?project=`，返回进行中的流程（不带 gate）。扩展为（全部可选，缺省 = 现有行为，旧调用方不受影响）：

| 参数 | 含义 |
|---|---|
| `status` | `open`（默认，active + blocked）/ `done` / `dropped` / `all` |
| `q` | 按工作项标题子串（不区分大小写） |
| `limit` / `offset` | 分页；未给 `limit` 时 `open` 不分页（现有行为），其余默认 50，上限 200 |

每项在现有 `WorkStageView` 字段外增加：

- `title`：工作项标题；
- `finished_at`：结束时间（`done` / `dropped` 时取最后一次结束写入的时间；进行中没有）；
- `created_at`：流程开始时间；
- `plan`：关联计划摘要 `{id, title, status, done, total}`（没有关联计划时没有；有多个取最近关联的那个，口径与 `plan_flow.go` 一致）；
- `waiting`：该流程当前在「等我」里的卡片种类（`review` / `needs_human` / `verify_failed` / `feedback` / `orphan`，来自 `stage.Service.Waiting` 的同一次推导；不在等人时没有）。

响应增加 `total`（符合筛选的总条数，分页用）。权限与项目范围过滤沿用现有路由声明（`Public()` + `Filter()`），不新增权限。

### 3.2 `GET /v1/work-items/{id}/stage/history`（新）

返回流程的时间线，按时间正序：

```json
{"work_item_id": "...", "events": [
  {"at": 1796000000, "kind": "step", "from": "design", "to": "review", "by": "agent:<session>", "text": "原文"},
  {"at": ..., "kind": "back", "from": "review", "to": "design", "by": "human", "reason": "..."},
  {"at": ..., "kind": "approve", "step": "review", "by": "human"},
  {"at": ..., "kind": "gate", "step": "verify", "ok": false, "text": "缺什么"},
  {"at": ..., "kind": "blocked", "step": "doing", "reason": "..."},
  {"at": ..., "kind": "dropped" | "finished" | "level" | "doc_linked" | "feedback" | "other", ...}
]}
```

- 读该工作项 kind `stage`（以及 `stage_action`，归为 `other` 或单列 `would`）的日志行；解析放在 `internal/stage`（与 `transitionOf` 同处，一处定义前缀），jobstore 只取行。
- 解析不了的行归 `kind: "other"`，原文照给，不丢。
- 第一条是流程开始（`created_at`，`kind: "start"`）。
- 路由声明：`{user: Public(), scope: Resource("work_item")}`，与 `GET /v1/work-items/{id}/stage` 一致；按 G056 改 `authz_routes.go` 并重新生成 `docs/reference/permissions.md`。

### 3.3 不改的

推进 / 退回 / 批准 / 完成 / 放弃 / 级别等写接口不变（含指纹 `expect`）。

## 4. 前端

### 4.1 路由与导航

- `/flows`（列表）、`/flows/:id`（详情）；侧栏在「计划」旁加「流程」，徽标 = 当前在等我的流程数（列表接口 `waiting` 非空的计数，口径与「等我」一致）。
- 手机端：列表单列卡片，详情步骤条横向滚动，时间线放在主体下方。

### 4.2 列表 `/flows`

- 筛选 chip：进行中（默认）/ 等我 / 卡住 / 已完成 / 已放弃 / 全部，值进 URL；项目筛选沿用 `ProjectFilter`；标题搜索。
- 每行：标题、项目、仓库子目录（有时）、步骤进度条（已过 ✓、当前高亮、未到灰）、当前步停留时长（超时标记沿用工作项流程看板的 `overdue` 口径）、等我 / 卡住标签、计划进度 `done/total`（有关联计划时）、结束时间（已结束时）。
- 实时刷新沿用 `createLiveTopic('work', …)`。空状态说明如何开流程（`gofer stage start <issue>`，二期改成按钮）。

### 4.3 详情 `/flows/:id`

- 顶部：标题、项目、模板、状态；可点击的步骤条（点某步 = 主体切到该步的产物，默认当前步）。
- 主体（按步）：
  - design / review：关联文档（现有 `docs` 链接，进 DocReader 阅读与批注）、本轮批注 open/total、评审轮次；
  - plan / doing：关联计划摘要 + todo 列表（复用计划详情的小卡片或简表）、跳计划详情；
  - verify：检查命令（`verify_cmd_source`）、门禁缺项；
  - done：结束时间、`doing_done_sha`、结束原因（来自时间线）。
- 门禁与操作区：直接复用 `WorkStage.vue` 的门禁展示与操作按钮（推进 / 退回 / 批准 / 完成 / 放弃 / 级别），含指纹与 `isStaleCard` 处理；不复制一份逻辑。
- 时间线：`/stage/history` 的事件，桌面在右侧、手机在下方；每条：时间、谁、做了什么（换步 from→to、退回原因、门禁缺项…），`other` 显示原文。

### 4.4 其他入口改动

- 工作项抽屉：流程块上方加「打开流程」链接到 `/flows/:id`。
- 计划详情 / 计划列表里显示所属流程的地方：链到 `/flows/:id`。
- 「等我」里的流程卡：点标题进 `/flows/:id`（现在开工作项抽屉的保留为次级入口或替换，按实现时的最小改动定）。
- 工作项页「流程」看板的卡片：点开进 `/flows/:id`。

## 5. 验收

- 已结束的流程能在 `/flows?status=done` 找到并打开详情；
- 详情时间线覆盖开始、每次换步、退回（带原因）、批准、门禁失败、卡住、结束 / 放弃；
- 列表 `waiting` 与「等我」里的流程卡一一对应；
- 旧调用方（CLI、工作项页看板）不带新参数时行为不变；
- 路由声明与 `permissions.md` 同步，`TestEveryRouteIsDeclaredOrPending` / `TestAuthzReferenceIsUpToDate` 通过；
- web：`vue-tsc --noEmit` 与 `vitest run` 通过，新页面有组件测试（筛选、分页、时间线渲染、手机布局）；
- 用户可见变化同步 `skills/gofer-usage/references/`（web 入口）与 `docs/reference/http-api.md`（两个接口）。

## 6. 不做（一期）

web 新建流程、每步「交给 agent」、流程模板编辑、时间线以外的统计图。

## 7. 实施记录（第 28 批，2026-12-03）

- F1 后端（merge `Merge F1`）：`internal/jobstore/stage_list.go`、`internal/stage/flowlist.go`（`ListFlows`）、`internal/stage/history.go`（`History` / `ParseHistoryLine`）、`internal/stage/journalprefix.go`（日志前缀常量，`report.go` 共用）。顺带修复：不带 `project` 的流程列表此前不按调用方项目范围过滤。
- F2 前端（merge `Merge F2`）：`views/Flows.vue`、`views/FlowDetail.vue`、`components/FlowRow.vue`、`components/FlowTimeline.vue`、`utils/flows.ts`、`store/flowsBadge.ts`；详情页门禁与操作复用 `WorkStage.vue`。
- 与设计的差异：`finished_at` 取 `work_stages.updated_at`；`stage_action`（「会做」记录）不进时间线；`stage unblocked` / `remind` 等行以 `other` 原文显示。
