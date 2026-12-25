package httpapi

import (
	"net/http"
	"strings"
	"testing"

	"github.com/inhere/gofer/internal/config"
)

// TestStageRunsOverHTTP: a flow started again after it finished is run 2; ?run= reads an
// earlier run (a read-only view and its own timeline), the lists carry the run, and the run 1
// fingerprint is refused by every write on run 2.
func TestStageRunsOverHTTP(t *testing.T) {
	t.Parallel()
	s := newTestServerCfgWith(t, config.ServerConfig{Token: testToken}, nil)
	var v1 stageViewBody
	stageCall(t, s, http.MethodPost, "/v1/work-items/stage", map[string]any{"issue": "gofer-61", "template": "small", "project": "self", "title": "runs"}, http.StatusCreated, &v1)
	base := "/v1/work-items/" + v1.WorkItemID + "/stage"

	var cur struct {
		stageViewBody
		Fingerprint string `json:"fingerprint"`
		Run         int    `json:"run"`
		Runs        int    `json:"runs"`
	}
	stageCall(t, s, http.MethodGet, base, nil, http.StatusOK, &cur)
	if cur.Run != 1 || !strings.HasPrefix(cur.Fingerprint, "r1.s0.") {
		t.Fatalf("run 1 view = run %d fingerprint %q", cur.Run, cur.Fingerprint)
	}
	fp1 := cur.Fingerprint
	stageCall(t, s, http.MethodPost, base+"/drop", map[string]any{"reason": "first run over"}, http.StatusOK, nil)

	var v2 stageViewBody
	stageCall(t, s, http.MethodPost, base, map[string]any{"template": "small"}, http.StatusCreated, &v2)
	stageCall(t, s, http.MethodPost, base+"/blocked", map[string]any{"reason": "second run wait"}, http.StatusOK, nil)

	stageCall(t, s, http.MethodGet, base, nil, http.StatusOK, &cur)
	if cur.Run != 2 || cur.Runs != 2 || cur.Status != "blocked" {
		t.Fatalf("current view = %+v", cur)
	}
	var old struct {
		stageViewBody
		Run  int `json:"run"`
		Runs int `json:"runs"`
	}
	stageCall(t, s, http.MethodGet, base+"?run=1", nil, http.StatusOK, &old)
	if old.Run != 1 || old.Status != "dropped" || old.Gate != nil || old.Runs != 2 {
		t.Fatalf("run 1 view = %+v", old)
	}
	stageCall(t, s, http.MethodGet, base+"?run=9", nil, http.StatusNotFound, nil)
	stageCall(t, s, http.MethodGet, base+"?run=x", nil, http.StatusBadRequest, nil)

	var h struct {
		Run    int `json:"run"`
		Runs   int `json:"runs"`
		Events []struct {
			Kind   string `json:"kind"`
			Reason string `json:"reason"`
		} `json:"events"`
	}
	stageCall(t, s, http.MethodGet, base+"/history?run=1", nil, http.StatusOK, &h)
	if h.Run != 1 || h.Runs != 2 || len(h.Events) != 2 || h.Events[1].Kind != "dropped" || h.Events[1].Reason != "first run over" {
		t.Fatalf("run 1 history = %+v", h)
	}
	stageCall(t, s, http.MethodGet, base+"/history", nil, http.StatusOK, &h)
	if h.Run != 2 || len(h.Events) != 2 || h.Events[1].Kind != "blocked" || h.Events[1].Reason != "second run wait" {
		t.Fatalf("default (current) history = %+v", h)
	}
	stageCall(t, s, http.MethodGet, base+"/history?run=3", nil, http.StatusNotFound, nil)

	// Every write refuses the run 1 fingerprint.
	for _, w := range []string{"/done", "/back", "/approve", "/drop", "/finish"} {
		stageCall(t, s, http.MethodPost, base+w, map[string]any{"expect": fp1, "reason": "x"}, http.StatusConflict, nil)
	}
	stageCall(t, s, http.MethodGet, base, nil, http.StatusOK, &cur)
	if cur.Status != "blocked" {
		t.Fatalf("a stale write moved the flow: %+v", cur)
	}

	// The lists: done / dropped include the earlier run, each row with its run.
	var l struct {
		Stages []struct {
			WorkItemID string `json:"work_item_id"`
			Run        int    `json:"run"`
			Status     string `json:"status"`
		} `json:"stages"`
		Total int `json:"total"`
	}
	stageCall(t, s, http.MethodGet, "/v1/work-items/stages?status=dropped", nil, http.StatusOK, &l)
	if l.Total != 1 || l.Stages[0].Run != 1 || l.Stages[0].Status != "dropped" {
		t.Fatalf("dropped list = %+v", l)
	}
	stageCall(t, s, http.MethodGet, "/v1/work-items/stages", nil, http.StatusOK, &l)
	if l.Total != 1 || l.Stages[0].Run != 2 {
		t.Fatalf("open list = %+v", l)
	}
	stageCall(t, s, http.MethodGet, "/v1/work-items/stages?status=all", nil, http.StatusOK, &l)
	if l.Total != 2 {
		t.Fatalf("all list = %+v", l)
	}
}
