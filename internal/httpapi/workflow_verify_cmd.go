package httpapi

import (
	"fmt"
	"strings"
)

// fillVerifyCmd gives the built-in `verify` workflow template the project's check command
// (projects.<key>.stage.verify_cmd) when the caller named none, so a run made that way is the
// one the stage verify gate counts. A project or global template of the same name is the
// owner's own and is left alone, and so is a call that names its own `cmd`.
func (s *Server) fillVerifyCmd(name, source, projectKey string, vars map[string]string) error {
	if name != "verify" || source != "builtin" || strings.TrimSpace(vars["cmd"]) != "" {
		return nil
	}
	cmd := ""
	if cfg := s.jobs.Config(); cfg != nil {
		cmd = cfg.StageVerifyCmdFor(projectKey)
	}
	if cmd == "" {
		return fmt.Errorf("the verify template needs a check command: pass --var cmd=<command>, or set projects.%s.stage.verify_cmd so it is used by default", projectKey)
	}
	vars["cmd"] = cmd
	return nil
}
