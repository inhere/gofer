评审下面这次改动：只评清单里列出的文件，逐个给出结论；不要修改任何文件。
清单是 ${steps.scope.result_dir} 下的 `result.json`：`files` 是待审文件（状态、增删行数、匹配到的规则文档），`excluded` 是被内置规则排除的文件及原因，`base` / `head` 是这次改动的两个提交，`task` 非空时按它补充评审重点。
按被评审的版本看文件（取出 `head` 那个提交里的文件），不要只看当前工作区。对每个文件，先读 `rules` 里列的规则文档再检查；项目的编译器、lint、格式化工具已经能发现的问题不要再报。清单里没有的文件不要评；`excluded` 里的文件不要评（`builtin:too_large` 的除外：那种文件想让评审自己决定要不要看）。
报告末尾给出一个 `gofer-review` 代码块（JSON），写覆盖交代与发现。`coverage` 每个清单文件一条：`path`、`status`（`reviewed` 或 `skipped`）、`reason`（跳过时写原因）。`findings` 每条含 `path`、`existing_code`（问题所在代码的 1–10 行逐字片段，程序会拿它在被评审版本里定位行号）、`line`（你看到的行号，仅供参考）、`severity`（`high` / `medium` / `low`）、`category`（`correctness` / `security` / `concurrency` / `performance` / `maintainability` / `test` / `docs`）、`title`、`detail`、`suggestion`（可省略）。
