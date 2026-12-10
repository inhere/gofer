package commands

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inhere/gofer/internal/buildinfo"
	cfgpkg "github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/i18n"
)

// TestInitTemplatesFollowCliLanguage: `gofer init server|worker` writes the
// starter whose COMMENTS are in the CLI's language — the English templates in an
// English environment, the Chinese ones in a zh-CN environment — and the English
// files carry no Chinese at all.
func TestInitTemplatesFollowCliLanguage(t *testing.T) {
	for _, lang := range []i18n.Lang{i18n.EN, i18n.ZhCN} {
		t.Run(string(lang), func(t *testing.T) {
			t.Setenv(i18n.EnvLanguageVar, string(lang))
			for _, target := range []string{"server", "worker"} {
				tmpl, _, ok := initTemplate(target)
				if !ok {
					t.Fatalf("initTemplate(%q) is not ok", target)
				}
				hasHan := han.MatchString(tmpl)
				if lang == i18n.EN && hasHan {
					t.Errorf("init %s in English wrote Chinese (%q)", target, han.FindString(tmpl))
				}
				if lang == i18n.ZhCN && !hasHan {
					t.Errorf("init %s in zh-CN wrote no Chinese", target)
				}
			}
		})
	}
}

// TestInitServerEnglishWritesEnglishFile runs the real `init server` in an
// English environment and checks the file it leaves behind: no Chinese, and the
// English header comment.
func TestInitServerEnglishWritesEnglishFile(t *testing.T) {
	t.Setenv(i18n.EnvLanguageVar, string(i18n.EN))
	setTestHome(t, t.TempDir()) // the workspace must not land in the real home
	t.Setenv(cfgpkg.EnvConfigDir, t.TempDir())

	path := filepath.Join(t.TempDir(), "config.yaml")
	c := bindCmd(NewInitCmd(buildinfo.Info{}))
	c.Arg("target").WithValue("server")
	initOpts.config = path
	initOpts.force = true
	t.Cleanup(func() { initOpts.config = ""; initOpts.force = false })

	if err := runInit(c, buildinfo.Info{}); err != nil {
		t.Fatalf("init server: %v", err)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read written config: %v", err)
	}
	if m := han.FindString(string(body)); m != "" {
		t.Errorf("the generated config carries Chinese (%q)", m)
	}
	if !strings.Contains(string(body), "# gofer example configuration.") {
		t.Errorf("the generated config does not start with the English header:\n%s", headLines(string(body), 3))
	}
}

func headLines(s string, n int) string {
	lines := strings.Split(s, "\n")
	if len(lines) > n {
		lines = lines[:n]
	}
	return strings.Join(lines, "\n")
}
