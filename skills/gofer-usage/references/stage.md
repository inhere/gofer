## stage（工作项流程）

一项实现类工作先开流程，再写设计 / 建 plan / 派实施 job：流程让你和人都看得见「现在在哪一步、还差什么」。

```bash
gofer stage start <issue> [--size feature|small] [--work <id>] [-p <项目>] [--repo <子目录>]
gofer stage status [<work-id>] [--run <n>] # 当前步、步骤条、门禁缺项；--run 只读查看更早的一轮
gofer stage brief [<work-id>] [--step <步>] [--json] # 这一步的任务书：交付什么、门禁缺什么、关联了什么、怎么收尾
gofer stage done [<work-id>]            # 门禁过了进下一步；没过退出码 2，并列出缺什么
gofer stage done --verified "<跑了什么、结果如何>" [<work-id>] # 自证完成 small 流程的验证步
gofer stage back [<work-id>] --reason "…" # 退一步（评审打回；review 步会把本轮未解决批注并入理由）
gofer stage feedback [<work-id>]         # 把本轮未解决批注发给 agent，流程不动
gofer stage blocked [<work-id>] --reason "…" # 标阻塞（之后再 done 解除）
gofer stage approve [<work-id>]         # 人的批准（会话里会被拒绝）
gofer stage finish [<work-id>] [--reason "…"] # 人直接把流程标为走完（不判门禁；会话里会被拒绝）
gofer stage drop [<work-id>] [--reason "…"] # 放弃流程（工作项本身不动）
gofer stage ls [-p <项目>] [--status open|done|dropped|all] # 本项目进行中的流程；已结束的带轮次
gofer stage level record|remind [<work-id>] # 放权等级（只认人；会话里会被拒绝）
gofer stage report [-p <项目>] [--work <id>]  # 「本来会做的」与实际下一步的一致率
```

- **重开是新的一轮**：流程结束（`done` / `dropped`）后对同一工作项再 `stage start --work <id>`，开出第 n 轮（命令会提示「run n」）；上一轮归档、时间线与步骤各自独立，用 `gofer stage status --run <n>` 或 `ls --status done|dropped|all` 随时回看，不会被覆盖。
- **第二轮要重新关联计划**：`plan` / `doing` 步只认**本轮**关联的计划，上一轮的计划不算；新建一个，或对旧计划再 `gofer work link <id> --plan <plan>` 一次就归入本轮。`review` 步同理只认本轮的评审 job，需要新的一次评审（批注的轮次编号接着上一轮往下排）。设计稿是工作项级的，可以沿用。
- 卡片 / 脚本里带的 `expect` 指纹含轮次，旧一轮留下的卡片在新一轮上一律 409 过期，刷新后重取即可。
- 模板：`feature` = design → review → plan → doing → verify → done（默认）；`small` = doing → verify → done。
- `stage brief` 打印**这一步的任务书**，与控制台「交给 agent」派活时用的、`GET /v1/work-items/{id}/stage/brief` 返回的是同一份措辞：工作项与 issue、项目与代码仓库子目录、模板与第几步、这一步要交付什么、门禁缺项（`stage status` 里那几条原文）、已关联的文档与计划、上一次退回原因与本轮评审批注计数（有才写；review 步还把这轮未解决批注逐条列出）、verify 步要跑的验证运行参数，最后是收尾要求（普通步是 `gofer stage done <id>`；review 步要求以结构化结果回报 `decision=pass|fail`，别自己 `done`）。把这段当任务书派给人或 agent 就行，不必自己翻译门禁。`--step` 只能是当前步（别的步服务端拒绝：拿过期步骤的任务书派活容易白干），`--json` 给结构（`step` / `text` / `gate` / `expect` / verify 步的 `workflow`）。
- 控制台的流程详情可以把当前步交给 agent（新 job 或已有会话，任务书就是 `stage brief` 那份）：只是开工，不推进；agent 干完要自己 `gofer stage done`，批准、完成、放弃仍只有人能做。
- 不带 `<work-id>`（位置参数，与 `--work` 等价，两者给得不一致会报错）时作用于当前会话工作项的流程；没有进行中的流程会提示用 `--work`。
- `start` 会把 tracker 里该 issue 的标题作为工作项标题：命令行在本地 tracker 里读（并发上去），server 在镜像里找不到时读项目执行根及其下嵌套仓库的 tracker；都读不到时标题用 issue id。
- `gofer plan create --issue <id>`（或 `--work <工作项>`）会在建完计划后自动做 `work link --plan`；流程还在 design / review 步时只提示不拦。不带这两项时，描述里出现有进行中流程的 issue id 会提示建议的关联命令，项目开了流程而这项工作没有流程会提示先 `gofer stage start`（`--no-stage-hint` 关闭）。
- `gofer work link --doc` 在嵌套仓库目录里给仓库相对路径时，会自动补成相对项目根的路径；已是项目根相对路径的原样发送。
- **设计 / 计划稿开头写 issue id 会自动关联**：流程停在 design / 需要计划稿的 plan 步、这一步的文档角色还没关联时，服务端自己在该流程的代码仓库（含项目根下的嵌套仓库，`tmp/`、`.worktrees/` 下的除外）里找**已提交**的 `docs/design/*.md`（design）或 `docs/plans/*.md`（plan），前 15 行出现该流程 issue id 的就按角色自动关联并写进工作项日志（发言人 `system:stage`）；多个候选取最近提交的那个，已有同角色关联不覆盖，工作区未提交的稿子不算。因此写完稿子把 issue id 写在开头再提交，通常不必再手打 `work link --doc`。
- **没开流程的稿子会在会话里提示一次**：会话所在仓库最近一天（最多 20 个提交）新增或改过的 `docs/design|docs/plans/*.md`，开头写着某个 issue id 而它没有进行中的流程时，这个会话下一轮会看到一行「<文件> 写的是 <issue>，它还没开流程：`gofer stage start <issue>`」；同一会话、同一 issue 只提示一次（重启后不重复），项目关了流程时不提示，只提示不自动开流程。
- `gofer plan show` 在计划属于某个工作项时多一行 `flow:`，显示该工作项的步骤条。
- Web 上流程有自己的页：`/flows` 列表（进行中 / 等我 / 卡住 / 已完成 / 已放弃 / 全部，可搜索与分页）与 `/flows/<work-id>` 整页详情（可点的步骤条、每步的产物、门禁与操作按钮、时间线）。工作项抽屉的「打开流程」、工作项页「流程」看板的卡片、「等我」里的流程卡标题、计划页显示所属流程的地方都能进；开始 / 放弃等写操作仍用下面的命令或详情页的按钮。
- 在有 tracker 的仓库里，`start` 先查 issue id，tracker 里没有就拒绝（防止敲错 id 开出一个找不到的流程）。
- 门禁只看存储事实和 git，不看模型正文。典型缺项与补法：
  - design：`gofer work link <id> --doc docs/design/xxx.md --role design`，且该文件已提交、前 20 行含 issue id；
  - review：人在 web /「等我」批准，或关联的评审 job（`gofer work link <id> --job <job> --role review`）`result_decision=pass`；
  - plan：`gofer work link <id> --plan <plan>`，plan 至少一条 todo（`feature` 还要 `--doc … --role plan` 已提交）；
  - doing：关联 plan 的 todo 全部 done / skipped；
  - verify：有一次 `stage.verify_templates`（默认 `verify`）里的工作流运行，完成时间晚于 doing、且其 `base_sha` 等于或晚于 doing 完成时的 HEAD。内置 `verify` 模板的运行还要求实际跑的命令等于项目的检查命令（去首尾空白后逐字相等），否则不计入；`gofer wf run --template verify` 不给 `--var cmd` 时就用它。检查命令由代码仓库自己声明最省事：在仓库根写 `.gofer/stage.yaml`（`verify_cmd: <bash 脚本>`）并提交；服务端配置 `projects.<key>.stage.verify_cmd` 非空时优先（操作员覆盖）。仓库里的文件按**开流程时的提交**读取（`stage start` 记下起点），之后在分支上改它不生效，也不读工作区未提交的内容；开流程前要先提交该文件，`stage status` 会显示命令来源。项目只用内置 `verify` 且查不到检查命令时，验证步是 `needs_human`（人 `gofer stage approve`）；`verify_templates` 里列的全局目录（`<config-dir>/workflows`）模板不受此限。仓库内（项目 `.gofer/workflows`）的模板 agent 可以改，它的运行**不计入**门禁（门禁说明会写明；`small` 流程开了 `small_self_verify` 时例外，见下面「小流程可以自己验证」）；确需自定义检查时把模板放到 server 全局模板目录。嵌套仓库项目里内置 `verify` 在流程记录的代码仓库（`stage start --repo`）里检出执行：模板变量 `repo`（相对项目根的子目录，不得越出项目根）没给时取当前流程记录的仓库，没有流程时由提交号所在的嵌套仓库决定，都没有则是项目根；运行检出的仓库与流程的代码仓库不一致时不计入。
- `needs_human` 表示这台 server 判不了（项目不在本机、git 读不了）或只有人能给：在 web 控制台或会话外 `gofer stage approve`。
- **小流程可以自己验证**（`projects.<key>.stage.small_self_verify`，缺省 `true`；只认服务端配置，仓库里的 `.gofer/stage.yaml` 不能改它）：`small` 流程的 verify 步还有两条路——① 跑一次仓库内（`.gofer/workflows`）的验证模板、模板名在 `verify_templates` 里且运行包含 doing 的提交；② 自己验证完直接 `gofer stage done --verified "<跑了什么、结果如何>"`（去首尾空白后至少 10 个字符）。自证会在工作项日志里记一条 `stage.self_verified: <文本>`，`gofer stage status` 显示「verify：agent 自证 — <文本>」。这个门的缺项不再是 `needs_human`，门禁说明会同时列出两条路。`feature` 流程、开关为假的 `small` 流程带 `--verified` 会报错（退出码非零），仓库内模板的运行也不计入。
- 项目可用 `projects.<key>.stage.enabled: false` 关掉（关掉后不再提示开流程）。
- 嵌套仓库：项目根下的子目录是另一个独立 git 仓库（外层不跟踪）时，design / plan 文档在它们所在的最近一层仓库里判「已提交」；流程的代码仓库用 `stage start --repo <子目录>` 指定，不指定则取第一个落在嵌套仓库里的设计 / 计划文档所在仓库，doing 完成提交与 verify 的祖先判断都在该仓库里做；`stage status` 显示 `repo`。

### 收尾：流程走完自动收工作项，issue 先关则出卡

- **流程走到 done、关联 issue 又都已关闭**时，gofer 自己把工作项置为完成（日志发言人 `system:stage`），不用再手动收。顺序不限：issue 后关（tracker 同步 / 服务端改状态）时，该 issue 在服务端写成已关闭的那一刻就会收（不必等后台刷新）。**判断依据是服务端的 tracker 镜像**：容器里 `gofer issue close` 只写本地仓库，要靠自动同步（`auto_sync`，默认开）或 `gofer repo sync` 推到服务端，镜像里还是 open（或没有该 issue）就不会收。`stage done` / `stage status` 的结束提示会说明当前是等同步还是等刷新。`status_source` 不是 `auto`（人设过状态）或没有关联 issue 的工作项不动。镜像里**根本没有**某条关联 issue（仓库 `auto_sync` 关了、镜像停在旧状态）时，工作项详情（web 详情页 / `gofer work show`）多一行 `mirror: ! …`，写明去哪个仓库 `gofer repo sync`，「等我」里另有一条合并提示卡（`kind=work.mirror_missing`，多个工作项合成一条，列出工作项与 issue）；同步后再点开详情就只剩正常内容，工作项随即自动收尾。
- **issue 全部已关闭后，工作项不再随会话活动变**：状态停在当前值（日志记一条「关联 issue 均已关闭，不再随会话活动变化，等待收尾」），会话再怎么跑也不再派生为进行中 / 等我；人的状态照样优先。之后流程走完仍由 gofer 自己收尾；流程停在中间则出下面的 `orphan` 卡。
- **issue 全部已关闭、流程却还在中间**（active 或 blocked）时，「等我」出现一张卡（`subtype` 为 `orphan`，写明 issue 与所在步骤），两个出口：
  - 「直接完成」= `gofer stage finish [<work-id>] [--reason "…"]`：流程直接标为 done，不判当前步门禁，日志记下停在哪一步与理由；
  - 「放弃流程」= `gofer stage drop`。
  两个动作都只认人（会话里与 job 凭据都会被拒绝）。工作项详情页的流程条在同样状态下也显示这两个按钮。工作项已被标为完成 / 放弃而流程还开着（视图字段 `item_closed`）时，流程条同样显示这两个按钮；进行中的流程平时也有「放弃流程」。
- **人把工作项标成完成 / 放弃时，进行中的流程一起收尾**：人（用户凭据、不在会话里）执行 `gofer work set <id> --status done`（或 web / `PATCH /v1/work-items/{id}`）时，该工作项进行中的流程按 `stage finish` 同一路径结束，日志理由为「工作项被标完成」；设为 `dropped` 则按 `stage drop` 放弃流程。会话 / job 设置状态不动流程。
- **工作项结束就解绑会话**：进入 `done` / `dropped`（人设的、或流程走完的自动收尾）时它的「当前」会话移到历史，之后那会话的活动不再写到这个工作项上。该会话下一轮会收到一行 `[gofer · 流程]` 提醒「当前没有工作项；开始新工作先执行 `gofer stage start <issue>`（小改动加 `--size small`）」，只说一次；不会为它自动开流程或建工作项，要接着干活就自己 `stage start`（详情见 [work-items.md](work-items.md)）。
- 派发（`stage dispatch`）提交 job 之后、关联到流程时会再核对一次流程指纹：这期间流程变了就返回 409 并取消刚提交的 job；关联写入失败时同样取消该 job 并报错，不会留下与流程失联的 job。流程结束后、下一轮开始前做的 `work link --plan` 在开新一轮时记为新一轮的计划，第二轮的计划门禁认它。

### 放权等级与「等我」卡

- 等级有两档：`record`（默认）只记录，`remind` 在记录之外，下一步属于 agent（design / plan / doing / verify）时给工作项的 current 会话送一轮「继续下一步：<步骤>」（系统前缀 `[gofer · 流程]`）。review 等人批准、done 没有下一步，都不送；`done` 没推进（门禁没过）时不重复送。合并、推送、发版永远要人，没有「自动推进」档。
- 两档都在步骤变化时把「本来会做的动作」写进工作项日志（`stage_action`），`gofer stage report` 拿它和随后实际发生的下一步对比，按动作、按规则给一致率（最近 20 条已定论的动作）。报告只供人决定要不要放权，不会自动升档。
- 收到「继续下一步」的提醒后照常工作：做完执行 `gofer stage done`，要回退或卡住用 `back` / `blocked`。「继续」那一轮只带这一行流程提醒（不再叠每回合的流程行）。会话离线时，坐在 seat 上的会话由 seat 的补发队列在上线后补送（步骤已变则丢弃），其余离线会话只在日志里记「未送达」，下一轮的流程提醒行照样会带上当前步。
- 人这一侧：review 等批准、门禁判不了、verify 失败、issue 已关闭而流程还在中间，都会作为「等我」卡出现（批准 / 附意见退回，最后一种则是直接完成 / 放弃流程）；agent 不需要也不能替人批准。verify 失败卡按门禁同一口径归属：只有这次运行的 base 提交包含本工作项 doing 完成时记录的提交，才给该工作项挂卡（同一项目里其它停在 verify 步的流程不会再连带出卡）。

### 评审批注与轮次

- 人在文档阅读页对设计 / 计划文档的一段文字加批注（意见 `comment`、建议改成 `change`、问题 `question`）。从工作项上下文里打开文档时，批注挂到该工作项当前评审轮次；直接打开的文档，批注只挂文档。文档链接会自动带上工作项：从工作项流程条、「等我」的流程卡、属于某流程的计划页的描述 / 待办说明里点开的文档，都带 `work=<工作项>`。
- 每次进入 review 步记为一轮，并记下该轮关联的设计 / 计划文档所在提交。`gofer stage status` 在有批注时多一行 `review annotations (round N): M total, K unresolved`。
- review 步退回（`gofer stage back`，web 上的「退回」）时，本轮未解决批注会汇总成「评审意见（第 N 轮，M 条）」（位置、所在章节、原文、意见 / 建议）接在退回理由后；控制台 / HTTP 在有未解决批注时理由可以留空（`gofer stage back` 仍要求 `--reason`）。汇总同时送给工作项的 current 会话（会话离线而坐在 seat 上则进补发队列）；没有会话时若关联过评审 job 且它还能接话就送给它；都没有则日志记一笔，并在人的「等我」里出现一张说明卡（回到 design 步、再次进入 review 后消失）。
- 不一定等到退回：`gofer stage feedback [<work-id>]`（阅读页带 `work=` 时侧栏的同名按钮）把本轮未解决批注现在就发给 agent——同一份汇总、同一条送达链（current 会话 → 评审 job → 「等我」卡），但流程步、状态与轮次都不变，人还在评审时可以边看边提。输出说明发给了谁、共几条；本轮没有未解决批注时服务端拒绝（409）。重复发送是允许的（按钮会改口成「再发一次」）。
- 收到汇总后按条修改并提交，再 `gofer stage done`；改完的批注由人在阅读页标「已解决」。批注按原文加前后文定位，文档改动后找不到原文的标为失位（仍保留原文）。人在阅读页选中的是渲染后的文字（行内代码、加粗、链接文字不带标记），建批注时原样匹配不到会按同一套规范化（去行内标记、链接只留文字、空白合一）再找一次。
- agent 读取批注与差异：HTTP `GET /v1/work-items/<id>/annotations?round=N`、`GET /v1/work-items/<id>/review-rounds`、`GET /v1/work-items/<id>/doc-diff`（两轮之间的文档行级 diff），字段见 `docs/reference/http-api.md`。没有 `gofer doc annotate` 这类命令：批注由人在 web 上做。
