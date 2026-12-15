package job

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"

	"github.com/inhere/gofer/internal/agent"
)

// agentStartHintError appends the official install hint (the same text `init` /
// `config validate` print) to a failure caused by the agent's executable not
// being found on the executing machine. The hint is resolved from the job's
// agent key and config, in the job's language; agents without a known hint keep
// the original error untouched. Appending here — in execute, on the machine that
// ran the job — makes the hint travel back with a worker-run job's error too.
func (s *Service) agentStartHintError(entry *jobEntry, err error) error {
	if err == nil || !isExecutableNotFound(err) {
		return err
	}
	cfg := s.config()
	if cfg == nil {
		return err
	}
	entry.mu.Lock()
	key, projectKey := entry.result.Agent, entry.result.ProjectKey
	entry.mu.Unlock()
	ac, ok := agent.ResolveAgent(cfg, key)
	if !ok {
		return err
	}
	hint := agent.InstallHint(key, ac, runtime.GOOS, cfg.LanguageFor(projectKey))
	if hint == "" {
		return err
	}
	return fmt.Errorf("%w; %s", err, hint)
}

// isExecutableNotFound reports whether err is the failure of starting a process
// whose executable does not exist: LookPath's exec.ErrNotFound ("executable file
// not found in $PATH") or the OS fork/exec ENOENT for an explicit path.
func isExecutableNotFound(err error) bool {
	if errors.Is(err, exec.ErrNotFound) {
		return true
	}
	var pe *os.PathError
	if errors.As(err, &pe) && strings.HasPrefix(pe.Op, "fork/exec") && errors.Is(pe.Err, os.ErrNotExist) {
		return true
	}
	return false
}
