package jobstore

import (
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
)

const workbenchCallerSeenBaselineThreadID = "__caller_seen_baseline__"

// WorkbenchThreadPref is the per-caller presentation state for one canonical
// workbench thread id. It deliberately contains no derived thread status.
type WorkbenchThreadPref struct {
	CallerID string
	ThreadID string
	Title    string
	SeenAt   int64
	Pinned   bool
}

// WorkbenchLayout is one caller's opaque, versioned workbench layout. The
// frontend owns the JSON schema; this package only provides atomic persistence.
type WorkbenchLayout struct {
	CallerID  string
	Version   int64
	BodyJSON  string
	UpdatedAt int64
}

// GetWorkbenchLayout returns the saved layout for caller. ok=false means the
// caller has never saved one; callers project that as version 0 with body {}.
func (s *Store) GetWorkbenchLayout(callerID string) (layout WorkbenchLayout, ok bool, err error) {
	if callerID == "" {
		return WorkbenchLayout{}, false, errors.New("jobstore: workbench layout: empty caller id")
	}
	err = s.db.QueryRow(`SELECT caller_id, version, body_json, updated_at
  FROM workbench_layouts WHERE caller_id=?`, callerID).Scan(
		&layout.CallerID, &layout.Version, &layout.BodyJSON, &layout.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return WorkbenchLayout{}, false, nil
	}
	if err != nil {
		return WorkbenchLayout{}, false, fmt.Errorf("jobstore: get workbench layout %q: %w", callerID, err)
	}
	return layout, true, nil
}

// PutWorkbenchLayout atomically replaces caller's layout only when expectedVersion
// matches the current version (missing rows have version 0). updated=false returns
// the current record without changing it.
func (s *Store) PutWorkbenchLayout(callerID string, expectedVersion int64, bodyJSON string, updatedAt int64) (layout WorkbenchLayout, updated bool, err error) {
	if callerID == "" {
		return WorkbenchLayout{}, false, errors.New("jobstore: put workbench layout: empty caller id")
	}
	if expectedVersion < 0 {
		return WorkbenchLayout{}, false, errors.New("jobstore: put workbench layout: negative version")
	}
	if bodyJSON == "" {
		return WorkbenchLayout{}, false, errors.New("jobstore: put workbench layout: empty body")
	}
	if updatedAt <= 0 {
		return WorkbenchLayout{}, false, errors.New("jobstore: put workbench layout: invalid timestamp")
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return WorkbenchLayout{}, false, fmt.Errorf("jobstore: begin workbench layout: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	current := WorkbenchLayout{CallerID: callerID, Version: 0, BodyJSON: "{}"}
	err = tx.QueryRow(`SELECT caller_id, version, body_json, updated_at
  FROM workbench_layouts WHERE caller_id=?`, callerID).Scan(
		&current.CallerID, &current.Version, &current.BodyJSON, &current.UpdatedAt,
	)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		// Missing is the protocol's version-0 layout.
	case err != nil:
		return WorkbenchLayout{}, false, fmt.Errorf("jobstore: read current workbench layout %q: %w", callerID, err)
	}
	if current.Version != expectedVersion {
		return current, false, nil
	}

	next := WorkbenchLayout{
		CallerID: callerID, Version: current.Version + 1, BodyJSON: bodyJSON, UpdatedAt: updatedAt,
	}
	if _, err := tx.Exec(`INSERT INTO workbench_layouts (caller_id, version, body_json, updated_at)
  VALUES (?,?,?,?)
  ON CONFLICT(caller_id) DO UPDATE SET
    version=excluded.version, body_json=excluded.body_json, updated_at=excluded.updated_at`,
		next.CallerID, next.Version, next.BodyJSON, next.UpdatedAt,
	); err != nil {
		return WorkbenchLayout{}, false, fmt.Errorf("jobstore: save workbench layout %q: %w", callerID, err)
	}
	if err := tx.Commit(); err != nil {
		return WorkbenchLayout{}, false, fmt.Errorf("jobstore: commit workbench layout %q: %w", callerID, err)
	}
	return next, true, nil
}

// WorkbenchSnapshot is the fixed-query input to the workbench domain projector.
// Each slice is loaded in bulk; consumers must join it in memory rather than issue
// a query per thread/job.
type WorkbenchSnapshot struct {
	Jobs                []JobRecord
	PendingInteractions []InteractionRecord
	StalledJobIDs       map[string]bool
	Sessions            []AgentSession
	RelayDecisions      []PlanDecision
	BlockedPlans        []Plan
	OpenPlanDecisions   []PlanDecision
	DecisionPlans       []Plan
	Prefs               []WorkbenchThreadPref
	// AwaitingTurns holds, per managed session job in awaiting_input whose ended turn
	// carries the needs-reply marker, that turn (see ListMarkedAwaitingTurns).
	AwaitingTurns map[string]AwaitingTurn
	// threadKeys is the request's whole thread key list (see LoadWorkbenchPage): carried
	// with the shared parts so later pages of the same request slice it instead of
	// scanning the jobs table again.
	threadKeys []WorkbenchThreadKey
	// threadKeysFloor is the window floor the list was built for (0 = every thread).
	threadKeysFloor int64
}

// UpsertWorkbenchThreadPref replaces one caller/thread preference row.
func (s *Store) UpsertWorkbenchThreadPref(pref WorkbenchThreadPref) error {
	if pref.CallerID == "" {
		return errors.New("jobstore: workbench pref: empty caller id")
	}
	if pref.ThreadID == "" {
		return errors.New("jobstore: workbench pref: empty thread id")
	}
	if pref.ThreadID == workbenchCallerSeenBaselineThreadID {
		return errors.New("jobstore: workbench pref: reserved thread id")
	}
	pinned := 0
	if pref.Pinned {
		pinned = 1
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, err := s.db.Exec(`INSERT INTO workbench_thread_prefs
  (caller_id, thread_id, title, seen_at, pinned) VALUES (?,?,?,?,?)
  ON CONFLICT(caller_id, thread_id) DO UPDATE SET
    title=excluded.title, seen_at=excluded.seen_at, pinned=excluded.pinned`,
		pref.CallerID, pref.ThreadID, pref.Title, pref.SeenAt, pinned)
	if err != nil {
		return fmt.Errorf("jobstore: upsert workbench pref %q/%q: %w", pref.CallerID, pref.ThreadID, err)
	}
	return nil
}

// ListWorkbenchThreadPrefs returns every preference row for caller. The table's
// compound primary key keeps this bounded to that caller without a second index.
func (s *Store) ListWorkbenchThreadPrefs(callerID string) ([]WorkbenchThreadPref, error) {
	if callerID == "" {
		return nil, errors.New("jobstore: list workbench prefs: empty caller id")
	}
	rows, err := s.db.Query(`SELECT caller_id, thread_id, title, seen_at, pinned
  FROM workbench_thread_prefs WHERE caller_id=? AND thread_id<>? ORDER BY thread_id`, callerID, workbenchCallerSeenBaselineThreadID)
	if err != nil {
		return nil, fmt.Errorf("jobstore: list workbench prefs: %w", err)
	}
	defer rows.Close()
	out := make([]WorkbenchThreadPref, 0)
	for rows.Next() {
		var pref WorkbenchThreadPref
		var pinned int
		if err := rows.Scan(&pref.CallerID, &pref.ThreadID, &pref.Title, &pref.SeenAt, &pinned); err != nil {
			return nil, fmt.Errorf("jobstore: scan workbench pref: %w", err)
		}
		pref.Pinned = pinned != 0
		out = append(out, pref)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("jobstore: list workbench prefs rows: %w", err)
	}
	return out, nil
}

// GetWorkbenchThreadPref reads one caller/thread preference without creating it.
func (s *Store) GetWorkbenchThreadPref(callerID, threadID string) (WorkbenchThreadPref, bool, error) {
	if callerID == "" || threadID == "" {
		return WorkbenchThreadPref{}, false, errors.New("jobstore: get workbench pref: caller and thread are required")
	}
	var pref WorkbenchThreadPref
	var pinned int
	err := s.db.QueryRow(`SELECT caller_id, thread_id, title, seen_at, pinned
  FROM workbench_thread_prefs WHERE caller_id=? AND thread_id=?`, callerID, threadID).Scan(
		&pref.CallerID, &pref.ThreadID, &pref.Title, &pref.SeenAt, &pinned,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return WorkbenchThreadPref{}, false, nil
	}
	if err != nil {
		return WorkbenchThreadPref{}, false, fmt.Errorf("jobstore: get workbench pref: %w", err)
	}
	pref.Pinned = pinned != 0
	return pref, true, nil
}

// GetWorkbenchSeenBaseline reads the caller-wide F16 watermark without creating
// it. Event-side notification projection must not make a caller's first page view
// appear to have happened.
func (s *Store) GetWorkbenchSeenBaseline(callerID string) (int64, bool, error) {
	if callerID == "" {
		return 0, false, errors.New("jobstore: get workbench seen baseline: empty caller id")
	}
	var baseline int64
	err := s.db.QueryRow(`SELECT seen_at FROM workbench_thread_prefs
  WHERE caller_id=? AND thread_id=?`, callerID, workbenchCallerSeenBaselineThreadID).Scan(&baseline)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("jobstore: get workbench seen baseline: %w", err)
	}
	return baseline, true, nil
}

// GetOrCreateWorkbenchSeenBaseline returns the caller-wide seen watermark. The
// reserved prefs row keeps this state caller-local without adding a second table;
// it is filtered from ListWorkbenchThreadPrefs and cannot be written as a thread.
func (s *Store) GetOrCreateWorkbenchSeenBaseline(callerID string, observedAt int64) (int64, error) {
	return s.writeWorkbenchSeenBaseline(callerID, observedAt, false)
}

// SetWorkbenchSeenBaseline advances the caller-wide seen watermark. It is
// monotonic so a skewed clock or racing request cannot make old attention reappear.
func (s *Store) SetWorkbenchSeenBaseline(callerID string, observedAt int64) (int64, error) {
	return s.writeWorkbenchSeenBaseline(callerID, observedAt, true)
}

func (s *Store) writeWorkbenchSeenBaseline(callerID string, observedAt int64, advance bool) (int64, error) {
	if callerID == "" {
		return 0, errors.New("jobstore: workbench seen baseline: empty caller id")
	}
	if observedAt <= 0 {
		return 0, errors.New("jobstore: workbench seen baseline: invalid timestamp")
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return 0, fmt.Errorf("jobstore: begin workbench seen baseline: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	query := `INSERT INTO workbench_thread_prefs
  (caller_id, thread_id, title, seen_at, pinned) VALUES (?,?, '', ?,0)
  ON CONFLICT(caller_id, thread_id) DO NOTHING`
	if advance {
		query = `INSERT INTO workbench_thread_prefs
  (caller_id, thread_id, title, seen_at, pinned) VALUES (?,?, '', ?,0)
  ON CONFLICT(caller_id, thread_id) DO UPDATE SET
    seen_at=MAX(workbench_thread_prefs.seen_at, excluded.seen_at)`
	}
	if _, err := tx.Exec(query, callerID, workbenchCallerSeenBaselineThreadID, observedAt); err != nil {
		return 0, fmt.Errorf("jobstore: write workbench seen baseline: %w", err)
	}
	var baseline int64
	if err := tx.QueryRow(`SELECT seen_at FROM workbench_thread_prefs
  WHERE caller_id=? AND thread_id=?`, callerID, workbenchCallerSeenBaselineThreadID).Scan(&baseline); err != nil {
		return 0, fmt.Errorf("jobstore: read workbench seen baseline: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("jobstore: commit workbench seen baseline: %w", err)
	}
	return baseline, nil
}

// LoadWorkbenchSnapshot loads every W1 projection input with a fixed number of
// bulk queries. since is a unix-second activity watermark. A qualifying job with
// a session selects the entire session chain so its first title and turn count do
// not disappear when only the latest turn is recent.
func (s *Store) LoadWorkbenchSnapshot(callerID string, since int64, includeInternal bool) (WorkbenchSnapshot, error) {
	if since < 0 {
		return WorkbenchSnapshot{}, errors.New("jobstore: workbench snapshot: negative since")
	}
	jobs, err := s.listWorkbenchJobs(since, includeInternal)
	if err != nil {
		return WorkbenchSnapshot{}, err
	}
	sessions, err := s.listWorkbenchSessions(since)
	if err != nil {
		return WorkbenchSnapshot{}, err
	}
	snap, err := s.loadWorkbenchShared(callerID)
	if err != nil {
		return WorkbenchSnapshot{}, err
	}
	snap.Jobs, snap.Sessions = jobs, sessions
	return snap, nil
}

// loadWorkbenchShared loads the snapshot parts that do not depend on the thread window:
// pending interactions, stalled jobs, open decisions, blocked plans and the caller's prefs.
// Jobs and Sessions are left for the caller to fill.
func (s *Store) loadWorkbenchShared(callerID string) (WorkbenchSnapshot, error) {
	lap := newStepTimer()
	defer lap.logIfSlow("jobstore.workbench_shared_slow", workbenchPageSlow)
	pending, err := s.ListPendingInteractions()
	if err != nil {
		return WorkbenchSnapshot{}, err
	}
	lap.mark("pending")
	stalled, err := s.listWorkbenchStalledJobs()
	if err != nil {
		return WorkbenchSnapshot{}, err
	}
	lap.mark("stalled")
	// Keep the decision channel's existing lazy-expiry contract before selecting
	// OPEN relay/project decisions for the attention projection.
	if err := s.expireDueDecisions(); err != nil {
		return WorkbenchSnapshot{}, err
	}
	lap.mark("expire")
	relayDecisions, err := s.listWorkbenchDecisions(true)
	if err != nil {
		return WorkbenchSnapshot{}, err
	}
	lap.mark("relay_decisions")
	blockedPlans, err := s.listWorkbenchBlockedPlans()
	if err != nil {
		return WorkbenchSnapshot{}, err
	}
	lap.mark("blocked_plans")
	openPlanDecisions, err := s.listWorkbenchDecisions(false)
	if err != nil {
		return WorkbenchSnapshot{}, err
	}
	lap.mark("plan_decisions")
	decisionPlans, err := s.listWorkbenchDecisionPlans()
	if err != nil {
		return WorkbenchSnapshot{}, err
	}
	lap.mark("decision_plans")
	prefs, err := s.ListWorkbenchThreadPrefs(callerID)
	if err != nil {
		return WorkbenchSnapshot{}, err
	}
	lap.mark("prefs")
	awaiting, err := s.ListMarkedAwaitingTurns()
	if err != nil {
		return WorkbenchSnapshot{}, err
	}
	lap.mark("awaiting")
	return WorkbenchSnapshot{
		AwaitingTurns:       awaiting,
		PendingInteractions: pending,
		StalledJobIDs:       stalled,
		RelayDecisions:      relayDecisions,
		BlockedPlans:        blockedPlans,
		OpenPlanDecisions:   openPlanDecisions,
		DecisionPlans:       decisionPlans,
		Prefs:               prefs,
	}, nil
}

const workbenchNonTerminalSQL = `status NOT IN ('done','failed','cancelled','timeout','rejected')`
const workbenchVisibleSQL = `COALESCE(tags_json,'') NOT LIKE '%"` + TagSessionMessenger + `"%' AND COALESCE(tags_json,'') NOT LIKE '%"` + TagWorkSummarizer + `"%' AND COALESCE(tags_json,'') NOT LIKE '%"` + TagTrackerSync + `"%' AND COALESCE(tags_json,'') NOT LIKE '%"` + TagDelivery + `"%' AND COALESCE(tags_json,'') NOT LIKE '%"` + TagDeliveryCheck + `"%'`

// listWorkbenchJobs selects the job window. Web session-messenger delivery jobs and
// work-summarizer jobs are internal records and stay out unless includeInternal asks for them.
func (s *Store) listWorkbenchJobs(since int64, includeInternal bool) ([]JobRecord, error) {
	visible := workbenchVisibleSQL
	if includeInternal {
		visible = `1=1`
	}
	query := selectCols + ` WHERE
	` + visible + ` AND ((COALESCE(session_id,'') = '' AND (updated_at >= ? OR ` + workbenchNonTerminalSQL + `))
	OR
	(COALESCE(session_id,'') <> '' AND session_id IN (
	SELECT DISTINCT session_id FROM jobs
	WHERE COALESCE(session_id,'') <> '' AND ` + visible + ` AND (updated_at >= ? OR ` + workbenchNonTerminalSQL + `)
	)) )
  ORDER BY started_at ASC, id ASC`
	rows, err := s.db.Query(query, since, since)
	if err != nil {
		return nil, fmt.Errorf("jobstore: list workbench jobs: %w", err)
	}
	defer rows.Close()
	out := make([]JobRecord, 0)
	for rows.Next() {
		rec, err := scanJob(rows)
		if err != nil {
			return nil, fmt.Errorf("jobstore: scan workbench job: %w", err)
		}
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("jobstore: list workbench jobs rows: %w", err)
	}
	return out, nil
}

func (s *Store) listWorkbenchStalledJobs() (map[string]bool, error) {
	rows, err := s.db.Query(`SELECT DISTINCT e.job_id
  FROM job_events e JOIN jobs j ON j.id=e.job_id
  WHERE e.type='job.stalled' AND j.status='running'`)
	if err != nil {
		return nil, fmt.Errorf("jobstore: list workbench stalled jobs: %w", err)
	}
	defer rows.Close()
	out := make(map[string]bool)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("jobstore: scan workbench stalled job: %w", err)
		}
		out[id] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("jobstore: list workbench stalled rows: %w", err)
	}
	return out, nil
}

// workbenchSessionSelect is the relay-session select list with the waiting_reply state
// folded to idle when every open turn is already acknowledged.
func workbenchSessionSelect() string {
	return strings.Replace(selectSessionCols, "state,", `(CASE WHEN state='waiting_reply'
  AND EXISTS (SELECT 1 FROM plan_decisions d WHERE d.session_id=agent_sessions.session_id
    AND d.kind='relay' AND d.state='OPEN' AND COALESCE(d.acked_at,0)<>0)
  AND NOT EXISTS (SELECT 1 FROM plan_decisions d WHERE d.session_id=agent_sessions.session_id
    AND d.kind='relay' AND d.state='OPEN' AND COALESCE(d.acked_at,0)=0)
  THEN 'idle' ELSE state END),`, 1)
}

func (s *Store) listWorkbenchSessions(since int64) ([]AgentSession, error) {
	selectCols := workbenchSessionSelect()
	rows, err := s.db.Query(selectCols+`
  WHERE (last_seen_at >= ? OR state <> ?) AND `+internalSessionSQL+`
  ORDER BY started_at ASC, session_id ASC`, since, SessionEnded)
	if err != nil {
		return nil, fmt.Errorf("jobstore: list workbench sessions: %w", err)
	}
	defer rows.Close()
	out := make([]AgentSession, 0)
	for rows.Next() {
		session, err := scanSession(rows)
		if err != nil {
			return nil, fmt.Errorf("jobstore: scan workbench session: %w", err)
		}
		out = append(out, session)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("jobstore: list workbench session rows: %w", err)
	}
	return out, nil
}

func (s *Store) listWorkbenchDecisions(relay bool) ([]PlanDecision, error) {
	query := selectDecisionCols + ` WHERE state=?`
	args := []any{DecisionOpen}
	if relay {
		query += ` AND kind=? AND COALESCE(session_id,'')<>'' AND COALESCE(acked_at,0)=0`
		args = append(args, DecisionKindRelay)
	} else {
		query += ` AND COALESCE(kind,'')<>? AND COALESCE(plan_id,'')<>''`
		args = append(args, DecisionKindRelay)
	}
	query += ` ORDER BY asked_at ASC, rowid ASC`
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, fmt.Errorf("jobstore: list workbench decisions: %w", err)
	}
	defer rows.Close()
	out := make([]PlanDecision, 0)
	for rows.Next() {
		decision, err := scanDecision(rows)
		if err != nil {
			return nil, fmt.Errorf("jobstore: scan workbench decision: %w", err)
		}
		out = append(out, decision)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("jobstore: list workbench decision rows: %w", err)
	}
	return out, nil
}

func (s *Store) listWorkbenchBlockedPlans() ([]Plan, error) {
	rows, err := s.db.Query(selectPlanCols+` WHERE status=? ORDER BY updated_at ASC, rowid ASC`, PlanBlocked)
	if err != nil {
		return nil, fmt.Errorf("jobstore: list workbench blocked plans: %w", err)
	}
	defer rows.Close()
	out := make([]Plan, 0)
	for rows.Next() {
		plan, err := scanPlan(rows)
		if err != nil {
			return nil, fmt.Errorf("jobstore: scan workbench blocked plan: %w", err)
		}
		out = append(out, plan)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("jobstore: list workbench blocked plan rows: %w", err)
	}
	return out, nil
}

// listWorkbenchDecisionPlans returns the plans holding an open decision, oldest plan first.
// The order is by created_at, then insertion order (rowid): a plan id carries only a minute
// on the short shape, so ordering by it would not follow creation.
func (s *Store) listWorkbenchDecisionPlans() ([]Plan, error) {
	rows, err := s.db.Query(selectPlanCols + ` WHERE plan_id IN (
  SELECT DISTINCT plan_id FROM plan_decisions
  WHERE state='OPEN' AND COALESCE(kind,'')<>'relay' AND COALESCE(plan_id,'')<>''
) ORDER BY created_at ASC, rowid ASC`)
	if err != nil {
		return nil, fmt.Errorf("jobstore: list workbench decision plans: %w", err)
	}
	defer rows.Close()
	out := make([]Plan, 0)
	for rows.Next() {
		plan, err := scanPlan(rows)
		if err != nil {
			return nil, fmt.Errorf("jobstore: scan workbench decision plan: %w", err)
		}
		out = append(out, plan)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("jobstore: list workbench decision plan rows: %w", err)
	}
	return out, nil
}

// stepTimer records how long each named step of a multi-query load took, for a slow-load
// log line that says which query to look at.
type stepTimer struct {
	start, last time.Time
	steps       []any
}

func newStepTimer() *stepTimer {
	now := time.Now()
	return &stepTimer{start: now, last: now}
}

// mark closes the step that ran since the previous mark (or the start) under name.
func (t *stepTimer) mark(name string) {
	now := time.Now()
	t.steps = append(t.steps, name+"_ms", now.Sub(t.last).Milliseconds())
	t.last = now
}

// logIfSlow logs every step's time once the whole load took at least threshold.
func (t *stepTimer) logIfSlow(msg string, threshold time.Duration) {
	total := time.Since(t.start)
	if total < threshold {
		return
	}
	slog.Info(msg, append([]any{"total_ms", total.Milliseconds()}, t.steps...)...)
}
