package guestclient

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeServer is a minimal stand-in for the /g/* routes: enough to drive the client's calls and to
// see what it sends. It has no websocket route, so Wait takes the long-poll fallback.
type fakeServer struct {
	mu       sync.Mutex
	msgs     []Message
	files    map[string]string
	seenAuth []string
	gone     bool
	srv      *httptest.Server
}

const (
	fakeInvite = "gi_invite"
	fakeMember = "gm_member"
)

func newFake(t *testing.T) *fakeServer {
	t.Helper()
	f := &fakeServer{files: map[string]string{}}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /g/gg-test/join", func(w http.ResponseWriter, r *http.Request) {
		f.note(r)
		if r.Header.Get("Authorization") != "Bearer "+fakeInvite {
			http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
			return
		}
		var body struct{ Name string }
		_ = json.NewDecoder(r.Body).Decode(&body)
		_ = json.NewEncoder(w).Encode(map[string]any{"group": "gg-test", "title": "design review", "expires_at": 4102444800,
			"member": "gm-1", "name": body.Name + "-2", "token": fakeMember})
	})
	member := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			f.note(r)
			if r.Header.Get("Authorization") != "Bearer "+fakeMember {
				http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
				return
			}
			f.mu.Lock()
			gone := f.gone
			f.mu.Unlock()
			if gone {
				http.Error(w, `{"error":"gone"}`, http.StatusGone)
				return
			}
			h(w, r)
		}
	}
	mux.HandleFunc("POST /g/gg-test/messages", member(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Text  string   `json:"text"`
			Files []string `json:"files"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.add("in", body.Text)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": f.last()})
	}))
	mux.HandleFunc("GET /g/gg-test/messages", member(func(w http.ResponseWriter, r *http.Request) {
		after := int64(0)
		if v := r.URL.Query().Get("after"); v != "" {
			after, _ = parseInt(v)
		}
		deadline := time.Now().Add(1500 * time.Millisecond)
		for {
			if out := f.after(after); len(out) > 0 || r.URL.Query().Get("wait") == "" || time.Now().After(deadline) {
				_ = json.NewEncoder(w).Encode(map[string]any{"messages": out})
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}))
	mux.HandleFunc("POST /g/gg-test/files", member(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.files["gf-1"] = string(raw)
		f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(FileRef{ID: "gf-1", Name: r.URL.Query().Get("name"), Size: int64(len(raw))})
	}))
	mux.HandleFunc("GET /g/gg-test/files/{id}", member(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		body, ok := f.files[r.PathValue("id")]
		f.mu.Unlock()
		if !ok {
			http.Error(w, `{"error":"not found"}`, http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Disposition", `attachment; filename="notes.md"`)
		_, _ = io.WriteString(w, body)
	}))
	mux.HandleFunc("POST /g/gg-test/leave", member(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"left":true}`)
	}))
	mux.HandleFunc("POST /g/gg-test/view-ticket", member(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"ticket":"gv_once","expires_in":60}`)
	}))
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func parseInt(s string) (int64, error) {
	var n int64
	for _, r := range s {
		n = n*10 + int64(r-'0')
	}
	return n, nil
}

func (f *fakeServer) note(r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seenAuth = append(f.seenAuth, r.Method+" "+r.URL.String()+" auth="+r.Header.Get("Authorization"))
}

func (f *fakeServer) add(dir, text string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.msgs = append(f.msgs, Message{ID: int64(len(f.msgs) + 1), Dir: dir, Text: text, At: 1})
}

func (f *fakeServer) last() int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return int64(len(f.msgs))
}

func (f *fakeServer) after(id int64) []Message {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []Message
	for _, m := range f.msgs {
		if m.ID > id {
			out = append(out, m)
		}
	}
	return out
}

func (f *fakeServer) link() string { return f.srv.URL + "/g/gg-test#" + fakeInvite }

func TestParseLink(t *testing.T) {
	ok := []struct{ raw, base, group, tok string }{
		{"https://host:8080/g/gg-abc#gi_tok", "https://host:8080", "gg-abc", "gi_tok"},
		{"http://10.0.0.2/g/gg-abc/#gi_tok", "http://10.0.0.2", "gg-abc", "gi_tok"},
		{"https://host/proxy/gofer/g/gg-abc#gi_tok", "https://host/proxy/gofer", "gg-abc", "gi_tok"},
		{"  https://host/g/gg-abc#gi_tok\n", "https://host", "gg-abc", "gi_tok"},
		// cmd.exe passes single quotes through; chat clients wrap links in <...>.
		{"'http://10.0.0.2:8767/g/gg-abc#gi_tok'", "http://10.0.0.2:8767", "gg-abc", "gi_tok"},
		{`"https://host/g/gg-abc#gi_tok"`, "https://host", "gg-abc", "gi_tok"},
		{"<https://host/g/gg-abc#gi_tok>", "https://host", "gg-abc", "gi_tok"},
	}
	for _, c := range ok {
		got, err := ParseLink(c.raw)
		if err != nil || got.Base != c.base || got.Group != c.group || got.Token != c.tok {
			t.Errorf("ParseLink(%q) = %+v, %v; want %s %s %s", c.raw, got, err, c.base, c.group, c.tok)
		}
	}
	for _, bad := range []string{"", "host/g/gg-abc#gi_x", "ftp://host/g/gg-abc#gi_x", "https://host/g/gg-abc", "https://host/v1/jobs#gi_x",
		"https://host/g/../../etc#gi_x", "https://host/g/gg abc#gi_x", "https://host/g/#gi_x"} {
		if got, err := ParseLink(bad); err == nil {
			t.Errorf("ParseLink(%q) = %+v, want an error", bad, got)
		}
	}
}

// TestJoinSendWaitGetLeave walks the whole visitor path against the stand-in server.
func TestJoinSendWaitGetLeave(t *testing.T) {
	f := newFake(t)
	dir := filepath.Join(t.TempDir(), "gofer-guest") // created by the client
	c := New(Options{Dir: dir})
	ctx := context.Background()

	st, err := c.Join(ctx, f.link(), "tom")
	if err != nil {
		t.Fatalf("Join: %v", err)
	}
	if st.Name != "tom-2" || st.Group != "gg-test" || st.Token != fakeMember || st.Server != f.srv.URL {
		t.Fatalf("state = %+v", st)
	}
	// The state file holds the token, readable by the user alone.
	path := filepath.Join(dir, "gg-test.json")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("no state file: %v", err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Errorf("state file mode = %v, want 0600", info.Mode().Perm())
	}
	if dinfo, _ := os.Stat(dir); runtime.GOOS != "windows" && dinfo.Mode().Perm()&0o077 != 0 {
		t.Errorf("state directory mode = %v, want no group / other access", dinfo.Mode().Perm())
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Errorf("the state directory holds %d entries after a join, want just the state file", len(entries))
	}

	s, err := c.Open("")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	notes := filepath.Join(t.TempDir(), "notes.md")
	if err := os.WriteFile(notes, []byte("# notes"), 0o600); err != nil {
		t.Fatal(err)
	}
	if id, err := s.Send(ctx, "hello", []string{notes}); err != nil || id != 1 {
		t.Fatalf("Send = %d, %v", id, err)
	}
	// Wait skips the visitor's own message and returns when the other side writes.
	go func() {
		time.Sleep(100 * time.Millisecond)
		f.add("out", "welcome")
	}()
	got, err := s.Wait(ctx, 10*time.Second)
	if err != nil || len(got) != 1 || got[0].Text != "welcome" || got[0].Dir != "out" {
		t.Fatalf("Wait = %+v, %v", got, err)
	}
	// The position was saved: a second Wait times out empty instead of repeating.
	got, err = s.Wait(ctx, 1500*time.Millisecond)
	if err != nil || len(got) != 0 {
		t.Fatalf("second Wait = %+v, %v, want a quiet timeout", got, err)
	}
	if st2, _ := c.Pick("gg-test"); st2.LastRead != 2 {
		t.Errorf("saved LastRead = %d, want 2", st2.LastRead)
	}
	if all, err := s.List(ctx, 0); err != nil || len(all) != 2 {
		t.Errorf("List = %+v, %v", all, err)
	}
	var buf strings.Builder
	name, err := s.Get(ctx, "gf-1", &buf)
	if err != nil || name != "notes.md" || buf.String() != "# notes" {
		t.Errorf("Get = %q %q %v", name, buf.String(), err)
	}
	if u, err := s.ViewURL(ctx); err != nil || u != f.srv.URL+"/g/gg-test#gv_once" {
		t.Errorf("ViewURL = %q, %v", u, err)
	}
	if err := s.Leave(ctx); err != nil {
		t.Fatalf("Leave: %v", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the state file survived Leave: %v", err)
	}
	if _, err := c.Open(""); !errors.Is(err, ErrNoState) {
		t.Errorf("Open after Leave = %v, want ErrNoState", err)
	}
	// The token travelled only in the Authorization header: no request URL carries it.
	for _, line := range f.seenAuth {
		url, _, _ := strings.Cut(line, " auth=")
		if strings.Contains(url, fakeMember) || strings.Contains(url, fakeInvite) {
			t.Errorf("a token reached a request URL: %s", url)
		}
	}
}

func TestErrorsMapToSentinels(t *testing.T) {
	f := newFake(t)
	c := New(Options{Dir: t.TempDir()})
	ctx := context.Background()
	if _, err := c.Join(ctx, f.srv.URL+"/g/gg-test#gi_wrong", "tom"); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("a wrong invite = %v, want ErrUnauthorized", err)
	}
	if _, err := c.Join(ctx, f.link(), "tom"); err != nil {
		t.Fatal(err)
	}
	s, _ := c.Open("gg-test")
	f.mu.Lock()
	f.gone = true
	f.mu.Unlock()
	if _, err := s.Send(ctx, "x", nil); !errors.Is(err, ErrGone) {
		t.Errorf("Send to an ended group = %v, want ErrGone", err)
	}
	if _, err := s.Wait(ctx, 2*time.Second); !errors.Is(err, ErrGone) {
		t.Errorf("Wait on an ended group = %v, want ErrGone", err)
	}
	// Leaving an ended group still forgets it locally.
	if err := s.Leave(ctx); err != nil {
		t.Errorf("Leave of an ended group = %v", err)
	}
	if _, err := c.Pick("gg-test"); !errors.Is(err, ErrNoState) {
		t.Errorf("state after Leave = %v", err)
	}
}

func TestPickNeedsAName(t *testing.T) {
	c := New(Options{Dir: t.TempDir()})
	if _, err := c.Pick(""); !errors.Is(err, ErrNoState) {
		t.Fatalf("Pick on nothing = %v", err)
	}
	for _, g := range []string{"gg-a", "gg-b"} {
		if err := c.save(State{Server: "http://x", Group: g, Token: "gm_" + g, Name: "n"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := c.Pick(""); !errors.Is(err, ErrAmbiguous) {
		t.Errorf("Pick with two groups and no name = %v, want ErrAmbiguous", err)
	}
	if st, err := c.Pick("gg-b"); err != nil || st.Token != "gm_gg-b" {
		t.Errorf("Pick(gg-b) = %+v, %v", st, err)
	}
	// A group id is a file name: nothing path-like gets through.
	for _, bad := range []string{"../x", "a/b", `a\b`, "gg-a.json"} {
		if _, err := c.Pick(bad); err == nil || errors.Is(err, ErrNoState) {
			t.Errorf("Pick(%q) = %v, want a malformed-id error", bad, err)
		}
	}
}

func TestRemoteReplacesTheLinkAddress(t *testing.T) {
	f := newFake(t)
	c := New(Options{Dir: t.TempDir(), Remote: f.srv.URL + "/"})
	// The link points at a name nobody can reach from here; --remote does the talking.
	st, err := c.Join(context.Background(), "https://unreachable.invalid/g/gg-test#"+fakeInvite, "tom")
	if err != nil {
		t.Fatalf("Join via Remote: %v", err)
	}
	if st.Server != f.srv.URL {
		t.Errorf("state server = %q, want %q", st.Server, f.srv.URL)
	}
}

func TestAPIErrorDoesNotEchoTheToken(t *testing.T) {
	err := &APIError{Status: 401, Msg: "unauthorized"}
	if strings.Contains(err.Error(), "gm_") || !errors.Is(err, ErrUnauthorized) {
		t.Errorf("error = %v", err)
	}
	var ae *APIError
	if !errors.As(err, &ae) {
		t.Fatal("not an APIError")
	}
}
