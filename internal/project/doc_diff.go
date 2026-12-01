package project

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/inhere/gofer/internal/config"
)

// ErrBadRevision is returned by DocDiff for a commit that is not a plain commit id (or HEAD).
var ErrBadRevision = errors.New("bad revision")

// docDiffMax caps the diff text DocDiff returns.
const docDiffMax = 128 * 1024

var revRe = regexp.MustCompile(`^[0-9a-fA-F]{7,64}$`)

// DocDiffResult is the line diff of one document between two commits.
type DocDiffResult struct {
	Path      string `json:"path"`
	From      string `json:"from"`
	To        string `json:"to"`
	Diff      string `json:"diff"`
	Truncated bool   `json:"truncated,omitempty"`
}

// RepoOfDoc resolves a document path (cleaned, slash-separated, inside root) to the git
// repository that holds it: dir is that repository's work tree and relIn the document's
// path inside it. The search starts at the document's directory and climbs to root, which
// is the fallback (and the answer when no nested repository exists).
func RepoOfDoc(root, rel string) (dir, relIn string) {
	parts := strings.Split(rel, "/")
	for n := len(parts) - 1; n >= 1; n-- {
		d := filepath.Join(root, filepath.FromSlash(strings.Join(parts[:n], "/")))
		if _, err := os.Stat(filepath.Join(d, ".git")); err == nil {
			return d, strings.Join(parts[n:], "/")
		}
	}
	return root, rel
}

// DocDiff is `git diff <from> <to> -- <doc>` for a markdown document under the project's
// execution root, read-only and size-capped. The document is resolved with the doc reader's
// rules (ReadDoc: path rules, extension whitelist, SafeJoinReal), so the same requests are
// refused. from must be a commit id; to a commit id or "HEAD" (the default).
func DocDiff(cfg *config.Config, proj config.ProjectConfig, base, rel, from, to string) (DocDiffResult, error) {
	from, to = strings.TrimSpace(from), strings.TrimSpace(to)
	if to == "" {
		to = "HEAD"
	}
	if !revRe.MatchString(from) || (to != "HEAD" && !revRe.MatchString(to)) {
		return DocDiffResult{}, ErrBadRevision
	}
	dc, err := ReadDoc(cfg, proj, base, rel)
	if err != nil {
		return DocDiffResult{}, err
	}
	dir, relIn := RepoOfDoc(cfg.ExecPath(proj), dc.Path)
	out, err := runGitRO(dir, docDiffMax+1, "diff", "--no-color", "--no-ext-diff", from, to, "--", relIn)
	if err != nil {
		return DocDiffResult{}, err
	}
	res := DocDiffResult{Path: dc.Path, From: from, To: to, Diff: out}
	if len(out) > docDiffMax {
		res.Diff, res.Truncated = out[:docDiffMax], true
	}
	return res, nil
}
