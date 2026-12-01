package httpapi

import (
	"fmt"
	"strings"
)

// fillVerifyCmd gives the built-in `verify` workflow template the project's check command
// (projects.<key>.stage.verify_cmd, else the repository's .gofer/stage.yaml) when the caller named none, so a run made that way is the
// one the stage verify gate counts. A project or global template of the same name is the
// owner's own and is left alone, and so is a call that names its own `cmd`.
func (s *Server) fillVerifyCmd(name, source, projectKey string, vars map[string]string) error {
	if name != "verify" || source != "builtin" {
		return nil
	}
	if err := s.fillVerifyRepo(projectKey, vars); err != nil {
		return err
	}
	if strings.TrimSpace(vars["cmd"]) != "" {
		return nil
	}
	cmd := ""
	if svc := s.stages(); svc != nil {
		cmd, _ = svc.VerifyCmdFor(projectKey, vars["repo"])
	} else if cfg := s.jobs.Config(); cfg != nil {
		cmd = cfg.StageVerifyCmdFor(projectKey)
	}
	if cmd == "" {
		return fmt.Errorf("the verify template needs a check command: pass --var cmd=<command>, or set projects.%s.stage.verify_cmd, or write verify_cmd in the repository's .gofer/stage.yaml, so it is used by default", projectKey)
	}
	vars["cmd"] = cmd
	return nil
}

// fillVerifyRepo validates the `repo` variable of the built-in verify template and, when the
// caller did not set it, fills the repository the project's flow works in (stage.Service).
func (s *Server) fillVerifyRepo(projectKey string, vars map[string]string) error {
	svc := s.stages()
	if svc == nil {
		return nil
	}
	repo, set := vars["repo"]
	if !set {
		repo = svc.VerifyRepoFor(projectKey, vars["commit"])
	}
	clean, err := svc.CleanVerifyRepo(projectKey, repo)
	if err != nil {
		return err
	}
	if clean != "" || set {
		vars["repo"] = clean
	}
	return nil
}
