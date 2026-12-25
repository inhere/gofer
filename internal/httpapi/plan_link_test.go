package httpapi

import (
	"net/http"
	"strings"
	"testing"
)

type planCreateFlowBody struct {
	PlanID string `json:"plan_id"`
	Flow   *struct {
		WorkItemID string   `json:"work_item_id"`
		Linked     bool     `json:"linked"`
		Step       string   `json:"step"`
		Hints      []string `json:"hints"`
	} `json:"flow"`
}

func TestCreatePlanLinksToTheFlowOfItsIssue(t *testing.T) {
	t.Parallel()
	s := newTestServer(t, testToken, false)
	var v stageViewBody
	stageCall(t, s, http.MethodPost, "/v1/work-items/stage", map[string]any{"issue": "gofer-5abc", "template": "feature", "project": "self", "title": "t"}, http.StatusCreated, &v)

	var p planCreateFlowBody
	stageCall(t, s, http.MethodPost, "/v1/plans", map[string]any{"title": "p", "issue": "gofer-5abc"}, http.StatusOK, &p)
	if p.Flow == nil || !p.Flow.Linked || p.Flow.WorkItemID != v.WorkItemID || p.Flow.Step != "design" {
		t.Fatalf("flow = %+v", p.Flow)
	}
	if !strings.Contains(strings.Join(p.Flow.Hints, "\n"), "still at design") {
		t.Fatalf("hints = %v", p.Flow.Hints)
	}
	// The plan page reads the flow back through GET.
	var got struct {
		WorkItem *struct {
			ID string `json:"id"`
		} `json:"work_item"`
	}
	stageCall(t, s, http.MethodGet, "/v1/plans/"+p.PlanID, nil, http.StatusOK, &got)
	if got.WorkItem == nil || got.WorkItem.ID != v.WorkItemID {
		t.Fatalf("plan work_item = %+v", got.WorkItem)
	}

	// By work item id, and an unknown work item is refused without creating a plan.
	var p2 planCreateFlowBody
	stageCall(t, s, http.MethodPost, "/v1/plans", map[string]any{"title": "p2", "work_item_id": v.WorkItemID}, http.StatusOK, &p2)
	if p2.Flow == nil || !p2.Flow.Linked {
		t.Fatalf("flow = %+v", p2.Flow)
	}
	stageCall(t, s, http.MethodPost, "/v1/plans", map[string]any{"plan_id": "plan-nolink-1", "work_item_id": "nope"}, http.StatusNotFound, nil)
	stageCall(t, s, http.MethodGet, "/v1/plans/plan-nolink-1", nil, http.StatusNotFound, nil)

	// Without arguments nothing is linked.
	var p3 planCreateFlowBody
	stageCall(t, s, http.MethodPost, "/v1/plans", map[string]any{"title": "p3", "description": "for gofer-5abc"}, http.StatusOK, &p3)
	if p3.Flow == nil || p3.Flow.Linked || len(p3.Flow.Hints) != 1 || !strings.Contains(p3.Flow.Hints[0], "work link") {
		t.Fatalf("flow = %+v", p3.Flow)
	}
}
