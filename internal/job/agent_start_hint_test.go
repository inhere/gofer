package job

import (
	"os/exec"
	"strings"
	"testing"

	"github.com/inhere/gofer/internal/agent"
	"github.com/inhere/gofer/internal/config"
)

// TestMissingAgentExecutableCarriesInstallHint: when the agent's CLI is not found
// on the executing machine, the job error appends the same official install hint
// `init` / `config validate` print. An agent without a known hint keeps the
// original error untouched.
func TestMissingAgentExecutableCarriesInstallHint(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	cfg := &config.Config{
		Storage: config.StorageConfig{Root: root},
		Server:  config.ServerConfig{Language: "en"},
		Projects: map[string]config.ProjectConfig{
			"self": {
				HostPath:       root,
				AllowedAgents:  []string{"codex", "custom"},
				AllowedRunners: []string{"local"},
			},
		},
		Agents: map[string]config.AgentConfig{
			"codex":  {Type: agent.TypeCLIAgent, Command: "gofer-missing-codex-xyz", Args: []string{"{{prompt}}"}},
			"custom": {Type: agent.TypeCLIAgent, Command: "gofer-missing-custom-xyz", Args: []string{"{{prompt}}"}},
		},
	}
	s := newServiceFromCfg(t, root, cfg)

	res := submitAndWait(t, s, JobRequest{
		ProjectKey: "self", Agent: "codex", Runner: "local",
		Prompt: "hi", Cwd: ".", TimeoutSec: 30, RulesResolved: true,
	})
	if res.Status != StatusFailed {
		t.Fatalf("codex job status = %q (err=%s), want failed", res.Status, res.Error)
	}
	if !strings.Contains(res.Error, "gofer-missing-codex-xyz") {
		t.Errorf("job error lost the executable failure: %q", res.Error)
	}
	wantHint := "install with: npm install -g @openai/codex (official docs: https://github.com/openai/codex#installing-and-running-codex-cli)"
	if !strings.Contains(res.Error, wantHint) {
		t.Errorf("job error missing the install hint %q: %q", wantHint, res.Error)
	}

	custom := submitAndWait(t, s, JobRequest{
		ProjectKey: "self", Agent: "custom", Runner: "local",
		Prompt: "hi", Cwd: ".", TimeoutSec: 30, RulesResolved: true,
	})
	if custom.Status != StatusFailed {
		t.Fatalf("custom job status = %q (err=%s), want failed", custom.Status, custom.Error)
	}
	if strings.Contains(custom.Error, "install with") {
		t.Errorf("agent without an install hint got one anyway: %q", custom.Error)
	}
}

func TestIsExecutableNotFound(t *testing.T) {
	t.Parallel()
	if !isExecutableNotFound(&exec.Error{Name: "codex", Err: exec.ErrNotFound}) {
		t.Fatal("exec.Error wrapping ErrNotFound must count as executable not found")
	}
	if isExecutableNotFound(exec.ErrWaitDelay) {
		t.Fatal("an unrelated exec error must not count as executable not found")
	}
}
