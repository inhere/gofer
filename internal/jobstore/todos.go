package jobstore

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/util"
)

// Todo lifecycle statuses (Part C §C2, PLAN-02 P2). Done bool is kept in lockstep for
// back-compat: Done ⟺ Status == TodoDone (skipped is terminal but NOT done).
//
// TodoReady sits between pending and doing and is the DISPATCH trigger: a todo that
// is BOTH ready and assigned turns into a job on the spot (job.MaybeDispatchTodo).
// `pending` is the backlog — assigned or not, it never dispatches on its own.
const (
	TodoPending = "pending"
	TodoReady   = "ready"
	TodoDoing   = "doing"
	TodoDone    = "done"
	TodoSkipped = "skipped"
	// TodoRevision is the terminal state of an item a person sent back (reject-todo): its job
	// and note stay as the record, its work is taken over by new items, and it never counts
	// as done or skipped (a successor must not start on rejected work). It is written only by
	// ReviseTodo and never leaves.
	TodoRevision = "revision"
)

// ValidTodoStatus reports whether s is one of the todo lifecycle statuses.
func ValidTodoStatus(s string) bool {
	switch s {
	case TodoPending, TodoReady, TodoDoing, TodoDone, TodoSkipped, TodoRevision:
		return true
	}
	return false
}

// PlanTodo is a plan-orchestration todo item. JobID "" is a plain checklist item; a
// non-empty JobID binds it to one job run as metadata. Done is exposed as bool while
// storage stays the 0/1 INTEGER column used by SQLite; Status is the richer lifecycle
// (Part C §C2), StartedAt/DoneAt are stamped automatically on status transitions, Note
// is a short outcome/remark (overwritten, not a process log — that belongs to job
// logs).
//
// The PLAN-02 fields (Assignee … DispatchError) describe HOW and WHERE the item runs
// once it is dispatched: the assignee is the agent, ProjectKey overrides the plan's
// project, and Template/Vars/Verify/Review/Runner/Cwd/TimeoutSec are handed to Submit
// verbatim. DispatchError is the last FAILED attempt's message — a human reads it on
// the checklist instead of digging through a job that was never created; a successful
// dispatch clears it.
type PlanTodo struct {
	TodoID    string
	PlanID    string
	JobID     string
	Title     string
	Done      bool
	Status    string
	StartedAt int64
	DoneAt    int64
	Note      string
	Sort      int
	// Assignee is the agent key that runs this item ("" = nobody assigned yet, which
	// is why a ready item is not dispatched).
	Assignee string
	// ProjectKey is the project this item runs in, overriding the plan's own.
	ProjectKey string
	// Template is the task book the job's prompt is rendered from ("" = the default
	// plan/todo prompt), Vars its {{variable}} values.
	Template string
	Vars     map[string]string
	// Verify is the argv run after the agent finishes (SUP-01 B), Review asks for a
	// human verdict (GATE-01 S3), Runner/Cwd/TimeoutSec are the job's execution knobs.
	Verify     []string
	Review     bool
	Runner     string
	Cwd        string
	TimeoutSec int
	// DispatchError is why the last dispatch attempt produced no job.
	DispatchError string
	// After lists the plan-todo ids this item WAITS for (PLAN-03): the chain starts
	// it only once every one of them is done or skipped. Empty = a root item, which
	// nothing starts automatically — `plan run` (or a human setting it ready) does.
	After []string
	// Auto allows the chain to start this item automatically once its dependencies
	// are satisfied (default true). False parks it until a human moves it.
	Auto bool
	// Cmd is the argv an `exec` item runs (PLAN-03). Ignored for any other assignee,
	// and required for exec — the dispatcher refuses an exec item without one.
	Cmd []string
	// ContinueFrom names the todo whose agent session this item continues ("接着上一项的
	// 会话做"): the item's job is a resume of that item's session instead of a fresh one.
	// "" = an ordinary item. It is written through TodoPatch / InsertTodo, which ALSO
	// keep the target in After and validate the reference (same plan, not itself, no
	// cycle); a missing target (the predecessor was deleted) is tolerated by design and
	// simply means "nothing to continue from" at dispatch time.
	ContinueFrom string
	// ContinuedBy names the successor todo that has taken this item's session (the
	// continuation slot). One predecessor can only be continued once, so the slot is
	// claimed atomically by ClaimTodoContinuation and given back by
	// ReleaseTodoContinuation — never through a patch.
	ContinuedBy string
	// ContinueNote is why the LAST dispatch of this item did not continue its
	// predecessor's session ("" = it did, or the item never asked to). It is owned by
	// SetTodoContinueNote and is deliberately separate from the outcome Note and the
	// DispatchError.
	ContinueNote string
	// Model is the model the dispatched job asks for (N1 §B); "" = the agent's own
	// default. Handed to Submit verbatim as JobRequest.Model.
	Model string
	// Budget is the spend ceiling of the dispatched job (N2 §B); nil = unlimited. Handed
	// to Submit verbatim as JobRequest.Budget.
	Budget *config.Budget
	// Acceptance is the item's acceptance criteria (free text, usually a markdown
	// list). Copied to JobRequest.Acceptance on dispatch, where Submit appends it to an
	// agent's prompt and the review panel shows it next to the report.
	Acceptance  string
	CheckPrompt string
	// CheckPromptSource is "explicit" or "prompt_block" ("" = explicit); copied with CheckPrompt.
	CheckPromptSource string
	// PrimeKeywords are the subsystems / languages / modules this item's job is about
	// (gofer-11tz). Copied to JobRequest.PrimeKeywords on dispatch, where they select
	// and rank the tracker-prime material the job's agent receives.
	PrimeKeywords []string
	// Scope are path globs (relative to the repository root of the job's cwd) the
	// item's job is expected to change (gofer-3nxa.3). Copied to JobRequest.Scope; the
	// review marks changed files outside them.
	Scope    []string
	ReadDirs []string
	// AuthorCaller is the CEILING OWNER of the item: the caller that CREATED it. A
	// dispatch of this item carries it next to the dispatcher's own owner, so an item
	// authored by a restricted caller stays bounded even when somebody else starts it
	// (design 2026-10-18, 上限所有者). Empty = an item of unknown origin (imports and
	// rows written before the column).
	AuthorCaller string
	// Revises is the todo this item replaces after a person sent it back (reject-todo),
	// ReviseReason the reason given; both "" for an ordinary item. Written only by ReviseTodo.
	Revises      string
	ReviseReason string
	CreatedAt    int64
	UpdatedAt    int64
}

// TodoPatch is the set of dispatch fields an update may change (PLAN-02 P2). It is
// shared by every write path — the HTTP PATCH body decodes into it, the CLI and MCP
// fill it, and the store applies it — so the three surfaces cannot drift.
//
// A nil pointer/slice/map means "keep the current value"; a non-nil EMPTY value clears
// it (that is how a runner is taken back or a verify step removed). Status, Note and
// AppendNote are NOT part of it: they move through UpdateTodoStatus/AppendTodoNote,
// which own the lifecycle timestamps.
type TodoPatch struct {
	Assignee   *string           `json:"assignee,omitempty"`
	ProjectKey *string           `json:"project,omitempty"`
	Template   *string           `json:"template,omitempty"`
	Vars       map[string]string `json:"vars,omitempty"`
	Verify     []string          `json:"verify,omitempty"`
	Review     *bool             `json:"review,omitempty"`
	Runner     *string           `json:"runner,omitempty"`
	Cwd        *string           `json:"cwd,omitempty"`
	TimeoutSec *int              `json:"timeout_sec,omitempty"`
	// PLAN-03 chain fields: After sets the dependencies (a non-nil empty list clears
	// them), Auto the auto-advance switch, Cmd the argv of an exec item.
	After *[]string `json:"after,omitempty"`
	Auto  *bool     `json:"auto,omitempty"`
	Cmd   *[]string `json:"cmd,omitempty"`
	// Model is the model the item's job runs with (N1 §B); a non-nil empty string
	// clears it.
	Model *string `json:"model,omitempty"`
	// Budget is the job's spend ceiling (N2 §B); a non-nil all-zero value clears it.
	Budget *config.Budget `json:"budget,omitempty"`
	// Acceptance is the item's acceptance criteria; a non-nil empty string clears it.
	Acceptance  *string `json:"acceptance,omitempty"`
	CheckPrompt *string `json:"check_prompt,omitempty"`
	// CheckPromptSource is the source tag of CheckPrompt ("explicit" | "prompt_block").
	CheckPromptSource *string `json:"check_prompt_source,omitempty"`
	// Scope is the item's declared change scope (path globs); a non-nil empty list
	// clears it.
	Scope *[]string `json:"scope,omitempty"`
	// PrimeKeywords are the task keywords of the item's job (gofer-11tz); a non-nil empty
	// list clears them.
	PrimeKeywords *[]string `json:"prime_keywords,omitempty"`
	ReadDirs      *[]string `json:"read_dirs,omitempty"`
	// ContinueFrom names the todo whose session this item continues; a non-nil empty
	// string clears it. Setting it also adds the target to After (never duplicated),
	// clearing it leaves After alone; both are resolved by the store.
	ContinueFrom *string `json:"continue_from,omitempty"`
}

// Empty reports whether the patch would change nothing (the HTTP layer uses it to tell
// an empty update body from a real one).
func (p TodoPatch) Empty() bool {
	return p.Assignee == nil && p.ProjectKey == nil && p.Template == nil && p.Vars == nil &&
		p.Verify == nil && p.Review == nil && p.Runner == nil && p.Cwd == nil && p.TimeoutSec == nil &&
		p.After == nil && p.Auto == nil && p.Cmd == nil && p.Model == nil && p.Budget == nil &&
		p.Acceptance == nil && p.CheckPrompt == nil && p.CheckPromptSource == nil && p.Scope == nil && p.PrimeKeywords == nil && p.ReadDirs == nil && p.ContinueFrom == nil
}

const selectTodoCols = `SELECT todo_id, plan_id, COALESCE(job_id,''),
  COALESCE(title,''), COALESCE(done,0), COALESCE(status,''),
  COALESCE(started_at,0), COALESCE(done_at,0), COALESCE(note,''),
  COALESCE(sort,0), COALESCE(assignee,''), COALESCE(project_key,''),
  COALESCE(template,''), COALESCE(vars_json,''), COALESCE(verify_json,''),
  COALESCE(review,0), COALESCE(runner,''), COALESCE(cwd,''),
  COALESCE(timeout_sec,0), COALESCE(dispatch_error,''),
  created_at, updated_at,
  COALESCE(after_json,''), COALESCE(auto,1), COALESCE(cmd_json,''), COALESCE(model,''), COALESCE(budget_json,''),
  COALESCE(acceptance,''), COALESCE(check_prompt,''), COALESCE(check_prompt_source,''), COALESCE(scope_json,''), COALESCE(prime_keywords_json,''), COALESCE(read_dirs_json,''),
  COALESCE(continue_from,''), COALESCE(continued_by,''), COALESCE(continue_note,''),
  COALESCE(author_caller,''), COALESCE(revises,''), COALESCE(revise_reason,'')
  FROM plan_todos`

func scanTodo(sc rowScanner) (PlanTodo, error) {
	var (
		t                         PlanTodo
		done, review, auto        int
		varsJSON, verif           string
		afterJSON, cmdJSON        string
		budgetJSON                string
		scopeJSON                 string
		primeKwJSON, readDirsJSON string
	)
	err := sc.Scan(&t.TodoID, &t.PlanID, &t.JobID, &t.Title, &done, &t.Status,
		&t.StartedAt, &t.DoneAt, &t.Note, &t.Sort, &t.Assignee, &t.ProjectKey,
		&t.Template, &varsJSON, &verif, &review, &t.Runner, &t.Cwd,
		&t.TimeoutSec, &t.DispatchError, &t.CreatedAt, &t.UpdatedAt,
		&afterJSON, &auto, &cmdJSON, &t.Model, &budgetJSON,
		&t.Acceptance, &t.CheckPrompt, &t.CheckPromptSource, &scopeJSON, &primeKwJSON, &readDirsJSON,
		&t.ContinueFrom, &t.ContinuedBy, &t.ContinueNote, &t.AuthorCaller, &t.Revises, &t.ReviseReason)
	if err != nil {
		return PlanTodo{}, err
	}
	t.Done = done != 0
	t.Review = review != 0
	// `auto` defaults to 1 in the schema and in COALESCE, so a row that predates the
	// column reads as "the chain may start this item" — the pre-PLAN-03 behaviour.
	t.Auto = auto != 0
	if t.Vars, err = decodeTodoVars(varsJSON); err != nil {
		return PlanTodo{}, err
	}
	if t.Verify, err = decodeTodoList(verif); err != nil {
		return PlanTodo{}, err
	}
	if t.After, err = decodeTodoList(afterJSON); err != nil {
		return PlanTodo{}, err
	}
	if t.Cmd, err = decodeTodoList(cmdJSON); err != nil {
		return PlanTodo{}, err
	}
	if t.Scope, err = decodeTodoList(scopeJSON); err != nil {
		return PlanTodo{}, err
	}
	if t.PrimeKeywords, err = decodeTodoList(primeKwJSON); err != nil {
		return PlanTodo{}, err
	}
	if t.ReadDirs, err = decodeTodoList(readDirsJSON); err != nil {
		return PlanTodo{}, err
	}
	if budgetJSON != "" {
		var b config.Budget
		if err := json.Unmarshal([]byte(budgetJSON), &b); err != nil {
			return PlanTodo{}, fmt.Errorf("jobstore: decode todo budget: %w", err)
		}
		t.Budget = b.Normalize()
	}
	if t.Status == "" {
		// Rows written before the lifecycle columns (or by an old binary racing the
		// migration backfill) surface a status derived from done.
		if t.Done {
			t.Status = TodoDone
		} else {
			t.Status = TodoPending
		}
	}
	return t, nil
}

// decodeTodoVars / decodeTodoVerify read the JSON columns back: an empty column (or an
// empty object/array) is "nothing set" — nil, not an empty non-nil value — so a row
// written by any version reads the same way.
func decodeTodoVars(raw string) (map[string]string, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	var out map[string]string
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil, fmt.Errorf("vars_json: %w", err)
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

// decodeTodoList reads a JSON []string column back (verify_json, after_json and
// cmd_json share the shape): an empty column (or an empty array) is "nothing set" —
// nil, not an empty non-nil slice — so a row written by any version reads the same way.
func decodeTodoList(raw string) ([]string, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	var out []string
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil, fmt.Errorf("json list: %w", err)
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

// encodeTodoJSON marshals a vars/verify value for storage; a nil or empty value is
// stored as NULL so "not set" stays distinguishable from "set to empty".
func encodeTodoJSON(v any) (any, error) {
	switch t := v.(type) {
	case map[string]string:
		if len(t) == 0 {
			return nil, nil
		}
	case []string:
		if len(t) == 0 {
			return nil, nil
		}
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return string(b), nil
}

// InsertTodo persists a new todo. The caller must generate a non-empty todo id.
// A blank JobID is stored as NULL and scans back as "" via COALESCE.
//
// ContinueFrom is validated and stored (and adds the implied `after` dependency);
// ContinuedBy / ContinueNote are NOT inserted — the continuation slot and the reason a
// dispatch did not continue belong to ClaimTodoContinuation / SetTodoContinueNote.
func (s *Store) InsertTodo(t PlanTodo) error {
	defer s.emit(Change{Kind: ChangePlan})
	if t.TodoID == "" {
		return errors.New("jobstore: InsertTodo: empty todo id")
	}
	if t.PlanID == "" {
		return errors.New("jobstore: InsertTodo: empty plan id")
	}
	var jobID any
	if t.JobID != "" {
		jobID = t.JobID
	}
	status := t.Status
	if status == "" {
		if t.Done {
			status = TodoDone
		} else {
			status = TodoPending
		}
	}
	if !ValidTodoStatus(status) {
		return fmt.Errorf("jobstore: InsertTodo: invalid status %q", status)
	}
	// continue_from is the one chain field that carries a rule: it names a todo of the
	// SAME plan (never itself, never a cycle) and implies the dependency on it, so the
	// item cannot be dispatched before the predecessor it continues is finished.
	if t.ContinueFrom != "" {
		if err := s.checkTodoContinueFrom(t.TodoID, t.PlanID, t.ContinueFrom); err != nil {
			return fmt.Errorf("jobstore: insert todo %q: %w", t.TodoID, err)
		}
		t.After = withTodoDependency(t.After, t.ContinueFrom)
	}
	done, review := 0, 0
	if status == TodoDone {
		done = 1
	}
	if t.Review {
		review = 1
	}
	varsVal, err := encodeTodoJSON(t.Vars)
	if err != nil {
		return fmt.Errorf("jobstore: insert todo %q: vars: %w", t.TodoID, err)
	}
	verifyVal, err := encodeTodoJSON(t.Verify)
	if err != nil {
		return fmt.Errorf("jobstore: insert todo %q: verify: %w", t.TodoID, err)
	}
	afterVal, err := encodeTodoJSON(t.After)
	if err != nil {
		return fmt.Errorf("jobstore: insert todo %q: after: %w", t.TodoID, err)
	}
	budgetVal, err := encodeTodoBudget(t.Budget)
	if err != nil {
		return err
	}
	cmdVal, err := encodeTodoJSON(t.Cmd)
	if err != nil {
		return fmt.Errorf("jobstore: insert todo %q: cmd: %w", t.TodoID, err)
	}
	scopeVal, err := encodeTodoJSON(t.Scope)
	if err != nil {
		return fmt.Errorf("jobstore: insert todo %q: scope: %w", t.TodoID, err)
	}
	primeKwVal, err := encodeTodoJSON(t.PrimeKeywords)
	if err != nil {
		return fmt.Errorf("jobstore: insert todo %q: prime_keywords: %w", t.TodoID, err)
	}
	readDirsVal, err := encodeTodoJSON(t.ReadDirs)
	if err != nil {
		return fmt.Errorf("jobstore: insert todo %q: read_dirs: %w", t.TodoID, err)
	}
	// The auto flag is written explicitly (never left to the column default) so a todo
	// created with Auto=false is not silently re-armed by the schema's DEFAULT 1.
	auto := 0
	if t.Auto {
		auto = 1
	}
	const q = `INSERT INTO plan_todos
  (todo_id, plan_id, job_id, title, done, status, started_at, done_at, note, sort,
   assignee, project_key, template, vars_json, verify_json, review, runner, cwd,
   timeout_sec, dispatch_error, after_json, auto, cmd_json, model, budget_json, acceptance, check_prompt, check_prompt_source, scope_json, prime_keywords_json, read_dirs_json, continue_from, author_caller, created_at, updated_at)
  VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`
	s.writeMu.Lock()
	_, execErr := s.db.Exec(q, t.TodoID, t.PlanID, jobID, t.Title, done, status,
		t.StartedAt, t.DoneAt, t.Note, t.Sort, t.Assignee, t.ProjectKey, t.Template,
		varsVal, verifyVal, review, t.Runner, t.Cwd, t.TimeoutSec, t.DispatchError,
		afterVal, auto, cmdVal, t.Model, budgetVal, t.Acceptance, t.CheckPrompt, t.CheckPromptSource, scopeVal, primeKwVal, readDirsVal, t.ContinueFrom, t.AuthorCaller, t.CreatedAt, t.UpdatedAt)
	s.writeMu.Unlock()
	if execErr != nil {
		return fmt.Errorf("jobstore: insert todo %q: %w", t.TodoID, execErr)
	}
	_ = s.SyncTextRefs("todo", t.TodoID, "title", t.Title)
	_ = s.SyncTextRefs("todo", t.TodoID, "note", t.Note)
	_ = s.SyncTextRefs("todo", t.TodoID, "acceptance", t.Acceptance)
	return nil
}

// GetTodo returns a todo by id. ok is false with nil error when absent.
func (s *Store) GetTodo(id string) (PlanTodo, bool, error) {
	t, err := scanTodo(s.db.QueryRow(selectTodoCols+" WHERE todo_id = ?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return PlanTodo{}, false, nil
	}
	if err != nil {
		return PlanTodo{}, false, fmt.Errorf("jobstore: get todo %q: %w", id, err)
	}
	return t, true, nil
}

// ListTodosByPlan returns a plan's todos in stable display order.
func (s *Store) ListTodosByPlan(planID string) ([]PlanTodo, error) {
	rows, err := s.db.Query(
		selectTodoCols+" WHERE plan_id = ? ORDER BY sort ASC, created_at ASC, rowid ASC",
		planID)
	if err != nil {
		return nil, fmt.Errorf("jobstore: list todos of plan %q: %w", planID, err)
	}
	defer rows.Close()
	out := make([]PlanTodo, 0)
	for rows.Next() {
		t, scanErr := scanTodo(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("jobstore: scan todo row: %w", scanErr)
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("jobstore: list todos of plan %q rows: %w", planID, err)
	}
	return out, nil
}

// SetTodoDone sets a todo's done flag (legacy二态 surface). It maps onto the
// lifecycle: done=true → TodoDone, done=false → TodoPending, with the same
// automatic timestamps as UpdateTodoStatus.
func (s *Store) SetTodoDone(todoID string, done bool) (bool, error) {
	status := TodoPending
	if done {
		status = TodoDone
	}
	return s.UpdateTodoStatus(todoID, status, nil)
}

// UpdateTodoStatus moves a todo along its lifecycle and/or updates its note
// (Part C §C2). status "" keeps the current status (note-only update); note nil
// keeps the current note (status-only update). Timestamps are stamped on the
// transition itself:
//
//   - → doing: started_at is set (only if still 0 — a redo keeps the original
//     start), done_at is cleared (done → doing = redo);
//   - → done/skipped: done_at is set;
//   - → ready: the queue position only (PLAN-02 P2) — started_at is untouched (nothing
//     has started), but a re-queued item drops done_at/done so a redone item is not
//     shown as finished;
//   - → pending: both cleared (full reset).
//
// The legacy done flag stays in lockstep (done ⟺ status=done).
func (s *Store) UpdateTodoStatus(todoID, status string, note *string) (bool, error) {
	defer s.emit(Change{Kind: ChangePlan})
	if status != "" && !ValidTodoStatus(status) {
		return false, fmt.Errorf("jobstore: update todo %q: invalid status %q", todoID, status)
	}
	now := s.unixNow()
	var noteVal any // nil = keep current note (COALESCE)
	if note != nil {
		noteVal = *note
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return s.updateTodoStatusLocked(todoID, status, now, noteVal)
}

// updateTodoStatusLocked is the write of UpdateTodoStatus; the caller holds writeMu.
func (s *Store) updateTodoStatusLocked(todoID, status string, now int64, noteVal any) (bool, error) {
	if err := s.guardTodoStatusWrite(todoID, status); err != nil {
		return false, err
	}
	// Single conditional UPDATE: all timestamp rules live in SQL against the
	// CURRENT row values, so a concurrent updater can never interleave a read-
	// modify-write (same reasoning as the SR303-style conditional updates).
	const q = `UPDATE plan_todos SET
  status     = CASE WHEN ?1 = '' THEN COALESCE(NULLIF(status,''), CASE WHEN done=1 THEN 'done' ELSE 'pending' END) ELSE ?1 END,
  done       = CASE WHEN ?1 = '' THEN done WHEN ?1 = 'done' THEN 1 ELSE 0 END,
  started_at = CASE WHEN ?1 = 'doing' AND COALESCE(started_at,0) = 0 THEN ?2
                    WHEN ?1 = 'pending' THEN 0
                    ELSE COALESCE(started_at,0) END,
  done_at    = CASE WHEN ?1 IN ('done','skipped') THEN ?2
                    WHEN ?1 IN ('doing','pending','ready') THEN 0
                    ELSE COALESCE(done_at,0) END,
  note       = COALESCE(?3, note),
  updated_at = ?2
  WHERE todo_id = ?4`
	res, err := s.db.Exec(q, status, now, noteVal, todoID)
	if err != nil {
		return false, fmt.Errorf("jobstore: update todo %q status: %w", todoID, err)
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// SetTodoReadyIfPending promotes a PENDING todo to `ready` in one conditional
// statement and reports whether it was the one that did it (PLAN-03). The
// `WHERE status='pending'` is what makes the chain advance idempotent: two concurrent
// terminal outcomes of the same plan can both decide an item is due, but only one
// flips it, and only that one dispatches it (a second dispatch would be refused by
// the active-job gate anyway — this keeps the event log honest too).
//
// The timestamp rule matches UpdateTodoStatus' `→ ready`: done_at/done are cleared so
// a re-queued item is not shown as finished, started_at is untouched.
func (s *Store) SetTodoReadyIfPending(todoID string) (bool, error) {
	defer s.emit(Change{Kind: ChangePlan})
	now := s.unixNow()
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	res, err := s.db.Exec(
		`UPDATE plan_todos SET status=?, done=0, done_at=0, updated_at=?
		 WHERE todo_id=? AND status=?`,
		TodoReady, now, todoID, TodoPending,
	)
	if err != nil {
		return false, fmt.Errorf("jobstore: ready todo %q: %w", todoID, err)
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// AppendTodoNote atomically appends a line to the todo's note (newline-separated;
// empty/NULL note becomes the appended text). Single UPDATE, so concurrent
// appends cannot lose each other's lines.
func (s *Store) AppendTodoNote(todoID, note string) (bool, error) {
	defer s.emit(Change{Kind: ChangePlan})
	if strings.TrimSpace(note) == "" {
		return false, fmt.Errorf("jobstore: append todo note %q: empty note", todoID)
	}
	now := s.unixNow()
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	const q = `UPDATE plan_todos SET
  note       = CASE WHEN note IS NULL OR note = '' THEN ?1 ELSE note || char(10) || ?1 END,
  updated_at = ?2
  WHERE todo_id = ?3`
	res, err := s.db.Exec(q, note, now, todoID)
	if err != nil {
		return false, fmt.Errorf("jobstore: append todo note %q: %w", todoID, err)
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// UpdateTodoPatch applies the dispatch fields a caller set (PLAN-02 P2): only the
// non-nil entries of p are written, so two writers touching different fields do not
// overwrite each other's value. It returns false (nil error) for an unknown todo, and
// true without writing anything for an empty patch.
func (s *Store) UpdateTodoPatch(todoID string, p TodoPatch) (bool, error) {
	defer s.emit(Change{Kind: ChangePlan})
	if p.Empty() {
		// Nothing to change: report the todo's existence, touch nothing (updated_at
		// must not move for a no-op update).
		_, ok, err := s.GetTodo(todoID)
		return ok, err
	}
	if p.ContinueFrom != nil {
		// continue_from is not a plain column write: it is validated against the plan's
		// other items and keeps `after` (and the slot it used to hold) in step, so it
		// goes through one read-modify-write of its own. The rest of the patch is
		// applied by the generic path below; `after` was consumed here, because the
		// auto-added dependency and an explicit After must merge, not fight.
		ok, err := s.updateTodoContinueFrom(todoID, *p.ContinueFrom, p.After)
		if err != nil || !ok {
			return ok, err
		}
		p.ContinueFrom, p.After = nil, nil
		if p.Empty() {
			return true, nil
		}
	}
	sets := make([]string, 0, 10)
	args := make([]any, 0, 11)
	add := func(col string, val any) {
		sets = append(sets, col+" = ?")
		args = append(args, val)
	}
	if p.Assignee != nil {
		add("assignee", *p.Assignee)
	}
	if p.ProjectKey != nil {
		add("project_key", *p.ProjectKey)
	}
	if p.Template != nil {
		add("template", *p.Template)
	}
	if p.Vars != nil {
		v, err := encodeTodoJSON(p.Vars)
		if err != nil {
			return false, fmt.Errorf("jobstore: update todo %q vars: %w", todoID, err)
		}
		add("vars_json", v)
	}
	if p.Verify != nil {
		v, err := encodeTodoJSON(p.Verify)
		if err != nil {
			return false, fmt.Errorf("jobstore: update todo %q verify: %w", todoID, err)
		}
		add("verify_json", v)
	}
	if p.Review != nil {
		review := 0
		if *p.Review {
			review = 1
		}
		add("review", review)
	}
	if p.Runner != nil {
		add("runner", *p.Runner)
	}
	if p.Cwd != nil {
		add("cwd", *p.Cwd)
	}
	if p.TimeoutSec != nil {
		add("timeout_sec", *p.TimeoutSec)
	}
	if p.Model != nil {
		add("model", *p.Model)
	}
	if p.Acceptance != nil {
		add("acceptance", *p.Acceptance)
	}
	if p.CheckPrompt != nil {
		add("check_prompt", *p.CheckPrompt)
	}
	if p.CheckPromptSource != nil {
		add("check_prompt_source", *p.CheckPromptSource)
	}
	if p.Scope != nil {
		v, err := encodeTodoJSON(*p.Scope)
		if err != nil {
			return false, fmt.Errorf("jobstore: update todo %q scope: %w", todoID, err)
		}
		add("scope_json", v)
	}
	if p.PrimeKeywords != nil {
		v, err := encodeTodoJSON(*p.PrimeKeywords)
		if err != nil {
			return false, fmt.Errorf("jobstore: update todo %q prime_keywords: %w", todoID, err)
		}
		add("prime_keywords_json", v)
	}
	if p.ReadDirs != nil {
		v, err := encodeTodoJSON(*p.ReadDirs)
		if err != nil {
			return false, fmt.Errorf("jobstore: update todo %q read_dirs: %w", todoID, err)
		}
		add("read_dirs_json", v)
	}
	if p.After != nil {
		v, err := encodeTodoJSON(*p.After)
		if err != nil {
			return false, fmt.Errorf("jobstore: update todo %q after: %w", todoID, err)
		}
		add("after_json", v)
	}
	if p.Auto != nil {
		auto := 0
		if *p.Auto {
			auto = 1
		}
		add("auto", auto)
	}
	if p.Budget != nil {
		v, err := encodeTodoBudget(p.Budget)
		if err != nil {
			return false, fmt.Errorf("jobstore: update todo %q budget: %w", todoID, err)
		}
		add("budget_json", v)
	}
	if p.Cmd != nil {
		v, err := encodeTodoJSON(*p.Cmd)
		if err != nil {
			return false, fmt.Errorf("jobstore: update todo %q cmd: %w", todoID, err)
		}
		add("cmd_json", v)
	}
	add("updated_at", s.unixNow())
	args = append(args, todoID)

	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	res, err := s.db.Exec("UPDATE plan_todos SET "+strings.Join(sets, ", ")+" WHERE todo_id = ?", args...)
	if err != nil {
		return false, fmt.Errorf("jobstore: update todo %q patch: %w", todoID, err)
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// SetTodoDispatchError records why the last dispatch attempt produced no job, or
// clears the note with msg "" (PLAN-02 P2). It is the ONE writer of dispatch_error:
// a failed attempt stores the reason, a successful one clears it, and a skipped one
// (the preconditions were simply not met yet) touches nothing. Best-effort by
// contract — the caller dispatches jobs, it does not fail because a note could not be
// written.
func (s *Store) SetTodoDispatchError(todoID, msg string) (bool, error) {
	defer s.emit(Change{Kind: ChangePlan})
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	res, err := s.db.Exec(`UPDATE plan_todos SET dispatch_error=?, updated_at=? WHERE todo_id=?`,
		msg, s.unixNow(), todoID)
	if err != nil {
		return false, fmt.Errorf("jobstore: set todo %q dispatch error: %w", todoID, err)
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// ApplyTodoPatch folds a caller's patch into a todo that is about to be inserted (the
// insert-path twin of UpdateTodoPatch): the entry points that CREATE a todo from a
// request body use it so "set on create" and "set on update" cannot drift. A nil entry
// means the field was not sent, so nothing is touched.
func (t *PlanTodo) ApplyTodoPatch(p TodoPatch) {
	if p.Assignee != nil {
		t.Assignee = *p.Assignee
	}
	if p.ProjectKey != nil {
		t.ProjectKey = strings.TrimSpace(*p.ProjectKey)
	}
	if p.Template != nil {
		t.Template = *p.Template
	}
	if p.Vars != nil {
		t.Vars = p.Vars
	}
	if p.Verify != nil {
		t.Verify = p.Verify
	}
	if p.Review != nil {
		t.Review = *p.Review
	}
	if p.Runner != nil {
		t.Runner = *p.Runner
	}
	if p.Cwd != nil {
		t.Cwd = *p.Cwd
	}
	if p.TimeoutSec != nil {
		t.TimeoutSec = *p.TimeoutSec
	}
	if p.Model != nil {
		t.Model = *p.Model
	}
	if p.Acceptance != nil {
		t.Acceptance = *p.Acceptance
	}
	if p.CheckPrompt != nil {
		t.CheckPrompt = *p.CheckPrompt
	}
	if p.CheckPromptSource != nil {
		t.CheckPromptSource = *p.CheckPromptSource
	}
	if p.Scope != nil {
		t.Scope = *p.Scope
	}
	if p.PrimeKeywords != nil {
		t.PrimeKeywords = *p.PrimeKeywords
	}
	if p.ReadDirs != nil {
		t.ReadDirs = *p.ReadDirs
	}
	if p.After != nil {
		t.After = *p.After
	}
	if p.Auto != nil {
		t.Auto = *p.Auto
	}
	if p.Cmd != nil {
		t.Cmd = *p.Cmd
	}
	if p.Budget != nil {
		t.Budget = p.Budget.Normalize()
	}
	if p.ContinueFrom != nil {
		// Only the reference itself: InsertTodo validates it and adds the implied
		// `after` entry, so both write paths share one rule.
		t.ContinueFrom = *p.ContinueFrom
	}
}

// encodeTodoBudget stores a budget as JSON; nil / all-zero is NULL ("no ceiling").
func encodeTodoBudget(b *config.Budget) (any, error) {
	if b.IsZero() {
		return nil, nil
	}
	raw, err := json.Marshal(b)
	if err != nil {
		return nil, err
	}
	return string(raw), nil
}

// SetTodoJob binds a todo to the job that most recently carried it (SUP-01 C).
// The todo keeps a pointer to ONE job — the latest run — so the checklist can
// link to "what is doing this" without scanning the jobs table. ok is false when
// the todo is unknown.
func (s *Store) SetTodoJob(todoID, jobID string) (bool, error) {
	defer s.emit(Change{Kind: ChangePlan})
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	res, err := s.db.Exec(`UPDATE plan_todos SET job_id=?, updated_at=? WHERE todo_id=?`,
		jobID, s.unixNow(), todoID)
	if err != nil {
		return false, fmt.Errorf("jobstore: set todo %q job: %w", todoID, err)
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// DeleteTodo removes a todo. P3 keeps this store-only CRUD; no HTTP/MCP/CLI
// delete surface is exposed. The todo's comment thread (MCP-05) goes with it, so no
// thread is left pointing at a checklist item that no longer exists.
//
// The item's continuation slot goes with it: a predecessor it had taken
// (continued_by = this item) becomes continuable again, otherwise deleting the item
// would leave that predecessor blocked forever. A SUCCESSOR's continue_from keeps
// naming the deleted item on purpose — dispatch reads a missing predecessor as "no
// session to continue from" and falls back to a fresh session.
func (s *Store) DeleteTodo(todoID string) (bool, error) {
	defer s.emit(Change{Kind: ChangePlan})
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if _, err := s.db.Exec(`UPDATE plan_todos SET continued_by='', updated_at=? WHERE continued_by=?`,
		s.unixNow(), todoID); err != nil {
		return false, fmt.Errorf("jobstore: delete todo %q continuation slot: %w", todoID, err)
	}
	if _, err := s.db.Exec(`DELETE FROM comments WHERE scope = ? AND scope_id = ?`, CommentScopeTodo, todoID); err != nil {
		return false, fmt.Errorf("jobstore: delete todo %q comments: %w", todoID, err)
	}
	res, err := s.db.Exec(`DELETE FROM plan_todos WHERE todo_id=?`, todoID)
	if err != nil {
		return false, fmt.Errorf("jobstore: delete todo %q: %w", todoID, err)
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// Errors a continue_from reference can break (the three write-time rules of the
// feature). They are exported so every surface — CLI, HTTP, MCP — can report WHICH rule
// was broken instead of re-implementing the checks; errors.Is finds them through the
// wrapping the store adds.
var (
	// ErrTodoContinueNotInPlan: the named todo does not exist, or belongs to another
	// plan. A predecessor that was deleted later is NOT this error — that one is only
	// detected at dispatch time (a missing predecessor means "no session to continue").
	ErrTodoContinueNotInPlan = errors.New("jobstore: continue_from target is not a todo of the same plan")
	// ErrTodoContinueSelf: the item would continue itself.
	ErrTodoContinueSelf = errors.New("jobstore: continue_from cannot point at the item itself")
	// ErrTodoContinueCycle: following continue_from from the target leads back to this
	// item, i.e. the two would wait for each other forever.
	ErrTodoContinueCycle = errors.New("jobstore: continue_from would close a cycle")
)

// IsTodoContinueError reports whether err is one of the continue_from validation
// failures above — the caller's mistake, which the entry points answer with a 400
// instead of a 500.
func IsTodoContinueError(err error) bool {
	return errors.Is(err, ErrTodoContinueNotInPlan) || errors.Is(err, ErrTodoContinueSelf) ||
		errors.Is(err, ErrTodoContinueCycle)
}

// ClaimTodoContinuation takes predecessor predID's continuation slot for successor
// succID and reports whether THIS call did it. One predecessor session can only be
// continued by one successor, so the slot is taken with a single conditional UPDATE:
// every concurrent caller after the first is told ok=false instead of overwriting it.
//
// It and ReleaseTodoContinuation are the only writers of continued_by. Nobody releases
// the slot when the continued job later FAILS: the session has been moved on by then,
// so the item must be re-armed explicitly (clear continue_from) to be redone.
func (s *Store) ClaimTodoContinuation(predID, succID string) (bool, error) {
	defer s.emit(Change{Kind: ChangePlan})
	if predID == "" || succID == "" {
		return false, errors.New("jobstore: claim todo continuation: empty todo id")
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return s.claimTodoContinuationLocked(predID, succID)
}

// claimTodoContinuationLocked is ClaimTodoContinuation without the write lock, for the
// callers that already hold it. The COALESCE covers a row written before the column
// existed (NULL), which is as free as ”.
func (s *Store) claimTodoContinuationLocked(predID, succID string) (bool, error) {
	res, err := s.db.Exec(
		`UPDATE plan_todos SET continued_by=?, updated_at=? WHERE todo_id=? AND COALESCE(continued_by,'')=''`,
		succID, s.unixNow(), predID)
	if err != nil {
		return false, fmt.Errorf("jobstore: claim todo %q continuation by %q: %w", predID, succID, err)
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// ReleaseTodoContinuation gives the slot back, but ONLY if succID is the holder: an item
// must never free a slot another item took. A release that matches nothing — the slot is
// free, someone else holds it, or the predecessor is gone — is not an error, so a caller
// can step back without first asking who owns the slot (dispatched twice, retried, ...).
func (s *Store) ReleaseTodoContinuation(predID, succID string) error {
	defer s.emit(Change{Kind: ChangePlan})
	if predID == "" || succID == "" {
		return errors.New("jobstore: release todo continuation: empty todo id")
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return s.releaseTodoContinuationLocked(predID, succID)
}

func (s *Store) releaseTodoContinuationLocked(predID, succID string) error {
	if _, err := s.db.Exec(
		`UPDATE plan_todos SET continued_by='', updated_at=? WHERE todo_id=? AND continued_by=?`,
		s.unixNow(), predID, succID); err != nil {
		return fmt.Errorf("jobstore: release todo %q continuation %q: %w", predID, succID, err)
	}
	return nil
}

// SetTodoContinueNote records why the last dispatch of todoID did NOT continue its
// predecessor's session ("未接续：<原因>"), or clears it with note "". It is the only
// writer of continue_note — the column is diagnostic, never an input — and it stays
// separate from Note (the item's outcome) and DispatchError (why no job was created).
// An unknown todo is an error: unlike a note on an unknown id, a caller that records a
// reason for an item it cannot find has a bug worth surfacing.
func (s *Store) SetTodoContinueNote(todoID, note string) error {
	defer s.emit(Change{Kind: ChangePlan})
	if todoID == "" {
		return errors.New("jobstore: set todo continue note: empty todo id")
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	res, err := s.db.Exec(`UPDATE plan_todos SET continue_note=?, updated_at=? WHERE todo_id=?`,
		note, s.unixNow(), todoID)
	if err != nil {
		return fmt.Errorf("jobstore: set todo %q continue note: %w", todoID, err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return fmt.Errorf("jobstore: set todo %q continue note: todo not found", todoID)
	}
	return nil
}

// withTodoDependency returns ids plus extra unless it is already there. It is the
// continue_from → after implication: continuing an item means waiting for it. The result
// is a fresh slice, so a caller's own slice is never appended to in place.
func withTodoDependency(ids []string, extra string) []string {
	if extra == "" {
		return ids
	}
	for _, id := range ids {
		if id == extra {
			return ids
		}
	}
	out := make([]string, 0, util.CapSum(len(ids), 1))
	out = append(out, ids...)
	return append(out, extra)
}

// updateTodoContinueFrom writes todoID's continue_from (prevID "" clears it) and keeps
// the row consistent with it in ONE read-modify-write:
//
//   - the new reference is validated (checkTodoContinueFrom);
//   - `after` gains the predecessor when a reference is set, and is left alone when it is
//     cleared (the dependency that was implied by continuing stays declared, so a
//     re-dispatched item does not suddenly run before the item it used to wait for);
//   - the slot this item held on its FORMER predecessor is released — the session it
//     gave up must become continuable by someone else.
//
// afterOverride is the caller's own `after` from the same patch (nil = keep the stored
// list): an explicit After and the implied one are merged here instead of one path
// overwriting the other. ok is false for an unknown todo.
func (s *Store) updateTodoContinueFrom(todoID, prevID string, afterOverride *[]string) (bool, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	var planID, afterJSON, oldPrev string
	err := s.db.QueryRow(
		`SELECT plan_id, COALESCE(after_json,''), COALESCE(continue_from,'') FROM plan_todos WHERE todo_id=?`,
		todoID).Scan(&planID, &afterJSON, &oldPrev)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("jobstore: read todo %q for continue_from: %w", todoID, err)
	}
	if prevID != "" {
		if err := s.checkTodoContinueFrom(todoID, planID, prevID); err != nil {
			return false, err
		}
	}
	after := []string(nil)
	if afterOverride != nil {
		after = *afterOverride
	} else if after, err = decodeTodoList(afterJSON); err != nil {
		return false, fmt.Errorf("jobstore: update todo %q continue_from: after_json: %w", todoID, err)
	}
	if prevID != "" {
		after = withTodoDependency(after, prevID)
	}
	afterVal, err := encodeTodoJSON(after)
	if err != nil {
		return false, fmt.Errorf("jobstore: update todo %q after: %w", todoID, err)
	}
	res, err := s.db.Exec(`UPDATE plan_todos SET continue_from=?, after_json=?, updated_at=? WHERE todo_id=?`,
		prevID, afterVal, s.unixNow(), todoID)
	if err != nil {
		return false, fmt.Errorf("jobstore: update todo %q continue_from: %w", todoID, err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return false, nil
	}
	if oldPrev != "" && oldPrev != prevID {
		if err := s.releaseTodoContinuationLocked(oldPrev, todoID); err != nil {
			return false, err
		}
	}
	return true, nil
}

// checkTodoContinueFrom validates a prospective continue_from reference, the ONE place
// the three rules live (design「接口」——服务端校验): the target must be a todo of the SAME
// plan, must not be the item itself, and following continue_from from it must not lead
// back to the item. Each failure returns its own exported sentinel.
//
// A link that dangles FURTHER UP the chain (the chain's earlier item was deleted) is
// tolerated: only the immediate predecessor has to exist, since that is the session the
// item would continue. It reads plan_todos directly, so a caller that is about to write
// must hold writeMu (or validate before taking it), keeping the checked chain and the
// written one the same.
func (s *Store) checkTodoContinueFrom(todoID, planID, prevID string) error {
	if prevID == todoID {
		return ErrTodoContinueSelf
	}
	seen := make(map[string]struct{})
	for cur := prevID; cur != ""; {
		if cur == todoID {
			return ErrTodoContinueCycle
		}
		if _, dup := seen[cur]; dup {
			// A cycle among OTHER items: it does not include this one, and closing it is
			// not this write's business (following it further would just loop).
			return nil
		}
		seen[cur] = struct{}{}
		var next, curPlan string
		err := s.db.QueryRow(
			`SELECT COALESCE(continue_from,''), plan_id FROM plan_todos WHERE todo_id=?`, cur).
			Scan(&next, &curPlan)
		if errors.Is(err, sql.ErrNoRows) {
			if cur == prevID {
				return ErrTodoContinueNotInPlan
			}
			return nil
		}
		if err != nil {
			return fmt.Errorf("jobstore: read todo %q continue_from chain: %w", cur, err)
		}
		if curPlan != planID {
			return ErrTodoContinueNotInPlan
		}
		cur = next
	}
	return nil
}
