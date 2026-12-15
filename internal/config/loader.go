package config

import (
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	yaml "github.com/goccy/go-yaml"

	"github.com/inhere/gofer/internal/acp"
)

// EnvConfigPath is the env var consulted in the config lookup chain (§6.1).
const EnvConfigPath = "GOFER_CONFIG"

// EnvConfigDir overrides the user-level config directory. When set, both the
// default config file (<dir>/config.yaml) and the global dotenv (<dir>/.env)
// resolve under it instead of ~/.config/gofer.
const EnvConfigDir = "GOFER_CONFIG_DIR"

// EnvJobToken is the variable a job's own credential arrives in (SEC-01). Its
// presence means the process IS a job rather than the operator — the dotenv loader
// keys off that (a job must not pick the server's *_TOKEN keys out of the server's
// .env), and the CLI/MCP default their bearer token to it.
const EnvJobToken = "GOFER_JOB_TOKEN"

// EnvServerToken is the variable a CLI / client reads its bearer token from
// before falling back to server.token_env / server.token (resolveClientToken).
// `gofer init client` writes it into the config dir's .env.
const EnvServerToken = "GOFER_SERVER_TOKEN"

// DefaultConfigDirName is the user-level config dir under the OS config home
// (~/.config/<name>).
const DefaultConfigDirName = "gofer"

// EnvRunMode declares a node's ROLE so role-default commands pick the matching
// LOCAL config file: "server" (default) → config.yaml; "worker" → worker.yaml;
// "client" → NO local config at all (a pure client node holds only the connection
// env in <config-dir>/.env and talks to a remote server). E38②/C1. mcp is
// intentionally NOT a value here — standalone mcp still loads config.yaml (it
// executes jobs in-process), and client-mode mcp's config is governed by its
// --server flag (E28), not by this role.
const EnvRunMode = "GOFER_RUN_MODE"

// Run-mode values for EnvRunMode.
const (
	RunModeServer = "server"
	RunModeWorker = "worker"
	// RunModeClient marks a node that has NO local gofer config: `config.Load` skips
	// the discovery chain, and commands that edit or serve a local config refuse to
	// run (get whatever the server knows via the API instead).
	RunModeClient = "client"
)

// RunMode returns the node role from GOFER_RUN_MODE: RunModeWorker / RunModeClient
// when the env is set to that value (case-insensitive), else RunModeServer (the
// default for any empty/other value). Role-default commands (e.g. `project list`)
// use it to read the matching local config (config.yaml vs worker.yaml vs none).
func RunMode() string {
	switch v := strings.ToLower(strings.TrimSpace(os.Getenv(EnvRunMode))); v {
	case RunModeWorker:
		return RunModeWorker
	case RunModeClient:
		return RunModeClient
	default:
		return RunModeServer
	}
}

// IsClientRunMode reports whether this process is a pure client node
// (GOFER_RUN_MODE=client). It is the single predicate every client-mode branch
// reads, so the role string is never compared by hand at the call sites.
func IsClientRunMode() bool { return RunMode() == RunModeClient }

// CurrentDirConfigNames are the per-directory config file names, in priority
// order (§6.1): a local override (.gofer.local.yaml, gitignored) takes
// precedence over the shared .gofer.yaml when both exist in the cwd.
var CurrentDirConfigNames = []string{".gofer.local.yaml", ".gofer.yaml"}

// Load resolves the config file via the lookup chain, decodes it into the
// strongly-typed Config, applies defaults and runs basic validation. It returns
// the loaded config and the resolved absolute path.
//
// Lookup order (§6.1):
//  1. explicitPath (CLI --config)
//  2. env GOFER_CONFIG
//  3. ./.gofer[.local].yaml
//  4. ~/.config/gofer/config.yaml
//
// When no file is found, Load returns a defaulted empty Config and an empty
// path (no error) so that `project add` can create the first config.
//
// Client mode (GOFER_RUN_MODE=client) stops the chain after step 2: a pure client
// node has no local gofer config by design, so the AUTO-DISCOVERED locations
// (./.gofer[.local].yaml, <config-dir>/config.yaml) are never read and an empty
// defaulted Config comes back with an empty path — a missing local file is the
// normal state there, not an error. The EXPLICIT tier stays untouched: --config
// and the GOFER_CONFIG env pointer still name a file the operator asked for.
func Load(explicitPath string) (*Config, string, error) {
	return LoadMerged(explicitPath, nil)
}

// LoadWithOverrides loads the config at path like Load, but reads the files named in
// overrides (absolute paths) from memory instead of disk. `gofer config lint` uses it
// to try a config with one key removed without touching the files.
func LoadWithOverrides(path string, overrides map[string][]byte) (*Config, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	read := func(p string) ([]byte, error) {
		if b, ok := overrides[p]; ok {
			return b, nil
		}
		return os.ReadFile(p)
	}
	cfg, _, err := loadFile(abs, read, nil)
	return cfg, err
}

// Resolve returns the absolute path of the config file to use, or "" when none
// of the candidate locations exist. An explicit path that does not exist is
// still returned (callers like `project add` may create it).
func Resolve(explicitPath string) (string, error) {
	if explicitPath != "" {
		return filepath.Abs(explicitPath)
	}
	if env := os.Getenv(EnvConfigPath); env != "" {
		return filepath.Abs(env)
	}

	for _, cand := range candidatePaths() {
		if cand == "" {
			continue
		}
		if fi, err := os.Stat(cand); err == nil && !fi.IsDir() {
			return filepath.Abs(cand)
		}
	}
	return "", nil
}

// ConfigDir returns the effective user-level config directory. When the env var
// GOFER_CONFIG_DIR is set it wins (absolute); otherwise the default is
// ~/.config/gofer. It holds both config.yaml and the global .env.
func ConfigDir() (string, error) {
	if dir := strings.TrimSpace(os.Getenv(EnvConfigDir)); dir != "" {
		return filepath.Abs(dir)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", DefaultConfigDirName), nil
}

// UserConfigPath returns the user-level default config path
// (<config-dir>/config.yaml; config-dir defaults to ~/.config/gofer).
func UserConfigPath() (string, error) {
	dir, err := ConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "config.yaml"), nil
}

// DefaultLookupPath returns the config file the lookup chain (see Resolve) finds
// from ANY directory: $GOFER_CONFIG when set, else the user-level config path
// (<config-dir>/config.yaml). A file written there needs no GOFER_CONFIG pointer.
func DefaultLookupPath() (string, error) {
	if env := strings.TrimSpace(os.Getenv(EnvConfigPath)); env != "" {
		return filepath.Abs(env)
	}
	return UserConfigPath()
}

// IsDefaultLookupPath reports whether path is the config file the lookup chain
// finds from any directory (DefaultLookupPath). `gofer init` uses it to decide
// whether a generated config needs the GOFER_CONFIG tip: a file written at the
// default lookup path (or at $GOFER_CONFIG) needs none; -p, -o elsewhere, or a
// path the lookup chain never reaches does.
func IsDefaultLookupPath(path string) bool {
	if path == "" {
		return false
	}
	def, err := DefaultLookupPath()
	if err != nil || def == "" {
		return false
	}
	a, err := filepath.Abs(path)
	if err != nil {
		return false
	}
	b, err := filepath.Abs(def)
	if err != nil {
		return false
	}
	a, b = filepath.Clean(a), filepath.Clean(b)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// WorkerConfigFileName is the conventional worker config filename, alongside the
// global config.yaml / .env in the config dir.
const WorkerConfigFileName = "worker.yaml"

// RuntimeFilePath returns the path of a runtime file <config-dir>/<sub>/<name>
// (e.g. RuntimeFilePath("run", "serve.pid") → <config-dir>/run/serve.pid). It is
// where daemon mode (-d) keeps pidfiles and redirected logs. When ConfigDir is
// unresolvable it degrades to ./<sub>/<name> so the process still has a usable
// path. Callers MkdirAll the parent dir before writing.
func RuntimeFilePath(sub, name string) string {
	dir, err := ConfigDir()
	if err != nil || dir == "" {
		return filepath.Join(sub, name)
	}
	return filepath.Join(dir, sub, name)
}

// UserWorkerConfigPath returns the user-level default worker config path
// (<config-dir>/worker.yaml; config-dir defaults to ~/.config/gofer). It is the
// fallback `gofer worker` uses when no --worker-config is given (mirrors how the
// server config falls back to <config-dir>/config.yaml).
func UserWorkerConfigPath() (string, error) {
	dir, err := ConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, WorkerConfigFileName), nil
}

// DBFileName is the SQLite metadata database file name used when db_path is
// resolved from storage.root or the config dir (see ResolveDBPath, design §11).
const DBFileName = "gofer.db"

// ResolveDBPath returns the SQLite metadata db path. Resolution order (design §11):
//  1. an explicit Storage.DBPath;
//  2. <Storage.Root>/gofer.db when Root is set;
//  3. <config-dir>/gofer.db otherwise.
//
// It is a single global db (one file per bridge process), independent of the
// per-project log result dirs.
func (c *Config) ResolveDBPath() string {
	path, err := c.ResolveDBPathChecked()
	if err != nil {
		// Legacy string API cannot report errors. Runtime openers use the checked
		// form; retaining the source here avoids silently selecting a different DB.
		if c.Storage.DBPath != "" {
			return c.Storage.DBPath
		}
		return filepath.Join(c.Storage.Root, DBFileName)
	}
	return path
}

// ResolveWorkerDBPath returns a ws-worker's SQLite metadata db path. It mirrors
// ResolveDBPath but is namespaced by workerID so a worker never collides on a single
// gofer.db when it shares a config dir with a serve (or with other workers — each
// gets its own id-named file). Resolution order:
//  1. an explicit Storage.DBPath;
//  2. <Storage.Root>/<workerID>.db when Root is set;
//  3. <config-dir>/worker/<workerID>.db otherwise.
//
// So both the bare default and an explicit Root=<config-dir>/worker converge on
// <config-dir>/worker/<workerID>.db. jobstore.Open MkdirAll's the parent dir.
func (c *Config) ResolveWorkerDBPath(workerID string) string {
	if p := strings.TrimSpace(c.Storage.DBPath); p != "" {
		resolved, err := ResolveLocalPath("storage.db_path", p)
		if err != nil {
			return p
		}
		return resolved
	}
	name := workerID + ".db"
	if root := strings.TrimSpace(c.Storage.Root); root != "" {
		resolved, err := c.ResolveStorageRoot()
		if err != nil {
			return filepath.Join(root, name)
		}
		return filepath.Join(resolved, name)
	}
	dir, err := ConfigDir()
	if err != nil || dir == "" {
		return filepath.Join("worker", name)
	}
	return filepath.Join(dir, "worker", name)
}

// candidatePaths lists the auto-discovery locations (current dir, then user).
func candidatePaths() []string {
	// Clone so appending the user path never mutates the package-level slice.
	out := append([]string{}, CurrentDirConfigNames...)
	if user, err := UserConfigPath(); err == nil {
		out = append(out, user)
	}
	return out
}

// ApplyDefaults fills storage defaults and initializes nil maps. It is exported
// so the ws-worker command can default a Config it builds from a WorkerConfig
// (so the worker's local store/registries behave like a serve process).
func ApplyDefaults(cfg *Config) {
	if cfg.authored == nil {
		cfg.authored = cfg.Clone()
	}
	canonicalizeLanguages(cfg)
	if cfg.Server.Addr == "" {
		cfg.Server.Addr = DefaultAddr
	}
	if cfg.Server.WebEnabled == nil {
		t := true
		cfg.Server.WebEnabled = &t
	}
	// Storage subdirs intentionally stay empty when omitted. Resolved* accessors
	// distinguish an explicit legacy layout from the new project-root defaults.
	if cfg.Server.Preview.PortRange == "" {
		p := cfg.Server.Preview.Effective()
		cfg.Server.Preview = p
	}
	if cfg.Log.MaxSizeMB == 0 {
		cfg.Log.MaxSizeMB = 50
	}
	if cfg.Log.MaxAgeDays == 0 {
		cfg.Log.MaxAgeDays = 14
	}
	if cfg.Log.MaxBackups == 0 {
		cfg.Log.MaxBackups = 10
	}
	if cfg.Projects == nil {
		cfg.Projects = map[string]ProjectConfig{}
	}
	if cfg.Agents == nil {
		cfg.Agents = map[string]AgentConfig{}
	}
	if cfg.Runners == nil {
		cfg.Runners = map[string]RunnerConfig{}
	}
	if cfg.Roles == nil {
		cfg.Roles = map[string]RoleConfig{}
	}
	// Cast retention TTL defaults to 24h only when recording is enabled; when
	// disabled the TTL is meaningless and stays untouched (G023 opt-in). Applied
	// before validate so the combination check below sees the effective TTL.
	if cfg.Storage.Cast.Enabled && cfg.Storage.Cast.RetentionTTLHours == 0 {
		cfg.Storage.Cast.RetentionTTLHours = castDefaultTTLHours
	}
}

// removedGovernanceKeys / removedCallerKeys are the old capability switches and bits that
// RejectRemovedKeys refuses (can_admin is not among them: it names the root administrator).
var (
	removedGovernanceKeys = []string{
		"require_answer_capability", "require_admin_capability",
		"require_attach_capability", "require_tunnel_capability",
	}
	removedCallerKeys = []string{"can_answer", "can_attach", "can_tunnel"}
)

// RejectRemovedKeys fails the load when an operator yaml still carries a config key
// that has been REMOVED (G032 / v0.48): server.session_auto_relay_idle_sec (R2 alias
// of session.auto_relay_idle_sec), projects.<key>.interactive_allowed_agents
// (replaced by allow_interactive, AGT-02 0.3), and the old capability keys
// server.governance.require_{answer,admin,attach,tunnel}_capability and
// server.callers[].can_{answer,attach,tunnel} (permissions are database grants now).
// They used to be read as one-shot compat aliases / conversions; the deadline arrived, and the typed decode is non-strict (goccy
// ignores unknown keys so an operator's stray key never bricks a running server), so
// a silently-ignored removed key would be exactly the unmarked compatibility layer
// G032 forbids — say which key to rewrite instead.
//
// The probe is a second decode of the raw document into plain maps: values are never
// interpreted, only the presence of the key is (any value, including "" / [] / null).
// A document the typed decode already rejected (or one that is not a mapping) is a
// no-op here — the caller has the real error. Callers: config.Load (config.yaml) and
// the worker's own worker.yaml decode, so both yaml surfaces for projects agree.
func RejectRemovedKeys(raw []byte) error {
	var doc map[string]any
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil
	}
	var problems []string
	if sup, found := doc["supervisor"]; found {
		msg := "the `supervisor:` section has been removed; delete it"
		if m, ok := sup.(map[string]any); ok {
			if _, hasLeader := m["leader"]; hasLeader {
				msg = "the `supervisor:` section has been removed, including `supervisor.leader` (no longer read); delete it and move the leader block to the top-level `leader:` key, same fields"
			}
		}
		problems = append(problems, msg)
	}
	if _, found := doc["presence"]; found {
		problems = append(problems, "the `presence:` section has been removed; delete it")
	}
	if srv, ok := doc["server"].(map[string]any); ok {
		if _, found := srv["session_auto_relay_idle_sec"]; found {
			problems = append(problems,
				"server.session_auto_relay_idle_sec has been removed; use session.auto_relay_idle_sec")
		}
	}
	if srv, ok := doc["server"].(map[string]any); ok {
		if gov, ok := srv["governance"].(map[string]any); ok {
			for _, key := range removedGovernanceKeys {
				if _, found := gov[key]; found {
					problems = append(problems, fmt.Sprintf(
						"server.governance.%s has been removed and no longer takes effect; delete it "+
							"(permissions are database grants: manage them on the web or with `gofer auth grant`)", key))
				}
			}
		}
		if callers, ok := srv["callers"].([]any); ok {
			for i, raw := range callers {
				cc, ok := raw.(map[string]any)
				if !ok {
					continue
				}
				who := fmt.Sprintf("#%d", i+1)
				if id, ok := cc["id"].(string); ok && id != "" {
					who = fmt.Sprintf("%q", id)
				}
				for _, key := range removedCallerKeys {
					if _, found := cc[key]; found {
						problems = append(problems, fmt.Sprintf(
							"server.callers[%s].%s has been removed and no longer takes effect; delete it "+
								"(permissions are database grants: manage them on the web or with `gofer auth grant`)", who, key))
					}
				}
			}
		}
	}
	if projects, ok := doc["projects"].(map[string]any); ok {
		for _, key := range slices.Sorted(maps.Keys(projects)) {
			p, ok := projects[key].(map[string]any)
			if !ok {
				continue
			}
			if _, found := p["interactive_allowed_agents"]; found {
				problems = append(problems, fmt.Sprintf(
					"project %q: unknown project field interactive_allowed_agents; use allow_interactive", key))
			}
		}
	}
	if len(problems) == 0 {
		return nil
	}
	return errors.New(strings.Join(problems, "; "))
}

// checkFallbackCandidate rejects a fallback candidate the framework cannot hand a
// job to (SUP-01 P3): an undeclared key, the built-in exec agent (its argv belongs to
// the caller — there is no agent CLI to transfer work between) or an interactive-only
// agent (its only argv is a TUI launch, so it could never run the batch work a
// transfer carries). owner names the offending position, so the operator sees which
// list to fix.
func checkFallbackCandidate(cfg *Config, owner, cand string) error {
	if cand == "" {
		return fmt.Errorf("%s: empty fallback candidate", owner)
	}
	if cand == "exec" {
		return fmt.Errorf("%s: fallback candidate %q is the exec agent (exec argv belongs to the caller)", owner, cand)
	}
	ac, ok := cfg.Agents[cand]
	if !ok {
		return fmt.Errorf("%s: fallback candidate %q is not a declared agent", owner, cand)
	}
	if ac.Type == "exec" {
		return fmt.Errorf("%s: fallback candidate %q is an exec agent (exec argv belongs to the caller)", owner, cand)
	}
	if ac.Interactive {
		return fmt.Errorf("%s: fallback candidate %q is interactive-only (no batch argv to take work over)", owner, cand)
	}
	return nil
}

// validateApproval checks a project's approval block against the ACP vocabulary
// (GATE-01 §1). Every field is an enum or a kind list, so a typo is caught here
// rather than silently widening the gate: an unknown kind in auto_allow_kinds would
// otherwise never match and an unknown mode would read as off.
func validateApproval(project string, a ApprovalConfig) error {
	return validateApprovalAt(fmt.Sprintf("project %q", project), a)
}

// validateApprovalAt is validateApproval for any owner label (a project, or one
// `mail.agents.<名字>` block whose approval gate is held to the same bar).
func validateApprovalAt(owner string, a ApprovalConfig) error {
	switch a.Mode {
	case "", ApprovalOff, ApprovalAsk, ApprovalStrict:
	default:
		return fmt.Errorf("%s: unknown approval.mode %q (want %s|%s|%s)",
			owner, a.Mode, ApprovalOff, ApprovalAsk, ApprovalStrict)
	}
	switch a.OnTimeout {
	case "", ApprovalOnTimeoutReject, ApprovalOnTimeoutAllow:
	default:
		return fmt.Errorf("%s: unknown approval.on_timeout %q (want %s|%s)",
			owner, a.OnTimeout, ApprovalOnTimeoutReject, ApprovalOnTimeoutAllow)
	}
	if a.TimeoutSec < 0 {
		return fmt.Errorf("%s: approval.timeout_sec must be >= 0", owner)
	}
	if err := validateApprovalKinds(owner, "auto_allow_kinds", a.AutoAllowKinds); err != nil {
		return err
	}
	if err := validateApprovalKinds(owner, "ask_kinds", a.AskKinds); err != nil {
		return err
	}
	if err := validateApprovalTools(owner, "auto_allow_tools", a.AutoAllowTools); err != nil {
		return err
	}
	return validateApprovalTools(owner, "ask_tools", a.AskTools)
}

// validateApprovalKinds rejects a kind outside the ACP ToolKind vocabulary — kinds
// come from the protocol, so an unknown one is a typo, never a future feature.
func validateApprovalKinds(owner, field string, kinds []string) error {
	for _, k := range kinds {
		if !slices.Contains(acp.ToolKinds, k) {
			return fmt.Errorf("%s: unknown approval.%s entry %q (want one of %s)",
				owner, field, k, strings.Join(acp.ToolKinds, "|"))
		}
	}
	return nil
}

// validateApprovalTools rejects tool-name entries that cannot mean anything: an empty
// entry (it would match nothing while looking like a configured allowance) or a name with
// surrounding whitespace. Unlike a KIND, a tool name is not a closed vocabulary — a
// project may name a tool from any MCP server — so an unknown name is not an error.
func validateApprovalTools(owner, field string, tools []string) error {
	for _, t := range tools {
		if strings.TrimSpace(t) == "" {
			return fmt.Errorf("%s: approval.%s has an empty entry", owner, field)
		}
		if t != strings.TrimSpace(t) {
			return fmt.Errorf("%s: approval.%s entry %q has surrounding whitespace", owner, field, t)
		}
	}
	return nil
}

// Validate runs the same structural checks config.Load applies to a freshly decoded
// file. It is exported for the config write API (WEB-04③ V1.1 R3), which builds a
// CANDIDATE config in memory and must hold it to exactly the bar a written file is
// held to: anything weaker would let the API persist a config the next Reload
// refuses — a process that cannot come back from its own edit.
//
// The candidate must already be defaulted (it is a Clone of the live config, which
// went through Load → ApplyDefaults); Validate itself never mutates cfg.
func Validate(cfg *Config) error { return validate(cfg) }

// validate runs lightweight structural checks that do not touch the filesystem;
// path/agent existence checks live in internal/project Registry.Validate.
func validate(cfg *Config) error { return validateWith(cfg, true) }

// validateWith is validate with the refs switch (see validate_refs.go): refs=false skips
// the checks that look at OTHER entries, for a file read without its stored entries.
func validateWith(cfg *Config, refs bool) error {
	if err := ValidateInbox(cfg.Server.Inbox); err != nil {
		return err
	}
	if err := cfg.ValidateLocalPaths(); err != nil {
		return err
	}
	if err := validateLanguage(cfg); err != nil {
		return err
	}
	if err := cfg.Work.validate(); err != nil {
		return err
	}
	if err := cfg.Steward.validate(); err != nil {
		return err
	}
	if err := cfg.Memory.validate(cfgIfRefs(cfg, refs)); err != nil {
		return err
	}
	if err := cfg.Server.DeliveryCheck.validate(); err != nil {
		return err
	}
	if err := cfg.Server.BackgroundAgents.validate(); err != nil {
		return err
	}
	if err := ValidateTools(cfg.Tools); err != nil {
		return err
	}
	if err := cfg.ValidateSecrets(); err != nil {
		return err
	}
	if err := cfg.Server.Preview.Validate(); err != nil {
		return err
	}
	if err := cfg.validateMCPServersWith(refs); err != nil {
		return err
	}
	if err := cfg.ValidateDelivery(); err != nil {
		return err
	}
	if err := cfg.ValidatePricing(); err != nil {
		return err
	}
	// server / local are reserved for the built-in runner: no custom runner and no
	// worker id may use them (the one legal declaration is `local: {type: local}`).
	for _, name := range slices.Sorted(maps.Keys(cfg.Runners)) {
		if err := checkRunnerDecl(name, cfg.Runners[name]); err != nil {
			return err
		}
	}
	for _, workerID := range slices.Sorted(maps.Keys(cfg.Server.Workers)) {
		if err := CheckWorkerID(workerID); err != nil {
			return fmt.Errorf("server.workers: %w", err)
		}
	}
	// Type isolation (design §3「类型隔离」): a caller id and a worker id are two
	// authenticating identities, and worker entries are resolved before the legacy
	// token. Sharing one id would make a job's owner, every audit line and every
	// permission decision ambiguous (and the worker credential would shadow the
	// caller's own token), so reject the pair at load / validate / reload.
	for _, cc := range cfg.Server.Callers {
		if cc.ID == "" {
			continue
		}
		if _, clash := cfg.Server.Workers[cc.ID]; clash {
			return fmt.Errorf("server.callers: caller id %q is also a server.workers id; a caller id and a worker id must be distinct", cc.ID)
		}
	}
	// Per-caller scope ceilings (上限): glob patterns must be legal and the root
	// administrator must not carry one (see validateCallerCeilings).
	if err := validateCallerCeilings(cfg); err != nil {
		return err
	}
	if err := validateTriggersWith(cfg, refs); err != nil {
		return err
	}
	// Authentication picks the first matching caller. Shared worker credentials
	// therefore make the other worker impossible to register; reject them before
	// startup and on every file reload, without printing the credential itself.
	workersByToken := map[string]string{}
	for _, workerID := range slices.Sorted(maps.Keys(cfg.Server.Workers)) {
		worker := cfg.Server.Workers[workerID]
		if h := strings.TrimSpace(worker.TokenHash); h != "" && !isHexSHA256(h) {
			return fmt.Errorf("server.workers.%s.token_hash must be 64 hex digits (the sha256 of the token)", workerID)
		}
		// Compared by credential hash, so a literal token, a token_env value and a
		// stored hash of the same secret are all recognised as one token.
		token, ok := worker.CredentialHash(nil)
		if !ok {
			continue
		}
		if other, exists := workersByToken[token]; exists {
			return fmt.Errorf("server.workers %q and %q resolve to the same token", other, workerID)
		}
		workersByToken[token] = workerID
	}
	for key, ac := range cfg.Agents {
		hasPrompt := func(args []string) bool {
			for _, arg := range args {
				if strings.Contains(arg, "{{prompt}}") {
					return true
				}
			}
			return false
		}
		if ac.Interactive && hasPrompt(ac.Args) {
			return fmt.Errorf("agent %q: interactive with args containing {{prompt}}; use interactive_args for a dual-mode agent", key)
		}
		if hasPrompt(ac.InteractiveArgs) {
			return fmt.Errorf("agent %q: interactive_args must not contain {{prompt}}", key)
		}
		switch ac.ImageInput {
		case "", ImageInputPath, ImageInputNone, ImageInputArg:
		default:
			return fmt.Errorf("agent %q: image_input must be path, arg or none, got %q", key, ac.ImageInput)
		}
		if len(ac.ImageArgs) > 0 {
			if ac.ImageInput != ImageInputArg {
				return fmt.Errorf("agent %q: image_args requires image_input: arg, got %q", key, ac.ImageInput)
			}
			if hasPrompt(ac.ImageArgs) {
				return fmt.Errorf("agent %q: image_args must not contain {{prompt}}", key)
			}
			hasPath := false
			for _, arg := range ac.ImageArgs {
				if strings.Contains(arg, "{{path}}") {
					hasPath = true
				}
			}
			if !hasPath {
				return fmt.Errorf("agent %q: image_args must contain {{path}}", key)
			}
		} else if ac.ImageInput == ImageInputArg {
			return fmt.Errorf("agent %q: image_input: arg needs image_args (e.g. [\"--image\", \"{{path}}\"])", key)
		}
		if len(ac.ModelArgs) > 0 {
			if ac.Type != "cli-agent" {
				return fmt.Errorf("agent %q: model_args only applies to a cli-agent", key)
			}
			if hasPrompt(ac.ModelArgs) {
				return fmt.Errorf("agent %q: model_args must not contain {{prompt}}", key)
			}
			hasModel := false
			for _, arg := range ac.ModelArgs {
				if strings.Contains(arg, "{{model}}") {
					hasModel = true
				}
			}
			if !hasModel {
				return fmt.Errorf("agent %q: model_args must contain {{model}}", key)
			}
		}
		if m := ac.AgentBudget; m != nil {
			if ac.Type != "cli-agent" && ac.Type != "acp-agent" {
				return fmt.Errorf("agent %q: agent_budget only applies to a cli-agent or acp-agent", key)
			}
			for _, f := range []struct {
				name, placeholder string
				args              []string
			}{{"tokens_args", "{{budget_tokens}}", m.TokensArgs}, {"cost_args", "{{budget_cost_usd}}", m.CostArgs}} {
				if len(f.args) == 0 {
					continue
				}
				if hasPrompt(f.args) {
					return fmt.Errorf("agent %q: agent_budget.%s must not contain {{prompt}}", key, f.name)
				}
				has := false
				for _, arg := range f.args {
					if strings.Contains(arg, f.placeholder) {
						has = true
					}
				}
				if !has {
					return fmt.Errorf("agent %q: agent_budget.%s must contain %s", key, f.name, f.placeholder)
				}
			}
			for _, name := range []string{m.TokensEnv, m.CostEnv} {
				if name != "" && (strings.ContainsAny(name, "= \t\r\n") || strings.HasPrefix(name, "-")) {
					return fmt.Errorf("agent %q: agent_budget env name %q is not a valid environment variable name", key, name)
				}
			}
		}
		if len(ac.FromSessionArgs) > 0 {
			if ac.Type != "cli-agent" {
				return fmt.Errorf("agent %q: from_session_args only applies to a cli-agent", key)
			}
			if hasPrompt(ac.FromSessionArgs) {
				return fmt.Errorf("agent %q: from_session_args must not contain {{prompt}}", key)
			}
			hasFrom := false
			for _, arg := range ac.FromSessionArgs {
				if strings.Contains(arg, "{{from_session}}") {
					hasFrom = true
				}
			}
			if !hasFrom {
				return fmt.Errorf("agent %q: from_session_args must contain {{from_session}}", key)
			}
		}
		if len(ac.AddDirArgs) > 0 {
			if ac.Type != "cli-agent" {
				return fmt.Errorf("agent %q: add_dir_args only applies to a cli-agent", key)
			}
			if hasPrompt(ac.AddDirArgs) {
				return fmt.Errorf("agent %q: add_dir_args must not contain {{prompt}}", key)
			}
			hasDir := false
			for _, arg := range ac.AddDirArgs {
				if strings.Contains(arg, "{{dir}}") {
					hasDir = true
				}
			}
			if !hasDir {
				return fmt.Errorf("agent %q: add_dir_args must contain {{dir}}", key)
			}
		}
		if ac.Type == "exec" && ac.InteractiveArgs != nil {
			return fmt.Errorf("agent %q: type exec cannot set interactive_args", key)
		}
		// bd h-aii-rpky: a typo'd capture format would silently capture verbatim
		// (i.e. NDJSON_RAW-like log bloat), so reject it at load.
		switch ac.OutputFormat {
		case "", OutputFormatText, OutputFormatNDJSON:
		default:
			return fmt.Errorf("agent %q: unknown output_format %q (want %s|%s)", key, ac.OutputFormat, OutputFormatText, OutputFormatNDJSON)
		}
		// bd h-aii-525u: same for the two projection switches — an unknown value
		// would silently fall back to the default stream layout.
		switch ac.NDJSONEventsTo {
		case "", NDJSONEventsStderr, NDJSONEventsStdout:
		default:
			return fmt.Errorf("agent %q: unknown ndjson_events_to %q (want %s|%s)", key, ac.NDJSONEventsTo, NDJSONEventsStderr, NDJSONEventsStdout)
		}
		switch ac.NDJSONStdout {
		case "", NDJSONStdoutFinalText, NDJSONStdoutAssistantText, NDJSONStdoutEvents:
		default:
			return fmt.Errorf("agent %q: unknown ndjson_stdout %q (want %s|%s|%s)", key, ac.NDJSONStdout, NDJSONStdoutAssistantText, NDJSONStdoutFinalText, NDJSONStdoutEvents)
		}
		if err := validateAgentIntegration(key, ac); err != nil {
			return err
		}
		// GATE-01: the agent-level approval knob only tightens the project policy, so
		// an unknown value would silently do nothing (a typo'd `strict` would leave the
		// gate off) — reject it at load.
		if ac.ACP != nil {
			switch ac.ACP.PermissionPolicy {
			case "", ApprovalAutoAllow, ApprovalAsk, ApprovalStrict:
			default:
				return fmt.Errorf("agent %q: unknown acp.permission_policy %q (want %s|%s|%s)",
					key, ac.ACP.PermissionPolicy, ApprovalAutoAllow, ApprovalAsk, ApprovalStrict)
			}
		}
		// SUP-01 P3: a fallback candidate is only useful if it can actually run the
		// work — reject an undeclared/exec/interactive-only one HERE, at load, rather
		// than discovering it on the failure path, where the job it was meant to rescue
		// is exactly the one that cannot afford a surprise.
		for i, cand := range refsOnly(refs, ac.FallbackAgents) {
			if err := checkFallbackCandidate(cfg, fmt.Sprintf("agent %q fallback_agents[%d]", key, i), cand); err != nil {
				return err
			}
		}
		// JOB-11: a negative cap has no meaning (0 = unlimited) and would silently
		// read as "unlimited" through the <= 0 test every gate uses — say so at load.
		if ac.MaxConcurrent < 0 {
			return fmt.Errorf("agent %q: max_concurrent must be >= 0", key)
		}
		// AUTO-05: same for the stall window (0 = never watch this agent).
		if ac.StallTimeoutSec != nil && *ac.StallTimeoutSec < 0 {
			return fmt.Errorf("agent %q: stall_timeout_sec must be >= 0", key)
		}
		if err := ac.Budget.Validate(); err != nil {
			return fmt.Errorf("agent %q: %w", key, err)
		}
	}
	for key, p := range cfg.Projects {
		// A partial load (a marked file read without its stored entries, refs=false) may hold
		// only the file-only fields of a project that lives in the database (a stub, e.g.
		// `secrets`); the merged load checks the whole project.
		if p.HostPath == "" && refs {
			return fmt.Errorf("project %q: host_path is required", key)
		}
		// bd h-aii-s9ck: a negative job-timeout ceiling has no meaning (0 = inherit
		// server.max_job_timeout_sec); reject it at load rather than clamping to
		// something surprising at submit.
		if p.MaxTimeoutSec < 0 {
			return fmt.Errorf("project %q: max_timeout_sec must be >= 0", key)
		}
		if err := p.Budget.Validate(); err != nil {
			return fmt.Errorf("project %q: %w", key, err)
		}
		if n := p.ContinueMaxChain; n != nil && (*n < 0 || *n > MaxContinueMaxChain) {
			return fmt.Errorf("project %q: continue_max_chain must be between 0 and %d (0 = unlimited)", key, MaxContinueMaxChain)
		}
		if err := p.Stage.validate(); err != nil {
			return fmt.Errorf("project %q: %w", key, err)
		}
		switch p.OnUncommitted {
		case "", "off", "warn", "review", "resume":
		default:
			return fmt.Errorf("project %q: on_uncommitted must be off, warn, review, or resume", key)
		}
		switch p.EffectiveScopeDiscipline() {
		case ScopeDisciplineAuto, ScopeDisciplineOn, ScopeDisciplineOff:
		default:
			return fmt.Errorf("project %q: scope_discipline must be auto, on, or off", key)
		}
		switch p.EffectiveKnowledgeCapture() {
		case ScopeDisciplineAuto, ScopeDisciplineOn, ScopeDisciplineOff:
		default:
			return fmt.Errorf("project %q: knowledge_capture must be auto, on, or off", key)
		}
		switch p.EffectiveTrackerPrime() {
		case TrackerPrimeRepo, TrackerPrimeNearest, TrackerPrimeOff:
		default:
			return fmt.Errorf("project %q: tracker_prime must be repo, nearest, or off", key)
		}
		if err := p.validateWorktree(key); err != nil {
			return err
		}
		for _, pattern := range p.UncommittedIgnore {
			if _, err := path.Match(pattern, "sample"); err != nil {
				return fmt.Errorf("project %q: invalid uncommitted_ignore pattern %q: %w", key, pattern, err)
			}
		}
		if p.Approval != nil {
			if err := validateApproval(key, *p.Approval); err != nil {
				return err
			}
		}
		// SUP-01 P3: a project may override an agent's candidate list; its entries are
		// held to the same bar as the agent-level ones.
		for _, agentKey := range slices.Sorted(maps.Keys(refsOnlyMap(refs, p.AgentFallbacks))) {
			for i, cand := range refsOnly(refs, p.AgentFallbacks[agentKey]) {
				owner := fmt.Sprintf("project %q agent_fallbacks[%q][%d]", key, agentKey, i)
				if err := checkFallbackCandidate(cfg, owner, cand); err != nil {
					return err
				}
			}
		}
	}
	// bd h-aii-s9ck: same for the server-wide ceiling (0 = DefaultMaxJobTimeoutSec).
	if cfg.Server.MaxJobTimeoutSec < 0 {
		return fmt.Errorf("server.max_job_timeout_sec must be >= 0")
	}
	if subject := strings.TrimSpace(cfg.Server.Push.VAPIDSubject); subject != "" {
		parsed, err := url.Parse(subject)
		if err != nil || (parsed.Scheme != "mailto" && parsed.Scheme != "https") {
			return fmt.Errorf("server.push.vapid_subject must be a mailto: or https: URI")
		}
		if parsed.Scheme == "mailto" && parsed.Opaque == "" {
			return fmt.Errorf("server.push.vapid_subject mailto URI must name a contact")
		}
		if parsed.Scheme == "https" && parsed.Host == "" {
			return fmt.Errorf("server.push.vapid_subject https URI must name a host")
		}
	}
	// SUP-01 P3: the health window/thresholds are counts and seconds; a negative one
	// has no meaning (0 = the documented default), so reject it here instead of
	// resolving it to something surprising on the read path.
	if h := cfg.Server.AgentHealth; h != nil {
		switch {
		case h.WindowSec < 0:
			return fmt.Errorf("server.agent_health.window_sec must be >= 0")
		case h.DegradedAfter < 0:
			return fmt.Errorf("server.agent_health.degraded_after must be >= 0")
		case h.RecoverAfterOK < 0:
			return fmt.Errorf("server.agent_health.recover_after_ok must be >= 0")
		}
	}
	// 健康自检（design 2026-11-14 §5）：fail_threshold 是连续失败次数（0 = 默认 3），
	// 负数没有意义，加载时就拒绝。
	if n := cfg.Server.Health.FailThreshold; n < 0 {
		return fmt.Errorf("server.health.fail_threshold must be >= 0")
	}
	// RECOV-01: a negative recovery window has no meaning (nil = default 120s,
	// 0 = recovery disabled); reject it at load rather than silently treating it as
	// "disabled" or clamping it to something surprising at disconnect time.
	if w := cfg.Server.JobRecoverWindowSec; w != nil && *w < 0 {
		return fmt.Errorf("server.job_recover_window_sec must be >= 0")
	}
	if p := cfg.Server.PolicyRepush; p != nil {
		if p.TimeoutSec < 0 || p.MaxAttempts < 0 {
			return fmt.Errorf("server.policy_repush.timeout_sec and max_attempts must be >= 0")
		}
	}
	// AUTO-05: same for the stall window (nil = DefaultStallTimeoutSec, 0 = off).
	if v := cfg.Server.StallTimeoutSec; v != nil && *v < 0 {
		return fmt.Errorf("server.stall_timeout_sec must be >= 0")
	}
	// JOB-11 (F12): same for the directory-lock wait cap (nil = one hour, 0 = no cap).
	if v := cfg.Server.DirLockMaxWaitSec; v != nil && *v < 0 {
		return fmt.Errorf("server.dir_lock_max_wait_sec must be >= 0")
	}
	// gofer-y05q: same for the worker capacity-queue cap (nil = 30 minutes, 0 = no cap).
	if v := cfg.Server.WorkerQueueMaxWaitSec; v != nil && *v < 0 {
		return fmt.Errorf("server.worker_queue_max_wait_sec must be >= 0")
	}
	// gofer-9b1b: the hold timeouts are seconds (0 = the documented default); a
	// negative one or a default above the ceiling would make every held submit fail.
	if err := cfg.Server.Hold.validate(); err != nil {
		return err
	}
	// OBS-07a: an unknown webhook kind must fail at load, not silently fall back to
	// the generic body (an IM bot would then reject every delivery at post time).
	if n := cfg.Server.Notification; n != nil {
		if n.MaxTextRunes < 0 {
			return fmt.Errorf("server.notification.max_text_runes must be >= 0")
		}
		if n.SessionReplyDelaySec != nil && *n.SessionReplyDelaySec < 0 {
			return fmt.Errorf("server.notification.session_reply_delay_sec must be >= 0")
		}
		if n.ReminderAfterMin != nil && *n.ReminderAfterMin < 0 {
			return fmt.Errorf("server.notification.reminder_after_min must be >= 0")
		}
		for i, w := range n.Webhooks {
			if w.MaxTextRunes < 0 {
				return fmt.Errorf("server.notification.webhooks[%d].max_text_runes must be >= 0", i)
			}
			if !ValidWebhookKind(w.Kind) {
				return fmt.Errorf("server.notification.webhooks[%d].kind %q is unknown (use: generic | dingtalk | feishu)", i, w.Kind)
			}
			// gofer-map1: keyword answers the provider's 自定义关键词 security setting,
			// which only IM bots have. Rejecting it on a generic target (and a keyword
			// that cannot appear in a one-line title) keeps a typo from silently
			// disabling the operator's intent.
			if kw := w.Keyword; kw != "" {
				if strings.TrimSpace(kw) == "" {
					return fmt.Errorf("server.notification.webhooks[%d].keyword must not be blank", i)
				}
				if strings.ContainsAny(kw, "\r\n") {
					return fmt.Errorf("server.notification.webhooks[%d].keyword must be a single line", i)
				}
				switch strings.ToLower(strings.TrimSpace(w.Kind)) {
				case WebhookKindDingTalk, WebhookKindFeishu:
				default:
					return fmt.Errorf("server.notification.webhooks[%d].keyword only applies to kind dingtalk | feishu", i)
				}
			}
		}
		// gofer-3wce: a negative merge window would make the desktop channel's
		// coalescing timer undefined; 0 (no merging) is the explicit way to opt out.
		if d := n.Desktop; d != nil && d.MergeSec != nil && *d.MergeSec < 0 {
			return fmt.Errorf("server.notification.desktop.merge_sec must be >= 0")
		}
	}
	// AUTO-04: a hook that cannot run, cannot be addressed or would stall the
	// delivery sweep fails the load (and therefore validate / reload).
	if err := validateEventHooks(cfg.Server.EventHooks); err != nil {
		return err
	}
	if err := cfg.Server.Update.validate(); err != nil {
		return err
	}
	if err := cfg.Server.WorkerEnrollment.validate(); err != nil {
		return err
	}
	if err := cfg.HTTPProxy.validate(); err != nil {
		return err
	}
	// AUTO-04b: the same for decision hooks.
	if err := validateDecisionHooks(cfg.Server.DecisionHooks); err != nil {
		return err
	}
	// E17 governance / per-caller quota sanity (design §7.1): negative values are a
	// config mistake (a negative cap/rate/burst has no meaning). 0 = unlimited is
	// fine; only reject < 0 so the legacy zero-everywhere config still validates.
	g := cfg.Server.Governance
	if g.DefaultCallerMaxConcurrent < 0 {
		return fmt.Errorf("server.governance.default_caller_max_concurrent must be >= 0")
	}
	if g.DefaultRateLimit < 0 {
		return fmt.Errorf("server.governance.default_rate_limit must be >= 0")
	}
	if g.DefaultRateBurst < 0 {
		return fmt.Errorf("server.governance.default_rate_burst must be >= 0")
	}
	for i, pattern := range g.AttachOrigins {
		trimmed := strings.TrimSpace(pattern)
		if trimmed == "" {
			return fmt.Errorf("server.governance.attach_origins[%d] must not be blank", i)
		}
		if trimmed == "*" {
			return fmt.Errorf("server.governance.attach_origins[%d] must not be *", i)
		}
		if _, err := path.Match(trimmed, "example.com"); err != nil {
			return fmt.Errorf("server.governance.attach_origins[%d] %q is invalid: %w", i, pattern, err)
		}
	}
	if cfg.Storage.Cast.Encryption.Enabled && strings.TrimSpace(cfg.Storage.Cast.Encryption.KeyEnv) == "" {
		return fmt.Errorf("storage.cast.encryption.key_env is required when storage.cast.encryption.enabled is true")
	}
	if cfg.Storage.Cast.RetentionTTLHours > castMaxTTLHours {
		return fmt.Errorf("storage.cast.retention_ttl_hours must be <= %d", castMaxTTLHours)
	}
	// Combination fail-fast (D-P3-5 / K4), only meaningful when recording is on:
	// plaintext (encryption off) cast may carry keystrokes, so it is capped at a
	// short TTL; longer retention requires encryption. RetentionTTLHours is already
	// the effective value here (ApplyDefaults ran first, filling 0 -> 24 when
	// Enabled). The two ungated checks above are unchanged (zero regression).
	if cfg.Storage.Cast.Enabled && !cfg.Storage.Cast.Encryption.Enabled &&
		cfg.Storage.Cast.RetentionTTLHours > castPlaintextMaxTTLHours {
		return fmt.Errorf("storage.cast: plaintext recording (encryption disabled) caps retention_ttl_hours at %d; enable encryption for longer retention", castPlaintextMaxTTLHours)
	}
	if err := normalizeCallerNames(cfg.Server.Callers); err != nil {
		return err
	}
	for _, cc := range cfg.Server.Callers {
		if cc.MaxConcurrentJobs < 0 {
			return fmt.Errorf("caller %q: max_concurrent_jobs must be >= 0", cc.ID)
		}
		if cc.RateLimit < 0 {
			return fmt.Errorf("caller %q: rate_limit must be >= 0", cc.ID)
		}
		if cc.RateBurst < 0 {
			return fmt.Errorf("caller %q: rate_burst must be >= 0", cc.ID)
		}
	}
	if cfg.Server.EffectiveAutoResumeMax() < 0 {
		return fmt.Errorf("server.auto_resume_max must be >= 0")
	}
	for name, ac := range cfg.Agents {
		if ac.ExitGraceSec != nil && (*ac.ExitGraceSec < 0 || *ac.ExitGraceSec > 120) {
			return fmt.Errorf("agent %q exit_grace_sec must be between 0 and 120", name)
		}
		if ac.SessionStoreIDRegex != "" {
			re, err := regexp.Compile(ac.SessionStoreIDRegex)
			if err != nil || re.NumSubexp() == 0 {
				return fmt.Errorf("agent %q session_store_id_regex must have a valid capture group", name)
			}
		}
		for i, p := range ac.TransientErrorPatterns {
			if _, err := regexp.Compile("(?i)" + p); err != nil {
				return fmt.Errorf("agent %q transient_error_patterns[%d] %q: %w", name, i, p, err)
			}
		}
	}
	// MCP-05 阶段 B: an enabled leader round must name an agent (or role) that
	// exists — otherwise every wake would fail at submit time, i.e. after the member
	// job already finished and the human was told nothing.
	if l := cfg.Leader; l != nil {
		if l.WakeDelaySec < 0 {
			return fmt.Errorf("leader.wake_delay_sec must be >= 0")
		}
		if l.MaxRoundsPerScope < 0 {
			return fmt.Errorf("leader.max_rounds_per_scope must be >= 0")
		}
		// gofer-wxz1: wake_on is an enum, not free text — a typo (`exeptions`) would
		// silently read as the default `all` and hide the operator's intent.
		switch l.WakeOn {
		case "", LeaderWakeOnAll, LeaderWakeOnExceptions:
		default:
			return fmt.Errorf("leader.wake_on %q is not supported (want %s|%s)", l.WakeOn, LeaderWakeOnAll, LeaderWakeOnExceptions)
		}
		for _, scope := range l.Scopes {
			if scope != LeaderPlanScope {
				return fmt.Errorf("leader.scopes: %q is not supported yet (only %q)", scope, LeaderPlanScope)
			}
		}
		if l.Enabled {
			name := strings.TrimSpace(l.Agent)
			if name == "" {
				return fmt.Errorf("leader.enabled requires leader.agent")
			}
			if _, ok := cfg.Agents[name]; !ok && refs {
				if r, ok := cfg.Roles[name]; !ok || r.Agent == "" {
					return fmt.Errorf("leader.agent %q is neither a configured agent nor a role", name)
				}
			}
		}
	}
	// JOB-09: the wakeup TTL is the same kind of optional override (0 = the 7-day
	// default); a negative value would expire every wakeup the moment it is created.
	if cfg.Wakeup.TTLSec < 0 {
		return fmt.Errorf("wakeup.ttl_sec must be >= 0")
	}
	// A child receipt's event set is validated here but NOT normalized: validate never
	// mutates the config, and ResolveChildEvents adds job.terminal back at the moment
	// the set is used (design 2026-11-03 回执事件).
	for i, ev := range cfg.Wakeup.ChildEvents {
		if !IsWakeupChildEvent(strings.TrimSpace(ev)) {
			return fmt.Errorf("wakeup.child_events[%d] %q is not supported (want one of %s)",
				i, ev, strings.Join(WakeupChildEvents(), "|"))
		}
	}
	if err := cfg.Mail.validate(); err != nil {
		return err
	}
	if err := cfg.Guest.validate(); err != nil {
		return err
	}
	if err := cfg.Mail.validateAgentTypes(agentsIfRefs(cfg, refs)); err != nil {
		return err
	}
	if err := cfg.Server.Attachments.validate(); err != nil {
		return err
	}
	return nil
}

// ResolveCastSecret reads and decodes the cast encryption key from its configured
// env var (Encryption.KeyEnv) at serve start (D-P3-5 / D-P3-4 runtime check). The
// env value must be a base64- or hex-encoded random key that decodes to at least
// castMinSecretBytes (256-bit): HKDF is NOT a password KDF, so a short passphrase
// is rejected here rather than silently stretched. A missing/empty/undecodable or
// too-short key returns an error so serve fails fast (never half-records). The key
// itself is never included in the error text or logged (SR403).
func (c CastConfig) ResolveCastSecret() ([]byte, error) {
	env := strings.TrimSpace(c.Encryption.KeyEnv)
	if env == "" {
		return nil, fmt.Errorf("storage.cast.encryption.key_env is required to resolve the cast key")
	}
	raw := strings.TrimSpace(os.Getenv(env))
	if raw == "" {
		return nil, fmt.Errorf("cast encryption key env %q is unset or empty", env)
	}
	key, err := decodeCastSecret(raw)
	if err != nil {
		return nil, fmt.Errorf("cast encryption key env %q must be base64 or hex encoded: %w", env, err)
	}
	if len(key) < castMinSecretBytes {
		return nil, fmt.Errorf("cast encryption key env %q decodes to %d bytes, need >= %d (use a base64/hex-encoded 256-bit random key)", env, len(key), castMinSecretBytes)
	}
	return key, nil
}

// decodeCastSecret decodes a cast key from its base64 or hex text form. A pure-hex,
// even-length string is treated as hex (unambiguous intent — a real ≥32B base64 key
// almost always carries non-hex alphabet chars); otherwise the standard / raw /
// url-safe base64 alphabets are tried in turn. It never logs the key (SR403).
func decodeCastSecret(s string) ([]byte, error) {
	if isHexString(s) {
		return hex.DecodeString(s)
	}
	for _, enc := range []*base64.Encoding{
		base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding,
	} {
		if b, err := enc.DecodeString(s); err == nil {
			return b, nil
		}
	}
	return nil, fmt.Errorf("not valid base64 or hex")
}

// isHexString reports whether s is a non-empty, even-length run of hex digits.
func isHexString(s string) bool {
	if len(s) == 0 || len(s)%2 != 0 {
		return false
	}
	for _, r := range s {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') && (r < 'A' || r > 'F') {
			return false
		}
	}
	return true
}

// normalizeCallerNames trims every caller display name in place and rejects a name that is
// too long, holds control characters, or repeats another caller's name (case-insensitive).
// An empty name is fine (display falls back to the id).
func normalizeCallerNames(callers []CallerConfig) error {
	seen := map[string]string{}
	for i := range callers {
		cc := &callers[i]
		cc.Name = strings.TrimSpace(cc.Name)
		if cc.Name == "" {
			continue
		}
		if utf8.RuneCountInString(cc.Name) > MaxCallerNameLen {
			return fmt.Errorf("server.callers: caller %q: name must be at most %d characters", cc.ID, MaxCallerNameLen)
		}
		for _, r := range cc.Name {
			if unicode.IsControl(r) {
				return fmt.Errorf("server.callers: caller %q: name must not contain control characters", cc.ID)
			}
		}
		key := strings.ToLower(cc.Name)
		if other, dup := seen[key]; dup {
			return fmt.Errorf("server.callers: name %q is used by both caller %q and caller %q; names must be unique", cc.Name, other, cc.ID)
		}
		seen[key] = cc.ID
	}
	return nil
}
