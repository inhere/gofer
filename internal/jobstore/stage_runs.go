package jobstore

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Stage runs (design 2026-12-03-stage-runs): a work item's flow can be started again once it
// has finished, and every start is a run. work_stages keeps the current run only; a finished
// run is archived into work_stage_runs when the next one starts. Journal lines, job / plan
// links and review rounds carry the run they belong to.

// selectStageRunCols reads the archived runs with the columns of selectStageCols.
var selectStageRunCols = strings.Replace(selectStageCols, "FROM work_stages", "FROM work_stage_runs", 1)

// stageColNames is the column list shared by work_stages and work_stage_runs.
const stageColNames = `work_item_id, template, steps_json, step, step_entered_at, level, status, blocked_reason,
  doing_done_sha, approved_step, review_max, plan_doc, repo, start_sha, created_at, updated_at, rev, run`

// RunMatches reports whether a row stamped with stage run `stamp` (a link's or journal
// line's stage_run) belongs to run `run` of its flow. A stamp of 0 is a row written before
// runs existed or outside a flow: it counts for the first run only.
func RunMatches(stamp, run int) bool {
	return stamp == run || stamp == 0 && run == 1
}

// StageEvent is the structured form of a `stage` journal line, stored in work_journal.data
// next to the readable text. Kind is one of the history kinds of the stage package; the other
// fields are the ones that kind uses.
type StageEvent struct {
	Kind     string   `json:"kind"`
	Step     string   `json:"step,omitempty"`
	From     string   `json:"from,omitempty"`
	To       string   `json:"to,omitempty"`
	Reason   string   `json:"reason,omitempty"`
	OK       bool     `json:"ok,omitempty"`
	Missing  []string `json:"missing,omitempty"`
	Job      string   `json:"job,omitempty"`
	Session  string   `json:"session,omitempty"`
	Level    string   `json:"level,omitempty"`
	Template string   `json:"template,omitempty"`
}

// Kinds of the events the store writes itself (the stage package names the others).
const (
	StageEventStart = "start"
	StageEventLevel = "level"
)

// data is the JSON stored in work_journal.data ("" for an event without a kind).
func (e StageEvent) data() string {
	if e.Kind == "" {
		return ""
	}
	b, err := json.Marshal(e)
	if err != nil {
		return ""
	}
	return string(b)
}

// DecodeStageEvent reads a work_journal.data value; ok=false when it is empty or malformed.
func DecodeStageEvent(data string) (StageEvent, bool) {
	if strings.TrimSpace(data) == "" {
		return StageEvent{}, false
	}
	var e StageEvent
	if json.Unmarshal([]byte(data), &e) != nil || e.Kind == "" {
		return StageEvent{}, false
	}
	return e, true
}

// migrateStageRuns adds the run columns and the archive table to a database written by an
// older binary. The base schema does not mention them (G057): only this migration may.
func (s *Store) migrateStageRuns() error {
	for _, c := range []struct{ table, col, def string }{
		{"work_stages", "run", "INTEGER NOT NULL DEFAULT 1"},
		{"work_journal", "stage_run", "INTEGER NOT NULL DEFAULT 0"},
		{"work_journal", "data", "TEXT NOT NULL DEFAULT ''"},
		{"work_links", "stage_run", "INTEGER NOT NULL DEFAULT 0"},
		{"stage_review_rounds", "run", "INTEGER NOT NULL DEFAULT 1"},
	} {
		cols, err := s.tableColumns(c.table)
		if err != nil {
			return err
		}
		if _, ok := cols[c.col]; ok {
			continue
		}
		if _, err := s.db.Exec("ALTER TABLE " + c.table + " ADD COLUMN " + c.col + " " + c.def); err != nil {
			return fmt.Errorf("jobstore: migrate %s add %s: %w", c.table, c.col, err)
		}
	}
	if _, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS work_stage_runs (
  work_item_id    TEXT NOT NULL,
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
  rev             INTEGER NOT NULL DEFAULT 0,
  run             INTEGER NOT NULL DEFAULT 1,
  PRIMARY KEY (work_item_id, run)
)`); err != nil {
		return fmt.Errorf("jobstore: migrate work_stage_runs: %w", err)
	}
	return nil
}

// rowQuerier is what *sql.DB and *sql.Tx share for a single-row read.
type rowQuerier interface {
	QueryRow(query string, args ...any) *sql.Row
}

// stageRunOn is the run of the flow of work item id as the transaction sees it; 0 when the
// item has no flow.
func stageRunOn(q rowQuerier, id string) int {
	var run int
	if err := q.QueryRow(`SELECT run FROM work_stages WHERE work_item_id = ?`, id).Scan(&run); err != nil {
		return 0
	}
	return run
}

// openStageRunOn is the run of the flow of work item id while it is in progress; 0 when the
// item has no flow or it is finished (a link made then belongs to no run).
func openStageRunOn(q rowQuerier, id string) int {
	var run int
	err := q.QueryRow(`SELECT run FROM work_stages WHERE work_item_id = ? AND status IN ('active','blocked')`, id).Scan(&run)
	if err != nil {
		return 0
	}
	return run
}

// tagStageLine stamps the journal line jid with the run of the item's flow and its event.
func (s *Store) tagStageLine(tx *sql.Tx, id string, jid int64, ev StageEvent) error {
	if _, err := tx.Exec(`UPDATE work_journal SET stage_run = ?, data = ? WHERE id = ?`, stageRunOn(tx, id), ev.data(), jid); err != nil {
		return fmt.Errorf("jobstore: tag stage journal: %w", err)
	}
	return nil
}

// archiveStageRunTx copies the (finished) flow row of the item into work_stage_runs.
func archiveStageRunTx(tx *sql.Tx, id string) error {
	if _, err := tx.Exec(`INSERT OR REPLACE INTO work_stage_runs(`+stageColNames+`) SELECT `+stageColNames+` FROM work_stages WHERE work_item_id = ?`, id); err != nil {
		return fmt.Errorf("jobstore: archive stage run: %w", err)
	}
	return nil
}

// ListWorkStageRuns returns every run of a work item's flow, the archived ones and the
// current one, first run first. An item without a flow has none.
func (s *Store) ListWorkStageRuns(id string) ([]WorkStage, error) {
	id = strings.TrimSpace(id)
	out, err := s.queryWorkStages(selectStageRunCols+` WHERE work_item_id = ? ORDER BY run`, id)
	if err != nil {
		return nil, err
	}
	cur, ok, err := s.GetWorkStage(id)
	if err != nil {
		return nil, err
	}
	if ok {
		out = append(out, cur)
	}
	return out, nil
}

// GetWorkStageRun reads run `run` of a work item's flow: the current one or an archived one;
// ok=false when the item has no such run.
func (s *Store) GetWorkStageRun(id string, run int) (WorkStage, bool, error) {
	id = strings.TrimSpace(id)
	cur, ok, err := s.GetWorkStage(id)
	if err != nil {
		return WorkStage{}, false, err
	}
	if ok && cur.Run == run {
		return cur, true, nil
	}
	w, err := scanWorkStage(s.db.QueryRow(selectStageRunCols+` WHERE work_item_id = ? AND run = ?`, id, run))
	if errors.Is(err, sql.ErrNoRows) {
		return WorkStage{}, false, nil
	}
	if err != nil {
		return WorkStage{}, false, fmt.Errorf("jobstore: get work stage run %q/%d: %w", id, run, err)
	}
	return w, true, nil
}

// relinkPlanRun moves an existing plan link to the current run of the flow (linking the plan
// again is how a later run takes over the plan of an earlier one). run 0 = no flow in
// progress: nothing moves.
func (s *Store) relinkPlanRun(id, kind, ref string, run int) error {
	if kind != WorkLinkPlan || run == 0 {
		return nil
	}
	if _, err := s.db.Exec(`UPDATE work_links SET stage_run = ? WHERE work_item_id = ? AND kind = ? AND ref = ? AND stage_run <> ?`,
		run, id, kind, ref, run); err != nil {
		return fmt.Errorf("jobstore: relink plan to run: %w", err)
	}
	return nil
}
