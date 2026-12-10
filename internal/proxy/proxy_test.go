package proxy

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/inhere/gofer/internal/testutil/wait"
)

// gotReq is what the fake target saw, so a test can assert on what the proxy
// actually forwarded.
type gotReq struct {
	host, path, query, auth, xff string
}

// newTarget starts a fake gofer server that reports every request on the
// returned channel (buffered, so a test may read after the response).
func newTarget(t *testing.T, handle func(http.ResponseWriter, *http.Request)) (*httptest.Server, chan gotReq) {
	t.Helper()
	hits := make(chan gotReq, 8)
	if handle == nil {
		handle = func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("guest page"))
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits <- gotReq{
			host:  r.Host,
			path:  r.URL.Path,
			query: r.URL.RawQuery,
			auth:  r.Header.Get("Authorization"),
			xff:   r.Header.Get("X-Forwarded-For"),
		}
		handle(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv, hits
}

// newProxy serves the proxy under test and stops it when the test ends (G051).
func newProxy(t *testing.T, target string, opts Options, logf func(string, ...any)) *httptest.Server {
	t.Helper()
	u, err := url.Parse(target)
	if err != nil {
		t.Fatalf("target %q: %v", target, err)
	}
	opts.Target = u
	opts.Logf = logf
	p, err := New(opts)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	srv := httptest.NewServer(p.Handler())
	t.Cleanup(srv.Close)
	return srv
}

// do performs one request and returns the status and body.
func do(t *testing.T, method, rawURL string, header http.Header) (int, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), wait.Timeout(t, 10*time.Second))
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, rawURL, nil)
	if err != nil {
		t.Fatalf("request %s: %v", rawURL, err)
	}
	for k, vv := range header {
		req.Header[k] = vv
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, rawURL, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return resp.StatusCode, string(body)
}

// TestGuestPathIsForwarded pins what the target sees: its own Host, the path and
// query untouched, the guest's Authorization passed through verbatim, and the
// client address in X-Forwarded-For.
func TestGuestPathIsForwarded(t *testing.T) {
	target, hits := newTarget(t, nil)
	p := newProxy(t, target.URL, Options{}, nil)
	targetHost := strings.TrimPrefix(target.URL, "http://")

	status, body := do(t, http.MethodGet, p.URL+"/g/gg-1/messages?since=3&wait=20",
		http.Header{"Authorization": {"Bearer gm_membertoken"}})
	if status != http.StatusOK || body != "guest page" {
		t.Fatalf("status=%d body=%q, want 200 %q", status, body, "guest page")
	}
	got := <-hits
	if got.host != targetHost {
		t.Errorf("target saw Host %q, want %q", got.host, targetHost)
	}
	if got.path != "/g/gg-1/messages" {
		t.Errorf("target saw path %q, want %q", got.path, "/g/gg-1/messages")
	}
	if got.query != "since=3&wait=20" {
		t.Errorf("target saw query %q, want it untouched", got.query)
	}
	if got.auth != "Bearer gm_membertoken" {
		t.Errorf("target saw Authorization %q, want it passed through", got.auth)
	}
	if !strings.Contains(got.xff, "127.0.0.1") {
		t.Errorf("target saw X-Forwarded-For %q, want the client address", got.xff)
	}
}

// TestOnlyGuestPathsByDefault: everything outside /g/ is refused unless --all,
// and a cleaned-off "../" cannot ride the prefix into the admin API.
func TestOnlyGuestPathsByDefault(t *testing.T) {
	target, hits := newTarget(t, nil)
	p := newProxy(t, target.URL, Options{}, nil)

	for _, path := range []string{
		"/v1/jobs",
		"/",
		"/metrics",
		"/g/../v1/jobs",
		"/g/%2e%2e/v1/jobs",
		"/g/a/../../v1/jobs",
		"/G/x",
	} {
		status, body := do(t, http.MethodGet, p.URL+path, http.Header{"Authorization": {"Bearer gm_x"}})
		if status != http.StatusForbidden {
			t.Fatalf("%s: status=%d, want 403", path, status)
		}
		if !strings.Contains(body, "--all") {
			t.Errorf("%s: body does not point at --all: %q", path, body)
		}
	}
	select {
	case got := <-hits:
		t.Fatalf("a refused request reached the target: %+v", got)
	default:
	}
}

// TestForwardAll: with --all every path is forwarded.
func TestForwardAll(t *testing.T) {
	target, hits := newTarget(t, nil)
	p := newProxy(t, target.URL, Options{ForwardAll: true}, nil)

	if status, _ := do(t, http.MethodGet, p.URL+"/v1/jobs", nil); status != http.StatusOK {
		t.Fatalf("status=%d, want 200 with --all", status)
	}
	if got := <-hits; got.path != "/v1/jobs" {
		t.Fatalf("target saw %q, want /v1/jobs", got.path)
	}
}

// TestTargetPathPrefix: a target behind a path prefix keeps it.
func TestTargetPathPrefix(t *testing.T) {
	target, hits := newTarget(t, nil)
	p := newProxy(t, target.URL+"/proxy/gofer", Options{}, nil)

	status, _ := do(t, http.MethodGet, p.URL+"/g/x", nil)
	if status != http.StatusOK {
		t.Fatalf("status=%d, want 200", status)
	}
	got := <-hits
	if got.path != "/proxy/gofer/g/x" {
		t.Fatalf("target saw %q, want /proxy/gofer/g/x", got.path)
	}
	if got.query != "" {
		t.Errorf("target saw query %q, want none", got.query)
	}
}

// TestTargetPathPrefixTrailingSlash: a target written with a trailing slash must
// not double the separator when joining.
func TestTargetPathPrefixTrailingSlash(t *testing.T) {
	target, hits := newTarget(t, nil)
	p := newProxy(t, target.URL+"/gofer/", Options{}, nil)

	if status, _ := do(t, http.MethodGet, p.URL+"/g/x", nil); status != http.StatusOK {
		t.Fatalf("status=%d, want 200", status)
	}
	if got := <-hits; got.path != "/gofer/g/x" {
		t.Fatalf("target saw %q, want /gofer/g/x", got.path)
	}
}

// TestUnreachableTargetIs502: a closed target answers 502 with one line that does
// not leak this machine's error text.
func TestUnreachableTargetIs502(t *testing.T) {
	target, _ := newTarget(t, nil)
	target.Close() // nothing listens there anymore
	p := newProxy(t, target.URL, Options{}, nil)

	status, body := do(t, http.MethodGet, p.URL+"/g/x", nil)
	if status != http.StatusBadGateway {
		t.Fatalf("status=%d, want 502", status)
	}
	if strings.Count(strings.TrimRight(body, "\n"), "\n") != 0 {
		t.Errorf("body is not one line: %q", body)
	}
	for _, leak := range []string{"dial tcp", "connection refused", "http.Transport"} {
		if strings.Contains(body, leak) {
			t.Errorf("body leaks the internal error (%q): %q", leak, body)
		}
	}
}

// TestWebSocketUpgrade: a protocol upgrade goes both ways through the proxy.
func TestWebSocketUpgrade(t *testing.T) {
	target, _ := newTarget(t, func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		for {
			typ, data, err := c.Read(r.Context())
			if err != nil {
				return
			}
			if err := c.Write(r.Context(), typ, append([]byte("echo:"), data...)); err != nil {
				return
			}
		}
	})
	p := newProxy(t, target.URL, Options{}, nil)

	ctx, cancel := context.WithTimeout(context.Background(), wait.Timeout(t, 15*time.Second))
	defer cancel()
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(p.URL, "http")+"/g/gg-1/ws", nil)
	if err != nil {
		t.Fatalf("dial through the proxy: %v", err)
	}
	defer conn.CloseNow()

	if err := conn.Write(ctx, websocket.MessageText, []byte("hello")); err != nil {
		t.Fatalf("write: %v", err)
	}
	typ, data, err := conn.Read(ctx)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if typ != websocket.MessageText || string(data) != "echo:hello" {
		t.Fatalf("got %v %q, want text %q", typ, data, "echo:hello")
	}
}

// TestLongPollIsNotCut: the proxy sets no write deadline, so a target that needs
// seconds to answer still delivers its response intact.
func TestLongPollIsNotCut(t *testing.T) {
	const targetDelay = 2 * time.Second
	target, _ := newTarget(t, func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(targetDelay)
		_, _ = w.Write([]byte(`{"messages":[]}`))
	})
	p := newProxy(t, target.URL, Options{}, nil)

	start := time.Now()
	status, body := do(t, http.MethodGet, p.URL+"/g/gg-1/messages?wait=50", nil)
	elapsed := time.Since(start)
	if status != http.StatusOK || body != `{"messages":[]}` {
		t.Fatalf("status=%d body=%q, want the target's answer", status, body)
	}
	if elapsed < targetDelay {
		t.Fatalf("answered after %v, before the target's own %v: the poll was cut", elapsed, targetDelay)
	}
}

// syncBuffer collects the per-request log lines from concurrent handlers.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Printf(format string, a ...any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fmt.Fprintf(&s.b, format+"\n", a...)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// TestLogLineCarriesNoQueryAndNoHeader: one line per request with the method,
// the path, the status and the elapsed time — and never the query string or a
// header, because a guest authenticates with Authorization.
func TestLogLineCarriesNoQueryAndNoHeader(t *testing.T) {
	target, _ := newTarget(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
	})
	log := &syncBuffer{}
	p := newProxy(t, target.URL, Options{}, log.Printf)

	if status, _ := do(t, http.MethodPost, p.URL+"/g/gg-1/messages?token=query-secret",
		http.Header{"Authorization": {"Bearer header-secret"}}); status != http.StatusCreated {
		t.Fatalf("status=%d, want 201", status)
	}
	lines := strings.Split(strings.TrimRight(log.String(), "\n"), "\n")
	if len(lines) != 1 {
		t.Fatalf("want exactly one log line, got %d:\n%s", len(lines), log.String())
	}
	line := lines[0]
	for _, want := range []string{"POST", "/g/gg-1/messages", " 201 "} {
		if !strings.Contains(line, want) {
			t.Errorf("log line %q does not contain %q", line, want)
		}
	}
	for _, secret := range []string{"query-secret", "header-secret", "since="} {
		if strings.Contains(line, secret) {
			t.Errorf("log line %q contains %q", line, secret)
		}
	}
}

// TestForbiddenIsLogged: a refused request is logged too, so an operator can see
// what the port is being used for.
func TestForbiddenIsLogged(t *testing.T) {
	target, _ := newTarget(t, nil)
	log := &syncBuffer{}
	p := newProxy(t, target.URL, Options{}, log.Printf)

	do(t, http.MethodGet, p.URL+"/v1/jobs", nil)
	if log := log.String(); !strings.Contains(log, " 403 ") || !strings.Contains(log, "/v1/jobs") {
		t.Fatalf("refused request not logged as 403: %q", log)
	}
}

// TestServeListenerStopsOnCancel: the server runs on a real socket and returns
// once its context is cancelled (G051: nothing is left running).
func TestServeListenerStopsOnCancel(t *testing.T) {
	target, _ := newTarget(t, nil)
	u, err := url.Parse(target.URL)
	if err != nil {
		t.Fatal(err)
	}
	p, err := New(Options{Target: u})
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- p.ServeListener(ctx, ln) }()

	status, body := do(t, http.MethodGet, "http://"+ln.Addr().String()+"/g/x", nil)
	if status != http.StatusOK || body != "guest page" {
		t.Fatalf("status=%d body=%q, want 200", status, body)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("ServeListener after cancel: %v", err)
		}
	case <-time.After(wait.Timeout(t, 10*time.Second)):
		t.Fatal("ServeListener did not return after the context was cancelled")
	}
}

// TestLoopbackListen pins the warning trigger: only an address bound to this
// machine's loopback interface is not exposed to the network.
func TestLoopbackListen(t *testing.T) {
	for addr, want := range map[string]bool{
		"127.0.0.1:18767":   true,
		"localhost:18767":   true,
		"[::1]:18767":       true,
		":18767":            false,
		"0.0.0.0:18767":     false,
		"192.0.2.10:18767":  false,
		"example.invalid:1": false,
	} {
		if got := LoopbackListen(addr); got != want {
			t.Errorf("LoopbackListen(%q) = %v, want %v", addr, got, want)
		}
	}
}
