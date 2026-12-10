package commands

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inhere/gofer/internal/buildinfo"
	"github.com/inhere/gofer/internal/config"
)

// setTestHome points os.UserHomeDir() at a temp dir on both platforms (HOME on
// unix, USERPROFILE on Windows) so the default workspace is never created in the
// developer's real home.
func setTestHome(t *testing.T, home string) {
	t.Helper()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
}

// TestInitServerWorkspaceFlag: an explicit --workspace declares that directory as the
// `default` project (and creates it); without the flag no default project is written.
func TestInitServerWorkspaceFlag(t *testing.T) {
	oldDet := initAgentDetector
	t.Cleanup(func() { initAgentDetector = oldDet })
	initAgentDetector = workerInitFixtureDetector()

	run := func(t *testing.T, workspace string) string {
		t.Helper()
		setTestHome(t, t.TempDir())
		t.Setenv(config.EnvConfigDir, t.TempDir())
		t.Setenv(config.EnvWorkspace, "")
		out := filepath.Join(t.TempDir(), "config.yaml")
		c := bindCmd(NewInitCmd(buildinfo.Info{}))
		initOpts.config, initOpts.force, initOpts.workspace = out, false, workspace
		t.Cleanup(func() { initOpts.config, initOpts.workspace = "", "" })
		if err := runInit(c, buildinfo.Info{}); err != nil {
			t.Fatalf("init server: %v", err)
		}
		return out
	}

	t.Run("with --workspace", func(t *testing.T) {
		ws := filepath.Join(t.TempDir(), "ws-flag")
		cfgPath := run(t, ws)
		if fi, err := os.Stat(ws); err != nil || !fi.IsDir() {
			t.Fatalf("workspace %s not created (%v)", ws, err)
		}
		cfg, _, err := config.Load(cfgPath)
		if err != nil {
			t.Fatalf("load generated config: %v", err)
		}
		def, ok := cfg.Projects["default"]
		if !ok || def.HostPath != slashPath(ws) && def.HostPath != ws {
			t.Fatalf("default project = %+v, want host_path %q", cfg.Projects, ws)
		}
		if len(def.AllowedAgents) != 2 || def.AllowedAgents[0] != "claude" || def.AllowedAgents[1] != "codex" {
			t.Fatalf("allowed_agents = %v, want the detected [claude codex]", def.AllowedAgents)
		}
		if id, _ := cfg.StoreMarkerID(); id != "" {
			t.Fatal("a default (file mode) init must not write the store marker")
		}
	})

	t.Run("without --workspace", func(t *testing.T) {
		cfgPath := run(t, "")
		got, err := os.ReadFile(cfgPath)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(got), "\n  default:\n") {
			t.Fatalf("no default project may be written without --workspace:\n%s", got)
		}
	})
}
