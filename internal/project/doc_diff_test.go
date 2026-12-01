package project

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inhere/gofer/internal/config"
)

func diffGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Dir = dir
	env := make([]string, 0, len(os.Environ()))
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "GIT_") {
			env = append(env, kv)
		}
	}
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func diffCommit(t *testing.T, dir, rel, content string) string {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	diffGit(t, dir, "add", "-A")
	diffGit(t, dir, "commit", "-q", "-m", "c")
	return diffGit(t, dir, "rev-parse", "HEAD")
}

func TestRepoOfDocFindsTheNearestNestedRepository(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "tools", "app", ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	dir, rel := RepoOfDoc(root, "tools/app/docs/a.md")
	if dir != filepath.Join(root, "tools", "app") || rel != "docs/a.md" {
		t.Fatalf("nested = %q %q", dir, rel)
	}
	if dir, rel := RepoOfDoc(root, "docs/a.md"); dir != root || rel != "docs/a.md" {
		t.Fatalf("root fallback = %q %q", dir, rel)
	}
}

func TestDocDiffIsReadOnlyBoundedAndRefusesBadInput(t *testing.T) {
	repo := t.TempDir()
	diffGit(t, repo, "init", "-q", "-b", "main")
	c1 := diffCommit(t, repo, "docs/a.md", "# a\none\n")
	c2 := diffCommit(t, repo, "docs/a.md", "# a\ntwo\n")
	cfg := &config.Config{}
	proj := config.ProjectConfig{HostPath: repo}

	res, err := DocDiff(cfg, proj, "", "docs/a.md", c1, c2)
	if err != nil || res.Path != "docs/a.md" || !strings.Contains(res.Diff, "-one") || !strings.Contains(res.Diff, "+two") || res.Truncated {
		t.Fatalf("diff = %+v %v", res, err)
	}
	if res, err = DocDiff(cfg, proj, "", "docs/a.md", c2, ""); err != nil || res.To != "HEAD" || res.Diff != "" {
		t.Fatalf("diff to HEAD of an unchanged doc = %+v %v", res, err)
	}
	for _, from := range []string{"", "HEAD", "--output=/tmp/x", "main", c1 + ";rm"} {
		if _, err := DocDiff(cfg, proj, "", "docs/a.md", from, ""); !errors.Is(err, ErrBadRevision) {
			t.Errorf("from %q err = %v, want ErrBadRevision", from, err)
		}
	}
	if _, err := DocDiff(cfg, proj, "", "../a.md", c1, ""); !errors.Is(err, ErrForbiddenDoc) {
		t.Errorf("traversal err = %v", err)
	}
	if _, err := DocDiff(cfg, proj, "", "docs/a.txt", c1, ""); !errors.Is(err, ErrForbiddenDoc) {
		t.Errorf("extension err = %v", err)
	}

	// A change bigger than the cap is cut and says so.
	big := "# a\n" + strings.Repeat("filler line of text\n", docDiffMax/10)
	c3 := diffCommit(t, repo, "docs/a.md", big)
	res, err = DocDiff(cfg, proj, "", "docs/a.md", c2, c3)
	if err != nil || !res.Truncated || len(res.Diff) != docDiffMax {
		t.Fatalf("big diff: truncated=%v len=%d err=%v", res.Truncated, len(res.Diff), err)
	}
}
