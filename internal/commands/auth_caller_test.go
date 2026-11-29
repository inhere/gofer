package commands

// `gofer auth caller` 的命令层测试（配置入库 P1，计划 T7）：
//
//   - the ceiling rule is checked locally too: a caller with neither a `--ceiling-*` block nor
//     `--no-ceiling` is refused here with the flags in the message (the server refuses it as a
//     400 as well), and the request really goes through `app.Run` (GR110);
//   - the token is printed once and the caller's ceiling reaches the request body;
//   - `repair` refuses to run without `--offline` and never creates a database.

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inhere/gofer/internal/dblock"
	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/jobstore"
)

// callerStubServer serves the caller routes: it records every request and answers a fixed
// caller change, so the printed output is what a real server's answer produces.
type callerStubServer struct {
	requests []callerStubRequest
	body     map[string]any
}

// isolateCallerFlags restores the package-level caller option struct between cases: gcli binds
// straight into it, so a flag one case passes is still there for the next one (G053).
func isolateCallerFlags(t *testing.T) {
	t.Helper()
	resetFlagGlobals()
	t.Cleanup(resetFlagGlobals)
}

type callerStubRequest struct {
	method, path, body string
}

func (s *callerStubServer) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		s.requests = append(s.requests, callerStubRequest{method: r.Method, path: r.URL.Path, body: string(raw)})
		w.WriteHeader(http.StatusCreated)
		body := s.body
		if body == nil {
			body = map[string]any{
				"caller": map[string]any{"id": "ci", "source": "db", "state": "active", "token_set": true, "token_hint": "gct_…abcd"},
				"token":  "gct_minted-token",
			}
		}
		_ = json.NewEncoder(w).Encode(body)
	})
}

// TestAuthCallerAddThroughAppRunIsRefusedWithoutACeiling (GR110): the real gcli app is driven, so
// the flag binding, the local rule and the exit code are the ones a user gets. No server is
// contacted: the command refuses before it builds a request.
func TestAuthCallerAddThroughAppRunIsRefusedWithoutACeiling(t *testing.T) {
	isolateCallerFlags(t)
	var code int
	out := captureOutput(t, func() {
		code = NewApp("test").Run([]string{"auth", "caller", "add", "ci", "--server", "http://127.0.0.1:1"})
	})
	if code == 0 {
		t.Fatalf("add without a ceiling must fail, out=%s", out)
	}
	if !strings.Contains(out, "--no-ceiling") || !strings.Contains(out, "--ceiling-project") {
		t.Fatalf("the refusal must name both ways: %s", out)
	}
}

// TestAuthCallerAddSendsTheCeilingAndPrintsTheTokenOnce: the --ceiling-* flags become the
// request body's ceiling block, the omission of --ceiling-runner stays visible in it (the server
// then refuses the machine runner), and the token is printed with the one-time warning.
func TestAuthCallerAddSendsTheCeilingAndPrintsTheTokenOnce(t *testing.T) {
	isolateAgentSessionEnv(t)
	isolateCallerFlags(t)
	stub := &callerStubServer{}
	srv := httptest.NewServer(stub.handler())
	t.Cleanup(srv.Close)

	var code int
	out := captureOutput(t, func() {
		code = NewApp("test").Run([]string{
			"auth", "caller", "add", "ci",
			"--server", srv.URL, "--token", "tok-root",
			"--name", "CI runner",
			"--ceiling-project", "p1", "--ceiling-project", "p2",
			"--ceiling-allow-exec",
		})
	})
	if code != 0 {
		t.Fatalf("add exit code=%d, out=%s", code, out)
	}
	if len(stub.requests) != 1 {
		t.Fatalf("requests = %+v, want one", stub.requests)
	}
	req := stub.requests[0]
	if req.method != http.MethodPost || req.path != "/v1/callers" {
		t.Fatalf("request = %s %s, want POST /v1/callers", req.method, req.path)
	}
	var body struct {
		ID      string `json:"id"`
		Name    string `json:"name"`
		Ceiling struct {
			Projects  []string `json:"projects"`
			Runners   []string `json:"runners"`
			AllowExec *bool    `json:"allow_exec"`
		} `json:"ceiling"`
		NoCeiling bool `json:"no_ceiling"`
	}
	if err := json.Unmarshal([]byte(req.body), &body); err != nil {
		t.Fatalf("decode the request body %q: %v", req.body, err)
	}
	if body.ID != "ci" || body.Name != "CI runner" {
		t.Fatalf("body id/name = %q/%q", body.ID, body.Name)
	}
	if len(body.Ceiling.Projects) != 2 || body.Ceiling.Projects[1] != "p2" {
		t.Fatalf("ceiling projects = %v, want p1 and p2", body.Ceiling.Projects)
	}
	if len(body.Ceiling.Runners) != 0 {
		t.Fatalf("ceiling runners = %v, want none (the machine runner is then refused)", body.Ceiling.Runners)
	}
	if body.Ceiling.AllowExec == nil || !*body.Ceiling.AllowExec {
		t.Fatalf("ceiling allow_exec = %v, want true", body.Ceiling.AllowExec)
	}
	if body.NoCeiling {
		t.Fatal("no_ceiling must not be sent when a ceiling block is given")
	}
	if !strings.Contains(out, "gct_minted-token") {
		t.Fatalf("the token must be printed: %s", out)
	}
	if !strings.Contains(out, "only time the token is shown") {
		t.Fatalf("the one-time note must be printed: %s", out)
	}
}

// TestAuthCallerNoCeilingSendsTheFlag: `--no-ceiling` is the other form, and it must not be
// dropped on the way out.
func TestAuthCallerNoCeilingSendsTheFlag(t *testing.T) {
	isolateAgentSessionEnv(t)
	isolateCallerFlags(t)
	stub := &callerStubServer{}
	srv := httptest.NewServer(stub.handler())
	t.Cleanup(srv.Close)

	var code int
	out := captureOutput(t, func() {
		code = NewApp("test").Run([]string{
			"auth", "caller", "add", "bot", "--server", srv.URL, "--token", "tok-root", "--no-ceiling",
		})
	})
	if code != 0 {
		t.Fatalf("add exit code=%d, out=%s", code, out)
	}
	if len(stub.requests) != 1 || !strings.Contains(stub.requests[0].body, `"no_ceiling":true`) {
		t.Fatalf("the request must carry no_ceiling: %+v", stub.requests)
	}
}

// TestAuthCallerFileWriteNotesCommentLoss (D12): a ceiling or limits written for a caller declared
// in the configuration file lose that file's `server:` block comments, so the CLI says so; a stored
// caller's write never touches the file and must stay silent. Every case runs through app.Run, so
// the flag binding, the request and the printing are the ones a user gets (GR110).
func TestAuthCallerFileWriteNotesCommentLoss(t *testing.T) {
	note := i18n.T(i18n.EN, "cli.auth.caller.file_write_note")
	if !strings.Contains(note, "comments") {
		t.Fatalf("the en note must name the lost comments: %q", note)
	}
	commands := []struct {
		name string
		args []string
		path string
	}{
		{"set-ceiling", []string{"--ceiling-project", "p1"}, "/v1/callers/ci/ceiling"},
		{"set-limits", []string{"--rate-limit", "2"}, "/v1/callers/ci/limits"},
	}
	for _, cmd := range commands {
		for _, tc := range []struct {
			source string
			want   bool
		}{
			{"file", true},
			{"db", false},
		} {
			t.Run(cmd.name+"/"+tc.source, func(t *testing.T) {
				isolateAgentSessionEnv(t)
				isolateCallerFlags(t)
				t.Setenv(i18n.EnvLanguageVar, string(i18n.EN))
				stub := &callerStubServer{body: map[string]any{
					"caller": map[string]any{"id": "ci", "source": tc.source, "state": "active"},
				}}
				srv := httptest.NewServer(stub.handler())
				t.Cleanup(srv.Close)

				argv := append([]string{"auth", "caller", cmd.name, "ci", "--server", srv.URL, "--token", "tok-root"}, cmd.args...)
				var code int
				out := captureOutput(t, func() {
					code = NewApp("test").Run(argv)
				})
				if code != 0 {
					t.Fatalf("%s exit code=%d, out=%s", cmd.name, code, out)
				}
				if len(stub.requests) != 1 || stub.requests[0].path != cmd.path {
					t.Fatalf("requests = %+v, want one to %s", stub.requests, cmd.path)
				}
				if got := strings.Contains(out, note); got != tc.want {
					t.Fatalf("source %s: note printed=%v, want %v; out=%s", tc.source, got, tc.want, out)
				}
			})
		}
	}
}

// TestAuthCallerListPrintsExpiredState (gofer-dfqx): `auth caller ls` prints the state the
// server derived — an expired token is not `active` — and never re-derives it locally.
func TestAuthCallerListPrintsExpiredState(t *testing.T) {
	isolateAgentSessionEnv(t)
	isolateCallerFlags(t)
	t.Setenv(i18n.EnvLanguageVar, string(i18n.EN))
	stub := &callerStubServer{body: map[string]any{"callers": []any{map[string]any{
		"id": "old", "source": "db", "state": "expired", "token_set": true, "expires_at": 1700000000,
	}}}}
	srv := httptest.NewServer(stub.handler())
	t.Cleanup(srv.Close)

	var code int
	out := captureOutput(t, func() {
		code = NewApp("test").Run([]string{"auth", "caller", "ls", "--server", srv.URL, "--token", "tok-root"})
	})
	if code != 0 {
		t.Fatalf("caller ls exit code=%d, out=%s", code, out)
	}
	if !strings.Contains(out, "expired") || strings.Contains(out, " active ") {
		t.Fatalf("the list must show the server's expired state, out=%s", out)
	}
}

// TestAuthCallerListShowsDashWithoutAName: a caller nobody named shows `-` in the NAME
// column instead of its token hint, which reads like a name at a glance (gofer-3ey2).
func TestAuthCallerListShowsDashWithoutAName(t *testing.T) {
	isolateAgentSessionEnv(t)
	isolateCallerFlags(t)
	t.Setenv(i18n.EnvLanguageVar, string(i18n.EN))
	stub := &callerStubServer{body: map[string]any{"callers": []any{
		map[string]any{"id": "anon", "source": "db", "state": "active", "token_set": true, "token_hint": "gct_...abcd"},
		map[string]any{"id": "named", "name": "CI runner", "source": "db", "state": "active", "token_set": true, "token_hint": "gct_...wxyz"},
	}}}
	srv := httptest.NewServer(stub.handler())
	t.Cleanup(srv.Close)

	var code int
	out := captureOutput(t, func() {
		code = NewApp("test").Run([]string{"auth", "caller", "ls", "--server", srv.URL, "--token", "tok-root"})
	})
	if code != 0 {
		t.Fatalf("caller ls exit code=%d, out=%s", code, out)
	}
	if strings.Contains(out, "gct_...abcd") {
		t.Fatalf("the NAME column must not fall back to the token hint, out=%s", out)
	}
	if !strings.Contains(out, "CI runner") {
		t.Fatalf("a named caller still shows its name, out=%s", out)
	}
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "anon") && !strings.Contains(line, "-") {
			t.Fatalf("the nameless row must show `-`, line=%q", line)
		}
	}
}

// TestAuthCallerRepairNeedsOffline: the repair is the one caller command that does not go
// through the server, so the flag that says so is required.
func TestAuthCallerRepairNeedsOffline(t *testing.T) {
	isolateAgentSessionEnv(t)
	isolateCallerFlags(t)
	var code int
	out := captureOutput(t, func() {
		code = NewApp("test").Run([]string{"auth", "caller", "repair", "ci"})
	})
	if code == 0 || !strings.Contains(out, "--offline") {
		t.Fatalf("repair without --offline: code=%d, out=%s", code, out)
	}
}

// TestAuthCallerRepairDoesNotCreateADatabase: pointing it at a config whose database does not
// exist must fail without creating the file (D5).
func TestAuthCallerRepairDoesNotCreateADatabase(t *testing.T) {
	isolateCallerFlags(t)
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	dbPath := filepath.ToSlash(filepath.Join(dir, "missing.db"))
	text := "storage:\n  root: " + filepath.ToSlash(dir) + "\n  db_path: " + dbPath + "\n"
	if err := os.WriteFile(cfgPath, []byte(text), 0o600); err != nil {
		t.Fatalf("write the config: %v", err)
	}
	var code int
	out := captureOutput(t, func() {
		code = NewApp("test").Run([]string{"auth", "caller", "repair", "ci", "--offline", "-c", cfgPath})
	})
	if code == 0 {
		t.Fatalf("repair against a missing database must fail, out=%s", out)
	}
	if !strings.Contains(out, "missing.db") {
		t.Fatalf("the error must name the database path: %s", out)
	}
	if _, err := os.Stat(dbPath); err == nil {
		t.Fatal("repair must not create the database")
	}
}

// TestAuthCallerRepairTakesTheDatabaseLock: a held database lock (a running server) stops the
// repair, --force included.
func TestAuthCallerRepairTakesTheDatabaseLock(t *testing.T) {
	isolateCallerFlags(t)
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	dbPath := filepath.Join(dir, "held.db")
	text := "storage:\n  db_path: '" + dbPath + "'\n"
	if err := os.WriteFile(cfgPath, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := jobstore.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	_ = st.Close()
	lock, err := dblock.TryAcquire(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()
	var code int
	out := captureOutput(t, func() {
		code = NewApp("test").Run([]string{"auth", "caller", "repair", "ci", "--offline", "--force", "-c", cfgPath})
	})
	if code == 0 || !strings.Contains(out, "using this database") {
		t.Fatalf("code=%d out=%s", code, out)
	}
}

// TestAuthCallerExpiresFlagReachesTheRequest: `add --expires 90d` sends expires in the body,
// `rotate` without the flag sends no body (the server keeps the expiry), `rotate --expires
// never` sends it, and the answer's expiry is printed.
func TestAuthCallerExpiresFlagReachesTheRequest(t *testing.T) {
	isolateAgentSessionEnv(t)
	isolateCallerFlags(t)
	stub := &callerStubServer{body: map[string]any{
		"caller": map[string]any{"id": "ci", "source": "db", "state": "active", "token_set": true, "token_hint": "gct_…abcd", "expires_at": 1790000000},
		"token":  "gct_minted-token",
	}}
	srv := httptest.NewServer(stub.handler())
	t.Cleanup(srv.Close)
	run := func(args ...string) string {
		t.Helper()
		resetFlagGlobals()
		var code int
		out := captureOutput(t, func() {
			code = NewApp("test").Run(append(args, "--server", srv.URL, "--token", "tok-root"))
		})
		if code != 0 {
			t.Fatalf("%v: exit code=%d, out=%s", args, code, out)
		}
		return out
	}
	out := run("auth", "caller", "add", "ci", "--no-ceiling", "--expires", "90d")
	if len(stub.requests) != 1 || !strings.Contains(stub.requests[0].body, `"expires":"90d"`) {
		t.Fatalf("add body: %+v", stub.requests)
	}
	if !strings.Contains(out, "expires:") {
		t.Errorf("the add output does not show the expiry:\n%s", out)
	}
	run("auth", "caller", "rotate", "ci")
	if got := stub.requests[1]; got.path != "/v1/callers/ci/rotate" || strings.Contains(got.body, "expires") {
		t.Fatalf("rotate without --expires must not send one: %+v", got)
	}
	run("auth", "caller", "rotate", "ci", "--expires", "never")
	if got := stub.requests[2]; !strings.Contains(got.body, `"expires":"never"`) {
		t.Fatalf("rotate --expires never: %+v", got)
	}
}
