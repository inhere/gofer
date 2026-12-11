// Package review holds the deterministic half of range review (design
// 2026-12-09-review-coverage-findings §架构): resolving a git range into base / head shas,
// building the manifest of changed files, matching review rules, parsing the review block
// an agent writes, locating findings in the reviewed version and counting coverage.
//
// It depends on the standard library, the git command and the leaf helper internal/procattr
// only — never on job or job/workflow (G022/G024), so the same code serves the built-in
// workflow steps today and any other caller later.
package review

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/inhere/gofer/internal/procattr"
)

// Range kinds: how a range spec was read.
const (
	KindRange  = "range"  // A..B
	KindBranch = "branch" // a local or remote branch name
	KindCommit = "commit" // any other single commit
)

// tooLargeLines is the built-in exclusion threshold: a file whose added and deleted
// lines together exceed it is listed as excluded (builtin:too_large) instead of being
// handed to a reviewer who can not read it in one pass.
const tooLargeLines = 2000

// Range is a resolved change range: the two commits every later step reads.
type Range struct {
	Base string `json:"base"`
	Head string `json:"head"`
	Kind string `json:"kind"`
}

// git runs one git command in dir and returns its stdout. The child inherits this
// process's environment: the caller points git at its repository through dir, never by
// exporting GIT_DIR / GIT_WORK_TREE.
func git(ctx context.Context, dir string, args ...string) (string, error) {
	out, err := gitInput(ctx, dir, "", args...)
	return out, err
}

// gitInput is git with stdin, for the commands that read one (hash-object).
func gitInput(ctx context.Context, dir, stdin string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	procattr.Background(cmd)
	cmd.Dir = dir
	cmd.Stdin = strings.NewReader(stdin)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return "", fmt.Errorf("git %s: %s", strings.Join(args, " "), msg)
	}
	return stdout.String(), nil
}

// ResolveRange turns a range spec into base and head shas. Three spellings are
// accepted, in this order (design §名词):
//
//	<X>      a branch (refs/heads/<X> or refs/remotes/<X> exists): base = the merge base
//	         of the default branch and X, head = X
//	<A>..<B> base = merge-base(A, B), head = B
//	<C>      any other commit: base = C^, head = C (a root commit's base is the empty tree)
//
// A value starting with '-' is refused before it reaches git.
func ResolveRange(ctx context.Context, dir, spec string) (Range, error) {
	s := strings.TrimSpace(spec)
	if s == "" {
		return Range{}, errors.New("range is empty (want A..B, a branch name or one commit)")
	}
	if strings.HasPrefix(s, "-") {
		return Range{}, fmt.Errorf("range %q may not start with '-'", s)
	}
	if refExists(ctx, dir, "refs/heads/"+s) || refExists(ctx, dir, "refs/remotes/"+s) {
		defaultRef, err := defaultBranch(ctx, dir)
		if err != nil {
			return Range{}, err
		}
		base, err := mergeBase(ctx, dir, defaultRef, s)
		if err != nil {
			return Range{}, err
		}
		head, err := commitOf(ctx, dir, s)
		if err != nil {
			return Range{}, err
		}
		return Range{Base: base, Head: head, Kind: KindBranch}, nil
	}
	if a, b, ok := strings.Cut(s, ".."); ok {
		a, b = strings.TrimSpace(a), strings.TrimSpace(b)
		if a == "" || b == "" || strings.HasPrefix(a, "-") || strings.HasPrefix(b, "-") {
			return Range{}, fmt.Errorf("range %q is not A..B", s)
		}
		base, err := mergeBase(ctx, dir, a, b)
		if err != nil {
			return Range{}, err
		}
		head, err := commitOf(ctx, dir, b)
		if err != nil {
			return Range{}, err
		}
		return Range{Base: base, Head: head, Kind: KindRange}, nil
	}
	head, err := commitOf(ctx, dir, s)
	if err != nil {
		return Range{}, fmt.Errorf("range %q: %w", s, err)
	}
	base, err := commitOf(ctx, dir, s+"^")
	if err != nil {
		// A root commit has no parent: the whole tree counts as added.
		if base, err = emptyTree(ctx, dir); err != nil {
			return Range{}, err
		}
	}
	return Range{Base: base, Head: head, Kind: KindCommit}, nil
}

// refExists reports whether ref resolves in the repository at dir.
func refExists(ctx context.Context, dir, ref string) bool {
	_, err := git(ctx, dir, "rev-parse", "--verify", "--quiet", ref)
	return err == nil
}

// commitOf resolves rev to a full commit sha (--end-of-options keeps a value that
// looks like one of git's own flags out of the option position).
func commitOf(ctx context.Context, dir, rev string) (string, error) {
	out, err := git(ctx, dir, "rev-parse", "--verify", "--end-of-options", rev+"^{commit}")
	if err != nil {
		return "", fmt.Errorf("%q is not a commit: %w", rev, err)
	}
	return firstLine(out), nil
}

// mergeBase returns the merge base of two revisions, which is where a range review
// starts so the diff never contains what the target branch already had.
func mergeBase(ctx context.Context, dir, a, b string) (string, error) {
	out, err := git(ctx, dir, "merge-base", a, b)
	if err != nil {
		return "", fmt.Errorf("merge-base %s %s: %w", a, b, err)
	}
	sha := firstLine(out)
	if sha == "" {
		return "", fmt.Errorf("merge-base %s %s: no common ancestor", a, b)
	}
	return sha, nil
}

// defaultBranch is the branch a branch review measures from: the one origin/HEAD
// points at, else main, else master.
func defaultBranch(ctx context.Context, dir string) (string, error) {
	if out, err := git(ctx, dir, "symbolic-ref", "--quiet", "refs/remotes/origin/HEAD"); err == nil {
		if ref := firstLine(out); ref != "" {
			return ref, nil
		}
	}
	for _, name := range []string{"main", "master"} {
		if ref := "refs/heads/" + name; refExists(ctx, dir, ref) {
			return ref, nil
		}
	}
	return "", errors.New("cannot determine the default branch: no origin/HEAD, main or master")
}

// emptyTree is the sha of the empty tree in the repository's own hash algorithm (used
// as the base of a range that starts at a root commit).
func emptyTree(ctx context.Context, dir string) (string, error) {
	out, err := gitInput(ctx, dir, "", "hash-object", "-t", "tree", "--stdin")
	if err != nil {
		return "", err
	}
	sha := firstLine(out)
	if sha == "" {
		return "", errors.New("hash-object: empty output")
	}
	return sha, nil
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(line)
}

// File is one file of the manifest: a file to review, or (in Manifest.Excluded) one the
// built-in rules took out.
type File struct {
	Path    string `json:"path"`
	OldPath string `json:"old_path,omitempty"`
	// Status is added / modified / deleted / renamed / copied. A deleted file stays in
	// the review list: the question is whether deleting it was right.
	Status  string `json:"status"`
	Added   int    `json:"added"`
	Deleted int    `json:"deleted"`
	// Rules are the review rule documents whose globs match this file (paths relative to
	// the directory that holds .gofer/, as .gofer/review-rules.yaml declares them).
	Rules []string `json:"rules,omitempty"`
	// Reason is why an excluded file was excluded ("builtin:binary", …).
	Reason string `json:"reason,omitempty"`
}

// Manifest is what `gofer/review-scope` produces: the resolved range, the files to
// review with their rules, the files the built-in rules excluded and a markdown summary.
type Manifest struct {
	RepoDir  string `json:"repo_dir"`
	Base     string `json:"base"`
	Head     string `json:"head"`
	Kind     string `json:"kind,omitempty"`
	Task     string `json:"task,omitempty"`
	Files    []File `json:"files"`
	Excluded []File `json:"excluded"`
	// SummaryMD is the change manifest as a person reads it.
	SummaryMD string `json:"summary_md"`
}

// BuildManifest lists what changed between r.Base and r.Head in the repository at dir.
// rulesPath is the review rules file ("" = none); task, when not empty, becomes the
// review-focus section of the summary.
//
// The diff is read twice (--name-status for the state and rename, --numstat for the line
// counts) and the built-in exclusions are applied on top; whatever is excluded keeps its
// reason so a person can override the decision by hand.
func BuildManifest(ctx context.Context, dir string, r Range, rulesPath, task string) (Manifest, error) {
	repoDir, err := filepath.Abs(dir)
	if err != nil {
		return Manifest{}, err
	}
	statusOut, err := git(ctx, repoDir, "diff", "-z", "-M", "--name-status", "--relative", r.Base, r.Head)
	if err != nil {
		return Manifest{}, err
	}
	numstatOut, err := git(ctx, repoDir, "diff", "-z", "-M", "--numstat", "--relative", r.Base, r.Head)
	if err != nil {
		return Manifest{}, err
	}
	files, err := parseNameStatus(statusOut)
	if err != nil {
		return Manifest{}, err
	}
	if err := applyNumstat(files, numstatOut); err != nil {
		return Manifest{}, err
	}
	rules, err := LoadRules(rulesPath)
	if err != nil {
		return Manifest{}, err
	}
	m := Manifest{RepoDir: repoDir, Base: r.Base, Head: r.Head, Kind: r.Kind, Task: strings.TrimSpace(task),
		Files: make([]File, 0, len(files)), Excluded: make([]File, 0, 4)}
	paths := make([]string, 0, len(files))
	for path := range files {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	for _, path := range paths {
		f := files[path]
		if reason := builtinExclusion(f); reason != "" {
			f.Reason = reason
			m.Excluded = append(m.Excluded, f)
			continue
		}
		if reason := ruleExclusion(rules.Exclude, f.Path); reason != "" {
			f.Reason = reason
			m.Excluded = append(m.Excluded, f)
			continue
		}
		f.Rules = matchRules(rules.Items, f.Path)
		m.Files = append(m.Files, f)
	}
	m.SummaryMD = manifestSummary(m)
	return m, nil
}

// parseNameStatus reads `git diff -z --name-status` into files keyed by their new path.
func parseNameStatus(out string) (map[string]File, error) {
	files := make(map[string]File, 8)
	tokens := splitNUL(out)
	for i := 0; i < len(tokens); i++ {
		state := tokens[i]
		if state == "" {
			continue
		}
		f := File{Status: statusWord(state)}
		switch state[0] {
		case 'R', 'C':
			if i+2 >= len(tokens) {
				return nil, fmt.Errorf("git diff --name-status: truncated %q record", state)
			}
			f.OldPath, f.Path = tokens[i+1], tokens[i+2]
			i += 2
		default:
			if i+1 >= len(tokens) {
				return nil, fmt.Errorf("git diff --name-status: truncated %q record", state)
			}
			f.Path = tokens[i+1]
			i++
		}
		if f.Path == "" {
			continue
		}
		files[f.Path] = f
	}
	return files, nil
}

// applyNumstat fills the line counts of files from `git diff -z --numstat`. A binary
// file reports "-" for both counts and is kept with -1 / -1 so the exclusion can spot it.
func applyNumstat(files map[string]File, out string) error {
	tokens := splitNUL(out)
	for i := 0; i < len(tokens); i++ {
		token := tokens[i]
		if token == "" {
			continue
		}
		fields := strings.SplitN(token, "\t", 3)
		if len(fields) != 3 {
			return fmt.Errorf("git diff --numstat: unexpected record %q", token)
		}
		added, deleted, path := fields[0], fields[1], fields[2]
		if path == "" {
			// A rename / copy: the two paths follow as their own tokens.
			if i+2 >= len(tokens) {
				return fmt.Errorf("git diff --numstat: truncated rename record %q", token)
			}
			i += 2
			path = tokens[i]
		}
		f, ok := files[path]
		if !ok {
			continue // a path the name-status pass did not report: nothing to attach it to
		}
		f.Added, f.Deleted = parseCount(added), parseCount(deleted)
		files[path] = f
	}
	return nil
}

// splitNUL splits git -z output, dropping the empty token after the final NUL.
func splitNUL(out string) []string {
	tokens := strings.Split(out, "\x00")
	if n := len(tokens); n > 0 && tokens[n-1] == "" {
		tokens = tokens[:n-1]
	}
	return tokens
}

// parseCount reads one numstat count; "-" (a binary file) reads as -1.
func parseCount(s string) int {
	if s == "-" {
		return -1
	}
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil {
		return -1
	}
	return n
}

// statusWord maps a name-status letter to the word the manifest carries.
func statusWord(state string) string {
	switch state[0] {
	case 'A':
		return "added"
	case 'D':
		return "deleted"
	case 'R':
		return "renamed"
	case 'C':
		return "copied"
	default:
		return "modified"
	}
}

// builtinExclusions are the review-rules.yaml lockfiles: dependency locks say nothing
// about the change under review.
var lockfiles = map[string]bool{
	"go.sum": true, "package-lock.json": true, "pnpm-lock.yaml": true,
	"yarn.lock": true, "Cargo.lock": true,
}

// builtinExclusion returns the built-in exclusion rule that takes f out of the review
// list, or "" when f stays in it. The order decides the reason shown.
func builtinExclusion(f File) string {
	if f.Added < 0 || f.Deleted < 0 {
		return "builtin:binary"
	}
	base := pathBase(f.Path)
	if lockfiles[base] {
		return "builtin:lockfile"
	}
	if strings.HasSuffix(base, ".pb.go") || strings.HasSuffix(base, "_gen.go") || strings.HasSuffix(base, ".min.js") {
		return "builtin:generated"
	}
	if pathHasDir(f.Path, "vendor") || pathHasDir(f.Path, "node_modules") || pathHasDir(f.Path, "dist") {
		return "builtin:vendored"
	}
	if isToolData(f.Path) {
		return "builtin:tool_data"
	}
	if f.Added+f.Deleted > tooLargeLines {
		return "builtin:too_large"
	}
	return ""
}

// isToolData reports whether p is a data file a tool maintains: the tracker rewrites a
// record file on every update, so reviewing its diff says nothing about the change.
func isToolData(p string) bool {
	p = normalizeSlashes(p)
	return strings.HasPrefix(p, ".gofer/tracker/") && strings.HasSuffix(p, ".jsonl")
}

// ruleExclusion returns the reason for a file one of the repository's own `exclude:` globs
// takes out, or "" when none matches. The pattern travels in the reason, so a person can
// see which line of the rules file excluded the file.
func ruleExclusion(patterns []string, path string) string {
	for _, pattern := range patterns {
		if MatchGlob(pattern, path) {
			return "exclude:" + pattern
		}
	}
	return ""
}

// matchRules returns the docs of every rule whose globs match path.
func matchRules(rules []Rule, path string) []string {
	var out []string
	for _, rule := range rules {
		for _, pattern := range rule.Paths {
			if MatchGlob(pattern, path) {
				out = append(out, rule.Doc)
				break
			}
		}
	}
	return out
}

// manifestSummary renders the manifest as markdown: the range, the files to review (with
// their state and rules), the excluded files (with the reason) and, when task is set, the
// review focus.
func manifestSummary(m Manifest) string {
	var b strings.Builder
	b.WriteString("# Review manifest\n\n")
	fmt.Fprintf(&b, "Range: `%s..%s` head `%s` (base %s)\n\n", short(m.Base), short(m.Head), m.Head, m.Base)
	fmt.Fprintf(&b, "Files to review: %d; excluded: %d\n", len(m.Files), len(m.Excluded))
	if task := strings.TrimSpace(m.Task); task != "" {
		b.WriteString("\n## Review focus\n\n")
		b.WriteString(task)
		b.WriteString("\n")
	}
	b.WriteString("\n## Files to review\n\n")
	if len(m.Files) == 0 {
		b.WriteString("(no file to review)\n")
	}
	for _, f := range m.Files {
		fmt.Fprintf(&b, "- `%s` (%s, +%d/-%d)", f.Path, f.Status, f.Added, f.Deleted)
		if f.OldPath != "" {
			fmt.Fprintf(&b, " from `%s`", f.OldPath)
		}
		if len(f.Rules) > 0 {
			fmt.Fprintf(&b, " — rules: %s", strings.Join(f.Rules, ", "))
		}
		b.WriteString("\n")
	}
	if len(m.Excluded) > 0 {
		b.WriteString("\n## Excluded\n\n")
		for _, f := range m.Excluded {
			fmt.Fprintf(&b, "- `%s` (%s, +%d/-%d): %s\n", f.Path, f.Status, f.Added, f.Deleted, f.Reason)
		}
	}
	return b.String()
}

// short shortens a sha for a listing (a full sha is still in the manifest fields).
func short(sha string) string {
	if len(sha) > 10 {
		return sha[:10]
	}
	return sha
}
