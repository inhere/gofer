package jobstore

import (
	"database/sql"
	"fmt"
	"strings"
)

// The queries behind the flows page: the flows of every status with their work item's title
// and project, the plan each flow's work item links, and the stage lines of one flow's journal.

// Statuses a flow list can be narrowed to (StageListFilter.Status); "" reads as StageListOpen.
const (
	// StageListOpen is active + blocked, the flows in progress.
	StageListOpen = "open"
	// StageListAll is every flow, finished or not.
	StageListAll = "all"
)

// StageListFilter narrows ListStageRows.
type StageListFilter struct {
	// Project keeps the flows whose work item belongs to that project ("" = all).
	Project string
	// Status is StageListOpen (also ""), StageDone, StageDropped or StageListAll.
	Status string
}

// StageListRow is a flow with its work item's title and project.
type StageListRow struct {
	WorkStage
	Title      string
	ProjectKey string
}

// ListStageRows returns the flows matching f, newest change first. A flow whose work item is
// gone is not listed.
func (s *Store) ListStageRows(f StageListFilter) ([]StageListRow, error) {
	q := `SELECT s.*, i.title, i.project_key FROM (` + selectStageCols + `) s JOIN work_items i ON i.id = s.work_item_id`
	var where []string
	var args []any
	switch st := strings.TrimSpace(f.Status); st {
	case "", StageListOpen:
		where = append(where, `s.status IN ('active','blocked')`)
	case StageListAll:
	default:
		where = append(where, `s.status = ?`)
		args = append(args, st)
	}
	if p := strings.TrimSpace(f.Project); p != "" {
		where = append(where, `i.project_key = ?`)
		args = append(args, p)
	}
	if len(where) > 0 {
		q += ` WHERE ` + strings.Join(where, ` AND `)
	}
	rows, err := s.db.Query(q+` ORDER BY s.updated_at DESC, s.work_item_id`, args...)
	if err != nil {
		return nil, fmt.Errorf("jobstore: list stage rows: %w", err)
	}
	defer rows.Close()
	out := make([]StageListRow, 0)
	for rows.Next() {
		var r StageListRow
		w, err := scanWorkStage(withExtra{rows, []any{&r.Title, &r.ProjectKey}})
		if err != nil {
			return nil, fmt.Errorf("jobstore: scan stage row: %w", err)
		}
		r.WorkStage = w
		out = append(out, r)
	}
	return out, rows.Err()
}

// withExtra reads the columns after the ones a scan function knows into extra.
type withExtra struct {
	rows  *sql.Rows
	extra []any
}

func (w withExtra) Scan(dest ...any) error { return w.rows.Scan(append(dest, w.extra...)...) }

// StagePlanRef is the plan a work item links: its title and status, and how many of its todos
// are done out of how many.
type StagePlanRef struct {
	PlanID string
	Title  string
	Status string
	Done   int
	Total  int
}

// StagePlans maps each work item id to the plan it links (a work link of kind plan), in one
// query per chunk of ids. Of several linked plans the newest link wins, ties to the smaller
// plan id (the plan-flow rule, read from the other side); a link to a plan that is gone is
// skipped. A work item that links no plan is absent.
func (s *Store) StagePlans(workItemIDs []string) (map[string]StagePlanRef, error) {
	out := make(map[string]StagePlanRef)
	type pick struct {
		ref StagePlanRef
		at  int64
	}
	best := make(map[string]pick)
	for start := 0; start < len(workItemIDs); start += todoCountsChunk {
		chunk := workItemIDs[start:min(start+todoCountsChunk, len(workItemIDs))]
		args := make([]any, 0, len(chunk)+1)
		args = append(args, WorkLinkPlan)
		for _, id := range chunk {
			args = append(args, id)
		}
		rows, err := s.db.Query(`SELECT l.work_item_id, l.ref, l.created_at, COALESCE(p.title, ''), p.status
  FROM work_links l JOIN plans p ON p.plan_id = l.ref
  WHERE l.kind = ? AND l.work_item_id IN (`+strings.TrimSuffix(strings.Repeat("?,", len(chunk)), ",")+`)`, args...)
		if err != nil {
			return nil, fmt.Errorf("jobstore: stage plans: %w", err)
		}
		for rows.Next() {
			var (
				id, planID, title, status string
				at                        int64
			)
			if err := rows.Scan(&id, &planID, &at, &title, &status); err != nil {
				_ = rows.Close()
				return nil, fmt.Errorf("jobstore: scan stage plan: %w", err)
			}
			if cur, ok := best[id]; ok && (cur.at > at || cur.at == at && cur.ref.PlanID < planID) {
				continue
			}
			best[id] = pick{ref: StagePlanRef{PlanID: planID, Title: title, Status: status}, at: at}
		}
		err = rows.Err()
		_ = rows.Close()
		if err != nil {
			return nil, fmt.Errorf("jobstore: stage plans: %w", err)
		}
	}
	planIDs := make([]string, 0, len(best))
	for _, p := range best {
		planIDs = append(planIDs, p.ref.PlanID)
	}
	counts, err := s.PlanTodoCountsByPlan(planIDs)
	if err != nil {
		return nil, err
	}
	for id, p := range best {
		c := counts[p.ref.PlanID]
		p.ref.Done, p.ref.Total = c.Done, c.Total
		out[id] = p.ref
	}
	return out, nil
}

// StageHistoryLines returns every `stage` line of one work item's journal, oldest first.
func (s *Store) StageHistoryLines(workItemID string) ([]StageJournalLine, error) {
	rows, err := s.db.Query(`SELECT j.id, j.work_item_id, '', j.kind, j.text, j.by, j.at FROM work_journal j
  WHERE j.work_item_id = ? AND j.kind = ? ORDER BY j.id`, strings.TrimSpace(workItemID), WorkJournalStage)
	if err != nil {
		return nil, fmt.Errorf("jobstore: stage history: %w", err)
	}
	defer rows.Close()
	out := make([]StageJournalLine, 0)
	for rows.Next() {
		var l StageJournalLine
		if err := rows.Scan(&l.ID, &l.WorkItemID, &l.ProjectKey, &l.Kind, &l.Text, &l.By, &l.At); err != nil {
			return nil, fmt.Errorf("jobstore: scan stage history: %w", err)
		}
		out = append(out, l)
	}
	return out, rows.Err()
}
