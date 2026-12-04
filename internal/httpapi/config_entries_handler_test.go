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
	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/jobstore/jobstoretest"
)

// storeModeFixture builds a Server over a store-mode core: a marked configuration file and a
// database holding the given entries.
func storeModeFixture(t *testing.T, entries map[string]string) (*Server, *jobstore.Store, string) {
	t.Helper()
	dir := t.TempDir()
	root := filepath.ToSlash(dir)
	dbPath := filepath.Join(dir, "gofer.db")
	id := jobstore.NewStoreID()
	st, err := jobstoretest.Open(t, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetConfigStoreID(id); err != nil {
		t.Fatal(err)
	}
	if err := st.WithConfigTx(func(tx jobstore.ConfigTx) error {
		for p, v := range entries {
			if _, err := tx.UpsertConfigEntry(p, v, "test"); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	text := fmt.Sprintf(`config_store:
  id: %s
storage:
  root: %s
  db_path: %s/gofer.db
server:
  governance:
    require_admin_capability: true
  callers:
    - id: web-admin
      token: %s
      can_admin: true
    - id: web-op
      token: %s
projects:
  fp:
    host_path: %s
agents:
  mytool:
    type: cli-agent
    command: mytool
    args: ["{{prompt}}"]
pricing:
  "vendor/model":
    input: 1
    output: 2
`, id, root, root, adminToken, opToken, root)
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
	return s, store, cfgPath
}

func TestRolePutAndDeleteInFileMode(t *testing.T) {
	t.Parallel()
	yamlText, _, _ := configWriteFixture(t)
	s, cr, cfgPath := newConfigWriteTestServer(t, yamlText, agent.NoopDetector{})

	resp := do(t, s, http.MethodPut, "/v1/config/roles/reviewer", adminToken, map[string]any{
		"agent": "mytool", "system_prompt": "review it", "tags": []string{"qa"}, "can_submit": true,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT role status=%d: %s", resp.StatusCode, bodyText(t, resp))
	}
	var written configWriteResp
	decode(t, resp, &written)
	if written.Section != "roles" || written.Key != "reviewer" || !written.Created || !written.Reloaded {
		t.Fatalf("resp=%+v", written)
	}
	if got := cr.Config().Roles["reviewer"]; got.Agent != "mytool" || !got.CanSubmit || len(got.Tags) != 1 {
		t.Fatalf("role=%+v", got)
	}
	if disk := string(readFile(t, cfgPath)); !strings.Contains(disk, "roles:") || !strings.Contains(disk, "review it") {
		t.Fatalf("role not persisted:\n%s", disk)
	}
	// an unknown body field is refused
	resp = do(t, s, http.MethodPut, "/v1/config/roles/bad", adminToken, map[string]any{"agent": "mytool", "nope": 1})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("PUT role with unknown field status=%d", resp.StatusCode)
	}
	if resp = do(t, s, http.MethodPut, "/v1/config/roles/reviewer", opToken, map[string]any{"agent": "mytool"}); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("a non-admin PUT status=%d, want 403", resp.StatusCode)
	}
	resp = do(t, s, http.MethodDelete, "/v1/config/roles/reviewer", adminToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("DELETE role status=%d: %s", resp.StatusCode, bodyText(t, resp))
	}
	if _, ok := cr.Config().Roles["reviewer"]; ok {
		t.Fatal("role still present")
	}
	if resp = do(t, s, http.MethodDelete, "/v1/config/roles/reviewer", adminToken, nil); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("second DELETE status=%d, want 404", resp.StatusCode)
	}
}

// In store mode a new role lands in the database and the file keeps its bytes.
func TestRolePutInStoreModeGoesToDatabase(t *testing.T) {
	t.Parallel()
	s, st, cfgPath := storeModeFixture(t, nil)
	before := readFile(t, cfgPath)
	resp := do(t, s, http.MethodPut, "/v1/config/roles/reviewer", adminToken, map[string]any{
		"agent": "mytool", "env": map[string]string{"K": "role-secret"},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT role status=%d: %s", resp.StatusCode, bodyText(t, resp))
	}
	if string(readFile(t, cfgPath)) != string(before) {
		t.Fatal("the configuration file changed for a database write")
	}
	row, ok, err := st.GetConfigEntry("roles.reviewer")
	if err != nil || !ok || !strings.Contains(row.ValueYAML, "agent: mytool") {
		t.Fatalf("row=%+v ok=%v err=%v", row, ok, err)
	}
	if row.UpdatedBy != "web-admin" {
		t.Fatalf("updated_by=%q, want the caller id", row.UpdatedBy)
	}
	audit, err := st.ListConfigAudit("roles.reviewer", 5)
	if err != nil || len(audit) != 1 {
		t.Fatalf("audit=%v err=%v", audit, err)
	}
	if strings.Contains(audit[0].AfterMasked, "role-secret") || audit[0].Actor != "web-admin" {
		t.Fatalf("audit line=%+v", audit[0])
	}
}

// Only a shadowed entry may be cleaned up: 200 for it, 409 for a live one.
func TestDeleteConfigEntryOnlyShadowed(t *testing.T) {
	t.Parallel()
	s, st, _ := storeModeFixture(t, map[string]string{
		"projects.fp":   "host_path: /srv/dormant\n",
		"projects.live": "host_path: /srv/live\n",
	})
	if resp := do(t, s, http.MethodDelete, "/v1/config/entries/projects.live", adminToken, nil); resp.StatusCode != http.StatusConflict {
		t.Fatalf("live entry status=%d, want 409: %s", resp.StatusCode, bodyText(t, resp))
	}
	if resp := do(t, s, http.MethodDelete, "/v1/config/entries/projects.fp", opToken, nil); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("non-admin status=%d, want 403", resp.StatusCode)
	}
	resp := do(t, s, http.MethodDelete, "/v1/config/entries/projects.fp", adminToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("shadowed entry status=%d: %s", resp.StatusCode, bodyText(t, resp))
	}
	rows, err := st.ListConfigEntries()
	if err != nil || len(rows) != 1 || rows[0].Path != "projects.live" {
		t.Fatalf("rows=%+v err=%v", rows, err)
	}
	if resp := do(t, s, http.MethodDelete, "/v1/config/entries/projects.fp", adminToken, nil); resp.StatusCode != http.StatusConflict {
		t.Fatalf("second delete status=%d, want 409", resp.StatusCode)
	}
}

// File mode has no stored entries at all: the cleanup answers 409.
func TestDeleteConfigEntryInFileMode(t *testing.T) {
	t.Parallel()
	yamlText, _, _ := configWriteFixture(t)
	s, _, _ := newConfigWriteTestServer(t, yamlText, agent.NoopDetector{})
	if resp := do(t, s, http.MethodDelete, "/v1/config/entries/projects.seed", adminToken, nil); resp.StatusCode != http.StatusConflict {
		t.Fatalf("status=%d, want 409: %s", resp.StatusCode, bodyText(t, resp))
	}
}

// A refused field answers 400 with the field named.
type refusingWriter struct{}

func (refusingWriter) Update(func(*config.Config) error) error {
	return &config.WriteRefusal{Path: "projects.p.secrets", Reason: "this field is read from the configuration file only"}
}
func (refusingWriter) ReloadConfigReport() (config.ReloadResult, error) {
	return config.ReloadResult{}, nil
}

func TestWriteRefusalAnswers400WithTheField(t *testing.T) {
	t.Parallel()
	yamlText, _, _ := configWriteFixture(t)
	s, _, _ := newConfigWriteTestServer(t, yamlText, agent.NoopDetector{})
	s.SetConfigWriter(refusingWriter{})
	resp := do(t, s, http.MethodPut, "/v1/config/roles/r", adminToken, map[string]any{"agent": "mytool"})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status=%d, want 400", resp.StatusCode)
	}
	var body configWriteErrorBody
	decode(t, resp, &body)
	if len(body.ErrorFields) != 1 || body.ErrorFields[0] != "projects.p.secrets" || !strings.Contains(body.Detail, "configuration file") {
		t.Fatalf("body=%+v", body)
	}
	if resp := do(t, s, http.MethodDelete, "/v1/config/entries/projects.x", adminToken, nil); resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("a writer without the cleaner status=%d, want 503", resp.StatusCode)
	}
}

// An entry path with a slash (a pricing model name) is sent as it is.
func TestDeleteConfigEntryPathWithSlash(t *testing.T) {
	t.Parallel()
	s, st, _ := storeModeFixture(t, map[string]string{"pricing.vendor/model": "input: 3\noutput: 4\n"})
	resp := do(t, s, http.MethodDelete, "/v1/config/entries/pricing.vendor/model", adminToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d: %s", resp.StatusCode, bodyText(t, resp))
	}
	var body configEntryDeleteResp
	decode(t, resp, &body)
	if body.Path != "pricing.vendor/model" {
		t.Fatalf("path=%q", body.Path)
	}
	if rows, err := st.ListConfigEntries(); err != nil || len(rows) != 0 {
		t.Fatalf("rows=%+v err=%v", rows, err)
	}
}
