package commands

import (
	"os"
	"strings"
	"testing"

	"github.com/inhere/gofer/internal/buildinfo"
	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/servicemgr"
)

// registerServerWithExe writes a managed serve registration under a temp config dir
// (selected through GOFER_CONFIG_DIR) whose program file is exe.
func registerServerWithExe(t *testing.T, exe string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("GOFER_LANG", "en")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", t.TempDir())
	t.Setenv(config.EnvConfigDir, dir)
	m, err := servicemgr.NewManager(dir, servicemgr.DefaultName)
	if err != nil {
		t.Fatal(err)
	}
	spec := servicemgr.Spec{
		SchemaVersion: servicemgr.SpecSchema, Backend: servicemgr.BackendSystemdUser, Name: servicemgr.DefaultName,
		Owner: "o", Exe: exe, WorkDir: dir, ConfigFile: dir + string(os.PathSeparator) + "config.yaml",
		ConfigDir: dir, RuntimeDir: dir + string(os.PathSeparator) + "run",
	}
	if err := m.SaveSpec(spec); err != nil {
		t.Fatal(err)
	}
}

func TestWarnSharedServerBinary(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	c := bindCmd(NewWorkerCmd(buildinfo.Info{}))
	registerServerWithExe(t, self+".other")
	if out := captureOutput(t, func() { warnSharedServerBinary(c) }); out != "" {
		t.Fatalf("no shared file, no warning; got %q", out)
	}

	registerServerWithExe(t, self)
	out := captureOutput(t, func() { warnSharedServerBinary(c) })
	if !strings.Contains(out, "share one program file") || !strings.Contains(out, "warning") {
		t.Fatalf("warning missing: %q", out)
	}
}

func TestWarnSharedServerBinarySeparateCopy(t *testing.T) {
	registerServerWithExe(t, t.TempDir()+string(os.PathSeparator)+"gofer-other")
	c := bindCmd(NewWorkerCmd(buildinfo.Info{}))
	if out := captureOutput(t, func() { warnSharedServerBinary(c) }); out != "" {
		t.Fatalf("a separate copy must not warn: %q", out)
	}
}

func TestIdentityMismatchHintLines(t *testing.T) {
	t.Setenv("GOFER_LANG", "en")
	mismatch := serveStatusOutput{IdentityError: servicemgr.ErrIdentityMismatch.Error() + ": pid=1"}
	got := strings.Join(identityMismatchHintLines(mismatch), "\n")
	if !strings.Contains(got, "gofer serve start") || !strings.Contains(got, "manually") {
		t.Fatalf("hint = %q", got)
	}
	if lines := identityMismatchHintLines(serveStatusOutput{IdentityError: "invalid configured listen port"}); len(lines) != 0 {
		t.Fatalf("other identity errors get no hint: %v", lines)
	}
	if lines := identityMismatchHintLines(serveStatusOutput{}); len(lines) != 0 {
		t.Fatalf("healthy status gets no hint: %v", lines)
	}
}
