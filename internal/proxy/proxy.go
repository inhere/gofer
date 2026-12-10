// Package proxy is the one-target reverse proxy behind `gofer tool proxy`.
//
// It exists for one situation: an agent runs inside a container that can reach
// its own host but not the gofer server on another machine of the LAN, while the
// guest commands (`gofer guest join/send/wait/get/view/leave`) need that
// server's `/g/<group>/...` routes — HTTP, WebSocket and long polls. Running
//
//	gofer tool proxy --to http://<server>:8767
//
// on the host gives the container a port that reaches those routes, and the
// container joins through it with `--remote http://<host>:18767`.
//
// By default ONLY the guest routes (`/g/`, including the page assets
// `/g/guest.js` and `/g/guest.css`) are forwarded: the port is meant to be
// handed to a machine outside the server's trust circle, so it must not turn
// into an open door to `/v1`. `--all` lifts that restriction deliberately.
//
// The proxy is not an authorizer: the server still checks the guest's member
// token on every request, and nothing here reads, keeps or logs a header.
package proxy

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/inhere/gofer/internal/i18n"
)

const (
	// guestPrefix is the path space forwarded by default: the guest routes, plus
	// the two assets the guest page loads from the same prefix.
	guestPrefix = "/g/"

	// readHeaderTimeout bounds only the request HEAD. There is deliberately no
	// read or write deadline: a guest long poll can stay open for 50 seconds and
	// a WebSocket connection stays open until one side closes, so any overall
	// deadline would cut a legitimate connection.
	readHeaderTimeout = 30 * time.Second

	// shutdownTimeout is how long a Ctrl+C waits for in-flight requests before
	// the remaining connections are closed.
	shutdownTimeout = 5 * time.Second
)

// Options configures a proxy.
type Options struct {
	// Target is the base URL of the server to forward to, e.g.
	// http://192.0.2.10:8767. A path prefix (https://<host>/proxy/gofer) is kept
	// and prepended to every forwarded path. Required.
	Target *url.URL
	// ForwardAll forwards every path instead of only the guest routes.
	ForwardAll bool
	// Logf receives one line per request, with the method, the path (never a
	// query or a header) and the status. A nil Logf disables logging.
	Logf func(format string, a ...any)
	// Text renders the texts the proxy itself answers with (the 403 of a path
	// outside the guest routes, the 502 of an unreachable target). A nil Text
	// uses English. The CLI passes its own text function, so the proxy speaks the
	// language the rest of that process does.
	Text func(key string, args ...any) string
}

// Server is a configured proxy: Handler serves it, Serve runs it.
type Server struct {
	target  *url.URL
	all     bool
	logf    func(format string, a ...any)
	text    func(key string, args ...any) string
	reverse *httputil.ReverseProxy
	handler http.Handler
}

// New builds the proxy for one target.
func New(opts Options) (*Server, error) {
	target := opts.Target
	if target == nil {
		return nil, errors.New("proxy: no target")
	}
	if target.Scheme != "http" && target.Scheme != "https" {
		return nil, fmt.Errorf("proxy: target %q: only http and https are supported", target.String())
	}
	if target.Host == "" {
		return nil, fmt.Errorf("proxy: target %q: no host", target.String())
	}
	s := &Server{target: normalizeTarget(target), all: opts.ForwardAll, logf: opts.Logf, text: opts.Text}
	s.reverse = s.newReverseProxy()
	s.handler = s.logRequests(http.HandlerFunc(s.serve))
	return s, nil
}

// normalizeTarget drops a trailing separator from the target's path, so joining
// it with a request path never doubles a slash.
func normalizeTarget(target *url.URL) *url.URL {
	out := *target
	out.Path = strings.TrimRight(out.Path, "/")
	out.RawPath = ""
	return &out
}

// Handler is the HTTP handler to serve: path gating, forwarding and one log line
// per request.
func (s *Server) Handler() http.Handler { return s.handler }

// Serve listens on addr and serves until ctx is cancelled (Ctrl+C / SIGTERM),
// then stops accepting and gives the in-flight requests a moment to finish.
// A cancelled context is a normal end, not an error.
func (s *Server) Serve(ctx context.Context, addr string) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	return s.ServeListener(ctx, ln)
}

// ServeListener is Serve on an already-bound listener, so a caller (a test) can
// ask the operating system for a free port first.
func (s *Server) ServeListener(ctx context.Context, ln net.Listener) error {
	srv := &http.Server{
		Handler: s.Handler(),
		// Only the head is bounded: see readHeaderTimeout.
		ReadHeaderTimeout: readHeaderTimeout,
	}
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ln) }()

	select {
	case err := <-served:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		shutdownErr := srv.Shutdown(shutdownCtx)
		cancel()
		<-served
		if shutdownErr != nil {
			// Something is still running past the grace period (an open long poll,
			// most likely). The operator asked to stop, so close it.
			_ = srv.Close()
		}
		return nil
	}
}

// serve gates one request and forwards it.
func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	// The gate runs on the CLEANED path: "/g/../v1/jobs" must not ride the /g/
	// prefix into the admin API. r.URL.Path is already percent-decoded, so an
	// escaped "../" is caught too.
	if !s.forwardAllowed(path.Clean(r.URL.Path)) {
		writeText(w, http.StatusForbidden, s.textOf("cli.tool.proxy.forbidden"))
		return
	}
	s.reverse.ServeHTTP(w, r)
}

// forwardAllowed decides whether a cleaned path may be forwarded.
func (s *Server) forwardAllowed(clean string) bool {
	if s.all {
		return true
	}
	if !strings.HasPrefix(clean, "/") {
		// Not an origin-form path (CONNECT or an absolute-form request): nothing
		// under /g/, so nothing to forward.
		return false
	}
	return clean == "/g" || strings.HasPrefix(clean, guestPrefix)
}

// newReverseProxy builds the reverse proxy. One instance serves every request:
// a fresh proxy per request would drop connection reuse.
func (s *Server) newReverseProxy() *httputil.ReverseProxy {
	base, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		base = &http.Transport{Proxy: http.ProxyFromEnvironment}
	}
	// A clone keeps the environment's proxy settings and dialer while adding no
	// overall timeout: a long poll and a WebSocket outlive any deadline.
	transport := base.Clone()
	return &httputil.ReverseProxy{
		Transport: transport,
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(s.target)
			r.SetXForwarded()
			// The server must see its own name, not this host's.
			r.Out.Host = s.target.Host
		},
		ErrorHandler: s.fail,
		// ReverseProxy's own diagnostics (a panic in the transport, a failed
		// protocol switch) are operator information, not client output.
		ErrorLog: log.New(logWriter{s.logf}, "", 0),
	}
}

// fail answers a failed round trip with 502 and one line. The reason goes into
// the request's log line instead of the body: the client is a container outside
// this host, and it has no use for this machine's internal error text.
func (s *Server) fail(w http.ResponseWriter, r *http.Request, err error) {
	if rec, ok := w.(*statusRecorder); ok {
		rec.upstreamErr = err
	}
	writeText(w, http.StatusBadGateway, s.textOf("cli.tool.proxy.bad_gateway"))
}

// textOf renders one of the proxy's own texts.
func (s *Server) textOf(key string) string {
	if s.text != nil {
		return s.text(key)
	}
	return i18n.T(i18n.EN, key)
}

// logRequests writes the one line per request. It records the status through a
// wrapper that keeps the underlying writer's optional interfaces (Flush, Hijack)
// working, so streaming and the WebSocket upgrade pass through untouched.
func (s *Server) logRequests(next http.Handler) http.Handler {
	if s.logf == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w}
		next.ServeHTTP(rec, r)
		status := rec.status
		if status == 0 {
			status = http.StatusOK
		}
		// The path only: r.URL.Path never carries the query or the fragment, and
		// no header is logged — a guest request authenticates with Authorization.
		line := fmt.Sprintf("%s %s %s %d %s",
			start.Format("2006-01-02 15:04:05"), r.Method, r.URL.Path, status,
			time.Since(start).Round(time.Millisecond))
		if rec.upstreamErr != nil {
			line += ": " + rec.upstreamErr.Error()
		}
		s.logf("%s\n", line)
	})
}

// statusRecorder remembers the status code for the log line and the upstream
// error, if any, that turned the request into a 502. It does not wrap Write: the
// body passes straight to the real writer (ReverseProxy always calls WriteHeader
// first, and a handler that writes without it is logged as 200 by logRequests).
type statusRecorder struct {
	http.ResponseWriter
	status      int
	upstreamErr error
}

func (r *statusRecorder) WriteHeader(code int) {
	if r.status == 0 {
		r.status = code
	}
	r.ResponseWriter.WriteHeader(code)
}

// Flush keeps a streaming response streaming through the wrapper.
func (r *statusRecorder) Flush() {
	_ = http.NewResponseController(r.ResponseWriter).Flush()
}

// Hijack hands the connection over to a protocol upgrade; the handshake IS the
// 101 that the log line then reports.
func (r *statusRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if r.status == 0 {
		r.status = http.StatusSwitchingProtocols
	}
	return http.NewResponseController(r.ResponseWriter).Hijack()
}

// Unwrap keeps http.ResponseController (which ReverseProxy uses) reaching the
// real writer's optional interfaces.
func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

// logWriter sends ReverseProxy's own diagnostics through the same log function,
// so this command writes to one place (nil Logf drops them).
type logWriter struct{ logf func(format string, a ...any) }

func (w logWriter) Write(p []byte) (int, error) {
	if w.logf != nil {
		w.logf("proxy: %s\n", strings.TrimRight(string(p), "\n"))
	}
	return len(p), nil
}

// writeText answers with one plain-text line.
func writeText(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(body + "\n"))
}

// LoopbackListen reports whether addr binds this machine's loopback interface
// only, i.e. whether anything outside the host can reach it. An empty host
// (":18767") binds every interface and is NOT loopback.
func LoopbackListen(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	if ip == nil {
		// A host name we cannot judge without a lookup: warn, do not probe.
		return false
	}
	return ip.IsLoopback()
}
