package httpapi

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inhere/gofer/internal/config"
)

// The web console the router mounts is either a real front-end build or the placeholder
// page that ships in the repository so a bare `go build` still compiles. Only the second
// case leaves an operator staring at a page that explains nothing, hence the startup WARN.
// buildRouter runs again for every router-level setter (metrics, PTY relay), so the note is
// a sync.Once and the resolve seam takes its logger as an argument.

// serveWeb drives a web console handler against path and returns the recorded response.
func serveWeb(t *testing.T, h http.Handler, path string) *http.Response {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec.Result()
}

// placeholderWebDir writes a web_dir holding only placeholder.html (no index.html): the
// shape of an unbuilt front end.
func placeholderWebDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "placeholder.html"), []byte("<h1>console not built</h1>"), 0o600); err != nil {
		t.Fatalf("write placeholder: %v", err)
	}
	return dir
}

// TestWebConsolePlaceholderWarns: no front-end build → one WARN naming the placeholder page
// and the build step, however often the handler is resolved (the router is rebuilt by
// SetMetrics / SetPtyRelay); the handler still serves the placeholder page for GET /.
func TestWebConsolePlaceholderWarns(t *testing.T) {
	t.Parallel()
	logged := &captureLog{}
	s := &Server{webDir: placeholderWebDir(t)}

	h := s.resolveWebConsole(slog.New(logged))
	s.resolveWebConsole(slog.New(logged))
	s.resolveWebConsole(slog.New(logged))

	if got := strings.Count(logged.text(), "placeholder page"); got != 1 {
		t.Fatalf("placeholder WARN printed %d times, want exactly 1; log:\n%s", got, logged.text())
	}
	if !strings.Contains(logged.text(), "make web") {
		t.Fatalf("the WARN must name the build step; log:\n%s", logged.text())
	}
	resp := serveWeb(t, h, "/")
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET / status=%d, want 200 (placeholder page)", resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), "console not built") {
		t.Fatalf("GET / body is not the placeholder page: %q", body)
	}
}

// TestWebConsoleRealBuildDoesNotWarn: a web_dir holding index.html is a real build, so the
// startup log stays quiet.
func TestWebConsoleRealBuildDoesNotWarn(t *testing.T) {
	t.Parallel()
	logged := &captureLog{}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte(`<!doctype html><div id="app"></div>`), 0o600); err != nil {
		t.Fatalf("write index.html: %v", err)
	}
	s := &Server{webDir: dir}

	s.resolveWebConsole(slog.New(logged))
	h := s.resolveWebConsole(slog.New(logged))

	if strings.Contains(logged.text(), "placeholder page") {
		t.Fatalf("a real front-end build must not warn about the placeholder page; log:\n%s", logged.text())
	}
	resp := serveWeb(t, h, "/")
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET / status=%d, want 200 (SPA shell)", resp.StatusCode)
	}
}

// TestWebConsolePlaceholderWarnsOnceAtStartup: the WARN comes out of the router New builds
// (i.e. the startup path), and a later router rebuild does not repeat it. The console the
// router mounts still answers GET / with the placeholder page.
func TestWebConsolePlaceholderWarnsOnceAtStartup(t *testing.T) {
	logged := &captureLog{}
	old := slog.Default()
	slog.SetDefault(slog.New(logged))
	t.Cleanup(func() { slog.SetDefault(old) })

	s := newTestServerCfg(t, config.ServerConfig{Token: "tok", WebDir: placeholderWebDir(t)})
	s.router = s.buildRouter() // a router-level setter rebuilding the router

	if got := strings.Count(logged.text(), "placeholder page"); got != 1 {
		t.Fatalf("placeholder WARN printed %d times, want exactly 1; log:\n%s", got, logged.text())
	}
	resp := do(t, s, http.MethodGet, "/", "tok", nil)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET / status=%d, want 200 (placeholder page)", resp.StatusCode)
	}
}

// TestWebConsoleOffNeverResolvesTheConsole: with the console switched off the router mounts
// no handler at all, so nothing is resolved and GET / stays a 404.
func TestWebConsoleOffNeverResolvesTheConsole(t *testing.T) {
	off := false
	logged := &captureLog{}
	old := slog.Default()
	slog.SetDefault(slog.New(logged))
	t.Cleanup(func() { slog.SetDefault(old) })

	s := newTestServerCfg(t, config.ServerConfig{Token: "tok", WebEnabled: &off, WebDir: placeholderWebDir(t)})

	resp := do(t, s, http.MethodGet, "/", "tok", nil)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("GET / status=%d, want 404 (console off)", resp.StatusCode)
	}
	if strings.Contains(logged.text(), "placeholder page") {
		t.Fatalf("the console is off, so no placeholder page is mounted; log:\n%s", logged.text())
	}
}
