// Outbound HTTP proxy routing (gofer-29gi): installNetProxy routes the server's
// outbound HTTP through the configured http_proxy for the allowed sites. It
// replaces the proxy function of http.DefaultTransport, so every client built on
// it — a nil Transport or a Clone — follows the current config without being
// rewired.
package serve

import (
	"net/http"
	"net/url"
	"sync"

	"github.com/inhere/gofer/internal/config"
)

var (
	netProxyMu  sync.RWMutex
	netProxyGet func() config.HTTPProxyConfig
)

// installNetProxy makes http.DefaultTransport ask cfg (read per request, so a
// config reload applies at once) which proxy to use.
func installNetProxy(cfg func() config.HTTPProxyConfig) {
	netProxyMu.Lock()
	netProxyGet = cfg
	netProxyMu.Unlock()
	if tr, ok := http.DefaultTransport.(*http.Transport); ok {
		tr.Proxy = netProxy
	}
}

// netProxy is an http.Transport Proxy func: the configured proxy for an allowed
// host, else the environment's (HTTPS_PROXY / NO_PROXY).
func netProxy(req *http.Request) (*url.URL, error) {
	if u := netProxyFor(req.URL); u != nil {
		return u, nil
	}
	return http.ProxyFromEnvironment(req)
}

// netProxyFor is the configured proxy for target, nil when it does not apply.
func netProxyFor(target *url.URL) *url.URL {
	netProxyMu.RLock()
	g := netProxyGet
	netProxyMu.RUnlock()
	if g == nil || target == nil {
		return nil
	}
	cfg := g()
	if !cfg.Enabled() || !cfg.Matches(target.Host) {
		return nil
	}
	return cfg.Parsed()
}
