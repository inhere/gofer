<!-- template_id: plan; template_version: 1.3.1 -->
# 文本里的 @引用 渲染成跳转链接 实施计划

> 状态：Draft 0.1 / 待人工计划批准
> issue：gofer-r1ez；设计：[2026-12-09-web-at-references-design.md](../design/2026-12-09-web-at-references-design.md)（0.3 已批准；0.4 为用户要求的扩围：issue 详情页与「全部项目」，随本计划确认）
> 思考模式：RIGOROUS。核心目标：按设计交付 `@` 引用识别与跳转、todo 只读接口、issue 独立详情页与「全部项目」列表。scope freeze：只做设计「范围」与 0.4 一节；不改 `internal/refs`、存储与 CLI / MCP。review budget：一轮合并轴评审，无 `CORE_BLOCKING` 即停。

## 修订记录

| 版本 | 日期 | 作者 | 摘要 |
|---|---|---|---|
| 0.1 | 2026-12-09 | Claude | 初稿 |

> 仅语义变化递增版本；纯 identity/provenance/元数据纠正沿用原版本，并在 Git/进度记录中留痕。

## 目标与完成定义

1. 计划描述、todo 标题、issue 备注与评论（`DocLinkText`）以及所有 `MarkdownBlock` 内容里的 `@job-…`、`@plan-…`、`@wf-…`、`@todo-…`、`@dec-…`、`@w-<10hex>`、`@issue:…`、`@session:…`、`@memory:…` 渲染成链接；代码、已有链接里的不改；邮箱与 `w-docker-claude` 不误识别。
2. 点击经 `/ref/:type/:value(.*)` 跳到目标；todo 打开所属计划的 todo 抽屉；`@dec-` 到今天页并提示；找不到时显示「找不到」。
3. `GET /v1/todos/{todo_id}` 可用，权限与读 todo 评论一致，权限参考文档已重新生成。
4. `/issues/<id>` 独立详情页：可查看、编辑、评论；同 id 多仓库时让用户选；抽屉有「在新页面打开」。
5. issue 页仓库选择器有「全部项目」：跨仓库列表、多一列仓库、点行进详情页；该模式下新建与批量编辑置灰并说明。
6. web 单测、类型检查、httpapi 全包测试通过；浏览器冒烟按 T8 步骤完成；skill、http-api.md、CHANGELOG 同步。

## 范围、排除项与授权

- 范围：设计 0.3「范围」与 0.4「issue 详情页与全部项目」。
- 排除：设计「非目标」；工作项摘要；DOM 测试环境（gofer-zszn）。
- 授权：用户 2026-12-09 批准设计 0.3 并提出 0.4 扩围；本计划批准后由 suga 在主机 worktree 实施、本会话审核合并；本地提交为默认授权；push / 发版另需授权。
- `host_or_non_offline_action=NOT_APPLICABLE`

## 输入与批准证据

- 设计 0.3 批准原话：「批准 c0vi 0.3、r1ez 0.3，按建议」；0.4 扩围原话：「issue 的可以跳详情吗？issue 页面加一下 可以不选项目(全部项目), 再加个独立的 issues/<id> 详情页」（均 2026-12-09）。
- 评审：job-20261209-143325-2202e12b（rework）、job-20261209-143855-a64211ce（pass）。

## Capability Discovery

### Capability decisions

| capability_id | required_capability | searched_candidates | direct_reuse | thin_adapter_or_owner_extension | decision | proven_gap | duplication_and_lifecycle_risk |
|---|---|---|---|---|---|---|---|
| CAP-01 | 文本中的引用识别 | `internal/refs`（Go，服务端）、`utils/docPath.ts` 的 `findDocPaths` | 文法复用 `refs.go`，结构复用 `findDocPaths` | 新纯函数 `utils/refs.ts` | OWNER_EXTENSION | 前端无法调用 Go 实现 | 两端文法差异写进文档与测试 |
| CAP-02 | 跨仓库 issue 列表与按 id 查找 | `GET /v1/issues`、`GET /v1/issues/{id}` | 是 | web 加两个 client 函数 | DIRECT_REUSE | none | 无 |
| CAP-03 | issue 详情内容 | `IssueDrawer.vue` | 是：抽成 `IssueDetailBody.vue` 共用 | 原位拆分 | DIRECT_REUSE | none | 抽屉与页面同一组件，不复制 |
| CAP-04 | 按 id 取 todo 所属计划 | `jobstore.GetTodo`、`todoView` | 是 | 加一个读路由 | OWNER_EXTENSION | 无现成读接口 | 无 |

### New module candidates

| candidate_id | capability_id | proposed_module | searched_candidates | direct_reuse_gap | thin_adapter_or_owner_extension_gap | proven_gap | unique_owner_and_lifecycle | deletion_or_merge_handling |
|---|---|---|---|---|---|---|---|---|
| NONE | none | none | none | none | none | none | none | none |

### Rejected new tools

| rejected_candidate | capability_id | deletion_test_and_reason |
|---|---|---|
| 新增「解析引用」后端接口 | CAP-01 | 前端按类型直接拼目标地址即可，只有 todo 需查一次；删除后无功能缺失 |

## 前置检查与 fail-closed 条件

1. 工作区基线：Git root `inhere-tools/gofer`，分支 `main`，HEAD 以计划提交后为准；未跟踪 `package.json`、`package-lock.json` 不属本任务。
2. 实施在主机 worktree `.worktrees/r1ez`，分支 `feat/r1ez`；web 测试前临时 `mklink /J` 主 checkout 的 `web/node_modules`，用完 `rmdir`；Go 命令带 `GOWORK=off`。
3. fail-closed：发现需要改 `internal/refs`、存储或新增除 `GET /v1/todos/{todo_id}` 以外的接口即为 Semantic Amendment，停下回到计划 Gate。

## 波次与依赖

- 波次 1：T1（识别）→ T2、T3（两个渲染组件，可并行）。
- 波次 2：T4（服务端接口）→ T5（解析页与计划详情 `?todo=`）。
- 波次 3：T6（issue 详情页）→ T7（全部项目）。
- 波次 4：T8（文档与冒烟）。

## 任务

### T1 识别函数 refs.ts

- 文件: `web/src/utils/refs.ts`、`web/src/utils/refs.test.ts`
- 动作: `export interface RefMatch { start: number; end: number; type: RefType; value: string }`；`export function findRefs(text: string): RefMatch[]`；`export function refRoute(m: { type: RefType; value: string }): RouteLocationRaw`（`{ name: 'ref', params }`）。规则按设计「总体方案 1」与「省类型」表。
- 验证: `web/` 下 `npx vitest run src/utils/refs.test.ts`；用例：各类型、省类型、邮箱、`w-docker-claude`、`w-` + 10 位十六进制、结尾标点、括号 / `**` 包裹、值含 `/`、中文紧邻。
- 完成标准: 用例全过。
- 依赖: 无

### T2 DocLinkText 接入

- 文件: `web/src/components/DocLinkText.vue`、`web/src/components/DocLinkText.test.ts`
- 动作: 合并 `findDocPaths` 与 `findRefs` 结果排序（重叠取先开始、较长者）；引用片段 `RouterLink :to="refRoute(...)"`，沿用 `stopPropagation`；无 `docContext` 时仍识别引用。
- 验证: `npx vitest run src/components/DocLinkText.test.ts`（SSR 渲染断言引用链接与文档路径混排、无 docContext 也成链）。
- 完成标准: 用例通过，原有用例不改仍过。
- 依赖: T1

### T3 MarkdownBlock 接入

- 文件: `web/src/components/MarkdownBlock.vue`、`web/src/components/markdownBlock.test.ts`
- 动作: `rewrite` 在 `typeof document` 判断后无条件先改写文本节点里的引用（跳过 `a`、`code`、`pre`），生成 `<a data-ref-link>`，`href` 取 `router.resolve(refRoute(m)).href`；传了 `docContext` 时现有 `<a>` 循环跳过 `a[data-ref-link]`；`externalLinks` 改为逐个 `<a>` 按 `isExternal` 设置属性；`onClick` 接受 `a[data-ref-link]`，不受 `docContext` 限制，修饰键与非左键交还浏览器。
- 验证: `npx vitest run src/components/markdownBlock.test.ts`（SSR 路径：无 DOM 时输出不变）；DOM 分支由 T8 浏览器冒烟覆盖（UNVERIFIED_REAL_ENV 前披露）。
- 完成标准: 现有用例通过；`npx vue-tsc --noEmit` 通过。
- 依赖: T1

### T4 接口 GET /v1/todos/{todo_id}

- 文件: `internal/httpapi/authz_routes.go`、`internal/httpapi/plan_handler.go`（handler 与路由注册处）、`internal/httpapi/*_test.go`、`docs/reference/http-api.md`、`docs/reference/permissions.md`（生成）
- 动作: 声明 `"GET /v1/todos/{todo_id}": {user: Public(), scope: Resource("todo")}`；handler 用 `jobstore.GetTodo`，返回 `todoView`（含 `plan_id`），不存在 404；`go generate ./internal/httpapi/...`。
- 验证: `inhere-tools/gofer` 下 `GOWORK=off go test ./internal/httpapi -run 'TestTodoGet'`；波次末跑 httpapi 全包（含 `TestEveryRouteIsDeclaredOrPending`、`TestAuthzReferenceIsUpToDate`、`TestInHandlerReverseCases`）。
- 完成标准: 200 / 404 / 越权用例通过；权限参考文档已更新。
- 依赖: 无

### T5 解析页与计划详情 ?todo=

- 文件: `web/src/views/RefRedirect.vue`（新）、`web/src/router.routes.ts`、`web/src/views/PlanDetail.vue`、`web/src/api/client.ts`（`getTodo`）、`web/src/i18n/pages/*.ts`（新文案）、`web/src/router.test.ts`
- 动作: 路由 `{ path: '/ref/:type/:value(.*)', name: 'ref' }`；按设计目标表 `router.replace`；todo 调 `getTodo` 后跳 `/plans/<plan_id>?todo=<id>`；dec 跳 `/today` 带一次性提示；issue 跳 `/issues/<id>`；找不到 / 未知类型显示「找不到 <引用>」与返回按钮。计划详情加载完成后读 `?todo=` 调 `openTodoById`。
- 验证: `npx vitest run src/router.test.ts`（路由存在、`.*` 参数）；目标地址映射抽成纯函数 `refTarget(type, value)` 放 `utils/refs.ts` 并在 `refs.test.ts` 覆盖。
- 完成标准: 用例通过；`vue-tsc` 通过。
- 依赖: T1、T4

### T6 issue 独立详情页

- 文件: `web/src/components/IssueDetailBody.vue`（新，从 `IssueDrawer.vue` 抽出正文）、`web/src/components/IssueDrawer.vue`、`web/src/views/IssueDetail.vue`（新）、`web/src/router.routes.ts`、`web/src/api/client.ts`（`findIssue(id, trackerId?)` 调 `GET /v1/issues/{id}`）、`web/src/i18n/pages/issues.ts`
- 动作: 抽屉只保留外壳，正文与事件（保存、评论、打开父子 issue）由 `IssueDetailBody` 承担；`/issues/:id` 先 `findIssue`，409 时解析错误信息里的仓库列表让用户选（选后带 `?tracker=`），404 显示找不到，成功后 `getTrackerIssue` 取完整内容并复用保存 / 评论逻辑；父子 issue 链接在页面内跳 `/issues/<id>`；抽屉标题旁加「在新页面打开」。列表页 `?issue=` 旧链接行为不变。
- 验证: `npx vitest run src/components/IssueDrawer*.test.ts src/views/p5bPagesI18n.test.ts`（若无抽屉测试则新增 `issueDetailBody.test.ts` 用 SSR 断言关键区块）；`vue-tsc`。
- 完成标准: 抽屉行为与改前一致（现有测试通过）；详情页可编辑、评论。
- 依赖: T5

### T7 issue 页「全部项目」

- 文件: `web/src/views/Issues.vue`、`web/src/api/client.ts`（`listAllIssues(params)` 调 `GET /v1/issues`）、`web/src/i18n/pages/issues.ts`、相关测试
- 动作: 仓库选择器加「全部项目」（`?tracker=all`）；该模式下列表走 `listAllIssues`，状态与关键词筛选透传，`limit=200`，超出显示「共 N 条，显示前 200 条」；表格多一列仓库；点行 `router.push('/issues/<id>?tracker=<tracker_id>')`；新建、批量编辑置灰并提示先选仓库。
- 验证: 列表模式判断与参数构造抽成纯函数并单测（`npx vitest run src/utils/issues*.test.ts` 或新增文件）；`vue-tsc`。
- 完成标准: 用例通过；单仓库模式行为不变。
- 依赖: T6

### T8 文档、冒烟与收尾

- 文件: `skills/gofer-usage/references/`（web 相关 reference，写法与类型说明、issue 详情页与全部项目）、`CHANGELOG.md`
- 动作: 写文档（G045/G046）；浏览器冒烟：在本地 server 上依次验证计划描述（DocLinkText）、todo 备注（MarkdownBlock 无 docContext）、issue 设计字段（MarkdownBlock 有 docContext）里的引用可点并到达目标，`@todo` 打开抽屉，`@dec` 到今天页，issue 详情页编辑与评论，「全部项目」列表点行进详情；结果记在 issue 评论。
- 验证: `inhere-tools/gofer` 下 `GOWORK=off go test ./internal/changelog ./internal/testutil/cjkscan`；`web/` 下 `npx vitest run`、`npx vue-tsc --noEmit`。
- 完成标准: 全部通过；冒烟记录齐全（任一项无法在真实浏览器验证时标 UNVERIFIED_REAL_ENV 并说明）。
- 依赖: T2、T3、T5、T6、T7

## 回滚与恢复

- 恢复点：计划提交时的 `main` HEAD；改动在 `feat/r1ez`，`--no-ff` 合并，回滚即 revert 合并提交。
- 无数据迁移；新接口只读，回滚无残留。

## 人工 Gate

1. 本计划批准（当前，同时确认设计 0.4 扩围）。
2. 合并后的 verify 工作流与发版、push 另行授权。

## 可追溯性

| 设计条目 | 任务 | 验证 |
|---|---|---|
| 识别规则（总体方案 1、决策 1–2） | T1 | refs.test.ts |
| DocLinkText 字段（范围表、决策 4） | T2 | DocLinkText.test.ts |
| MarkdownBlock 改写与点击（总体方案 3） | T3 | markdownBlock.test.ts + T8 冒烟 |
| todo 只读接口（决策 5） | T4 | TestTodoGet + httpapi 全包 |
| 解析页、`?todo=`、dec 提示（总体方案 4–5、决策 3） | T5 | router.test.ts、refTarget 用例 |
| issue 详情页（0.4） | T6 | 抽屉 / 详情测试 + 冒烟 |
| 全部项目（0.4） | T7 | 列表参数用例 + 冒烟 |
| 文档同步（G045/G046、G056） | T4、T8 | 生成文档测试、changelog、cjkscan |

## 完成 Gate 与剩余工作

- 波次末：`GOWORK=off go test ./internal/httpapi/...`（全包）、`go vet ./...`；`web/` 下 `npx vitest run`、`npx vue-tsc --noEmit`。
- 合并后跑 `gofer-verify` 工作流。
- 剩余（deferred）：裸 id 成链、`@` 输入补全、工作项摘要、`@memory:<作用域>/<key>`、DOM 测试环境（gofer-zszn）。
