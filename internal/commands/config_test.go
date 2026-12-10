package commands

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gookit/color"
	"github.com/gookit/gcli/v3"
	"github.com/gookit/goutil/errorx"

	configtmpl "github.com/inhere/gofer/config"
	"github.com/inhere/gofer/internal/buildinfo"
	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/skills"
)

// bindCmd builds a gcli.Command and runs its Config func so the package-level
// option vars are bound (mirrors the project_test.go pattern).
func bindCmd(def *gcli.Command) *gcli.Command {
	c := gcli.NewCommand(def.Name, def.Desc, nil)
	if def.Config != nil {
		def.Config(c)
	}
	return c
}

// TestConfigCmdRegistered verifies the config group exposes the validate sub.
func TestConfigCmdRegistered(t *testing.T) {
	cmd := NewConfigCmd()
	if cmd.Name != "config" {
		t.Fatalf("unexpected name %q", cmd.Name)
	}
	haveValidate, haveShow, haveEdit, haveInfo := false, false, false, false
	for _, s := range cmd.Subs {
		switch s.Name {
		case "validate":
			haveValidate = true
		case "show":
			haveShow = true
		case "edit":
			haveEdit = true
		case "info":
			haveInfo = true
		}
	}
	if !haveValidate {
		t.Fatal("missing config validate sub-command")
	}
	if !haveShow {
		t.Fatal("missing config show sub-command")
	}
	if !haveEdit {
		t.Fatal("missing config edit sub-command")
	}
	if !haveInfo {
		t.Fatal("missing config info sub-command")
	}
}

// TestConfigSubsRegisteredViaApp verifies the config subcommands are reachable
// from the assembled app via GetCommand (the plan's registration check form):
// app → config → edit/info non-nil.
func TestConfigSubsRegisteredViaApp(t *testing.T) {
	app := NewApp("test")
	cfg := app.GetCommand("config")
	if cfg == nil {
		t.Fatal("app missing config command")
	}
	if cfg.GetCommand("edit") == nil {
		t.Fatal("config edit not registered on the app")
	}
	if cfg.GetCommand("info") == nil {
		t.Fatal("config info not registered on the app")
	}
}

// TestInitWritesEmbeddedTemplate verifies init writes the embedded template
// verbatim, refuses to overwrite without --force, and overwrites with --force.
func TestInitWritesEmbeddedTemplate(t *testing.T) {
	dir := t.TempDir()
	setTestHome(t, t.TempDir()) // the F-g workspace must not land in the real home
	path := filepath.Join(dir, ".gofer.yaml")

	c := bindCmd(NewInitCmd(buildinfo.Info{}))

	// First write: file does not exist → succeeds with the embedded template (file mode)
	// without a store marker (assertServerConfigFromTemplate).
	initOpts.config = path
	initOpts.force = false
	if err := runInit(c, buildinfo.Info{}); err != nil {
		t.Fatalf("init: %v", err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read written config: %v", err)
	}
	assertServerConfigFromTemplate(t, string(got))

	// Second write without --force → coded error (non-zero exit), file unchanged.
	if err := runInit(c, buildinfo.Info{}); err == nil {
		t.Fatal("expected init to refuse overwriting an existing config")
	} else {
		assertCodedExit(t, err)
	}

	// With --force → overwrite succeeds (sentinel proves it was rewritten). The stale
	// file must be readable YAML without a marker: anything else is refused.
	if err := os.WriteFile(path, []byte("stale: true\n"), 0o644); err != nil {
		t.Fatalf("seed stale: %v", err)
	}
	initOpts.force = true
	if err := runInit(c, buildinfo.Info{}); err != nil {
		t.Fatalf("init --force: %v", err)
	}
	got, _ = os.ReadFile(path)
	assertServerConfigFromTemplate(t, string(got))
	initOpts.force = false
}

// TestInitTemplateMapping verifies the target→template/path resolution: server
// (and the bare default) → ExampleYAML/.gofer.yaml; worker → WorkerExampleYAML/
// worker.yaml; anything else → not ok.
func TestInitTemplateMapping(t *testing.T) {
	for _, target := range []string{"", "server"} {
		tmpl, path, ok := initTemplate(target)
		if !ok || tmpl != configtmpl.ExampleYAML || path != DefaultInitConfigPath {
			t.Errorf("initTemplate(%q) = (_, %q, %v), want server template/.gofer.yaml", target, path, ok)
		}
	}
	tmpl, path, ok := initTemplate("worker")
	if !ok || tmpl != configtmpl.WorkerExampleYAML || path != DefaultWorkerConfigPath {
		t.Errorf("initTemplate(worker) = (_, %q, %v), want worker template/worker.yaml", path, ok)
	}
	if _, _, ok := initTemplate("nope"); ok {
		t.Error("initTemplate(nope) should not be ok")
	}
}

// TestInitWorkerTarget verifies `gofer init worker` writes the embedded worker
// template (not the server one).
func TestInitWorkerTarget(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "worker.yaml")

	c := bindCmd(NewInitCmd(buildinfo.Info{}))
	c.Arg("target").WithValue("worker")
	initOpts.config = path
	initOpts.force = false
	t.Cleanup(func() { initOpts.config = ""; initOpts.force = false })

	if err := runInit(c, buildinfo.Info{}); err != nil {
		t.Fatalf("init worker: %v", err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read written worker config: %v", err)
	}
	if string(got) != configtmpl.WorkerExampleYAML {
		t.Fatal("written content != embedded worker template")
	}
}

// TestInitWorkerDefaultsToConfigDir is a regression for `gofer init worker` writing
// ./worker.yaml in the CWD instead of the user-global <config-dir>/worker.yaml — the
// very path `gofer worker` auto-discovers (h-aii-xu64). The user-global config dir is
// the default; only -p/--project targets the CWD.
func TestInitWorkerDefaultsToConfigDir(t *testing.T) {
	cfgDir := t.TempDir()
	t.Setenv(config.EnvConfigDir, cfgDir) // ConfigDir() → cfgDir; UserWorkerConfigPath → cfgDir/worker.yaml

	// Isolate CWD so a regression (writing ./worker.yaml) is asserted against and
	// never pollutes the repo.
	cwd, _ := os.Getwd()
	workDir := t.TempDir()
	// Register the chdir-back AFTER t.TempDir: cleanups run LIFO, so the cwd is
	// restored BEFORE TempDir's RemoveAll — Windows refuses to delete the
	// process's working directory.
	t.Cleanup(func() { _ = os.Chdir(cwd) })
	if err := os.Chdir(workDir); err != nil {
		t.Fatalf("chdir: %v", err)
	}

	c := bindCmd(NewInitCmd(buildinfo.Info{}))
	c.Arg("target").WithValue("worker")
	initOpts.project = false
	initOpts.config = ""
	initOpts.force = false
	t.Cleanup(func() { initOpts.project = false; initOpts.config = ""; initOpts.force = false })

	if err := runInit(c, buildinfo.Info{}); err != nil {
		t.Fatalf("init worker: %v", err)
	}

	want, err := config.UserWorkerConfigPath()
	if err != nil {
		t.Fatalf("UserWorkerConfigPath: %v", err)
	}
	got, err := os.ReadFile(want)
	if err != nil {
		t.Fatalf("global worker.yaml not written at %s (the default must be the config dir): %v", want, err)
	}
	if string(got) != configtmpl.WorkerExampleYAML {
		t.Fatal("global worker.yaml content != embedded worker template")
	}
	if _, err := os.Stat(DefaultWorkerConfigPath); err == nil {
		t.Errorf("init worker also wrote CWD ./%s; without -p it must target the config dir only", DefaultWorkerConfigPath)
	}
}

// TestInitProjectWorkerWritesCwd: `init worker -p` writes ./worker.yaml in the CWD
// and leaves the user-global config dir alone.
func TestInitProjectWorkerWritesCwd(t *testing.T) {
	cfgDir := t.TempDir()
	t.Setenv(config.EnvConfigDir, cfgDir)

	cwd, _ := os.Getwd()
	workDir := t.TempDir()
	t.Cleanup(func() { _ = os.Chdir(cwd) })
	if err := os.Chdir(workDir); err != nil {
		t.Fatalf("chdir: %v", err)
	}

	c := bindCmd(NewInitCmd(buildinfo.Info{}))
	c.Arg("target").WithValue("worker")
	initOpts.project = true
	initOpts.config = ""
	initOpts.force = false
	t.Cleanup(func() { initOpts.project = false; initOpts.config = ""; initOpts.force = false })

	if err := runInit(c, buildinfo.Info{}); err != nil {
		t.Fatalf("init worker -p: %v", err)
	}

	got, err := os.ReadFile(filepath.Join(workDir, DefaultWorkerConfigPath))
	if err != nil {
		t.Fatalf("-p did not write ./%s: %v", DefaultWorkerConfigPath, err)
	}
	if string(got) != configtmpl.WorkerExampleYAML {
		t.Fatal("project worker.yaml content != embedded worker template")
	}
	if gpath, perr := config.UserWorkerConfigPath(); perr == nil {
		if _, statErr := os.Stat(gpath); statErr == nil {
			t.Errorf("-p also wrote the global worker.yaml %s", gpath)
		}
	}
}

// TestInitProjectServerPath verifies `init server -p` writes ./.gofer.yaml in the CWD.
func TestInitProjectServerPath(t *testing.T) {
	dir := t.TempDir()
	setTestHome(t, t.TempDir()) // the F-g workspace must not land in the real home
	t.Setenv(config.EnvConfigDir, t.TempDir())
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	t.Cleanup(func() { _ = os.Chdir(cwd) })
	if err := os.Chdir(dir); err != nil {
		t.Fatalf("chdir: %v", err)
	}

	c := bindCmd(NewInitCmd(buildinfo.Info{}))
	initOpts.project = true
	initOpts.config = ""
	initOpts.force = false
	t.Cleanup(func() { initOpts.project = false; initOpts.config = ""; initOpts.force = false })
	if err := runInit(c, buildinfo.Info{}); err != nil {
		t.Fatalf("init server -p: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, DefaultInitConfigPath)); err != nil {
		t.Fatalf("project config not written: %v", err)
	}
}

// TestInitServerGlobalPath verifies `init server -f` (no -p) writes to the
// user-global config path (config.UserConfigPath()), creating the dir. GOFER_CONFIG_DIR
// redirects the global dir to a temp dir so the test never touches the real home.
func TestInitServerGlobalPath(t *testing.T) {
	dir := t.TempDir()
	setTestHome(t, t.TempDir()) // the F-g workspace must not land in the real home
	t.Setenv(config.EnvConfigDir, dir)

	want, err := config.UserConfigPath()
	if err != nil {
		t.Fatalf("UserConfigPath: %v", err)
	}

	c := bindCmd(NewInitCmd(buildinfo.Info{}))
	initOpts.config = ""
	initOpts.project = false
	initOpts.force = true
	t.Cleanup(func() { initOpts.config = ""; initOpts.project = false; initOpts.force = false })

	if err := runInit(c, buildinfo.Info{}); err != nil {
		t.Fatalf("init server: %v", err)
	}
	// The global path == UserConfigPath() and the file was actually written there.
	if _, err := os.Stat(want); err != nil {
		t.Fatalf("global config not written at UserConfigPath() %s: %v", want, err)
	}
	got, err := os.ReadFile(want)
	if err != nil {
		t.Fatalf("read global config: %v", err)
	}
	assertServerConfigFromTemplate(t, string(got))
}

// assertSkillTree asserts the full embedded gofer-usage/ tree was written under
// parent: every embedded file exists, is non-empty, and matches the embedded
// bytes; SKILL.md carries the `name: gofer-usage` front-matter.
func assertSkillTree(t *testing.T, parent string) {
	t.Helper()
	err := fs.WalkDir(skills.GoferUsage, ".", func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if p == "." || d.IsDir() {
			return nil
		}
		want, rErr := skills.GoferUsage.ReadFile(p)
		if rErr != nil {
			t.Fatalf("read embedded %s: %v", p, rErr)
		}
		dest := filepath.Join(parent, p)
		got, gErr := os.ReadFile(dest)
		if gErr != nil {
			t.Fatalf("read written %s: %v", dest, gErr)
		}
		if len(got) == 0 {
			t.Fatalf("written %s is empty", dest)
		}
		if string(got) != string(want) {
			t.Fatalf("written %s != embedded content", dest)
		}
		if p == "gofer-usage/SKILL.md" && !strings.Contains(string(got), "name: gofer-usage") {
			t.Fatalf("SKILL.md missing `name: gofer-usage` front-matter")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk embedded skill tree: %v", err)
	}
}

// TestInitSkillProjectWritesEmbeddedTree verifies `init skill -p` (no -o) fans
// out to BOTH convention dirs of the CWD — <cwd>/.claude/skills/gofer-usage/ AND
// <cwd>/.agents/skills/gofer-usage/ — each with the full embedded tree.
func TestInitSkillProjectWritesEmbeddedTree(t *testing.T) {
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	work := t.TempDir()
	setTestHome(t, t.TempDir()) // a project install must not touch the real home
	// Register the chdir-back AFTER t.TempDir: cleanups run LIFO, so the cwd is
	// restored BEFORE TempDir's RemoveAll — Windows refuses to delete the
	// process's working directory.
	t.Cleanup(func() { _ = os.Chdir(cwd) })
	if err := os.Chdir(work); err != nil {
		t.Fatalf("chdir: %v", err)
	}

	c := bindCmd(NewInitCmd(buildinfo.Info{}))
	c.Arg("target").WithValue("skill")
	initOpts.config = ""
	initOpts.force = false
	initOpts.project = true
	t.Cleanup(func() { initOpts.config = ""; initOpts.force = false; initOpts.project = false })

	if err := runInit(c, buildinfo.Info{}); err != nil {
		t.Fatalf("init skill -p: %v", err)
	}

	assertSkillTree(t, filepath.Join(work, ".claude", "skills"))
	assertSkillTree(t, filepath.Join(work, ".agents", "skills"))
}

// TestInitSkillOutputSingleDir verifies `init skill -o <dir>` narrows to a SINGLE
// explicit dir (<dir>/gofer-usage/) — no fan-out to .claude/.agents, with or without -p.
func TestInitSkillOutputSingleDir(t *testing.T) {
	parent := t.TempDir()

	c := bindCmd(NewInitCmd(buildinfo.Info{}))
	c.Arg("target").WithValue("skill")
	initOpts.config = parent
	initOpts.force = false
	initOpts.project = false
	t.Cleanup(func() { initOpts.config = ""; initOpts.force = false; initOpts.project = false })

	if err := runInit(c, buildinfo.Info{}); err != nil {
		t.Fatalf("init skill -o: %v", err)
	}
	assertSkillTree(t, parent)
	// No fan-out: the convention subdirs must NOT be created under -o.
	if _, err := os.Stat(filepath.Join(parent, ".claude")); err == nil {
		t.Error("init skill -o must not create a .claude subdir")
	}
}

// TestInitSkillGlobalTwoDirs verifies plain `init skill` (no -p) installs to BOTH
// <home>/.claude/skills and <home>/.agents/skills (HOME redirected to a tmp dir).
func TestInitSkillGlobalTwoDirs(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home) // Windows home resolution

	c := bindCmd(NewInitCmd(buildinfo.Info{}))
	c.Arg("target").WithValue("skill")
	initOpts.config = ""
	initOpts.project = false
	initOpts.force = false
	t.Cleanup(func() { initOpts.config = ""; initOpts.project = false; initOpts.force = false })

	if err := runInit(c, buildinfo.Info{}); err != nil {
		t.Fatalf("init skill: %v", err)
	}
	assertSkillTree(t, filepath.Join(home, ".claude", "skills"))
	assertSkillTree(t, filepath.Join(home, ".agents", "skills"))
}

// TestInitSkillRefusesExistingAndForce verifies the overwrite guard: a second
// `init skill` without --force is a coded (non-zero exit) error, and --force
// re-installs, rewriting a locally-tampered SKILL.md back to the embedded copy.
func TestInitSkillRefusesExistingAndForce(t *testing.T) {
	parent := t.TempDir()

	c := bindCmd(NewInitCmd(buildinfo.Info{}))
	c.Arg("target").WithValue("skill")
	initOpts.config = parent
	initOpts.force = false
	initOpts.project = false
	t.Cleanup(func() { initOpts.config = ""; initOpts.force = false; initOpts.project = false })

	if err := runInit(c, buildinfo.Info{}); err != nil {
		t.Fatalf("init skill (first): %v", err)
	}

	// Second write without --force → coded error (skill dir already exists).
	if err := runInit(c, buildinfo.Info{}); err == nil {
		t.Fatal("expected init skill to refuse overwriting an existing skill")
	} else {
		assertCodedExit(t, err)
	}

	// Tamper, then --force → re-install rewrites the file.
	skillMD := filepath.Join(parent, "gofer-usage", "SKILL.md")
	if err := os.WriteFile(skillMD, []byte("stale"), 0o644); err != nil {
		t.Fatalf("seed stale SKILL.md: %v", err)
	}
	initOpts.force = true
	if err := runInit(c, buildinfo.Info{}); err != nil {
		t.Fatalf("init skill --force: %v", err)
	}
	got, _ := os.ReadFile(skillMD)
	want, _ := skills.GoferUsage.ReadFile("gofer-usage/SKILL.md")
	if string(got) != string(want) {
		t.Fatal("--force did not rewrite SKILL.md to the embedded content")
	}
}

// assertServerConfigFromTemplate asserts a generated server config is the embedded
// starter template (file mode: no store marker), and carries no `default` project (the runtime
// injects it).
func assertServerConfigFromTemplate(t *testing.T, got string) {
	t.Helper()
	if strings.Contains(got, "\n  default:\n") {
		t.Fatalf("generated server config must not declare a `default` project:\n%s", got)
	}
	if strings.Contains(got, "\nconfig_store:") {
		t.Fatalf("a default server config is file mode and carries no store marker:\n%s", got)
	}
	if !strings.HasPrefix(got, strings.TrimRight(configtmpl.ExampleYAML[:strings.Index(configtmpl.ExampleYAML, "\n")], "\n")) {
		t.Fatalf("the embedded template was not preserved")
	}
}

// writeRawConfig writes a raw config YAML body to a temp file and returns its
// path (the reload_test writeConfig helper takes a *config.Config instead).
func writeRawConfig(t *testing.T, yamlBody string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "bridge.yaml")
	if err := os.WriteFile(path, []byte(yamlBody), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return path
}

// TestConfigValidateGoodConfig: a config whose project paths exist validates
// clean (no error == zero exit). The default workspace is pointed at a missing
// directory, as on a fresh machine (CI): the injected default project must not
// fail validation because serve has not created its workspace yet.
func TestConfigValidateGoodConfig(t *testing.T) {
	t.Setenv(config.EnvWorkspace, filepath.Join(t.TempDir(), "missing-workspace"))
	host := t.TempDir()
	cfgYAML := "" +
		"projects:\n" +
		"  ok:\n" +
		"    host_path: " + host + "\n" +
		"    allowed_runners: [local]\n"
	cfgPath := writeRawConfig(t, cfgYAML)

	c := bindCmd(NewConfigCmd().Subs[0])
	config.InputCfgFile = cfgPath
	t.Cleanup(func() { config.InputCfgFile = "" })
	if err := runConfigValidate(c, nil); err != nil {
		t.Fatalf("expected good config to validate, got: %v", err)
	}
}

// TestConfigValidateRejectsRetiredSections: a config still carrying the removed
// supervisor / presence sections fails validation and says what to change.
func TestConfigValidateRejectsRetiredSections(t *testing.T) {
	t.Setenv(config.EnvWorkspace, filepath.Join(t.TempDir(), "missing-workspace"))
	host := t.TempDir()
	cfgYAML := "" +
		"projects:\n" +
		"  ok:\n" +
		"    host_path: " + host + "\n" +
		"    allowed_runners: [local]\n" +
		"supervisor:\n" +
		"  enabled: true\n" +
		"  leader:\n" +
		"    enabled: true\n" +
		"presence:\n" +
		"  ttl_sec: 30\n"
	cfgPath := writeRawConfig(t, cfgYAML)

	c := bindCmd(NewConfigCmd().Subs[0])
	config.InputCfgFile = cfgPath
	t.Cleanup(func() { config.InputCfgFile = "" })
	err := runConfigValidate(c, nil)
	if err == nil || !strings.Contains(err.Error(), "top-level `leader:`") || !strings.Contains(err.Error(), "`presence:` section has been removed") {
		t.Fatalf("validate error = %v", err)
	}
}

// TestConfigValidateMissingHostPath: a project whose host_path does not exist
// fails validation with a coded (non-zero exit) error.
func TestConfigValidateMissingHostPath(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "does-not-exist")
	cfgYAML := "" +
		"projects:\n" +
		"  bad:\n" +
		"    host_path: " + missing + "\n"
	cfgPath := writeRawConfig(t, cfgYAML)

	c := bindCmd(NewConfigCmd().Subs[0])
	config.InputCfgFile = cfgPath
	t.Cleanup(func() { config.InputCfgFile = "" })
	err := runConfigValidate(c, nil)
	if err == nil {
		t.Fatal("expected validation failure for missing host_path")
	}
	assertCodedExit(t, err)
}

// TestConfigValidateUnknownAgent: a project referencing an undeclared agent
// fails validation with a coded error.
func TestConfigValidateUnknownAgent(t *testing.T) {
	host := t.TempDir()
	cfgYAML := "" +
		"projects:\n" +
		"  bad:\n" +
		"    host_path: " + host + "\n" +
		"    default_agent: ghost\n"
	cfgPath := writeRawConfig(t, cfgYAML)

	c := bindCmd(NewConfigCmd().Subs[0])
	config.InputCfgFile = cfgPath
	t.Cleanup(func() { config.InputCfgFile = "" })
	err := runConfigValidate(c, nil)
	if err == nil {
		t.Fatal("expected validation failure for unknown agent")
	}
	assertCodedExit(t, err)
}

// TestConfigValidateNoProjects: an empty config validates clean (no projects to
// check, structural Load validate passes).
func TestConfigValidateNoProjects(t *testing.T) {
	cfgPath := writeRawConfig(t, "server:\n  addr: 0.0.0.0:8765\n")
	c := bindCmd(NewConfigCmd().Subs[0])
	config.InputCfgFile = cfgPath
	t.Cleanup(func() { config.InputCfgFile = "" })
	if err := runConfigValidate(c, nil); err != nil {
		t.Fatalf("empty config should validate, got: %v", err)
	}
}

// TestConfigValidateWorkerGood: a valid worker.yaml (worker_id + urls + token +
// a project with an existing host_path and allowed_runners:[local]) validates
// clean via `config validate worker`.
func TestConfigValidateWorkerGood(t *testing.T) {
	host := t.TempDir()
	wcYAML := "" +
		"worker_id: w1\n" +
		"server_link:\n" +
		"  urls: [ws://127.0.0.1:LIVE-PORT/v1/workers/connect]\n" +
		"  token: tok\n" +
		"projects:\n" +
		"  w1:\n" +
		"    host_path: " + host + "\n" +
		"    allowed_runners: [local]\n" +
		"    allow_exec: true\n"
	cfgPath := writeRawConfig(t, wcYAML)

	c := bindCmd(NewConfigCmd().Subs[0])
	c.Arg("target").WithValue("worker")
	config.InputCfgFile = cfgPath
	t.Cleanup(func() { config.InputCfgFile = "" })
	if err := runConfigValidate(c, nil); err != nil {
		t.Fatalf("expected good worker config to validate, got: %v", err)
	}
}

// TestConfigValidateWorkerBadToken: a worker.yaml whose token_env points at an
// unset env var (and no inline token) fails — the #1 connect cause.
func TestConfigValidateWorkerBadToken(t *testing.T) {
	host := t.TempDir()
	wcYAML := "" +
		"worker_id: w1\n" +
		"server_link:\n" +
		"  urls: [ws://127.0.0.1:LIVE-PORT/v1/workers/connect]\n" +
		"  token_env: GOFER_TEST_UNSET_WORKER_TOKEN\n" +
		"projects:\n" +
		"  w1:\n" +
		"    host_path: " + host + "\n" +
		"    allowed_runners: [local]\n"
	cfgPath := writeRawConfig(t, wcYAML)

	c := bindCmd(NewConfigCmd().Subs[0])
	c.Arg("target").WithValue("worker")
	config.InputCfgFile = cfgPath
	t.Cleanup(func() { config.InputCfgFile = "" })
	err := runConfigValidate(c, nil)
	if err == nil {
		t.Fatal("expected validation failure for unresolvable worker token")
	}
	assertCodedExit(t, err)
}

// TestLoadWorkerConfigDefaultsToConfigDir: with no --worker-config, loadWorkerConfig
// falls back to <config-dir>/worker.yaml (GOFER_CONFIG_DIR), so a worker launched
// from its config home needs no flag.
func TestLoadWorkerConfigDefaultsToConfigDir(t *testing.T) {
	cfgDir := t.TempDir()
	host := t.TempDir()
	t.Setenv(config.EnvConfigDir, cfgDir)
	wcYAML := "" +
		"worker_id: w-container-example\n" +
		"server_link:\n" +
		"  urls: [ws://127.0.0.1:LIVE-PORT/v1/workers/connect]\n" +
		"  token: tok\n" +
		"projects:\n" +
		"  w1:\n" +
		"    host_path: " + host + "\n" +
		"    allowed_runners: [local]\n"
	if err := os.WriteFile(filepath.Join(cfgDir, config.WorkerConfigFileName), []byte(wcYAML), 0o644); err != nil {
		t.Fatalf("write default worker.yaml: %v", err)
	}

	wc, err := loadWorkerConfig("")
	if err != nil {
		t.Fatalf("loadWorkerConfig(\"\") should read <config-dir>/worker.yaml, got: %v", err)
	}
	if wc.WorkerID != "w-container-example" {
		t.Fatalf("worker_id = %q, want w-container-example", wc.WorkerID)
	}
}

// TestLoadWorkerConfigDefaultMissing: when no flag is given and the default
// <config-dir>/worker.yaml does not exist, the error names the resolved path.
func TestLoadWorkerConfigDefaultMissing(t *testing.T) {
	cfgDir := t.TempDir()
	t.Setenv(config.EnvConfigDir, cfgDir)

	_, err := loadWorkerConfig("")
	if err == nil {
		t.Fatal("expected error when default worker.yaml is absent")
	}
	if !strings.Contains(err.Error(), config.WorkerConfigFileName) {
		t.Fatalf("error should reference %q, got: %v", config.WorkerConfigFileName, err)
	}
}

func TestLoadWorkerConfigTunnelAllowValidation(t *testing.T) {
	dir := t.TempDir()
	bad := filepath.Join(dir, "bad-worker.yaml")
	if err := os.WriteFile(bad, []byte("tunnel:\n  allow: [invalid]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := loadWorkerConfig(bad); err == nil || !strings.Contains(err.Error(), "worker.tunnel") {
		t.Fatalf("expected tunnel validation error, got %v", err)
	}
	good := filepath.Join(dir, "good-worker.yaml")
	if err := os.WriteFile(good, []byte("tunnel:\n  allow: [example.com:443]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	wc, err := loadWorkerConfig(good)
	if err != nil {
		t.Fatalf("load valid worker: %v", err)
	}
	if len(wc.Tunnel.Allow) != 1 || wc.Tunnel.Allow[0] != "example.com:443" {
		t.Fatalf("tunnel allow = %#v", wc.Tunnel.Allow)
	}
}

// TestConfigValidateUnknownTarget: an unrecognised target is a coded error.
func TestConfigValidateUnknownTarget(t *testing.T) {
	c := bindCmd(NewConfigCmd().Subs[0])
	c.Arg("target").WithValue("nope")
	err := runConfigValidate(c, nil)
	if err == nil {
		t.Fatal("expected unknown validate target to error")
	}
	assertCodedExit(t, err)
}

// captureOutput redirects gcli/color output (c.Printf writes via
// color.SimplePrinter → color.Output) to a buffer for the duration of fn and
// returns what was printed.
func captureOutput(t *testing.T, fn func()) string {
	t.Helper()
	var buf bytes.Buffer
	color.SetOutput(&buf)
	defer color.ResetOutput()
	fn()
	return buf.String()
}

// TestConfigShowMergesOverlay: `config show --project <key>` applies the
// per-project overlay (diagnostic, not a ruling) and prints the EFFECTIVE config:
// result_subdir comes from the overlay (out), allowed_agents comes from the
// global config (overlay cannot grant 准入).
func TestConfigShowMergesOverlay(t *testing.T) {
	host := t.TempDir()
	// Project overlay in the project dir overrides result_subdir only.
	overlay := "result_subdir: out\n"
	if err := os.WriteFile(filepath.Join(host, config.ProjectOverlayName), []byte(overlay), 0o644); err != nil {
		t.Fatalf("write overlay: %v", err)
	}
	cfgYAML := "" +
		"projects:\n" +
		"  demo:\n" +
		"    host_path: " + host + "\n" +
		"    result_subdir: global_out\n" +
		"    allowed_agents: [claude]\n"
	cfgPath := writeRawConfig(t, cfgYAML)

	c := bindCmd(NewConfigCmd().Subs[1]) // Subs[1] == show
	c.Arg("key").WithValue("demo")
	config.InputCfgFile = cfgPath
	t.Cleanup(func() { config.InputCfgFile = "" })

	out := captureOutput(t, func() {
		if err := runConfigShow(c, nil); err != nil {
			t.Fatalf("config show: %v", err)
		}
	})

	if !strings.Contains(out, "result_subdir: out") {
		t.Fatalf("expected overlay-merged result_subdir=out, got:\n%s", out)
	}
	if !strings.Contains(out, "allowed_agents: [claude]") {
		t.Fatalf("expected global allowed_agents=[claude], got:\n%s", out)
	}
}

// TestConfigShowUnknownProject: an unregistered key is a coded (non-zero) error.
func TestConfigShowUnknownProject(t *testing.T) {
	cfgPath := writeRawConfig(t, "server:\n  addr: 0.0.0.0:8765\n")
	c := bindCmd(NewConfigCmd().Subs[1])
	c.Arg("key").WithValue("ghost")
	config.InputCfgFile = cfgPath
	t.Cleanup(func() { config.InputCfgFile = "" })

	err := runConfigShow(c, nil)
	if err == nil {
		t.Fatal("expected config show to error on unknown project")
	}
	assertCodedExit(t, err)
}

// assertCodedExit checks the error carries a non-zero exit code so the process
// exits non-zero (gcli reads errorx.ErrorCoder).
func assertCodedExit(t *testing.T, err error) {
	t.Helper()
	coder, ok := err.(errorx.ErrorCoder)
	if !ok {
		t.Fatalf("error %T is not coded (no non-zero exit)", err)
	}
	if coder.Code() == 0 {
		t.Fatalf("coded error has zero exit code")
	}
}

// OBS-13: the digest is on (default) but no webhook subscribes to work.digest -> a WARN that
// does not fail validation; adding a default-events webhook silences it.
func TestConfigValidateWarnsWithoutDigestSubscriber(t *testing.T) {
	host := t.TempDir()
	base := "projects:\n  ok:\n    host_path: " + host + "\n    allowed_runners: [local]\n"
	run := func(body string) (string, error) {
		cfgPath := writeRawConfig(t, body)
		c := bindCmd(NewConfigCmd().Subs[0])
		config.InputCfgFile = cfgPath
		t.Cleanup(func() { config.InputCfgFile = "" })
		var err error
		out := captureOutput(t, func() { err = runConfigValidate(c, nil) })
		return out, err
	}
	// digest_enabled unset (fresh config): no warning.
	out, err := run(base)
	if err != nil || strings.Contains(out, "work.digest  ") {
		t.Fatalf("a fresh config must validate without a digest warning (err=%v):\n%s", err, out)
	}
	// An explicit digest_enabled: true with nowhere to deliver warns, without failing.
	explicit := base + "work:\n  digest_enabled: true\n"
	out, err = run(explicit)
	if err != nil {
		t.Fatalf("a warning must not fail validation: %v", err)
	}
	if !strings.Contains(out, "work.digest  ") {
		t.Fatalf("expected a work.digest warning:\n%s", out)
	}
	out, err = run(explicit + "server:\n  notification:\n    webhooks:\n      - url: http://127.0.0.1:1/h\n")
	if err != nil || strings.Contains(out, "work.digest  ") {
		t.Fatalf("subscribed config must not warn (err=%v):\n%s", err, out)
	}
}

// TestConfigValidateEventHooks (AUTO-04): a structurally broken hook (duplicate name)
// fails validate like any load error, while a command this machine cannot find is
// only a WARN — validate may run on a different machine than serve.
func TestConfigValidateEventHooks(t *testing.T) {
	cfgPath := writeRawConfig(t, "server:\n  event_hooks:\n"+
		"    - {name: a, command: [x]}\n"+
		"    - {name: a, command: [y]}\n")
	c := bindCmd(NewConfigCmd().Subs[0])
	config.InputCfgFile = cfgPath
	t.Cleanup(func() { config.InputCfgFile = "" })
	err := runConfigValidate(c, nil)
	if err == nil || !strings.Contains(err.Error(), "duplicated") {
		t.Fatalf("duplicate hook name: err=%v, want a duplicated-name failure", err)
	}
	assertCodedExit(t, err)

	cfgPath = writeRawConfig(t, "server:\n  event_hooks:\n    - {name: a, command: [gofer-no-such-hook-cmd]}\n")
	config.InputCfgFile = cfgPath
	if err := runConfigValidate(c, nil); err != nil {
		t.Fatalf("a missing hook command must only warn, got: %v", err)
	}

	status, info := eventHookCheck(config.EventHookConfig{Name: "a", Command: []string{"gofer-no-such-hook-cmd"}})
	if status != docStatusWarn || !strings.Contains(info, "not found") {
		t.Fatalf("missing command => %s %q, want WARN not found", status, info)
	}
	self, _ := os.Executable()
	if status, info := eventHookCheck(config.EventHookConfig{Name: "b", Command: []string{self}}); status != docStatusOK {
		t.Fatalf("existing absolute command => %s %q, want OK", status, info)
	}
}

// TestLoadWorkerConfigAgentExtends: worker.yaml agents may start from a built-in
// template too; an unknown template name is a load error.
func TestLoadWorkerConfigAgentExtends(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "worker.yaml")
	if err := os.WriteFile(good, []byte("agents:\n  codex:\n    extends: builtin\n    rules: [house]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	wc, err := loadWorkerConfig(good)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if a := wc.Agents["codex"]; a.Command != "codex" || len(a.Rules) != 1 {
		t.Fatalf("codex = %+v, want the built-in codex plus rules", a)
	}
	bad := filepath.Join(dir, "bad.yaml")
	if err := os.WriteFile(bad, []byte("agents:\n  nosuch:\n    extends: builtin\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := loadWorkerConfig(bad); err == nil || !strings.Contains(err.Error(), "built-in template") {
		t.Fatalf("err=%v, want a built-in template error", err)
	}
}

// A config generated by `init server` validates with no warnings at all.
func TestConfigValidateFreshInitHasNoWarnings(t *testing.T) {
	cfgPath := writeRawConfig(t, configtmpl.ExampleYAML)
	c := bindCmd(NewConfigCmd().Subs[0])
	config.InputCfgFile = cfgPath
	t.Cleanup(func() { config.InputCfgFile = "" })
	var err error
	out := captureOutput(t, func() { err = runConfigValidate(c, nil) })
	if err != nil {
		t.Fatalf("validate: %v\n%s", err, out)
	}
	if strings.Contains(out, "WARN") {
		t.Fatalf("a fresh init config must validate without warnings:\n%s", out)
	}
	// Metrics on, no token, default (all-interface) address: the new warning appears.
	cfgPath = writeRawConfig(t, "server:\n  metrics:\n    enabled: true\n")
	config.InputCfgFile = cfgPath
	out = captureOutput(t, func() { err = runConfigValidate(c, nil) })
	if err != nil || !strings.Contains(out, "metrics") || !strings.Contains(out, "WARN") {
		t.Fatalf("expected a metrics warning (err=%v):\n%s", err, out)
	}
}

// TestConfigValidateShowsTriggers: every trigger is listed with owner / project / template;
// a disabled one says so, an enabled one that cannot work on this machine names the reason
// in the CLI language, and none of it fails the command.
func TestConfigValidateShowsTriggers(t *testing.T) {
	t.Setenv(config.EnvConfigDir, t.TempDir())
	t.Setenv("GOFER_TRIGGER_VALIDATE_TEST", "")
	cfgPath := writeRawConfig(t, "server:\n  callers:\n    - {id: automation, token: tok}\n  triggers:\n"+
		"    - {name: live, enabled: true, owner_caller: automation, project: demo, template: nightly, auth: {secret_env: GOFER_TRIGGER_VALIDATE_TEST}}\n"+
		"    - {name: parked, owner_caller: automation, project: demo, template: nightly, auth: {secret_env: GOFER_TRIGGER_VALIDATE_TEST}}\n")
	c := bindCmd(NewConfigCmd().Subs[0])
	config.InputCfgFile = cfgPath
	t.Cleanup(func() { config.InputCfgFile = "" })
	for lang, want := range map[string][]string{
		"en":    {"trigger/live", "owner=automation project=demo template=nightly", "unavailable on this machine", "GOFER_TRIGGER_VALIDATE_TEST is not set", "template nightly was not found", "trigger/parked", "disabled"},
		"zh-CN": {"trigger/live", "owner=automation project=demo template=nightly", "在这台机器上不可用", "GOFER_TRIGGER_VALIDATE_TEST 未设置", "找不到模板 nightly", "trigger/parked", "已禁用"},
	} {
		t.Setenv(i18n.EnvLanguageVar, lang)
		out := captureOutput(t, func() {
			if err := runConfigValidate(c, nil); err != nil {
				t.Fatalf("%s: unavailable triggers must only warn, got: %v", lang, err)
			}
		})
		for _, w := range want {
			if !strings.Contains(out, w) {
				t.Errorf("%s: output lacks %q:\n%s", lang, w, out)
			}
		}
	}
}

// TestConfigValidateShowsTriggerProvider: the provider is listed per trigger, a github
// trigger loads from YAML, and an unknown provider fails validation naming the config key.
func TestConfigValidateShowsTriggerProvider(t *testing.T) {
	t.Setenv(config.EnvConfigDir, t.TempDir())
	t.Setenv("GOFER_TRIGGER_VALIDATE_TEST", "")
	head := "server:\n  callers:\n    - {id: automation, token: tok}\n  triggers:\n"
	good := writeRawConfig(t, head+
		"    - name: hook\n      provider: github\n      owner_caller: automation\n      project: demo\n      template: review\n      auth: {secret_env: GOFER_TRIGGER_VALIDATE_TEST}\n"+
		"      github:\n        events: [pull_request.opened, check_run.completed]\n        conditions:\n          - {event: check_run.completed, field: check_run.conclusion, equals: [failure]}\n"+
		"      input: {vars: {repo: github.repository}}\n"+
		"    - {name: plain, owner_caller: automation, project: demo, template: nightly, auth: {secret_env: GOFER_TRIGGER_VALIDATE_TEST}}\n")
	c := bindCmd(NewConfigCmd().Subs[0])
	config.InputCfgFile = good
	t.Cleanup(func() { config.InputCfgFile = "" })
	var err error
	out := captureOutput(t, func() { err = runConfigValidate(c, nil) })
	if err != nil {
		t.Fatalf("validate: %v\n%s", err, out)
	}
	for _, w := range []string{"trigger/hook", "provider=github", "trigger/plain", "provider=generic"} {
		if !strings.Contains(out, w) {
			t.Errorf("output lacks %q:\n%s", w, out)
		}
	}
	config.InputCfgFile = writeRawConfig(t, head+"    - {name: hook, provider: gitlab, owner_caller: automation, project: demo, template: t, auth: {secret_env: GOFER_TRIGGER_VALIDATE_TEST}}\n")
	out = captureOutput(t, func() { err = runConfigValidate(c, nil) })
	if err == nil || !strings.Contains(out+err.Error(), "server.triggers[0].provider") {
		t.Fatalf("unknown provider must fail naming the key: err=%v\n%s", err, out)
	}
}

// TestConfigValidateShowsIMTriggers: IM triggers load from YAML, list their provider, and a
// feishu trigger whose verification token variable is unset only warns (localized).
func TestConfigValidateShowsIMTriggers(t *testing.T) {
	t.Setenv(config.EnvConfigDir, t.TempDir())
	t.Setenv("GOFER_TRIGGER_VALIDATE_TEST", "secret-value")
	t.Setenv("GOFER_TRIGGER_VALIDATE_TOKEN", "")
	cfgPath := writeRawConfig(t, "server:\n  callers:\n    - {id: automation, token: tok}\n  triggers:\n"+
		"    - name: ding\n      enabled: true\n      provider: dingtalk\n      owner_caller: automation\n      project: demo\n      template: chat\n      auth: {secret_env: GOFER_TRIGGER_VALIDATE_TEST}\n      im: {command_prefix: /run}\n      input: {vars: {text: im.text}}\n"+
		"    - name: lark\n      enabled: true\n      provider: feishu\n      owner_caller: automation\n      project: demo\n      template: chat\n      auth: {secret_env: GOFER_TRIGGER_VALIDATE_TEST, verification_token_env: GOFER_TRIGGER_VALIDATE_TOKEN}\n")
	c := bindCmd(NewConfigCmd().Subs[0])
	config.InputCfgFile = cfgPath
	t.Cleanup(func() { config.InputCfgFile = "" })
	for lang, want := range map[string][]string{
		"en":    {"trigger/ding", "provider=dingtalk", "trigger/lark", "provider=feishu", "GOFER_TRIGGER_VALIDATE_TOKEN is not set"},
		"zh-CN": {"provider=dingtalk", "provider=feishu", "GOFER_TRIGGER_VALIDATE_TOKEN 未设置"},
	} {
		t.Setenv(i18n.EnvLanguageVar, lang)
		out := captureOutput(t, func() {
			if err := runConfigValidate(c, nil); err != nil {
				t.Fatalf("%s: validate: %v", lang, err)
			}
		})
		for _, w := range want {
			if !strings.Contains(out, w) {
				t.Errorf("%s: output lacks %q:\n%s", lang, w, out)
			}
		}
	}
}
