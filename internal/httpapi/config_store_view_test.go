package httpapi

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/inhere/gofer/internal/agent"
)

// storeViewResp decodes the two fields GET /v1/config gained for the console's store-mode
// column (the rest of the view is covered by the other tests).
type storeViewResp struct {
	Store        storeView         `json:"store"`
	EntrySources map[string]string `json:"entry_sources"`
}

// Store mode: the view names the mode and the store, and every entry the server knows a
// source for is reported — database, file, and the one both declare (shadowed).
func TestConfigViewStoreSourcesInStoreMode(t *testing.T) {
	t.Parallel()
	s, _, _ := storeModeFixture(t, map[string]string{
		"projects.seed": "host_path: /srv/seed\n",
		"projects.fp":   "host_path: /srv/dormant\n",
	})
	resp := do(t, s, http.MethodGet, "/v1/config", adminToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d: %s", resp.StatusCode, bodyText(t, resp))
	}
	var view storeViewResp
	decode(t, resp, &view)
	if view.Store.Mode != "store" || view.Store.ID == "" {
		t.Fatalf("store=%+v, want mode store and the marker id", view.Store)
	}
	// agents.mytool is declared by the file, projects.fp by the file AND the database,
	// projects.seed by the database only.
	want := map[string]string{"agents.mytool": "file", "projects.fp": "shadowed", "projects.seed": "db"}
	for path, source := range want {
		if got := view.EntrySources[path]; got != source {
			t.Fatalf("entry_sources[%q]=%q, want %q (all: %v)", path, got, source, view.EntrySources)
		}
	}
}

// File mode: no store id and no sources — every value comes from the file, so the
// console has nothing extra to show.
func TestConfigViewStoreSourcesInFileMode(t *testing.T) {
	t.Parallel()
	yamlText, _, _ := configWriteFixture(t)
	s, _, _ := newConfigWriteTestServer(t, yamlText, agent.NoopDetector{})
	resp := do(t, s, http.MethodGet, "/v1/config", adminToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d: %s", resp.StatusCode, bodyText(t, resp))
	}
	var view storeViewResp
	decode(t, resp, &view)
	if view.Store.Mode != "file" || view.Store.ID != "" {
		t.Fatalf("store=%+v, want the file mode without an id", view.Store)
	}
	if len(view.EntrySources) != 0 {
		t.Fatalf("entry_sources=%v, want none in file mode", view.EntrySources)
	}
}

// Store mode: a PUT of a restart-class server field is saved but not applied; GET /v1/config
// and the write answer list it as pending, and a field the placement table keeps hot or the
// file mode never accepts it.
func TestConfigWriteStagesRestartField(t *testing.T) {
	t.Parallel()
	s, _, _ := storeModeFixture(t, map[string]string{
		"server.web_base_url": "https://old.example\n",
	})
	resp := do(t, s, http.MethodPut, "/v1/config/server", adminToken,
		map[string]any{"web_base_url": "https://new.example"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d: %s", resp.StatusCode, bodyText(t, resp))
	}
	var put struct {
		PendingRestart []string `json:"pending_restart"`
	}
	decode(t, resp, &put)
	if len(put.PendingRestart) != 1 || put.PendingRestart[0] != "server.web_base_url" {
		t.Fatalf("pending_restart=%v", put.PendingRestart)
	}
	resp = do(t, s, http.MethodGet, "/v1/config", adminToken, nil)
	var view struct {
		PendingRestart []string `json:"pending_restart"`
		Server         struct {
			WebBaseURL string `json:"web_base_url"`
		} `json:"server"`
	}
	decode(t, resp, &view)
	if len(view.PendingRestart) != 1 || view.PendingRestart[0] != "server.web_base_url" {
		t.Fatalf("view pending_restart=%v", view.PendingRestart)
	}
	if view.Server.WebBaseURL != "https://old.example" {
		t.Fatalf("running web_base_url=%q, want the startup value", view.Server.WebBaseURL)
	}
}

// File mode still refuses the same write.
func TestConfigWriteRestartFieldRefusedInFileMode(t *testing.T) {
	t.Parallel()
	yamlText, _, _ := configWriteFixture(t)
	s, _, _ := newConfigWriteTestServer(t, yamlText, agent.NoopDetector{})
	resp := do(t, s, http.MethodPut, "/v1/config/server", adminToken,
		map[string]any{"web_base_url": "https://new.example"})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status=%d, want 400: %s", resp.StatusCode, bodyText(t, resp))
	}
}

// The view lists the entries a write STAGES (read at process start) in store mode, so the
// console can mark their edit controls before anything is written; in file mode it lists
// none, because a restart-class entry is not writable there at all.
func TestConfigViewRestartEntries(t *testing.T) {
	t.Parallel()
	s, _, _ := storeModeFixture(t, map[string]string{
		"server.web_base_url": "https://old.example\n",
	})
	resp := do(t, s, http.MethodGet, "/v1/config", adminToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d: %s", resp.StatusCode, bodyText(t, resp))
	}
	var store struct {
		RestartEntries []string `json:"restart_entries"`
	}
	decode(t, resp, &store)
	if !slices.Contains(store.RestartEntries, "server.web_base_url") {
		t.Fatalf("restart_entries=%v, want server.web_base_url", store.RestartEntries)
	}
	if slices.Contains(store.RestartEntries, "server.max_job_timeout_sec") {
		t.Fatalf("a hot entry is listed as restart-class: %v", store.RestartEntries)
	}

	yamlText, _, _ := configWriteFixture(t)
	fileSrv, _, _ := newConfigWriteTestServer(t, yamlText, agent.NoopDetector{})
	resp = do(t, fileSrv, http.MethodGet, "/v1/config", adminToken, nil)
	var file struct {
		RestartEntries []string `json:"restart_entries"`
	}
	decode(t, resp, &file)
	if len(file.RestartEntries) != 0 {
		t.Fatalf("restart_entries=%v, want none in file mode", file.RestartEntries)
	}
}

// Store mode: a restart-class field the configuration has never set is listed too — the
// console marks an edit control "takes effect after a restart" BEFORE the write, so the
// mark cannot wait for the first save that creates the row. File mode still omits the
// field.
func TestConfigViewRestartEntriesCoverUnsetFields(t *testing.T) {
	t.Parallel()
	// This fixture sets no server.web_base_url at all.
	s, _, _ := storeModeFixture(t, nil)
	resp := do(t, s, http.MethodGet, "/v1/config", adminToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d: %s", resp.StatusCode, bodyText(t, resp))
	}
	var store struct {
		Server struct {
			WebBaseURL string `json:"web_base_url"`
		} `json:"server"`
		RestartEntries []string `json:"restart_entries"`
	}
	decode(t, resp, &store)
	if store.Server.WebBaseURL != "" {
		t.Fatalf("web_base_url=%q, want it unset in this fixture", store.Server.WebBaseURL)
	}
	if !slices.Contains(store.RestartEntries, "server.web_base_url") {
		t.Fatalf("restart_entries=%v, want the unset server.web_base_url", store.RestartEntries)
	}
	// A hot field of the same section is not part of the class.
	if slices.Contains(store.RestartEntries, "server.max_job_timeout_sec") {
		t.Fatalf("a hot entry is listed as restart-class: %v", store.RestartEntries)
	}

	yamlText, _, _ := configWriteFixture(t)
	fileSrv, _, _ := newConfigWriteTestServer(t, yamlText, agent.NoopDetector{})
	resp = do(t, fileSrv, http.MethodGet, "/v1/config", adminToken, nil)
	var file struct {
		RestartEntries []string `json:"restart_entries"`
	}
	decode(t, resp, &file)
	if len(file.RestartEntries) != 0 {
		t.Fatalf("restart_entries=%v, want none in file mode", file.RestartEntries)
	}
}

// The dry run answers what the save answers for a restart-class server field: store mode
// accepts it (the write is staged until the next restart), file mode refuses it. Before the
// fix the dry run classified with the plain (non-staging) rules and answered "field not
// editable" in store mode, disagreeing with PUT /v1/config/server.
func TestConfigValidateStagesRestartFieldInStoreMode(t *testing.T) {
	t.Parallel()
	s, _, _ := storeModeFixture(t, nil)
	resp := do(t, s, http.MethodPost, "/v1/config/validate", adminToken, map[string]any{
		"section": "server",
		"value":   map[string]any{"web_base_url": "https://new.example"},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d: %s", resp.StatusCode, bodyText(t, resp))
	}
	var res configValidateResult
	decode(t, resp, &res)
	if !res.OK || !slices.Contains(res.Applied, "web_base_url") {
		t.Fatalf("res=%+v, want ok with web_base_url applied", res)
	}
}

func TestConfigValidateRefusesRestartFieldInFileMode(t *testing.T) {
	t.Parallel()
	yamlText, _, _ := configWriteFixture(t)
	s, _, _ := newConfigWriteTestServer(t, yamlText, agent.NoopDetector{})
	resp := do(t, s, http.MethodPost, "/v1/config/validate", adminToken, map[string]any{
		"section": "server",
		"value":   map[string]any{"web_base_url": "https://new.example"},
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status=%d, want 400: %s", resp.StatusCode, bodyText(t, resp))
	}
	var res configValidateResult
	decode(t, resp, &res)
	if res.OK || !strings.Contains(res.Detail, "field not editable") {
		t.Fatalf("res=%+v, want the field-not-editable refusal", res)
	}
}

// TestConfigValidateRefusesExecFieldInStoreMode: session_messaging is a restart-class entry
// the dry run stages, but its messenger_command is a high-risk field only the exec write
// path may change. The save refuses it, so the dry run must not report OK for it.
func TestConfigValidateRefusesExecFieldInStoreMode(t *testing.T) {
	t.Parallel()
	s, _, _ := storeModeFixture(t, nil)
	resp := do(t, s, http.MethodPost, "/v1/config/validate", adminToken, map[string]any{
		"section": "server",
		"value":   map[string]any{"session_messaging": map[string]any{"messenger_command": "run-messenger"}},
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status=%d, want 400: %s", resp.StatusCode, bodyText(t, resp))
	}
	var res configValidateResult
	decode(t, resp, &res)
	if res.OK || !strings.Contains(res.Detail, "config.exec.write") {
		t.Fatalf("res=%+v, want the exec-field refusal", res)
	}
}
