<!-- template_id: design; template_version: 1.2.0 -->
# 文本里的 @引用 渲染成跳转链接 设计

> 状态：Draft 0.1 / 待人工计划批准
> issue：gofer-r1ez
> 思考模式：RIGOROUS。核心目标：计划描述、评论、工作项描述等文本里写 `@job-…`、`@issue:xyz` 这类引用，web 上自动变成可点的链接，点了跳到对应对象。scope freeze：只改 web 的 Markdown 渲染与一条解析路由；不改存储、不改 CLI / MCP 输出、不做输入时的补全提示、不做反向引用（「谁提到了我」）。review budget：一轮合并轴评审，无 `CORE_BLOCKING` 即停。

## 修订记录

| 版本 | 日期 | 作者 | 摘要 |
|---|---|---|---|
| 0.1 | 2026-12-09 | Claude | 初稿 |

> 仅语义变化递增版本；纯 identity/provenance/元数据纠正沿用原版本，并在 Git/进度记录中留痕。

## 背景与目标

计划描述、todo 备注、issue 评论、工作项描述里经常提到别的对象（「见 job-20261209-…」「依赖 gofer-c0vi」），现在只是文字，要自己复制 id 再去对应页面搜。目标：写成 `@<引用>`，web 渲染时变成链接，一点就到。

## 名词

- **引用**：`@` 加对象标识。两种写法：
  - **带类型**：`@<类型>:<值>`，如 `@issue:gofer-c0vi`、`@session:sg_abc`。
  - **省类型**：`@<id>`，只对前缀明确的 id 生效，如 `@job-20261209-142407-336e3ec0`、`@plan-2612091414-47c371`。
- **解析页**：web 路由 `/ref/:type/:value`，按类型把引用转成真正的页面地址；需要先查一次的类型（如 todo 属于哪个计划）在这里查。

## 范围与非目标

范围：

- `MarkdownBlock.vue` 在消毒（DOMPurify）之后改写文本节点里的引用；它已被计划详情、todo / issue / 记忆抽屉、会话、邮件、验收面板等 14 处使用，一处改动全部生效。
- 新增 web 路由 `/ref/:type/:value`。
- skill 说明写法。

非目标（deferred）：

- 不带 `@` 的裸 id 自动成链（agent 输出里到处是 job id，是否全部成链另议，见待确认 1）。
- 输入框里的 `@` 补全。
- 反向引用、悬停预览卡片。
- 纯文本（未经 MarkdownBlock 渲染）的字段；实施时若发现目标字段（计划描述、评论、工作项描述）有未走 MarkdownBlock 的，列入实施计划改为走它，不在别处另写一套。

## 已确认事实与规范

- `web/src/components/MarkdownBlock.vue`：`marked.parse` → `DOMPurify.sanitize` → `rewrite`（DOM 级改写链接、代码里的文档路径）。安全前提：改写只在消毒后的 DOM 上加 `<a>`，`href` 由我们拼出，不放进原文 HTML。
- 现有页面与定位参数（`web/src/router.routes.ts`）：

| 类型 | id 形态（现有） | 目标 |
|---|---|---|
| job | `job-YYYYMMDD-HHMMSS-<8hex>` | `/jobs/:id` |
| plan | `plan-YYMMDDHHMM-<6hex>`，旧 `plan-YYYYMMDD-HHMMSS-<8hex>` | `/plans/:id` |
| wf | `wf-YYMMDDHHMM-<6hex>` | `/workflows/:id` |
| todo | `todo-YYMMDDHHMM-<6hex>` 等 | 所属计划详情并打开该 todo（需查所属计划） |
| work / flow | `w-<10hex>` | `/flows/:id` |
| issue | `<仓库前缀>-<短码>`（如 `gofer-c0vi`），前缀随仓库变 | `/issues?issue=<id>`（页面已按前缀找仓库） |
| session | `sg_…` 等，形态随 agent 变 | `/sessions?sid=<id>` |
| dec | `dec-…` | 今天页（见待确认 2） |
| memory | `<key>`，需作用域 | `/memory?memory=<key>`（作用域缺省按当前项目） |

- todo 没有按 id 取单条的接口（只有 `PATCH /v1/todos/{id}` 和评论接口）。
- `w-` 也是 worker 名常用前缀（如 `w-docker-claude`），省类型时只认 `w-` 后接恰好 10 个十六进制字符。
- issue id 的前缀是仓库名，`@gofer-c0vi` 与普通带连字符的词无法区分，所以 issue 必须带类型。
- 规范：SR1403（最小实现）、SR1405（deferred 不抽象）、G045（skill 同步）、G046（对外文档写成通用用法）。

## 总体方案

1. **识别**（纯函数 `web/src/utils/refs.ts`）：
   - 带类型：`@(job|plan|wf|todo|work|flow|issue|session|dec|memory):<值>`，值取 `[A-Za-z0-9._:/-]+`，去掉结尾的标点（`.,;:)` 等）。
   - 省类型：只认 `@job-`、`@plan-`、`@wf-`、`@todo-`、`@dec-` 加符合上表形态的 id，以及 `@w-<10hex>`。
   - `@` 前面必须是行首、空白或中文标点，避免把邮箱（`a@b.com`）当引用。
2. **改写**（`MarkdownBlock.vue` 的 `rewrite`）：遍历消毒后 DOM 的文本节点，跳过 `<a>`、`<code>`、`<pre>` 里的文本，把识别出的引用替换成 `<a href="/ref/<type>/<value>" data-ref-link>@…</a>`，显示文字保持原文。点击走 `router.push`，与现有的 `data-doc-link` 同一处理。
3. **解析页**（`/ref/:type/:value`，`views/RefRedirect.vue`）：按类型 `router.replace` 到目标页；todo 需查所属计划。
   - todo：新增只读接口 `GET /v1/todos/{todo_id}`（返回 todo 及 `plan_id`），权限与读计划相同（G056 登记）；查到后跳 `/plans/<plan_id>?todo=<todo_id>`；计划详情页目前不读 `?todo=`，需新增：加载后用已有的 `openTodoById` 打开抽屉。
   - 查不到或类型不认识：显示「找不到 <引用>」与返回按钮，不报错弹窗。
4. **文档**：skill（`references/plans-workflows.md` 或 web 相关 reference）写一段写法说明与可用类型。

改写放在 MarkdownBlock 的默认路径：其它用法（产物预览、汇报）也会把 `@job-…` 渲染成链接，这是期望行为；代码块里的不改。

## 架构

- 代码组织：识别是 `web/src/utils/` 下的纯函数（同目录已有 `docPath.ts` 等），改写挂在 `MarkdownBlock.vue` 现有的 `rewrite` 里，解析页是 `web/src/views/` 下一个新视图；服务端只加一个读接口（`internal/httpapi` 路由声明 + handler，读计划存储）。参照同仓库现有 `data-doc-link` 的改写与点击拦截。

## 关键流程

```text
文本 "见 @job-20261209-142407-336e3ec0"
  → marked → DOMPurify → rewrite：文本节点 → "见 " + <a href="/ref/job/job-2026…" data-ref-link>@job-2026…</a>
  → 点击 → router.push('/ref/job/job-2026…') → RefRedirect → router.replace('/jobs/job-2026…')
```

## 安全、数据、运维与回滚

- XSS：只在消毒后的 DOM 上用 `createElement` / `textContent` 生成节点，`href` 的值经 `encodeURIComponent`；不把原文拼进 HTML。
- 新接口只读，权限与读计划一致，按 G056 登记并重新生成权限参考文档。
- 无数据迁移；回滚即还原 web 与那一个接口。
- **暴露度**：Full（gofer 有公开发布）；不涉及 Secret、出机器动作，权限只新增一个与现有读计划同级的只读接口。

## 决策

1. 引用必须带 `@`；裸 id 不在本期成链。
2. 省类型只对前缀确定、形态固定的 id 生效；issue、session、memory 必须带类型。
3. 统一经 `/ref/:type/:value` 解析，链接地址与具体页面解耦（页面地址变化只改解析页）。
4. todo 通过新增的只读接口 `GET /v1/todos/{todo_id}` 找所属计划。

## 待确认事项

1. 裸 id（不带 `@`）是否也要成链？建议本期不做，先看 `@` 写法用起来如何。
2. `dec-` 决策跳到哪里：决策在今天页处理，没有独立详情页，今天页也不支持按 id 定位。建议本期只跳到 `/today`（不定位），定位留待决策有详情页时再做。

## 结论与人工计划 Gate

方案只动 web 渲染、一个解析路由和一个只读接口。待用户确认待确认事项 1、2 并批准本设计后，再写实施计划；实施由 suga 完成，我审核。
