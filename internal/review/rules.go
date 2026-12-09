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

// rulesFile is the whole file: a list under `rules:`.
type rulesFile struct {
	Rules []Rule `json:"rules" yaml:"rules"`
}

// LoadRules reads the review rules file. A missing file is not an error (rules are
// optional); an unparsable one or an entry without paths / doc is, so a broken rules file
// fails the step instead of silently reviewing without rules.
func LoadRules(path string) ([]Rule, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read review rules: %w", err)
	}
	var file rulesFile
	if err := yaml.Unmarshal(raw, &file); err != nil {
		return nil, fmt.Errorf("parse review rules %s: %w", path, err)
	}
	for i, rule := range file.Rules {
		if len(rule.Paths) == 0 {
			return nil, fmt.Errorf("review rules %s: rule %d has no paths", path, i+1)
		}
		if strings.TrimSpace(rule.Doc) == "" {
			return nil, fmt.Errorf("review rules %s: rule %d has no doc", path, i+1)
		}
	}
	return file.Rules, nil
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
