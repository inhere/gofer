package jobstore

import (
	"database/sql"
	"errors"
	"fmt"
)

// statusAwaitingApproval is the hold-for-approval state (gofer-9b1b). The literal is
// kept local (like nonTerminalJobStatuses) so jobstore never imports job.
const statusAwaitingApproval = "awaiting_approval"

// statusPausedForUpdate is the state of a job a one-click update parked while it
// waited for the machine to go idle (gofer-dzv3). Kept local for the same reason as
// statusAwaitingApproval: jobstore never imports job.
const statusPausedForUpdate = "paused_for_update"

// HoldDecision is one compare-and-set transition of a held job's row: the row moves
// From -> To only while it is still in From, so an approve, a reject, a cancel and the
// expiry sweep racing on the same job resolve to exactly one winner.
type HoldDecision struct {
	ID string
	// From is the state the row must still be in; "" means awaiting_approval.
	From string
	To   string
	// HoldJSON replaces the row's hold record (the decision, who, when, note).
	HoldJSON string
	// Error is written to the error column ("" keeps the column as it is).
	Error string
	// At stamps updated_at, and ended_at when To is not queued (a decision that ends
	// the job without running it).
	At int64
	// ExpectUpdatedAt, when > 0, adds `AND updated_at = ?` to the CAS: the caller's card
	// carried this update stamp, and a row that moved on since (another writer, a status
	// change the card was not about) is left alone and reported as not won.
	ExpectUpdatedAt int64
}

// DecideHold applies d as a conditional UPDATE and reports whether this call won the
// transition (false: the row is gone or no longer in From — somebody else decided).
func (s *Store) DecideHold(d HoldDecision) (bool, error) {
	if d.ID == "" || d.To == "" {
		return false, errors.New("jobstore: DecideHold: empty job id or target status")
	}
	from := d.From
	if from == "" {
		from = statusAwaitingApproval
	}
	var ended any
	if d.To != "queued" {
		ended = d.At
	}
	s.writeMu.Lock()
	if d.ExpectUpdatedAt > 0 {
		res, err := s.db.Exec(`UPDATE jobs SET status = ?, hold_json = ?, updated_at = ?,
  error = CASE WHEN ? <> '' THEN ? ELSE error END,
  ended_at = COALESCE(?, ended_at)
  WHERE id = ? AND status = ? AND updated_at = ?`,
			d.To, d.HoldJSON, d.At, d.Error, d.Error, ended, d.ID, from, d.ExpectUpdatedAt)
		s.writeMu.Unlock()
		return s.finishDecideHold(d, res, err)
	}
	res, err := s.db.Exec(`UPDATE jobs SET status = ?, hold_json = ?, updated_at = ?,
  error = CASE WHEN ? <> '' THEN ? ELSE error END,
  ended_at = COALESCE(?, ended_at)
  WHERE id = ? AND status = ?`,
		d.To, d.HoldJSON, d.At, d.Error, d.Error, ended, d.ID, from)
	s.writeMu.Unlock()
	return s.finishDecideHold(d, res, err)
}

// finishDecideHold reports whether the CAS behind DecideHold moved the row.
func (s *Store) finishDecideHold(d HoldDecision, res sql.Result, err error) (bool, error) {
	if err != nil {
		return false, fmt.Errorf("jobstore: decide hold %q: %w", d.ID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("jobstore: decide hold %q rows: %w", d.ID, err)
	}
	if n == 1 {
		s.emit(Change{Kind: ChangeJob, ID: d.ID, Status: d.To, Project: s.jobProjectKey(d.ID)})
	}
	return n == 1, nil
}

// jobProjectKey reads one job row's project_key ("" when the row is gone or the
// column is NULL). The write observers that must name the touched project use it
// (Change.Project) — the row is already written/reread by the caller's own path, and
// a hold decision is a rare single-row write, so the extra read is not a hot path.
func (s *Store) jobProjectKey(id string) string {
	var project string
	if err := s.db.QueryRow(`SELECT COALESCE(project_key,'') FROM jobs WHERE id = ?`, id).Scan(&project); err != nil {
		return ""
	}
	return project
}

// ListPausedForUpdate returns up to limit rows parked by a one-click update waiting
// for idle (gofer-dzv3), oldest first. The release in job.Service re-submits each one
// under its own id.
func (s *Store) ListPausedForUpdate(limit int) ([]JobRecord, error) {
	if limit <= 0 {
		limit = DefaultListLimit
	}
	rows, err := s.db.Query(selectCols+` WHERE status = ? ORDER BY started_at, id LIMIT ?`,
		statusPausedForUpdate, limit)
	if err != nil {
		return nil, fmt.Errorf("jobstore: list jobs paused for an update: %w", err)
	}
	defer rows.Close()
	var out []JobRecord
	for rows.Next() {
		rec, err := scanJob(rows)
		if err != nil {
			return nil, fmt.Errorf("jobstore: scan job paused for an update: %w", err)
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

// CountPausedForUpdate reports how many jobs an update currently holds parked.
func (s *Store) CountPausedForUpdate() (int, error) {
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM jobs WHERE status = ?`, statusPausedForUpdate).Scan(&n); err != nil {
		return 0, fmt.Errorf("jobstore: count jobs paused for an update: %w", err)
	}
	return n, nil
}

// ListDueHolds returns the awaiting_approval jobs whose hold expired at or before now,
// oldest deadline first, at most limit rows (<= 0 means DefaultListLimit). It is the
// read behind the expiry sweep, served by the partial idx_jobs_hold_due index.
func (s *Store) ListDueHolds(now int64, limit int) ([]JobRecord, error) {
	if limit <= 0 {
		limit = DefaultListLimit
	}
	rows, err := s.db.Query(selectCols+` WHERE status = ? AND hold_expires_at > 0 AND hold_expires_at <= ?
  ORDER BY hold_expires_at, id LIMIT ?`, statusAwaitingApproval, now, limit)
	if err != nil {
		return nil, fmt.Errorf("jobstore: list due holds: %w", err)
	}
	defer rows.Close()
	var out []JobRecord
	for rows.Next() {
		rec, err := scanJob(rows)
		if err != nil {
			return nil, fmt.Errorf("jobstore: scan due hold: %w", err)
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}
