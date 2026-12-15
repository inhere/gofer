// Package jobstore is the SQLite-backed metadata/index store for gofer
// jobs. It is the C1 fix (see docs/design/2026-06-18-sqlite-store-design.md):
// the in-memory job table, jobs.jsonl index and result.json metadata all grow
// without bound on a long-running server. This package moves that state into a
// single SQLite database so listing is one filtered/paginated SQL query and
// terminal jobs no longer have to live in memory.
//
// Job logs (stdout.log/stderr.log) stay as files in the per-job result dir; only
// metadata/index (and, from SP4, interactions) live here.
//
// The package uses modernc.org/sqlite (pure Go, no cgo) so the binary still
// builds in the gcc-less container. It depends on no other internal package but
// internal/util (leaf helpers), internal/skill (whose Repo interface the skills
// table implements) and internal/authz (whose permission catalog the auth
// migration plants for the `users` subject) — in particular NOT internal/job — so
// that the job service can adopt it (SP2/SP3) without forming a
// job -> jobstore -> job import cycle; JobRecord is therefore a neutral struct
// rather than job.JobResult.
package jobstore

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	_ "modernc.org/sqlite" // registers the "sqlite" database/sql driver
)

const (
	// DefaultListLimit caps ListJobs when the caller passes Limit <= 0. Mirrors
	// the job package's list default so behaviour is unchanged after the cutover.
	DefaultListLimit = 200
	// busyTimeoutMS is how long a blocked writer waits for the database lock
	// before failing with SQLITE_BUSY. Writes are tiny and infrequent (status /
	// interaction changes), so a few seconds absorbs any realistic contention.
	busyTimeoutMS = 5000
)

// Store is a handle to the SQLite job database. It is safe for concurrent use:
// the underlying *sql.DB is a connection pool and SQLite (in WAL mode) lets
// readers and the single writer proceed concurrently.
//
// writeMu serialises writes in-process so only one SQLite writer is ever active.
// WAL + busy_timeout alone proved insufficient under full-speed concurrent
// upserts (intermittent SQLITE_BUSY "database is locked"); since this is a
// single process owning a single db file, an in-process write lock removes the
// contention entirely while leaving reads (GetJob/ListJobs) free to run on the
// pool concurrently.
type Store struct {
	db *sql.DB
	// path is the db file Open was given, kept for the DBStats file picture
	// (size / -wal) the dashboard reports; SQLite itself has no "current file"
	// pragma.
	path    string
	writeMu timedMutex
	// tableCounts caches DBStats' per-table row counts (dbstats.go).
	tableCounts tableCountCache
	// sessionMessageLogRoot defaults to the db directory; the hub overrides it
	// with storage.root when db_path was configured separately.
	sessionMessageLogRoot string
	// changeHook is the write observer (SetChangeHook).
	changeHook atomic.Pointer[ChangeHook]
	// mailStateHook is the letter transition observer (SetMailStateHook).
	mailStateHook atomic.Pointer[MailStateHook]
	// trackerClosedHook is told when a mirrored issue is written closed (SetTrackerIssueClosedHook).
	trackerClosedHook atomic.Pointer[TrackerIssueClosedHook]
	// clock overrides unixNow (SetClock; tests).
	clock atomic.Pointer[func() time.Time]
	// languageFor picks the language of the text the store writes (SetLanguageFor).
	languageFor atomic.Pointer[LanguageFor]
	// statsGen is the dashboard overview's invalidation counter (StatsGen): bumped when
	// a job ends / is reviewed / is deleted, when terminal-session usage lands and when
	// a job_metrics row is written.
	statsGen atomic.Uint64
}

// schemaStmts is the full DDL, one statement per element so it works regardless
// of whether the driver supports multi-statement Exec. Both tables are created
// up front (建库/建表); SP1 only exercises the jobs table, the interactions table
// is populated from SP4. All statements are IF NOT EXISTS so Open is idempotent.
var schemaStmts = []string{
	`CREATE TABLE IF NOT EXISTS jobs (
  id           TEXT PRIMARY KEY,
  project_key  TEXT NOT NULL,
  agent        TEXT NOT NULL,
  runner       TEXT NOT NULL,
  interactive  INTEGER NOT NULL DEFAULT 0,
  worker_id    TEXT,
  worker_instance_id TEXT,
  status       TEXT NOT NULL,
  exit_code    INTEGER NOT NULL DEFAULT 0,
  cwd          TEXT,
  result_dir   TEXT NOT NULL,
  request_json TEXT,
  error        TEXT,
  started_at   INTEGER NOT NULL,
  queued_at    INTEGER,
  ended_at     INTEGER,
  updated_at   INTEGER NOT NULL,
  rendered_command TEXT,
  result_json      TEXT,
  artifacts_json   TEXT,
  diff_summary     TEXT,
  ndjson_kept      INTEGER,
  ndjson_dropped   INTEGER,
  ndjson_truncated INTEGER,
  source           TEXT,
  tags_json        TEXT,
  workflow_id      TEXT,
  step_index       INTEGER,
  session_id       TEXT,
  source_session_id TEXT,
  stop_reason      TEXT,
  wrap_up          TEXT,
  channel          TEXT,
  client           TEXT,
  origin_agent     TEXT,
  escalate_to      TEXT,
  role         TEXT,
  plan_id      TEXT,
  todo_id      TEXT,
  base_sha     TEXT,
  commits_json TEXT,
  source_job_id    TEXT,
  timeout_sec      INTEGER,
  requested_timeout_sec INTEGER,
  timeout_clamped  INTEGER NOT NULL DEFAULT 0,
  recovering_since INTEGER,
  worktree_path    TEXT,
  worktree_branch  TEXT,
  worktree_links_json TEXT,
  worktree_base_sha TEXT,
  worktree_head_sha TEXT,
  commits_ahead    INTEGER,
  read_only        INTEGER NOT NULL DEFAULT 0,
  require_review   INTEGER NOT NULL DEFAULT 0,
  reviewed_by      TEXT,
  reviewed_at      INTEGER,
  review_note      TEXT,
  verify_json      TEXT,
  failure_class    TEXT,
  fell_back_from   TEXT,
  fell_back_to     TEXT,
  requested_agent  TEXT,
  fallback_json    TEXT,
  usage_json       TEXT,
  xfer_json        TEXT,
  skills_json      TEXT,
  rules_json       TEXT,
  dir_exclusive    INTEGER NOT NULL DEFAULT 0,
  leader_of_plan   TEXT,
  uncommitted_files_json TEXT,
  uncommitted_count INTEGER NOT NULL DEFAULT 0,
  resume_agent TEXT NOT NULL DEFAULT '',
  session_state_json TEXT NOT NULL DEFAULT '',
  hold_expires_at  INTEGER,
  hold_json        TEXT,
  mcp_json         TEXT,
  delivery_json    TEXT,
  check_json       TEXT,
  check_resume_count INTEGER NOT NULL DEFAULT 0,
  check_error      TEXT
)`,
	`CREATE INDEX IF NOT EXISTS idx_jobs_started ON jobs(started_at DESC)`,
	`CREATE INDEX IF NOT EXISTS idx_jobs_proj_status ON jobs(project_key, status)`,
	// idx_jobs_agent_started serves the SUP-01 P3 per-agent health aggregation
	// (jobs of one agent inside a time window) — the read behind `gofer agent status`,
	// the web badge and the pre-dispatch decision.
	`CREATE INDEX IF NOT EXISTS idx_jobs_agent_started ON jobs(agent, started_at)`,
	// P1 daily memory synthesis run metadata. Candidates deliberately do not have a
	// table yet; the result JSON is the only persisted output in this phase.
	`CREATE TABLE IF NOT EXISTS memory_synthesis_runs (
  id                   TEXT PRIMARY KEY,
  project_key          TEXT NOT NULL,
  day                  TEXT NOT NULL,
  status               TEXT NOT NULL,
  input_digest         TEXT NOT NULL,
  material_schema      TEXT NOT NULL,
  material_counts_json TEXT NOT NULL DEFAULT '{}',
  omitted_json         TEXT NOT NULL DEFAULT '{}',
  agent                TEXT,
  model                TEXT,
  output_digest        TEXT,
  result_json          TEXT,
  error                TEXT,
  started_at           INTEGER NOT NULL,
  finished_at          INTEGER,
  last_checked_at      INTEGER,
  attempt              INTEGER NOT NULL DEFAULT 1,
  created_by           TEXT,
  material_snapshot    TEXT
)`,
	`CREATE INDEX IF NOT EXISTS idx_memory_synthesis_runs_project_day ON memory_synthesis_runs(project_key, day, started_at DESC)`,
	`CREATE INDEX IF NOT EXISTS idx_memory_synthesis_runs_status ON memory_synthesis_runs(status, started_at DESC)`,
	`CREATE TABLE IF NOT EXISTS job_followups (
  id             INTEGER PRIMARY KEY AUTOINCREMENT,
  job_id         TEXT NOT NULL,
  prompt         TEXT NOT NULL,
  created_at     INTEGER NOT NULL,
  created_by     TEXT,
  review_each    INTEGER NOT NULL DEFAULT 0,
  status         TEXT NOT NULL DEFAULT 'pending',
  claimed_at     INTEGER,
  continuation_id TEXT
)`,
	`CREATE INDEX IF NOT EXISTS idx_job_followups_pending ON job_followups(job_id, status, id)`,
	`CREATE TABLE IF NOT EXISTS interactions (
  id           TEXT NOT NULL,
  job_id       TEXT NOT NULL,
  type         TEXT NOT NULL,
  prompt       TEXT NOT NULL,
  options_json TEXT,
  status       TEXT NOT NULL,
  answer       TEXT,
  created_at   INTEGER NOT NULL,
  answered_at  INTEGER,
  escalated_at INTEGER,
  answered_by  TEXT,
  needs_human  INTEGER,
  tool_call_json TEXT,
  policy_hint  TEXT,
  expires_at   INTEGER,
  PRIMARY KEY (job_id, id)
)`,
	`CREATE INDEX IF NOT EXISTS idx_inter_job ON interactions(job_id)`,
	// job_events is the append-only lifecycle event stream (E13). One row per
	// recorded event; seq is the monotonic global insertion order (AUTOINCREMENT)
	// used as the SSE/poll cursor (?since=<seq>). detail_json is an optional JSON
	// blob (nullable). The (job_id, seq) index serves ListJobEvents' per-job,
	// seq-ordered scan. Like every table here it is IF NOT EXISTS (idempotent Open).
	`CREATE TABLE IF NOT EXISTS job_events (
  seq         INTEGER PRIMARY KEY AUTOINCREMENT,
  job_id      TEXT    NOT NULL,
  type        TEXT    NOT NULL,
  detail_json TEXT,
  at          INTEGER NOT NULL
)`,
	`CREATE INDEX IF NOT EXISTS idx_job_events_job ON job_events(job_id, seq)`,
	// event_deliveries is the E14 webhook outbound queue / state machine (design
	// §5.6). One row per (event, webhook target): status moves pending -> delivered
	// or pending -> ... -> failed under the delivery sweeper. next_retry_at is the
	// unix-second time the row becomes due (initially now); the sweeper claims
	// pending rows whose next_retry_at <= now via a conditional UPDATE (SR303), so
	// a delivery is only ever picked up by one sweep. idx_deliveries_due serves that
	// due-scan. Like every table here it is IF NOT EXISTS (idempotent Open).
	`CREATE TABLE IF NOT EXISTS event_deliveries (
  id            INTEGER PRIMARY KEY AUTOINCREMENT,
  event_seq     INTEGER NOT NULL,
  job_id        TEXT    NOT NULL,
  target        TEXT    NOT NULL,
  status        TEXT    NOT NULL,
  attempts      INTEGER NOT NULL DEFAULT 0,
  next_retry_at INTEGER NOT NULL,
  last_error    TEXT,
  created_at    INTEGER NOT NULL,
  updated_at    INTEGER NOT NULL,
  body          TEXT,
  event_type    TEXT
)`,
	`CREATE INDEX IF NOT EXISTS idx_deliveries_due ON event_deliveries(status, next_retry_at)`,
	`CREATE INDEX IF NOT EXISTS idx_deliveries_job ON event_deliveries(job_id, id)`,
	// workflows is the job-chain header table (工作流, design §5.1). One row per
	// submitted workflow: status (running/done/failed/cancelled), current_step (the
	// 1-based active step) and total_steps frame the串行推进; spec_json holds the full
	// WorkflowSpec (steps) so the engine can rebuild each step's JobRequest. caller_id
	// is inherited by every step-job (D8). current_step is moved via a conditional
	// UPDATE (AdvanceCurrentStep) so推进幂等 (SR303): a step is never started twice.
	// idx_workflows_status serves the sweeper's running-workflow scan. IF NOT EXISTS
	// like every table here (idempotent Open).
	`CREATE TABLE IF NOT EXISTS workflows (
  id           TEXT PRIMARY KEY,
  title        TEXT,
  status       TEXT NOT NULL,
  current_step INTEGER NOT NULL,
  total_steps  INTEGER NOT NULL,
  spec_json    TEXT NOT NULL,
  project_key  TEXT,
  caller_id    TEXT,
  error        TEXT,
  created_at   INTEGER NOT NULL,
  updated_at   INTEGER NOT NULL
)`,
	`CREATE INDEX IF NOT EXISTS idx_workflows_status ON workflows(status)`,
	// idx_workflows_project is created by the workflows project_key migration, after the
	// column exists: listed here it would fail on a database from before the column.
	// workflow_events is the workflow-level append-only event stream (P1, design
	// §5.4), the workflow analogue of job_events. One row per recorded event; seq is
	// the monotonic global insertion order (AUTOINCREMENT) used as the poll cursor
	// (?since=<seq>). detail_json is an optional JSON blob (nullable). The
	// (workflow_id, seq) index serves ListWorkflowEvents' per-workflow, seq-ordered
	// scan. IF NOT EXISTS like every table here (idempotent Open).
	`CREATE TABLE IF NOT EXISTS workflow_events (
  seq         INTEGER PRIMARY KEY AUTOINCREMENT,
  workflow_id TEXT    NOT NULL,
  type        TEXT    NOT NULL,
  detail_json TEXT,
  at          INTEGER NOT NULL
)`,
	`CREATE INDEX IF NOT EXISTS idx_workflow_events_wf ON workflow_events(workflow_id, seq)`,
	// agent_presence is the driver-agent registry / 名册 (E36, design §9). One row
	// per registered driver agent (the协作主体, distinct from a job agent which is a
	// work unit): agent_id is the serve-issued uuid, agent_token the软隔离 secret the
	// agent presents on inbox/deregister ops (compared in-process, not a real auth).
	// status is the last-written liveness hint; the authoritative online/offline is
	// computed lazily from last_seen_at vs the TTL (no reader remains), so a stale row
	// never has to be rewritten to flip offline. registered_at/last_seen_at are unix
	// seconds; meta_json is an optional JSON blob (nullable). IF NOT EXISTS like every
	// table here (idempotent Open).
	`CREATE TABLE IF NOT EXISTS agent_presence (
  agent_id      TEXT PRIMARY KEY,
  agent_token   TEXT NOT NULL,
  name          TEXT NOT NULL,
  role          TEXT,
  project_key   TEXT,
  caller_id     TEXT,
  client        TEXT,
  status        TEXT NOT NULL,
  registered_at INTEGER NOT NULL,
  last_seen_at  INTEGER NOT NULL,
  meta_json     TEXT
)`,
	`CREATE INDEX IF NOT EXISTS idx_presence_seen ON agent_presence(last_seen_at)`,
	// messages is the agent inbox / 信箱 (E36, design §9). One row per (recipient,
	// message): a direct send is a single row; a role:/broadcast send is fanned out
	// to one row per online recipient (to_agent = that agent_id, to_spec records the
	// original addressing like "role:reviewer"). status is unread/read; a消费 (poll
	// with ack) flips it to read + stamps read_at. created_at/expires_at/read_at are
	// unix seconds (expires_at 0 = no TTL). idx_messages_inbox serves the per-agent
	// unread, creation-ordered inbox scan. IF NOT EXISTS like every table here.
	`CREATE TABLE IF NOT EXISTS messages (
  id         TEXT PRIMARY KEY,
  to_agent   TEXT NOT NULL,
  from_agent TEXT NOT NULL,
  to_spec    TEXT,
  kind       TEXT NOT NULL,
  body       TEXT,
  ref        TEXT,
  status     TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  expires_at INTEGER,
  read_at    INTEGER
)`,
	`CREATE INDEX IF NOT EXISTS idx_messages_inbox ON messages(to_agent, status, created_at)`,
	`CREATE TABLE IF NOT EXISTS schedules (
  id           TEXT NOT NULL,
  name         TEXT NOT NULL,
  schedule_type TEXT NOT NULL DEFAULT 'cron',
  cron_expr    TEXT NOT NULL,
  request_json TEXT NOT NULL,
  enabled      INTEGER NOT NULL,
  next_run_at  INTEGER NOT NULL,
  last_run_at  INTEGER,
  last_job_id  TEXT,
  catch_up     INTEGER,
  project_key  TEXT,
  -- AUTO-02b: trigger_token is the schedule's own webhook secret (empty = the webhook
  -- endpoint is not enabled for it). Added by migrateSchedules on a pre-existing db.
  trigger_token TEXT,
  -- Scheduled job parameters (design 2026-10-22 §D1): the JSON array of declared
  -- {name,type,default,desc,choices} params, overlaid on the stored request env at
  -- submit. Empty = no params (every row written before the column).
  params_json  TEXT,
  created_at   INTEGER NOT NULL,
  updated_at   INTEGER NOT NULL,
  PRIMARY KEY (id)
)`,
	`CREATE INDEX IF NOT EXISTS idx_sched_due ON schedules(enabled, next_run_at)`,
	// pty_sessions is the WEB-03 P3 one-table record of an established pty relay
	// recording (jobstore-owned, design §3). httpapi is the sole writer (Upsert on
	// Open and finalize); the recording download gate reads it. recording_uri is
	// <result_dir>/pty.cast (empty = not recorded / write failed / TTL-expired).
	// encrypted is 1 yes / 2 no (SR301 从1起避0). Times are unix seconds. Both
	// tables/indexes are IF NOT EXISTS so Open stays idempotent — a fresh new table
	// needs no migrate() ALTER.
	`CREATE TABLE IF NOT EXISTS pty_sessions (
  pty_session_id TEXT PRIMARY KEY,
  job_id         TEXT NOT NULL,
  worker_id      TEXT,
  instance_id    TEXT,
  owner          TEXT,
  state          TEXT NOT NULL,
  cols           INTEGER,
  rows           INTEGER,
  recording_uri  TEXT,
  encrypted      INTEGER NOT NULL DEFAULT 2,
  bytes_in       INTEGER NOT NULL DEFAULT 0,
  bytes_out      INTEGER NOT NULL DEFAULT 0,
  started_at     INTEGER NOT NULL,
  ended_at       INTEGER
)`,
	`CREATE INDEX IF NOT EXISTS idx_pty_sessions_job   ON pty_sessions(job_id)`,
	`CREATE INDEX IF NOT EXISTS idx_pty_sessions_ended ON pty_sessions(ended_at)`,
	// plans is the plan-orchestration grouping header. One row per plan; jobs
	// join it via jobs.plan_id. It is a pure grouping container, not a workflow
	// engine state machine.
	`CREATE TABLE IF NOT EXISTS plans (
  plan_id      TEXT PRIMARY KEY,
  title        TEXT,
  description  TEXT,
  status       TEXT NOT NULL,
  owner        TEXT,
  progress     INTEGER NOT NULL DEFAULT 0,
  project_key  TEXT,
  supervisor_session_id TEXT,
  -- PLAN-03: paused stops the automatic chain advance (the plan holds where it is);
  -- blocked_todo names the item a FAILED job parked the chain on (status='blocked'
  -- while set). Both are added by migratePlans on a pre-existing db.
  paused       INTEGER NOT NULL DEFAULT 0,
  blocked_todo TEXT,
  -- LEAD-02: the per-plan leader-round switch ('off' by default, so an existing plan
  -- is never woken by an upgrade). Added by migratePlans on a pre-existing db.
  leader       TEXT NOT NULL DEFAULT 'off',
  -- gofer-3db4: the per-plan end-notification switch ('off' by default, so an upgrade
  -- never starts spending a messenger process per finished job). Added by
  -- migratePlans on a pre-existing db.
  notify       TEXT NOT NULL DEFAULT 'off',
  -- complete_on: when a todo of the plan counts as done ('job' = job finished, the
  -- default; 'merge' = delivery landed). Added by migratePlans on a pre-existing db.
  complete_on  TEXT NOT NULL DEFAULT 'job',
  -- paused_reason / paused_until: why a paused plan is being watched and when to look at
  -- it again (unix seconds, 0 = no deadline). Added by migratePlans on a pre-existing db.
  paused_reason TEXT NOT NULL DEFAULT '',
  paused_until  INTEGER NOT NULL DEFAULT 0,
  tags_json    TEXT NOT NULL DEFAULT '[]',
  created_at   INTEGER NOT NULL,
  updated_at   INTEGER NOT NULL
)`,
	`CREATE INDEX IF NOT EXISTS idx_plans_status ON plans(status)`,
	// plan_handoffs is the versioned Markdown handoff attached to a plan. A plan
	// keeps every write so a resumed session can inspect the previous context;
	// (plan_id, version) is the optimistic-concurrency key.
	`CREATE TABLE IF NOT EXISTS plan_handoffs (
  plan_id  TEXT NOT NULL,
  version  INTEGER NOT NULL,
  body     TEXT NOT NULL,
  by       TEXT NOT NULL,
  at       INTEGER NOT NULL,
  PRIMARY KEY (plan_id, version)
)`,
	`CREATE INDEX IF NOT EXISTS idx_plan_handoffs_latest ON plan_handoffs(plan_id, version DESC)`,
	// plan_todos is the plan-orchestration checklist table. job_id NULL means a
	// plain todo; a non-empty job_id binds the item to one job run as metadata.
	// The PLAN-02 columns (assignee … dispatch_error) make a todo DISPATCHABLE: they
	// are the request `Submit` is called with once the item turns `ready` with an
	// assignee.
	`CREATE TABLE IF NOT EXISTS plan_todos (
  todo_id        TEXT PRIMARY KEY,
  plan_id        TEXT NOT NULL,
  job_id         TEXT,
  title          TEXT,
  done           INTEGER NOT NULL DEFAULT 0,
  sort           INTEGER NOT NULL DEFAULT 0,
  assignee       TEXT,
  project_key    TEXT,
  template       TEXT,
  vars_json      TEXT,
  verify_json    TEXT,
  review         INTEGER,
  runner         TEXT,
  cwd            TEXT,
  timeout_sec    INTEGER,
  dispatch_error TEXT,
  -- PLAN-03 chain columns: after_json is the list of plan-todo ids this item waits
  -- for, auto (default 1) allows the chain to start it automatically, cmd_json is the
  -- argv an exec item runs. Added by migratePlanTodos on a pre-existing db.
  after_json     TEXT,
  auto           INTEGER NOT NULL DEFAULT 1,
  cmd_json       TEXT,
  -- N1 §B: the model the dispatched job asks for ('' / NULL = the agent's default).
  model          TEXT,
  -- N2 §B: the spend ceiling of the dispatched job (JSON config.Budget; NULL = unlimited).
  budget_json    TEXT,
  -- acceptance criteria the dispatched job's prompt and review panel carry.
  acceptance     TEXT,
  -- delivery-check requirement (not a command) carried by this plan item.
  check_prompt   TEXT,
  check_prompt_source TEXT,
  -- declared change scope (JSON []string of path globs) of the dispatched job.
  scope_json     TEXT,
  -- task keywords (JSON []string) of the item's job: the tracker-prime material the
  -- dispatched job receives is selected and ranked by them (gofer-11tz).
  prime_keywords_json TEXT,
  -- 接着上一项的会话做: continue_from = the todo whose agent session this item continues
  -- (NULL = an ordinary item with its own session, and dispatch reads a value whose todo
  -- was deleted as "nothing to continue from"); continued_by = the successor that took
  -- this item's session (the continuation slot, claimed by ONE conditional UPDATE, so a
  -- predecessor session is continued at most once); continue_note = why the last dispatch
  -- did NOT continue (diagnostic only). Added by migratePlanTodos on a pre-existing db.
  continue_from  TEXT,
  continued_by   TEXT,
  continue_note  TEXT,
  created_at     INTEGER NOT NULL,
  updated_at     INTEGER NOT NULL
)`,
	`CREATE INDEX IF NOT EXISTS idx_plan_todos_plan ON plan_todos(plan_id)`,
	// plan_decisions is the决策通道 (decision-channel, Part C §C3) table: an agent
	// raises a blocking question (gofer_ask_human), a human answers it on the web.
	// plan_id NULL means a global question (no plan attached); options_json NULL
	// means free-text answer. state OPEN|ANSWERED|EXPIRED; expiry is lazy
	// (expireDueDecisions on the read/answer paths). All timestamps are unix
	// SECONDS, matching unixNow() (workflows.go) — never milliseconds.
	`CREATE TABLE IF NOT EXISTS plan_decisions (
  id          TEXT PRIMARY KEY,
  plan_id     TEXT,
  title       TEXT NOT NULL,
  question    TEXT NOT NULL,
  options_json TEXT,
  answer      TEXT,
  state       TEXT NOT NULL DEFAULT 'OPEN',
  timeout_sec INTEGER NOT NULL DEFAULT 1800,
  asked_at    INTEGER NOT NULL,
  answered_at INTEGER,
  answered_by TEXT,
  released_by TEXT,
  detail      TEXT
)`,
	`CREATE INDEX IF NOT EXISTS idx_plan_decisions_plan ON plan_decisions(plan_id)`,
	`CREATE INDEX IF NOT EXISTS idx_plan_decisions_state ON plan_decisions(state)`,
	// agent_sessions is the terminal agent-CLI session registry (session relay,
	// SESS-01 §5): registered by the CLI's hooks, observed on the web, and the
	// owner of the per-session relay switch — relay_mode (auto|on|off, R1).
	// caller_id is the authenticated caller that registered the session — its
	// owner (SUP-01 D). session_id is the CLI's own id. Relay turns live in
	// plan_decisions (kind='relay', session_id set — the additive columns are
	// added by migratePlanDecisions for pre-existing dbs); the R1/R2 columns are
	// added by migrateAgentSessions.
	`CREATE TABLE IF NOT EXISTS agent_sessions (
  session_id   TEXT PRIMARY KEY,
  agent        TEXT NOT NULL,
  project_key  TEXT,
  runner       TEXT,
  cwd          TEXT,
  title        TEXT,
  transcript   TEXT,
  tmux_pane    TEXT,
  caller_id    TEXT,
  state        TEXT NOT NULL DEFAULT 'running',
  relay_mode   TEXT NOT NULL DEFAULT 'auto',
  -- historic column: pre-R1 binaries wrote mode=='on' here; nothing reads or
  -- writes it since v0.48 (kept because dropping a SQLite column is a table
  -- rebuild, and the one-time relay_mode backfill in migrateAgentSessions reads
  -- it on a pre-R1 db).
  relay        INTEGER NOT NULL DEFAULT 0,
  idle_sec     INTEGER,
  last_human_at INTEGER NOT NULL DEFAULT 0,
  turn_no      INTEGER NOT NULL DEFAULT 0,
  last_message TEXT,
  last_event   TEXT,
  last_seen_at INTEGER NOT NULL,
  -- last_activity_at (gofer-sera): when a human or the agent last did something REAL, as
  -- opposed to last_seen_at, which every hook beat stamps (an idle reminder / away summary
  -- included). The idle rules measure silence from here. additive, old rows read back 0
  -- (migrateAgentSessions adds the column; ActivityAt falls back to last_seen_at).
  last_activity_at INTEGER NOT NULL DEFAULT 0,
  started_at   INTEGER NOT NULL,
  ended_at     INTEGER,
  handed_off_job_id TEXT,
  handed_off_at     INTEGER,
  peer_name         TEXT,
  peer_status       TEXT,
  peer_messaging    INTEGER NOT NULL DEFAULT 0,
  -- peer_socket（设计 2026-11-05 会话地址）: the Claude Code session's own messaging
  -- endpoint (a local socket / pipe), written by the hook and validated by the
  -- server. '' = no address, i.e. the name path. Additive, no index (a lookup is
  -- by exact value on a small table; 旧库经 migrateAgentSessions 补列).
  peer_socket       TEXT NOT NULL DEFAULT '',
  progress_text     TEXT,
  last_cwd          TEXT,
  usage_json        TEXT,
  progress_at       INTEGER NOT NULL DEFAULT 0,
  usage_at          INTEGER NOT NULL DEFAULT 0,
  -- gofer-eh53: the last report refused because it came from a caller that is not
  -- the owner (additive; pre-column rows read back as '' / 0 via COALESCE).
  refused_caller_id TEXT,
  refused_at        INTEGER NOT NULL DEFAULT 0,
  -- 会话化身（权限设计 §2/§4，plan T1.3）：会话每次新建或从 ended 复活时换新，会话授权靠它
  -- 判定「这条授权还是不是当初那个会话」。additive，旧库经 migrateAgentSessions 补列并回填；
  -- 值本身不透明，只做相等比较。
  incarnation       TEXT NOT NULL DEFAULT '',
  -- 会话主题（第一期收集箱设计「会话主题」）：topic 一句话、scope_json 项目根相对子路径的 JSON
  -- 数组、topic_source 为 self|human、topic_at 为最近一次设置时间。推断值不落库。additive，
  -- 旧库经 migrateAgentSessions 补列，旧行读回 ''/0。
  topic             TEXT NOT NULL DEFAULT '',
  scope_json        TEXT NOT NULL DEFAULT '',
  topic_source      TEXT NOT NULL DEFAULT '',
  topic_at          INTEGER NOT NULL DEFAULT 0,
  -- human_prompts（降噪设计 2026-10-20 §总体方案 1）：这个会话里人一共提问了几次。草稿工作项
  -- 短命会话的判据读它（曾用于决定第几次提问才建工作项草稿）。additive，旧库经
  -- migrateAgentSessions 补列，旧行读回 0（= 没记过，按「还没有提问」算）。
  human_prompts     INTEGER NOT NULL DEFAULT 0,
  -- stop_park_until (gofer-fv6a) is the unix second until which the session's Stop
  -- hook is PARKED waiting for its watched jobs (the hook says so on a heartbeat).
  -- While it is in the future a job-end notice must not be taken away from the
  -- parked hook and handed to the messenger: the hook is the channel that reaches
  -- the agent NOW. 0 = no park announced. additive, old rows read back 0.
  stop_park_until   INTEGER NOT NULL DEFAULT 0,
  -- mail_paused parks delivery to this session without removing letters from its FIFO queue.
  mail_paused       INTEGER NOT NULL DEFAULT 0
)`,
	// session_usage_daily is the per-day, per-model token tally of terminal sessions
	// (N2 §A): what /v1/stats sums for its 24h / 7d windows. day is the UTC date.
	`CREATE TABLE IF NOT EXISTS session_usage_daily (
  day          TEXT NOT NULL,
  session_id   TEXT NOT NULL,
  model        TEXT NOT NULL,
  project_key  TEXT NOT NULL DEFAULT '',
  agent        TEXT NOT NULL DEFAULT '',
  input_tokens       INTEGER NOT NULL DEFAULT 0,
  output_tokens      INTEGER NOT NULL DEFAULT 0,
  cache_read_tokens  INTEGER NOT NULL DEFAULT 0,
  cache_write_tokens INTEGER NOT NULL DEFAULT 0,
  total_tokens       INTEGER NOT NULL DEFAULT 0,
  cost_usd           REAL NOT NULL DEFAULT 0,
  PRIMARY KEY (day, session_id, model)
)`,
	`CREATE INDEX IF NOT EXISTS idx_session_usage_daily_day ON session_usage_daily(day)`,
	// plan_session_usage is the supervising-session usage attributed to a plan at
	// ingest (one row per plan × session, usage_json = runner.SessionUsage: main / sub /
	// by_model). Only deltas that arrive while the plan is bound and live are booked.
	`CREATE TABLE IF NOT EXISTS plan_session_usage (
  plan_id    TEXT NOT NULL,
  session_id TEXT NOT NULL,
  usage_json TEXT NOT NULL DEFAULT '',
  updated_at INTEGER NOT NULL,
  PRIMARY KEY (plan_id, session_id)
)`,
	`CREATE INDEX IF NOT EXISTS idx_agent_sessions_seen ON agent_sessions(state, last_seen_at)`,
	`CREATE INDEX IF NOT EXISTS idx_agent_sessions_project ON agent_sessions(project_key)`,
	`CREATE TABLE IF NOT EXISTS session_job_watches (
  session_id TEXT NOT NULL,
  job_id     TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  PRIMARY KEY (session_id, job_id)
)`,
	`CREATE INDEX IF NOT EXISTS idx_session_job_watches_job ON session_job_watches(job_id)`,
	// session_nudges is the N2 §E (SESS-12) session-nudge table: a timer a person set on a
	// terminal session ("every 30m" or "when stalled for 20m") whose firing sends the
	// text through the web message ladder. Additive; state active|paused|ended.
	`CREATE TABLE IF NOT EXISTS session_nudges (
  id           TEXT PRIMARY KEY,
  session_id   TEXT NOT NULL,
  kind         TEXT NOT NULL,
  interval_sec INTEGER NOT NULL,
  text         TEXT NOT NULL,
  until_at     INTEGER NOT NULL DEFAULT 0,
  state        TEXT NOT NULL DEFAULT 'active',
  pause_reason TEXT NOT NULL DEFAULT '',
  ended_reason TEXT NOT NULL DEFAULT '',
  created_by   TEXT NOT NULL DEFAULT '',
  created_at   INTEGER NOT NULL,
  updated_at   INTEGER NOT NULL,
  next_run_at  INTEGER NOT NULL DEFAULT 0,
  last_fired_at INTEGER NOT NULL DEFAULT 0,
  fire_count   INTEGER NOT NULL DEFAULT 0,
  fail_count   INTEGER NOT NULL DEFAULT 0,
  last_error   TEXT NOT NULL DEFAULT ''
)`,
	`CREATE INDEX IF NOT EXISTS idx_session_nudges_session ON session_nudges(session_id)`,
	`CREATE INDEX IF NOT EXISTS idx_session_nudges_state ON session_nudges(state)`,
	// xfers is the XFER-01 file-transfer journal (design §一.2). One row per
	// transfer: op put|get, the runner that executes it (worker id or `local`),
	// the project-relative destination/source path, the byte size + sha256 and the
	// state machine staged|dispatched|done|failed|expired. The payload itself lives
	// on disk in the staging area (<storage root or config dir>/xfer/<id>), NEVER in
	// this table. caller_id is who asked (audit); job_id is RESERVED for X2's
	// `job run --upload/--collect` (a transfer owned by a job) and stays empty in X1.
	// expires_at (unix seconds) drives the xfer prune loop. idx_xfers_expiry serves
	// that sweep, idx_xfers_created the management listing. IF NOT EXISTS like every
	// table here (idempotent Open).
	`CREATE TABLE IF NOT EXISTS xfers (
  id           TEXT PRIMARY KEY,
  op           TEXT NOT NULL,
  runner       TEXT NOT NULL,
  project_key  TEXT NOT NULL,
  path         TEXT NOT NULL,
  -- abs_path is the absolute destination the EXECUTING machine reported for a put (the
  -- same file "path" addresses, as that machine's own filesystem sees it). Empty = not
  -- reported: a get, a failed transfer, or a worker below protocol v25. Added by
  -- migrateXfers on a pre-existing db.
  abs_path     TEXT,
  -- target names the directory tree "path" is relative to on the EXECUTING machine:
  -- empty = the project, 'attachments' = that machine's own attachment directory
  -- (<config-dir>/run/attachments), where project_key is empty. Added by migrateXfers.
  target       TEXT,
  size         INTEGER NOT NULL DEFAULT 0,
  sha256       TEXT,
  state        TEXT NOT NULL,
  error        TEXT,
  caller_id    TEXT,
  force        INTEGER NOT NULL DEFAULT 0,
  job_id       TEXT,
  created_at   INTEGER NOT NULL,
  finished_at  INTEGER,
  expires_at   INTEGER
)`,
	`CREATE INDEX IF NOT EXISTS idx_xfers_expiry ON xfers(state, expires_at)`,
	`CREATE INDEX IF NOT EXISTS idx_xfers_created ON xfers(created_at DESC)`,
	// job_wakeups is the JOB-09 wakeup registry (design §五.1). One row per wakeup
	// registered on a job: a timer (at/every/cron) or an event subscription, either
	// of which starts a CONTINUATION of that job when it fires. event_types_json and
	// filter_status_json hold JSON arrays of strings (opaque here, like
	// schedules.request_json); the fire path alone writes continuation_job_id /
	// fired_count / coalesced_count. idx_wakeups_due serves the sweeper's
	// DueWakeups, idx_wakeups_job the job-detail listing. IF NOT EXISTS like every
	// table here (idempotent Open).
	`CREATE TABLE IF NOT EXISTS job_wakeups (
  id                  TEXT PRIMARY KEY,
  job_id              TEXT NOT NULL,
  kind                TEXT NOT NULL,
  at                  INTEGER,
  every_sec           INTEGER,
  cron_expr           TEXT,
  timezone            TEXT,
  event_types_json    TEXT,
  filter_job_id       TEXT,
  filter_status_json  TEXT,
  mode                TEXT NOT NULL DEFAULT 'once',
  instruction         TEXT,
  enabled             INTEGER NOT NULL DEFAULT 1,
  revision            INTEGER NOT NULL DEFAULT 1,
  next_run_at         INTEGER,
  last_fired_at       INTEGER,
  fired_count         INTEGER NOT NULL DEFAULT 0,
  coalesced_count     INTEGER NOT NULL DEFAULT 0,
  continuation_job_id TEXT,
  created_by          TEXT,
  created_at          INTEGER NOT NULL,
  expires_at          INTEGER,
  -- auto_child marks a receipt registration the server created for a child job a
  -- resident job submitted with its own credential (0 = caller-registered, JOB-09).
  -- Additive: a database written before it is upgraded by migrateWakeups.
  auto_child          INTEGER NOT NULL DEFAULT 0
)`,
	`CREATE INDEX IF NOT EXISTS idx_wakeups_due ON job_wakeups(enabled, next_run_at)`,
	`CREATE INDEX IF NOT EXISTS idx_wakeups_job ON job_wakeups(job_id)`,
	// job_retries is the durable job-level retry queue (R2/AUTO-03, design §二.1).
	// One row per retry the finish path SCHEDULED for a failed job (source_job_id),
	// holding the exact JobRequest to re-submit (opaque here, like
	// schedules.request_json), the attempt it will run as, why it was scheduled and
	// when it becomes due. The serve sweeper claims due rows with a lease
	// (ClaimDueRetries) so a process restart or a crash mid-claim never loses a
	// retry; idx_job_retries_due serves that claim, and the row rides its source
	// job's retention (see PruneJobs). IF NOT EXISTS like every table here
	// (idempotent Open).
	`CREATE TABLE IF NOT EXISTS job_retries (
  id            TEXT PRIMARY KEY,
  source_job_id TEXT NOT NULL,
  attempt       INTEGER NOT NULL,
  request_json  TEXT NOT NULL,
  reason        TEXT NOT NULL,
  next_run_at   INTEGER NOT NULL,
  lease_until   INTEGER NOT NULL DEFAULT 0,
  state         TEXT NOT NULL DEFAULT 'pending',
  new_job_id    TEXT,
  created_at    INTEGER NOT NULL
)`,
	`CREATE INDEX IF NOT EXISTS idx_job_retries_due ON job_retries(state, next_run_at)`,
	// settings is the extension-settings store (docs/design/2026-10-20-work-noise-and-db-settings
	// -design.md): runtime-adjustable knobs — prompts, thresholds, exclusion lists — that a
	// person changes while the server runs, so they cannot live in config.yaml (that file is
	// read at startup). value is the stored TEXT form of the setting (internal/settings owns
	// the encoding and the validation); updated_by / updated_at record the last writer for
	// the audit trail. settings_meta holds the table's generation: every write bumps it in
	// the same transaction, so a reader in another process notices the change (the settings
	// cache compares generations, exactly like the auth-grant cache). Both tables are new, so
	// no migrate() ALTER is involved — an older binary ignores them.
	`CREATE TABLE IF NOT EXISTS settings (
  key        TEXT PRIMARY KEY,
  value      TEXT NOT NULL,
  updated_by TEXT,
  updated_at INTEGER
)`,
	`CREATE TABLE IF NOT EXISTS settings_meta (
  key   TEXT PRIMARY KEY,
  value TEXT NOT NULL
)`,
	// skills is the skill library index (JOB-10, design §一.1). One row per skill in
	// <config-dir>/skills/<name>/; the files themselves stay in that directory (they
	// ride the config backup) and the row keeps only what `skill ls`, the binding
	// resolver and the change detection need — where it came from, a version hash and
	// the per-file sha256 list. files_json is opaque JSON here, exactly like
	// schedules.request_json, so this package needs no import of internal/skill; the
	// skill package's JobstoreRepo is the adapter. IF NOT EXISTS like every table
	// here (idempotent Open).
	`CREATE TABLE IF NOT EXISTS skills (
  name        TEXT PRIMARY KEY,
  description TEXT,
  source      TEXT,
  source_ref  TEXT,
  version     TEXT,
  files_json  TEXT,
  size        INTEGER NOT NULL DEFAULT 0,
  updated_at  INTEGER NOT NULL DEFAULT 0,
  updated_by  TEXT
)`,
	// rules is the rule library's index (JOB-06①, design §一.1): one row per
	// <config-dir>/rules/<name>.md. Like skills, the text itself stays in that
	// directory (it rides the config backup) and the row keeps only what `agent rule
	// ls`, the binding resolver and the injected-version record need. IF NOT EXISTS
	// like every table here (idempotent Open).
	`CREATE TABLE IF NOT EXISTS rules (
  name        TEXT PRIMARY KEY,
  description TEXT,
  size        INTEGER NOT NULL DEFAULT 0,
  sha256      TEXT,
  updated_at  INTEGER NOT NULL DEFAULT 0,
  updated_by  TEXT
)`,
	// comments is the comment thread on a job / plan / plan-todo (MCP-05 阶段 A,
	// design §二.A.1). One row per comment; scope+scope_id name the object it is
	// written on, author_kind (user|agent|system) is what the @-mention dispatch gate
	// keys on, mentions_json is the parsed @-name list (opaque JSON here, like every
	// other *_json column) and triggered_job_id links the job this comment started
	// (NULL = it started none). Comments are owned by their object: PruneJobs and
	// DeleteTodo sweep the matching thread. IF NOT EXISTS like every table here
	// (idempotent Open).
	`CREATE TABLE IF NOT EXISTS comments (
  id               TEXT PRIMARY KEY,
  scope            TEXT NOT NULL,
  scope_id         TEXT NOT NULL,
  author           TEXT NOT NULL,
  author_kind      TEXT NOT NULL,
  body             TEXT NOT NULL,
  mentions_json    TEXT,
  created_at       INTEGER NOT NULL,
  triggered_job_id TEXT
)`,
	`CREATE INDEX IF NOT EXISTS idx_comments_scope ON comments(scope, scope_id, created_at)`,
	// plan_leader_wakes is the durable "wake the leader" queue (MCP-05 阶段 B, design
	// §二.B): one row per member job whose FINISHED state armed a leader round. It is a
	// table of its own rather than a job_wakeups row because a leader wake starts a NEW
	// job (a different agent, its own prompt) instead of continuing the member job the
	// wakeup table is built around — and because a restart must lose neither the pending
	// round nor the plan's round count, both of which live here.
	//
	// state: pending (armed, waiting for due_at) | firing (a sweep claimed it; a submit
	// is in flight) | fired (leader_job_id holds the job it started) | cancelled (a human
	// spoke, or the plan was paused before it fired). round is the 1-based leader round
	// this wake belongs to; the plan's spent budget is the count of firing|fired rows.
	// IF NOT EXISTS like every table here (idempotent Open).
	`CREATE TABLE IF NOT EXISTS plan_leader_wakes (
  id            TEXT PRIMARY KEY,
  plan_id       TEXT NOT NULL,
  member_job_id TEXT NOT NULL,
  member_status TEXT NOT NULL,
  due_at        INTEGER NOT NULL,
  state         TEXT NOT NULL DEFAULT 'pending',
  round         INTEGER NOT NULL DEFAULT 1,
  leader_job_id TEXT,
  created_at    INTEGER NOT NULL,
  cancelled_by  TEXT,
  cancelled_at  INTEGER
)`,
	`CREATE INDEX IF NOT EXISTS idx_leader_wakes_due ON plan_leader_wakes(state, due_at)`,
	`CREATE INDEX IF NOT EXISTS idx_leader_wakes_plan ON plan_leader_wakes(plan_id, state)`,
	`CREATE INDEX IF NOT EXISTS idx_leader_wakes_member ON plan_leader_wakes(member_job_id)`,
	// job_tokens is SEC-01's job-scoped credential registry: one row per job the hub
	// minted a credential for, holding only the sha256 of the token (the secret lives
	// in the job process's environment and, for a dispatched job, on the wire — never
	// here). job_id is the PRIMARY KEY because a job has at most one live credential
	// and a re-submitted id supersedes the old one. expires_at is the fallback deadline
	// that covers a job whose terminal path never ran (a crashed hub). IF NOT EXISTS
	// like every table here (idempotent Open).
	`CREATE TABLE IF NOT EXISTS job_tokens (
  job_id     TEXT PRIMARY KEY,
  token_hash TEXT NOT NULL,
  kind       TEXT NOT NULL,
  plan_id    TEXT NOT NULL DEFAULT '',
  expires_at INTEGER NOT NULL,
  revoked_at INTEGER,
  created_at INTEGER NOT NULL
)`,
	// The credential lookup is BY HASH (the presented token is hashed and matched), so
	// this index is the hot path of every job-authenticated request.
	`CREATE UNIQUE INDEX IF NOT EXISTS idx_job_tokens_hash ON job_tokens(token_hash)`,
	// tunnel_presets is the server-side forward-preset store (TUN-03): what used to
	// live only in <config-dir>/tunnels.yaml on whichever machine ran `tun save`. One
	// row per named preset; specs_json is the rule list as a JSON array of STRINGS
	// (the CLI's own spelling, one rule per entry — the comma form is split before it
	// gets here) and stays opaque to this package, like schedules.request_json.
	// updated_by is the authenticated caller that wrote it (audit). IF NOT EXISTS like
	// every table here (idempotent Open) — a fresh new table needs no migrate() ALTER.
	`CREATE TABLE IF NOT EXISTS tunnel_presets (
  name       TEXT PRIMARY KEY,
  worker     TEXT NOT NULL,
  specs_json TEXT NOT NULL,
  note       TEXT,
  autostart  INTEGER NOT NULL DEFAULT 0,
  updated_at INTEGER NOT NULL,
  updated_by TEXT
)`,
	// workbench_thread_prefs is the caller-local presentation state for WEB-11.
	// Thread state itself is derived from jobs/sessions; this table owns only the
	// title override, seen watermark and pin. The compound primary key gives each
	// authenticated caller an independent view without another identity table.
	`CREATE TABLE IF NOT EXISTS workbench_thread_prefs (
  caller_id TEXT NOT NULL,
  thread_id TEXT NOT NULL,
  title     TEXT NOT NULL DEFAULT '',
  seen_at   INTEGER NOT NULL DEFAULT 0,
  pinned    INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (caller_id, thread_id)
)`,
	// workbench_layouts stores the opaque WEB-11 W2a layout document for one
	// authenticated caller. version is an optimistic concurrency token; the
	// jobstore never interprets body_json.
	`CREATE TABLE IF NOT EXISTS workbench_layouts (
  caller_id  TEXT PRIMARY KEY,
  version    INTEGER NOT NULL,
  body_json  TEXT NOT NULL,
  updated_at INTEGER NOT NULL
)`,
	// push_subscriptions stores one browser Web Push subscription per globally
	// unique endpoint. Re-registering an endpoint transfers it to the authenticated
	// caller holding that browser subscription and resets its delivery health.
	`CREATE TABLE IF NOT EXISTS push_subscriptions (
  caller_id  TEXT NOT NULL,
  endpoint   TEXT PRIMARY KEY,
  p256dh     TEXT NOT NULL,
  auth       TEXT NOT NULL,
  user_agent TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL,
  last_ok_at INTEGER NOT NULL DEFAULT 0
)`,
	`CREATE INDEX IF NOT EXISTS idx_push_subscriptions_caller
  ON push_subscriptions(caller_id, created_at)`,
	`CREATE TABLE IF NOT EXISTS tracker_repos (
  tracker_id TEXT PRIMARY KEY,
  project_key TEXT NOT NULL DEFAULT '',
  rel_path TEXT NOT NULL DEFAULT '',
  prefix TEXT NOT NULL DEFAULT '',
  last_sync_at INTEGER NOT NULL DEFAULT 0,
  sync_summary TEXT NOT NULL DEFAULT ''
  ,next_seq INTEGER NOT NULL DEFAULT 0
  ,source_runner TEXT NOT NULL DEFAULT ''
)`,
	`CREATE TABLE IF NOT EXISTS tracker_issues (
  tracker_id TEXT NOT NULL,
  issue_id TEXT NOT NULL,
  body_json TEXT NOT NULL,
  rev INTEGER NOT NULL DEFAULT 1,
  updated_at TEXT NOT NULL,
  changed_seq INTEGER NOT NULL DEFAULT 0,
  server_created INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (tracker_id, issue_id)
)`,
	`CREATE TABLE IF NOT EXISTS tracker_memories (
  tracker_id TEXT NOT NULL,
  memory_key TEXT NOT NULL,
  body_json TEXT NOT NULL,
  rev INTEGER NOT NULL DEFAULT 1,
  updated_at TEXT NOT NULL,
  deleted INTEGER NOT NULL DEFAULT 0,
  deleted_at TEXT NOT NULL DEFAULT '',
  deleted_by TEXT NOT NULL DEFAULT '',
  changed_seq INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (tracker_id, memory_key)
)`,
	`CREATE INDEX IF NOT EXISTS idx_tracker_issues_updated ON tracker_issues(tracker_id, rev)`,
	`CREATE INDEX IF NOT EXISTS idx_tracker_memories_updated ON tracker_memories(tracker_id, rev)`,
	// One row per (tracker, client machine, caller): when each machine last synced its
	// local copy of a tracker (the global memory tracker included).
	`CREATE TABLE IF NOT EXISTS tracker_sync_clients (
  tracker_id   TEXT NOT NULL,
  client_host  TEXT NOT NULL,
  caller       TEXT NOT NULL DEFAULT '',
  last_sync_at INTEGER NOT NULL DEFAULT 0,
  summary      TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (tracker_id, client_host, caller)
)`,
	`CREATE TABLE IF NOT EXISTS scoped_memories (
  scope      TEXT NOT NULL,
  scope_key  TEXT NOT NULL DEFAULT '',
  key        TEXT NOT NULL,
  content    TEXT NOT NULL,
  tags_json  TEXT NOT NULL DEFAULT '[]',
  updated_at TEXT NOT NULL,
  updated_by TEXT NOT NULL DEFAULT '',
  deleted    INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (scope, scope_key, key)
)`,
	`CREATE INDEX IF NOT EXISTS idx_scoped_memories_scope ON scoped_memories(scope, scope_key, deleted, updated_at)`,
	// Work items (W1, design 2026-10-05-work-items-and-steward-design.md §4.1). A
	// work item is "one thing the human is doing", independent of the terminal
	// sessions that work on it; sessions attach/detach (work_item_sessions), every
	// change is appended to work_journal (never rewritten), and links point at
	// issues / plans / todos / jobs. All four tables are new, so no migrate() ALTER.
	`CREATE TABLE IF NOT EXISTS work_items (
  id               TEXT PRIMARY KEY,
  title            TEXT NOT NULL DEFAULT '',
  goal             TEXT NOT NULL DEFAULT '',
  status           TEXT NOT NULL DEFAULT 'active',
  status_source    TEXT NOT NULL DEFAULT 'auto',
  blocker_kind     TEXT NOT NULL DEFAULT '',
  blocker_text     TEXT NOT NULL DEFAULT '',
  next_step        TEXT NOT NULL DEFAULT '',
  summary          TEXT NOT NULL DEFAULT '',
  project_key      TEXT NOT NULL DEFAULT '',
  workspace        TEXT NOT NULL DEFAULT '',
  priority         INTEGER NOT NULL DEFAULT 0,
  park_until       INTEGER NOT NULL DEFAULT 0,
  park_note        TEXT NOT NULL DEFAULT '',
  remind_at        INTEGER NOT NULL DEFAULT 0,
  reminded_at      INTEGER NOT NULL DEFAULT 0,
  source           TEXT NOT NULL DEFAULT 'human',
  unsorted         INTEGER NOT NULL DEFAULT 0,
  merged_into      TEXT NOT NULL DEFAULT '',
  rev              INTEGER NOT NULL DEFAULT 1,
  created_at       INTEGER NOT NULL,
  updated_at       INTEGER NOT NULL,
  updated_by       TEXT NOT NULL DEFAULT '',
  closed_at        INTEGER NOT NULL DEFAULT 0,
  last_activity_at INTEGER NOT NULL DEFAULT 0,
  status_at        INTEGER NOT NULL DEFAULT 0,
  capture_text     TEXT NOT NULL DEFAULT ''
)`,
	`CREATE INDEX IF NOT EXISTS idx_work_items_status ON work_items(status, updated_at)`,
	`CREATE INDEX IF NOT EXISTS idx_work_items_project ON work_items(project_key)`,
	`CREATE TABLE IF NOT EXISTS work_item_sessions (
  work_item_id TEXT NOT NULL,
  session_id   TEXT NOT NULL,
  role         TEXT NOT NULL DEFAULT 'current',
  attached_at  INTEGER NOT NULL,
  detached_at  INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (work_item_id, session_id)
)`,
	`CREATE INDEX IF NOT EXISTS idx_work_item_sessions_sid ON work_item_sessions(session_id)`,
	`CREATE TABLE IF NOT EXISTS work_journal (
  id           INTEGER PRIMARY KEY AUTOINCREMENT,
  work_item_id TEXT NOT NULL,
  kind         TEXT NOT NULL,
  text         TEXT NOT NULL DEFAULT '',
  by           TEXT NOT NULL DEFAULT '',
  at           INTEGER NOT NULL,
  origin_item  TEXT NOT NULL DEFAULT '',
  level        TEXT NOT NULL DEFAULT 'detail'
)`,
	`CREATE INDEX IF NOT EXISTS idx_work_journal_item ON work_journal(work_item_id, id)`,
	`CREATE TABLE IF NOT EXISTS work_links (
  work_item_id TEXT NOT NULL,
  kind         TEXT NOT NULL,
  ref          TEXT NOT NULL,
  created_at   INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (work_item_id, kind, ref)
)`,
	`CREATE INDEX IF NOT EXISTS idx_work_links_kind_ref ON work_links(kind, ref)`,
	// Stage flow (design 2026-11-18 §6, plan 2026-11-26): one flow per work item, with the
	// template's steps snapshotted at start. A new table, so no migrate() ALTER.
	`CREATE TABLE IF NOT EXISTS work_stages (
  work_item_id    TEXT PRIMARY KEY,
  template        TEXT NOT NULL DEFAULT '',
  steps_json      TEXT NOT NULL DEFAULT '[]',
  step            INTEGER NOT NULL DEFAULT 0,
  step_entered_at INTEGER NOT NULL DEFAULT 0,
  level           TEXT NOT NULL DEFAULT 'record',
  status          TEXT NOT NULL DEFAULT 'active',
  blocked_reason  TEXT NOT NULL DEFAULT '',
  doing_done_sha  TEXT NOT NULL DEFAULT '',
  approved_step   INTEGER NOT NULL DEFAULT -1,
  review_max      INTEGER NOT NULL DEFAULT 2,
  plan_doc        INTEGER NOT NULL DEFAULT 0,
  repo            TEXT NOT NULL DEFAULT '',
  start_sha       TEXT NOT NULL DEFAULT '',
  created_at      INTEGER NOT NULL DEFAULT 0,
  updated_at      INTEGER NOT NULL DEFAULT 0,
  rev             INTEGER NOT NULL DEFAULT 0
)`,
	`CREATE INDEX IF NOT EXISTS idx_work_stages_status ON work_stages(status)`,
	`CREATE TABLE IF NOT EXISTS work_kv (
  k TEXT PRIMARY KEY,
  v TEXT NOT NULL DEFAULT ''
)`,
	// W2a (design §14): who wrote each descriptive field and when (field-level source),
	// the request ledger (report / handoff / summarize asks and their outcome), the
	// summarizer's pending / dismissed suggestions and its run log (cost control).
	`CREATE TABLE IF NOT EXISTS work_field_sources (
  work_item_id TEXT NOT NULL,
  field        TEXT NOT NULL,
  by           TEXT NOT NULL DEFAULT '',
  at           INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (work_item_id, field)
)`,
	`CREATE TABLE IF NOT EXISTS work_requests (
  id           TEXT PRIMARY KEY,
  work_item_id TEXT NOT NULL,
  session_id   TEXT NOT NULL DEFAULT '',
  kind         TEXT NOT NULL,
  state        TEXT NOT NULL,
  channel      TEXT NOT NULL DEFAULT '',
  text         TEXT NOT NULL DEFAULT '',
  by           TEXT NOT NULL DEFAULT '',
  error        TEXT NOT NULL DEFAULT '',
  created_at   INTEGER NOT NULL,
  sent_at      INTEGER NOT NULL DEFAULT 0,
  answered_at  INTEGER NOT NULL DEFAULT 0,
  deadline     INTEGER NOT NULL DEFAULT 0,
  parent_id    TEXT NOT NULL DEFAULT ''
)`,
	`CREATE INDEX IF NOT EXISTS idx_work_requests_item ON work_requests(work_item_id, created_at)`,
	`CREATE INDEX IF NOT EXISTS idx_work_requests_state ON work_requests(state, deadline)`,
	`CREATE TABLE IF NOT EXISTS work_suggestions (
  work_item_id TEXT NOT NULL,
  field        TEXT NOT NULL,
  value        TEXT NOT NULL DEFAULT '',
  confidence   REAL NOT NULL DEFAULT 0,
  by           TEXT NOT NULL DEFAULT '',
  at           INTEGER NOT NULL DEFAULT 0,
  state        TEXT NOT NULL DEFAULT 'pending',
  job_id       TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (work_item_id, field)
)`,
	`CREATE TABLE IF NOT EXISTS work_summaries (
  id           INTEGER PRIMARY KEY AUTOINCREMENT,
  work_item_id TEXT NOT NULL,
  session_id   TEXT NOT NULL DEFAULT '',
  at           INTEGER NOT NULL,
  activity_at  INTEGER NOT NULL DEFAULT 0,
  state        TEXT NOT NULL,
  job_id       TEXT NOT NULL DEFAULT '',
  cause        TEXT NOT NULL DEFAULT '',
  error        TEXT NOT NULL DEFAULT ''
)`,
	// summarizer_sessions is the tidy-up's own session book (gofer-ayu0): one row per
	// project remembers the agent session the summarizer reuses, how many tidy-ups it
	// has served and when it was opened, so the rotation can be decided without reading
	// the job table.
	`CREATE TABLE IF NOT EXISTS summarizer_sessions (
  project_key  TEXT PRIMARY KEY,
  session_id   TEXT NOT NULL DEFAULT '',
  last_job_id  TEXT NOT NULL DEFAULT '',
  runs         INTEGER NOT NULL DEFAULT 0,
  created_at   INTEGER NOT NULL DEFAULT 0,
  updated_at   INTEGER NOT NULL DEFAULT 0
)`,
	// audit_events is the append-only audit trail for destructive actions on things that
	// stop existing (N1 §A, eb2k): kind (e.g. work.deleted), the target's id, the actor and
	// the time. It never holds titles or content - the row outlives the thing it describes.
	`CREATE TABLE IF NOT EXISTS audit_events (
  id          INTEGER PRIMARY KEY AUTOINCREMENT,
  kind        TEXT NOT NULL,
  target_id   TEXT NOT NULL,
  actor       TEXT NOT NULL DEFAULT '',
  at          INTEGER NOT NULL,
  detail_json TEXT NOT NULL DEFAULT ''
)`,
	`CREATE INDEX IF NOT EXISTS idx_audit_events_target ON audit_events(target_id, at)`,
	`CREATE INDEX IF NOT EXISTS idx_audit_events_kind ON audit_events(kind, at)`,
	// trigger_receipts is the durable idempotency ledger. The unique key is the
	// trigger name plus the provider's stable event id; it is intentionally separate
	// from jobs.request_id because a trigger may be retried after a process restart.
	`CREATE TABLE IF NOT EXISTS trigger_receipts (
  trigger_name TEXT NOT NULL,
  external_event_id TEXT NOT NULL,
  request_id TEXT NOT NULL,
  body_hash TEXT NOT NULL,
  source TEXT NOT NULL DEFAULT '',
  received_at INTEGER NOT NULL,
  status TEXT NOT NULL,
  job_id TEXT NOT NULL DEFAULT '',
  last_error TEXT NOT NULL DEFAULT '',
  expires_at INTEGER NOT NULL,
  PRIMARY KEY (trigger_name, external_event_id)
 )`,
	`CREATE INDEX IF NOT EXISTS idx_trigger_receipts_expiry ON trigger_receipts(expires_at)`,
	// worker_enrollments holds worker self-enrollment requests (design
	// 2026-10-17-worker-self-enrollment): a short-lived pending request that a human
	// accepts or rejects. It stores only the SHA-256 of the enroll secret and the token
	// fingerprint, never a token.
	`CREATE TABLE IF NOT EXISTS worker_enrollments (
  id              TEXT PRIMARY KEY,
  state           TEXT NOT NULL,
  secret_hash     TEXT NOT NULL,
  pairing_code    TEXT NOT NULL,
  code_failures   INTEGER NOT NULL DEFAULT 0,
  secret_failures INTEGER NOT NULL DEFAULT 0,
  requested_id    TEXT NOT NULL DEFAULT '',
  worker_id       TEXT NOT NULL DEFAULT '',
  labels_json     TEXT NOT NULL DEFAULT '',
  projects_json   TEXT NOT NULL DEFAULT '',
  host_json       TEXT NOT NULL DEFAULT '',
  source          TEXT NOT NULL DEFAULT '',
  token_fp        TEXT NOT NULL DEFAULT '',
  created_at      INTEGER NOT NULL,
  decide_until    INTEGER NOT NULL,
  collect_until   INTEGER NOT NULL DEFAULT 0,
  decided_at      INTEGER NOT NULL DEFAULT 0,
  decided_by      TEXT NOT NULL DEFAULT '',
  reason          TEXT NOT NULL DEFAULT '',
  collected_at    INTEGER NOT NULL DEFAULT 0
)`,
	`CREATE INDEX IF NOT EXISTS idx_worker_enrollments_state ON worker_enrollments(state, created_at)`,
	`CREATE INDEX IF NOT EXISTS idx_worker_enrollments_source ON worker_enrollments(source, state)`,
	// N3 T3 「稍后」 (design §2.3): one row per snoozed home-page card. until_at / until_job_id
	// say when it returns, activity_at is the card's activity at snooze time (a newer one
	// wakes it early) and woke_at / woke_reason mark a snooze that ended, so the card
	// comes back flagged until it is handled.
	`CREATE TABLE IF NOT EXISTS today_snooze (
  card_key     TEXT PRIMARY KEY,
  until_at     INTEGER NOT NULL DEFAULT 0,
  until_job_id TEXT NOT NULL DEFAULT '',
  activity_at  INTEGER NOT NULL DEFAULT 0,
  created_at   INTEGER NOT NULL,
  woke_at      INTEGER NOT NULL DEFAULT 0,
  woke_reason  TEXT NOT NULL DEFAULT ''
)`,
	`CREATE INDEX IF NOT EXISTS idx_work_summaries_session ON work_summaries(session_id, at)`,
	`CREATE INDEX IF NOT EXISTS idx_work_summaries_at ON work_summaries(at)`,
	// W2b (design §14.4): the steward's job marker (server-stamped, so a recovered
	// resident session gets its credential kind and MCP injection back), the events it
	// is told about, the review log and the merge suggestions it records for a person.
	`CREATE TABLE IF NOT EXISTS steward_jobs (
  job_id     TEXT PRIMARY KEY,
  created_at INTEGER NOT NULL DEFAULT 0
)`,
	`CREATE TABLE IF NOT EXISTS steward_events (
  id         INTEGER PRIMARY KEY AUTOINCREMENT,
  kind       TEXT NOT NULL,
  ref        TEXT NOT NULL,
  detail     TEXT NOT NULL DEFAULT '',
  at         INTEGER NOT NULL,
  handled_at INTEGER NOT NULL DEFAULT 0,
  UNIQUE (kind, ref)
)`,
	`CREATE INDEX IF NOT EXISTS idx_steward_events_pending ON steward_events(handled_at, at)`,
	`CREATE TABLE IF NOT EXISTS steward_reviews (
  id         INTEGER PRIMARY KEY AUTOINCREMENT,
  day        TEXT NOT NULL,
  state      TEXT NOT NULL,
  cause      TEXT NOT NULL DEFAULT '',
  item_ids   TEXT NOT NULL DEFAULT '',
  summary    TEXT NOT NULL DEFAULT '',
  job_id     TEXT NOT NULL DEFAULT '',
  started_at INTEGER NOT NULL,
  ended_at   INTEGER NOT NULL DEFAULT 0,
  error      TEXT NOT NULL DEFAULT ''
)`,
	`CREATE INDEX IF NOT EXISTS idx_steward_reviews_day ON steward_reviews(day, id)`,
	// The steward's observe-only record (design 2026-11-01 §4.5): what a proactive review asked
	// for and the server did NOT do.
	`CREATE TABLE IF NOT EXISTS steward_observations (
  id        INTEGER PRIMARY KEY AUTOINCREMENT,
  review_id INTEGER NOT NULL DEFAULT 0,
  at        INTEGER NOT NULL,
  method    TEXT NOT NULL,
  path      TEXT NOT NULL,
  body      TEXT NOT NULL DEFAULT ''
)`,
	`CREATE TABLE IF NOT EXISTS work_merge_suggestions (
  id        INTEGER PRIMARY KEY AUTOINCREMENT,
  target_id TEXT NOT NULL,
  source_id TEXT NOT NULL,
  reason    TEXT NOT NULL DEFAULT '',
  by        TEXT NOT NULL DEFAULT '',
  at        INTEGER NOT NULL,
  state     TEXT NOT NULL DEFAULT 'pending'
)`,
	`CREATE INDEX IF NOT EXISTS idx_work_merge_suggestions_state ON work_merge_suggestions(state, at)`,
	// idx_jobs_ended serves the dashboard overview (GET /v1/stats/overview): every
	// periodic metric there is a range scan on ended_at.
	`CREATE INDEX IF NOT EXISTS idx_jobs_ended ON jobs(ended_at)`,
	// job_metrics is the dashboard's per-job derived metrics side table (gofer-yelm P2):
	// computed once when a job ends (or by `gofer tool stats-backfill`) so the overview
	// never parses logs / JSON on the request path. A NULL column means "no source for
	// this metric", never zero. version is the formula generation (a formula change
	// recomputes by version). New table: no migrate() ALTER.
	`CREATE TABLE IF NOT EXISTS job_metrics (
  job_id            TEXT PRIMARY KEY,
  model             TEXT,
  turns             INTEGER,
  tool_calls        INTEGER,
  human_count       INTEGER,
  human_wait_sec    INTEGER,
  active_sec        INTEGER,
  commits           INTEGER,
  files_changed     INTEGER,
  insertions        INTEGER,
  deletions         INTEGER,
  input_tokens      INTEGER,
  output_tokens     INTEGER,
  cache_read_tokens INTEGER,
  cost_usd          REAL,
  computed_at       INTEGER NOT NULL,
  version           INTEGER NOT NULL
)`,
	// mail is the gofer 信箱 (design 2026-10-16-session-topics-mailbox-and-inbox-design.md
	// 「二、gofer 信箱」): one row per letter between a session, a caller and a job, with its
	// author, the address it was sent to and the recipient that address resolved to, its
	// conversation thread and its delivery state machine (see mail.go). The retired presence
	// `messages` table above is unrelated and stays unread. The idx_mail_* indexes serve the
	// recipient + state scan (a session's unread letters), the thread read, the lease sweep
	// and the delivery-deadline sweep. A new table + indexes only, so Open creates it on a
	// pre-existing database too (IF NOT EXISTS) — no migrate() ALTER is involved.
	`CREATE TABLE IF NOT EXISTS mail (
  id              INTEGER PRIMARY KEY AUTOINCREMENT,
  thread_id       TEXT NOT NULL,
  reply_to        INTEGER,
  from_kind       TEXT NOT NULL,
  from_id         TEXT NOT NULL DEFAULT '',
  from_caller     TEXT NOT NULL DEFAULT '',
  to_address      TEXT NOT NULL DEFAULT '',
  to_kind         TEXT NOT NULL DEFAULT '',
  to_id           TEXT NOT NULL DEFAULT '',
  to_caller       TEXT NOT NULL DEFAULT '',
  job_id          TEXT NOT NULL DEFAULT '',
  urgent          INTEGER NOT NULL DEFAULT 0,
  body            TEXT NOT NULL DEFAULT '',
  state           TEXT NOT NULL,
  claimed_by      TEXT NOT NULL DEFAULT '',
  claim_until     INTEGER NOT NULL DEFAULT 0,
  attempts        INTEGER NOT NULL DEFAULT 0,
  last_error      TEXT NOT NULL DEFAULT '',
  created_at      INTEGER NOT NULL,
  delivered_at    INTEGER,
  read_at         INTEGER,
  deliver_by      INTEGER NOT NULL DEFAULT 0,
  capture_item_id TEXT NOT NULL DEFAULT '',
  broadcast_id    INTEGER NOT NULL DEFAULT 0,
  ack_kind        TEXT NOT NULL DEFAULT '',
  ack_by          TEXT NOT NULL DEFAULT '',
  ack_at          INTEGER NOT NULL DEFAULT 0,
  team_id         TEXT NOT NULL DEFAULT '',
  hop             INTEGER NOT NULL DEFAULT 0,
  route_key       TEXT NOT NULL DEFAULT '',
  system_kind     TEXT NOT NULL DEFAULT ''
)`,
	`CREATE INDEX IF NOT EXISTS idx_mail_to_state ON mail(to_kind, to_id, state, id)`,
	`CREATE INDEX IF NOT EXISTS idx_mail_from ON mail(from_kind, from_id, id)`,
	`CREATE INDEX IF NOT EXISTS idx_mail_thread ON mail(thread_id, id)`,
	`CREATE INDEX IF NOT EXISTS idx_mail_claim ON mail(state, claim_until)`,
	`CREATE INDEX IF NOT EXISTS idx_mail_due ON mail(state, deliver_by)`,
	// mail_resident_agents remembers the resident session gofer started for an `agent:<名字>`
	// address (design 2026-10-22 mail-agent-address「D3」): one row per (name, project), the job
	// it currently runs, the letters it took, and the session to carry over when it has to be
	// started again. status is "resident" (the row's job is the live one), "ended" (stopped,
	// idle or by hand) or "failed" (could not be started). A new table + index only (IF NOT
	// EXISTS) — no migrate() ALTER; an older binary simply ignores it.
	`CREATE TABLE IF NOT EXISTS mail_resident_agents (
  name       TEXT NOT NULL,
  project    TEXT NOT NULL DEFAULT '',
  job_id     TEXT NOT NULL DEFAULT '',
  session_id TEXT NOT NULL DEFAULT '',
  letters    INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL,
  ended_at   INTEGER NOT NULL DEFAULT 0,
  status     TEXT NOT NULL,
  last_error TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (name, project)
)`,
	`CREATE INDEX IF NOT EXISTS idx_mail_resident_status ON mail_resident_agents(status)`,
	// seats is the roster of long-lived working positions (design 2026-11-18 resident-sessions
	// §4): one row per (caller, project, name); current_ref is the terminal session id or the
	// ACP job id sitting in it ('' = vacant). Ordering and pinning are NOT stored here (the
	// workbench layout owns them). New tables and indexes only (IF NOT EXISTS) — no migrate()
	// ALTER; an older binary simply ignores them.
	`CREATE TABLE IF NOT EXISTS seats (
  id          TEXT PRIMARY KEY,
  caller_id   TEXT NOT NULL DEFAULT '',
  project_key TEXT NOT NULL DEFAULT '',
  name        TEXT NOT NULL,
  rel_cwd     TEXT NOT NULL DEFAULT '',
  purpose     TEXT NOT NULL DEFAULT '',
  charter     TEXT NOT NULL DEFAULT '',
  charter_by  TEXT NOT NULL DEFAULT 'user',
  kind        TEXT NOT NULL DEFAULT 'terminal',
  agent       TEXT NOT NULL DEFAULT '',
  current_ref TEXT NOT NULL DEFAULT '',
  notice_ref  TEXT NOT NULL DEFAULT '',
  charter_ref TEXT NOT NULL DEFAULT '',
  archived_at INTEGER,
  created_at  INTEGER NOT NULL,
  updated_at  INTEGER NOT NULL
)`,
	`CREATE UNIQUE INDEX IF NOT EXISTS idx_seats_name ON seats(caller_id, project_key, name) WHERE archived_at IS NULL`,
	`CREATE UNIQUE INDEX IF NOT EXISTS idx_seats_current_ref ON seats(current_ref) WHERE current_ref <> ''`,
	`CREATE TABLE IF NOT EXISTS seat_bindings (
  id       INTEGER PRIMARY KEY AUTOINCREMENT,
  seat_id  TEXT NOT NULL,
  action   TEXT NOT NULL,
  from_ref TEXT NOT NULL DEFAULT '',
  to_ref   TEXT NOT NULL DEFAULT '',
  by       TEXT NOT NULL DEFAULT '',
  at       INTEGER NOT NULL
)`,
	`CREATE INDEX IF NOT EXISTS idx_seat_bindings_seat ON seat_bindings(seat_id, id)`,
	`CREATE TABLE IF NOT EXISTS seat_charter_history (
  id       INTEGER PRIMARY KEY AUTOINCREMENT,
  seat_id  TEXT NOT NULL,
  purpose  TEXT NOT NULL DEFAULT '',
  charter  TEXT NOT NULL DEFAULT '',
  by       TEXT NOT NULL DEFAULT '',
  at       INTEGER NOT NULL
)`,
	`CREATE INDEX IF NOT EXISTS idx_seat_charter_history_seat ON seat_charter_history(seat_id, id)`,
	// seat_pending_messages holds the text of a seat schedule that found nobody to take it, until
	// the seat can: one live row per (seat, schedule) — a later due run updates it and counts
	// up. A row is live while delivered_at = 0 AND dropped_at = 0; claimed_at stamps a delivery
	// in flight so two sweeps never send one row twice. New table + indexes only (IF NOT EXISTS).
	`CREATE TABLE IF NOT EXISTS seat_pending_messages (
  id            INTEGER PRIMARY KEY AUTOINCREMENT,
  seat_id       TEXT NOT NULL,
  schedule_id   TEXT NOT NULL,
  schedule_name TEXT NOT NULL DEFAULT '',
  text          TEXT NOT NULL DEFAULT '',
  origin        TEXT NOT NULL DEFAULT '',
  count         INTEGER NOT NULL DEFAULT 1,
  created_at    INTEGER NOT NULL,
  updated_at    INTEGER NOT NULL,
  claimed_at    INTEGER NOT NULL DEFAULT 0,
  delivered_at  INTEGER NOT NULL DEFAULT 0,
  dropped_at    INTEGER NOT NULL DEFAULT 0
)`,
	`CREATE UNIQUE INDEX IF NOT EXISTS idx_seat_pending_live ON seat_pending_messages(seat_id, schedule_id) WHERE delivered_at = 0 AND dropped_at = 0`,
	// teams / team_members / team_routes / team_evals are the phase-3 Team entities (design
	// 2026-11-18 §7, plan 2026-11-26-team-plan.md §2.1): a team is one leader seat plus member
	// seats of ONE project; routes and evals are append-only records. Archiving a team sets
	// archived_at (its members rows stay as history; an archived team no longer counts for a
	// seat's "one team at a time"). New tables + indexes only (IF NOT EXISTS) — no migrate()
	// ALTER; an older binary simply ignores them.
	`CREATE TABLE IF NOT EXISTS teams (
  id               TEXT PRIMARY KEY,
  caller_id        TEXT NOT NULL DEFAULT '',
  project_key      TEXT NOT NULL,
  name             TEXT NOT NULL,
  leader_seat_id   TEXT NOT NULL,
  brief            TEXT NOT NULL DEFAULT '',
  relay_mode       TEXT NOT NULL DEFAULT 'leader',
  relay_round_limit INTEGER NOT NULL DEFAULT 3,
  relay_daily_limit INTEGER NOT NULL DEFAULT 20,
  merge_window_sec INTEGER NOT NULL DEFAULT 120,
  archived_at      INTEGER,
  created_at       INTEGER NOT NULL,
  updated_at       INTEGER NOT NULL
)`,
	`CREATE UNIQUE INDEX IF NOT EXISTS idx_teams_name ON teams(project_key, name) WHERE archived_at IS NULL`,
	`CREATE INDEX IF NOT EXISTS idx_teams_leader ON teams(leader_seat_id)`,
	`CREATE TABLE IF NOT EXISTS team_members (
  team_id  TEXT NOT NULL,
  seat_id  TEXT NOT NULL,
  role     TEXT NOT NULL DEFAULT 'member',
  added_at INTEGER NOT NULL,
  PRIMARY KEY (team_id, seat_id)
)`,
	`CREATE INDEX IF NOT EXISTS idx_team_members_seat ON team_members(seat_id)`,
	`CREATE TABLE IF NOT EXISTS team_routes (
  id          INTEGER PRIMARY KEY AUTOINCREMENT,
  team_id     TEXT NOT NULL,
  mail_id     INTEGER NOT NULL DEFAULT 0,
  from_ref    TEXT NOT NULL DEFAULT '',
  to_seat_ids TEXT NOT NULL DEFAULT '[]',
  rule        TEXT NOT NULL DEFAULT '',
  hop         INTEGER NOT NULL DEFAULT 0,
  route_key   TEXT NOT NULL DEFAULT '',
  outcome     TEXT NOT NULL,
  decided_at  INTEGER NOT NULL
)`,
	`CREATE INDEX IF NOT EXISTS idx_team_routes_team ON team_routes(team_id, id)`,
	`CREATE UNIQUE INDEX IF NOT EXISTS idx_team_routes_key ON team_routes(team_id, route_key) WHERE route_key <> ''`,
	`CREATE TABLE IF NOT EXISTS team_evals (
  id         INTEGER PRIMARY KEY AUTOINCREMENT,
  team_id    TEXT NOT NULL,
  leader_ref TEXT NOT NULL DEFAULT '',
  turn_ref   TEXT NOT NULL DEFAULT '',
  outcome    TEXT NOT NULL,
  reason     TEXT NOT NULL DEFAULT '',
  at         INTEGER NOT NULL
)`,
	`CREATE INDEX IF NOT EXISTS idx_team_evals_team ON team_evals(team_id, id)`,
	// waiting_notices records, per subject of the 「等我」 list, that its owner was told: one row
	// per stay in the list (entered_at .. cleared_at). notified_at / reminded_at are stamped
	// where the notice is sent, so a restart neither repeats nor skips one. At most one row per
	// subject is open (cleared_at IS NULL). A new table + indexes only (IF NOT EXISTS).
	`CREATE TABLE IF NOT EXISTS waiting_notices (
  id          INTEGER PRIMARY KEY AUTOINCREMENT,
  caller_id   TEXT NOT NULL DEFAULT '',
  subject_key TEXT NOT NULL,
  category    TEXT NOT NULL DEFAULT '',
  entered_at  INTEGER NOT NULL,
  notified_at INTEGER,
  reminded_at INTEGER,
  cleared_at  INTEGER
)`,
	`CREATE UNIQUE INDEX IF NOT EXISTS idx_waiting_notices_open ON waiting_notices(subject_key) WHERE cleared_at IS NULL`,
	// threads / thread_events are the external-thread ledger (design 2026-11-30-closed-loop-
	// backbone §4–§5): one thread per (source, external_key), its events queued with a
	// per-thread seq and a pending / dispatched / done / dropped state. batch groups the events
	// one dispatch took; dispatch_ref names what carries the batch (job id / session id) so a
	// restart can settle it. New tables + indexes only (IF NOT EXISTS) — no migrate() ALTER.
	`CREATE TABLE IF NOT EXISTS threads (
  id               TEXT PRIMARY KEY,
  source           TEXT NOT NULL,
  external_key     TEXT NOT NULL,
  project_key      TEXT NOT NULL DEFAULT '',
  work_item_id     TEXT NOT NULL DEFAULT '',
  owner            TEXT NOT NULL DEFAULT 'job',
  state            TEXT NOT NULL DEFAULT 'open',
  reply_target     TEXT NOT NULL DEFAULT '',
  cursor           TEXT NOT NULL DEFAULT '',
  created_at       INTEGER NOT NULL,
  last_event_at    INTEGER NOT NULL DEFAULT 0,
  last_dispatch_at INTEGER NOT NULL DEFAULT 0,
  dispatch_day     TEXT NOT NULL DEFAULT '',
  dispatch_count   INTEGER NOT NULL DEFAULT 0,
  limited_at       INTEGER NOT NULL DEFAULT 0
)`,
	`CREATE UNIQUE INDEX IF NOT EXISTS idx_threads_source_key ON threads(source, external_key)`,
	`CREATE INDEX IF NOT EXISTS idx_threads_owner ON threads(owner, state)`,
	`CREATE TABLE IF NOT EXISTS thread_events (
  thread_id     TEXT NOT NULL,
  seq           INTEGER NOT NULL,
  kind          TEXT NOT NULL DEFAULT '',
  summary       TEXT NOT NULL DEFAULT '',
  payload       TEXT NOT NULL DEFAULT '',
  dedup_key     TEXT NOT NULL DEFAULT '',
  state         TEXT NOT NULL DEFAULT 'pending',
  batch         INTEGER NOT NULL DEFAULT 0,
  dispatch_ref  TEXT NOT NULL DEFAULT '',
  created_at    INTEGER NOT NULL,
  dispatched_at INTEGER NOT NULL DEFAULT 0,
  done_at       INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (thread_id, seq)
)`,
	`CREATE UNIQUE INDEX IF NOT EXISTS idx_thread_events_dedup ON thread_events(thread_id, dedup_key) WHERE dedup_key <> ''`,
	`CREATE INDEX IF NOT EXISTS idx_thread_events_state ON thread_events(state, thread_id)`,
	// attachments is the workbench image-attachment index (design 2026-10-19-workbench-image-
	// attachments-design.md 「附件存储（server）」): one row per uploaded file, the file itself
	// lives under <config-dir>/attachments/ (path is relative to that root). thread_id is empty
	// until the file is sent with a message; BindAttachment then fills thread_id and the
	// ref_kind / ref_id pair that names the message it travelled with. expires_at 0 = kept
	// forever. A new table + indexes only (IF NOT EXISTS) — no migrate() ALTER; an older binary
	// simply ignores it.
	`CREATE TABLE IF NOT EXISTS attachments (
  id         TEXT PRIMARY KEY,
  caller     TEXT NOT NULL DEFAULT '',
  thread_id  TEXT NOT NULL DEFAULT '',
  ref_kind   TEXT NOT NULL DEFAULT '',
  ref_id     TEXT NOT NULL DEFAULT '',
  mime       TEXT NOT NULL,
  bytes      INTEGER NOT NULL,
  sha256     TEXT NOT NULL DEFAULT '',
  width      INTEGER NOT NULL DEFAULT 0,
  height     INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL,
  expires_at INTEGER NOT NULL DEFAULT 0,
  path       TEXT NOT NULL
)`,
	`CREATE INDEX IF NOT EXISTS idx_attachments_thread ON attachments(thread_id)`,
	`CREATE INDEX IF NOT EXISTS idx_attachments_expires ON attachments(expires_at)`,
	// refs is the reverse index of object references found in free text (issue gofer-w9b2):
	// one row per (source object, field, referenced object id). Writing a source field
	// deletes that source's rows for that field first, so an edit replaces the old set.
	`CREATE TABLE IF NOT EXISTS refs (
  src_kind   TEXT NOT NULL,
  src_id     TEXT NOT NULL,
  dst_kind   TEXT NOT NULL,
  dst_id     TEXT NOT NULL,
  field      TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  PRIMARY KEY (src_kind, src_id, dst_kind, dst_id, field)
)`,
	`CREATE INDEX IF NOT EXISTS idx_refs_dst ON refs(dst_kind, dst_id, created_at)`,
	`CREATE INDEX IF NOT EXISTS idx_refs_src ON refs(src_kind, src_id, field)`,
	`CREATE TABLE IF NOT EXISTS background_agent_sessions (
  kind TEXT NOT NULL,
  session_id TEXT NOT NULL,
  agent TEXT NOT NULL DEFAULT '',
  project TEXT NOT NULL DEFAULT '',
  work_dir TEXT NOT NULL DEFAULT '',
  model TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL,
  last_used_at INTEGER NOT NULL,
  runs INTEGER NOT NULL DEFAULT 0,
  context_used INTEGER,
  context_limit INTEGER,
  last_usage_json TEXT,
  state TEXT NOT NULL DEFAULT 'active',
  manual_reset INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (kind, session_id)
)`,
	`CREATE INDEX IF NOT EXISTS idx_background_agent_sessions_key ON background_agent_sessions(kind, project, work_dir, agent, model)`,
	`CREATE TABLE IF NOT EXISTS background_agent_runs (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  kind TEXT NOT NULL,
  job_id TEXT NOT NULL DEFAULT '',
  session_id TEXT NOT NULL DEFAULT '',
  started_at INTEGER NOT NULL,
  ended_at INTEGER,
  status TEXT NOT NULL,
  input_bytes INTEGER NOT NULL DEFAULT 0,
  output_bytes INTEGER NOT NULL DEFAULT 0,
  usage_json TEXT,
  error TEXT
)`,
	`CREATE INDEX IF NOT EXISTS idx_background_agent_runs_kind_time ON background_agent_runs(kind, started_at)`,
}

// Open opens (creating if absent) the SQLite database at path, applies the schema
// and returns a ready Store. The parent directory is created if needed; the db
// file is restricted to 0600 (private; see design §12). Callers must Close it.
func Open(path string) (*Store, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("jobstore: empty db path")
	}
	// SQLite creates the db file but not its parent directory.
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, fmt.Errorf("jobstore: create db dir: %w", err)
		}
	}

	// modernc applies every _pragma to EACH pooled connection as it is opened,
	// so busy_timeout/foreign_keys hold for all goroutines (not just the first).
	// WAL is a persistent db setting; re-asserting it per connection is harmless.
	// synchronous(NORMAL) is SQLite's recommended pairing with WAL: commits stay
	// durable across a process crash and the file can never be corrupted; only a
	// power loss / OS crash may drop the last few commits. FULL (the default) fsyncs
	// every statement, which made a fresh Open (schema + migrations) take ~290ms
	// instead of ~22ms and dominated the test suite.
	// secure_delete zeroes freed cell space, so a redacted or deleted value does not
	// linger in the page images (job redact/delete then checkpoint the WAL away).
	// _txlock=immediate: every transaction takes the write lock at BEGIN, where the busy
	// handler applies. A deferred one that reads first and writes later (SELECT version,
	// then INSERT) fails at once with "database is locked" when any other writer holds the
	// lock, because SQLite never waits on a read-to-write upgrade.
	dsn := fmt.Sprintf(
		"file:%s?_txlock=immediate&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=busy_timeout(%d)&_pragma=foreign_keys(1)&_pragma=secure_delete(1)",
		path, busyTimeoutMS,
	)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("jobstore: open %q: %w", path, err)
	}
	if err := db.Ping(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("jobstore: ping %q: %w", path, err)
	}

	s := &Store{db: db, path: path, sessionMessageLogRoot: filepath.Dir(path)}
	if err := s.applySchema(); err != nil {
		_ = db.Close()
		return nil, err
	}
	// migrate runs AFTER applySchema so additive columns/indexes introduced after
	// the initial schema are present on both fresh and pre-existing databases.
	if err := s.migrate(); err != nil {
		_ = db.Close()
		return nil, err
	}
	// Best-effort: the db (and its -wal/-shm side files) live in the private logs
	// area; tighten perms on the main file regardless of umask.
	_ = os.Chmod(path, 0o600)
	return s, nil
}

// applySchema runs the DDL. Each statement is idempotent (IF NOT EXISTS), so it
// is safe to call on every Open.
func (s *Store) applySchema() error {
	for _, stmt := range schemaStmts {
		if _, err := s.db.Exec(stmt); err != nil {
			return fmt.Errorf("jobstore: apply schema: %w", err)
		}
	}
	for _, stmt := range guestSchemaStmts {
		if _, err := s.db.Exec(stmt); err != nil {
			return fmt.Errorf("jobstore: apply guest schema: %w", err)
		}
	}
	return nil
}

// migrate adds columns/indexes introduced after the initial C1 schema (additive
// only — never drops or rewrites). SQLite has no ADD COLUMN IF NOT EXISTS, so we
// probe `PRAGMA table_info` first; the partial unique index is created here (not
// in schemaStmts) because it references request_id, which does not exist on a
// pre-existing C1 database until the ALTER below runs. Idempotent on every Open.
func (s *Store) migrate() error {
	if _, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS inbox_item_state (
		caller_id TEXT NOT NULL, item_key TEXT NOT NULL, column_name TEXT NOT NULL,
		source_revision TEXT NOT NULL, seen_at INTEGER, cleared_at INTEGER, restored_at INTEGER,
		updated_at INTEGER NOT NULL, PRIMARY KEY (caller_id, item_key))`); err != nil {
		return fmt.Errorf("jobstore: migrate inbox item state: %w", err)
	}
	if _, err := s.db.Exec(`CREATE INDEX IF NOT EXISTS idx_inbox_state_caller_updated ON inbox_item_state(caller_id, updated_at DESC)`); err != nil {
		return fmt.Errorf("jobstore: migrate inbox state index: %w", err)
	}
	cols, err := s.tableColumns("jobs")
	if err != nil {
		return err
	}
	add := func(col, ddl string) error {
		if _, ok := cols[col]; ok {
			return nil
		}
		if _, e := s.db.Exec("ALTER TABLE jobs ADD COLUMN " + ddl); e != nil {
			return fmt.Errorf("jobstore: migrate add %s: %w", col, e)
		}
		return nil
	}
	if err := add("caller_id", "caller_id TEXT"); err != nil { // C2
		return err
	}
	// Caller ceilings (design 2026-10-18): the user-class caller whose ceiling bounds
	// this job. Additive; rows written before it read back "" = a system job.
	if err := add("origin_caller", "origin_caller TEXT"); err != nil {
		return err
	}
	if err := add("request_id", "request_id TEXT"); err != nil { // C5
		return err
	}
	if err := add("interactive", "interactive INTEGER NOT NULL DEFAULT 0"); err != nil { // WEB-03 P1
		return err
	}
	// 产出与审计（job-outcomes-audit）：4 列 additive 加入，旧库经 migrate 自动补全。
	if err := add("rendered_command", "rendered_command TEXT"); err != nil { // E15 渲染命令
		return err
	}
	if err := add("result_json", "result_json TEXT"); err != nil { // E6 结构化结果
		return err
	}
	if err := add("artifacts_json", "artifacts_json TEXT"); err != nil { // E1 产物清单(P2)
		return err
	}
	if err := add("diff_summary", "diff_summary TEXT"); err != nil { // E12 diff 摘要(P3)
		return err
	}
	if err := add("uncommitted_files_json", "uncommitted_files_json TEXT"); err != nil {
		return err
	}
	if err := add("uncommitted_count", "uncommitted_count INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	if err := add("ndjson_kept", "ndjson_kept INTEGER"); err != nil { // ndjson 采集过滤器保留行数
		return err
	}
	if err := add("ndjson_dropped", "ndjson_dropped INTEGER"); err != nil { // ndjson 采集过滤器丢弃行数
		return err
	}
	if err := add("ndjson_truncated", "ndjson_truncated INTEGER"); err != nil { // ndjson 采集器截断行数
		return err
	}
	if err := add("source", "source TEXT"); err != nil { // P4 执行来源 worker:/peer:
		return err
	}
	if err := add("tags_json", "tags_json TEXT"); err != nil { // E5 job 标签（JSON 数组）
		return err
	}
	if err := add("stop_reason", "stop_reason TEXT"); err != nil { // ACP-01 acp-agent 的 stopReason
		return err
	}
	if err := add("wrap_up", "wrap_up TEXT"); err != nil { // gofer-gk74 agent 自己收尾的原因（max_steps / max_tokens / timeout）
		return err
	}
	// 工作流(job 链)：step-job 反向关联其所属 workflow + 1-based 步序号，additive 加入，
	// 旧库经 migrate 自动补全（旧 job 两列为空/NULL，selectCols COALESCE 成零值）。
	if err := add("workflow_id", "workflow_id TEXT"); err != nil { // 所属工作流 id（空=非工作流 job）
		return err
	}
	if err := add("step_index", "step_index INTEGER"); err != nil { // 在工作流中的 1-based 步序号
		return err
	}
	// 工作流 v2 (P1)：step-job 的 1-based 重试 attempt（首次=1）。旧行 COALESCE→1。
	if err := add("attempt", "attempt INTEGER"); err != nil { // 重试尝试号（P1）
		return err
	}
	// 工作流 v2 (P2)：fan-out 同 step 内第几个并行 job（1-based；非 fan 为 0）。P1 不写，
	// 与 attempt 一并 ALTER ADD 以减少后续迁移（design §5.3）。旧行 COALESCE→0。
	if err := add("fan_index", "fan_index INTEGER"); err != nil { // fan-out 并行序号（P2，预留）
		return err
	}
	// session 捕获：底层 agent CLI 会话标识（claude/codex）。旧库自动 ALTER ADD，
	// 旧行 COALESCE→""（session-capture，design §6.2）。
	if err := add("session_id", "session_id TEXT"); err != nil { // agent CLI 会话 id
		return err
	}
	// 断线补传（protocol v30）：worker 镜像事件已应用的最大序号，InsertWorkerJobEvent 在
	// 同一事务里判定并推进。旧行默认 0。
	if err := add("worker_event_seq", "worker_event_seq INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	if err := add("source_session_id", "source_session_id TEXT"); err != nil { // source session provenance, distinct from agent session_id
		return err
	}
	// 提交来源（provenance）：channel=cli/web/mcp/im，client=来源主机/IP。旧库 ALTER ADD，
	// 旧行 COALESCE→""。配合既有 caller_id 标识"谁/哪台/经哪个渠道提交"。
	if err := add("channel", "channel TEXT"); err != nil { // 提交渠道
		return err
	}
	if err := add("client", "client TEXT"); err != nil { // 来源主机/IP
		return err
	}
	// 监督分层升级路由（supervisor-routing P1.1）：origin_agent=发起该 job 的主 agent（owner，
	// L1 路由用），escalate_to=可选 job 级 escalate 覆盖。旧库 ALTER ADD，旧行 COALESCE→""。
	if err := add("origin_agent", "origin_agent TEXT"); err != nil { // 发起 owner agent_id
		return err
	}
	if err := add("escalate_to", "escalate_to TEXT"); err != nil { // job 级 escalate 覆盖
		return err
	}
	// 套娃防护（supervisor-routing P2.2）：role=该 job 的角色预设名（如 supervisor）。监督路由器
	// 据此识别"supervisor 自身产生的 interaction"，对其永不自动答/回投 sup（防死循环），留人（L3）。
	// 旧库 ALTER ADD，旧行 COALESCE→""。
	if err := add("role", "role TEXT"); err != nil { // job 角色预设（套娃判定）
		return err
	}
	// plan 编排：客户端可设的归组键，把独立 job 归到一个计划；区别于引擎私有 workflow_id。
	if err := add("plan_id", "plan_id TEXT"); err != nil {
		return err
	}
	// plan todo 联动（SUP-01 C）：todo_id=该 job 挂接的 checklist 项（空=不挂）；终态由 hub
	// 把结果写回 todo。base_sha / commits_json=提交采集（执行机开跑时的 HEAD 与终态 base..HEAD
	// 的提交列表）。旧库 ALTER ADD，旧行 COALESCE→""，读作"未挂 todo / 未采集"，不会把历史
	// job 伪造成有提交。
	if err := add("todo_id", "todo_id TEXT"); err != nil {
		return err
	}
	if err := add("base_sha", "base_sha TEXT"); err != nil {
		return err
	}
	if err := add("commits_json", "commits_json TEXT"); err != nil {
		return err
	}
	// verify 步骤（SUP-01 P2）：该 job 的验证步骤结果（argv/status/exit/duration 的 JSON），
	// 空=没有验证步骤。旧库 ALTER ADD，旧行 COALESCE→""，读作"未跑验证"，不会把历史 job
	// 伪造成已验证或验证失败。
	if err := add("verify_json", "verify_json TEXT"); err != nil {
		return err
	}
	// plan 编排 P5：血缘键——resume/rebuild 出的 job 指回源 job（服务端盖章 source_job_id=源 id）。
	// 旧库 ALTER ADD，旧行 COALESCE→""。区别引擎私有 workflow_id；区别 source 列（执行位置）。
	if err := add("source_job_id", "source_job_id TEXT"); err != nil {
		return err
	}
	// agent 故障转移（SUP-01 P3）：failure_class=失败归类（transient|other|""，健康度按它聚合）；
	// fell_back_from/fell_back_to=转移链的两端（源行指新 job，新 job 指回源）；requested_agent=
	// 调用方原本要求的 agent（提交期改派/转移后仍可追溯）；fallback_json=提交时解析并冻结的候选
	// 列表 + 已用深度（避免运行中改配置导致链条漂移）。旧库 ALTER ADD，旧行 COALESCE→""，
	// 读作"未分类 / 不在这条链上"，不会把历史 job 伪造成转移过的 job。
	if err := add("failure_class", "failure_class TEXT"); err != nil {
		return err
	}
	if err := add("fell_back_from", "fell_back_from TEXT"); err != nil {
		return err
	}
	if err := add("fell_back_to", "fell_back_to TEXT"); err != nil {
		return err
	}
	if err := add("requested_agent", "requested_agent TEXT"); err != nil {
		return err
	}
	if err := add("fallback_json", "fallback_json TEXT"); err != nil {
		return err
	}
	// 用量/成本记录（SUP-01 E）：usage_json=该 job 的 token/成本结算（job.Usage 的 JSON），
	// 空=未采集到（采集失败/agent 没报），读作"没有用量"，不会把历史 job 伪造成 0 用量。
	// /v1/stats 的 24h/7d 聚合直接对它做 json_extract。
	if err := add("usage_json", "usage_json TEXT"); err != nil {
		return err
	}
	// 文件传输摘要（XFER-01 X2）：xfer_json=该 job 的 upload/collect 摘要
	// （job.XferSummary 的 JSON），空=这个 job 没带文件（读作"没有传输"），不会把历史 job
	// 伪造成一份空摘要。收集到的文件本体在 <result_dir>/artifacts/collected/ 下。
	if err := add("xfer_json", "xfer_json TEXT"); err != nil {
		return err
	}
	// 技能绑定（JOB-10，设计 §一.5）：skills_json=该 job 绑定的技能清单（JSON），空=这个
	// job 没带技能（读作"没有绑定"），不会把历史 job 伪造成挂载过技能。旧库 ALTER ADD，旧行
	// COALESCE→""。技能本体不在库里，它在执行机的 <result_dir>/skills/<name>/ 下（随 job 的
	// result_dir 一起过期）。
	if err := add("skills_json", "skills_json TEXT"); err != nil {
		return err
	}
	// 强制规则（JOB-06①，设计 §一.3）：rules_json=该 job 注入的规则清单 [{name,sha256}]
	// （JSON），空=这个 job 没注入规则（读作"没有规则"），不会把历史 job 伪造成注入过。
	// 规则正文不在这里，它在 <config-dir>/rules/<name>.md（或执行机的
	// .gofer/RULES.md），sha256 就是"当时注入的是哪个版本"的答案。
	if err := add("rules_json", "rules_json TEXT"); err != nil {
		return err
	}
	if err := add("resumed_from", "resumed_from TEXT"); err != nil {
		return err
	}
	// DEPRECATED(v0.68): remove in v0.71 after old jobs tables have gained this
	// column. ALTER and backfill share a transaction so an interrupted migration
	// retries, while a completed migration never scans the historical rows again.
	if _, exists := cols["resume_agent"]; !exists {
		if err := s.migrateResumeAgent(); err != nil {
			return err
		}
	}
	if err := add("auto_resume_attempt", "auto_resume_attempt INTEGER DEFAULT 0"); err != nil {
		return err
	}
	if err := add("auto_resumed_by", "auto_resumed_by TEXT"); err != nil {
		return err
	}
	// job 超时上限可配（bd h-aii-s9ck）：timeout_sec=生效deadline、requested_timeout_sec=请求值、
	// timeout_clamped=请求是否被上限截断。旧库 ALTER ADD，旧行 COALESCE→0/false（旧 job 未记录，
	// 正好表示"未知"，不会伪造成"被截断"）。
	if err := add("timeout_sec", "timeout_sec INTEGER"); err != nil {
		return err
	}
	if err := add("requested_timeout_sec", "requested_timeout_sec INTEGER"); err != nil {
		return err
	}
	if err := add("timeout_clamped", "timeout_clamped INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	// timeout_limit_source=which ceiling bound the job (project|server); old rows read "".
	if err := add("timeout_limit_source", "timeout_limit_source TEXT"); err != nil {
		return err
	}
	// RECOV-01 worker 断线恢复：recovering_since=job 进入 recovering 的时刻（unix 秒，0=不在
	// recovering）。旧库 ALTER ADD，旧行 COALESCE→0，正好读作"从未 recovering"（RECOV-01 之前
	// 的语义），不会把老 job 伪造成恢复中的 job。
	// RECOV-01 R4 worker 身份持久化：worker_instance_id=dispatch 时该 worker 连接的 process
	// nonce（wsproto.Register.InstanceID），让 serve 重启后新 hub 能把 store 里 recovering 的
	// job 与重连进程对上（instance_id 一致才收养）。旧库 ALTER ADD，旧行 COALESCE→""，读作
	// "无 instance 记录"——永远无法被收养，只能按 worker_lost 结束（安全侧）。
	if err := add("worker_instance_id", "worker_instance_id TEXT"); err != nil {
		return err
	}
	if err := add("recovering_since", "recovering_since INTEGER"); err != nil {
		return err
	}
	if err := add("session_state_json", "session_state_json TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	// WT-01 受管 worktree：job 在独立 git worktree 里执行时，记录交付物位置（path/branch）、
	// 基线 sha、终态 HEAD sha 与领先提交数。旧库 ALTER ADD，旧行 COALESCE 成 ""/0，正好读作
	// "该 job 没有 worktree"（WT-01 之前的语义），不会把老 job 伪造成有 worktree。
	if err := add("worktree_path", "worktree_path TEXT"); err != nil {
		return err
	}
	if err := add("worktree_branch", "worktree_branch TEXT"); err != nil {
		return err
	}
	// The dependency links this job's worktree actually carries, as the JSON list of
	// worktree-relative paths. Removal unlinks exactly these (never "whatever the
	// current project config says"), because the config may have dropped an entry
	// after the checkout was created. Old rows COALESCE to "" = none recorded.
	if err := add("worktree_links_json", "worktree_links_json TEXT"); err != nil {
		return err
	}
	if err := add("worktree_base_sha", "worktree_base_sha TEXT"); err != nil {
		return err
	}
	if err := add("worktree_head_sha", "worktree_head_sha TEXT"); err != nil {
		return err
	}
	if err := add("commits_ahead", "commits_ahead INTEGER"); err != nil {
		return err
	}
	// bd h-aii-0ql3 只读 job：read_only=该 job 是否在只读沙箱下运行（cli 走 read_only_args，
	// acp 走 session/set_mode）。旧库 ALTER ADD 默认 0，旧行读作"可写"——正是 S2 之前的语义，
	// 不会把历史 job 伪造成只读。resume 延续该值（同一 job 链内不可升级为可写）。
	if err := add("read_only", "read_only INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	// GATE-01 S3 人工验收：require_review=该 job 是否要求人验收（--review / 项目
	// require_review），reviewed_by/at/note=验收决定与理由。旧库 ALTER ADD 全为
	// 0/空 = "未要求、未验收"——正是 S3 之前的语义，不会把历史 job 伪造成待验收。
	if err := add("require_review", "require_review INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	if err := add("reviewed_by", "reviewed_by TEXT"); err != nil {
		return err
	}
	if err := add("reviewed_at", "reviewed_at INTEGER"); err != nil {
		return err
	}
	if err := add("review_note", "review_note TEXT"); err != nil {
		return err
	}
	// JOB-11 同 cwd 串行锁：dir_exclusive=该 job 提交期定下的独占决策。旧库 ALTER ADD 默认
	// 0 = "共享"——正是 JOB-11 之前的语义（谁都不取锁），不会把历史 job 伪造成独占过。
	// MCP-05 阶段 B: the server-set plan marker of a leader job. Additive/optional
	// (NULL = an ordinary job), so a pre-existing db reads every job as a member.
	if err := add("leader_of_plan", "leader_of_plan TEXT"); err != nil {
		return err
	}
	if err := add("dir_exclusive", "dir_exclusive INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	// gofer-9b1b hold-for-approval: the expiry deadline (fixed at submit) and the hold
	// record. NULL on every pre-existing row = "never held".
	if err := add("hold_expires_at", "hold_expires_at INTEGER"); err != nil {
		return err
	}
	if err := add("hold_json", "hold_json TEXT"); err != nil {
		return err
	}
	// gofer-drlm: when the row began waiting for its turn. NULL on pre-existing rows =
	// "unknown", never a fabricated submit time.
	if err := add("queued_at", "queued_at INTEGER"); err != nil {
		return err
	}
	// MCP 注册表（MCP-06）：mcp_json=该 job 绑定的 MCP server 名字清单（JSON），空=没绑。
	if err := add("mcp_json", "mcp_json TEXT"); err != nil {
		return err
	}
	// 交付（GIT-02）：delivery_json=合并 / 推送 / PR 的结果（JSON），空=没交付。
	if err := add("delivery_json", "delivery_json TEXT"); err != nil {
		return err
	}
	if err := add("check_json", "check_json TEXT"); err != nil {
		return err
	}
	if err := add("check_resume_count", "check_resume_count INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	if err := add("check_error", "check_error TEXT"); err != nil {
		return err
	}
	if err := s.migrateJobSelfResult(cols); err != nil {
		return err
	}
	// 权限表与种入（设计「数据层」/§3，plan T1.3）：建表与种入同一个事务，见 migrateAuth。
	if err := s.migrateAuth(); err != nil {
		return err
	}
	if err := s.migrateCallerUsage(); err != nil {
		return err
	}
	if err := s.migrateWorkflows(); err != nil {
		return err
	}
	if err := s.migrateMemorySynthesis(); err != nil {
		return err
	}
	if err := s.migrateInteractions(); err != nil {
		return err
	}
	if err := s.migrateSchedules(); err != nil {
		return err
	}
	if err := s.migrateScheduleHealth(); err != nil {
		return err
	}
	if err := s.migratePlanTodos(); err != nil {
		return err
	}
	if err := s.migratePlans(); err != nil {
		return err
	}
	if err := s.migratePlanDecisions(); err != nil {
		return err
	}
	if err := s.migrateAgentSessions(); err != nil {
		return err
	}
	if err := s.migrateWorkStages(); err != nil {
		return err
	}
	if err := s.migrateWorkItems(); err != nil {
		return err
	}
	if err := s.migrateDeliveries(); err != nil {
		return err
	}
	if err := s.migrateTunnelPresets(); err != nil {
		return err
	}
	if err := s.migrateXfers(); err != nil {
		return err
	}
	if err := s.migrateThreadDrop(); err != nil {
		return err
	}
	if err := s.migrateMail(); err != nil {
		return err
	}
	if err := s.ensureHealthProbe(); err != nil {
		return err
	}
	if err := s.migrateTracker(); err != nil {
		return err
	}
	// gofer-j6qn: global memories moved from scoped_memories to the global tracker.
	if err := s.migrateGlobalScopedMemories(); err != nil {
		return fmt.Errorf("jobstore: migrate global memories: %w", err)
	}
	if err := s.migrateWorkDeletedAudit(); err != nil {
		return err
	}
	if err := s.migrateBackgroundAgents(); err != nil {
		return err
	}
	if err := s.migrateWorkJournalLevel(); err != nil { // WORK-06
		return err
	}
	if err := s.migrateCapturedDispatchFinalizes(); err != nil {
		return err
	}
	if err := s.migrateWakeups(); err != nil {
		return err
	}
	if err := s.migrateSeats(); err != nil {
		return err
	}
	if err := s.migrateWorkLinkRole(); err != nil {
		return err
	}
	if err := s.migrateDocAnnotations(); err != nil {
		return err
	}
	if err := s.migrateStageRuns(); err != nil {
		return err
	}
	if err := s.markProvenanceSince(); err != nil {
		return err
	}
	// Partial unique index: only non-empty request_id values are constrained, so
	// jobs without a request_id never collide. Created after the column exists.
	if _, err := s.db.Exec(
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_jobs_request_id ON jobs(request_id) WHERE request_id <> ''`,
	); err != nil {
		return fmt.Errorf("jobstore: migrate request_id index: %w", err)
	}
	// plan_id 归组过滤索引（list --plan）。旧库需等 ALTER ADD 后再建索引。
	if _, err := s.db.Exec(
		`CREATE INDEX IF NOT EXISTS idx_jobs_plan_id ON jobs(plan_id)`,
	); err != nil {
		return fmt.Errorf("jobstore: migrate plan_id index: %w", err)
	}
	// source_job_id 反查索引（list ?source_job=）：列出某 job 直接派生出的所有 job。
	if _, err := s.db.Exec(
		`CREATE INDEX IF NOT EXISTS idx_jobs_source_job_id ON jobs(source_job_id)`,
	); err != nil {
		return fmt.Errorf("jobstore: migrate source_job_id index: %w", err)
	}
	// gofer-9b1b: the hold-expiry sweep scans only the rows still awaiting approval, so
	// the index is partial — decided holds (and every never-held job) are not in it.
	if _, err := s.db.Exec(
		`CREATE INDEX IF NOT EXISTS idx_jobs_hold_due ON jobs(hold_expires_at) WHERE status='awaiting_approval'`,
	); err != nil {
		return fmt.Errorf("jobstore: migrate hold due index: %w", err)
	}
	// todo_id 反查索引（ListJobsByTodo / plan show 的 todo→jobs 挂接）。
	if _, err := s.db.Exec(
		`CREATE INDEX IF NOT EXISTS idx_jobs_todo_id ON jobs(todo_id)`,
	); err != nil {
		return fmt.Errorf("jobstore: migrate todo_id index: %w", err)
	}
	// session_id lookup: the session lists hide the sessions internal jobs left behind by
	// asking, per listed session, whether a job carries its id (internalSessionSQL).
	if _, err := s.db.Exec(
		`CREATE INDEX IF NOT EXISTS idx_jobs_session_id ON jobs(session_id) WHERE session_id <> ''`,
	); err != nil {
		return fmt.Errorf("jobstore: migrate session_id index: %w", err)
	}
	// workflow_id lookup: a workflow's step-jobs (workflow detail, the sweeper, retention) are
	// found by this column; without an index each lookup scanned the whole jobs table, wide
	// request / result columns included.
	if _, err := s.db.Exec(
		`CREATE INDEX IF NOT EXISTS idx_jobs_workflow_id ON jobs(workflow_id, step_index)`,
	); err != nil {
		return fmt.Errorf("jobstore: migrate workflow_id index: %w", err)
	}
	// status lookup, newest first: the lists that ask for ONE status (needs_review, held for
	// approval, failed, done) and ORDER BY started_at read only that status's rows instead of
	// walking every job through idx_jobs_started; the count-by-status stays a covering scan.
	if _, err := s.db.Exec(
		`CREATE INDEX IF NOT EXISTS idx_jobs_status_started ON jobs(status, started_at DESC, id DESC)`,
	); err != nil {
		return fmt.Errorf("jobstore: migrate status index: %w", err)
	}
	// idx_jobs_thread_updated and idx_jobs_live serve the windowed workbench thread keys
	// (the thread jobs touched since the floor; the non-terminal ones whatever their age)
	// so a page of recent threads does not scan the whole table. The thread index holds
	// only interactive / resident-session jobs: a plain updated_at index still visited
	// every batch job of the window and read its wide row to reject it. Both predicates
	// are spelled exactly as the queries spell them (workbenchThreadJobSQL,
	// workbenchNonTerminalSQL) so the planner can match them. They live here, not in the
	// base schema: interactive and session_state_json are migration-added columns (G057).
	for _, stmt := range []string{
		`DROP INDEX IF EXISTS idx_jobs_updated`,
		`CREATE INDEX IF NOT EXISTS idx_jobs_thread_updated ON jobs(updated_at) WHERE ` + workbenchThreadJobSQL,
		`CREATE INDEX IF NOT EXISTS idx_jobs_live ON jobs(updated_at) WHERE ` + workbenchNonTerminalSQL,
		// idx_job_events_type serves the cross-job readers that ask about ONE event type in a
		// time window (ListJobEventsByType, the inbox's child_wake_failed card): without it
		// every inbox / waiting read scanned the whole event table, the biggest one.
		`CREATE INDEX IF NOT EXISTS idx_job_events_type ON job_events(type, at)`,
	} {
		if _, err := s.db.Exec(stmt); err != nil {
			return fmt.Errorf("jobstore: migrate workbench indexes: %w", err)
		}
	}
	return nil
}

// migrateWakeups adds the columns job_wakeups gained after JOB-09 (probe PRAGMA
// first, then ALTER ADD once, so it is idempotent). auto_child is additive and
// defaults to 0, so every caller-registered wakeup of an older database reads back
// exactly as it behaved before (only the server's own child receipts set it).
func (s *Store) migrateWakeups() error {
	cols, err := s.tableColumns("job_wakeups")
	if err != nil {
		return err
	}
	if _, ok := cols["auto_child"]; !ok {
		if _, err := s.db.Exec("ALTER TABLE job_wakeups ADD COLUMN auto_child INTEGER NOT NULL DEFAULT 0"); err != nil {
			return fmt.Errorf("jobstore: migrate wakeups add auto_child: %w", err)
		}
	}
	return nil
}

// migrateTracker adds columns to the tracker-adjacent tables of databases created
// before them (probe PRAGMA first, then ALTER ADD once, so it is idempotent).
func (s *Store) migrateTracker() error {
	for _, spec := range []struct{ table, col, ddl string }{{"tracker_repos", "next_seq", "next_seq INTEGER NOT NULL DEFAULT 0"}, {"tracker_repos", "source_runner", "source_runner TEXT NOT NULL DEFAULT ''"}, {"tracker_issues", "changed_seq", "changed_seq INTEGER NOT NULL DEFAULT 0"}, {"tracker_issues", "server_created", "server_created INTEGER NOT NULL DEFAULT 0"}, {"tracker_memories", "changed_seq", "changed_seq INTEGER NOT NULL DEFAULT 0"}, {"scoped_memories", "meta_json", "meta_json TEXT NOT NULL DEFAULT ''"}, {"memory_suggestions", "target_rev", "target_rev INTEGER NOT NULL DEFAULT 0"}, {"memory_candidates", "when_paths", "when_paths TEXT NOT NULL DEFAULT ''"}} {
		cols, err := s.tableColumns(spec.table)
		if err != nil {
			return err
		}
		if _, ok := cols[spec.col]; !ok {
			if _, err := s.db.Exec("ALTER TABLE " + spec.table + " ADD COLUMN " + spec.ddl); err != nil {
				return err
			}
		}
	}
	return nil
}

// migrateTunnelPresets adds TUN-05's optional autostart flag to databases created
// before hosted forwarding. Existing presets remain manual (false).
func (s *Store) migrateTunnelPresets() error {
	cols, err := s.tableColumns("tunnel_presets")
	if err != nil {
		return err
	}
	if _, ok := cols["autostart"]; ok {
		return nil
	}
	if _, err := s.db.Exec("ALTER TABLE tunnel_presets ADD COLUMN autostart INTEGER NOT NULL DEFAULT 0"); err != nil {
		return fmt.Errorf("jobstore: migrate tunnel_presets autostart: %w", err)
	}
	return nil
}

// migrateWorkflows adds the工作流 v2 columns to the workflows table (P1, design
// §5.2). All additive (ALTER ADD), idempotent (probe PRAGMA first), so a
// pre-existing v1 database gains them with旧行 COALESCEd to the v1-equivalent
// zero value. P1 uses step_attempt/next_step_at; parent_* are added now (P3, with
// no writers yet) to avoid a second migration pass (plan T1.2 note).
func (s *Store) migrateWorkflows() error {
	cols, err := s.tableColumns("workflows")
	if err != nil {
		return err
	}
	add := func(col, ddl string) error {
		if _, ok := cols[col]; ok {
			return nil
		}
		if _, e := s.db.Exec("ALTER TABLE workflows ADD COLUMN " + ddl); e != nil {
			return fmt.Errorf("jobstore: migrate workflows add %s: %w", col, e)
		}
		return nil
	}
	// P1: the active step's 1-based attempt (旧行 COALESCE→1) + 退避到点时间 (旧行 →0).
	if err := add("step_attempt", "step_attempt INTEGER"); err != nil {
		return err
	}
	if err := add("next_step_at", "next_step_at INTEGER"); err != nil {
		return err
	}
	// P3 (预留)：子工作流的父 wf id + 在父中的 step 序号。P1 无写入方，提前 ALTER ADD
	// 减少后续迁移（design §5.2）。旧行 COALESCE→""/0。
	if err := add("parent_workflow_id", "parent_workflow_id TEXT"); err != nil {
		return err
	}
	if err := add("parent_step_index", "parent_step_index INTEGER"); err != nil {
		return err
	}
	// S4: the rerun origin (design §一·7). 旧行 COALESCE→"" (an original submit).
	if err := add("rerun_of", "rerun_of TEXT"); err != nil {
		return err
	}
	// Workflow project scope is additive. A unique effective project is backfilled from
	// spec_json; multi-project or malformed specs stay empty and are fail-closed for a
	// project-restricted listing.
	if err := add("project_key", "project_key TEXT"); err != nil {
		return err
	}
	// The template a run was submitted from and where that template came from (builtin /
	// global / project). 旧行与直接提交 spec 的行为 NULL → "".
	if err := add("template", "template TEXT"); err != nil {
		return err
	}
	if err := add("template_source", "template_source TEXT"); err != nil {
		return err
	}
	rows, err := s.db.Query(`SELECT id, COALESCE(spec_json,'') FROM workflows`)
	if err != nil {
		return fmt.Errorf("jobstore: migrate workflows read project: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, specJSON string
		if err := rows.Scan(&id, &specJSON); err != nil {
			return fmt.Errorf("jobstore: migrate workflows scan project: %w", err)
		}
		if _, err := s.db.Exec(`UPDATE workflows SET project_key=? WHERE id=?`, workflowProjectKey(specJSON), id); err != nil {
			return fmt.Errorf("jobstore: migrate workflow %q project: %w", id, err)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("jobstore: migrate workflows rows: %w", err)
	}
	if _, err := s.db.Exec(`CREATE INDEX IF NOT EXISTS idx_workflows_project ON workflows(project_key)`); err != nil {
		return fmt.Errorf("jobstore: migrate workflows project index: %w", err)
	}
	if _, err := s.db.Exec(`CREATE INDEX IF NOT EXISTS idx_workflows_template ON workflows(template)`); err != nil {
		return fmt.Errorf("jobstore: migrate workflows template index: %w", err)
	}
	// FindChildWorkflow asks for the newest child of (parent workflow, step): a workflow detail
	// does it once per sub-workflow step.
	if _, err := s.db.Exec(`CREATE INDEX IF NOT EXISTS idx_workflows_parent ON workflows(parent_workflow_id, parent_step_index)`); err != nil {
		return fmt.Errorf("jobstore: migrate workflows parent index: %w", err)
	}
	return nil
}

// migrateInteractions adds columns introduced after the初始 interactions schema
// (additive only, idempotent — probe PRAGMA first). Two columns so far:
//   - escalated_at（已不再读写，列保留）曾承载 escalate dedup 标记 + owner 超时
//     计时；旧库经 migrate 自动补全，旧行 COALESCE→0。
//   - answered_by（监督分层升级路由 P3.2, design §10 审计区分）记录"谁应答"：auto:<policy>
//     (L0 内置规则器) / agent:<id> (L1 owner / L2 sup) / human (L3 web/CLI)；旧行 COALESCE→""。
//   - needs_human（事件驱动按需派发 y5wt）：punt 一个 interaction 时置 1，标记"留给人处理"。
//     旧行 COALESCE→0。
//   - tool_call_json / policy_hint（GATE-01 §1）：kind=permission 审批交互的工具调用详情
//     （toolCallId/title/kind/locations/rawInput 摘要）与策略提示（"ask: kind=edit"）。旧库
//     经 migrate 自动补全，旧行（普通交互）COALESCE→空。
func (s *Store) migrateInteractions() error {
	cols, err := s.tableColumns("interactions")
	if err != nil {
		return err
	}
	add := func(col, ddl string) error {
		if _, ok := cols[col]; ok {
			return nil
		}
		if _, e := s.db.Exec("ALTER TABLE interactions ADD COLUMN " + ddl); e != nil {
			return fmt.Errorf("jobstore: migrate interactions add %s: %w", col, e)
		}
		return nil
	}
	if err := add("escalated_at", "escalated_at INTEGER"); err != nil {
		return err
	}
	if err := add("answered_by", "answered_by TEXT"); err != nil {
		return err
	}
	if err := add("needs_human", "needs_human INTEGER"); err != nil {
		return err
	}
	if err := add("tool_call_json", "tool_call_json TEXT"); err != nil {
		return err
	}
	if err := add("policy_hint", "policy_hint TEXT"); err != nil {
		return err
	}
	return add("expires_at", "expires_at INTEGER")
}

// migrateSchedules adds post-AUTO-02 columns to the schedules table. All changes
// are additive and idempotent: old rows keep cron semantics through DEFAULT.
func (s *Store) migrateSchedules() error {
	cols, err := s.tableColumns("schedules")
	if err != nil {
		return err
	}
	add := func(col, ddl string) error {
		if _, ok := cols[col]; ok {
			return nil
		}
		if _, e := s.db.Exec("ALTER TABLE schedules ADD COLUMN " + ddl); e != nil {
			return fmt.Errorf("jobstore: migrate schedules add %s: %w", col, e)
		}
		return nil
	}
	if err := add("schedule_type", "schedule_type TEXT NOT NULL DEFAULT 'cron'"); err != nil {
		return err
	}
	// AUTO-02b: an old schedule reads back with no token, i.e. its webhook endpoint is
	// off until someone enables it (`schedule create --webhook` / rotate-token).
	if err := add("trigger_token", "trigger_token TEXT"); err != nil {
		return err
	}
	// Caller ceilings: the creator whose ceiling bounds every run of this schedule. An old
	// row reads back "" = no owner (the pre-ceiling behaviour).
	if err := add("creator_caller", "creator_caller TEXT"); err != nil {
		return err
	}
	// Schedule parameters (design 2026-10-22 §D1): an old row declares none, so it keeps
	// submitting exactly the request it stored.
	return add("params_json", "params_json TEXT")
}

// migratePlanTodos adds the todo lifecycle columns (Part C §C2): status /
// started_at / done_at / note. Additive + idempotent; when the status column is
// first added, existing rows are backfilled from the legacy done flag so old
// checklists render correctly under the richer lifecycle.
//
// PLAN-02 P2 extends it with the DISPATCH columns (assignee … dispatch_error): a todo
// that predates them reads back as "nobody assigned, nothing to dispatch", which is
// exactly the pre-P2 semantics. `ready` needs no migration — a status value.
//
// The CONTINUATION columns (continue_from / continued_by / continue_note) are additive
// too: an old row reads back as "an ordinary item nobody continues and nobody has
// continued", so an upgrade never changes how an existing plan dispatches.
func (s *Store) migratePlanTodos() error {
	cols, err := s.tableColumns("plan_todos")
	if err != nil {
		return err
	}
	backfill := false
	add := func(col, ddl string) error {
		if _, ok := cols[col]; ok {
			return nil
		}
		if _, e := s.db.Exec("ALTER TABLE plan_todos ADD COLUMN " + ddl); e != nil {
			return fmt.Errorf("jobstore: migrate plan_todos add %s: %w", col, e)
		}
		return nil
	}
	if _, ok := cols["status"]; !ok {
		backfill = true
	}
	if err := add("status", "status TEXT"); err != nil {
		return err
	}
	if err := add("started_at", "started_at INTEGER"); err != nil {
		return err
	}
	if err := add("done_at", "done_at INTEGER"); err != nil {
		return err
	}
	if err := add("note", "note TEXT"); err != nil {
		return err
	}
	// PLAN-02 P2: the dispatch request a todo carries.
	if err := add("assignee", "assignee TEXT"); err != nil {
		return err
	}
	if err := add("project_key", "project_key TEXT"); err != nil {
		return err
	}
	if err := add("template", "template TEXT"); err != nil {
		return err
	}
	if err := add("vars_json", "vars_json TEXT"); err != nil {
		return err
	}
	if err := add("verify_json", "verify_json TEXT"); err != nil {
		return err
	}
	if err := add("review", "review INTEGER"); err != nil {
		return err
	}
	if err := add("runner", "runner TEXT"); err != nil {
		return err
	}
	if err := add("cwd", "cwd TEXT"); err != nil {
		return err
	}
	if err := add("timeout_sec", "timeout_sec INTEGER"); err != nil {
		return err
	}
	if err := add("dispatch_error", "dispatch_error TEXT"); err != nil {
		return err
	}
	// PLAN-03: the chain columns — the dependencies this item waits for, the
	// auto-advance switch and an exec item's argv. An old row reads back as "no
	// dependencies, auto on, no argv", i.e. a plain standalone item.
	if err := add("after_json", "after_json TEXT"); err != nil {
		return err
	}
	if err := add("auto", "auto INTEGER NOT NULL DEFAULT 1"); err != nil {
		return err
	}
	if err := add("cmd_json", "cmd_json TEXT"); err != nil {
		return err
	}
	if err := add("model", "model TEXT"); err != nil {
		return err
	}
	if err := add("budget_json", "budget_json TEXT"); err != nil {
		return err
	}
	if err := add("acceptance", "acceptance TEXT"); err != nil {
		return err
	}
	if err := add("check_prompt", "check_prompt TEXT"); err != nil {
		return err
	}
	if err := add("check_prompt_source", "check_prompt_source TEXT"); err != nil {
		return err
	}
	if err := add("scope_json", "scope_json TEXT"); err != nil {
		return err
	}
	if err := add("prime_keywords_json", "prime_keywords_json TEXT"); err != nil {
		return err
	}
	if err := add("read_dirs_json", "read_dirs_json TEXT"); err != nil {
		return err
	}
	// 接着上一项的会话做（会话续接）：the predecessor to continue from, the successor that
	// took this item's session (the atomic continuation slot) and the reason the last
	// dispatch did not continue. An old row reads back as "an ordinary, uncontinued item".
	if err := add("continue_from", "continue_from TEXT"); err != nil {
		return err
	}
	if err := add("continued_by", "continued_by TEXT"); err != nil {
		return err
	}
	if err := add("continue_note", "continue_note TEXT"); err != nil {
		return err
	}
	if backfill {
		if _, err := s.db.Exec(
			`UPDATE plan_todos SET status = CASE WHEN done=1 THEN 'done' ELSE 'pending' END
			 WHERE status IS NULL OR status = ''`); err != nil {
			return fmt.Errorf("jobstore: backfill plan_todos.status: %w", err)
		}
	}
	// Caller ceilings: the item's creator, so a dispatch can bound the item by its author
	// as well as by the caller that triggers it. An old item reads back "" = no owner.
	if err := add("author_caller", "author_caller TEXT"); err != nil {
		return err
	}
	if err := add("revises", "revises TEXT"); err != nil {
		return err
	}
	if err := add("revise_reason", "revise_reason TEXT"); err != nil {
		return err
	}
	return nil
}

// migratePlans adds the PLAN-02 project_key a plan's todos are dispatched into.
// Additive + idempotent: an old plan reads back as "" (no project), so its todos need
// their own `--project` — the pre-P2 state, not a fabricated target.
func (s *Store) migratePlans() error {
	cols, err := s.tableColumns("plans")
	if err != nil {
		return err
	}
	add := func(col, ddl string) error {
		if _, ok := cols[col]; ok {
			return nil
		}
		if _, e := s.db.Exec("ALTER TABLE plans ADD COLUMN " + ddl); e != nil {
			return fmt.Errorf("jobstore: migrate plans add %s: %w", col, e)
		}
		return nil
	}
	if err := add("project_key", "project_key TEXT"); err != nil {
		return err
	}
	if err := add("supervisor_session_id", "supervisor_session_id TEXT"); err != nil {
		return err
	}
	// The per-beat "which live plans does this session supervise" lookup (plan session
	// usage attribution) must stay an index probe, not a plans scan.
	if _, e := s.db.Exec(`CREATE INDEX IF NOT EXISTS idx_plans_supervisor ON plans(supervisor_session_id)`); e != nil {
		return fmt.Errorf("jobstore: migrate plans supervisor index: %w", e)
	}
	// PLAN-03: paused (chain held by a human) and blocked_todo (the item a failed job
	// parked the chain on). An old row reads as "running, not blocked" — exactly the
	// pre-PLAN-03 semantics, and `blocked` needs no migration (a status value).
	if err := add("paused", "paused INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	if err := add("blocked_todo", "blocked_todo TEXT"); err != nil {
		return err
	}
	// LEAD-02: the leader switch. The default is `off` — an existing plan must not start
	// waking leaders because the master switch happens to be on (the pre-LEAD-02 global
	// behaviour was exactly that, and it is what this column replaces).
	if err := add("leader", "leader TEXT NOT NULL DEFAULT 'off'"); err != nil {
		return err
	}
	// gofer-3db4: the end-notification switch. `off` for an existing plan: before this
	// column nothing told a session anything, so an upgrade must not start spending a
	// messenger process per finished job.
	if err := add("notify", "notify TEXT NOT NULL DEFAULT 'off'"); err != nil {
		return err
	}
	// complete_on: `job` for an existing plan — the pre-column behaviour (a todo is done
	// when its job is done), so an upgrade never changes when a plan's todos complete.
	if err := add("complete_on", "complete_on TEXT NOT NULL DEFAULT 'job'"); err != nil {
		return err
	}
	if err := add("paused_reason", "paused_reason TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := add("paused_until", "paused_until INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	if err := add("tags_json", "tags_json TEXT NOT NULL DEFAULT '[]'"); err != nil {
		return err
	}
	// F15: `active` was a duplicate of `open` — nothing ever set it and nothing treated
	// it differently — so the status is gone and a row a human had set normalizes to
	// `open`. The literal is intentional: the constant no longer exists, and this reads
	// the value an OLD db carries. Idempotent (the UPDATE matches nothing afterwards),
	// and it does not stamp updated_at: a normalization is not a plan edit.
	if _, e := s.db.Exec(`UPDATE plans SET status = ? WHERE status = 'active'`, PlanOpen); e != nil {
		return fmt.Errorf("jobstore: migrate plans active->open: %w", e)
	}
	return nil
}

// migratePlanDecisions adds the session-relay columns (SESS-01 D3) to
// plan_decisions: session_id (owning agent session) and kind ('relay' for a
// relay turn; NULL for a plain gofer_ask_human decision), plus released_by
// (turn closed without an answer; see migrateAgentSessions' sibling column) and
// detail (the JSON audit blob of a non-turn delivery, e.g. path A's tmux
// injection: {"path":"tmux","job_id":"…"}).
// Old rows read back as "" via COALESCE. The per-session index is created after
// the column exists.
func (s *Store) migratePlanDecisions() error {
	cols, err := s.tableColumns("plan_decisions")
	if err != nil {
		return err
	}
	add := func(col, ddl string) error {
		if _, ok := cols[col]; ok {
			return nil
		}
		if _, e := s.db.Exec("ALTER TABLE plan_decisions ADD COLUMN " + ddl); e != nil {
			return fmt.Errorf("jobstore: migrate plan_decisions add %s: %w", col, e)
		}
		return nil
	}
	if err := add("session_id", "session_id TEXT"); err != nil {
		return err
	}
	if err := add("kind", "kind TEXT"); err != nil {
		return err
	}
	// released_by records a turn closed WITHOUT an answer (SR-A5: the hook saw
	// the human return and the server released the wait). Old rows read "".
	if err := add("released_by", "released_by TEXT"); err != nil {
		return err
	}
	// detail carries the machine-readable audit of a delivery that was NOT a turn
	// (path A's tmux injection: path + the internal job that typed the text).
	if err := add("detail", "detail TEXT"); err != nil {
		return err
	}
	if err := add("acked_at", "acked_at INTEGER"); err != nil {
		return err
	}
	if err := add("acked_by", "acked_by TEXT"); err != nil {
		return err
	}
	// needs_reply: the agent marked this relay turn as one that needs a human
	// reply (Stop hook parsed the [needs-reply] marker). released_at: when the
	// turn was closed without an answer, for later retrospectives. Additive;
	// old rows read 0 via COALESCE, and no base-schema statement refers to them.
	if err := add("needs_reply", "needs_reply INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	if err := add("released_at", "released_at INTEGER"); err != nil {
		return err
	}
	// Repeated-ask columns (decisions_repeat.go): additive, old rows read ''/0.
	if err := add("ask_key", "ask_key TEXT"); err != nil {
		return err
	}
	if err := add("ask_scope", "ask_scope TEXT"); err != nil {
		return err
	}
	if err := add("repeat_count", "repeat_count INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	if _, err := s.db.Exec(
		`CREATE INDEX IF NOT EXISTS idx_plan_decisions_session ON plan_decisions(session_id, asked_at)`,
	); err != nil {
		return fmt.Errorf("jobstore: migrate plan_decisions session index: %w", err)
	}
	if _, err := s.db.Exec(
		`CREATE INDEX IF NOT EXISTS idx_plan_decisions_session_cursor ON plan_decisions(session_id, asked_at DESC, id DESC)`,
	); err != nil {
		return fmt.Errorf("jobstore: migrate plan_decisions session cursor index: %w", err)
	}
	return nil
}

// migrateAgentSessions brings agent_sessions up to the current shape for dbs
// written by older binaries. Every step is independent and idempotent:
//
//   - idle_sec (SR-A5): the system input idle reading the hook reported last
//     (-1 = never reported; COALESCE covers pre-column rows, so an old session
//     reads as "no evidence the human is away").
//   - relay_mode + last_human_at (R1/R2): the three-state switch and the
//     human-input clock. The migration maps the old boolean: relay=1 → `on`
//     (the human had flipped it), relay=0 → `auto` (nobody did — but the idle
//     rules may now arm it, which is exactly the new default).
//   - handed_off_job_id + handed_off_at (P2-2, §9.1 B): which pty job took the
//     session over (and when); both NULL on a session that was never handed off.
//   - incarnation (权限设计 §2/§4, plan T1.3): the session's incarnation, which a
//     session grant is bound to. Pre-column rows are backfilled below, and the
//     backfill runs on EVERY Open (not only when the column is first added) so it
//     also covers the rows an older binary writes after a rollback.
func (s *Store) migrateAgentSessions() error {
	cols, err := s.tableColumns("agent_sessions")
	if err != nil {
		return err
	}
	if _, ok := cols["idle_sec"]; !ok {
		if _, e := s.db.Exec("ALTER TABLE agent_sessions ADD COLUMN idle_sec INTEGER"); e != nil {
			return fmt.Errorf("jobstore: migrate agent_sessions add idle_sec: %w", e)
		}
	}
	if _, ok := cols["relay_mode"]; !ok {
		if _, e := s.db.Exec("ALTER TABLE agent_sessions ADD COLUMN relay_mode TEXT NOT NULL DEFAULT 'auto'"); e != nil {
			return fmt.Errorf("jobstore: migrate agent_sessions add relay_mode: %w", e)
		}
		if _, e := s.db.Exec(`UPDATE agent_sessions
  SET relay_mode = CASE WHEN relay = 1 THEN 'on' ELSE 'auto' END`); e != nil {
			return fmt.Errorf("jobstore: migrate agent_sessions backfill relay_mode: %w", e)
		}
	}
	if _, ok := cols["last_human_at"]; !ok {
		if _, e := s.db.Exec("ALTER TABLE agent_sessions ADD COLUMN last_human_at INTEGER NOT NULL DEFAULT 0"); e != nil {
			return fmt.Errorf("jobstore: migrate agent_sessions add last_human_at: %w", e)
		}
	}
	// handed_off_job_id / handed_off_at (design §9.1 B): the pty job that took the
	// session over and when. Pre-column rows read back as "" / 0 (COALESCE in the
	// select), i.e. "never taken over", which is what they are.
	if _, ok := cols["handed_off_job_id"]; !ok {
		if _, e := s.db.Exec("ALTER TABLE agent_sessions ADD COLUMN handed_off_job_id TEXT"); e != nil {
			return fmt.Errorf("jobstore: migrate agent_sessions add handed_off_job_id: %w", e)
		}
	}
	if _, ok := cols["handed_off_at"]; !ok {
		if _, e := s.db.Exec("ALTER TABLE agent_sessions ADD COLUMN handed_off_at INTEGER"); e != nil {
			return fmt.Errorf("jobstore: migrate agent_sessions add handed_off_at: %w", e)
		}
	}
	// caller_id (SUP-01 D / bd h-aii-esus): the authenticated caller that
	// registered the session — its owner. A pre-column row reads back as ""
	// (COALESCE in the select), which the owner check deliberately treats as
	// "nobody to compare against" rather than locking the human out of a session
	// they registered before the column existed.
	if _, ok := cols["caller_id"]; !ok {
		if _, e := s.db.Exec("ALTER TABLE agent_sessions ADD COLUMN caller_id TEXT"); e != nil {
			return fmt.Errorf("jobstore: migrate agent_sessions add caller_id: %w", e)
		}
	}
	for _, col := range []struct{ name, ddl string }{
		// human_prompts (design 2026-10-20 §总体方案 1): how many times a human prompted
		// this session; a pre-column row reads back 0 via COALESCE.
		{"human_prompts", "ALTER TABLE agent_sessions ADD COLUMN human_prompts INTEGER NOT NULL DEFAULT 0"},
		{"peer_name", "ALTER TABLE agent_sessions ADD COLUMN peer_name TEXT"},
		{"peer_status", "ALTER TABLE agent_sessions ADD COLUMN peer_status TEXT"},
		{"peer_name_source", "ALTER TABLE agent_sessions ADD COLUMN peer_name_source TEXT"},
		{"peer_messaging", "ALTER TABLE agent_sessions ADD COLUMN peer_messaging INTEGER NOT NULL DEFAULT 0"},
		// peer_socket（设计 2026-11-05 会话地址）: a pre-column row reads back '' via COALESCE,
		// i.e. "no address" — it keeps the name path until its next hook event.
		{"peer_socket", "ALTER TABLE agent_sessions ADD COLUMN peer_socket TEXT NOT NULL DEFAULT ''"},
		{"progress_text", "ALTER TABLE agent_sessions ADD COLUMN progress_text TEXT"},
		{"progress_at", "ALTER TABLE agent_sessions ADD COLUMN progress_at INTEGER NOT NULL DEFAULT 0"},
		{"last_cwd", "ALTER TABLE agent_sessions ADD COLUMN last_cwd TEXT"},
		{"usage_json", "ALTER TABLE agent_sessions ADD COLUMN usage_json TEXT"},
		{"usage_at", "ALTER TABLE agent_sessions ADD COLUMN usage_at INTEGER NOT NULL DEFAULT 0"},
		// refused_caller_id / refused_at (gofer-eh53): the last report refused because
		// it came from a caller that does not own the session. Pre-column rows read
		// back as "" / 0 via COALESCE, i.e. "nobody was ever refused", which is what
		// they are — the old server refused such beats too, it just said nothing.
		{"refused_caller_id", "ALTER TABLE agent_sessions ADD COLUMN refused_caller_id TEXT"},
		{"refused_at", "ALTER TABLE agent_sessions ADD COLUMN refused_at INTEGER NOT NULL DEFAULT 0"},
		// incarnation（权限设计 §2/§4）: a pre-column row reads back as "" via COALESCE,
		// i.e. "no incarnation recorded"; the backfill below gives it one.
		{"incarnation", "ALTER TABLE agent_sessions ADD COLUMN incarnation TEXT NOT NULL DEFAULT ''"},
		// 会话主题: a pre-column row reads back as no topic / no scope.
		{"topic", "ALTER TABLE agent_sessions ADD COLUMN topic TEXT NOT NULL DEFAULT ''"},
		{"scope_json", "ALTER TABLE agent_sessions ADD COLUMN scope_json TEXT NOT NULL DEFAULT ''"},
		{"topic_source", "ALTER TABLE agent_sessions ADD COLUMN topic_source TEXT NOT NULL DEFAULT ''"},
		{"topic_at", "ALTER TABLE agent_sessions ADD COLUMN topic_at INTEGER NOT NULL DEFAULT 0"},
		{"mail_paused", "ALTER TABLE agent_sessions ADD COLUMN mail_paused INTEGER NOT NULL DEFAULT 0"},
		// stop_park_until (gofer-fv6a): the deadline of the Stop hook's park on the
		// session's watched jobs; a pre-column row reads back 0 ("no park").
		{"stop_park_until", "ALTER TABLE agent_sessions ADD COLUMN stop_park_until INTEGER NOT NULL DEFAULT 0"},
		// inject_mode (gofer-k23r D5): how a message that must be typed into the
		// terminal is handled. A pre-column row reads back 'auto' (COALESCE), the mode
		// that only types into a confirmed-empty input area.
		{"inject_mode", "ALTER TABLE agent_sessions ADD COLUMN inject_mode TEXT NOT NULL DEFAULT 'auto'"},
		// last_activity_at (gofer-sera): the last REAL activity, which the idle rules
		// measure from. A pre-column row reads back 0 via COALESCE, and ActivityAt then
		// falls back to last_seen_at — the pre-column behaviour, unchanged.
		{"last_activity_at", "ALTER TABLE agent_sessions ADD COLUMN last_activity_at INTEGER NOT NULL DEFAULT 0"},
	} {
		if _, ok := cols[col.name]; ok {
			continue
		}
		if _, e := s.db.Exec(col.ddl); e != nil {
			return fmt.Errorf("jobstore: migrate agent_sessions add %s: %w", col.name, e)
		}
	}
	// 会话化身回填（权限设计 §4，plan T1.3）：只填 NULL/'' 的行，所以每次 Open 重复执行都是幂等
	// 的 —— 已经有化身的行不动（换了化身就等于原会话变成一个「新会话」，会让会话授权意外复活或
	// 意外失效，绝不能重填）。它不只在 ALTER 之后跑：回滚期间旧版本二进制不知道这一列，它写回的
	// 会话行化身是空的，下次用新版本启动时由这里补上。
	if _, e := s.db.Exec(
		`UPDATE agent_sessions SET incarnation = lower(hex(randomblob(8)))
  WHERE incarnation IS NULL OR incarnation = ''`,
	); e != nil {
		return fmt.Errorf("jobstore: backfill agent_sessions.incarnation: %w", e)
	}
	return nil
}

// migrateDeliveries adds the pre-rendered delivery columns (OBS-07a) to
// event_deliveries: body (the exact payload to POST) and event_type (the header
// / audit label that would otherwise come from the events row). Old rows read
// back as "" via COALESCE and keep the rebuild-from-event behaviour.
func (s *Store) migrateDeliveries() error {
	cols, err := s.tableColumns("event_deliveries")
	if err != nil {
		return err
	}
	add := func(col, ddl string) error {
		if _, ok := cols[col]; ok {
			return nil
		}
		if _, e := s.db.Exec("ALTER TABLE event_deliveries ADD COLUMN " + ddl); e != nil {
			return fmt.Errorf("jobstore: migrate event_deliveries add %s: %w", col, e)
		}
		return nil
	}
	if err := add("body", "body TEXT"); err != nil {
		return err
	}
	return add("event_type", "event_type TEXT")
}

// tableColumns returns the set of column names of a table via PRAGMA table_info.
func (s *Store) tableColumns(table string) (map[string]struct{}, error) {
	rows, err := s.db.Query("PRAGMA table_info(" + table + ")")
	if err != nil {
		return nil, fmt.Errorf("jobstore: table_info(%s): %w", table, err)
	}
	defer rows.Close()
	out := map[string]struct{}{}
	for rows.Next() {
		var (
			cid         int
			name, typ   string
			notnull, pk int
			dflt        any
		)
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			return nil, fmt.Errorf("jobstore: scan table_info: %w", err)
		}
		out[name] = struct{}{}
	}
	return out, rows.Err()
}

// Close closes the underlying database. WAL auto-checkpoints on the final close,
// so no explicit checkpoint is needed for graceful shutdown (design §14).
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

// migrateXfers adds the executing machine's reported absolute destination to the
// transfer journal (additive: pre-column rows read back empty, which means "not
// reported" exactly like a get or an old worker), and the target base a path is relative
// to (additive: pre-column rows read back empty, i.e. "the project", which is what every
// transfer before the worker attachment directory was).
func (s *Store) migrateXfers() error {
	cols, err := s.tableColumns("xfers")
	if err != nil {
		return err
	}
	if _, ok := cols["abs_path"]; !ok {
		if _, e := s.db.Exec("ALTER TABLE xfers ADD COLUMN abs_path TEXT"); e != nil {
			return fmt.Errorf("jobstore: migrate xfers add abs_path: %w", e)
		}
	}
	if _, ok := cols["target"]; !ok {
		if _, e := s.db.Exec("ALTER TABLE xfers ADD COLUMN target TEXT"); e != nil {
			return fmt.Errorf("jobstore: migrate xfers add target: %w", e)
		}
	}
	return nil
}

// migrateWorkItems adds the capture-box columns (additive; kind is empty for items
// that were not captured). capture_text is the full body of a quick capture; old rows
// remain empty because the previous implementation never persisted that body.
func (s *Store) migrateWorkItems() error {
	cols, err := s.tableColumns("work_items")
	if err != nil {
		return err
	}
	for _, c := range []string{"capture_text", "kind", "capture_source_session", "capture_source_job"} {
		if _, ok := cols[c]; ok {
			continue
		}
		if _, e := s.db.Exec("ALTER TABLE work_items ADD COLUMN " + c + " TEXT NOT NULL DEFAULT ''"); e != nil {
			return fmt.Errorf("jobstore: migrate work_items add %s: %w", c, e)
		}
	}
	return nil
}

// migrateMail adds the mailbox's post-initial columns (设计 2026-10-22「D2」: broadcast_id
// groups the copies of one broadcast). The index is created here, not in schemaStmts: on a
// database written before the column exists the CREATE INDEX there would fail.
func (s *Store) migrateMail() error {
	cols, err := s.tableColumns("mail")
	if err != nil {
		return err
	}
	for _, c := range []struct{ name, ddl string }{
		{"ack_kind", "ALTER TABLE mail ADD COLUMN ack_kind TEXT NOT NULL DEFAULT ''"},
		{"ack_by", "ALTER TABLE mail ADD COLUMN ack_by TEXT NOT NULL DEFAULT ''"},
		{"ack_at", "ALTER TABLE mail ADD COLUMN ack_at INTEGER NOT NULL DEFAULT 0"},
		{"team_id", "ALTER TABLE mail ADD COLUMN team_id TEXT NOT NULL DEFAULT ''"},
		{"hop", "ALTER TABLE mail ADD COLUMN hop INTEGER NOT NULL DEFAULT 0"},
		{"route_key", "ALTER TABLE mail ADD COLUMN route_key TEXT NOT NULL DEFAULT ''"},
		{"system_kind", "ALTER TABLE mail ADD COLUMN system_kind TEXT NOT NULL DEFAULT ''"},
	} {
		if _, ok := cols[c.name]; !ok {
			if _, e := s.db.Exec(c.ddl); e != nil {
				return fmt.Errorf("jobstore: migrate mail add %s: %w", c.name, e)
			}
		}
	}
	if _, ok := cols["broadcast_id"]; !ok {
		if _, e := s.db.Exec("ALTER TABLE mail ADD COLUMN broadcast_id INTEGER NOT NULL DEFAULT 0"); e != nil {
			return fmt.Errorf("jobstore: migrate mail add broadcast_id: %w", e)
		}
	}
	if _, e := s.db.Exec("CREATE INDEX IF NOT EXISTS idx_mail_broadcast ON mail(broadcast_id, id)"); e != nil {
		return fmt.Errorf("jobstore: migrate mail index: %w", e)
	}
	if _, e := s.db.Exec("CREATE INDEX IF NOT EXISTS idx_team_routes_mail ON team_routes(mail_id)"); e != nil {
		return fmt.Errorf("jobstore: migrate team_routes index: %w", e)
	}
	if _, e := s.db.Exec("CREATE INDEX IF NOT EXISTS idx_mail_route_key ON mail(route_key) WHERE route_key <> ''"); e != nil {
		return fmt.Errorf("jobstore: migrate mail route_key index: %w", e)
	}
	// The team timeline pages a team's letters newest first (team_timeline.go). Not a partial
	// index: SQLite cannot prove a bound `team_id = ?` implies team_id <> '', so it would skip it.
	if _, e := s.db.Exec("CREATE INDEX IF NOT EXISTS idx_mail_team ON mail(team_id, created_at, id)"); e != nil {
		return fmt.Errorf("jobstore: migrate mail team index: %w", e)
	}
	return nil
}
