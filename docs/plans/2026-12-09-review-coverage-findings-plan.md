<!-- template_id: plan; template_version: 1.3.1 -->
# 评审覆盖清单与结构化发现 实施计划

> 状态：Draft 0.2 / 已批准（用户 2026-12-09「批准 c0vi 计划 0.2、r1ez 计划 0.2」）
> issue：gofer-c0vi；设计：[2026-12-09-review-coverage-findings-design.md](../design/2026-12-09-review-coverage-findings-design.md)（0.3 已批准）
> 思考模式：RIGOROUS。核心目标：按设计 0.3 交付内置模板 `review-range` 与内置步 `gofer/review-scope`、`gofer/review-check`。scope freeze：只做设计「范围」所列内容；`review-committee`、存储、接口、worker 协议不动。review budget：一轮合并轴评审，无 `CORE_BLOCKING` 即停。

## 修订记录

| 版本 | 日期 | 作者 | 摘要 |
|---|---|---|---|
| 0.1 | 2026-12-09 | Claude | 初稿 |
| 0.2 | 2026-12-09 | Claude | 按计划评审（job-20261209-155358-4d1a9c1c）修订：`task` 经 scope 的 `With` 进清单，空时不出重点段；check 阶段对待定位文件补一次 `git diff -U0` 取 hunk，`Check` 带 ctx 与清单里的仓库目录；补 `prompts_test.go` goldenData、`TestReviewRangeTemplate`、`tool_step_test.go`；`repo` 与 env 目录的边界校验；`Desc` 用英文常量；skill 补提示词语言一句 |

> 仅语义变化递增版本；纯 identity/provenance/元数据纠正沿用原版本，并在 Git/进度记录中留痕。

## 目标与完成定义

完成定义：

1. `gofer wf run --template review-range -p <project> --var range=<A>..<B>` 在 server 本机 runner 上跑通四步，`check` 的步骤结果含 `coverage_rate`、`coverage_complete`、`per_reviewer`、带 `line_start`/`line_end` 或 `unlocated` 的 `findings`、`summary_md`。
2. 范围三种写法（`A..B`、分支名、单个提交，含根提交）按设计解析成 base / head；分支名先于单个提交判定。
3. 评审块缺失或 JSON 无效时 `check` 不失败，结果里有 `parse_errors`。
4. `review-committee` 的提示词与步骤逐字不变（现有 golden 测试不改即通过）。
5. 包级测试、`go vet`、web 无关；skill 与 CHANGELOG 同步（G045）。

## 范围、排除项与授权

- 范围：设计 0.3「范围」一节。
- 排除：设计「非目标」一节；不升级 worker 协议（见前置检查 3）。
- 授权：用户 2026-12-09 批准设计 0.3；本计划批准后由 suga 在主机 worktree 实施、本会话审核合并；本地提交为默认授权；push / 发版另需授权。
- `host_or_non_offline_action=NOT_APPLICABLE`

## 输入与批准证据

- 设计 0.3，批准原话：「批准 c0vi 0.3、r1ez 0.3，按建议」（2026-12-09）。
- 评审：job-20261209-143325-6833d6d8（rework）、job-20261209-143854-09829d73（pass）。

## Capability Discovery

### Capability decisions

| capability_id | required_capability | searched_candidates | direct_reuse | thin_adapter_or_owner_extension | decision | proven_gap | duplication_and_lifecycle_risk |
|---|---|---|---|---|---|---|---|
| CAP-01 | 工作流里跑确定性逻辑、不受 exec 权限限制 | `workflowstep` 注册表（`gofer/push`、`gofer/wait-ci`）、exec 步 `cmd` | 是：内置步机制 | 在注册表加两项 | DIRECT_REUSE | none | 无 |
| CAP-02 | 评审领域逻辑：git 差异与范围解析、`**` glob、评审块解析、行号定位、覆盖统计 | `internal/delivery`（git 封装）、`path.Match`、`go.mod` 依赖、`gofer-todos` 块解析（`internal/job/plan_rules.go`） | 否：delivery 面向交付分支，无 numstat / name-status 解析；`path.Match` 不支持 `**` 且无现成依赖；块解析在 job 包内，review 包不能 import job（G022） | 放进 `workflowstep` 会让它承担评审领域逻辑（G024 判据不满足） | MINIMAL_NEW_MODULE | 见 NM-01 | 块解析与 `gofer-todos` 规则各自测试覆盖 |

### New module candidates

| candidate_id | capability_id | proposed_module | searched_candidates | direct_reuse_gap | thin_adapter_or_owner_extension_gap | proven_gap | unique_owner_and_lifecycle | deletion_or_merge_handling |
|---|---|---|---|---|---|---|---|---|
| NM-01 | CAP-02 | `internal/review` | `internal/delivery`、`internal/job`、`internal/workflowstep` | delivery 无 diff 统计与规则匹配；job 包被禁止反向依赖 | 放进 `workflowstep` 会让该包承担评审领域逻辑（G024 判据不满足） | 设计 0.3 决策 2、架构节 | 本包唯一负责评审清单、规则、评审块、定位、覆盖；随 `review-range` 存废 | 删除 `review-range` 时整包删除 |

### Rejected new tools

| rejected_candidate | capability_id | deletion_test_and_reason |
|---|---|---|
| 新 CLI `gofer tool review …` | CAP-01 | 内置步已经经 `gofer tool step <name>` 运行，再加一组 CLI 是重复入口；删除后无功能缺失 |

## 前置检查与 fail-closed 条件

1. 工作区基线：Git root `inhere-tools/gofer`，分支 `main`，HEAD `2da985cd`；未跟踪 `package.json`、`package-lock.json` 不属本任务，不得提交。
2. 实施在主机 worktree `.worktrees/c0vi`（主机 cmd 脚本创建），分支 `feat/c0vi`；Go 命令带 `GOWORK=off`。
3. 已核实：`Step.MinWorkerProtocol` 未被检查，`checkWorkflowStepWorker` 只看 `SupportsWorkflowStep`；旧 worker 会在 `review-scope` 第一步报未知步骤。设计已更正此句，计划不升协议。
4. fail-closed：任一任务的 focused 测试不过不进下一任务；发现需要改 `review-committee`、存储、接口或协议即为 Semantic Amendment，停下回到计划 Gate。

## 波次与依赖

- 波次 1：T1 → T2（同包，顺序）。
- 波次 2：T3（依赖 T1、T2）。
- 波次 3：T4（依赖 T3）、T5（依赖 T4）。
- 波次末：包级测试一次，见完成 Gate。

## 任务

### T1 范围解析、清单与规则匹配

- 文件: `internal/review/scope.go`、`internal/review/glob.go`、`internal/review/rules.go`、对应 `_test.go`
- 动作:
  - `ResolveRange(ctx, dir, spec string) (Range, error)`：`Range{Base, Head, Kind}`；拒绝 `-` 开头；先查 `refs/heads/<spec>`、`refs/remotes/<spec>` 判分支，`A..B` 判区间，其余按单个提交；根提交 base 为空树 sha；默认分支按 `origin/HEAD` → `main` → `master`。
  - `BuildManifest(ctx, dir string, r Range, rulesPath, task string) (Manifest, error)`：`Manifest` 带 `RepoDir`（绝对路径）、`Base`、`Head`、`Task`；两次 `git diff -z -M`（`--name-status`、`--numstat`，均 `--relative`）；内置排除 `builtin:binary|lockfile|generated|vendored|too_large`（阈值 2000 行）；删除文件状态 `deleted` 留在待审清单；`Manifest.SummaryMD` 生成，`Task` 非空时才有「评审重点」段。
  - `MatchGlob(pattern, path string) bool`：支持 `**`、`*`、`?`；`LoadRules(path) ([]Rule, error)`，文件不存在返回空、格式错返回错误。
- 验证: `inhere-tools/gofer` 下 `GOWORK=off go test ./internal/review -run 'TestResolveRange|TestBuildManifest|TestMatchGlob|TestLoadRules'`；用例在 `t.TempDir()` 里 `git init` 建仓库（不带 GIT_DIR 环境），覆盖三种写法、分支先于提交、根提交、main 前进后的区间、改名、二进制、删除、超阈值。
- 完成标准: 上述用例全部通过；`main` 前进后 `main..feat` 的清单不含 main 新增文件。
- 依赖: 无

### T2 评审块解析、行号定位与覆盖

- 文件: `internal/review/block.go`、`internal/review/locate.go`、`internal/review/coverage.go`、对应 `_test.go`
- 动作:
  - `ParseBlock(report string) (Block, error)`：取最后一个 ```` ```gofer-review ```` 围栏块；`Block{Coverage []CoverageItem; Findings []Finding}`，字段按设计「评审块字段」表。
  - `Hunks(ctx, dir, base, head, path string) ([]Hunk, error)`：`git diff -U0 <base> <head> -- <path>` 取 head 侧行区间（只对有待定位发现的文件调用；这是清单两次 diff 之外的第三类调用，只在 check 阶段）。
  - `Locate(ctx, dir, head string, f Finding, hunks []Hunk) Location`：`git show <head>:<path>` 取内容，去首尾空白的整行序列逐字匹配，多处命中优先在 hunk 内，仍有多处记 `Ambiguous`；失败 `Unlocated=true`，保留 agent 自报 `line`。
  - `Check(ctx context.Context, m Manifest, reports Reports) Result`：`Reports{A, B, Summary string}` 为各报告正文；在 `m.RepoDir` 里先对核验块的发现取 hunk 并 `Locate`，再统计覆盖；按评审人统计覆盖，核验人声称 reviewed 而评审都没审的单列；`Result` 字段按设计（含 `summary_md`、`parse_errors`、上限 200 条与 `truncated`）。
- 验证: `GOWORK=off go test ./internal/review -run 'TestParseBlock|TestLocate|TestCheck'`；覆盖：块缺失、JSON 坏、多个块取最后一个、提示词回显的说明文字不被误解析、多处命中（hunk 内优先、仍多处记歧义）、未命中保留自报行号、核验人越权声称。
- 完成标准: 用例通过；块缺失时 `Check` 返回结果而非错误。
- 依赖: T1

### T3 内置步 review-scope / review-check

- 文件: `internal/workflowstep/review.go`（新）、`internal/workflowstep/steps.go`（注册两项）、`internal/workflowstep/review_test.go`、`internal/commands/tool_step_test.go`
- 动作:
  - `review-scope`：`With{range, repo, task}`，`dir` 为项目目录（有 `repo` 时进子目录），调用 T1，结果为 `Manifest`。`Validate` 拒绝绝对路径或含 `..` 的 `repo`，并要求清理后仍在项目目录内。
  - `review-check`：从环境变量读 `GOFER_REVIEW_SCOPE_DIR`、`GOFER_REVIEW_A_DIR`、`GOFER_REVIEW_B_DIR`、`GOFER_REVIEW_SUMMARY_DIR`（结果目录），每个目录必须与本 job 的结果目录（`GOFER_RESULT_DIR`）同在一个结果根目录下，否则拒绝；读 scope 的 `result.json`（取 `RepoDir` 等）与各报告的 stdout 文件，调用 T2 的 `Check`。
  - 两步的 `Desc` 与兄弟步一致用英文常量；错误信息随 `i18n.FromContext`。
- 验证: `GOWORK=off go test ./internal/workflowstep -run 'TestReview'`；另跑一次经真实分发的 `gofer tool step review-scope`（`internal/commands` 里的 app.Run 用例，GR110），`GOWORK=off go test ./internal/commands -run TestToolStepReview`（在 TempDir 建 git 仓库、`t.Setenv("GOFER_RESULT_DIR", …)`，经 app.Run 跑完断言 `result.json`）。拒绝用例：`repo` 为绝对路径 / 含 `..`、env 目录不在结果根下、范围解析失败时步骤失败。
- 完成标准: 两步可经 `gofer tool step` 运行，结果 JSON 写入结果目录；`Names()` 含新名字。
- 依赖: T1、T2

### T4 内置模板 review-range 与提示词

- 文件: `internal/job/workflow/templates.go`、`internal/i18n/prompts/{en,zh-CN}/workflow_range_review.md.tmpl`、`workflow_range_verify.md.tmpl`、`internal/i18n/prompts/prompts.go`（新名字与数据结构）、`internal/i18n/prompts/prompts_test.go`（`goldenData` 加两项）、`internal/i18n/prompts/testdata/{en,zh-CN}/` golden、`internal/job/workflow/i18n_templates_test.go`
- 动作: 新模板四步：`scope`（`Uses: gofer/review-scope`，`With: {range: ${vars.range}, repo: ${vars.repo}, task: ${vars.task}}`）→ `reviews`（扇出 `agent_a`、`agent_b`，只读）→ `summary`（只读）→ `check`（`Uses: gofer/review-check`，`env` 传四个结果目录，评审分别用 `${steps.reviews.f1.result_dir}`、`${steps.reviews.f2.result_dir}`）。提示词：清单读 `${steps.scope.result_dir}/result.json`；评审块格式用文字与字段表描述，不写成 gofer-review 围栏；`task` 不进提示词（提示词是构造模板时渲染的，拿不到变量值），改由 `scope` 的 `With: {…, task: ${vars.task}}` 写进清单，提示词用固定文字说明「清单有 `task` 时按它补充重点」；核验沿用 m72y 的不对称标准。
- 验证: 新增 `TestReviewRangeTemplate`（`i18n_templates_test.go`）断言：`scope` / `check` 的 `Uses` 正确、`check` 的 env 含四个目录且评审分别用 `f1`、`f2`、中英提示词都不含 gofer-review 围栏、提示词不含 `${vars.task}`。golden 首次运行会生成文件并失败，人工核对后再跑。`GOWORK=off go test ./internal/i18n/prompts ./internal/job/workflow -run 'Golden|Template|Chinese|Verbatim|ReviewRange'`。中文提示词里的字段名用反引号单独写，避免被「成串英文」检查报出。
- 完成标准: 新模板可解析；中文提示词无英文成句；`review-committee` 的 golden 不改仍通过。
- 依赖: T3

### T5 文档

- 文件: `skills/gofer-usage/references/plans-workflows.md`、`CHANGELOG.md`
- 动作: 内置模板表加 `review-range` 一行与一段用法，并在「内置模板的提示词语言」一句补上 `review-range`（变量、范围三种写法、评审块字段、结果字段、内置排除、前提：核验与 check 需读到 server 结果目录、旧 worker 第一步失败）；CHANGELOG `[未发布]` 新增一条。按 G046 写成通用用法。
- 验证: `GOWORK=off go test ./internal/changelog ./internal/testutil/cjkscan`。
- 完成标准: 两项测试通过；文档不出现个人环境信息。
- 依赖: T4

## 回滚与恢复

- 恢复点：`main` 的 `2da985cd`；全部改动在 `feat/c0vi` 分支，合并用 `--no-ff`，回滚即 revert 该合并提交。
- 无数据迁移、无协议变化；回滚后 `review-committee` 不受影响。

## 人工 Gate

1. 本计划批准（当前）。
2. 合并后的 verify 工作流与发版、push 另行授权。

## 可追溯性

| 设计条目 | 任务 | 验证 |
|---|---|---|
| 范围解析（名词「改动范围」、决策 3） | T1 | TestResolveRange |
| 清单与内置排除、规则 glob（总体方案 1） | T1 | TestBuildManifest、TestMatchGlob、TestLoadRules |
| 评审块、定位、按评审人覆盖（总体方案 4、决策 5） | T2 | TestParseBlock、TestLocate、TestCheck |
| 内置步（决策 2、架构） | T3 | TestReview*、TestToolStepReview |
| `review-range` 模板与提示词（决策 1、总体方案 2–3） | T4 | golden 与模板测试 |
| skill / CHANGELOG（G045/G046） | T5 | changelog、cjkscan |

## 完成 Gate 与剩余工作

- 波次末一次：`GOWORK=off go test ./internal/review/... ./internal/workflowstep/... ./internal/job/workflow/... ./internal/i18n/... ./internal/commands/...` 与 `go vet ./...`。
- 合并后跑 `gofer-verify` 工作流。
- 发版后在 server 本机 runner 上实跑一次 `review-range`（对 gofer 仓库最近的一个区间），核对完成定义 1。
- 剩余（deferred）：PR 评论与增量复审（gofer-m9t2）、`exclude:` 配置、协议级的按步版本检查。
