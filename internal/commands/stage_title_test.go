package commands

import (
	"os"
	"path/filepath"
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
