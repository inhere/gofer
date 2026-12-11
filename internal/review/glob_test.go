package review

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestMatchGlob covers the supported wildcards, the `**/` zero-directory case and the
// Windows separator.
func TestMatchGlob(t *testing.T) {
	cases := []struct {
		pattern, path string
		want          bool
	}{
		{"**/*.go", "a.go", true},
		{"**/*.go", "internal/review/a.go", true},
		{"**/*.go", "internal/review/a.md", false},
		{"*.go", "a.go", true},
		{"*.go", "internal/a.go", false},
		{"web/**/*.vue", "web/a.vue", true},
		{"web/**/*.vue", "web/src/a.vue", true},
		{"web/**/*.vue", "cmd/a.vue", false},
		{"internal/*/a.go", "internal/review/a.go", true},
		{"internal/*/a.go", "internal/review/x/a.go", false},
		{"a?c.go", "abc.go", true},
		{"a?c.go", "ac.go", false},
		{"docs/review/go.md", "docs/review/go.md", true},
		{"docs/review/go.md", "docs/review/go.md.bak", false},
		// A path written with backslashes is the same path.
		{"internal/**/*.go", `internal\review\a.go`, true},
		// Regexp metacharacters in a pattern are literal.
		{"a+b(1).go", "a+b(1).go", true},
		{"a+b(1).go", "aab(1).go", false},
	}
	for _, c := range cases {
		if got := MatchGlob(c.pattern, c.path); got != c.want {
			t.Errorf("MatchGlob(%q, %q) = %v, want %v", c.pattern, c.path, got, c.want)
		}
	}
}

// TestLoadRules: a missing file is no error, a usable file loads, a broken one fails.
func TestLoadRules(t *testing.T) {
	dir := t.TempDir()
	if rules, err := LoadRules(filepath.Join(dir, "missing.yaml")); err != nil || len(rules.Items) != 0 || len(rules.Exclude) != 0 {
		t.Fatalf("missing rules file = %v, %v; want none and no error", rules, err)
	}

	good := filepath.Join(dir, "review-rules.yaml")
	writeFile(t, dir, "review-rules.yaml", "rules:\n  - paths: [\"**/*.go\", \"**/*.proto\"]\n    doc: docs/review/go.md\nexclude:\n  - docs/generated/**\n  - \" .gofer/tracker/** \"\n")
	rules, err := LoadRules(good)
	if err != nil {
		t.Fatalf("LoadRules: %v", err)
	}
	if len(rules.Items) != 1 || len(rules.Items[0].Paths) != 2 || rules.Items[0].Doc != "docs/review/go.md" {
		t.Fatalf("rules = %+v", rules)
	}
	if got := strings.Join(rules.Exclude, ","); got != "docs/generated/**,.gofer/tracker/**" {
		t.Errorf("exclude = %q, want the globs trimmed", got)
	}
	if got := matchRules(rules.Items, "internal/a.go"); strings.Join(got, ",") != "docs/review/go.md" {
		t.Errorf("matchRules(a.go) = %v", got)
	}
	if got := matchRules(rules.Items, "internal/a.md"); len(got) != 0 {
		t.Errorf("matchRules(a.md) = %v, want none", got)
	}

	for name, body := range map[string]string{
		"no paths":       "rules:\n  - doc: docs/review/go.md\n",
		"no doc":         "rules:\n  - paths: [\"**/*.go\"]\n",
		"empty exclude":  "exclude:\n  - \"  \"\n",
		"bad yaml":       "rules: [\n",
		"exclude scalar": "exclude: docs/**\n",
	} {
		writeFile(t, dir, "bad.yaml", body)
		if _, err := LoadRules(filepath.Join(dir, "bad.yaml")); err == nil {
			t.Errorf("%s: LoadRules should fail", name)
		}
	}
	// The file must really exist for the missing-file branch above to mean anything.
	if _, err := os.Stat(good); err != nil {
		t.Fatal(err)
	}
}
