package httpapi

import (
	"net/http"
	"strings"
	"testing"

	"github.com/inhere/gofer/internal/config"
)

// stageBriefBody is the answer of GET /v1/work-items/{id}/stage/brief.
type stageBriefBody struct {
	Step   string `json:"step"`
	Text   string `json:"text"`
	Expect string `json:"expect"`
	Gate   struct {
		OK      bool     `json:"ok"`
		Missing []string `json:"missing"`
	} `json:"gate"`
	Workflow *struct {
		Template string            `json:"template"`
		Vars     map[string]string `json:"vars"`
	} `json:"workflow"`
}

// TestStageBriefOverHTTP: the task book of the current step, in the request's language, with
// the gate's items and the flow's fingerprint; another step is 409 and an ended flow 409 too.
func TestStageBriefOverHTTP(t *testing.T) {
	t.Parallel()
	s := newTestServer(t, testToken, false)
	var v stageViewBody
	stageCall(t, s, http.MethodPost, "/v1/work-items/stage", map[string]any{"issue": "gofer-41", "template": "small", "project": "self", "title": "brief"}, http.StatusCreated, &v)
	base := "/v1/work-items/" + v.WorkItemID + "/stage/brief"

	var b stageBriefBody
	stageCall(t, s, http.MethodGet, base, nil, http.StatusOK, &b)
	if b.Step != "doing" || b.Expect == "" || !strings.Contains(b.Text, v.WorkItemID) {
		t.Fatalf("brief = %+v", b)
	}
	if !strings.Contains(b.Text, "gofer stage done "+v.WorkItemID) {
		t.Fatalf("the brief must say how to finish:\n%s", b.Text)
	}
	if b.Gate.OK && len(b.Gate.Missing) != 0 {
		t.Fatalf("a passing gate with items: %+v", b.Gate)
	}

	// The current step named explicitly answers the same text.
	var same stageBriefBody
	stageCall(t, s, http.MethodGet, base+"?step=doing", nil, http.StatusOK, &same)
	if same.Text != b.Text || same.Expect != b.Expect {
		t.Fatalf("the current step answers another brief: %+v", same)
	}
	// Another step is a conflict: the flow is not there.
	stageCall(t, s, http.MethodGet, base+"?step=verify", nil, http.StatusConflict, nil)

	// The text follows the request language.
	resp := stageDo(t, s, http.MethodGet, base, testToken, nil, map[string]string{"Accept-Language": "zh-CN"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("zh brief = %d", resp.StatusCode)
	}
	var zh stageBriefBody
	decode(t, resp, &zh)
	if !strings.Contains(zh.Text, "门禁还缺什么") || strings.Contains(zh.Text, "What the gate still needs") {
		t.Fatalf("the zh brief fell back to English:\n%s", zh.Text)
	}

	// A finished flow has no step to hand out.
	stageCall(t, s, http.MethodPost, "/v1/work-items/"+v.WorkItemID+"/stage/drop", map[string]any{}, http.StatusOK, nil)
	stageCall(t, s, http.MethodGet, base, nil, http.StatusConflict, nil)
	// An unknown work item is 404.
	stageCall(t, s, http.MethodGet, "/v1/work-items/w-nope/stage/brief", nil, http.StatusNotFound, nil)
}

// TestStageBriefVerifyCarriesTheWorkflow: on the verify step the answer names the run the gate
// counts (template and variables), so a console can start it without building the arguments.
func TestStageBriefVerifyCarriesTheWorkflow(t *testing.T) {
	t.Parallel()
	s := newTestServerCfgWith(t, config.ServerConfig{Token: testToken}, func(cfg *config.Config) {
		p := cfg.Projects["self"]
		p.Stage = &config.ProjectStage{VerifyCmd: "make check"}
		cfg.Projects["self"] = p
	})
	var v stageViewBody
	stageCall(t, s, http.MethodPost, "/v1/work-items/stage", map[string]any{"issue": "gofer-42", "template": "small", "project": "self"}, http.StatusCreated, &v)
	stageCall(t, s, http.MethodPost, "/v1/work-items/"+v.WorkItemID+"/stage/done", nil, http.StatusOK, nil) // doing -> verify
	var b stageBriefBody
	stageCall(t, s, http.MethodGet, "/v1/work-items/"+v.WorkItemID+"/stage/brief", nil, http.StatusOK, &b)
	if b.Step != "verify" || b.Workflow == nil || b.Workflow.Template != "verify" {
		t.Fatalf("verify brief = %+v", b)
	}
	if b.Workflow.Vars["cmd"] != "make check" || b.Workflow.Vars["project"] != "self" {
		t.Fatalf("workflow vars = %+v", b.Workflow.Vars)
	}
	if !strings.Contains(b.Text, "make check") {
		t.Fatalf("the text must name the run it asks for:\n%s", b.Text)
	}
}
