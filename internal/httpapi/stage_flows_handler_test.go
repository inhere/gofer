package httpapi

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/stage"
)

type flowListBody struct {
	Stages []struct {
		WorkItemID string `json:"work_item_id"`
		ProjectKey string `json:"project_key"`
		Title      string `json:"title"`
		Status     string `json:"status"`
		CreatedAt  int64  `json:"created_at"`
		Waiting    string `json:"waiting"`
	} `json:"stages"`
	Total int `json:"total"`
}

// seedCeilingFlows starts one flow in each of p1 and p2 and returns their work item ids.
func seedCeilingFlows(t *testing.T, s *Server) (p1, p2 string) {
	t.Helper()
	svc := s.stages()
	for proj, dst := range map[string]*string{"p1": &p1, "p2": &p2} {
		v, err := svc.Start(stage.StartInput{Issue: "gofer-" + proj, Template: stage.TemplateSmall, ProjectKey: proj, Title: "flow of " + proj, By: "human:a"})
		if err != nil {
			t.Fatal(err)
		}
		*dst = v.WorkItemID
	}
	return p1, p2
}

// TestStageListFiltersByCallerScope: a caller whose access is limited to some projects sees
// only those projects' flows from the list, with or without ?project=, and the total counts
// only what it may see; asking for another project outright is 404.
func TestStageListFiltersByCallerScope(t *testing.T) {
	t.Parallel()
	s := newCeilingServer(t)
	grantAll(s)
	p1, p2 := seedCeilingFlows(t, s)

	for _, path := range []string{"/v1/work-items/stages", "/v1/work-items/stages?status=all", "/v1/work-items/stages?project=p1"} {
		status, body := ceilReq(t, s, ceilTokLim, http.MethodGet, path, nil)
		if status != http.StatusOK {
			t.Fatalf("GET %s as lim = %d: %s", path, status, body)
		}
		var l flowListBody
		mustUnmarshal(t, body, &l)
		if len(l.Stages) != 1 || l.Stages[0].WorkItemID != p1 || l.Total != 1 {
			t.Fatalf("GET %s as lim = %+v, want only the p1 flow", path, l)
		}
	}
	if status, body := ceilReq(t, s, ceilTokLim, http.MethodGet, "/v1/work-items/stages?project=p2", nil); status != http.StatusNotFound {
		t.Fatalf("GET project=p2 as lim = %d, want 404: %s", status, body)
	}

	status, body := ceilReq(t, s, ceilTokPlain, http.MethodGet, "/v1/work-items/stages", nil)
	if status != http.StatusOK {
		t.Fatalf("GET as plain = %d: %s", status, body)
	}
	var l flowListBody
	mustUnmarshal(t, body, &l)
	if l.Total != 2 || len(l.Stages) != 2 {
		t.Fatalf("plain caller sees %+v, want both flows (%s, %s)", l, p1, p2)
	}
}

// TestStageListParams: status / q / limit / offset and the extra row fields over HTTP; a bad
// value is 400 and the bare call keeps the old shape (in-progress flows, all of them).
func TestStageListParams(t *testing.T) {
	t.Parallel()
	s := newTestServerCfgWith(t, config.ServerConfig{Token: testToken}, nil)
	var a, b stageViewBody
	stageCall(t, s, http.MethodPost, "/v1/work-items/stage", map[string]any{"issue": "gofer-31", "project": "self", "title": "Search Me"}, http.StatusCreated, &a)
	stageCall(t, s, http.MethodPost, "/v1/work-items/stage", map[string]any{"issue": "gofer-32", "project": "self", "title": "other"}, http.StatusCreated, &b)
	stageCall(t, s, http.MethodPost, "/v1/work-items/"+b.WorkItemID+"/stage/drop", map[string]any{"reason": "x"}, http.StatusOK, nil)

	var l flowListBody
	stageCall(t, s, http.MethodGet, "/v1/work-items/stages", nil, http.StatusOK, &l)
	if l.Total != 1 || len(l.Stages) != 1 || l.Stages[0].WorkItemID != a.WorkItemID || l.Stages[0].Title != "Search Me" || l.Stages[0].CreatedAt == 0 {
		t.Fatalf("bare list = %+v", l)
	}
	stageCall(t, s, http.MethodGet, "/v1/work-items/stages?status=dropped", nil, http.StatusOK, &l)
	if l.Total != 1 || l.Stages[0].WorkItemID != b.WorkItemID || l.Stages[0].Status != "dropped" {
		t.Fatalf("dropped list = %+v", l)
	}
	stageCall(t, s, http.MethodGet, "/v1/work-items/stages?status=all&q=search&limit=1&offset=0", nil, http.StatusOK, &l)
	if l.Total != 1 || len(l.Stages) != 1 || l.Stages[0].WorkItemID != a.WorkItemID {
		t.Fatalf("q list = %+v", l)
	}
	stageCall(t, s, http.MethodGet, "/v1/work-items/stages?status=all&limit=1&offset=1", nil, http.StatusOK, &l)
	if l.Total != 2 || len(l.Stages) != 1 {
		t.Fatalf("paged list = %+v", l)
	}
	for _, bad := range []string{"status=nope", "limit=x", "offset=-1"} {
		stageCall(t, s, http.MethodGet, "/v1/work-items/stages?"+bad, nil, http.StatusBadRequest, nil)
	}
}

// TestStageHistoryRoute: the timeline of a flow over HTTP, 404 for a missing flow, and the
// same scope rule as the flow itself (a limited caller cannot read another project's).
func TestStageHistoryRoute(t *testing.T) {
	t.Parallel()
	s := newCeilingServer(t)
	grantAll(s)
	p1, p2 := seedCeilingFlows(t, s)
	if _, err := s.stages().Drop(p1, "enough", "human:a"); err != nil {
		t.Fatal(err)
	}

	var h struct {
		WorkItemID string `json:"work_item_id"`
		Events     []struct {
			Kind   string `json:"kind"`
			Step   string `json:"step"`
			Reason string `json:"reason"`
		} `json:"events"`
	}
	status, body := ceilReq(t, s, ceilTokLim, http.MethodGet, "/v1/work-items/"+p1+"/stage/history", nil)
	if status != http.StatusOK {
		t.Fatalf("history as lim = %d: %s", status, body)
	}
	mustUnmarshal(t, body, &h)
	if h.WorkItemID != p1 || len(h.Events) != 2 || h.Events[0].Kind != "start" || h.Events[1].Kind != "dropped" || h.Events[1].Reason != "enough" {
		t.Fatalf("history = %+v", h)
	}
	if status, body := ceilReq(t, s, ceilTokLim, http.MethodGet, "/v1/work-items/"+p2+"/stage/history", nil); status != http.StatusNotFound {
		t.Fatalf("history of p2 as lim = %d, want 404: %s", status, body)
	}
	if status, body := ceilReq(t, s, ceilTokPlain, http.MethodGet, "/v1/work-items/w-nope/stage/history", nil); status != http.StatusNotFound {
		t.Fatalf("history of nothing = %d, want 404: %s", status, body)
	}
}

func mustUnmarshal(t *testing.T, body string, out any) {
	t.Helper()
	if err := json.Unmarshal([]byte(body), out); err != nil {
		t.Fatalf("decode %q: %v", body, err)
	}
}
