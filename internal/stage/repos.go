package stage

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/inhere/gofer/internal/jobstore"
)

// A project root may hold independent git repositories the root repository does not track
// (a monorepo-style workspace). A doc link is a path relative to the project root, so the
// repository that can answer "is it committed" is the nearest one above the doc, not the root.

// repoOfDoc resolves a doc link path (already cleaned, slash-separated, inside the project
// root) to the repository that holds it: dir is that repository's work tree and relIn the
// doc's path inside it. The search starts at the doc's directory and climbs to the project
// root, which is the fallback (and the answer when no nested repository exists).
func repoOfDoc(root, rel string) (dir, relIn string) {
	parts := strings.Split(rel, "/")
	for n := len(parts) - 1; n >= 1; n-- {
		d := filepath.Join(root, filepath.FromSlash(strings.Join(parts[:n], "/")))
		if _, err := os.Stat(filepath.Join(d, ".git")); err == nil {
			return d, strings.Join(parts[n:], "/")
		}
	}
	return root, rel
}

// docRepoOf is repoOfDoc of a raw doc link ref; ok=false when the ref is not a valid
// project-relative path (the caller reports that).
func (in evalInput) docRepoOf(ref string) (dir, relIn string, ok bool) {
	rel, ok := cleanDocPath(ref)
	if !ok {
		return "", "", false
	}
	if in.repo == "" {
		return "", rel, true
	}
	dir, relIn = repoOfDoc(in.repo, rel)
	return dir, relIn, true
}

// cleanRepoDir validates a flow's repository sub-directory: relative to the project root, no
// way out of it. The result is slash-separated.
func cleanRepoDir(p string) (string, bool) {
	return cleanDocPath(p)
}

// resolveCodeRepo is the repository the flow's code lives in: the explicit sub-directory of
// the flow, else the repository of the first design / plan doc that sits in a nested one,
// else the project root. dirRel is "" for the root.
func (in evalInput) resolveCodeRepo() (dir, dirRel string) {
	if in.repo == "" {
		return "", ""
	}
	if c, ok := cleanRepoDir(in.ws.Repo); ok {
		return filepath.Join(in.repo, filepath.FromSlash(c)), c
	}
	for _, role := range []string{jobstore.WorkDocRoleDesign, jobstore.WorkDocRolePlan} {
		for _, l := range in.linksOf(jobstore.WorkLinkDoc, role) {
			rel, ok := cleanDocPath(l.Ref)
			if !ok {
				continue
			}
			d, relIn := repoOfDoc(in.repo, rel)
			if d != in.repo {
				return d, strings.TrimSuffix(strings.TrimSuffix(rel, relIn), "/")
			}
		}
	}
	return in.repo, ""
}

// atCode is the input with the flow's code repository as its git root: the verify gate and
// the commit recorded when doing finishes compare commits there.
func (in evalInput) atCode() evalInput {
	if in.codeRepo != "" {
		in.repo = in.codeRepo
	}
	return in
}
