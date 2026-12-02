package stage

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/project"
)

// maxRepoScanDepth bounds how deep below the project root a nested repository is looked for.
const maxRepoScanDepth = 3

// skipScanDirs are directories never entered when looking for nested repositories.
var skipScanDirs = map[string]bool{"node_modules": true, ".worktrees": true, ".git": true, "vendor": true}

// CleanVerifyRepo validates the `repo` variable of the built-in verify template: a
// sub-directory of the project root, no way out of it. "" and "." both mean the project
// root. The result is slash-separated.
func (s *Service) CleanVerifyRepo(projectKey, repo string) (string, error) {
	repo = strings.TrimSpace(repo)
	if repo == "" || repo == "." {
		return "", nil
	}
	c, ok := cleanRepoDir(repo)
	if !ok {
		return "", fmt.Errorf("repo %q must be a sub-directory of the project root", repo)
	}
	if root := s.rootOf(projectKey); root != "" {
		if _, err := project.SafeJoin(root, c); err != nil {
			return "", err
		}
	}
	return c, nil
}

// rootOf is the execution root of a project; "" when it is not registered here.
func (s *Service) rootOf(projectKey string) string {
	c := s.config()
	if c == nil || projectKey == "" {
		return ""
	}
	p, ok := c.Projects[projectKey]
	if !ok {
		return ""
	}
	return c.ExecPath(p)
}

// VerifyRepoFor is the repository the built-in verify template should check commit out in
// when the caller named none: the code repository the project's current flow recorded
// (the flow at its verify step first, else the most recently changed one), else — with no
// flow — the one nested repository that holds commit when the project root repository does
// not. "" means the project root.
func (s *Service) VerifyRepoFor(projectKey, commit string) string {
	root := s.rootOf(projectKey)
	if root == "" {
		return ""
	}
	if pick, hasOpen := s.pickOpenFlow(projectKey); hasOpen {
		if item, ok, err := s.store.GetWorkItem(pick.WorkItemID); err == nil && ok {
			if in, err := s.evalInputOf(pick, item); err == nil {
				return in.codeRel
			}
		}
		return ""
	}
	commit = strings.TrimSpace(commit)
	if commit == "" {
		return ""
	}
	// Without a flow the answer costs a directory walk and one git run per nested repository
	// (every submit of the verify template paid it): it is kept for a short while.
	key, now := verifyRepoKey{project: projectKey, commit: commit}, s.now()
	if v, ok := s.verifyRepos.get(key, now, factTTL); ok {
		return v
	}
	found := s.nestedRepoHolding(root, commit)
	s.verifyRepos.put(key, found, now)
	return found
}

// nestedRepoHolding is the one nested repository that holds commit when the project root
// repository does not; "" when the root has it, none has it, or it is ambiguous.
func (s *Service) nestedRepoHolding(root, commit string) string {
	if s.hasCommit(root, commit) {
		return ""
	}
	found := ""
	for _, rel := range nestedRepos(root, "", 1) {
		if s.hasCommit(filepath.Join(root, filepath.FromSlash(rel)), commit) {
			if found != "" {
				return "" // ambiguous: leave it to the root, the caller can pass repo
			}
			found = rel
		}
	}
	return found
}

// hasCommit reports whether the repository at dir has the commit.
func (s *Service) hasCommit(dir, commit string) bool {
	_, err := s.gitAt(dir, "rev-parse", "--verify", "--quiet", commit+"^{commit}")
	return err == nil
}

// nestedRepos lists the sub-directories (slash-separated, relative to root) below rel that
// are the work tree of their own git repository, down to maxRepoScanDepth. A repository's
// own sub-directories are not entered.
func nestedRepos(root, rel string, depth int) []string {
	entries, err := os.ReadDir(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if !e.IsDir() || skipScanDirs[e.Name()] {
			continue
		}
		sub := e.Name()
		if rel != "" {
			sub = rel + "/" + e.Name()
		}
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(sub), ".git")); err == nil {
			out = append(out, sub)
			continue
		}
		if depth < maxRepoScanDepth {
			out = append(out, nestedRepos(root, sub, depth+1)...)
		}
	}
	return out
}

// pickOpenFlow is the project's flow in progress: the one at its verify step first, else the
// first listed (the most recently changed one); ok=false when it has none.
func (s *Service) pickOpenFlow(projectKey string) (jobstore.WorkStage, bool) {
	open, err := s.store.ListOpenWorkStages(projectKey)
	if err != nil || len(open) == 0 {
		return jobstore.WorkStage{}, false
	}
	for _, ws := range open {
		if ws.StepName() == StepVerify {
			return ws, true
		}
	}
	return open[0], true
}

// currentFlow is pickOpenFlow with its work item; ok=false when the project has no flow in
// progress or the item cannot be read.
func (s *Service) currentFlow(projectKey string) (jobstore.WorkStage, jobstore.WorkItem, bool) {
	pick, ok := s.pickOpenFlow(projectKey)
	if !ok {
		return jobstore.WorkStage{}, jobstore.WorkItem{}, false
	}
	item, found, err := s.store.GetWorkItem(pick.WorkItemID)
	if err != nil || !found {
		return jobstore.WorkStage{}, jobstore.WorkItem{}, false
	}
	return pick, item, true
}
