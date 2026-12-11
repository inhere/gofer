<!-- template_id: design; template_version: 1.2.0 -->
# 评审覆盖清单与结构化发现 设计

> 状态：Draft 0.3 / 已批准（用户 2026-12-09「批准 c0vi 0.3、r1ez 0.3，按建议」）
> issue：gofer-c0vi（前置 gofer-m72y 已完成；后续 gofer-m9t2 PR 评审模板依赖本设计）
> 思考模式：RIGOROUS。核心目标：评审有明确的「该审哪些文件」，结束时能看出每个文件被谁审了没有；发现带文件、行号、严重度，能被程序读取。scope freeze：新增内置工作流模板 `review-range` 与两个内置步 `gofer/review-scope`、`gofer/review-check`，用确定性代码生成清单、匹配规则、核对覆盖、定位行号；`review-committee` 不变；不调模型、不发 PR 评论、不做增量复审（属 gofer-m9t2）、不改 job / 工作流存储结构。review budget：一轮合并轴评审，无 `CORE_BLOCKING` 即停（0.1 评审有 2 项 `CORE_BLOCKING`，0.2 修订后只复核改动处）。

## 修订记录

| 版本 | 日期 | 作者 | 摘要 |
|---|---|---|---|
| 0.1 | 2026-12-09 | Claude | 初稿 |
| 0.2 | 2026-12-09 | Claude | 按评审（job-20261209-143325-6833d6d8）修订：改为新增内置模板 `review-range`（引擎不能按变量增删步骤）；范围先解析成 base / head 两个 sha（按 merge-base）；两个工具改为 `uses:` 内置步（不受 exec 权限限制、提交时检查 worker 版本）；结果写进步骤结果而非结果目录里的额外文件；覆盖按评审人分别统计；支持嵌套仓库（`repo` 变量）；写明内置排除列表与 git 解析细节 |
| 0.3 | 2026-12-09 | Claude | 按复核（job-20261209-143854-09829d73，pass）补纠正项，未再复核：内置步结果读 `result.json`、人能读的摘要放进结果 JSON 的 `summary_md` 字段；写明单个提交与分支名的判定顺序、根提交的 base；两位评审的结果目录分别传入；diff 拆成两次调用；旧 worker 拦截时机说准确 |

> 仅语义变化递增版本；纯 identity/provenance/元数据纠正沿用原版本，并在 Git/进度记录中留痕。

## 背景与目标

`review-committee` 现在只拿一句自由文本的评审对象：没人知道评审到底看了哪些文件，发现是 markdown 列表，行号靠 agent 自己写、常常不准，也没法被后续步骤（去重、发 PR 评论、评测）读取。参考材料（WP `docs/refer/2026-12-09-open-code-review-analysis.md`）的做法：文件清单、规则匹配、行号定位都用代码做，模型只做判断。

用户可见结果：

1. `gofer wf run --template review-range --var range=main..feat`：评审 agent 收到确定的待审文件清单（被排除的写明原因）和每个文件该看的规则文档。
2. 工作流最后一步给出覆盖情况（每个文件被哪位评审审过 / 跳过及原因 / 没人交代）和结构化发现（文件、gofer 定位的行号、严重度、类别），在步骤结果里可被程序读取。
3. `review-committee` 行为不变。

## 名词

- **改动范围（range）**：三种写法，都先解析成两个 sha：
  - `<A>..<B>`：base = `merge-base(A, B)`，head = `B`；
  - 分支名 `<X>`（`refs/heads/X` 或 `refs/remotes/X` 存在时，先于单个提交判定）：base = `merge-base(默认分支, X)`，head = `X`。默认分支依次取 `origin/HEAD` 指向的分支、`main`、`master`，都没有则报错；
  - 单个提交 `<C>`（其余能解析成提交的写法）：base = `C^`，head = `C`；`C` 是根提交时 base 取空树。
- **清单（manifest）**：`review-scope` 的步骤结果：base / head sha、仓库目录、待审文件（状态、增删行数、匹配到的规则文档）、被排除文件及原因。
- **评审块**：评审 / 核验报告末尾的一个 ```` ```gofer-review ```` 代码块（JSON），写覆盖交代与发现；沿用现有 ```` ```gofer-todos ```` 块的约定方式。
- **核对（check）**：读清单、每位评审与核验人的评审块，算覆盖、按 `existing_code` 定位行号，产出步骤结果。

## 范围与非目标

范围：

- 新内置模板 `review-range`：变量 `project`（必填）、`range`（必填）、`task`（可选，补充说明评审重点）、`repo`（可选，项目内的仓库子目录，嵌套仓库时用）、`agent_a`、`agent_b`、`verifier`、`runner`。
- 新内置步 `gofer/review-scope`、`gofer/review-check`（注册在 `internal/workflowstep`，经 `gofer tool step <name>` 运行）。
- 新提示词模板（中英各一份）：`workflow_range_review`、`workflow_range_verify`。
- `.gofer/review-rules.yaml` 的 glob 匹配由 `review-scope` 确定性完成，结果写进清单。
- skill reference 与 CHANGELOG。

非目标（deferred）：

- `review-committee` 的任何改动。
- PR 评论、增量复审、去重（gofer-m9t2）；大改动分组并行评审、按 token 切分。
- 把评审发现自动建成 issue（现有 `job findings --create-issues` 针对「范围外发现」小节，不改）。
- 可配置的排除列表（规则文件里的 `exclude:`）。
- 修改 job / 工作流的数据库结构。

## 已确认事实与规范

- 内置模板是静态数据，变量只做字符串替换，不能按变量增删步骤（`internal/job/workflow/templates.go:248`）；步骤的 `if` 只接受 `always`（`runscript.go:82`）；提示词在构造模板时渲染。
- 内置步机制：步骤 `Uses: "gofer/<name>"` + `With`，引擎提交内部 `gofer tool step <name>` exec job，stdin 是 `With` 的 JSON；stdout 只有一行包装 JSON（`{ok, step, result}`），未包装的结果写在结果目录的 `result.json`（`writeStepResult`）；`Step.Run` 只返回结果对象，没有输出流（`internal/job/workflow/types.go:92-95`，`internal/commands/tool_step.go`，注册表 `internal/workflowstep/steps.go`）；已有 `gofer/push`、`gofer/wait-ci`。这类步不受调用方 exec 权限限制，worker 版本在提交时检查（worker 不在线或版本未知时放行，到派发时再拦，`workflow_step.go:36-54`）。`With` 里的 `${steps…}` 引用不会被替换，需要经 `env` 传。
- 普通 exec 步会被不允许 exec 的调用方拒绝（`ceiling.go:191`）。
- worker 只回传 result.json 与产物清单，结果目录里另写的文件到不了 server。
- `verify` 内置模板用 `Run` + `Ref` 在临时检出里跑，并有可选 `repo` 变量处理嵌套仓库，可作参照。
- `review-committee` 的核验步经 `${steps.reviews.result_dir}` 读评审报告，要求核验 agent 能读到 server 的结果目录；`review-range` 沿用同一前提。
- 提示词模板有 golden 测试与「中文提示词不夹英文」测试；`internal/job/findings.go` 的 `ParseFindings` 与本设计无关。
- `go.mod` 无支持 `**` 的 glob 库。
- 规范：G021/G022、G024、G033、G045/G046、SR1403、SR1405、GR104、GR110。

## 总体方案

```text
scope (uses: gofer/review-scope) → reviews (扇出两路，只读) → summary (只读) → check (uses: gofer/review-check)
```

1. **review-scope**（输入 `With: {range, repo}`）：
   - 在项目目录（有 `repo` 时进入该子目录）用 `git rev-parse --verify --end-of-options` 把范围解析成 base / head sha；值以 `-` 开头直接拒绝。
   - 分两次调用取改动文件：`git diff -z -M --name-status --relative <base> <head>`（状态与改名）和 `git diff -z -M --numstat --relative <base> <head>`（增删行数），路径统一相对仓库根。
   - 删除的文件以 `deleted` 状态列在待审清单里（审的是「删得对不对」），不排除。
   - 内置排除（原因写成 `builtin:<规则>`）：`binary`（numstat 为 `-`）、`lockfile`（`go.sum`、`package-lock.json`、`pnpm-lock.yaml`、`yarn.lock`、`Cargo.lock`）、`generated`（`*.pb.go`、`*_gen.go`、`*.min.js`）、`vendored`（`vendor/`、`node_modules/`、`dist/`）、`too_large`（单文件增删合计超过 2000 行，仍列出供人决定）。
   - 规则：读仓库根的 `.gofer/review-rules.yaml`（不存在则跳过），按 glob（支持 `**`）给每个文件挂上匹配的规则文档路径。
   - 步骤结果即清单 JSON，其中 `summary_md` 字段是一份人能读的清单摘要。
   - 范围解析失败 → 步骤失败，工作流在第一步停下并给出原因。
2. **reviews**：提示词给出清单（读 `${steps.scope.result_dir}` 下的 `result.json`）：只评清单里的文件，按每个文件列出的规则检查，被评审版本按 head sha 读取；报告末尾附 gofer-review 块。提示词里的格式说明用文字和字段表描述，**不**写成能被解析的 gofer-review 代码块（避免 agent 回显后被当成最后一个块）。
3. **summary**：核验提示词沿用 m72y 的不对称标准，另要求把合并后的发现与覆盖写成 gofer-review 块（被否决的不进块，`verdict` 填 confirmed / unverified）。
4. **review-check**（经 `env` 收到 scope、两位评审（`${steps.reviews.f1.result_dir}`、`${steps.reviews.f2.result_dir}`，分别传入以区分评审人）、summary 的结果目录）：
   - 解析每位评审与核验人报告里**最后一个** gofer-review 块；缺失或 JSON 无效的记为「未能核对」，不让步骤失败。
   - 覆盖按评审人分别统计：每个清单文件 × 每位评审 → reviewed / skipped / missing；一个文件至少一位评审标 reviewed 才算已审；核验人声称 reviewed 而两位评审都没审的，单独标出。
   - 定位（对有待定位发现的文件另取一次 `git diff -U0` 的 hunk）：核验块里每条发现按 `existing_code` 在 `git show <head>:<path>` 的内容里逐字匹配（比较去掉首尾空白的整行序列，命中多处时优先落在改动 hunk 内），得到 `line_start` / `line_end`；匹配不上记 `unlocated`，保留 agent 给的行号作参考。
   - 步骤结果：`{coverage_rate, coverage_complete, missing: [...], per_reviewer: {...}, findings: [...], parse_errors: [...], summary_md}`，`summary_md` 是 markdown 摘要（覆盖表、按严重度排列的发现）。发现最多保留 200 条，超出时在结果里记 `truncated`。

**评审块字段**：

| 字段 | 说明 |
|---|---|
| `coverage[]` | `{path, status: reviewed\|skipped, reason?}`，每个清单文件一条 |
| `findings[].path` | 仓库相对路径 |
| `findings[].existing_code` | 问题所在代码的逐字片段（1–10 行） |
| `findings[].line` | agent 自报行号（参考） |
| `findings[].severity` | `high` / `medium` / `low` |
| `findings[].category` | `correctness` / `security` / `concurrency` / `performance` / `maintainability` / `test` / `docs` |
| `findings[].title` / `detail` / `suggestion?` | 一句话问题 / 为什么、什么场景出错 / 怎么改 |
| `findings[].verdict` | 只由核验人填：`confirmed` / `unverified` |

`task` 与 `range` 的关系：`range` 决定审哪些文件，`task` 只是附加的评审重点说明，经 `review-scope` 写进清单（提示词在构造模板时渲染，拿不到变量值），为空时清单摘要不出现这一段（实施计划 0.2 核实后更正）。

## 架构

- 代码组织：
  - 新包 `internal/review`：范围解析、清单（git 调用、内置排除）、规则文件与 `**` glob、评审块解析、行号定位、覆盖计算。只依赖标准库与 git 命令，不 import job / workflow（G024：域自洽、无反向依赖）。
  - 内置步注册在 `internal/workflowstep`（与 `gofer/push`、`gofer/wait-ci` 同处），只做 `With` / env 到 `internal/review` 的转接。
  - 模板：`templates.go` 新增 `review-range`；提示词新增两份模板（中英）。
  - `gofer tool step` 的说明文字照 `tool_step.go` 用 `cliText` 做中英文；带一个经真实分发的测试（GR110）。
- 参照：内置步沿用 `gofer/wait-ci`；嵌套仓库沿用 `verify` 模板的 `repo` 变量；代码块约定沿用 `gofer-todos`（`internal/job/plan_rules.go`）。

## 关键流程

```text
gofer wf run --template review-range -p <project> --var range=main..feat [--var repo=<子目录>] [--var task="重点看并发"]
  scope   : gofer/review-scope  → 解析 base/head → 清单（结果 JSON）
  reviews : 读清单；按 head 版本评审；报告末尾 gofer-review 块        （扇出两路，只读）
  summary : 读两份报告与清单；不对称核验；汇总 + gofer-review 块       （只读）
  check   : gofer/review-check  → 按评审人统计覆盖、定位行号 → 结果 JSON + 摘要
```

## 安全、数据、运维与回滚

- 两个内置步只读 git 与文件，不写仓库、不连网络；`range` 先经 `rev-parse --verify --end-of-options` 解析，再以 sha 传给 git。
- 规则文件里的 `doc` 路径只作为文字写进清单，工具不读也不执行它们。
- 无存储结构变化；回滚即删除新模板与两个内置步，`review-committee` 不受影响。
- 旧 worker 不认识新内置步时：现有版本检查只看 worker 是否支持内置步机制（`checkWorkflowStepWorker`），不看具体步名（`Step.MinWorkerProtocol` 字段目前没有被检查），所以会在第一步 `review-scope` 报「未知步骤」失败，此时尚未开始评审；不为此升级 worker 协议（实施计划核实后更正）。
- 与 `review-committee` 相同：核验与 check 需要读到 server 的结果目录，在不能访问 server 结果目录的远程 worker 上不可用（文档写明）。
- **暴露度**：Full（gofer 有公开发布）；不涉及 Secret、权限或出机器动作。

## 决策

1. 新增内置模板 `review-range`，不改 `review-committee`。
2. 确定性的部分（范围、清单、规则匹配、覆盖、行号）由内置步完成，agent 只做判断。
3. 范围一律先解析成 base / head sha，差异以 merge-base 为起点。
4. 结构化发现放在报告里的 JSON 代码块，结果放在步骤结果里，不新增接口或数据库字段。
5. 核对失败（块缺失、JSON 坏）与覆盖不全都不让步骤失败，只在结果里标出（`coverage_complete=false`、`parse_errors`）。
6. 自己实现最小的 `**` glob 匹配，不引入新依赖（SR1403）。

## 待确认事项

已定（用户 2026-12-09「按建议」）：

1. 覆盖不全时 `check` 是否失败？建议不失败，只在摘要顶部和结果里标出（评审同意，并建议加 `coverage_complete` 与缺失列表，已纳入）。
2. 排除列表本期是否只用内置列表？建议是（评审同意；原因写成 `builtin:<规则>`，以后加 `exclude:` 可直接对接）。

## 结论与人工计划 Gate

本设计新增一个内置模板与两个内置步，不动 `review-committee`、存储与接口。待用户确认待确认事项并批准后写实施计划；实施派 suga，我审核。

## 实施记录（后续修正）

- gofer-l65k：内置排除多一条 `builtin:tool_data`（`.gofer/tracker/` 下的 `*.jsonl`，工具整份重写的记录）；非目标里的“可配置的排除列表”已落地——`.gofer/review-rules.yaml` 顶层 `exclude:` 为 glob 列表，命中文件写进 `excluded`、原因 `exclude:<glob>`，与 `rules[].paths` 共用同一套 `**` 匹配。
- gofer-xnq6：`check` 结果加 `empty_reviewers`（一份文件都没审的评审，附其 `skipped` 说明里的原因去重），`summary_md` 顶部给一行醒目提示；`coverage_complete` 语义不变（每个文件至少一路审过），**不**代表每一路都有效。评审提示词另加一句：因环境限制无法开始评审时在报告正文写明原因，而不是只把文件标成 `skipped`。
