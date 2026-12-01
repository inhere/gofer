package commands

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inhere/gofer/internal/client"
	"github.com/inhere/gofer/internal/config"
)

// TestStageStartTakesTheTitleFromTheLocalTracker: the server cannot read the tracker of a
// nested repository, so `stage start` sends the issue's title it reads locally; an issue the
// local tracker does not have keeps the id as the title.
func TestStageStartTakesTheTitleFromTheLocalTracker(t *testing.T) {
	isolateConfigEnv(t)
	config.InputCfgFile = ""
	t.Cleanup(func() { config.InputCfgFile = "" })
	jobConnOpts.server, jobConnOpts.token = "", ""
	server := newPlanTestServer(t)

	trackerDir := filepath.Join(".gofer", "tracker")
	if err := os.MkdirAll(trackerDir, 0o755); err != nil {
		t.Fatal(err)
	}
	issue := `{"id":"demo-1","title":"fix a typo","type":"task","status":"open","priority":2}` + "\n"
	if err := os.WriteFile(filepath.Join(trackerDir, "issues.jsonl"), []byte(issue), 0o600); err != nil {
		t.Fatal(err)
	}

	id := workIDFrom(t, stageCLIOK(t, server, "start", "demo-1", "--size", "small", "--project", "self"))
	cli := client.New(server, "")
	d, err := cli.GetWorkItem(id)
	if err != nil {
		t.Fatal(err)
	}
	if got := d.Title; got != "demo-1 fix a typo" {
		t.Fatalf("work item title = %q, want the local issue title", got)
	}
	if got := localIssueTitle("demo-404"); got != "" {
		t.Fatalf("unknown issue must give no title, got %q", got)
	}
}

// TestStageWorkIDPositional: <work-id> is the same as --work; two different ones are refused.
func TestStageWorkIDPositional(t *testing.T) {
	isolateConfigEnv(t)
	config.InputCfgFile = ""
	t.Cleanup(func() { config.InputCfgFile = "" })
	jobConnOpts.server, jobConnOpts.token = "", ""
	server := newPlanTestServer(t)

	id := workIDFrom(t, stageCLIOK(t, server, "start", "demo-2", "--size", "small", "--project", "self"))
	if out := stageCLIOK(t, server, "status", id); !strings.Contains(out, id) || !strings.Contains(out, "doing ▶") {
		t.Fatalf("status <work-id>:\n%s", out)
	}
	if out := stageCLIOK(t, server, "status", id, "--work", id); !strings.Contains(out, id) {
		t.Fatalf("same id twice is fine:\n%s", out)
	}
	if out, code := stageCLI(t, server, "status", id, "--work", "w-0000000000"); code == 0 || !strings.Contains(out, "given twice") {
		t.Fatalf("different ids must be refused (exit %d):\n%s", code, out)
	}
	if out := stageCLIOK(t, server, "blocked", id, "--reason", "waiting"); !strings.Contains(out, "blocked: waiting") {
		t.Fatalf("blocked <work-id>:\n%s", out)
	}
	if out := stageCLIOK(t, server, "level", "remind", id); !strings.Contains(out, "level remind") {
		t.Fatalf("level <level> <work-id>:\n%s", out)
	}
	if out := stageCLIOK(t, server, "drop", id); !strings.Contains(out, "dropped") {
		t.Fatalf("drop <work-id>:\n%s", out)
	}
}
