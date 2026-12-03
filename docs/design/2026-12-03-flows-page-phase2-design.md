# 「流程」二期设计：web 新建流程、每步「交给 agent」

- issue：gofer-elg4
- 日期：2026-12-03
- 前置：一期 [2026-12-03-flows-page-design.md](2026-12-03-flows-page-design.md)（gofer-9xoy，v0.229.0）
- 目标：一个功能从开流程到收尾，全程能在 web 上推进——不需要先在终端里 `gofer stage start`，每步不需要人自己写任务书

## 1. 现状与缺口

- 开流程只能用 CLI / 会话里的 `gofer stage start <issue>`；web 的「流程」空状态只给出命令。
- 每步的活要人去找会话或手写任务书派 job；门禁缺什么（`gofer stage done` 的 missing）只有 agent 看得到原话，人要翻译成任务书。
- 现成的零件：
  - 开流程：`POST /v1/work-items/stage {issue, template?, project?, title?, repo?}` 与 `POST /v1/work-items/{id}/stage`（已有工作项）；
  - 建 issue：`POST /v1/tracker/repos/{tracker_id}/issues`；
  - 派活：`POST /v1/jobs`（`job.submit`）、`POST /v1/workflows`（verify 模板）、`POST /v1/plans/{id}/run`；交给已有会话：工作项分派（`POST /v1/work-items/{id}/dispatch`，to=session，含推荐会话 `dispatch-targets`）；
  - 门禁事实：design / plan 看文档链接与提交；review 看 role=review 的 job 链接 `result_decision`；doing 看计划 todo；verify 看 doing 结束后的验证运行。

## 2. 决定

1. **新建流程**做成 `/flows` 页右上角「新建流程」对话框，三种来源：新建 issue / 选已有 issue / 已有工作项。
2. **任务书在服务端生成**（`internal/stage`，按步 + 当前门禁缺项），web、CLI、会话三处共用一份措辞：`GET /v1/work-items/{id}/stage/brief`。
3. **「交给 agent」只动作「派活」，不动作「推进」**：派出的 job / 会话按任务书干活，最后自己调 `gofer stage done`（门禁照旧只看事实）。批准、完成、放弃仍只有人能做，派活不绕过它们。
4. 每步给的按钮按步的性质不同（§4），不是每步都派 agent：verify 直接跑验证模板，doing 有计划时直接派发计划。
5. 派出的 job 链到工作项（job 链接，role = 步名），流程详情能看到「这一步正在跑的 job」，同一步有未结束的派发时默认拒绝重复派（可显式「再派一个」）。

## 3. 新建流程

### 3.1 对话框（`/flows` →「新建流程」）

| 字段 | 说明 |
|---|---|
| 来源 | 新建 issue（默认）/ 选已有 issue（搜索框，`GET /v1/tracker/issues?q=`）/ 已有工作项（搜索） |
| 项目 | 必填；`ProjectFilter` 同款选择器，只列调用方范围内的项目 |
| 仓库子目录 | 可选（多仓库项目）；对应 `repo` |
| issue 仓库 | 新建 issue 时选 tracker 仓库（复用分派对话框的 `issueRepos` 过滤） |
| 标题 / 描述 | 新建 issue 时必填标题；描述可选 |
| 模板 | `feature`（默认）/ `small` |
| 开始后 | 「停在第一步」（默认）/「立即交给 agent」（直接打开 §5 的派活对话框） |

提交顺序：新建 issue（如需）→ `POST /v1/work-items/stage`（或带工作项 id 的那个）→ 跳到 `/flows/:id`。中途失败时：issue 已建而流程没开的，提示「issue 已建好：<id>，可重试开流程」，重试走「选已有 issue」，不重复建 issue。

### 3.2 后端

不新增接口：`POST /v1/work-items/stage` 已支持 `project` / `title` / `template` / `repo`，返回的 View 带 `work_item_id`。权限沿用：建 issue 走 tracker 路由的范围判定，开流程走现有声明。

## 4. 每步的动作

| 步 | 主按钮 | 做什么 | 门禁怎么过 |
|---|---|---|---|
| design | 交给 agent 写设计稿 | 派 job（或交给会话），任务书 = 设计稿任务书 | agent 提交设计稿、`gofer work link --doc --role design`、`gofer stage done` |
| review | 派评审 job / 批准 | 派一个只读评审 job，任务书要求按结构化结果回报 `decision=pass|fail` 并写出问题；派出时自动以 role=review 链到工作项 | 评审 job `pass` 即过；人随时可批准（现有按钮） |
| plan | 交给 agent 拆计划 | 派 job，任务书 = 建 gofer plan + todo、写计划文档（模板要求时）、链接、`stage done` | 现有 plan 门禁 |
| doing | 有计划：派发计划；无计划（small）：交给 agent 实现 | 有计划时调 `POST /v1/plans/{id}/run`（不另造派发）；无计划时派 job，任务书 = 实现 + 自测 + 提交 + `stage done` | 现有 doing 门禁 |
| verify | 运行验证 | `POST /v1/workflows` 跑项目的验证模板（参数取 `verify_cmd_source` / 代码仓库，与门禁看的口径一致） | 现有 verify 门禁 |
| done | 无 | — | — |

退回（back）后再进入某步，按钮照常出现，任务书里带上退回原因与评审批注（§6.2）。

## 5. 「交给 agent」对话框

新组件 `StageDispatchDialog.vue`（不复用收集箱的 `WorkDispatchDialog`：那里的六种去向与流程无关；只复用其中的会话推荐行 `targetRows` 与权限判断）。

- **去向**：
  - 新 job（默认）：agent、模型（可选）、runner（默认项目默认）、超时；design / plan / review 不开 worktree（文档要提交在当前分支上，门禁按当前分支判定）；small 流程的 doing 默认开 worktree，可关。
  - 交给会话：推荐会话（`dispatch-targets`）+ 会话选择器；发过去的是同一份任务书作为一轮消息，并把会话挂到工作项（现有 `AttachWorkSession`）。
- **任务书预览**：打开时取 `GET /stage/brief?step=`，文本框可编辑；底下一行「补充说明」追加在末尾。提交的是编辑后的全文。
- **重复派发**：该步已有未结束的派发 job 时，显示「已有 job <id> 在做这一步」+「打开」；勾选「再派一个」才可提交（服务端同样校验，见 §6.3）。
- 提交后对话框关闭，流程详情的该步区块出现「进行中：job <id>（agent，开始于…）」，时间线多一条「派发」。

## 6. 后端

### 6.1 任务书 `GET /v1/work-items/{id}/stage/brief?step=<step>`

- `step` 缺省 = 当前步；只允许当前步（非当前步 409，避免给过期步骤派活）。
- 生成在 `internal/stage/brief.go`：按步取 i18n 模板（`internal/i18n/lang/*/stage.ini` 新增 `stage.brief.<step>` 段），填入：工作项标题、issue id 与标题、项目与仓库子目录、模板名、当前门禁缺项（`Gate.Missing` 原文）、已链接的文档 / 计划、上一轮退回原因与评审批注摘要（有则带）、收尾要求（`gofer stage done <id>`；需要人时说明停在哪）。
- 措辞按 G046 写成任意项目可用：不写本仓库约定（验证命令、设计稿命名规则等由项目 rule 记忆提供，任务书只说「按项目约定」）。
- 响应：`{step, text, gate: {...}, expect}`——`expect` 是流程指纹，派发时带回，流程已变就拒绝（沿用一期的 `isStaleCard` 机制）。
- 路由声明：`{user: Public(), jobCred: "GET /v1/work-items/*/stage/brief", scope: Resource("work_item")}`（会话里的 agent 也能取，CLI 加 `gofer stage brief [<id>]` 打印同一份）。

### 6.2 派发 `POST /v1/work-items/{id}/stage/dispatch`

请求：

```json
{"step": "design", "expect": "<指纹>", "text": "<编辑后的任务书>",
 "to": "job" | "session",
 "job": {"agent": "...", "model": "...", "runner": "...", "timeout_sec": 0, "worktree": false},
 "session_id": "...", "again": false}
```

- 校验：流程在 `step` 上且指纹一致（否则 409 stale）；`step` 是 agent 步（design / plan / doing，review 走评审 job，见下）；`again=false` 时该步无未结束的派发 job。
- `to=job`：按现有提交路径提交（`job.Service.Submit`，项目 = 流程的项目，cwd = 流程的仓库子目录），提交者是调用方本人（审计、收件箱口径与手工提交一致）；成功后加 job 链接 role = 步名，写工作项日志 `stage dispatch: <step> job <id> by <who>`。
- `to=session`：走现有工作项分派的会话投递（同一份投递与离线排队语义），挂会话，写日志 `stage dispatch: <step> session <sid>`。
- review：同一个接口，`step=review`，只允许 `to=job`，job 链接 role = review（门禁现有口径），任务书要求回报结构化结果。
- 权限：`InHandler(permDeny, authz.PermJobSubmit)` + `Resource("work_item")`；`to=session` 额外判 `PermSessionReplyOthers`（会话不是自己的时）。不新增权限；改 `authz_routes.go` 并重新生成 `permissions.md`（G056），跑 httpapi 全包。
- 不开 jobCred：job 里的 agent 不能再派 agent（避免自我递归）；agent 要的话用 `gofer job run` 走它自己的提交权限。

### 6.3 存储

- `work_links` 的 job 链接 role 现只允许 `""` / `review`：扩展为也允许步名 `design` / `plan` / `doing`（additive，`stage_store.go` 的校验一处改）。
- 「该步未结束的派发」= 该步 role 的 job 链接里，`created_at >= step_entered_at` 且 job 未到终态的。
- 时间线：`stage dispatch:` 前缀加入 `journalprefix.go`，`History` 解析为 `kind: "dispatch"`（`step`、`job` / `session`、`by`）。

### 6.4 verify 与 doing 的直接动作

- verify「运行验证」：web 调现有 `POST /v1/workflows`，参数从 `GET /stage/brief?step=verify` 的响应里取（服务端给出 `workflow: {template, vars}`，与门禁计数口径同源，前端不拼参数）。
- doing「派发计划」：web 调现有 `POST /v1/plans/{id}/run`；多个关联计划时列出来逐个派。

## 7. 前端改动

- `views/Flows.vue`：右上角「新建流程」→ `components/FlowCreateDialog.vue`；空状态的命令说明改成按钮（命令留作次要说明）。
- `views/FlowDetail.vue`：当前步区块加主按钮（§4），以及「进行中的派发」小卡（job 状态实时刷新沿用 job 话题）；时间线渲染 `dispatch` 事件。
- `components/StageDispatchDialog.vue`：§5。
- `api/stage.ts`：`getStageBrief`、`dispatchStage`、`createFlow`（组合建 issue + 开流程）。
- 工作项抽屉的流程块不加这些按钮（保持一期的「打开流程」链接）。

## 8. 验收

- 从 `/flows`「新建流程」三种来源都能开出流程，失败时不重复建 issue；
- design / plan / small-doing 一键派 job，job 带链接与日志，流程详情显示进行中；重复派被拦，勾「再派一个」放行；流程变了（另一处推进 / 退回）后用旧指纹派发 409；
- review 派出的评审 job 回报 pass 后门禁通过；回报 fail 时显示其结论，人仍可批准；
- verify「运行验证」跑出的运行被 verify 门禁计入（同一提交、同一模板与参数）；
- 任务书：每步一个用例断言包含门禁缺项与收尾命令；退回后再派的任务书带退回原因与批注；中英文两份；
- 路由声明与 `permissions.md` 同步，httpapi 全包通过；无 `job.submit` 的调用方看不到派活按钮、接口 403；
- web：`vue-tsc` 与 `vitest` 通过，新组件有测试（来源切换、重复派发提示、任务书编辑后提交的是编辑后文本、stale 处理）；
- G045：`skills/gofer-usage/references/stage.md`、`web-console.md` 写明新建流程与派活；`docs/reference/http-api.md` 写两个新接口；CLI `gofer stage brief` 写进 `stage.md`。

## 9. 不做（二期）

- 自动推进（派出的 job 结束后自动 `stage done` 或自动派下一步）：留给常驻会话 / 自主推进那条线（gofer-0py5、`leader.wake_on`），二期只做人点按钮；
- 流程模板编辑、自定义步骤；
- 任务书模板按项目覆盖（先观察默认措辞够不够用）。

## 10. 实施拆分（建议）

| 项 | 内容 | 执行方 |
|---|---|---|
| B1 | `internal/stage/brief.go` + i18n + `GET /stage/brief` + CLI `stage brief` | suga |
| B2 | `POST /stage/dispatch`、链接 role 扩展、`stage dispatch:` 日志与时间线、authz 声明 | sonnet（权限与重复派发判定） |
| W1 | `FlowCreateDialog` + `/flows` 入口 | suga |
| W2 | `StageDispatchDialog` + 详情页按钮 / 进行中卡 / 时间线 dispatch | suga（依赖 B1、B2） |
| R | 验收、全量 verify | 我 |
