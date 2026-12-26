package httpapi

import (
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/stage/note"
)

// hintGit runs git in dir with a fixed identity and no user configuration.
func hintGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
}

// hintDoc commits one design doc that names issue in its header.
func hintDoc(t *testing.T, repo, rel, issue string) {
	t.Helper()
	p := filepath.Join(repo, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("# "+issue+"\n> issue: "+issue+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	hintGit(t, repo, "add", "-A")
	hintGit(t, repo, "commit", "-q", "-m", rel)
}

// newHintServer is a server whose project "self" runs in the git work tree repo.
func newHintServer(t *testing.T) (*Server, string) {
	t.Helper()
	repo := t.TempDir()
	hintGit(t, repo, "init", "-q", "-b", "main")
	s := newTestServerCfgWith(t, config.ServerConfig{Token: testToken}, func(cfg *config.Config) {
		cfg.Projects["self"] = config.ProjectConfig{HostPath: repo, AllowedAgents: []string{"exec"}, AllowedRunners: []string{"local"}, AllowExec: true}
	})
	return s, repo
}

// registerAndStage registers a session and returns the stage object of the answer.
func registerAndStage(t *testing.T, s *Server, sid, cwd, project string) *stagenote.Brief {
	t.Helper()
	resp := do(t, s, http.MethodPost, "/v1/sessions", testToken, map[string]any{
		"session_id": sid, "agent": "claude", "cwd": cwd, "runner": "local", "event": "SessionStart", "project_key": project,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("register %s = %d", sid, resp.StatusCode)
	}
	var v sessionStageBody
	decode(t, resp, &v)
	return v.Stage
}

func heartbeatStage(t *testing.T, s *Server, sid, title string) *stagenote.Brief {
	t.Helper()
	b, _ := sessionStageOf(t, s, http.MethodPost, "/v1/sessions/"+sid+"/heartbeat", map[string]any{"event": "UserPromptSubmit", "title": title})
	return b
}

// TestSessionTurnCarriesTheDocHintOnce: the answer a hook reads (registration, then the per-turn
// heartbeat) carries the hint about a committed design doc whose issue has no flow — once per
// issue.
func TestSessionTurnCarriesTheDocHintOnce(t *testing.T) {
	t.Parallel()
	s, repo := newHintServer(t)
	hintDoc(t, repo, "docs/design/2026-01-01-x-design.md", "gofer-941")

	b := registerAndStage(t, s, "sess-hint-aaaa", repo, "self")
	if b == nil || !b.Enabled || b.InFlow() || b.DocHint == nil ||
		b.DocHint.Issue != "gofer-941" || b.DocHint.Doc != "docs/design/2026-01-01-x-design.md" {
		t.Fatalf("registration brief = %+v", b)
	}
	if again := heartbeatStage(t, s, "sess-hint-aaaa", "go"); again == nil || !again.Enabled || again.DocHint != nil {
		t.Fatalf("the hint must be given once: %+v", again)
	}
}

// TestSessionReadNeverCarriesTheDocHint: GET /v1/sessions/{sid} is what the web reads; it stays
// free of the hint (and of git) and never uses the session's chance up.
func TestSessionReadNeverCarriesTheDocHint(t *testing.T) {
	t.Parallel()
	s, repo := newHintServer(t)
	hintDoc(t, repo, "docs/design/a.md", "gofer-941")
	hintDoc(t, repo, "docs/design/b.md", "gofer-942")
	if b := registerAndStage(t, s, "sess-hint-bbbb", repo, "self"); b == nil || b.DocHint == nil {
		t.Fatalf("registration brief = %+v", b)
	}
	for i := 0; i < 2; i++ {
		if b, _ := sessionStageOf(t, s, http.MethodGet, "/v1/sessions/sess-hint-bbbb", nil); b == nil || b.DocHint != nil {
			t.Fatalf("a session read must not carry the hint (round %d): %+v", i, b)
		}
	}
	// …and the hook's own answer still gets the other document's hint.
	if b := heartbeatStage(t, s, "sess-hint-bbbb", "go"); b == nil || b.DocHint == nil {
		t.Fatalf("turn brief after a read = %+v", b)
	}
}

// TestSessionTurnHintSkipsAFlowedIssue: once the issue has a flow, the hint is gone.
func TestSessionTurnHintSkipsAFlowedIssue(t *testing.T) {
	t.Parallel()
	s, repo := newHintServer(t)
	hintDoc(t, repo, "docs/design/x.md", "gofer-941")
	registerSessionInProject(t, s, "sess-hint-cccc", repo, "self")
	if resp := stageDo(t, s, http.MethodPost, "/v1/work-items/stage", testToken,
		map[string]any{"issue": "gofer-941", "template": "small", "project": "self"}, map[string]string{sessionHeader: "sess-hint-cccc"}); resp.StatusCode != http.StatusCreated {
		t.Fatalf("start = %d", resp.StatusCode)
	}
	if b := heartbeatStage(t, s, "sess-hint-cccc", "go"); b == nil || b.DocHint != nil || !b.InFlow() {
		t.Fatalf("the issue has a flow: %+v", b)
	}
}
