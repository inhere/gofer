package httpapi

import (
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/inhere/gofer/internal/authz"
	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/jobstore"
)

// Letters of a guest group (from_kind guest, design 2026-12-09-guest-chat): the wake reminders
// and notices a visitor's message causes. They are visible to the caller that opened the group
// and to root only — the mailbox's "others" permission does not reach them — and they cannot be
// answered with mail reply.

const guestFrom = "gg-test/gm-1"

func guestLetterFor(t *testing.T, e *mailEnv, owner, session string) int64 {
	t.Helper()
	return e.letter(t, jobstore.MailInput{FromKind: jobstore.MailKindGuest, FromID: guestFrom, FromCaller: owner,
		ToAddress: "session:" + session, ToKind: jobstore.MailKindSession, ToID: session, Body: "tom has 1 unread"})
}

func listIDs(t *testing.T, body string) map[int64]bool {
	t.Helper()
	var out struct {
		Mail []mailView `json:"mail"`
	}
	mailDecode(t, body, &out)
	ids := map[int64]bool{}
	for _, m := range out.Mail {
		ids[m.ID] = true
	}
	return ids
}

func TestGuestLetterVisibleToOwnerAndRootOnly(t *testing.T) {
	t.Parallel()
	e := newMailEnv(t)
	// Everybody holds the "others" permissions: they must not open this door.
	e.grant(authz.PermSessionReplyOthers, authz.PermJobReadOthers, authz.PermSessionReadOthers)
	guest := guestLetterFor(t, e, "alice", e.sA)
	plain := e.letter(t, jobstore.MailInput{FromKind: jobstore.MailKindCaller, FromCaller: "alice",
		ToAddress: "session:" + e.sA, ToKind: jobstore.MailKindSession, ToID: e.sA, Body: "ordinary"})
	path := func(id int64) string { return "/v1/mail/" + strconv.FormatInt(id, 10) }

	// The owner reads it, in the letter view as a guest letter.
	if code, body := e.req(t, mailTokAlice, "", "GET", path(guest), nil); code != http.StatusOK ||
		!strings.Contains(body, `"kind":"guest"`) || !strings.Contains(body, guestFrom) {
		t.Fatalf("owner GET = %d %s", code, body)
	}
	// Control: the same permission lets bob read an ordinary letter of alice's, so the refusal
	// below is the guest rule and not a missing grant.
	if code, body := e.req(t, mailTokBob, "", "GET", path(plain), nil); code != http.StatusOK {
		t.Fatalf("control: bob reading an ordinary letter with the others permission = %d %s", code, body)
	}
	for _, who := range []struct{ name, tok string }{{"bob", mailTokBob}, {"dave", mailTokDave}} {
		if code, body := e.req(t, who.tok, "", "GET", path(guest), nil); code != http.StatusForbidden {
			t.Errorf("%s reading a guest letter = %d %s, want 403", who.name, code, body)
		}
	}
	// A job credential of the owner (its source session is the bound one) does not read it either.
	if code, body := e.req(t, e.tokSrc, "", "GET", path(guest), nil); code != http.StatusForbidden {
		t.Errorf("job credential reading a guest letter = %d %s, want 403", code, body)
	}

	// Listing: the owner sees it, the others do not — whatever box they ask for.
	_, ownerList := e.req(t, mailTokAlice, "", "GET", "/v1/mail", nil)
	if ids := listIDs(t, ownerList); !ids[guest] || !ids[plain] {
		t.Fatalf("owner's list = %s, want both letters", ownerList)
	}
	for _, q := range []string{"/v1/mail", "/v1/mail?box=in", "/v1/mail?box=out"} {
		_, body := e.req(t, mailTokBob, "", "GET", q, nil)
		if ids := listIDs(t, body); ids[guest] {
			t.Errorf("bob's %s lists the guest letter: %s", q, body)
		}
	}
	// The conversation aggregation counts the same letters: the guest pair exists for the owner
	// (apart from every other conversation) and not for bob.
	_, convs := e.req(t, mailTokAlice, "", "GET", "/v1/mail/conversations", nil)
	cv := convOf(t, convs, "guest:"+guestFrom, "session:"+e.sA)
	if cv.Count != 1 || cv.A.Kind != jobstore.MailKindGuest && cv.B.Kind != jobstore.MailKindGuest {
		t.Fatalf("owner's guest conversation = %+v", cv)
	}
	if _, bobConvs := e.req(t, mailTokBob, "", "GET", "/v1/mail/conversations", nil); strings.Contains(bobConvs, "guest:") {
		t.Fatalf("bob sees a guest conversation: %s", bobConvs)
	}
}

func TestGuestLetterCannotBeAnsweredWithMailReply(t *testing.T) {
	t.Parallel()
	e := newMailEnv(t)
	e.grant(authz.PermSessionReplyOthers)
	id := guestLetterFor(t, e, "alice", e.sA)
	code, body := e.req(t, mailTokAlice, e.sA, "POST", "/v1/mail/"+strconv.FormatInt(id, 10)+"/reply", map[string]any{"body": "thanks"})
	if code != http.StatusConflict || !strings.Contains(body, "gofer guest reply") {
		t.Fatalf("mail reply to a guest letter = %d %s, want 409 pointing at gofer guest reply", code, body)
	}
	// Nor can anything be sent to a guest address.
	code, body = e.req(t, mailTokAlice, e.sA, "POST", "/v1/mail", map[string]any{"to": "guest:" + guestFrom, "body": "hi"})
	if code != http.StatusBadRequest {
		t.Fatalf("mail send to guest: = %d %s, want 400", code, body)
	}
}

func TestGuestLetterVisibleToRoot(t *testing.T) {
	t.Parallel()
	s := recordingServerWith(t, config.ServerConfig{Callers: []config.CallerConfig{
		{ID: "alice", Token: mailTokAlice},
		{ID: "root", Token: "tok-m-root", CanAdmin: true},
	}}, nil)
	e := &mailEnv{s: s}
	if _, err := s.jobs.Meta().UpsertAgentSession(jobstore.AgentSession{SessionID: "sess-r", ProjectKey: "p1", CallerID: "alice",
		State: jobstore.SessionIdle, Agent: "claude", Runner: "local", Cwd: "."}); err != nil {
		t.Fatal(err)
	}
	id := guestLetterFor(t, e, "alice", "sess-r")
	path := "/v1/mail/" + strconv.FormatInt(id, 10)
	if code, body := e.req(t, "tok-m-root", "", "GET", path, nil); code != http.StatusOK {
		t.Fatalf("root reading a guest letter = %d %s", code, body)
	}
	if code, body := e.req(t, mailTokAlice, "", "GET", path, nil); code != http.StatusOK {
		t.Fatalf("owner reading a guest letter = %d %s", code, body)
	}
	_, list := e.req(t, "tok-m-root", "", "GET", "/v1/mail", nil)
	if !listIDs(t, list)[id] {
		t.Fatalf("root's list lacks the guest letter: %s", list)
	}
}
