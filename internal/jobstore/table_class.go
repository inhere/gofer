package jobstore

import (
	"fmt"
	"strings"
)

// 表分类清单（设计 docs/design/2026-11-03-config-into-db-design.md §架构「库里有数据」的判据）。
//
// 库里每张表必须归入下面两类之一，TestEveryTableIsClassified 守护这一点：
//
//   - 用户数据表：operator / 用户产生的内容。任一用户数据表非空即「库里有数据」，init
//     据此拒绝覆盖、探测据此区分「刚建的空库」和「用过的库」。
//   - 簿记表：库自己的元数据、版本标记、建库时写入的种子行。它们在全新库里就可能有行，
//     不能让新库被判成有数据，所以归簿记。
//
// 新增表必须在这里登记：写了建表语句却没登记，守护测试会失败并指到这个文件。拿不准时
// 问一句「全新 Open 之后这张表有行吗？」——有就是簿记，没有就是用户数据。
var (
	// bookkeepingTables are tables whose rows are written by Open or by migrations, or that
	// only hold the store's own state.
	bookkeepingTables = []string{
		// 迁移 / 种入标记（auth_meta 的 seed_version 等、work_kv 的一次性迁移标记与
		// steward 运行状态）。
		"auth_meta",
		"work_kv",
		"settings_meta",
		// 健康探针单行（ensureHealthProbe 建表，探针写 checked_at）。
		"health_probe",
		// 库身份（config_store_id），建库后才写，但本身不是用户内容。
		"config_store_meta",
	}

	// userDataTables are everything else a database holds.
	userDataTables = []string{
		"admin_audit", "agent_presence", "agent_sessions", "attachments", "audit_events",
		"auth_audit", "auth_callers", "auth_grants", "background_agent_runs",
		"background_agent_sessions", "comments", "config_audit", "config_entries",
		"decision_advice", "event_deliveries", "inbox_item_state", "interactions",
		"job_events", "job_followups", "job_metrics", "job_previews", "job_retries",
		"job_tokens", "job_wakeups", "jobs", "mail", "mail_resident_agents",
		"memory_candidates", "memory_suggestions", "memory_synthesis_runs", "messages",
		"plan_decisions", "plan_driver_actions", "plan_drivers", "plan_events",
		"plan_handoffs", "plan_leader_wakes", "plan_session_usage", "plan_todos", "plans",
		"pty_sessions", "push_subscriptions", "refs", "rules", "schedules", "scoped_memories",
		"seat_bindings", "seat_charter_history", "seat_pending_messages", "seats",
		"session_job_watches", "session_nudges", "session_usage_daily", "settings",
		"skills", "steward_events", "steward_jobs", "steward_observations",
		"steward_reviews", "summarizer_sessions", "team_evals", "team_members",
		"team_routes", "teams", "thread_events", "threads", "today_snooze", "tracker_issues", "tracker_memories",
		"tracker_repos", "tracker_sync_clients", "trigger_receipts", "tunnel_presets",
		"waiting_notices", "work_field_sources", "work_item_sessions", "work_items",
		"work_journal", "work_links", "work_merge_suggestions", "work_requests",
		"work_stages", "work_suggestions", "work_summaries", "workbench_layouts",
		"workbench_thread_prefs", "worker_enrollments", "workflow_events", "workflows",
		"xfers",
		"doc_annotations", "stage_review_rounds", "work_stage_runs",
		"guest_groups", "guest_members", "guest_messages", "guest_files", "guest_events",
	}

	// userDataSeedFilter narrows a user data table whose fresh database already holds rows
	// written by Open: only rows matching the predicate count as data. auth_grants is
	// seeded with the built-in `seed:*` grants (seedAuthGrants), which every database has.
	userDataSeedFilter = map[string]string{
		"auth_grants": `id NOT LIKE 'seed:%'`,
	}
)

// isInternalTable reports the tables the classification ignores: SQLite's own tables
// (sqlite_sequence, sqlite_stat1, …) and the shadow tables of a virtual table (an FTS5
// table `x` keeps `x_data`, `x_idx`, `x_content`, `x_docsize`, `x_config`), which are
// implementation detail of the virtual table. virtual lists the virtual tables' names.
func isInternalTable(name string, virtual []string) bool {
	if strings.HasPrefix(name, "sqlite_") {
		return true
	}
	for _, v := range virtual {
		if name == v || strings.HasPrefix(name, v+"_") {
			return true
		}
	}
	return false
}

func classifiedTable(name string) bool {
	for _, n := range bookkeepingTables {
		if n == name {
			return true
		}
	}
	for _, n := range userDataTables {
		if n == name {
			return true
		}
	}
	return false
}

// schemaTables lists the table names of a database plus the names of its virtual tables.
func schemaTables(q callerQueryer) (tables, virtual []string, err error) {
	rows, err := q.Query(`SELECT name, COALESCE(sql,'') FROM sqlite_master WHERE type='table' ORDER BY name`)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var name, ddl string
		if err := rows.Scan(&name, &ddl); err != nil {
			return nil, nil, err
		}
		tables = append(tables, name)
		if strings.HasPrefix(strings.ToUpper(strings.TrimSpace(ddl)), "CREATE VIRTUAL TABLE") {
			virtual = append(virtual, name)
		}
	}
	return tables, virtual, rows.Err()
}

// hasUserData reports whether any user data table that exists in the database is
// non-empty. A table the database does not have (an older release's database) counts as
// empty. Rows seeded at creation are excluded (userDataSeedFilter).
func hasUserData(q callerQueryer) (bool, error) {
	tables, _, err := schemaTables(q)
	if err != nil {
		return false, err
	}
	have := make(map[string]bool, len(tables))
	for _, t := range tables {
		have[t] = true
	}
	for _, t := range userDataTables {
		if !have[t] {
			continue
		}
		query := `SELECT EXISTS(SELECT 1 FROM "` + t + `"`
		if f := userDataSeedFilter[t]; f != "" {
			query += ` WHERE ` + f
		}
		query += `)`
		var exists bool
		if err := q.QueryRow(query).Scan(&exists); err != nil {
			return false, fmt.Errorf("check table %s: %w", t, err)
		}
		if exists {
			return true, nil
		}
	}
	return false, nil
}

// HasData reports whether any user data table holds rows (see the table classification).
func (s *Store) HasData() (bool, error) {
	ok, err := hasUserData(s.db)
	if err != nil {
		return false, fmt.Errorf("jobstore: has data: %w", err)
	}
	return ok, nil
}
