package httpapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/inhere/gofer/internal/guest"
	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/mail"
	"github.com/inhere/gofer/internal/testutil/wait"
)

// guestClock is the guest service's clock in the end-to-end test: each visitor message moves it
// forward so the per-minute message budget does not stand in the way of the wake-coalescing check.
type guestClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *guestClock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *guestClock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// curlDo is a request over a real connection, the way a visitor's curl would send it.
func curlDo(t *testing.T, method, url, token string, body []byte, contentType string) (int, string) {
	t.Helper()
	rq, err := http.NewRequest(method, url, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		rq.Header.Set("Authorization", "Bearer "+token)
	}
	if contentType != "" {
		rq.Header.Set("Content-Type", contentType)
	}
	resp, err := http.DefaultClient.Do(rq)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(raw)
}

func curlJSON(t *testing.T, method, url, token string, v any) (int, string) {
	t.Helper()
	raw, _ := json.Marshal(v)
	return curlDo(t, method, url, token, raw, "application/json")
}

// TestGuestEndToEnd walks the whole guest chat on one server (plan T7): open → join over HTTP →
// a 64 KB message with a 1 MB attachment → the bound session's wake letter → a burst that keeps a
// single letter in flight → the owner reads and replies while a job of the bound session is
// refused → a member cannot cite another member's file → the visitor's long poll gets the reply →
// closing ends the poll with 410.
func TestGuestEndToEnd(t *testing.T) {
	t.Parallel()
	e := newGuestEnv(t)
	clk := &guestClock{t: time.Now()}
	e.s.SetGuest(guest.New(guest.Config{Store: e.s.jobs.Meta(), Mailer: e.s.mail, Dir: t.TempDir(), Now: clk.now}), e.cfg.get)
	srv := httptest.NewServer(e.s.Handler())
	t.Cleanup(srv.Close)

	// Open as the owner, bound to the owner's session.
	gid, invite := e.open(t, gTokAlice, e.sA)

	// Join the way the usage text tells an agent to: curl, the invite token in the header.
	code, body := curlJSON(t, "POST", srv.URL+"/g/"+gid+"/join", invite, map[string]any{"name": "tom"})
	if code != http.StatusOK {
		t.Fatalf("join = %d %s", code, body)
	}
	var self struct{ Member, Token string }
	if err := json.Unmarshal([]byte(body), &self); err != nil || self.Token == "" || self.Member == "" {
		t.Fatalf("join body %s: %v", body, err)
	}
	tom := self.Token

	// A 1 MB attachment and a 64 KB message citing it.
	attach := bytes.Repeat([]byte("a"), 1<<20)
	code, body = curlDo(t, "POST", srv.URL+"/g/"+gid+"/files?name=big.txt", tom, attach, "application/octet-stream")
	if code != http.StatusCreated {
		t.Fatalf("1 MB upload = %d %s", code, body)
	}
	var up struct{ ID string }
	_ = json.Unmarshal([]byte(body), &up)
	text := "BEGIN " + strings.Repeat("x", 64<<10-len("BEGIN "))
	code, body = curlJSON(t, "POST", srv.URL+"/g/"+gid+"/messages", tom, map[string]any{"text": text, "files": []string{up.ID}})
	if code != http.StatusCreated {
		t.Fatalf("64 KB message = %d %s", code, body[:min(len(body), 300)])
	}

	// The bound session gets one wake letter: an excerpt and the command to read the rest.
	store := e.s.jobs.Meta()
	letters := func() []jobstore.Mail {
		t.Helper()
		ls, err := store.ListMail(jobstore.ListMailOpts{FromKind: jobstore.MailKindGuest,
			FromID: mail.GuestLetterID(gid, self.Member), ToKind: jobstore.MailKindSession, ToID: e.sA})
		if err != nil {
			t.Fatal(err)
		}
		return ls
	}
	ls := letters()
	if len(ls) != 1 {
		t.Fatalf("wake letters after the first message = %d, want 1", len(ls))
	}
	if !strings.Contains(ls[0].Body, "BEGIN") || !strings.Contains(ls[0].Body, "gofer guest show") || len(ls[0].Body) > mail.GuestLetterMaxBytes {
		t.Errorf("wake letter (len %d) lacks the excerpt or the command:\n%s", len(ls[0].Body), ls[0].Body[:min(len(ls[0].Body), 400)])
	}
	if strings.Contains(ls[0].Body, strings.Repeat("x", 4000)) {
		t.Errorf("the wake letter carries the whole message, not an excerpt")
	}

	// 40 more messages while that letter is in flight: still a single letter.
	for i := range 40 {
		clk.add(3 * time.Second)
		if code, body := curlJSON(t, "POST", srv.URL+"/g/"+gid+"/messages", tom, map[string]any{"text": fmt.Sprintf("burst %d", i)}); code != http.StatusCreated {
			t.Fatalf("burst %d = %d %s", i, code, body)
		}
	}
	if ls := letters(); len(ls) != 1 {
		t.Fatalf("wake letters after 41 messages = %d, want 1 (one in flight per member)", len(ls))
	}

	// The owner (with the bound session's header) reads and replies; a job credential started from
	// that very session is refused on both.
	if r := e.do("GET", "/v1/guest-groups/"+gid+"/messages?member=tom", gTokAlice, nil, sessionHeader, e.sA); r.code != http.StatusOK || !strings.Contains(r.body, "burst 39") {
		t.Fatalf("owner read = %d %.300s", r.code, r.body)
	}
	if r := e.do("GET", "/v1/guest-groups/"+gid+"/messages?member=tom", e.tokJob, nil, sessionHeader, e.sA); r.code != http.StatusForbidden {
		t.Errorf("job credential read = %d, want 403", r.code)
	}
	if r := e.do("POST", "/v1/guest-groups/"+gid+"/reply", e.tokJob, map[string]any{"member": "tom", "text": "from a job"}, sessionHeader, e.sA); r.code != http.StatusForbidden {
		t.Errorf("job credential reply = %d, want 403", r.code)
	}

	// Member B cannot cite tom's files in a message of their own: neither the sent one nor one tom
	// uploaded and has not sent yet (only the ownership check stands between ann and that one).
	code, body = curlDo(t, "POST", srv.URL+"/g/"+gid+"/files?name=draft.txt", tom, []byte("draft"), "application/octet-stream")
	if code != http.StatusCreated {
		t.Fatalf("draft upload = %d %s", code, body)
	}
	var draft struct{ ID string }
	_ = json.Unmarshal([]byte(body), &draft)
	ann := e.join(t, gid, invite, "ann")
	for _, fid := range []string{up.ID, draft.ID} {
		if code, body := curlJSON(t, "POST", srv.URL+"/g/"+gid+"/messages", ann, map[string]any{"text": "look", "files": []string{fid}}); code == http.StatusCreated {
			t.Errorf("ann citing tom's file %s = %d %s, want a refusal", fid, code, body)
		}
	}

	// The visitor's long poll returns with the owner's reply.
	_, cur := curlDo(t, "GET", srv.URL+"/g/"+gid+"/messages", tom, nil, "")
	var listed struct {
		Messages []struct{ ID int64 } `json:"messages"`
	}
	if err := json.Unmarshal([]byte(cur), &listed); err != nil || len(listed.Messages) == 0 {
		t.Fatalf("visitor list: %v %.200s", err, cur)
	}
	after := listed.Messages[len(listed.Messages)-1].ID
	type res struct {
		code int
		body string
	}
	got := make(chan res, 1)
	poll := func(after int64) {
		c, b := curlDo(t, "GET", fmt.Sprintf("%s/g/%s/messages?after=%d&wait=30", srv.URL, gid, after), tom, nil, "")
		got <- res{c, b}
	}
	go poll(after)
	time.Sleep(50 * time.Millisecond) // let the poll register; the assertion does not depend on it
	if r := e.do("POST", "/v1/guest-groups/"+gid+"/reply", gTokAlice, map[string]any{"member": "tom", "text": "got it, thanks"}, sessionHeader, e.sA); r.code != http.StatusCreated {
		t.Fatalf("owner reply = %d %s", r.code, r.body)
	}
	var reply res
	select {
	case reply = <-got:
	case <-time.After(wait.Timeout(t, 10*time.Second)):
		t.Fatal("the long poll did not return after the reply")
	}
	if reply.code != http.StatusOK || !strings.Contains(reply.body, "got it, thanks") {
		t.Fatalf("long poll = %d %s", reply.code, reply.body)
	}
	_ = json.Unmarshal([]byte(reply.body), &listed)
	after = listed.Messages[len(listed.Messages)-1].ID

	// Closing the group ends a waiting poll with 410.
	go poll(after)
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
