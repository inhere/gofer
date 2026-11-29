package httpapi

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inhere/gofer/internal/agent"
	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/core"
)

const migrateCITok = "Zx8-4cVb6NmA1sDfG7hJkL2qWe5RtYu3"

// fileModeFixture builds a Server over a file-mode core with a root administrator, a plain
// user and one more caller that can be moved to the database.
func fileModeFixture(t *testing.T) (*Server, string) {
	t.Helper()
	dir := t.TempDir()
	root := filepath.ToSlash(dir)
	text := fmt.Sprintf(`storage:
  root: %s
  db_path: %s/gofer.db
server:
  callers:
    - id: web-admin
      token: %s
      can_admin: true
    - id: web-op
      token: %s
    - id: ci
      token: %s
projects:
  fp:
    host_path: %s
`, root, root, adminToken, opToken, migrateCITok, root)
	cfgPath := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(cfgPath, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, _, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	merged, store, err := core.PrepareServerStore(cfg, cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	cr, err := core.Build(merged, core.WithAgentDetector(agent.NoopDetector{}), core.WithConfigPath(cfgPath), core.WithStore(store))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cr.Close() })
	drainOnCleanup(t, cr.Jobs)
	s := New(&merged.Server, "", false, cr.Jobs, cr.Workflow(), cr.Projects, cr.Agents, nil, merged.Runners, nil, nil)
	s.SetConfigWriter(cr)
	return s, cfgPath
}

func TestConfigMigrateRootOnlyAndDryRun(t *testing.T) {
	t.Parallel()
	s, cfgPath := fileModeFixture(t)
	before, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}

	if resp := do(t, s, http.MethodPost, "/v1/config/migrate", opToken, map[string]any{"dry_run": true}); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("non-root status=%d: %s", resp.StatusCode, bodyText(t, resp))
	}

	resp := do(t, s, http.MethodPost, "/v1/config/migrate", adminToken, map[string]any{"dry_run": true})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("dry run status=%d: %s", resp.StatusCode, bodyText(t, resp))
	}
	var res config.MigrateResult
	decode(t, resp, &res)
	if !res.DryRun || !res.Verified || len(res.Blockers) != 0 {
		t.Fatalf("dry run result: %+v", res)
	}
	after, _ := os.ReadFile(cfgPath)
	if string(before) != string(after) {
		t.Fatalf("a dry run changed the file:\n%s", after)
	}
	if m, _ := filepath.Glob(filepath.Join(filepath.Dir(cfgPath), "*.bak")); len(m) != 0 {
		t.Fatalf("a dry run wrote a backup: %v", m)
	}
}

func TestConfigMigrateRunsAndRefusesTwice(t *testing.T) {
	t.Parallel()
	s, cfgPath := fileModeFixture(t)
	resp := do(t, s, http.MethodPost, "/v1/config/migrate", adminToken, map[string]any{})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("migrate status=%d: %s", resp.StatusCode, bodyText(t, resp))
	}
	var res config.MigrateResult
	decode(t, resp, &res)
	if res.DryRun || !res.Verified || len(res.Backups) != 1 || res.StoreID == "" {
		t.Fatalf("result: %+v", res)
	}
	text, _ := os.ReadFile(cfgPath)
	if !strings.Contains(string(text), "config_store:") || strings.Contains(string(text), "id: ci") {
		t.Fatalf("rewritten file:\n%s", text)
	}
	resp = do(t, s, http.MethodPost, "/v1/config/migrate", adminToken, map[string]any{})
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("second run status=%d: %s", resp.StatusCode, bodyText(t, resp))
	}
}

func TestConfigExportMasksAndGatesSecrets(t *testing.T) {
	t.Parallel()
	s, _ := fileModeFixture(t)

	resp := do(t, s, http.MethodGet, "/v1/config/export", opToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("export status=%d: %s", resp.StatusCode, bodyText(t, resp))
	}
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "yaml") {
		t.Fatalf("content type %q", ct)
	}
	masked := bodyText(t, resp)
	if strings.Contains(masked, migrateCITok) || strings.Contains(masked, adminToken) {
		t.Fatalf("the default export leaks a token:\n%s", masked)
	}
	if !strings.Contains(masked, config.MaskedValue) || !strings.Contains(masked, "web-admin") {
		t.Fatalf("export:\n%s", masked)
	}

	if resp := do(t, s, http.MethodGet, "/v1/config/export?include_secrets=1", opToken, nil); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("include_secrets by a non-root: status=%d: %s", resp.StatusCode, bodyText(t, resp))
	}
	resp = do(t, s, http.MethodGet, "/v1/config/export?include_secrets=1", adminToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("include_secrets by root: status=%d", resp.StatusCode)
	}
	if plain := bodyText(t, resp); !strings.Contains(plain, migrateCITok) {
		t.Fatalf("root export lacks the secret:\n%s", plain)
	}
}
