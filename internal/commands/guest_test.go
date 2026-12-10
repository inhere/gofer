package commands

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/inhere/gofer/internal/agent"
	"github.com/inhere/gofer/internal/authz"
	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/guest"
	"github.com/inhere/gofer/internal/guest/guesttest"
	"github.com/inhere/gofer/internal/httpapi"
	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/job"
	"github.com/inhere/gofer/internal/job/workflow"
	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/project"
	"github.com/inhere/gofer/internal/runner"
	localrunner "github.com/inhere/gofer/internal/runner/local"
)

// The `guest` command group against a real server: the owner side (open, show, reply, groups,
// close) rides /v1/guest-groups*, the visitor side (join, send, wait, get, ls) rides /g/*, and the
// whole round trip goes through the real dispatcher (GR110) — the flags, the parsing, the client
// and the HTTP surface together.

const guestTokAlice = "tok-guest-alice"

var (
	guestInvitePattern = regexp.MustCompile(`https?://\S+?/g/gg-[a-z2-7]+#[A-Za-z0-9_-]+`)
	guestGroupPattern  = regexp.MustCompile(`gg-[a-z2-7]+`)
	guestFilePattern   = regexp.MustCompile(`gf-[a-z2-7]+`)
)

// guestTestServer starts a real server with the guest chat wired. The owner is root, so every
// owner-side permission holds without seeding grants; her session is the one a group binds to. scan
// is the secret scanner the domain service uses (nil = none).
func guestTestServer(t *testing.T, scan guest.SecretScanner) (serverURL, sessionID string) {
	t.Helper()
	root := t.TempDir()
	cfg := &config.Config{
		Server: config.ServerConfig{
			Callers: []config.CallerConfig{{ID: "alice", Token: guestTokAlice, CanAdmin: true}},
		},
		Storage: config.StorageConfig{Root: root},
		Projects: map[string]config.ProjectConfig{
			"p1": {HostPath: root, AllowedAgents: []string{"exec"}, AllowedRunners: []string{"local"}, AllowExec: true},
		},
	}
	projects := project.NewRegistry(cfg, "")
	agents := agent.NewRegistry(cfg)
	runners := map[string]runner.Runner{localrunner.Name: localrunner.New()}
	st, err := jobstore.Open(filepath.Join(root, "gofer.db"))
	if err != nil {
		t.Fatalf("open jobstore: %v", err)
	}
	jobs := job.NewService(cfg, projects, agents, runners, st, nil)
	eng := workflow.NewEngine(jobs)
	jobs.SetWorkflow(eng)
	if _, err := jobs.Meta().ApplyLegacyCapabilityGrants(authz.LegacyCapabilityGrants(&cfg.Server)); err != nil {
		t.Fatalf("seed grants: %v", err)
	}
	sessionID = "sess-guest-cli"
	now := time.Now().Unix()
	if _, err := jobs.Meta().UpsertAgentSession(jobstore.AgentSession{
		SessionID: sessionID, ProjectKey: "p1", CallerID: "alice", State: jobstore.SessionIdle,
		Agent: "claude", Runner: "local", Cwd: ".", StartedAt: now, LastSeenAt: now,
	}); err != nil {
		t.Fatalf("seed session: %v", err)
	}
	srv := httpapi.New(&cfg.Server, guestTokAlice, false, jobs, eng, projects, agents, nil, nil, nil, nil)
	srv.SetGuest(guest.New(guest.Config{Store: st, Mailer: &guesttest.Mailer{}, Dir: t.TempDir(), Scan: scan}),
		func() config.GuestSettings { return config.GuestSettings{Enabled: true} })
	ts := httptest.NewServer(srv.Handler())
	// Registered first, so it runs LAST: the server, then the job service, then the database.
	t.Cleanup(func() { _ = st.Close() })
	t.Cleanup(func() { _ = jobs.Drain(context.Background()) })
	t.Cleanup(ts.Close)
	return ts.URL, sessionID
}

// runGuestCLI dispatches one `guest` invocation through the real app and returns its exit code and
// printed output.
func runGuestCLI(t *testing.T, args ...string) (int, string) {
	t.Helper()
	var code int
	out := captureOutput(t, func() { code = NewApp("test").Run(args) })
	return code, out
}

// guestOwnerArgs is the connection of every owner-side call: the server address and the owner's
// token are given explicitly, so no local config is needed.
func guestOwnerArgs(serverURL string) []string {
	return []string{"--server", serverURL, "--token", guestTokAlice}
}

// TestGuestCommandsRoundTrip walks the whole feature through the command line: the owner opens a
// group, the visitor joins with the link, sends a message and a file, the owner reads it as unread
// (which marks it read), answers with an attachment, the visitor's wait receives the answer and the
// attachment download holds the owner's bytes.
func TestGuestCommandsRoundTrip(t *testing.T) {
	isolateConfigEnv(t)
	t.Setenv("GOFER_LANG", "en") // the assertions below are English
	serverURL, sessionID := guestTestServer(t, nil)
	t.Setenv(config.EnvRunMode, config.RunModeClient)
	t.Setenv(job.EnvJobToken, "")
	t.Setenv(guestStateDirEnv, t.TempDir())

	// 1. owner: open. The invite link is printed once, with the warnings and the session hint.
	code, out := runGuestCLI(t, append([]string{"guest", "open", "--session", sessionID, "--title", "design review", "--ttl", "2h"},
		guestOwnerArgs(serverURL)...)...)
	if code != 0 {
		t.Fatalf("guest open = %d\n%s", code, out)
	}
	link := guestInvitePattern.FindString(out)
	if link == "" {
		t.Fatalf("guest open printed no invite link:\n%s", out)
	}
	// The warnings are the server's (localized by the request's language), so only the address they
	// name is checked here.
	if !strings.Contains(out, "warnings:") || !strings.Contains(out, "https") {
		t.Errorf("guest open did not show the non-https warning:\n%s", out)
	}
	if !strings.Contains(out, "gofer guest show") {
		t.Errorf("guest open did not tell the bound session how to read:\n%s", out)
	}
	group := guestGroupPattern.FindString(link)
	if group == "" {
		t.Fatalf("no group id in %q", link)
	}

	// 2. visitor: join with the link, no config, no server token anywhere.
	code, out = runGuestCLI(t, "guest", "join", link, "--name", "tom")
	if code != 0 {
		t.Fatalf("guest join = %d\n%s", code, out)
	}
	if !strings.Contains(out, "tom") || !strings.Contains(out, "design review") {
		t.Errorf("guest join did not report the group:\n%s", out)
	}
	// join prints the page link with a one-time view ticket, never the member token.
	if !strings.Contains(out, link[:strings.Index(link, "#")+1]+guest.PrefixTicket) || strings.Contains(out, guest.PrefixMember) {
		t.Errorf("guest join did not print a ticketed page link (or leaked the member token):\n%s", out)
	}

	// 3. visitor: send a message with a text attachment.
	notes := filepath.Join(t.TempDir(), "notes.md")
	if err := os.WriteFile(notes, []byte("# notes from tom\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out = runGuestCLI(t, "guest", "send", "here are the notes", "--file", notes)
	if code != 0 {
		t.Fatalf("guest send = %d\n%s", code, out)
	}

	// 4. owner: read what is new for tom; reading marks it read.
	code, out = runGuestCLI(t, append([]string{"guest", "show", group + "/tom", "--unread"}, guestOwnerArgs(serverURL)...)...)
	if code != 0 {
		t.Fatalf("guest show --unread = %d\n%s", code, out)
	}
	for _, want := range []string{"here are the notes", "notes.md", "visitor tom", "marked"} {
		if !strings.Contains(out, want) {
			t.Errorf("guest show --unread is missing %q:\n%s", want, out)
		}
	}

	// 5. owner: answer with an attachment.
	answer := filepath.Join(t.TempDir(), "answer.md")
	if err := os.WriteFile(answer, []byte("# answer from the owner\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out = runGuestCLI(t, append([]string{"guest", "reply", group + "/tom", "got them", "--file", answer},
		guestOwnerArgs(serverURL)...)...)
	if code != 0 {
		t.Fatalf("guest reply = %d\n%s", code, out)
	}
	if !strings.Contains(out, "tom") {
		t.Errorf("guest reply did not name the member:\n%s", out)
	}

	// 6. visitor: wait receives the answer, with the attachment id to fetch.
	code, out = runGuestCLI(t, "guest", "wait", "--timeout", "20s")
	if code != 0 {
		t.Fatalf("guest wait = %d\n%s", code, out)
	}
	if !strings.Contains(out, "got them") || !strings.Contains(out, "answer.md") {
		t.Fatalf("guest wait did not receive the reply:\n%s", out)
	}
	// The visitor's view: the owner's reply is from "host", never "you" (that is the owner's label).
	if !regexp.MustCompile(`host: [^\n]*got them`).MatchString(out) || strings.Contains(out, "you: ") {
		t.Errorf("guest wait labelled the owner's reply wrongly:\n%s", out)
	}
	fid := guestFilePattern.FindString(out)
	if fid == "" {
		t.Fatalf("the reply's attachment id is missing from:\n%s", out)
	}

	// 7. visitor: download the attachment and check the bytes.
	dest := filepath.Join(t.TempDir(), "answer.md")
	code, out = runGuestCLI(t, "guest", "get", fid, "-o", dest)
	if code != 0 {
		t.Fatalf("guest get = %d\n%s", code, out)
	}
	got, err := os.ReadFile(dest)
	if err != nil || string(got) != "# answer from the owner\n" {
		t.Fatalf("downloaded %q (%v), want the owner's bytes", got, err)
	}
	// 7b. without -o the file's own name — chosen by the other side — never replaces a file in the
	// working directory; in a directory without one it is saved under that name.
	guestOwnerOpts.out = "" // a fresh process would start without the -o of step 7
	work := t.TempDir()
	t.Chdir(work)
	if err := os.WriteFile("answer.md", []byte("keep me"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, out = runGuestCLI(t, "guest", "get", fid); code == 0 {
		t.Fatalf("guest get over an existing answer.md succeeded:\n%s", out)
	}
	if b, _ := os.ReadFile("answer.md"); string(b) != "keep me" {
		t.Fatalf("an existing file was overwritten by the download: %q", b)
	}
	t.Chdir(t.TempDir())
	if code, out = runGuestCLI(t, "guest", "get", fid); code != 0 {
		t.Fatalf("guest get by name = %d\n%s", code, out)
	}
	if b, _ := os.ReadFile("answer.md"); string(b) != "# answer from the owner\n" {
		t.Fatalf("downloaded by name %q", b)
	}

	// 8. visitor: ls lists the joined group from the local state file alone.
	code, out = runGuestCLI(t, "guest", "ls")
	if code != 0 || !strings.Contains(out, group) {
		t.Fatalf("guest ls = %d\n%s", code, out)
	}

	// 9. owner: groups lists it.
	code, out = runGuestCLI(t, append([]string{"guest", "groups"}, guestOwnerArgs(serverURL)...)...)
	if code != 0 || !strings.Contains(out, group) || !strings.Contains(out, "design review") {
		t.Fatalf("guest groups = %d\n%s", code, out)
	}

	// 10. owner: close, and the visitor's next send is refused.
	code, out = runGuestCLI(t, append([]string{"guest", "close", group}, guestOwnerArgs(serverURL)...)...)
	if code != 0 {
		t.Fatalf("guest close = %d\n%s", code, out)
	}
	code, out = runGuestCLI(t, "guest", "send", "still there?")
	if code == 0 {
		t.Fatalf("sending into a closed group must fail, printed:\n%s", out)
	}
}

// TestGuestReplyRefusedBySecretScan: a reply the outbound scan stops prints the rule names it
// matched (never the text) and tells the owner to rewrite it; nothing is stored.
func TestGuestReplyRefusedBySecretScan(t *testing.T) {
	isolateConfigEnv(t)
	t.Setenv("GOFER_LANG", "en")
	scan := func(text string) []string {
		if strings.Contains(text, "SECRET-VALUE") {
			return []string{"demo-rule"}
		}
		return nil
	}
	serverURL, sessionID := guestTestServer(t, scan)
	t.Setenv(config.EnvRunMode, config.RunModeClient)
	t.Setenv(job.EnvJobToken, "")
	t.Setenv(guestStateDirEnv, t.TempDir())

	code, out := runGuestCLI(t, append([]string{"guest", "open", "--session", sessionID}, guestOwnerArgs(serverURL)...)...)
	if code != 0 {
		t.Fatalf("guest open = %d\n%s", code, out)
	}
	link := guestInvitePattern.FindString(out)
	if link == "" {
		t.Fatalf("no invite link in:\n%s", out)
	}
	group := guestGroupPattern.FindString(link)
	if code, out = runGuestCLI(t, "guest", "join", link, "--name", "tom"); code != 0 {
		t.Fatalf("guest join = %d\n%s", code, out)
	}

	code, out = runGuestCLI(t, append([]string{"guest", "reply", group + "/tom", "here is SECRET-VALUE"}, guestOwnerArgs(serverURL)...)...)
	if code == 0 {
		t.Fatalf("a reply matching a secret rule must fail:\n%s", out)
	}
	if !strings.Contains(out, "demo-rule") || !strings.Contains(out, "again") {
		t.Fatalf("the refusal must name the rule and say to resend:\n%s", out)
	}
	if strings.Contains(out, "SECRET-VALUE") {
		t.Errorf("the refusal echoes the refused text:\n%s", out)
	}
	// Nothing was written.
	code, out = runGuestCLI(t, append([]string{"guest", "show", group + "/tom"}, guestOwnerArgs(serverURL)...)...)
	if code != 0 || !strings.Contains(out, "no messages") {
		t.Fatalf("a refused reply was stored: %d\n%s", code, out)
	}
}

// TestGuestVisitorCommandsNeedNoServer: the visitor side reads no gofer configuration — with no
// config anywhere and no server address, `ls` still answers (and says nothing is joined), while a
// command that needs a joined group reports that instead of a missing config.
func TestGuestVisitorCommandsNeedNoServer(t *testing.T) {
	isolateConfigEnv(t)
	t.Cleanup(func() { jobConnOpts.server, jobConnOpts.token = "", "" })
	jobConnOpts.server, jobConnOpts.token = "", ""
	t.Setenv(config.EnvRunMode, config.RunModeClient)
	t.Setenv(guestStateDirEnv, t.TempDir())

	code, out := runGuestCLI(t, "guest", "ls")
	if code != 0 {
		t.Fatalf("guest ls without any config = %d\n%s", code, out)
	}
	if !strings.Contains(out, "gofer guest join") {
		t.Errorf("an empty listing should point at join:\n%s", out)
	}
	code, out = runGuestCLI(t, "guest", "send", "hello")
	if code == 0 || !strings.Contains(out, "join") {
		t.Fatalf("send without a joined group = %d\n%s", code, out)
	}
}

// TestGuestOwnerCommandsNeedServerToken: without a server the owner side fails instead of silently
// doing nothing (the visitor side needs no server at all).
func TestGuestOwnerCommandsNeedServerToken(t *testing.T) {
	isolateConfigEnv(t)
	t.Setenv(config.EnvRunMode, config.RunModeClient)
	code, out := runGuestCLI(t, "guest", "groups", "--server", "http://127.0.0.1:1")
	if code == 0 {
		t.Fatalf("guest groups against a dead server must fail:\n%s", out)
	}
}

// TestGuestHelpIsTranslated: the group's help and a few flag texts come from the catalog, so English
// reads as plain English and zh-CN reads as Chinese.
func TestGuestHelpIsTranslated(t *testing.T) {
	keys := []string{"cli.guest.desc", "cli.guest.open.desc", "cli.guest.show.desc", "cli.guest.join.desc",
		"cli.guest.wait.desc", "cli.guest.open.session", "cli.guest.reply.refused"}
	for _, key := range keys {
		en := i18n.T(i18n.EN, key)
		zh := i18n.T(i18n.ZhCN, key)
		if en == key {
			t.Errorf("%s is missing in en", key)
			continue
		}
		if zh == key {
			t.Errorf("%s is missing in zh-CN", key)
			continue
		}
		if en == zh {
			t.Errorf("%s reads the same in both languages: %q", key, en)
		}
	}
}
