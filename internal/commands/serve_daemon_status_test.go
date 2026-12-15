//go:build windows || linux

package commands

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/servicemgr"
)

// setupServeStatusDir isolates a `serve status` run in a fresh directory with the
// given default config and no managed registration.
func setupServeStatusDir(t *testing.T, cfgBody string) (cfgDir, configFile string) {
	t.Helper()
	t.Setenv("GOFER_LANG", "en")
	t.Setenv(config.EnvConfigDir, t.TempDir())
	t.Setenv(config.EnvConfigPath, "")
	t.Setenv(config.EnvRunMode, "")
	chdirTemp(t)
	cfgDir, _ = config.ConfigDir()
	writeCommandsFile(t, filepath.Join(cfgDir, "config.yaml"), cfgBody)
	configFile = filepath.Join(cfgDir, "config.yaml")

	prevManage := manageOpts
	manageOpts = serveManageOptions{}
	t.Cleanup(func() { manageOpts = prevManage })
	prevInput := config.InputCfgFile
	config.InputCfgFile = ""
	t.Cleanup(func() { config.InputCfgFile = prevInput })
	prevAlive := daemonProcessAlive
	t.Cleanup(func() { daemonProcessAlive = prevAlive })
	prevExists := managedNativeExistsRead
	managedNativeExistsRead = func(context.Context, *servicemgr.Manager) (bool, error) { return false, nil }
	t.Cleanup(func() { managedNativeExistsRead = prevExists })
	return cfgDir, configFile
}

// TestServeStatusReportsUnmanagedDaemon: with no managed registration, a live
// `serve -d` pidfile is reported as running (exit 0) with its pid, log, listen
// address and version — not as unconfigured.
func TestServeStatusReportsUnmanagedDaemon(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/health":
			w.WriteHeader(http.StatusOK)
		case "/v1/stats":
			_, _ = w.Write([]byte(`{"version":"v9.9.9"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")
	cfgDir, configFile := setupServeStatusDir(t, "server:\n  addr: "+addr+"\n  token: test-token\n")
	pidPath := filepath.Join(cfgDir, "run", "serve.pid")
	pid := os.Getpid()
	writeCommandsFile(t, pidPath, strconv.Itoa(pid)+"\n")
	daemonProcessAlive = func(int) bool { return true }

	var code int
	out := captureOutput(t, func() {
		code = NewApp("test").Run([]string{"serve", "status"})
	})
	if code != 0 {
		t.Fatalf("serve status exit=%d, want 0\n%s", code, out)
	}
	for _, want := range []string{
		"state=running",
		"background process",
		"server_pid=" + strconv.Itoa(pid),
		"pid: " + strconv.Itoa(pid),
		"pidfile: " + pidPath,
		"log: " + filepath.Join(cfgDir, "run", "serve.log"),
		"listen address: " + addr,
		"version: v9.9.9",
		"config: " + configFile,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("serve status output missing %q:\n%s", want, out)
		}
	}
}

// TestServeStatusDaemonStalePidfile: a leftover pidfile whose process is gone is
// stopped (exit 3) with a stale-pidfile hint, not unconfigured.
func TestServeStatusDaemonStalePidfile(t *testing.T) {
	cfgDir, configFile := setupServeStatusDir(t, "server:\n  addr: 127.0.0.1:1\n")
	pidPath := filepath.Join(cfgDir, "run", "serve.pid")
	writeCommandsFile(t, pidPath, "424242\n")
	daemonProcessAlive = func(int) bool { return false }

	var code int
	out := captureOutput(t, func() {
		code = NewApp("test").Run([]string{"serve", "status"})
	})
	if code != serveStatusExitDown {
		t.Fatalf("serve status exit=%d, want %d\n%s", code, serveStatusExitDown, out)
	}
	for _, want := range []string{"state=stopped", "stale", pidPath, "config: " + configFile} {
		if !strings.Contains(out, want) {
			t.Errorf("stale status output missing %q:\n%s", want, out)
		}
	}
}

// TestServeStatusUnconfiguredStillShowsConfig: no registration and no pidfile is
// unconfigured (exit 5), and the config row names the file the CLI resolved
// through the default lookup chain instead of "(none)".
func TestServeStatusUnconfiguredStillShowsConfig(t *testing.T) {
	_, configFile := setupServeStatusDir(t, "server:\n  addr: 127.0.0.1:1\n")
	daemonProcessAlive = func(int) bool { return false }

	var code int
	out := captureOutput(t, func() {
		code = NewApp("test").Run([]string{"serve", "status"})
	})
	if code != serveStatusExitUnconfig {
		t.Fatalf("serve status exit=%d, want %d\n%s", code, serveStatusExitUnconfig, out)
	}
	if !strings.Contains(out, "state=unconfigured") {
		t.Fatalf("status output missing state=unconfigured:\n%s", out)
	}
	if !strings.Contains(out, "config: "+configFile) {
		t.Errorf("config row does not name the default-lookup file %s:\n%s", configFile, out)
	}
	if strings.Contains(out, "config: (none") {
		t.Errorf("config row says none although a config exists:\n%s", out)
	}
}

// TestServeStatusDaemonJSONFields: `serve status --json` carries the background
// process fields additively alongside the existing state / exit_code.
func TestServeStatusDaemonJSONFields(t *testing.T) {
	cfgDir, configFile := setupServeStatusDir(t, "server:\n  addr: 127.0.0.1:1\n")
	pidPath := filepath.Join(cfgDir, "run", "serve.pid")
	pid := os.Getpid()
	writeCommandsFile(t, pidPath, strconv.Itoa(pid)+"\n")
	daemonProcessAlive = func(int) bool { return true }

	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	oldStdout := os.Stdout
	os.Stdout = w
	var code int
	func() {
		defer func() { os.Stdout = oldStdout }()
		code = NewApp("test").Run([]string{"serve", "status", "--json"})
		_ = w.Close()
	}()
	raw, _ := io.ReadAll(r)
	if code != 0 {
		t.Fatalf("serve status --json exit=%d, want 0\n%s", code, raw)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("decode JSON: %v\n%s", err, raw)
	}
	if doc["state"] != "running" || doc["exit_code"] != float64(0) {
		t.Fatalf("state/exit_code = %v/%v, want running/0", doc["state"], doc["exit_code"])
	}
	if doc["background"] != true || doc["daemon_stale"] != nil {
		t.Errorf("background/daemon_stale = %v/%v", doc["background"], doc["daemon_stale"])
	}
	if doc["server_pid"] != float64(pid) || doc["pidfile"] != pidPath {
		t.Errorf("server_pid/pidfile = %v/%v", doc["server_pid"], doc["pidfile"])
	}
	if doc["listen_addr"] != "127.0.0.1:1" {
		t.Errorf("listen_addr = %v", doc["listen_addr"])
	}
	if doc["application_log"] != filepath.Join(cfgDir, "run", "serve.log") {
		t.Errorf("application_log = %v", doc["application_log"])
	}
	files, _ := doc["config_files"].([]any)
	if len(files) == 0 || files[0] != configFile {
		t.Errorf("config_files = %v, want %s first", doc["config_files"], configFile)
	}
}

// TestWorkerServiceStatusReportsUnmanagedDaemon mirrors the serve behaviour for
// `gofer worker service status`: a live `worker -d` pidfile is running, a dead
// one stopped with a stale hint, and neither unconfigured.
func TestWorkerServiceStatusReportsUnmanagedDaemon(t *testing.T) {
	t.Setenv("GOFER_LANG", "en")
	t.Setenv(config.EnvConfigDir, t.TempDir())
	t.Setenv(config.EnvConfigPath, "")
	t.Setenv(config.EnvRunMode, "")
	chdirTemp(t)
	cfgDir, _ := config.ConfigDir()
	pidPath := filepath.Join(cfgDir, "run", "worker-w1.pid")
	writeCommandsFile(t, pidPath, strconv.Itoa(os.Getpid())+"\n")
	prevManage := workerServiceOpts
	workerServiceOpts = struct {
		id     string
		start  bool
		purge  bool
		asJSON bool
	}{}
	t.Cleanup(func() { workerServiceOpts = prevManage })
	prevAlive := daemonProcessAlive
	t.Cleanup(func() { daemonProcessAlive = prevAlive })

	daemonProcessAlive = func(int) bool { return true }
	var code int
	out := captureOutput(t, func() {
		code = NewApp("test").Run([]string{"worker", "service", "status", "--id", "w1"})
	})
	if code != 0 {
		t.Fatalf("worker service status exit=%d, want 0\n%s", code, out)
	}
	for _, want := range []string{"state=running", "background process", "pidfile: " + pidPath, "log: " + filepath.Join(cfgDir, "run", "worker-w1.log")} {
		if !strings.Contains(out, want) {
			t.Errorf("worker background status missing %q:\n%s", want, out)
		}
	}

	daemonProcessAlive = func(int) bool { return false }
	out = captureOutput(t, func() {
		code = NewApp("test").Run([]string{"worker", "service", "status", "--id", "w1"})
	})
	if code != serveStatusExitDown {
		t.Fatalf("stale worker status exit=%d, want %d\n%s", code, serveStatusExitDown, out)
	}
	if !strings.Contains(out, "state=stopped") || !strings.Contains(out, "stale") {
		t.Fatalf("stale worker status missing state/hint:\n%s", out)
	}
}
