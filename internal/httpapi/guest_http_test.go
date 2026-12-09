package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/inhere/gofer/internal/authz"
	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/guest"
	"github.com/inhere/gofer/internal/job"
	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/testutil/wait"
)

// The guest chat's HTTP surface (design 2026-12-09-guest-chat-design.md「接口」「授权与隔离」「token
// 与传输」, plan T3): the visitor routes outside /v1, the owner routes inside it, and the security
// constraints each of them carries. The domain rules (quotas, names, lifecycle) are tested in
// internal/guest; these tests are about who may reach what.

const (
	gTokAlice = "tok-g-alice"
	gTokBob   = "tok-g-bob"
	gTokRoot  = "tok-g-root"
	gTokCarol = "tok-g-carol" // ceiling: projects [p1]
)

type guestEnv struct {
	s *Server
	// sessions: sA of alice (p1), sB of bob (p1), sA2 of alice (p2), sAEnded of alice, sC of carol (p1).
	sA, sB, sA2, sAEnded, sC string
	tokJob                   string // a job credential of alice whose source session is sA
	cfg                      *guestCfgBox
}

// guestCfgBox is the live `guest:` block of the test server, mutable between requests.
type guestCfgBox struct {
	mu sync.Mutex
	v  config.GuestSettings
}

func (b *guestCfgBox) get() config.GuestSettings  { b.mu.Lock(); defer b.mu.Unlock(); return b.v }
func (b *guestCfgBox) set(v config.GuestSettings) { b.mu.Lock(); b.v = v; b.mu.Unlock() }

func newGuestEnv(t *testing.T) *guestEnv {
	t.Helper()
	s := recordingServerWith(t, config.ServerConfig{
		Callers: []config.CallerConfig{
			{ID: "alice", Token: gTokAlice},
			{ID: "bob", Token: gTokBob},
			{ID: "root", Token: gTokRoot, CanAdmin: true},
			{ID: "carol", Token: gTokCarol, Ceiling: &config.CallerCeiling{Projects: []string{"p1"}}},
		},
		Governance: config.GovernanceConfig{
			RequireAnswerCapability: true, RequireAdminCapability: true,
			RequireAttachCapability: true, RequireTunnelCapability: true,
		},
	}, func(cfg *config.Config) {
		for _, p := range []string{"p1", "p2"} {
			cfg.Projects[p] = config.ProjectConfig{HostPath: cfg.Storage.Root, AllowedAgents: []string{"exec"}, AllowedRunners: []string{"local"}, AllowExec: true}
		}
	})
	e := &guestEnv{s: s, sA: "sess-ga", sB: "sess-gb", sA2: "sess-ga2", sAEnded: "sess-ga-end", sC: "sess-gc",
		cfg: &guestCfgBox{v: config.GuestSettings{Enabled: true, BaseURL: "https://gofer.test"}}}
	st := s.jobs.Meta()
	now := time.Now().Unix()
	for _, a := range []jobstore.AgentSession{
		{SessionID: e.sA, ProjectKey: "p1", CallerID: "alice", State: jobstore.SessionIdle},
		{SessionID: e.sB, ProjectKey: "p1", CallerID: "bob", State: jobstore.SessionIdle},
		{SessionID: e.sA2, ProjectKey: "p2", CallerID: "alice", State: jobstore.SessionIdle},
		{SessionID: e.sAEnded, ProjectKey: "p1", CallerID: "alice", State: jobstore.SessionEnded, EndedAt: now},
		{SessionID: e.sC, ProjectKey: "p1", CallerID: "carol", State: jobstore.SessionIdle},
	} {
		a.Agent, a.Runner, a.Cwd, a.StartedAt, a.LastSeenAt = "claude", "local", ".", now, now
		if _, err := st.UpsertAgentSession(a); err != nil {
			t.Fatalf("seed session %s: %v", a.SessionID, err)
		}
	}
	// A job of alice whose source session is the bound one: its credential is what a job started
	// from the bound session would carry.
	j := jobstore.JobRecord{ID: "job-g-alice", CallerID: "alice", SourceSessionID: e.sA, ProjectKey: "p1", Agent: "exec",
		Runner: "worker", Status: job.StatusRunning, Cwd: ".", StartedAt: now, UpdatedAt: now}
	if err := st.UpsertJob(j); err != nil {
		t.Fatal(err)
	}
	e.tokJob = seedJobToken(t, s, j.ID, jobstore.JobCredentialMember, "")
	s.SetGuest(guest.New(guest.Config{Store: st, Mailer: s.mail, Dir: t.TempDir()}), e.cfg.get)
	s.setDBGrants(grantsFor([]string{authz.PermGuestManage}))
	return e
}

type gResp struct {
	code   int
	body   string
	header http.Header
}

// do sends one request through the real router. extra is the optional body (a string / []byte is
// sent as is, anything else as JSON) followed by header name, value pairs.
func (e *guestEnv) do(method, path, token string, extra ...any) gResp {
	var body any
	var hdr []string
	for i, x := range extra {
		if i == 0 {
			body = x
		} else {
			hdr = append(hdr, x.(string))
		}
	}
	var rdr *bytes.Reader
	switch b := body.(type) {
	case nil:
		rdr = bytes.NewReader(nil)
	case string:
		rdr = bytes.NewReader([]byte(b))
	case []byte:
		rdr = bytes.NewReader(b)
	default:
		raw, _ := json.Marshal(b)
		rdr = bytes.NewReader(raw)
	}
	rq := httptest.NewRequest(method, path, rdr)
	if token != "" {
		rq.Header.Set("Authorization", "Bearer "+token)
	}
	if _, isJSON := body.(map[string]any); isJSON {
		rq.Header.Set("Content-Type", "application/json")
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		rq.Header.Set(hdr[i], hdr[i+1])
	}
	rec := httptest.NewRecorder()
	e.s.Handler().ServeHTTP(rec, rq)
	return gResp{rec.Code, rec.Body.String(), rec.Result().Header}
}

func (r gResp) json(t *testing.T) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(r.body), &m); err != nil {
		t.Fatalf("decode %q: %v", r.body, err)
	}
	return m
}

// open creates a group as the caller with the token and returns its id and invite token.
func (e *guestEnv) open(t *testing.T, tok, session string) (gid, invite string) {
	t.Helper()
	r := e.do("POST", "/v1/guest-groups", tok, map[string]any{"title": "design review", "session": session})
	if r.code != http.StatusCreated {
		t.Fatalf("open group = %d %s", r.code, r.body)
	}
	body := r.json(t)
	url, _ := body["invite_url"].(string)
	_, frag, ok := strings.Cut(url, "#")
	if !ok {
		t.Fatalf("invite_url %q has no token fragment", url)
	}
	return body["group"].(map[string]any)["id"].(string), frag
}

// join adds a visitor and returns the member token.
func (e *guestEnv) join(t *testing.T, gid, invite, name string) string {
	t.Helper()
	r := e.do("POST", "/g/"+gid+"/join", invite, map[string]any{"name": name})
	if r.code != http.StatusOK {
		t.Fatalf("join = %d %s", r.code, r.body)
	}
	return r.json(t)["token"].(string)
}

// ---- tokens ----

// TestGuestTokenIsReadFromTheAuthorizationHeaderOnly: a token in the query string is not a
// credential (it would land in access logs and Referer headers).
func TestGuestTokenIsReadFromTheAuthorizationHeaderOnly(t *testing.T) {
	e := newGuestEnv(t)
	gid, invite := e.open(t, gTokAlice, e.sA)
	tok := e.join(t, gid, invite, "tom")
	for _, q := range []string{"token=", "access_token=", "member_token=", "authorization="} {
		if r := e.do("GET", "/g/"+gid+"/messages?"+q+tok, "", nil); r.code != http.StatusUnauthorized {
			t.Errorf("a member token in ?%s = %d %s, want 401", q, r.code, r.body)
		}
	}
	if r := e.do("POST", "/g/"+gid+"/join?token="+invite, "", map[string]any{"name": "x"}); r.code != http.StatusUnauthorized {
		t.Errorf("an invite token in the query = %d %s, want 401", r.code, r.body)
	}
	if r := e.do("GET", "/g/"+gid+"/messages", tok); r.code != http.StatusOK {
		t.Fatalf("control: the same token in the header = %d %s", r.code, r.body)
	}
}

// TestGuestTokensDoNotMixAcrossGroupsOrKinds: (group, member) comes from the token alone, and the
// group of the path must be the token's group; an invite token cannot read, a member token cannot join.
func TestGuestTokensDoNotMixAcrossGroupsOrKinds(t *testing.T) {
	e := newGuestEnv(t)
	g1, inv1 := e.open(t, gTokAlice, e.sA)
	g2, inv2 := e.open(t, gTokAlice, e.sA)
	tomTok := e.join(t, g1, inv1, "tom")
	ann := e.join(t, g2, inv2, "ann")
	if r := e.do("POST", "/g/"+g1+"/messages", tomTok, map[string]any{"text": "hello from tom"}); r.code != http.StatusCreated {
		t.Fatalf("post = %d %s", r.code, r.body)
	}
	// Tom's token on the other group, and the other way round.
	for _, c := range []struct{ path, tok string }{{"/g/" + g2 + "/messages", tomTok}, {"/g/" + g1 + "/messages", ann}} {
		if r := e.do("GET", c.path, c.tok); r.code != http.StatusUnauthorized {
			t.Errorf("GET %s with the other group's member token = %d %s, want 401", c.path, r.code, r.body)
		}
	}
	if r := e.do("POST", "/g/"+g2+"/messages", tomTok, map[string]any{"text": "x"}); r.code != http.StatusUnauthorized {
		t.Errorf("posting into another group = %d, want 401", r.code)
	}
	// Kinds: the invite cannot read or write, the member token cannot join.
	if r := e.do("GET", "/g/"+g1+"/messages", inv1); r.code != http.StatusUnauthorized {
		t.Errorf("reading with an invite token = %d, want 401", r.code)
	}
	if r := e.do("POST", "/g/"+g1+"/join", tomTok, map[string]any{"name": "again"}); r.code != http.StatusUnauthorized {
		t.Errorf("joining with a member token = %d, want 401", r.code)
	}
	// A name or a member id in the body takes no part: the message lands in the token's own
	// conversation, and the other member sees nothing of it.
	bodyForge := map[string]any{"text": "forged", "member": "ann", "name": "ann", "group": g2}
	if r := e.do("POST", "/g/"+g1+"/messages", tomTok, bodyForge); r.code != http.StatusCreated {
		t.Fatalf("post with forged names = %d %s", r.code, r.body)
	}
	r := e.do("GET", "/g/"+g2+"/messages", ann)
	if strings.Contains(r.body, "forged") || strings.Contains(r.body, "hello from tom") {
		t.Errorf("ann sees tom's messages: %s", r.body)
	}
	r = e.do("GET", "/g/"+g1+"/messages", tomTok)
	if !strings.Contains(r.body, "forged") || !strings.Contains(r.body, "hello from tom") {
		t.Errorf("tom lost his own messages: %s", r.body)
	}
}

// TestGuestTokenDoesNotOpenV1: a visitor token is recognised on /g/* only. On a deployment with
// caller tokens it is a wrong bearer for /v1 (401); on one without, /v1 is open by design but a
// visitor token still buys nothing on the owner API (no identity, so 403 — no group is revealed).
func TestGuestTokenDoesNotOpenV1(t *testing.T) {
	e := newGuestEnv(t)
	gid, invite := e.open(t, gTokAlice, e.sA)
	member := e.join(t, gid, invite, "tom")
	for _, tok := range []string{member, invite} {
		for _, path := range []string{"/v1/guest-groups", "/v1/guest-groups/" + gid, "/v1/jobs", "/v1/auth/whoami"} {
			if r := e.do("GET", path, tok); r.code != http.StatusUnauthorized {
				t.Errorf("GET %s with a visitor token (token deployment) = %d %s, want 401", path, r.code, r.body)
			}
		}
	}

	// No caller token configured: /v1 answers anybody, but the owner API needs an identity.
	open := newTestServer(t, "", true)
	open.SetGuest(guest.New(guest.Config{Store: open.jobs.Meta(), Dir: t.TempDir()}), e.cfg.get)
	for _, path := range []string{"/v1/guest-groups", "/v1/guest-groups/" + gid} {
		rq := httptest.NewRequest("GET", path, nil)
		rq.Header.Set("Authorization", "Bearer "+member)
		rec := httptest.NewRecorder()
		open.Handler().ServeHTTP(rec, rq)
		if rec.Code != http.StatusForbidden {
			t.Errorf("GET %s with a visitor token (no-token deployment) = %d %s, want 403", path, rec.Code, rec.Body.String())
		}
	}
}

// ---- owner side: who may call ----

// ownerRoutes lists every /v1/guest-groups route with a body that would be valid for it.
func ownerRoutes(gid, member string) []struct {
	method, path string
	body         any
} {
	return []struct {
		method, path string
		body         any
	}{
		{"POST", "/v1/guest-groups", map[string]any{"title": "t", "session": "sess-ga"}},
		{"GET", "/v1/guest-groups", nil},
		{"GET", "/v1/guest-groups/" + gid, nil},
		{"GET", "/v1/guest-groups/" + gid + "/messages", nil},
		{"POST", "/v1/guest-groups/" + gid + "/read", map[string]any{}},
		{"GET", "/v1/guest-groups/" + gid + "/files/gf-x", nil},
		{"POST", "/v1/guest-groups/" + gid + "/files?member=" + member + "&name=a.md", "text"},
		{"POST", "/v1/guest-groups/" + gid + "/reply", map[string]any{"member": member, "text": "hi"}},
		{"POST", "/v1/guest-groups/" + gid + "/view-ticket", map[string]any{"member": member}},
		{"POST", "/v1/guest-groups/" + gid + "/renew", map[string]any{"ttl": "2h"}},
		{"POST", "/v1/guest-groups/" + gid + "/rebind", map[string]any{"session": "sess-ga"}},
		{"POST", "/v1/guest-groups/" + gid + "/reset-invite", map[string]any{}},
		{"POST", "/v1/guest-groups/" + gid + "/close", map[string]any{}},
		{"DELETE", "/v1/guest-groups/" + gid, nil},
		{"POST", "/v1/guest-groups/" + gid + "/members/" + member + "/kick", map[string]any{}},
	}
}

// TestGuestJobCredentialIsRefusedOnEveryOwnerRoute: a job credential — even one of the group's
// owner, started from the bound session — gets 403 on every route of both kinds, the reads too
// (job GET passes the credential middleware by default, and Require does not govern a job). None
// of them is on the job write allowlist.
func TestGuestJobCredentialIsRefusedOnEveryOwnerRoute(t *testing.T) {
	e := newGuestEnv(t)
	gid, invite := e.open(t, gTokAlice, e.sA)
	e.join(t, gid, invite, "tom")
	// Control: the owner's own token (same caller, same session header) is let in on the reads.
	if r := e.do("GET", "/v1/guest-groups/"+gid, gTokAlice, nil, sessionHeader, e.sA); r.code != http.StatusOK {
		t.Fatalf("control: owner GET group = %d %s", r.code, r.body)
	}
	for _, rt := range ownerRoutes(gid, "tom") {
		for _, hdr := range [][]string{nil, {sessionHeader, e.sA}} {
			args := []any{rt.body}
			for _, h := range hdr {
				args = append(args, h)
			}
			r := e.do(rt.method, rt.path, e.tokJob, args...)
			if r.code != http.StatusForbidden {
				t.Errorf("job credential %s %s (headers %v) = %d %s, want 403", rt.method, rt.path, hdr, r.code, r.body)
			}
		}
	}
	for key := range jobWriteAllowlist {
		if strings.Contains(key, "guest") {
			t.Errorf("jobWriteAllowlist holds a guest route: %s", key)
		}
	}
}

// TestGuestOwnerAPIIsTheCreatorsOrRoots: another user caller sees nothing of the group (the same
// 404 as a missing one), root sees all, and the session header is an annotation, not a credential.
func TestGuestOwnerAPIIsTheCreatorsOrRoots(t *testing.T) {
	e := newGuestEnv(t)
	gid, invite := e.open(t, gTokAlice, e.sA)
	e.join(t, gid, invite, "tom")
	// bob names alice's bound session in the header and still gets nothing.
	for _, rt := range ownerRoutes(gid, "tom")[1:] {
		r := e.do(rt.method, rt.path, gTokBob, rt.body, sessionHeader, e.sA)
		if rt.path == "/v1/guest-groups" {
			if r.code != http.StatusOK || strings.Contains(r.body, gid) {
				t.Errorf("bob's list = %d %s, want 200 without alice's group", r.code, r.body)
			}
			continue
		}
		if r.code != http.StatusNotFound {
			t.Errorf("bob %s %s = %d %s, want 404", rt.method, rt.path, r.code, r.body)
		}
	}
	// A missing group answers bob exactly like alice's group does.
	miss := e.do("GET", "/v1/guest-groups/gg-nope", gTokBob, nil)
	other := e.do("GET", "/v1/guest-groups/"+gid, gTokBob, nil)
	if miss.code != other.code || miss.body != other.body {
		t.Errorf("a stranger tells a group from a missing one: %d %q vs %d %q", other.code, other.body, miss.code, miss.body)
	}
	// Root sees and manages it.
	if r := e.do("GET", "/v1/guest-groups", gTokRoot, nil); !strings.Contains(r.body, gid) {
		t.Errorf("root's list lacks the group: %s", r.body)
	}
	if r := e.do("GET", "/v1/guest-groups/"+gid, gTokRoot, nil); r.code != http.StatusOK {
		t.Errorf("root GET = %d %s", r.code, r.body)
	}
	if r := e.do("POST", "/v1/guest-groups/"+gid+"/renew", gTokRoot, map[string]any{"ttl": "3h"}); r.code != http.StatusOK {
		t.Errorf("root renew = %d %s", r.code, r.body)
	}
	// Managing needs guest.manage: a creator without it can read the group but not renew or reply.
	e.s.setDBGrants(grantsFor(nil))
	if r := e.do("GET", "/v1/guest-groups/"+gid, gTokAlice, nil); r.code != http.StatusOK {
		t.Errorf("owner without guest.manage GET = %d %s, want 200", r.code, r.body)
	}
	for _, p := range []string{"/renew", "/reply", "/close"} {
		if r := e.do("POST", "/v1/guest-groups/"+gid+p, gTokAlice, map[string]any{"member": "tom", "text": "x"}); r.code != http.StatusForbidden || !strings.Contains(r.body, authz.PermGuestManage) {
			t.Errorf("owner without guest.manage POST %s = %d %s, want 403 naming the permission", p, r.code, r.body)
		}
	}
}

// ---- opening a group ----

// TestGuestOpenChecksTheSessionAndProject: the bound session must be the caller's own (not merely
// visible), the project inside the ceiling.
func TestGuestOpenChecksTheSessionAndProject(t *testing.T) {
	e := newGuestEnv(t)
	open := func(tok string, body map[string]any) gResp { return e.do("POST", "/v1/guest-groups", tok, body) }
	if r := open(gTokAlice, map[string]any{"session": e.sB}); r.code != http.StatusForbidden {
		t.Errorf("binding bob's session = %d %s, want 403", r.code, r.body)
	}
	if r := open(gTokRoot, map[string]any{"session": e.sA}); r.code != http.StatusForbidden {
		t.Errorf("root binding alice's session = %d %s, want 403 (ownership, not visibility)", r.code, r.body)
	}
	if r := open(gTokAlice, map[string]any{"session": "sess-nope"}); r.code != http.StatusForbidden {
		t.Errorf("binding an unknown session = %d %s, want 403", r.code, r.body)
	}
	if r := open(gTokAlice, map[string]any{}); r.code != http.StatusBadRequest {
		t.Errorf("no session = %d %s, want 400", r.code, r.body)
	}
	if r := open(gTokAlice, map[string]any{"session": e.sA, "ttl": "9d"}); r.code != http.StatusBadRequest {
		t.Errorf("a ttl over 7 days = %d %s, want 400", r.code, r.body)
	}
	// carol is limited to p1: her own p1 session works, a project outside the ceiling is a 404.
	if r := open(gTokCarol, map[string]any{"session": e.sC}); r.code != http.StatusCreated {
		t.Errorf("carol in p1 = %d %s, want 201", r.code, r.body)
	}
	if r := open(gTokCarol, map[string]any{"session": e.sC, "project": "p2"}); r.code != http.StatusNotFound {
		t.Errorf("carol naming p2 = %d %s, want 404", r.code, r.body)
	}
	// Without the permission nothing opens.
	e.s.setDBGrants(grantsFor(nil))
	if r := open(gTokAlice, map[string]any{"session": e.sA}); r.code != http.StatusForbidden {
		t.Errorf("alice without guest.manage = %d %s, want 403", r.code, r.body)
	}
}

// TestGuestOpenWarnings: warnings name a base address that is not https and an owner that is root
// or holds execution-class permissions; a narrow owner on https gets none.
func TestGuestOpenWarnings(t *testing.T) {
	e := newGuestEnv(t)
	warnings := func(tok, session string) []any {
		t.Helper()
		r := e.do("POST", "/v1/guest-groups", tok, map[string]any{"session": session})
		if r.code != http.StatusCreated {
			t.Fatalf("open = %d %s", r.code, r.body)
		}
		w, _ := r.json(t)["warnings"].([]any)
		return w
	}
	e.s.setDBGrants(grantsFor([]string{authz.PermGuestManage}))
	if w := warnings(gTokAlice, e.sA); len(w) != 0 {
		t.Errorf("a narrow owner on https got warnings: %v", w)
	}
	e.s.setDBGrants(grantsFor([]string{authz.PermGuestManage, authz.PermJobSubmit}))
	if w := warnings(gTokAlice, e.sA); len(w) != 1 || !strings.Contains(fmt.Sprint(w[0]), authz.PermJobSubmit) {
		t.Errorf("an owner holding job.submit: warnings = %v, want one naming it", w)
	}
	e.cfg.set(config.GuestSettings{Enabled: true, BaseURL: "http://192.0.2.7:8080"})
	e.s.setDBGrants(grantsFor([]string{authz.PermGuestManage}))
	if w := warnings(gTokAlice, e.sA); len(w) != 1 || !strings.Contains(fmt.Sprint(w[0]), "http://192.0.2.7:8080") {
		t.Errorf("a non-https base: warnings = %v, want one naming the base", w)
	}
}

// TestGuestRootOwnerGetsTheBroadWarning: a root caller that owns a session is warned.
func TestGuestRootOwnerGetsTheBroadWarning(t *testing.T) {
	e := newGuestEnv(t)
	if _, err := e.s.jobs.Meta().UpsertAgentSession(jobstore.AgentSession{SessionID: "sess-root", ProjectKey: "p1", CallerID: "root",
		State: jobstore.SessionIdle, Agent: "claude", Runner: "local", Cwd: ".", StartedAt: 1, LastSeenAt: 1}); err != nil {
		t.Fatal(err)
	}
	r := e.do("POST", "/v1/guest-groups", gTokRoot, map[string]any{"session": "sess-root"})
	if r.code != http.StatusCreated {
		t.Fatalf("root open = %d %s", r.code, r.body)
	}
	if w, _ := r.json(t)["warnings"].([]any); len(w) != 1 || !strings.Contains(fmt.Sprint(w[0]), "root") {
		t.Errorf("root owner warnings = %v, want the broad-owner warning", w)
	}
}

// TestGuestDisabled: with guest.enabled false the visitor routes are 404, opening is refused, and
// a group that was open answers nothing.
func TestGuestDisabled(t *testing.T) {
	e := newGuestEnv(t)
	gid, invite := e.open(t, gTokAlice, e.sA)
	member := e.join(t, gid, invite, "tom")
	e.cfg.set(config.GuestSettings{Enabled: false})
	for _, c := range []struct{ method, path, tok string }{
		{"GET", "/g/" + gid, ""}, {"POST", "/g/" + gid + "/join", invite},
		{"GET", "/g/" + gid + "/messages", member}, {"POST", "/g/" + gid + "/messages", member},
		{"GET", "/g/guest.js", ""}, {"GET", "/g/guest.css", ""},
	} {
		if r := e.do(c.method, c.path, c.tok, map[string]any{"text": "x"}); r.code != http.StatusNotFound {
			t.Errorf("%s %s while disabled = %d %s, want 404", c.method, c.path, r.code, r.body)
		}
	}
	if r := e.do("POST", "/v1/guest-groups", gTokAlice, map[string]any{"session": e.sA}); r.code != http.StatusNotFound {
		t.Errorf("opening while disabled = %d %s, want 404", r.code, r.body)
	}
}

// ---- restricted callers ----

// TestGuestRestrictedCallerReachesItsOwnProjectsGroups: a ceiling-limited caller manages its own
// group in a project inside the ceiling, and a group of another project is neither listed nor reachable.
func TestGuestRestrictedCallerReachesItsOwnProjectsGroups(t *testing.T) {
	e := newGuestEnv(t)
	gid, invite := e.open(t, gTokCarol, e.sC)
	e.join(t, gid, invite, "tom")
	for _, rt := range []struct{ method, path string }{
		{"GET", "/v1/guest-groups/" + gid}, {"GET", "/v1/guest-groups/" + gid + "/messages"},
	} {
		if r := e.do(rt.method, rt.path, gTokCarol, nil); r.code != http.StatusOK {
			t.Errorf("carol %s %s = %d %s, want 200", rt.method, rt.path, r.code, r.body)
		}
	}
	if r := e.do("POST", "/v1/guest-groups/"+gid+"/renew", gTokCarol, map[string]any{"ttl": "2h"}); r.code != http.StatusOK {
		t.Errorf("carol renew = %d %s", r.code, r.body)
	}
	if r := e.do("GET", "/v1/guest-groups", gTokCarol, nil); !strings.Contains(r.body, gid) {
		t.Errorf("carol's list lacks her group: %s", r.body)
	}
	// A group of alice's in p2 (carol is limited to p1) is outside; so is any group carol does not own.
	other, _ := e.open(t, gTokAlice, e.sA2)
	if r := e.do("GET", "/v1/guest-groups/"+other, gTokCarol, nil); r.code != http.StatusNotFound {
		t.Errorf("carol GET a p2 group = %d %s, want 404", r.code, r.body)
	}
	if r := e.do("GET", "/v1/guest-groups", gTokCarol, nil); strings.Contains(r.body, other) {
		t.Errorf("carol's list shows a p2 group: %s", r.body)
	}
	// Root with no ceiling lists both.
	if r := e.do("GET", "/v1/guest-groups", gTokRoot, nil); !strings.Contains(r.body, gid) || !strings.Contains(r.body, other) {
		t.Errorf("root's list = %s, want both groups", r.body)
	}
}

// ---- owner checks on the visitor path ----

// TestGuestPostClosesTheGroupWhenTheOwnerLosesThePermission: the owner is judged on every visitor
// message; losing guest.manage closes the group (410) and a later message stays refused.
func TestGuestPostClosesTheGroupWhenTheOwnerLosesThePermission(t *testing.T) {
	e := newGuestEnv(t)
	gid, invite := e.open(t, gTokAlice, e.sA)
	tok := e.join(t, gid, invite, "tom")
	if r := e.do("POST", "/g/"+gid+"/messages", tok, map[string]any{"text": "one"}); r.code != http.StatusCreated {
		t.Fatalf("post = %d %s", r.code, r.body)
	}
	e.s.setDBGrants(grantsFor(nil))
	if r := e.do("POST", "/g/"+gid+"/messages", tok, map[string]any{"text": "two"}); r.code != http.StatusGone {
		t.Fatalf("post after the owner lost guest.manage = %d %s, want 410", r.code, r.body)
	}
	e.s.setDBGrants(grantsFor([]string{authz.PermGuestManage}))
	if r := e.do("POST", "/g/"+gid+"/messages", tok, map[string]any{"text": "three"}); r.code != http.StatusGone {
		t.Errorf("post after re-grant = %d %s, want 410 (a closed group stays closed)", r.code, r.body)
	}
}

// TestGuestPostWhenTheBoundSessionEnded: 409 for the visitor, and the owner is told.
func TestGuestPostWhenTheBoundSessionEnded(t *testing.T) {
	e := newGuestEnv(t)
	gid, invite := e.open(t, gTokAlice, e.sA)
	tok := e.join(t, gid, invite, "tom")
	if _, err := e.s.jobs.Meta().UpsertAgentSession(jobstore.AgentSession{SessionID: e.sA, ProjectKey: "p1", CallerID: "alice",
		State: jobstore.SessionEnded, EndedAt: time.Now().Unix(), Agent: "claude", Runner: "local", Cwd: ".", StartedAt: 1, LastSeenAt: 1}); err != nil {
		t.Fatal(err)
	}
	if r := e.do("POST", "/g/"+gid+"/messages", tok, map[string]any{"text": "hello"}); r.code != http.StatusConflict {
		t.Errorf("post to an ended session = %d %s, want 409", r.code, r.body)
	}
}

// TestGuestRebindNeedsTheOwnersSession: rebind goes through the same owner judgement.
func TestGuestRebindNeedsTheOwnersSession(t *testing.T) {
	e := newGuestEnv(t)
	gid, _ := e.open(t, gTokAlice, e.sA)
	if r := e.do("POST", "/v1/guest-groups/"+gid+"/rebind", gTokAlice, map[string]any{"session": e.sB}); r.code != http.StatusForbidden {
		t.Errorf("rebind to bob's session = %d %s, want 403", r.code, r.body)
	}
	if r := e.do("POST", "/v1/guest-groups/"+gid+"/rebind", gTokRoot, map[string]any{"session": e.sB}); r.code != http.StatusForbidden {
		t.Errorf("root rebind to bob's session = %d %s, want 403", r.code, r.body)
	}
	if r := e.do("POST", "/v1/guest-groups/"+gid+"/rebind", gTokAlice, map[string]any{"session": e.sA2}); r.code != http.StatusOK {
		t.Errorf("rebind to her own session = %d %s, want 200", r.code, r.body)
	}
}

// ---- flow: messages, files, replies ----

// TestGuestConversationFlow walks the whole path through HTTP: join, send, the owner reads and
// replies with a file, the visitor reads and downloads it; the visitor's view hides the secret marks.
func TestGuestConversationFlow(t *testing.T) {
	e := newGuestEnv(t)
	gid, invite := e.open(t, gTokAlice, e.sA)
	tom := e.join(t, gid, invite, "tom")

	// A visitor uploads a file and sends a message with it.
	up := e.do("POST", "/g/"+gid+"/files?name=notes.md", tom, "# notes\nbody")
	if up.code != http.StatusCreated {
		t.Fatalf("upload = %d %s", up.code, up.body)
	}
	fileID := up.json(t)["id"].(string)
	if r := e.do("POST", "/g/"+gid+"/messages", tom, map[string]any{"text": "see the notes", "files": []string{fileID}}); r.code != http.StatusCreated {
		t.Fatalf("send = %d %s", r.code, r.body)
	}
	// The owner reads (the unread view), marks read, and replies with a file of their own.
	r := e.do("GET", "/v1/guest-groups/"+gid+"/messages?member=tom&unread=1", gTokAlice, nil)
	if r.code != http.StatusOK || !strings.Contains(r.body, "see the notes") || !strings.Contains(r.body, `"member_name":"tom"`) {
		t.Fatalf("owner messages = %d %s", r.code, r.body)
	}
	if r := e.do("GET", "/v1/guest-groups/"+gid+"/files/"+fileID, gTokAlice, nil); r.code != http.StatusOK || r.body != "# notes\nbody" {
		t.Errorf("owner download = %d %q", r.code, r.body)
	}
	if r := e.do("POST", "/v1/guest-groups/"+gid+"/read", gTokAlice, map[string]any{"member": "tom"}); r.code != http.StatusOK {
		t.Errorf("read = %d %s", r.code, r.body)
	}
	if r := e.do("GET", "/v1/guest-groups/"+gid+"/messages?member=tom&unread=1", gTokAlice, nil); strings.Contains(r.body, "see the notes") {
		t.Errorf("a read message is still unread: %s", r.body)
	}
	of := e.do("POST", "/v1/guest-groups/"+gid+"/files?member=tom&name=reply.md", gTokAlice, "# reply")
	if of.code != http.StatusCreated {
		t.Fatalf("owner upload = %d %s", of.code, of.body)
	}
	ofID := of.json(t)["id"].(string)
	if r := e.do("POST", "/v1/guest-groups/"+gid+"/reply", gTokAlice, map[string]any{"member": "tom", "text": "thanks", "files": []string{ofID}}); r.code != http.StatusCreated {
		t.Fatalf("reply = %d %s", r.code, r.body)
	}
	// The visitor sees the reply and its file, and nothing of the owner's identity.
	r = e.do("GET", "/g/"+gid+"/messages", tom)
	if !strings.Contains(r.body, "thanks") || !strings.Contains(r.body, ofID) || strings.Contains(r.body, "alice") {
		t.Errorf("visitor messages = %s", r.body)
	}
	if r := e.do("GET", "/g/"+gid+"/files/"+ofID, tom); r.code != http.StatusOK || r.body != "# reply" {
		t.Errorf("visitor download = %d %q", r.code, r.body)
	}
	// Another member cannot download tom's file.
	ann := e.join(t, gid, invite, "ann")
	if r := e.do("GET", "/g/"+gid+"/files/"+fileID, ann); r.code != http.StatusNotFound {
		t.Errorf("another member downloading tom's file = %d, want 404", r.code)
	}
	// Leaving ends the member's token.
	if r := e.do("POST", "/g/"+gid+"/leave", tom, nil); r.code != http.StatusOK {
		t.Errorf("leave = %d %s", r.code, r.body)
	}
	if r := e.do("GET", "/g/"+gid+"/messages", tom); r.code != http.StatusGone {
		t.Errorf("after leaving = %d, want 410", r.code)
	}
}

// TestGuestReplySecretIsRefusedWithRuleNames: a reply carrying a secret is 422 with the matched rule names.
func TestGuestReplySecretIsRefusedWithRuleNames(t *testing.T) {
	e := newGuestEnv(t)
	e.s.guest = guest.New(guest.Config{Store: e.s.jobs.Meta(), Mailer: e.s.mail, Dir: t.TempDir(),
		Scan: func(text string) []string {
			if strings.Contains(text, "hunter2") {
				return []string{"password"}
			}
			return nil
		}})
	e.s.SetGuest(e.s.guest, e.cfg.get)
	gid, invite := e.open(t, gTokAlice, e.sA)
	e.join(t, gid, invite, "tom")
	r := e.do("POST", "/v1/guest-groups/"+gid+"/reply", gTokAlice, map[string]any{"member": "tom", "text": "the password is hunter2"})
	if r.code != http.StatusUnprocessableEntity {
		t.Fatalf("a secret reply = %d %s, want 422", r.code, r.body)
	}
	body := r.json(t)
	if rules, _ := body["rules"].([]any); len(rules) != 1 || rules[0] != "password" {
		t.Errorf("rules = %v, want [password]", body["rules"])
	}
	if strings.Contains(r.body, "hunter2") {
		t.Errorf("the refusal echoes the secret: %s", r.body)
	}
}

// TestGuestLongPollAndClose: a long poll returns when the owner replies, and a closed group ends
// it with 410.
func TestGuestLongPollAndClose(t *testing.T) {
	e := newGuestEnv(t)
	gid, invite := e.open(t, gTokAlice, e.sA)
	tom := e.join(t, gid, invite, "tom")
	got := make(chan gResp, 1)
	go func() { got <- e.do("GET", "/g/"+gid+"/messages?wait=30", tom, nil) }()
	time.Sleep(50 * time.Millisecond) // let the poll register; the assertion below does not depend on it
	if r := e.do("POST", "/v1/guest-groups/"+gid+"/reply", gTokAlice, map[string]any{"member": "tom", "text": "ping"}); r.code != http.StatusCreated {
		t.Fatalf("reply = %d %s", r.code, r.body)
	}
	select {
	case r := <-got:
		if r.code != http.StatusOK || !strings.Contains(r.body, "ping") {
			t.Errorf("long poll = %d %s", r.code, r.body)
		}
	case <-time.After(wait.Timeout(t, 10*time.Second)):
		t.Fatal("the long poll did not return after a reply")
	}
	go func() { got <- e.do("GET", "/g/"+gid+"/messages?after=999&wait=30", tom, nil) }()
	time.Sleep(50 * time.Millisecond)
	if r := e.do("POST", "/v1/guest-groups/"+gid+"/close", gTokAlice, map[string]any{}); r.code != http.StatusOK {
		t.Fatalf("close = %d %s", r.code, r.body)
	}
	select {
	case r := <-got:
		if r.code != http.StatusGone {
			t.Errorf("long poll of a closed group = %d %s, want 410", r.code, r.body)
		}
	case <-time.After(wait.Timeout(t, 10*time.Second)):
		t.Fatal("the long poll did not return after the group closed")
	}
}

// ---- websocket ----

func (e *guestEnv) dialGuestWS(t *testing.T, srvURL, gid, tok string) (*websocket.Conn, *http.Response, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), wait.Timeout(t, 10*time.Second))
	t.Cleanup(cancel)
	return websocket.Dial(ctx, "ws"+strings.TrimPrefix(srvURL, "http")+"/g/"+gid+"/ws", &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": []string{"Bearer " + tok}}})
}

// TestGuestWebsocketPushesAndEnds: the CLI websocket gets the owner's reply as a frame, and a
// closed group ends it with the gone close code; without the header the handshake is refused.
func TestGuestWebsocketPushesAndEnds(t *testing.T) {
	e := newGuestEnv(t)
	ts := httptest.NewServer(e.s.Handler())
	defer ts.Close()
	gid, invite := e.open(t, gTokAlice, e.sA)
	tom := e.join(t, gid, invite, "tom")

	if _, resp, err := e.dialGuestWS(t, ts.URL, gid, "gm_wrong"); err == nil || resp == nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("a websocket with a wrong token: err=%v resp=%v, want 401", err, resp)
	}
	conn, _, err := e.dialGuestWS(t, ts.URL, gid, tom)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.CloseNow()
	if r := e.do("POST", "/v1/guest-groups/"+gid+"/reply", gTokAlice, map[string]any{"member": "tom", "text": "pushed"}); r.code != http.StatusCreated {
		t.Fatalf("reply = %d %s", r.code, r.body)
	}
	ctx, cancel := context.WithTimeout(context.Background(), wait.Timeout(t, 10*time.Second))
	defer cancel()
	_, data, err := conn.Read(ctx)
	if err != nil || !strings.Contains(string(data), "pushed") {
		t.Fatalf("frame = %q err=%v, want the reply", data, err)
	}
	if r := e.do("POST", "/v1/guest-groups/"+gid+"/close", gTokAlice, map[string]any{}); r.code != http.StatusOK {
		t.Fatalf("close = %d %s", r.code, r.body)
	}
	_, _, err = conn.Read(ctx)
	if websocket.CloseStatus(err) != guestWSGone {
		t.Errorf("after the group closed: err=%v (status %d), want close code %d", err, websocket.CloseStatus(err), guestWSGone)
	}
}

// TestGuestDataIsNotOnThePushChannel: the browser push channel (/v1/ws) carries nothing of the
// guest chat — a subscription to guest-looking topics gets no frame of a message or the group.
func TestGuestDataIsNotOnThePushChannel(t *testing.T) {
	e := newGuestEnv(t)
	ts := httptest.NewServer(e.s.Handler())
	defer ts.Close()
	gid, invite := e.open(t, gTokAlice, e.sA)
	tom := e.join(t, gid, invite, "tom")

	tk := e.do("POST", "/v1/ws-ticket", gTokAlice, map[string]any{})
	if tk.code != http.StatusOK {
		t.Fatalf("ws-ticket = %d %s", tk.code, tk.body)
	}
	ctx, cancel := context.WithTimeout(context.Background(), wait.Timeout(t, 10*time.Second))
	defer cancel()
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(ts.URL, "http")+"/v1/ws?ticket="+tk.json(t)["ticket"].(string), nil)
	if err != nil {
		t.Fatalf("dial /v1/ws: %v", err)
	}
	defer conn.CloseNow()
	sub, _ := json.Marshal(map[string]any{"t": "sub", "topics": []string{"guest", "guest:" + gid, "guest-groups", "guest." + gid, gid}})
	if err := conn.Write(ctx, websocket.MessageText, sub); err != nil {
		t.Fatal(err)
	}
	const secretText = "visitor-only-text-9f3a"
	if r := e.do("POST", "/g/"+gid+"/messages", tom, map[string]any{"text": secretText}); r.code != http.StatusCreated {
		t.Fatalf("post = %d %s", r.code, r.body)
	}
	if r := e.do("POST", "/v1/guest-groups/"+gid+"/reply", gTokAlice, map[string]any{"member": "tom", "text": "owner-only-text-4c1b"}); r.code != http.StatusCreated {
		t.Fatalf("reply = %d %s", r.code, r.body)
	}
	// Drain what the channel sends for a while: nothing may mention the group or a message.
	rctx, rcancel := context.WithTimeout(ctx, 600*time.Millisecond)
	defer rcancel()
	rejected := false
	for {
		_, data, err := conn.Read(rctx)
		if err != nil {
			break
		}
		var frame struct {
			T string `json:"t"`
		}
		_ = json.Unmarshal(data, &frame)
		if frame.T == "error" {
			// The channel refuses topics it does not know: the error frame only echoes the request.
			rejected = true
			continue
		}
		for _, bad := range []string{gid, secretText, "owner-only-text-4c1b", "tom"} {
			if strings.Contains(string(data), bad) {
				t.Errorf("the push channel carried guest data (%q): %s", bad, data)
			}
		}
	}
	if !rejected {
		t.Error("the guest-looking topics were not refused as unknown")
	}
}

// ---- documents, headers, limits ----

// TestGuestPageAndAssetsAreHardened: the page for a browser, the usage note for anything else, and
// both assets carry CSP default-src 'self', nosniff and no-referrer; the page has no inline script
// or style; a group that exists and one that does not get the same note.
func TestGuestPageAndAssetsAreHardened(t *testing.T) {
	e := newGuestEnv(t)
	gid, _ := e.open(t, gTokAlice, e.sA)
	check := func(what string, r gResp) {
		t.Helper()
		h := r.header
		if h.Get("Content-Security-Policy") != "default-src 'self'" || h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Referrer-Policy") != "no-referrer" {
			t.Errorf("%s headers = %v", what, h)
		}
	}
	html := e.do("GET", "/g/"+gid, "", nil, "Accept", "text/html,application/xhtml+xml")
	check("page", html)
	if html.code != http.StatusOK || !strings.HasPrefix(html.header.Get("Content-Type"), "text/html") {
		t.Fatalf("page = %d %s", html.code, html.header.Get("Content-Type"))
	}
	lower := strings.ToLower(html.body)
	if strings.Contains(lower, "onclick") || strings.Contains(lower, "style=") || strings.Contains(lower, "<style") {
		t.Errorf("the page has inline style or handlers: %s", html.body)
	}
	for _, tag := range strings.Split(lower, "<script")[1:] {
		if !strings.Contains(strings.SplitN(tag, ">", 2)[0], "src=") {
			t.Errorf("an inline script in the page: <script%s", tag)
		}
	}
	js := e.do("GET", "/g/guest.js", "", nil)
	check("script", js)
	if js.code != http.StatusOK || !strings.Contains(js.header.Get("Content-Type"), "javascript") {
		t.Errorf("script = %d %s", js.code, js.header.Get("Content-Type"))
	}
	css := e.do("GET", "/g/guest.css", "", nil)
	check("style", css)
	if css.code != http.StatusOK || !strings.HasPrefix(css.header.Get("Content-Type"), "text/css") {
		t.Errorf("style = %d %s", css.code, css.header.Get("Content-Type"))
	}

	// The usage note: the same text whether the group exists or not (and for a browser-less client).
	have := e.do("GET", "/g/"+gid, "", nil)
	none := e.do("GET", "/g/gg-does-not-exist", "", nil)
	check("note", have)
	if have.code != http.StatusOK || have.body != none.body || none.code != http.StatusOK {
		t.Errorf("the note differs for an existing and a missing group: %d %q vs %d %q", have.code, have.body, none.code, none.body)
	}
	if !strings.HasPrefix(have.header.Get("Content-Type"), "text/plain") || !strings.Contains(have.body, "https://gofer.test") {
		t.Errorf("note = %s %q", have.header.Get("Content-Type"), have.body)
	}
	// No CORS headers anywhere on the visitor side.
	if cors := have.header.Get("Access-Control-Allow-Origin"); cors != "" {
		t.Errorf("visitor route answers CORS: %q", cors)
	}
}

// TestGuestAttachmentDownloadHeaders: attachments are text/plain, a download, never sniffed.
func TestGuestAttachmentDownloadHeaders(t *testing.T) {
	e := newGuestEnv(t)
	gid, invite := e.open(t, gTokAlice, e.sA)
	tom := e.join(t, gid, invite, "tom")
	up := e.do("POST", "/g/"+gid+"/files?name=page.md", tom, "<script>alert(1)</script>")
	if up.code != http.StatusCreated {
		t.Fatalf("upload = %d %s", up.code, up.body)
	}
	id := up.json(t)["id"].(string)
	for _, c := range []struct{ what, path, tok string }{
		{"visitor", "/g/" + gid + "/files/" + id, tom}, {"owner", "/v1/guest-groups/" + gid + "/files/" + id, gTokAlice},
	} {
		r := e.do("GET", c.path, c.tok, nil)
		h := r.header
		if r.code != http.StatusOK || h.Get("Content-Type") != "text/plain; charset=utf-8" ||
			!strings.HasPrefix(h.Get("Content-Disposition"), "attachment") || !strings.Contains(h.Get("Content-Disposition"), "page.md") ||
			h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Content-Security-Policy") != "default-src 'self'" ||
			h.Get("Referrer-Policy") != "no-referrer" {
			t.Errorf("%s download = %d headers %v", c.what, r.code, h)
		}
	}
}

// TestGuestBodiesAreCapped: every body is read through a size cap.
func TestGuestBodiesAreCapped(t *testing.T) {
	e := newGuestEnv(t)
	gid, invite := e.open(t, gTokAlice, e.sA)
	tom := e.join(t, gid, invite, "tom")
	big := strings.Repeat("a", guestJSONLimit+10)
	if r := e.do("POST", "/g/"+gid+"/messages", tom, `{"text":"`+big+`"}`); r.code != http.StatusRequestEntityTooLarge {
		t.Errorf("an oversized message body = %d, want 413", r.code)
	}
	if r := e.do("POST", "/g/"+gid+"/join", invite, `{"name":"`+strings.Repeat("a", guestSmallLimit+10)+`"}`); r.code != http.StatusRequestEntityTooLarge {
		t.Errorf("an oversized join body = %d, want 413", r.code)
	}
	if r := e.do("POST", "/v1/guest-groups", gTokAlice, `{"title":"`+strings.Repeat("a", guestSmallLimit*4+10)+`","session":"sess-ga"}`); r.code != http.StatusRequestEntityTooLarge {
		t.Errorf("an oversized open body = %d, want 413", r.code)
	}
	if r := e.do("POST", "/g/"+gid+"/files?name=x.md", tom, strings.Repeat("a", 1<<20+guestFileSlack+100)); r.code != http.StatusRequestEntityTooLarge {
		t.Errorf("an oversized upload = %d, want 413", r.code)
	}
}

// TestGuestJoinRateLimitIgnoresForwardedFor: the join limiter is keyed by RemoteAddr, so a visitor
// who varies X-Forwarded-For (or sets it to someone else's address) is still limited.
func TestGuestJoinRateLimitIgnoresForwardedFor(t *testing.T) {
	e := newGuestEnv(t)
	// One group per attempt, so only the per-address budget can stop the run: a visitor who varies
	// X-Forwarded-For must still be one address to the limiter.
	limited := 0
	for i := 0; i < 15; i++ {
		gid, _ := e.open(t, gTokAlice, e.sA)
		r := e.do("POST", "/g/"+gid+"/join", "gi_wrong", map[string]any{"name": "x"}, "X-Forwarded-For", fmt.Sprintf("203.0.113.%d", i+1))
		if r.code == http.StatusTooManyRequests {
			limited++
		}
	}
	if limited == 0 {
		t.Fatal("15 joins from one connection with 15 different X-Forwarded-For values were never limited")
	}
	// Another connection is a separate budget.
	gid2, inv2 := e.open(t, gTokAlice, e.sA)
	rq := httptest.NewRequest("POST", "/g/"+gid2+"/join", strings.NewReader(`{"name":"ok"}`))
	rq.Header.Set("Authorization", "Bearer "+inv2)
	rq.RemoteAddr = "198.51.100.9:4000"
	rec := httptest.NewRecorder()
	e.s.Handler().ServeHTTP(rec, rq)
	if rec.Code != http.StatusOK {
		t.Errorf("a join from another address = %d %s, want 200", rec.Code, rec.Body.String())
	}
}

// TestGuestJoinRecordsTheConnectionAddress: the join event holds RemoteAddr, never the forwarded value.
func TestGuestJoinRecordsTheConnectionAddress(t *testing.T) {
	e := newGuestEnv(t)
	gid, invite := e.open(t, gTokAlice, e.sA)
	rq := httptest.NewRequest("POST", "/g/"+gid+"/join", strings.NewReader(`{"name":"tom"}`))
	rq.Header.Set("Authorization", "Bearer "+invite)
	rq.Header.Set("X-Forwarded-For", "203.0.113.77")
	rq.RemoteAddr = "198.51.100.5:4321"
	rec := httptest.NewRecorder()
	e.s.Handler().ServeHTTP(rec, rq)
	if rec.Code != http.StatusOK {
		t.Fatalf("join = %d %s", rec.Code, rec.Body.String())
	}
	r := e.do("GET", "/v1/guest-groups/"+gid, gTokAlice, nil)
	if !strings.Contains(r.body, "198.51.100.5") || strings.Contains(r.body, "203.0.113.77") {
		t.Errorf("the member's recorded address = %s, want the connection's 198.51.100.5 only", r.body)
	}
}

// TestGuestTokensNeverAppearInLogsOrAudit: after a full flow (successes and 401s), neither the
// log output nor the admin audit holds a token.
func TestGuestTokensNeverAppearInLogsOrAudit(t *testing.T) {
	var logs bytes.Buffer
	var mu sync.Mutex
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&lockedWriter{&mu, &logs}, &slog.HandlerOptions{Level: slog.LevelDebug})))
	defer slog.SetDefault(prev)

	e := newGuestEnv(t)
	gid, invite := e.open(t, gTokAlice, e.sA)
	tom := e.join(t, gid, invite, "tom")
	e.do("POST", "/g/"+gid+"/messages", tom, map[string]any{"text": "hello"})
	e.do("GET", "/g/"+gid+"/messages", tom)
	e.do("GET", "/g/"+gid+"/messages", "gm_not-a-real-token-1234")
	e.do("POST", "/g/"+gid+"/join", "gi_not-a-real-invite-1234", map[string]any{"name": "x"})
	e.do("POST", "/g/"+gid+"/leave", tom, nil)
	rows := auditRows(t, e.s)
	var all strings.Builder
	for _, r := range rows {
		fmt.Fprintf(&all, "%+v\n", r)
	}
	mu.Lock()
	all.WriteString(logs.String())
	mu.Unlock()
	for _, secret := range []string{tom, invite, "gm_not-a-real-token-1234", "gi_not-a-real-invite-1234"} {
		if strings.Contains(all.String(), secret) {
			t.Errorf("a token reached the logs or the audit: %q", secret)
		}
	}
	// The visitor's actions are audited without them: the join and the leave are rows, the message send is not (NoAudit).
	var sawJoin, sawMessage bool
	for _, r := range rows {
		sawJoin = sawJoin || r.Route == "POST /g/{group}/join"
		sawMessage = sawMessage || r.Route == "POST /g/{group}/messages"
	}
	if !sawJoin || sawMessage {
		t.Errorf("audit rows: join=%v message=%v, want the join recorded and the message send exempt", sawJoin, sawMessage)
	}
}

type lockedWriter struct {
	mu *sync.Mutex
	b  *bytes.Buffer
}

func (w *lockedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.Write(p)
}

// TestGuestViewTicketFlow: a member trades the token for a one-time ticket, the page trades the
// ticket for a session token that reads the same conversation, and the ticket works once.
func TestGuestViewTicketFlow(t *testing.T) {
	e := newGuestEnv(t)
	gid, invite := e.open(t, gTokAlice, e.sA)
	tom := e.join(t, gid, invite, "tom")
	e.do("POST", "/g/"+gid+"/messages", tom, map[string]any{"text": "mine"})
	tk := e.do("POST", "/g/"+gid+"/view-ticket", tom, nil)
	if tk.code != http.StatusOK {
		t.Fatalf("view-ticket = %d %s", tk.code, tk.body)
	}
	ticket := tk.json(t)["ticket"].(string)
	if u, _ := tk.json(t)["url"].(string); !strings.HasSuffix(u, "/g/"+gid+"#"+ticket) {
		t.Errorf("url = %q", u)
	}
	// The ticket is not a member token.
	if r := e.do("GET", "/g/"+gid+"/messages", ticket); r.code != http.StatusUnauthorized {
		t.Errorf("a ticket used as a member token = %d, want 401", r.code)
	}
	s1 := e.do("POST", "/g/"+gid+"/session", ticket, nil)
	if s1.code != http.StatusOK {
		t.Fatalf("session = %d %s", s1.code, s1.body)
	}
	sess := s1.json(t)["token"].(string)
	if r := e.do("GET", "/g/"+gid+"/messages", sess); r.code != http.StatusOK || !strings.Contains(r.body, "mine") {
		t.Errorf("the session token reads %d %s", r.code, r.body)
	}
	if r := e.do("POST", "/g/"+gid+"/session", ticket, nil); r.code != http.StatusUnauthorized {
		t.Errorf("a second redemption = %d, want 401", r.code)
	}
	// The owner side can mint one for a member too, but only the owner (job credential: 403 is in the route table test).
	if r := e.do("POST", "/v1/guest-groups/"+gid+"/view-ticket", gTokAlice, map[string]any{"member": "tom"}); r.code != http.StatusOK {
		t.Errorf("owner view-ticket = %d %s", r.code, r.body)
	}
}

// TestGuestWakeLetterShowsTheVisitorByName: the mailbox view shows the wake letter as
// 「访客 <名字>（<组标题>）」, not as the raw id.
func TestGuestWakeLetterShowsTheVisitorByName(t *testing.T) {
	e := newGuestEnv(t)
	gid, invite := e.open(t, gTokAlice, e.sA)
	tom := e.join(t, gid, invite, "tom")
	if r := e.do("POST", "/g/"+gid+"/messages", tom, map[string]any{"text": "ping"}); r.code != http.StatusCreated {
		t.Fatalf("post = %d %s", r.code, r.body)
	}
	r := e.do("GET", "/v1/mail", gTokAlice, nil, "Accept-Language", "zh-CN")
	if r.code != http.StatusOK || !strings.Contains(r.body, "访客 tom（design review）") {
		t.Fatalf("mail list = %d %s, want the label 访客 tom（design review）", r.code, r.body)
	}
	r = e.do("GET", "/v1/mail/conversations", gTokAlice, nil, "Accept-Language", "en")
	if !strings.Contains(r.body, "Guest tom (design review)") {
		t.Errorf("conversations = %s, want the English label", r.body)
	}
}

// TestServerReadHeaderTimeout: the server sets ReadHeaderTimeout (10s) so a slow-header connection
// cannot hold a slot.
func TestServerReadHeaderTimeout(t *testing.T) {
	if serverReadHeaderTimeout != 10*time.Second {
		t.Fatalf("serverReadHeaderTimeout = %s, want 10s", serverReadHeaderTimeout)
	}
	s := newTestServer(t, "", true)
	srv := s.newHTTPServer(":0")
	if srv.ReadHeaderTimeout != serverReadHeaderTimeout {
		t.Errorf("http.Server.ReadHeaderTimeout = %s", srv.ReadHeaderTimeout)
	}
}

// TestGuestLongPollRoutesAreNeverSlow: the long poll and the websocket are on the slow-request exemption list.
func TestGuestLongPollRoutesAreNeverSlow(t *testing.T) {
	for _, route := range []string{"/g/:group/messages", "/g/:group/ws"} {
		if _, ok := neverSlowRoutes[route]; !ok {
			t.Errorf("%s is not in neverSlowRoutes", route)
		}
	}
}
