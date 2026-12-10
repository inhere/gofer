package commands

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gookit/gcli/v3"

	"github.com/inhere/gofer/internal/buildinfo"
	"github.com/inhere/gofer/internal/config"
)

// A fresh `init server` is file mode: no store marker, so `project add --allow-exec` writes
// the file directly and needs no running server.
func TestInitServerDefaultIsFileModeAndProjectAddWritesFile(t *testing.T) {
	oldDet := initAgentDetector
	t.Cleanup(func() { initAgentDetector = oldDet })
	initAgentDetector = workerInitFixtureDetector()
	setTestHome(t, t.TempDir())
	t.Setenv(config.EnvConfigDir, t.TempDir())
	t.Setenv("GOFER_TOKEN", "change-me")

	path := filepath.Join(t.TempDir(), "config.yaml")
	c := bindCmd(NewInitCmd(buildinfo.Info{}))
	initOpts.config = path
	if err := runInit(c, buildinfo.Info{}); err != nil {
		t.Fatalf("init: %v", err)
	}
	got, _ := os.ReadFile(path)
	if strings.Contains(string(got), "\nconfig_store:") {
		t.Fatalf("default init must not write a store marker:\n%s", got)
	}

	host := t.TempDir()
	config.InputCfgFile = path
	t.Cleanup(func() { config.InputCfgFile = "" })
	addCmd := findSub(t, NewProjectCmd(), "add")
	ac := gcli.NewCommand(addCmd.Name, addCmd.Desc, nil)
	addCmd.Config(ac)
	ac.Arg("key").WithValue("demo")
	projectAddOpts.hostPath = host
	projectAddOpts.defaultAgent = ""
	projectAddOpts.allowAgents = gcli.Strings{"exec"}
	projectAddOpts.allowRunners = gcli.Strings{"server"}
	projectAddOpts.allowExec = true
	if err := runProjectAdd(ac, []string{"demo"}); err != nil {
		t.Fatalf("project add --allow-exec on a fresh file-mode config: %v", err)
	}
	cfg, _, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if p, ok := cfg.Projects["demo"]; !ok || !p.AllowExec {
		t.Fatalf("project not written with allow_exec: %+v", cfg.Projects)
	}
}

// `init server --store` opts in to store mode: the marker is written.
func TestInitServerStoreFlagWritesMarker(t *testing.T) {
	oldDet := initAgentDetector
	t.Cleanup(func() { initAgentDetector = oldDet })
	initAgentDetector = workerInitFixtureDetector()
	setTestHome(t, t.TempDir())
	t.Setenv(config.EnvConfigDir, t.TempDir())

	path := filepath.Join(t.TempDir(), "config.yaml")
	c := bindCmd(NewInitCmd(buildinfo.Info{}))
	initOpts.config = path
	initOpts.store = true
	if err := runInit(c, buildinfo.Info{}); err != nil {
		t.Fatalf("init --store: %v", err)
	}
	got, _ := os.ReadFile(path)
	if !strings.Contains(string(got), "\nconfig_store:\n  id: ") {
		t.Fatalf("--store must write the marker:\n%s", got)
	}
}
