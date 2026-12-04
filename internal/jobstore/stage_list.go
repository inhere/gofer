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
// gone is not listed. Finished runs of a work item whose flow was started again are listed
// too (each with its Run), except in the open listing, which reads the runs in progress.
func (s *Store) ListStageRows(f StageListFilter) ([]StageListRow, error) {
	from := selectStageCols
	var where []string
	var args []any
	switch st := strings.TrimSpace(f.Status); st {
	case "", StageListOpen:
		where = append(where, `s.status IN ('active','blocked')`)
	case StageListAll:
		from += ` UNION ALL ` + selectStageRunCols
	default:
		from += ` UNION ALL ` + selectStageRunCols
		where = append(where, `s.status = ?`)
		args = append(args, st)
	}
	q := `SELECT s.*, i.title, i.project_key FROM (` + from + `) s JOIN work_items i ON i.id = s.work_item_id`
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
// skipped. A work item that links no plan is absent. It answers for the item's current run;
// StageRunPlans answers for a given run.
func (s *Store) StagePlans(workItemIDs []string) (map[string]StagePlanRef, error) {
	keys := make([]StageRunKey, 0, len(workItemIDs))
	for _, id := range workItemIDs {
		keys = append(keys, StageRunKey{WorkItemID: id})
	}
	byKey, err := s.StageRunPlans(keys)
	if err != nil {
		return nil, err
	}
	out := make(map[string]StagePlanRef, len(byKey))
	for k, v := range byKey {
		out[k.WorkItemID] = v
	}
	return out, nil
}

// StageRunKey names one run of a work item's flow; Run 0 = the item's current run.
type StageRunKey struct {
	WorkItemID string
	Run        int
}

// StageRunPlans is StagePlans for the given runs. For the item's current run (or Run 0) the
// rule is StagePlans'. For an archived run only the plan links of that run count: a run that
// linked no plan has none, whatever the current run links.
func (s *Store) StageRunPlans(keys []StageRunKey) (map[StageRunKey]StagePlanRef, error) {
	out := make(map[StageRunKey]StagePlanRef)
	type pick struct {
		ref   StagePlanRef
		at    int64
		inRun bool
	}
	best := make(map[StageRunKey]pick)
	wanted := make(map[string][]int)
	var ids []string
	for _, k := range keys {
		if _, ok := wanted[k.WorkItemID]; !ok {
			ids = append(ids, k.WorkItemID)
		}
		wanted[k.WorkItemID] = append(wanted[k.WorkItemID], k.Run)
	}
	for start := 0; start < len(ids); start += todoCountsChunk {
		chunk := ids[start:min(start+todoCountsChunk, len(ids))]
		args := make([]any, 0, len(chunk)+1)
		args = append(args, WorkLinkPlan)
		for _, id := range chunk {
			args = append(args, id)
		}
		rows, err := s.db.Query(`SELECT l.work_item_id, l.ref, l.created_at, COALESCE(p.title, ''), p.status,
  l.stage_run, COALESCE((SELECT run FROM work_stages ws WHERE ws.work_item_id = l.work_item_id), 0)
  FROM work_links l JOIN plans p ON p.plan_id = l.ref
  WHERE l.kind = ? AND l.work_item_id IN (`+strings.TrimSuffix(strings.Repeat("?,", len(chunk)), ",")+`)`, args...)
		if err != nil {
			return nil, fmt.Errorf("jobstore: stage plans: %w", err)
		}
		for rows.Next() {
			var (
				id, planID, title, status string
				at                        int64
				stamp, cur                int
			)
			if err := rows.Scan(&id, &planID, &at, &title, &status, &stamp, &cur); err != nil {
				_ = rows.Close()
				return nil, fmt.Errorf("jobstore: scan stage plan: %w", err)
			}
			for _, want := range wanted[id] {
				run, archived := cur, false
				if want > 0 && want < cur {
					run, archived = want, true
				}
				inRun := run > 0 && RunMatches(stamp, run)
				if archived && !inRun {
					continue
				}
				k := StageRunKey{WorkItemID: id, Run: want}
				if b, ok := best[k]; ok && (b.inRun && !inRun || b.inRun == inRun && (b.at > at || b.at == at && b.ref.PlanID < planID)) {
					continue
				}
				best[k] = pick{ref: StagePlanRef{PlanID: planID, Title: title, Status: status}, at: at, inRun: inRun}
			}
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
	for k, p := range best {
		c := counts[p.ref.PlanID]
		p.ref.Done, p.ref.Total = c.Done, c.Total
		out[k] = p.ref
	}
	return out, nil
}

// StageHistoryLines returns the `stage` lines of run `run` of one work item's flow, oldest
// first, each with its structured event (Data, "" for a line written before events existed).
// Lines stamped with no run (written before runs existed) belong to the first run.
func (s *Store) StageHistoryLines(workItemID string, run int) ([]StageJournalLine, error) {
	rows, err := s.db.Query(`SELECT j.id, j.work_item_id, '', j.kind, j.text, j.by, j.at, j.data FROM work_journal j
  WHERE j.work_item_id = ? AND j.kind = ? AND (j.stage_run = ? OR (? = 1 AND j.stage_run = 0)) ORDER BY j.id`,
		strings.TrimSpace(workItemID), WorkJournalStage, run, run)
	if err != nil {
		return nil, fmt.Errorf("jobstore: stage history: %w", err)
	}
	defer rows.Close()
	out := make([]StageJournalLine, 0)
	for rows.Next() {
		var l StageJournalLine
		if err := rows.Scan(&l.ID, &l.WorkItemID, &l.ProjectKey, &l.Kind, &l.Text, &l.By, &l.At, &l.Data); err != nil {
			return nil, fmt.Errorf("jobstore: scan stage history: %w", err)
		}
		out = append(out, l)
	}
	return out, rows.Err()
}
