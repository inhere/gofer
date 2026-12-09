<!-- template_id: design; template_version: 1.2.0 -->
# 文本里的 @引用 渲染成跳转链接 设计

> 状态：Draft 0.4 / 0.3 已批准（用户 2026-12-09「批准 c0vi 0.3、r1ez 0.3，按建议」）；0.4 为用户同时要求的扩围，随实施计划一并确认
> issue：gofer-r1ez
> 思考模式：RIGOROUS。核心目标：计划描述、todo 标题与备注、issue 备注与评论里写 `@job-…`、`@issue:xyz` 这类引用，web 上自动变成可点的链接，点了跳到对应对象。scope freeze：只改 web 的两个文本渲染组件、一个解析路由，加一个按 id 读 todo 的只读接口；不改存储与 `internal/refs`、不改 CLI / MCP 输出、不做输入补全、不在 web 展示反向引用。review budget：一轮合并轴评审，无 `CORE_BLOCKING` 即停（0.1 评审有 1 项 `CORE_BLOCKING`，0.2 修订后只复核改动处）。

## 修订记录

| 版本 | 日期 | 作者 | 摘要 |
|---|---|---|---|
| 0.1 | 2026-12-09 | Claude | 初稿 |
| 0.2 | 2026-12-09 | Claude | 按评审（job-20261209-143325-2202e12b）修订：核心字段走 `DocLinkText` 而非 `MarkdownBlock`，两个组件共用一个识别函数；`MarkdownBlock` 的引用改写与点击不依赖 `docContext`，外链改为逐个设置；记忆跳转带 `memory_scope=all`；补上已有的 `internal/refs` / `GET /v1/refs` 与文法对齐；新接口补全文档同步；`@` 前字符规则、路由参数、测试分层 |
| 0.3 | 2026-12-09 | Claude | 按复核（job-20261209-143855-a64211ce，pass）补纠正项，未再复核：传了 `docContext` 时现有链接循环跳过 `a[data-ref-link]`；补上已有的反向引用面板 `RefsPanel`，非目标改为不扩展它；注明记忆同名 key 的限制 |
| 0.4 | 2026-12-09 | Claude | 用户要求扩围：issue 引用跳独立详情页 `/issues/:id`；issue 列表页增加「全部项目」；未评审，随实施计划确认 |

> 仅语义变化递增版本；纯 identity/provenance/元数据纠正沿用原版本，并在 Git/进度记录中留痕。

## 背景与目标

计划描述、todo 备注、issue 评论里经常提到别的对象（「见 job-20261209-…」「依赖 gofer-c0vi」），现在只是文字，要自己复制 id 再去对应页面搜。目标：写成 `@<引用>`，web 渲染时变成链接，一点就到。

## 名词

- **引用**：`@` 加对象标识。两种写法：
  - **带类型**：`@<类型>:<值>`，如 `@issue:gofer-c0vi`、`@session:sg_abc`。
  - **省类型**：`@<id>`，只对前缀明确的 id 生效，如 `@job-20261209-142407-336e3ec0`、`@plan-2612091414-47c371`。
- **解析页**：web 路由 `/ref/:type/:value(.*)`，按类型把引用转成真正的页面地址；需要先查一次的类型（todo 属于哪个计划）在这里查。

## 范围与非目标

范围（字段 → 渲染组件）：

| 字段 | 组件 |
|---|---|
| 计划描述（`PlanDetail.vue:1300`）、todo 标题（`:1680`） | `DocLinkText` |
| issue 备注与评论（`IssueDrawer.vue:64`、`:67`） | `DocLinkText` |
| todo 备注（`PlanDetail.vue:1829`）、会话 / 邮件 / 记忆 / 验收面板等 markdown 内容 | `MarkdownBlock`（14 个文件、19 处调用） |

- 识别函数 `web/src/utils/refs.ts`（纯函数，返回带位置的片段，结构与 `findDocPaths` 一致），两个组件共用。
- `DocLinkText`：把引用匹配与现有文档路径匹配合在一起切片，引用片段用 `RouterLink` 输出；不传 `docContext` 时也识别引用。
- `MarkdownBlock`：在消毒后的 DOM 上改写引用（见总体方案）。
- 解析页、计划详情页支持 `?todo=`、只读接口 `GET /v1/todos/{todo_id}`。
- 文档：skill reference、`docs/reference/http-api.md`、重新生成 `docs/reference/permissions.md`。

非目标（deferred）：

- 不带 `@` 的裸 id 自动成链（服务端 `internal/refs` 已能识别裸 id，以后做时复用其文法）。
- 工作项摘要（`WorkCard.vue:198`，纯文本输出）：本期不纳入。
- 输入框里的 `@` 补全；不扩展现有的反向引用面板（`RefsPanel`）；悬停预览卡片。
- `@memory:<作用域>/<key>` 写法：`memory_scope=all` 下同一 key 存在于多个作用域时打开第一条，本期接受这一限制。
- 不改 `internal/refs` 与 `GET /v1/refs`。

## 已确认事实与规范

- `MarkdownBlock.vue`：`marked.parse` → `DOMPurify.sanitize` → `rewrite`。不传 `docContext` 时 `rewrite` 不碰 DOM（`:48`），`externalLinks` 用字符串替换把所有 `<a ` 改成新标签页打开；`onClick` 要求 `docContext` 且只拦截 `/projects/` 开头的链接（`:118-124`）。
- `DocLinkText.vue`：按 `findDocPaths` 把正文切片，文档路径片段用 `RouterLink`；不传 `docContext` 时整段原样输出。
- 服务端已有引用识别 `internal/refs/refs.go`（`gofer-xxxx`、`job-…`、`plan-…`、`todo-…`、`wf-…`），用于文本引用同步与反向引用，另有 `GET /v1/refs`、`gofer tool refs`；web 的 `RefsPanel` 已经通过 `GET /v1/refs` 展示反向引用（`IssueDrawer.vue:69`、`JobDetail.vue:3128`、`PlanDetail.vue:2062`）。前端文法以它为准，再加 `dec-` 与 `w-<10hex>`；issue 带类型写法接受任意仓库前缀（服务端只认 `gofer-`，差异写进文档）。
- 页面与定位参数（`web/src/router.routes.ts`）：

| 类型 | 省类型时认的形态 | 目标 |
|---|---|---|
| job | `job-<8位数字>-<6位数字>-<8位字母数字>` | `/jobs/:id` |
| plan | `plan-` 加字母数字、`_`、`-` | `/plans/:id` |
| wf | `wf-` 同上 | `/workflows/:id` |
| todo | `todo-` 同上 | 查所属计划后 `/plans/<plan_id>?todo=<id>` |
| dec | `dec-` 同上 | 建议 `/today` 并提示「决策没有详情页，已跳到今天页」（待确认 2） |
| work / flow | `w-` 后接恰好 10 位十六进制（`jobstore/work.go:226-231`） | `/flows/:id` |
| issue | 必须带类型 | 独立详情页 `/issues/<id>`（0.4，见「issue 详情页与全部项目」） |
| session | 必须带类型 | `/sessions?sid=<id>` |
| memory | 必须带类型 | `/memory?memory=<key>&memory_scope=all`（不带作用域时回落到仓库，`utils/memories.ts:35-38`） |

- `w-` 也是 worker 名常用前缀（如 `w-docker-claude`），所以只认 10 位十六进制。
- todo：`jobstore.GetTodo` 已有（`internal/jobstore/todos.go:439`），作用域解析 `Resource("todo")` 已有；计划详情页有 `openTodoById`（`PlanDetail.vue:753`）但不读 `?todo=`。
- web 单测没有 DOM 环境（`markdownBlock.test.ts` 用 SSR 加桩），`rewrite` 的 DOM 分支单测不会执行。
- 服务端对前端页面有兜底路由（`authz_routes.go:298`），新标签页直接打开 `/ref/...` 可用。
- 规范：SR1403、SR1405、G045、G046、G056。

## 总体方案

1. **识别**（`utils/refs.ts`，`findRefs(text) → [{start, end, type, value}]`）：
   - 带类型：`@(job|plan|wf|todo|dec|work|flow|issue|session|memory):<值>`，值取 `[A-Za-z0-9._:/-]+`，去掉结尾的 `.,;:)]` 等标点。
   - 省类型：`@` 加上表「省类型时认的形态」。
   - `@` 前一个字符不能是 `[A-Za-z0-9._%+-]`（邮箱本地部分的字符），其余（行首、空白、括号、`*`、中文标点）都算。
2. **DocLinkText**：`findDocPaths` 与 `findRefs` 的结果合并排序（重叠时取先开始、较长的），逐段输出；引用片段 `RouterLink :to="{ name: 'ref', params: { type, value } }"`，显示原文。
3. **MarkdownBlock**：
   - `rewrite` 在 `typeof document` 检查后**无条件**先做引用改写：遍历文本节点，跳过 `<a>`、`<code>`、`<pre>` 内的文本，用 `createElement` / `textContent` 生成 `<a data-ref-link>`，`href` 取 `router.resolve({ name: 'ref', params }).href`。
   - 然后再走现有逻辑；传了 `docContext` 时现有的 `<a>` 循环跳过 `a[data-ref-link]`（否则 `/ref/...` 会被 `resolveDocHref` 判为非文档链接降成文字）；`externalLinks` 改为逐个 `<a>` 按 `isExternal` 设置 `target` / `rel`，不再整体字符串替换（引用链接不会被加上新标签页）。
   - `onClick` 另外接受 `a[data-ref-link]`，不受 `docContext` 限制；带修饰键或非左键的点击照旧交给浏览器。
4. **解析页**（`views/RefRedirect.vue`，路由名 `ref`，路径 `/ref/:type/:value(.*)`）：按类型 `router.replace`；todo 调 `GET /v1/todos/{todo_id}` 取 `plan_id`；查不到或类型不认识时显示「找不到 <引用>」与返回按钮。
5. **计划详情页**：加载完成后若有 `?todo=`，用 `openTodoById` 打开抽屉。
6. **接口** `GET /v1/todos/{todo_id}`：声明照抄 `"GET /v1/todos/{todo_id}/comments": {user: Public(), scope: Resource("todo")}`（`authz_routes.go:614`），返回现有 `todoView`；同步 `http-api.md`，`go generate ./internal/httpapi/...` 更新 `permissions.md`。
7. **skill**：写法说明、可用类型、哪些必须带类型。

## issue 详情页与全部项目（0.4，用户要求）

- **详情页** `/issues/:id`（`views/IssueDetail.vue`）：
  - 先调 `GET /v1/issues/{id}` 得到 `tracker_id`（已有接口，跨仓库按 id 查；带 `?tracker=` 时透传为 `tracker_id`）；409（同一 id 在多个仓库）时列出这些仓库让用户选，选后带上 `?tracker=`；404 显示「找不到」。
  - 再用现有 `getTrackerIssue(trackerId, id)` 取完整内容，编辑、评论、父子关系沿用现有按仓库的接口。
  - 抽屉与详情页共用同一份内容：把 `IssueDrawer.vue` 的正文抽成 `IssueDetailBody.vue`，抽屉只是外壳；详情页用同一组件，不复制一套。
  - 列表页的 `?issue=<id>` 旧链接继续有效（打开抽屉）；抽屉里加「在新页面打开」链接到 `/issues/<id>`。
- **全部项目**：issue 页的仓库选择器加「全部项目」选项（`?tracker=all`）：
  - 列表调 `GET /v1/issues`（不带仓库条件，状态 / 关键词筛选透传，单次最多 200 条，超出时显示「共 N 条，显示前 200 条」），多一列「仓库」。
  - 点行跳 `/issues/<id>?tracker=<该行仓库>`；批量编辑、新建在「全部项目」下不可用（需要先选仓库），按钮置灰并说明。
- 事实：`GET /v1/issues`（`issue_read_handler.go:39`，可按 project / tracker_id / repo / status / type / tag / q 过滤，上限 200）与 `GET /v1/issues/{id}`（`:112`，多仓库同 id 返回 409 并列出仓库）已存在，权限分别为 `Filter()` 与 `Resource("issue")`；本扩围不新增后端接口。

## 架构

- 代码组织：识别是 `web/src/utils/` 下的纯函数（同目录已有 `docPath.ts` 的 `findDocPaths`），两个渲染组件各自接入；解析页是 `web/src/views/` 下一个新视图；服务端只加一个读接口（`internal/httpapi` 路由声明 + handler，读 jobstore）。

## 关键流程

```text
计划描述 "依赖 @issue:gofer-c0vi"
  → DocLinkText：findDocPaths + findRefs → "依赖 " + <RouterLink to=ref/issue/gofer-c0vi>@issue:gofer-c0vi</RouterLink>
  → 点击 → /ref/issue/gofer-c0vi → RefRedirect → router.replace('/issues?issue=gofer-c0vi')

markdown "见 @todo-2612091414-67cca5"
  → marked → DOMPurify → rewrite（引用改写）→ <a href="/ref/todo/todo-…" data-ref-link>
  → 点击 → RefRedirect → GET /v1/todos/todo-… → /plans/<plan_id>?todo=todo-… → 打开 todo 抽屉
```

## 安全、数据、运维与回滚

- XSS：只在消毒后的 DOM 上用 `createElement` / `textContent` 生成节点，地址由 `router.resolve` 生成；`DocLinkText` 走 Vue 模板文本插值；都不把原文拼进 HTML。
- 新接口只读，权限与读 todo 评论一致，按 G056 登记。
- 无数据迁移；回滚即还原 web 与那一个接口。
- **暴露度**：Full（gofer 有公开发布）；不涉及 Secret、出机器动作，权限只新增一个与现有读 todo 评论同级的只读接口。

## 测试

- `refs.ts` 纯函数用例：各类型、省类型、邮箱、`w-docker-claude`、结尾标点、括号 / 加粗包裹、值里带 `/`。
- `DocLinkText` 用 SSR 渲染断言生成的链接（与文档路径混排）。
- `MarkdownBlock` 的 DOM 改写：单测环境没有 DOM，实施时做浏览器冒烟（计划里写明步骤，含一处传了 `docContext` 的 MarkdownBlock），是否引入 DOM 测试环境另由 gofer-zszn 决定。
- 接口：httpapi 测试覆盖 200 / 404 / 越权，并跑 httpapi 全包（含权限声明覆盖测试）。

## 决策

1. 引用必须带 `@`（裸 id 是否成链见待确认 1）。
2. 省类型只对前缀确定的 id 生效；issue、session、memory 必须带类型。
3. 统一经 `/ref/:type/:value(.*)` 解析，链接地址与具体页面解耦。
4. 两个渲染组件共用一个识别函数；不把 `DocLinkText` 的字段改成 markdown 渲染。
5. todo 通过新增只读接口 `GET /v1/todos/{todo_id}` 找所属计划。

## 待确认事项

1. 裸 id（不带 `@`）是否也要成链？建议本期不做（评审同意），先看 `@` 写法用起来如何。
2. `dec-` 决策跳到哪里：决策没有详情页，今天页也不能按 id 定位。建议本期只跳到今天页并提示（评审同意）。

## 结论与人工计划 Gate

方案只动两个 web 渲染组件、一个解析路由、计划详情页的一个查询参数和一个只读接口。待用户确认待确认事项并批准本设计后写实施计划；实施由 suga 完成，我审核。
