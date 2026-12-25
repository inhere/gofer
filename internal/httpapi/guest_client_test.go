package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/inhere/gofer/internal/guest/guestclient"
	"github.com/inhere/gofer/internal/guest/page"
	"github.com/inhere/gofer/internal/testutil/wait"
)

// TestGuestClientAgainstTheRealServer: the visitor library on the real routes — join with an
// invite link, send with an attachment, receive the owner's reply over the websocket, download the
// owner's attachment, trade the token for a one-time view ticket, leave.
func TestGuestClientAgainstTheRealServer(t *testing.T) {
	t.Parallel()
	e := newGuestEnv(t)
	ts := httptest.NewServer(e.s.Handler())
	defer ts.Close()
	gid, invite := e.open(t, gTokAlice, e.sA)
	link := ts.URL + "/g/" + gid + "#" + invite

	ctx, cancel := context.WithTimeout(context.Background(), wait.Timeout(t, 30*time.Second))
	defer cancel()
	c := guestclient.New(guestclient.Options{Dir: filepath.Join(t.TempDir(), "gofer-guest")})
	st, err := c.Join(ctx, link, "tom")
	if err != nil {
		t.Fatalf("Join: %v", err)
	}
	if st.Name != "tom" || st.Group != gid || !strings.HasPrefix(st.Token, "gm_") {
		t.Fatalf("state = %+v", st)
	}
	// The invite is reusable by other visitors but a replayed name gets a suffix, never a collision.
	if st2, err := guestclient.New(guestclient.Options{Dir: t.TempDir()}).Join(ctx, link, "tom"); err != nil || st2.Name == "tom" {
		t.Errorf("a second visitor named tom: %+v, %v", st2, err)
	}
	s, err := c.Open("")
	if err != nil {
		t.Fatal(err)
	}
	notes := filepath.Join(t.TempDir(), "notes.md")
	if err := os.WriteFile(notes, []byte("# notes from tom"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Send(ctx, "here are the notes", []string{notes}); err != nil {
		t.Fatalf("Send: %v", err)
	}
	// The owner reads it, with the file, and replies with a file.
	r := e.do("GET", "/v1/guest-groups/"+gid+"/messages?member=tom", gTokAlice, nil)
	if !strings.Contains(r.body, "here are the notes") || !strings.Contains(r.body, "notes.md") {
		t.Fatalf("owner view = %s", r.body)
	}
	of := e.do("POST", "/v1/guest-groups/"+gid+"/files?member=tom&name=answer.md", gTokAlice, "# answer")
	if of.code != http.StatusCreated {
		t.Fatalf("owner upload = %d %s", of.code, of.body)
	}
	ofID := of.json(t)["id"].(string)
	go func() {
		time.Sleep(50 * time.Millisecond)
		e.do("POST", "/v1/guest-groups/"+gid+"/reply", gTokAlice, map[string]any{"member": "tom", "text": "got them", "files": []string{ofID}})
	}()
	got, err := s.Wait(ctx, 20*time.Second)
	if err != nil || len(got) != 1 || got[0].Text != "got them" || len(got[0].Files) != 1 {
		t.Fatalf("Wait = %+v, %v", got, err)
	}
	var sb strings.Builder
	if name, err := s.Get(ctx, got[0].Files[0].ID, &sb); err != nil || name != "answer.md" || sb.String() != "# answer" {
		t.Errorf("Get = %q %q %v", name, sb.String(), err)
	}
	// The conversation as a list.
	if all, err := s.List(ctx, 0); err != nil || len(all) != 2 {
		t.Errorf("List = %+v, %v", all, err)
	}

	// view: the URL carries a one-time ticket, not the member token; redeeming it twice fails.
	u, err := s.ViewURL(ctx)
	if err != nil {
		t.Fatalf("ViewURL: %v", err)
	}
	base, ticket, ok := strings.Cut(u, "#")
	if !ok || !strings.HasPrefix(ticket, "gv_") || base != ts.URL+"/g/"+gid || strings.Contains(u, st.Token) {
		t.Fatalf("view url = %q", u)
	}
	if r := e.do("POST", "/g/"+gid+"/session", ticket); r.code != http.StatusOK {
		t.Fatalf("redeeming the ticket = %d %s", r.code, r.body)
	}
	if r := e.do("POST", "/g/"+gid+"/session", ticket); r.code != http.StatusUnauthorized {
		t.Errorf("redeeming the ticket again = %d, want 401", r.code)
	}

	if err := s.Leave(ctx); err != nil {
		t.Fatalf("Leave: %v", err)
	}
	if r := e.do("GET", "/g/"+gid+"/messages", st.Token); r.code != http.StatusGone {
		t.Errorf("the token after Leave = %d, want 410", r.code)
	}
	if _, err := c.Open(""); err == nil {
		t.Error("the state survived Leave")
	}
}

// TestGuestClientWaitEndsWhenTheGroupCloses: a waiting client hears the close as ErrGone.
func TestGuestClientWaitEndsWhenTheGroupCloses(t *testing.T) {
	t.Parallel()
	e := newGuestEnv(t)
	ts := httptest.NewServer(e.s.Handler())
	defer ts.Close()
	gid, invite := e.open(t, gTokAlice, e.sA)
	ctx, cancel := context.WithTimeout(context.Background(), wait.Timeout(t, 30*time.Second))
	defer cancel()
	c := guestclient.New(guestclient.Options{Dir: t.TempDir()})
	if _, err := c.Join(ctx, ts.URL+"/g/"+gid+"#"+invite, "tom"); err != nil {
		t.Fatal(err)
	}
	s, _ := c.Open("")
	go func() {
		time.Sleep(50 * time.Millisecond)
		e.do("POST", "/v1/guest-groups/"+gid+"/close", gTokAlice, map[string]any{})
	}()
	if _, err := s.Wait(ctx, 20*time.Second); !isGone(err) {
		t.Errorf("Wait on a group that closes = %v, want ErrGone", err)
	}
}

func isGone(err error) bool {
	return err != nil && strings.Contains(err.Error(), "410")
}

// TestGuestPageScriptHandlesTokensSafely: static checks of the embedded page script — the
// obligations of the visitor page that a server test can see: the script served is the embedded
// one, the fragment is wiped before anything else, an invite token only opens a form, the member
// token has a key of its own, and nothing is rendered as markup.
func TestGuestPageScriptHandlesTokensSafely(t *testing.T) {
	t.Parallel()
	e := newGuestEnv(t)
	js := string(page.JS)
	if r := e.do("GET", "/g/guest.js", ""); r.body != js {
		t.Error("the script served is not the embedded page script")
	}
	for _, banned := range []string{"innerHTML", "outerHTML", "insertAdjacentHTML", "document.write", "eval(", "new Function", "localStorage",
		"gofer-token", "URLSearchParams", "document.cookie"} {
		if strings.Contains(js, banned) {
			t.Errorf("guest.js contains %q", banned)
		}
	}
	read := strings.Index(js, "location.hash")
	wipe := strings.Index(js, "history.replaceState")
	if read < 0 || wipe < 0 || wipe < read {
		t.Fatalf("guest.js must read location.hash and then wipe it with history.replaceState (read=%d wipe=%d)", read, wipe)
	}
	// Between reading the fragment and wiping it nothing else may run (no request, no storage).
	between := js[read:wipe]
	for _, call := range []string{"fetch(", "request(", "sessionStorage", "setTimeout"} {
		if strings.Contains(between, call) {
			t.Errorf("guest.js does %q between reading and wiping the fragment", call)
		}
	}
	if !strings.Contains(js, "sessionStorage") || !strings.Contains(js, "guest-chat-member:") {
		t.Error("the member token is not kept in sessionStorage under the page's own key")
	}
	// The invite token joins nothing by itself: the join request exists only inside the submit handler.
	if strings.Count(js, "'/join'") != 1 {
		t.Fatalf("guest.js sends the join request in %d places, want exactly one", strings.Count(js, "'/join'"))
	}
	if submit, join := strings.Index(js, "addEventListener('submit'"), strings.Index(js, "'/join'"); submit < 0 || join < submit {
		t.Error("the join request is not inside the join form's submit handler")
	}
	if !strings.Contains(js, "textContent") {
		t.Error("guest.js does not render with textContent")
	}
	// No inline script or style in the page that loads it.
	html := strings.ToLower(string(page.HTML))
	if strings.Contains(html, "<style") || strings.Contains(html, " style=") || strings.Contains(html, "javascript:") {
		t.Errorf("guest.html has inline style or a javascript: URL: %s", page.HTML)
	}
}
