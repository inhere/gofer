package jobstore

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"
)

// WorkbenchPageQuery selects one keyset page of workbench threads, newest activity first.
//
// A thread is a session chain of jobs (id "s:<session>"), a lone interactive job ("j:<id>")
// or a relay session ("r:<session>"); its activity is the newest updated_at of its rows.
// Threads that are live (a non-terminal job, a relay session that is neither ended nor
// offline — an offline one stopped heart-beating and may be long dead) or pinned
// are exceptions: they are returned on the first page (no cursor) whatever their activity
// and never count towards Limit; later pages carry ordinary threads only.
type WorkbenchPageQuery struct {
	// Since is the activity floor of the ordinary threads (0 = no floor).
	Since int64
	// Cursor is the position after which ordinary threads are returned (zero = first page).
	CursorAt int64
	CursorID string
	// Limit is the number of ordinary threads wanted; one more is read to learn HasMore.
	Limit int
	// Project narrows to one project key (row level; "" = all).
	Project string
	// PinnedIDs are the caller's pinned thread ids.
	PinnedIDs       []string
	IncludeInternal bool
	// Shared, when set, is a snapshot of an earlier page of the SAME request: its
	// window-independent parts (pending interactions, decisions, plans, prefs, awaiting
	// turns, stalled ids) are reused instead of loaded again. Those parts do not depend on
	// the page, and loading them is most of a page's fixed cost, so a request that walks
	// several pages (a filtered listing, the per-source counts) loads them once.
	Shared *WorkbenchSnapshot
}

// WorkbenchThreadKey is one thread's position in the activity order.
type WorkbenchThreadKey struct {
	ID       string
	Activity int64
	// Exception marks a live or pinned thread delivered outside the window / limit.
	Exception bool
}

// WorkbenchPage is one page: Keys holds the exceptions (first page only) followed by the
// ordinary threads in (activity desc, id desc) order.
type WorkbenchPage struct {
	Snapshot WorkbenchSnapshot
	Keys     []WorkbenchThreadKey
	// HasMore: ordinary threads remain at or above Since after the last returned one.
	HasMore bool
	// BelowFloor: ordinary threads older than Since exist (only computed when HasMore is false).
	BelowFloor bool
}

// workbenchRelayKeySQL is the relay-session branch of the thread keys (tid, act, live,
// legacy_pin). Parameter: ?2 project.
const workbenchRelayKeySQL = `SELECT 'r:' || session_id, last_seen_at, CASE WHEN state NOT IN ('` + SessionEnded + `','` + SessionOffline + `') THEN 1 ELSE 0 END, 0
  FROM agent_sessions
  WHERE ` + internalSessionSQL + ` AND (?2='' OR project_key=?2)`

// workbenchThreadRowSQL is the row filter of a thread key: the jobs projectThreads keeps
// (interactive or resident-session ones), visible, inside the project (?2, "" = all).
func workbenchThreadRowSQL(includeInternal bool) string {
	visible := workbenchVisibleSQL
	if includeInternal {
		visible = `1=1`
	}
	return visible + ` AND ` + workbenchThreadJobSQL + `
    AND (?2='' OR project_key=?2)`
}

// workbenchThreadJobSQL keeps the jobs that make a thread (interactive or resident-session
// ones); it is also idx_jobs_thread_updated's predicate, so keep the spelling identical.
const workbenchThreadJobSQL = `(COALESCE(interactive,0)<>0 OR COALESCE(session_state_json,'')<>'')`

// migrateWorkbenchCoverIndex creates covering partial indexes over the columns read by
// workbenchSpecialSQL, workbenchWindowKeysSQL (the windowed updated_at >= floor branch),
// and workbenchProbeSQL so SQLite answers them from the indexes alone without fetching
// wide jobs table rows (request_json / rendered_command / result_json, gofer-3ppp).
// Using the boolean expression `(COALESCE(session_state_json,'')<>'')` lets SQLite mark
// the index COVERING without copying the JSON payload into the index.
func (s *Store) migrateWorkbenchCoverIndex() error {
	for _, stmt := range []string{
		`CREATE INDEX IF NOT EXISTS idx_jobs_thread_updated_cover ON jobs(updated_at, project_key, session_id, id, tags_json, interactive, (COALESCE(session_state_json,'')<>'')) WHERE ` + workbenchThreadJobSQL,
		`CREATE INDEX IF NOT EXISTS idx_jobs_live_cover ON jobs(updated_at, project_key, session_id, id, tags_json, interactive, (COALESCE(session_state_json,'')<>''), status) WHERE ` + workbenchNonTerminalSQL,
	} {
		if _, err := s.db.Exec(stmt); err != nil {
			return fmt.Errorf("jobstore: migrate workbench covering index: %w", err)
		}
	}
	return nil
}

// workbenchTidSQL is a job row's thread id.
const workbenchTidSQL = `CASE WHEN COALESCE(session_id,'')<>'' THEN 's:' || session_id ELSE 'j:' || id END`

// workbenchThreadCTE lists every workbench thread with its activity and exception flag.
// Parameters: ?1 pinned ids (JSON array), ?2 project ("" = all). Jobs are filtered the way
// projectThreads keeps them (interactive or resident-session jobs) so a batch job never
// makes a thread key.
func workbenchThreadCTE(includeInternal bool) string {
	visible := workbenchVisibleSQL
	if includeInternal {
		visible = `1=1`
	}
	return `WITH th AS (
  SELECT CASE WHEN COALESCE(session_id,'')<>'' THEN 's:' || session_id ELSE 'j:' || id END AS tid,
    MAX(updated_at) AS act,
    MAX(CASE WHEN ` + workbenchNonTerminalSQL + ` THEN 1 ELSE 0 END) AS live,
    MAX(CASE WHEN 'j:' || id IN (SELECT value FROM json_each(?1)) THEN 1 ELSE 0 END) AS legacy_pin
  FROM jobs
  WHERE ` + visible + ` AND (COALESCE(interactive,0)<>0 OR COALESCE(session_state_json,'')<>'')
    AND (?2='' OR project_key=?2)
  GROUP BY tid
  UNION ALL
  ` + workbenchRelayKeySQL + `
), t AS (
  SELECT tid, act,
    CASE WHEN live=1 OR legacy_pin=1 OR tid IN (SELECT value FROM json_each(?1)) THEN 1 ELSE 0 END AS exc
  FROM th
)
`
}

// LoadWorkbenchPage loads one keyset page of threads and the projection inputs for exactly
// those threads. The window (Since) and the cursor are applied in SQL; only the shared,
// window-independent parts (pending interactions, decisions, plans, prefs) are loaded whole.
func (s *Store) LoadWorkbenchPage(callerID string, q WorkbenchPageQuery) (WorkbenchPage, error) {
	if q.Since < 0 || q.Limit <= 0 {
		return WorkbenchPage{}, fmt.Errorf("jobstore: workbench page: invalid since/limit")
	}
	start := time.Now()
	// One scan of the thread CTE per request: the key list (a few hundred rows) is sliced
	// here instead of running the GROUP BY over the whole jobs table once for the
	// exceptions, once for the page and once for the below-floor probe of every page.
	all, keysFloor, err := s.workbenchThreadKeys(q)
	if err != nil {
		return WorkbenchPage{}, err
	}
	page := sliceWorkbenchKeys(all, q)
	keysAt := time.Now()
	var snap WorkbenchSnapshot
	if q.Shared != nil {
		snap = q.Shared.sharedPart()
	} else if snap, err = s.loadWorkbenchShared(callerID); err != nil {
		return WorkbenchPage{}, err
	}
	snap.threadKeys, snap.threadKeysFloor = all, keysFloor
	sharedAt := time.Now()
	var sessionIDs, jobIDs, relayIDs []string
	for _, k := range page.Keys {
		switch {
		case strings.HasPrefix(k.ID, "s:"):
			sessionIDs = append(sessionIDs, k.ID[2:])
		case strings.HasPrefix(k.ID, "j:"):
			jobIDs = append(jobIDs, k.ID[2:])
		case strings.HasPrefix(k.ID, "r:"):
			relayIDs = append(relayIDs, k.ID[2:])
		}
	}
	if snap.Jobs, err = s.listWorkbenchJobsByThread(sessionIDs, jobIDs, q.IncludeInternal); err != nil {
		return WorkbenchPage{}, err
	}
	if snap.Sessions, err = s.listWorkbenchSessionsByID(relayIDs); err != nil {
		return WorkbenchPage{}, err
	}
	page.Snapshot = snap
	if total := time.Since(start); total >= workbenchPageSlow {
		slog.Info("jobstore.workbench_page_slow", "total_ms", total.Milliseconds(),
			"keys_ms", keysAt.Sub(start).Milliseconds(), "shared_ms", sharedAt.Sub(keysAt).Milliseconds(),
			"shared_reused", q.Shared != nil, "rows_ms", time.Since(sharedAt).Milliseconds(), "threads", len(page.Keys))
	}
	return page, nil
}

// workbenchPageSlow is the page load time from which LoadWorkbenchPage logs where the
// time went (thread keys, the shared parts, the page's rows).
const workbenchPageSlow = 300 * time.Millisecond

// sharedPart is the snapshot without its page rows (jobs and relay sessions): the parts
// LoadWorkbenchPage can carry from one page of a request to the next.
func (snap *WorkbenchSnapshot) sharedPart() WorkbenchSnapshot {
	out := *snap
	out.Jobs, out.Sessions = nil, nil
	return out
}

func (s *Store) queryWorkbenchKeys(query string, args ...any) ([]WorkbenchThreadKey, error) {
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, fmt.Errorf("jobstore: workbench thread keys: %w", err)
	}
	defer rows.Close()
	var out []WorkbenchThreadKey
	for rows.Next() {
		var k WorkbenchThreadKey
		var exc int
		if err := rows.Scan(&k.ID, &k.Activity, &exc); err != nil {
			return nil, fmt.Errorf("jobstore: scan workbench thread key: %w", err)
		}
		k.Exception = exc != 0
		out = append(out, k)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("jobstore: workbench thread keys rows: %w", err)
	}
	return out, nil
}

// listWorkbenchJobsByThreadSQL is the rows query: two index-friendly branches (the session
// chains through the partial session_id index, which needs `session_id <> ”` spelled out,
// and the lone jobs through the primary key) instead of one OR over both that scans jobs.
func listWorkbenchJobsByThreadSQL(visible string) string {
	return selectCols + ` WHERE ` + visible + ` AND session_id <> '' AND session_id IN (SELECT value FROM json_each(?1))
  UNION ALL ` + selectCols + ` WHERE ` + visible + ` AND COALESCE(session_id,'')='' AND id IN (SELECT value FROM json_each(?2))
  ORDER BY started_at ASC, id ASC`
}

// listWorkbenchJobsByThread loads the job rows of the given session chains and lone jobs.
func (s *Store) listWorkbenchJobsByThread(sessionIDs, jobIDs []string, includeInternal bool) ([]JobRecord, error) {
	if len(sessionIDs) == 0 && len(jobIDs) == 0 {
		return []JobRecord{}, nil
	}
	visible := workbenchVisibleSQL
	if includeInternal {
		visible = `1=1`
	}
	sessions, _ := json.Marshal(append([]string{}, sessionIDs...))
	jobs, _ := json.Marshal(append([]string{}, jobIDs...))
	rows, err := s.db.Query(listWorkbenchJobsByThreadSQL(visible), string(sessions), string(jobs))
	if err != nil {
		return nil, fmt.Errorf("jobstore: list workbench page jobs: %w", err)
	}
	defer rows.Close()
	out := make([]JobRecord, 0)
	for rows.Next() {
		rec, err := scanJob(rows)
		if err != nil {
			return nil, fmt.Errorf("jobstore: scan workbench page job: %w", err)
		}
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("jobstore: list workbench page jobs rows: %w", err)
	}
	return out, nil
}

func (s *Store) listWorkbenchSessionsByID(ids []string) ([]AgentSession, error) {
	if len(ids) == 0 {
		return []AgentSession{}, nil
	}
	raw, _ := json.Marshal(ids)
	rows, err := s.db.Query(workbenchSessionSelect()+`
  WHERE session_id IN (SELECT value FROM json_each(?1)) ORDER BY started_at ASC, session_id ASC`, string(raw))
	if err != nil {
		return nil, fmt.Errorf("jobstore: list workbench page sessions: %w", err)
	}
	defer rows.Close()
	out := make([]AgentSession, 0)
	for rows.Next() {
		session, err := scanSession(rows)
		if err != nil {
			return nil, fmt.Errorf("jobstore: scan workbench page session: %w", err)
		}
		out = append(out, session)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("jobstore: list workbench page session rows: %w", err)
	}
	return out, nil
}

// workbenchThreadKeys is the thread key list of the request's scope (project, pins,
// internal rows), newest activity first: the reused list of an earlier page of the same
// request (WorkbenchPageQuery.Shared), or one query. With a real window floor (Since > 1)
// the list holds the threads that can matter to the slicing (see windowedWorkbenchKeys),
// otherwise every thread (one scan of the thread CTE). It returns the floor the list was
// built for (0 = every thread).
func (s *Store) workbenchThreadKeys(q WorkbenchPageQuery) ([]WorkbenchThreadKey, int64, error) {
	// The probe key answers BelowFloor for a cursor at or above the floor (every thread
	// below the floor is then after the cursor); a cursor below it needs the full list.
	floor := int64(0)
	if q.Since > 1 && (q.CursorAt == 0 && q.CursorID == "" || q.CursorAt >= q.Since) {
		floor = q.Since
	}
	if q.Shared != nil && q.Shared.threadKeys != nil &&
		(q.Shared.threadKeysFloor == 0 || q.Shared.threadKeysFloor == floor) {
		return q.Shared.threadKeys, q.Shared.threadKeysFloor, nil
	}
	pinned, err := json.Marshal(append([]string{}, q.PinnedIDs...))
	if err != nil {
		return nil, 0, fmt.Errorf("jobstore: workbench page: %w", err)
	}
	var keys []WorkbenchThreadKey
	if floor > 0 {
		keys, err = s.windowedWorkbenchKeys(q, floor, string(pinned))
	} else {
		keys, err = s.queryWorkbenchKeys(workbenchThreadCTE(q.IncludeInternal)+`SELECT tid, act, exc FROM t ORDER BY act DESC, tid DESC`,
			string(pinned), q.Project)
	}
	if err != nil {
		return nil, 0, err
	}
	if keys == nil {
		keys = []WorkbenchThreadKey{}
	}
	return keys, floor, nil
}

// windowedWorkbenchKeys builds the key list for a window floor without grouping the whole
// jobs table. sliceWorkbenchKeys only ever looks at (a) the exceptions, (b) the ordinary
// threads with activity >= floor and (c) whether an ordinary thread below the floor
// exists after the cursor, so the list holds:
//   - every candidate thread: one with a row updated since the floor (idx_jobs_thread_updated),
//     a live row (idx_jobs_live) or a pin. A live or pinned one gets its activity / live /
//     pin flags over ALL its rows through the session_id index and the primary key; a
//     merely recent one over its rows since the floor (its newest row is among them).
//     Both equal the full CTE's values. A thread outside the candidates has every row
//     below the floor, none live and no pin: an ordinary thread below the floor;
//   - the relay sessions (a small table);
//   - one probe key: the newest ordinary job thread below the floor (the greatest in
//     (activity desc, id desc) order). For a cursor at or above the floor (the only case
//     this list is built for) every thread below the floor is after the cursor, so "is
//     there one" is answered by that key alone.
func (s *Store) windowedWorkbenchKeys(q WorkbenchPageQuery, floor int64, pinned string) ([]WorkbenchThreadKey, error) {
	rowSQL := workbenchThreadRowSQL(q.IncludeInternal)
	timer := newStepTimer()
	defer timer.logIfSlow("jobstore.workbench_keys_slow", workbenchPageSlow)
	rows, err := s.db.Query(workbenchSpecialSQL(rowSQL), pinned, q.Project)
	if err != nil {
		return nil, fmt.Errorf("jobstore: workbench special threads: %w", err)
	}
	var specials, sessionIDs, jobIDs []string
	for rows.Next() {
		var tid string
		if err := rows.Scan(&tid); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("jobstore: scan workbench special thread: %w", err)
		}
		specials = append(specials, tid)
		switch {
		case strings.HasPrefix(tid, "s:"):
			sessionIDs = append(sessionIDs, tid[2:])
		case strings.HasPrefix(tid, "j:"):
			jobIDs = append(jobIDs, tid[2:])
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, fmt.Errorf("jobstore: workbench special threads rows: %w", err)
	}
	_ = rows.Close()
	timer.mark("special")
	sessions, _ := json.Marshal(append([]string{}, sessionIDs...))
	lone, _ := json.Marshal(append([]string{}, jobIDs...))
	special, _ := json.Marshal(append([]string{}, specials...))

	keys, err := s.queryWorkbenchKeys(workbenchWindowKeysSQL(rowSQL),
		pinned, q.Project, string(sessions), string(lone), floor, string(special))
	if err != nil {
		return nil, err
	}
	timer.mark("window")
	known := make([]string, 0, len(keys))
	for _, k := range keys {
		known = append(known, k.ID)
	}
	candidates, _ := json.Marshal(known)
	probe, err := s.queryWorkbenchKeys(workbenchProbeSQL(rowSQL),
		pinned, q.Project, floor, string(candidates))
	if err != nil {
		return nil, err
	}
	timer.mark("probe")
	keys = append(keys, probe...)
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].Activity != keys[j].Activity {
			return keys[i].Activity > keys[j].Activity
		}
		return keys[i].ID > keys[j].ID
	})
	return keys, nil
}

// workbenchSpecialSQL lists the thread ids that are live (have a non-terminal row, found
// through idx_jobs_live) or pinned (?1 pinned, ?2 project), whatever their age.
func workbenchSpecialSQL(rowSQL string) string {
	return `SELECT ` + workbenchTidSQL + ` FROM jobs WHERE ` + rowSQL + ` AND ` + workbenchNonTerminalSQL + `
  UNION
  SELECT ` + workbenchTidSQL + ` FROM jobs WHERE ` + rowSQL + ` AND id IN (SELECT substr(value,3) FROM json_each(?1) WHERE substr(value,1,2)='j:')
  UNION
  SELECT value FROM json_each(?1) WHERE substr(value,1,2) IN ('s:','j:')`
}

// workbenchWindowKeysSQL computes the keys of a window (?5 floor): the special threads
// (?3 their session ids, ?4 their lone job ids, ?6 their thread ids as JSON arrays) over
// ALL their rows, the other threads touched since the floor over the rows since the
// floor (their newest row is among them and they have no live row and no pin, so the
// activity is exact), plus the relay sessions.
func workbenchWindowKeysSQL(rowSQL string) string {
	liveCol := `CASE WHEN ` + workbenchNonTerminalSQL + ` THEN 1 ELSE 0 END`
	pinCol := `CASE WHEN 'j:' || id IN (SELECT value FROM json_each(?1)) THEN 1 ELSE 0 END`
	return `WITH th AS (
  SELECT ` + workbenchTidSQL + ` AS tid, updated_at AS act, ` + liveCol + ` AS live, ` + pinCol + ` AS legacy_pin
  FROM jobs WHERE ` + rowSQL + ` AND session_id <> '' AND session_id IN (SELECT value FROM json_each(?3))
  UNION ALL
  SELECT ` + workbenchTidSQL + `, updated_at, ` + liveCol + `, ` + pinCol + `
  FROM jobs WHERE ` + rowSQL + ` AND COALESCE(session_id,'')='' AND id IN (SELECT value FROM json_each(?4))
  UNION ALL
  SELECT ` + workbenchTidSQL + `, updated_at, 0, 0
  FROM jobs WHERE ` + rowSQL + ` AND updated_at >= ?5 AND ` + workbenchTidSQL + ` NOT IN (SELECT value FROM json_each(?6))
), g AS (
  SELECT tid, MAX(act) AS act, MAX(live) AS live, MAX(legacy_pin) AS legacy_pin FROM th GROUP BY tid
  UNION ALL
  ` + workbenchRelayKeySQL + `
)
SELECT tid, act, CASE WHEN live=1 OR legacy_pin=1 OR tid IN (SELECT value FROM json_each(?1)) THEN 1 ELSE 0 END FROM g`
}

// workbenchProbeSQL finds the newest ordinary job thread below the floor (?3), leaving
// out the candidates (?4 the thread ids of the window's keys as a JSON array).
func workbenchProbeSQL(rowSQL string) string {
	return `SELECT tid, act, 0 FROM (SELECT ` + workbenchTidSQL + ` AS tid, updated_at AS act
  FROM jobs WHERE ` + rowSQL + ` AND updated_at < ?3)
  WHERE tid NOT IN (SELECT value FROM json_each(?4)) ORDER BY act DESC, tid DESC LIMIT 1`
}

// sliceWorkbenchKeys cuts one page out of the request's key list (newest first, the
// order of the old per-page queries: activity desc, id desc): the exceptions on the
// first page whatever their age, then the ordinary threads inside the window strictly
// after the cursor, Limit of them plus HasMore, and BelowFloor when the window is used up
// but older ordinary threads exist.
func sliceWorkbenchKeys(all []WorkbenchThreadKey, q WorkbenchPageQuery) WorkbenchPage {
	hasCursor := q.CursorAt > 0 || q.CursorID != ""
	after := func(k WorkbenchThreadKey) bool {
		return !hasCursor || k.Activity < q.CursorAt || (k.Activity == q.CursorAt && k.ID < q.CursorID)
	}
	var page WorkbenchPage
	if !hasCursor {
		for _, k := range all {
			if k.Exception {
				page.Keys = append(page.Keys, k)
			}
		}
	}
	var ordinary []WorkbenchThreadKey
	for _, k := range all {
		if k.Exception || k.Activity < q.Since || !after(k) {
			continue
		}
		if len(ordinary) == q.Limit {
			page.HasMore = true
			break
		}
		ordinary = append(ordinary, k)
	}
	page.Keys = append(page.Keys, ordinary...)
	if !page.HasMore && q.Since > 0 {
		for _, k := range all {
			if !k.Exception && k.Activity < q.Since && after(k) {
				page.BelowFloor = true
				break
			}
		}
	}
	return page
}
