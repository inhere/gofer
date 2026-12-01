# 评审批注与流程自动关联 · 实施计划（第 23 批）

> issue：gofer-oric（批注与轮次差异）、gofer-71p3（计划与流程自动关联、提示、server 端嵌套仓库 issue 标题）。设计：[2026-12-01-stage-review-and-visibility-design.md](../design/2026-12-01-stage-review-and-visibility-design.md) 第 1 部分全部、第 2 部分 2.3 / 2.4。

## M1 计划与流程自动关联（sonnet，gofer-71p3）

1. `gofer plan create --issue <id>` / `--work <work-id>`：该 issue / 工作项有进行中的流程时，建好计划后自动 `work link --plan`；流程在 design / review 时输出一行提示（不拦）。HTTP 建计划接口同样接受 `issue` / `work_item_id`。MCP `gofer_create_plan` 加同名可选参数。
2. 不带参数时：描述里出现本项目 tracker 的 issue id 且该 issue 有进行中的流程 → 输出一行建议关联的命令；项目开启了流程而这项工作没有流程 → 输出一行「中等以上功能先 `gofer stage start <issue>`」提示，`--no-stage-hint` 关闭。
3. server 端 `issueTitle` 读不到嵌套仓库的 issue：查清 tracker 镜像的来源（`FindTrackerIssues`），让嵌套仓库（项目根下的独立 git 仓库，各自有 `.gofer/tracker`）的 issue 也能取到标题；控制台 / MCP 开流程时标题正确。

## M2 批注与轮次差异后端（sonnet，gofer-oric）

1. 存储 `doc_annotations`（设计 1.1 的字段），additive 迁移（G057）。
2. HTTP：建 / 列 / 改状态（解决、重开）/ 删批注；按文档（project + path，base 解析后的项目根相对路径）与按工作项 + 轮次列出。路由按 G056 声明，权限沿用工作项 / 项目文档读写。
3. 退回带批注：review 步 `stage back` 时汇总本轮未解决批注写进退回理由，并按设计 1.2 送达（绑定会话信箱 / 续接评审 job / 「等我」卡）。`gofer stage status` 显示本轮批注数。
4. 轮次基线：进入 review 步时记录设计 / 计划文档所在提交；`GET` 文档两次提交之间的 diff（服务端 `git diff`，只读、限大小、路径过 SafeJoin）。

## M3 批注与轮次差异控制台（suga，M2 合并后）

1. 文档阅读页：选中文字弹批注框（意见 / 建议改成 / 问题）、侧栏列出本文档未解决批注、点击定位、标记解决。
2. 工作项上下文里打开时批注挂到当前评审轮次；「与第 N 轮相比」开关显示 diff。
3. 流程条「退回」时预览将要送出的批注汇总。

## 验收

- 计划建在有流程的 issue 上会自动出现在流程条与看板上。
- 在设计稿上批注 → 退回 → agent 会话收到「位置 + 原文 + 意见」的汇总；改完再审能看到与上一轮的差异。
- 全量 gofer-verify 通过。
