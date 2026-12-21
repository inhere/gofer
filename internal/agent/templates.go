package agent

import "github.com/inhere/gofer/internal/config"

// builtinTemplates are the built-in agent definitions Resolve materializes into a
// config at runtime, so a fresh host needs no hand-written `agents:` block: a
// template key is injected only when (a) the operator did NOT declare that key and
// (b) the Detector reports its CLI is actually present on this host.
//
// IRON RULE — an ESCAPE-HATCH agent (one the operator declared in the config) is
// NEVER removed because a probe failed; only template-injected agents are
// detect-gated. A name clash is won by the escape hatch ENTIRELY (whole-entry
// override, never a field-level merge: Interactive/NoRawCmd are plain bools, so
// "unset" is indistinguishable from "explicit false" and a partial merge would
// silently flip them). The cost is that overriding one field (say a command path)
// means restating the whole entry, args included — deliberate: a narrow
// command-path override would be a new config surface for unclear gain.
//
// Injected entries are marked on the config (config.MarkInjectedAgents) and stripped
// again before any save, so a template can never be frozen into the operator's file.
//
// `exec` is ALREADY built in (see ExecAgentKey / builtinExecAgent) — it is NOT
// redeclared here: a second definition would make it a config-declared key and thus
// an escape hatch, changing its resolution semantics.
//
// NO `detect` BLOCK IS SET on purpose. Availability comes from a PATH lookup of
// Command (a child process' exit code would false-negative on a slow start / first-run
// wizard / auth prompt, and a false negative silently drops the agent from a worker's
// caps). `detect.command/args` only overrides the best-effort VERSION probe, whose
// default is already `<command> --version` — restating that here would be duplication
// that can drift away from Command, and, on the per-request probe paths, an extra
// child process per agent per call.
//
// Session/system fields are omitted too: applySessionDefaults fills them from
// builtinSessionDefaults, matching on the agent key and falling back to the base name
// of Command for interactive agents.
//
// claude / codex are DUAL-MODE: `interactive_args: []` (a bare TUI launch) next to the
// batch `args`, so `job run -a claude --interactive` / `job resume --mode interactive`
// / a session takeover drive the pty with the same agent — there is no separate
// interactive template.
var builtinTemplates = map[string]config.AgentConfig{
	// claude: non-interactive run. `-p` (print) plus the stream-json trio so a long
	// run streams progress instead of printing only the final result at the end; read
	// as ndjson so the job gets its final answer on stdout, token usage and budgets.
	"claude": {
		Type:            TypeCLIAgent,
		Command:         "claude",
		GlobalArgs:      []string{},
		Args:            []string{"-p", "--output-format", "stream-json", "--verbose", "{{prompt}}"},
		InteractiveArgs: []string{},
		OutputFormat:    "ndjson",
	},
	// codex: non-interactive run. `codex exec` is the CLI's documented
	// "run Codex non-interactively" subcommand. Interactive (`interactive_args: []`) is a
	// bare `codex`: per `codex --help`, "if no subcommand is specified, options will be
	// forwarded to the interactive CLI"; its `resume` subcommand is what the built-in
	// session_resume_interactive drives. Two codex-side behaviours, not gofer bugs: the
	// TUI takes ~20-30s to come up (input typed before the composer is ready echoes but
	// does not submit), and on a host that never signed in a bare codex lands in the
	// sign-in wizard (pick "Device Code" — a browser login opens on the WORKER host).
	"codex": {
		Type:            TypeCLIAgent,
		Command:         "codex",
		GlobalArgs:      []string{"-s", "danger-full-access", "-a", "never"},
		Args:            []string{"exec", "{{prompt}}"},
		InteractiveArgs: []string{},
	},
	// —— acp-agent adapters (ACP-01 §一.1) ——
	//
	// The known ACP servers. Args are the ACP SERVER's launch argv: the prompt
	// travels over the protocol, so no template carries {{prompt}} and
	// ValidateConfig rejects one that does.
	//
	// Only the npx-launched adapters (claude-acp, codex-acp) need an explicit detect
	// block: npx's own --version reports Node, not the adapter. The others are probed by the
	// default `<command> --version` (design: detect 用各自 --version).
	// The adapter package was renamed from @zed-industries/claude-code-acp (frozen at
	// 0.16.x, bundling Claude Agent SDK 0.2.x). That old SDK omits the session header
	// newer Anthropic-compatible gateways require (real host failure 2026-10-04:
	// `400 MissingSessionID … x-opencode-session` while the claude CLI itself worked).
	"claude-acp": {
		Type:    TypeACPAgent,
		Command: "npx",
		Args:    []string{"-y", "@agentclientprotocol/claude-agent-acp"},
		Detect:  config.DetectConfig{Command: "npx", Args: []string{"-y", "@agentclientprotocol/claude-agent-acp", "--version"}},
		// F12 (ACP-02 真机验收): claude-code-acp 的会话模式是
		// default / acceptEdits / plan / bypassPermissions，只读对应 plan。没有这条映射，
		// `job run -a claude-acp --read-only` 会被准入直接拒掉（"has no read-only mode"），
		// 只读对 claude-acp 就等于不可用。
		//
		// F14：claude-acp 走的是 Claude Agent SDK，它在会话前自己解析凭据，
		// **读不到** claude CLI 的 `~/.claude/settings.json` 的 env 块（真机症状：
		// `-32000 Authentication required`）。模板默认打开该继承，key 就只需要维护一处；
		// 显式 `claude_settings_env: false` 可关。
		ACP: &config.ACPConfig{
			// ask: the permission tier 「问我」 / 「严格」 switches the session to the
			// agent's own default mode, which asks before acting.
			Modes:             map[string]string{"read_only": "plan", "ask": "default"},
			ClaudeSettingsEnv: boolRef(true),
		},
	},
	// codex-acp: @zed-industries/codex-acp is deprecated, replaced by
	// @agentclientprotocol/codex-acp (npm 2.1.x; bundles a compatible @openai/codex).
	// A bare `codex-acp` was never on the host PATH, so the template was never
	// injected. Like claude-acp it runs through npx, hence the explicit detect block
	// (npx's own --version reports Node). Verified from the 2.1.1 package: `--version`
	// prints "@agentclientprotocol/codex-acp 2.1.1"; initialize advertises
	// loadSession:true; the session modes are read-only / workspace-write / agent /
	// agent-full-access, so read-only maps to `read-only`.
	"codex-acp": {
		Type:    TypeACPAgent,
		Command: "npx",
		Args:    []string{"-y", "@agentclientprotocol/codex-acp"},
		Detect:  config.DetectConfig{Command: "npx", Args: []string{"-y", "@agentclientprotocol/codex-acp", "--version"}},
		ACP: &config.ACPConfig{
			Modes: map[string]string{"read_only": "read-only"},
		},
	},
	"gemini-acp": {
		Type:    TypeACPAgent,
		Command: "gemini",
		Args:    []string{"--acp"},
	},
	"omp-acp": {
		Type:    TypeACPAgent,
		Command: "omp",
		Args:    []string{"acp"},
	},
	// jcode-acp: the Jcode CLI's own ACP adapter (`jcode acp`, backed by the Jcode
	// daemon). Verified against jcode 0.85.0 over stdio: initialize answers
	// protocolVersion 1 with loadSession + sessionCapabilities{close,resume},
	// session/new returns a session id plus a model configOptions block, and a
	// session/prompt streams agent_message_chunk and ends with stopReason=end_turn.
	//
	// No detect block (the rule above): the default `<command> --version` probe
	// already yields a clean "jcode v0.85.0 (<hash>)". Note `jcode version` — the
	// subcommand — is NOT a substitute: its first line is "version\tv0.85.0 (<hash>)",
	// noisier for no gain.
	"jcode-acp": {
		Type:    TypeACPAgent,
		Command: "jcode",
		Args:    []string{"acp"},
	},
	// suga-acp: the suga CLI's own ACP server (`suga acp` — the subcommand takes no
	// options, so Args is just the verb). Its session modes are default / read_only
	// (the server refuses any other modelId), hence the read-only mapping: without it
	// `--read-only` would be refused as "has no read-only mode". No detect block: the
	// default `<command> --version` probe prints a clean "suga <version> (<hash>)".
	"suga-acp": {
		Type:    TypeACPAgent,
		Command: "suga",
		Args:    []string{"acp"},
		ACP: &config.ACPConfig{
			Modes: map[string]string{"read_only": "read_only"},
		},
	},
	// suga: non-interactive run. `suga run` is the CLI's one-turn subcommand and
	// takes the prompt as an option (`--prompt/-p`), so the template keeps one argv
	// element per flag. Verified against `suga run --help` / `suga chat --help`:
	// --prompt, --allow-write, --output-format text|stream-json, --session-id/--sid,
	// --resume/-r, --from, --model, --read-only/--ro, --append-system-prompt.
	//
	// `--allow-write` is run-mode's switch for the workspace/shell tools and is OFF
	// by default — suga's own hint says a scheduler launching `suga run` must put it
	// in its command template — so a job that has to edit files needs it here, the
	// same reason the codex template carries its sandbox flags. A read-only job
	// appends read_only_args (`--read-only`), which WINS over --allow-write in suga
	// (`AllowWrite = (--allow-write || tools.allow_write) && !--read-only`).
	//
	// stream-json is the structured capture (see builtinNDJSON["suga"]).
	//
	// Images: `suga run --image <path>` (v0.40+) takes a local image per flag, so the
	// agent declares the arg delivery — the workbench appends image_args to the argv of
	// the continuation that carries the message instead of writing the path into the
	// text. `suga send --session <id> --image <path>` is wired through deliver_image_args
	// for live relay sessions; job argv paths keep image_args.
	"suga": {
		Type:            TypeCLIAgent,
		Command:         "suga",
		Args:            []string{"run", "--allow-write", "--output-format", "stream-json", "--prompt", "{{prompt}}"},
		InteractiveArgs: []string{"chat"},
		OutputFormat:    "ndjson",
		ImageInput:      config.ImageInputArg,
		ImageArgs:       []string{"--image", "{{path}}"},
	},
	// opencode: non-interactive run via the `run <prompt>` subcommand.
	"opencode": {
		Type:    TypeCLIAgent,
		Command: "opencode",
		Args:    []string{"run", "{{prompt}}"},
	},
	// agy: Antigravity CLI non-interactive run. `-p` takes the prompt as its value
	// (not a bool flag), so "{{prompt}}" must immediately follow `-p`; WithModelArgs
	// inserts `--model {{model}}` before `-p`. Dual-mode (`interactive_args: []`) so
	// interactive pty and session takeover launch the bare TUI.
	"agy": {
		Type:            TypeCLIAgent,
		Command:         "agy",
		Args:            []string{"--output-format", "stream-json", "--dangerously-skip-permissions", "-p", "{{prompt}}"},
		InteractiveArgs: []string{},
		OutputFormat:    config.OutputFormatNDJSON,
	},
	// agy-acp: Antigravity CLI's own ACP server (`agy acp` over stdio JSON-RPC).
	// Its read-only session mode is `plan`; shares the `agy` session store with `agy`.
	"agy-acp": {
		Type:    TypeACPAgent,
		Command: "agy",
		Args:    []string{"acp"},
		ACP: &config.ACPConfig{
			Modes: map[string]string{"read_only": "plan"},
		},
	},
}

// claudeAgentACPAdapter is the adapter's own binary. A container image can preinstall
// it, and launching it directly skips npx's download / first-run cache install — the
// difference between a session that is ready in seconds and one that is not.
const claudeAgentACPAdapter = "claude-agent-acp"

// preferClaudeACPAdapter rewrites a copy of the claude-acp template to launch the
// adapter binary directly when PATH has it, and leaves the npx fallback otherwise.
// Only Command / Args / Detect change: it is the same adapter package, so its ACP
// modes and settings passthrough stay exactly as declared above. The returned entry's
// availability is still decided by a PATH lookup of Command, and the version probe
// falls back to the default `<command> --version`.
func preferClaudeACPAdapter(ac config.AgentConfig, look func(string) (string, error)) config.AgentConfig {
	if _, err := look(claudeAgentACPAdapter); err != nil {
		return ac
	}
	ac.Command = claudeAgentACPAdapter
	ac.Args = nil
	ac.Detect = config.DetectConfig{Command: claudeAgentACPAdapter, Args: []string{"--version"}}
	return ac
}

// BuiltinAgentConfigs returns a copy of the built-in template map for setup commands
// that need to explain unavailable template CLIs without materializing them.
func BuiltinAgentConfigs() map[string]config.AgentConfig {
	out := make(map[string]config.AgentConfig, len(builtinTemplates))
	for key, ac := range builtinTemplates {
		out[key] = ac
	}
	return out
}

// point (F14: `claude_settings_env: true`). A plain `true` cannot express "explicitly
// on" in those fields — unset and false are the same value — which is exactly the
// distinction an operator's override and the runner both act on.
func boolRef(b bool) *bool { return &b }
