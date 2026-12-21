// Package agent provides the agent registry, command-template rendering, the
// adapter that turns a job request into an executable argv, and a detect probe.
// See plan §9 (P3), §6.1 (AgentConfig) and §11 (security: keep argv, never
// build a shell string).
package agent

import (
	"slices"
	"sort"
	"strings"
	"sync/atomic"

	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/runner/ndjsonfilter"
)

// Agent type identifiers (AgentConfig.Type).
const (
	// TypeCLIAgent renders Command + Args templates with the job prompt.
	TypeCLIAgent = "cli-agent"
	// TypeExec runs a request-supplied argv verbatim (no prompt/template).
	TypeExec = "exec"
	// TypeACPAgent launches an Agent Client Protocol server (Command + Args are its
	// launch argv) and drives one prompt turn over its stdio. The prompt travels
	// over the protocol, so Args never carry {{prompt}}. See internal/acp and
	// internal/runner/acp.
	TypeACPAgent = "acp-agent"
)

// ExecAgentKey is the reserved key of the built-in exec agent. It is always
// available without a config declaration, mirroring the built-in "local"
// runner. Being built-in does NOT bypass a project's allowed_agents allowlist
// (see CheckAllowed and plan §11).
const ExecAgentKey = config.BuiltinExecAgentKey

// builtinExecAgent is the implicit exec agent returned by Get("exec") when the
// config does not declare it. It needs no external CLI.
func builtinExecAgent() config.AgentConfig {
	return config.AgentConfig{Type: TypeExec}
}

// Registry exposes the agents declared in a loaded config plus the built-in
// exec agent. It is read-only over *config.Config.
//
// The config AND the availability cache are held behind ONE atomic.Pointer so
// SIGHUP-driven hot-reload (C3) can atomically swap both without locking the read
// paths. Each read takes one snapshot so a concurrent Reload cannot tear a single
// call — and, because the two live in the same snapshot, a reader can never pair a
// new config with the previous config's detect results.
type Registry struct {
	snap atomic.Pointer[registrySnapshot]
}

// registrySnapshot is the atomically swapped unit: a config plus the availability
// results of THE detect pass that resolved it (agent.Resolve's second return).
//
// avail == nil means COLD: this registry was assembled without a detect pass
// (NewRegistry / Reload — the core-less paths in internal/commands, and tests).
// A cold cache is warmed lazily by Availability, never read as "everything is
// unavailable" — that would be a false negative, i.e. an installed agent silently
// disappearing from /v1/agents and the MCP tool.
//
// A non-nil (even empty) avail means SEEDED: a Detector ran and its verdict stands
// as-is; a key it did not report is unavailable (Detector contract, see resolve.go).
type registrySnapshot struct {
	cfg   *config.Config
	avail map[string]DetectResult
}

// NewRegistry builds an agent registry over cfg with a COLD availability cache.
// Callers that already ran a detect pass (core.Build, via agent.Resolve) must use
// NewRegistryWith so the results are cached instead of re-probed per request.
func NewRegistry(cfg *config.Config) *Registry {
	r := &Registry{}
	r.snap.Store(&registrySnapshot{cfg: cfg}) // avail == nil: cold
	return r
}

// NewRegistryWith builds an agent registry over cfg and SEEDS its availability
// cache with avail — the second return of agent.Resolve, i.e. the results of the
// one detect pass that already ran for this config.
//
// This is what keeps GET /v1/agents and the MCP ListAgents tool free of child
// processes: both are read paths over this cache, and ListAgents in particular is a
// tool an agent calls repeatedly. Passing a nil avail here still counts as seeded
// (a Detector ran and reported nothing — e.g. NoopDetector in tests); pass through
// NewRegistry to declare that no detect pass ran at all.
func NewRegistryWith(cfg *config.Config, avail map[string]DetectResult) *Registry {
	if avail == nil {
		avail = map[string]DetectResult{} // seeded-but-empty, NOT cold (see registrySnapshot)
	}
	r := &Registry{}
	r.snap.Store(&registrySnapshot{cfg: cfg, avail: avail})
	return r
}

// Reload atomically swaps the registry's config to newCfg (C3 hot-reload), leaving
// the availability cache COLD (lazily re-probed). Callers on the reload path already
// hold fresh detect results (core.ReloadWith) and must use ReloadWith instead.
func (r *Registry) Reload(newCfg *config.Config) { r.snap.Store(&registrySnapshot{cfg: newCfg}) }

// ReloadWith atomically swaps BOTH the config and the availability cache (C3
// hot-reload). The two are swapped as one snapshot, so a reader concurrent with the
// swap sees either the old config with its old detect results or the new config with
// its new ones — never a mix.
//
// This is how a newly installed CLI becomes visible: the reload runs one fresh detect
// pass (core.ReloadWith → agent.Resolve) and its results land here.
func (r *Registry) ReloadWith(newCfg *config.Config, avail map[string]DetectResult) {
	if avail == nil {
		avail = map[string]DetectResult{} // seeded-but-empty, NOT cold (see registrySnapshot)
	}
	r.snap.Store(&registrySnapshot{cfg: newCfg, avail: avail})
}

// Get returns the agent config for key. The built-in "exec" agent resolves even
// when the config does not declare it. The second return is false for an
// unknown key.
func (r *Registry) Get(key string) (config.AgentConfig, bool) {
	return ResolveAgent(r.config(), key)
}

// Injected reports which agent keys of the current snapshot were materialized from
// a BUILT-IN template rather than declared by the operator (see
// config.MarkInjectedAgents / agent.Resolve). The read paths that LIST agents
// surface it so a console can say why an agent the operator never wrote is there —
// /v1/agents otherwise shows built-in and declared agents as one undifferentiated
// set. nil means none (a config assembled without the template pass, e.g. tests).
func (r *Registry) Injected() map[string]bool {
	if cfg := r.config(); cfg != nil {
		return cfg.InjectedAgents()
	}
	return nil
}

// config returns the config of the current snapshot (nil-safe).
func (r *Registry) config() *config.Config {
	if s := r.snap.Load(); s != nil {
		return s.cfg
	}
	return nil
}

// ResolveAgent resolves an agent config for key against a config snapshot, with
// the same built-in "exec" semantics as Registry.Get. It lets callers that
// already hold a config snapshot (e.g. job.Service.validate) resolve an agent
// from that exact snapshot rather than the registry's (possibly concurrently
// reloaded) pointer.
func ResolveAgent(cfg *config.Config, key string) (config.AgentConfig, bool) {
	if cfg != nil {
		if a, ok := cfg.Agents[key]; ok {
			// An explicit exec entry is honoured but normalised to Type=exec so a
			// bare `exec:` block (no type) still behaves as the built-in.
			if key == ExecAgentKey && a.Type == "" {
				a.Type = TypeExec
			}
			return applyOutputDefaults(key, applySessionDefaults(key, a)), true
		}
	}
	if key == ExecAgentKey {
		return builtinExecAgent(), true
	}
	return config.AgentConfig{}, false
}

// FallbackSessionCapture is the GENERIC session_capture a cli-agent gets when
// neither the built-in table nor the operator's config says otherwise (AGT-04): the
// id is whatever follows a `--resume` / `--session-id` spelling, so a brand-new
// cli-agent is续接-able the day it is declared instead of the day someone writes a
// regex for it. jcode's exit banner is the case that motivated it (真机采样
// 2026-09-22, job 20260922-201228-becdd0e9):
//
//	Session hamster - to resume:
//	  jcode --resume session_hamster_1790079148520_bc5cb0d44153fe56
//
// — a non-uuid id, which all three built-in regexes miss.
//
// The token class is deliberately wide (`[A-Za-z0-9][A-Za-z0-9._-]{7,127}`) to cover
// a uuid, a `ses_01H9…` ULID-style id and a `session_<host>_<ts>_<rand>` id. Two
// guards keep it off prose, and neither can be expressed in the pattern itself:
//   - the capture only reads the LAST 4KB of log/stream output (internal/job), since
//     a real banner is an exit banner;
//   - a captured placeholder (`<session_id>`, `SESSION_ID`, `your-session-id`, …) is
//     dropped by internal/job.acceptableSessionID.
const FallbackSessionCapture = `(?i)(?:^|[\s"'])(?:--resume|resume|--session[-_]?id)[=\s]+["']?([A-Za-z0-9][A-Za-z0-9._-]{7,127})["']?`

// FallbackSessionResume / FallbackSessionResumeInteractive are the resume argv a
// cli-agent with no session_resume gets (AGT-04): capturing an id is only half of
// `job resume`, and `--resume <id>` (+ `-p <prompt>` for a batch run) is the shape
// claude/omp/jcode share. An agent whose syntax differs either has a built-in entry
// (codex's `exec resume`) or writes one line of config.
var (
	FallbackSessionResume            = []string{"--resume", "{{session_id}}", "-p", "{{prompt}}"}
	FallbackSessionResumeInteractive = []string{"--resume", "{{session_id}}"}
)

// IsFallbackCapture reports whether reSrc is the generic AGT-04 fallback rather than
// an agent's own (built-in or configured) session_capture. Two behaviours key off
// it: the fallback reads only the TAIL of a log/stream (internal/job, the live pty
// capture), and a capture it produced is reported as `by: "fallback"` in the
// job.session_captured event.
func IsFallbackCapture(reSrc string) bool { return reSrc == FallbackSessionCapture }

// HasBuiltinTemplate reports whether key names a definition gofer ships — one of the
// built-in agent templates, or the reserved `exec` agent that needs no `agents:`
// entry at all.
//
// A console needs it to tell the two meanings of "delete this agent" apart (WEB-04③
// V1.1): deleting an operator's OVERRIDE of a built-in key does not remove a
// capability, it restores the built-in definition (the key comes back on the next
// resolve), while deleting a purely custom key removes it. The flag is deliberately
// about the TEMPLATE TABLE and not about whether the entry is currently injected:
// an operator override is a normal declared agent, and the fallback is exactly what
// happens to it.
func HasBuiltinTemplate(key string) bool {
	if key == ExecAgentKey {
		return true
	}
	_, ok := builtinTemplates[key]
	return ok
}

// claudeStreamJSONResume is claude's batch resume for an agent with output_format: ndjson.
var claudeStreamJSONResume = []string{"--resume", "{{session_id}}", "-p", "--output-format", "stream-json", "--verbose", "{{prompt}}"}

// builtinSessionDefaults holds the实测内置 session 配置（session-capture §6.4），
// 按 agent 名兜底。仅当某 agent 的对应 session 字段未显式配置时才填充（显式配置覆盖
// 内置）。claude 用注入模式（gofer 生成 uuid → --session-id），codex 用捕获模式
// （默认输出头部 `session id:`），resume 是整条 argv 模板（{{session_id}}/{{prompt}}）。
// G031：仅含通用 agent（claude/codex）默认，不含任何业务相关信息。
var builtinSessionDefaults = map[string]config.AgentConfig{
	"claude": {
		AddDirArgs:               []string{"--add-dir", "{{dir}}:ro"},
		SessionInject:            []string{"--session-id", "{{session_id}}"},
		ExitKeys:                 []string{"/exit", "enter"},
		SessionResume:            []string{"--resume", "{{session_id}}", "-p", "{{prompt}}"},
		SessionResumeInteractive: []string{"--resume", "{{session_id}}"}, // 交互:进 TUI，无 -p
		// 捕获是注入的兜底（claude 的 id 由 session_inject 给出，TUI argv 同样注入），
		// 认的是 TUI 退出横幅最后两行 `Resume this session with:` /
		// `claude --resume <uuid>`（PTY-01 真机 2026-09-22 采样，job 20260922-163846-31abe0ab）。
		SessionCapture: `(?i)claude --resume ([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})`,
		// E35: claude injects a resident system prompt via --append-system-prompt
		// (kept its own argv element so a multi-word prompt is never re-tokenised).
		SystemInject: []string{"--append-system-prompt", "{{system_prompt}}"},
		// `job run --from-session <id>`: resume the source session as a fork, so the
		// new job gets its own session (the injected --session-id) with the source's
		// context, and the source stays untouched.
		FromSessionArgs: []string{"--resume", "{{from_session}}", "--fork-session"},
	},
	"codex": {
		ExitKeys:            []string{"/exit", "enter"},
		SessionStoreGlob:    "{{home}}/.codex/sessions/*/*/*/rollout-*.jsonl",
		SessionStoreIDRegex: `([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})`,
		// 批处理(exec/ndjson)头部 `session id: <uuid>`，加交互 TUI 退出时打印的
		// `codex resume <uuid>`（PTY-01 §四：TUI 的 id 只在退出横幅里出现，且夹在
		// ANSI 里 → 由 relay 的去 ANSI 观察者/pty.txt 兜底）。每个分支各占一个捕获组，
		// 一次匹配只有命中的那个非空——CaptureSessionIDBytes 取第一个非空组，所以两种
		// 形态各写一个分支即可。
		SessionCapture:           `(?i)(?:session id:|codex resume)\s*([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})`,
		SessionResume:            []string{"exec", "resume", "{{session_id}}", "{{prompt}}"},
		SessionResumeInteractive: []string{"resume", "{{session_id}}"}, // ⚠️ 实测确认 codex 交互 resume 命令
		// E35 (实测定稿 2026-06-29, codex-cli 0.142): codex has NO --append-system-prompt
		// argv flag; the per-invocation steering channel is `-c developer_instructions=<p>`
		// (a config override — `instructions` works too; verified recognised via
		// --strict-config). Behaviourally confirmed: codex honours the injected prompt (a
		// marker token forced by it appears in the reply; a no-inject control does not), and
		// the value is robust — codex parses the `-c` value as TOML and falls back to a raw
		// literal, so quotes / `=` / `[...]` / real newlines in a role prompt all survive.
		// Render keeps `developer_instructions={{system_prompt}}` ONE argv element (no shell
		// re-tokenise). `developer_instructions` (the developer message) is the right layer
		// for role/persona steering and only fires when a role/system_prompt is set, so plain
		// codex jobs are unaffected. `codex exec resume <sid>` restores it natively (like
		// claude), so ResumeJob does NOT re-inject (see resume.go).
		SystemInject: []string{"-c", "developer_instructions={{system_prompt}}"},
	},
	"omp": {
		ExitKeys:            []string{"/exit", "enter"},
		SessionStoreGlob:    "{{home}}/.omp/agent/sessions/*/*.jsonl",
		SessionStoreIDRegex: `([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})`,
		// --mode json 下 omp 打 `"type":"session"` 行；**交互 TUI（纯文本）不打**，它的
		// id 只在退出横幅里出现：`Resume this session with omp --resume <uuid>`（PTY-01
		// 真机 2026-09-22 采样，job 20260922-164858-a7256a59）。两个分支各一个捕获组，
		// 只有命中的那个非空——由 CaptureSessionIDBytes 取第一个非空组。
		SessionCapture:           `"type"\s*:\s*"session".*"id"\s*:\s*"([0-9a-f-]+)"|omp --resume ([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})`,
		SessionResume:            []string{"--resume", "{{session_id}}", "-p", "{{prompt}}"},
		SessionResumeInteractive: []string{"--resume", "{{session_id}}"},
	},
	"jcode": {
		// Host measurement 2026-10-02: exiting the TUI printed
		// `Session <name> - to resume: jcode --resume <id>`. The id shape is
		// intentionally the same bounded token class as the generic fallback.
		SessionCapture:           `(?i)jcode --resume ([A-Za-z0-9][A-Za-z0-9._-]{7,127})`,
		SessionResume:            []string{"--resume", "{{session_id}}", "-p", "{{prompt}}"},
		SessionResumeInteractive: []string{"--resume", "{{session_id}}"},
	},
	"suga": {
		// suga is inject-first like claude: `suga run` / `suga chat` accept
		// `--session-id <id>` ("create or use this session ID"), so gofer hands the
		// session its own id instead of scraping one out of the output; its ACP
		// server (`suga acp`) shares that store, hence the session family below.
		SessionInject: []string{"--session-id", "{{session_id}}"},
		// The chat REPL exits on the `:quit` command (a Ctrl-D also quits, but the
		// ordered-input path is the tested one) — the TUI equivalent of claude's
		// `/exit`.
		ExitKeys: []string{":quit", "enter"},
		// Chat's exit summary prints `续接：suga chat --resume <id>`; a suga session id
		// is a `[A-Za-z0-9._-]+` token (not necessarily a uuid), so the class matches
		// the generic AGT-04 capture's.
		SessionCapture: `(?i)suga chat --resume ([A-Za-z0-9][A-Za-z0-9._-]{7,127})`,
		// Resume re-states the batch argv (subcommand + the write/stream-json switch),
		// so a resumed job keeps both its write access and its ndjson capture.
		SessionResume:            []string{"run", "--allow-write", "--output-format", "stream-json", "--resume", "{{session_id}}", "--prompt", "{{prompt}}"},
		SessionResumeInteractive: []string{"chat", "--resume", "{{session_id}}"},
		// suga takes the resident system prompt as an argv flag (like claude).
		SystemInject: []string{"--append-system-prompt", "{{system_prompt}}"},
		// `job run --from-session <id>`: start a NEW session that inherits the source's
		// summary, plan and loaded tools (`--from`), leaving the source untouched.
		FromSessionArgs: []string{"--from", "{{from_session}}"},
		// A suga job whose cwd is a NESTED repository (one of the repositories inside the
		// workspace project) gets the project root as a read-only extra directory
		// (`--add-dir <dir>:ro`, gofer: see job.addDirArgs), so the workspace-level rules /
		// tracker / docs stay readable from the inner checkout. Read-only on purpose: the
		// enclosing workspace is context to READ, not a second place to write — and suga's
		// own default for --add-dir is ro anyway.
		AddDirArgs: []string{"--add-dir", "{{dir}}:ro"},
		// The soft budget (suga v0.27+): `suga run` takes --budget-tokens /
		// --budget-cost-usd and every entry point (including `suga acp`, which has no
		// flags for it) reads SUGA_BUDGET_TOKENS / SUGA_BUDGET_COST_USD. The agent winds
		// the turn up itself once spent; gofer's hard max_* limits are a separate layer.
		AgentBudget: &config.AgentBudgetMap{
			TokensArgs: []string{"--budget-tokens", "{{budget_tokens}}"},
			CostArgs:   []string{"--budget-cost-usd", "{{budget_cost_usd}}"},
			TokensEnv:  "SUGA_BUDGET_TOKENS",
			CostEnv:    "SUGA_BUDGET_COST_USD",
		},
	},
	"agy": {
		ExitKeys:                 []string{"/exit", "enter"},
		SessionCapture:           `"conversation_id":"([0-9a-f-]+)"`,
		SessionResume:            []string{"--output-format", "stream-json", "--dangerously-skip-permissions", "--conversation", "{{session_id}}", "-p", "{{prompt}}"},
		SessionResumeInteractive: []string{"--conversation", "{{session_id}}"},
		AddDirArgs:               []string{"--add-dir", "{{dir}}"},
	},
}

// SUP-01 P3 adds the two Windows-side failures an agent CLI dies of without ever
// reaching the provider: a sandbox that could not start and a runner pipe that could
// not be connected. Both are retryable-in-another-process conditions, so they are
// classified (and therefore eligible for continuation/transfer) exactly like the
// provider errors above.
//
// AUTO-05 adds the stall message ("stalled: no output for <N>s", the failure job.execute
// writes after its watchdog kills a silent job). A hang IS a provider-side condition —
// the stream stopped without ending the process — so a fresh process may well finish
// the work. It is matched without an anchor on purpose: transientHit matches against a
// blob of the stderr tail plus the error text, where `^` would only ever see the first
// line (and the stall message normally follows output the job DID print).
//
// gofer-aiuj adds the third class: a provider stream that ended mid-chunk, which fails
// the run with a PARSE error rather than one of the spellings above
// (builtinTransientStreamPattern).
var builtinTransientPatterns = []string{
	`(?i)at capacity|rate limit|overloaded|too many requests|\b429\b|\b503\b|ECONNRESET|connection reset|stream disconnected|temporarily unavailable|windows sandbox failed|connecting runner pipe|stalled: no output`,
	builtinTransientStreamPattern,
}

// builtinTransientStreamPattern matches the STREAMING-INTERRUPTION class (gofer-aiuj):
// the provider stream ends mid-chunk, so the agent dies with a JSON parse error instead
// of a status code. suga reports exactly that — `provider error: parse openai stream
// chunk: unexpected end of JSON input` (job 20261015-225437-26c9c11c) — and the next
// process usually receives a complete stream, so the failure belongs to the same
// auto-continue / transfer family.
//
// The JSON spellings are transient ONLY while a stream is what broke: `unexpected end
// of JSON input` from parsing a config / session / data file, or any other plain JSON
// parse error, is a real failure that re-running the same prompt cannot repair. So both
// alternatives require a stream word within a short distance of the error and in EITHER
// order (`stream chunk: unexpected EOF`, `unexpected EOF while reading the stream`), the
// gap is `[^\n]` so a pairing can never span two lines of the stderr tail, and no
// JSON-SYNTAX spelling (invalid character / cannot unmarshal / …) is included at all.
var builtinTransientStreamPattern = `(?i)\b(?:stream\w*|chunk\w*|sse|ndjson)\b[^\n]{0,64}?(?:unexpected end of JSON input|unexpected end of input|unexpected EOF|EOF)|(?:unexpected end of JSON input|unexpected end of input|unexpected EOF)[^\n]{0,64}?\b(?:stream\w*|chunk\w*)\b`

// builtinNDJSON holds the实测内置 ndjson 配置（bd h-aii-rpky / bd h-aii-525u），按
// agent 名兜底（再退回 command 基名，与 builtinSessionDefaults 同机制）：
//   - keep 是事件白名单：只保留有信息量的事件，丢弃逐 token 增量（omp:
//     message_update/tool_execution_update/message_start/turn_start；claude:
//     stream_event）—— 这些事件占了输出体积的绝大部分。
//   - projector 是该 agent 事件流的投影器（internal/runner/ndjsonfilter）：它把每个事件
//     压成一行紧凑事件写 stderr，并把"最终答复"提取到 stdout（omp 取最后一条 assistant
//     消息、claude 取 result.result）。
//
// 仅在 agent 显式 output_format: ndjson 时生效（applyOutputDefaults），显式 ndjson_keep
// 覆盖内置。session 行由过滤器本身无条件读取（omp 的 session_capture 依赖它），此处仍列出
// 以表达"这是白名单的一部分"。
// G031：仅含通用 agent（omp/claude）默认，不含任何业务相关信息。
var builtinNDJSON = map[string]builtinNDJSONDef{
	"omp": {
		keep: []string{
			"session",
			"tool_execution_start",
			"tool_execution_end",
			"message_end",
			"turn_end",
			"agent_end",
			"advisor_cost_changed",
		},
		projector: ndjsonfilter.ProjectorOMP,
		stdout:    config.NDJSONStdoutAssistantText,
	},
	"claude": {
		keep: []string{
			"system",
			"assistant",
			"user",
			"result",
		},
		projector: ndjsonfilter.ProjectorClaude,
		turns:     ndjsonfilter.TurnsClaude,
	},
	// suga's `--output-format stream-json` stream is its own dialect (all of its
	// event names — session / turn_start / plan / tool_call / tool_result / result —
	// differ from claude's and omp's), so it gets the generic projector plus the two
	// dotted paths its lines place the answer and the usage at. Dropping
	// message_delta (per-token) is the whole point of the whitelist; the usage lines
	// are the running tally the meter reads anyway (it sees every parsed line before
	// this whitelist).
	"suga": {
		keep: []string{
			"session",
			"turn_start",
			"turn_end",
			"plan",
			"tool_call",
			"tool_result",
			"agent_progress",
			"result",
			"error",
			"input_required",
		},
		projector:  ndjsonfilter.ProjectorGeneric,
		stdoutPath: "result",
		usagePath:  "usage",
		turns:      ndjsonfilter.TurnsSuga,
	},
	"agy": {
		projector: ndjsonfilter.ProjectorAgy,
	},
}

// NDJSONProjectorFor resolves the built-in event projector for an agent: by agent
// key first, then by the base name of Command (lower-cased, .exe stripped), the
// same fallback builtinSessionDefaults / the ndjson keep list use. An agent with
// no built-in projector gets the generic one, which projects nothing on its own
// (the whitelist is its only filter).
func NDJSONProjectorFor(key string, a config.AgentConfig) string {
	if def, ok := builtinNDJSONFor(key, a); ok {
		return def.projector
	}
	return ndjsonfilter.ProjectorGeneric
}

// NDJSONTurnsFor resolves the per-turn transcript dialect of an agent (same lookup
// as NDJSONProjectorFor); "" means the agent writes no turns.jsonl.
func NDJSONTurnsFor(key string, a config.AgentConfig) string {
	if def, ok := builtinNDJSONFor(key, a); ok {
		return def.turns
	}
	return ""
}

// applyOutputDefaults fills an agent's ndjson_keep from the built-in list for that
// agent name when the config left it unset AND the agent opted into structured
// capture (output_format: ndjson). An explicit list — including an empty one — wins,
// and a text agent is returned untouched: without output_format: ndjson the built-in
// list is inert.
//
// Lookup is by agent key first, then by the base name of Command (lower-cased, .exe
// stripped), so `my-omp` running `omp` inherits the omp list. The input is a copy, so
// nothing is written back into the loaded config (a later save must not freeze a
// built-in into gofer.yaml).
func applyOutputDefaults(key string, a config.AgentConfig) config.AgentConfig {
	if !a.NDJSONOutput() {
		return a
	}
	def, ok := builtinNDJSONFor(key, a)
	if !ok {
		return a
	}
	if a.NDJSONKeep == nil {
		a.NDJSONKeep = append([]string(nil), def.keep...)
	}
	if a.NDJSONStdout == "" && def.stdout != "" {
		a.NDJSONStdout = def.stdout
	}
	if a.NDJSONStdoutPath == "" {
		a.NDJSONStdoutPath = def.stdoutPath
	}
	if a.NDJSONUsagePath == "" {
		a.NDJSONUsagePath = def.usagePath
	}
	return a
}

// builtinNDJSONDef is one built-in ndjson entry: the event whitelist that gates
// the stream and the projector that compacts it.
type builtinNDJSONDef struct {
	keep      []string
	projector string
	// stdout is the default ndjson_stdout mode when the config leaves it unset:
	// omp wants every assistant text (its "last message" is not always the answer,
	// bd h-aii-lvo9), claude's result.result is authoritative so final_text stays.
	stdout string
	// stdoutPath / usagePath are the dotted JSON paths of the final answer and of the
	// usage object, for a stream the built-in projectors do not know (the
	// `ndjson_stdout_path` / `ndjson_usage_path` config, e.g. suga). Each is filled
	// only when the config left that field unset, exactly like keep / stdout.
	stdoutPath string
	usagePath  string
	// turns names the per-turn transcript dialect (ndjsonfilter.TurnsClaude /
	// TurnsSuga); "" = this agent writes no turns.jsonl.
	turns string
}

// builtinNDJSONFor looks a built-in ndjson config up by agent key, then by the
// base name of the agent's command.
func builtinNDJSONFor(key string, a config.AgentConfig) (builtinNDJSONDef, bool) {
	if def, ok := builtinNDJSON[key]; ok {
		return def, true
	}
	command := strings.ToLower(commandBase(a.Command))
	command = strings.TrimSuffix(command, ".exe")
	def, ok := builtinNDJSON[command]
	return def, ok
}

// applySessionDefaults fills an agent's unset session fields from the built-in
// defaults for that agent name (session-capture §6.4), falling back to the generic
// AGT-04 defaults for any cli-agent the built-in table does not know. Each session
// field is filled INDEPENDENTLY and ONLY when empty, so an explicit config value
// always wins (no overwrite). An exec or acp-agent has no session defaults at all
// and is returned unchanged. The input is a copy (value receiver upstream), so this
// never mutates the loaded config.
func applySessionDefaults(key string, a config.AgentConfig) config.AgentConfig {
	if a.TransientErrorPatterns == nil {
		a.TransientErrorPatterns = builtinTransientPatternsFor(key, a)
	}
	a = applyReadOnlyDefaults(key, a)
	a = applyModelDefaults(key, a)
	a = applyAgentBudgetDefaults(key, a)
	a = applyMCPDefaults(key, a)
	a = applyDeliverDefaults(key, a)
	def, ok := builtinSessionDefaultFor(key, a)
	if !ok {
		return a
	}
	if len(a.SessionInject) == 0 {
		a.SessionInject = def.SessionInject
	}
	if len(a.ExitKeys) == 0 {
		a.ExitKeys = def.ExitKeys
	}
	if a.ExitGraceSec == nil {
		a.ExitGraceSec = def.ExitGraceSec
	}
	if a.SessionStoreGlob == "" {
		a.SessionStoreGlob = def.SessionStoreGlob
	}
	if a.SessionStoreIDRegex == "" {
		a.SessionStoreIDRegex = def.SessionStoreIDRegex
	}
	if a.SessionCapture == "" {
		a.SessionCapture = def.SessionCapture
	}
	if len(a.SessionResume) == 0 {
		a.SessionResume = def.SessionResume
		// A claude whose batch output is stream-json resumes in stream-json too: the
		// resumed job is read with the source agent's ndjson settings (usage, budget).
		if a.NDJSONOutput() && slices.Equal(def.SessionResume, builtinSessionDefaults["claude"].SessionResume) {
			a.SessionResume = append([]string(nil), claudeStreamJSONResume...)
		}
	}
	if len(a.SessionResumeInteractive) == 0 {
		a.SessionResumeInteractive = def.SessionResumeInteractive
	}
	if len(a.SystemInject) == 0 {
		a.SystemInject = def.SystemInject
	}
	if len(a.FromSessionArgs) == 0 && a.Type == TypeCLIAgent {
		a.FromSessionArgs = def.FromSessionArgs
	}
	if len(a.AddDirArgs) == 0 && a.Type == TypeCLIAgent {
		a.AddDirArgs = def.AddDirArgs
	}
	return a
}

// applyReadOnlyDefaults fills an agent's unset read_only_args from the built-in table
// (bd h-aii-0ql3), looking the name up by agent key first and then by the base name of
// Command — the same fallback builtinSessionDefaults uses, so `my-claude` running
// claude inherits claude's sandbox flags. An explicit list always wins, and the argv
// suffix is a cli-agent concept only (an exec agent's argv belongs to the caller; an
// acp-agent's read-only mode is the protocol's).
func applyReadOnlyDefaults(key string, a config.AgentConfig) config.AgentConfig {
	if len(a.ReadOnlyArgs) > 0 || a.Type == TypeExec || a.Type == TypeACPAgent {
		return a
	}
	if args := config.BuiltinReadOnlyArgs(key); args != nil {
		a.ReadOnlyArgs = args
		return a
	}
	a.ReadOnlyArgs = config.BuiltinReadOnlyArgs(strings.TrimSuffix(strings.ToLower(commandBase(a.Command)), ".exe"))
	return a
}

// applyModelDefaults fills an agent's unset model_args from the built-in table
// (N1 §B), by agent key first and then the base name of Command, exactly like
// applyReadOnlyDefaults. Explicit values win; exec / acp-agent get none.
func applyModelDefaults(key string, a config.AgentConfig) config.AgentConfig {
	if len(a.ModelArgs) > 0 || a.Type == TypeExec || a.Type == TypeACPAgent {
		return a
	}
	if args := config.BuiltinModelArgs(key); args != nil {
		a.ModelArgs = args
		return a
	}
	a.ModelArgs = config.BuiltinModelArgs(strings.TrimSuffix(strings.ToLower(commandBase(a.Command)), ".exe"))
	return a
}

// applyAgentBudgetDefaults fills an unset agent_budget from the built-in table, by agent
// key first and then the base name of Command (so a suga ACP entry gets suga's env
// mapping too). An explicit mapping always wins; exec agents get none.
func applyAgentBudgetDefaults(key string, a config.AgentConfig) config.AgentConfig {
	if a.AgentBudget != nil || (a.Type != TypeCLIAgent && a.Type != TypeACPAgent) {
		return a
	}
	def, ok := builtinSessionDefaults[key]
	if !ok {
		def, ok = builtinSessionDefaults[strings.TrimSuffix(strings.ToLower(commandBase(a.Command)), ".exe")]
	}
	if ok && def.AgentBudget != nil {
		m := *def.AgentBudget
		a.AgentBudget = &m
	}
	return a
}

// applyMCPDefaults fills an unset mcp_format (and, for that format, unset mcp_args)
// from the built-in table, by agent key first and then the base name of Command, like
// applyModelDefaults (MCP-06). An operator's explicit mcp_format is kept; its mcp_args
// are only filled when they are empty and the format matches the built-in one.
func applyMCPDefaults(key string, a config.AgentConfig) config.AgentConfig {
	if a.Type == TypeExec || a.Type == TypeACPAgent {
		return a
	}
	format, args := config.BuiltinMCP(key)
	if format == "" {
		format, args = config.BuiltinMCP(strings.TrimSuffix(strings.ToLower(commandBase(a.Command)), ".exe"))
	}
	if format == "" {
		return a
	}
	if a.MCPFormat == "" {
		a.MCPFormat = format
	}
	if a.MCPFormat == format && len(a.MCPArgs) == 0 {
		a.MCPArgs = args
	}
	return a
}

// applyDeliverDefaults fills an agent's unset deliver_command / deliver_image_args /
// deliver_stdin / deliver_offline_match from the built-in table, by agent key first and then the base
// name of Command, like applyModelDefaults. Each is filled only when unset, but only
// while the operator declared no delivery setup at all: an explicit
// deliver_command / deliver_stdin is used as written (no mixing a custom command with
// the built-in match, and no flipping how the text travels).
func applyDeliverDefaults(key string, a config.AgentConfig) config.AgentConfig {
	if len(a.DeliverCommand) > 0 || a.DeliverStdin || a.Type == TypeExec || a.Type == TypeACPAgent {
		return a
	}
	cmd, imageArgs, stdin, match := config.BuiltinDeliver(key)
	if cmd == nil {
		cmd, imageArgs, stdin, match = config.BuiltinDeliver(strings.TrimSuffix(strings.ToLower(commandBase(a.Command)), ".exe"))
	}
	if cmd == nil {
		return a
	}
	a.DeliverCommand = cmd
	a.DeliverImageArgs = imageArgs
	a.DeliverStdin = stdin
	if a.DeliverOfflineMatch == "" {
		a.DeliverOfflineMatch = match
	}
	return a
}

// builtinTransientAgents names the agents whose provider failures gofer has measured:
// they carry the built-in transient patterns with no configuration at all.
//
// gofer-aiuj added suga, and with it suga-acp: an ACP front-end of the same CLI resolves
// to the same name through its Command (`suga acp` / `omp acp`), so the command-base
// fallback below covers both spellings of those two agents. The npm-launched adapters
// (claude-acp / codex-acp, Command `npx`) resolve to no built-in name and stay without
// built-in patterns, exactly as before.
var builtinTransientAgents = map[string]bool{
	"claude": true,
	"codex":  true,
	"omp":    true,
	"suga":   true,
}

// builtinTransientPatternsFor resolves the built-in transient patterns for an agent: by
// agent key first, then by the base name of its Command (so a renamed wrapper around a
// measured CLI inherits them). An agent whose name is in neither place gets none, and
// the caller then classifies its failures without the transient machinery.
func builtinTransientPatternsFor(key string, a config.AgentConfig) []string {
	name := key
	if _, ok := builtinSessionDefaults[name]; !ok {
		name = strings.TrimSuffix(strings.ToLower(commandBase(a.Command)), ".exe")
	}
	if !builtinTransientAgents[name] {
		return nil
	}
	return append([]string(nil), builtinTransientPatterns...)
}

// builtinSessionDefaultFor resolves an agent's session defaults: first its entry in
// the built-in table (by key), then — for an INTERACTIVE agent only — the entry for
// the base name of its Command (so a custom-named interactive wrapper running claude inherits claude's),
// and finally the generic AGT-04 fallback for any cli-agent. An exec agent's argv
// belongs to the caller and an acp-agent's session travels over the protocol, so
// neither gets a fallback (they return false and keep every session field empty).
func builtinSessionDefaultFor(key string, a config.AgentConfig) (config.AgentConfig, bool) {
	if def, ok := builtinSessionDefaults[key]; ok {
		return def, true
	}
	if _, interactive := Modes(a); interactive {
		command := strings.TrimSuffix(strings.ToLower(commandBase(a.Command)), ".exe")
		if def, ok := builtinSessionDefaults[command]; ok {
			return def, true
		}
	}
	if a.Type == TypeExec || a.Type == TypeACPAgent {
		return config.AgentConfig{}, false
	}
	_, interactive := Modes(a)
	return fallbackSessionDefault(interactive), true
}

// fallbackSessionDefault is what an unknown cli-agent is filled with: the generic
// capture regex and the shared resume templates, and NO SessionInject — gofer cannot
// invent an id for a CLI whose `--session-id` semantics it has never seen, so the
// capture path is the only one that applies. The slices are copied per call so a
// caller mutating its resolved config cannot corrupt the package-level templates.
//
// The INTERACTIVE template is filled only for an agent that actually has an
// interactive mode. It is what a session takeover runs (sessionInjector.PlanTakeover),
// and an agent with no interactive mode has no terminal session to take over — handing
// it a guessed `--resume` argv would plan a job that cannot work, where today the
// takeover correctly reports that there is nothing to run.
func fallbackSessionDefault(interactive bool) config.AgentConfig {
	def := config.AgentConfig{
		SessionCapture: FallbackSessionCapture,
		SessionResume:  append([]string(nil), FallbackSessionResume...),
	}
	if interactive {
		def.SessionResumeInteractive = append([]string(nil), FallbackSessionResumeInteractive...)
	}
	return def
}

func commandBase(command string) string {
	command = strings.TrimSpace(command)
	if i := strings.LastIndexAny(command, `/\`); i >= 0 {
		return command[i+1:]
	}
	return command
}

// Names returns all agent keys (config-declared plus the built-in exec), sorted
// for stable output. The built-in exec is included even if not declared.
func (r *Registry) Names() []string { return agentNames(r.config()) }

// agentNames lists the agent keys of a config snapshot (declared plus built-in
// exec), sorted. Taking the snapshot as an argument lets a caller that must not
// re-load the pointer mid-call (Availability) stay on ONE snapshot.
func agentNames(cfg *config.Config) []string {
	seen := map[string]bool{}
	if cfg != nil {
		for k := range cfg.Agents {
			seen[k] = true
		}
	}
	seen[ExecAgentKey] = true

	names := make([]string, 0, len(seen))
	for k := range seen {
		names = append(names, k)
	}
	sort.Strings(names)
	return names
}

// List returns every agent keyed by name (config-declared plus built-in exec).
func (r *Registry) List() map[string]config.AgentConfig {
	out := map[string]config.AgentConfig{}
	for _, name := range r.Names() {
		a, _ := r.Get(name)
		out[name] = a
	}
	return out
}

// Availability returns the availability of EVERY agent in the registry WITHOUT
// spawning a child process per call: it serves the results of the ONE detect pass
// that already ran for the current config (core.Build / core.ReloadWith →
// agent.Resolve → NewRegistryWith/ReloadWith).
//
// This is the read path GET /v1/agents and the MCP ListAgents tool sit on. Both used
// to run a live probe per agent PER REQUEST — ListAgents especially, which an agent
// calls over and over, and whose cost scales with the agent count that P2's template
// injection is about to grow.
//
// Freshness: the cache turns over with the config snapshot, so a CLI installed after
// the process started shows up on the next reload (SIGHUP / `gofer worker reload`),
// which re-runs the detect pass. It does NOT self-refresh on a timer — availability
// is a display/report fact, never an admission gate.
//
// Two invariants keep this cache from EVER producing a false negative (an installed
// agent reported as missing — which is how an agent silently vanishes from a caps
// view):
//   - A COLD cache (registry built outside core: the core-less CLI paths, tests) is
//     probed live once and memoized — never read as "everything unavailable".
//   - An exec-type agent is available by construction (no external CLI to find), so it
//     is answered from lookPathProbe regardless of what the cache holds — a hermetic
//     Detector (NoopDetector) must not be able to report the BUILT-IN exec agent gone.
//
// The returned map is a fresh copy; callers may keep or mutate it freely.
func (r *Registry) Availability() map[string]DetectResult {
	s := r.snap.Load()
	if s == nil {
		return map[string]DetectResult{}
	}
	if s.avail == nil {
		s = r.warm(s)
	}

	names := agentNames(s.cfg)
	out := make(map[string]DetectResult, len(names))
	for _, name := range names {
		ac, ok := ResolveAgent(s.cfg, name)
		if !ok {
			continue
		}
		if ac.Type == TypeExec {
			// Built-in, no CLI to look for: decided by the same rule every live probe
			// path shares (lookPathProbe), never by the cache. Costs no syscall.
			out[name] = lookPathProbe(ac)
			continue
		}
		out[name] = s.avail[name] // a key the detect pass never reported is unavailable
	}
	return out
}

// warm probes a COLD snapshot once and memoizes the result into the registry, so a
// registry assembled without a detect pass (NewRegistry) still answers Availability
// from a cache after the first call instead of re-probing forever.
//
// It runs ONE batch detect (parallel, bounded by detectBudget), not a serial probe per
// agent. The memoization is a CompareAndSwap: a Reload that lands mid-probe wins the
// pointer and this stale result is dropped, while this call still returns the snapshot
// it actually probed (never a torn mix).
func (r *Registry) warm(cold *registrySnapshot) *registrySnapshot {
	names := agentNames(cold.cfg)
	candidates := make(map[string]config.AgentConfig, len(names))
	for _, name := range names {
		if ac, ok := ResolveAgent(cold.cfg, name); ok {
			candidates[name] = ac
		}
	}
	avail := DefaultDetector().Detect(candidates)
	if avail == nil {
		avail = map[string]DetectResult{}
	}
	warmed := &registrySnapshot{cfg: cold.cfg, avail: avail}
	r.snap.CompareAndSwap(cold, warmed)
	return warmed
}
