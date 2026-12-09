package review

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// runGit runs one git command in dir with a throwaway identity, so the tests never read
// the machine's git configuration and never need GIT_DIR / GIT_WORK_TREE.
func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	full := append([]string{
		"-c", "user.name=t", "-c", "user.email=t@t",
		"-c", "commit.gpgsign=false", "-c", "core.autocrlf=false",
	}, args...)
	cmd := exec.Command("git", full...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// newRepo makes an empty repository on main in t.TempDir().
func newRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	runGit(t, dir, "init", "-q", "-b", "main", ".")
	return dir
}

// commit writes files (path → content) and commits them, returning the new commit sha.
func commit(t *testing.T, dir, message string, files map[string]string) string {
	t.Helper()
	for name, content := range files {
		writeFile(t, dir, name, content)
	}
	runGit(t, dir, "add", "-A")
	runGit(t, dir, "commit", "-q", "-m", message, "--no-gpg-sign")
	return runGit(t, dir, "rev-parse", "HEAD")
}

// writeFile writes one file below dir, creating its directories.
func writeFile(t *testing.T, dir, name, content string) {
	t.Helper()
	path := filepath.Join(dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestResolveRange covers the three spellings, the branch-before-commit order, a root
// commit (its base is the empty tree) and the refusals.
func TestResolveRange(t *testing.T) {
	ctx := context.Background()
	repo := newRepo(t)
	first := commit(t, repo, "one", map[string]string{"a.txt": "a\n"})
	runGit(t, repo, "checkout", "-q", "-b", "feat")
	feat := commit(t, repo, "feat", map[string]string{"b.txt": "b\n"})
	runGit(t, repo, "checkout", "-q", "main")
	main := commit(t, repo, "main moves on", map[string]string{"c.txt": "c\n"})

	branch, err := ResolveRange(ctx, repo, "feat")
	if err != nil {
		t.Fatalf("branch: %v", err)
	}
	if branch.Kind != KindBranch || branch.Base != first || branch.Head != feat {
		t.Errorf("branch = %+v, want base %s head %s", branch, first, feat)
	}

	span, err := ResolveRange(ctx, repo, "main..feat")
	if err != nil {
		t.Fatalf("range: %v", err)
	}
	if span.Kind != KindRange || span.Base != first || span.Head != feat {
		t.Errorf("range = %+v, want base %s (the merge base) head %s", span, first, feat)
	}

	one, err := ResolveRange(ctx, repo, feat)
	if err != nil {
		t.Fatalf("commit: %v", err)
	}
	if one.Kind != KindCommit || one.Base != first || one.Head != feat {
		t.Errorf("commit = %+v, want base %s head %s", one, first, feat)
	}

	root, err := ResolveRange(ctx, repo, first)
	if err != nil {
		t.Fatalf("root commit: %v", err)
	}
	if root.Kind != KindCommit || root.Head != first || len(root.Base) != 40 || root.Base == first {
		t.Errorf("root commit = %+v, want the empty tree as base", root)
	}

	if _, err := ResolveRange(ctx, repo, "main"); err != nil {
		t.Fatalf("a branch that did not move: %v", err)
	} else if r, _ := ResolveRange(ctx, repo, "main"); r.Base != main || r.Head != main || r.Kind != KindBranch {
		t.Errorf("main = %+v, want base = head = %s", r, main)
	}

	for _, bad := range []string{"", "   ", "-x", "nope..feat", "main..", "..feat", "no-such-branch"} {
		if _, err := ResolveRange(ctx, repo, bad); err == nil {
			t.Errorf("ResolveRange(%q) should fail", bad)
		}
	}
}

// TestBuildManifest covers the two diff passes, renames, deletions, the built-in
// exclusions, the rules and the review-focus section.
func TestBuildManifest(t *testing.T) {
	ctx := context.Background()
	repo := newRepo(t)
	base := commit(t, repo, "first", map[string]string{
		"keep.go":     "package a\n",
		"old.txt":     "old\n",
		"gone.txt":    "gone\n",
		"rules.txt":   "x\n",
		"big.txt":     bigFile(10),
		"vendor/v.go": "package vendor\n",
	})
	head := commit(t, repo, "second", map[string]string{
		"keep.go":                  "package a\n\nfunc A() {}\n\nfunc B() {}\n",
		"go.sum":                   "example.com/x v1.0.0 h1:x\n",
		"gen.pb.go":                "package a\n",
		"big.txt":                  bigFile(2100),
		"vendor/v.go":              "package vendor\n\nvar V = 1\n",
		"binary.bin":               "\x00\x01\x02",
		".gofer/review-rules.yaml": "rules:\n  - paths: [\"**/*.go\"]\n    doc: docs/review/go.md\n  - paths: [\"**/*.txt\"]\n    doc: docs/review/text.md\n",
	})
	// A deletion and a rename in a second commit, so both states are in one range.
	if err := os.Remove(filepath.Join(repo, "gone.txt")); err != nil {
		t.Fatal(err)
	}
	runGit(t, repo, "mv", "old.txt", "renamed.txt")
	runGit(t, repo, "add", "-A")
	runGit(t, repo, "commit", "-q", "-m", "gone and renamed", "--no-gpg-sign")
	head = runGit(t, repo, "rev-parse", "HEAD")

	m, err := BuildManifest(ctx, repo, Range{Base: base, Head: head, Kind: KindRange},
		filepath.Join(repo, ".gofer", "review-rules.yaml"), "look at the concurrency")
	if err != nil {
		t.Fatalf("BuildManifest: %v", err)
	}
	if m.RepoDir != repo || m.Base != base || m.Head != head || m.Task != "look at the concurrency" {
		t.Errorf("manifest header = %+v", m)
	}
	files := map[string]File{}
	for _, f := range m.Files {
		files[f.Path] = f
	}
	excluded := map[string]File{}
	for _, f := range m.Excluded {
		excluded[f.Path] = f
	}

	keep, ok := files["keep.go"]
	if !ok || keep.Status != "modified" || keep.Added != 4 || keep.Deleted != 0 {
		t.Errorf("keep.go = %+v ok=%v, want modified +4/-0", keep, ok)
	}
	if strings.Join(keep.Rules, ",") != "docs/review/go.md" {
		t.Errorf("keep.go rules = %v", keep.Rules)
	}
	if _, ok := files["gone.txt"]; !ok {
		t.Errorf("a deleted file must stay in the review list: %v", files)
	} else if files["gone.txt"].Status != "deleted" {
		t.Errorf("gone.txt status = %q", files["gone.txt"].Status)
	}
	renamed, ok := files["renamed.txt"]
	if !ok || renamed.Status != "renamed" || renamed.OldPath != "old.txt" {
		t.Errorf("renamed.txt = %+v ok=%v", renamed, ok)
	}
	for path, want := range map[string]string{
		"binary.bin":  "builtin:binary",
		"go.sum":      "builtin:lockfile",
		"gen.pb.go":   "builtin:generated",
		"vendor/v.go": "builtin:vendored",
		"big.txt":     "builtin:too_large",
	} {
		if _, inFiles := files[path]; inFiles {
			t.Errorf("%s must be excluded, not reviewed", path)
		}
		if got := excluded[path].Reason; got != want {
			t.Errorf("%s reason = %q, want %q", path, got, want)
		}
	}
	if m.SummaryMD == "" || !strings.Contains(m.SummaryMD, "Review focus") || !strings.Contains(m.SummaryMD, "look at the concurrency") {
		t.Errorf("summary_md = %q", m.SummaryMD)
	}

	// Without a task the summary has no review-focus section.
	plain, err := BuildManifest(ctx, repo, Range{Base: base, Head: head}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(plain.SummaryMD, "Review focus") || plain.Task != "" {
		t.Errorf("summary without a task = %q", plain.SummaryMD)
	}
}

// TestBuildManifestFromRootCommit: a range whose base is the empty tree lists every file
// as added.
func TestBuildManifestFromRootCommit(t *testing.T) {
	repo := newRepo(t)
	head := commit(t, repo, "first", map[string]string{"a.go": "package a\n"})
	r, err := ResolveRange(context.Background(), repo, head)
	if err != nil {
		t.Fatal(err)
	}
	m, err := BuildManifest(context.Background(), repo, r, "", "")
	if err != nil {
		t.Fatalf("BuildManifest: %v", err)
	}
	if r.Kind != KindCommit || len(m.Files) != 1 || m.Files[0].Status != "added" || m.Files[0].Path != "a.go" {
		t.Errorf("manifest of the root commit = %+v (range %+v)", m.Files, r)
	}
}

// TestRangeAfterMainMoved: the manifest of main..feat never contains what main added
// after the two branches parted.
func TestRangeAfterMainMoved(t *testing.T) {
	ctx := context.Background()
	repo := newRepo(t)
	commit(t, repo, "one", map[string]string{"a.txt": "a\n"})
	runGit(t, repo, "checkout", "-q", "-b", "feat")
	commit(t, repo, "feat", map[string]string{"feat.txt": "f\n"})
	runGit(t, repo, "checkout", "-q", "main")
	commit(t, repo, "main", map[string]string{"only-on-main.txt": "m\n"})

	r, err := ResolveRange(ctx, repo, "main..feat")
	if err != nil {
		t.Fatal(err)
	}
	m, err := BuildManifest(ctx, repo, r, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Files) != 1 || m.Files[0].Path != "feat.txt" {
		t.Errorf("main..feat files = %+v, want only feat.txt", m.Files)
	}
}

// bigFile is n lines of filler.
func bigFile(n int) string {
	var b strings.Builder
	for i := 0; i < n; i++ {
		b.WriteString("line of a large file\n")
	}
	return b.String()
}
