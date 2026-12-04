package stage

import (
	"fmt"
	"log/slog"
	"strings"

	"github.com/inhere/gofer/internal/jobstore"
)

// The flows list of the flows page: every status, searchable and paged, with the facts a row
// shows (title, times, the plan, what the flow waits for) and, like ListOpen, no gate (a list
// does not run git once per row).

// Paging of a flow list that is not the default open one.
const (
	DefaultFlowLimit = 50
	MaxFlowLimit     = 200
)

// FlowQuery is what a flow list is asked for. The zero value is ListOpen's answer.
type FlowQuery struct {
	// Project keeps one project's flows ("" = every project the caller's scope allows).
	Project string
	// Status is "open" (also ""), "done", "dropped" or "all".
	Status string
	// Query keeps the flows whose work item title contains it (case-insensitive).
	Query string
	// Limit / Offset page the answer. Limit 0: the open list is not paged, every other
	// status gets DefaultFlowLimit; a Limit above MaxFlowLimit is MaxFlowLimit.
	Limit, Offset int
	// Allow, when non-nil, is the caller's project scope.
	Allow func(project string) bool
}

// FlowPlan is the plan a flow's work item links.
type FlowPlan struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Status string `json:"status"`
	Done   int    `json:"done"`
	Total  int    `json:"total"`
}

// FlowItem is one row of the flows list.
type FlowItem struct {
	View
	Title     string `json:"title"`
	CreatedAt int64  `json:"created_at"`
	// FinishedAt is when a done / dropped flow ended (0 = still in progress).
	FinishedAt int64     `json:"finished_at,omitempty"`
	Plan       *FlowPlan `json:"plan,omitempty"`
	// Waiting is the kind of 「等我」 card the flow raises now (Wait* constants); empty when it
	// waits for nobody.
	Waiting string `json:"waiting,omitempty"`
}

// FlowList is a page of flows and how many match in all.
type FlowList struct {
	Stages []FlowItem `json:"stages"`
	Total  int        `json:"total"`
}

// ListFlows answers a flow list query. Waiting comes from the same derivation as the 「等我」
// cards (Waiting, which shares and caches its work), read once for the page, not per row.
func (s *Service) ListFlows(q FlowQuery) (FlowList, error) {
	status := strings.TrimSpace(q.Status)
	switch status {
	case "", jobstore.StageListOpen, jobstore.StageDone, jobstore.StageDropped, jobstore.StageListAll:
	default:
		return FlowList{}, fmt.Errorf("%w: status %q must be open, done, dropped or all", jobstore.ErrWorkInvalid, status)
	}
	if status == "" {
		status = jobstore.StageListOpen
	}
	rows, err := s.store.ListStageRows(jobstore.StageListFilter{Project: q.Project, Status: status})
	if err != nil {
		return FlowList{}, err
	}
	needle := strings.ToLower(strings.TrimSpace(q.Query))
	kept := rows[:0]
	for _, r := range rows {
		if q.Allow != nil && !q.Allow(r.ProjectKey) {
			continue
		}
		if needle != "" && !strings.Contains(strings.ToLower(r.Title), needle) {
			continue
		}
		kept = append(kept, r)
	}
	total := len(kept)
	limit := q.Limit
	switch {
	case limit <= 0 && status == jobstore.StageListOpen:
		limit = total
	case limit <= 0:
		limit = DefaultFlowLimit
	case limit > MaxFlowLimit:
		limit = MaxFlowLimit
	}
	offset := max(q.Offset, 0)
	if offset > total {
		offset = total
	}
	page := kept[offset:min(offset+limit, total)]
	out := FlowList{Stages: make([]FlowItem, 0, len(page)), Total: total}
	if len(page) == 0 {
		return out, nil
	}
	keys := make([]jobstore.StageRunKey, 0, len(page))
	open := false
	for _, r := range page {
		keys = append(keys, jobstore.StageRunKey{WorkItemID: r.WorkItemID, Run: r.Run})
		open = open || r.Open()
	}
	plans, err := s.store.StageRunPlans(keys)
	if err != nil {
		return FlowList{}, err
	}
	waiting := map[string]string{}
	if open {
		facts, err := s.Waiting(nil)
		if err != nil {
			// The rows are still right; only the waiting marks are missing.
			slog.Warn("stage flow list: waiting facts", "err", err)
		}
		for _, f := range facts {
			waiting[f.WorkItemID] = f.Kind
		}
	}
	for _, r := range page {
		it := FlowItem{View: s.viewOf(r.WorkStage, r.ProjectKey), Title: r.Title, CreatedAt: r.CreatedAt, Waiting: waiting[r.WorkItemID]}
		if !r.Open() {
			it.Waiting = ""
			it.FinishedAt = r.UpdatedAt
		}
		if p, ok := plans[jobstore.StageRunKey{WorkItemID: r.WorkItemID, Run: r.Run}]; ok {
			it.Plan = &FlowPlan{ID: p.PlanID, Title: p.Title, Status: p.Status, Done: p.Done, Total: p.Total}
		}
		out.Stages = append(out.Stages, it)
	}
	return out, nil
}
