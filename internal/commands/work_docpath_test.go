package commands

import (
	"os"
	"path/filepath"
	"testing"
)

func writeDocFile(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestCompleteDocPath(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "tools", "app")
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeDocFile(t, filepath.Join(repo, "docs", "design", "a.md"))
	writeDocFile(t, filepath.Join(root, "docs", "plan.md"))
	sub := filepath.Join(repo, "docs")

	cases := []struct{ name, cwd, in, want string }{
		{"repo-relative is completed", repo, "docs/design/a.md", "tools/app/docs/design/a.md"},
		{"completed from a sub-directory of the repo", sub, "docs/design/a.md", "tools/app/docs/design/a.md"},
		{"already root-relative is untouched", repo, "tools/app/docs/design/a.md", "tools/app/docs/design/a.md"},
		{"exists below the root is untouched", repo, "docs/plan.md", "docs/plan.md"},
		{"not in a nested repository is untouched", root, "docs/design/a.md", "docs/design/a.md"},
		{"unknown file is untouched", repo, "docs/none.md", "docs/none.md"},
	}
	for _, tc := range cases {
		if got := completeDocPath(root, tc.cwd, tc.in); got != tc.want {
			t.Errorf("%s: completeDocPath(%q) = %q, want %q", tc.name, tc.in, got, tc.want)
		}
	}
	if got := completeDocPath("", repo, "docs/design/a.md"); got != "docs/design/a.md" {
		t.Errorf("no project root must leave the path alone, got %q", got)
	}
}
