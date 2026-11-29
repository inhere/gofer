# 配置入库 P2/P3 实施计划

> issue：gofer-jdbo（P1 为 gofer-nhh7，已交付并关闭）
> 设计：`docs/design/2026-11-03-config-into-db-design.md` Draft 0.11（第 9、10 轮复核意见已吸收；§「待确认事项」7 项用户 2026-11-29 已确认按推荐）
> 状态：**已批准**（用户 2026-11-29：「计划批准，按推荐」，D1–D4 均按推荐）。

## 0. 计划级决定

1. **分两次发版**。P2：存储、合并加载、写入分流、`init` 与离线命令、`config migrate` / `export`、CLI 改读 server、web 入口；「进 DB：可热载」这批字段入库。P3：「进 DB：改了要重启」这批（`StagePending`）、高危字段（hooks、triggers、`update`、`mcp_servers`、`http_proxy`、`trusted_proxies` 及条目内高危字段）入库与 `/v1/config/exec/*`、worker token 改哈希。P2 发版后在本机跑满一周再开 P3。
2. **文件模式零变化是硬门槛**。没有存储标记的部署，升级前后有效配置逐项一致（T1 的对照测试在每个任务合入时都要过）。
3. **核心改动给 sonnet，其余给 suga**（存储、加载、写入事务、鉴权、init / 离线命令是核心）。每个任务一个 worktree，审查后 `--no-ff` 合入。
4. **schema 改动按 G057**：只做追加迁移；发版后补 `schema-v*.sql`。改路由同步 `go generate` 权限文档并跑 httpapi 全包。

## 1. 现状要点（2026-11-29 代码）

- 加载：`config.Load` 内部 `decodeConfig → applyConfigExtends → ApplyDefaults（首次取 authored）→ validate`；之后 overlay（启动 `serve.go`、reload `core.go` 两处）→ `ApplyStoredCallers` → `agent.Resolve` → `InjectDefaultProject`。
- 直接调用 `config.Load` 的非测试代码约 36 处、28 个文件，集中在 `internal/commands`（repo / config / serve_management / project / job / hook 等），另有 `servicemgr` 升级预检两处、`core` 一处。
- `agent skill`、`agent rule` 直接 `jobstore.Open`（读写 + 迁移），server 运行时也能执行。
- P1 已有：`auth_callers`、`config_audit`（90 天）、`OpenExistingForRepair`、`auth caller repair --offline`；`admin_audit` 记写路由审计。
- `init` 现在用 `os.WriteFile` 覆盖、只 `os.Stat` 判断文件是否存在，并往文件写 `default` 项目。

## 2. 任务

| # | 内容 | 执行方 | 依赖 | 期 |
|---|---|---|---|---|
| T1 | **摸底与钉住**：① 现有加载顺序与 `authored` 内容的对照测试；② 文件模式「升级前后有效配置一致」的对照测试（用 `config/*.example.yaml` 与几份典型配置）；③ 字段策略表扩成「归属 / 可写 / 生效时机 / secret / 字段例外」五列，覆盖全部键，反射守护测试与「敏感键名必须有评估行」测试；列出执行类 project 字段；④ `config.Load` 与直接 `jobstore.Open` 调用点清单，每处定去向（合并 / 改走 server / 只读 / 不变），写进本计划附录 | sonnet | — | P2 |
| T2 | **存储层**：`config_entries`、`config_store_meta` 两张表；表分类清单与守护测试；`jobstore.Probe`（`mode=ro`、不迁移、缺表按空）；库锁（Unix `flock` / Windows `LockFileEx`，serve 取锁带 30 秒有界重试，daemon 在子进程取，取锁出错拒绝启动） | sonnet | T1 | P2 |
| T3 | **合并加载**：`config.LoadMerged(path, entries)`（把 `ApplyDefaults` / `validate` 拆出 `loadFile`）、`ApplyEntries` / `SplitForStore`、字段例外的合并与剔除、`refs` 开关、来源标记（`Clone` 复制）；启动与 reload 两条路径改用它；启动时的标记与库 id 核对（先 stat 再开库）；受管升级预检改为只读合并校验（不取锁） | sonnet | T2 | P2 |
| T4 | **写入分流**：`Core.Update` 按条目来源分写 DB / 文件（文件先写齐临时文件、复制权限、跟随符号链接，全部 rename 后提交事务，失败恢复）；`fileProjection`；`config_audit` 记打码前后值；普通 `config.write` 拒绝「只从文件读」字段；文件来源条目在 web 的写入行为不变 | sonnet | T3 | P2 |
| T5 | **init 与离线命令**：设计「init server」五步（目标库判定、含 include 的标记检测、Probe 各分支、临时文件 + rename、不写 `default` 项目）、`--adopt-store`；`config store rebuild|show --offline`、`config doctor --offline`、`config entry rm --offline`；全部持库锁；`agent skill` / `agent rule` 等直接开库的命令按 T1 结论改 | sonnet | T2、T3 | P2 |
| T6 | **迁移与导出**：server 侧 `config migrate [--dry-run]`（前置检查、`token_env` 在 server 进程内取值、同事务写条目与 id、改写文件加标记、前后有效配置核对不一致回滚、备份权限收紧）；`config export [--include-secrets]`（根管理员）；对应路由登记与权限 | sonnet | T4 | P2 |
| T7 | **CLI 改读 server**：按 T1 清单，会静默答错的命令改为经 server 读、读不到明确报错；`gofer project add` 改走 API | suga | T3 | P2 |
| T8 | **web（P2）**：所有配置字段显示来源（文件 / DB / 被文件遮蔽 + 清理 DB 值）；agent 表单补 `can_submit` / `submit_agents` 与 `env`（打码字段 PUT 保留原值）；roles 编辑（新写接口由 T4 一并加）；存储模式状态与迁移入口说明 | suga | T4、T6 | P2 |
| T9 | **文档（P2）**：skill `references/server-config.md` 等、`docs/reference/http-api.md`、最小配置示例与 `config/*.example.yaml`、`docs/capabilities.md`、CHANGELOG；发版说明写回退要求（回退前恢复迁移前备份、取消入库用户名下的 schedule 与计划） | suga | T5–T8 | P2 |
| T10 | **P2 验收与发版**（我）：verify；真实环境：新装只写核心配置 → web 建用户、开 `can_submit`，不改文件不重启；已有部署升级不迁移、有效配置一致；`migrate` 前后一致；回退到 P1 版本按文档恢复；受管升级；init 各分支（含 `--force`、include 里的标记、`GOFER_CONFIG_DIR` 不一致、server 在运行）；库锁在 Windows 主机与容器里都实测 | 我 | T1–T9 | P2 |
| T11 | **需重启字段**：`StagePending`（持 `updateMu` 只写 DB 不发布、reload 用启动值、界面「重启后生效」）；`server.governance` 的生效时机实测后定 | sonnet | P2 发版 | P3 |
| T12 | **高危字段入库**：权限 `config.exec.write`（危险、默认只根管理员、通配符不匹配、不可授会话）、`/v1/config/exec/*`、条目内高危字段的写入拒绝、hooks / triggers / `update` / `mcp_servers` / `http_proxy` / `trusted_proxies` 入库；审计 | sonnet | T11 | P3 |
| T13 | **worker token 哈希**：认证比对与 `serve/worker_enroll.go` 登记写入同时改；迁移已有明文 | sonnet | P2 发版 | P3 |
| T14 | **web 与文档（P3）**：高危配置页、需重启标记、skill 与 http-api 同步 | suga | T11–T13 | P3 |
| T15 | **P3 验收与发版**（我）：需重启字段重启前后、高危权限拒绝与审计、worker 重连、回退 | 我 | T11–T14 | P3 |

## 3. 每项验收

- 每个任务合入时：T1 的文件模式对照测试必须通过；改 schema 的补 G057 升级用例；改路由的跑 httpapi 全包并更新权限文档。
- 关键判定做反向验证：标记检测（含 include）、目标库比对、`has_data` 判据、库锁互斥、字段例外拒绝、文件优先、停用用户在合并后仍被拒、读 `auth_callers` 失败时整次 reload 失败。
- 崩溃窗口用可注入的故障点测试（建库后 / rename 前、rename 后 / 提交前）。
- 设计「结论与人工计划 Gate」一节的验收清单逐条在 T10 / T15 勾掉。

## 4. 决策点（请确认，均有推荐）

- **D1 设计 0.11 的 7 项新定**（设计「待确认事项」）：**已定**（用户 2026-11-29：7 项都按推荐）。
- **D2 分两次发版**（P2 / P3，P2 稳定一周再做 P3）：**已定，按推荐**。另一个选项是 P2 再拆成「存储 + 加载 + 写入 + init」与「migrate + web」两次发，风险更低但多一轮发版。
- **D3 受管升级是否用候选二进制做校验**：**已定，按推荐**：P2 不做，只用当前运行的升级助手做只读合并校验；候选二进制新增字段的校验留到真碰到问题再加。
- **D4 直接开库的 CLI（`agent skill` / `agent rule` 等）**：**已定，按推荐**：改走 server API，server 不在时报错；另一个选项是保留直接开库但持库锁（server 运行时就用不了）。

## 附录：调用点清单

> T1 产出（2026-11-29，HEAD 之后用 `grep -rn 'config\.Load(' / 'jobstore\.Open'` 非测试代码逐项核对；行号只是定位，改动后请重新 grep）。
> **去向取值**：`合并`＝改用 `config.LoadMerged`（文件 + DB 条目 + 用户）；`改走 server`＝文件模式照旧读文件，存储模式（`cfg.HasStoreMarker()`）必须经 server API 读写，server 不在时明确报错（不回落到文件）；`只读`＝经 `jobstore.Probe` / 只读合并，不取库锁不迁移；`不变`＝只读启动必需项（addr、token、log、storage、include），文件里永远有。
> **⚠**＝存储模式下 server 运行时会静默读到旧值 / 错值（T7 要改的）。`config.Load` 之外的 `config.LoadWithOverrides`、`jobstore.Open` 类入口一并列出。

### A. `config.Load` / `LoadWithOverrides`（非测试代码）

| # | 位置 | 命令 / 函数 | 读的字段 | 去向 | ⚠ 静默答错 |
|---|---|---|---|---|---|
| 1 | `internal/commands/agent.go:113` | `loadAgentRegistry`（`agent list --local` / `detect` / `show`） | `agents` + 内置模板 | 改走 server（`list` 已有 server 分支；`detect`/`show` 补；`--local` 明确只看文件与模板）（T7b 已改：`show`/`detect`/`list` 本地分支存储模式下经 `GET /v1/config` 的 agents 视图；`detect` 的 PATH 探测仍在本机） | ⚠ `detect`/`show` 与 `list` 本地分支漏 DB 里的 agent |
| 2 | `internal/commands/agent_mcp.go:88` | `loadMCPInfos`（`agent mcp list/show`） | `mcp_servers` | 改走 server（已有 server 分支，本地分支仅文件模式用） | ⚠ 本地分支漏 DB 条目 |
| 3 | `internal/commands/agent_rule.go:102` | `openLocalRuleStore`（`agent rule *`） | `ResolveDBPath` | 改走 server（D4；与 #J1 同一处） | ⚠ 绕过 server 直接写库 |
| 4 | `internal/commands/agent_skill.go:130` | `openLocalSkillStore`（`agent skill *`） | `server.skill_limits`、`ResolveDBPath` | 改走 server（D4；与 #J2 同一处） | ⚠ 同上，且读不到 DB 里的 `skill_limits` |
| 5 | `internal/commands/auth_caller.go:663` | `runAuthCallerRepair`（`--offline`） | `ResolveDBPathChecked` | 不变（T5 加库锁，server 在用库时拒绝；与 #J3 同一处） | — |
| 6 | `internal/commands/brief.go:53` | `briefLanguage` | `LanguageFor(project)`（`server.language`、`projects.*.language`） | 改走 server（brief 已连 server，从 server 取语言）（T7b 已改） | ⚠ 语言静默落回默认 |
| 7 | `internal/commands/config.go:949` | `printClientConfigInfo`（`config info`，client 模式） | `server.addr` | 不变 | — |
| 8 | `internal/commands/config.go:972` | `printServerConfigInfo`（`config info`） | `SourceFiles`、`server.path_view/web_enabled/addr`、`SectionSources`、`runners/projects/agents` 计数、`ResolveDBPath` | 只读（只读合并后再计数；文件来源信息保留） | ⚠ 三个计数只数文件条目 |
| 9 | `internal/commands/config.go:1103` | `runConfigShow`（`config show <project>`） | `projects`、`ResolvedResultSubdir/ExchangeSubdir` | 改走 server（T7b 已改：`GET /v1/config` 取 `projects[]`，子目录已解析；server 不在时明确报错） | ⚠ 项目只在 DB 时报「找不到项目」 |
| 10 | `internal/commands/config.go:1638` | `reportProjectLevelDuplicates` | `projects` | 只读 | ⚠ 漏掉 DB 项目 |
| 11 | `internal/commands/dual_mode.go:57` | `hasLocalServerConfig`（所有双模命令的分流） | `len(projects)>0`、`RunMode` | 不变 + 补一条：有存储标记即视为本地 server 配置 | ⚠ 存储模式非 server 角色节点 `projects` 为空 → 误判成「无本地配置」→ 改走远端 |
| 12 | `internal/commands/doctor.go:151` | `collectDiagnostics`（`doctor` 诊断包 `config.json`） | 整份配置（打码） | 只读（文件部分 + 标注「DB 条目未含」；server 在线时附 `GET /v1/config`） | ⚠ 诊断包缺 DB 条目 |
| 13 | `internal/commands/hook.go:118` | `runHook`（会话 hook，每次 agent 调用都跑） | `session.*` 三项（progress / auto_relay_idle / stop_job_wait） | 改走 server（register/heartbeat 响应下发；不可达时用默认并不报错，hook 不能阻塞）——**T7b 未做，留待 hookrelay**（协议侧，另行处理） | ⚠ 静默用默认值 |
| 14 | `internal/commands/hook.go:235` | `runPreToolUseHook` | `projects`（cwd → 项目 key，用于记忆范围） | 改走 server（项目解析接口）（T7 已改） | ⚠ 匹配不到项目 → 记忆范围错 |
| 15 | `internal/commands/init_workspace.go:148` | `existingDefaultHostPath`（`init --force`） | `projects.default.host_path` | 不变（T5 重写 init，不再写 `default` 项目，本函数随之删除） | — |
| 16 | `internal/commands/job.go:1656` | `newClient` | `server.addr/token` | 不变 | — |
| 17 | `internal/commands/job.go:2050` | `autoDetectJobProject`（`job run`、`schedule` 等） | `projects`（cwd 匹配、`InjectDefaultProject`） | 改走 server（项目解析接口）（T7 已改） | ⚠ cwd 匹配不到项目，job 静默落到 `default` |
| 18 | `internal/commands/mcp.go:135` | `runMcp`（standalone） | 整份配置 → `core.Build` | 合并（只读合并，不取库锁） | ⚠ 现在只看文件 |
| 19 | `internal/commands/project.go:139` | `loadRegistry`（`project add/rm/edit/enable…`） | `projects`，并写回文件 | 改走 server（`project add` 改走 API，设计已定）（T7 部分已改：`add` 经 `PUT /v1/projects/{key}`；T7b 补齐 `rm` 经 `DELETE /v1/projects/{key}`、`add -i` 同 `add`。本仓库没有 `project edit` / `enable` 子命令） | ⚠ 写进文件但 server 以 DB 为准：被遮蔽或不生效 |
| 20 | `internal/commands/project.go:208` | `localProjects`（`project ls` 本地） | `projects`、`InjectedProjects` | 改走 server（`--remote` 已有）（T7 已改） | ⚠ 漏 DB 项目 |
| 21 | `internal/commands/repo.go:380` | `primeSynthesisCitationEnabled` | `memory.synthesis.prime_citation` | 改走 server（T7b 已改：短超时软读，取不到保持默认 off、不阻塞） | ⚠ 静默 false |
| 22 | `internal/commands/repo.go:387` | `deploymentLang`（`repo prime`） | `ProjectForPath`、`LanguageFor`、`Language` | 改走 server（T7b 已改：`GET /v1/config` 的 `server.language` + `projects[].language`，cwd 经 `client.MatchProjectPath` 匹配；软读） | ⚠ 语言 / 项目匹配 |
| 23 | `internal/commands/repo.go:448` | `managedBlockLanguage`（`repo init`） | 同上 | 改走 server（T7b 已改：同 #22，root 匹配项目） | ⚠ 同上 |
| 24 | `internal/commands/repo.go:662` | `primeServerTarget` | `server.addr`（不变）+ `ProjectForPath` | `addr` 不变；项目 key 改走 server（T7 已改） | ⚠ 项目 key 为空 |
| 25 | `internal/commands/repo_projectkey.go:37` | `bindTrackerProjectKeyWith` | `ProjectMatchForPath` | 改走 server（同文件已传入 `fetchServerProjects`）（T7 已改：存储模式直接取 server 列表） | ⚠ 匹配不到 |
| 26 | `internal/commands/serve.go:196` | `serveHealthURL` | `server.addr` | 不变 | — |
| 27 | `internal/commands/serve.go:256` | `runServe`（serve 启动） | `log.*`（日志先于开库）；整份配置交给 `serve.Start` | `log` 部分不变；`serve.Start` 内改合并（T3：开库→合并） | — |
| 28 | `internal/commands/serve_management.go:227` | `runServeRegister` | 只判断文件存在 | 不变 | — |
| 29 | `internal/commands/serve_management.go:517` | `inspectManagedStatus` | `server.addr/token…` | 不变 | — |
| 30 | `internal/commands/serve_management.go:654` | `managedApplicationLog` | `log.file/dir` | 不变 | — |
| 31 | `internal/commands/serve_token.go:287` | `managedAuthTokenStatus` | `server` 令牌来源 | 不变（根管理员留文件；DB 用户令牌本来不在这里展示） | — |
| 32 | `internal/commands/stage_remind.go:66` | `stageEnabledFor` | `StageEnabledFor`、`projects` | 改走 server（T7b 已改：`GET /v1/config` 的 `projects[].stage.enabled`；软读，取不到就不提示） | ⚠ 静默按默认处理 |
| 33 | `internal/commands/template.go:175` | `templateProject` | `project.ResolveByCwd` | 改走 server（T7 已改） | ⚠ project 为空 → 列全局模板 |
| 34 | `internal/commands/tool.go:642` | `runToolHookTest` | `server.decision_hooks` | 只读（读合并后的 hook 定义；hook 在本机试跑） | ⚠ hook 只在 DB 时报「不存在」 |
| 35 | `internal/commands/worker.go:191` | `runWorkerAdd` | `server.update`（取 worker 二进制的更新源） | 改走 server（T7b 已改：`GET /v1/config` 的 `server.update`；server 不在时明确报错，注册已成功但不会从不明来源取二进制） | ⚠ 静默无更新源 → 回退到别的取法 |
| 36 | `internal/core/core.go:726` | `reloadFromPathLocked`（reload） | 整份配置 | 合并（T3：启动与 reload 同一函数） | — |
| 37 | `internal/servicemgr/upgrade_helper.go:301` | `waitManagedHealthy` | `server.addr` | 不变 | — |
| 38 | `internal/servicemgr/upgrade_prepare.go:165` | `BeginUpgrade` 预检 | 整份配置（只看能否加载） | 只读（只读合并校验，不取库锁，D3） | ⚠ 只验文件，合并后非法的配置会在新进程启动时才失败 |
| 39 | `internal/configlint/lint.go:105` | `config lint`（`LoadWithOverrides`，逐键试删） | 整份配置 | 不变（只 lint 文件里的键；DB 条目不参与，文档写明） | — |

### B. 直接打开 jobstore 的位置（非测试代码）

| # | 位置 | 命令 / 函数 | 去向 | 说明 |
|---|---|---|---|---|
| J1 | `internal/commands/agent_rule.go:112` | `agent rule *`（`jobstore.Open`，读写 + 迁移） | 改走 server（D4） | server 运行时也能执行，与 server 并发写同一库；server 不在时报错 |
| J2 | `internal/commands/agent_skill.go:140` | `agent skill *`（`jobstore.Open`） | 改走 server（D4） | 同上 |
| J3 | `internal/commands/auth_caller.go:672` | `auth caller repair --offline`（`OpenExistingForRepair`） | 不变（T5 加库锁） | 离线修复，只在 server 未运行时可用 |
| J4 | `internal/core/callers.go:80` | `PrepareCallerStore`（serve 启动；standalone mcp） | serve：合并（T3，开库后合并条目与用户）；standalone mcp：只读 | mcp 现在读写开库并迁移；改为 `Probe` + 只读合并 |
| J5 | `internal/core/core.go:353` | `Build` 在没有 `WithStore` 时自己开库 | 不变 | 只有 worker（`commands/worker.go:831`，自己的 worker 库、不叠加）走这条分支 |

### C. 汇总（T7 的范围）

- A 表 39 处，一行两个去向的按主要一项计（#24 计改走 server，#27 计合并）：合并 3（#18、#27、#36）；改走 server 19（#1–#4、#6、#9、#13、#14、#17、#19–#25、#32、#33、#35）；只读 5（#8、#10、#12、#34、#38）；不变 12（#5、#7、#11、#15、#16、#26、#28–#31、#37、#39，其中 #5 随 J3）。
- B 表 5 处：改走 server 2（J1、J2）；不变 2（J3、J5）；J4 一处拆两个去向（serve 合并、standalone mcp 只读）。
- ⚠ 静默答错的命令共 26 处（A 表最后一列），其中 T7 必改的是其中「改走 server」的 19 处里带 ⚠ 的部分，另 #8、#10、#12、#34、#38 随只读合并入口解决。T7 统一做一个「存储模式必须经 server、读不到明确报错」的 helper，不要在每个命令里各写一份。
