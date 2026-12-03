package jobstore

import (
	"encoding/json"
	"fmt"
	"strings"
)

// PlanFlow is the flow a plan belongs to: the work item that links the plan and, when that
// item carries a stage flow, where the flow stands.
type PlanFlow struct {
	WorkItemID string
	Title      string
	// Status is the flow's status (active / blocked / done / dropped) when the item has a
	// flow, else the work item's own status.
	Status string
	// Step is the current step's name and Steps the flow's steps; both are empty without a flow.
	Step  string
	Steps []string
}

// PlanFlows maps each plan id to the flow of the work item that links it (a work link of kind
// plan), in one grouped query per chunk of ids. A plan no work item links is absent. Of
// several linking items one with a flow wins over one without, then one whose flow's current
// run made the link over one that linked it in an earlier run, then the newest link;
// merged-away items are skipped.
func (s *Store) PlanFlows(planIDs []string) (map[string]PlanFlow, error) {
	out := make(map[string]PlanFlow)
	type pick struct {
		flow   PlanFlow
		staged bool
		inRun  bool
		at     int64
	}
	best := make(map[string]pick)
	for start := 0; start < len(planIDs); start += todoCountsChunk {
		chunk := planIDs[start:min(start+todoCountsChunk, len(planIDs))]
		args := make([]any, 0, len(chunk)+1)
		args = append(args, WorkLinkPlan)
		for _, id := range chunk {
			args = append(args, id)
		}
		rows, err := s.db.Query(`SELECT l.ref, l.created_at, w.id, w.title, w.status, s.work_item_id IS NOT NULL,
  COALESCE(s.steps_json, ''), COALESCE(s.step, 0), COALESCE(s.status, ''), l.stage_run, COALESCE(s.run, 0)
  FROM work_links l JOIN work_items w ON w.id = l.work_item_id LEFT JOIN work_stages s ON s.work_item_id = w.id
  WHERE l.kind = ? AND w.merged_into = '' AND l.ref IN (`+strings.TrimSuffix(strings.Repeat("?,", len(chunk)), ",")+`)`, args...)
		if err != nil {
			return nil, fmt.Errorf("jobstore: plan flows: %w", err)
		}
		for rows.Next() {
			var (
				ref, id, title, status, stepsJSON, stageStatus string
				at                                             int64
				staged                                         bool
				step, stamp, run                               int
			)
			if err := rows.Scan(&ref, &at, &id, &title, &status, &staged, &stepsJSON, &step, &stageStatus, &stamp, &run); err != nil {
				_ = rows.Close()
				return nil, fmt.Errorf("jobstore: scan plan flow: %w", err)
			}
			f := PlanFlow{WorkItemID: id, Title: title, Status: status}
			if staged {
				f.Status = stageStatus
				_ = json.Unmarshal([]byte(stepsJSON), &f.Steps)
				if step >= 0 && step < len(f.Steps) {
					f.Step = f.Steps[step]
				}
			}
			inRun := staged && RunMatches(stamp, run)
			if cur, ok := best[ref]; ok && (cur.staged && !staged || cur.staged == staged && (cur.inRun && !inRun ||
				cur.inRun == inRun && (cur.at > at || cur.at == at && cur.flow.WorkItemID < id))) {
				continue
			}
			best[ref] = pick{flow: f, staged: staged, inRun: inRun, at: at}
		}
		err = rows.Err()
		_ = rows.Close()
		if err != nil {
			return nil, fmt.Errorf("jobstore: plan flows: %w", err)
		}
	}
	for ref, p := range best {
		out[ref] = p.flow
	}
	return out, nil
}
