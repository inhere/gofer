package httpapi

import (
	"net/http"
	"strings"
	"testing"

	"github.com/inhere/gofer/internal/agent"
	"github.com/inhere/gofer/internal/jobstore"
)

// The `env` write convention (config-into-db T8): the read view publishes `env_keys` and
// never a value, so a PUT patches the map — a key the body does not name keeps its value,
// `null` deletes it, a string sets it. These tests pin what such a save does to the keys
// the form could not echo, and that the read path still never returns a value.

// Store mode: a changed key leaves the others alone, a null deletes one, and the view
// keeps answering key names only.
func TestAgentPutEnvPatchesStoredEntry(t *testing.T) {
	t.Parallel()
	s, st, _ := storeModeFixture(t, map[string]string{
		"agents.ext": "type: cli-agent\ncommand: ext\nargs: [\"{{prompt}}\"]\nenv:\n  KEEP: sekrit-keep\n  CHANGE: sekrit-old\n",
	})
	put := func(env map[string]any) {
		t.Helper()
		resp := do(t, s, http.MethodPut, "/v1/config/agents/ext", adminToken, map[string]any{
			"type": "cli-agent", "command": "ext", "args": []string{"{{prompt}}"}, "env": env,
		})
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("PUT env=%v status=%d: %s", env, resp.StatusCode, bodyText(t, resp))
		}
	}
	stored := func() string {
		t.Helper()
		row, ok, err := st.GetConfigEntry("agents.ext")
		if err != nil || !ok {
			t.Fatalf("row ok=%v err=%v", ok, err)
		}
		return row.ValueYAML
	}

	// One key changes: the other keeps its value (a wholesale replace would have wiped it).
	put(map[string]any{"CHANGE": "sekrit-new"})
	if text := stored(); !strings.Contains(text, "sekrit-keep") || !strings.Contains(text, "sekrit-new") || strings.Contains(text, "sekrit-old") {
		t.Fatalf("env after a one-key patch:\n%s", text)
	}
	// null deletes exactly that key.
	put(map[string]any{"KEEP": nil})
	if text := stored(); strings.Contains(text, "sekrit-keep") || !strings.Contains(text, "sekrit-new") {
		t.Fatalf("env after deleting KEEP:\n%s", text)
	}
	// The read view lists the surviving key and never its value.
	resp := do(t, s, http.MethodGet, "/v1/config", adminToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/config status=%d", resp.StatusCode)
	}
	text := bodyText(t, resp)
	if !strings.Contains(text, `"CHANGE"`) {
		t.Fatalf("env_keys lost CHANGE: %s", text)
	}
	if strings.Contains(text, "sekrit-new") {
		t.Fatal("GET /v1/config returned an env VALUE")
	}
}

// File mode: the same patch rule, written to the file, and an agent PUT that carries no
// env at all leaves the configured variables alone.
func TestAgentPutEnvPatchesFileEntry(t *testing.T) {
	t.Parallel()
	yamlText, _, _ := configWriteFixture(t)
	s, cr, cfgPath := newConfigWriteTestServer(t, yamlText, agent.NoopDetector{})
	body := func(env map[string]any) map[string]any {
		out := map[string]any{
			"type": "cli-agent", "command": "mytool", "args": []string{"run", "{{prompt}}"},
		}
		if env != nil {
			out["env"] = env
		}
		return out
	}
	resp := do(t, s, http.MethodPut, "/v1/config/agents/mytool", adminToken, body(map[string]any{"NEW_KEY": "sekrit-new"}))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT status=%d: %s", resp.StatusCode, bodyText(t, resp))
	}
	if got := cr.Config().Agents["mytool"].Env["NEW_KEY"]; got != "sekrit-new" {
		t.Fatalf("env=%v, want NEW_KEY set", cr.Config().Agents["mytool"].Env)
	}
	if disk := string(readFile(t, cfgPath)); !strings.Contains(disk, "sekrit-new") {
		t.Fatalf("env not persisted:\n%s", disk)
	}
	// No env member: the configured variable stays (the form only sends what it changed).
	resp = do(t, s, http.MethodPut, "/v1/config/agents/mytool", adminToken, body(nil))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT without env status=%d: %s", resp.StatusCode, bodyText(t, resp))
	}
	if got := cr.Config().Agents["mytool"].Env["NEW_KEY"]; got != "sekrit-new" {
		t.Fatalf("env=%v, want NEW_KEY to survive a body that omitted env", cr.Config().Agents["mytool"].Env)
	}
	// A non-string value is refused with the field named.
	resp = do(t, s, http.MethodPut, "/v1/config/agents/mytool", adminToken, body(map[string]any{"NEW_KEY": 1}))
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("PUT a numeric env value status=%d, want 400", resp.StatusCode)
	}
}

// Roles follow the same convention: an absent env member keeps the preset's variables, a
// null deletes one and a string sets one.
func TestRolePutEnvPatchesPreset(t *testing.T) {
	t.Parallel()
	s, st, _ := storeModeFixture(t, map[string]string{
		"roles.reviewer": "agent: mytool\nenv:\n  KEEP: sekrit-keep\n  DROP: sekrit-drop\n",
	})
	resp := do(t, s, http.MethodPut, "/v1/config/roles/reviewer", adminToken, map[string]any{
		"agent": "mytool", "env": map[string]any{"DROP": nil, "ADD": "sekrit-add"},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT role status=%d: %s", resp.StatusCode, bodyText(t, resp))
	}
	text := storedRoleText(t, st, "roles.reviewer")
	if !strings.Contains(text, "sekrit-keep") || !strings.Contains(text, "sekrit-add") || strings.Contains(text, "sekrit-drop") {
		t.Fatalf("role env after the patch:\n%s", text)
	}
	// A body without env keeps every variable.
	resp = do(t, s, http.MethodPut, "/v1/config/roles/reviewer", adminToken, map[string]any{"agent": "mytool"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT role without env status=%d: %s", resp.StatusCode, bodyText(t, resp))
	}
	if text := storedRoleText(t, st, "roles.reviewer"); !strings.Contains(text, "sekrit-keep") || !strings.Contains(text, "sekrit-add") {
		t.Fatalf("role env after a body without env:\n%s", text)
	}
}

// storedRoleText is the YAML text of a stored role entry.
func storedRoleText(t *testing.T, st *jobstore.Store, path string) string {
	t.Helper()
	row, ok, err := st.GetConfigEntry(path)
	if err != nil || !ok {
		t.Fatalf("row %q ok=%v err=%v", path, ok, err)
	}
	return row.ValueYAML
}
