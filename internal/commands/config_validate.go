package commands

import (
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"github.com/gookit/gcli/v3"
	"github.com/gookit/goutil/errorx"
	"github.com/gookit/goutil/x/ccolor"

	"github.com/inhere/gofer/internal/agent"
	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/hookrelay"
	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/notify"
	"github.com/inhere/gofer/internal/project"
	"github.com/inhere/gofer/internal/worker"
)

func runConfigValidate(c *gcli.Command, _ []string) error {
	// Both targets are LOCAL configs (config.yaml / worker.yaml); a client node has
	// neither, so there is nothing to validate here — the server owns the config.
	if config.IsClientRunMode() {
		return clientModeRefusal("config validate checks a local config")
	}
	target := "server"
	if a := c.Arg("target"); a != nil && a.String() != "" {
		target = strings.ToLower(a.String())
	}
	switch target {
	case "", "server":
		return validateServerConfig(c)
	case "worker":
		return validateWorkerConfig(c)
	default:
		return errorx.Failf(configExitErr, "unknown validate target %q (use: server | worker)", target)
	}
}

// validateServerConfig loads the server config (which runs Load's structural
// validate) and iterates every project running the same per-project checks as
// `project validate <key>` (reusing loadRegistry + reg.Validate, not a reimpl).
// One [OK]/[FAIL] line per check; any FAIL → coded error (non-zero exit).
func validateServerConfig(c *gcli.Command) error {
	// loadRegistry calls config.Load, which already runs validate(cfg) (host_path
	// required) and surfaces decode errors — a coded error so the exit is non-zero.
	reg, err := loadRegistry(config.InputCfgFile)
	if err != nil {
		return errorx.Failf(configExitErr, "%v", err)
	}

	if p := reg.Path(); p != "" {
		ccolor.Infof("validate config: %s\n", p)
	} else {
		ccolor.Infof("validate config: (built-in defaults — no config file found)\n")
	}
	// Retired sections (supervisor / presence) are ignored: advisory only.
	for _, w := range reg.Config().LoadWarnings() {
		c.Printf("[%s] config  %s\n", docStatusWarn, w)
	}
	printAgentInstallWarnings(c, reg.Config())
	// The effective language and where it came from. An unset language is advisory
	// only: it reads as auto (the system language, else en).
	if cfg := reg.Config(); cfg != nil {
		if cfg.LanguageUnset() {
			c.Printf("[%s] %s\n", docStatusWarn, i18n.LanguageDefaultNoteIn(cliLang()))
		}
		c.Printf("[%s] server.language %s (source: %s)\n", docStatusOK, cfg.Language(), cfg.LanguageSource())
	}
	// OBS-13: advisory only, never fails the command.
	if w := notify.DigestNoSubscriberWarning(reg.Config()); w != "" {
		c.Printf("[%s] work.digest  %s\n", docStatusWarn, w)
	}
	if w := reg.Config().MetricsExposureWarning(); w != "" {
		c.Printf("[%s] metrics  %s\n", docStatusWarn, w)
	}
	// AUTO-04: structural hook errors already failed the load above; what is left is
	// advisory — a command this machine cannot find (the serve host may differ).
	if cfg := reg.Config(); cfg != nil {
		for _, h := range cfg.Server.EventHooks {
			status, info := eventHookCheck(h)
			c.Printf("[%s] event_hook/%-12s %s\n", status, h.Name, info)
		}
		// JOB-06②: a secret whose variable is unset here fails the jobs that ask for
		// it on this machine (the server host may differ, so only a warning).
		for _, name := range sortedStringKeys(func() map[string]string {
			m := map[string]string{}
			for k := range cfg.Secrets {
				m[k] = k
			}
			return m
		}()) {
			sec := cfg.Secrets[name]
			if v, ok := os.LookupEnv(sec.Env); ok && v != "" {
				c.Printf("[%s] secret/%-14s %s -> %s\n", docStatusOK, name, sec.Env, sec.JobVar(name))
			} else {
				c.Printf("[%s] secret/%-14s %s is not set on this machine (jobs asking for it are refused here)\n", docStatusWarn, name, sec.Env)
			}
		}
		// AUTO-04b: the same check for decision hooks (points are shown too).
		for _, h := range cfg.Server.DecisionHooks {
			status, info := eventHookCheck(config.EventHookConfig{Command: h.Command, Dir: h.Dir, Enabled: h.Enabled})
			c.Printf("[%s] decision_hook/%-9s %s [%s]\n", status, h.Name, info, strings.Join(h.Points, ", "))
		}
	}
	// Inbox rules: structural errors already failed the load (ValidateInbox); show what is in force.
	if cfg := reg.Config(); cfg != nil {
		printInboxRules(c, cfg)
	}
	// Inbound triggers: structural errors already failed the load; what is left depends on
	// this machine (secret variable, template file) and is a WARN, like job secrets above.
	printTriggerStatuses(c, reg.Config())
	// CFG-16: the format was checked by Load; a bin this machine cannot find is only
	// a warning (the declaration may describe another environment).
	if w := toolsBinWarning(reg.Config().Tools); w != "" {
		c.Printf("[%s] tools  %s\n", docStatusWarn, w)
	}
	// MCP-06: a secret variable this machine lacks only fails the jobs that run HERE
	// with that server bound; a worker reads its own environment.
	mcpCfg := reg.Config()
	for _, name := range sortedStringKeys(func() map[string]string {
		m := map[string]string{}
		for k := range mcpCfg.MCPServers {
			m[k] = k
		}
		return m
	}()) {
		var missing []string
		for _, env := range mcpCfg.MCPServers[name].SecretVars() {
			if _, ok := os.LookupEnv(env); !ok {
				missing = append(missing, env)
			}
		}
		if len(missing) > 0 {
			c.Printf("[%s] mcp/%-16s secret variable(s) not set on this machine: %s (jobs run here with it bound will fail; workers read their own)\n", docStatusWarn, name, strings.Join(missing, ", "))
		}
	}
	keys := reg.List()
	if len(keys) == 0 {
		c.Println("(no projects registered)")
		c.Println("config OK")
		return nil
	}
	if validateProjects(c, reg, keys) {
		c.Println("config OK")
		return nil
	}
	return errorx.Failf(configExitErr, "config validation failed")
}

// printInboxRules prints the effective server.inbox rules, one line per rule.
func printInboxRules(c *gcli.Command, cfg *config.Config) {
	lines, custom := config.InboxRulesSummary(cfg.Server.Inbox)
	src := "built-in default rules"
	if custom {
		src = "server.inbox.rules"
	}
	state := "on"
	if !cfg.Server.Inbox.IsEnabled() {
		state = "off"
	}
	c.Printf("[%s] server.inbox %s (%s, %d rules)\n", docStatusOK, state, src, len(lines))
	for _, l := range lines {
		c.Printf("       rule %s\n", l)
	}
}

// printTriggerStatuses lists every server.triggers entry with its fixed resources and, for
// an enabled one, why it cannot be used on this machine. Advisory only (never fails the
// command): the serve host may hold the secret variable and templates this machine lacks.
func printTriggerStatuses(c *gcli.Command, cfg *config.Config) {
	for _, st := range cfg.TriggerStatuses() {
		line := cliText("cli.config.trigger.line", "owner", st.Owner, "project", st.Project, "template", st.Template, "provider", st.Provider)
		status := docStatusOK
		switch {
		case !st.Enabled:
			status, line = docStatusInfo, line+" — "+cliText("cli.config.trigger.disabled")
		case len(st.Issues) > 0:
			reasons := make([]string, 0, len(st.Issues))
			for _, is := range st.Issues {
				reasons = append(reasons, triggerIssueText(is))
			}
			status, line = docStatusWarn, line+" — "+cliText("cli.config.trigger.unavailable", "reasons", strings.Join(reasons, "; "))
		}
		c.Printf("[%s] trigger/%-12s %s\n", status, st.Name, line)
	}
}

// triggerIssueText renders one TriggerStatus issue. Each code names its catalog key
// literally so TestSetupCatalogCoversEveryKey can see it; an unknown code prints as is.
func triggerIssueText(is config.TriggerIssue) string {
	switch is.Code {
	case config.TriggerIssueSecretEnvUnset:
		return cliText("cli.config.trigger.secret_env_unset", "name", is.Arg)
	case config.TriggerIssueVerificationTokenUnset:
		return cliText("cli.config.trigger.verification_token_env_unset", "name", is.Arg)
	case config.TriggerIssueTemplateNotFound:
		return cliText("cli.config.trigger.template_not_found", "name", is.Arg)
	}
	return is.Code
}

// eventHookCheck reports whether a hook's command[0] resolves on this machine: a
// bare name via PATH, a path (relative = under the hook's dir) via stat. A miss is a
// WARN, never a FAIL — `config validate` may run on a different machine than serve.
func eventHookCheck(h config.EventHookConfig) (string, string) {
	info := strings.Join(h.Command, " ")
	if !h.IsEnabled() {
		info += " (disabled)"
	}
	bin := h.Command[0]
	if strings.ContainsAny(bin, `/\`) {
		p := bin
		if !filepath.IsAbs(p) {
			p = filepath.Join(h.EffectiveDir(), p)
		}
		if _, err := os.Stat(p); err != nil {
			return docStatusWarn, info + " — command not found: " + p
		}
		return docStatusOK, info
	}
	if _, err := exec.LookPath(bin); err != nil {
		return docStatusWarn, info + " — command not found in PATH: " + bin
	}
	return docStatusOK, info
}

// Doctor line statuses. OK/FAIL keep their historical spellings (padded to 4 so
// the fixed-width column aligns); WARN/INFO are advisory — they NEVER fail the
// command (only FAIL sets a non-zero exit).
const (
	docStatusOK   = "OK  "
	docStatusFail = "FAIL"
	docStatusWarn = "WARN"
	docStatusInfo = "INFO"
)

// migrationDoc is the in-repo path the LEGACY deprecation WARN points operators at
// (T6-D). Kept as a const so the WARN text and the shipped doc never drift.
const migrationDoc = "docs/runbook/2026-07-15-worker-policy-migration.md"

// validateWorkerConfig decodes a worker.yaml and checks the worker-specific
// fields (worker_id / server_link.urls / token resolvable), then branches on the
// worker's project-sourcing MODE (T6-B):
//   - LEGACY (local projects, no roots): today's per-project checks, plus a WARN
//     that `projects:` is deprecated (server-pushed policy is the future) — it
//     still works, so this never fails.
//   - POLICY (roots present): projects come from the SERVER, so 0 LOCAL projects is
//     NOT a failure. Validate the roots (to exists / from set / no dup / overlap)
//     and the guards instead, and report the effective project count (INFO).
//   - EMPTY (neither): FAIL — the worker can run nothing (unchanged behaviour).
//
// Any FAIL → coded error (non-zero exit).
func validateWorkerConfig(c *gcli.Command) error {
	wc, err := loadWorkerConfig(config.InputCfgFile)
	if err != nil {
		return errorx.Failf(configExitErr, "%v", err)
	}

	allOK := true
	line := func(status, name, info string) {
		if status == docStatusFail {
			allOK = false
		}
		c.Printf("[%s] worker/%-18s %s\n", status, name, info)
	}
	chk := func(name string, ok bool, info string) {
		if ok {
			line(docStatusOK, name, info)
		} else {
			line(docStatusFail, name, info)
		}
	}

	chk("worker_id", wc.WorkerID != "", wc.WorkerID+" (must equal a server.workers key)")
	chk("server_link.urls", len(wc.ServerLink.URLs) > 0, fmt.Sprintf("%v", wc.ServerLink.URLs))
	// Token resolvable: token_env (env set) OR an inline token. An unresolvable
	// token is the #1 connect failure (worker is 401'd / register-rejected).
	tokInfo := "inline token"
	if wc.ServerLink.TokenEnv != "" {
		tokInfo = "token_env=" + wc.ServerLink.TokenEnv
	}
	chk("server_link.token", resolveWorkerToken(wc.ServerLink) != "",
		tokInfo+" (must equal server.workers."+wc.WorkerID+" token)")

	// CFG-16: loadWorkerConfig already rejected a malformed tools block; a missing
	// bin only warns (the declaration may describe another environment).
	if w := toolsBinWarning(wc.Tools); w != "" {
		line(docStatusWarn, "tools", w)
	} else if len(wc.Tools) > 0 {
		line(docStatusOK, "tools", fmt.Sprintf("%d declared", len(wc.Tools)))
	}
	// Agent availability is advisory: this command may inspect a worker config for another host.
	printAgentInstallWarnings(c, worker.WorkerConfigToConfig(wc))

	switch workerModeOf(wc) {
	case modePolicy:
		validateWorkerRoots(c, wc, line)
		validateWorkerGuards(wc, line)
		n, note := effectivePolicyProjectCount(wc)
		line(docStatusInfo, "projects",
			cliText("cli.config.validate.policy_projects", "count", n, "note", note))
	case modeEmpty:
		chk("projects", false, cliText("cli.config.validate.no_projects"))
	default: // modeLegacy
		line(docStatusWarn, "projects",
			cliText("cli.config.validate.legacy_projects_deprecated", "doc", migrationDoc))
		if !validateWorkerLocalProjects(c, wc, chk) {
			allOK = false
		}
	}

	if !allOK {
		return errorx.Failf(configExitErr, "worker config validation failed")
	}
	c.Println("worker config OK")
	return nil
}

// toolsBinWarning describes the declared tools whose executable is not found on this
// machine's PATH, or "" when every one resolves (or none is declared).
func toolsBinWarning(tools []config.Tool) string {
	missing := config.MissingToolBins(tools)
	if len(missing) == 0 {
		return ""
	}
	return fmt.Sprintf("%d/%d declared tools not found on this machine: %s",
		len(missing), len(tools), strings.Join(missing, ", "))
}

// validateWorkerLocalProjects runs the per-project checks for a LEGACY worker: a
// registry built from the worker's OWN config (host_path exists, agents/runners
// resolvable — identical to server-side project validate) plus the worker-specific
// local-runner rule. Resolved through agent.Resolve (P2 T0-C) so the doctor's agent
// view is the one the worker will actually run with. Read-only (never Add/save).
// Returns whether every project passed.
func validateWorkerLocalProjects(c *gcli.Command, wc *config.WorkerConfig, chk func(string, bool, string)) bool {
	wdcfg, _ := agent.Resolve(worker.WorkerConfigToConfig(wc), agent.DefaultDetector())
	reg := project.NewRegistry(wdcfg, config.InputCfgFile)
	keys := reg.List()
	if len(keys) == 0 {
		chk("projects", false, "no projects (the worker has nothing to run)")
		return false
	}
	sort.Strings(keys)
	ok := validateProjects(c, reg, keys)
	for _, key := range keys {
		// Worker-specific: a worker executes dispatched jobs LOCALLY, so each of its
		// projects must allow the built-in `local` runner (not the server's worker
		// runner name — a common copy-paste mistake).
		p, _ := reg.Get(key)
		if !project.AllowsLocalRunner(p.AllowedRunners) {
			chk(key+"/local-runner", false,
				"worker runs locally → allowed_runners should include local")
			ok = false
		} else {
			chk(key+"/local-runner", true,
				"worker runs locally → allowed_runners should include local")
		}
	}
	return ok
}

// validateWorkerRoots checks a POLICY worker's roots: each root's `to` must be an
// existing directory and its `from` must be set; duplicate `from` prefixes are a
// FAIL (ambiguous mapping); overlapping roots (one `from` a boundary-aligned prefix
// of another) are an INFO reminder that the LONGEST prefix wins (§6-H3 — the
// "更具体者优先" override is a first-class case, not a bug).
func validateWorkerRoots(c *gcli.Command, wc *config.WorkerConfig, line func(string, string, string)) {
	if len(wc.Roots) == 0 {
		// modePolicy implies len(Roots)>0, so this only fires on a future refactor —
		// keep it loud rather than silently skipping the roots check.
		line(docStatusFail, "roots", cliText("cli.config.validate.roots_empty_policy"))
		return
	}
	seen := map[string]bool{}
	for i, r := range wc.Roots {
		name := fmt.Sprintf("roots[%d]", i)
		from := normRootPrefix(r.From)
		to := strings.TrimSpace(r.To)
		if from == "" {
			line(docStatusFail, name, cliText("cli.config.validate.root_from_empty"))
			continue
		}
		if to == "" {
			line(docStatusFail, name, cliText("cli.config.validate.root_to_empty", "from", r.From))
			continue
		}
		if seen[from] {
			line(docStatusFail, name, cliText("cli.config.validate.root_dup_from", "from", r.From))
			continue
		}
		seen[from] = true
		if fi, statErr := os.Stat(to); statErr != nil || !fi.IsDir() {
			line(docStatusFail, name, cliText("cli.config.validate.root_to_missing", "from", r.From, "to", to))
			continue
		}
		line(docStatusOK, name, fmt.Sprintf("%s -> %s", r.From, to))
	}
	// Overlap hint (informational): a shorter from that is a boundary-aligned prefix
	// of a longer one is intentional (最长前缀覆盖 = per-project override, §6-H3).
	for i := range wc.Roots {
		for j := range wc.Roots {
			if i == j {
				continue
			}
			a, b := normRootPrefix(wc.Roots[i].From), normRootPrefix(wc.Roots[j].From)
			if a != "" && b != "" && a != b && isBoundaryPrefix(a, b) {
				line(docStatusInfo, "roots/overlap",
					cliText("cli.config.validate.roots_overlap", "longer", wc.Roots[j].From, "shorter", wc.Roots[i].From))
			}
		}
	}
}

// validateWorkerGuards warns when the guards block is entirely unset (both fields
// nil): that is the "do NOT tighten" default — every exec/interactive job runs — so
// it is not a failure, but an operator migrating to policy mode should DECLARE the
// posture explicitly rather than inherit the permissive default (T6-B / T6-D step ①).
func validateWorkerGuards(wc *config.WorkerConfig, line func(string, string, string)) {
	if wc.Guards.AllowExec == nil && wc.Guards.AllowInteractive == nil {
		line(docStatusWarn, "guards",
			cliText("cli.config.validate.guards_unset"))
		return
	}
	line(docStatusOK, "guards",
		fmt.Sprintf("allow_exec=%s allow_interactive=%s",
			boolPtrStr(wc.Guards.AllowExec), boolPtrStr(wc.Guards.AllowInteractive)))
}

// effectivePolicyProjectCount reads the POLICY worker's last-known-good cache and
// returns how many projects would currently be EFFECTIVE (projected onto its roots,
// path_outside_roots dropped). A missing/unusable cache is NOT an error — the worker
// is simply not running or has not received a policy yet — so it returns (0, note).
func effectivePolicyProjectCount(wc *config.WorkerConfig) (int, string) {
	p, err := worker.ReadPolicyCacheFile(workerPolicyCachePath(wc.WorkerID), wc.WorkerID)
	if err != nil {
		return 0, cliText("cli.config.validate.policy_cache_error", "err", err.Error())
	}
	if p == nil {
		return 0, cliText("cli.config.validate.policy_no_cache")
	}
	cfg, _ := worker.ProjectPolicy(wc, *p)
	return len(cfg.Projects), ""
}

// normRootPrefix normalizes a roots `from`/`to` prefix for comparison: backslashes
// → '/', trailing slashes trimmed (a lone "/" survives). It mirrors the config
// package's internal normalizeLogicalPath closely enough for the doctor's dup/overlap
// checks (the authoritative mapping still lives in config.MapRoot).
func normRootPrefix(s string) string {
	s = strings.ReplaceAll(strings.TrimSpace(s), "\\", "/")
	for len(s) > 1 && strings.HasSuffix(s, "/") {
		s = s[:len(s)-1]
	}
	return s
}

// isBoundaryPrefix reports whether prefix is a strict, segment-aligned prefix of p
// (so /a/b matches /a/b/c but NOT /a/bc). Both are assumed already normRootPrefix'd.
// Case-sensitive — a conservative overlap HINT does not need MapRoot's Windows
// case-folding.
func isBoundaryPrefix(prefix, p string) bool {
	if prefix == "/" {
		return strings.HasPrefix(p, "/") && p != "/"
	}
	if len(p) <= len(prefix) || !strings.HasPrefix(p, prefix) {
		return false
	}
	return p[len(prefix)] == '/'
}

// validateProjects prints one [OK]/[FAIL] line per per-project check and returns
// whether all projects passed. Shared by server + worker validation.
func validateProjects(c *gcli.Command, reg *project.Registry, keys []string) bool {
	allOK := true
	for _, key := range keys {
		results, ok, vErr := reg.Validate(key)
		if vErr != nil {
			c.Printf("[FAIL] %-22s %v\n", key, vErr)
			allOK = false
			continue
		}
		for _, res := range results {
			status := "OK  "
			if !res.OK {
				status = "FAIL"
			}
			c.Printf("[%s] %s/%-18s %s\n", status, key, res.Name, res.Info)
		}
		if !ok {
			allOK = false
		}
	}
	return allOK
}

// reportProjectLevelDuplicates runs after a user-global (default) install: a project that
// already carries gofer's hooks of its own (the cwd, plus every project the
// loaded config knows) would fire the same event twice — once from the user
// level, once from the project level. gofer never deletes those on its own; it
// names each one with the exact command that removes it.
func reportProjectLevelDuplicates(c *gcli.Command, agents []string) {
	var cands []string
	if wd, err := os.Getwd(); err == nil {
		cands = append(cands, wd)
	}
	if cfg, _, err := config.Load(config.InputCfgFile); err == nil && cfg != nil {
		for _, p := range cfg.Projects {
			for _, r := range []string{p.HostPath, p.ContainerPath} {
				if strings.TrimSpace(r) != "" {
					cands = append(cands, r)
				}
			}
		}
	}
	home, _ := os.UserHomeDir()
	sorted := dedupeDirs(cands, runtime.GOOS == "windows")
	sort.Strings(sorted)
	found := false
	for _, root := range sorted {
		if home != "" && dirKey(root, runtime.GOOS == "windows") == dirKey(home, runtime.GOOS == "windows") {
			continue // the user level itself, not a project
		}
		for _, agent := range agents {
			if agent == hookrelay.AgentJcode || !hookrelay.HasRelayHooks(agent, root) {
				continue
			}
			if !found {
				c.Printf("%s\n", cliText("cli.setup.hooks.duplicates_head"))
				found = true
			}
			c.Printf("  gofer init hooks --remove --agent %s -o %s\n", agent, root)
		}
	}
}

// dirKey is the comparison key of a directory: separators unified to '/', cleaned,
// and lower-cased when the filesystem is case-insensitive (Windows). `D:/x`,
// `D:\x` and `d:\X\` all map to one key.
func dirKey(dir string, caseInsensitive bool) string {
	k := path.Clean(strings.ReplaceAll(strings.TrimSpace(dir), `\`, "/"))
	if caseInsensitive {
		k = strings.ToLower(k)
	}
	return k
}

// dedupeDirs drops directories that name the same place by dirKey, keeping the
// first spelling seen (so the printed command uses a path the user wrote).
func dedupeDirs(dirs []string, caseInsensitive bool) []string {
	seen := make(map[string]struct{}, len(dirs))
	out := make([]string, 0, len(dirs))
	for _, d := range dirs {
		k := dirKey(d, caseInsensitive)
		if _, dup := seen[k]; dup {
			continue
		}
		seen[k] = struct{}{}
		out = append(out, filepath.Clean(d))
	}
	return out
}
