package commands

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/inhere/gofer/internal/client"
	"github.com/inhere/gofer/internal/config"
)

func TestPlanCreateSendsFlowArgsAndPrintsHints(t *testing.T) {
	isolateConfigEnv(t)
	config.InputCfgFile = ""
	jobConnOpts.server, jobConnOpts.token = "", ""
	resetPlanCreateOpts(t)

	var got map[string]any
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/plans" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.Error(w, "unexpected", http.StatusNotFound)
			return
		}
		got = map[string]any{}
		_ = json.NewDecoder(r.Body).Decode(&got)
		_ = json.NewEncoder(w).Encode(client.Plan{PlanID: "plan-flow-1", Status: "open", Leader: "off",
			Flow: &client.PlanFlowLink{WorkItemID: "w-1", Linked: true, Step: "design", Hints: []string{"plan linked to work item w-1 (flow at design)"}}})
	}))
	defer ts.Close()

	out, code := runPlanCLI(t, "plan", "create", "--server", ts.URL, "--no-supervisor", "--issue", "gofer-5abc", "--no-stage-hint")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	if got["issue"] != "gofer-5abc" || got["no_stage_hint"] != true {
		t.Fatalf("request body = %v", got)
	}
	if !strings.Contains(out, "hint: plan linked to work item w-1 (flow at design)") {
		t.Fatalf("output = %q", out)
	}
}
