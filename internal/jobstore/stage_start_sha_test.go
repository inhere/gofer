package jobstore

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"
)

// A database written by the previous release has no work_stages.start_sha: opening it adds
// the column, an older flow reads back with an empty start commit, and a new flow keeps it.
func TestOpenUpgradeAddsWorkStageStartSHA(t *testing.T) {
	ddl, err := os.ReadFile(filepath.Join("testdata", "schema-v0.224.0.sql"))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "gofer.db")
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(string(ddl)); err != nil {
		_ = raw.Close()
		t.Fatal(err)
	}
	if _, err := raw.Exec(`INSERT INTO work_stages(work_item_id, template, steps_json, repo) VALUES ('old1', 'feature', '["design","done"]', 'sub')`); err != nil {
		_ = raw.Close()
		t.Fatalf("seed an old flow: %v", err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatalf("open the upgraded database: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	old, ok, err := s.GetWorkStage("old1")
	if err != nil || !ok {
		t.Fatalf("read the old flow: ok=%v err=%v", ok, err)
	}
	if old.StartSHA != "" || old.Repo != "sub" {
		t.Fatalf("old flow = start_sha %q repo %q, want empty / sub", old.StartSHA, old.Repo)
	}
	it, err := s.CreateWorkItem(WorkItemInput{Title: "t", Source: WorkOriginHuman})
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.StartWorkStage(WorkStage{WorkItemID: it.ID, Template: "feature", Steps: []string{"design", "done"}, StartSHA: "abc1234"}, "t")
	if err != nil {
		t.Fatal(err)
	}
	if got.StartSHA != "abc1234" {
		t.Fatalf("start_sha = %q, want abc1234", got.StartSHA)
	}
}
