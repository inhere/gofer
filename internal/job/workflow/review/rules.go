package review

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"strings"

	"github.com/goccy/go-yaml"
)

// Rule is one entry of `.gofer/review-rules.yaml`: the rule document (Doc) a reviewer
// must also read for every changed file matching one of Paths. Both are relative to the
// directory that holds `.gofer/`, the file format the review prompt documents — gofer
// only matches them, it never reads or runs the documents itself.
type Rule struct {
	Paths []string `json:"paths" yaml:"paths"`
	Doc   string   `json:"doc" yaml:"doc"`
}

// Rules is the parsed `.gofer/review-rules.yaml`: the rule documents to read for a changed
// file (Items) and the repository's own exclusion globs (Exclude), which take a file out
// of the review list the way the built-in rules do.
type Rules struct {
	Items   []Rule
	Exclude []string
}

// rulesFile is the whole file: a list under `rules:` and a list under `exclude:`.
type rulesFile struct {
	Rules   []Rule   `json:"rules" yaml:"rules"`
	Exclude []string `json:"exclude" yaml:"exclude"`
}

// LoadRules reads the review rules file. A missing file is not an error (rules are
// optional); an unparsable one, an entry without paths / doc or an empty exclude glob is,
// so a broken rules file fails the step instead of silently reviewing without rules.
func LoadRules(path string) (Rules, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return Rules{}, nil
	}
	if err != nil {
		return Rules{}, fmt.Errorf("read review rules: %w", err)
	}
	var file rulesFile
	if err := yaml.Unmarshal(raw, &file); err != nil {
		return Rules{}, fmt.Errorf("parse review rules %s: %w", path, err)
	}
	for i, rule := range file.Rules {
		if len(rule.Paths) == 0 {
			return Rules{}, fmt.Errorf("review rules %s: rule %d has no paths", path, i+1)
		}
		if strings.TrimSpace(rule.Doc) == "" {
			return Rules{}, fmt.Errorf("review rules %s: rule %d has no doc", path, i+1)
		}
	}
	exclude := make([]string, 0, len(file.Exclude))
	for i, pattern := range file.Exclude {
		pattern = strings.TrimSpace(pattern)
		if pattern == "" {
			return Rules{}, fmt.Errorf("review rules %s: exclude %d is empty", path, i+1)
		}
		exclude = append(exclude, pattern)
	}
	return Rules{Items: file.Rules, Exclude: exclude}, nil
}

// pathBase is the last segment of a git path.
func pathBase(p string) string { return path.Base(normalizeSlashes(p)) }

// pathHasDir reports whether any directory segment of p is dir (vendor/, node_modules/,
// dist/ … at any depth).
func pathHasDir(p, dir string) bool {
	parts := strings.Split(normalizeSlashes(p), "/")
	for _, part := range parts[:len(parts)-1] {
		if part == dir {
			return true
		}
	}
	return false
}
