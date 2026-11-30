package stage

import (
	"encoding/json"

	"github.com/inhere/gofer/internal/jobstore"
)

// The built-in verify template checks a commit out in the repository its `repo` variable
// names (the step's cwd). For a workspace project whose code lives in a nested repository
// the gate counts a run only when it checked out the flow's code repository, and it never
// counts a run of a template kept in the project's own `.gofer/workflows`: the agent under
// check can edit that file, so only the built-in and the server-wide templates are trusted.

// isRepoTemplateRun reports whether w is a run of a template taken from the project's
// repository. A run recorded before the template source was kept is not one.
func isRepoTemplateRun(w jobstore.Workflow) bool {
	return w.TemplateSource == "project"
}

// runRepo is the sub-directory (relative to the project root, slash-separated, "" = the
// root) the run's check step was told to run in, read from the spec stored at submit.
func runRepo(w jobstore.Workflow) (string, bool) {
	var spec struct {
		Steps []struct {
			Cwd string `json:"cwd"`
		} `json:"steps"`
	}
	if err := json.Unmarshal([]byte(w.SpecJSON), &spec); err != nil || len(spec.Steps) != 1 {
		return "", false
	}
	cwd := spec.Steps[0].Cwd
	if cwd == "" {
		return "", true
	}
	c, ok := cleanRepoDir(cwd)
	return c, ok
}

// runRepoMatches reports whether the built-in verify run w checked out the flow's code
// repository (in.codeRel, "" for the project root).
func (in evalInput) runRepoMatches(w jobstore.Workflow) bool {
	got, ok := runRepo(w)
	return ok && got == in.codeRel
}

// codeRepoLabel names the flow's code repository for a gate message.
func (in evalInput) codeRepoLabel() string {
	if in.codeRel == "" {
		return "the project root"
	}
	return in.codeRel
}
