package jobstore

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
)

// The reads behind the team timeline (GET /v1/teams/{id}/timeline) and the team attention
// facts. They are cursor reads: every list is ordered newest first and takes a position
// (beforeAt, beforeID) meaning "strictly after it in that order"; beforeAt 0 means no cursor.
// The caller picks beforeID per source so that three sources with one shared (at desc, rank,
// id desc) order never lose or repeat a row at a tied timestamp: MaxInt64 lets every row of
// the cursor second through, 0 lets none through.

// teamCursor is the SQL condition and args of "strictly after (at, id)" over one column pair.
func teamCursor(atCol, idCol string, beforeAt, beforeID int64) (string, []any) {
	if beforeAt <= 0 {
		return "", nil
	}
	return fmt.Sprintf(" AND (%s < ? OR (%s = ? AND %s < ?))", atCol, atCol, idCol), []any{beforeAt, beforeAt, beforeID}
}

// MaxTimelineID is the beforeID that lets every row of the cursor second through.
const MaxTimelineID = int64(math.MaxInt64)

// ListTeamMail lists the letters tagged with a team (its team: and seat: traffic and its
// system letters), newest first, at most limit.
func (s *Store) ListTeamMail(teamID string, beforeAt, beforeID int64, limit int) ([]Mail, error) {
	if limit <= 0 {
		limit = 100
	}
	cur, args := teamCursor("created_at", "id", beforeAt, beforeID)
	args = append([]any{strings.TrimSpace(teamID)}, append(args, limit)...)
	rows, err := s.db.Query(selectMailCols+` WHERE team_id = ?`+cur+` ORDER BY created_at DESC, id DESC LIMIT ?`, args...)
	if err != nil {
		return nil, fmt.Errorf("jobstore: list team mail: %w", err)
	}
	defer rows.Close()
	var out []Mail
	for rows.Next() {
		m, err := scanMail(rows)
		if err != nil {
			return nil, fmt.Errorf("jobstore: list team mail: %w", err)
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// ListTeamEvalsBefore lists a team's evaluations after the cursor, newest first.
func (s *Store) ListTeamEvalsBefore(teamID string, beforeAt, beforeID int64, limit int) ([]TeamEval, error) {
	if limit <= 0 {
		limit = 100
	}
	cur, args := teamCursor("at", "id", beforeAt, beforeID)
	args = append([]any{strings.TrimSpace(teamID)}, append(args, limit)...)
	rows, err := s.db.Query(`SELECT id, team_id, leader_ref, turn_ref, outcome, reason, at FROM team_evals
  WHERE team_id = ?`+cur+` ORDER BY at DESC, id DESC LIMIT ?`, args...)
	if err != nil {
		return nil, fmt.Errorf("jobstore: list team evals before: %w", err)
	}
	defer rows.Close()
	var out []TeamEval
	for rows.Next() {
		var e TeamEval
		if err := rows.Scan(&e.ID, &e.TeamID, &e.LeaderRef, &e.TurnRef, &e.Outcome, &e.Reason, &e.At); err != nil {
			return nil, fmt.Errorf("jobstore: list team evals before: %w", err)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

const selectTeamRouteCols = `SELECT id, team_id, mail_id, from_ref, to_seat_ids, rule, hop, route_key, outcome, decided_at FROM team_routes`

func scanTeamRouteRows(rows interface {
	Next() bool
	Scan(...any) error
	Err() error
}) ([]TeamRoute, error) {
	var out []TeamRoute
	for rows.Next() {
		var r TeamRoute
		var ids string
		if err := rows.Scan(&r.ID, &r.TeamID, &r.MailID, &r.FromRef, &ids, &r.Rule, &r.Hop, &r.RouteKey, &r.Outcome, &r.DecidedAt); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(ids), &r.ToSeatIDs)
		out = append(out, r)
	}
	return out, rows.Err()
}

// ListTeamLedgerEvents lists the routing rows that stand for no letter of their own — they
// name no letter, or they are a repeat (dup), a drop (dropped_self) or an unsettled send
// (unknown) — after the cursor, newest first. A row that produced a letter is read through the
// letter (TeamRoutesOfMails).
func (s *Store) ListTeamLedgerEvents(teamID string, beforeAt, beforeID int64, limit int) ([]TeamRoute, error) {
	if limit <= 0 {
		limit = 100
	}
	cur, args := teamCursor("decided_at", "id", beforeAt, beforeID)
	args = append([]any{strings.TrimSpace(teamID), TeamOutcomeDup, TeamOutcomeDroppedSelf, TeamOutcomeUnknown}, append(args, limit)...)
	rows, err := s.db.Query(selectTeamRouteCols+` WHERE team_id = ? AND (mail_id = 0 OR outcome IN (?,?,?))`+cur+
		` ORDER BY decided_at DESC, id DESC LIMIT ?`, args...)
	if err != nil {
		return nil, fmt.Errorf("jobstore: list team ledger events: %w", err)
	}
	defer rows.Close()
	out, err := scanTeamRouteRows(rows)
	if err != nil {
		return nil, fmt.Errorf("jobstore: list team ledger events: %w", err)
	}
	return out, nil
}

// TeamRoutesOfMails returns the first routing row of each letter (mail id -> row).
func (s *Store) TeamRoutesOfMails(teamID string, mailIDs []int64) (map[int64]TeamRoute, error) {
	out := map[int64]TeamRoute{}
	if len(mailIDs) == 0 {
		return out, nil
	}
	marks := strings.TrimSuffix(strings.Repeat("?,", len(mailIDs)), ",")
	args := []any{strings.TrimSpace(teamID)}
	for _, id := range mailIDs {
		args = append(args, id)
	}
	rows, err := s.db.Query(selectTeamRouteCols+` WHERE team_id = ? AND mail_id IN (`+marks+`) ORDER BY id DESC`, args...)
	if err != nil {
		return nil, fmt.Errorf("jobstore: team routes of mails: %w", err)
	}
	defer rows.Close()
	list, err := scanTeamRouteRows(rows)
	if err != nil {
		return nil, fmt.Errorf("jobstore: team routes of mails: %w", err)
	}
	// newest first, so the loop leaves the FIRST row of each letter in the map
	for _, r := range list {
		out[r.MailID] = r
	}
	return out, nil
}

// TeamOpenMail counts the letters of a team still waiting to reach a seat (pending, being
// delivered or held) and returns the creation time of the oldest. Letters to a caller (the
// creator's box) are not counted: nobody has to be online for those.
func (s *Store) TeamOpenMail(teamID string) (count int, oldest int64, err error) {
	err = s.db.QueryRow(`SELECT COUNT(*), COALESCE(MIN(created_at),0) FROM mail
  WHERE team_id = ? AND state IN (?,?,?) AND to_kind <> ?`, strings.TrimSpace(teamID),
		MailPending, MailDelivering, MailHeld, MailKindCaller).Scan(&count, &oldest)
	if err != nil {
		return 0, 0, fmt.Errorf("jobstore: team open mail: %w", err)
	}
	return count, oldest, nil
}

// LatestTeamRoute returns the newest routing row of a team with the rule and outcome (ok=false:
// none).
func (s *Store) LatestTeamRoute(teamID, rule, outcome string) (TeamRoute, bool, error) {
	rows, err := s.db.Query(selectTeamRouteCols+` WHERE team_id = ? AND rule = ? AND outcome = ? ORDER BY id DESC LIMIT 1`,
		strings.TrimSpace(teamID), rule, outcome)
	if err != nil {
		return TeamRoute{}, false, fmt.Errorf("jobstore: latest team route: %w", err)
	}
	defer rows.Close()
	list, err := scanTeamRouteRows(rows)
	if err != nil || len(list) == 0 {
		return TeamRoute{}, false, err
	}
	return list[0], true, nil
}
