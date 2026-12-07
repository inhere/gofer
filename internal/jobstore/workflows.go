package jobstore

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// unixNow stamps updated_at on the workflow mutation paths (AdvanceCurrentStep /
// SetWorkflowStatus). updated_at is bookkeeping only — it does not gate推进幂等
// (that is the conditional UPDATE's RowsAffected) — so a direct clock read is
// fine; the job package owns the authoritative job timestamps.
func (s *Store) unixNow() int64 {
	if f := s.clock.Load(); f != nil {
		return (*f)().Unix()
	}
	return time.Now().Unix()
}

// SetClock overrides the clock unixNow reads (tests; nil restores the wall clock).
func (s *Store) SetClock(fn func() time.Time) {
	if fn == nil {
		s.clock.Store(nil)
		return
	}
	s.clock.Store(&fn)
}

// Workflow status values (工作流/job 链, design §5.1). A workflow starts running,
// then reaches one terminal state: done (every step done), failed (fail-fast: a
// step failed/timed out/was cancelled, or starting the next step errored) or
// cancelled (CancelWorkflow). Only a running workflow is advanced by the engine.
const (
	WorkflowRunning   = "running"
	WorkflowDone      = "done"
	WorkflowFailed    = "failed"
	WorkflowCancelled = "cancelled"
)

// Workflow is the SQLite-persisted projection of one job-chain header (design
// §5.1). Like JobRecord it is a neutral struct (no internal/job import) so the
// job package can drive it without forming an import cycle.
//
// CurrentStep is the 1-based active step (the step whose job is currently running
// or just finished). TotalSteps is len(spec.Steps). SpecJSON is the marshalled
// WorkflowSpec the engine rebuilds each step's JobRequest from. CallerID is
// inherited by every step-job (D8). Error holds the fail reason when Status=failed.
type Workflow struct {
	ID          string
	Title       string
	Status      string
	CurrentStep int
	TotalSteps  int
	SpecJSON    string
	ProjectKey  string
	CallerID    string
	Error       string
	CreatedAt   int64
	UpdatedAt   int64
	// StepAttempt is the 1-based attempt of the CURRENT step (P1, design §5.2).
	// First run == 1; a retry advances (current_step,step_attempt) from (cur,att) to
	// (cur,att+1). Together with CurrentStep it forms the二元组 AdvanceStep抢权 on
	// (旧库/v1 行 COALESCE→1). 推进到下一步时 step_attempt 重置为 1.
	StepAttempt int
	// NextStepAt is the退避到点时间 (unix seconds) before the current step's next
	// attempt may start (P1, design §5.2). 0 == immediate (no backoff pending). Set
	// by a retry transition; the sweeper/advance skip a workflow whose NextStepAt is
	// still in the future, then start the next attempt once it is due. 旧库行→0.
	NextStepAt int64
	// ParentWorkflowID is the父 workflow id when THIS workflow is a sub-workflow
	// started by a parent step (P3, design §5.2, D19). "" for a top-level workflow.
	// When non-empty, this workflow's terminal transition triggers the parent's
	// advanceWorkflow (the parent step's terminal == this sub-workflow's terminal).
	// 旧库/v1 行 COALESCE→"" (top-level), so向后兼容 (D23).
	ParentWorkflowID string
	// ParentStepIndex is the 1-based step index in the parent that started this
	// sub-workflow (P3, design §5.2). 0 for a top-level workflow. Together with
	// ParentWorkflowID it locates this sub-workflow as a parent step's child. 旧库行→0.
	ParentStepIndex int
	// RerunOf is the id of the workflow this one re-runs (S4, design §一·7). Empty for
	// an original submit; set when `wf rerun --failed / --from` trimmed the original
	// spec into a fresh workflow (the original is never modified). 旧库行→"".
	RerunOf string
	// Template is the workflow template this run was submitted from (`wf run --template`,
	// the web wizard, POST /v1/workflows {template}); "" for a spec submitted directly.
	// TemplateSource is where that template came from at submit time: builtin / global /
	// project ("" when Template is empty). 旧库行→"".
	Template       string
	TemplateSource string
}

// UpdateWorkflowSpec replaces the declarative spec while a workflow remains
// running. It is used for the explicit human pick decision; the change is
// conditional on the workflow id and does not alter its state machine pointer.
func (s *Store) UpdateWorkflowSpec(id, specJSON string) error {
	defer s.emit(Change{Kind: ChangeWorkflow})
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if _, err := s.db.Exec(`UPDATE workflows SET spec_json = ?, updated_at = ? WHERE id = ?`, specJSON, s.unixNow(), id); err != nil {
		return fmt.Errorf("jobstore: update workflow %q spec: %w", id, err)
	}
	return nil
}

// selectWorkflowCols is the shared projection. COALESCE guards the nullable
// title/caller_id/error so a NULL scans into "" instead of failing the scan. The
// P1 step_attempt/next_step_at columns COALESCE旧库行 into the v1-equivalent zero
// value (attempt 1, no pending backoff) so a pre-existing workflow scans cleanly.
// The P3 parent_workflow_id/parent_step_index columns COALESCE旧库/top-level 行 into
// ""/0 (top-level, no parent), so向后兼容 (D23). rerun_of is the S4 rerun origin
// (旧库行 → "").
const selectWorkflowCols = `SELECT id, COALESCE(title,''), status, current_step,
  total_steps, spec_json, COALESCE(caller_id,''), COALESCE(error,''),
  created_at, updated_at,
  COALESCE(step_attempt,1), COALESCE(next_step_at,0),
  COALESCE(parent_workflow_id,''), COALESCE(parent_step_index,0),
  COALESCE(rerun_of,''), COALESCE(project_key,''),
  COALESCE(template,''), COALESCE(template_source,'') FROM workflows`

// scanWorkflow reads one row (in selectWorkflowCols order) into a Workflow.
func scanWorkflow(sc rowScanner) (Workflow, error) {
	var w Workflow
	err := sc.Scan(
		&w.ID, &w.Title, &w.Status, &w.CurrentStep,
		&w.TotalSteps, &w.SpecJSON, &w.CallerID, &w.Error,
		&w.CreatedAt, &w.UpdatedAt,
		&w.StepAttempt, &w.NextStepAt,
		&w.ParentWorkflowID, &w.ParentStepIndex,
		&w.RerunOf, &w.ProjectKey,
		&w.Template, &w.TemplateSource,
	)
	return w, err
}

// InsertWorkflow persists a new workflow header row. created_at/updated_at are
// taken from w as given (caller passes the current time so the store stays
// clock-free / testable). Writes go through s.writeMu like every other writer so
// SQLite never sees two concurrent writers.
func (s *Store) InsertWorkflow(w Workflow) error {
	defer s.emit(Change{Kind: ChangeWorkflow})
	if w.ID == "" {
		return errors.New("jobstore: InsertWorkflow: empty workflow id")
	}
	if w.Status == "" {
		w.Status = WorkflowRunning
	}
	if w.StepAttempt < 1 {
		w.StepAttempt = 1 // 默认首个 step 的 attempt=1（P1）
	}
	// parent_* are nil for a top-level workflow (so they scan back as ""/0 via the
	// selectWorkflowCols COALESCE); a sub-workflow stores its parent binding (P3).
	var parentWf any
	var parentStep any
	if w.ParentWorkflowID != "" {
		parentWf = w.ParentWorkflowID
		parentStep = w.ParentStepIndex
	}
	w.ProjectKey = workflowProjectKey(w.SpecJSON)
	const q = `INSERT INTO workflows
  (id, title, status, current_step, total_steps, spec_json, project_key, caller_id, error, created_at, updated_at, step_attempt, next_step_at, parent_workflow_id, parent_step_index, rerun_of, template, template_source)
  VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if _, err := s.db.Exec(q,
		w.ID, w.Title, w.Status, w.CurrentStep, w.TotalSteps,
		w.SpecJSON, w.ProjectKey, w.CallerID, w.Error, w.CreatedAt, w.UpdatedAt,
		w.StepAttempt, w.NextStepAt, parentWf, parentStep, rerunOf(w.RerunOf), rerunOf(w.Template), rerunOf(w.TemplateSource),
	); err != nil {
		return fmt.Errorf("jobstore: insert workflow %q: %w", w.ID, err)
	}
	return nil
}

// workflowProjectKey returns a single effective project for SQL filtering. A workflow with
// several distinct step projects is intentionally left empty so a restricted caller never
// sees it through a single-project index.
func workflowProjectKey(specJSON string) string {
	var raw struct {
		Project string `json:"project"`
		Steps   []struct {
			ProjectKey string `json:"project_key"`
		} `json:"steps"`
	}
	if json.Unmarshal([]byte(specJSON), &raw) != nil {
		return ""
	}
	projects := map[string]struct{}{}
	for _, step := range raw.Steps {
		project := step.ProjectKey
		if project == "" {
			project = raw.Project
		}
		if project == "" {
			return ""
		}
		projects[project] = struct{}{}
	}
	if raw.Project != "" {
		projects[raw.Project] = struct{}{}
	}
	if len(projects) != 1 {
		return ""
	}
	for project := range projects {
		return project
	}
	return ""
}

// rerunOf maps an empty rerun origin to NULL so a plain submit scans back as "".
func rerunOf(id string) any {
	if id == "" {
		return nil
	}
	return id
}

// GetWorkflow returns the workflow by id. The bool is false (nil error) when no
// such workflow exists, distinguishing "not found" from a real query error.
func (s *Store) GetWorkflow(id string) (Workflow, bool, error) {
	w, err := scanWorkflow(s.db.QueryRow(selectWorkflowCols+" WHERE id = ?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return Workflow{}, false, nil
	}
	if err != nil {
		return Workflow{}, false, fmt.Errorf("jobstore: get workflow %q: %w", id, err)
	}
	return w, true, nil
}

// ListWorkflows returns workflows, optionally filtered by status (exact match
// when non-empty), newest first (created_at desc, rowid desc as a stable
// tiebreaker — the id carries only a minute, so it can no longer break a tie),
// capped at limit (<= 0 => DefaultListLimit). It feeds both the
// list API and the sweeper's running-workflow scan (ListWorkflows("running", N)).
func (s *Store) ListWorkflows(status string, limit int) ([]Workflow, error) {
	query := selectWorkflowCols
	var args []any
	if status != "" {
		query += " WHERE status = ?"
		args = append(args, status)
	}
	query += " ORDER BY created_at DESC, rowid DESC"
	if limit <= 0 {
		limit = DefaultListLimit
	}
	query += " LIMIT ?"
	args = append(args, limit)

	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, fmt.Errorf("jobstore: list workflows: %w", err)
	}
	defer rows.Close()
	out := make([]Workflow, 0)
	for rows.Next() {
		w, scanErr := scanWorkflow(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("jobstore: scan workflow row: %w", scanErr)
		}
		out = append(out, w)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("jobstore: list workflows rows: %w", err)
	}
	return out, nil
}

// WorkflowListFilter narrows a workflow listing. Status is an exact match when non-empty.
// CallerID with RestrictCaller set keeps only that caller's rows — that is NOT the same as
// "every caller": an empty CallerID then matches only rows written without a caller (the
// caller-less pass-through and internal submits), which is what "a user sees its own"
// means for such a caller.
type WorkflowListFilter struct {
	Status         string
	CallerID       string
	RestrictCaller bool
	ProjectKeys    []string
	// Template keeps only the runs submitted from this template name (exact match).
	Template string
}

// workflowFilter builds the WHERE clause shared by ListWorkflowsPage's row query and its
// COUNT query. Both conditions are pushed into SQL so a page is cut AFTER the filters (the
// caller filter used to run in memory on a capped list, which could return a short,
// incomplete view). caller_id is COALESCE'd so a caller-less row compares as "".
func workflowFilter(f WorkflowListFilter) (string, []any) {
	var conds []string
	var args []any
	if f.Status != "" {
		conds = append(conds, "status = ?")
		args = append(args, f.Status)
	}
	if f.Template != "" {
		conds = append(conds, "template = ?")
		args = append(args, f.Template)
	}
	if f.RestrictCaller {
		conds = append(conds, "COALESCE(caller_id,'') = ?")
		args = append(args, f.CallerID)
	}
	if len(f.ProjectKeys) > 0 {
		placeholders := make([]string, len(f.ProjectKeys))
		for i, project := range f.ProjectKeys {
			placeholders[i] = "?"
			args = append(args, project)
		}
		conds = append(conds, "project_key IN ("+strings.Join(placeholders, ",")+")")
	}
	if len(conds) == 0 {
		return "", nil
	}
	return " WHERE " + strings.Join(conds, " AND "), args
}

// ListWorkflowsPage returns one page of workflows ordered like ListWorkflows (newest
// first) plus the total number of rows the same filter matches, so a pager can render
// "page x of y" without fetching every row: offset is how many rows to skip (negative
// => 0) and limit caps the page (<= 0 => DefaultListLimit). Total ignores limit/offset.
func (s *Store) ListWorkflowsPage(f WorkflowListFilter, limit, offset int) ([]Workflow, int, error) {
	where, args := workflowFilter(f)

	var total int
	if err := s.db.QueryRow("SELECT COUNT(*) FROM workflows"+where, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("jobstore: count workflows: %w", err)
	}

	if limit <= 0 {
		limit = DefaultListLimit
	}
	if offset < 0 {
		// A negative / non-numeric offset skips nothing (same tolerance as the job list).
		offset = 0
	}
	query := selectWorkflowCols + where + " ORDER BY created_at DESC, rowid DESC LIMIT ? OFFSET ?"
	rows, err := s.db.Query(query, append(append([]any{}, args...), limit, offset)...)
	if err != nil {
		return nil, 0, fmt.Errorf("jobstore: list workflow page: %w", err)
	}
	defer rows.Close()
	out := make([]Workflow, 0)
	for rows.Next() {
		w, scanErr := scanWorkflow(rows)
		if scanErr != nil {
			return nil, 0, fmt.Errorf("jobstore: scan workflow row: %w", scanErr)
		}
		out = append(out, w)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("jobstore: list workflow page rows: %w", err)
	}
	return out, total, nil
}

// TemplateRunStat summarises the runs of one workflow template: how many, and the newest.
// LastEndedAt is 0 while that newest run is still running.
type TemplateRunStat struct {
	Template      string
	Runs          int
	LastID        string
	LastStatus    string
	LastStartedAt int64
	LastEndedAt   int64
}

// WorkflowTemplateStats groups the workflows submitted from a template (template <> ”)
// by template name, applying f's visibility conditions (caller / project) so a run the
// caller cannot see is not counted. f.Template and f.Status are ignored. The newest run
// is by created_at, then insertion order (rowid: a short workflow id is minute-granular).
func (s *Store) WorkflowTemplateStats(f WorkflowListFilter) (map[string]TemplateRunStat, error) {
	f.Template, f.Status = "", ""
	where, args := workflowFilter(f)
	if where == "" {
		where = " WHERE template <> ''"
	} else {
		where += " AND template <> ''"
	}
	rows, err := s.db.Query(`SELECT template, cnt, id, status, created_at, updated_at FROM (
  SELECT template, id, status, created_at, updated_at,
    ROW_NUMBER() OVER (PARTITION BY template ORDER BY created_at DESC, rowid DESC) AS rn,
    COUNT(*) OVER (PARTITION BY template) AS cnt
  FROM workflows`+where+`) WHERE rn = 1`, args...)
	if err != nil {
		return nil, fmt.Errorf("jobstore: workflow template stats: %w", err)
	}
	defer rows.Close()
	out := map[string]TemplateRunStat{}
	for rows.Next() {
		var st TemplateRunStat
		var updated int64
		if err := rows.Scan(&st.Template, &st.Runs, &st.LastID, &st.LastStatus, &st.LastStartedAt, &updated); err != nil {
			return nil, fmt.Errorf("jobstore: scan workflow template stats: %w", err)
		}
		if st.LastStatus != WorkflowRunning {
			st.LastEndedAt = updated
		}
		out[st.Template] = st
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("jobstore: workflow template stats rows: %w", err)
	}
	return out, nil
}

// AdvanceStep is the推进幂等屏障 (SR303), upgraded for工作流 v2 retry (P1, plan
// ⭐节 2). It atomically moves a running workflow's (current_step, step_attempt)
// 二元组 from (fromStep,fromAtt) to (toStep,toAtt) via a conditional UPDATE, sets
// next_step_at (退避到点时间; 0=immediate), and returns true ONLY for the UPDATE
// that actually changed the row.
//
// The WHERE re-checks current_step==fromStep AND step_attempt==fromAtt AND
// status=='running', so any two concurrent/repeated callers (the finish hook + the
// sweeper firing for the SAME finished (step,attempt)) can never both win: the
// first moves the二元组 off (fromStep,fromAtt), the second affects 0 rows and
// returns false. Every v2 transition is the same symmetric抢权:
//   - 推进下一步: (cur,att) → (cur+1, 1),       nextStepAt=0
//   - 重试本步:   (cur,att) → (cur,   att+1),   nextStepAt=now+backoff
//   - 继续(跳过): (cur,att) → (cur+1, 1),       nextStepAt=0
//
// so the赢家唯一 invariant ("一个 (step,attempt) 的状态转移绝不执行两次") holds
// for推进/重试/继续 alike. Layered on the deterministic request_id (⭐节 1) this is
// the double-safeguard that no (step,attempt) ever starts two jobs. Runs under
// writeMu (every writer's in-process lock).
func (s *Store) AdvanceStep(id string, fromStep, fromAtt, toStep, toAtt int, nextStepAt int64) (bool, error) {
	defer s.emit(Change{Kind: ChangeWorkflow})
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	res, err := s.db.Exec(
		`UPDATE workflows SET current_step = ?, step_attempt = ?, next_step_at = ?, updated_at = ?
     WHERE id = ? AND current_step = ? AND step_attempt = ? AND status = ?`,
		toStep, toAtt, nextStepAt, s.unixNow(), id, fromStep, fromAtt, WorkflowRunning,
	)
	if err != nil {
		return false, fmt.Errorf("jobstore: advance workflow %q (%d,%d)->(%d,%d): %w", id, fromStep, fromAtt, toStep, toAtt, err)
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// FinishWorkflowStep is the terminal counterpart of AdvanceStep: it claims the
// (fromStep, fromAtt) generation of a RUNNING workflow and, in the same transaction,
// records the terminal event and flips the workflow to status (done/failed). The
// bool reports whether this caller won the claim.
//
// Doing the claim and the terminal flip in one step closes a window the two-write
// sequence (AdvanceStep to cur+1, then SetWorkflowStatus) left open: between those
// writes the workflow read as running at a step with no jobs yet, so a concurrent
// Advance started that next step (after a fail-fast), or saw the pointer past the
// last step and failed an otherwise successful workflow. Writing the event inside
// the transaction also keeps the terminal event visible no later than the status.
func (s *Store) FinishWorkflowStep(id string, fromStep, fromAtt, toStep int, status, errMsg string, evs ...WorkflowEvent) (bool, error) {
	defer s.emit(Change{Kind: ChangeWorkflow})
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return false, fmt.Errorf("jobstore: finish workflow %q: begin: %w", id, err)
	}
	defer func() { _ = tx.Rollback() }()
	var em any
	if errMsg != "" {
		em = errMsg
	}
	res, err := tx.Exec(
		`UPDATE workflows SET current_step = ?, step_attempt = 1, next_step_at = 0, status = ?, error = ?, updated_at = ?
     WHERE id = ? AND current_step = ? AND step_attempt = ? AND status = ?`,
		toStep, status, em, s.unixNow(), id, fromStep, fromAtt, WorkflowRunning,
	)
	if err != nil {
		return false, fmt.Errorf("jobstore: finish workflow %q (%d,%d) as %s: %w", id, fromStep, fromAtt, status, err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return false, nil
	}
	for _, ev := range evs { // in order: e.g. step.skipped, then workflow.terminal
		var detail any
		if ev.Detail != "" {
			detail = ev.Detail
		}
		if _, err := tx.Exec(`INSERT INTO workflow_events (workflow_id, type, detail_json, at) VALUES (?,?,?,?)`,
			id, ev.Type, detail, ev.At); err != nil {
			return false, fmt.Errorf("jobstore: finish workflow %q: insert %s event: %w", id, ev.Type, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("jobstore: finish workflow %q: commit: %w", id, err)
	}
	return true, nil
}

// AdvanceCurrentStep is the v1推进屏障, retained as a thin AdvanceStep wrapper for
// the existing direct-claim tests and any single-attempt推进 (the workflow engine
// itself now calls AdvanceStep with the explicit二元组). It moves current_step from
// `from` to `to` for attempt 1, leaving the attempt at 1 and no pending backoff —
// equivalent to the v1 single-value conditional UPDATE. New code should call
// AdvanceStep directly with the (step,attempt)二元组.
func (s *Store) AdvanceCurrentStep(id string, from, to int) (bool, error) {
	return s.AdvanceStep(id, from, 1, to, 1, 0)
}

// SetWorkflowStatus moves a workflow to a terminal/explicit status, recording an
// optional error message and stamping updated_at. Idempotent re-writes are
// harmless (same terminal status). Runs under writeMu.
func (s *Store) SetWorkflowStatus(id, status, errMsg string) error {
	defer s.emit(Change{Kind: ChangeWorkflow})
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	var em any
	if errMsg != "" {
		em = errMsg
	}
	if _, err := s.db.Exec(
		`UPDATE workflows SET status = ?, error = ?, updated_at = ? WHERE id = ?`,
		status, em, s.unixNow(), id,
	); err != nil {
		return fmt.Errorf("jobstore: set workflow %q status %s: %w", id, status, err)
	}
	return nil
}

// FindChildWorkflow returns the sub-workflow a parent step started, located by
// (parent_workflow_id, parent_step_index) (P3, D19). The bool is false (nil error)
// when no such child exists yet (the parent step has not started its sub-workflow,
// or the sub-workflow submit is still in flight). It is the parent advance's lookup
// for "is this workflow-type step terminal" = "is its child workflow terminal".
//
// Pairs with the deterministic child-workflow id (the submit path derives a stable
// id from parent+step), but this query is the authoritative locator: it tolerates a
// child created with a different id scheme and never relies on the parent knowing
// the exact id. Newest first by created_at, then insertion order (rowid): the id is
// minute-granular, so it cannot order two children of one second (a re-submit would
// only ever be an idempotent no-op via the deterministic id, so at most one row
// exists in practice).
func (s *Store) FindChildWorkflow(parentID string, parentStep int) (Workflow, bool, error) {
	w, err := scanWorkflow(s.db.QueryRow(
		selectWorkflowCols+" WHERE parent_workflow_id = ? AND parent_step_index = ? ORDER BY created_at DESC, rowid DESC LIMIT 1",
		parentID, parentStep,
	))
	if errors.Is(err, sql.ErrNoRows) {
		return Workflow{}, false, nil
	}
	if err != nil {
		return Workflow{}, false, fmt.Errorf("jobstore: find child workflow of %q step %d: %w", parentID, parentStep, err)
	}
	return w, true, nil
}

// ListWorkflowJobs returns every step-job of a workflow, ordered by step_index
// ascending (step 1 first), for the engine (find the current step's job) and the
// detail API (the step list). A workflow with no jobs yields an empty slice.
func (s *Store) ListWorkflowJobs(id string) ([]JobRecord, error) {
	rows, err := s.db.Query(selectCols+" WHERE workflow_id = ? ORDER BY step_index ASC, id ASC", id)
	if err != nil {
		return nil, fmt.Errorf("jobstore: list workflow jobs %q: %w", id, err)
	}
	defer rows.Close()
	out := make([]JobRecord, 0)
	for rows.Next() {
		rec, scanErr := scanJob(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("jobstore: scan workflow job row: %w", scanErr)
		}
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("jobstore: list workflow jobs %q rows: %w", id, err)
	}
	return out, nil
}
