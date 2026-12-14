package httpapi

import (
	"net/http"
	"sort"
	"time"

	"github.com/gookit/rux/v2"

	"github.com/inhere/gofer/internal/config"
)

type configView struct {
	Server   serverConfigView   `json:"server"`
	Storage  storageConfigView  `json:"storage"`
	Projects []projectView      `json:"projects"`
	Agents   []configAgentView  `json:"agents"`
	Runners  []configRunnerView `json:"runners"`
	Roles    []configRoleView   `json:"roles"`
	// Store is the configuration source of this server (config-into-db T8): "file" or
	// "store" plus the store id in store mode. See config_store_view.go.
	Store storeView `json:"store"`
	// EntrySources maps an entry path to where its effective value came from
	// ("file" / "db" / "shadowed"). Omitted in file mode, where the file owns
	// everything.
	EntrySources map[string]string `json:"entry_sources,omitempty"`
	// PendingRestart lists the entries whose stored value differs from the value the
	// process runs with and takes effect at the next restart (store mode; omitted when
	// there are none): the console shows them as "applies after restart".
	PendingRestart []string `json:"pending_restart,omitempty"`
	// RestartEntries lists the entries a write STAGES — read at process start (store mode;
	// omitted in file mode, where such an entry is not writable). The console marks their
	// edit controls as "takes effect after a restart" before anything is written.
	RestartEntries []string `json:"restart_entries,omitempty"`
	// Leader is the top-level leader-round block, absent when the config has none.
	Leader   *leaderView        `json:"leader,omitempty"`
	Schedule scheduleConfigView `json:"schedule"`
	// ServerPolicy / AgentPolicy publish the field policy table (WEB-04③ V1.1) keyed
	// by the FIELD NAME a write body carries. The console builds its edit forms from
	// them, so an input it offers is one the write endpoint accepts — the table is
	// consumed here and enforced there, never re-stated in the frontend.
	ServerPolicy map[string]fieldPolicyView `json:"server_policy"`
	AgentPolicy  map[string]fieldPolicyView `json:"agent_policy"`
	// Sources maps each top-level section to the file holding it (relative to the
	// main config file) when the config is split with include; absent otherwise.
	Sources map[string]string `json:"sources,omitempty"`
	// Include is the `include:` list itself, so the console can show how the config is
	// split before it shows which section lives where (Sources).
	Include []string `json:"include"`
	// The remaining top-level sections (gofer-4uk5). They are read-only over this API;
	// secrets / proxied URLs are reported as configured-or-not, never echoed.
	Log        logConfigView         `json:"log"`
	Wakeup     wakeupConfigView      `json:"wakeup"`
	Session    sessionConfigView     `json:"session"`
	Work       workConfigView        `json:"work"`
	Steward    stewardConfigView     `json:"steward"`
	Pty        ptyConfigView         `json:"pty"`
	Mail       mailConfigView        `json:"mail"`
	Tools      []toolView            `json:"tools"`
	MCPServers []mcpServerConfigView `json:"mcp_servers"`
	// Memory is the top-level `memory:` block, published for the knobs a CLI reads in a
	// store deployment (the memory.synthesis citation line of `repo prime`).
	Memory    memoryConfigView    `json:"memory"`
	Secrets   []secretConfigView  `json:"secrets"`
	Pricing   []modelPriceView    `json:"pricing"`
	HTTPProxy httpProxyConfigView `json:"http_proxy"`
	// Warnings are load-time notices about retired config sections that are now
	// ignored (see config.Config.LoadWarnings).
	Warnings []string `json:"warnings,omitempty"`
}

// fieldPolicyView is one field's write contract as the console reads it (see
// config.FieldPolicy).
type fieldPolicyView struct {
	Editable        bool `json:"editable"`
	RestartRequired bool `json:"restart_required"`
	SecretRef       bool `json:"secret_ref,omitempty"`
}

type serverConfigView struct {
	Addr            string `json:"addr"`
	PathView        string `json:"path_view"`
	AllowEmptyToken bool   `json:"allow_empty_token"`
	WebEnabled      bool   `json:"web_enabled"`
	TokenSet        bool   `json:"token_set"`
	// Language is server.language exactly as stored (canonical form, "auto" for the
	// automatic choice, empty when unset). It is echoed RAW, not resolved: in a store
	// deployment the CLI resolves it the way config.Language does, which includes the
	// machine's own system language for auto/unset (config-into-db T7b).
	Language     string              `json:"language"`
	Governance   governanceView      `json:"governance"`
	Callers      []callerConfigView  `json:"callers"`
	Workers      []workerConfigView  `json:"workers"`
	RunnerProbe  runnerProbeView     `json:"runner_probe"`
	Notification *notificationView   `json:"notification,omitempty"`
	Inbox        *config.InboxConfig `json:"inbox,omitempty"`
	Metrics      metricsConfigView   `json:"metrics"`
	// The edited-by-console knobs (WEB-04③ V1.1). Pointer fields are emitted as null
	// when unset, which is a DIFFERENT decision from 0 (inherit vs off) and is exactly
	// what the edit form has to send back.
	MaxJobTimeoutSec    int                 `json:"max_job_timeout_sec"`
	AutoResumeMax       *int                `json:"auto_resume_max"`
	StallTimeoutSec     *int                `json:"stall_timeout_sec"`
	JobRecoverWindowSec *int                `json:"job_recover_window_sec"`
	Retry               *config.RetryPolicy `json:"retry,omitempty"`
	// Skills is the deployment-wide default skill binding list (JOB-10 §一.3). It is
	// editable, so the console needs the value to prefill the input it writes back —
	// and the clear-on-omit rule means an absent field would read as "no bindings".
	Skills []string `json:"skills"`
	// ReadDirAllow is server.read_dir_allow (gofer-x4h1): editable, and the console's
	// server form writes it back on every save, so it must be published or a save would
	// replace the configured allow list with an empty one.
	ReadDirAllow []string `json:"read_dir_allow"`
	// MCP is the server-wide registry MCP binding list (MCP-06).
	MCP []string `json:"mcp"`
	// Rules / RulesMaxBytes are the deployment-wide MANDATORY rule list and its total
	// cap (JOB-06① §一.2). Both are editable and read where they are used (per
	// dispatch / per submit), so the console needs the values to prefill the inputs it
	// writes back — and, the clear-on-omit rule being what it is, an absent field would
	// read as "no rules" and then erase them.
	Rules         []string `json:"rules"`
	RulesMaxBytes int      `json:"rules_max_bytes"`
	// CommentTrigger is the @-mention dispatch throttle (MCP-05 阶段 A). Both members
	// are pointers on the wire for the same reason they are pointers in the config:
	// null = the built-in default, 0 = that gate is off.
	CommentTrigger commentTriggerView `json:"comment_trigger"`
	// DirLock / AgentHealth are hot-editable (S2, 2026-09-23) and read per use, so the
	// console needs the raw values to prefill the inputs it writes back. Null means
	// "unset": for dir_lock the documented default is ON, for agent_health the
	// defaults are 1h/3/1 — neither is the same decision as an explicit zero block.
	DirLock     *bool                  `json:"dir_lock"`
	AgentHealth *serverAgentHealthView `json:"agent_health,omitempty"`
	// DirLockMaxWaitSec is how long a job may queue for the same-directory lock
	// (JOB-11, F12), in seconds. Hot-editable and read per submit, so the console needs
	// the raw value; null means "unset" (→ 3600), which is not the same decision as an
	// explicit 0 (no cap).
	DirLockMaxWaitSec         *int  `json:"dir_lock_max_wait_sec"`
	DirLockAllowUnboundedWait *bool `json:"dir_lock_allow_unbounded_wait"`
	// SkillLimits is the skill import size guard (JOB-10 §一.2). Editable as a whole
	// block, so the console needs the values to prefill the inputs it writes back.
	SkillLimits skillLimitsView `json:"skill_limits"`
	// JobEnvDenyList is the SEC-01 extra env denylist (server.job_env_denylist).
	// Editable, so the console reads it to prefill the input it writes back; it is the
	// keys ADDED to the built-in credential triple, never the triple itself (that is
	// not a knob a config file can turn off).
	JobEnvDenyList []string `json:"job_env_denylist"`
	// Tunnel is the TUN-03 hub-side tunnel visibility block. Editable as a whole block,
	// so the console needs the raw value to prefill the input it writes back (0 = the
	// 90s default, which is NOT the same decision as an explicit zero-length TTL).
	Tunnel serverTunnelView `json:"tunnel"`
	// EventHooks is READ-ONLY by decision (AUTO-04): hooks run commands on the server
	// host, so they can only be changed in the config file and the write API refuses
	// them. Env values never appear here (keys only).
	EventHooks []eventHookView `json:"event_hooks"`
	// DecisionHooks (AUTO-04b) are read-only for the same reason.
	DecisionHooks []decisionHookView `json:"decision_hooks"`
	// The blocks the console could not see before gofer-4uk5. All read-only over this API.
	WebDir                string                     `json:"web_dir,omitempty"`
	WebBaseURL            string                     `json:"web_base_url,omitempty"`
	TLS                   *tlsConfigView             `json:"tls,omitempty"`
	Update                updateConfigView           `json:"update"`
	WorkerEnrollment      workerEnrollmentConfigView `json:"worker_enrollment"`
	Push                  pushConfigView             `json:"push"`
	SessionMessaging      sessionMessagingView       `json:"session_messaging"`
	PolicyRepush          *policyRepushView          `json:"policy_repush,omitempty"`
	AgentFallback         agentFallbackView          `json:"agent_fallback"`
	Xfer                  xferConfigView             `json:"xfer"`
	Attachments           attachmentsConfigView      `json:"attachments"`
	WorkerQueueMaxWaitSec *int                       `json:"worker_queue_max_wait_sec"`
	Hold                  holdConfigView             `json:"hold"`
}

// serverTunnelView is the server.tunnel block as the console edits it (TUN-03). Zero
// means tunnel.DefaultForwarderTTL (90s) rather than "expire immediately", so the
// value is echoed raw.
type serverTunnelView struct {
	ForwarderTTLSec int `json:"forwarder_ttl_sec"`
}

// skillLimitsView is the server.skill_limits block as the console edits it. Zero
// means "the store's documented default" (2MiB per file / 10MiB total) rather than
// "no files", so the values are echoed raw.
type skillLimitsView struct {
	MaxFileBytes  int64 `json:"max_file_bytes"`
	MaxTotalBytes int64 `json:"max_total_bytes"`
}

// serverAgentHealthView is the server.agent_health block as the console edits it
// (SUP-01 P3). It is not agentHealthView: that one is one AGENT's classified health,
// this one is the window/threshold policy every classification is computed from.
type serverAgentHealthView struct {
	WindowSec      int `json:"window_sec"`
	DegradedAfter  int `json:"degraded_after"`
	RecoverAfterOK int `json:"recover_after_ok"`
}

// commentTriggerView is the server.comment_trigger block as the console edits it.
type commentTriggerView struct {
	MinIntervalSec *int `json:"min_interval_sec"`
	MaxPerScope    *int `json:"max_per_scope"`
}

type governanceView struct {
	DefaultCallerMaxConcurrent int      `json:"default_caller_max_concurrent"`
	DefaultRateLimit           float64  `json:"default_rate_limit"`
	DefaultRateBurst           int      `json:"default_rate_burst"`
	RequireAnswerCapability    bool     `json:"require_answer_capability"`
	RequireAdminCapability     bool     `json:"require_admin_capability"`
	RequireAttachCapability    bool     `json:"require_attach_capability"`
	RequireTunnelCapability    bool     `json:"require_tunnel_capability"`
	AttachOrigins              []string `json:"attach_origins"`
}

type callerConfigView struct {
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
	// Source says where the caller is declared: "file" (omitted, the configuration file —
	// the operator's own entry) or "db" (a caller stored in the database, created from the
	// console). The console uses it to tell an entry it may not edit in the file apart.
	Source string `json:"source,omitempty"`
	// Disabled marks a stored caller that is switched off: it authenticates nothing and every
	// permission resolution of it is empty.
	Disabled          bool    `json:"disabled,omitempty"`
	TokenSet          bool    `json:"token_set"`
	TokenHint         string  `json:"token_hint,omitempty"`
	CanAnswer         bool    `json:"can_answer"`
	CanAdmin          bool    `json:"can_admin"`
	CanAttach         bool    `json:"can_attach"`
	CanTunnel         bool    `json:"can_tunnel"`
	MaxConcurrentJobs int     `json:"max_concurrent_jobs,omitempty"`
	RateLimit         float64 `json:"rate_limit,omitempty"`
	RateBurst         int     `json:"rate_burst,omitempty"`
	// Ceiling is this caller's scope ceiling (上限), rendered exactly as GET /v1/auth/whoami
	// renders the caller's own (`authCeilingView`): the effective switches and the three lists.
	// Omitted for a caller without one, so the console can tell "no ceiling" from "an empty one".
	Ceiling *authCeilingView `json:"ceiling,omitempty"`
}

type workerConfigView struct {
	ID       string   `json:"id"`
	TokenSet bool     `json:"token_set"`
	Labels   []string `json:"labels"`
}

type runnerProbeView struct {
	IntervalSeconds int `json:"interval_seconds"`
	TimeoutSeconds  int `json:"timeout_seconds"`
}

type metricsConfigView struct {
	Enabled  bool `json:"enabled"`
	TokenSet bool `json:"token_set"`
}

type notificationView struct {
	Webhooks     []webhookView `json:"webhooks"`
	MaxTextRunes int           `json:"max_text_runes"`
	AllowHosts   []string      `json:"allow_hosts"`
	AllowHTTP    bool          `json:"allow_http"`
	MaxAttempts  int           `json:"max_attempts"`
	IntervalSec  int           `json:"interval_sec"`
	// Enabled is the master pause switch (S4). It is emitted as a plain bool (the
	// console edits it as a checkbox) while the WRITE side keeps it optional: an
	// omitted `enabled` in a patch leaves the configured value alone.
	Enabled              bool `json:"enabled"`
	SessionReplyDelaySec int  `json:"session_reply_delay_sec"`
	// ReminderAfterMin is the 「等我」 re-reminder delay in minutes, already resolved to
	// config.DefaultReminderAfterMin when the file sets none (0 = no reminder, which is
	// a meaning of its own and therefore never the same as "unset"). ReminderAfterMinDefault
	// says the value came from that default, so the console can label it instead of
	// presenting it as an operator choice.
	ReminderAfterMin        int  `json:"reminder_after_min"`
	ReminderAfterMinDefault bool `json:"reminder_after_min_default"`
	// Desktop is the server-host desktop channel (server.notification.desktop). Absent
	// when the block is not configured.
	Desktop *desktopNotifyView `json:"desktop,omitempty"`
}

type webhookView struct {
	URL string `json:"url"`
	// URLRedacted is the same URL with its credential parts masked (userinfo, query values
	// — see redactConfigURL), which is what the console LISTS. `url` stays raw because a
	// config write replaces the list with the URLs it is sent; a read-only caller that only
	// shows the target reads this one (gofer-x9mb).
	URLRedacted  string `json:"url_redacted"`
	MaxTextRunes int    `json:"max_text_runes"`
	Kind         string `json:"kind"`
	// Keyword is the bot's 自定义关键词 setting (gofer-map1) — not a secret, so it IS
	// echoed (the console has to show what it will prefix).
	Keyword string   `json:"keyword"`
	Events  []string `json:"events"`
	// Projects restricts the target to those project keys (empty = all).
	Projects []string `json:"projects"`
	// Enabled pauses this target without deleting it (S4).
	Enabled bool `json:"enabled"`
	// SecretSet reports whether a secret_env NAME is configured. The NAME itself is
	// deliberately never echoed (SR403 precedent: no read path in this API exposes an
	// env name), which is why a patch that omits secret_env INHERITS the current name
	// — see patchNotification.
	SecretSet bool `json:"secret_set"`
}

// eventHookView is one event hook as the console shows it: everything but the env
// VALUES (they may hold secrets). timeout_sec / max_attempts are effective values.
type eventHookView struct {
	Name        string   `json:"name"`
	Command     []string `json:"command"`
	Events      []string `json:"events"`
	Projects    []string `json:"projects"`
	Dir         string   `json:"dir"`
	EnvKeys     []string `json:"env_keys"`
	TimeoutSec  int      `json:"timeout_sec"`
	MaxAttempts int      `json:"max_attempts"`
	Enabled     bool     `json:"enabled"`
}

func buildEventHookViews(hooks []config.EventHookConfig) []eventHookView {
	out := make([]eventHookView, 0, len(hooks))
	for _, h := range hooks {
		out = append(out, eventHookView{
			Name:        h.Name,
			Command:     nonNil(h.Command),
			Events:      nonNil(h.Events),
			Projects:    nonNil(h.Projects),
			Dir:         h.Dir,
			EnvKeys:     h.EnvKeys(),
			TimeoutSec:  int(h.EffectiveTimeout() / time.Second),
			MaxAttempts: h.EffectiveMaxAttempts(),
			Enabled:     h.IsEnabled(),
		})
	}
	return out
}

type decisionHookView struct {
	Name            string   `json:"name"`
	Points          []string `json:"points"`
	Command         []string `json:"command"`
	Projects        []string `json:"projects"`
	Dir             string   `json:"dir"`
	EnvKeys         []string `json:"env_keys"`
	TimeoutSec      int      `json:"timeout_sec"`
	OnError         string   `json:"on_error"`
	IncludeInternal bool     `json:"include_internal"`
	Enabled         bool     `json:"enabled"`
}

func buildDecisionHookViews(hooks []config.DecisionHookConfig) []decisionHookView {
	out := make([]decisionHookView, 0, len(hooks))
	for _, h := range hooks {
		out = append(out, decisionHookView{
			Name:            h.Name,
			Points:          nonNil(h.Points),
			Command:         nonNil(h.Command),
			Projects:        nonNil(h.Projects),
			Dir:             h.Dir,
			EnvKeys:         h.EnvKeys(),
			TimeoutSec:      int(h.EffectiveTimeout() / time.Second),
			OnError:         h.EffectiveOnError(),
			IncludeInternal: h.IncludeInternal,
			Enabled:         h.IsEnabled(),
		})
	}
	return out
}

type storageConfigView struct {
	DefaultExchangeSubdir   string        `json:"default_exchange_subdir"`
	DefaultResultSubdir     string        `json:"default_result_subdir"`
	Root                    string        `json:"root"`
	DBPath                  string        `json:"db_path"`
	Retention               retentionView `json:"retention"`
	Cast                    castView      `json:"cast"`
	MailRetentionDays       int           `json:"mail_retention_days"`
	AttachmentRetentionDays int           `json:"attachment_retention_days"`
}

// castView is the redacted cast recording config: it exposes whether recording
// and encryption are on and the retention TTL, but NEVER the key env name/value
// (SR403; D-P3-5 governance view does not echo the key).
type castView struct {
	Enabled           bool `json:"enabled"`
	RetentionTTLHours int  `json:"retention_ttl_hours"`
	EncryptionEnabled bool `json:"encryption_enabled"`
}

type retentionView struct {
	MaxAgeDays         int `json:"max_age_days"`
	MaxCount           int `json:"max_count"`
	IntervalMinutes    int `json:"prune_interval_minutes"`
	WorkflowMaxAgeDays int `json:"workflow_max_age_days"`
}

type configAgentView struct {
	Key                 string           `json:"key"`
	Type                string           `json:"type"`
	Interactive         bool             `json:"interactive"`
	Command             string           `json:"command,omitempty"`
	Args                []string         `json:"args"`
	GlobalArgs          []string         `json:"global_args"`
	EnvKeys             []string         `json:"env_keys"`
	AllowRawCmd         bool             `json:"allow_raw_cmd"`
	Detect              detectConfigView `json:"detect"`
	SessionInject       []string         `json:"session_inject"`
	ExitKeys            []string         `json:"exit_keys"`
	ExitGraceSec        *int             `json:"exit_grace_sec"`
	SessionStoreGlob    string           `json:"session_store_glob"`
	SessionStoreIDRegex string           `json:"session_store_id_regex"`
	SessionCapture      string           `json:"session_capture,omitempty"`
	SessionResume       []string         `json:"session_resume"`
	SystemInject        []string         `json:"system_inject"`
	McpServerName       string           `json:"mcp_server_name,omitempty"`
	// The rest of the editable field set (WEB-04③ V1.1), so the console's edit form can
	// prefill every input it is allowed to send. InteractiveArgs is deliberately NOT
	// omitempty and NOT nonNil()-ed: JSON `null` = batch-only, `[]` = interactive with
	// no extra argv (AGT-02), and the form must reproduce that distinction exactly.
	InteractiveArgs          []string            `json:"interactive_args"`
	ReadOnlyArgs             []string            `json:"read_only_args"`
	SessionResumeInteractive []string            `json:"session_resume_interactive"`
	TransientErrorPatterns   []string            `json:"transient_error_patterns"`
	FallbackAgents           []string            `json:"fallback_agents"`
	MaxConcurrent            int                 `json:"max_concurrent"`
	StallTimeoutSec          *int                `json:"stall_timeout_sec"`
	Retry                    *config.RetryPolicy `json:"retry,omitempty"`
	OutputFormat             string              `json:"output_format"`
	NDJSONKeep               []string            `json:"ndjson_keep"`
	NDJSONRaw                bool                `json:"ndjson_raw"`
	NDJSONEventsTo           string              `json:"ndjson_events_to"`
	NDJSONStdout             string              `json:"ndjson_stdout"`
	NDJSONStdoutPath         string              `json:"ndjson_stdout_path"`
	NDJSONUsagePath          string              `json:"ndjson_usage_path"`
	TranscriptDialect        string              `json:"transcript_dialect"`
	InjectProcess            []string            `json:"inject_process"`
	SessionFamily            string              `json:"session_family"`
	DeliverCommand           []string            `json:"deliver_command"`
	DeliverImageArgs         []string            `json:"deliver_image_args"`
	DeliverStdin             bool                `json:"deliver_stdin"`
	DeliverOfflineMatch      string              `json:"deliver_offline_match"`
	NDJSONFields             map[string][]string `json:"ndjson_fields"`
	ACP                      *acpConfigView      `json:"acp,omitempty"`
	Injected                 bool                `json:"injected,omitempty"`
	Extends                  string              `json:"extends,omitempty"`
	Overrides                []string            `json:"overrides,omitempty"`
	// Skills are this agent's own bindings (JOB-10 §一.3), like the server's list:
	// editable, so the view carries it for the console's form to prefill.
	Skills []string `json:"skills"`
	// MCP / MCPFormat are the agent's registry MCP bindings and injection format
	// (MCP-06); shown, not edited over this API.
	MCP       []string `json:"mcp"`
	MCPFormat string   `json:"mcp_format,omitempty"`
	MCPArgs   []string `json:"mcp_args"`
	// Rules are this agent's own MANDATORY bindings (JOB-06① §一.2), the same
	// editable-and-prefilled contract as skills above (the agent write REPLACES the
	// editable set, so a view that omitted the list would erase it on the next save).
	Rules []string `json:"rules"`
	// CanSubmit / SubmitAgents are the SEC-01 submit gate (design §一.3). Editable,
	// and the agent write REPLACES the editable set — a body that omits a field clears
	// it — so a view that did not carry them would let the console's next unrelated
	// save silently revoke a submit grant (the JOB-10 `skills` incident, verbatim).
	CanSubmit    bool     `json:"can_submit"`
	SubmitAgents []string `json:"submit_agents"`
}

// acpConfigView is the acp-agent sub-block as the console edits it. It carries the
// protocol settings a web form has any business changing (modes / permission_policy)
// plus the switches whose default the operator may want to flip (F14's
// claude_settings_env) — never anything secret (there is nothing secret in it; the
// settings file's VALUES are never read into a view, let alone echoed).
type acpConfigView struct {
	Modes            map[string]string `json:"modes,omitempty"`
	PermissionPolicy string            `json:"permission_policy,omitempty"`
	// ClaudeSettingsEnv is a *bool on purpose: the form has to tell "unset" (a
	// hand-written agent inherits nothing) from "explicitly on/off".
	ClaudeSettingsEnv *bool `json:"claude_settings_env,omitempty"`
}

type detectConfigView struct {
	Command string   `json:"command,omitempty"`
	Args    []string `json:"args"`
}

type configRunnerView struct {
	Key      string `json:"key"`
	Type     string `json:"type"`
	BaseURL  string `json:"base_url,omitempty"`
	TokenSet bool   `json:"token_set"`
	WorkerID string `json:"worker_id,omitempty"`
}

type configRoleView struct {
	Key          string   `json:"key"`
	Agent        string   `json:"agent"`
	SystemPrompt string   `json:"system_prompt,omitempty"`
	Project      string   `json:"project,omitempty"`
	Tags         []string `json:"tags"`
	EnvKeys      []string `json:"env_keys"`
	// CanSubmit / SubmitAgents are the role-level half of the SEC-01 submit gate
	// (config-into-db T8: the console edits a role, so it needs the values it writes back).
	CanSubmit    bool     `json:"can_submit"`
	SubmitAgents []string `json:"submit_agents"`
}

// leaderView is the top-level `leader` block (LEAD-02: so an operator can tell from
// GET /v1/config whether leader rounds are even on). The numbers are the RESOLVED
// values (the accessors' defaults applied), i.e. what is in effect, while `agent` and
// `scopes` are as configured.
type leaderView struct {
	Enabled           bool     `json:"enabled"`
	Agent             string   `json:"agent,omitempty"`
	Scopes            []string `json:"scopes"`
	MaxRoundsPerScope int      `json:"max_rounds_per_scope"`
	WakeDelaySec      int      `json:"wake_delay_sec"`
	OnMemberDone      bool     `json:"on_member_done"`
	// WakeOn is the RESOLVED mode (`all` when unset) — gofer-wxz1.
	WakeOn string `json:"wake_on"`
}

type scheduleConfigView struct {
	SweepIntervalSec int `json:"sweep_interval_sec"`
	MissGraceSec     int `json:"miss_grace_sec"`
}

// handleGetConfig returns the managed configuration as a redacted read-only view.
func (s *Server) handleGetConfig(c *rux.Context) {
	var cfg *config.Config
	if s.projects != nil {
		cfg = s.projects.Config()
	}
	view := buildConfigView(cfg)
	view.PendingRestart = cfg.PendingRestart()
	c.JSON(http.StatusOK, view)
}

func buildConfigView(cfg *config.Config) configView {
	policies := func() (map[string]fieldPolicyView, map[string]fieldPolicyView) {
		return policyViews("server"), policyViews("agents")
	}
	if cfg == nil {
		sp, ap := policies()
		return configView{
			Projects:     []projectView{},
			Agents:       []configAgentView{},
			Runners:      []configRunnerView{},
			Roles:        []configRoleView{},
			Include:      []string{},
			Tools:        []toolView{},
			MCPServers:   []mcpServerConfigView{},
			Secrets:      []secretConfigView{},
			Pricing:      []modelPriceView{},
			ServerPolicy: sp,
			AgentPolicy:  ap,
		}
	}
	sp, ap := policies()
	return configView{
		Server:         buildServerConfigView(cfg.Server),
		Storage:        buildStorageConfigView(cfg.Storage),
		Projects:       buildProjectViews(cfg),
		Agents:         buildAgentViews(cfg.Agents, cfg.InjectedAgents()),
		Runners:        buildRunnerViews(cfg.Runners),
		Roles:          buildRoleViews(cfg.Roles),
		Store:          buildStoreView(cfg),
		EntrySources:   buildEntrySources(cfg),
		RestartEntries: buildRestartEntries(cfg),
		Leader:         buildLeaderView(cfg.Leader),
		Warnings:       cfg.LoadWarnings(),
		ServerPolicy:   sp,
		AgentPolicy:    ap,
		Sources:        cfg.SectionSources(),
		Include:        nonNil(cfg.Include),
		Log:            buildLogConfigView(cfg.Log),
		Wakeup:         buildWakeupConfigView(cfg.Wakeup),
		Session:        buildSessionConfigView(cfg.Session),
		Work:           buildWorkConfigView(cfg.Work),
		Steward:        buildStewardConfigView(cfg.Steward),
		Pty:            ptyConfigView{TranscriptMaxBytes: cfg.Pty.TranscriptMaxBytes},
		Mail:           buildMailConfigView(cfg.Mail),
		Tools:          buildToolViews(cfg.Tools),
		MCPServers:     buildMCPServerConfigViews(cfg.MCPServers),
		Memory:         buildMemoryConfigView(cfg.Memory),
		Secrets:        buildSecretConfigViews(cfg.Secrets),
		Pricing:        buildModelPriceViews(cfg.Pricing),
		HTTPProxy:      buildHTTPProxyConfigView(cfg.HTTPProxy),
		Schedule: scheduleConfigView{
			SweepIntervalSec: cfg.Schedule.SweepIntervalSec,
			MissGraceSec:     cfg.Schedule.MissGraceSec,
		},
	}
}

// policyViews renders one section's field policies for the console, keyed by the
// field name a write body carries (see the configView comment).
func policyViews(section string) map[string]fieldPolicyView {
	policies := config.SectionPolicies(section)
	out := make(map[string]fieldPolicyView, len(policies))
	for name, fp := range policies {
		out[name] = fieldPolicyView{Editable: fp.Editable, RestartRequired: fp.RestartRequired, SecretRef: fp.SecretRef}
	}
	return out
}

func buildServerConfigView(sc config.ServerConfig) serverConfigView {
	return serverConfigView{
		Addr:            sc.Addr,
		PathView:        sc.PathView,
		AllowEmptyToken: sc.AllowEmptyToken,
		WebEnabled:      sc.IsWebEnabled(),
		TokenSet:        sc.Token != "" || sc.TokenEnv != "",
		Language:        sc.Language,
		Governance: governanceView{
			DefaultCallerMaxConcurrent: sc.Governance.DefaultCallerMaxConcurrent,
			DefaultRateLimit:           sc.Governance.DefaultRateLimit,
			DefaultRateBurst:           sc.Governance.DefaultRateBurst,
			RequireAnswerCapability:    sc.Governance.RequireAnswerCapability,
			RequireAdminCapability:     sc.Governance.RequireAdminCapability,
			RequireAttachCapability:    sc.Governance.RequireAttachCapability,
			RequireTunnelCapability:    sc.Governance.RequireTunnelCapability,
			AttachOrigins:              nonNil(sc.Governance.AttachOrigins),
		},
		Callers: buildCallerViews(sc.Callers),
		Workers: buildWorkerViews(sc.Workers),
		RunnerProbe: runnerProbeView{
			IntervalSeconds: sc.RunnerProbe.IntervalSeconds,
			TimeoutSeconds:  sc.RunnerProbe.TimeoutSeconds,
		},
		Notification:  buildNotificationView(sc.Notification),
		Inbox:         sc.Inbox,
		EventHooks:    buildEventHookViews(sc.EventHooks),
		DecisionHooks: buildDecisionHookViews(sc.DecisionHooks),
		Metrics: metricsConfigView{
			Enabled:  sc.Metrics.IsEnabled(),
			TokenSet: sc.Metrics.Token != "",
		},
		MaxJobTimeoutSec:    sc.MaxJobTimeoutSec,
		AutoResumeMax:       sc.AutoResumeMax,
		StallTimeoutSec:     sc.StallTimeoutSec,
		JobRecoverWindowSec: sc.JobRecoverWindowSec,
		Retry:               sc.Retry,
		Skills:              nonNil(sc.Skills),
		ReadDirAllow:        nonNil(sc.ReadDirAllow),
		MCP:                 nonNil(sc.MCP),
		Rules:               nonNil(sc.Rules),
		RulesMaxBytes:       sc.RulesMaxBytes,
		// MCP-05: the @-mention throttle, editable — so the console needs the values to
		// prefill the inputs it writes back (nil = "unset", which is NOT 0 = "off").
		CommentTrigger: commentTriggerView{
			MinIntervalSec: sc.CommentTrigger.MinIntervalSec,
			MaxPerScope:    sc.CommentTrigger.MaxPerScope,
		},
		DirLock:                   sc.DirLock,
		DirLockMaxWaitSec:         sc.DirLockMaxWaitSec,
		DirLockAllowUnboundedWait: sc.DirLockAllowUnboundedWait,
		AgentHealth:               buildAgentHealthView(sc.AgentHealth),
		SkillLimits: skillLimitsView{
			MaxFileBytes:  sc.SkillLimits.MaxFileBytes,
			MaxTotalBytes: sc.SkillLimits.MaxTotalBytes,
		},
		JobEnvDenyList:        nonNil(sc.JobEnvDenyList),
		Tunnel:                serverTunnelView{ForwarderTTLSec: sc.Tunnel.ForwarderTTLSec},
		WebDir:                sc.WebDir,
		WebBaseURL:            sc.WebBaseURL,
		TLS:                   buildTLSConfigView(sc.TLS),
		Update:                buildUpdateConfigView(sc.Update),
		WorkerEnrollment:      buildWorkerEnrollmentView(sc.WorkerEnrollment),
		Push:                  pushConfigView{VAPIDSubject: sc.Push.VAPIDSubject},
		SessionMessaging:      buildSessionMessagingView(sc.SessionMessaging),
		PolicyRepush:          buildPolicyRepushView(sc.PolicyRepush),
		AgentFallback:         buildAgentFallbackView(sc.AgentFallback),
		Xfer:                  buildXferConfigView(sc.Xfer),
		Attachments:           buildAttachmentsConfigView(sc.Attachments),
		WorkerQueueMaxWaitSec: sc.WorkerQueueMaxWaitSec,
		Hold:                  buildHoldConfigView(sc.Hold),
	}
}

// buildAgentHealthView renders the agent-health block (nil = the block is unset and
// the defaults apply, which must stay distinguishable from a zeroed block).
func buildAgentHealthView(h *config.AgentHealthConfig) *serverAgentHealthView {
	if h == nil {
		return nil
	}
	return &serverAgentHealthView{
		WindowSec:      h.WindowSec,
		DegradedAfter:  h.DegradedAfter,
		RecoverAfterOK: h.RecoverAfterOK,
	}
}

func buildCallerViews(in []config.CallerConfig) []callerConfigView {
	out := make([]callerConfigView, 0, len(in))
	for _, cc := range in {
		v := callerConfigView{
			ID:     cc.ID,
			Name:   cc.Name,
			Source: callerSourceOf(cc),
			// A stored caller has no plaintext token, only its hash: it still HAS a credential.
			TokenSet:          cc.Token != "" || cc.TokenEnv != "" || cc.TokenHash != "",
			TokenHint:         cc.TokenHint,
			Disabled:          cc.Disabled,
			CanAnswer:         cc.CanAnswer,
			CanAdmin:          cc.CanAdmin,
			CanAttach:         cc.CanAttach,
			CanTunnel:         cc.CanTunnel,
			MaxConcurrentJobs: cc.MaxConcurrentJobs,
			RateLimit:         cc.RateLimit,
			RateBurst:         cc.RateBurst,
			Ceiling:           authCeilingViewOf(cc.Ceiling),
		}
		out = append(out, v)
	}
	return out
}

// callerSourceOf is the view's `source`: "db" for a caller stored in the database, empty
// for a caller declared in the configuration file (the wire keeps the file case absent, as
// it always was).
func callerSourceOf(cc config.CallerConfig) string {
	if cc.IsStoredCaller() {
		return config.CallerSourceDB
	}
	return ""
}

func buildWorkerViews(in map[string]config.WorkerAuthConfig) []workerConfigView {
	keys := sortedMapKeys(in)
	out := make([]workerConfigView, 0, len(keys))
	for _, k := range keys {
		wc := in[k]
		out = append(out, workerConfigView{
			ID:       k,
			TokenSet: wc.Token != "" || wc.TokenEnv != "" || wc.TokenHash != "",
			Labels:   nonNil(wc.Labels),
		})
	}
	return out
}

func buildNotificationView(n *config.NotificationConfig) *notificationView {
	if n == nil {
		return nil
	}
	out := &notificationView{
		Webhooks:             make([]webhookView, 0, len(n.Webhooks)),
		MaxTextRunes:         n.EffectiveMaxTextRunes(),
		AllowHosts:           nonNil(n.AllowHosts),
		AllowHTTP:            n.AllowHTTP,
		MaxAttempts:          n.MaxAttempts,
		IntervalSec:          n.IntervalSec,
		Enabled:              n.IsEnabled(),
		SessionReplyDelaySec: n.EffectiveSessionReplyDelaySec(),
		// B2B: the value the server acts on, plus whether it is merely the default.
		ReminderAfterMin:        n.EffectiveReminderAfterMin(),
		ReminderAfterMinDefault: n.ReminderAfterMin == nil,
	}
	if n.Desktop != nil {
		dn := buildDesktopNotifyView(n.Desktop)
		out.Desktop = &dn
	}
	for _, wh := range n.Webhooks {
		out.Webhooks = append(out.Webhooks, webhookView{
			URL:          wh.URL,
			URLRedacted:  redactConfigURL(wh.URL),
			MaxTextRunes: wh.MaxTextRunes,
			Kind:         wh.Kind,
			Keyword:      wh.Keyword,
			Events:       nonNil(wh.Events),
			Projects:     nonNil(wh.Projects),
			Enabled:      wh.IsEnabled(),
			SecretSet:    wh.SecretEnv != "",
		})
	}
	return out
}

func buildStorageConfigView(sc config.StorageConfig) storageConfigView {
	return storageConfigView{
		DefaultExchangeSubdir: sc.DefaultExchangeSubdir,
		DefaultResultSubdir:   sc.DefaultResultSubdir,
		Root:                  sc.Root,
		DBPath:                sc.DBPath,
		Retention: retentionView{
			MaxAgeDays:         sc.Retention.MaxAgeDays,
			MaxCount:           sc.Retention.MaxCount,
			IntervalMinutes:    sc.Retention.IntervalMinutes,
			WorkflowMaxAgeDays: sc.Retention.WorkflowMaxAgeDays,
		},
		MailRetentionDays:       sc.MailRetentionDays,
		AttachmentRetentionDays: sc.AttachmentRetentionDays,
		Cast: castView{
			Enabled:           sc.Cast.Enabled,
			RetentionTTLHours: sc.Cast.RetentionTTLHours,
			EncryptionEnabled: sc.Cast.Encryption.Enabled,
		},
	}
}

func buildProjectViews(cfg *config.Config) []projectView {
	projects := cfg.Projects
	injected := cfg.InjectedProjects()
	keys := sortedMapKeys(projects)
	out := make([]projectView, 0, len(keys))
	for _, k := range keys {
		v := projectViewOf(k, projects[k])
		v.Injected = injected[k]
		// The RESOLVED storage subdirs, i.e. exactly what `config show <key>` prints from
		// a config file: a project entry usually names neither, so the store-mode CLI has
		// no way to derive them from the entry alone.
		v.ExchangeSubdir = cfg.ResolvedExchangeSubdir(projects[k])
		v.ResultSubdir = cfg.ResolvedResultSubdir(projects[k])
		out = append(out, v)
	}
	return out
}

func buildAgentViews(agents map[string]config.AgentConfig, injected map[string]bool) []configAgentView {
	keys := sortedMapKeys(agents)
	out := make([]configAgentView, 0, len(keys))
	for _, k := range keys {
		ac := agents[k]
		var acp *acpConfigView
		if ac.ACP != nil {
			acp = &acpConfigView{
				Modes:             ac.ACP.Modes,
				PermissionPolicy:  ac.ACP.PermissionPolicy,
				ClaudeSettingsEnv: ac.ACP.ClaudeSettingsEnv,
			}
		}
		out = append(out, configAgentView{
			Key:                 k,
			Type:                ac.Type,
			Interactive:         ac.Interactive,
			Command:             ac.Command,
			Args:                nonNil(ac.Args),
			GlobalArgs:          nonNil(ac.GlobalArgs),
			EnvKeys:             sortedMapKeys(ac.Env),
			AllowRawCmd:         ac.AllowRawCmd,
			Detect:              detectConfigView{Command: ac.Detect.Command, Args: nonNil(ac.Detect.Args)},
			SessionInject:       nonNil(ac.SessionInject),
			ExitKeys:            nonNil(ac.ExitKeys),
			ExitGraceSec:        ac.ExitGraceSec,
			SessionStoreGlob:    ac.SessionStoreGlob,
			SessionStoreIDRegex: ac.SessionStoreIDRegex,
			SessionCapture:      ac.SessionCapture,
			SessionResume:       nonNil(ac.SessionResume),
			SystemInject:        nonNil(ac.SystemInject),
			McpServerName:       ac.McpServerName,

			// nil stays null: it is what says "batch-only" (see the struct comment).
			InteractiveArgs:          ac.InteractiveArgs,
			ReadOnlyArgs:             nonNil(ac.ReadOnlyArgs),
			SessionResumeInteractive: nonNil(ac.SessionResumeInteractive),
			TransientErrorPatterns:   nonNil(ac.TransientErrorPatterns),
			FallbackAgents:           nonNil(ac.FallbackAgents),
			MaxConcurrent:            ac.MaxConcurrent,
			StallTimeoutSec:          ac.StallTimeoutSec,
			Retry:                    ac.Retry,
			OutputFormat:             ac.OutputFormat,
			NDJSONKeep:               nonNil(ac.NDJSONKeep),
			NDJSONRaw:                ac.NDJSONRaw,
			NDJSONEventsTo:           ac.NDJSONEventsTo,
			NDJSONStdout:             ac.NDJSONStdout,
			NDJSONStdoutPath:         ac.NDJSONStdoutPath,
			NDJSONUsagePath:          ac.NDJSONUsagePath,
			TranscriptDialect:        ac.TranscriptDialect,
			InjectProcess:            nonNil(ac.InjectProcess),
			SessionFamily:            ac.SessionFamily,
			DeliverCommand:           nonNil(ac.DeliverCommand),
			DeliverImageArgs:         nonNil(ac.DeliverImageArgs),
			DeliverStdin:             ac.DeliverStdin,
			DeliverOfflineMatch:      ac.DeliverOfflineMatch,
			NDJSONFields:             ac.NDJSONFields,
			ACP:                      acp,
			Injected:                 injected[k],
			Extends:                  ac.Extends,
			Overrides:                ac.DeclaredKeys(),
			Skills:                   nonNil(ac.Skills),
			MCP:                      nonNil(ac.MCP),
			MCPFormat:                ac.MCPFormat,
			MCPArgs:                  nonNil(ac.MCPArgs),
			Rules:                    nonNil(ac.Rules),
			CanSubmit:                ac.CanSubmit,
			SubmitAgents:             nonNil(ac.SubmitAgents),
		})
	}
	return out
}

func buildRunnerViews(runners map[string]config.RunnerConfig) []configRunnerView {
	keys := sortedMapKeys(runners)
	out := make([]configRunnerView, 0, len(keys))
	for _, k := range keys {
		rc := runners[k]
		out = append(out, configRunnerView{
			Key:      k,
			Type:     rc.Type,
			BaseURL:  rc.BaseURL,
			TokenSet: rc.TokenEnv != "",
			WorkerID: rc.WorkerID,
		})
	}
	return out
}

func buildRoleViews(roles map[string]config.RoleConfig) []configRoleView {
	keys := sortedMapKeys(roles)
	out := make([]configRoleView, 0, len(keys))
	for _, k := range keys {
		rc := roles[k]
		out = append(out, configRoleView{
			Key:          k,
			Agent:        rc.Agent,
			SystemPrompt: rc.SystemPrompt,
			Project:      rc.Project,
			Tags:         nonNil(rc.Tags),
			EnvKeys:      sortedMapKeys(rc.Env),
			CanSubmit:    rc.CanSubmit,
			SubmitAgents: nonNil(rc.SubmitAgents),
		})
	}
	return out
}

func buildLeaderView(lc *config.LeaderConfig) *leaderView {
	if lc == nil {
		return nil
	}
	scopes := lc.Scopes
	if len(scopes) == 0 {
		scopes = []string{config.LeaderPlanScope} // the default the accessor applies
	}
	return &leaderView{
		Enabled:           lc.Enabled,
		Agent:             lc.Agent,
		Scopes:            scopes,
		MaxRoundsPerScope: lc.MaxRounds(),
		WakeDelaySec:      int(lc.WakeDelay().Seconds()),
		OnMemberDone:      lc.MemberDoneWakes(),
		WakeOn:            lc.WakeOnMode(),
	}
}

func sortedMapKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
