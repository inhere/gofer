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

（T1 产出后填入）
