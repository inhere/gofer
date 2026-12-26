package mcpserver

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/inhere/gofer/internal/client"
)

func TestCreatePlanFlowArgsNeedAnHTTPBackend(t *testing.T) {
	session, _ := connect(t)
	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "gofer_create_plan",
		Arguments: map[string]any{"title": "p", "issue": "gofer-5abc"},
	})
	if err == nil && (res == nil || !res.IsError) {
		t.Fatalf("a local backend must refuse flow arguments, got %+v", res)
	}
}

func TestClientBackendPlanFlowRidesTheCreate(t *testing.T) {
	var got map[string]any
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/plans" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.Error(w, "unexpected", http.StatusNotFound)
			return
		}
		got = map[string]any{}
		_ = json.NewDecoder(r.Body).Decode(&got)
		_ = json.NewEncoder(w).Encode(client.Plan{PlanID: "plan-1", Status: "open",
			Flow: &client.PlanFlowLink{WorkItemID: "w-1", Linked: true}})
	}))
	defer ts.Close()
	var b Backend = &clientBackend{cli: client.New(ts.URL, "tok")}
	fb, ok := b.(planFlowBackend)
	if !ok {
		t.Fatal("client backend must carry flow arguments")
	}
	pv, err := fb.WithPlanFlow("gofer-5abc", "", true).CreatePlan("t", "d")
	if err != nil {
		t.Fatal(err)
	}
	if got["issue"] != "gofer-5abc" || got["no_stage_hint"] != true {
		t.Fatalf("body = %v", got)
	}
	if pv.Flow == nil || !pv.Flow.Linked || pv.Flow.WorkItemID != "w-1" {
		t.Fatalf("view = %+v", pv)
	}
}
