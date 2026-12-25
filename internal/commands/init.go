package commands

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/gookit/gcli/v3"
	"github.com/gookit/goutil/errorx"

	configtmpl "github.com/inhere/gofer/config"
	"github.com/inhere/gofer/internal/buildinfo"
	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/hookrelay"
	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/skills"
)

// initOpts holds `gofer init` flags.
var initOpts = struct {
	config    string
	force     bool
	project   bool
	agent     string
	remove    bool
	primeOnly bool
	workspace string
	// adoptStore / db re-attach a database whose configuration file was lost
	// (`init server --adopt-store <id> --db <path>`).
	adoptStore string
	db         string
	// store opts the new server config in to store mode (`init server --store`).
	store bool
	// Flags accepted only to provide a migration error for the removed alias. They are
	// hidden from `gofer init --help`; the onboarding wizard is `gofer worker init`.
	server     string
	token      string
	adminToken string
	id         string
	roots      gcli.Strings
	yes        bool
	timeout    string
}{}

// DefaultInitConfigPath is where `gofer init [server]` writes the starter server
// config when no --config is given: ./.gofer.yaml, the highest-priority
// current-dir candidate in the loader lookup chain (loader.go
// CurrentDirConfigNames), so a freshly generated file is picked up automatically.
const DefaultInitConfigPath = ".gofer.yaml"

// DefaultWorkerConfigPath is where `gofer init worker` writes the starter worker
// config when no --output is given. `gofer worker` reads --worker-config, falling
// back to <config-dir>/worker.yaml when the flag is omitted (loadWorkerConfig).
const DefaultWorkerConfigPath = "worker.yaml"

// clientEnvTemplate is the starter dotenv `gofer init client` writes for a pure
// client node (GOFER_RUN_MODE=client). Unlike the server/worker targets this is not
// a gofer config at all: a client node has NO local config.yaml / worker.yaml, it
// only carries the connection to a remote server — which is exactly what these keys
// hold. The three keys are left empty on purpose (the operator fills in the address
// and token); only the role is preset.
const clientEnvTemplate = `# gofer client node (GOFER_RUN_MODE=client)
#
# A client node has NO local config.yaml / worker.yaml: it only carries the
# connection to a remote gofer server, so job/workflow/mcp/project/agent all talk
# to that server. gofer loads this file automatically from $GOFER_CONFIG_DIR/.env.
#
# Server the CLI connects to, e.g. 127.0.0.1:8765 or host.docker.internal:8765.
GOFER_SERVER_ADDR=
# Bearer token of that server (never commit a real token).
GOFER_SERVER_TOKEN=
# This node's role: client → never load a local gofer config.
GOFER_RUN_MODE=client
`

// clientEnvContent is what `gofer init client` writes: the starter above plus the
// language hint (design 2026-10-27-i18n-design.md §3 — a client node keeps its
// language in this .env, which config.LoadDotenv exports before the CLI is built).
// The hint comment is written in the language the init ran in.
func clientEnvContent() string {
	return clientEnvTemplate + "# " + cliText("cli.setup.init.client_env_lang") + "\n# GOFER_LANG=en\n"
}

// initTemplate maps an init target to its embedded starter template + default
// output path. `server` is the default (backward-compatible: bare `gofer init`).
// The template's COMMENTS follow the CLI's own language (cliLang, the same
// decision cliText makes): zh-CN gets the Chinese-annotated file, every other
// language the English one — the YAML itself is identical.
func initTemplate(target string) (tmpl, defaultPath string, ok bool) {
	lang := cliLang()
	switch target {
	case "", "server":
		return configtmpl.ExampleYAMLFor(lang), DefaultInitConfigPath, true
	case "worker":
		return configtmpl.WorkerExampleYAMLFor(lang), DefaultWorkerConfigPath, true
	default:
		return "", "", false
	}
}

// NewInitCmd builds the top-level `gofer init [target]` command (E3). target is
// `server` (default), `worker`, `client`, or `skill`. For server/worker it writes
// the matching embedded starter to <config-dir>/config.yaml|worker.yaml (the
// user-global default), to ./.gofer.yaml / ./worker.yaml with -p/--project, or to
// --output <path>; for client it writes the client node's <config-dir>/.env starter
// (the node holds only the connection env — no config file) or ./.env with -p; for
// skill it installs the embedded gofer-usage/ tree to BOTH .claude/skills/ and
// .agents/skills/ of the CWD with -p and of the user's home without it (--output
// narrows to one dir). It refuses to overwrite an existing target unless --force is
// given (design D6).
//
// `gofer init worker` always writes the embedded template. Worker onboarding is
// intentionally a separate command: `gofer worker init`.
func NewInitCmd(info buildinfo.Info) *gcli.Command {
	return &gcli.Command{
		Name: "init",
		Desc: cliText("cli.init.desc"),
		Config: func(c *gcli.Command) {
			c.AddArg("target", "what to scaffold: server (default) | worker | client | skill | hooks", false)
			c.StrOpt(&initOpts.config, "output", "o", "", "output path (config file for server/worker; .env for client; single skills parent dir for skill; project dir for hooks — overrides the default)")
			c.BoolOpt(&initOpts.force, "force", "f", false, "overwrite an existing config file or skill (hooks: replace an unparsable hook config)")
			c.BoolOpt(&initOpts.project, "project", "p", false, "write to the current directory (project level): ./.gofer.yaml|worker.yaml|.env, ./.claude/skills + ./.agents/skills, the agents' project configs; without it each target goes to its user-global place (<config-dir>/config.yaml|worker.yaml|.env, ~/.claude/skills and ~/.agents/skills, ~/.claude, ~/.codex, ~/.omp/agent/extensions, ~/.jcode/config.toml and ~/.gemini/config/hooks.json)")
			c.StrOpt(&initOpts.agent, "agent", "a", "claude", "hooks: which agent config to write: claude | codex | omp | jcode | agy | all (all = the five, only for agents whose config dir already exists; skill: all = only existing .claude / .agents; jcode has no project level, so -p is refused — use -o <JCODE_HOME dir>)")
			c.BoolOpt(&initOpts.remove, "remove", "", false, "hooks: remove gofer's hook entries instead of installing them")
			c.BoolOpt(&initOpts.primeOnly, "prime-only", "", false, "hooks: install or remove only the memory injection (SessionStart prime + PreToolUse command memories)")
			c.StrOpt(&initOpts.workspace, "workspace", "", "", "server: declare this directory as the `default` project in the generated file (created if missing); without it no default project is written and the built-in one (the default workspace: $GOFER_WORKSPACE, else ~/.gofer/workspace) is injected at runtime")
			c.StrOpt(&initOpts.adoptStore, "adopt-store", "", "", "server: re-attach the database with this config store id after the configuration file was lost (needs --db)")
			c.BoolOpt(&initOpts.store, "store", "", false, cliText("cli.init.store_flag"))
			c.StrOpt(&initOpts.db, "db", "", "", "server: with --adopt-store, the database file to re-attach")
			// Keep these hidden long enough to turn old invocations into an actionable
			// migration error; the wizard itself lives under `gofer worker init`.
			c.StrOpt(&initOpts.server, "server", "s", "", "worker: use `gofer worker init` for onboarding")
			c.StrOpt(&initOpts.token, "token", "", "", "worker: use `gofer worker init` for onboarding")
			c.StrOpt(&initOpts.adminToken, "admin-token", "", "", "worker: use `gofer worker init` for onboarding")
			c.StrOpt(&initOpts.id, "id", "", "", "worker: use `gofer worker init` for onboarding")
			c.VarOpt(&initOpts.roots, "roots", "", "worker: use `gofer worker init` for onboarding")
			c.BoolOpt(&initOpts.yes, "yes", "y", false, "worker: use `gofer worker init` for onboarding")
			c.StrOpt(&initOpts.timeout, "timeout", "", "", "worker: use `gofer worker init` for onboarding")
			for _, name := range []string{"server", "token", "admin-token", "id", "roots", "yes", "timeout"} {
				c.Opt(name).Hidden = true
			}
		},
		Func: func(c *gcli.Command, _ []string) error { return runInit(c, info) },
	}
}

// initConfigLanguage rewrites the starter template's `server.language` to the
// explicit `auto` plus a comment, so a fresh install follows the server machine's
// language (en when it cannot be detected) and the operator can see how to pin it
// (design 2026-10-27-i18n-design.md, "Decided (2026-10-30): default auto"). A
// template without the line is written unchanged.
func initConfigLanguage(tmpl string) string {
	const note = "\n  # auto = the server machine's system language (en when it is not zh-CN / en); set en or zh-CN to pin it\n  language: " + i18n.AutoValue + "\n"
	for _, line := range []string{"\n  language: " + string(i18n.Default) + "\n", "\n  language: \"\"\n"} {
		if strings.Contains(tmpl, line) {
			return strings.Replace(tmpl, line, note, 1)
		}
	}
	return tmpl
}

// runInit writes the embedded example template for the chosen target to the
// output path. The templates are the single source of truth shared with
// config/{gofer,worker}.example.yaml (no drift). For the server target it also
// creates the default workspace and registers it as the `default` project (F-g).
func runInit(c *gcli.Command, info buildinfo.Info) error {
	target := "server"
	if a := c.Arg("target"); a != nil && a.String() != "" {
		target = strings.ToLower(a.String())
	}
	// skill installs a directory tree (not a single templated file), so it takes a
	// separate path — initTemplate stays config-only (server|worker).
	if target == "skill" {
		return runInitSkill(c)
	}
	if target == "hooks" || target == "hook" {
		return runInitHooks(c)
	}
	if target == "client" {
		return runInitClient(c)
	}
	// `gofer init worker` always writes the template. The onboarding wizard is
	// intentionally not a compatibility alias: use `gofer worker init`.
	if target == "worker" && hasWorkerInitFlags() {
		return rejectLegacyWorkerInit(c)
	}
	tmpl, defaultPath, ok := initTemplate(target)
	if !ok {
		return errorx.Failf(configExitErr, "unknown init target %q (use: server | worker | client | skill | hooks)", target)
	}

	// Without -p every target lands in the user-global config dir — config.yaml for
	// server, worker.yaml for worker (the very path `gofer worker` auto-discovers via
	// UserWorkerConfigPath). With -p it lands on the CWD default instead.
	path := initOpts.config
	usedGlobal := false
	if path == "" {
		if !initOpts.project {
			gp, err := globalConfigPath(target)
			if err != nil {
				return errorx.Failf(configExitErr, "resolve global config path: %v", err)
			}
			path = gp
			usedGlobal = true
			_ = os.MkdirAll(filepath.Dir(path), 0o755) // ensure the config dir exists
		} else {
			path = defaultPath
		}
	}

	if !initOpts.force {
		if _, err := os.Stat(path); err == nil {
			// Refuse to clobber a real config (design D6); coded error → non-zero exit.
			return errorx.Failf(configExitErr, "config %s already exists; use --force to overwrite", path)
		} else if !os.IsNotExist(err) {
			return errorx.Failf(configExitErr, "stat %s: %v", path, err)
		}
	}

	// A SERVER config goes through the database-aware init (init_server.go): it binds the
	// database and writes the file atomically under the database lock. The worker template
	// stays verbatim.
	if target != "worker" {
		return runInitServer(c, path, initConfigLanguage(tmpl))
	}

	if err := os.WriteFile(path, []byte(tmpl), 0o644); err != nil {
		return errorx.Failf(configExitErr, "write %s: %v", path, err)
	}
	if target == "worker" {
		if usedGlobal {
			// Global worker.yaml is the path `gofer worker` auto-discovers, so no
			// --worker-config is needed.
			c.Printf("%s\n", cliText("cli.setup.init.worker_global", "path", path))
		} else {
			c.Printf("%s\n", cliText("cli.setup.init.worker", "path", path))
		}
	} else {
		c.Printf("%s\n", cliText("cli.setup.init.server", "path", path))
		if !config.IsDefaultLookupPath(path) {
			c.Printf("%s\n", cliText("cli.setup.init.server_global_hint", "cmd", setConfigEnvCmd(runtime.GOOS, path)))
		}
	}
	return nil
}

func hasWorkerInitFlags() bool {
	return strings.TrimSpace(initOpts.server) != "" || strings.TrimSpace(initOpts.token) != "" ||
		strings.TrimSpace(initOpts.adminToken) != "" || strings.TrimSpace(initOpts.id) != "" ||
		len(initOpts.roots) > 0 || initOpts.yes ||
		strings.TrimSpace(initOpts.timeout) != "" || strings.TrimSpace(initOpts.workspace) != ""
}

func rejectLegacyWorkerInit(c *gcli.Command) error {
	args := []string{"gofer", "worker", "init"}
	appendArg := func(name, value string) {
		if strings.TrimSpace(value) != "" {
			args = append(args, name, value)
		}
	}
	appendArg("--server", initOpts.server)
	appendArg("--token", initOpts.token)
	appendArg("--admin-token", initOpts.adminToken)
	appendArg("--id", initOpts.id)
	for _, root := range initOpts.roots {
		appendArg("--roots", root)
	}
	if initOpts.yes {
		args = append(args, "--yes")
	}
	appendArg("--timeout", initOpts.timeout)
	appendArg("--workspace", initOpts.workspace)
	if initOpts.config != "" {
		appendArg("--output", initOpts.config)
	}
	if initOpts.force {
		args = append(args, "--force")
	}
	return errorx.Failf(configExitErr, "%s", cliText("cli.setup.init.worker_redirect", "command", strings.Join(args, " ")))
}

// runInitClient writes the starter dotenv
// (GOFER_RUN_MODE=client) — see clientEnvTemplate. Unlike server/worker it is not a
// config file, and its home is fixed by the loader: the client node's connection env
// is <config-dir>/.env (config.EnvFileName under config.ConfigDir) — the same place
// every other target's user-global default lives, so that is the DEFAULT here too and
// -p writes the project-level ./.env (both are loaded, the latter last); --output
// still overrides.
//
// An existing .env is never overwritten: it holds this node's real server token, so
// clobbering it would silently disconnect the node. The refusal is a coded error
// (non-zero exit) and names --force, mirroring init server|worker (design D6).
func runInitClient(c *gcli.Command) error {
	path := initOpts.config
	if path == "" {
		if initOpts.project {
			path = config.EnvFileName
		} else {
			dir, err := config.ConfigDir()
			if err != nil {
				return errorx.Failf(configExitErr, "resolve config dir: %v", err)
			}
			path = filepath.Join(dir, config.EnvFileName)
		}
	}

	if !initOpts.force {
		if _, err := os.Stat(path); err == nil {
			return errorx.Failf(configExitErr,
				"%s already exists; use --force to overwrite (it holds this node's server token)", path)
		} else if !os.IsNotExist(err) {
			return errorx.Failf(configExitErr, "stat %s: %v", path, err)
		}
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return errorx.Failf(configExitErr, "create %s: %v", filepath.Dir(path), err)
	}
	content := clientEnvContent()
	detectedAddr, detected := probeContainerServer()
	if detected {
		content = applyClientEnvServerAddr(content, detectedAddr)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		return errorx.Failf(configExitErr, "write %s: %v", path, err)
	}
	if detected {
		c.Printf("%s\n", cliText("cli.setup.init.container_server_detected", "addr", detectedAddr))
	}
	c.Printf("%s\n", cliText("cli.setup.init.client_env", "path", path))
	return nil
}

// runInitHooks merges gofer's agent-CLI hook entries (session relay, SESS-01)
// into the Claude Code / Codex hook config of the user's home (the default, so a
// hook works in every workspace; the current project with -p, or --output <dir>).
// The merge is idempotent and keeps every foreign entry; --remove takes gofer's
// entries out again.
func runInitHooks(c *gcli.Command) error {
	var agents []string
	explicit := true
	switch strings.ToLower(initOpts.agent) {
	case "", hookrelay.AgentClaude:
		agents = []string{hookrelay.AgentClaude}
	case hookrelay.AgentCodex:
		agents = []string{hookrelay.AgentCodex}
	case hookrelay.AgentOmp:
		agents = []string{hookrelay.AgentOmp}
	case hookrelay.AgentJcode:
		agents = []string{hookrelay.AgentJcode}
	case hookrelay.AgentAgy:
		agents = []string{hookrelay.AgentAgy}
	case "both":
		agents = []string{hookrelay.AgentClaude, hookrelay.AgentCodex}
	case "all":
		agents = []string{hookrelay.AgentClaude, hookrelay.AgentCodex, hookrelay.AgentOmp, hookrelay.AgentJcode, hookrelay.AgentAgy}
		explicit = false
	default:
		return errorx.Failf(configExitErr, "unknown --agent %q (use: claude | codex | omp | jcode | agy | all)", initOpts.agent)
	}
	dir := initOpts.config
	var err error
	global := dir == "" && !initOpts.project
	switch {
	case dir != "":
	case initOpts.project:
		dir, err = os.Getwd()
	default:
		dir, err = os.UserHomeDir()
	}
	if err != nil {
		return errorx.Failf(configExitErr, "resolve hooks dir: %v", err)
	}
	var installed []string
	for _, agent := range agents {
		if agent == hookrelay.AgentJcode && !global && (initOpts.config == "" || !explicit) {
			// jcode reads one user-level config.toml only; a project directory means nothing to it.
			if explicit {
				return errorx.Failf(configExitErr, "jcode has no project-level hooks: drop -p (~/.jcode/config.toml) or use -o <JCODE_HOME dir>")
			}
			c.Printf("%s\n", cliText("cli.setup.hooks.skip_jcode"))
			continue
		}
		var path string
		var perr error
		if global {
			path, perr = hookrelay.GlobalConfigFileFor(agent, dir)
		} else {
			path, perr = hookrelay.ConfigFileFor(agent, dir)
		}
		if perr != nil {
			return errorx.Failf(configExitErr, "%v", perr)
		}
		// -a all only writes for agents that are present: an agent whose config dir does not
		// exist is skipped (and listed) instead of getting a fresh, useless dir. A named
		// agent keeps creating its dir.
		if !explicit {
			if cfgDir := hookAgentDir(path); !dirExists(cfgDir) {
				c.Printf("%s\n", cliText("cli.setup.hooks.skip_agent_missing_dir", "agent", agent, "dir", cfgDir))
				continue
			}
		}
		primeHooks := agent == hookrelay.AgentClaude || agent == hookrelay.AgentCodex || agent == hookrelay.AgentAgy
		cmdMemHooks := agent == hookrelay.AgentClaude || agent == hookrelay.AgentCodex
		if initOpts.primeOnly && !primeHooks {
			c.Printf("%s\n", cliText("cli.setup.hooks.skip_prime_only", "agent", agent))
			continue
		}
		var res hookrelay.InstallResult
		if initOpts.primeOnly {
			if initOpts.remove {
				changed, ierr := hookrelay.RemoveTrackerPrimeAt(agent, path)
				if ierr != nil {
					return errorx.Failf(configExitErr, "remove %s memory prime: %v", agent, ierr)
				}
				var cmdChanged bool
				if cmdMemHooks {
					cmdChanged, ierr = hookrelay.RemoveCommandMemory(agent, dir)
					if ierr != nil {
						return errorx.Failf(configExitErr, "remove %s command memory hook: %v", agent, ierr)
					}
				}
				res = hookrelay.InstallResult{Path: path}
				if changed {
					res.Removed = 1
				}
				if cmdChanged {
					res.Removed++
				}
			} else {
				changed, ierr := hookrelay.InstallTrackerPrimeAt(agent, path)
				if ierr != nil {
					return errorx.Failf(configExitErr, "install %s memory prime: %v", agent, ierr)
				}
				var cmdChanged bool
				if cmdMemHooks {
					cmdChanged, ierr = hookrelay.InstallCommandMemory(agent, dir)
					if ierr != nil {
						return errorx.Failf(configExitErr, "install %s command memory hook: %v", agent, ierr)
					}
				}
				res = hookrelay.InstallResult{Path: path}
				if changed {
					res.Added = 1
				}
				if cmdChanged {
					res.Added++
				}
			}
		} else {
			var ierr error
			res, ierr = hookrelay.Install(agent, path, initOpts.remove, initOpts.force)
			if ierr != nil {
				return errorx.Failf(configExitErr, "install %s hooks: %v", agent, ierr)
			}
			if !initOpts.remove && primeHooks {
				if _, ierr := hookrelay.InstallTrackerPrimeAt(agent, path); ierr != nil {
					return errorx.Failf(configExitErr, "install %s memory prime: %v", agent, ierr)
				}
			}
		}
		if initOpts.primeOnly {
			if initOpts.remove {
				c.Printf("%s\n", cliText("cli.setup.hooks.memory_removed", "path", path, "agent", agent, "count", res.Removed))
			} else {
				c.Printf("%s\n", cliText("cli.setup.hooks.memory_written", "path", path, "agent", agent, "count", res.Added))
			}
			continue
		}
		switch {
		case initOpts.remove:
			c.Printf("%s\n", cliText("cli.setup.hooks.hooks_removed", "path", res.Path, "agent", agent, "count", res.Removed))
		case res.Created:
			c.Printf("%s\n", cliText("cli.setup.hooks.hooks_created", "path", res.Path, "agent", agent, "count", res.Added))
		default:
			c.Printf("%s\n", cliText("cli.setup.hooks.hooks_merged", "agent", agent, "path", res.Path, "count", res.Added, "replaced", res.Replaced))
		}
		for _, n := range res.Notes {
			c.Printf("%s\n", cliText("cli.setup.hooks.note", "note", n))
		}
		if !initOpts.remove {
			installed = append(installed, agent)
			for _, n := range hookrelay.PostInstallNotesIn(cliLang(), agent) {
				c.Printf("%s\n", cliText("cli.setup.hooks.tip", "tip", n))
			}
		}
	}
	if global && !initOpts.remove && !initOpts.primeOnly {
		reportProjectLevelDuplicates(c, installed)
	}
	if !initOpts.remove && !initOpts.primeOnly {
		c.Printf("%s\n", cliText("cli.setup.hooks.relay_usage"))
	}
	return nil
}

// hookAgentDir is the agent's own config directory behind a hook config file path:
// .claude / .codex / .agents / the jcode home are the file's parent, omp's file sits
// one level deeper (<agent dir>/extensions/<file>), and agy's user-level config sits
// under ~/.gemini/config/hooks.json (anchored at ~/.gemini).
func hookAgentDir(path string) string {
	d := filepath.Dir(path)
	switch filepath.Base(d) {
	case "extensions":
		d = filepath.Dir(d)
	case "config":
		if filepath.Base(filepath.Dir(d)) == ".gemini" {
			d = filepath.Dir(d)
		}
	}
	return d
}

func dirExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

// skillConventionDirs are the parallel skill-directory conventions this
// environment honours: `.claude/skills/<name>/` and `.agents/skills/<name>/`.
// `gofer init skill` (default and -p alike) installs into BOTH so either tool
// picks the skill up; --output narrows to a single explicit dir.
var skillConventionDirs = []string{".claude", ".agents"}

// runInitSkill installs the embedded gofer-usage/ skill tree under EACH resolved
// skills parent dir (preserving structure). Landing points: --output <dir> writes
// the single <dir>/gofer-usage/ (explicit override, no fan-out); by default
// ~/.claude/skills/ AND ~/.agents/skills/ (user level, every project); with -p the
// CWD's .claude/skills/ AND .agents/skills/. It refuses to overwrite an existing
// skill dir unless --force is given (design D6), checked per target; --force
// overwrites all.
func runInitSkill(c *gcli.Command) error {
	parents, usedGlobal, err := skillDestParents()
	if err != nil {
		return errorx.Failf(configExitErr, "resolve skill dir: %v", err)
	}

	// -a all: only install under the convention dirs (.claude / .agents) that already
	// exist; the rest are skipped and listed. Any other -a value (or the default) keeps
	// creating every destination. --output is an explicit single dir and is never filtered.
	if strings.EqualFold(initOpts.agent, "all") && initOpts.config == "" {
		var kept []string
		for _, parent := range parents {
			conv := filepath.Dir(parent) // <root>/.claude for <root>/.claude/skills
			if dirExists(conv) {
				kept = append(kept, parent)
				continue
			}
			c.Printf("%s\n", cliText("cli.setup.skill.skip_missing_dir", "dir", conv))
		}
		if parents = kept; len(parents) == 0 {
			c.Printf("%s\n", cliText("cli.setup.skill.no_dest_dir"))
			return nil
		}
	}

	// Overwrite guard: check every target first, so a partial install never happens
	// when one destination already exists without --force.
	if !initOpts.force {
		for _, parent := range parents {
			skillDir := filepath.Join(parent, skills.SkillDirName)
			if _, statErr := os.Stat(skillDir); statErr == nil {
				return errorx.Failf(configExitErr, "skill %s already exists; use --force to overwrite", skillDir)
			} else if !os.IsNotExist(statErr) {
				return errorx.Failf(configExitErr, "stat %s: %v", skillDir, statErr)
			}
		}
	}

	for _, parent := range parents {
		written, wErr := skills.InstallTo(parent)
		if wErr != nil {
			return errorx.Failf(configExitErr, "write skill: %v", wErr)
		}
		skillDir := filepath.Join(parent, skills.SkillDirName)
		abs := skillDir
		if a, absErr := filepath.Abs(skillDir); absErr == nil {
			abs = a
		}
		c.Printf("%s\n", cliText("cli.setup.skill.installed", "path", abs, "count", len(written)))
		for _, f := range written {
			c.Printf("  %s\n", f)
		}
	}
	if usedGlobal {
		c.Printf("%s\n", cliText("cli.setup.skill.global_hint"))
	}
	return nil
}

// skillDestParents resolves the skills PARENT dir(s) for `gofer init skill` (the
// gofer-usage/ dir is created underneath each). --output wins and yields a SINGLE
// dir (explicit override, no fan-out); else without -p → <home>/{.claude,.agents}/skills
// (user level); with -p the CWD's {.claude,.agents}/skills (project level).
// usedGlobal drives the trailing global hint.
func skillDestParents() (parents []string, usedGlobal bool, err error) {
	if initOpts.config != "" {
		return []string{initOpts.config}, false, nil
	}
	root, err := os.Getwd()
	usedGlobal = !initOpts.project
	if usedGlobal {
		root, err = os.UserHomeDir()
	}
	if err != nil {
		return nil, false, err
	}
	for _, conv := range skillConventionDirs {
		parents = append(parents, filepath.Join(root, conv, "skills"))
	}
	return parents, usedGlobal, nil
}

// globalConfigPath resolves the user-global config path for an init target:
// worker → <config-dir>/worker.yaml (what `gofer worker` auto-discovers), server
// (and the bare default) → <config-dir>/config.yaml.
func globalConfigPath(target string) (string, error) {
	if target == "worker" {
		return config.UserWorkerConfigPath()
	}
	return config.UserConfigPath()
}

// NewConfigCmd builds the `config` command group. v1 exposes `config validate`,
// the global counterpart to `project validate <key>`: it loads the config via
// the lookup chain (including the structural validate(cfg) check) and runs the
