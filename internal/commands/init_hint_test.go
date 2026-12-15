package commands

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inhere/gofer/internal/buildinfo"
	"github.com/inhere/gofer/internal/config"
)

func TestSetConfigEnvCmd(t *testing.T) {
	if got, want := setConfigEnvCmd("windows", `D:\x\config.yaml`), `$env:GOFER_CONFIG="D:\x\config.yaml"`; got != want {
		t.Errorf("windows: got %q, want %q", got, want)
	}
	if got, want := setConfigEnvCmd("linux", "/h/config.yaml"), "export GOFER_CONFIG=/h/config.yaml"; got != want {
		t.Errorf("linux: got %q, want %q", got, want)
	}
}

// runInitServerForTest runs `gofer init server` with the given flags and returns
// what it printed.
func runInitServerForTest(t *testing.T, configure func()) string {
	t.Helper()
	resetInitOpts(t)
	c := bindCmd(NewInitCmd(buildinfo.Info{}))
	c.Arg("target").WithValue("server")
	initOpts.project, initOpts.config, initOpts.force = false, "", false
	if configure != nil {
		configure()
	}
	var err error
	out := captureOutput(t, func() { err = runInit(c, buildinfo.Info{}) })
	if err != nil {
		t.Fatalf("init server: %v", err)
	}
	return out
}

// TestInitServerDefaultPathHasNoConfigEnvHint: a config written at the default
// lookup path (<config-dir>/config.yaml) is found from any directory already, so
// the GOFER_CONFIG export tip would only make the operator think it is required.
func TestInitServerDefaultPathHasNoConfigEnvHint(t *testing.T) {
	setTestHome(t, t.TempDir())
	cfgDir := t.TempDir()
	t.Setenv(config.EnvConfigDir, cfgDir)
	t.Setenv(config.EnvConfigPath, "")
	t.Setenv(config.EnvRunMode, "")
	chdirTemp(t)

	out := runInitServerForTest(t, nil)
	if _, err := os.Stat(filepath.Join(cfgDir, "config.yaml")); err != nil {
		t.Fatalf("default config not written: %v", err)
	}
	if strings.Contains(out, "GOFER_CONFIG") {
		t.Fatalf("default-path init printed the GOFER_CONFIG tip:\n%s", out)
	}
}

// TestInitServerNonDefaultPathShowsConfigEnvHint: a config written anywhere the
// default lookup chain does not find from another directory (-p ./.gofer.yaml or
// -o elsewhere) still gets the GOFER_CONFIG pointer tip.
func TestInitServerNonDefaultPathShowsConfigEnvHint(t *testing.T) {
	setTestHome(t, t.TempDir())
	cfgDir := t.TempDir()
	t.Setenv(config.EnvConfigDir, cfgDir)
	t.Setenv(config.EnvConfigPath, "")
	t.Setenv(config.EnvRunMode, "")
	cwd := chdirTemp(t)

	projectOut := runInitServerForTest(t, func() { initOpts.project = true })
	if _, err := os.Stat(filepath.Join(cwd, ".gofer.yaml")); err != nil {
		t.Fatalf("project config not written: %v", err)
	}
	if !strings.Contains(projectOut, "GOFER_CONFIG") {
		t.Fatalf("init server -p did not print the GOFER_CONFIG tip:\n%s", projectOut)
	}

	other := filepath.Join(t.TempDir(), "custom.yaml")
	outputOut := runInitServerForTest(t, func() { initOpts.config = other })
	if _, err := os.Stat(other); err != nil {
		t.Fatalf("-o config not written: %v", err)
	}
	if !strings.Contains(outputOut, "GOFER_CONFIG") {
		t.Fatalf("init server -o did not print the GOFER_CONFIG tip:\n%s", outputOut)
	}
}

// TestInitServerConfigEnvDirMovesDefaultLookup: when GOFER_CONFIG_DIR points to a
// custom directory, its config.yaml IS the default lookup path (no tip), while a
// file written outside it is not (tip).
func TestInitServerConfigEnvDirMovesDefaultLookup(t *testing.T) {
	setTestHome(t, t.TempDir())
	cfgDir := t.TempDir()
	t.Setenv(config.EnvConfigDir, cfgDir)
	t.Setenv(config.EnvConfigPath, "")
	t.Setenv(config.EnvRunMode, "")
	chdirTemp(t)

	if out := runInitServerForTest(t, nil); strings.Contains(out, "GOFER_CONFIG") {
		t.Fatalf("GOFER_CONFIG_DIR default path printed the tip:\n%s", out)
	}
	old := filepath.Join(t.TempDir(), "old-default.yaml")
	if out := runInitServerForTest(t, func() { initOpts.config = old }); !strings.Contains(out, "GOFER_CONFIG") {
		t.Fatalf("a config outside the GOFER_CONFIG_DIR lookup chain printed no tip:\n%s", out)
	}
}

