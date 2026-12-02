# 开发流程：评审批注与全程可见

> issue：gofer-oric（第 1 部分）、gofer-advt（第 2 部分）。状态：草案，待评审。

## 背景

工作项流程（stage）已有 `feature`（design → review → plan → doing → verify → done）与 `small`（doing → verify → done）两种模板，门禁只看存储事实与 git。但实际使用中有两个缺口：

1. **评审只能整篇批准或写一段理由退回**。人读设计稿时的意见是逐段的，现在只能另写一段文字，agent 要自己对回原文；改完再审时，人得整篇重读，看不出这轮改了什么。
2. **web 上看不到整个流程**。流程条只在工作项抽屉（`WorkDrawer` → `WorkStage`）里；人日常看的是计划页，而计划只代表 doing 这一步。design / review 阶段在 web 上几乎不可见；计划与流程的关联靠手工 `work link`，常常没连上；很多工作直接建 plan，根本没开流程。

参考：plannotator（本地浏览器审阅 agent 计划 / 文档 / diff，逐段批注后结构化回传，打回后显示计划差异）。gofer 已有送达通道（「等我」卡、会话信箱、`--notify`、job 续接），缺的是批注本身与流程的可见性。

## 第 1 部分：文档批注与评审轮次差异（gofer-oric）

### 1.1 批注

- 文档阅读页（`/projects/<key>/doc`）选中一段文字 → 弹出批注框，类型：`comment`（意见）、`change`（建议改成 …，带替换文本）、`question`（问题）。
- 批注存储：新表 `doc_annotations`（id、project、base+path、doc_commit（批注时文档所在提交）、quote（选中原文）、prefix/suffix 各 ≤ 64 字符用于重新定位、kind、body、replacement、author、work_item_id（可空）、review_round、state open/resolved、created_at）。按原文 + 前后文定位，不存字符偏移；文档改动后定位不到的批注标「已失位」，仍保留原文。
- 工作项上下文：从工作项抽屉 / 流程条打开的设计稿、计划文档，批注自动挂到该工作项当前评审轮次；直接打开的文档，批注只挂文档。
- 阅读页侧栏列出本文档的未解决批注，点击跳到位置；agent 改完后人可以逐条「已解决」。

### 1.2 退回时把批注送回去

- `stage back`（web 上的「退回」）在 review 步时，自动汇总本轮未解决批注，生成结构化反馈：
  ```
  ## 评审意见（第 N 轮，M 条）
  1. [change] docs/design/x.md §「2.1 存储」
     原文：> …
     建议：…
  2. [question] …
  ```
  写进退回理由（journal），并按流程的承接方送达：有绑定会话 → 会话信箱；评审 job 可续 → 续接该 job；都没有 → 「等我」卡说明。
- CLI / HTTP：`gofer doc annotate` 不做（人用 web）；agent 侧读取：`GET /v1/work-items/{id}/annotations?round=N` 与 `gofer stage status` 多一行「本轮批注 M 条（未解决 K）」。新路由按 G056 声明，权限沿用工作项读 / 写。

### 1.3 自上次评审以来的改动

- 每次进入 review 步记录设计 / 计划文档的提交（`review_round` 表或 journal 已有轮次记录上加 `doc_commit`）。
- 阅读页在工作项上下文里出现「与第 N 轮相比」开关：显示该文档两次提交之间的行级 diff（服务端 `git diff <c1> <c2> -- <path>`，只读、限大小）；批注同时显示在新版本上（能定位的）。
- 第一轮没有基线，不显示开关。

### 1.4 不做

分享链接、外部笔记集成、代码 diff 逐行评论（与 gofer-5hdh 返工机制一起另行设计）。

## 第 2 部分：流程全程可见（gofer-advt）

### 2.1 流程看板

- 「工作」页加一个视图「流程」：按步分列（design / review / plan / doing / verify），每张卡片是一个进行中的流程：工作项标题、项目、仓库、在本步已停留时长、门禁缺什么（一行）、承接会话；卡片点开即工作项抽屉。
- 列头显示该步的数量；停留超过阈值（默认 design/review 2 天、doing 跟计划进度、verify 1 天）卡片标黄；`needs_human` 的标「等你」。
- 已完成 / 放弃的流程默认隐藏，可切换显示最近 7 天。
- 数据：`GET /v1/stages?state=open`（已有 `stage ls` 的 HTTP 形式，若没有就新增，按 G056 声明，权限沿用工作项读）。

### 2.2 计划页显示所属流程

- 计划关联了工作项（work link plan）时，计划详情页头显示该流程的流程条（复用 `WorkStage` 的只读形态）：`design ✓ → review ✓ → plan ✓ → doing ▶（计划 3/5）→ verify → done`。
- 计划列表行上加一个小标记：所属流程的当前步。
- 反查：`GET /v1/plans/{id}` 多一个可选字段 `work_item`（id、title、step）。

### 2.3 计划与流程自动关联

- `gofer plan create` 增加 `--issue <id>` / `--work <id>`：该 issue / 工作项有进行中的流程时自动 `work link --plan`；流程还在 design / review 时提示「流程还在 <步>，确认要先建计划吗」但不拦。
- 不带参数时，若描述里出现 issue id（`gofer-xxxx`）且该 issue 有进行中的流程，提示一行建议关联（不自动）。
- 流程进入 plan 步而没有关联计划时，门禁说明里已有提示；看板卡片也显示「缺计划」。

### 2.4 让流程真的从 design 开始

- SessionStart 已提示「先 stage start」。补一条：`gofer plan create` 时项目开启了流程而该工作没有流程，输出一行提示（`--no-stage-hint` 关闭），不拦。
- `work link --doc` 在嵌套仓库里执行时，仓库相对路径（`docs/design/x.md`）按当前目录所在仓库补成项目根相对路径；现在必须手写 `inhere-tools/<repo>/docs/...` 这类完整路径，写成仓库相对路径会被当成项目根下的文件，门禁报「未提交」（2026-12-01 开本设计的流程时实际踩到）。`stage done` 也接受位置参数 `<work-id>`（现在只认 `--work`，位置参数报「subcommand not found」）。
- 本仓库约定（AGENTS.md / 监督会话）：中等以上功能先 `gofer stage start <issue>`（feature 模板），设计稿以 `work link --doc --role design` 挂上；小修用 `--size small`。

## 分期

1. 第 2 部分 2.1 + 2.2（只读展示，后端只补列表与反查字段）——先让已有流程看得见。
2. 第 2 部分 2.3 + 2.4（关联与提示）。
3. 第 1 部分 1.1 + 1.2（批注与退回回传）。
4. 第 1 部分 1.3（轮次差异）。

## 待定

- 批注是否也允许挂在 job 汇报（验收面板的「汇报」）上：倾向第二期再说。
- 看板停留阈值是否做成项目配置：先写死默认值，观察后再定。

## 实施记录

- 2026-12-01 第一期（第 2 部分 2.1、2.2 与 2.4 记下的 CLI 摩擦，另含「等我」流程卡内容与工作项标题修复）随 v0.225.0 发布：后端 L1（标题取本地 tracker、待批准卡列出文档 / 轮次 / issue、`work link --doc` 嵌套仓库路径补全、`stage` 子命令位置参数、计划 JSON `work_item`），控制台 L2（「工作」页流程看板、计划详情页流程条与列表标记）。遗留：2.3 计划与流程自动关联、2.4 提示、第 1 部分批注与轮次差异未做。

- 2026-12-01 第 23 批 M1（gofer-71p3）：2.3 计划与流程自动关联（`plan create --issue/--work`、HTTP `issue`/`work_item_id`、MCP 同名参数；无参数时的建议关联 / 先开流程提示，`--no-stage-hint` 关闭）；server 端读不到嵌套仓库 issue 标题的问题已修（镜像里没有时读项目执行根及其下嵌套仓库的 `.gofer/tracker`）。
- 2026-12-02 第二期与第 1 部分随 v0.226.0 发布：2.3 计划与流程自动关联（`plan create --issue / --work`、无流程提示）、2.4 提示；第 1 部分 1.1 批注（后端 `doc_annotations` 表与接口、阅读页批注 UI、原文宽松匹配）、1.2 退回时汇总未解决批注送回会话 / 评审 job / 「等我」卡、1.3 评审轮次（`stage_review_rounds`）与两轮文档 diff。同批另含 small 流程自证（`stage.small_self_verify`、`stage done --verified`）。待定项「批注挂在 job 汇报上」未做。
- 2026-12-02 v0.227.0（第 25 批）接线补齐：已提交的设计 / 计划稿开头写 issue id 自动关联到流程、没开流程的设计稿在会话里提示一次；「等我」待批准卡与计划页的文档链接带 `work=`；阅读页「发给 agent」（`POST /v1/work-items/{id}/review-feedback`、`gofer stage feedback`）不移动流程送出本轮未解决批注；修复工作项详情缺 `role` 导致流程条看不到文档。
