package commands

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inhere/gofer/internal/buildinfo"
	"github.com/inhere/gofer/internal/config"
)

// The `gofer init` scope default flipped: every target lands in the user-global
// place unless -p/--project is given, which writes the current directory instead.
// These tests pin the scope for the three targets whose landing points differ
// (server / skill / hooks, plus the jcode exception); config_test.go covers the
// server & skill counterparts of the same rule.

// resetInitOpts restores every init flag a test may have set.
func resetInitOpts(t *testing.T) {
	t.Helper()
	old := initOpts
	t.Cleanup(func() { initOpts = old })
}

// initHooksInHome isolates the user-level hook targets (HOME plus the two env
// overrides the omp / jcode hook paths read) and returns that home.
func initHooksInHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	setTestHome(t, home)
	t.Setenv("PI_CODING_AGENT_DIR", "")
	t.Setenv("JCODE_HOME", "")
	return home
}

// chdirTemp switches into a fresh temp dir and restores the cwd on cleanup.
func chdirTemp(t *testing.T) string {
	t.Helper()
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	dir := t.TempDir()
	// Register the chdir-back AFTER t.TempDir: cleanups run LIFO, so the cwd is
	// restored BEFORE TempDir's RemoveAll — Windows refuses to delete the
	// process's working directory.
	t.Cleanup(func() { _ = os.Chdir(cwd) })
	if err := os.Chdir(dir); err != nil {
		t.Fatalf("chdir: %v", err)
	}
	return dir
}

// installHooksFor installs one agent's hooks with the given scope.
func installHooksFor(t *testing.T, agent string, project bool) error {
	t.Helper()
	c := bindCmd(NewInitCmd(buildinfo.Info{}))
	c.Arg("target").WithValue("hooks")
	initOpts.config, initOpts.force, initOpts.remove, initOpts.primeOnly = "", false, false, false
	initOpts.agent, initOpts.project = agent, project
	var err error
	captureOutput(t, func() { err = runInit(c, buildinfo.Info{}) })
	return err
}

// TestInitHooksDefaultsToHome: plain `init hooks` writes the user-level config
// (~/.claude/settings.json) so the relay works in every workspace, and leaves the
// current directory alone.
func TestInitHooksDefaultsToHome(t *testing.T) {
	home := initHooksInHome(t)
	resetInitOpts(t)
	cwd := chdirTemp(t)

	if err := installHooksFor(t, "claude", false); err != nil {
		t.Fatalf("init hooks: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, ".claude", "settings.json")); err != nil {
		t.Fatalf("user-level claude hooks not written: %v", err)
	}
	missing(t, filepath.Join(cwd, ".claude"))
}

// TestInitHooksProjectWritesCwd: `init hooks -p` writes ./.claude/settings.json in
// the current directory and leaves the home config alone.
func TestInitHooksProjectWritesCwd(t *testing.T) {
	home := initHooksInHome(t)
	resetInitOpts(t)
	cwd := chdirTemp(t)

	if err := installHooksFor(t, "claude", true); err != nil {
		t.Fatalf("init hooks -p: %v", err)
	}
	if _, err := os.Stat(filepath.Join(cwd, ".claude", "settings.json")); err != nil {
		t.Fatalf("project-level claude hooks not written: %v", err)
	}
	missing(t, filepath.Join(home, ".claude"))
}

// TestInitHooksJcodeScope: jcode has only a user-level config, so the default
// (user-global) installs it, while -p is refused with a message naming both ways to
// place it.
func TestInitHooksJcodeScope(t *testing.T) {
	home := initHooksInHome(t)
	resetInitOpts(t)
	chdirTemp(t)

	if err := installHooksFor(t, "jcode", false); err != nil {
		t.Fatalf("init hooks -a jcode: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, ".jcode", "config.toml")); err != nil {
		t.Fatalf("user-level jcode config not written: %v", err)
	}

	err := installHooksFor(t, "jcode", true)
	if err == nil {
		t.Fatal("init hooks -p -a jcode must be refused: jcode has no project level")
	}
	assertCodedExit(t, err)
	for _, want := range []string{"jcode", "-p", "-o"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal %q does not mention %q", err, want)
		}
	}
}

// TestInitClientScope: the client node's .env goes to <config-dir>/.env by default
// (what the loader reads) and to ./.env with -p.
func TestInitClientScope(t *testing.T) {
	cfgDir := t.TempDir()
	t.Setenv(config.EnvConfigDir, cfgDir)
	resetInitOpts(t)
	cwd := chdirTemp(t)

	run := func(t *testing.T, project bool) error {
		t.Helper()
		c := bindCmd(NewInitCmd(buildinfo.Info{}))
		c.Arg("target").WithValue("client")
		// Bind first, then set the scope: binding a flag resets it to its default.
		initOpts.project = project
		var err error
		captureOutput(t, func() { err = runInit(c, buildinfo.Info{}) })
		return err
	}

	if err := run(t, false); err != nil {
		t.Fatalf("init client: %v", err)
	}
	if _, err := os.Stat(filepath.Join(cfgDir, config.EnvFileName)); err != nil {
		t.Fatalf("default client .env not written to the config dir: %v", err)
	}
	missing(t, filepath.Join(cwd, config.EnvFileName))

	if err := run(t, true); err != nil {
		t.Fatalf("init client -p: %v", err)
	}
	if _, err := os.Stat(filepath.Join(cwd, config.EnvFileName)); err != nil {
		t.Fatalf("init client -p did not write ./.env: %v", err)
	}
}

// TestInitGlobalFlagIsGone: -g/--global no longer exists (the default IS the global
// scope), so either spelling is a flag error and nothing is written.
func TestInitGlobalFlagIsGone(t *testing.T) {
	home := initHooksInHome(t)
	resetInitOpts(t)
	cwd := chdirTemp(t)
	t.Setenv(config.EnvConfigDir, t.TempDir())

	for _, flag := range []string{"-g", "--global"} {
		t.Run(flag, func(t *testing.T) {
			code := 0
			captureOutput(t, func() {
				code = NewApp("test").Run([]string{"init", "skill", flag})
			})
			if code == 0 {
				t.Fatalf("`gofer init skill %s` must fail: the flag was removed", flag)
			}
			missing(t, filepath.Join(home, ".claude"))
			missing(t, filepath.Join(cwd, ".claude"))
		})
	}
}
