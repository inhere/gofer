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

	"github.com/inhere/gofer/internal/stage"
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

// verifyCmdGitRun runs git in dir without the surrounding checkout's GIT_* environment.
func verifyCmdGitRun(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Dir = dir
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "GIT_") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// A workspace project (outer repository, untracked nested repository): the built-in verify
// template checks the commit out in the nested repository, which the flow records or the
// commit's location tells; a repo that leaves the project root is refused.
func TestSubmitVerifyTemplateChecksOutNestedRepo(t *testing.T) {
	projectDir := t.TempDir()
	verifyCmdGit(t, projectDir)
	inner := filepath.Join(projectDir, "inner", "proj")
	if err := os.MkdirAll(inner, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(inner, "inner-only.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	verifyCmdGitRun(t, inner, "init", "-q", "-b", "main")
	verifyCmdGitRun(t, inner, "add", "-A")
	verifyCmdGitRun(t, inner, "commit", "-q", "-m", "inner")
	innerSHA := verifyCmdGitRun(t, inner, "rev-parse", "HEAD")
	t.Setenv("GOFER_CONFIG_DIR", t.TempDir())
	yamlText := templateFixtureYAML(t, projectDir, t.TempDir()) + `    stage:
      verify_cmd: test -f inner-only.txt
`
	s, _, _ := newConfigWriteTestServer(t, yamlText, fixedDetector{})

	post := func(vars map[string]string) (int, string) {
		resp := do(t, s, http.MethodPost, "/v1/workflows", adminToken,
			map[string]any{"template": "verify", "project": "seed", "vars": vars})
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return resp.StatusCode, string(b)
	}
	exported := func(body string) string {
		var wf runsWorkflowSummary
		if err := json.Unmarshal([]byte(body), &wf); err != nil {
			t.Fatal(err)
		}
		waitWorkflowStatusToken(t, s, wf.ID, "done", adminToken)
		resp := do(t, s, http.MethodGet, "/v1/workflows/"+wf.ID+"/export", adminToken, nil)
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return string(b)
	}

	// No flow and no repo given: the nested repository that holds the commit is the one.
	code, body := post(map[string]string{"commit": innerSHA})
	if code != http.StatusOK {
		t.Fatalf("commit of a nested repository: %d %s", code, body)
	}
	if out := exported(body); !strings.Contains(out, "inner/proj") || !strings.Contains(out, "inner-only.txt") {
		t.Fatalf("the run was not made in the nested repository: %s", out)
	}

	// An explicit repo is used as given.
	if code, body = post(map[string]string{"commit": innerSHA, "repo": "inner/proj"}); code != http.StatusOK {
		t.Fatalf("explicit repo: %d %s", code, body)
	}

	// A flow of the project that recorded a repository decides it.
	svc := s.stages()
	if _, err := svc.Start(stage.StartInput{Issue: "gofer-1", Template: stage.TemplateSmall, ProjectKey: "seed", Title: "t", By: "human:a", Repo: "inner/proj"}); err != nil {
		t.Fatal(err)
	}
	if code, body = post(map[string]string{"commit": innerSHA}); code != http.StatusOK || !strings.Contains(exported(body), "inner/proj") {
		t.Fatalf("flow repo: %d %s", code, body)
	}

	// Leaving the project root is refused.
	for _, repo := range []string{"../x", "/etc", "inner/../../x"} {
		if code, body = post(map[string]string{"commit": "HEAD", "repo": repo}); code != http.StatusBadRequest {
			t.Fatalf("repo %q: %d %s", repo, code, body)
		}
	}
}

// A single-repository project is untouched: no repo is added to the run.
func TestSubmitVerifyTemplateSingleRepoUnchanged(t *testing.T) {
	projectDir := t.TempDir()
	verifyCmdGit(t, projectDir)
	t.Setenv("GOFER_CONFIG_DIR", t.TempDir())
	yamlText := templateFixtureYAML(t, projectDir, t.TempDir()) + `    stage:
      verify_cmd: make check
`
	s, _, _ := newConfigWriteTestServer(t, yamlText, fixedDetector{})
	resp := do(t, s, http.MethodPost, "/v1/workflows", adminToken,
		map[string]any{"template": "verify", "project": "seed", "vars": map[string]string{"commit": "HEAD"}})
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%d %s", resp.StatusCode, b)
	}
	var wf runsWorkflowSummary
	if err := json.Unmarshal(b, &wf); err != nil {
		t.Fatal(err)
	}
	resp = do(t, s, http.MethodGet, "/v1/workflows/"+wf.ID+"/export", adminToken, nil)
	out, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if strings.Contains(string(out), `"cwd"`) && !strings.Contains(string(out), `"cwd": ""`) {
		t.Fatalf("a single-repository run gained a cwd: %s", out)
	}
}

// Without projects.<key>.stage.verify_cmd, the verify template's default is the repository's
// own .gofer/stage.yaml as committed on HEAD; an edit that is not committed is not read.
func TestSubmitVerifyTemplateDefaultsToRepoDeclaredCmd(t *testing.T) {
	projectDir, declDir := t.TempDir(), t.TempDir()
	verifyCmdGit(t, projectDir)
	if err := os.MkdirAll(filepath.Join(declDir, ".gofer"), 0o755); err != nil {
		t.Fatal(err)
	}
	declFile := filepath.Join(declDir, ".gofer", "stage.yaml")
	if err := os.WriteFile(declFile, []byte("verify_cmd: make repo-check\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	verifyCmdGit(t, declDir)
	if err := os.WriteFile(declFile, []byte("verify_cmd: true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOFER_CONFIG_DIR", t.TempDir())
	yamlText := templateFixtureYAML(t, projectDir, t.TempDir()) + fmt.Sprintf(`  decl:
    host_path: %s
    allowed_agents:
      - exec
    allowed_runners:
      - local
    allow_exec: true
`, filepath.ToSlash(declDir))
	s, _, _ := newConfigWriteTestServer(t, yamlText, fixedDetector{})

	resp := do(t, s, http.MethodPost, "/v1/workflows", adminToken,
		map[string]any{"template": "verify", "project": "decl", "vars": map[string]string{"commit": "HEAD"}})
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("no cmd, declared in the repository: %d %s", resp.StatusCode, b)
	}
	var wf runsWorkflowSummary
	if err := json.Unmarshal(b, &wf); err != nil {
		t.Fatal(err)
	}
	resp = do(t, s, http.MethodGet, "/v1/workflows/"+wf.ID+"/export", adminToken, nil)
	exported, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(exported), "make repo-check") || strings.Contains(string(exported), "verify_cmd: true") {
		t.Fatalf("the run did not use the committed declaration: %s", exported)
	}
}
