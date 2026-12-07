package commands

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/inhere/gofer/internal/i18n"
)

// autoSyncWrite prepares a repository whose tracker has auto_sync on and points
// the CLI at server, then runs one write command (the args) inside it. It returns
// what the command printed on stdout and on stderr, plus its exit code.
func autoSyncWrite(t *testing.T, server *httptest.Server, args ...string) (string, string, int) {
	t.Helper()
	t.Setenv("GOFER_SERVER_ADDR", "")
	t.Setenv("GOFER_SERVER_TOKEN", "")
	root := t.TempDir()
	trackerRunOK(t, root, "repo", "init", "--no-hooks")
	cfg := fmt.Sprintf("server:\n  addr: %q\n  allow_empty_token: true\n", server.URL)
	if err := os.WriteFile(filepath.Join(root, "test-config.yaml"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	var out string
	var code int
	errOut := captureStderr(t, func() { out, code = trackerCLI(t, root, args...) })
	return out, errOut, code
}

// TestAutoSyncFailureSaysHowToRecover: when the automatic sync after a write
// command fails, the command still succeeds — but stderr has to say that the
// change is local only and name the command that catches it up. The message this
// replaces was one line ("sync warning: <err>") that told neither.
func TestAutoSyncFailureSaysHowToRecover(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "busy", http.StatusServiceUnavailable)
	}))
	defer server.Close()

	out, errOut, code := autoSyncWrite(t, server, "issue", "create", "-t", "note")
	if code != 0 {
		t.Fatalf("a failed sync must not fail the command: exit=%d stdout=%s stderr=%s", code, out, errOut)
	}
	if !strings.Contains(out, "note") {
		t.Fatalf("the issue was not created locally: %q", out)
	}
	if !strings.Contains(errOut, "gofer repo sync") {
		t.Fatalf("stderr does not name the recovery command: %q", errOut)
	}
	// The raw error stays at the end, so the cause is still readable.
	if !strings.Contains(errOut, "503") {
		t.Fatalf("stderr dropped the underlying error: %q", errOut)
	}
	// A one-line hint: the catalog sentence carries no newline of its own (the raw
	// error appended to it is what it is).
	hint, _, _ := strings.Cut(i18n.T(i18n.ZhCN, "cli.repo.sync.failed", "error", "\x00"), "\x00")
	if !strings.HasPrefix(errOut, hint) || strings.Contains(hint, "\n") {
		t.Fatalf("the warning is not the expected one-line hint %q: %q", hint, errOut)
	}
}

// TestAutoSyncFailureFollowsTheLanguage: the same warning in English carries its
// own wording and no Chinese, so an en deployment is not handed a Chinese hint.
func TestAutoSyncFailureFollowsTheLanguage(t *testing.T) {
	t.Setenv(i18n.EnvLanguageVar, string(i18n.EN))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "busy", http.StatusServiceUnavailable)
	}))
	defer server.Close()

	_, errOut, code := autoSyncWrite(t, server, "issue", "create", "-t", "note")
	if code != 0 {
		t.Fatalf("a failed sync must not fail the command: exit=%d stderr=%s", code, errOut)
	}
	if !strings.Contains(errOut, "gofer repo sync") || !strings.Contains(errOut, "local only") {
		t.Fatalf("the English warning is missing its text: %q", errOut)
	}
	if m := han.FindString(errOut); m != "" {
		t.Fatalf("the English warning carries CJK (%q): %q", m, errOut)
	}
}

// TestAutoSyncSuccessIsSilent: a sync that goes through prints no warning, so the
// warning always means something went wrong (the "sync: <summary>" line that
// reports what a sync did is unchanged and not this test's subject).
func TestAutoSyncSuccessIsSilent(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{}`)
	}))
	defer server.Close()

	out, errOut, code := autoSyncWrite(t, server, "issue", "create", "-t", "note")
	if code != 0 {
		t.Fatalf("exit=%d stdout=%s stderr=%s", code, out, errOut)
	}
	if !strings.Contains(out, "note") {
		t.Fatalf("the issue was not created: %q", out)
	}
	if strings.Contains(errOut, "sync warning") {
		t.Fatalf("a successful sync must not warn: %q", errOut)
	}
}

// TestAutoSyncOutlivesASlowServer pins the budget of the sync that runs behind a
// write command: at the old 2s a server that needs longer cut the request off and
// the change stayed local for no reason. The server answers after 2.5s, so this
// fails at 2s and passes at 5s.
func TestAutoSyncOutlivesASlowServer(t *testing.T) {
	var slow atomic.Bool
	slow.Store(true)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Only the first answer is slow: this is the case the old 2s budget cut off.
		if slow.CompareAndSwap(true, false) {
			time.Sleep(2500 * time.Millisecond)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{}`)
	}))
	defer server.Close()

	out, errOut, code := autoSyncWrite(t, server, "issue", "create", "-t", "note")
	if code != 0 {
		t.Fatalf("exit=%d stdout=%s stderr=%s", code, out, errOut)
	}
	if slow.Load() {
		t.Fatal("the write command never tried to sync")
	}
	if strings.Contains(errOut, "sync warning") {
		t.Fatalf("a sync within the budget must not warn: %q", errOut)
	}
}
