package commands

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/inhere/gofer/internal/job/workflow/review"
)

// TestWriteStepResult: a built-in step's result is written as result.json under
// $GOFER_RESULT_DIR, which is what makes ${steps.<step>.result} work for the next step.
func TestWriteStepResult(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("GOFER_RESULT_DIR", dir)
	writeStepResult(map[string]any{"ok": true, "pushed": []string{"main"}})
	b, err := os.ReadFile(filepath.Join(dir, "result.json"))
	if err != nil {
		t.Fatalf("read result.json: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatalf("result.json is not JSON: %v", err)
	}
	if got["ok"] != true {
		t.Fatalf("result.json = %s", b)
	}

	// Without the directory (a hand-run `gofer tool step`) nothing is written and nothing
	// fails: the stdout line is the result then.
	t.Setenv("GOFER_RESULT_DIR", "")
	writeStepResult(map[string]any{"ok": true})
}

// TestToolStepReview (GR110): `gofer tool step review-scope` runs through the real
// dispatch — its `with` block, the working directory and the result.json the next step
// reads as ${steps.scope.result}.
func TestToolStepReview(t *testing.T) {
	isolateGitConfig(t)
	isolateAgentSessionEnv(t)
	resetFlagGlobals()
	t.Cleanup(resetFlagGlobals)
	for k, v := range map[string]string{
		"GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@t",
		"GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@t",
	} {
		t.Setenv(k, v)
	}

	repo := t.TempDir()
	gitOut(t, repo, "init", "-q", "-b", "main", ".")
	if err := os.WriteFile(filepath.Join(repo, "a.go"), []byte("package a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitOut(t, repo, "add", "-A")
	gitOut(t, repo, "commit", "-q", "-m", "one", "--no-gpg-sign")
	gitOut(t, repo, "checkout", "-q", "-b", "feat")
	if err := os.WriteFile(filepath.Join(repo, "b.go"), []byte("package a\n\nfunc B() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitOut(t, repo, "add", "-A")
	gitOut(t, repo, "commit", "-q", "-m", "two", "--no-gpg-sign")

	resultDir := t.TempDir()
	t.Setenv("GOFER_RESULT_DIR", resultDir)
	var code int
	out := captureOutput(t, func() {
		code = NewApp("test").Run([]string{
			"tool", "step", "review-scope", "--with", `{"range":"main..feat","task":"the new function"}`,
			"--dir", repo,
		})
	})
	if code != 0 {
		t.Fatalf("review-scope exit code=%d, out=%s", code, out)
	}
	raw, err := os.ReadFile(filepath.Join(resultDir, "result.json"))
	if err != nil {
		t.Fatalf("read result.json: %v", err)
	}
	var manifest review.Manifest
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatalf("result.json is not a manifest: %v\n%s", err, raw)
	}
	if manifest.Head == "" || len(manifest.Files) != 1 || manifest.Files[0].Path != "b.go" {
		t.Fatalf("manifest = %+v\nstdout: %s", manifest, out)
	}
	if manifest.Task != "the new function" {
		t.Errorf("task = %q", manifest.Task)
	}
}
