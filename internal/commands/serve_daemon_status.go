package commands

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/daemon"
	"github.com/inhere/gofer/internal/servicemgr"
)

// daemonProcessAlive is a seam for the pidfile liveness check, so tests can pin a
// live or dead daemon without spawning one.
var daemonProcessAlive = daemon.PIDAlive

// inspectServeDaemonStatus fills out with the unmanaged `serve -d` background
// process state when no managed spec exists. Only the default instance name
// addresses the daemon pidfile; other named instances stay unconfigured.
//
// The pidfile is the same one `serve -d` writes and `serve stop` reads
// (servePIDFile: next to -c when given, else <config-dir>/run/serve.pid).
func inspectServeDaemonStatus(ctx context.Context, m *servicemgr.Manager, out *serveStatusOutput) {
	if m.Name != servicemgr.DefaultName {
		return
	}
	pidPath := servePIDFile()
	pid, err := daemon.ReadPIDFile(pidPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return
		}
		// A pidfile that exists but cannot be parsed is stale too.
		out.Background, out.DaemonStale, out.PIDFile = true, true, pidPath
		return
	}
	out.Background, out.PIDFile, out.ServerPID = true, pidPath, pid
	if pid <= 0 || !daemonProcessAlive(pid) {
		out.DaemonStale = true
		return
	}
	out.Active = true
	cfg, _, cfgErr := config.Load(config.InputCfgFile)
	if cfgErr != nil || cfg == nil {
		return
	}
	out.ListenAddr = cfg.Server.Addr
	out.ApplicationLog = serveDaemonLogPath(cfg)
	out.Health, out.RunningVersion = probeServeDaemonRuntime(ctx, cfg)
}

// serveDaemonLogPath resolves the application log path a `serve -d` process uses,
// with the same precedence as runServe: log.file, then log.dir/serve.log, then the
// daemon sidecar log next to the pidfile.
func serveDaemonLogPath(cfg *config.Config) string {
	if cfg.Log.File != "" {
		if resolved, err := config.ResolveLocalPath("log.file", cfg.Log.File); err == nil && resolved != "" {
			return resolved
		}
		return cfg.Log.File
	}
	if cfg.Log.Dir != "" {
		if dir, err := config.ResolveLocalPath("log.dir", cfg.Log.Dir); err == nil && dir != "" {
			return filepath.Join(dir, "serve.log")
		}
	}
	return serveLogFile()
}

// probeServeDaemonRuntime reads health and version from the daemon's listen
// address, best effort: an unreachable or unauthenticated server yields
// "unreachable" / an empty version and never fails the status.
func probeServeDaemonRuntime(ctx context.Context, cfg *config.Config) (health, version string) {
	health = "unverified"
	if cfg.Server.TLS != nil && cfg.Server.TLS.Addr != "" {
		return health, ""
	}
	host, rawPort, err := net.SplitHostPort(cfg.Server.Addr)
	if err != nil || rawPort == "" {
		return "unreachable", ""
	}
	probeHost := host
	if probeHost == "" || probeHost == "0.0.0.0" {
		probeHost = "127.0.0.1"
	}
	if probeHost == "::" {
		probeHost = "::1"
	}
	client := &http.Client{Timeout: 2 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	health = probeDaemonHealth(ctx, client, probeHost, rawPort)
	if health != "healthy" {
		return health, ""
	}
	token, _ := cliStatsToken(&cfg.Server)
	vctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if v, _, verr := readManagedRuntimeVersion(vctx, client, probeHost, rawPort, token); verr == nil {
		version = v
	}
	return health, version
}

func probeDaemonHealth(ctx context.Context, client *http.Client, host, port string) string {
	pctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(pctx, http.MethodGet, "http://"+net.JoinHostPort(host, port)+"/health", nil)
	if err != nil {
		return "unreachable"
	}
	resp, err := client.Do(req)
	if err != nil {
		return "unreachable"
	}
	resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		return "healthy"
	}
	return fmt.Sprintf("http_%d", resp.StatusCode)
}

// backgroundStatusLines renders the extra rows of an unmanaged `serve -d`
// background status: the mode line, pid/log/listen address/version and the stale
// pidfile hint. Empty for a managed service.
func backgroundStatusLines(out *serveStatusOutput) []string {
	if !out.Background {
		return nil
	}
	if out.DaemonStale {
		if out.ServerPID > 0 {
			return []string{cliText("cli.daemon.serve.status_daemon_stale", "file", out.PIDFile, "pid", out.ServerPID)}
		}
		return []string{cliText("cli.daemon.serve.status_daemon_stale_unreadable", "file", out.PIDFile)}
	}
	lines := []string{cliText("cli.daemon.serve.status_background_mode")}
	if out.ServerPID > 0 {
		lines = append(lines, cliText("cli.daemon.serve.status_daemon_pid", "pid", out.ServerPID))
	}
	if out.PIDFile != "" {
		lines = append(lines, cliText("cli.daemon.serve.status_daemon_pidfile", "file", out.PIDFile))
	}
	if out.ApplicationLog != "" {
		lines = append(lines, cliText("cli.daemon.serve.status_daemon_log", "file", out.ApplicationLog))
	}
	if out.ListenAddr != "" {
		lines = append(lines, cliText("cli.daemon.serve.status_daemon_addr", "addr", out.ListenAddr))
	}
	if out.RunningVersion != "" {
		lines = append(lines, cliText("cli.daemon.serve.status_daemon_version", "version", out.RunningVersion))
	}
	return lines
}
