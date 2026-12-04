package jobstore

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Plan status values. A plan is a lightweight grouping header; it does not
// advance jobs itself — except through the PLAN-03 chain advance, which only ever
// moves it to PlanDone (all items finished) or PlanBlocked (a chain job failed).
const (
	PlanIDMinLength = 9
	PlanOpen        = "open"
	PlanDone        = "done"
	PlanArchived    = "archived"
	// PlanBlocked is NOT terminal: a failed chain job parked the plan, and a human
	// releasing the item (set it ready/skipped) or `plan run|resume` puts it back to
	// PlanOpen and continues the chain.
	PlanBlocked = "blocked"
)

// Plan leader switch values (LEAD-02). `leader` is a STRING on the plan rather than a
// bool so the zero value (an old row, or a caller that never set it) is the safe
// default: `off`. The global leader block only carries the parameters
// (agent/delay/rounds) and the master switch, so a plan that wants rounds must opt in.
const (
	PlanLeaderOff = "off"
	PlanLeaderOn  = "on"
)

// ValidPlanLeader reports whether s is a value the leader switch accepts.
func ValidPlanLeader(s string) bool { return s == PlanLeaderOff || s == PlanLeaderOn }

// Plan notify switch values (gofer-3db4): does this plan's dispatches tell the
// supervising session when their job ends? A STRING like the leader switch, and for
// the same reason: the zero value of an old row (and of a PATCH that does not mention
// it) must mean `off`, so a plan never starts notifying because a caller left a bool
// untouched. The notification itself is opt-in per job; this switch is what makes
// "every job this plan dispatches" one decision instead of one per todo.
const (
	PlanNotifyOff = "off"
	PlanNotifyOn  = "on"
)

// ValidPlanNotify reports whether s is a value the notify switch accepts.
func ValidPlanNotify(s string) bool { return s == PlanNotifyOff || s == PlanNotifyOn }

// Plan complete_on values: when does a todo of the plan count as done? `job` (the
// default, and what an old row reads as) = when its job finishes; `merge` = when the
// job's deliverable has landed (a worktree todo waits for its merge).
const (
	PlanCompleteOnJob   = "job"
	PlanCompleteOnMerge = "merge"
)

// ValidPlanCompleteOn reports whether s is a value the complete_on field accepts.
func ValidPlanCompleteOn(s string) bool { return s == PlanCompleteOnJob || s == PlanCompleteOnMerge }

// Plan is the SQLite-persisted plan grouping header. It is neutral (no
// internal/job import) so job/http layers can drive it without an import cycle.
type Plan struct {
	PlanID      string
	Title       string
	Description string
	Status      string
	Owner       string
	Progress    int
	// ProjectKey is the project this plan's todos are dispatched INTO (PLAN-02 P2,
	// `plan create --project`). It is what makes "指派即派发" a one-liner: a todo
	// without its own project_key runs in the plan's. Empty = the plan names none, so
	// every todo must carry its own (and a dispatch without one is refused).
	ProjectKey string
	// SupervisorSessionID is the trusted source session bound to plan dispatches.
	SupervisorSessionID string
	// Paused holds the automatic chain advance (PLAN-03): a todo that finishes while
	// the plan is paused does NOT start its dependents.
	Paused bool
	// PausedReason and PausedUntil describe a watch period: why the plan is held and
	// when to look at it again (unix seconds, 0 = no deadline). Both are cleared when the
	// pause is released.
	PausedReason string
	PausedUntil  int64
	// BlockedTodo is the item a FAILED chain job parked the plan on ("" = not
	// blocked). Status is PlanBlocked while it is set.
	BlockedTodo string
	// Leader is this plan's leader-round switch (LEAD-02): PlanLeaderOn arms a round
	// when a member job of the plan finishes, PlanLeaderOff (the default) does not.
	// The global leader block stays the master switch; this one decides
	// WHICH plans the rounds run for.
	Leader string
	// Notify is this plan's end-notification switch (gofer-3db4): PlanNotifyOn makes
	// every job the plan DISPATCHES tell the plan's supervisor session that it ended
	// (through the session messenger). PlanNotifyOff (the default) leaves each job's own
	// --notify to decide. A plan with the switch on and no supervisor session notifies
	// nobody — there is no address — and `plan show` says so.
	Notify string
	// CompleteOn is when this plan's todos count as done: PlanCompleteOnJob (default) or
	// PlanCompleteOnMerge (a worktree todo waits for its delivery to land).
	CompleteOn string
	Tags       []string
	CreatedAt  int64
	UpdatedAt  int64
}

// MergeCompletion reports whether this plan completes a todo only once its delivery lands.
func (p Plan) MergeCompletion() bool { return p.CompleteOn == PlanCompleteOnMerge }

// NotifyOn reports whether this plan's dispatches notify their supervising session.
func (p Plan) NotifyOn() bool { return p.Notify == PlanNotifyOn }

const selectPlanCols = `SELECT plan_id, COALESCE(title,''), COALESCE(description,''),
  status, COALESCE(owner,''), COALESCE(progress,0), COALESCE(project_key,''),
  COALESCE(paused,0), COALESCE(blocked_todo,''), COALESCE(leader,'off'),
  COALESCE(tags_json,''), created_at, updated_at, COALESCE(supervisor_session_id,''),
  COALESCE(notify,'off'), COALESCE(complete_on,'job'),
  COALESCE(paused_reason,''), COALESCE(paused_until,0) FROM plans`

func scanPlan(sc rowScanner) (Plan, error) {
	var (
		p        Plan
		paused   int
		tagsJSON string
	)
	err := sc.Scan(&p.PlanID, &p.Title, &p.Description, &p.Status, &p.Owner,
		&p.Progress, &p.ProjectKey, &paused, &p.BlockedTodo, &p.Leader, &tagsJSON, &p.CreatedAt, &p.UpdatedAt, &p.SupervisorSessionID, &p.Notify, &p.CompleteOn, &p.PausedReason, &p.PausedUntil)
	if tagsJSON != "" {
		_ = json.Unmarshal([]byte(tagsJSON), &p.Tags)
	}
	if p.Tags == nil {
		p.Tags = []string{}
	}
	p.Paused = paused != 0
	if !ValidPlanNotify(p.Notify) {
		p.Notify = PlanNotifyOff
	}
	if !ValidPlanCompleteOn(p.CompleteOn) {
		p.CompleteOn = PlanCompleteOnJob
	}
	return p, err
}

// InsertPlan persists a new plan header. The caller must generate a non-empty id;
// jobstore stays job-import-free.
func (s *Store) InsertPlan(p Plan) error {
	defer s.emit(Change{Kind: ChangePlan})
	if p.PlanID == "" {
		return errors.New("jobstore: InsertPlan: empty plan id")
	}
	if p.Status == "" {
		p.Status = PlanOpen
	}
	paused := 0
	if p.Paused {
		paused = 1
	}
	// The switch defaults to off on the way in: a caller that never mentions the leader
	// round must not opt a plan into it by leaving a zero string behind.
	if !ValidPlanLeader(p.Leader) {
		p.Leader = PlanLeaderOff
	}
	// Same rule for the end-notification switch (gofer-3db4).
	if !ValidPlanNotify(p.Notify) {
		p.Notify = PlanNotifyOff
	}
	// An empty complete_on means the default; a non-empty invalid one is refused (the
	// entrances check first, this is the backstop).
	if p.CompleteOn == "" {
		p.CompleteOn = PlanCompleteOnJob
	}
	if !ValidPlanCompleteOn(p.CompleteOn) {
		return fmt.Errorf("jobstore: InsertPlan: invalid complete_on %q", p.CompleteOn)
	}
	p.Tags = NormalizePlanTags(p.Tags)
	tagsJSON, err := json.Marshal(p.Tags)
	if err != nil {
		return fmt.Errorf("jobstore: encode plan tags: %w", err)
	}
	const q = `INSERT INTO plans
	  (plan_id, title, description, status, owner, progress, project_key, paused, blocked_todo, leader, tags_json, created_at, updated_at, supervisor_session_id, notify, complete_on)
	  VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`
	s.writeMu.Lock()
	_, execErr := s.db.Exec(q, p.PlanID, p.Title, p.Description, p.Status, p.Owner,
		p.Progress, p.ProjectKey, paused, p.BlockedTodo, p.Leader, string(tagsJSON), p.CreatedAt, p.UpdatedAt, p.SupervisorSessionID, p.Notify, p.CompleteOn)
	s.writeMu.Unlock()
	if execErr != nil {
		return fmt.Errorf("jobstore: insert plan %q: %w", p.PlanID, execErr)
	}
	_ = s.SyncTextRefs("plan", p.PlanID, "title", p.Title)
	_ = s.SyncTextRefs("plan", p.PlanID, "description", p.Description)
	return nil
}

// SetPlanNotify flips the plan's end-notification switch (gofer-3db4): with it on,
// every job the plan dispatches tells the plan's supervisor session that it ended.
func (s *Store) SetPlanNotify(id, notify string) error {
	if !ValidPlanNotify(notify) {
		notify = PlanNotifyOff
	}
	s.writeMu.Lock()
	res, err := s.db.Exec(`UPDATE plans SET notify=?, updated_at=? WHERE plan_id=?`, notify, s.unixNow(), id)
	s.writeMu.Unlock()
	if err != nil {
		return fmt.Errorf("jobstore: set plan notify: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return sql.ErrNoRows
	}
	s.emit(Change{Kind: ChangePlan})
	return nil
}

// SetPlanCompleteOn sets when the plan's todos count as done (job | merge). An invalid
// value is an error (unlike the switches above, it changes behaviour, so it never
// falls back silently).
func (s *Store) SetPlanCompleteOn(id, completeOn string) error {
	if !ValidPlanCompleteOn(completeOn) {
		return fmt.Errorf("jobstore: invalid complete_on %q: must be job or merge", completeOn)
	}
	s.writeMu.Lock()
	res, err := s.db.Exec(`UPDATE plans SET complete_on=?, updated_at=? WHERE plan_id=?`, completeOn, s.unixNow(), id)
	s.writeMu.Unlock()
	if err != nil {
		return fmt.Errorf("jobstore: set plan complete_on: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return sql.ErrNoRows
	}
	s.emit(Change{Kind: ChangePlan})
	return nil
}

// SetPlanSupervisorSessionID explicitly binds or clears the plan's trusted
// supervising session. Omission is handled by callers as "preserve".
func (s *Store) SetPlanSupervisorSessionID(id, sessionID string) error {
	s.writeMu.Lock()
	res, err := s.db.Exec(`UPDATE plans SET supervisor_session_id=?, updated_at=? WHERE plan_id=?`, sessionID, s.unixNow(), id)
	s.writeMu.Unlock()
	if err != nil {
		return fmt.Errorf("jobstore: set plan supervisor session: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return sql.ErrNoRows
	}
	s.emit(Change{Kind: ChangePlan})
	return nil
}

// GetPlan returns the plan by id. ok is false with nil error when absent.
func (s *Store) GetPlan(id string) (Plan, bool, error) {
	p, err := scanPlan(s.db.QueryRow(selectPlanCols+" WHERE plan_id = ?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return Plan{}, false, nil
	}
	if err != nil {
		return Plan{}, false, fmt.Errorf("jobstore: get plan %q: %w", id, err)
	}
	return p, true, nil
}

// Plan page sizes (F-d): what a caller that names no limit gets, and the ceiling one
// page may ask for — a 10k-row request must not make the server build a 10k-row page
// (and the CLI's --all pages through instead).
const (
	PlanListDefaultLimit = 20
	PlanListMaxLimit     = 100
)

// NormalizePlanLimit turns a caller-supplied page size into the one the store uses:
// <=0 becomes PlanListDefaultLimit, anything above PlanListMaxLimit is clamped.
func NormalizePlanLimit(n int) int {
	switch {
	case n <= 0:
		return PlanListDefaultLimit
	case n > PlanListMaxLimit:
		return PlanListMaxLimit
	}
	return n
}

// PlanFilter selects and pages the plan list. The zero value means "every plan, newest
// first, one default-sized page".
type PlanFilter struct {
	// Status restricts to one plan status ("" = any).
	Status string
	// Statuses restricts to any of the named statuses (OR semantics).
	Statuses []string
	// ProjectKey restricts to plans created for that project ("" = any), exact match.
	ProjectKey string
	// Q matches the plan id by PREFIX or the title by SUBSTRING, case-insensitively
	// ("" = any). LIKE's own wildcards are literal here: a `%` in the query searches for
	// a percent sign, it does not match everything.
	Q string
	// Tags requires every named tag to be present (intersection semantics).
	Tags []string
	// SupervisorSessionID restricts to the plans bound to one supervising session
	// ("" = any). It backs `GET /v1/sessions/{sid}/focus`, which lists the plans
	// a session was supervising before its context was compacted.
	SupervisorSessionID string
	// Limit caps one page (see NormalizePlanLimit). Offset skips rows of the filtered,
	// newest-first list.
	Limit  int
	Offset int
}

// planWhere renders the filter's WHERE clause and args, shared by ListPlans and
// CountPlans so a page and its total can never disagree about what "matching" means.
func (f PlanFilter) planWhere() (string, []any) {
	var conds []string
	var args []any
	if f.Status != "" {
		conds = append(conds, "status = ?")
		args = append(args, f.Status)
	}
	if len(f.Statuses) > 0 {
		statuses := NormalizePlanTags(f.Statuses)
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(statuses)), ",")
		conds = append(conds, "status IN ("+placeholders+")")
		for _, status := range statuses {
			args = append(args, status)
		}
	}
	if f.ProjectKey != "" {
		conds = append(conds, "project_key = ?")
		args = append(args, f.ProjectKey)
	}
	if q := strings.TrimSpace(f.Q); q != "" {
		// SQLite's LIKE is already ASCII case-insensitive, so LOWER() is only needed to
		// keep the contract explicit (and true for a future non-SQLite store).
		esc := escapeLikePattern(strings.ToLower(q))
		conds = append(conds, `(LOWER(plan_id) LIKE ? ESCAPE '\' OR LOWER(COALESCE(title,'')) LIKE ? ESCAPE '\')`)
		args = append(args, esc+"%", "%"+esc+"%")
	}
	for _, tag := range NormalizePlanTags(f.Tags) {
		conds = append(conds, "tags_json LIKE ?")
		args = append(args, `%"`+tag+`"%`)
	}
	if sid := strings.TrimSpace(f.SupervisorSessionID); sid != "" {
		conds = append(conds, "supervisor_session_id = ?")
		args = append(args, sid)
	}
	if len(conds) == 0 {
		return "", nil
	}
	return " WHERE " + strings.Join(conds, " AND "), args
}

// NormalizePlanTags trims, drops empty values, and de-duplicates tags while
// preserving their first-seen order for stable API/CLI output.
func NormalizePlanTags(tags []string) []string {
	out := make([]string, 0, len(tags))
	seen := make(map[string]struct{}, len(tags))
	for _, raw := range tags {
		tag := strings.TrimSpace(raw)
		if tag == "" {
			continue
		}
		if _, ok := seen[tag]; ok {
			continue
		}
		seen[tag] = struct{}{}
		out = append(out, tag)
	}
	return out
}

// escapeLikePattern escapes the LIKE metacharacters in a user-supplied query so they
// match literally (paired with `ESCAPE '\'`).
func escapeLikePattern(s string) string {
	if !strings.ContainsAny(s, `\%_`) {
		return s
	}
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}

// ListPlans returns one page of plans matching f, newest first. The order is
// created_at DESC, rowid DESC — a total order, so consecutive pages neither repeat nor
// skip a row that shares a created_at with its neighbour.
func (s *Store) ListPlans(f PlanFilter) ([]Plan, error) {
	where, args := f.planWhere()
	query := selectPlanCols + where + " ORDER BY created_at DESC, rowid DESC LIMIT ? OFFSET ?"
	args = append(args, NormalizePlanLimit(f.Limit), max(f.Offset, 0))

	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, fmt.Errorf("jobstore: list plans: %w", err)
	}
	defer rows.Close()
	out := make([]Plan, 0)
	for rows.Next() {
		p, scanErr := scanPlan(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("jobstore: scan plan row: %w", scanErr)
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("jobstore: list plans rows: %w", err)
	}
	return out, nil
}

// CountPlans counts every plan matching f — the same conditions as ListPlans, without
// paging. It is the `total` a paging UI needs ("showing 1–20 of 57").
func (s *Store) CountPlans(f PlanFilter) (int, error) {
	where, args := f.planWhere()
	var n int
	if err := s.db.QueryRow("SELECT COUNT(*) FROM plans"+where, args...).Scan(&n); err != nil {
		return 0, fmt.Errorf("jobstore: count plans: %w", err)
	}
	return n, nil
}

// SetPlanStatus moves a plan to status and optionally updates progress.
// progress < 0 keeps the current progress value.
//
// Archiving a plan also ends its driver (plan_drivers, plan R4): the row is deleted in
// the SAME transaction, so an archived plan never keeps spending budget or comes back
// with a stale driver. Nothing else about the status is special-cased.
func (s *Store) SetPlanStatus(id, status string, progress int) error {
	defer s.emit(Change{Kind: ChangePlan})
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("jobstore: set plan %q status %s: begin: %w", id, status, err)
	}
	defer func() { _ = tx.Rollback() }()
	if progress < 0 {
		_, err = tx.Exec(`UPDATE plans SET status=?, updated_at=? WHERE plan_id=?`,
			status, s.unixNow(), id)
	} else {
		_, err = tx.Exec(`UPDATE plans SET status=?, progress=?, updated_at=? WHERE plan_id=?`,
			status, progress, s.unixNow(), id)
	}
	if err != nil {
		return fmt.Errorf("jobstore: set plan %q status %s: %w", id, status, err)
	}
	if status == PlanArchived {
		if _, err := tx.Exec(`DELETE FROM plan_drivers WHERE plan_id=?`, id); err != nil {
			return fmt.Errorf("jobstore: archive plan %q: delete driver: %w", id, err)
		}
		if _, err := tx.Exec(`DELETE FROM plan_driver_actions WHERE plan_id=?`, id); err != nil {
			return fmt.Errorf("jobstore: archive plan %q: delete driver actions: %w", id, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("jobstore: set plan %q status %s: commit: %w", id, status, err)
	}
	return nil
}

// SetPlanPaused holds or releases a plan's automatic chain advance (PLAN-03).
// progress is untouched.
func (s *Store) SetPlanPaused(id string, paused bool) error {
	defer s.emit(Change{Kind: ChangePlan})
	v := 0
	if paused {
		v = 1
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	// A release also drops the watch note, so a resumed plan never shows a stale reason.
	if _, err := s.db.Exec(`UPDATE plans SET paused=?, paused_reason=CASE WHEN ?=0 THEN '' ELSE paused_reason END,
  paused_until=CASE WHEN ?=0 THEN 0 ELSE paused_until END, updated_at=? WHERE plan_id=?`,
		v, v, v, s.unixNow(), id); err != nil {
		return fmt.Errorf("jobstore: set plan %q paused: %w", id, err)
	}
	return nil
}

// SetPlanWatch pauses a plan and records why and until when (unix seconds, 0 = no
// deadline); it replaces any earlier reason and deadline, so pausing again extends the
// watch. progress is untouched.
func (s *Store) SetPlanWatch(id, reason string, until int64) error {
	defer s.emit(Change{Kind: ChangePlan})
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if _, err := s.db.Exec(`UPDATE plans SET paused=1, paused_reason=?, paused_until=?, updated_at=? WHERE plan_id=?`,
		reason, until, s.unixNow(), id); err != nil {
		return fmt.Errorf("jobstore: set plan %q watch: %w", id, err)
	}
	return nil
}

// SetPlanLeader flips a plan's leader-round switch (LEAD-02). It touches nothing else:
// the switch is a human's decision about a plan, not a status change. The caller
// validates the value at its own boundary (jobstore stays value-permissive like the
// other plan setters).
func (s *Store) SetPlanLeader(id, leader string) error {
	defer s.emit(Change{Kind: ChangePlan})
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if _, err := s.db.Exec(
		`UPDATE plans SET leader = ?, updated_at = ? WHERE plan_id = ?`,
		leader, s.unixNow(), id); err != nil {
		return fmt.Errorf("jobstore: set plan leader %q: %w", id, err)
	}
	return nil
}

// UpdatePlanTags replaces tags when tags is non-nil and then removes any tags
// named in untag. It is additive-schema safe and leaves all other plan fields intact.
func (s *Store) UpdatePlanTags(id string, tags *[]string, untag []string) (Plan, bool, error) {
	defer s.emit(Change{Kind: ChangePlan})
	p, ok, err := s.GetPlan(id)
	if err != nil || !ok {
		return p, ok, err
	}
	current := append([]string(nil), p.Tags...)
	if tags != nil {
		current = NormalizePlanTags(*tags)
	}
	remove := make(map[string]struct{}, len(untag))
	for _, tag := range NormalizePlanTags(untag) {
		remove[tag] = struct{}{}
	}
	kept := current[:0]
	for _, tag := range current {
		if _, drop := remove[tag]; !drop {
			kept = append(kept, tag)
		}
	}
	current = NormalizePlanTags(kept)
	raw, err := json.Marshal(current)
	if err != nil {
		return Plan{}, false, fmt.Errorf("jobstore: encode plan tags: %w", err)
	}
	s.writeMu.Lock()
	_, err = s.db.Exec(`UPDATE plans SET tags_json=?, updated_at=? WHERE plan_id=?`, string(raw), s.unixNow(), id)
	s.writeMu.Unlock()
	if err != nil {
		return Plan{}, false, fmt.Errorf("jobstore: update plan %q tags: %w", id, err)
	}
	p.Tags = current
	p.UpdatedAt = s.unixNow()
	return p, true, nil
}

// SetPlanBlocked parks a plan on the item a failed chain job belongs to (PLAN-03):
// blocked_todo records WHICH item, and the status becomes PlanBlocked so the plan
// list and the web banner show it. The two move in ONE statement — a plan whose
// status says blocked but names no item would be unactionable.
func (s *Store) SetPlanBlocked(id, todoID string) error {
	defer s.emit(Change{Kind: ChangePlan})
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if _, err := s.db.Exec(
		`UPDATE plans SET status=?, blocked_todo=?, updated_at=? WHERE plan_id=?`,
		PlanBlocked, todoID, s.unixNow(), id,
	); err != nil {
		return fmt.Errorf("jobstore: set plan %q blocked on %q: %w", id, todoID, err)
	}
	return nil
}

// ClearPlanBlocked releases a plan from a block: blocked_todo is emptied and a
// PlanBlocked status returns to PlanOpen. Any OTHER status (done, archived — a human's
// own choice) is left alone, and a plan that is not blocked is unchanged apart from
// updated_at. Idempotent: the unblock paths all call it unconditionally.
func (s *Store) ClearPlanBlocked(id string) error {
	defer s.emit(Change{Kind: ChangePlan})
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if _, err := s.db.Exec(
		`UPDATE plans SET blocked_todo='',
		   status=CASE WHEN status=? THEN ? ELSE status END, updated_at=?
		 WHERE plan_id=?`,
		PlanBlocked, PlanOpen, s.unixNow(), id,
	); err != nil {
		return fmt.Errorf("jobstore: clear plan %q blocked: %w", id, err)
	}
	return nil
}

// AttachJobToPlan binds an existing job to a plan by setting jobs.plan_id. It
// returns false with nil error when the job id is unknown.
func (s *Store) AttachJobToPlan(jobID, planID string) (bool, error) {
	defer s.emit(Change{Kind: ChangePlan})
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	res, err := s.db.Exec(`UPDATE jobs SET plan_id = ? WHERE id = ?`, planID, jobID)
	if err != nil {
		return false, fmt.Errorf("jobstore: attach job %q to plan %q: %w", jobID, planID, err)
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// TouchPlan bumps a plan's updated_at after membership/progress changes.
func (s *Store) TouchPlan(id string) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if _, err := s.db.Exec(`UPDATE plans SET updated_at=? WHERE plan_id=?`, s.unixNow(), id); err != nil {
		return fmt.Errorf("jobstore: touch plan %q: %w", id, err)
	}
	return nil
}

// PlanCounts is the query-time live roll-up of a plan's jobs by status bucket.
type PlanCounts struct {
	Total   int `json:"total"`
	Queued  int `json:"queued"`
	Running int `json:"running"`
	Done    int `json:"done"`
	Failed  int `json:"failed"`
}

// PlanTodoCounts is the query-time roll-up of a plan's todos by lifecycle status.
type PlanTodoCounts struct {
	Total   int `json:"total"`
	Pending int `json:"pending"`
	Doing   int `json:"doing"`
	Done    int `json:"done"`
	Skipped int `json:"skipped"`
	// Revision counts the items sent back and replaced (reject-todo). They are history, not
	// work: they are left out of Total so a plan's progress is not held below 100% by them.
	Revision int `json:"revision,omitempty"`
}

// add counts n todos of status st (an unknown/legacy status counts as pending, and so
// does `ready` — a queued item is unfinished, and the P2 status adds no bucket the
// plan card would have to learn).
func (c *PlanTodoCounts) add(st string, n int) {
	if st == TodoRevision {
		c.Revision += n
		return
	}
	c.Total += n
	switch st {
	case TodoDoing:
		c.Doing += n
	case TodoDone:
		c.Done += n
	case TodoSkipped:
		c.Skipped += n
	default:
		c.Pending += n
	}
}

// CountTodos rolls up already-loaded todos (the plan detail has them in hand).
func CountTodos(todos []PlanTodo) PlanTodoCounts {
	var c PlanTodoCounts
	for _, t := range todos {
		c.add(t.Status, 1)
	}
	return c
}

// PlanCompletion.Basis values.
const (
	CompletionTodos = "todos"
	CompletionJobs  = "jobs"
	CompletionNone  = "none"
)

// PlanCompletion is a plan's single progress figure. Todos are the planned work
// items, so they win whenever a plan has any (done + skipped count as complete).
// Only a todo-less plan falls back to its jobs (succeeded / all): jobs include
// retries and failed attempts, which makes them a poor primary measure. Percent is
// nil when there is nothing to measure, so clients show "—" rather than 0%.
type PlanCompletion struct {
	Basis   string `json:"basis"`
	Done    int    `json:"done"`
	Total   int    `json:"total"`
	Percent *int   `json:"percent"`
}

// RollupPlanCompletion applies the PlanCompletion rule to a plan's job and todo
// roll-ups. It is the only place the rule lives; API, CLI and web consume it.
func RollupPlanCompletion(j PlanCounts, t PlanTodoCounts) PlanCompletion {
	c := PlanCompletion{Basis: CompletionNone}
	switch {
	case t.Total > 0:
		c.Basis, c.Done, c.Total = CompletionTodos, t.Done+t.Skipped, t.Total
	case j.Total > 0:
		c.Basis, c.Done, c.Total = CompletionJobs, j.Done, j.Total
	}
	if c.Total > 0 {
		p := (c.Done*100 + c.Total/2) / c.Total
		c.Percent = &p
	}
	return c
}

// todoCountsChunk bounds the IN (...) list per query, well under SQLite's
// host-parameter limit.
const todoCountsChunk = 500

// PlanTodoCountsByPlan rolls up todo statuses for many plans with one grouped
// query per chunk (the plan list must not issue a query per plan). Plans without
// todos are absent from the map, i.e. read as the zero PlanTodoCounts.
func (s *Store) PlanTodoCountsByPlan(planIDs []string) (map[string]PlanTodoCounts, error) {
	out := make(map[string]PlanTodoCounts, len(planIDs))
	for start := 0; start < len(planIDs); start += todoCountsChunk {
		chunk := planIDs[start:min(start+todoCountsChunk, len(planIDs))]
		args := make([]any, len(chunk))
		for i, id := range chunk {
			args[i] = id
		}
		query := `SELECT plan_id, status, COUNT(*) FROM plan_todos WHERE plan_id IN (` +
			strings.TrimSuffix(strings.Repeat("?,", len(chunk)), ",") + `) GROUP BY plan_id, status`
		if err := s.scanTodoCounts(query, args, out); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// scanTodoCounts runs one grouped (plan_id, status, count) query into out.
func (s *Store) scanTodoCounts(query string, args []any, out map[string]PlanTodoCounts) error {
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return fmt.Errorf("jobstore: plan todo counts: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			planID, status string
			n              int
		)
		if err := rows.Scan(&planID, &status, &n); err != nil {
			return fmt.Errorf("jobstore: scan plan todo counts: %w", err)
		}
		c := out[planID]
		c.add(status, n)
		out[planID] = c
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("jobstore: plan todo count rows: %w", err)
	}
	return nil
}

// PlanJobStatusCountsByPlan is the batched form of PlanJobStatusCounts: one grouped
// query per chunk for the jobs of many plans (the plan list must not issue a query
// per plan). Plans without jobs are absent from the map, i.e. read as no jobs.
func (s *Store) PlanJobStatusCountsByPlan(planIDs []string) (map[string]map[string]int, error) {
	out := make(map[string]map[string]int, len(planIDs))
	for start := 0; start < len(planIDs); start += todoCountsChunk {
		chunk := planIDs[start:min(start+todoCountsChunk, len(planIDs))]
		args := make([]any, len(chunk))
		for i, id := range chunk {
			args[i] = id
		}
		query := `SELECT plan_id, status, COUNT(*) FROM jobs WHERE plan_id IN (` +
			strings.TrimSuffix(strings.Repeat("?,", len(chunk)), ",") + `) GROUP BY plan_id, status`
		rows, err := s.db.Query(query, args...)
		if err != nil {
			return nil, fmt.Errorf("jobstore: plan job status counts: %w", err)
		}
		for rows.Next() {
			var (
				planID, status string
				n              int
			)
			if err := rows.Scan(&planID, &status, &n); err != nil {
				rows.Close()
				return nil, fmt.Errorf("jobstore: scan plan job status counts: %w", err)
			}
			if out[planID] == nil {
				out[planID] = make(map[string]int)
			}
			out[planID][status] = n
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, fmt.Errorf("jobstore: plan job status count rows: %w", err)
		}
		rows.Close()
	}
	return out, nil
}

// PlanJobStatusCounts returns a raw status->count map for jobs bound to planID.
// It uses a full GROUP BY query so counts are not affected by any job list limit.
func (s *Store) PlanJobStatusCounts(planID string) (map[string]int, error) {
	rows, err := s.db.Query(`SELECT status, COUNT(*) FROM jobs WHERE plan_id = ? GROUP BY status`, planID)
	if err != nil {
		return nil, fmt.Errorf("jobstore: plan job status counts %q: %w", planID, err)
	}
	defer rows.Close()

	out := make(map[string]int)
	for rows.Next() {
		var (
			status string
			n      int
		)
		if err := rows.Scan(&status, &n); err != nil {
			return nil, fmt.Errorf("jobstore: scan plan job status %q: %w", planID, err)
		}
		out[status] = n
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("jobstore: plan job status rows %q: %w", planID, err)
	}
	return out, nil
}

// RollupPlanCounts folds raw job statuses into the public five-bucket summary.
// Status strings stay hard-coded here so jobstore remains neutral and does not
// import internal/job.
func RollupPlanCounts(raw map[string]int) PlanCounts {
	var c PlanCounts
	for st, n := range raw {
		c.Total += n
		switch st {
		case "queued", "awaiting_approval", "paused_for_update":
			// gofer-9b1b: a job awaiting a human's approval has not started; for the
			// plan card it is still queued work. gofer-dzv3: so is a job an update
			// parked while it waits for idle — it starts by itself afterwards.
			c.Queued += n
		case "running", "pending_interaction":
			c.Running += n
		case "done":
			c.Done += n
		case "failed", "timeout", "cancelled":
			c.Failed += n
		}
	}
	return c
}

// PlanUsage is a plan's token/cost roll-up (PLAN-02 P2): what the jobs attached to it
// reported, in total and per agent. Jobs counts EVERY attached job — one that captured
// no usage still ran — while the sums only see the rows that reported numbers, exactly
// like UsageWindow (see usageStatsQuery for why the extraction is json_valid-guarded).
type PlanUsage struct {
	Jobs             int
	TotalTokens      int64
	CacheReadTokens  int64
	CacheWriteTokens int64
	CostUSD          float64
	// ByAgent is keyed by the REAL agent: a cli resume carrier (agent column `exec`
	// with a resume_agent) is attributed to that agent; a job with an empty agent is
	// keyed by "".
	ByAgent map[string]PlanUsageAgent
}

// PlanUsageAgent is UsageAgent plus the prompt-cache columns, which only the plan
// roll-up reports.
type PlanUsageAgent struct {
	UsageAgent
	CacheReadTokens  int64
	CacheWriteTokens int64
}

// planUsageQuery is usageStatsQuery scoped to ONE plan: the same columns, the same
// guards, so the plan card and the dashboard can never disagree about a job. The group
// key is the real agent: a cli resume carrier runs under the `exec` agent but carries
// the resumed agent in resume_agent, and its tokens belong to that agent.
const planUsageQuery = `SELECT CASE WHEN agent = 'exec' AND COALESCE(resume_agent,'') <> '' THEN resume_agent ELSE agent END AS real_agent, COUNT(*),
  COALESCE(SUM(CASE WHEN json_valid(usage_json) THEN json_extract(usage_json,'$.total_tokens') END),0),
  COALESCE(SUM(CASE WHEN json_valid(usage_json) THEN json_extract(usage_json,'$.input_tokens') END),0),
  COALESCE(SUM(CASE WHEN json_valid(usage_json) THEN json_extract(usage_json,'$.output_tokens') END),0),
  COALESCE(SUM(CASE WHEN json_valid(usage_json) THEN json_extract(usage_json,'$.cost_usd') END),0),
  COALESCE(SUM(CASE WHEN json_valid(usage_json) THEN json_extract(usage_json,'$.cache_read_tokens') END),0),
  COALESCE(SUM(CASE WHEN json_valid(usage_json) THEN json_extract(usage_json,'$.cache_write_tokens') END),0)
FROM jobs WHERE plan_id = ? GROUP BY real_agent`

// PlanUsage aggregates the usage its attached jobs reported, per agent and in total.
// A plan with no jobs (or none that reported usage) is the zero value — ByAgent is
// always non-nil so a caller can index it without a nil check.
func (s *Store) PlanUsage(planID string) (PlanUsage, error) {
	rows, err := s.db.Query(planUsageQuery, planID)
	if err != nil {
		return PlanUsage{}, fmt.Errorf("jobstore: plan usage %q: %w", planID, err)
	}
	defer func() { _ = rows.Close() }()

	out := PlanUsage{ByAgent: map[string]PlanUsageAgent{}}
	for rows.Next() {
		var (
			agent string
			a     PlanUsageAgent
		)
		if err := rows.Scan(&agent, &a.Jobs, &a.TotalTokens, &a.InputTokens, &a.OutputTokens, &a.CostUSD,
			&a.CacheReadTokens, &a.CacheWriteTokens); err != nil {
			return PlanUsage{}, fmt.Errorf("jobstore: scan plan usage row: %w", err)
		}
		out.ByAgent[agent] = a
		out.Jobs += a.Jobs
		out.TotalTokens += a.TotalTokens
		out.CacheReadTokens += a.CacheReadTokens
		out.CacheWriteTokens += a.CacheWriteTokens
		out.CostUSD += a.CostUSD
	}
	if err := rows.Err(); err != nil {
		return PlanUsage{}, fmt.Errorf("jobstore: plan usage rows %q: %w", planID, err)
	}
	return out, nil
}
