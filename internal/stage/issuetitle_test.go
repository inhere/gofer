package stage

import (
	"os"
	"path/filepath"
	"testing"
)

// TestStartTitleFromDiskTrackers: the server cannot see a tracker nobody synced, so the title
// of an issue the mirror does not know is read from the trackers on disk under the project
// root — its own and those of the nested repositories below it.
func TestStartTitleFromDiskTrackers(t *testing.T) {
	w := newNestedWorld(t)
	if err := os.MkdirAll(filepath.Join(w.repo, ".gofer", "tracker"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(w.inner, ".gofer", "tracker"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeIssues := func(dir, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "issues.jsonl"), []byte(body+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeIssues(filepath.Join(w.repo, ".gofer", "tracker"), `{"id":"gofer-root1","title":"Root title","type":"task","status":"open"}`)
	writeIssues(filepath.Join(w.inner, ".gofer", "tracker"), `{"id":"gofer-9abc","title":"Nested title","type":"task","status":"open"}`)

	v, err := w.svc.Start(StartInput{Issue: "gofer-9abc", Template: TemplateSmall, ProjectKey: "p", By: "human:a"})
	if err != nil {
		t.Fatal(err)
	}
	if it, _, _ := w.store.GetWorkItem(v.WorkItemID); it.Title != "gofer-9abc Nested title" {
		t.Fatalf("nested title = %q", it.Title)
	}
	v2, err := w.svc.Start(StartInput{Issue: "gofer-root1", Template: TemplateSmall, ProjectKey: "p", By: "human:a"})
	if err != nil {
		t.Fatal(err)
	}
	if it, _, _ := w.store.GetWorkItem(v2.WorkItemID); it.Title != "gofer-root1 Root title" {
		t.Fatalf("root title = %q", it.Title)
	}
	// An issue no tracker knows keeps the bare id.
	v3, err := w.svc.Start(StartInput{Issue: "gofer-0000", Template: TemplateSmall, ProjectKey: "p", By: "human:a"})
	if err != nil {
		t.Fatal(err)
	}
	if it, _, _ := w.store.GetWorkItem(v3.WorkItemID); it.Title != "gofer-0000" {
		t.Fatalf("unknown issue title = %q", it.Title)
	}
}
