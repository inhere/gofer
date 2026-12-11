package commands

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/inhere/gofer/internal/tracker"
)

// captureAutoSyncNotice redirects the one-line "auto_sync is off" hint into a buffer
// (production writes it to stderr so a --json payload on stdout stays parseable).
func captureAutoSyncNotice(t *testing.T) *strings.Builder {
	t.Helper()
	prev := autoSyncNotice
	var buf strings.Builder
	autoSyncNotice = &buf
	t.Cleanup(func() { autoSyncNotice = prev })
	return &buf
}

// autoSyncOffRepo prepares an initialized tracker whose config has auto_sync off and a
// client config naming a server, and returns the repository root.
func autoSyncOffRepo(t *testing.T) string {
	t.Helper()
	t.Setenv("GOFER_LANG", "en")
	t.Setenv("GOFER_SERVER_ADDR", "")
	t.Setenv("GOFER_SERVER_TOKEN", "")
	t.Setenv("GOFER_CONFIG_DIR", t.TempDir())
	root := t.TempDir()
	trackerRunOK(t, root, "repo", "init", "--no-hooks", "--prefix", "as")
	store := tracker.NewStore(filepath.Join(root, ".gofer", "tracker"))
	if err := store.UpdateConfig(func(c *tracker.Config) { c.AutoSync = false }); err != nil {
		t.Fatal(err)
	}
	p3Write(t, root, "test-config.yaml", "server:\n  addr: http://127.0.0.1:1\n  allow_empty_token: true\n")
	return root
}

// TestWriteCommandWarnsOnceWhenAutoSyncOff: with auto_sync off the write command cannot
// sync, and must not swallow that silently (gofer-00cy) — one line, once per process,
// and the write itself still succeeds. Before the fix the hint did not exist at all.
func TestWriteCommandWarnsOnceWhenAutoSyncOff(t *testing.T) {
	root := autoSyncOffRepo(t)
	hint := captureAutoSyncNotice(t)

	out := trackerRunOK(t, root, "issue", "create", "-t", "first", "--json")
	if !strings.Contains(out, `"title":"first"`) {
		t.Fatalf("write did not land: %s", out)
	}
	if got := hint.String(); !strings.Contains(got, "auto_sync is off in") || !strings.Contains(got, "gofer repo sync") {
		t.Fatalf("no usable auto_sync hint: %q", got)
	}

	// Same process, same tracker: a second write says nothing.
	hint.Reset()
	trackerRunOK(t, root, "issue", "create", "-t", "second", "--json")
	if got := hint.String(); got != "" {
		t.Fatalf("hint repeated inside one process: %q", got)
	}
}

// TestWriteCommandNoHintWithoutServer: without a configured server the write could not
// have reached anything, so the hint stays out of the way.
func TestWriteCommandNoHintWithoutServer(t *testing.T) {
	t.Setenv("GOFER_LANG", "en")
	t.Setenv("GOFER_SERVER_ADDR", "")
	t.Setenv("GOFER_SERVER_TOKEN", "")
	t.Setenv("GOFER_CONFIG_DIR", t.TempDir())
	root := t.TempDir()
	trackerRunOK(t, root, "repo", "init", "--no-hooks", "--prefix", "ns")
	store := tracker.NewStore(filepath.Join(root, ".gofer", "tracker"))
	if err := store.UpdateConfig(func(c *tracker.Config) { c.AutoSync = false }); err != nil {
		t.Fatal(err)
	}
	hint := captureAutoSyncNotice(t)
	trackerRunOK(t, root, "issue", "create", "-t", "only local", "--json")
	if got := hint.String(); got != "" {
		t.Fatalf("hint without a server: %q", got)
	}
}

// TestRepoStatusShowsAutoSyncAndLastSync: `repo status` reports the auto_sync switch and
// the last sync (never, before the first one), and points at the sync command when the
// switch is off.
func TestRepoStatusShowsAutoSyncAndLastSync(t *testing.T) {
	t.Setenv("GOFER_LANG", "en")
	t.Setenv("GOFER_SERVER_ADDR", "")
	t.Setenv("GOFER_SERVER_TOKEN", "")
	t.Setenv("GOFER_CONFIG_DIR", t.TempDir())
	root := t.TempDir()
	trackerRunOK(t, root, "repo", "init", "--no-hooks", "--prefix", "st")
	out := trackerRunOK(t, root, "repo", "status")
	if !strings.Contains(out, "auto_sync: true") || !strings.Contains(out, "last_sync_at: never") {
		t.Fatalf("status lacks auto_sync / last sync: %s", out)
	}
	store := tracker.NewStore(filepath.Join(root, ".gofer", "tracker"))
	if err := store.UpdateConfig(func(c *tracker.Config) { c.AutoSync = false }); err != nil {
		t.Fatal(err)
	}
	out = trackerRunOK(t, root, "repo", "status")
	if !strings.Contains(out, "auto_sync: false") || !strings.Contains(out, "auto_sync is off in") {
		t.Fatalf("status does not explain the disabled auto_sync: %s", out)
	}
}
