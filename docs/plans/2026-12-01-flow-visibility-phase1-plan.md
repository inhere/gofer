# 开发流程全程可见 · 第一期实施计划

> issue：gofer-advt。设计：[2026-12-01-stage-review-and-visibility-design.md](../design/2026-12-01-stage-review-and-visibility-design.md) 第 2 部分 2.1、2.2，以及 2.4 里记下的两处 CLI 摩擦；另含「等我」流程卡内容空白的修复（用户 2026-12-01 反馈）。

## L1 后端与 CLI（sonnet）

1. **工作项标题取 issue 标题**：`gofer stage start <issue>` 由 CLI 在本地 tracker（当前目录所在仓库的 `.gofer/tracker`）读到 issue 标题后随请求带上；server 端取不到时仍回落 issue id。
2. **「等我」流程卡写明要批的是什么**：待批准（review）卡的摘要列出本步要批的对象——设计稿 / 计划文档路径（work link 的 doc + role）、评审轮次、关联的 issue；needs_human 卡保留现有缺项说明。卡片标题用「<工作项标题> · <步>」，标题是 issue id 时补上 issue 标题（能取到时）。
3. **`work link --doc` 在嵌套仓库里补全路径**：当前目录在项目根下的嵌套仓库里、且给的是仓库相对路径时，补成项目根相对路径；已是项目根相对路径的不动。
4. **`stage done|back|blocked|approve|drop|status|level` 接受位置参数 `<work-id>`**，与 `--work` 等价。
5. **计划 JSON 反查所属流程**：`GET /v1/plans/{id}` 与计划列表多可选字段 `work_item`（`id`、`title`、`step`、`steps`、`status`），来自 work link plan；没有关联时省略。写进 `docs/reference/http-api.md`。

## L2 控制台（suga，等 L1 合并后派）

1. 「工作」页新增「流程」视图：按 design / review / plan / doing / verify 分列的看板，数据来自已有的 `GET /v1/work-items/stages`；卡片显示标题、项目、仓库、本步停留时长、门禁缺项一行、是否等人；点开即工作项抽屉；完成 / 放弃的默认隐藏。
2. 计划详情页头：有 `work_item` 时显示只读流程条；计划列表行显示当前步小标记。

## 验收

- `stage start <gofer 仓库的 issue>` 建出的工作项标题是 issue 标题；「等我」里待批准卡能看出要批的文档。
- 计划页能看到所属流程走到哪一步；「工作」页的流程看板列出所有进行中的流程。
- 全量 gofer-verify 通过。
