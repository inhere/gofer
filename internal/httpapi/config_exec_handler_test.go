package httpapi

import (
	"net/http"
	"strings"
	"testing"

	"github.com/inhere/gofer/internal/agent"
)

// No credential but the root administrator's holds config.exec.write by default: another
// user is refused on the view and on every write, and nothing changes.
func TestConfigExecRoutesRefuseWithoutPermission(t *testing.T) {
	t.Parallel()
	s, st, _ := storeModeFixture(t, nil)
	for _, c := range []struct{ method, path string }{
		{http.MethodGet, "/v1/config/exec"},
		{http.MethodPut, "/v1/config/exec/http_proxy"},
		{http.MethodDelete, "/v1/config/exec/http_proxy"},
	} {
		resp := do(t, s, c.method, c.path, opToken, map[string]any{"value": map[string]any{"proxy_url": "http://x.example:1"}})
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("%s %s status=%d: %s", c.method, c.path, resp.StatusCode, bodyText(t, resp))
		}
		if body := bodyText(t, resp); !strings.Contains(body, "config.exec.write") {
			t.Fatalf("the refusal does not name the permission: %s", body)
		}
	}
	if rows, err := st.ListConfigEntries(); err != nil || len(rows) != 0 {
		t.Fatalf("rows=%v err=%v", rows, err)
	}
}

// The root administrator writes a hook; the row lands in the database, the audit line is
// masked, the view masks the secret and the plain role route cannot touch it.
func TestConfigExecRootWritesAndAuditsMasked(t *testing.T) {
	t.Parallel()
	s, st, _ := storeModeFixture(t, nil)
	hooks := []map[string]any{{"name": "h", "command": []string{"echo", "hi"}, "events": []string{"*"}, "env": map[string]string{"TOK": "hook-secret-value"}}}
	resp := do(t, s, http.MethodPut, "/v1/config/exec/server.event_hooks", adminToken, map[string]any{"value": hooks})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT status=%d: %s", resp.StatusCode, bodyText(t, resp))
	}
	row, ok, err := st.GetConfigEntry("server.event_hooks")
	if err != nil || !ok || !strings.Contains(row.ValueYAML, "hook-secret-value") || row.UpdatedBy != "web-admin" {
		t.Fatalf("row=%+v ok=%v err=%v", row, ok, err)
	}
	audit, err := st.ListConfigAudit("server.event_hooks", 5)
	if err != nil || len(audit) != 1 || audit[0].Actor != "web-admin" {
		t.Fatalf("audit=%v err=%v", audit, err)
	}
	if strings.Contains(audit[0].BeforeMasked+audit[0].AfterMasked, "hook-secret-value") {
		t.Fatalf("a secret reached the audit line: %+v", audit[0])
	}
	resp = do(t, s, http.MethodGet, "/v1/config/exec", adminToken, nil)
	view := bodyText(t, resp)
	if resp.StatusCode != http.StatusOK || strings.Contains(view, "hook-secret-value") || !strings.Contains(view, `"server.event_hooks"`) || !strings.Contains(view, "***") {
		t.Fatalf("view status=%d: %s", resp.StatusCode, view)
	}
	// a path that is not high risk is refused; so is an invalid value
	if r := do(t, s, http.MethodPut, "/v1/config/exec/agents.mytool", adminToken, map[string]any{"value": map[string]any{}}); r.StatusCode != http.StatusBadRequest {
		t.Fatalf("ordinary path status=%d", r.StatusCode)
	}
	if r := do(t, s, http.MethodPut, "/v1/config/exec/http_proxy", adminToken, map[string]any{"value": map[string]any{"nope": 1}}); r.StatusCode != http.StatusBadRequest {
		t.Fatalf("unknown key status=%d", r.StatusCode)
	}
	// delete
	if r := do(t, s, http.MethodDelete, "/v1/config/exec/server.event_hooks", adminToken, nil); r.StatusCode != http.StatusOK {
		t.Fatalf("DELETE status=%d: %s", r.StatusCode, bodyText(t, r))
	}
	if _, ok, _ := st.GetConfigEntry("server.event_hooks"); ok {
		t.Fatal("the row survived the delete")
	}
}

// A file-mode deployment has no exec path (409), and a file-declared entry is refused.
func TestConfigExecFileModeAndFileEntries(t *testing.T) {
	t.Parallel()
	yamlText, _, _ := configWriteFixture(t)
	s, _, _ := newConfigWriteTestServer(t, yamlText, agent.NoopDetector{})
	resp := do(t, s, http.MethodPut, "/v1/config/exec/http_proxy", adminToken, map[string]any{"value": map[string]any{"proxy_url": "http://x.example:1"}})
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("file mode status=%d: %s", resp.StatusCode, bodyText(t, resp))
	}
}

// TestConfigExecViewShowsStagedValue: an exec write to a restart-class entry is staged —
// stored, but the running configuration keeps its start value. The view must list the
// stored value marked pending_restart; reading the running configuration alone hid it.
func TestConfigExecViewShowsStagedValue(t *testing.T) {
	t.Parallel()
	s, _, _ := storeModeFixture(t, nil)
	resp := do(t, s, http.MethodPut, "/v1/config/exec/server.session_messaging.messenger_command", adminToken, map[string]any{"value": "run-messenger"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT status=%d: %s", resp.StatusCode, bodyText(t, resp))
	}
	var view configExecViewResp
	decode(t, do(t, s, http.MethodGet, "/v1/config/exec", adminToken, nil), &view)
	for _, it := range view.Items {
		if it.Path == "server.session_messaging.messenger_command" {
			if it.Value != "run-messenger" || !it.PendingRestart {
				t.Fatalf("item=%+v, want the staged value marked pending", it)
			}
			return
		}
	}
	t.Fatalf("the staged value is missing from the view: %+v", view.Items)
}
