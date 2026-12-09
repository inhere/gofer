<!-- template_id: design; template_version: 1.2.0 -->
# 评审覆盖清单与结构化发现 设计

> 状态：Draft 0.1 / 待人工计划批准
> issue：gofer-c0vi（前置 gofer-m72y 已完成；后续 gofer-m9t2 PR 评审模板依赖本设计）
> 思考模式：RIGOROUS。核心目标：评审有明确的「该审哪些文件」，结束时能看出每个文件审了没有；发现带文件、行号、严重度，能被程序读取。scope freeze：`review-committee` 增加可选的改动范围，gofer 用确定性工具生成清单、匹配规则、核对覆盖、定位行号；不调模型、不发 PR 评论、不做增量复审（属 gofer-m9t2）、不改 job / 工作流存储结构。review budget：一轮合并轴评审，无 `CORE_BLOCKING` 即停。

## 修订记录

| 版本 | 日期 | 作者 | 摘要 |
|---|---|---|---|
| 0.1 | 2026-12-09 | Claude | 初稿 |

> 仅语义变化递增版本；纯 identity/provenance/元数据纠正沿用原版本，并在 Git/进度记录中留痕。

## 背景与目标

`review-committee` 现在只拿一句自由文本的评审对象：没人知道评审到底看了哪些文件，发现是 markdown 列表，行号靠 agent 自己写、常常不准，也没法被后续步骤（去重、发 PR 评论、评测）读取。参考材料（WP `docs/refer/2026-12-09-open-code-review-analysis.md`）的做法：文件清单、规则匹配、行号定位都用代码做，模型只做判断。

用户可见结果：

1. 给 `review-committee` 传一个改动范围（如 `main..feature`、某个提交），评审 agent 收到确定的待审文件清单（被排除的写明原因）和每个文件该看的规则文档。
2. 工作流最后一步输出覆盖情况（每个文件：审过 / 跳过及原因 / 没交代）和结构化发现（文件、gofer 定位的行号、严重度、类别），存成 JSON 文件。
3. 不传范围时行为与现在一致。

## 名词

- **改动范围（range）**：`<base>..<head>`、单个提交（等价于 `<提交>^..<提交>`）或分支名（等价于 `merge-base(默认分支, 分支)..分支`）。
- **清单（manifest）**：gofer 从范围算出的 JSON：起止提交、待审文件（状态、增删行数、匹配到的规则文档）、被排除文件及原因。
- **评审块**：评审 / 核验报告末尾的一个 ```` ```gofer-review ```` 代码块（JSON），写覆盖交代与发现；沿用现有 ```` ```gofer-todos ```` 块的约定方式。
- **核对（check）**：读清单与核验人的评审块，算覆盖、按 `existing_code` 定位行号，输出结果文件。

## 范围与非目标

范围：

- `review-committee` 新增可选变量 `range`；有值时链上多两个 exec 步：开头 `scope`、结尾 `check`。
- 新命令组 `gofer tool review scope` / `gofer tool review check`（G033：小工具放 `tool` 下），离线运行，只用 git 与文件，不连 server。
- 评审 / 核验提示词在有清单时附加：清单文件路径、评审块格式要求。
- `.gofer/review-rules.yaml` 的 glob 匹配由 `scope` 确定性完成，结果写进清单（m72y 里留给 agent 自己读的部分，有范围时改由 gofer 做）。
- skill reference 与 CHANGELOG。

非目标（deferred）：

- PR 评论、增量复审、去重（gofer-m9t2）。
- 大改动分组并行评审；按 token 切分。
- 把评审发现自动建成 issue（现有 `job findings --create-issues` 针对「范围外发现」小节，不改）。
- 修改 job / 工作流的数据库结构；结果只是 job 结果目录里的文件。

## 已确认事实与规范

- 内置模板在 `internal/job/workflow/templates.go`（`review-committee`：`reviews` 扇出 → `summary`）；步骤支持 `cmd`（exec，argv）与 `${steps.<step>.result_dir}` 引用；评审报告经结果目录传递，不插进命令行。
- 提示词模板在 `internal/i18n/prompts/{en,zh-CN}/workflow_{review,verify}.md.tmpl`，有 golden 测试与「中文提示词不夹英文」测试。
- `internal/job/findings.go` 的 `ParseFindings` 解析「范围外发现」小节，与评审发现无关，不复用。
- 仓库里没有支持 `**` 的 glob 库（`go.mod` 无 doublestar）；`path.Match` 不支持 `**`。
- 规范：G021/G022（入口薄、依赖单向）、G024（新子域升包判据）、G033、G045/G046、SR1403、SR1405、GR104、GR110。

## 总体方案

```text
range 为空：reviews → summary                         （与现在相同）
range 有值：scope(exec) → reviews → summary → check(exec)
```

1. **scope**：`gofer tool review scope --range <range> [--rules .gofer/review-rules.yaml]`，在项目工作目录运行，输出清单 JSON 到 stdout（即结果目录里的 stdout 文件）：
   - 用 `git diff --numstat` / `--name-status` 取改动文件。
   - 排除并写原因：二进制、删除的文件、常见锁文件与生成文件（`go.sum`、`package-lock.json`、`*.pb.go`、`dist/`、`vendor/`、`node_modules/`）、单文件改动超过阈值（默认 2000 行，记 `too_large`，仍列出供人决定）。
   - 规则：读规则文件（不存在则跳过），按 glob（支持 `**`）给每个文件挂上匹配的规则文档路径。
   - 范围解析失败 → 非零退出，工作流在第一步失败并给出原因。
2. **reviews**：提示词附加「先读清单文件 <路径>；只评清单里的文件，按每个文件列出的规则检查；报告末尾附 gofer-review 块：每个清单文件一条 coverage（reviewed / skipped + 原因），每条发现一项」。
3. **summary**：核验提示词附加「合并后的发现与覆盖也写成 gofer-review 块；被否决的不进块」。
4. **check**：`gofer tool review check --manifest <scope 的 stdout> --report <summary 的 stdout>`：
   - 解析最后一个 gofer-review 块；块缺失或 JSON 无效 → 输出说明，退出码 0（核对失败不应让已完成的评审变成失败，结论里写「未能核对」）。
   - 覆盖：清单里每个文件的状态（reviewed / skipped / missing），算覆盖率。
   - 定位：每条发现按 `existing_code` 在 head 版本该文件中逐字匹配（先比较去掉首尾空白的整行序列，命中多处时优先落在改动 hunk 内的那处），得到 `line_start` / `line_end`；匹配不上记 `unlocated`，保留 agent 给的行号作参考。
   - 输出：stdout 一份人能读的 markdown 摘要（覆盖表、按严重度排列的发现），结果目录写 `review-result.json`。

**评审块格式**（JSON，字段少而固定）：

```json
{
  "coverage": [{"path": "internal/x/a.go", "status": "reviewed"}, {"path": "web/b.ts", "status": "skipped", "reason": "..."}],
  "findings": [{
    "path": "internal/x/a.go",
    "existing_code": "if n > max {",
    "line": 42,
    "severity": "high|medium|low",
    "category": "correctness|security|concurrency|performance|maintainability|test|docs",
    "title": "一句话问题",
    "detail": "为什么是问题、什么场景下出错",
    "suggestion": "可选：怎么改",
    "verdict": "confirmed|unverified"
  }]
}
```

`verdict` 只由核验人填；评审人不填。

## 架构

- 代码组织：
  - 新包 `internal/review`：清单（git 调用、排除规则）、规则文件与 `**` glob 匹配、评审块解析、行号定位、覆盖计算。它是自洽的新子域，只依赖标准库与 git 命令，不 import job / workflow（G024 判据：域自洽、无反向依赖）。
  - 命令 `internal/commands/tool_review.go`：只做参数绑定与调用（G021），gcli 参数声明后按名取值（SR2003），带一个经真实分发的测试（GR110）。
  - 模板：`templates.go` 按 `range` 是否为空生成两种步骤链；提示词增加两段可选文字（模板条件分支，中英各一份）。
- 参照：exec 步与结果目录传递沿用现有 `verify` 内置模板；代码块约定沿用 `gofer-todos`（`internal/job/plan_rules.go`）。

## 关键流程

```text
gofer wf run --template review-committee -p <project> --var task="..." --var range=main..feat
  scope   : gofer tool review scope --range main..feat          → stdout = manifest.json
  reviews : 读 manifest；评审；报告末尾 gofer-review 块              （扇出两路，只读）
  summary : 读两份报告与 manifest；核验；汇总 + gofer-review 块        （只读）
  check   : gofer tool review check --manifest … --report …     → 摘要 + review-result.json
```

## 安全、数据、运维与回滚

- 工具只读 git 与文件，不写仓库、不连网络；`range` 作为一个 argv 元素传给 git，并拒绝以 `-` 开头的值，防止被当成选项。
- 规则文件里的 `doc` 路径只作为文字写进清单，工具不读也不执行它们。
- 无存储结构变化；回滚即还原模板与命令，已有的 `review-committee` 调用不受影响（`range` 为空时步骤链不变）。
- exec 步在 worker 上运行时依赖该 worker 的 gofer 带有新命令：旧 worker 上 `scope` 步会因未知命令失败，失败信息直接可见；不做版本协商。
- **暴露度**：Full（gofer 有公开发布）；不涉及 Secret、权限或出机器动作。

## 决策

1. 确定性的部分（清单、规则匹配、覆盖、行号）全部由 gofer 命令完成，agent 只做判断。
2. 结构化发现放在报告里的一个 JSON 代码块，不新增接口或数据库字段。
3. 核对失败（块缺失、JSON 坏）不让工作流失败，只在结果里说明。
4. `range` 可选，不传时完全保持现有行为。
5. 自己实现最小的 `**` glob 匹配，不引入新依赖（SR1403）。

## 待确认事项

1. 覆盖率低（有文件没交代）时是否要让 `check` 步失败？建议不失败，只在摘要顶部标出，留给人判断。
2. 排除列表是否需要可配置（规则文件里加 `exclude:`）？建议本期先用内置列表，有实际需要再加。

## 结论与人工计划 Gate

本设计只扩展 `review-committee` 与新增两个离线工具命令，不动存储与接口。待用户确认待确认事项并批准后写实施计划；实施派 suga，我审核。
