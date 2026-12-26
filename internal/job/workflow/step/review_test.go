package workflowstep

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/job/workflow/review"
	"github.com/inhere/gofer/internal/store"
)

// reviewRepo builds a repository with main and a feat branch one commit ahead, and
// returns the repository, its first commit and the feat commit.
func reviewRepo(t *testing.T) (dir, base, head string) {
	t.Helper()
	dir = t.TempDir()
	git(t, dir, "init", "-q", "-b", "main")
	writeReviewFile(t, dir, "a.go", "package a\n")
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-q", "-m", "one", "--no-gpg-sign")
	base = git(t, dir, "rev-parse", "HEAD")
	git(t, dir, "checkout", "-q", "-b", "feat")
	writeReviewFile(t, dir, "b.go", "package a\n\nfunc B() {}\n")
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-q", "-m", "two", "--no-gpg-sign")
	head = git(t, dir, "rev-parse", "HEAD")
	return dir, base, head
}

func writeReviewFile(t *testing.T, dir, name, content string) {
	t.Helper()
	path := filepath.Join(dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestReviewScopeStep runs the step the way `gofer tool step` does and reads the manifest
// it produces, including the review focus and the rules it matched.
func TestReviewScopeStep(t *testing.T) {
	dir, base, head := reviewRepo(t)
	writeReviewFile(t, dir, ".gofer/review-rules.yaml", "rules:\n  - paths: [\"**/*.go\"]\n    doc: docs/review/go.md\n")

	res, err := Run(context.Background(), NameReviewScope, map[string]any{
		"range": "main..feat", "task": "watch the concurrency",
	}, dir)
	if err != nil {
		t.Fatalf("Run review-scope: %v", err)
	}
	m, ok := res.(review.Manifest)
	if !ok {
		t.Fatalf("result is %T, want review.Manifest", res)
	}
	if m.Base != base || m.Head != head || m.Kind != review.KindRange {
		t.Errorf("manifest range = %+v, want base %s head %s", m, base, head)
	}
	if m.RepoDir != dir {
		t.Errorf("repo dir = %q, want %q", m.RepoDir, dir)
	}
	if len(m.Files) != 1 || m.Files[0].Path != "b.go" {
		t.Fatalf("files = %+v", m.Files)
	}
	if got := strings.Join(m.Files[0].Rules, ","); got != "docs/review/go.md" {
		t.Errorf("b.go rules = %q", got)
	}
	if m.Task != "watch the concurrency" || !strings.Contains(m.SummaryMD, "watch the concurrency") {
		t.Errorf("task = %q, summary = %q", m.Task, m.SummaryMD)
	}
}

// TestReviewScopeStepNestedRepo: `repo` enters a nested repository below the project
// directory.
func TestReviewScopeStepNestedRepo(t *testing.T) {
	project := t.TempDir()
	nested := filepath.Join(project, "sub")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	git(t, nested, "init", "-q", "-b", "main")
	writeReviewFile(t, nested, "x.go", "package x\n")
	git(t, nested, "add", "-A")
	git(t, nested, "commit", "-q", "-m", "one", "--no-gpg-sign")
	head := git(t, nested, "rev-parse", "HEAD")

	res, err := Run(context.Background(), NameReviewScope, map[string]any{"range": head, "repo": "sub"}, project)
	if err != nil {
		t.Fatalf("Run review-scope in a nested repository: %v", err)
	}
	m := res.(review.Manifest)
	if m.RepoDir != nested || len(m.Files) != 1 || m.Files[0].Path != "x.go" || m.Files[0].Status != "added" {
		t.Errorf("nested manifest = %+v", m)
	}
}

// TestReviewScopeStepRefusals: a repo that could leave the project directory and a range
// that can not be resolved fail the step.
func TestReviewScopeStepRefusals(t *testing.T) {
	dir, _, _ := reviewRepo(t)
	cases := []struct {
		name string
		with map[string]any
		want string
	}{
		{"absolute repo", map[string]any{"range": "main..feat", "repo": filepath.Join(dir, "sub")}, "relative path"},
		{"parent repo", map[string]any{"range": "main..feat", "repo": "../other"}, "outside the project directory"},
		{"option range", map[string]any{"range": "--all"}, "may not start with '-'"},
		{"unknown range", map[string]any{"range": "no-such-branch"}, "no-such-branch"},
	}
	for _, c := range cases {
		_, err := Run(context.Background(), NameReviewScope, c.with, dir)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want %q", c.name, err, c.want)
		}
	}
}

// TestReviewCheckStep reads the manifest and the reports of a run from the directories its
// env names and reports the coverage and the located findings. The check job lands in the
// next day's directory (a run across midnight): the other jobs' directories still belong
// to the same result root.
func TestReviewCheckStep(t *testing.T) {
	dir, base, head := reviewRepo(t)
	root := t.TempDir()
	own := filepath.Join(root, "20261210", "job-check")
	scopeDir := filepath.Join(root, "20261209", "job-scope")
	aDir := filepath.Join(root, "20261209", "job-a")
	bDir := filepath.Join(root, "20261209", "job-b")
	summaryDir := filepath.Join(root, "20261209", "job-summary")
	for _, d := range []string{own, scopeDir, aDir, bDir, summaryDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	manifest := review.Manifest{
		RepoDir: dir, Base: base, Head: head, Kind: review.KindRange,
		Files: []review.File{{Path: "a.go"}, {Path: "b.go"}},
	}
	raw, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(scopeDir, "result.json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	writeReviewFile(t, aDir, store.StdoutFile, "```gofer-review\n"+
		`{"coverage": [{"path": "a.go", "status": "reviewed"}, {"path": "b.go", "status": "skipped", "reason": "generated"}]}`+"\n```\n")
	writeReviewFile(t, bDir, store.StdoutFile, "```gofer-review\n"+
		`{"coverage": [{"path": "a.go", "status": "reviewed"}, {"path": "b.go", "status": "reviewed"}]}`+"\n```\n")
	writeReviewFile(t, summaryDir, store.StdoutFile, "```gofer-review\n"+
		`{"coverage": [{"path": "a.go", "status": "reviewed"}, {"path": "b.go", "status": "reviewed"}],`+
		`"findings": [{"path": "a.go", "existing_code": "package a", "line": 1, "severity": "high", "category": "correctness", "title": "t", "detail": "d", "verdict": "confirmed"}]}`+"\n```\n")

	t.Setenv("GOFER_RESULT_DIR", own)
	t.Setenv(EnvReviewScopeDir, scopeDir)
	t.Setenv(EnvReviewADir, aDir)
	t.Setenv(EnvReviewBDir, bDir)
	t.Setenv(EnvReviewSummaryDir, summaryDir)

	res, err := Run(context.Background(), NameReviewCheck, nil, dir)
	if err != nil {
		t.Fatalf("Run review-check: %v", err)
	}
	out, ok := res.(review.Result)
	if !ok {
		t.Fatalf("result is %T, want review.Result", res)
	}
	if !out.CoverageComplete || out.CoverageRate != 1 || len(out.Missing) != 0 {
		t.Errorf("coverage = %+v", out)
	}
	if got := out.PerReviewer[review.ReviewerA]; got.Reviewed != 1 || got.Skipped != 1 {
		t.Errorf("reviewer a = %+v", got)
	}
	if len(out.EmptyReviewers) != 0 {
		t.Errorf("empty reviewers = %+v, want none: both paths reviewed a file", out.EmptyReviewers)
	}
	if len(out.Findings) != 1 || out.Findings[0].Unlocated || out.Findings[0].LineStart != 1 {
		t.Errorf("findings = %+v", out.Findings)
	}
	if !strings.Contains(out.SummaryMD, "Coverage") {
		t.Errorf("summary = %q", out.SummaryMD)
	}
}

// TestReviewCheckStepRefusals: the step only reads directories of its own run, and a
// missing variable is named.
func TestReviewCheckStepRefusals(t *testing.T) {
	dir, _, _ := reviewRepo(t)
	root := t.TempDir()
	own := filepath.Join(root, "20261209", "job-check")
	if err := os.MkdirAll(own, 0o755); err != nil {
		t.Fatal(err)
	}
	other := t.TempDir() // not a result directory of this run
	t.Setenv("GOFER_RESULT_DIR", own)
	t.Setenv(EnvReviewScopeDir, other)
	t.Setenv(EnvReviewADir, other)
	t.Setenv(EnvReviewBDir, other)
	t.Setenv(EnvReviewSummaryDir, other)

	_, err := Run(i18n.WithLang(context.Background(), i18n.ZhCN), NameReviewCheck, nil, dir)
	if err == nil || !strings.Contains(err.Error(), "不是本次运行的结果目录") {
		t.Errorf("outside dir: err = %v, want the Chinese sentence", err)
	}

	t.Setenv(EnvReviewScopeDir, "")
	_, err = Run(context.Background(), NameReviewCheck, nil, dir)
	if err == nil || !strings.Contains(err.Error(), EnvReviewScopeDir) {
		t.Errorf("missing dir: err = %v, want the variable name", err)
	}

	t.Setenv(EnvReviewScopeDir, filepath.Join(root, "20261209", "job-scope"))
	t.Setenv("GOFER_RESULT_DIR", "")
	if _, err := Run(context.Background(), NameReviewCheck, nil, dir); err == nil {
		t.Error("a run without GOFER_RESULT_DIR must fail")
	}
}
