package httpapi

import (
	"log/slog"
	"net/http"

	"github.com/inhere/gofer/internal/webui"
)

// web_console.go resolves the web console the router mounts as its NotFound fallback and
// tells the operator when there is nothing real behind it (G021 keeps the router code
// itself to the binding).
//
// webui.Handler / webui.HandlerForDir return the static handler plus whether it serves a
// real front-end build (true) or the placeholder page that ships in the repository so a
// bare `go build` still compiles (false). Dropping that flag left an operator opening the
// console in a checkout where the front end was never built looking at a placeholder page
// with no hint anywhere — not in the HTML, not in the server log.

// resolveWebConsole returns the web console handler of this server (from server.web_dir
// when set, the embedded build otherwise) and reports a placeholder page once. Once, not
// per call: buildRouter runs again for every router-level setter (metrics, PTY relay), and
// a WARN per rebuild would turn one missing front-end build into a wall of log lines.
func (s *Server) resolveWebConsole(log *slog.Logger) http.Handler {
	h, ok := webConsoleHandler(s.webDir)
	if !ok {
		s.webPlaceholderOnce.Do(func() {
			log.Warn("httpapi: the web console is serving the placeholder page — this binary has no front-end build",
				"hint", "build the front end first (`make web`) and build the server again, or point server.web_dir at a built SPA")
		})
	}
	return h
}

// webConsoleHandler is the one place the two webui entry points are chosen between: a
// configured directory (dev convenience) or the embedded assets.
func webConsoleHandler(dir string) (http.Handler, bool) {
	if dir != "" {
		return webui.HandlerForDir(dir)
	}
	return webui.Handler()
}
