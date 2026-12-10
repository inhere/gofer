package commands

import (
	"strings"
	"testing"

	"github.com/inhere/gofer/internal/buildinfo"
	"github.com/inhere/gofer/internal/i18n"
)

// TestVersionCommandPrintsVersion: `gofer version` prints the version `--version`
// would print, in either language, and succeeds.
func TestVersionCommandPrintsVersion(t *testing.T) {
	info := buildinfo.Info{Version: "v9.8.7", GitCommit: "0123456789abcdef"}
	c := bindCmd(NewVersionCmd(info))
	out := captureOutput(t, func() { printVersion(c, info) })
	if !strings.Contains(out, "v9.8.7") {
		t.Errorf("output %q carries no version", out)
	}
	if !strings.Contains(out, "0123456") {
		t.Errorf("output %q carries no commit", out)
	}
}

// TestVersionCommandIsInTheApp: the command is registered top-level and described
// in both catalogs (no untranslated key, no CJK in English).
func TestVersionCommandIsInTheApp(t *testing.T) {
	app := NewApp("test")
	cmd, ok := app.Command("version")
	if !ok {
		t.Fatal("no top-level version command")
	}
	if cmd.Desc == "" || cmd.Desc == "cli.version.desc" {
		t.Errorf("desc = %q, want the catalog text", cmd.Desc)
	}
	if got := i18n.T(i18n.EN, "cli.version.desc"); han.MatchString(got) || got == "" {
		t.Errorf("the English description carries CJK or is empty: %q", got)
	}
	if got := i18n.T(i18n.ZhCN, "cli.version.desc"); !han.MatchString(got) {
		t.Errorf("the zh-CN description is not Chinese: %q", got)
	}
	if got := i18n.T(i18n.EN, "cli.version.line", "version", "v1"); !strings.Contains(got, "v1") {
		t.Errorf("the English version line does not fill the placeholder: %q", got)
	}
}
