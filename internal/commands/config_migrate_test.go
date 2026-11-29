package commands

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/core"
	"github.com/inhere/gofer/internal/jobstore"
)

// migrateStub answers the two routes with canned data and records what the CLI sent.
type migrateStub struct {
	result   config.MigrateResult
	yaml     string
	bodies   []string
	queries  []string
	httpCode int
}

func (s *migrateStub) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		s.bodies = append(s.bodies, string(raw))
		s.queries = append(s.queries, r.URL.RawQuery)
		if s.httpCode != 0 {
			w.WriteHeader(s.httpCode)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "migration refused", "detail": "already in store mode"})
			return
		}
		switch r.URL.Path {
		case "/v1/config/migrate":
			_ = json.NewEncoder(w).Encode(s.result)
		case "/v1/config/export":
			w.Header().Set("Content-Type", "application/yaml")
			_, _ = w.Write([]byte(s.yaml))
		default:
			http.NotFound(w, r)
		}
	})
}

func cannedMigrateResult() config.MigrateResult {
	return config.MigrateResult{
		DryRun: true,
		Entries: []config.MigrateEntry{
			{Path: "projects.fp", Dest: "db", Reason: "applies on reload"},
			{Path: "server.event_hooks", Dest: "file", Reason: "stays in the file (a later release moves it to the database): high-risk entry", HighRisk: true},
		},
		Users:           []config.MigrateUser{{ID: "ci", Dest: "db"}, {ID: "ops", Dest: "file", Reason: "root administrator: stays in the file"}},
		Files:           []config.MigrateFile{{Path: "/etc/gofer/config.yaml", Summary: "100 → 80 bytes", LostComments: []string{"# fp inner note"}}},
		HighRisk:        []string{"server.event_hooks"},
		DuplicateTokens: [][]string{{"a", "b"}},
		WeakTokens:      []config.MigrateWeakToken{{ID: "weak", Reason: "shorter than 24 characters"}},
		Verified:        true,
	}
}

func TestConfigMigrateDryRunPrintsPlan(t *testing.T) {
	isolateCallerFlags(t)
	isolateConfigEnv(t)
	stub := &migrateStub{result: cannedMigrateResult()}
	srv := httptest.NewServer(stub.handler())
	defer srv.Close()
	var code int
	out := captureOutput(t, func() {
		code = NewApp("test").Run([]string{"config", "migrate", "--dry-run", "--root-admin", "ops", "--server", srv.URL})
	})
	if code != 0 {
		t.Fatalf("code=%d out=%s", code, out)
	}
	if len(stub.bodies) != 1 || !strings.Contains(stub.bodies[0], `"dry_run":true`) || !strings.Contains(stub.bodies[0], `"root_admin":"ops"`) {
		t.Fatalf("request bodies: %v", stub.bodies)
	}
	for _, want := range []string{"DRY RUN", "projects.fp", "server.event_hooks", "file", "comment lost: # fp inner note",
		"duplicate token: a, b", "weak token: weak", "high-risk", "verified"} {
		if !strings.Contains(out, want) {
			t.Fatalf("output lacks %q:\n%s", want, out)
		}
	}
}

func TestConfigMigrateBlockersFailTheCommand(t *testing.T) {
	isolateCallerFlags(t)
	isolateConfigEnv(t)
	res := cannedMigrateResult()
	res.Blockers = []string{"the deployment has no root administrator"}
	stub := &migrateStub{result: res}
	srv := httptest.NewServer(stub.handler())
	defer srv.Close()
	var code int
	out := captureOutput(t, func() {
		code = NewApp("test").Run([]string{"config", "migrate", "--dry-run", "--server", srv.URL})
	})
	if code == 0 || !strings.Contains(out, "no root administrator") {
		t.Fatalf("code=%d out=%s", code, out)
	}
}

func TestConfigMigrateServerRefusalAndServerDown(t *testing.T) {
	isolateCallerFlags(t)
	isolateConfigEnv(t)
	stub := &migrateStub{httpCode: http.StatusConflict}
	srv := httptest.NewServer(stub.handler())
	var code int
	out := captureOutput(t, func() { code = NewApp("test").Run([]string{"config", "migrate", "--server", srv.URL}) })
	srv.Close()
	if code == 0 || !strings.Contains(out, "already in store mode") {
		t.Fatalf("refusal: code=%d out=%s", code, out)
	}
	isolateCallerFlags(t)
	out = captureOutput(t, func() { code = NewApp("test").Run([]string{"config", "migrate", "--server", srv.URL}) })
	if code == 0 || !strings.Contains(out, "server") {
		t.Fatalf("server down: code=%d out=%s", code, out)
	}
}

func TestConfigExportWritesPrivateFile(t *testing.T) {
	isolateCallerFlags(t)
	isolateConfigEnv(t)
	stub := &migrateStub{yaml: "server:\n  token: '***'\n"}
	srv := httptest.NewServer(stub.handler())
	defer srv.Close()
	dir := t.TempDir()
	target := filepath.Join(dir, "export.yaml")
	if err := os.WriteFile(target, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	var code int
	out := captureOutput(t, func() {
		code = NewApp("test").Run([]string{"config", "export", "--include-secrets", "-o", target, "--server", srv.URL})
	})
	if code != 0 {
		t.Fatalf("code=%d out=%s", code, out)
	}
	if len(stub.queries) != 1 || stub.queries[0] != "include_secrets=1" {
		t.Fatalf("queries: %v", stub.queries)
	}
	got, _ := os.ReadFile(target)
	if string(got) != stub.yaml {
		t.Fatalf("file content %q", got)
	}
	if runtime.GOOS != "windows" {
		fi, _ := os.Stat(target)
		if fi.Mode().Perm() != 0o600 {
			t.Fatalf("mode %v", fi.Mode().Perm())
		}
	}

	// stdout form, masked by default (no query)
	isolateCallerFlags(t)
	stub.queries = nil
	out = captureOutput(t, func() { code = NewApp("test").Run([]string{"config", "export", "--server", srv.URL}) })
	if code != 0 || !strings.Contains(out, "token: '***'") || len(stub.queries) != 1 || stub.queries[0] != "" {
		t.Fatalf("stdout export: code=%d out=%s queries=%v", code, out, stub.queries)
	}
}

func TestConfigExportOffline(t *testing.T) {
	isolateCallerFlags(t)
	isolateConfigEnv(t)
	dir := t.TempDir()
	t.Setenv(config.EnvConfigDir, dir)
	id := jobstore.NewStoreID()
	cfgPath := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(cfgPath, []byte("server:\n  token: file-secret-token-value-1234\nconfig_store:\n  id: "+id+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := jobstore.Open(filepath.Join(dir, config.DBFileName))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetConfigStoreID(id); err != nil {
		t.Fatal(err)
	}
	if err := st.WithConfigTx(func(tx jobstore.ConfigTx) error {
		_, err := tx.UpsertConfigEntry("projects.p1", "host_path: /srv/p1\n", "test")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	_ = st.Close()

	var code int
	out := captureOutput(t, func() { code = NewApp("test").Run([]string{"config", "export", "--offline", "-c", cfgPath}) })
	if code != 0 || !strings.Contains(out, "host_path: /srv/p1") || strings.Contains(out, "file-secret-token") || !strings.Contains(out, config.MaskedValue) {
		t.Fatalf("masked offline export: code=%d out=%s", code, out)
	}
	isolateCallerFlags(t)
	out = captureOutput(t, func() {
		code = NewApp("test").Run([]string{"config", "export", "--offline", "--include-secrets", "-c", cfgPath})
	})
	if code != 0 || !strings.Contains(out, "file-secret-token-value-1234") {
		t.Fatalf("offline include-secrets: code=%d out=%s", code, out)
	}

	// a server holding the database lock makes it refuse
	isolateCallerFlags(t)
	lock, err := core.LockOffline(filepath.Join(dir, config.DBFileName))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Release() }()
	out = captureOutput(t, func() { code = NewApp("test").Run([]string{"config", "export", "--offline", "-c", cfgPath}) })
	if code == 0 || !strings.Contains(out, "using this database") {
		t.Fatalf("locked: code=%d out=%s", code, out)
	}
}
