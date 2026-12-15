package commands

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/gookit/gcli/v3"
	"github.com/inhere/gofer/internal/buildinfo"
	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/daemon"
	"github.com/inhere/gofer/internal/servicemgr"
)

type serveRegisterOptions struct {
	name, exe, workDir, scope, runAs               string
	addr, webDir                                   string
	elevated, adopt, start, noWeb, allowEmptyToken bool
}

type serveManageOptions struct {
	name   string
	asJSON bool
}
type serveLogsOptions struct {
	name            string
	lines           int
	follow, journal bool
}
type serveUpgradeOptions struct {
	name, binary string
	noWait       bool
	// drainTimeout is how long the upgrade waits for in-flight jobs before it gives up
	// (gofer-dzv3). The one-click update passes a shorter window than the default
	// because it waited for the machine to be idle immediately before.
	drainTimeout string
}

// defaultServeUpgradeDrain is the drain window a hand-run `serve upgrade` uses.
const defaultServeUpgradeDrain = "5m"

type serveUpgradeStatusOptions struct {
	name   string
	asJSON bool
}

var registerOpts serveRegisterOptions
var manageOpts serveManageOptions
var logsOpts serveLogsOptions
var upgradeOpts serveUpgradeOptions
var upgradeStatusOpts serveUpgradeStatusOptions
var managedRegisterNative = managedRegister
var managedNativeStatusRead = managedNativeStatus
var managedPortOwned = servicemgr.OwnsListeningPort

// managedNativeExistsRead is the existence probe `serve status` runs when no spec
// is found; a seam so tests can pin the empty case on a host that has a real
// registration with the same name.
var managedNativeExistsRead = managedNativeExists

type nativeServeStatus struct {
	Installed      bool
	Active         bool
	NativeState    string
	Server         daemon.ProcessIdentity
	Supervisor     daemon.ProcessIdentity
	ApplicationLog string
	IdentityError  string
	// LastExit is the last exit of the managed server that nobody asked for
	// (gofer-opre). A backend that does not supervise the process itself (Linux, where
	// systemd restarts it) leaves it nil.
	LastExit *servicemgr.LastExit
}

type serveStatusOutput struct {
	Name              string             `json:"name"`
	Backend           servicemgr.Backend `json:"backend,omitempty"`
	Registered        bool               `json:"registered"`
	NativeState       string             `json:"native_state,omitempty"`
	Active            bool               `json:"active"`
	ServerPID         int                `json:"server_pid,omitempty"`
	SupervisorPID     int                `json:"supervisor_pid,omitempty"`
	ServerVerified    bool               `json:"server_verified"`
	PortOwned         bool               `json:"port_owned"`
	Health            string             `json:"health"`
	IdentityError     string             `json:"identity_error,omitempty"`
	RegisteredVersion string             `json:"registered_version,omitempty"`
	RunningVersion    string             `json:"running_version,omitempty"`
	VersionError      string             `json:"version_error,omitempty"`
	ConfigFile        string             `json:"config_file,omitempty"`
	Executable        string             `json:"executable,omitempty"`
	ApplicationLog    string             `json:"application_log,omitempty"`
	// ConfigFiles lists every config file this status run read: the managed spec's
	// (what the service runs) and, when -c points elsewhere, this CLI's own.
	ConfigFiles []string `json:"config_files,omitempty"`
	// DotenvFiles is what config.LoadDotenv actually loaded in THIS process, in load
	// order. The service loads its own config dir's .env only (gofer-t9md).
	DotenvFiles []string `json:"dotenv_files,omitempty"`
	// VersionAuthMismatch is set when the /v1/stats probe got 401: this CLI's token
	// is not one the service accepts (gofer-t9md).
	VersionAuthMismatch *versionAuthMismatch `json:"version_auth_mismatch,omitempty"`
	// HealthFailing names the server self-check items that are failing (design
	// 2026-11-14 §5), read from /v1/stats. A non-empty list is the degraded verdict:
	// the service runs, a part of it does not.
	HealthFailing []string `json:"health_failing,omitempty"`
	// AuthToken is where the managed service's auth token comes from and whether
	// this terminal resolves the same one (gofer-t9md). Never the value itself.
	AuthToken *serveAuthTokenStatus `json:"auth_token,omitempty"`
	// LastExit is the last exit of the managed server that nobody asked for, as the
	// supervisor recorded it (gofer-opre): when, which code, and how long it had been up.
	LastExit *servicemgr.LastExit `json:"last_exit,omitempty"`
	// portListening is set when the configured port is not owned by the verified
	// server: whether anything at all accepts connections there (exit-code input).
	portListening bool
	// Background marks that no managed spec exists, but the `serve -d` pidfile
	// (<config-dir>/run/serve.pid) is present: the status describes that unmanaged
	// background process (or its stale pidfile) instead of a registered service.
	Background bool `json:"background,omitempty"`
	// DaemonStale marks a pidfile that names no live process.
	DaemonStale bool `json:"daemon_stale,omitempty"`
	// PIDFile is the inspected daemon pidfile.
	PIDFile string `json:"pidfile,omitempty"`
	// ListenAddr is the configured listen address (server.addr) of the daemon.
	ListenAddr string `json:"listen_addr,omitempty"`
}

// versionAuthMismatch is the diagnosis of a 401 from the version probe: the token
// this CLI sent and the one the service accepts, both by source and mask.
type versionAuthMismatch struct {
	CLI    config.TokenSource `json:"cli"`
	Server config.TokenSource `json:"server"`
}

// serveAuthTokenStatus is the `serve status --json` view of the managed auth
// token: the service's own source, the source this terminal would use, and
// whether the two agree (by value). Credentials lists every token the
// server accepts (legacy + server.callers + server.workers) resolved from the
// SERVICE's environment, so a caller whose variable is empty there shows up.
type serveAuthTokenStatus struct {
	Service        config.TokenSource   `json:"service"`
	CurrentProcess config.TokenSource   `json:"current_process"`
	Match          bool                 `json:"match"`
	Credentials    []config.TokenSource `json:"credentials,omitempty"`
	// Persistent is the persistent-environment variable (Windows User / Machine)
	// that the service inherits and that overrides the .env value (gofer-t9md).
	Persistent *persistentShadow `json:"persistent_env,omitempty"`
	// UnreadDotenv lists dotenv files this process loaded that the service does not.
	UnreadDotenv []string `json:"unread_dotenv,omitempty"`
}

func newServeManagementCommands(info buildinfo.Info) []*gcli.Command {
	register := &gcli.Command{Name: "register", Desc: cliText("cli.serve.register.desc"),
		Config: func(c *gcli.Command) {
			bindConfigFlag(c)
			c.StrOpt(&registerOpts.name, "name", "", servicemgr.DefaultName, "managed instance name")
			c.StrOpt(&registerOpts.exe, "exe", "", "", "server executable path (default current Gofer)")
			c.StrOpt(&registerOpts.workDir, "work-dir", "", "", "server working directory (default config directory)")
			c.StrOpt(&registerOpts.scope, "scope", "", "", "Linux system|user scope (default system)")
			c.StrOpt(&registerOpts.runAs, "run-as", "", "", "account for a Linux system service")
			c.BoolOpt(&registerOpts.elevated, "elevated", "", false, "register an elevated Windows task")
			c.BoolOpt(&registerOpts.adopt, "adopt", "", false, "adopt a verified legacy Gofer Windows task")
			c.BoolOpt(&registerOpts.start, "start", "", false, "start after registration")
			c.StrOpt(&registerOpts.addr, "addr", "", "", "non-secret listen address override")
			c.BoolOpt(&registerOpts.noWeb, "no-web", "", false, "disable embedded Web")
			c.StrOpt(&registerOpts.webDir, "web-dir", "", "", "on-disk Web directory")
			c.BoolOpt(&registerOpts.allowEmptyToken, "allow-empty-token", "", false, "allow server without an auth token")
		}, Func: func(c *gcli.Command, _ []string) error { return runServeRegister(c, info) }}
	start := &gcli.Command{Name: "start", Desc: cliText("cli.serve.start.desc"), Config: bindManageName,
		Func: func(c *gcli.Command, _ []string) error { return runServeManagedAction(c, "start") }}
	restart := &gcli.Command{Name: "restart", Desc: cliText("cli.serve.restart.desc"), Config: bindManageName,
		Func: func(c *gcli.Command, _ []string) error { return runServeManagedAction(c, "restart") }}
	uninstall := &gcli.Command{Name: "uninstall", Desc: cliText("cli.serve.uninstall.desc"), Config: bindManageName,
		Func: func(c *gcli.Command, _ []string) error { return runServeManagedAction(c, "uninstall") }}
	status := &gcli.Command{Name: "status", Desc: cliText("cli.serve.status.desc"), Config: func(c *gcli.Command) {
		bindManageName(c)
		c.BoolOpt(&manageOpts.asJSON, "json", "", false, "print JSON")
		// The verdict is already in the output (state=...) and the exit code; the
		// default handler would print the coded error again (and corrupt --json).
		c.On(gcli.EvtCmdRunError, func(*gcli.HookCtx) bool { return true })
	}, Func: runServeManagedStatus}
	logs := &gcli.Command{Name: "logs", Desc: cliText("cli.serve.logs.desc"), Config: func(c *gcli.Command) {
		bindConfigFlag(c)
		c.StrOpt(&logsOpts.name, "name", "", servicemgr.DefaultName, "managed instance name")
		c.IntOpt(&logsOpts.lines, "lines", "n", 50, "last N lines (1..1000)")
		c.BoolOpt(&logsOpts.follow, "follow", "f", false, "follow appended lines")
		c.BoolOpt(&logsOpts.journal, "journal", "", false, "read Linux systemd journal instead")
	}, Func: runServeManagedLogs}
	upgradeStatus := &gcli.Command{Name: "status", Desc: cliText("cli.serve.upgrade.status.desc"), Config: func(c *gcli.Command) {
		bindConfigFlag(c)
		c.StrOpt(&upgradeStatusOpts.name, "name", "", servicemgr.DefaultName, "managed instance name")
		c.BoolOpt(&upgradeStatusOpts.asJSON, "json", "", false, "print JSON")
		c.AddArg("upgrade_id", "durable upgrade id", true)
	}, Func: runServeUpgradeStatus}
	upgrade := &gcli.Command{Name: "upgrade", Desc: cliText("cli.serve.upgrade.desc"), Config: func(c *gcli.Command) {
		bindConfigFlag(c)
		c.StrOpt(&upgradeOpts.name, "name", "", servicemgr.DefaultName, "managed instance name")
		c.StrOpt(&upgradeOpts.binary, "binary", "", "", "prebuilt candidate binary path")
		c.BoolOpt(&upgradeOpts.noWait, "no-wait", "", false, "return after durable drain acceptance")
		c.StrOpt(&upgradeOpts.drainTimeout, "drain-timeout", "", defaultServeUpgradeDrain, "how long the drain waits for in-flight jobs before giving up, as a duration (e.g. 90s, 5m)")
	}, Subs: []*gcli.Command{upgradeStatus}, Func: runServeUpgrade}
	return []*gcli.Command{register, start, restart, uninstall, status, logs, upgrade}
}

func bindManageName(c *gcli.Command) {
	bindConfigFlag(c)
	c.StrOpt(&manageOpts.name, "name", "", servicemgr.DefaultName, "managed instance name")
}

func managementContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 190*time.Second)
}

func managerFor(name string) (*servicemgr.Manager, error) {
	if name == "" {
		name = servicemgr.DefaultName
	}
	dir, err := config.ConfigDir()
	if err != nil {
		return nil, err
	}
	return servicemgr.NewManager(dir, name)
}

func runServeRegister(c *gcli.Command, info buildinfo.Info) error {
	if config.IsClientRunMode() {
		return clientModeRefusal("serve register requires local server configuration")
	}
	m, err := managerFor(registerOpts.name)
	if err != nil {
		return err
	}
	cfg, configFile, err := config.Load(config.InputCfgFile)
	if err != nil {
		return err
	}
	if configFile == "" {
		return errors.New("serve register requires an existing configuration file")
	}
	if fi, err := os.Stat(configFile); err != nil {
		return fmt.Errorf("service config file: %w", err)
	} else if fi.IsDir() {
		return errors.New("service config path is a directory")
	}
	exe := registerOpts.exe
	if exe == "" {
		exe, err = os.Executable()
		if err != nil {
			return err
		}
	}
	exe, err = filepath.Abs(exe)
	if err != nil {
		return err
	}
	exe = filepath.Clean(exe)
	workDir := registerOpts.workDir
	if workDir == "" {
		workDir = m.ConfigDir
	}
	workDir, err = filepath.Abs(workDir)
	if err != nil {
		return err
	}
	workDir = filepath.Clean(workDir)
	webDir := registerOpts.webDir
	if webDir != "" {
		webDir, err = config.ResolveLocalPathAt("--web-dir", webDir, m.ConfigDir)
		if err != nil {
			return err
		}
		if !filepath.IsAbs(webDir) {
			webDir = filepath.Join(workDir, webDir)
		}
		webDir = filepath.Clean(webDir)
	}
	spec := servicemgr.Spec{SchemaVersion: servicemgr.SpecSchema, Name: m.Name, Exe: exe, WorkDir: workDir,
		ConfigFile: filepath.Clean(configFile), ConfigDir: m.ConfigDir,
		RuntimeDir: filepath.Join(filepath.Dir(configFile), "run"),
		Serve: servicemgr.ServeOptions{Addr: registerOpts.addr, NoWeb: registerOpts.noWeb,
			WebDir: webDir, AllowEmptyToken: registerOpts.allowEmptyToken}}
	if err := managedRegisterSpec(registerOpts, &spec); err != nil {
		return err
	}
	if self, err := daemon.CurrentProcessIdentity(); err == nil && daemon.SameExecutable(self.Exe, spec.Exe) {
		spec.RegisteredVersion = info.DisplayVersion()
	}
	if err := spec.CheckFiles(); err != nil {
		return err
	}
	// gofer-t9md: the service does not inherit this terminal's environment. Warn (do
	// not block) when the token the service will read differs from the one this CLI
	// just used — the drift behind "web login worked until the server became a service".
	for _, line := range tokenWarningLines(compareManagedToken(cfg, spec, config.ProcessEnvView()), cfg, spec) {
		c.Printf("%s\n", line)
	}
	if registerOpts.start {
		if err := preflightManagedAssets(cfg, spec); err != nil {
			return err
		}
	}
	ctx, cancel := managementContext()
	defer cancel()
	if err := managedRegisterNative(ctx, m, spec, registerOpts); err != nil {
		return err
	}
	if registerOpts.start {
		if err := waitManagedReady(ctx, m); err != nil {
			return err
		}
	}
	c.Printf("registered %s (%s)\n", m.Name, spec.Backend)
	if registerOpts.start {
		c.Printf("started %s\n", m.Name)
	}
	return nil
}

func preflightManagedAssets(cfg *config.Config, spec servicemgr.Spec) error {
	// gofer-t9md: ask what the SERVICE will resolve, not this terminal. A token only
	// exported here passes an os.Getenv check and then the service refuses to start.
	if token, _ := config.ResolveServerToken(&cfg.Server, "", managedTokenView(spec)); !spec.Serve.AllowEmptyToken && token == "" {
		return errors.New("managed server would start without a token; set server.token/token_env or --allow-empty-token")
	}
	if cfg.Server.TLS != nil && cfg.Server.TLS.Addr != "" {
		if cfg.Server.TLS.CertFile == "" || cfg.Server.TLS.KeyFile == "" {
			return errors.New("managed TLS requires both certificate and key files")
		}
		cert, err := config.ResolveLocalPathAt("server.tls.cert_file", cfg.Server.TLS.CertFile, spec.ConfigDir)
		if err != nil {
			return err
		}
		key, err := config.ResolveLocalPathAt("server.tls.key_file", cfg.Server.TLS.KeyFile, spec.ConfigDir)
		if err != nil {
			return err
		}
		if !filepath.IsAbs(cert) {
			cert = filepath.Join(spec.WorkDir, cert)
		}
		if !filepath.IsAbs(key) {
			key = filepath.Join(spec.WorkDir, key)
		}
		if _, err := tls.LoadX509KeyPair(cert, key); err != nil {
			return fmt.Errorf("managed TLS certificate/key: %w", err)
		}
	}
	if !spec.Serve.NoWeb {
		webDir := spec.Serve.WebDir
		if webDir == "" {
			webDir = cfg.Server.WebDir
		}
		if webDir != "" {
			resolved, err := config.ResolveLocalPathAt("server.web_dir", webDir, spec.ConfigDir)
			if err != nil {
				return err
			}
			if !filepath.IsAbs(resolved) {
				resolved = filepath.Join(spec.WorkDir, resolved)
			}
			info, err := os.Stat(resolved)
			if err != nil {
				return fmt.Errorf("managed Web directory: %w", err)
			}
			if !info.IsDir() {
				return fmt.Errorf("managed Web path is not a directory: %s", resolved)
			}
			if _, err := os.ReadDir(resolved); err != nil {
				return fmt.Errorf("managed Web directory: %w", err)
			}
		}
	}
	return nil
}

func runServeManagedAction(c *gcli.Command, action string) error {
	m, err := managerFor(manageOpts.name)
	if err != nil {
		return err
	}
	if _, err := m.LoadSpec(); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%s is not registered; run serve register", m.Name)
		}
		return err
	}
	ctx, cancel := managementContext()
	defer cancel()
	switch action {
	case "start":
		err = managedStart(ctx, m)
	case "restart":
		err = managedRestart(ctx, m)
	case "uninstall":
		err = managedUninstall(ctx, m)
	default:
		return errors.New("unknown managed action")
	}
	if err != nil {
		return err
	}
	if action == "start" || action == "restart" {
		if err := waitManagedReady(ctx, m); err != nil {
			return err
		}
	}
	c.Printf("%s %s\n", action, m.Name)
	return nil
}

func waitManagedReady(ctx context.Context, m *servicemgr.Manager) error {
	readyCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	var last serveStatusOutput
	var lastErr error
	for {
		last, lastErr = inspectManagedStatus(readyCtx, m)
		if lastErr == nil && last.ServerVerified && last.PortOwned && last.Health == "healthy" {
			return nil
		}
		select {
		case <-readyCtx.Done():
			return fmt.Errorf("managed service %s did not become verified and healthy: status=%s identity=%s: %w: %v", m.Name, last.Health, last.IdentityError, readyCtx.Err(), lastErr)
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func runServeManagedStatus(c *gcli.Command, _ []string) error {
	m, err := managerFor(manageOpts.name)
	if err != nil {
		return serveStatusCheckError(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := inspectManagedStatus(ctx, m)
	if err != nil {
		return serveStatusCheckError(err)
	}
	state, code := classifyServeStatus(out)
	if manageOpts.asJSON {
		if err := json.NewEncoder(os.Stdout).Encode(serveStatusJSON{serveStatusOutput: out, State: state, ExitCode: code}); err != nil {
			return err
		}
		return serveStatusExitError(state, code)
	}
	c.Printf("name=%s registered=%t native=%s active=%t server_pid=%d verified=%t port_owned=%t health=%s registered_version=%s running_version=%s\n",
		out.Name, out.Registered, out.NativeState, out.Active, out.ServerPID, out.ServerVerified,
		out.PortOwned, out.Health, out.RegisteredVersion, out.RunningVersion)
	for _, line := range backgroundStatusLines(&out) {
		c.Printf("%s\n", line)
	}
	if out.IdentityError != "" {
		c.Printf("identity: %s\n", out.IdentityError)
		for _, line := range identityMismatchHintLines(out) {
			c.Printf("%s\n", line)
		}
	}
	if len(out.HealthFailing) > 0 {
		c.Printf("health_failing: %s\n", strings.Join(out.HealthFailing, ", "))
	}
	if e := out.LastExit; e != nil {
		// gofer-opre: the operator's "why did the server restart" answer, without
		// digging through <name>.supervisor.log.
		c.Printf("last_exit: %s exit_code=%d (0x%x) uptime=%s\n", e.At.Format(time.RFC3339), e.ExitCode,
			uint32(e.ExitCode), (time.Duration(e.UptimeSec) * time.Second).String())
	}
	for _, line := range statusFileLines(&out) {
		c.Printf("%s\n", line)
	}
	if out.VersionError != "" {
		c.Printf("running version: %s\n", out.VersionError)
	}
	for _, line := range versionAuthHintLines(out.VersionAuthMismatch) {
		c.Printf("%s\n", line)
	}
	if out.AuthToken != nil {
		for _, line := range tokenStatusLines(out.AuthToken) {
			c.Printf("%s\n", line)
		}
	}
	c.Printf("state=%s\n", state)
	return serveStatusExitError(state, code)
}

func inspectManagedStatus(ctx context.Context, m *servicemgr.Manager) (serveStatusOutput, error) {
	out := serveStatusOutput{Name: m.Name, Health: "unverified"}
	spec, err := m.LoadSpec()
	if errors.Is(err, os.ErrNotExist) {
		exists, nativeErr := managedNativeExistsRead(ctx, m)
		if nativeErr != nil {
			return out, nativeErr
		}
		if exists {
			return out, errors.New("same-name native registration exists without a matching Gofer spec")
		}
		out.ConfigFiles, out.DotenvFiles = cliStatusConfigFiles(), loadedDotenvFilesAbs()
		inspectServeDaemonStatus(ctx, m, &out)
		return out, nil
	}
	if err != nil {
		return out, err
	}
	native, err := managedNativeStatusRead(ctx, m)
	if errors.Is(err, os.ErrNotExist) {
		out.Backend, out.ConfigFile, out.Executable = spec.Backend, spec.ConfigFile, spec.Exe
		out.ConfigFiles, out.DotenvFiles = statusConfigFiles(spec), loadedDotenvFilesAbs()
		out.IdentityError = "Gofer spec exists but native registration is missing"
		return out, nil
	}
	if err != nil {
		return out, err
	}
	out.Backend, out.Registered, out.NativeState, out.Active = spec.Backend, native.Installed, native.NativeState, native.Active
	out.ConfigFile, out.Executable, out.RegisteredVersion = spec.ConfigFile, spec.Exe, spec.RegisteredVersion
	out.ConfigFiles, out.DotenvFiles = statusConfigFiles(spec), loadedDotenvFilesAbs()
	out.AuthToken = managedAuthTokenStatus(spec)
	out.ServerPID, out.SupervisorPID = native.Server.PID, native.Supervisor.PID
	out.LastExit = native.LastExit
	out.ServerVerified = native.Server.PID > 0 && native.IdentityError == ""
	out.IdentityError = native.IdentityError
	out.ApplicationLog = native.ApplicationLog
	if out.ApplicationLog == "" {
		out.ApplicationLog, err = managedApplicationLog(spec)
		if err != nil {
			return out, err
		}
	}
	if !out.Registered || !out.Active || !out.ServerVerified {
		return out, nil
	}
	configValue, _, err := config.Load(spec.ConfigFile)
	if err != nil {
		return out, err
	}
	addr := spec.Serve.Addr
	if addr == "" {
		addr = configValue.Server.Addr
	}
	host, rawPort, err := net.SplitHostPort(addr)
	if err != nil {
		out.IdentityError = "invalid configured listen address"
		return out, nil
	}
	port, err := strconv.ParseUint(rawPort, 10, 16)
	if err != nil || port == 0 {
		out.IdentityError = "invalid configured listen port"
		return out, nil
	}
	if host == "" || host == "0.0.0.0" {
		host = "127.0.0.1"
	}
	if host == "::" {
		host = "::1"
	}
	owned, ownerErr := managedPortOwned(out.ServerPID, host, uint16(port))
	if ownerErr != nil {
		out.IdentityError = ownerErr.Error()
		return out, nil
	}
	out.PortOwned = owned
	if !owned {
		out.IdentityError = "configured port is not owned by the verified server PID"
		out.portListening = managedPortListening(host, rawPort)
		return out, nil
	}
	probeHost := host
	if host != "127.0.0.1" && host != "::1" {
		probeHost = host
	}
	probeCtx, done := context.WithTimeout(ctx, 2*time.Second)
	defer done()
	req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, "http://"+net.JoinHostPort(probeHost, rawPort)+"/health", nil)
	if err != nil {
		return out, err
	}
	client := &http.Client{Timeout: 2 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		out.Health = "unreachable"
		return out, nil
	}
	resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		confirmed, confirmErr := managedNativeStatusRead(ctx, m)
		if confirmErr != nil || confirmed.Server != native.Server || !confirmed.Active {
			out.IdentityError = "managed process changed during health probe"
			return out, nil
		}
		ownedAgain, ownErr := managedPortOwned(out.ServerPID, host, uint16(port))
		if ownErr != nil || !ownedAgain {
			out.IdentityError = "managed port ownership changed during health probe"
			return out, nil
		}
		out.Health = "healthy"
		cliToken, cliSrc := cliStatsToken(&configValue.Server)
		version, failing, versionErr := readManagedRuntimeVersion(probeCtx, client, probeHost, rawPort, cliToken)
		out.HealthFailing = failing
		if versionErr != nil {
			out.VersionError = versionErr.Error()
			var authErr statsAuthError
			if errors.As(versionErr, &authErr) {
				mismatch := &versionAuthMismatch{CLI: cliSrc}
				if out.AuthToken != nil {
					mismatch.Server = out.AuthToken.Service
				}
				out.VersionAuthMismatch = mismatch
			}
		} else {
			out.RunningVersion = version
		}
		// A foreign process may take the port between /health and /v1/stats.
		// Only attach the returned version while the original native identity
		// and socket ownership still match after the version response.
		confirmed, confirmErr = managedNativeStatusRead(ctx, m)
		ownedAgain, ownErr = managedPortOwned(out.ServerPID, host, uint16(port))
		if confirmErr != nil || confirmed.Server != native.Server || !confirmed.Active || ownErr != nil || !ownedAgain {
			out.Health = "unverified"
			out.RunningVersion = ""
			out.VersionError = "managed identity or port changed during version query"
		}
	} else {
		out.Health = fmt.Sprintf("http_%d", resp.StatusCode)
	}
	return out, nil
}

// statsAuthError is the 401 from the /v1/stats probe: the token this CLI sent is
// not one the server accepts — the “web login worked, then not” case
// (gofer-t9md).
type statsAuthError struct{ status int }

func (e statsAuthError) Error() string { return fmt.Sprintf("stats returned HTTP %d", e.status) }

func readManagedRuntimeVersion(ctx context.Context, client *http.Client, host, port, token string) (string, []string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+net.JoinHostPort(host, port)+"/v1/stats", nil)
	if err != nil {
		return "", nil, err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", nil, fmt.Errorf("stats unavailable: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		if resp.StatusCode == http.StatusUnauthorized {
			return "", nil, statsAuthError{status: resp.StatusCode}
		}
		return "", nil, fmt.Errorf("stats returned HTTP %d", resp.StatusCode)
	}
	var payload struct {
		Version string `json:"version"`
		// HealthFailing is the server self-check's failing item names; absent while healthy.
		HealthFailing []string `json:"health_failing"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&payload); err != nil {
		return "", nil, fmt.Errorf("decode stats version: %w", err)
	}
	if payload.Version == "" {
		return "", payload.HealthFailing, errors.New("stats has no build version")
	}
	return payload.Version, payload.HealthFailing, nil
}

func managedApplicationLog(spec servicemgr.Spec) (string, error) {
	cfg, _, err := config.Load(spec.ConfigFile)
	if err != nil {
		return "", err
	}
	if cfg.Log.File != "" {
		path, err := config.ResolveLocalPathAt("log.file", cfg.Log.File, spec.ConfigDir)
		if err != nil {
			return "", err
		}
		if !filepath.IsAbs(path) {
			path = filepath.Join(spec.WorkDir, path)
		}
		return filepath.Clean(path), nil
	}
	if cfg.Log.Dir != "" {
		dir, err := config.ResolveLocalPathAt("log.dir", cfg.Log.Dir, spec.ConfigDir)
		if err != nil {
			return "", err
		}
		if !filepath.IsAbs(dir) {
			dir = filepath.Join(spec.WorkDir, dir)
		}
		return filepath.Join(dir, "serve.log"), nil
	}
	return filepath.Join(spec.RuntimeDir, "serve.log"), nil
}
