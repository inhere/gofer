package commands

import (
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"github.com/gookit/gcli/v3"
	"github.com/gookit/goutil/errorx"

	"github.com/inhere/gofer/internal/client"
	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/configlint"
)

// configExitErr is the process exit code returned when `config validate` finds
// a failing check. gcli derives a non-zero exit from errorx.ErrorCoder errors
// (mirrors serveExitErr), so CI can gate on the config being valid.
const configExitErr = 2


// per-project filesystem/reference checks for every registered project.
func NewConfigCmd() *gcli.Command {
	return &gcli.Command{
		Name:    "config",
		Desc:    cliText("cli.config.desc"),
		Aliases: []string{"cfg"},
		Subs: []*gcli.Command{
			{
				Name:    "validate",
				Desc:    cliText("cli.config.validate.desc"),
				Aliases: []string{"check"},
				Config: func(c *gcli.Command) {
					bindConfigFlag(c)
					c.AddArg("target", "what to validate: server (default) | worker", false)
				},
				Func: runConfigValidate,
			},
			{
				Name: "show",
				Desc: cliText("cli.config.show.desc"),
				Config: func(c *gcli.Command) {
					bindConfigFlag(c)
					c.AddArg("key", "project key", true)
				},
				Func: runConfigShow,
			},
			{
				Name: "edit",
				Desc: cliText("cli.config.edit.desc"),
				Config: func(c *gcli.Command) {
					bindConfigFlag(c)
					c.StrOpt(&configOpts.editKey, "key", "k", "", "open the file holding this top-level section (e.g. agents) when the config is split with include")
				},
				Func: runConfigEdit,
			},
			{
				Name: "split",
				Desc: cliText("cli.config.split.desc"),
				Config: func(c *gcli.Command) {
					bindConfigFlag(c)
					c.StrOpt(&configOpts.splitKeys, "keys", "", strings.Join(config.DefaultSplitKeys, ","), "comma-separated top-level sections to move")
					c.StrOpt(&configOpts.splitDir, "dir", "", "config.d", "directory for the section files, relative to the main config file")
					c.BoolOpt(&configOpts.dryRun, "dry-run", "", false, "print what would change without writing")
				},
				Func: runConfigSplit,
			},
			{
				Name: "lint",
				Desc: cliText("cli.config.lint.desc"),
				Config: func(c *gcli.Command) {
					bindConfigFlag(c)
					c.AddArg("target", "what to lint: server (default, config.yaml and its include files) | worker (worker.yaml)", false)
					c.BoolOpt(&configOpts.fix, "fix", "", false, "delete the removable keys (files are backed up; the result is checked to load the same)")
				},
				Func: runConfigLint,
			},
			{
				Name: "info",
				Desc: cliText("cli.config.info.desc"),
				Config: func(c *gcli.Command) {
					bindConfigFlag(c)
				},
				Func: runConfigInfo,
			},
			newConfigStoreCmd(),
			newConfigEntryCmd(),
			newConfigDoctorCmd(),
			newConfigMigrateCmd(),
			newConfigExportCmd(),
		},
	}
}

// configOpts holds the `config` subcommands' flags.
var configOpts struct {
	editKey   string
	splitKeys string
	splitDir  string
	dryRun    bool
	fix       bool
	// offline / db / yes belong to the offline repair commands (config_offline.go).
	offline bool
	db      string
	yes     bool
	// rootAdmin / includeSecrets / output belong to `config migrate` and `config export`
	// (config_migrate.go).
	rootAdmin      string
	includeSecrets bool
	output         string
}

// runConfigLint prints configlint's report, or applies its removals with --fix.
func runConfigLint(c *gcli.Command, _ []string) error {
	if config.IsClientRunMode() {
		return clientModeRefusal("config lint reads a local config")
	}
	kind := configlint.TargetServer
	if a := c.Arg("target"); a != nil && a.String() != "" {
		kind = configlint.Target(strings.ToLower(a.String()))
	}
	var path string
	var err error
	switch kind {
	case configlint.TargetServer:
		path, err = config.Resolve(config.InputCfgFile)
	case configlint.TargetWorker:
		path = config.InputCfgFile
		if path == "" {
			path, err = config.UserWorkerConfigPath()
		}
	default:
		return errorx.Failf(configExitErr, "unknown lint target %q (use: server | worker)", kind)
	}
	if err != nil {
		return errorx.Failf(configExitErr, "%v", err)
	}
	if path == "" {
		return errorx.Failf(configExitErr, "no config file found")
	}
	host, _ := os.Hostname()
	c.Printf("judged against this machine (%s): built-in defaults of this gofer build\n", dashIfEmpty(host))
	if configOpts.fix {
		res, err := configlint.Fix(path, kind)
		if err != nil {
			return errorx.Failf(configExitErr, "%v", err)
		}
		lines := 0
		for _, f := range res.Removed {
			c.Printf("removed %s:%d %s\n", relToConfig(path, f.File), f.Line, f.Path)
			lines += f.Lines
		}
		if len(res.Removed) == 0 {
			c.Println("nothing to remove")
			return nil
		}
		c.Printf("removed %d keys (%d lines); backups: %s\n", len(res.Removed), lines, strings.Join(res.Backups, ", "))
		if kind == configlint.TargetWorker {
			c.Println("the effective config is unchanged; a running worker picks it up on its next reload (gofer worker reload <id>)")
		} else {
			c.Println("the effective config is unchanged; a running server picks it up on its next reload (gofer serve reload)")
		}
		return nil
	}
	r, err := configlint.Lint(path, kind)
	if err != nil {
		return errorx.Failf(configExitErr, "%v", err)
	}
	extends, unknown := 0, 0
	for _, f := range r.Findings {
		c.Printf("%s:%d  %s  %s\n", relToConfig(path, f.File), f.Line, f.Path, f.Reason)
		if f.Kind == configlint.KindUnknown {
			unknown++
		}
		if f.Kind == configlint.KindExtends {
			extends++
			for _, l := range strings.Split(f.Suggestion, "\n") {
				c.Printf("    | %s\n", l)
			}
		}
	}
	keys, lines := r.Removable()
	c.Printf("summary: %d keys can be removed (%d lines, gofer config lint --fix), %d agents can use extends: builtin, %d unknown keys\n", keys, lines, extends, unknown)
	return nil
}

// relToConfig shows file relative to the main config's directory when it is inside it.
func relToConfig(mainPath, file string) string {
	if rel, err := filepath.Rel(filepath.Dir(mainPath), file); err == nil && !strings.HasPrefix(rel, "..") {
		return filepath.ToSlash(rel)
	}
	return file
}

// runConfigSplit moves sections of the server config into their own files
// (config.SplitConfig does the work and the equivalence check).
func runConfigSplit(c *gcli.Command, _ []string) error {
	if config.IsClientRunMode() {
		return clientModeRefusal("config split rewrites a local config")
	}
	path, err := config.Resolve(config.InputCfgFile)
	if err != nil {
		return errorx.Failf(configExitErr, "%v", err)
	}
	if path == "" {
		return errorx.Failf(configExitErr, "no config file found")
	}
	var keys []string
	for _, k := range strings.Split(configOpts.splitKeys, ",") {
		if k = strings.TrimSpace(k); k != "" {
			keys = append(keys, k)
		}
	}
	res, err := config.SplitConfig(path, keys, configOpts.splitDir, configOpts.dryRun)
	if err != nil {
		return errorx.Failf(configExitErr, "%v", err)
	}
	sections := make([]string, 0, len(res.Files))
	for k := range res.Files {
		sections = append(sections, k)
	}
	sort.Strings(sections)
	verb := "moved"
	if configOpts.dryRun {
		verb = "would move"
	}
	for _, k := range sections {
		c.Printf("%s %s -> %s\n", verb, k, res.Files[k])
	}
	skipped := make([]string, 0, len(res.Skipped))
	for k := range res.Skipped {
		skipped = append(skipped, k)
	}
	sort.Strings(skipped)
	for _, k := range skipped {
		c.Printf("skipped %s: %s\n", k, res.Skipped[k])
	}
	if configOpts.dryRun {
		c.Printf("--- %s (new text) ---\n%s", res.Main, res.NewMain)
		return nil
	}
	c.Printf("main file %s now includes %s (backup: %s)\n", res.Main, strings.Join(res.Include, ", "), res.Backup)
	c.Println("the effective config is unchanged; a running server picks the files up on its next reload (gofer serve reload)")
	return nil
}

// configEditors is the editor lookup chain for `config edit` (in priority order):
// the user's $VISUAL / $EDITOR first, then common interactive editors. The first
// one found on PATH is launched attached to the tty.
var configEditors = []string{"code", "vim", "nano"}

// runConfigEdit resolves the config file path (lookup chain) and opens it in an
// editor. It does NOT decode the config — a config that fails to parse is exactly
// when you most need to edit it — so it only resolves the path. When no config is
// found it tells the operator to scaffold one first (gofer init).
func runConfigEdit(c *gcli.Command, _ []string) error {
	// Nothing to open: a client node keeps only the connection env, and the file it
	// would want to edit (its .env) is not a gofer config at all.
	if config.IsClientRunMode() {
		return clientModeRefusal("config edit opens a local config")
	}
	path, err := config.Resolve(config.InputCfgFile)
	if err != nil {
		return errorx.Failf(configExitErr, "%v", err)
	}
	if path == "" {
		return errorx.Failf(configExitErr, "no config file found; run `gofer init` first")
	}

	if key := strings.TrimSpace(configOpts.editKey); key != "" {
		file, err := config.SectionFileOf(path, key)
		if err != nil {
			return errorx.Failf(configExitErr, "%v", err)
		}
		path = file
	}

	ed, tried := resolveEditor()
	if ed == "" {
		return errorx.Failf(configExitErr,
			"no usable editor found (tried %s); set $EDITOR or install one", strings.Join(tried, ", "))
	}

	c.Printf("editing %s with %s\n", path, ed)
	cmd := exec.Command(ed, path)
	// Hand the tty to the editor so an interactive editor (vim/nano) works.
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if runErr := cmd.Run(); runErr != nil {
		return errorx.Failf(configExitErr, "editor %s failed: %v", ed, runErr)
	}
	return nil
}

// resolveEditor probes $VISUAL / $EDITOR (the env-driven user preference) before
// the built-in fallbacks (configEditors), returning the first candidate actually
// present on PATH and the list of names tried (for the not-found error message).
// ed=="" means no usable editor was found.
func resolveEditor() (ed string, tried []string) {
	candidates := []string{os.Getenv("VISUAL"), os.Getenv("EDITOR")}
	candidates = append(candidates, configEditors...)

	for _, cand := range candidates {
		cand = strings.TrimSpace(cand)
		if cand == "" {
			continue
		}
		tried = append(tried, cand)
		if _, lookErr := exec.LookPath(cand); lookErr != nil {
			continue
		}
		return cand, tried
	}
	return "", tried
}

// runConfigInfo prints a diagnostic snapshot tailored to the node role
// (GOFER_RUN_MODE): server mode shows the serve config.yaml view; worker mode
// shows the worker.yaml view (worker_id / hub link(s) / served projects); client
// mode shows that there is NO local config and where the node gets its connection
// from — matching how `project`/`config validate` already branch on run mode. The
// token is NEVER printed — only whether it is set (SR403) — and neither is any
// secret value.
func runConfigInfo(c *gcli.Command, _ []string) error {
	mode := config.RunMode()

	c.Println("run_mode:")
	c.Printf("  %s (%s=%s)\n", mode, config.EnvRunMode, envOrUnset(config.EnvRunMode))

	c.Println("env:")
	c.Printf("  %s=%s\n", config.EnvConfigPath, envOrUnset(config.EnvConfigPath))
	c.Printf("  %s=%s\n", config.EnvConfigDir, envOrUnset(config.EnvConfigDir))
	c.Printf("  GOFER_TOKEN set=%s\n", envSetYesNo("GOFER_TOKEN"))

	var err error
	switch mode {
	case config.RunModeClient:
		err = printClientConfigInfo(c)
	case config.RunModeWorker:
		err = printWorkerConfigInfo(c)
	default:
		err = printServerConfigInfo(c)
	}
	if err != nil {
		return err
	}

	if mode == config.RunModeClient {
		// printClientConfigInfo already reported the submit target (it IS the only
		// thing a client node has); repeating it here would just be noise.
		return nil
	}

	// Client submit target: `job`/`wf`/`mcp` connect HERE (GOFER_SERVER_ADDR/TOKEN
	// from env/.env), distinct from the serve BIND address. Relevant in both roles
	// (a worker node can still run job/wf CLI). SR403: report only whether set.
	c.Println("client (job/wf submit target):")
	c.Printf("  GOFER_SERVER_ADDR=%s\n", envOrUnset("GOFER_SERVER_ADDR"))
	c.Printf("  GOFER_SERVER_TOKEN set=%s\n", envSetYesNo("GOFER_SERVER_TOKEN"))
	return nil
}

// printClientConfigInfo prints the client-node view (GOFER_RUN_MODE=client): a
// client holds no local config at all, so there is no path to show — only the
// connection env (<config-dir>/.env) it runs on. The address comes from
// GOFER_SERVER_ADDR (or an explicit --config, which a client node may still name),
// and the token is reported as set/not-set only (SR403).
func printClientConfigInfo(c *gcli.Command) error {
	cfg, _, err := config.Load(config.InputCfgFile)
	if err != nil {
		return errorx.Failf(configExitErr, "%v", err)
	}
	addr := cfg.Server.Addr
	if env := strings.TrimSpace(os.Getenv("GOFER_SERVER_ADDR")); env != "" {
		addr = env // the env (incl. <config-dir>/.env) is a client node's normal source
	}
	dir, err := config.ConfigDir()
	if err != nil {
		dir = ""
	}
	c.Println("config path:")
	c.Println("  (no local config in client mode)")
	c.Println("settings (client):")
	c.Printf("  server.addr:  %s\n", dashIfEmpty(addr))
	c.Printf("  server token: set=%s\n", envSetYesNo("GOFER_SERVER_TOKEN"))
	c.Printf("  config dir:   %s\n", dashIfEmpty(dir))
	return nil
}

// printServerConfigInfo prints the serve/config.yaml view (default role).
func printServerConfigInfo(c *gcli.Command) error {
	cfg, path, err := config.Load(config.InputCfgFile)
	if err != nil {
		return errorx.Failf(configExitErr, "%v", err)
	}
	c.Println("config path:")
	if path == "" {
		c.Println("  (none — defaults + discovery)")
	} else {
		c.Printf("  %s\n", path)
	}
	// gofer-arsj: a config split with include lists every file and its sections.
	if files := cfg.SourceFiles(); len(files) > 1 {
		bySection := cfg.SectionSources()
		c.Println("config files:")
		for _, f := range files {
			var keys []string
			for k, rel := range bySection {
				if filepath.Join(filepath.Dir(path), filepath.FromSlash(rel)) == f {
					keys = append(keys, k)
				}
			}
			sort.Strings(keys)
			c.Printf("  %s  [%s]\n", f, strings.Join(keys, ", "))
		}
	}
	pathView := cfg.Server.PathView
	if pathView == "" {
		pathView = "host"
	}
	c.Println("settings (server):")
	c.Printf("  server.addr:  %s\n", cfg.Server.Addr)
	c.Printf("  path_view:    %s\n", pathView)
	c.Printf("  web_enabled:  %v\n", cfg.Server.IsWebEnabled())
	c.Printf("  db_path:      %s\n", cfg.ResolveDBPath())
	c.Printf("  projects:     %d\n", len(cfg.Projects))
	c.Printf("  agents:       %d\n", len(cfg.Agents))
	c.Printf("  runners:      %d\n", len(cfg.Runners))
	return nil
}

// printWorkerConfigInfo prints the worker.yaml view (GOFER_RUN_MODE=worker):
// worker_id, the hub link(s) it dials, whether its bearer token resolves, and the
// projects/agents/runners it can run. A missing/undecodable worker.yaml is shown
// as a hint (not a hard error) so `config info` stays a diagnostic aid.
func printWorkerConfigInfo(c *gcli.Command) error {
	path, _ := config.UserWorkerConfigPath()
	c.Println("config path:")
	c.Printf("  %s\n", dashIfEmpty(path))

	wc, err := loadWorkerConfig(config.InputCfgFile)
	if err != nil {
		c.Println("settings (worker):")
		c.Printf("  worker.yaml: %v\n", err)
		c.Println("  hint: run `gofer init worker` to scaffold, or pass --worker-config <path>")
		return nil
	}
	c.Println("settings (worker):")
	c.Printf("  worker_id:         %s\n", dashIfEmpty(wc.WorkerID))
	c.Printf("  server_link.urls:  %s\n", dashIfEmpty(strings.Join(wc.ServerLink.URLs, ", ")))
	c.Printf("  server_link.token set=%s\n", boolYesNo(resolveWorkerToken(wc.ServerLink) != ""))
	c.Printf("  max_concurrent:    %d\n", wc.MaxConcurrent)
	c.Printf("  labels:            %s\n", dashIfEmpty(strings.Join(wc.Labels, ", ")))
	// mode (T6-B): roots present ⇒ POLICY (server pushes projects); else projects ⇒
	// LEGACY (local, deprecated); else EMPTY (nothing to run).
	c.Printf("  mode:              %s\n", workerModeLabel(wc))
	c.Printf("  roots:             %d\n", len(wc.Roots))
	c.Printf("  guards:            allow_exec=%s allow_interactive=%s\n",
		boolPtrStr(wc.Guards.AllowExec), boolPtrStr(wc.Guards.AllowInteractive))
	c.Printf("  projects:          %d (local; ignored in policy mode)\n", len(wc.Projects))
	c.Printf("  agents:            %d\n", len(wc.Agents))
	c.Printf("  runners:           %d\n", len(wc.Runners))
	return nil
}

// workerModeLabel renders workerModeOf as a stable operator-facing string used by
// `config info` (the doctor branches on the same modes).
func workerModeLabel(wc *config.WorkerConfig) string {
	switch workerModeOf(wc) {
	case modePolicy:
		return "policy (roots set; server pushes projects)"
	case modeEmpty:
		return "empty (no roots and no projects — runs nothing)"
	default:
		return "legacy (local projects; deprecated)"
	}
}

// envSetYesNo reports whether an env var is set to a non-empty value (SR403: used
// to disclose token presence without printing its value). boolYesNo maps a bool.
func envSetYesNo(name string) string { return boolYesNo(os.Getenv(name) != "") }

func boolYesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

// dashIfEmpty renders an em-dash for empty diagnostic values so blank rows read as
// "unset" rather than a formatting glitch.
func dashIfEmpty(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// envOrUnset returns the env var value, or a "(unset)" sentinel when empty, so
// `config info` distinguishes "set to empty" from "not set" readably.
func envOrUnset(name string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return "(unset)"
}

// runConfigShow prints the effective (overlay-merged) config of one project. It
// EXPLICITLY applies the per-project overlays (config validate does NOT merge
// overlay — P2/D2: the裁决真源是全局 config; this is a diagnostic view, NOT a
// ruling) so an operator can see what serve would actually use. It must run on
// the same host/container as serve to read the overlay files (otherwise it only
// shows the global values — hence the trailing hint).
func runConfigShow(c *gcli.Command, _ []string) error {
	key := ""
	if a := c.Arg("key"); a != nil {
		key = a.String()
	}
	if key == "" {
		return errorx.Failf(configExitErr, "config show requires a <key> argument")
	}

	cfg, _, err := config.Load(config.InputCfgFile)
	if err != nil {
		return errorx.Failf(configExitErr, "%v", err)
	}
	// config-into-db T7b: in a store deployment the project entry lives in the database, so
	// the view comes from GET /v1/config (which publishes the same fields, the resolved
	// subdirs included). A store deployment without a server is an ERROR: printing the
	// file's stale table would answer a question the operator asked about the live one.
	if v, store, verr := storeConfigView(cfg); store {
		if verr != nil {
			return errorx.Failf(configExitErr, "%v", verr)
		}
		p, ok := v.Project(key)
		if !ok {
			return errorx.Failf(configExitErr, "project %q not registered", key)
		}
		printConfigShow(c, key, p)
		c.Println(cliText("cli.config.show.diagnostic_note"))
		return nil
	}
	// Diagnostic merge: surface overlay-merged effective config (NOT a ruling, D2).
	for _, w := range config.ApplyProjectOverlays(cfg) {
		c.Printf("overlay warn: %s\n", w)
	}

	p, ok := cfg.Projects[key]
	if !ok {
		return errorx.Failf(configExitErr, "project %q not registered", key)
	}

	c.Printf("project: %s\n", key)
	c.Printf("host_path: %s\n", p.HostPath)
	c.Printf("container_path: %s\n", p.ContainerPath)
	c.Printf("exchange_subdir: %s\n", cfg.ResolvedExchangeSubdir(p))
	c.Printf("result_subdir: %s\n", cfg.ResolvedResultSubdir(p))
	c.Printf("default_agent: %s\n", p.DefaultAgent)
	c.Printf("allowed_agents: %v\n", p.AllowedAgents)
	c.Printf("allowed_runners: %v\n", p.AllowedRunners)
	c.Printf("allow_exec: %v\n", p.AllowExec)
	c.Printf("max_concurrent_jobs: %d\n", p.MaxConcurrentJobs)
	c.Printf("capture_diff: %s\n", boolPtrStr(p.CaptureDiff))
	c.Printf("notify_enabled: %s\n", boolPtrStr(p.NotifyEnabled))
	c.Printf("stage_enabled: %v\n", p.StageEnabled())
	c.Printf("stage_verify_templates: %v\n", p.StageVerifyTemplates())
	c.Println(cliText("cli.config.show.diagnostic_note"))
	return nil
}

// printConfigShow renders one project the way `config show <key>` prints it, so the file
// path and the store path (GET /v1/config) cannot drift apart.
func printConfigShow(c *gcli.Command, key string, p client.ConfigViewProject) {
	c.Printf("project: %s\n", key)
	c.Printf("host_path: %s\n", p.HostPath)
	c.Printf("container_path: %s\n", p.ContainerPath)
	c.Printf("exchange_subdir: %s\n", p.ExchangeSubdir)
	c.Printf("result_subdir: %s\n", p.ResultSubdir)
	c.Printf("default_agent: %s\n", p.DefaultAgent)
	c.Printf("allowed_agents: %v\n", p.AllowedAgents)
	c.Printf("allowed_runners: %v\n", p.AllowedRunners)
	c.Printf("allow_exec: %v\n", p.AllowExec)
	c.Printf("max_concurrent_jobs: %d\n", p.MaxConcurrentJobs)
	c.Printf("capture_diff: %s\n", boolPtrStr(p.CaptureDiff))
	c.Printf("notify_enabled: %s\n", boolPtrStr(p.NotifyEnabled))
	c.Printf("stage_enabled: %v\n", p.Stage.Enabled)
	c.Printf("stage_verify_templates: %v\n", p.Stage.VerifyTemplates)
}

// boolPtrStr renders an optional *bool overlay/config field: nil prints as
// "(default)" (the field falls back to its IsXxx default), otherwise true/false.
func boolPtrStr(b *bool) string {
	if b == nil {
		return "(default)"
	}
	if *b {
		return "true"
	}
	return "false"
}

// runConfigValidate dispatches by target: `server` (default) validates the server
// config; `worker` validates a worker.yaml. Backward compatible — a bare
// `gofer config validate` still validates the server config.
