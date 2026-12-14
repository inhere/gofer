package config

import (
	"fmt"
	"slices"
	"strings"
)

// Field placement (config-into-db P2/P3, design 2026-11-03 §「总体方案」, plan T1).
//
// fieldPolicies (editable.go) answers "may the console write this field"; this table
// adds the DESCRIPTION the config-into-db work needs about where each field lives once
// configuration moves into the database: its owner, when an edit takes effect, whether
// the value is secret, and whether the field is an exception inside an entry that
// otherwise lives elsewhere. It is DATA ONLY: nothing reads it on a request path yet,
// and the write endpoints and GET /v1/config behave exactly as before. Later tasks
// (T3 merge, T4 write routing, T12 exec writes) read it through FieldMetaFor.
//
// Like fieldPolicies it is an explicit table, not derived by reflection: a human
// classifies each new field. The guard tests in field_placement_test.go fail until a
// new Config field has a row (TestEveryConfigKeyHasPlacement) and until every key whose
// name looks like a command / secret / url / hook / env has an explicit assessment
// (TestSensitiveKeysAreAssessed).

// Owner says where a field's value lives.
type Owner string

const (
	// OwnerFileBoot: needed before the database opens (listen address, token source,
	// storage and log settings, include). Stays in the file.
	OwnerFileBoot Owner = "file-boot"
	// OwnerFileSecret: says where a secret comes from (variable names, metrics token);
	// stays in the file and is resolved by the executing process.
	OwnerFileSecret Owner = "file-secret"
	// OwnerFileHost: describes THIS machine (tools); stays in the file.
	OwnerFileHost Owner = "file-host"
	// OwnerFileRootAdmin: the root administrator identity; stays in the file so it never
	// depends on the database.
	OwnerFileRootAdmin Owner = "file-root-admin"
	// OwnerUsersTable: stored in the callers (users) table.
	OwnerUsersTable Owner = "users-table"
	// OwnerDBHot: stored in the database, applied on reload.
	OwnerDBHot Owner = "db-hot"
	// OwnerDBRestart: stored in the database, read at process start (shown as
	// "applies after restart").
	OwnerDBRestart Owner = "db-restart"
	// OwnerDBExec: stored in the database but high-risk (runs commands, grants
	// capability, carries credentials): written only with config.exec.write.
	OwnerDBExec Owner = "db-exec"
)

// Timing says when an edit takes effect.
type Timing string

const (
	TimingHot     Timing = "hot"
	TimingRestart Timing = "restart"
)

// FieldException marks a field whose placement differs from its entry's.
type FieldException string

const (
	// ExceptionNone: the field follows its entry.
	ExceptionNone FieldException = "none"
	// ExceptionFileOnly: with the entry in the database, this field is still read only
	// from the file (the merge overlays the file's value; a plain write that carries it
	// is refused).
	ExceptionFileOnly FieldException = "file-only"
	// ExceptionEntryExec: the value is stored with the entry but only the exec write
	// path (config.exec.write) may change it; a plain config.write that changes it is
	// refused as a whole.
	ExceptionEntryExec FieldException = "entry-exec"
)

// FieldPlacement is one row of the table.
type FieldPlacement struct {
	Owner     Owner
	Timing    Timing
	Secret    bool // the value is masked in every view
	Exception FieldException
}

// FieldMeta is the full five-column description of a field: the placement row plus
// Writable, which is carried over unchanged from fieldPolicies (Editable).
type FieldMeta struct {
	// Path is the table row the lookup resolved to (a wildcard path).
	Path string
	FieldPlacement
	// Writable: today's console write endpoints accept this field (fieldPolicies).
	// It is NOT adjusted for Exception: a field that is writable now but marked
	// file-only / entry-exec is exactly what T4 / T12 must start refusing.
	Writable bool
}

type placementGroup struct {
	owner     Owner
	timing    Timing
	exception FieldException
	secret    bool
	paths     []string
}

// fieldPlacements is built from the groups below. A path is listed once; a duplicate
// panics at init so a copy-paste error cannot silently pick one owner.
var fieldPlacements = buildPlacements([]placementGroup{
	// --- file: needed before the database opens ----------------------------------
	{owner: OwnerFileBoot, timing: TimingRestart, paths: []string{
		"include", "log", "storage",
		"server", // container: every server.* field has its own row below
		"server.addr", "server.tls", "server.token_env", "server.allow_empty_token",
		"server.web_enabled", "server.web_dir", "server.path_view",
	}},
	// server.token is also the root administrator's credential (design lists it under
	// both); it is classified by what forces it into the file: it is read before the DB.
	{owner: OwnerFileBoot, timing: TimingRestart, secret: true, paths: []string{"server.token"}},
	// --- file: secret sources, this machine, root administrator ------------------
	{owner: OwnerFileSecret, timing: TimingHot, paths: []string{"secrets"}},
	{owner: OwnerFileSecret, timing: TimingRestart, secret: true, exception: ExceptionFileOnly, paths: []string{"server.metrics.token"}},
	{owner: OwnerFileSecret, timing: TimingHot, exception: ExceptionFileOnly, paths: []string{"projects.*.secrets"}},
	{owner: OwnerFileHost, timing: TimingHot, paths: []string{"tools"}},
	// The entry-level rule is "a caller with can_admin stays in the file"; a field table
	// cannot express a value-conditional owner, so the discriminating fields get the
	// root-admin row and T3 decides per entry by the can_admin value.
	{owner: OwnerFileRootAdmin, timing: TimingHot, paths: []string{"server.callers.*.can_admin", "server.callers.*.token_env"}},
	// --- users table ---------------------------------------------------------------
	{owner: OwnerUsersTable, timing: TimingHot, paths: []string{"server.callers", "server.callers.*.ceiling"}},
	{owner: OwnerUsersTable, timing: TimingHot, secret: true, paths: []string{"server.callers.*.token"}},

	// --- db-hot: top-level sections ------------------------------------------------
	{owner: OwnerDBHot, timing: TimingHot, paths: []string{
		"agents", "projects", "runners", "roles",
		"leader", "wakeup", "session", "work", "steward", "memory", "mail", "guest", "pricing",
	}},
	// db-hot: server fields
	{owner: OwnerDBHot, timing: TimingHot, paths: []string{
		"server.notification", "server.audit_retention_days", "server.inbox", "server.retry",
		"server.skills", "server.mcp", "server.skill_limits", "server.rules", "server.rules_max_bytes",
		"server.runner_probe", "server.comment_trigger", "server.dir_lock", "server.dir_lock_max_wait_sec",
		"server.dir_lock_allow_unbounded_wait", "server.agent_health", "server.job_env_denylist",
		"server.tunnel", "server.language", "server.read_dir_allow", "server.max_job_timeout_sec",
		"server.auto_resume_max", "server.stall_timeout_sec", "server.worker_enrollment",
		"server.hold", "server.attachments", "server.workers",
	}},
	{owner: OwnerDBHot, timing: TimingHot, secret: true, paths: []string{
		"server.workers.*.token", "server.workers.*.token_hash",
		"server.notification.webhooks.*.url", // a webhook url often carries its own credential
	}},
	// `interval_seconds` is fixed when the probe loop starts and read only from the file.
	{owner: OwnerDBRestart, timing: TimingRestart, exception: ExceptionFileOnly, paths: []string{"server.runner_probe.interval_seconds"}},

	// --- db-restart ------------------------------------------------------------------
	{owner: OwnerDBRestart, timing: TimingRestart, paths: []string{
		"schedule", "pty",
		"server.session_messaging", "server.governance", "server.metrics", "server.web_base_url",
		"server.job_recover_window_sec", "server.policy_repush", "server.agent_fallback",
		"server.push", "server.xfer", "server.preview", "server.delivery_check",
		"server.background_agents", "server.worker_queue_max_wait_sec", "server.health",
	}},

	// --- db-exec: the whole entry is high risk -----------------------------------------
	{owner: OwnerDBExec, timing: TimingHot, paths: []string{
		"server.event_hooks", "server.decision_hooks", "server.triggers", "server.update",
		"mcp_servers", "http_proxy",
	}},
	{owner: OwnerDBExec, timing: TimingHot, secret: true, paths: []string{
		"server.event_hooks.*.env", "server.decision_hooks.*.env",
		"mcp_servers.*.env", "mcp_servers.*.url", "mcp_servers.*.secret_headers", "http_proxy.proxy_url",
	}},
	// trusted_proxies decides whose forwarded-for header is believed: high risk, so it is an
	// in-entry exec field of server.worker_enrollment (stored with the entry, changed only
	// through config.exec.write).
	{owner: OwnerDBHot, timing: TimingHot, exception: ExceptionEntryExec, paths: []string{"server.worker_enrollment.trusted_proxies"}},
	// A peer-http runner carries a URL and a token reference and takes effect on restart.
	// `type` stays db-hot because a worker-type runner is plain; a plain write that turns an
	// entry INTO peer-http is refused by value (Config.IsExecEntry), not by this table.
	{owner: OwnerDBExec, timing: TimingRestart, paths: []string{"runners.*.base_url", "runners.*.token_env"}},

	// --- exceptions inside an entry that is otherwise db-hot / db-restart ---------------
	{owner: OwnerDBHot, timing: TimingHot, exception: ExceptionEntryExec, paths: []string{"session.inject_commands"}},
	{owner: OwnerDBRestart, timing: TimingRestart, exception: ExceptionEntryExec, paths: []string{"server.session_messaging.messenger_command"}},
	// Project fields that run commands on the server / worker or assemble them, or that
	// grant the ability to (see the T1 report for the reasons).
	{owner: OwnerDBHot, timing: TimingHot, exception: ExceptionEntryExec, paths: []string{
		"projects.*.verify", "projects.*.delivery", "projects.*.allow_exec", "projects.*.job_env_allow",
	}},
	// The check command the built-in verify workflow template runs for the stage verify gate.
	{owner: OwnerDBHot, timing: TimingHot, exception: ExceptionEntryExec, paths: []string{"projects.*.stage.verify_cmd"}},
	// Whether a small flow's verify step may be finished by the agent itself. A plain switch
	// (it runs nothing), so it is not entry-exec; it is also a server-configuration switch only
	// — the repository's .gofer/stage.yaml cannot set it, since the agent under check edits it.
	{owner: OwnerDBHot, timing: TimingHot, paths: []string{"projects.*.stage.small_self_verify"}},
	// Agent fields that probe the host or switch raw-command handling: file-only today,
	// so they are high risk once they could be written through a plain config.write.
	{owner: OwnerDBHot, timing: TimingHot, exception: ExceptionEntryExec, paths: []string{
		"agents.*.detect", "agents.*.allow_raw_cmd", "agents.*.no_raw_cmd",
	}},

	// --- agents / projects / runners / roles: the remaining per-entry fields ------------
	{owner: OwnerDBHot, timing: TimingHot, paths: []string{
		"agents.*.extends", "agents.*.type", "agents.*.command", "agents.*.args", "agents.*.global_args",
		"agents.*.interactive_args", "agents.*.interactive", "agents.*.session_inject", "agents.*.exit_keys",
		"agents.*.exit_grace_sec", "agents.*.session_store_glob", "agents.*.session_store_id_regex",
		"agents.*.session_capture", "agents.*.session_resume", "agents.*.session_resume_interactive",
		"agents.*.transient_error_patterns", "agents.*.fallback_agents", "agents.*.skills", "agents.*.image_input",
		"agents.*.image_args", "agents.*.mcp", "agents.*.mcp_format", "agents.*.mcp_args", "agents.*.rules",
		"agents.*.read_only_args", "agents.*.model_args", "agents.*.from_session_args", "agents.*.agent_budget",
		"agents.*.add_dir_args", "agents.*.system_inject", "agents.*.output_format", "agents.*.ndjson_keep",
		"agents.*.ndjson_raw", "agents.*.ndjson_events_to", "agents.*.ndjson_stdout", "agents.*.ndjson_stdout_path",
		"agents.*.ndjson_usage_path", "agents.*.transcript_dialect", "agents.*.inject_process", "agents.*.inject_guard",
		"agents.*.deliver_command", "agents.*.deliver_image_args", "agents.*.deliver_stdin",
		"agents.*.deliver_offline_match", "agents.*.session_family", "agents.*.ndjson_fields",
		"agents.*.mcp_server_name", "agents.*.acp", "agents.*.max_concurrent", "agents.*.stall_timeout_sec",
		"agents.*.budget", "agents.*.can_submit", "agents.*.submit_agents", "agents.*.retry",

		"projects.*.host_path", "projects.*.dir_lock_mode", "projects.*.container_path", "projects.*.exchange_subdir",
		"projects.*.result_subdir", "projects.*.default_agent", "projects.*.allowed_agents", "projects.*.skills",
		"projects.*.read_dirs", "projects.*.mcp", "projects.*.rules", "projects.*.tracker_prime",
		"projects.*.agent_fallbacks", "projects.*.allow_interactive", "projects.*.allowed_runners",
		"projects.*.max_concurrent_jobs", "projects.*.budget", "projects.*.max_timeout_sec", "projects.*.capture_diff",
		"projects.*.on_uncommitted", "projects.*.uncommitted_ignore", "projects.*.notify_enabled",
		"projects.*.worktree_default", "projects.*.worktree", "projects.*.require_review", "projects.*.scope_discipline",
		"projects.*.knowledge_capture", "projects.*.language", "projects.*.approval", "projects.*.verify_timeout_sec",
		"projects.*.retry", "projects.*.continue_max_chain", "projects.*.stage",

		"runners.*.type", "runners.*.worker_id",

		"roles.*.agent", "roles.*.system_prompt", "roles.*.project", "roles.*.tags", "roles.*.can_submit",
		"roles.*.submit_agents",
	}},
	// Secret-bearing values inside db-hot entries (masked in every view).
	{owner: OwnerDBHot, timing: TimingHot, secret: true, paths: []string{
		"agents.*.env", "agents.*.acp.claude_settings_env", "agents.*.acp.mcp_servers.*.env", "roles.*.env",
	}},
})

func buildPlacements(groups []placementGroup) map[string]FieldPlacement {
	out := map[string]FieldPlacement{}
	for _, g := range groups {
		ex := g.exception
		if ex == "" {
			ex = ExceptionNone
		}
		for _, p := range g.paths {
			if _, dup := out[p]; dup {
				panic("config: duplicate field placement row " + p)
			}
			out[p] = FieldPlacement{Owner: g.owner, Timing: g.timing, Secret: g.secret, Exception: ex}
		}
	}
	return out
}

// placementWildcardAfter lists the path prefixes whose NEXT segment is an operator-chosen
// key (an agent name, a caller id, …): a concrete path is normalized to the `*` spelling
// the table uses before lookup.
var placementWildcardAfter = []string{
	"agents", "projects", "runners", "roles", "mcp_servers", "secrets", "pricing",
	"mail.agents", "server.callers", "server.workers",
}

func normalizePlacementPath(path string) string {
	parts := strings.Split(path, ".")
	for _, prefix := range placementWildcardAfter {
		pp := strings.Split(prefix, ".")
		if len(parts) > len(pp) && slices.Equal(parts[:len(pp)], pp) && parts[len(pp)] != "*" {
			parts[len(pp)] = "*"
		}
	}
	return strings.Join(parts, ".")
}

// FieldPlacementFor resolves a dotted config path to its table row through the longest
// known prefix (`agents.claude.acp.modes` → `agents.*.acp` when there is no deeper row).
// The second return is the row path the lookup resolved to; ok=false is a MISS.
func FieldPlacementFor(path string) (FieldPlacement, string, bool) {
	parts := strings.Split(normalizePlacementPath(path), ".")
	for end := len(parts); end >= 1; end-- {
		row := strings.Join(parts[:end], ".")
		if fp, ok := fieldPlacements[row]; ok {
			return fp, row, true
		}
	}
	return FieldPlacement{}, "", false
}

// FieldMetaFor is FieldPlacementFor plus the Writable column from fieldPolicies.
func FieldMetaFor(path string) (FieldMeta, bool) {
	fp, row, ok := FieldPlacementFor(path)
	if !ok {
		return FieldMeta{}, false
	}
	return FieldMeta{Path: row, FieldPlacement: fp, Writable: policyWritable(row)}, true
}

// policyWritable looks the row up in fieldPolicies, falling back to its ancestors the
// way FieldPolicyFor's longest-prefix rule does for nested paths.
func policyWritable(row string) bool {
	parts := strings.Split(row, ".")
	for end := len(parts); end >= 1; end-- {
		if fp, ok := FieldPolicyFor(strings.Join(parts[:end], ".")); ok {
			return fp.Editable
		}
	}
	return false
}

// FieldPlacementPaths returns every row path, sorted.
func FieldPlacementPaths() []string {
	out := make([]string, 0, len(fieldPlacements))
	for p := range fieldPlacements {
		out = append(out, p)
	}
	slices.Sort(out)
	return out
}

// EntryExecFields returns the rows marked entry-exec whose path starts with prefix
// ("" = all), sorted: the fields a plain config.write must refuse to change once the
// entry lives in the database (e.g. prefix "projects." lists the execution-class
// project fields).
func EntryExecFields(prefix string) []string {
	var out []string
	for p, fp := range fieldPlacements {
		if fp.Exception == ExceptionEntryExec && strings.HasPrefix(p, prefix) {
			out = append(out, p)
		}
	}
	slices.Sort(out)
	return out
}

// String is for test failure messages.
func (m FieldMeta) String() string {
	return fmt.Sprintf("%s{owner=%s writable=%t timing=%s secret=%t exception=%s}", m.Path, m.Owner, m.Writable, m.Timing, m.Secret, m.Exception)
}
