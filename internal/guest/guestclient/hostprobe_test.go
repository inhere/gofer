package guestclient

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
)

// TestJoinFindsTheHostProxy: --remote host:<port> probes the candidate host addresses and keeps the
// first one that serves the guest page asset; an address that does not answer is skipped.
func TestJoinFindsTheHostProxy(t *testing.T) {
	f := newFake(t)
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/g/guest.css" {
			w.WriteHeader(http.StatusOK)
			return
		}
		f.srv.Config.Handler.ServeHTTP(w, r)
	}))
	t.Cleanup(front.Close)
	u, _ := url.Parse(front.URL)
	_, port, _ := net.SplitHostPort(u.Host)

	// A refused port stands in for a candidate that is not the host.
	dead, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	deadHost := dead.Addr().String()
	_ = dead.Close()

	orig := hostCandidates
	t.Cleanup(func() { hostCandidates = orig })
	hostCandidates = func() []string { return []string{"nosuchhost.invalid", "127.0.0.1"} }

	c := New(Options{Dir: filepath.Join(t.TempDir(), "st"), Remote: "host:" + port})
	st, err := c.Join(context.Background(), f.link(), "tom")
	if err != nil {
		t.Fatalf("Join via host:%s: %v", port, err)
	}
	if want := "http://127.0.0.1:" + port; st.Server != want {
		t.Fatalf("state server = %q, want %q", st.Server, want)
	}

	// Nothing answers: the error names the addresses tried and the proxy.
	_, deadPort, _ := net.SplitHostPort(deadHost)
	c2 := New(Options{Dir: filepath.Join(t.TempDir(), "st2"), Remote: "host:" + deadPort})
	_, err = c2.Join(context.Background(), f.link(), "tom")
	if err == nil || !strings.Contains(err.Error(), "gofer tool proxy") || !strings.Contains(err.Error(), "127.0.0.1:"+deadPort) {
		t.Fatalf("Join with no proxy: err = %v", err)
	}
}

func TestHostRemoteForms(t *testing.T) {
	for raw, port := range map[string]string{"host": "", "host:18800": "18800", "http://host:18800/": "18800"} {
		m := hostRemote.FindStringSubmatch(raw)
		if m == nil || m[1] != port {
			t.Errorf("%q: match %v, want port %q", raw, m, port)
		}
	}
	for _, raw := range []string{"http://hostname:8767", "myhost:18767", "http://10.0.0.2:18767", "https://host.example"} {
		if hostRemote.MatchString(raw) {
			t.Errorf("%q must be used as given, not probed", raw)
		}
	}
}
