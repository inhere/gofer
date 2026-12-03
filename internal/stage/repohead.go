package stage

import (
	"bufio"
	"os"
	"path/filepath"
	"strings"
)

// nestedReposOf is nestedRepos(root, "", 1), kept for factTTL: the walk stats every directory
// down to maxRepoScanDepth, which in a project root with many sub-directories costs a second or
// more, and a gate view needs it each time.
func (s *Service) nestedReposOf(root string) []string {
	now := s.now()
	if v, ok := s.nested.get(root, now, factTTL); ok {
		return v
	}
	v := skipTempRepos(nestedRepos(root, "", 1))
	s.nested.put(root, v, now)
	return v
}

// autoLinkSkipDirs are directory names whose repositories the doc auto-link scan leaves out:
// scratch copies and worktrees (`.worktrees` is already never entered by nestedRepos). A project
// root keeping dozens of them made every cold scan start dozens of git processes.
var autoLinkSkipDirs = map[string]bool{"tmp": true, ".worktrees": true}

// skipTempRepos drops the repositories that sit under an autoLinkSkipDirs directory.
func skipTempRepos(rels []string) []string {
	out := rels[:0:0]
	for _, rel := range rels {
		skip := false
		for _, seg := range strings.Split(rel, "/") {
			if autoLinkSkipDirs[seg] {
				skip = true
				break
			}
		}
		if !skip {
			out = append(out, rel)
		}
	}
	return out
}

// repoHead is the commit the work tree at dir has checked out, read from the repository's files
// (HEAD, the branch ref, packed-refs) without starting git: a git process costs tens of
// milliseconds on Windows, and the answers kept per HEAD (the auto-link scan) must be checked on
// every view. "" when it cannot be told this way (not a repository, an unusual layout such as
// reftable); the caller then falls back to a time limit.
func repoHead(dir string) string {
	gitDir := filepath.Join(dir, ".git")
	fi, err := os.Stat(gitDir)
	if err != nil {
		return ""
	}
	if !fi.IsDir() {
		// A linked work tree: ".git" is a file "gitdir: <path>".
		b, err := os.ReadFile(gitDir)
		if err != nil {
			return ""
		}
		p, ok := strings.CutPrefix(strings.TrimSpace(string(b)), "gitdir:")
		if !ok {
			return ""
		}
		p = strings.TrimSpace(p)
		if !filepath.IsAbs(p) {
			p = filepath.Join(dir, p)
		}
		gitDir = p
	}
	common := gitDir
	if b, err := os.ReadFile(filepath.Join(gitDir, "commondir")); err == nil {
		c := strings.TrimSpace(string(b))
		if !filepath.IsAbs(c) {
			c = filepath.Join(gitDir, c)
		}
		common = c
	}
	b, err := os.ReadFile(filepath.Join(gitDir, "HEAD"))
	if err != nil {
		return ""
	}
	head := strings.TrimSpace(string(b))
	ref, symbolic := strings.CutPrefix(head, "ref:")
	if !symbolic {
		if shaRe.MatchString(head) {
			return head
		}
		return ""
	}
	ref = strings.TrimSpace(ref)
	if ref == "" || strings.Contains(ref, "..") {
		return ""
	}
	for _, base := range []string{gitDir, common} {
		if b, err := os.ReadFile(filepath.Join(base, filepath.FromSlash(ref))); err == nil {
			if sha := strings.TrimSpace(string(b)); shaRe.MatchString(sha) {
				return sha
			}
			return ""
		}
	}
	f, err := os.Open(filepath.Join(common, "packed-refs"))
	if err != nil {
		return ""
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		sha, name, ok := strings.Cut(sc.Text(), " ")
		if ok && name == ref && shaRe.MatchString(sha) {
			return sha
		}
	}
	return ""
}
