package commands

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gookit/gcli/v3"
	"github.com/gookit/goutil/errorx"

	"github.com/inhere/gofer/internal/buildinfo"
	"github.com/inhere/gofer/internal/client"
	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/daemon"
	"github.com/inhere/gofer/internal/logx"
	"github.com/inhere/gofer/internal/serve"
	"github.com/inhere/gofer/internal/servicemgr"
)

// serveOpts holds the serve command flags. The config path is the app-level
// global -c (config.InputCfgFile), not a per-command flag (P1).
var serveOpts = struct {
	addr          string
	token         string
	allowEmptyTok bool
	noWeb         bool
	webDir        string
	daemon        bool
}{}

var serveReloadOpts struct{ timeout int }

// serveRuntimeFile resolves daemon files next to an explicitly selected -c
// config. With no -c flag the long-standing user config directory remains the
// source, so ordinary starts keep their existing paths.
func serveRuntimeFile(name string) string {
	if raw := strings.TrimSpace(config.InputCfgFile); raw != "" {
		if abs, err := filepath.Abs(raw); err == nil {
			return filepath.Join(filepath.Dir(abs), "run", name)
		}
	}
	return config.RuntimeFilePath("run", name)
}

// servePIDFile / serveLogFile are the daemon-mode runtime files (c44):
// <config-dir>/run/serve.{pid,log}.
func servePIDFile() string { return serveRuntimeFile("serve.pid") }
func serveLogFile() string { return serveRuntimeFile("serve.log") }
func serveOutFile() string { return serveRuntimeFile("serve.out.log") }

// NewServeCmd builds the `serve` command: load config, wire the job service and
// the httpapi server, then start the HTTP control plane (plan §9-P5).
func NewServeCmd(infos ...buildinfo.Info) *gcli.Command {
	var info buildinfo.Info
	if len(infos) > 0 {
		info = infos[0]
	}
	return &gcli.Command{
		Name:    "serve",
		Desc:    "Start the gofer HTTP server",
		Aliases: []string{"s"},
		Config: func(c *gcli.Command) {
			bindConfigFlag(c)
			c.StrOpt(&serveOpts.addr, "addr", "", "", "HTTP listen address (default from config / 0.0.0.0:8765)")
			c.StrOpt(&serveOpts.token, "token", "", "", "bearer token override (prefer config/env)")
			c.BoolOpt(&serveOpts.allowEmptyTok, "allow-empty-token", "", false, "allow starting without a token")
			c.BoolOpt(&serveOpts.noWeb, "no-web", "", false, "disable the web console (static UI)")
			c.StrOpt(&serveOpts.webDir, "web-dir", "", "", "serve the web console from this on-disk dir (dev; e.g. web/dist)")
			c.BoolOpt(&serveOpts.daemon, "daemon", "d", false, "run in background (detached); logs to <config-dir>/run/serve.log")
		},
		Subs: append(append([]*gcli.Command{NewServeStopCmd(), NewServeReloadCmd()}, newServePlatformCommands()...), newServeManagementCommands(info)...),
		Func: func(c *gcli.Command, args []string) error {
			return runServe(c, args, info)
		},
	}
}

// NewServeReloadCmd builds `gofer serve reload`: request a reload from the
// locally running serve process through its pid-scoped signal/event.
func NewServeReloadCmd() *gcli.Command {
	return &gcli.Command{
		Name: "reload",
		Desc: "Reload the local serve process configuration without restarting",
		Config: func(c *gcli.Command) {
			bindConfigFlag(c)
			c.IntOpt(&serveReloadOpts.timeout, "timeout", "", 0, "seconds to wait for the reload result (default 10)")
		},
		Func: runServeReload,
	}
}

func runServeReload(c *gcli.Command, _ []string) error {
	resultPath := filepath.Join(filepath.Dir(servePIDFile()), "serve.reload.json")
	pid, err := daemon.ReadPIDFile(servePIDFile())
	if err != nil {
		return reloadServeOverHTTP(c, fmt.Sprintf("pidfile %s is unreadable (%v)", servePIDFile(), err), false)
	}
	if !daemon.PIDAlive(pid) {
		return reloadServeOverHTTP(c, fmt.Sprintf("pidfile %s names pid=%d, which is not running", servePIDFile(), pid), true)
	}
	since := time.Now()
	if err := daemon.RequestReload(pid); err != nil {
		return errorx.Failf(serve.ExitErr, "serve reload (pid=%d): %v", pid, err)
	}
	wait := time.Duration(serveReloadOpts.timeout) * time.Second
	result, err := waitForReloadResult(resultPath, since, wait)
	if err != nil {
		return errorx.Failf(serve.ExitErr, "serve reload (pid=%d): %v", pid, err)
	}
	printReloadResult(c, result)
	if result.Error != "" {
		return errorx.Failf(serve.ExitErr, "serve reload (pid=%d): %s", pid, result.Error)
	}
	return nil
}

// reloadServeOverHTTP is the fallback when the pidfile cannot name a live serve process
// (stale after a crash or a managed-service restart, or missing): a server that still
// answers on the configured address is reloaded through POST /v1/config/reload and
// the receipt printed like the signal path does. Only when no server answers either
// is it an error, which says which config directory was read (a default one is the usual
// cause: a gofer job's environment drops GOFER_CONFIG_DIR) and what to try instead.
func reloadServeOverHTTP(c *gcli.Command, why string, stale bool) error {
	cli, err := newClient(config.InputCfgFile, "", "")
	var res client.ConfigReload
	if err == nil {
		res, err = cli.ReloadConfig()
	}
	if err != nil {
		state := "the pidfile is missing"
		if stale {
			state = "the pidfile is stale"
		}
		return errorx.Failf(serve.ExitErr, "serve reload: %s and the local server did not answer over HTTP either (%v); "+
			"%s — %s; start the server, or reload a running one with `gofer tool api config/reload -X POST`",
			why, err, state, reloadConfigDirHint())
	}
	printReloadResult(c, config.ReloadResult{Rev: res.Rev, Path: res.Path, Changed: res.Changed, RestartRequired: res.RestartRequired})
	return nil
}

// reloadConfigDirHint names the directory `serve reload` read its pidfile and config from.
// With neither -c nor $GOFER_CONFIG_DIR that is the default directory, which is rarely the
// running server's: say so and point at -c.
func reloadConfigDirHint() string {
	dir := filepath.Dir(filepath.Dir(servePIDFile()))
	if strings.TrimSpace(config.InputCfgFile) == "" && strings.TrimSpace(os.Getenv(config.EnvConfigDir)) == "" {
		return fmt.Sprintf("this read the default config directory %s (neither -c nor $%s is set; a gofer job's environment drops $%s), "+
			"pass -c <the server's config.yaml>", dir, config.EnvConfigDir, config.EnvConfigDir)
	}
	return "this read the config directory " + dir
}

// NewServeStopCmd builds `gofer serve stop`: stop the running serve through its
// pidfile (the -d child, or a foreground instance a supervisor started). See
// stopDaemon for the platform-specific stop + wait semantics.
func NewServeStopCmd() *gcli.Command {
	return &gcli.Command{
		Name: "stop",
		Desc: "Stop a managed server, or an unregistered daemon via its pidfile",
		Config: func(c *gcli.Command) {
			bindConfigFlag(c)
			c.StrOpt(&manageOpts.name, "name", "", servicemgr.DefaultName, "managed instance name")
		},
		Func: runServeStop,
	}
}

// A narrow seam lets the unregistered pidfile-stop test isolate its native
// namespace; production still probes the OS and refuses foreign registrations.
var nativeServeExistsForStop = managedNativeExists

func runServeStop(c *gcli.Command, _ []string) error {
	m, err := managerFor(manageOpts.name)
	if err != nil {
		return err
	}
	if _, err := m.LoadSpec(); err == nil {
		ctx, cancel := managementContext()
		defer cancel()
		if err := managedStop(ctx, m); err != nil {
			return err
		}
		c.Printf("stopped %s\n", m.Name)
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if exists, err := nativeServeExistsForStop(ctx, m); err != nil {
		return err
	} else if exists {
		return fmt.Errorf("native registration %s exists without a matching Gofer spec", m.Name)
	}
	if m.Name != servicemgr.DefaultName {
		return fmt.Errorf("%s is not registered", m.Name)
	}
	return stopDaemon(c, servePIDFile(), "serve")
}

// serveHealthURL is the local /health URL the `serve -d` parent polls, or "" when the
// listen address cannot be determined (then the parent only watches for an early exit).
func serveHealthURL() string {
	addr := serveOpts.addr
	if addr == "" {
		cfg, _, err := config.Load(config.InputCfgFile)
		if err != nil {
			return ""
		}
		addr = cfg.Server.Addr
	}
	if addr == "" {
		addr = config.DefaultAddr
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil || port == "" {
		return ""
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port) + "/health"
}

// healthOK reports whether url answers 200 within a short timeout.
func healthOK(url string) bool {
	resp, err := (&http.Client{Timeout: time.Second}).Get(url)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

// runServe loads the config and hands the resolved flags to serve.Start, which
// owns the process orchestration (BP2: config-path print, overlay merge, Core
// assembly, sweeper/probe/reload loops, httpapi). The command layer keeps only
// flag binding + config loading + the thin call.
func runServe(c *gcli.Command, _ []string, info buildinfo.Info) error {
	// A client node owns no config to serve (and must not start a second control
	// plane next to the remote one it talks to): refuse before the daemon re-exec.
	if config.IsClientRunMode() {
		return clientModeRefusal("serve starts a local server from a local config")
	}
	// -d/--daemon: the parent re-execs itself detached, prints the child pid and
	// returns; the detached child re-enters runServe with daemon.Daemonized()==true
	// and runs the real server below (c44). A second start is refused when a live
	// pidfile exists.
	if serveOpts.daemon && !daemon.Daemonized() {
		// Wait for the child to answer /health (or die): printing "started" for a child
		// that exited at once sent users hunting for a server that was never there.
		opts := daemon.Options{Name: "serve", PIDPath: servePIDFile(), LogPath: serveOutFile(), Settle: 3 * time.Second}
		if url := serveHealthURL(); url != "" {
			opts.Settle = 20 * time.Second
			opts.Ready = func() bool { return healthOK(url) }
		}
		pid, err := daemon.Spawn(opts)
		if err != nil {
			return errorx.Failf(serve.ExitErr, "%v", err)
		}
		c.Printf("%s\n", cliText("cli.daemon.serve.daemon_started", "pid", pid, "log", serveLogFile()))
		return nil
	}
	// Detached child (Daemonized), or a foreground start: the real process runs
	// below and claims the pidfile itself.
	cfg, cfgPath, err := config.Load(config.InputCfgFile)
	if err != nil {
		return errorx.Failf(serve.ExitErr, "%v", err)
	}
	// Record this process in the pidfile whether we were started with -d or in the
	// foreground (a supervisor / a terminal), so `serve stop` finds us either way.
	// A pidfile another live process holds is left alone — never refuse startup
	// over it (a real second instance fails on the port bind).
	release, owned := daemon.Claim(servePIDFile())
	defer release()
	if !owned {
		slog.Warn("daemon.pidfile_busy", "component", "serve", "pidfile", servePIDFile())
	}
	logPath := cfg.Log.File
	if logPath, err = config.ResolveLocalPath("log.file", logPath); err != nil {
		return errorx.Failf(serve.ExitErr, "%v", err)
	}
	if logPath == "" {
		logPath = serveLogFile()
	}
	if cfg.Log.Dir != "" && cfg.Log.File == "" {
		logDir, pathErr := config.ResolveLocalPath("log.dir", cfg.Log.Dir)
		if pathErr != nil {
			return errorx.Failf(serve.ExitErr, "%v", pathErr)
		}
		logPath = filepath.Join(logDir, "serve.log")
	}
	if err := logx.ConfigureFile(logx.FileOptions{Path: logPath, MaxSizeMB: cfg.Log.MaxSizeMB, MaxAgeDays: cfg.Log.MaxAgeDays, MaxBackups: cfg.Log.MaxBackups, Explicit: cfg.Log.File != "" || cfg.Log.Dir != "", Component: "serve"}); err != nil {
		return errorx.Failf(serve.ExitErr, "%v", err)
	}

	return serve.Start(c, cfg, serve.Opts{
		Addr:          serveOpts.addr,
		Token:         serveOpts.token,
		AllowEmptyTok: serveOpts.allowEmptyTok,
		NoWeb:         serveOpts.noWeb,
		WebDir:        serveOpts.webDir,
		// cfgPath is the path actually selected by config.Load (including
		// discovery). The reload loop uses that same path, not the raw -c
		// input which may be empty or relative.
		CfgPath: cfgPath,
		Build:   info,
	})
}
