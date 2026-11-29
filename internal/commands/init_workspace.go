package commands

import (
	"fmt"
	"os"
	"sort"

	"github.com/inhere/gofer/internal/agent"
	"github.com/inhere/gofer/internal/config"
)

// initAgentDetector is the detect pass the init commands use to decide which agent
// CLIs this host actually has. It is a package var (like the other CLI seams) so
// tests can make the generated config deterministic instead of depending on the
// developer's PATH; production uses the same probe as every other assembly path.
var initAgentDetector agent.Detector = agent.DefaultDetector()

// defaultWorkspaceProjectKey is the project key `gofer init` registers for the
// default workspace (F-g).
const defaultWorkspaceProjectKey = config.DefaultProjectKey

// sortedDetectKeys returns the probed agent keys in a stable order, so the wizard's
// report does not shuffle between runs (Go map iteration is random). `exec` is left
// out: it is built in and is never something the operator has to install.
func sortedDetectKeys(detected map[string]agent.DetectResult) []string {
	keys := make([]string, 0, len(detected))
	for key := range detected {
		if key == agent.ExecAgentKey {
			continue
		}
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// detectedAgents returns the agent keys this host reports, with their detect result,
// sorted — the wizard's "探测到 agents: claude ✓ omp ✓ codex ✗" line and the source of
// the agents block it writes (only the available ones are declared).
func detectedAgents(det agent.Detector) ([]string, map[string]agent.DetectResult) {
	resolved, detected := agent.Resolve(&config.Config{}, det)
	keys := make([]string, 0, len(resolved.InjectedAgents()))
	for key := range resolved.InjectedAgents() {
		if key == agent.ExecAgentKey {
			continue
		}
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys, detected
}

// agentConfigsFor returns the resolved config entries of the DETECTED agent keys, so
// a generated worker.yaml declares exactly the CLIs this host has. Undetected
// templates are absent by construction (agent.Resolve only injects available ones),
// and the built-in exec agent is left out — it needs no declaration.
func agentConfigsFor(det agent.Detector, keys []string) map[string]config.AgentConfig {
	resolved, _ := agent.Resolve(&config.Config{}, det)
	out := make(map[string]config.AgentConfig, len(keys))
	for _, key := range keys {
		if ac, ok := resolved.Agents[key]; ok {
			out[key] = ac
		}
	}
	return out
}

// inlineWorkspaceHint is the one-liner the worker wizard prints about the default
// workspace: a POLICY worker does not own its project list (the server pushes it), so
// the directory is created locally and the project is registered server-side.
func inlineWorkspaceHint(wsDir string) string {
	return cliText("cli.setup.init.workspace_hint", "dir", wsDir, "project", defaultWorkspaceProjectKey)
}

// ensureWorkspaceDir creates the (flag/env/home-resolved) workspace directory and
// returns its path. Shared by `gofer init server` and the worker wizard; an existing
// directory is left untouched.
func ensureWorkspaceDir(explicit string) (string, error) {
	dir, err := config.WorkspaceDir(explicit)
	if err != nil {
		return "", fmt.Errorf("resolve default workspace: %w", err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("create default workspace %s: %w", dir, err)
	}
	return dir, nil
}
