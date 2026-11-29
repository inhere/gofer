package commands

import (
	"fmt"
	"os"
	"sort"
	"strings"

	yaml "github.com/goccy/go-yaml"

	"github.com/inhere/gofer/internal/agent"
	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/util"
)

// `gofer init server --workspace <dir>` declares the given directory as the `default`
// project in the generated file. Without the flag init writes no default project at all
// (the runtime injects the built-in one).

// detectedAgentKeys probes the host through det and returns the installed agent keys,
// sorted. Only template-injected keys count; `exec` is built in and left out.
func detectedAgentKeys(det agent.Detector) []string {
	resolved, _ := agent.Resolve(&config.Config{}, det)
	keys := make([]string, 0, len(resolved.InjectedAgents()))
	for key := range resolved.InjectedAgents() {
		if key == agent.ExecAgentKey {
			continue
		}
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// withDeclaredWorkspace returns tmpl with a `default` project for explicitWorkspace inserted
// into its `projects:` mapping, and the resolved directory.
func withDeclaredWorkspace(tmpl, explicitWorkspace string) (string, string, error) {
	dir, err := config.WorkspaceDir(explicitWorkspace)
	if err != nil {
		return "", "", fmt.Errorf("resolve default workspace: %w", err)
	}
	out, err := insertDefaultProjectEntry(tmpl, config.DefaultWorkspaceProject(dir, detectedAgentKeys(initAgentDetector)))
	return out, dir, err
}

// insertDefaultProjectEntry inserts a `default:` entry as the FIRST child of the
// template's top-level `projects:` mapping. A textual insert (not a yaml round trip)
// keeps the template's comments.
func insertDefaultProjectEntry(tmpl string, proj config.ProjectConfig) (string, error) {
	raw, err := yaml.Marshal(map[string]config.ProjectConfig{defaultWorkspaceProjectKey: proj})
	if err != nil {
		return "", err
	}
	block := indentBlock(strings.TrimRight(string(raw), "\n"), "  ")

	lines := strings.Split(tmpl, "\n")
	for i, ln := range lines {
		if strings.TrimRight(ln, " \t\r") != "projects:" {
			continue
		}
		out := make([]string, 0, util.CapSum(len(lines), len(strings.Split(block, "\n")), 4))
		out = append(out, lines[:i+1]...)
		out = append(out,
			"  # "+cliText("cli.setup.init.workspace_comment_1"),
			"  # "+cliText("cli.setup.init.workspace_comment_2"),
		)
		out = append(out, strings.Split(block, "\n")...)
		out = append(out, lines[i+1:]...)
		return strings.Join(out, "\n"), nil
	}
	return "", fmt.Errorf("embedded template has no top-level `projects:` key to extend")
}

// indentBlock prefixes every line of s with prefix (an empty line stays empty).
func indentBlock(s, prefix string) string {
	lines := strings.Split(s, "\n")
	for i, ln := range lines {
		if ln == "" {
			continue
		}
		lines[i] = prefix + ln
	}
	return strings.Join(lines, "\n")
}

// createWorkspaceDir makes the workspace directory (an existing one is left untouched).
func createWorkspaceDir(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create default workspace %s: %w", dir, err)
	}
	return nil
}
