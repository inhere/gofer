package commands

// tool_proxy.go implements `gofer tool proxy`: one target, one port, so a
// machine that cannot reach a gofer server (typically an agent in a container
// that only sees its host) can still use the guest routes on it.
//
// The proxy itself lives in internal/proxy; this file binds the flags, validates
// the target and the listen address, prints the two things an operator needs
// (where it listens, and what to pass as --remote inside the container) and
// serves until Ctrl+C.
//
// G033: a small utility, so it lives under `gofer tool`.
// G011: -c is NOT bound, on purpose and like `gofer guest join` — this command
// reads no gofer config at all; it only talks to the server the user names in
// --to, so a --config flag here would promise something it never looks at.

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/gookit/gcli/v3"

	"github.com/inhere/gofer/internal/proxy"
)

// defaultProxyListen is the port this command listens on unless --listen says
// otherwise. A loopback default is deliberate: the port is only meant for a
// local container, so exposing it to the network must be an explicit act.
const defaultProxyListen = "127.0.0.1:18767"

var toolProxyOpts = struct {
	to     string
	listen string
	all    bool
}{}

// NewToolProxyCmd builds the `tool proxy` subcommand (registered by NewToolCmd).
func NewToolProxyCmd() *gcli.Command {
	return &gcli.Command{
		Name: "proxy",
		Desc: cliText("cli.tool.proxy.desc"),
		Help: cliText("cli.tool.proxy.help.p1") + "\n\n" + cliText("cli.tool.proxy.help.p2") + "\n\n" +
			"  gofer tool proxy --to http://<server-ip>:8767\n" +
			"  gofer guest join '<link>' --remote http://<host-address>:18767   # " + cliText("cli.tool.proxy.help.in_container") + "\n\n" +
			cliText("cli.tool.proxy.help.p3"),
		Config: func(c *gcli.Command) {
			c.StrOpt(&toolProxyOpts.to, "to", "", "", cliText("cli.tool.proxy.to_flag"))
			c.StrOpt(&toolProxyOpts.listen, "listen", "", defaultProxyListen, cliText("cli.tool.proxy.listen_flag"))
			c.BoolOpt(&toolProxyOpts.all, "all", "", false, cliText("cli.tool.proxy.all_flag"))
		},
		Func: runToolProxy,
	}
}

// runToolProxy runs `gofer tool proxy` in the foreground until Ctrl+C / SIGTERM.
func runToolProxy(c *gcli.Command, _ []string) error {
	srv, listen, err := newToolProxy(toolProxyOpts.to, toolProxyOpts.listen, toolProxyOpts.all, c.Printf)
	if err != nil {
		return toolFail("%v", err)
	}
	printToolProxyStartup(c, listen, toolProxyOpts.to, toolProxyOpts.all)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := srv.Serve(ctx, listen); err != nil {
		return toolFail("%v", err)
	}
	return nil
}

// newToolProxy validates the flags and builds the proxy, returning the listen
// address it settled on. It is the seam tests drive: they hand it a buffer as
// logf and serve Handler() themselves instead of blocking on Serve.
func newToolProxy(to, listen string, all bool, logf func(format string, a ...any)) (*proxy.Server, string, error) {
	target, err := parseProxyTarget(to)
	if err != nil {
		return nil, "", err
	}
	listen = strings.TrimSpace(listen)
	if listen == "" {
		listen = defaultProxyListen
	}
	if _, _, err := net.SplitHostPort(listen); err != nil {
		return nil, "", errors.New(cliText("cli.tool.proxy.err_listen", "addr", listen))
	}
	srv, err := proxy.New(proxy.Options{Target: target, ForwardAll: all, Logf: logf, Text: cliText})
	if err != nil {
		return nil, "", err
	}
	return srv, listen, nil
}

// parseProxyTarget reads --to: an absolute http(s) URL, optionally carrying the
// path prefix the server sits behind.
func parseProxyTarget(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, errors.New(cliText("cli.tool.proxy.err_to_required"))
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("%s", cliText("cli.tool.proxy.err_to_parse", "to", raw, "reason", err.Error()))
	}
	switch u.Scheme {
	case "http", "https":
	default:
		return nil, fmt.Errorf("%s", cliText("cli.tool.proxy.err_to_scheme", "to", raw))
	}
	if u.Host == "" {
		return nil, fmt.Errorf("%s", cliText("cli.tool.proxy.err_to_no_host", "to", raw))
	}
	if u.RawQuery != "" || u.Fragment != "" {
		// A query or fragment would be glued onto every forwarded request, which is
		// never what a base URL means.
		return nil, fmt.Errorf("%s", cliText("cli.tool.proxy.err_to_query", "to", raw))
	}
	return u, nil
}

// printToolProxyStartup prints what the operator needs before the first request
// arrives: where we listen, where to, what passes, and the --remote to use in
// the container. The host candidates are three common answers — this prints
// text, it does not probe the network.
func printToolProxyStartup(c *gcli.Command, listen, target string, all bool) {
	c.Println(cliText("cli.tool.proxy.listening", "addr", listen))
	c.Println(cliText("cli.tool.proxy.target", "target", target))
	if all {
		c.Println(cliText("cli.tool.proxy.mode_all"))
	} else {
		c.Println(cliText("cli.tool.proxy.mode_guest"))
	}
	if !proxy.LoopbackListen(listen) {
		c.Println(cliText("cli.tool.proxy.exposed", "addr", listen))
	}
	_, port, _ := net.SplitHostPort(listen)
	c.Println(cliText("cli.tool.proxy.hint", "port", port))
	c.Println(cliText("cli.tool.proxy.hint_hosts"))
}
