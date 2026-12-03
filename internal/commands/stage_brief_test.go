package commands

import (
	"strings"
	"testing"

	"github.com/inhere/gofer/internal/client"
	"github.com/inhere/gofer/internal/config"
)

// TestStageBriefCLI: `gofer stage brief` prints the task book of the flow's current step with
// the finish command (the text follows the deployment's language, so the assertions read the
// facts, not the wording); --step names another step (the server refuses it) and --json prints
// the structure.
func TestStageBriefCLI(t *testing.T) {
	isolateConfigEnv(t)
	config.InputCfgFile = ""
	t.Cleanup(func() { config.InputCfgFile = "" })
	jobConnOpts.server, jobConnOpts.token = "", ""
	server := newPlanTestServer(t)

	// No session, no --work: the command says how to name the item.
	if out, code := stageCLI(t, server, "brief"); code == 0 || !strings.Contains(out, "--work") {
		t.Fatalf("brief with no session must point at --work (exit %d):\n%s", code, out)
	}

	out := stageCLIOK(t, server, "start", "gofer-95", "--size", "small", "--project", "self")
	id := workIDFrom(t, out)

	out = stageCLIOK(t, server, "brief", "--work", id)
	if !strings.Contains(out, "gofer stage done "+id) || !strings.Contains(out, id) {
		t.Fatalf("the brief lacks the finish command:\n%s", out)
	}
	if strings.Contains(out, `"step"`) {
		t.Fatalf("the default output must be the text, not JSON:\n%s", out)
	}

	if out, code := stageCLI(t, server, "brief", "--work", id, "--step", "verify"); code == 0 {
		t.Fatalf("a brief for another step must fail:\n%s", out)
	}

	out = stageCLIOK(t, server, "brief", "--work", id, "--json")
	if !strings.Contains(out, `"step": "doing"`) || !strings.Contains(out, `"text"`) || !strings.Contains(out, `"expect"`) {
		t.Fatalf("--json:\n%s", out)
	}

	// Inside a session with a flow, no --work finds the same flow.
	t.Setenv(client.ExplicitSessionEnv, "sess-stage-brief")
	sideClient, err := newClient("", server, "")
	if err != nil {
		t.Fatalf("newClient: %v", err)
	}
	v, err := sideClient.StageStartByIssue("gofer-96", "small", "self", "", "sess-stage-brief", "")
	if err != nil {
		t.Fatalf("start a flow for the session: %v", err)
	}
	out = stageCLIOK(t, server, "brief")
	if !strings.Contains(out, "gofer stage done "+v.WorkItemID) {
		t.Fatalf("the session's own flow brief:\n%s", out)
	}
	// The named step is the current one: the same text.
	if same := stageCLIOK(t, server, "brief", "--step", v.Step); same != out {
		t.Fatalf("the current step answered another brief:\n%s\nwant:\n%s", same, out)
	}
}
