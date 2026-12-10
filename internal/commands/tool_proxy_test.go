package commands

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/inhere/gofer/internal/testutil/wait"
)

// TestParseProxyTarget covers the --to validation: it is required, must be an
// absolute http(s) URL with a host, and cannot carry a query or a fragment.
func TestParseProxyTarget(t *testing.T) {
	t.Setenv("GOFER_LANG", "en")
	if _, err := parseProxyTarget(""); err == nil || !strings.Contains(err.Error(), "--to") {
		t.Fatalf("missing --to: err=%v, want an error naming --to", err)
	}
	for _, raw := range []string{
		"ftp://example.com/gofer",
		"unix:///run/gofer.sock",
		"example.com:8767",
	} {
		if _, err := parseProxyTarget(raw); err == nil {
			t.Errorf("%q: want an error, got none", raw)
		}
	}
	if _, err := parseProxyTarget("http:///gofer"); err == nil {
		t.Error("a URL without a host must be refused")
	}
	if _, err := parseProxyTarget("http://example.com:8767/gofer?token=x"); err == nil {
		t.Error("a target with a query must be refused")
	}
	for _, raw := range []string{"http://example.com:8767", "https://example.com/proxy/gofer"} {
		u, err := parseProxyTarget(raw)
		if err != nil {
			t.Fatalf("%q: %v", raw, err)
		}
		if u.Host == "" {
			t.Errorf("%q: host is empty", raw)
		}
	}
}

// TestToolProxyNeverLogsTheAuthorizationHeader: the command's own logging goes
// through newToolProxy's logf, and no header value may reach it — desktop and
// console logs are not the place for a member token.
func TestToolProxyNeverLogsTheAuthorizationHeader(t *testing.T) {
	t.Setenv("GOFER_LANG", "en")
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	defer target.Close()

	log := &syncLog{}
	srv, listen, err := newToolProxy(target.URL, "127.0.0.1:0", false, func(format string, a ...any) {
		log.printf(format+"\n", a...)
	})
	if err != nil {
		t.Fatalf("newToolProxy: %v", err)
	}
	if listen != "127.0.0.1:0" {
		t.Errorf("listen=%q, want the given address", listen)
	}
	hs := httptest.NewServer(srv.Handler())
	defer hs.Close()

	ctx, cancel := context.WithTimeout(context.Background(), wait.Timeout(t, 10*time.Second))
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, hs.URL+"/g/gg-1/messages?wait=10", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer secret-xyz")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("request through the proxy: %v", err)
	}
	defer resp.Body.Close()
	if _, err := io.ReadAll(resp.Body); err != nil {
		t.Fatalf("read body: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d, want 200", resp.StatusCode)
	}

	out := log.String()
	if strings.Contains(out, "secret-xyz") {
		t.Fatalf("log contains the Authorization value: %q", out)
	}
	if !strings.Contains(out, "/g/gg-1/messages") {
		t.Fatalf("log does not name the forwarded path: %q", out)
	}
	if strings.Contains(out, "wait=10") {
		t.Fatalf("log contains the query string: %q", out)
	}
}

// TestNewToolProxyValidatesListen: a listen address that is not host:port fails
// before anything binds.
func TestNewToolProxyValidatesListen(t *testing.T) {
	t.Setenv("GOFER_LANG", "en")
	if _, _, err := newToolProxy("http://example.com:8767", "18767", false, nil); err == nil {
		t.Fatal("want an error for a listen address without a port")
	}
	if _, listen, err := newToolProxy("http://example.com:8767", "  ", false, nil); err != nil || listen != defaultProxyListen {
		t.Fatalf("empty --listen: listen=%q err=%v, want the default %q", listen, err, defaultProxyListen)
	}
}

// TestPrintToolProxyStartup checks the three things the operator is told: where
// it listens, the mode, and the --remote to use in the container. A non-loopback
// address adds the exposure warning.
func TestPrintToolProxyStartup(t *testing.T) {
	t.Setenv("GOFER_LANG", "en")
	got := captureOutput(t, func() {
		printToolProxyStartup(bindCmd(NewToolProxyCmd()), "0.0.0.0:18767", "http://example.com:8767", false)
	})
	for _, want := range []string{
		"0.0.0.0:18767", "http://example.com:8767", "/g/",
		"host.docker.internal", "192.168.65.254", "18767",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("startup output does not contain %q:\n%s", want, got)
		}
	}
	if !strings.Contains(got, "warning") {
		t.Errorf("a non-loopback listen address must warn:\n%s", got)
	}

	quiet := captureOutput(t, func() {
		printToolProxyStartup(bindCmd(NewToolProxyCmd()), "127.0.0.1:18767", "http://example.com:8767", true)
	})
	if strings.Contains(quiet, "warning") {
		t.Errorf("a loopback listen address must not warn:\n%s", quiet)
	}
	if !strings.Contains(quiet, "every path") {
		t.Errorf("--all is not reflected in the mode line:\n%s", quiet)
	}
}
