package httpapi

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// verifyCmdGit makes dir a git repository with one commit (the built-in verify template
// resolves its commit at submit).
func verifyCmdGit(t *testing.T, dir string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"add", "-A"}, {"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false", "commit", "-q", "-m", "c"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		for _, kv := range os.Environ() {
			if !strings.HasPrefix(kv, "GIT_") {
				cmd.Env = append(cmd.Env, kv)
			}
		}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
}

// `wf run --template verify` without a cmd uses projects.<key>.stage.verify_cmd; a project
// without one is told how to configure it; a cmd the caller gives still runs.
func TestSubmitVerifyTemplateDefaultsToProjectVerifyCmd(t *testing.T) {
	projectDir, bareDir := t.TempDir(), t.TempDir()
	verifyCmdGit(t, projectDir)
	verifyCmdGit(t, bareDir)
	configDir := t.TempDir()
	t.Setenv("GOFER_CONFIG_DIR", configDir)
	yamlText := templateFixtureYAML(t, projectDir, t.TempDir()) + fmt.Sprintf(`    stage:
      verify_cmd: make check
  bare:
    host_path: %s
    allowed_agents:
      - exec
    allowed_runners:
      - local
    allow_exec: true
`, filepath.ToSlash(bareDir))
	s, _, _ := newConfigWriteTestServer(t, yamlText, fixedDetector{})

	post := func(project string, vars map[string]string) (int, string) {
		resp := do(t, s, http.MethodPost, "/v1/workflows", adminToken,
			map[string]any{"template": "verify", "project": project, "vars": vars})
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return resp.StatusCode, string(b)
	}

	code, body := post("seed", map[string]string{"commit": "HEAD"})
	if code != http.StatusOK {
		t.Fatalf("no cmd, configured: %d %s", code, body)
	}
	var wf runsWorkflowSummary
	if err := json.Unmarshal([]byte(body), &wf); err != nil {
		t.Fatal(err)
	}
	resp := do(t, s, http.MethodGet, "/v1/workflows/"+wf.ID+"/export", adminToken, nil)
	exported, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(exported), `"bash"`) || !strings.Contains(string(exported), "pipefail") || !strings.Contains(string(exported), "make check") {
		t.Fatalf("the run did not use the configured command: %s", exported)
	}

	code, body = post("bare", map[string]string{"commit": "HEAD"})
	if code != http.StatusBadRequest || !strings.Contains(body, "stage.verify_cmd") {
		t.Fatalf("no cmd, not configured: %d %s", code, body)
	}
	if code, body = post("bare", map[string]string{"commit": "HEAD", "cmd": "echo hi"}); code != http.StatusOK {
		t.Fatalf("own cmd still runs: %d %s", code, body)
	}
}
