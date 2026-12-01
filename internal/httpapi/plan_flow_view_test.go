package httpapi

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/inhere/gofer/internal/jobstore"
)

type planFlowWire struct {
	PlanID   string `json:"plan_id"`
	WorkItem *struct {
		ID     string   `json:"id"`
		Title  string   `json:"title"`
		Step   string   `json:"step"`
		Steps  []string `json:"steps"`
		Status string   `json:"status"`
	} `json:"work_item"`
}

// TestPlanCarriesTheFlowItBelongsTo: a plan linked from a work item with a stage flow carries
// work_item (id, title, step, steps, status) in both the detail and the list; a plan no work
// item links omits the field.
func TestPlanCarriesTheFlowItBelongsTo(t *testing.T) {
	t.Parallel()
	s := newTestServer(t, testToken, false)
	linked := createDriverPlan(t, s, "plan-flow-linked")
	plain := createDriverPlan(t, s, "plan-flow-plain")

	meta := s.jobs.Meta()
	w, err := meta.CreateWorkItem(jobstore.WorkItemInput{Title: "ship the export", ProjectKey: "self", By: "human:a"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := meta.AddWorkLink(w.ID, jobstore.WorkLinkPlan, linked, "human:a"); err != nil {
		t.Fatal(err)
	}
	steps := []string{"design", "review", "plan", "doing", "verify", "done"}
	if _, err := meta.StartWorkStage(jobstore.WorkStage{WorkItemID: w.ID, Template: "feature", Steps: steps}, "human:a"); err != nil {
		t.Fatal(err)
	}

	resp := do(t, s, http.MethodGet, "/v1/plans/"+linked, testToken, nil)
	var one planFlowWire
	if err := json.Unmarshal([]byte(readBody(t, resp)), &one); err != nil {
		t.Fatal(err)
	}
	if one.WorkItem == nil || one.WorkItem.ID != w.ID || one.WorkItem.Title != "ship the export" || one.WorkItem.Step != "design" ||
		!slices.Equal(one.WorkItem.Steps, steps) || one.WorkItem.Status != jobstore.StageActive {
		t.Fatalf("detail work_item = %+v", one.WorkItem)
	}
	resp = do(t, s, http.MethodGet, "/v1/plans/"+plain, testToken, nil)
	if body := readBody(t, resp); json.Valid([]byte(body)) && containsKey(t, body, "work_item") {
		t.Fatalf("a plan of no flow must omit work_item: %s", body)
	}

	resp = do(t, s, http.MethodGet, "/v1/plans", testToken, nil)
	var page struct {
		Plans []planFlowWire `json:"plans"`
	}
	if err := json.Unmarshal([]byte(readBody(t, resp)), &page); err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, p := range page.Plans {
		got[p.PlanID] = p.WorkItem != nil
		if p.PlanID == linked && (p.WorkItem == nil || p.WorkItem.ID != w.ID || p.WorkItem.Step != "design") {
			t.Fatalf("list work_item = %+v", p.WorkItem)
		}
	}
	if !got[linked] || got[plain] {
		t.Fatalf("list carries work_item only on the linked plan: %v", got)
	}
}

func containsKey(t *testing.T, body, key string) bool {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		t.Fatal(err)
	}
	_, ok := m[key]
	return ok
}
