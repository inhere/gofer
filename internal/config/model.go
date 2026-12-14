// Package config defines the gofer configuration model and the
// loader/writer that resolve, decode, default and persist it. See plan §6.1.
package config

import (
	"fmt"
	"math"
	"net"
	"reflect"
	"slices"
	"strings"
	"time"

	yaml "github.com/goccy/go-yaml"
	"github.com/inhere/gofer/internal/acp"
	"github.com/inhere/gofer/internal/mcptools"
	"github.com/inhere/gofer/internal/tunnel"
)

// Default values used during config loading. See plan §6.1.
const (
	DefaultAddr           = "0.0.0.0:8765"
	DefaultExchangeSubdir = "tmp"
	// DefaultResultSubdir is the default result base relative to the project root.
	// It is intentionally not joined below the exchange directory: exchange files remain
	// in tmp, while durable job output lives under the project-managed .gofer directory.
	DefaultResultSubdir = ".gofer/jobs"
	legacyResultSubdir  = "gofer"
)

// Config is the top-level gofer configuration. Unknown top-level
// keys present in the source file are preserved on write (see writer.go).
type Config struct {
	// Include lists further files (paths relative to this file's directory, globs
	// allowed) that each hold whole top-level sections, e.g. `config.d/*.yaml` with
	// agents and projects split out (gofer-arsj). Main file only; a section lives in
	// exactly one file. See LoadIncludes.
	Include  []string                 `yaml:"include,omitempty"`
	Server   ServerConfig             `yaml:"server,omitempty"`
	Log      LogConfig                `yaml:"log,omitempty"`
	Storage  StorageConfig            `yaml:"storage,omitempty"`
	Projects map[string]ProjectConfig `yaml:"projects,omitempty"`
	Agents   map[string]AgentConfig   `yaml:"agents,omitempty"`
	Runners  map[string]RunnerConfig  `yaml:"runners,omitempty"`
	// Roles are named E35 role presets (reviewer/bugfix/…): a base agent + a
	// resident system_prompt + optional default project/tags. `job run --role` /
	// `gofer_run_job(role=)` resolve a role to fill those request fields (design
	// §8.5). Rules/context-file mounting is E11 territory, out of scope here.
	Roles map[string]RoleConfig `yaml:"roles,omitempty"`
	// Leader is the MCP-05 阶段 B "leader round" (design §二.B): when enabled, a member
	// job of a plan reaching a FINISHED state wakes a LEADER job that reads the report
	// and decides the next step. Nil (or enabled:false) is the default and means the
	// whole feature is off — no wake rows, no leader jobs, nothing recorded. It used to
	// live under `supervisor.leader`; that old location is no longer read.
	Leader *LeaderConfig `yaml:"leader,omitempty"`
	// Schedule tunes the AUTO-02 cron schedule sweeper. All fields are optional;
	// serve applies conservative defaults when unset.
	Schedule ScheduleConfig `yaml:"schedule,omitempty"`
	// Wakeup tunes the JOB-09 wakeups (event subscriptions / timers that resume a
	// finished job). An absent block keeps the documented default (7 days), so the
	// feature is always on and there is no enable switch to get wrong.
	Wakeup WakeupConfig `yaml:"wakeup,omitempty"`
	// Session tunes the terminal session relay (SESS-01): when a stopping agent
	// session is allowed to wait for a web reply without the human flipping its
	// switch. See SessionConfig.
	Session SessionConfig `yaml:"session,omitempty"`
	// Work tunes the work-item overview (W1): the daily digest notification. An absent
	// block keeps the defaults (digest at 09:00, on).
	Work WorkConfig `yaml:"work,omitempty"`
	// Steward tunes the W2b steward: a resident ACP session that only schedules and tidies
	// the work items (design 2026-10-05 §9 / §14.4). Off by default.
	Steward StewardConfig `yaml:"steward,omitempty"`
	// Memory tunes optional daily memory synthesis. It is off by default and has no
	// effect on existing memory, work, or steward behavior when disabled.
	Memory MemoryConfig `yaml:"memory,omitempty"`
	// Pty tunes the WEB-03 pty relay's text transcript (PTY-01 §四). An absent
	// block keeps the documented 4MB tail cap, so the transcript is always on and
	// there is no enable switch to get wrong.
	Pty PtyConfig `yaml:"pty,omitempty"`
	// Mail tunes the gofer 信箱 server deliverer (wake thresholds, tick, deadline, lease).
	// An absent block keeps the design's defaults. See MailConfig.
	Mail MailConfig `yaml:"mail,omitempty"`
	// Guest tunes the guest chat (design 2026-12-09-guest-chat): the on switch, the base URL of
	// the invite links and how long an ended group is kept. See GuestConfig.
	Guest GuestConfig `yaml:"guest,omitempty"`
	// Tools are the external tools installed on THIS machine (CFG-16), declared for
	// the server-local runner only: an agent job this server runs locally gets them
	// listed in its prompt, and /v1/runners shows them on the local row. A worker
	// declares its own in worker.yaml (worker.WorkerConfigToConfig maps them here, so the job
	// service reads cfg.Tools the same way on both). Applied on reload; not part of
	// the project overlay.
	Tools []Tool `yaml:"tools,omitempty"`
	// MCPServers is the MCP server registry (MCP-06): declared once here, bound with
	// server.mcp / agents.<k>.mcp / projects.<k>.mcp / `job run --mcp`, injected per
	// agent type at execution. See mcp.go.
	MCPServers map[string]MCPServerConfig `yaml:"mcp_servers,omitempty"`
	// Secrets is the job secret registry (JOB-06②): name -> where the executing
	// machine reads the value. Values are never stored here; file-only. See secrets.go.
	Secrets map[string]SecretConfig `yaml:"secrets,omitempty"`
	// Pricing is the model price table (USD per million tokens) used to estimate the
	// cost of usage that reports none (gofer-2ldy). Keys are model names or globs.
	Pricing map[string]ModelPrice `yaml:"pricing,omitempty"`
	// HTTPProxy is the server's outbound proxy for selected sites (file-only). See
	// httpproxy.go.
	HTTPProxy HTTPProxyConfig `yaml:"http_proxy,omitempty"`

	// injectedAgents records the Agents keys that were MATERIALIZED AT RUNTIME from
	// the built-in agent templates (agent.Resolve) instead of being authored by the
	// operator. Runtime-only state: unexported, so it is never (de)serialized, and
	// render() strips these keys from Agents before any save.
	//
	// Why this must exist (P2 T0-A): the *Config a Core holds is the SAME pointer the
	// project registry writes back through (project.Registry.save -> config.Save). With
	// no mark, a single "add project" from the web console would freeze every detected
	// template into the operator's config.yaml — promoting it to an explicitly declared
	// agent, which by the iron rule is never detect-gated again. The config would then
	// keep claiming an agent after the CLI is uninstalled, and the whole point of
	// detect-gating the templates would be cancelled by our own write path.
	//
	// Written once by agent.Resolve BEFORE the config is published to any atomic
	// snapshot pointer, and read-only afterwards — so it adds no concurrent write to
	// the shared-snapshot invariant.
	injectedAgents map[string]bool
	// injectedProjects records the Projects keys synthesized at runtime
	// (InjectDefaultProject: the built-in `default`) rather than declared by the
	// operator. Same contract as injectedAgents: runtime-only, stripped before a save,
	// copied by Clone.
	injectedProjects map[string]bool
	// authored is the config before ApplyDefaults. Save compares the current
	// snapshot with its defaulted form so defaults do not become file edits.
	authored *Config
	// Runtime sources are immutable after the snapshot is published. Clone copies
	// their map header so a reload or write transaction cannot mutate an older one.
	projectOverlays map[string]projectOverlayRuntime
	serveOverride   *serveRuntimeOverride
	// sources records which file each top-level section was read from when the
	// config uses `include` (nil = one file). Immutable once loaded; Clone shares it.
	sources *configSources
	// loadWarnings are notices produced while decoding the file(s): retired sections
	// that are ignored. Runtime-only: never serialized, copied by Clone.
	loadWarnings []string
	// callerBlockedOwners holds the ids a caller merge had to block as JOB OWNERS even
	// though no caller entry carries them (a stored caller whose id is also a worker id, so
	// the two identities cannot be told apart — see config.ApplyStoredCallers).
	// Runtime-only; copied by Clone.
	callerBlockedOwners map[string]bool
	// storedCallerWarnings are the load-time notices the DATABASE callers produce (D13):
	// the file callers keep theirs in loadWarnings, and LoadWarnings concatenates the two so
	// every reader sees one list. Recomputed on each merge.
	storedCallerWarnings []string
	// entrySources records, per configuration entry path, where the effective value came
	// from (file / db / shadowed; see entries.go). Runtime-only; Clone copies the map.
	entrySources map[string]EntrySource
	// storeMarkerID is the id written in the `config_store` marker ("" when absent).
	storeMarkerID string
	// storeMerged marks a configuration loaded with the database entries merged over a
	// marked file (LoadMerged): saving it then writes only the entries the FILE owns
	// (fileProjection). Runtime-only; Clone copies it with the struct.
	storeMerged bool
	// pendingRestart lists the restart-class entries whose stored value differs from the
	// running one (restart_entries.go). Runtime-only; Clone copies it.
	pendingRestart []string
}

type serveRuntimeOverride struct {
	webEnabledBefore *bool
	webEnabledAfter  *bool
	webDirBefore     string
	webDirAfter      string
}

// MarkServeRuntimeOverrides records exactly what mergeServeOpts changed. Save
// restores these values only while they still match the runtime application;
// an explicit edit to a different value remains an authored change.
func (c *Config) MarkServeRuntimeOverrides(before ServerConfig) {
	if c == nil {
		return
	}
	c.serveOverride = &serveRuntimeOverride{
		webEnabledBefore: clonePtr(before.WebEnabled),
		webEnabledAfter:  clonePtr(c.Server.WebEnabled),
		webDirBefore:     before.WebDir,
		webDirAfter:      c.Server.WebDir,
	}
}

// LogConfig controls the optional rotating JSONL sink.
type LogConfig struct {
	File       string `yaml:"file,omitempty"`
	Dir        string `yaml:"dir,omitempty"`
	MaxSizeMB  int    `yaml:"max_size_mb,omitempty"`
	MaxAgeDays int    `yaml:"max_age_days,omitempty"`
	MaxBackups int    `yaml:"max_backups,omitempty"`
}

// MarkInjectedAgents records which Agents keys were materialized at runtime from a
// built-in template. A nil/empty set clears the mark. agent.Resolve is the only
// intended caller; it is exported solely because the templates live in another
// package.
func (c *Config) MarkInjectedAgents(keys map[string]bool) {
	if c == nil {
		return
	}
	out := make(map[string]bool, len(keys))
	for k, v := range keys {
		if v {
			out[k] = true
		}
	}
	if len(out) == 0 {
		c.injectedAgents = nil
		return
	}
	c.injectedAgents = out
}

// InjectedAgents returns a copy of the runtime-injected agent keys (nil if none).
// These keys are NOT operator configuration and must never be persisted.
func (c *Config) InjectedAgents() map[string]bool {
	if c == nil || len(c.injectedAgents) == 0 {
		return nil
	}
	out := make(map[string]bool, len(c.injectedAgents))
	for k := range c.injectedAgents {
		out[k] = true
	}
	return out
}

// IsInjectedAgent reports whether key was materialized from a built-in template
// rather than declared by the operator.
func (c *Config) IsInjectedAgent(key string) bool {
	if c == nil {
		return false
	}
	return c.injectedAgents[key]
}

// UnmarkInjectedAgent clears the runtime-injected mark of ONE key, so a definition the
// operator has just written for that key is treated as configuration and survives the
// save (config.writer's withoutInjectedAgents strips every marked key).
//
// It is the "declare it explicitly" half of the template escape hatch: editing
// `claude` from the console must produce a `claude:` block in the file, not a write
// that looks successful and is stripped again. Only the config write API calls it, on
// the CLONE it owns.
func (c *Config) UnmarkInjectedAgent(key string) {
	if c == nil || c.injectedAgents == nil || !c.injectedAgents[key] {
		return
	}
	delete(c.injectedAgents, key)
	if len(c.injectedAgents) == 0 {
		c.injectedAgents = nil
	}
}

// Clone returns a copy safe for the P3 copy-on-write write transaction
// (core.Core.Update / reloadLocked): the struct is shallow-copied, then the
// Projects, Agents and injectedAgents maps are deep-copied ONE level so a
// mutation on the clone never touches a map a concurrent reader still holds.
//
// One-level deep is enough because every P3 runtime mutation is a WHOLE-VALUE
// change: project set/delete (Registry.Add/Remove) replaces or drops a whole
// ProjectConfig, and agent.Resolve deletes/inserts whole AgentConfig entries on
// the Agents map — neither edits a value's inner slice in place. So the value
// structs (and the slices they carry, e.g. AllowedAgents) may stay shared with
// the source; only the map headers must be private to the clone. The Agents map
// MUST be deep-copied for the same reason the Projects map is: reloadLocked runs
// agent.Resolve on the clone, which delete()s the previously-injected keys — on a
// shallow-shared map that would tear a running Submit's snapshot.
//
// Deliberately NOT deep-copied (D-MED-7): Storage, Runners, Roles, Leader,
// Schedule. No P3 runtime write path mutates them, so sharing them with
// the source is safe. Extending the write transaction to any of them REQUIRES
// widening this Clone first — today it makes a structural guarantee for "project
// whole-value add/remove" (plus the agent re-resolve that rides every reload) only,
// not for arbitrary mutation.
//
// The Server block IS deep-copied (one level, same rule) since WEB-04③ V1.1: the
// console can edit it through Core.Update, so its pointers/slices/maps must be
// private to the clone like Projects/Agents are — see cloneServer.
func (c *Config) Clone() *Config {
	if c == nil {
		return nil
	}
	clone := *c
	clone.Server = cloneServer(c.Server)
	clone.Session = c.Session
	clone.Session.AutoRelayIdleSec = clonePtr(c.Session.AutoRelayIdleSec)
	clone.Session.AutoRelayTurnSec = clonePtr(c.Session.AutoRelayTurnSec)
	clone.Session.TakeoverInputDelayMs = clonePtr(c.Session.TakeoverInputDelayMs)
	clone.Session.AutoRelaySkipWhenSupervising = clonePtr(c.Session.AutoRelaySkipWhenSupervising)
	clone.Session.SupervisingWindowSec = clonePtr(c.Session.SupervisingWindowSec)
	clone.Session.ProgressIntervalSec = clonePtr(c.Session.ProgressIntervalSec)
	clone.Session.OfflineAfterSec = clonePtr(c.Session.OfflineAfterSec)
	clone.Session.TakeoverAliveSec = clonePtr(c.Session.TakeoverAliveSec)
	clone.Session.RelayOnWaitSec = clonePtr(c.Session.RelayOnWaitSec)
	clone.Session.RelayAutoWaitSec = clonePtr(c.Session.RelayAutoWaitSec)
	clone.Work = c.Work
	clone.Work.DigestEnabled = clonePtr(c.Work.DigestEnabled)
	clone.Work.SummarizeEnabled = clonePtr(c.Work.SummarizeEnabled)
	clone.Work.AutoHandoff = clonePtr(c.Work.AutoHandoff)
	clone.Work.NeedsMeNotify = clonePtr(c.Work.NeedsMeNotify)
	clone.Work.SummarizerArgs = append([]string(nil), c.Work.SummarizerArgs...)
	clone.Steward = c.Steward
	clone.Memory = c.Memory
	clone.Memory.Synthesis.Projects = slices.Clone(c.Memory.Synthesis.Projects)
	clone.Memory.Synthesis.ModelArgs = slices.Clone(c.Memory.Synthesis.ModelArgs)
	clone.Wakeup = c.Wakeup
	clone.Wakeup.ChildEvents = slices.Clone(c.Wakeup.ChildEvents)
	clone.Tools = slices.Clone(c.Tools)
	if c.Projects != nil {
		p := make(map[string]ProjectConfig, len(c.Projects))
		for k, v := range c.Projects {
			p[k] = v
		}
		clone.Projects = p
	}
	if c.Pricing != nil {
		m := make(map[string]ModelPrice, len(c.Pricing))
		for k, v := range c.Pricing {
			m[k] = v
		}
		clone.Pricing = m
	}
	clone.Secrets = cloneSecrets(c.Secrets)
	if c.MCPServers != nil {
		m := make(map[string]MCPServerConfig, len(c.MCPServers))
		for k, v := range c.MCPServers {
			m[k] = v
		}
		clone.MCPServers = m
	}
	if c.Agents != nil {
		a := make(map[string]AgentConfig, len(c.Agents))
		for k, v := range c.Agents {
			a[k] = v
		}
		clone.Agents = a
	}
	if c.injectedAgents != nil {
		m := make(map[string]bool, len(c.injectedAgents))
		for k, v := range c.injectedAgents {
			m[k] = v
		}
		clone.injectedAgents = m
	}
	if c.injectedProjects != nil {
		m := make(map[string]bool, len(c.injectedProjects))
		for k, v := range c.injectedProjects {
			m[k] = v
		}
		clone.injectedProjects = m
	}
	if c.callerBlockedOwners != nil {
		m := make(map[string]bool, len(c.callerBlockedOwners))
		for k, v := range c.callerBlockedOwners {
			m[k] = v
		}
		clone.callerBlockedOwners = m
	}
	clone.storedCallerWarnings = slices.Clone(c.storedCallerWarnings)
	clone.pendingRestart = slices.Clone(c.pendingRestart)
	if c.entrySources != nil {
		m := make(map[string]EntrySource, len(c.entrySources))
		for k, v := range c.entrySources {
			m[k] = v
		}
		clone.entrySources = m
	}
	if c.projectOverlays != nil {
		m := make(map[string]projectOverlayRuntime, len(c.projectOverlays))
		for key, value := range c.projectOverlays {
			m[key] = value
		}
		clone.projectOverlays = m
	}
	// Every exported section is independent of the source (the hand-written copies above
	// stay: they keep their documented shape, this pass makes the remaining sharing — the
	// runners, roles, leader and schedule blocks and the slices / maps / pointers nested in
	// the agent, project and server entries — private too).
	deepCopyExported(reflect.ValueOf(&clone).Elem(), reflect.ValueOf(c).Elem())
	return &clone
}

// cloneServer copies the Server block one level deep: every pointer, slice and map
// a writer could mutate THROUGH (as opposed to replacing wholesale) gets its own
// allocation, so a mutation on a clone can never be observed by a concurrent reader
// holding the previous generation.
//
// The scalar-only sub-blocks (runner_probe, governance, xfer, skill_limits) need
// nothing beyond the struct copy. Callers must not "optimize" this by dropping the
// pointer copies:
// `next.Server.Retry.MaxAttempts = 3` on a shared pointer would silently edit the
// live config that in-flight Submit calls are reading.
func cloneServer(sc ServerConfig) ServerConfig {
	out := sc
	out.Callers = slices.Clone(sc.Callers)
	out.Triggers = slices.Clone(sc.Triggers)
	for i := range out.Triggers {
		out.Triggers[i] = sc.Triggers[i].Clone()
	}
	// A caller's ceiling is reached THROUGH a pointer, so the struct copy above would
	// leave the clone sharing it with the live generation (see the doc comment on this
	// function): a write to `next.Server.Callers[i].Ceiling.ReadOnly` would edit the
	// limits an in-flight request is being judged against.
	for i, cc := range out.Callers {
		out.Callers[i].Ceiling = cc.Ceiling.clone()
	}
	// Skills is a name list the console edits (policy: editable), same reasoning as
	// Callers: the clone must not share a backing array with the generation an
	// in-flight Submit is reading the skills from.
	out.Skills = slices.Clone(sc.Skills)
	if sc.Workers != nil {
		out.Workers = make(map[string]WorkerAuthConfig, len(sc.Workers))
		for k, w := range sc.Workers {
			w.Labels = slices.Clone(w.Labels)
			out.Workers[k] = w
		}
	}
	out.WebEnabled = clonePtr(sc.WebEnabled)
	if sc.TLS != nil {
		tls := *sc.TLS
		out.TLS = &tls
	}
	out.JobRecoverWindowSec = clonePtr(sc.JobRecoverWindowSec)
	if sc.PolicyRepush != nil {
		p := *sc.PolicyRepush
		out.PolicyRepush = &p
	}
	out.AutoResumeMax = clonePtr(sc.AutoResumeMax)
	out.DirLock = clonePtr(sc.DirLock)
	out.DirLockMaxWaitSec = clonePtr(sc.DirLockMaxWaitSec)
	out.WorkerQueueMaxWaitSec = clonePtr(sc.WorkerQueueMaxWaitSec)
	out.DirLockAllowUnboundedWait = clonePtr(sc.DirLockAllowUnboundedWait)
	out.StallTimeoutSec = clonePtr(sc.StallTimeoutSec)
	out.Metrics.Enabled = clonePtr(sc.Metrics.Enabled)
	out.EventHooks = cloneEventHooks(sc.EventHooks)
	out.DecisionHooks = cloneDecisionHooks(sc.DecisionHooks)
	out.Update.Enabled = clonePtr(sc.Update.Enabled)
	out.WorkerEnrollment = sc.WorkerEnrollment.clone()
	if sc.Inbox != nil {
		i := *sc.Inbox
		i.Enabled = clonePtr(sc.Inbox.Enabled)
		i.Rules = slices.Clone(sc.Inbox.Rules)
		for n := range i.Rules {
			i.Rules[n].Kinds = slices.Clone(i.Rules[n].Kinds)
			i.Rules[n].Events = slices.Clone(i.Rules[n].Events)
			i.Rules[n].Projects = slices.Clone(i.Rules[n].Projects)
		}
		out.Inbox = &i
	}
	if sc.Notification != nil {
		n := *sc.Notification
		n.AllowHosts = slices.Clone(sc.Notification.AllowHosts)
		// The two enable switches are POINTERS (nil = on), so a shallow copy would let a
		// write through one config generation flip the other's — the same aliasing the
		// DirLock/AgentHealth clones above avoid.
		n.Enabled = clonePtr(sc.Notification.Enabled)
		n.SessionReplyDelaySec = clonePtr(sc.Notification.SessionReplyDelaySec)
		n.ReminderAfterMin = clonePtr(sc.Notification.ReminderAfterMin)
		if sc.Notification.Desktop != nil {
			d := *sc.Notification.Desktop
			d.Enabled = clonePtr(sc.Notification.Desktop.Enabled)
			d.MergeSec = clonePtr(sc.Notification.Desktop.MergeSec)
			d.Events = slices.Clone(sc.Notification.Desktop.Events)
			d.Projects = slices.Clone(sc.Notification.Desktop.Projects)
			n.Desktop = &d
		}
		n.Webhooks = make([]WebhookConfig, len(sc.Notification.Webhooks))
		for i, w := range sc.Notification.Webhooks {
			w.Events = slices.Clone(w.Events)
			w.Projects = slices.Clone(w.Projects)
			w.Enabled = clonePtr(w.Enabled)
			n.Webhooks[i] = w
		}
		out.Notification = &n
	}
	if sc.Retry != nil {
		r := *sc.Retry
		r.BackoffSec = slices.Clone(sc.Retry.BackoffSec)
		r.OnExitCodes = slices.Clone(sc.Retry.OnExitCodes)
		out.Retry = &r
	}
	if sc.AgentFallback != nil {
		f := *sc.AgentFallback
		f.OnFailure = clonePtr(sc.AgentFallback.OnFailure)
		out.AgentFallback = &f
	}
	if sc.AgentHealth != nil {
		h := *sc.AgentHealth
		out.AgentHealth = &h
	}
	return out
}

// clonePtr allocates a fresh pointee (nil in, nil out) for cloneServer.
func clonePtr[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

// ScheduleConfig controls the AUTO-02 cron sweeper cadence and missed-run policy.
type ScheduleConfig struct {
	SweepIntervalSec int `yaml:"sweep_interval_sec,omitempty"`
	MissGraceSec     int `yaml:"miss_grace_sec,omitempty"`
}

// WakeupConfig is the top-level `wakeup:` block (JOB-09, design §五.1). Only the
// TTL and the child-receipt event set live here: a wakeup's shape is per-registration,
// and the sweeper rides the existing `schedule:` cadence rather than owning a second
// interval.
type WakeupConfig struct {
	// TTLSec is how long a wakeup stays armed before the sweeper disables it
	// (0/unset => DefaultWakeupTTLSec, 7 days). A wakeup nobody consumed is a leak
	// in the sweeper's query set, so it expires on its own.
	TTLSec int `yaml:"ttl_sec,omitempty"`
	// ChildEvents is which lifecycle events of a child job wake the resident job that
	// submitted it (design 2026-11-03 回执事件; empty => DefaultWakeupChildEvents).
	// job.terminal is always included — it is the receipt floor and the point where an
	// automatic registration retires; ResolveChildEvents adds it back.
	ChildEvents []string `yaml:"child_events,omitempty"`
}

// The event types a child receipt may subscribe to (design 2026-11-03 回执事件). The
// literals repeat internal/job's event names because that package imports this one
// (G022); a test in internal/job pins them to the real constants.
const (
	// WakeupChildEventTerminal is the child job's terminal transition — always armed.
	WakeupChildEventTerminal = "job.terminal"
	// WakeupChildEventNeedsReview is the child delivered but waiting for a human.
	WakeupChildEventNeedsReview = "job.needs_review"
	// WakeupChildEventAwaitingApproval is the child parked on a hold (tool approval /
	// a manual hold); the parent can only relay it to a person.
	WakeupChildEventAwaitingApproval = "job.awaiting_approval"
	// WakeupChildEventInteractionCreated is the child raising a tool approval or a
	// question; the parent can only relay it to a person.
	WakeupChildEventInteractionCreated = "interaction.created"
)

// WakeupChildEvents returns the supported child-receipt event types in
// documentation order (validation errors, CLI help, config docs).
func WakeupChildEvents() []string {
	return []string{
		WakeupChildEventTerminal, WakeupChildEventNeedsReview,
		WakeupChildEventAwaitingApproval, WakeupChildEventInteractionCreated,
	}
}

// DefaultWakeupChildEvents is what a resident job's child receipt subscribes to when
// `wakeup.child_events` is unset: the two outcomes a supervising job must react to,
// and nothing that would spend tokens on every tool approval.
var DefaultWakeupChildEvents = []string{WakeupChildEventTerminal, WakeupChildEventNeedsReview}

// IsWakeupChildEvent reports whether eventType is a supported child-receipt event.
func IsWakeupChildEvent(eventType string) bool {
	for _, e := range WakeupChildEvents() {
		if e == eventType {
			return true
		}
	}
	return false
}

// DefaultWakeupTTLSec is the 7-day wakeup lifetime used when `wakeup.ttl_sec` is
// unset (design §五 决策 6).
const DefaultWakeupTTLSec = 7 * 24 * 3600

// WakeupTTL resolves the configured wakeup lifetime; a non-positive value (absent
// block, or an explicit 0 that validate would reject anyway) yields the default.
func (c *Config) WakeupTTL() time.Duration {
	if c == nil || c.Wakeup.TTLSec <= 0 {
		return DefaultWakeupTTLSec * time.Second
	}
	return time.Duration(c.Wakeup.TTLSec) * time.Second
}

// ResolveChildEvents answers which events a child receipt subscribes to (design
// 2026-11-03 回执事件): override (one submission's `--parent-wake-events`) wins over
// `wakeup.child_events`, which wins over DefaultWakeupChildEvents. An unknown or empty
// entry is refused (the same rule the per-registration event list follows: subscribing
// to a typo would arm a receipt that can never fire), duplicates collapse, and
// job.terminal is always present — it is the receipt floor and the point where an
// automatic registration retires, so a caller cannot turn it off.
func (c *Config) ResolveChildEvents(override []string) ([]string, error) {
	events := override
	if len(events) == 0 && c != nil {
		events = c.Wakeup.ChildEvents
	}
	if len(events) == 0 {
		events = DefaultWakeupChildEvents
	}
	out := []string{WakeupChildEventTerminal}
	seen := map[string]bool{WakeupChildEventTerminal: true}
	for _, e := range events {
		e = strings.TrimSpace(e)
		if e == "" || seen[e] {
			continue
		}
		if !IsWakeupChildEvent(e) {
			return nil, fmt.Errorf("wakeup child event %q is not supported (want one of %s)",
				e, strings.Join(WakeupChildEvents(), "|"))
		}
		seen[e] = true
		out = append(out, e)
	}
	return out, nil
}

// LeaderConfig is the top-level `leader` block (MCP-05 阶段 B, design §二.B). The
// leader is a normal job (usage, timeout, AUTO-03 all apply) that may only act through
// its (whitelisted) MCP tools: comment / move a todo to ready|skipped / arm a wakeup /
// ask a human. It can never accept or reject — 人工验收 stays a human's call.
//
// The zero value is inert: enabled=false. Every other field has a documented default
// resolved by the accessors below (so an operator can write just `enabled: true` +
// `agent:`).
type LeaderConfig struct {
	Enabled bool `yaml:"enabled,omitempty"`
	// Agent is the agent (or role) a leader job runs as. Required when enabled.
	Agent string `yaml:"agent,omitempty"`
	// Scopes lists the comment/plan scopes the leader round runs on. Only "plan" is
	// implemented in this phase; an empty list means ["plan"].
	Scopes []string `yaml:"scopes,omitempty"`
	// OnMemberDone arms the wake on a member job's FINISHED state. It is a POINTER so
	// "unset" can default to true: `enabled: true` alone must wake on reports, and an
	// explicit `on_member_done: false` is what turns the trigger off.
	OnMemberDone *bool `yaml:"on_member_done,omitempty"`
	// WakeOn selects WHICH member endings arm a wake: `all` (the default, absent = all)
	// wakes on every done / failed / needs_review, `exceptions` only on an anomaly (a
	// failed / needs_review member) or on the plan's LAST item (a done member with no
	// unfinished todo left). `on_member_done: false` stays the master off switch and wins
	// over this setting.
	WakeOn string `yaml:"wake_on,omitempty"`
	// WakeDelaySec is the window between a member's terminal state and the leader job
	// starting: the time a human gets to step in (a user comment inside it cancels the
	// round). Unset/<=0 => DefaultLeaderWakeDelaySec (30s).
	WakeDelaySec int `yaml:"wake_delay_sec,omitempty"`
	// MaxRoundsPerScope caps how many leader jobs one plan may start. Reaching it stops
	// the waking and escalates to a human (`plan.leader_exhausted` + a plan decision).
	// Unset/<=0 => DefaultLeaderMaxRounds.
	MaxRoundsPerScope int `yaml:"max_rounds_per_scope,omitempty"`
}

// Leader-round defaults (MCP-05 阶段 B). The delay is the human's window to take over
// a round; the cap is small on purpose — a leader that cannot finish a plan in six
// rounds is not going to finish it in twelve, and every round costs money.
const (
	// DefaultLeaderWakeDelaySec is the wake delay when wake_delay_sec is unset.
	DefaultLeaderWakeDelaySec = 30
	// DefaultLeaderMaxRounds is the per-plan round budget when max_rounds_per_scope is unset.
	DefaultLeaderMaxRounds = 6
)

// leader.wake_on values. `all` is the default and the behaviour before the setting
// existed (every member ending arms a round); `exceptions` leaves the handoff of a
// chain's middle items to the chain itself and wakes the leader only when something
// went wrong or when there is nothing left to advance.
const (
	// LeaderWakeOnAll arms a wake on every member ending (absent = all).
	LeaderWakeOnAll = "all"
	// LeaderWakeOnExceptions arms a wake only on an anomaly (a failed / needs_review
	// member) or on the plan's last unfinished item.
	LeaderWakeOnExceptions = "exceptions"
)

// LeaderPlanScope is the only scope the leader round implements in this phase.
const LeaderPlanScope = "plan"

// LeaderConfig returns the top-level leader block, or nil when it is absent — the
// single nil-safe accessor every reader uses.
func (c *Config) LeaderConfig() *LeaderConfig {
	if c == nil {
		return nil
	}
	return c.Leader
}

// LeaderEnabled reports whether the leader round is switched on.
func (c *Config) LeaderEnabled() bool {
	l := c.LeaderConfig()
	return l != nil && l.Enabled
}

// MemberDoneWakes reports whether a member job's finished state arms a wake (the
// on_member_done trigger; unset means yes).
func (l *LeaderConfig) MemberDoneWakes() bool {
	return l != nil && (l.OnMemberDone == nil || *l.OnMemberDone)
}

// WakeOnMode resolves wake_on (absent => `all`): the value in effect, which is what the
// config view publishes.
func (l *LeaderConfig) WakeOnMode() string {
	if l == nil || l.WakeOn == "" {
		return LeaderWakeOnAll
	}
	return l.WakeOn
}

// WakeOnExceptions reports whether wake_on selects the `exceptions` mode: the leader is
// woken by a failed / needs_review member, or by a done member that closed the plan's
// last unfinished item — never by the middle of a chain.
func (l *LeaderConfig) WakeOnExceptions() bool {
	return l != nil && l.WakeOn == LeaderWakeOnExceptions
}

// WakeDelay resolves wake_delay_sec (<=0/absent => the 30s default).
func (l *LeaderConfig) WakeDelay() time.Duration {
	if l == nil || l.WakeDelaySec <= 0 {
		return DefaultLeaderWakeDelaySec * time.Second
	}
	return time.Duration(l.WakeDelaySec) * time.Second
}

// MaxRounds resolves max_rounds_per_scope (<=0/absent => the 6 default).
func (l *LeaderConfig) MaxRounds() int {
	if l == nil || l.MaxRoundsPerScope <= 0 {
		return DefaultLeaderMaxRounds
	}
	return l.MaxRoundsPerScope
}

// ScopeEnabled reports whether this scope runs leader rounds (an empty scopes list
// means "plan only", the one scope implemented so far).
func (l *LeaderConfig) ScopeEnabled(scope string) bool {
	if l == nil || len(l.Scopes) == 0 {
		return scope == LeaderPlanScope
	}
	for _, s := range l.Scopes {
		if s == scope {
			return true
		}
	}
	return false
}

// RoleConfig is one named role preset (design §8.5). Agent is the base CLI agent
// the role runs on; SystemPrompt is injected via the agent's SystemInject template
// (claude --append-system-prompt). Project/Tags are optional request defaults the
// role fills when the caller leaves them empty.
type RoleConfig struct {
	Agent        string   `yaml:"agent,omitempty"`
	SystemPrompt string   `yaml:"system_prompt,omitempty"`
	Project      string   `yaml:"project,omitempty"`
	Tags         []string `yaml:"tags,omitempty"`
	// Env is an OPTIONAL per-role env preset merged into the job's process env
	// (JobRequest.Env) at submit time, so `--role supervisor` can inject e.g.
	// GOFER_AGENT_ROLE=supervisor into the agent process without a dedicated
	// codex-sup agent (the spawned gofer MCP child inherits it and self-registers
	// role=supervisor, P3). Role.Env fills DEFAULTS — an explicit per-job env value
	// for the same key wins. 勿放 secret：值会随 job.Env 落 request_json（SR403/SR805），
	// secret 应走 agent.env / K8s secret（不落 request_json）。
	Env map[string]string `yaml:"env,omitempty"`
	// CanSubmit / SubmitAgents are the ROLE-level counterparts of the same two
	// AgentConfig fields (SEC-01): a job run under this role may submit work when
	// either its role or its agent opens the gate. They exist because the natural unit
	// for "this role is a supervisor" is the role preset, not the CLI it happens to
	// run on. See AgentConfig.CanSubmit for the exact rule.
	CanSubmit    bool     `yaml:"can_submit,omitempty"`
	SubmitAgents []string `yaml:"submit_agents,omitempty"`
}

// DefaultSubmitAgents is what an unset submit_agents yields: the exec agent, which
// runs the argv the submitter passes and nothing else. A job that may start work
// should be able to start a COMMAND; letting it start an arbitrary agent (with that
// agent's tools and prompts) is a much larger grant and must be written down.
//
// The literal is spelled here rather than via agent.ExecAgentKey because
// internal/agent imports this package, not the other way round (G022).
const DefaultSubmitAgents = "exec"

// EffectiveSubmitAgents returns the agents this definition permits, defaulting to
// [DefaultSubmitAgents] for an empty list. A fresh slice every call — never the
// caller's to mutate.
func EffectiveSubmitAgents(list []string) []string {
	if len(list) == 0 {
		return []string{DefaultSubmitAgents}
	}
	return slices.Clone(list)
}

// InboxRule is one structured server-side rule for the Today inbox projection.
type InboxRule struct {
	ID       string   `yaml:"id" json:"id"`
	Column   string   `yaml:"column" json:"column"`
	Kinds    []string `yaml:"kinds,omitempty" json:"kinds,omitempty"`
	Projects []string `yaml:"projects,omitempty" json:"projects,omitempty"`
	Priority int      `yaml:"priority" json:"priority"`
	// Events are notify event keys; a rule selects the kinds those events announce (see
	// InboxEventKinds) in addition to Kinds. IncludeExec is reserved: cards carry no exec
	// marker to match on, so ValidateInbox rejects it rather than accept a field that
	// would never take effect. It stays in the struct so the rejection can name it.
	Events      []string `yaml:"events,omitempty" json:"events,omitempty"`
	IncludeExec bool     `yaml:"include_exec,omitempty" json:"include_exec,omitempty"`
}

// InboxConfig controls the personal inbox projection. Notification switches do not affect it.
type InboxConfig struct {
	// Enabled is a pointer so "unset" (nil) means on: writing an inbox block with only
	// rules must not silently turn the inbox off. Only an explicit false disables it.
	Enabled *bool       `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	Rules   []InboxRule `yaml:"rules,omitempty" json:"rules,omitempty"`
}

// IsEnabled reports whether the inbox projection is on; a nil config or an unset
// enabled both mean on.
func (c *InboxConfig) IsEnabled() bool {
	return c == nil || c.Enabled == nil || *c.Enabled
}

// DefaultInboxRules returns the shipped two-column policy.
func DefaultInboxRules() []InboxRule {
	return []InboxRule{
		{ID: "action", Column: "action", Kinds: []string{"interaction", "decision", "relay", "acp_reply", "permission", "approval", "work", "plan_blocked", "todo_awaiting_merge", "todo_self_report", "mail_held", "mail_notice", "review", "capture", "suggestion", "merge", "memory",
			// job.failed: a failed / timed-out job nobody has continued yet; the person decides
			// whether to resume or retry it. See the inbox handler's terminal-job classification.
			// job.child_wake_failed: a child job's result can no longer reach the resident parent
			// that submitted it (the parent ended or the receipt expired) — only a person can
			// pick it up now.
			// schedule.paused: a schedule gofer stopped after max_failures consecutive failed runs.
			"job.failed", "job.child_wake_failed", "schedule.paused",
			// schedule.receipt_missing: a patrol schedule reported no submit_result for N runs in a row.
			"schedule.receipt_missing",
			// seat_schedule: a schedule that delivers to a seat fell due while nobody could take the
			// text (vacant seat, offline or ended terminal session); a person has to open the seat.
			"seat_schedule",
			// stage: a stage flow waits for a person (review approval, a gate nobody can judge,
			// a failed verify run).
			"stage",
			// work.mirror_missing: a finished work item cannot close because an issue it links is
			// not in the tracker mirror; the repository has to sync its tracker.
			"work.mirror_missing",
			// team: a team's leader missed its per-turn evaluation three turns in a row.
			"team",
			// thread.limited: an external thread reached its daily dispatch cap with events
			// still pending; a person decides what to do with them.
			// thread.dropped: the scheduler gave up a batch it could not send after repeated
			// failures (trigger removed / disabled, owner revoked).
			"thread.limited", "thread.dropped",
			// plan.watch_due: a paused plan's watch period ended; a person decides to resume,
			// watch longer or end it.
			"plan.watch_due",
			// caller.token_expiring: a stored caller's token expires within 7 days (or has).
			// server.health: a server self-check item (storage / disk / sweep / notification) kept
			// failing past server.health.fail_threshold; only a person can put it right.
			"caller.token_expiring", "server.health"}, Priority: 100},
		{ID: "fyi", Column: "fyi", Kinds: []string{"job.terminal", "work.digest", "activity", "comment", "agent.reply", "lane"}, Priority: 90},
	}
}

// ValidateInbox checks the declarative rule vocabulary and deterministic ordering. Every
// error names the offending server.inbox.rules entry.
func ValidateInbox(in *InboxConfig) error {
	if in == nil {
		return nil
	}
	knownColumns := map[string]bool{"action": true, "fyi": true}
	knownKinds := InboxKinds()
	knownEvents := InboxEvents()
	seen := map[string]bool{}
	for i, r := range in.Rules {
		if strings.TrimSpace(r.ID) == "" {
			return fmt.Errorf("server.inbox.rules[%d]: id must not be empty", i)
		}
		if seen[r.ID] {
			return fmt.Errorf("server.inbox.rules: duplicate id %q", r.ID)
		}
		seen[r.ID] = true
		if !knownColumns[r.Column] {
			return fmt.Errorf("server.inbox.rules[%s]: unknown column %q (want action or fyi)", r.ID, r.Column)
		}
		if r.Priority == 0 {
			return fmt.Errorf("server.inbox.rules[%s]: priority must not be zero", r.ID)
		}
		for _, f := range []struct {
			name string
			vals []string
		}{{"kinds", r.Kinds}, {"events", r.Events}, {"projects", r.Projects}} {
			dup := map[string]bool{}
			for _, v := range f.vals {
				if dup[v] {
					return fmt.Errorf("server.inbox.rules[%s].%s: duplicate entry %q", r.ID, f.name, v)
				}
				dup[v] = true
			}
		}
		for _, k := range r.Kinds {
			if !slices.Contains(knownKinds, k) {
				return fmt.Errorf("server.inbox.rules[%s].kinds: unknown kind %q", r.ID, k)
			}
		}
		for _, e := range r.Events {
			if !slices.Contains(knownEvents, e) {
				return fmt.Errorf("server.inbox.rules[%s].events: unknown or non-inbox event %q (GET /v1/inbox/rules lists the events that reach the inbox)", r.ID, e)
			}
		}
		if r.IncludeExec {
			return fmt.Errorf("server.inbox.rules[%s]: include_exec is not supported yet (use the include_exec query parameter)", r.ID)
		}
	}
	// Two rules of the same priority that put an overlapping kind in different columns have
	// no deterministic winner.
	for i, r := range in.Rules {
		for _, prior := range in.Rules[:i] {
			if prior.Priority != r.Priority || prior.Column == r.Column {
				continue
			}
			if kindsOverlap(prior, r, knownKinds) {
				return fmt.Errorf("server.inbox.rules: priority %d has overlapping rules %q and %q", r.Priority, prior.ID, r.ID)
			}
		}
	}
	return nil
}

// kindsOverlap reports whether two rules can select the same kind; a rule without a
// selector selects every kind.
func kindsOverlap(a, b InboxRule, all []string) bool {
	ka, kb := a.EffectiveKinds(), b.EffectiveKinds()
	if !a.HasSelector() {
		ka = all
	}
	if !b.HasSelector() {
		kb = all
	}
	return slices.ContainsFunc(ka, func(k string) bool { return slices.Contains(kb, k) })
}

// ServerConfig holds HTTP server and auth settings.
type ServerConfig struct {
	Addr            string `yaml:"addr,omitempty"`
	Token           string `yaml:"token,omitempty"`
	TokenEnv        string `yaml:"token_env,omitempty"`
	AllowEmptyToken bool   `yaml:"allow_empty_token,omitempty"`
	// PathView selects which project path the GOFER PROCESS uses as its execution
	// root (E29/D10): "host" (default, empty) => host_path; "container" =>
	// container_path (falling back to host_path when container_path is empty). It
	// is an EXPLICIT operator switch — gofer does NOT self-detect being in a
	// container (no /.dockerenv probing). All gofer-process-side paths (SafeJoin /
	// ExchangeDir / ResultBaseDir / Validate / overlay read dir) go through
	// Config.ExecPath; E21 host-side actions always use host_path (not this).
	PathView     string   `yaml:"path_view,omitempty"`
	ReadDirAllow []string `yaml:"read_dir_allow,omitempty"`
	// Callers is the optional multi-caller auth set (C2): each entry maps a
	// bearer token to a caller id stamped onto submitted jobs for audit /
	// per-caller filtering. The legacy single Token/TokenEnv stays valid (treated
	// as caller id "default"); revocation = remove the caller + reload (C3).
	Callers []CallerConfig `yaml:"callers,omitempty"`
	// WebEnabled is a pointer so that "unset" (nil) can default to true while an
	// explicit web_enabled:false disables the embedded web console (see
	// IsWebEnabled and applyDefaults).
	WebEnabled *bool `yaml:"web_enabled,omitempty"`
	// WebDir 指向磁盘上的 web SPA 构建目录（dev：serve --web-dir）。非空则服务从该目录
	// 读取，而非嵌入的 dist；空则用嵌入版。不入持久化配置的常规路径，仅运行期设置。
	WebDir string `yaml:"web_dir,omitempty"`
	// TLS adds a second HTTPS listener; the existing HTTP listener remains active.
	// Nil keeps the historical HTTP-only behaviour.
	TLS *TLSConfig `yaml:"tls,omitempty"`
	// Workers is the per-worker auth/binding set (ws-worker, §7 / review #1):
	// each entry registers a legitimate worker identity keyed by worker_id and
	// binds it to a token. A `register` frame whose worker_id does not match the
	// presented token's bound worker is rejected (hub.Accept). per-worker token
	// is MVP-mandatory: even allow_empty_token does not waive the binding.
	Workers map[string]WorkerAuthConfig `yaml:"workers,omitempty"`
	// RunnerProbe tunes the peer-http active health probe (C6/P4): how often each
	// peer-http runner's /health is polled and the per-probe timeout. Unset =>
	// defaults (30s interval / 5s timeout). The probe only runs when at least one
	// peer-http runner is configured (zero behaviour change otherwise).
	RunnerProbe RunnerProbeConfig `yaml:"runner_probe,omitempty"`
	// Notification is the E14 webhook outbound config (design §5.5). It is a
	// pointer so "unset" (nil) cleanly disables all notification (the serve
	// delivery sweeper does not even start) — zero behaviour change for any config
	// without a `notification` block. When present it lists the webhook targets,
	// the outbound host allowlist and the retry cap.
	Notification *NotificationConfig `yaml:"notification,omitempty"`
	// Inbox is the independent Today two-column projection and personal read state policy.
	Inbox *InboxConfig `yaml:"inbox,omitempty"`
	// EventHooks are the AUTO-04 server-side event hooks: commands run on this host
	// when a matching event happens (the generic webhook JSON on stdin). Separate from
	// Notification on purpose — the notification pause switches do not apply to them —
	// and FILE-ONLY: the config write API refuses this key (it would be remote command
	// execution), see EventHookConfig.
	EventHooks []EventHookConfig `yaml:"event_hooks,omitempty"`
	// DecisionHooks are the AUTO-04b decision hooks: commands run SYNCHRONOUSLY at a
	// decision point (job submit, delivery) whose answer may refuse the action or
	// make it more conservative. FILE-ONLY for the same reason as EventHooks.
	DecisionHooks []DecisionHookConfig `yaml:"decision_hooks,omitempty"`
	// Update is the release check (gofer-6x2n): periodic and on demand, GitHub by
	// default or a mirror's latest.yaml. File-only (the server fetches the URLs).
	Triggers []TriggerConfig `yaml:"triggers,omitempty"`
	Update   UpdateConfig    `yaml:"update,omitempty"`
	// WorkerEnrollment is the self-service worker registration block (off by default).
	WorkerEnrollment WorkerEnrollmentConfig `yaml:"worker_enrollment,omitempty"`
	// Push configures the browser Web Push identity. Key material is never stored
	// here; it is generated under <config-dir>/push/vapid.json. The optional
	// subject is the RFC 8292 contact URI carried by VAPID JWTs.
	Push PushConfig `yaml:"push,omitempty"`
	// Metrics is the E16 Prometheus /metrics policy (design §6.2). Enabled is a
	// pointer so "unset" (nil) defaults to ENABLED (the endpoint is mounted) while
	// an explicit enabled:false drops it. Token, when non-empty, re-adds a Bearer
	// check on /metrics (default empty = unauthenticated scrape, guarded by the
	// intranet admission boundary, SR202).
	Metrics MetricsConfig `yaml:"metrics,omitempty"`
	// Governance is the E17 per-caller quota / rate-limit global fallback (design
	// §7.1). It is a pure additive block: an existing config with no `governance`
	// key has all-zero defaults, which means "unlimited" everywhere (向后兼容). A
	// per-caller override on a CallerConfig (> 0) takes precedence; otherwise the
	// governance default applies (see CallerConcurrencyLimit / CallerRate).
	Governance GovernanceConfig `yaml:"governance,omitempty"`
	// WebBaseURL is the address a human uses to reach this console from the
	// outside (e.g. https://gofer.example.com). Only outbound notifications need
	// it — the server cannot derive it from its listen address behind a proxy or
	// a LAN IP. Empty = notifications carry no link.
	WebBaseURL string `yaml:"web_base_url,omitempty"`
	// Preview controls short-lived server-local reverse proxies for running jobs.
	Preview PreviewConfig `yaml:"preview,omitempty"`
	// `auto`, `en` or `zh-CN`; any accepted alias is normalized on load
	// (i18n.Normalize). A project overrides it in projects.<p>.language. Unset
	// means `auto`: the server machine's system language when gofer has text for
	// it, else en (i18n.Auto; see i18n.LanguageDefaultNote).
	Language string `yaml:"language,omitempty"`
	// SessionMessaging controls the web-to-agent session message bridge. It is
	// intentionally server-scoped because the messenger job runs on the session's
	// registered runner and must use one operator-wide command/timeout policy.
	SessionMessaging SessionMessagingConfig `yaml:"session_messaging,omitempty"`
	// MaxJobTimeoutSec is the server-wide CEILING on a job's timeout_sec (bd
	// h-aii-s9ck). 0/unset => DefaultMaxJobTimeoutSec (1h), which is exactly the
	// value this clamp used to be hard-coded to, so every existing config behaves
	// as before. It is a ceiling, not a default: a request above it is clamped and
	// the clamp is REPORTED (job.JobResult.RequestedTimeoutSec/TimeoutClamped, plus
	// a CLI warning) so a long job can no longer be truncated silently. Raise it for
	// long-running work; a project overrides it in either direction via
	// ProjectConfig.MaxTimeoutSec (see EffectiveMaxTimeoutSec).
	MaxJobTimeoutSec int `yaml:"max_job_timeout_sec,omitempty"`
	// JobRecoverWindowSec is the RECOV-01 worker reconnect window in seconds: how
	// long a worker's in-flight jobs are held in `recovering` after its connection
	// drops, before they are failed with worker_lost. It is a POINTER so "unset"
	// (nil → DefaultJobRecoverWindowSec, 120s) is distinguishable from an explicit
	// `job_recover_window_sec: 0`, which DISABLES recovery entirely (a disconnect
	// fails the in-flight jobs at once — the pre-RECOV-01 behaviour). Same
	// unset≠zero reasoning as WebEnabled. See Config.JobRecoverWindow.
	JobRecoverWindowSec *int `yaml:"job_recover_window_sec,omitempty"`
	// PolicyRepush controls the server retry for a policy that stayed pending on
	// an online worker. Zero values use the safe defaults (60s and 3 attempts).
	PolicyRepush *PolicyRepushConfig `yaml:"policy_repush,omitempty"`
	// AutoResumeMax counts automatic session continuations, independently of RetryPolicy.
	// Unset defaults to one; an explicit zero disables automatic resume.
	AutoResumeMax *int `yaml:"auto_resume_max,omitempty"`
	// Retry is the deployment-wide default job retry policy (R2/AUTO-03, design
	// §二.2): a failed job is re-run by the serve sweeper after this policy's
	// backoff, at most MaxAttempts times. A pointer so an absent block means OFF —
	// upgrading gofer never starts re-running anybody's failures (the pre-R2
	// behaviour). The nearer layers (projects.<k>.retry, agents.<k>.retry,
	// JobRequest.Retry / `job run --retry`) each replace it wholesale; see
	// Config.EffectiveRetryPolicy.
	Retry *RetryPolicy `yaml:"retry,omitempty"`
	// AgentFallback is the SUP-01 P3 failover policy (design §一). A pointer so an
	// absent block means the defaults (transfer after a failure ON, submit-time
	// substitution OFF) without any behaviour change for a config that never
	// mentions it — and so the transfer only ever applies to a job that actually
	// resolved a candidate list.
	AgentFallback *AgentFallbackConfig `yaml:"agent_fallback,omitempty"`
	// AgentHealth is the SUP-01 P3 health window/thresholds (design §一). A pointer;
	// an absent block resolves to the documented defaults. It only classifies
	// reported health — nothing in the job path consults it unless pre_dispatch is on.
	AgentHealth *AgentHealthConfig `yaml:"agent_health,omitempty"`
	// Health is the server self-check block (design 2026-11-14 §5): how many
	// CONSECUTIVE failed checks of one item make it count as failing. An absent
	// block keeps the documented default (3), so the degradation window is about
	// three minutes at the 60s cadence.
	Health HealthConfig `yaml:"health,omitempty"`
	// Xfer is the XFER-01 transfer policy (design §一.1): the per-transfer byte
	// ceiling and how long a staged/finished transfer survives in the staging area.
	// An absent block (all zero) keeps the documented defaults (256MB / 24h) — the
	// capability is always on, so there is no enable switch to get wrong.
	Xfer XferConfig `yaml:"xfer,omitempty"`
	// Attachments is the workbench image-attachment policy (upload size, per-message count,
	// hourly upload cap). An absent block keeps the defaults; see AttachmentsConfig.
	Attachments AttachmentsConfig `yaml:"attachments,omitempty"`
	// DirLock is the JOB-11 same-directory serialization switch. A POINTER so an
	// explicit `dir_lock: false` (every job shares its working directory — the
	// pre-JOB-11 behaviour) is distinguishable from "unset", which defaults to ON
	// (see EffectiveDirLock). Turning it off is the operator's escape hatch for a
	// deployment where the jobs are known not to touch one tree.
	DirLock *bool `yaml:"dir_lock,omitempty"`
	// DirLockMaxWaitSec bounds how long a job may WAIT for the same-directory lock
	// before it is failed (JOB-11, F12 fix 2026-09-25). A job's own execution timeout
	// starts when it starts RUNNING — queuing is not execution — so without this cap a
	// job parked behind a wedged holder would wait forever. A POINTER so "unset"
	// (→ DefaultDirLockMaxWaitSec, one hour) is distinguishable from an explicit 0,
	// which removes the cap (wait until the lock is free or the job is cancelled).
	// Read per submit (see EffectiveDirLockMaxWaitSec), so a hot edit applies to the
	// NEXT job.
	DirLockMaxWaitSec *int `yaml:"dir_lock_max_wait_sec,omitempty"`
	// WorkerQueueMaxWaitSec bounds how long a job may QUEUE for a free slot on a remote
	// worker that is at its max_concurrent before it is failed (gofer-y05q). A full
	// worker no longer fails the dispatch: the job stays `queued` (event
	// job.waiting_worker) and goes out in submission order once a slot frees. The wait
	// does not count against the job's own timeout, which starts at the worker's started
	// frame — so without a cap a wedged worker could park it forever. A POINTER so
	// "unset" (→ DefaultWorkerQueueMaxWaitSec, 30 minutes) is distinguishable from an
	// explicit 0, which removes the cap (queue until a slot frees or the job is
	// cancelled). Read at assemble / runner-reload time.
	WorkerQueueMaxWaitSec *int `yaml:"worker_queue_max_wait_sec,omitempty"`
	// AuditRetentionDays is how long the audit tables (admin_audit and auth_audit) keep
	// their rows. 0 / unset = DefaultAuditRetentionDays; a negative value keeps them
	// forever. Applied by the serve prune loop, which always runs.
	AuditRetentionDays int `yaml:"audit_retention_days,omitempty"`
	// DirLockAllowUnboundedWait controls explicit lock_wait_sec: 0 requests.
	// nil defaults to true, preserving the existing unbounded-wait behavior.
	DirLockAllowUnboundedWait *bool `yaml:"dir_lock_allow_unbounded_wait,omitempty"`
	// StallTimeoutSec is the AUTO-05 output-stall window in seconds: a running
	// non-interactive agent job that produces no output for that long is killed and
	// failed as stalled. A POINTER so "unset" (→ DefaultStallTimeoutSec, 900s) is
	// distinguishable from an explicit 0, which turns the watchdog off everywhere.
	// See EffectiveStallTimeoutSec for the full resolution (request > agent > server;
	// exec jobs are off unless someone asks for a window).
	StallTimeoutSec *int `yaml:"stall_timeout_sec,omitempty"`
	// JobEnvDenyList adds to the built-in denylist of environment variables a job
	// process does NOT inherit from this gofer process (SEC-01). The built-in three
	// (GOFER_TOKEN, GOFER_SERVER_TOKEN, GOFER_WORKER_TOKEN) are always stripped; this
	// is for a deployment whose credentials live under other names. A project's
	// `job_env_allow` re-admits any of them deliberately, and each job that keeps one
	// records `job.env_allowed` so the detail view shows it.
	//
	// It is read per job spawn, so a reload applies to the NEXT job (nothing caches it).
	JobEnvDenyList []string `yaml:"job_env_denylist,omitempty"`
	// Skills is the deployment-wide default skill set (JOB-10, design §一.3): the
	// skills every job this server dispatches mounts into its own
	// `<result_dir>/skills/` before the agent starts, whatever project or agent it
	// belongs to. It is one LEVEL of a union rather than an override —
	// agents.<key>.skills and projects.<key>.skills add to it and `job run --skill`
	// adds one more — because a skill is knowledge, not a mutually exclusive policy
	// (contrast server.retry / fallback_agents, which the nearest layer REPLACES).
	// See Config.EffectiveSkills for the order and the --no-skills / exec rules.
	Skills []string `yaml:"skills,omitempty"`
	// MCP lists registry MCP servers every job gets (MCP-06); usually empty — bind at
	// agent / project / job level instead. See Config.EffectiveMCP.
	MCP []string `yaml:"mcp,omitempty"`
	// Rules is the deployment-wide MANDATORY rule set (JOB-06①, design §一.2): the
	// discipline every job this server dispatches gets at the TOP of its prompt,
	// whatever project or agent it belongs to. It is the same four-level union as
	// skills (agents.<key>.rules and projects.<key>.rules add, `job run --rule` adds
	// one more) because a rule is an accumulation, not a mutually exclusive policy;
	// the single off switch is `job run --no-rules`, which a job credential may not
	// use (design 决策 4). See Config.EffectiveRules.
	Rules []string `yaml:"rules,omitempty"`
	// RulesMaxBytes caps the TOTAL size of the rules injected into one job (design
	// 决策 3, default 16KiB). A submit whose rules exceed it is rejected with the
	// largest offenders named — rules are meant to be short and hard; long reference
	// material belongs in a skill. Read per submit (EffectiveRulesMaxBytes), so a hot
	// edit applies to the NEXT job.
	RulesMaxBytes int `yaml:"rules_max_bytes,omitempty"`
	// SkillLimits bounds what ONE imported skill may contain (JOB-10 §一.2). The
	// store owns enforcement and the defaults (2MiB per file / 10MiB total); this
	// block only carries an operator's override, so an absent one is not a bug.
	SkillLimits SkillLimitsConfig `yaml:"skill_limits,omitempty"`
	// CommentTrigger bounds the @-mention dispatch a COMMENT can start (MCP-05 阶段 A,
	// design §二.A.4): it is the third gate beside "only a user's comment" and "the
	// mentioned agent must be allowed in the project". Both knobs are read per comment
	// (see Config.EffectiveCommentTrigger), so a hot edit applies to the NEXT comment —
	// nothing derives a cached value from them at startup.
	CommentTrigger CommentTriggerConfig `yaml:"comment_trigger,omitempty"`
	// Tunnel is the hub-side tunnel VISIBILITY policy (TUN-03). It governs only how
	// long a `gofer tun forward` registration is reported on GET
	// /v1/tunnels/forwarders; the forwarding itself stays governed by worker.tunnel
	// and the caller's can_tunnel. Read per request (see
	// ServerTunnelConfig.EffectiveForwarderTTL), so a hot edit applies to the next one.
	Tunnel ServerTunnelConfig `yaml:"tunnel,omitempty"`
	// DeliveryCheck is the optional server-side structured delivery checker. Disabled by default.
	DeliveryCheck DeliveryCheckConfig `yaml:"delivery_check,omitempty"`
	// BackgroundAgents holds common session rotation defaults for server-owned agents.
	BackgroundAgents BackgroundAgentsConfig `yaml:"background_agents,omitempty"`
	// Hold is the hold-for-approval timeout policy.
	Hold HoldConfig `yaml:"hold,omitempty"`
}

// PreviewConfig controls the optional server-local job preview port pool.
type PreviewConfig struct {
	Enabled        bool   `yaml:"enabled,omitempty"`
	PortRange      string `yaml:"port_range,omitempty"`
	DefaultTTLSec  int    `yaml:"default_ttl_sec,omitempty"`
	MaxTTLSec      int    `yaml:"max_ttl_sec,omitempty"`
	IdleTimeoutSec int    `yaml:"idle_timeout_sec,omitempty"`
	MaxConnections int    `yaml:"max_connections,omitempty"`
}

const (
	DefaultPreviewPortRange      = "18100-18199"
	DefaultPreviewTTLSec         = 1800
	DefaultPreviewMaxTTLSec      = 28800
	DefaultPreviewIdleTimeoutSec = 900
	DefaultPreviewMaxConnections = 16
)

func (p PreviewConfig) Effective() PreviewConfig {
	if p.PortRange == "" {
		p.PortRange = DefaultPreviewPortRange
	}
	if p.DefaultTTLSec == 0 {
		p.DefaultTTLSec = DefaultPreviewTTLSec
	}
	if p.MaxTTLSec == 0 {
		p.MaxTTLSec = DefaultPreviewMaxTTLSec
	}
	if p.IdleTimeoutSec == 0 {
		p.IdleTimeoutSec = DefaultPreviewIdleTimeoutSec
	}
	if p.MaxConnections == 0 {
		p.MaxConnections = DefaultPreviewMaxConnections
	}
	return p
}

func (p PreviewConfig) Validate() error {
	p = p.Effective()
	var lo, hi int
	if _, err := fmt.Sscanf(strings.TrimSpace(p.PortRange), "%d-%d", &lo, &hi); err != nil || lo < 1024 || hi > 65535 || lo > hi {
		return fmt.Errorf("server.preview.port_range must be PORT-PORT within 1024..65535")
	}
	if p.DefaultTTLSec < 1 || p.DefaultTTLSec > p.MaxTTLSec || p.MaxTTLSec < 1 {
		return fmt.Errorf("server.preview ttl values are invalid")
	}
	if p.IdleTimeoutSec < 0 || p.MaxConnections < 1 {
		return fmt.Errorf("server.preview idle_timeout_sec/max_connections are invalid")
	}
	return nil
}

// It is read when the worker hub is assembled, so changing it takes effect on
// the next server start rather than in the middle of an active retry schedule.
type PolicyRepushConfig struct {
	TimeoutSec  int `yaml:"timeout_sec,omitempty"`
	MaxAttempts int `yaml:"max_attempts,omitempty"`
}

// TLSConfig configures the optional HTTPS listener and its certificate pair.
type TLSConfig struct {
	Addr     string `yaml:"addr,omitempty"`
	CertFile string `yaml:"cert_file,omitempty"`
	KeyFile  string `yaml:"key_file,omitempty"`
}

// SessionMessagingConfig controls one-shot Claude SendMessage bridge jobs.
// Enabled is a pointer so an omitted key keeps the safe shipped default (on)
// while an explicit false disables the web button.
type SessionMessagingConfig struct {
	Enabled             *bool  `yaml:"enabled,omitempty"`
	MessengerCommand    string `yaml:"messenger_command,omitempty"`
	MessengerTimeoutSec int    `yaml:"messenger_timeout_sec,omitempty"`
	MessengerIdleSec    int    `yaml:"messenger_idle_sec,omitempty"`
	// MessengerMaxMessages and MessengerMaxAgeSec rotate the resident messenger
	// process: once it has handled this many messages (or turns), or lived this
	// long, the NEXT message starts a fresh process instead of growing the old
	// one's context (gofer-li3t). Both are POINTERS for the same unset≠zero reason
	// as JobRecoverWindowSec: an omitted key keeps the shipped default, while an
	// explicit 0 disables that limit (no rotation). The rotation never interrupts a
	// delivery in flight — it happens between two messages.
	MessengerMaxMessages *int `yaml:"messenger_max_messages,omitempty"`
	MessengerMaxAgeSec   *int `yaml:"messenger_max_age_sec,omitempty"`
}

const (
	DefaultMessengerCommand     = "claude"
	DefaultMessengerTimeoutSec  = 90
	DefaultMessengerIdleSec     = 600
	DefaultMessengerMaxMessages = 50   // rotate the resident process after this many messages
	DefaultMessengerMaxAgeSec   = 7200 // rotate the resident process after this long (2h)
)

// MaxMessages is the effective rotation limit on messages a resident process may
// handle. An unset key (nil) and a negative value mean the shipped default; an
// explicit 0 means unlimited.
func (c SessionMessagingConfig) MaxMessages() int {
	if c.MessengerMaxMessages == nil || *c.MessengerMaxMessages < 0 {
		return DefaultMessengerMaxMessages
	}
	return *c.MessengerMaxMessages
}

// MaxAge is the effective rotation limit on a resident process's lifetime. Same
// unset/0 rules as MaxMessages (0 = unlimited).
func (c SessionMessagingConfig) MaxAge() time.Duration {
	if c.MessengerMaxAgeSec == nil || *c.MessengerMaxAgeSec < 0 {
		return time.Duration(DefaultMessengerMaxAgeSec) * time.Second
	}
	return time.Duration(*c.MessengerMaxAgeSec) * time.Second
}

func (c ServerConfig) EffectiveSessionMessaging() SessionMessagingConfig {
	out := c.SessionMessaging
	if out.Enabled == nil {
		v := true
		out.Enabled = &v
	}
	if strings.TrimSpace(out.MessengerCommand) == "" {
		out.MessengerCommand = DefaultMessengerCommand
	}
	if out.MessengerTimeoutSec <= 0 {
		out.MessengerTimeoutSec = DefaultMessengerTimeoutSec
	}
	if out.MessengerIdleSec <= 0 {
		out.MessengerIdleSec = DefaultMessengerIdleSec
	}
	return out
}

// CommentTriggerConfig is the server.comment_trigger block (MCP-05 阶段 A, design
// §二.A.4). @-mention dispatch is automatic spending, so it is throttled per scope (the
// job/plan/todo the comment is written on) and both knobs are POINTERS: unset means the
// built-in default, while an explicit 0 turns that gate OFF — the same
// unset-vs-explicit-zero distinction server.stall_timeout_sec makes.
type CommentTriggerConfig struct {
	// MinIntervalSec is the minimum spacing between two DISPATCHING comments on one
	// scope (unset => DefaultCommentTriggerMinIntervalSec). 0 = no interval gate.
	MinIntervalSec *int `yaml:"min_interval_sec,omitempty"`
	// MaxPerScope caps how many dispatching comments one scope may ever produce
	// (unset => DefaultCommentTriggerMaxPerScope). 0 = no cap.
	MaxPerScope *int `yaml:"max_per_scope,omitempty"`
}

// SkillLimitsConfig is the server.skill_limits block (JOB-10 §一.2): the import-time
// size guards that stop one `agent skill import` from filling the config directory.
// Both fields resolve to internal/skill's defaults when zero, and the resolution
// lives THERE, not here — internal/skill depends on this package, so this one must
// not import it back (the same split as server.xfer).
type SkillLimitsConfig struct {
	// MaxFileBytes caps ONE file inside a skill (0 => skill.DefaultLimits). An
	// entry over it fails the whole import with the offending path named — a
	// silently truncated skill would be worse than a refused one.
	MaxFileBytes int64 `yaml:"max_file_bytes,omitempty"`
	// MaxTotalBytes caps a skill's payload as a whole (0 => skill.DefaultLimits):
	// the per-file cap alone would still allow a thousand just-under-the-cap files.
	MaxTotalBytes int64 `yaml:"max_total_bytes,omitempty"`
}

// PushConfig is the small, non-secret Web Push configuration surface.
type PushConfig struct {
	VAPIDSubject string `yaml:"vapid_subject,omitempty"`
}

// XferConfig is the server.xfer block (XFER-01, design §一.1/§一.2). Every field is
// optional and resolved at ASSEMBLY time (core.Build), not here: internal/xfer owns
// the defaults and depends on this package, so this one must not import it back.
type XferConfig struct {
	// MaxBytes caps ONE transfer's payload (0 => 256MB).
	MaxBytes int64 `yaml:"max_bytes,omitempty"`
	// TTLSec is how long a staged/finished transfer is kept before the prune sweep
	// expires it and drops its staging directory (0 => 24h).
	TTLSec int `yaml:"ttl_sec,omitempty"`
	// CollectMaxBytes caps what ONE JOB's `--collect` brings back in total
	// (0 => 1GB). Each collected file is still bounded by MaxBytes: this is the sum,
	// so a job cannot fill the server's disk with a hundred just-under-the-cap files.
	// Files beyond it are skipped and listed in the job's xfer.skipped.
	CollectMaxBytes int64 `yaml:"collect_max_bytes,omitempty"`
}

// EffectiveAutoResumeMax preserves the distinction between omitted and explicit zero.
func (sc *ServerConfig) EffectiveAutoResumeMax() int {
	if sc == nil || sc.AutoResumeMax == nil {
		return 1
	}
	return *sc.AutoResumeMax
}

// AgentFallbackConfig is the server.agent_fallback block (SUP-01 P3): the two
// switches of the failover machinery. Both default to the value an operator would
// expect from the design's decision 1 — the transfer runs, the substitution does not.
type AgentFallbackConfig struct {
	// OnFailure moves a job to the next candidate agent after a TRANSIENT failure
	// the same agent cannot continue (SUP-01 P3). Unset means ON: configuring
	// fallback_agents is the opt-in, and the transfer then needs no second switch. A
	// pointer so an explicit false (e.g. an incident where every自动转移 must be off)
	// is distinguishable from "not configured".
	OnFailure *bool `yaml:"on_failure,omitempty"`
	// PreDispatch substitutes a DEGRADED agent at submit time instead of waiting for
	// it to fail (SUP-01 P3). Default OFF: silently running "not the agent I asked
	// for" is a surprising thing to do by default.
	PreDispatch bool `yaml:"pre_dispatch,omitempty"`
}

// AgentHealthConfig is the server.agent_health block (SUP-01 P3): the window and
// thresholds `degraded` is computed from. Zero/unset fields take the defaults below.
type AgentHealthConfig struct {
	// WindowSec bounds the aggregation (0/unset => DefaultAgentHealthWindowSec).
	WindowSec int `yaml:"window_sec,omitempty"`
	// DegradedAfter is how many transient failures inside the window make an agent
	// degraded (0/unset => DefaultAgentDegradedAfter).
	DegradedAfter int `yaml:"degraded_after,omitempty"`
	// RecoverAfterOK is how many successes after the last transient failure restore
	// the agent (0/unset => DefaultAgentRecoverAfterOK).
	RecoverAfterOK int `yaml:"recover_after_ok,omitempty"`
}

// Agent health defaults (SUP-01 P3): an hour is long enough to see "the provider is
// down right now" and short enough that yesterday's outage does not colour today.
const (
	DefaultAgentHealthWindowSec = 3600
	DefaultAgentDegradedAfter   = 3
	DefaultAgentRecoverAfterOK  = 1
)

// AgentFallbackOnFailure resolves whether a transient failure is transferred to the
// next candidate agent. Default ON (design decision 1): a candidate list is the
// opt-in, and an operator who wrote one wants it used.
func (c *Config) AgentFallbackOnFailure() bool {
	if c == nil || c.Server.AgentFallback == nil || c.Server.AgentFallback.OnFailure == nil {
		return true
	}
	return *c.Server.AgentFallback.OnFailure
}

// AgentFallbackPreDispatch resolves whether Submit substitutes a degraded agent
// before dispatching. Default OFF (design decision 1).
func (c *Config) AgentFallbackPreDispatch() bool {
	return c != nil && c.Server.AgentFallback != nil && c.Server.AgentFallback.PreDispatch
}

// EffectiveDirLock resolves the JOB-11 same-directory serialization switch: an
// explicit `server.dir_lock` wins, an unset one means ON (a deployment that never
// mentioned it gets the safe behaviour — adjacent writable agent jobs queue instead
// of editing one tree at once). Turning it off makes every job shared.
func (c *Config) EffectiveDirLock() bool {
	if c == nil || c.Server.DirLock == nil {
		return true
	}
	return *c.Server.DirLock
}

// DefaultDirLockMaxWaitSec is how long a job may queue for the same-directory lock
// when nothing (request, agent, server) says otherwise: one hour, the same order as
// the default job timeout. It exists so a holder that wedged can never park its
// queue forever (F12: jobs sat in `waiting_dir` behind an unkillable ACP job).
const DefaultDirLockMaxWaitSec = 3600

// EffectiveDirLockMaxWaitSec resolves how long a job may wait for the same-directory
// lock, in seconds, or 0 for "no cap":
//
//	request (stamped by the submitting hub)  → its value
//	server.dir_lock_max_wait_sec             → its value, 0 removing the cap
//	otherwise                                → DefaultDirLockMaxWaitSec
//
// The request layer exists because a job dispatched to a worker/peer executes there:
// the hub resolves the policy ONCE and the executing machine applies it instead of
// re-deriving one from its own config (the same rule as server.dir_lock and
// server.stall_timeout_sec).
func (c *Config) EffectiveDirLockMaxWaitSec(requested *int) int {
	if requested != nil {
		return *requested
	}
	if c != nil && c.Server.DirLockMaxWaitSec != nil {
		return *c.Server.DirLockMaxWaitSec
	}
	return DefaultDirLockMaxWaitSec
}

// DefaultAuditRetentionDays is the audit retention when server.audit_retention_days is unset.
const DefaultAuditRetentionDays = 90

// EffectiveAuditRetentionDays resolves server.audit_retention_days: 0 takes the default,
// a negative value is returned as it is (keep forever).
func (sc ServerConfig) EffectiveAuditRetentionDays() int {
	if sc.AuditRetentionDays == 0 {
		return DefaultAuditRetentionDays
	}
	return sc.AuditRetentionDays
}

// DefaultWorkerQueueMaxWaitSec is how long a job may queue for a free slot on a remote
// worker at its max_concurrent when nothing says otherwise: 30 minutes — long enough for
// the busiest verify fan-out to drain, short enough that a wedged worker does not park its
// queue for a whole day (gofer-y05q).
const DefaultWorkerQueueMaxWaitSec = 1800

// EffectiveWorkerQueueMaxWaitSec resolves how long a job may wait for a free slot on a
// remote worker, in seconds, or 0 for "no cap":
//
//	server.worker_queue_max_wait_sec → its value, 0 removing the cap
//	otherwise                        → DefaultWorkerQueueMaxWaitSec
//
// It is read when the worker runners are built (assemble / runner reload), since the cap
// lives on the runner: a hot edit applies to the runners built after it.
func (c *Config) EffectiveWorkerQueueMaxWaitSec() int {
	if c != nil && c.Server.WorkerQueueMaxWaitSec != nil {
		return *c.Server.WorkerQueueMaxWaitSec
	}
	return DefaultWorkerQueueMaxWaitSec
}

// DefaultStallTimeoutSec is the AUTO-05 output-stall window an unset configuration
// gets: 15 minutes of total silence from a running agent job means the provider
// stream hung (or the CLI is waiting for an interaction nobody will ever send), and
// waiting for the job's own deadline (default 1h) wastes the whole slot.
const DefaultStallTimeoutSec = 900

// EffectiveStallTimeoutSec resolves the AUTO-05 output-stall window in seconds for a
// job, or 0 for "do not watch it":
//
//	interactive job                     → 0 (a human drives it; silence is normal)
//	request (--stall-timeout)           → its value, 0 turning the watchdog off
//	agents.<key>.stall_timeout_sec      → its value, 0 turning the watchdog off
//	agentType == "exec"                 → 0 (builds and test suites are silent by nature)
//	server.stall_timeout_sec            → its value, 0 turning the watchdog off
//	otherwise                           → DefaultStallTimeoutSec
//
// agentType comes from agent.ResolveAgent at the call site (this package cannot
// import internal/agent without a cycle), and agentKey is the RESOLVED agent of the
// job so a role/template-filled agent is resolved on the agent that actually runs.
func (c *Config) EffectiveStallTimeoutSec(agentKey, agentType string, requested *int, interactive bool) int {
	if interactive {
		return 0
	}
	if requested != nil {
		return *requested
	}
	if c != nil {
		if a, ok := c.Agents[agentKey]; ok && a.StallTimeoutSec != nil {
			return *a.StallTimeoutSec
		}
	}
	if agentType == "exec" {
		return 0
	}
	if c != nil && c.Server.StallTimeoutSec != nil {
		return *c.Server.StallTimeoutSec
	}
	return DefaultStallTimeoutSec
}

// Comment-trigger defaults (MCP-05 阶段 A, design §二.A.4): a comment may start work
// only so often per scope, because every @-mention spends money. 60s is one dispatching
// comment per minute and 10 is a job's lifetime budget — generous for a conversation,
// small enough that a stuck loop is noticed.
const (
	// DefaultCommentTriggerMinIntervalSec is the per-scope spacing between two
	// dispatching comments when server.comment_trigger.min_interval_sec is unset.
	DefaultCommentTriggerMinIntervalSec = 60
	// DefaultCommentTriggerMaxPerScope is the per-scope lifetime budget of
	// dispatching comments when server.comment_trigger.max_per_scope is unset.
	DefaultCommentTriggerMaxPerScope = 10
)

// EffectiveCommentTrigger resolves the @-mention throttle (MCP-05 阶段 A): the minimum
// seconds between two DISPATCHING comments on one scope and the lifetime cap of
// dispatching comments per scope. Either may be 0, which turns that gate off. A nil
// config (or unset field) yields the defaults above.
func (c *Config) EffectiveCommentTrigger() (minIntervalSec, maxPerScope int) {
	minIntervalSec, maxPerScope = DefaultCommentTriggerMinIntervalSec, DefaultCommentTriggerMaxPerScope
	if c == nil {
		return minIntervalSec, maxPerScope
	}
	if c.Server.CommentTrigger.MinIntervalSec != nil {
		minIntervalSec = *c.Server.CommentTrigger.MinIntervalSec
	}
	if c.Server.CommentTrigger.MaxPerScope != nil {
		maxPerScope = *c.Server.CommentTrigger.MaxPerScope
	}
	return minIntervalSec, maxPerScope
}

// EffectiveAgentHealth resolves the health window/thresholds, filling unset fields
// with the defaults. A non-positive value reads as unset (there is no meaningful
// "zero-length window" or "zero failures means degraded").
func (c *Config) EffectiveAgentHealth() AgentHealthConfig {
	h := AgentHealthConfig{WindowSec: DefaultAgentHealthWindowSec, DegradedAfter: DefaultAgentDegradedAfter, RecoverAfterOK: DefaultAgentRecoverAfterOK}
	if c == nil || c.Server.AgentHealth == nil {
		return h
	}
	if c.Server.AgentHealth.WindowSec > 0 {
		h.WindowSec = c.Server.AgentHealth.WindowSec
	}
	if c.Server.AgentHealth.DegradedAfter > 0 {
		h.DegradedAfter = c.Server.AgentHealth.DegradedAfter
	}
	if c.Server.AgentHealth.RecoverAfterOK > 0 {
		h.RecoverAfterOK = c.Server.AgentHealth.RecoverAfterOK
	}
	return h
}

// AgentFallbacksFor resolves the ordered candidate list for an agent in a project:
// the project's agent_fallbacks override when it names that agent, else the agent's
// own fallback_agents. It reads configuration only — whether a candidate is
// ADMITTED (project allowed_agents) is decided at submit time, where the project and
// the request are both known.
func (c *Config) AgentFallbacksFor(projectKey, agentKey string) []string {
	if c == nil {
		return nil
	}
	if p, ok := c.Projects[projectKey]; ok {
		if list, ok := p.AgentFallbacks[agentKey]; ok {
			return list
		}
	}
	return c.Agents[agentKey].FallbackAgents
}

// PtyConfig is the pty relay's transcript block (PTY-01 §四).
type PtyConfig struct {
	// TranscriptMaxBytes caps the de-ANSI'd text transcript kept for one
	// interactive pty session (<result_dir>/pty.txt). It bounds the FILE too, not
	// just memory: the sink keeps the tail. 0 / unset => the documented 4MB.
	TranscriptMaxBytes int64 `yaml:"transcript_max_bytes,omitempty"`
}

// DefaultPtyTranscriptMaxBytes is the transcript tail cap when
// pty.transcript_max_bytes is unset (PTY-01 decision 3: the transcript is on by
// default, so the cap is the only knob).
const DefaultPtyTranscriptMaxBytes = 4 << 20

// EffectivePtyTranscriptMaxBytes resolves the transcript cap in bytes.
func (c *Config) EffectivePtyTranscriptMaxBytes() int64 {
	if c == nil || c.Pty.TranscriptMaxBytes <= 0 {
		return DefaultPtyTranscriptMaxBytes
	}
	return c.Pty.TranscriptMaxBytes
}

// SessionConfig tunes the terminal session relay's automatic arming (R2). Both
// keys are POINTERS so "unset" (nil → the default below) is distinguishable from
// an explicit `0`, which turns that criterion OFF — the per-session switch is
// then the only gate for it. Same unset≠zero reasoning as JobRecoverWindowSec.
type SessionConfig struct {
	// AutoRelayIdleSec is the keyboard idle threshold in seconds: when the hooks
	// report the machine has seen no keyboard/mouse input for at least this
	// long, a stopping session waits for a web reply even though nobody flipped
	// its switch (and is released as soon as the human is back).
	AutoRelayIdleSec *int `yaml:"auto_relay_idle_sec,omitempty"`
	// AutoRelayTurnSec is the fallback threshold in seconds measured from the
	// session's last HUMAN input: on a terminal whose idle cannot be probed at
	// all (a container without X11 keeps reporting idle=-1), a session that has
	// seen no human input for this long waits anyway. It exists because the
	// keyboard lives on the host while the hook runs in the container.
	AutoRelayTurnSec *int `yaml:"auto_relay_turn_sec,omitempty"`
	// InjectCommands is the foreground-process whitelist of the tmux delivery
	// path (session relay §9.1 A, `gofer session say --deliver`): a reply is typed
	// into a pane only when the CLI sitting there is one of these. Empty keeps the
	// built-in list (claude|codex|omp|node|gemini|opencode) — the guard exists
	// because the human may have that pane in an editor by the time the web sends
	// a message.
	InjectCommands []string `yaml:"inject_commands,omitempty"`
	// TakeoverInputDelayMs is path B's priming delay (design §9.1 B): how long
	// the resumed TUI is given to settle — after its FIRST output and then with no
	// new output for this long — before the web reply is typed into it. Unset
	// keeps the default; 0 types the reply as soon as the TUI has drawn anything.
	TakeoverInputDelayMs *int `yaml:"takeover_input_delay_ms,omitempty"`
	// AutoRelaySkipWhenSupervising (SUP-01 D, bd h-aii-s2v4) keeps the auto rules
	// from arming a session while its caller still has jobs in flight: whoever
	// drives that caller is watching a job, not away, and an armed Stop would
	// block the hook (and the job's completion notice) until they came back.
	// Pointer so unset means ON and an explicit false opts out; it only ever
	// applies to `auto` — `on` stays the human's explicit "wait for me".
	AutoRelaySkipWhenSupervising *bool `yaml:"auto_relay_skip_when_supervising,omitempty"`
	// SupervisingWindowSec is how far back that gate looks for the caller's live
	// jobs (default DefaultSessionSupervisingWindowSec; 0 = no window, every live
	// job counts). It bounds a stale job no human is actually watching any more.
	SupervisingWindowSec *int `yaml:"supervising_window_sec,omitempty"`
	// ProgressIntervalSec throttles PostToolUse progress heartbeats from the local
	// hook. Zero disables in-progress updates; unset uses the default.
	ProgressIntervalSec *int `yaml:"progress_interval_sec,omitempty"`
	// OfflineAfterSec marks a session `offline` once it has been silent (no hook
	// heartbeat) this long and is not legitimately waiting on a relay turn. A killed or
	// crashed agent process never sends SessionEnd, so without this the row reads
	// "running" forever. Pointer: unset keeps the default, 0 turns the sweep off.
	OfflineAfterSec *int `yaml:"offline_after_sec,omitempty"`
	// TakeoverAliveSec guards the web takeover (path B) against two processes writing
	// one session: a session whose last hook heartbeat is younger than this is
	// considered still alive and the takeover is refused (`session_alive`) — unless
	// its agent has a deliver_command, which answers "is the process there" itself
	// (exit 3 = not running). Unset = 120; 0 turns the guard off.
	TakeoverAliveSec *int `yaml:"takeover_alive_sec,omitempty"`
	// RelayOnWaitSec caps how long one Stop blocks for a web reply while the
	// session's relay is explicitly `on` (N1 §C): the server hands it to the hook
	// as wait_budget_sec and the hook uses min(--wait, budget). Unset = 3600; 0 =
	// no server cap (the hook's own --wait decides).
	RelayOnWaitSec *int `yaml:"relay_on_wait_sec,omitempty"`
	// RelayAutoWaitSec is the same cap for a wait armed by the `auto` rules (idle
	// probe / turn age). Unset = 600; 0 = no server cap.
	RelayAutoWaitSec *int `yaml:"relay_auto_wait_sec,omitempty"`
	// StopJobWait decides whether a Stop hook still blocks the terminal on the
	// session's WATCHED JOBS — a plan bound to the main session, or a job carrying
	// source_session_id. It is what keeps a person at the keyboard from being locked
	// out of their terminal for the length of a job:
	//
	//	away   (default) block only when the person is away, judged by the same rule
	//	       the relay itself uses: relay=on, or relay=auto with the keyboard idle
	//	       at least auto_relay_idle_sec seconds. An UNKNOWN idle reading (a
	//	       container with no desktop to probe) counts as "the person is here", and
	//	       so does an explicit relay=off.
	//	always block whenever a watched job is pending (the behaviour before this key).
	//	never  never block for jobs: the completion notice is caught up by the next
	//	       SessionStart / UserPromptSubmit (catchUp).
	//
	// A released Stop is not a lost notice — the catch-up path covers all three — so
	// `never` is the setting for someone who wants their terminal never held.
	StopJobWait string `yaml:"stop_job_wait,omitempty"`
}

// DefaultSessionAutoRelayIdleSec is the idle-detection auto-arm threshold used
// when session.auto_relay_idle_sec is unset: 5 minutes away from the keyboard is
// long enough to mean "not coming back in a moment".
const DefaultSessionAutoRelayIdleSec = 300

// DefaultSessionAutoRelayTurnSec is the last-human-input fallback threshold used
// when session.auto_relay_turn_sec is unset: 15 minutes of silence from the
// human in this session.
const DefaultSessionAutoRelayTurnSec = 900

// EffectiveAutoRelayIdleSec resolves the keyboard idle threshold (seconds) from
// the top-level `session.auto_relay_idle_sec` (the only spelling since v0.48;
// the pre-R2 `server.session_auto_relay_idle_sec` alias is now a load error, see
// RejectRemovedKeys). Unset keeps the default; 0 = that criterion disabled.
func (c *Config) EffectiveAutoRelayIdleSec() int {
	if c == nil || c.Session.AutoRelayIdleSec == nil {
		return DefaultSessionAutoRelayIdleSec
	}
	return *c.Session.AutoRelayIdleSec
}

// EffectiveAutoRelayTurnSec resolves the last-human-input fallback threshold
// (seconds); 0 = that criterion disabled.
func (c *Config) EffectiveAutoRelayTurnSec() int {
	if c == nil || c.Session.AutoRelayTurnSec == nil {
		return DefaultSessionAutoRelayTurnSec
	}
	return *c.Session.AutoRelayTurnSec
}

// DefaultSessionSupervisingWindowSec is how far back the supervision gate looks
// for the caller's live jobs when session.supervising_window_sec is unset: two
// hours is longer than any job a human watches in one sitting, and short enough
// that a forgotten job does not keep their sessions unarmed forever.
const DefaultSessionSupervisingWindowSec = 7200

// DefaultSessionProgressIntervalSec is the minimum interval between progress
// heartbeats emitted by a PostToolUse hook.
const DefaultSessionProgressIntervalSec = 30

// Values of session.stop_job_wait (SessionConfig.StopJobWait).
const (
	// StopJobWaitAway is the default: a Stop blocks on the session's watched jobs
	// only while the person is away.
	StopJobWaitAway = "away"
	// StopJobWaitAlways keeps the pre-knob behaviour: any pending watched job blocks
	// the Stop until one of them finishes.
	StopJobWaitAlways = "always"
	// StopJobWaitNever releases every Stop immediately; the notices are caught up by
	// the next SessionStart / UserPromptSubmit.
	StopJobWaitNever = "never"
)

// EffectiveSessionStopJobWait resolves session.stop_job_wait. An unset OR
// unrecognised value means StopJobWaitAway: the old "always block" behaviour is the
// one that costs a person their terminal, so a typo must not restore it.
func (c *Config) EffectiveSessionStopJobWait() string {
	if c == nil {
		return StopJobWaitAway
	}
	switch c.Session.StopJobWait {
	case StopJobWaitAlways, StopJobWaitNever, StopJobWaitAway:
		return c.Session.StopJobWait
	}
	return StopJobWaitAway
}

// ConfiguredSessionStopJobWait is session.stop_job_wait exactly as the file wrote
// it ("" when unset). The Stop hook uses this one, not the effective form: an unset
// local value must let the SERVER's setting decide (it arrives on the session
// object), so a container hook with no config file still obeys the operator.
func (c *Config) ConfiguredSessionStopJobWait() string {
	if c == nil {
		return ""
	}
	return c.Session.StopJobWait
}

// EffectiveAutoRelaySkipWhenSupervising resolves the SUP-01 D gate: true (the
// default) keeps the auto rules from arming a session whose caller has live jobs.
func (c *Config) EffectiveAutoRelaySkipWhenSupervising() bool {
	if c == nil || c.Session.AutoRelaySkipWhenSupervising == nil {
		return true
	}
	return *c.Session.AutoRelaySkipWhenSupervising
}

// EffectiveSessionSupervisingWindowSec resolves the gate's look-back window in
// seconds; 0 = no window (every live job of the caller counts).
func (c *Config) EffectiveSessionSupervisingWindowSec() int {
	if c == nil || c.Session.SupervisingWindowSec == nil {
		return DefaultSessionSupervisingWindowSec
	}
	return *c.Session.SupervisingWindowSec
}

// Default Stop-wait budgets the server hands to the hook (N1 §C).
const (
	DefaultSessionRelayOnWaitSec   = 3600
	DefaultSessionRelayAutoWaitSec = 600
)

// EffectiveSessionRelayOnWaitSec resolves session.relay_on_wait_sec (0 = no cap).
func (c *Config) EffectiveSessionRelayOnWaitSec() int {
	if c == nil || c.Session.RelayOnWaitSec == nil {
		return DefaultSessionRelayOnWaitSec
	}
	if *c.Session.RelayOnWaitSec < 0 {
		return 0
	}
	return *c.Session.RelayOnWaitSec
}

// EffectiveSessionRelayAutoWaitSec resolves session.relay_auto_wait_sec (0 = no cap).
func (c *Config) EffectiveSessionRelayAutoWaitSec() int {
	if c == nil || c.Session.RelayAutoWaitSec == nil {
		return DefaultSessionRelayAutoWaitSec
	}
	if *c.Session.RelayAutoWaitSec < 0 {
		return 0
	}
	return *c.Session.RelayAutoWaitSec
}

// DefaultSessionOfflineAfterSec is how long a session may be silent before it is
// marked offline when session.offline_after_sec is unset (30 minutes).
const DefaultSessionOfflineAfterSec = 1800

// EffectiveSessionOfflineAfterSec resolves the offline threshold in seconds; 0 (or a
// negative value) disables the sweep.
func (c *Config) EffectiveSessionOfflineAfterSec() int {
	if c == nil || c.Session.OfflineAfterSec == nil {
		return DefaultSessionOfflineAfterSec
	}
	if *c.Session.OfflineAfterSec < 0 {
		return 0
	}
	return *c.Session.OfflineAfterSec
}

// EffectiveSessionProgressIntervalSec resolves the PostToolUse progress throttle.
func (c *Config) EffectiveSessionProgressIntervalSec() int {
	if c == nil || c.Session.ProgressIntervalSec == nil {
		return DefaultSessionProgressIntervalSec
	}
	if *c.Session.ProgressIntervalSec < 0 {
		return 0
	}
	return *c.Session.ProgressIntervalSec
}

// DefaultSessionTakeoverInputDelayMs is path B's priming delay when
// session.takeover_input_delay_ms is unset: a terminal that has stopped
// painting for 1.5s has drawn its prompt, and typing earlier would race the
// TUI's own startup output.
const DefaultSessionTakeoverInputDelayMs = 1500

// EffectiveSessionTakeoverInputDelayMs resolves path B's quiet window in
// milliseconds (see SessionConfig.TakeoverInputDelayMs).
func (c *Config) EffectiveSessionTakeoverInputDelayMs() int {
	if c == nil || c.Session.TakeoverInputDelayMs == nil {
		return DefaultSessionTakeoverInputDelayMs
	}
	return *c.Session.TakeoverInputDelayMs
}

// DefaultSessionTakeoverAliveSec is the takeover liveness window when
// session.takeover_alive_sec is unset.
const DefaultSessionTakeoverAliveSec = 120

// EffectiveSessionTakeoverAliveSec resolves the window in seconds; 0 = guard off.
func (c *Config) EffectiveSessionTakeoverAliveSec() int {
	if c == nil || c.Session.TakeoverAliveSec == nil {
		return DefaultSessionTakeoverAliveSec
	}
	if *c.Session.TakeoverAliveSec < 0 {
		return 0
	}
	return *c.Session.TakeoverAliveSec
}

// GovernanceConfig is the E17 global fallback for per-caller quotas (design
// §7.1). It applies to a caller only when that caller has not set its own
// override (CallerConfig.MaxConcurrentJobs / RateLimit). All fields default to 0
// = unlimited, so a config with no `governance` block keeps the legacy
// no-throttle behaviour.
type GovernanceConfig struct {
	// DefaultCallerMaxConcurrent caps how many jobs a caller may run at once when
	// the caller has no own MaxConcurrentJobs. 0 = unlimited.
	DefaultCallerMaxConcurrent int `yaml:"default_caller_max_concurrent,omitempty"`
	// DefaultRateLimit is the per-second submit rate (token-bucket refill) when the
	// caller has no own RateLimit. 0 = unlimited (no rate gating).
	DefaultRateLimit float64 `yaml:"default_rate_limit,omitempty"`
	// DefaultRateBurst is the token-bucket capacity when the caller has no own
	// RateBurst. <= 0 falls back to max(1, ceil(rate)) at use time (CallerRate).
	DefaultRateBurst int `yaml:"default_rate_burst,omitempty"`
	// RequireAnswerCapability was the switch for the answer permissions (interaction
	// answer/punt): on = only can_answer callers, off = every caller.
	//
	// DEPRECATED(v0.231): remove in v0.234. No longer decides anything: the first start of
	// v0.231 converted this switch's state into database grants (internal/authz
	// legacy_caps.go) and the key is only read by that one-time conversion. Delete it.
	RequireAnswerCapability bool `yaml:"require_answer_capability,omitempty"`
	// RequireAdminCapability was the switch for the admin permissions (config/project
	// edits): on = only root administrators, off = every caller.
	//
	// DEPRECATED(v0.231): remove in v0.234. No longer decides anything: the first start of
	// v0.231 converted this switch's state into database grants (internal/authz
	// legacy_caps.go) and the key is only read by that one-time conversion. Delete it.
	RequireAdminCapability bool `yaml:"require_admin_capability,omitempty"`
	// RequireAttachCapability was the switch for interactive attach (`job.attach`): on =
	// only can_attach callers, off = every caller.
	//
	// DEPRECATED(v0.231): remove in v0.234. No longer decides anything: the first start of
	// v0.231 converted this switch's state into database grants (internal/authz
	// legacy_caps.go) and the key is only read by that one-time conversion. Delete it.
	RequireAttachCapability bool `yaml:"require_attach_capability,omitempty"`
	// RequireTunnelCapability was the switch for tunnels (`tunnel.open`): on = only
	// can_tunnel callers, off = every caller.
	//
	// DEPRECATED(v0.231): remove in v0.234. No longer decides anything: the first start of
	// v0.231 converted this switch's state into database grants (internal/authz
	// legacy_caps.go) and the key is only read by that one-time conversion. Delete it.
	RequireTunnelCapability bool `yaml:"require_tunnel_capability,omitempty"`
	// AttachOrigins is the Origin allowlist for attach websocket requests.
	AttachOrigins []string `yaml:"attach_origins,omitempty"`
}

// MetricsConfig is the E16 Prometheus /metrics policy (design §6.2). It is a
// minimal additive block: an existing config with no `metrics` key keeps the
// endpoint enabled and unauthenticated (IsEnabled defaults nil→true).
type MetricsConfig struct {
	// Enabled gates the /metrics endpoint. Unset (nil) defaults to true; an
	// explicit enabled:false drops the route entirely.
	Enabled *bool `yaml:"enabled,omitempty"`
	// Token, when non-empty, requires `Authorization: Bearer <token>` on /metrics
	// (for environments that want authenticated scraping). Empty = no auth.
	Token string `yaml:"token,omitempty"`
}

// IsEnabled reports whether the /metrics endpoint should be mounted. Unset (nil)
// defaults to true; an explicit enabled:false disables it.
func (m MetricsConfig) IsEnabled() bool { return m.Enabled == nil || *m.Enabled }

// MetricsExposureWarning explains why /metrics is readable by anyone who can reach the
// server: it is enabled, needs no token and server.addr is not a loopback address. The
// series carry caller / project / agent / runner labels. "" = nothing to warn about.
func (c *Config) MetricsExposureWarning() string {
	if c == nil || !c.Server.Metrics.IsEnabled() || strings.TrimSpace(c.Server.Metrics.Token) != "" {
		return ""
	}
	addr := c.Server.Addr
	if addr == "" {
		addr = DefaultAddr
	}
	if isLoopbackListenAddr(addr) {
		return ""
	}
	return fmt.Sprintf("/metrics is enabled without a token and server.addr %q is not a loopback address: anyone who can reach "+
		"the server can read job counters labelled with caller / project / agent / runner "+
		"(set server.metrics.token, set server.metrics.enabled: false, or listen on 127.0.0.1)", addr)
}

// isLoopbackListenAddr reports whether a listen address binds loopback only
// (127.0.0.0/8, ::1 or localhost). An empty host (":8765") listens everywhere.
func isLoopbackListenAddr(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	host = strings.Trim(strings.ToLower(strings.TrimSpace(host)), "[]")
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// NotificationConfig is the E14 webhook outbound policy (design §5.5/§5.7). It
// holds every configured webhook target plus the shared outbound-safety knobs:
// AllowHosts is the host allowlist a webhook URL must match, AllowHTTP relaxes
// the https-only default (for local testing only), and MaxAttempts caps the
// retry backoff. The delivery sweeper only runs when this is non-nil AND has at
// least one webhook (see serve startDeliveryLoop).
type NotificationConfig struct {
	Webhooks []WebhookConfig `yaml:"webhooks,omitempty"`
	// MaxTextRunes is the default rune budget for IM message bodies. Values <= 0
	// use DefaultMaxTextRunes; a webhook can override it with its own positive value.
	MaxTextRunes int `yaml:"max_text_runes,omitempty"`
	// IntervalSec controls the delivery sweep cadence. <=0 keeps the existing
	// 15-second default and is read by the serve loop on every timer reset.
	IntervalSec int      `yaml:"interval_sec,omitempty"`
	AllowHosts  []string `yaml:"allow_hosts,omitempty"`  // outbound host allowlist (SR904)
	AllowHTTP   bool     `yaml:"allow_http,omitempty"`   // default false => https-only
	MaxAttempts int      `yaml:"max_attempts,omitempty"` // <= 0 => DefaultMaxAttempts
	// Enabled is the master switch for ALL outbound notification (S4, 2026-09-23).
	// A POINTER, nil = on: an operator pausing notification keeps the whole webhook
	// list in the file (turning it back on restores it), which deleting the list would
	// lose. false suppresses ENQUEUE only — deliveries already queued still drain, so
	// pausing cannot strand a row in `pending`.
	Enabled *bool `yaml:"enabled,omitempty"`
	// SessionReplyDelaySec is the quiet period before a continuous session's
	// awaiting_input state creates a notification. Nil uses 120 seconds; zero
	// disables this reminder.
	SessionReplyDelaySec *int `yaml:"session_reply_delay_sec,omitempty"`
	// ReminderAfterMin is how long a subject may stay in the 「等我」 list before the person is
	// reminded once more. Nil uses 30 minutes; zero turns the reminder off.
	ReminderAfterMin *int `yaml:"reminder_after_min,omitempty"`
	// Desktop is the OS-notification channel (gofer-3wce): the server pops a system
	// notification on the machine it runs on. A nil block means the channel is off —
	// a server must not start popping windows because it was upgraded.
	Desktop *DesktopNotifyConfig `yaml:"desktop,omitempty"`
}

// DesktopNotifyConfig is the desktop (OS notification) channel of the notification
// block: the server shows a system notification on ITS OWN machine for the events it
// subscribes to. The subscription fields mean exactly what a webhook's do (Events an
// empty filter = the channel's own default set, Projects empty = every project,
// Enabled nil = on), which is why one block can carry both channels' syntax.
type DesktopNotifyConfig struct {
	// Enabled pauses the channel without deleting its events / projects (nil = on).
	Enabled *bool `yaml:"enabled,omitempty"`
	// Events is the subscribed trigger set; empty means DefaultDesktopEvents.
	Events []string `yaml:"events,omitempty"`
	// Projects restricts the channel to those project keys (empty = all projects).
	Projects []string `yaml:"projects,omitempty"`
	// MergeSec is the coalescing window: same-type events inside it become ONE popup
	// ("3 个 job 等待批准"). Nil uses DefaultDesktopMergeSec; zero disables merging.
	MergeSec *int `yaml:"merge_sec,omitempty"`
}

// IsEnabled reports whether the desktop channel is on (nil block / nil switch = off
// for the block, on for the switch — see NotificationConfig.Desktop).
func (d *DesktopNotifyConfig) IsEnabled() bool { return d != nil && (d.Enabled == nil || *d.Enabled) }

// DefaultDesktopMergeSec is the coalescing window used when merge_sec is unset.
const DefaultDesktopMergeSec = 10

// EffectiveMergeSec returns the coalescing window in seconds, defaulting to
// DefaultDesktopMergeSec when unset; a configured 0 disables merging.
func (d *DesktopNotifyConfig) EffectiveMergeSec() int {
	if d == nil || d.MergeSec == nil {
		return DefaultDesktopMergeSec
	}
	if *d.MergeSec < 0 {
		return 0
	}
	return *d.MergeSec
}

// IsEnabled reports whether E14 webhook delivery is on for this notification block
// (nil/absent = on, matching the pointer's meaning).
func (n *NotificationConfig) IsEnabled() bool { return n == nil || n.Enabled == nil || *n.Enabled }

const DefaultSessionReplyDelaySec = 120

// DefaultReminderAfterMin is the 「等我」 reminder delay used when reminder_after_min is unset.
const DefaultReminderAfterMin = 30

// EffectiveReminderAfterMin returns the reminder delay in minutes; 0 = no reminder.
func (n *NotificationConfig) EffectiveReminderAfterMin() int {
	if n == nil || n.ReminderAfterMin == nil {
		return DefaultReminderAfterMin
	}
	if *n.ReminderAfterMin < 0 {
		return 0
	}
	return *n.ReminderAfterMin
}

const DefaultMaxTextRunes = 3000

func (n *NotificationConfig) EffectiveMaxTextRunes() int {
	if n == nil || n.MaxTextRunes <= 0 {
		return DefaultMaxTextRunes
	}
	return n.MaxTextRunes
}

func (n *NotificationConfig) EffectiveSessionReplyDelaySec() int {
	if n == nil || n.SessionReplyDelaySec == nil {
		return DefaultSessionReplyDelaySec
	}
	if *n.SessionReplyDelaySec < 0 {
		return 0
	}
	return *n.SessionReplyDelaySec
}

// WebhookConfig is one E14 outbound webhook target (design §5.5). Events is the
// subscribed trigger set (omit => the default set job.terminal + interaction.created);
// SecretEnv names the env var holding the HMAC secret (SR403, never inlined);
// Projects restricts the webhook to those project keys (omit => all projects).
// Webhook kinds (OBS-07a): the outbound adapter a webhook speaks. The list lives
// here, next to the yaml field it validates, because internal/notify imports
// this package (the reverse would be an import cycle).
const (
	WebhookKindGeneric  = "generic"
	WebhookKindDingTalk = "dingtalk"
	WebhookKindFeishu   = "feishu"
)

// ValidWebhookKind reports whether k names a supported adapter ("" = generic).
func ValidWebhookKind(k string) bool {
	switch strings.ToLower(strings.TrimSpace(k)) {
	case "", WebhookKindGeneric, WebhookKindDingTalk, WebhookKindFeishu:
		return true
	}
	return false
}

type WebhookConfig struct {
	URL string `yaml:"url,omitempty"`
	// MaxTextRunes overrides the notification-wide IM body rune budget when > 0.
	MaxTextRunes int      `yaml:"max_text_runes,omitempty"`
	Events       []string `yaml:"events,omitempty"`
	// SecretEnv names the env var holding the shared secret. Its meaning follows
	// Kind: generic → HMAC of the body in the X-Gofer-Signature header; dingtalk /
	// feishu → the bot's 加签 secret (empty when the bot uses keyword or IP
	// allow-list security instead).
	SecretEnv string   `yaml:"secret_env,omitempty"`
	Projects  []string `yaml:"projects,omitempty"`
	// Kind selects the outbound adapter (OBS-07a; see WebhookKind* / ValidWebhookKind): "" / generic keeps the original
	// `{event, job}` JSON contract; dingtalk / feishu render the provider's own bot
	// message so a group robot shows a readable card.
	Kind string `yaml:"kind,omitempty"`
	// Keyword is the bot's 自定义关键词 security setting (gofer-map1): DingTalk and
	// Feishu only accept a message whose title or text CONTAINS one of the robot's
	// keywords and refuse the rest with HTTP 200 + a business error. When the
	// rendered title and text carry none of it, gofer prefixes it to the title. Only
	// the IM kinds use it (a generic webhook has no such setting); 加签 is
	// secret_env and IP allow-list is configured on the provider side.
	Keyword string `yaml:"keyword,omitempty"`
	// Enabled pauses ONE target without deleting it (S4, 2026-09-23). A pointer,
	// nil = on: pausing a noisy robot keeps its url / secret_env / events, which
	// deleting the entry would lose. A paused webhook is skipped at MATCH time
	// (notify.MatchWebhooks), so no delivery row is created for it.
	Enabled *bool `yaml:"enabled,omitempty"`
}

func (w WebhookConfig) EffectiveMaxTextRunes(global int) int {
	if w.MaxTextRunes > 0 {
		return w.MaxTextRunes
	}
	if global > 0 {
		return global
	}
	return DefaultMaxTextRunes
}

// IsEnabled reports whether this webhook target is active (nil/absent = on).
func (w WebhookConfig) IsEnabled() bool { return w.Enabled == nil || *w.Enabled }

// DefaultMaxAttempts is the delivery retry cap used when NotificationConfig
// .MaxAttempts is unset (<= 0): the backoff table has 5 steps, so 6 attempts
// (initial + 5 retries) exhausts it before the delivery is marked failed.
const DefaultMaxAttempts = 6

// EffectiveMaxAttempts returns the configured retry cap, defaulting to
// DefaultMaxAttempts when unset (<= 0).
func (n *NotificationConfig) EffectiveMaxAttempts() int {
	if n != nil && n.MaxAttempts > 0 {
		return n.MaxAttempts
	}
	return DefaultMaxAttempts
}

// RunnerProbeConfig is the YAML form of the peer-http health-probe policy (C6/P4
// §6). Both fields default when <= 0: 30s interval, 5s per-probe timeout. It is a
// pure additive block — an existing config with no runner_probe key probes at the
// defaults.
type RunnerProbeConfig struct {
	IntervalSeconds int `yaml:"interval_seconds,omitempty"`
	TimeoutSeconds  int `yaml:"timeout_seconds,omitempty"`
}

// ProbeInterval returns the peer-http probe cadence, defaulting to 30s when the
// configured interval is <= 0.
func (p RunnerProbeConfig) ProbeInterval() time.Duration {
	if p.IntervalSeconds > 0 {
		return time.Duration(p.IntervalSeconds) * time.Second
	}
	return 30 * time.Second
}

// ProbeTimeout returns the per-probe timeout, defaulting to 5s when the
// configured timeout is <= 0.
func (p RunnerProbeConfig) ProbeTimeout() time.Duration {
	if p.TimeoutSeconds > 0 {
		return time.Duration(p.TimeoutSeconds) * time.Second
	}
	return 5 * time.Second
}

// WorkerAuthConfig registers one legitimate worker identity on the server side
// (ws-worker §7 / review #1). Token is the literal bearer token; TokenEnv reads
// it from the named environment variable instead (so the secret stays out of the
// config file). The worker_id (the map key) is used as the caller id for jobs it
// runs. Labels are display/scheduling hints only (WP4 auto-scheduling).
//
// TokenHash is the hex sha256 of the token, the only form an entry stored in the
// database holds (never the plaintext, same scheme as job tokens and stored users). A
// file entry may keep a literal Token or TokenEnv exactly as before; when Token is set it
// wins over TokenHash.
type WorkerAuthConfig struct {
	Token     string   `yaml:"token,omitempty"`
	TokenEnv  string   `yaml:"token_env,omitempty"`
	TokenHash string   `yaml:"token_hash,omitempty"`
	Labels    []string `yaml:"labels,omitempty"`
}

// CallerConfig identifies one authenticated submitter (C2). Token is the literal
// bearer token; TokenEnv reads it from the named environment variable instead
// (so secrets stay out of the config file). ID is recorded on the caller's jobs.
type CallerConfig struct {
	ID string `yaml:"id,omitempty"`
	// Name is an optional display name (e.g. `admin` for the main-token caller `default`).
	// Display only: the id stays the identity recorded on jobs, grants and audit lines, and
	// no permission decision reads the name. Trimmed on load; when non-empty it must be
	// unique across callers (case-insensitive) and at most MaxCallerNameLen characters.
	Name     string `yaml:"name,omitempty"`
	Token    string `yaml:"token,omitempty"`
	TokenEnv string `yaml:"token_env,omitempty"`
	// CanAnswer let this caller answer/punt interactions while
	// governance.require_answer_capability was enabled.
	//
	// DEPRECATED(v0.231): remove in v0.234. Only read by the one-time conversion into
	// database grants (`interaction.answer`, `job.review`, `job.wake.others`,
	// `session.reply.others` for `caller:<id>`); no longer decides anything.
	CanAnswer bool `yaml:"can_answer,omitempty"`
	// CanAdmin makes this caller a root administrator.
	//
	// can_admin is NOT deprecated: it is what names a root administrator (design §2),
	// which holds every permission and is the only subject that may manage grants.
	CanAdmin bool `yaml:"can_admin,omitempty"`
	// CanAttach let this caller attach to interactive sessions while
	// governance.require_attach_capability was enabled.
	//
	// DEPRECATED(v0.231): remove in v0.234. Only read by the one-time conversion into a
	// `job.attach` database grant for `caller:<id>`; no longer decides anything.
	CanAttach bool `yaml:"can_attach,omitempty"`
	// CanTunnel let this caller open TCP tunnels while governance required it.
	//
	// DEPRECATED(v0.231): remove in v0.234. Only read by the one-time conversion into a
	// `tunnel.open` database grant for `caller:<id>`; no longer decides anything.
	CanTunnel bool `yaml:"can_tunnel,omitempty"`
	// E17 per-caller quota overrides (design §7.1). Each 0/empty value falls back to
	// the server.governance default; if that is also 0 the dimension is unlimited
	// (向后兼容). A value > 0 wins over the governance default.
	MaxConcurrentJobs int     `yaml:"max_concurrent_jobs,omitempty"` // 同时在跑上限(信号量排队语义,超额排队不拒)
	RateLimit         float64 `yaml:"rate_limit,omitempty"`          // 每秒提交请求数(令牌桶速率); 0 = 不限
	RateBurst         int     `yaml:"rate_burst,omitempty"`          // 桶容量(突发); <=0 时取 max(1, ceil(RateLimit))
	// Ceiling is the upper bound (上限) of what this caller may reach: which projects,
	// runners, workers and agents it may use, whether it may run exec jobs, whether it
	// may write global memory, and whether it is read-only. nil (the key absent) means
	// NO ceiling — the caller keeps exactly the permissions it has without one.
	//
	// A ceiling only ever SUBTRACTS: the caller's effective range is its permissions
	// ∩ the ceiling, and the dimensions left out of the block are resolved strictly
	// (see CallerCeiling). The sub-tree is decoded strictly (an unknown key fails the
	// load) and an empty `ceiling: {}` is refused, because a ceiling that restricts
	// nothing is a trap: it reads as if the caller had been limited.
	Ceiling *CallerCeiling `yaml:"ceiling,omitempty"`

	// Source records where this caller came from: the zero value is the configuration
	// FILE (every file-declared entry, and every fixture, keeps it), CallerSourceDB marks a
	// caller merged in from the auth_callers table. Runtime-only: never (de)serialized, and
	// the write path projects the file callers back out before a save (fileProjection).
	Source string `yaml:"-" json:"source,omitempty"`
	// TokenHash is the hex sha256 of a STORED caller's token (the plaintext lives only in
	// the creation/rotation response). Empty for a file caller, whose Token / TokenEnv is
	// the source of truth.
	TokenHash string `yaml:"-" json:"-"`
	// TokenHint is `gct_…` plus the last four characters of a stored caller's token, for a
	// list that can tell two tokens apart without showing either.
	TokenHint string `yaml:"-" json:"token_hint,omitempty"`
	// Disabled marks a stored caller that was disabled: it stays in the snapshot (its
	// ceiling keeps bounding the jobs it already started) but must not authenticate, and no
	// new job may run under it (Config.OwnerBlocked).
	Disabled bool `yaml:"-" json:"disabled,omitempty"`
	// ExpiresAt is when a stored caller's token stops authenticating (unix seconds; 0 = never).
	// The caller stays in the snapshot after that — the server refuses its requests (401,
	// token_expired) — so the ceiling keeps bounding what it started. A file caller never
	// expires.
	ExpiresAt int64 `yaml:"-" json:"-"`
}

// MaxCallerNameLen caps a caller display name, in characters.
const MaxCallerNameLen = 64

// CallerNames maps caller id to its display name for every caller that declares one. The
// main-token caller `default` gets its name from the `id: default` entry like any other.
// Callers without a name are absent (display falls back to the id).
func (sc *ServerConfig) CallerNames() map[string]string {
	if sc == nil {
		return nil
	}
	out := map[string]string{}
	for _, cc := range sc.Callers {
		if name := strings.TrimSpace(cc.Name); name != "" && cc.ID != "" {
			out[cc.ID] = name
		}
	}
	return out
}

// CallerName returns the display name of callerID, or "" when it has none.
func (sc *ServerConfig) CallerName(callerID string) string {
	if sc == nil || callerID == "" {
		return ""
	}
	for _, cc := range sc.Callers {
		if cc.ID == callerID {
			return strings.TrimSpace(cc.Name)
		}
	}
	return ""
}

// CallerConcurrencyLimit resolves the effective per-caller concurrent-jobs cap
// (E17, design §7.2): the caller's own MaxConcurrentJobs (> 0) wins, else the
// server.governance default, else 0 (unlimited). An empty callerID skips the
// per-caller lookup and uses the governance default directly.
func (sc *ServerConfig) CallerConcurrencyLimit(callerID string) int {
	if callerID != "" {
		for _, cc := range sc.Callers {
			if cc.ID == callerID && cc.MaxConcurrentJobs > 0 {
				return cc.MaxConcurrentJobs
			}
		}
	}
	return sc.Governance.DefaultCallerMaxConcurrent
}

// CallerCanAdmin reports whether callerID has the can_admin capability bit.
// The governance gate itself is checked by callers of this helper.
func (sc *ServerConfig) CallerCanAdmin(callerID string) bool {
	if callerID != "" {
		for _, cc := range sc.Callers {
			if cc.ID == callerID {
				return cc.CanAdmin
			}
		}
	}
	return false
}

// RootAdminCallers returns the caller ids the configuration names as root
// administrators: every declared user-class caller with `can_admin: true`, in
// declaration order, without duplicates. It does NOT include the implicit
// `default` caller of a single-token deployment — HasRootAdmin covers that case,
// and authz.Derive adds the id when the deployment really has that token.
//
// Root administrator (design §2): holds every permission and is the only subject
// that may manage grants, independent of the governance switches; the web cannot
// revoke it. can_admin stays the operator's key for this — it is the one capability
// bit the permission catalog does not deprecate.
func (sc *ServerConfig) RootAdminCallers() []string {
	if sc == nil {
		return nil
	}
	var out []string
	seen := make(map[string]struct{}, len(sc.Callers))
	for _, cc := range sc.Callers {
		if cc.ID == "" || !cc.CanAdmin {
			continue
		}
		if _, dup := seen[cc.ID]; dup {
			continue
		}
		seen[cc.ID] = struct{}{}
		out = append(out, cc.ID)
	}
	return out
}

// HasRootAdmin reports whether the deployment has a root administrator at all:
// a declared caller with `can_admin: true`, or — in a single-token deployment that
// declares no callers (the `default` caller is the legacy server token) — that
// implicit one (design §2「根管理员」).
//
// An allow_empty_token deployment that declares no callers has NO root
// administrator (design §3): the only caller there is the empty anonymous id, which
// is not an administration identity, so nothing would be able to manage grants (the
// permission page is read-only). A deployment that declares callers keeps its
// can_admin root even with the flag set — the flag is ignored once a caller can be
// resolved, and dropping that root would take the root-only operations away from a
// deployment that has them today.
//
// This is the rule the loader applies in place of「至少一个调用方带对应能力位」
// (design §3「loader 规则」) and the rule authz.Derive derives the root set from.
func (sc *ServerConfig) HasRootAdmin() bool {
	if sc == nil {
		return false
	}
	if len(sc.RootAdminCallers()) > 0 {
		return true
	}
	// Only the FILE decides, and only the file's entries count: a caller stored in the
	// database is never a root administrator (its can_admin is always false), and it must
	// not make a deployment that declares no file caller look like one that does — the
	// implicit `default` root is exactly the single-token deployment with no callers in the
	// file.
	return len(sc.FileCallers()) == 0 && !sc.AllowEmptyToken
}

// CallerRate resolves the effective per-caller submit rate (E17, design §7.3):
// the caller's own RateLimit (> 0) wins, else the governance DefaultRateLimit,
// else 0 (no rate gating). burst follows the same caller→governance precedence;
// when the resolved burst is <= 0 (and rps > 0) it defaults to max(1, ceil(rps))
// so a configured rate always has a usable bucket. An empty callerID uses the
// governance defaults directly.
func (sc *ServerConfig) CallerRate(callerID string) (rps float64, burst int) {
	if callerID != "" {
		for _, cc := range sc.Callers {
			if cc.ID == callerID {
				if cc.RateLimit > 0 {
					rps = cc.RateLimit
				}
				if cc.RateBurst > 0 {
					burst = cc.RateBurst
				}
				break
			}
		}
	}
	if rps <= 0 {
		rps = sc.Governance.DefaultRateLimit
	}
	if burst <= 0 {
		burst = sc.Governance.DefaultRateBurst
	}
	if rps <= 0 {
		return 0, 0 // no rate gating; burst is irrelevant.
	}
	if burst <= 0 {
		burst = int(math.Ceil(rps))
		if burst < 1 {
			burst = 1
		}
	}
	return rps, burst
}

// IsWebEnabled reports whether the web console should be mounted. Unset (nil)
// defaults to true; an explicit web_enabled:false disables it.
func (sc ServerConfig) IsWebEnabled() bool { return sc.WebEnabled == nil || *sc.WebEnabled }

// StorageConfig holds defaults for the per-project exchange/result subdirs and
// an optional global store root. When Root is empty (default), each project
// stores results under its own exchange subdir; when Root is set it becomes a
// global store keyed by project (see ResultBaseDir in internal/project).
type StorageConfig struct {
	DefaultExchangeSubdir string `yaml:"default_exchange_subdir,omitempty"`
	DefaultResultSubdir   string `yaml:"default_result_subdir,omitempty"`
	Root                  string `yaml:"root,omitempty"`
	// DBPath is the optional explicit path to the SQLite metadata database. When
	// empty it is resolved by ResolveDBPath from Root / the config dir.
	DBPath string `yaml:"db_path,omitempty"`
	// Retention bounds how many terminal jobs (and their logs) are kept; the
	// periodic prune in serve enforces it. Unset (all fields <= 0) disables prune.
	Retention RetentionConfig `yaml:"retention,omitempty"`
	// MailRetentionDays is the mailbox's own 保存期 (设计 2026-10-16「默认数值」): a
	// TERMINAL letter (delivered / answered / expired / failed / cancelled) older than
	// this is deleted by the serve prune loop; a pending / delivering / held letter is
	// kept whatever its age. Unset (0) takes mailRetentionDefaultDays; a negative value
	// keeps letters forever.
	MailRetentionDays int `yaml:"mail_retention_days,omitempty"`
	// AttachmentRetentionDays is how long an uploaded workbench image is kept (sent or not);
	// the serve prune loop deletes the expired ones. Unset (0) takes
	// DefaultAttachmentRetentionDays (14); a negative value keeps attachments forever.
	AttachmentRetentionDays int        `yaml:"attachment_retention_days,omitempty"`
	Cast                    CastConfig `yaml:"cast,omitempty"`
}

// mailRetentionDefaultDays is the mailbox's default 保存期 (设计「默认数值」: 90 days, the same
// retention the permission audit uses).
const mailRetentionDefaultDays = 90

// MailRetention converts MailRetentionDays into the retention window of the serve prune loop: 0
// takes the default (90 days), a negative value disables the sweep (0 duration, keep forever).
func (s StorageConfig) MailRetention() time.Duration {
	days := s.MailRetentionDays
	if days == 0 {
		days = mailRetentionDefaultDays
	}
	if days < 0 {
		return 0
	}
	return time.Duration(days) * 24 * time.Hour
}

const castDefaultTTLHours = 24
const castMaxTTLHours = 168 // 7d 上限

// castPlaintextMaxTTLHours caps plaintext (unencrypted) cast retention: a
// plaintext recording may carry keystrokes (tokens/passwords), so it is only
// allowed a short TTL. Reuses castDefaultTTLHours (24h). Longer retention
// requires encryption (loader combination check, D-P3-5 / K4).
const castPlaintextMaxTTLHours = castDefaultTTLHours

// castMinSecretBytes is the minimum decoded length of the cast encryption key
// (256-bit) — HKDF is NOT a password KDF, so a short passphrase must be
// rejected. The decode+length check runs at serve start (T4, D-P3-4); this
// constant is placed here so both loader and serve share one source of truth.
const castMinSecretBytes = 32

type CastConfig struct {
	// Enabled turns cast recording on. It defaults to false (opt-in, G023): an
	// existing config that never wrote `enabled` decodes to false, records
	// nothing and stays zero-regression. It is the single "is recording on"
	// predicate (handler sink, prune-loop gate, recording_uri) — RetentionTTLHours
	// no longer expresses "disabled".
	Enabled           bool                 `yaml:"enabled,omitempty"`
	RetentionTTLHours int                  `yaml:"retention_ttl_hours,omitempty"` // 0=用默认 24（仅 Enabled 时）
	Encryption        CastEncryptionConfig `yaml:"encryption,omitempty"`
}

type CastEncryptionConfig struct {
	Enabled bool   `yaml:"enabled,omitempty"`
	KeyEnv  string `yaml:"key_env,omitempty"` // 从环境变量取 key，不进项目文件
}

// RetentionConfig is the YAML form of the job retention policy enforced by the
// serve prune loop (design §13 SP5). All fields default to 0 (disabled): with no
// retention configured the server never prunes (zero behaviour change).
type RetentionConfig struct {
	// MaxAgeDays, when > 0, prunes terminal jobs older than this many days.
	MaxAgeDays int `yaml:"max_age_days,omitempty"`
	// MaxCount, when > 0, keeps only the newest MaxCount terminal jobs.
	MaxCount int `yaml:"max_count,omitempty"`
	// IntervalMinutes is the prune cadence; <= 0 falls back to a default (60m) in
	// the serve loop. Only consulted when MaxAgeDays or MaxCount is > 0.
	IntervalMinutes int `yaml:"prune_interval_minutes,omitempty"`
	// WorkflowMaxAgeDays is the INDEPENDENT workflow retention age (P1, design §5.4
	// / D22): when > 0, terminal workflows (done/failed/cancelled) older than this
	// many days are pruned along with their step-jobs and workflow_events. When 0 it
	// falls back to MaxAgeDays (WorkflowMaxAge), so a single job age policy also
	// bounds workflows; set it explicitly to keep workflows longer/shorter than jobs.
	WorkflowMaxAgeDays int `yaml:"workflow_max_age_days,omitempty"`
}

// Enabled reports whether any retention bound is set (so the serve prune loop
// should run). The interval alone does not enable prune. Workflow retention rides
// the same loop, so WorkflowMaxAgeDays also enables it (a config that only sets
// workflow retention still runs the prune loop).
func (r RetentionConfig) Enabled() bool {
	return r.MaxAgeDays > 0 || r.MaxCount > 0 || r.WorkflowMaxAgeDays > 0
}

// WorkflowMaxAge converts the effective workflow retention age into a Duration: the
// explicit WorkflowMaxAgeDays when > 0, else a fallback to MaxAgeDays (jobs). 0
// days => 0 (no workflow age bound). The job package maps this onto a
// jobstore.WorkflowRetentionPolicy (config stays jobstore-free).
func (r RetentionConfig) WorkflowMaxAge() time.Duration {
	days := r.WorkflowMaxAgeDays
	if days <= 0 {
		days = r.MaxAgeDays
	}
	if days > 0 {
		return time.Duration(days) * 24 * time.Hour
	}
	return 0
}

// MaxAge converts MaxAgeDays into a time.Duration (0 days => 0, i.e. no age
// bound). The job package maps this onto a jobstore.RetentionPolicy — config
// stays free of a jobstore dependency so it remains a leaf imported everywhere.
func (r RetentionConfig) MaxAge() time.Duration {
	if r.MaxAgeDays > 0 {
		return time.Duration(r.MaxAgeDays) * 24 * time.Hour
	}
	return 0
}

// PruneInterval returns the prune cadence, defaulting to 60 minutes when the
// configured interval is <= 0.
func (r RetentionConfig) PruneInterval() time.Duration {
	if r.IntervalMinutes > 0 {
		return time.Duration(r.IntervalMinutes) * time.Minute
	}
	return 60 * time.Minute
}

// ProjectConfig describes a single registered project. ExchangeSubdir and
// ResultSubdir may be empty; they fall back to the storage defaults at resolve
// time (see ResolvedExchangeSubdir/ResolvedResultSubdir).
type ProjectConfig struct {
	HostPath       string   `yaml:"host_path,omitempty"`
	DirLockMode    string   `yaml:"dir_lock_mode,omitempty"`
	ContainerPath  string   `yaml:"container_path,omitempty"`
	ExchangeSubdir string   `yaml:"exchange_subdir,omitempty"`
	ResultSubdir   string   `yaml:"result_subdir,omitempty"`
	DefaultAgent   string   `yaml:"default_agent,omitempty"`
	AllowedAgents  []string `yaml:"allowed_agents,omitempty"`
	// Skills are the skills every job of THIS project mounts (JOB-10 §一.3), unioned
	// with server.skills, the agent's own list and the job's `--skill` names. This is
	// the level that binds a repository's own conventions ("how to edit files in this
	// tree") without every caller repeating them, and it is additive like the other
	// levels: a project never REMOVES a server-wide skill (`--no-skills` on the job is
	// the only off switch). See Config.EffectiveSkills.
	Skills []string `yaml:"skills,omitempty"`
	// ReadDirs are project-default directories made available read-only to jobs.
	ReadDirs []string `yaml:"read_dirs,omitempty"`
	// MCP lists the registry MCP servers this project's jobs get (MCP-06), unioned
	// with server.mcp, the agent's list and the job's --mcp names.
	MCP []string `yaml:"mcp,omitempty"`
	// Secrets lists the secrets (top-level `secrets`) this project's jobs may ask for
	// with `job run --secret` (JOB-06②). File-only, like the registry.
	Secrets []string `yaml:"secrets,omitempty"`
	// Delivery hands a worktree job's branch over once it is done (or accepted):
	// merge / push / pull request (GIT-02). nil = never (the default).
	Delivery *DeliveryConfig `yaml:"delivery,omitempty"`
	// Rules are the MANDATORY rules of THIS project (JOB-06①): the constraints that
	// only make sense in this repository (its layout, its test command, its review
	// etiquette). Unioned with server.rules, the agent's own list and `--rule`; a
	// project never removes a server-wide rule (only `--no-rules` turns them off).
	// The repository may also carry `.gofer/RULES.md`, which is auto-included as
	// `project:<key>` AFTER these bindings — no registration needed. See
	// Config.EffectiveRules.
	Rules []string `yaml:"rules,omitempty"`
	// TrackerPrime (gofer-krzy) decides which tracker the `tracker-prime` rule a job
	// is injected with speaks for, and how far the search for it goes:
	//
	//   - "nearest" (the default): the nearest ancestor `.gofer/tracker`, whatever
	//     repository it sits in. A workspace's projects are related and share the
	//     workspace tracker's rules and memories; a nested checkout without a
	//     tracker of its own uses the workspace's;
	//   - "repo": the tracker of the git repository the job's cwd belongs to — the
	//     search never leaves that repository, so a nested checkout without a
	//     `.gofer/tracker` of its own is injected NOTHING from the outer workspace
	//     (for the few projects that must stay isolated);
	//   - "off": no tracker-prime section at all. `gofer repo prime` is unaffected:
	//     that is an explicit command, not an injection.
	//
	// Inside the tracker that IS used, memories are selected by the job's cwd exactly
	// like the session-opening prime (a rule whose `when.paths` do not cover that cwd
	// is not injected in full, and the index lists only memories that apply).
	// See EffectiveTrackerPrime.
	TrackerPrime string `yaml:"tracker_prime,omitempty"`
	// AgentFallbacks overrides an agent's fallback_agents list for THIS project
	// (SUP-01 P3): keyed by the failing agent, the value is the ordered candidate
	// list. A key present here REPLACES the agent-level list (it does not merge), so
	// a project can narrow, reorder or disable (empty list) a transfer per agent.
	AgentFallbacks map[string][]string `yaml:"agent_fallbacks,omitempty"`
	// AllowInteractive is the project's interactive-job switch (AGT-02 §2) and the
	// ONLY project-level gate: the removed legacy narrowing list has no successor, and a
	// project that wants to exclude an agent simply gives it no interactive mode. It is a
	// pointer so "unset" stays distinguishable from an explicit false: an explicit
	// allow_interactive:false must keep interactive jobs rejected, and nil (the zero
	// value of a project built in code, e.g. by the worker
	// policy projection) reads as false, never as "inherit". See IsInteractiveAllowed.
	AllowInteractive *bool    `yaml:"allow_interactive,omitempty"`
	AllowedRunners   []string `yaml:"allowed_runners,omitempty"`
	AllowExec        bool     `yaml:"allow_exec,omitempty"`
	// JobEnvAllow names environment variables this project's jobs DO inherit, even
	// though the server's denylist (SEC-01, server.job_env_denylist + the built-in
	// credential keys) would strip them. It is the one deliberate way to keep the old
	// "jobs see the process environment" behaviour for a project — a script that needs
	// its own credential must be given one explicitly rather than inheriting the
	// server's. Every job that actually keeps such a key records `job.env_allowed`,
	// so the allowance is visible on the job rather than only in the config file.
	JobEnvAllow []string `yaml:"job_env_allow,omitempty"`
	// MaxConcurrentJobs caps this project's simultaneously RUNNING jobs (0 = no cap).
	MaxConcurrentJobs int `yaml:"max_concurrent_jobs,omitempty"`
	// Budget is the default spend ceiling of every job in THIS project (N2 §B GATE-02),
	// layered over the agent's own and under the request's. See Config.EffectiveBudget.
	Budget *Budget `yaml:"budget,omitempty"`
	// MaxTimeoutSec overrides the job-timeout ceiling for THIS project (bd
	// h-aii-s9ck). 0/unset => inherit server.max_job_timeout_sec (or its default);
	// a non-zero value REPLACES it in EITHER direction — raising it above the
	// server value (one project runs 2h builds without lifting the ceiling for
	// everyone) or lowering it (a tenant that must not exceed 10m). See
	// Config.EffectiveMaxTimeoutSec, the single source of truth for the resolution.
	MaxTimeoutSec int `yaml:"max_timeout_sec,omitempty"`
	// CaptureDiff controls E12 git-diff capture (job-outcomes-audit, P3). YAML
	// accepts auto (the default, represented by nil), on, and off. The legacy bool
	// form remains readable for the G032 migration window: true == on, false == off.
	CaptureDiff *bool `yaml:"capture_diff,omitempty"`
	// OnUncommitted controls the GIT-01 agent-job guard. Empty defaults to warn.
	OnUncommitted string `yaml:"on_uncommitted,omitempty"`
	// UncommittedIgnore excludes cwd-relative paths from the GIT-01 result.
	UncommittedIgnore []string `yaml:"uncommitted_ignore,omitempty"`
	// NotifyEnabled gates E14 webhook delivery for this project (design §5.5). It
	// is a pointer so "unset" (nil) defaults to ENABLED while an explicit
	// notify_enabled:false suppresses all notification for the project's jobs
	// (no deliveries are enqueued). nil/true => notification on.
	NotifyEnabled *bool `yaml:"notify_enabled,omitempty"`
	// WorktreeDefault turns WT-01 managed worktrees ON for every job of this project
	// (a per-job --worktree is then redundant). The resolved decision rides the
	// request, so a worker executes exactly what the submitter decided.
	WorktreeDefault bool `yaml:"worktree_default,omitempty"`
	// Worktree tunes the managed worktree itself (WT-01 extension): its directory and
	// branch templates ({name} / {job_id}) and the directories to link in from the main
	// checkout. Nil = the current defaults (.worktrees/{name}, gofer/{job_id},
	// no links), so an existing project is unaffected. See ProjectWorktree.
	Worktree *ProjectWorktree `yaml:"worktree,omitempty"`
	// RequireReview (GATE-01 S3) turns人工验收 ON for every job of this project: a job
	// whose agent finishes normally parks in `needs_review` until a human accepts or
	// rejects it. A per-job --review is then redundant, and a workflow step may still
	// override it explicitly in either direction (StepSpec.Review). Default off, so
	// upgrading never strands a project's jobs on a human.
	RequireReview bool `yaml:"require_review,omitempty"`
	// ScopeDiscipline (gofer-3nxa.3) decides whether a batch agent job of this project
	// gets the 「交付约定」 section appended to its prompt (stay in scope; write what
	// you found but did not touch into 「## 发现但不碰」): auto (the default) = only
	// plan-todo jobs, review-gated jobs and jobs carrying acceptance or scope; on =
	// every non-exec batch agent job; off = never. See EffectiveScopeDiscipline.
	ScopeDiscipline string `yaml:"scope_discipline,omitempty"`
	// KnowledgeCapture (gofer-3nxa.2) decides whether the 「交付约定」 section also asks
	// the agent for a 「## 可复用经验」 report section, which the server turns into
	// memory candidates a person accepts or rejects. Same modes and the same auto
	// coverage as ScopeDiscipline. See EffectiveKnowledgeCapture.
	KnowledgeCapture string `yaml:"knowledge_capture,omitempty"`
	// Language overrides the language of the text gofer generates for THIS
	// project's jobs and sessions (prompt sections, delivery request body):
	// `auto`, `en` or `zh-CN`, aliases normalized on load. Empty = server.language;
	// `auto` = the server machine's system language, else en.
	// See Config.LanguageFor.
	Language string `yaml:"language,omitempty"`
	// Approval is the project's run-time approval gate (GATE-01 §1): how an
	// acp-agent's session/request_permission is answered. Nil means the defaults,
	// and the default mode is off (= the pre-GATE behaviour: the agent's own
	// permission handling decides, gofer auto-allows) so upgrading cannot strand
	// existing jobs on a human. See ApprovalPolicy.
	Approval *ApprovalConfig `yaml:"approval,omitempty"`
	// Verify is the project's DEFAULT verify step (SUP-01 B): an argv run after the
	// agent finishes normally, on the executing machine, in the job's cwd/env — the
	// machine-checkable acceptance an agent's own report cannot provide. It applies
	// to every job of the project unless the caller passes --no-verify, and it needs
	// allow_exec (the argv comes from the submitter, the same trust surface as an
	// exec job's). Empty = no default. See JobRequest.Verify.
	Verify []string `yaml:"verify,omitempty"`
	// VerifyTimeoutSec bounds that step (SUP-01 B): 0/unset => DefaultVerifyTimeoutSec.
	// It is independent of the job's own timeout — a hung test suite must not be able
	// to eat the agent's whole budget — and a step that exceeds it fails the job.
	VerifyTimeoutSec int `yaml:"verify_timeout_sec,omitempty"`
	// Retry is this project's default job retry policy (R2/AUTO-03, design §二.2): it
	// applies to every job of the project, overriding agents.<k>.retry and
	// server.retry (a nearer layer still wins: JobRequest.Retry / `job run --retry`).
	// Nil = the project says nothing. An explicit `max_attempts: 1` here switches
	// retry OFF for the project even when the server default enables it. See
	// Config.EffectiveRetryPolicy.
	Retry *RetryPolicy `yaml:"retry,omitempty"`
	// ContinueMaxChain limits how many times one agent session is handed on from a plan
	// item to the next (todo continue_from): when the chain reaches it, the next item
	// starts a fresh session. Nil/unset => DefaultContinueMaxChain; 0 => unlimited;
	// at most MaxContinueMaxChain. A pointer so "unset" and "0" stay distinct.
	ContinueMaxChain *int `yaml:"continue_max_chain,omitempty"`
	// Stage tunes the stage flow of this project's work items (stage.go). Nil = the
	// defaults: enabled, verified by the `verify` workflow template.
	Stage *ProjectStage `yaml:"stage,omitempty"`
}

// UnmarshalYAML accepts the string capture_diff modes while keeping the public
// *bool field and wire/policy compatibility intact. "auto" deliberately maps to
// nil: absence and explicit auto have the same runtime semantics.
func (p *ProjectConfig) UnmarshalYAML(data []byte) error {
	type plain ProjectConfig
	var raw map[string]any
	if err := yaml.Unmarshal(data, &raw); err != nil {
		return err
	}
	value, present := raw["capture_diff"]
	delete(raw, "capture_diff")
	b, err := yaml.Marshal(raw)
	if err != nil {
		return err
	}
	var decoded plain
	if err := yaml.Unmarshal(b, &decoded); err != nil {
		return err
	}
	*p = ProjectConfig(decoded)
	if !present {
		return nil
	}
	v, err := decodeCaptureDiff(value)
	if err != nil {
		return err
	}
	p.CaptureDiff = v
	return nil
}

// decodeCaptureDiff parses capture_diff: auto, on or off. The old boolean spelling
// (capture_diff: true / false as a YAML boolean) is refused with the replacement named.
func decodeCaptureDiff(value any) (*bool, error) {
	switch v := value.(type) {
	case nil:
		return nil, nil
	case string:
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "", "auto":
			return nil, nil
		case "on", "true":
			on := true
			return &on, nil
		case "off", "false":
			off := false
			return &off, nil
		default:
			return nil, fmt.Errorf("capture_diff must be auto, on, or off (got %q)", v)
		}
	case bool:
		return nil, fmt.Errorf("capture_diff no longer accepts a boolean; use capture_diff: %s (auto|on|off)", map[bool]string{true: "on", false: "off"}[v])
	default:
		return nil, fmt.Errorf("capture_diff must be auto, on, or off (got %T)", value)
	}
}

// ApprovalConfig is a project's approval gate for ACP permission requests
// (docs/design/2026-09-17-acp-agent-and-approval-gate-design.md §二.1).
//
// It only applies to acp-agent jobs: the ACP `session/request_permission` request is
// the gate's input. `mode` decides — off auto-allows exactly as S0 did, ask asks a
// human unless the tool call's kind is auto_allowed, strict asks for everything.
// An agent may only TIGHTEN this (Config.EffectiveApproval).
type ApprovalConfig struct {
	// Mode is off|ask|strict ("" => off).
	Mode string `yaml:"mode,omitempty"`
	// AutoAllowKinds lists the ACP ToolKinds approved without asking under mode=ask
	// ("" => DefaultApprovalAutoAllowKinds).
	AutoAllowKinds []string `yaml:"auto_allow_kinds,omitempty"`
	// AskKinds lists the ACP ToolKinds that always ask ("" => DefaultApprovalAskKinds).
	// It takes precedence over AutoAllowKinds, so a kind in both lists asks.
	AskKinds []string `yaml:"ask_kinds,omitempty"`
	// AutoAllowTools lists the tool NAMES approved without asking under mode=ask ("" =>
	// DefaultApprovalAutoAllowTools: gofer's own read-only MCP tools plus the steward's
	// advice-only ones). An entry is matched case-insensitively against the name a
	// permission request carries, bare (gofer_today_advise) or MCP-qualified
	// (mcp__gofer__gofer_today_advise), so a tool from ANY MCP server can be named —
	// except that a name gofer's registry knows (gofer_*) only counts when the request
	// really came from gofer's own MCP server (the runner decides that; a look-alike from
	// another server is not the tool the operator listed).
	AutoAllowTools []string `yaml:"auto_allow_tools,omitempty"`
	// AskTools lists the tool NAMES that always ask ("" => empty). It takes precedence
	// over AutoAllowTools, so a tool in both lists asks.
	AskTools []string `yaml:"ask_tools,omitempty"`
	// TimeoutSec bounds how long a pending approval waits for an answer ("" / <=0 =>
	// DefaultApprovalTimeoutSec). The job's own timeout still applies on top.
	TimeoutSec int `yaml:"timeout_sec,omitempty"`
	// OnTimeout is reject|allow — what the agent is told when nobody answers in time
	// ("" => reject).
	OnTimeout string `yaml:"on_timeout,omitempty"`
	// RememberAllowAlways makes a human's allow_always answer cover the SAME tool
	// kind for the rest of the job, so one approval does not become twenty prompts.
	// A pointer so "unset" defaults to true while an explicit false asks every time.
	RememberAllowAlways *bool `yaml:"remember_allow_always,omitempty"`
}

// Approval modes (ApprovalConfig.Mode, ACPConfig.PermissionPolicy).
const (
	// ApprovalOff auto-allows every permission request (the S0 behaviour, and the
	// default: upgrading gofer must not park every job on a human).
	ApprovalOff = "off"
	// ApprovalAsk auto-allows the auto_allow_kinds and asks a human for the rest.
	ApprovalAsk = "ask"
	// ApprovalStrict asks a human for every permission request.
	ApprovalStrict = "strict"
	// ApprovalAutoAllow is the AGENT-level spelling of "no tightening"
	// (agents.<key>.acp.permission_policy). It is deliberately distinct from
	// ApprovalOff at the agent level: an agent may never turn the gate OFF, only
	// decline to raise it.
	ApprovalAutoAllow = "auto_allow"
)

// Approval on-timeout outcomes (ApprovalConfig.OnTimeout).
const (
	// ApprovalOnTimeoutReject answers a timed-out request with a reject option (or a
	// cancellation when the agent offers none) — the default: an unanswered request
	// must not become an approval.
	ApprovalOnTimeoutReject = "reject"
	// ApprovalOnTimeoutAllow answers a timed-out request with allow_once.
	ApprovalOnTimeoutAllow = "allow"
)

// DefaultApprovalTimeoutSec is how long a pending approval waits for an answer when
// the project does not say (30min — long enough for a human to notice the card, short
// enough that a forgotten job does not hold the agent forever).
const DefaultApprovalTimeoutSec = 1800

// Approval tool kinds approved/asked by default. Together they cover the whole ACP
// vocabulary; a kind in NEITHER list (a future protocol addition) asks.
var (
	// DefaultApprovalAutoAllowKinds are read-only, side-effect-free tool calls.
	DefaultApprovalAutoAllowKinds = []string{
		acp.ToolKindRead, acp.ToolKindSearch, acp.ToolKindThink, acp.ToolKindFetch,
	}
	// DefaultApprovalAskKinds are the kinds that mutate the workspace or run code.
	DefaultApprovalAskKinds = []string{
		acp.ToolKindEdit, acp.ToolKindDelete, acp.ToolKindMove,
		acp.ToolKindExecute, acp.ToolKindOther, acp.ToolKindSwitchMode,
	}
)

// DefaultApprovalAutoAllowTools are the tools approved without asking under mode=ask,
// by NAME: gofer's own read-only MCP tools plus the advice-only writes an ACP agent still
// reports as kind=other. Without them a steward asking gofer_work_list, or writing
// gofer_today_advise, parked on a human for every call. The list comes from
// internal/mcptools, so a new tool is classified in exactly one place.
var DefaultApprovalAutoAllowTools = mcptools.AutoApprovedTools()

// WithDefaults returns the policy with every unset field resolved, so a consumer
// (the runner) never has to know the defaults. Slices are copied: the returned value
// shares no backing array with the config.
func (a ApprovalConfig) WithDefaults() ApprovalConfig {
	if a.Mode == "" {
		a.Mode = ApprovalOff
	}
	if a.AutoAllowKinds == nil {
		a.AutoAllowKinds = append([]string(nil), DefaultApprovalAutoAllowKinds...)
	}
	if a.AskKinds == nil {
		a.AskKinds = append([]string(nil), DefaultApprovalAskKinds...)
	}
	if a.AutoAllowTools == nil {
		a.AutoAllowTools = append([]string(nil), DefaultApprovalAutoAllowTools...)
	}
	if a.AskTools == nil {
		a.AskTools = []string{}
	}
	if a.TimeoutSec <= 0 {
		a.TimeoutSec = DefaultApprovalTimeoutSec
	}
	if a.OnTimeout == "" {
		a.OnTimeout = ApprovalOnTimeoutReject
	}
	if a.RememberAllowAlways == nil {
		t := true
		a.RememberAllowAlways = &t
	}
	return a
}

// AllowsAlways reports the remember_allow_always switch (unset = true).
func (a ApprovalConfig) AllowsAlways() bool {
	return a.RememberAllowAlways == nil || *a.RememberAllowAlways
}

// AutoAllow reports whether a tool call of this kind needs no approval. It is asked
// of a RESOLVED policy (WithDefaults/ApprovalPolicy): ask_kinds wins over
// auto_allow_kinds, and a kind named by neither list is asked about — fail closed, so
// a new protocol kind can never slip through unapproved.
func (a ApprovalConfig) AutoAllow(kind string) bool {
	for _, k := range a.AskKinds {
		if k == kind {
			return false
		}
	}
	for _, k := range a.AutoAllowKinds {
		if k == kind {
			return true
		}
	}
	return false
}

// AutoAllowTool reports whether a permission request for the tool named raw needs no
// approval by NAME. It is asked of a RESOLVED policy: ask_tools wins over
// auto_allow_tools (a tool in both asks), and a tool named by neither list is decided by
// its kind (AutoAllow). raw may be bare or mcp__<server>__<tool>; both sides are compared
// by tool segment, so an entry matches either spelling.
//
// This is a name test only: whether the request really came from gofer's own MCP server
// is the runner's call, and it must be settled before a gofer_* name is believed.
func (a ApprovalConfig) AutoAllowTool(raw string) bool {
	for _, t := range a.AskTools {
		if approvalToolMatches(t, raw) {
			return false
		}
	}
	for _, t := range a.AutoAllowTools {
		if approvalToolMatches(t, raw) {
			return true
		}
	}
	return false
}

// AsksTool reports whether a tool NAME is on ask_tools (never auto-allowed by name).
func (a ApprovalConfig) AsksTool(raw string) bool {
	for _, t := range a.AskTools {
		if approvalToolMatches(t, raw) {
			return true
		}
	}
	return false
}

// approvalToolMatches reports whether a list entry names the same tool as raw, ignoring
// case and the mcp__<server>__<tool> qualification on either side.
func approvalToolMatches(entry, raw string) bool {
	e := mcptools.BaseName(entry)
	if e == "" {
		return false
	}
	return e == mcptools.BaseName(raw)
}

// ApprovalPolicy returns the project's approval policy with the defaults applied
// (nil block => the default policy).
func (p ProjectConfig) ApprovalPolicy() ApprovalConfig {
	var a ApprovalConfig
	if p.Approval != nil {
		a = *p.Approval
	}
	return a.WithDefaults()
}

// EffectiveApproval resolves the approval policy that governs a job of this project
// run by this agent: the project's policy, TIGHTENED — never relaxed — by the agent's
// acp.permission_policy (design §GATE-01.1). The agent knob therefore has three
// effects and no others: auto_allow (or unset) leaves the project policy alone, ask
// raises off to ask, strict raises anything to strict. An unknown project/agent
// resolves to the default (off) policy.
func (c *Config) EffectiveApproval(projectKey, agent string) ApprovalConfig {
	return c.EffectiveApprovalWith(projectKey, agent, nil)
}

// EffectiveApprovalWith is EffectiveApproval with an explicit request-level policy that
// REPLACES the project's one (设计 2026-10-22 mail-agent-address「D4」): a resident 收件
// session may carry its own gate (mail.agents.<名字>.approval) without changing how every
// other ACP session of the project is approved. The override is never relaxed by the
// project block, because it is not merged with it at all; the agent's acp.permission_policy
// still TIGHTENS it, exactly as it tightens the project policy. A nil override is the
// project policy, unchanged.
func (c *Config) EffectiveApprovalWith(projectKey, agent string, override *ApprovalConfig) ApprovalConfig {
	pol := ProjectConfig{}.ApprovalPolicy()
	if override != nil {
		pol = override.WithDefaults()
	}
	if c == nil {
		return pol
	}
	if p, ok := c.Projects[projectKey]; ok && override == nil {
		pol = p.ApprovalPolicy()
	}
	if a, ok := c.Agents[agent]; ok && a.ACP != nil {
		if rank := approvalRank(a.ACP.PermissionPolicy); rank > approvalRank(pol.Mode) {
			pol.Mode = approvalModeByRank(rank)
		}
	}
	return pol
}

// approvalRank orders the modes by strictness so "only tighten" is a max().
func approvalRank(mode string) int {
	switch mode {
	case ApprovalAsk:
		return 1
	case ApprovalStrict:
		return 2
	default: // "", off, auto_allow, and anything unknown (validated at load)
		return 0
	}
}

// approvalModeByRank is approvalRank's inverse for the ranks it produces.
func approvalModeByRank(rank int) string {
	switch rank {
	case 1:
		return ApprovalAsk
	case 2:
		return ApprovalStrict
	default:
		return ApprovalOff
	}
}

// IsNotifyEnabled reports whether E14 webhook delivery is enabled for the
// project. Unset (nil) defaults to true; an explicit notify_enabled:false
// suppresses it.
func (p ProjectConfig) IsNotifyEnabled() bool { return p.NotifyEnabled == nil || *p.NotifyEnabled }

// IsInteractiveAllowed reports whether the project permits interactive (pty) jobs.
// allow_interactive is the ONLY source: unset (nil) means "no interactive jobs", so
// the default is closed and a project built in code with no switch set can never open
// interactive submission by accident. The legacy narrowing list (AGT-02) is gone: a
// yaml still carrying interactive_allowed_agents fails the load (config.RejectRemovedKeys)
// rather than being half-read into this switch. It is the
// shared derivation of server admission (job.validate) and the POLICY push
// (core.projectToPolicy), which is why it lives on the type, not in a loader.
func (p ProjectConfig) IsInteractiveAllowed() bool {
	return p.AllowInteractive != nil && *p.AllowInteractive
}

// ArgList is an argv template list that distinguishes UNSET (nil) from SET BUT
// EMPTY (`[]`). AgentConfig.InteractiveArgs needs the distinction because the empty
// list is a value, not an absence: AGT-02 defines `args` + `interactive_args: []` as
// the dual-mode agent whose interactive launch is the CLI's bare TUI, and the
// length-based `omitempty` a plain []string gets would silently drop the key on
// every write-back — turning a dual-mode agent into a batch-only one (bd h-aii-kd57).
//
// goccy/go-yaml consults IsZeroer for `omitempty`, so only nil is "unset" here.
type ArgList []string

// IsZero implements goccy/go-yaml's IsZeroer: nil is unset (`omitempty` drops the
// key), an allocated empty list is a written value (encoded as `[]`).
func (a ArgList) IsZero() bool { return a == nil }

// AgentConfig describes a configurable CLI agent. Detect is refined in P3; P2
// only needs it to decode cleanly.
type AgentConfig struct {
	// Extends: builtin starts the agent from the built-in template of the same name;
	// only the keys written here override it (gofer-arsj, see ApplyAgentExtends).
	Extends string   `yaml:"extends,omitempty"`
	Type    string   `yaml:"type,omitempty"`
	Command string   `yaml:"command,omitempty"`
	Args    []string `yaml:"args,omitempty"`
	// GlobalArgs are command-wide options placed before the template subcommand.
	// They are reused for normal and resumed invocations. When unset, the agent
	// adapter may infer leading options from Args for a known resume subcommand.
	GlobalArgs []string `yaml:"global_args,omitempty"`
	// InteractiveArgs defines argv for interactive mode. Four combinations: args with {{prompt}} only=batch; InteractiveArgs non-nil only=interactive; both=dual-mode; neither=mode-less (except exec, which is batch by definition).
	InteractiveArgs ArgList           `yaml:"interactive_args,omitempty"`
	Env             map[string]string `yaml:"env,omitempty"`
	AllowRawCmd     bool              `yaml:"allow_raw_cmd,omitempty"`
	// Interactive 兼容别名：仅交互、args 即交互 argv。
	Interactive bool         `yaml:"interactive,omitempty"`
	NoRawCmd    bool         `yaml:"no_raw_cmd,omitempty"`
	Detect      DetectConfig `yaml:"detect,omitempty"`
	// SessionInject 注入模式 argv 模板（模式①，首选）。非空 => 提交时 gofer 生成 uuid
	// 渲染追加到 argv，立即知 id、无需解析输出。{{session_id}} 占位（session-capture §6.4）。
	SessionInject []string `yaml:"session_inject,omitempty"`
	// ExitKeys is the ordered input written to an interactive TUI on cancel.
	// Each element is a literal byte sequence; use YAML escapes for control keys.
	ExitKeys []string `yaml:"exit_keys,omitempty"`
	// ExitGraceSec bounds the graceful exit wait. Nil or non-positive means 8s.
	ExitGraceSec *int `yaml:"exit_grace_sec,omitempty"`
	// SessionStoreGlob scans the CLI's own session files when it cannot accept
	// session_inject. {{home}} and {{cwd}} expand on the execution machine.
	SessionStoreGlob string `yaml:"session_store_glob,omitempty"`
	// SessionStoreIDRegex extracts an id from the filename or metadata content.
	// The first non-empty capture group is used.
	SessionStoreIDRegex string `yaml:"session_store_id_regex,omitempty"`
	// SessionCapture 捕获模式正则（模式②，兜底），第一个**非空**捕获组 = session_id
	// （可写多分支，各分支各占一个捕获组，只有命中的那个非空：如 omp 的 ndjson 会话行
	// 与 TUI 退出横幅）。仅当 SessionInject 为空时使用（注入优先于捕获）。
	SessionCapture string `yaml:"session_capture,omitempty"`
	// SessionResume resume 的整条 agent argv 模板（非追加 flag），{{session_id}}/{{prompt}}
	// 占位。供 `gofer job resume`（P2）拼接续接命令。
	SessionResume []string `yaml:"session_resume,omitempty"`
	// SessionResumeInteractive 是 pty/交互会话续接的 argv 模板（区别于非交互 SessionResume）。
	// 交互会话进 TUI 续接，不用非交互的一次性 flag（claude 的 -p / codex 的 exec）。
	// 仅当源 job 是 interactive 时由 ResumeJob 选用；未配置则回退到内置默认。
	SessionResumeInteractive []string `yaml:"session_resume_interactive,omitempty"`
	// TransientErrorPatterns override the complete built-in list, including when empty.
	// Matching is case insensitive; nil selects the command's built-in defaults.
	TransientErrorPatterns []string `yaml:"transient_error_patterns,omitempty"`
	// FallbackAgents is this agent's ordered candidate list for a TRANSIENT failure
	// that its own session cannot continue (SUP-01 P3): the first candidate that the
	// project admits takes the work over. Empty = no transfer (the default, so an
	// existing config is unaffected). A project may override the list per agent with
	// agent_fallbacks; `job run --fallback` overrides both for one job. Candidates
	// must be declared agents that can run in batch mode (validated at load).
	FallbackAgents []string `yaml:"fallback_agents,omitempty"`
	// Skills are this agent's own bindings (JOB-10 §一.3): the CLI quirks knowledge
	// that only applies when THIS agent runs (e.g. "how to apply a patch on Windows"
	// for the one agent whose tooling needs it). They are unioned with server.skills
	// and the project's list rather than replacing them — skills accumulate across
	// the levels — and an exec agent carries none at all (it runs a command, it does
	// not read docs). See Config.EffectiveSkills.
	Skills []string `yaml:"skills,omitempty"`
	// ImageInput says how the agent takes an image the console hands it (workbench image
	// attachments): path = it opens a local image when the message names its absolute
	// path (delivery 1: the text carries a `[附图 n] <path>` line); arg = the image path
	// rides the ARGV of the job that carries the message, expanded through ImageArgs
	// (delivery 2: the text stays clean); none = it cannot take an image at all. Unset
	// means "use the built-in table for this agent" (EffectiveImageInput: claude / codex
	// and their -acp variants = path, suga = arg, suga-acp = none — it takes images
	// inline when its model can see them); an agent with none greys out the attach button.
	// Inline ACP image blocks are decided by the agent's own promptCapabilities.image,
	// not by this field.
	ImageInput string `yaml:"image_input,omitempty"`
	// ImageArgs is the argv fragment an image_input: arg agent takes one image with, e.g.
	// `["--image", "{{path}}"]`: the fragment is expanded ONCE PER IMAGE and appended to
	// the argv of the job that carries the message, so a message with three images adds
	// `--image p1 --image p2 --image p3`. It must contain {{path}} and must not contain
	// {{prompt}}, and it is required by image_input: arg (validation rejects the pair
	// otherwise: an arg agent with no template could name no image).
	ImageArgs []string `yaml:"image_args,omitempty"`
	// MCP lists the registry MCP servers this agent's jobs get (MCP-06).
	MCP []string `yaml:"mcp,omitempty"`
	// MCPFormat is how MCP servers are injected into this agent: acp (session/new
	// mcpServers), claude-json (a generated mcp.json passed through mcp_args) or
	// codex-config (`-c mcp_servers.*`). Built-in templates set it; an agent without
	// one cannot take MCP servers and a job binding any is refused.
	MCPFormat string `yaml:"mcp_format,omitempty"`
	// MCPArgs is the argv fragment that hands the generated MCP config to a
	// claude-json agent; it carries {{mcp_config_file}} and is inserted like model_args.
	MCPArgs []string `yaml:"mcp_args,omitempty"`
	// Rules are this agent's own MANDATORY bindings (JOB-06①): the constraints that
	// only apply when THIS agent runs (its CLI's quoting rules, its sandbox limits).
	// Unioned with server.rules and the project's list — rules accumulate across the
	// levels — and an exec agent carries none at all (it runs a command, it does not
	// read a prompt). See Config.EffectiveRules.
	Rules []string `yaml:"rules,omitempty"`
	// ReadOnlyArgs is the argv a `job run --read-only` appends to a cli-agent's argv
	// (both the batch and the interactive shape, at the end like AgentArgs) so the
	// sandbox is the CLI's own. Unset means "use the built-in table for this agent"
	// (agent.applyReadOnlyDefaults: codex `-s read-only`, claude `--permission-mode
	// plan`); an agent with no built-in and no configured value cannot run read-only
	// at all and a --read-only submit is refused (bd h-aii-0ql3). An acp-agent has no
	// argv suffix — its read-only mode is the protocol's, see acp.modes.read_only.
	ReadOnlyArgs []string `yaml:"read_only_args,omitempty"`
	// ModelArgs is the argv fragment a `job run --model <m>` splices into a cli-agent's
	// argv (N1 §B): it carries {{model}}, and is inserted right BEFORE the argument
	// holding {{prompt}} — before the flag whose value it is, for `--prompt {{prompt}}`
	// / `-p {{prompt}}` — (appended after the template when none does, e.g. an
	// interactive_args / interactive-resume shape) in every shape — batch, interactive
	// and the resume templates. Unset means "use the built-in table for this agent"
	// (agent.applyModelDefaults: claude `--model {{model}}`, codex `-m {{model}}`); an
	// agent with neither cannot take --model and the submit is refused. An acp-agent
	// has no argv fragment — its model is picked over the protocol.
	ModelArgs []string `yaml:"model_args,omitempty"`
	// FromSessionArgs is the argv fragment a `job run --from-session <id>` APPENDS to a
	// cli-agent's rendered args template (gofer-f4z8): it carries {{from_session}} and
	// asks the CLI to open a NEW session that inherits an earlier one's context (suag
	// `[--from, "{{from_session}}"]`). Appended (not spliced before the prompt) so a
	// `--prompt "{{prompt}}"` pair stays intact; the new session id still comes from
	// session_inject. Only rendered when a value is given; an agent without it refuses
	// --from-session. No built-in default — no well-known CLI has such a flag.
	FromSessionArgs []string `yaml:"from_session_args,omitempty"`
	// AgentBudget declares how the agent takes a SOFT budget (job `agent_tokens` /
	// `agent_cost_usd`, `job run --agent-budget-tokens/--agent-budget-cost-usd`): a
	// per-dimension argv fragment and/or environment variable the job's value is rendered
	// into. The agent enforces it itself (winding the run up once spent), unlike the hard
	// `budget` limits gofer meters. Unset means "use the built-in table for this agent"
	// (agent.applyAgentBudgetDefaults: suga); an agent with no mapping for a dimension
	// REFUSES a job that carries it. See AgentBudgetMap.
	AgentBudget *AgentBudgetMap `yaml:"agent_budget,omitempty"`
	// AddDirArgs is the argv fragment that hands the agent an EXTRA directory, rendered
	// with {{dir}} (an agent taking `--add-dir` writes `["--add-dir", "{{dir}}:ro"]`).
	// It is appended when the job runs in a NESTED repository: the job's cwd sits in a git
	// repository whose top level is NOT the project root, i.e. the agent works in one of
	// the repositories INSIDE the project (see job.addDirArgs). The project root is what
	// gets passed, so the workspace-level rules / tracker / docs an enclosing project keeps
	// stay readable from the nested checkout. Appended after every other fragment (a
	// `--prompt "{{prompt}}"` pair stays intact); a cli-agent concept only, and nothing at
	// all is appended for a cwd whose repository cannot be established.
	AddDirArgs []string `yaml:"add_dir_args,omitempty"`
	// SystemInject 是 per-agent 的 system prompt 注入 argv 模板（E35 角色，类比
	// SessionInject）。非空 + 请求带 system_prompt 时，submit 渲染 {{system_prompt}}
	// 追加到 argv（如 claude `--append-system-prompt <p>`）。保 argv 结构、不 shell
	// 拼接（SR403）。claude 有内置默认（applySystemDefaults），codex 留空待实测。
	SystemInject []string `yaml:"system_inject,omitempty"`
	// OutputFormat 是采集该 agent stdout 的格式（bd h-aii-rpky）：""/"text"（默认）
	// 逐字落盘；"ndjson" 表示 stdout 是逐行 JSON 事件流（omp --mode json、claude
	// --output-format stream-json），落盘时按 NDJSONKeep 过滤掉逐 token 增量事件，
	// 否则日志体积膨胀 10~30 倍且 web 实时日志不可读（过滤实现见
	// internal/runner/ndjsonfilter）。
	OutputFormat string `yaml:"output_format,omitempty"`
	// NDJSONKeep 是事件类型白名单（仅 OutputFormat=="ndjson" 时有意义）：无点号的条目
	// 匹配顶层 `type`，带点号的条目按嵌套路径取（如 `message.role` 命中该路径存在非空
	// 字符串的行）。留空且未命中内置默认 = 不过滤。内置默认见 agent.applyOutputDefaults。
	NDJSONKeep []string `yaml:"ndjson_keep,omitempty"`
	// NDJSONRaw 为 true 时把原始（未过滤）行另存 <result_dir>/stdout.raw.log，仅排障用
	// （体积与过滤前一致，默认关闭）。
	NDJSONRaw bool `yaml:"ndjson_raw,omitempty"`
	// NDJSONEventsTo 选择紧凑事件行的落点（bd h-aii-525u，仅 ndjson 时有意义）：
	// "stderr"（默认）像 codex 那样把过程事件写进 stderr、stdout 只留最终答复；
	// "stdout" 保持一期落点（事件写到 stdout，答复追加其后）。
	NDJSONEventsTo string `yaml:"ndjson_events_to,omitempty"`
	// NDJSONStdout 决定 stdout 承载什么（仅 ndjson 时有意义）："assistant_text"（omp 默认）
	// 写全部非空 assistant 消息（过程叙述 + 最终答复，空行分隔）；"final_text"（claude 默认）
	// 只写最终答复（omp 取最后一条 assistant 消息，claude 取 result.result）——注意 omp 的
	// "最后一条"在收尾多一回合（todo 提醒、后台任务通知）时会丢掉真正的汇报（bd h-aii-lvo9），
	// 所以 omp 不再默认它；"events" = 一期行为：stdout 即紧凑事件流，不提取答复。
	NDJSONStdout string `yaml:"ndjson_stdout,omitempty"`
	// NDJSONStdoutPath 是最终答复所在的 JSON 路径（点号分隔，如 result.result），给内置
	// 投影器认不出的 agent 用；显式配置覆盖内置的答复提取规则。
	NDJSONStdoutPath string `yaml:"ndjson_stdout_path,omitempty"`
	// NDJSONUsagePath is the dotted path of the usage OBJECT in an ndjson result line
	// (`usage`, `result.usage`), for a cli-agent whose usage the built-in projectors do
	// not know. The object goes through runner.UsageFromObject (snake_case and camelCase
	// spellings both read), so a custom agent's job gets token usage and cost like
	// claude/omp/codex do. Only meaningful with output_format: ndjson.
	NDJSONUsagePath string `yaml:"ndjson_usage_path,omitempty"`
	// TranscriptDialect names the jsonl dialect of the transcript file a session of THIS
	// agent registers (claude|codex|omp|generic). Unset = guess from the agent key, then
	// sniff the content. See internal/work/transcript.
	TranscriptDialect string `yaml:"transcript_dialect,omitempty"`
	// InjectProcess adds foreground process names (no path, no extension) to the set a
	// tmux pane may be running for a web message to be typed into it. It unions with
	// session.inject_commands and applies only to sessions registered as THIS agent.
	InjectProcess []string `yaml:"inject_process,omitempty"`
	// InjectGuard is the input-area recognition of the terminal delivery guard (design
	// 2026-10-22 D4): the last lines of the session's tmux pane are captured and judged,
	// and a message is typed only into a CONFIRMED-EMPTY input area. Unset keeps the
	// built-in rules of a known agent (claude / codex); an agent with no rules at all is
	// never `auto`-guarded (nothing could ever be confirmed empty).
	InjectGuard *InjectGuardConfig `yaml:"inject_guard,omitempty"`
	// DeliverCommand is how a web message reaches the LIVE process of one of this
	// agent's sessions (session relay path C): argv appended to the agent's `command`
	// (like session_resume), or a full argv when its first element is an absolute
	// path. Placeholders {{session_id}} and {{text}} (the text carries the
	// "[来自 web 回复，<user>] " prefix, or a gofer system prefix of its own when the
	// message is gofer's). It runs as an internal job on the runner the
	// session registered. Exit codes: 0 = delivered to the live process, 3 = the
	// session's process is not running, anything else = failure (stderr is the
	// reason). Unset = no live-process channel (tmux injection, then takeover).
	DeliverCommand []string `yaml:"deliver_command,omitempty"`
	// DeliverImageArgs is expanded once per image and appended to deliver_command.
	// Each element must contain {{image}}; it is the absolute path on the executor.
	DeliverImageArgs []string `yaml:"deliver_image_args,omitempty"`
	// DeliverStdin sends the text on the command's stdin instead of a {{text}} argv
	// placeholder (long text / special characters). Needs a worker at protocol v18+
	// when the session runs on one.
	DeliverStdin bool `yaml:"deliver_stdin,omitempty"`
	// DeliverOfflineMatch is a Go regexp: a deliver_command that exits non-zero AND
	// whose stdout+stderr match it is treated as exit 3 (the session's process is not
	// running; the ladder continues to tmux / takeover) instead of deliver_failed. It
	// lets a CLI that signals "no such session" with its own exit code and message (e.g.
	// codex queue: exit 1, "no rollout found for thread id") work without a wrapper
	// script. The judgement is made on the server, after the exec job finishes, so it
	// holds for sessions on a remote worker too. Needs deliver_command.
	DeliverOfflineMatch string `yaml:"deliver_offline_match,omitempty"`
	// SessionFamily declares which session store this agent shares, overriding the
	// built-in table: agents with the same family can continue each other's sessions.
	SessionFamily string `yaml:"session_family,omitempty"`
	// NDJSONFields 按事件类型覆盖投影输出的事件内容（如
	// `ndjson_fields: {turn_end: [type, usage, model]}`）：该类型的行只带这些路径
	// （点号分隔，取最后一段作键）；对投影器默认丢弃的类型也生效。
	NDJSONFields map[string][]string `yaml:"ndjson_fields,omitempty"`
	// McpServerName 是该 agent（codex）config.toml 里 gofer MCP server 的块名
	// （`[mcp_servers.<name>]`）。gap①(issue 7z6j)：codex 启动 MCP stdio 子进程用净化
	// env、不透传 codex 进程 env，故 role.env 注入 codex 进程对 MCP 子进程无效；改经
	// codex `-c mcp_servers.<name>.env.<KEY>=<VALUE>` 覆盖 MCP server env，使 sup 的
	// gofer MCP 自注册 role=supervisor。约定默认 `gofer`（agent.McpServerNameDefault），
	// 仅当 codex config 改了块名时才需配置此项。
	McpServerName string `yaml:"mcp_server_name,omitempty"`
	// ACP is the type=acp-agent sub-block (protocol-level settings). Ignored by
	// every other agent type.
	ACP *ACPConfig `yaml:"acp,omitempty"`
	// MaxConcurrent caps how many jobs of THIS agent may run at once (JOB-11).
	// 0/unset = unlimited, i.e. exactly the pre-JOB-11 behaviour. Like the project
	// and caller caps it QUEUES the excess (the job stays `queued`), it never
	// rejects: a saturated agent is a throughput limit, not an admission error.
	MaxConcurrent int `yaml:"max_concurrent,omitempty"`
	// StallTimeoutSec overrides the AUTO-05 output-stall window for THIS agent
	// (AUTO-05): nil = inherit server.stall_timeout_sec, 0 = never watch this agent's
	// jobs, N = kill a job of this agent after N silent seconds. A pointer because
	// "off" and "unset" are different decisions.
	StallTimeoutSec *int `yaml:"stall_timeout_sec,omitempty"`
	// Budget is the default spend ceiling of THIS agent's jobs (N2 §B GATE-02): agent
	// budget < project budget < the request's own, merged per dimension. See
	// Config.EffectiveBudget.
	Budget *Budget `yaml:"budget,omitempty"`
	// CanSubmit opens the SUBMIT gate for this agent's jobs (SEC-01 §一.3): a member
	// job running this agent may submit further jobs in its OWN project — it is the
	// "a job that dispatches work" case, and it stays closed until an operator says
	// otherwise. What it may start is SubmitAgents below, and the new job is tagged
	// `submitted_by_job:<id>` so the provenance is on the job, not only in a log.
	CanSubmit bool `yaml:"can_submit,omitempty"`
	// SubmitAgents is the allowlist of agents such a job may submit (the agent/role of
	// the job ASKING, not the one being asked for). Unset means
	// EffectiveSubmitAgents' default of ["exec"] — the narrowest useful answer (start a
	// command), never "any agent".
	SubmitAgents []string `yaml:"submit_agents,omitempty"`
	// Retry is this agent's default job retry policy (R2/AUTO-03, design §二.2): it
	// applies to jobs that run THIS agent, overriding server.retry and being
	// overridden by projects.<k>.retry / JobRequest.Retry. Nil = this agent says
	// nothing (the layer below answers). See Config.EffectiveRetryPolicy.
	Retry *RetryPolicy `yaml:"retry,omitempty"`

	// declared / base are set by ApplyAgentExtends for an `extends` agent: the keys the
	// declaration wrote, and the template it started from. MarshalYAML writes only the
	// difference. Immutable once set (shared by struct copies).
	declared map[string]bool
	base     *AgentConfig
}

// ACPConfig is the acp-agent's protocol-level configuration
// (docs/design/2026-09-17-acp-agent-and-approval-gate-design.md §一.1).
type ACPConfig struct {
	// Modes maps a gofer-level mode to the agent's own mode id, e.g.
	// `read_only: "ask"`. It is PARSED in S0 and driven (session/set_mode) in S2.
	Modes map[string]string `yaml:"modes,omitempty"`
	// PermissionPolicy selects how session/request_permission is answered.
	// Unset/`auto_allow` (S0) approves automatically, preferring an allow_once
	// option; `ask`/`strict` belong to the S1 approval gate, and the runner refuses
	// them rather than silently auto-approving.
	PermissionPolicy string `yaml:"permission_policy,omitempty"`
	// LoadSession declares whether a resume may try session/load on this agent.
	// nil/true = try (the protocol negotiates the real capability at initialize and a
	// refusal fails the job); explicit false = "don't even try": `job resume` and the
	// automatic continuation refuse the source up front (ErrResumeUnsupported) instead
	// of submitting a job the agent cannot serve.
	LoadSession *bool `yaml:"load_session,omitempty"`
	// MCPServers are advertised to the agent in session/new (stdio transport). S0
	// passes them through verbatim; empty means the agent gets none.
	MCPServers []ACPMCPServerConfig `yaml:"mcp_servers,omitempty"`
	// LogThoughts keeps the agent's thinking (agent_thought_chunk) in the job's logs:
	// the runner coalesces a thought stream into ONE compact line on stderr plus ONE
	// acp.jsonl line (bd h-aii-7kja ②). unset/true = keep them, explicit false = drop
	// them entirely, for an operator whose logs are dominated by the agent thinking
	// out loud.
	LogThoughts *bool `yaml:"log_thoughts,omitempty"`
	// ClaudeSettingsEnv lets the executing side read claude's USER SETTINGS FILE and
	// start the ACP process with the `env` block it declares (F14, 2026-09-25). It
	// exists because claude's key and relay URL live in `~/.claude/settings.json` for
	// the CLI (which reads that file itself) but NOT in gofer's environment, so an
	// adapter that resolves credentials before the session (claude-code-acp, via the
	// Claude Agent SDK) answers "Authentication required" — the key would otherwise
	// have to be maintained twice.
	//
	// true only (the built-in claude-acp template turns it on; unset/false = off):
	// the file is $CLAUDE_CONFIG_DIR/settings.json if that variable is set, else
	// <home>/.claude/settings.json; a key the process environment or the job's own env
	// already defines is NEVER overridden (an explicit setting wins), a key SEC-01
	// denies is dropped, and a missing/unreadable/malformed file is a warning, not a
	// failure. Values stay in the child's environment: they never reach request_json,
	// the rendered command, an event or a log (only the KEY names are logged).
	ClaudeSettingsEnv *bool `yaml:"claude_settings_env,omitempty"`
}

// InheritsClaudeSettingsEnv reports whether an acp-agent may start with the `env`
// block of claude's user settings file layered in (F14): explicit true only — a nil
// ACPConfig and an unset field both mean "no". Unlike LogsThoughts/AllowsLoadSession
// the default here is OFF for every agent except the built-in claude-acp template,
// which sets the field explicitly.
func (a *ACPConfig) InheritsClaudeSettingsEnv() bool {
	return a != nil && a.ClaudeSettingsEnv != nil && *a.ClaudeSettingsEnv
}

// LogsThoughts reports whether this agent's thinking is kept in the job's logs: unset
// means yes (the coalesced line is small), an explicit false means never.
func (a *ACPConfig) LogsThoughts() bool {
	return a == nil || a.LogThoughts == nil || *a.LogThoughts
}

// AllowsLoadSession reports whether a resume may try session/load on this agent:
// unset means yes (the protocol negotiates it), an explicit false means "don't try".
// A nil ACPConfig has no acp-agent settings at all and therefore allows the attempt.
func (a *ACPConfig) AllowsLoadSession() bool {
	return a == nil || a.LoadSession == nil || *a.LoadSession
}

// ACPMCPServerConfig is one MCP server handed to an acp-agent at session/new.
type ACPMCPServerConfig struct {
	Name    string            `yaml:"name"`
	Command string            `yaml:"command"`
	Args    []string          `yaml:"args,omitempty"`
	Env     map[string]string `yaml:"env,omitempty"`
}

// Agent stdout capture formats (AgentConfig.OutputFormat).
const (
	// OutputFormatText captures the agent's stdout verbatim. It is the default,
	// so an agent that does not ask for structured capture is never filtered.
	OutputFormatText = "text"
	// OutputFormatNDJSON declares the agent's stdout a JSON-Lines event stream to
	// be compacted at capture time (bd h-aii-rpky). See AgentConfig.NDJSONKeep.
	OutputFormatNDJSON = "ndjson"
)

// Where the compacted event lines go (AgentConfig.NDJSONEventsTo), and what the
// stdout stream carries (AgentConfig.NDJSONStdout). The capture projects a
// structured agent stream onto the two logs (bd h-aii-525u): the process events
// belong on stderr, the agent's final answer on stdout.
const (
	// NDJSONEventsStderr writes the events to stderr.log — the default, and the
	// shape codex users expect: stdout is the answer, stderr is the process log.
	NDJSONEventsStderr = "stderr"
	// NDJSONEventsStdout keeps the phase-1 destination (events on stdout.log).
	NDJSONEventsStdout = "stdout"
	// NDJSONStdoutFinalText writes only the agent's final answer to stdout.log.
	NDJSONStdoutFinalText = "final_text"
	// NDJSONStdoutAssistantText writes every non-empty assistant message (narration
	// and final answer, blank-line separated) — the omp default since v0.47, because
	// a harness-injected trailing turn otherwise hides the real report behind a
	// one-line reply (bd h-aii-lvo9).
	NDJSONStdoutAssistantText = "assistant_text"
	// NDJSONStdoutEvents writes the compact event stream to stdout.log and skips
	// answer extraction: the pre-525u capture, byte for byte.
	NDJSONStdoutEvents = "events"
)

// EffectiveOutputFormat is the configured capture format with the default
// applied: unset and "text" are the same thing.
func (a AgentConfig) EffectiveOutputFormat() string {
	if a.OutputFormat == "" {
		return OutputFormatText
	}
	return a.OutputFormat
}

// NDJSONOutput reports whether this agent's stdout is a structured NDJSON stream
// that must be compacted at capture time.
func (a AgentConfig) NDJSONOutput() bool { return a.OutputFormat == OutputFormatNDJSON }

// DetectConfig is the agent availability probe. Placeholder in P2, refined P3.
type DetectConfig struct {
	Command string   `yaml:"command,omitempty"`
	Args    []string `yaml:"args,omitempty"`
}

// RunnerConfig describes an execution location. peer-http fields are decoded in
// P2 but only used by the peer runner in P7. For type=worker (ws-worker), the
// runner targets a single registered worker identified by WorkerID; one
// worker-runner = one worker (dynamic routing is WP4 scheduling, not WP1).
type RunnerConfig struct {
	Type     string `yaml:"type,omitempty"`
	BaseURL  string `yaml:"base_url,omitempty"`
	TokenEnv string `yaml:"token_env,omitempty"`
	// WorkerID is the worker this runner dispatches to (type=worker only). It
	// must match a server.workers entry.
	WorkerID string `yaml:"worker_id,omitempty"`
}

// The built-in in-process runner needs no `runners:` declaration and has TWO
// accepted spellings on any INPUT surface:
//
//   - "local"  — the canonical key: what the wire, /v1/runners, the jobs.runner
//     column and the web console carry, and what a project's
//     allowed_runners lists.
//   - "server" — the human-facing spelling the CLI advertises (`--runner`'s
//     default: "server = server-local"), picked because on a WORKER
//     host "local" means that worker's own runner.
//
// They are one runner, so an input boundary that receives the alias must
// translate it (NormalizeRunnerName) rather than reject a caller who used the
// documented spelling; allowlist checks accept either spelling.
const (
	// BuiltinLocalRunner is the canonical key of the in-process runner.
	BuiltinLocalRunner = "local"
	// BuiltinLocalRunnerAlias is the CLI/public spelling of that same runner.
	BuiltinLocalRunnerAlias = "server"
)

// IsBuiltinLocalRunnerName reports whether name spells the built-in in-process
// runner (either the canonical key or the CLI alias). The comparison ignores
// surrounding whitespace and letter case: both spellings are reserved names
// (see ReservedRunnerName), so "Server" can never be somebody else's runner.
func IsBuiltinLocalRunnerName(name string) bool {
	name = strings.TrimSpace(name)
	return strings.EqualFold(name, BuiltinLocalRunner) || strings.EqualFold(name, BuiltinLocalRunnerAlias)
}

// ReservedRunnerName is IsBuiltinLocalRunnerName under the name that states the
// rule: "server" and "local" belong to the built-in runner, so no custom runner
// and no worker id may use them. The only legal declaration is the built-in
// itself: `runners: {local: {type: local}}` (or `server: {type: local}`).
func ReservedRunnerName(name string) bool { return IsBuiltinLocalRunnerName(name) }

// RunnerDisplayName is the name a person reads for a runner (G043): the built-in
// in-process runner is shown as its public spelling `server`, every other runner
// keeps its own name. Use it wherever gofer words a message for a person (IM /
// desktop / Web Push payloads, session notices); the wire, the DB and every
// comparison keep the canonical `local`.
func RunnerDisplayName(name string) string {
	if IsBuiltinLocalRunnerName(name) {
		return BuiltinLocalRunnerAlias
	}
	return strings.TrimSpace(name)
}

// ReservedNameError is the user-facing reason a reserved name was refused.
// what describes the thing being named ("runner", "worker id", ...).
func ReservedNameError(what, name string) error {
	return fmt.Errorf("%s %q is reserved: server / local are the names of the built-in local runner "+
		"(the same runner, two spellings); pick another name", what, name)
}

// CheckWorkerID rejects a worker id that spells a reserved runner name. Worker
// ids double as runner keys, so letting one be "server" or "local" would make a
// remote machine indistinguishable from this server's own runner.
func CheckWorkerID(id string) error {
	if ReservedRunnerName(id) {
		return ReservedNameError("worker id", id)
	}
	return nil
}

// checkRunnerDecl validates one `runners:` entry against the reserved-name rule:
// a runner called server/local is only legal as the built-in's own declaration
// (type: local); any other type would shadow the built-in runner.
func checkRunnerDecl(name string, rc RunnerConfig) error {
	if rc.WorkerID != "" {
		if err := CheckWorkerID(rc.WorkerID); err != nil {
			return fmt.Errorf("runners.%s.worker_id: %w", name, err)
		}
	}
	if !ReservedRunnerName(name) {
		return nil
	}
	if strings.TrimSpace(rc.Type) == BuiltinLocalRunner {
		return nil
	}
	return fmt.Errorf("runners.%s: %w (only `%s: {type: local}` is allowed, found type %q)",
		name, ReservedNameError("runner", name), name, rc.Type)
}

// NormalizeRunnerName maps a caller-supplied runner key onto the canonical key
// for that runner: the alias "server" becomes "local" (case-insensitively, since
// both names are reserved). Every other value (a configured runner key, or the
// empty string) is trimmed and returned unchanged — an empty runner stays empty
// so "runner is required" is still reported for it.
//
// This is THE normalizer every input boundary and stored-label comparison uses
// (G043). There is no declare-wins branch: a config cannot declare a non-local
// runner named "server", so the alias always means the built-in.
func NormalizeRunnerName(name string) string {
	name = strings.TrimSpace(name)
	if IsBuiltinLocalRunnerName(name) {
		return BuiltinLocalRunner
	}
	return name
}

// IsLocalRunnerName reports whether name — a label as stored or received, in
// either spelling — names the built-in in-process runner. Use it instead of
// comparing against the literals "local" / "server": a comparison done on a raw
// label silently misses the other spelling.
func IsLocalRunnerName(name string) bool {
	return NormalizeRunnerName(name) == BuiltinLocalRunner
}

// SameRunnerLabel reports whether two runner labels name the same runner: the two
// spellings of the built-in runner (local / server) are one runner, and every other
// label compares case-insensitively after trimming. It is the ONE equivalence for
// "same runner" — a plain string comparison misses the other spelling of the
// built-in runner, which is stored exactly as the hook reported it (G043).
func SameRunnerLabel(a, b string) bool {
	if IsLocalRunnerName(a) && IsLocalRunnerName(b) {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b))
}

// WorkerConfig is the top-level config for `gofer worker --config worker.yaml`
// (ws-worker §6). The worker runs jobs locally with its own project/agent/runner
// config and bridges log/status/result back over a single WebSocket to the hub.
type WorkerConfig struct {
	WorkerID      string                   `yaml:"worker_id,omitempty"`
	ServerLink    WorkerServerLink         `yaml:"server_link,omitempty"`
	Projects      map[string]ProjectConfig `yaml:"projects,omitempty"`
	Agents        map[string]AgentConfig   `yaml:"agents,omitempty"`
	Runners       map[string]RunnerConfig  `yaml:"runners,omitempty"`
	MaxConcurrent int                      `yaml:"max_concurrent,omitempty"`
	Labels        []string                 `yaml:"labels,omitempty"`
	Storage       StorageConfig            `yaml:"storage,omitempty"`
	Log           LogConfig                `yaml:"log,omitempty"`
	// Roots maps server-side logical path prefixes to this machine's host path
	// prefixes (P3 T2, design §10). Longest boundary-aligned From wins; see
	// MapRoot. Adding a root deliberately widens what this worker can run, so it
	// is a local-only knob (never remotely rewritten, never API-exposed, T2-C).
	Roots []WorkerRoot `yaml:"roots,omitempty"`
	// Guards are opt-in per-worker capability gates (P3 T2-D). See WorkerGuards.
	Guards WorkerGuards       `yaml:"guards,omitempty"`
	Tunnel WorkerTunnelConfig `yaml:"tunnel,omitempty"`
	// XferTimeoutSec bounds ONE inbound file transfer on this worker (XFER-01
	// protocol v9). 0/unset => DefaultWorkerXferTimeoutSec (10m). It is a
	// PROCESS-level setting like the rest of this block: it is read when the worker
	// starts serving, not on hot reload (the hub cannot know this worker's budget, so
	// the executing machine is the only place it can live).
	XferTimeoutSec int `yaml:"xfer_timeout_sec,omitempty"`
	// Tools are the external tools installed on this worker machine (CFG-16): listed
	// in the prompt of every agent job it runs and reported to the hub with the other
	// capabilities (hot-reloaded like labels). See config.Tool.
	Tools []Tool `yaml:"tools,omitempty"`
}

// DefaultWorkerXferTimeoutSec is a worker's default single-transfer deadline (10
// minutes). A transfer is not resumable, so a stalled one must be FAILED at its
// deadline rather than held open.
const DefaultWorkerXferTimeoutSec = 600

// EffectiveXferTimeout resolves worker.xfer_timeout_sec, defaulting to
// DefaultWorkerXferTimeoutSec.
func (w WorkerConfig) EffectiveXferTimeout() time.Duration {
	sec := w.XferTimeoutSec
	if sec <= 0 {
		sec = DefaultWorkerXferTimeoutSec
	}
	return time.Duration(sec) * time.Second
}

// WorkerTunnelConfig controls outbound TCP tunnels.
type WorkerTunnelConfig struct {
	Allow          []string `yaml:"allow,omitempty"`
	MaxConns       int      `yaml:"max_conns,omitempty"`
	DialTimeoutSec int      `yaml:"dial_timeout_sec,omitempty"`
}

// ValidateWorkerTunnel validates worker tunnel allowlist entries.
func ValidateWorkerTunnel(w WorkerConfig) error {
	if _, err := tunnel.ParseAllowlist(w.Tunnel.Allow); err != nil {
		return fmt.Errorf("worker.tunnel: %w", err)
	}
	return nil
}

// EffectiveMaxConns returns configured limit or default 8.
func (t WorkerTunnelConfig) EffectiveMaxConns() int {
	if t.MaxConns > 0 {
		return t.MaxConns
	}
	return 8
}

// DialTimeout returns configured timeout or default 5 seconds.
func (t WorkerTunnelConfig) DialTimeout() time.Duration {
	if t.DialTimeoutSec > 0 {
		return time.Duration(t.DialTimeoutSec) * time.Second
	}
	return 5 * time.Second
}

// Enabled reports whether any tunnel target is allowed.
func (t WorkerTunnelConfig) Enabled() bool { return len(t.Allow) > 0 }

// WorkerRoot maps a server-side logical path prefix (From) onto this worker's
// host path prefix (To). It is the ONLY declaration a worker needs to expose a
// tree for execution: matching + containment live in WorkerConfig.MapRoot.
type WorkerRoot struct {
	From string `yaml:"from"` // server-side logical path prefix
	To   string `yaml:"to"`   // this machine's host path prefix
}

// WorkerGuards are opt-in capability gates for the worker (P3 T2-D).
//
// The fields are *bool (not bool) on purpose, diverging from design §6.1's
// "default false": nil (field absent) means "do NOT tighten" — identical to
// today's behaviour where no guards exist and every project runs exec/pty. A
// bare bool zero value would flip to false and reject all exec/pty jobs the
// instant the binary is upgraded (violates acceptance 1). This mirrors the
// established *bool idiom in this repo (ProjectConfig.CaptureDiff /
// NotifyEnabled). Enforcement is therefore opt-in: set the field explicitly to
// tighten. (worker.example.yaml's explicit guards + doctor WARN are T6.)
type WorkerGuards struct {
	AllowExec        *bool `yaml:"allow_exec,omitempty"`
	AllowInteractive *bool `yaml:"allow_interactive,omitempty"`
}

// IsExecAllowed reports whether exec jobs are permitted. Unset (nil) => allowed
// (no extra tightening, T2-D); an explicit allow_exec:false rejects them.
func (g WorkerGuards) IsExecAllowed() bool { return g.AllowExec == nil || *g.AllowExec }

// IsInteractiveAllowed reports whether interactive/pty jobs are permitted. Unset
// (nil) => allowed (T2-D); an explicit allow_interactive:false rejects them.
func (g WorkerGuards) IsInteractiveAllowed() bool {
	return g.AllowInteractive == nil || *g.AllowInteractive
}

// WorkerServerLink describes how the worker reaches the hub. URLs may list
// MULTIPLE hub addresses (redundant entry points: VIPs of one hub, or several
// independent hubs); the worker rotates through them on a failed connect (C7,
// §5.2). Token/TokenEnv resolve the Bearer credential. Reconnect tunes the
// backoff + heartbeat timings (P3 §4).
type WorkerServerLink struct {
	URLs      []string        `yaml:"urls,omitempty"`
	TokenEnv  string          `yaml:"token_env,omitempty"`
	Token     string          `yaml:"token,omitempty"`
	Reconnect ReconnectConfig `yaml:"reconnect,omitempty"`
}

// ReconnectConfig is the worker's backoff + heartbeat policy for hub reconnection
// (C7/P3, §4). All fields default when <= 0:
//   - InitialBackoffMS: first-retry base wait (default 1000 = 1s).
//   - MaxBackoffMS: backoff cap (default 30000 = 30s); full-jitter strategy is
//     fixed (sleep = rand(0, min(max, initial*2^attempt))), so there is no jitter
//     knob.
//   - PingIntervalSec: heartbeat ping cadence (default 15s; symmetric with the hub).
//   - ReadDeadlineSec: single-read deadline / half-open detection (default 45s).
type ReconnectConfig struct {
	InitialBackoffMS int `yaml:"initial_backoff_ms,omitempty"`
	MaxBackoffMS     int `yaml:"max_backoff_ms,omitempty"`
	PingIntervalSec  int `yaml:"ping_interval_sec,omitempty"`
	ReadDeadlineSec  int `yaml:"read_deadline_sec,omitempty"`
}

// ExecPath returns the GOFER-PROCESS execution-root path for a project — the
// single source of truth every gofer-side path helper resolves against (E29/D10):
// when server.path_view is "container" AND the project sets a container_path, that
// container path is used; otherwise host_path. Default (path_view unset/"host")
// => host_path, so all existing execution behaviour is unchanged (D9).
//
// NOTE: E21 host-side actions (which run on the host bridge) always use host_path
// directly and must NOT route through ExecPath.
func (c *Config) ExecPath(p ProjectConfig) string {
	if c.Server.PathView == "container" && p.ContainerPath != "" {
		return p.ContainerPath
	}
	return p.HostPath
}

// ProjectAllowedAgents returns the allowed_agents list for projectKey. The
// second return is false when the project is not registered. Used by the agent
// package to enforce the per-project allowlist (plan §11).
func (c *Config) ProjectAllowedAgents(projectKey string) ([]string, bool) {
	p, ok := c.Projects[projectKey]
	if !ok {
		return nil, false
	}
	return p.AllowedAgents, true
}

// DefaultMaxJobTimeoutSec is the job-timeout ceiling used when NEITHER
// server.max_job_timeout_sec NOR the project's max_timeout_sec is set. It is the
// value the clamp was hard-coded to before it became configurable (bd h-aii-s9ck),
// so an existing config keeps its exact previous behaviour.
const DefaultMaxJobTimeoutSec = 3600

// DefaultVerifyTimeoutSec bounds a job's verify step when neither the request nor
// the project sets one (SUP-01 B). 10 minutes: a full test suite of a medium project
// fits, while a hung suite still ends the job well before an agent-sized budget
// would.
const DefaultVerifyTimeoutSec = 600

// EffectiveVerifyTimeoutSec resolves the deadline of a job's verify step for a
// project: the project's verify_timeout_sec, else the default. A key the config does
// not define (a worker-only project) resolves the default too — the step never ends
// instantly for lack of a row.
func (c *Config) EffectiveVerifyTimeoutSec(projectKey string) int {
	if p, ok := c.Projects[projectKey]; ok && p.VerifyTimeoutSec > 0 {
		return p.VerifyTimeoutSec
	}
	return DefaultVerifyTimeoutSec
}

// DefaultContinueMaxChain is the default limit of consecutive plan-item continuations
// of one session; MaxContinueMaxChain is the largest value a project may configure.
const (
	DefaultContinueMaxChain = 3
	MaxContinueMaxChain     = 10
)

// EffectiveContinueMaxChain resolves the continuation chain limit of a project: its
// continue_max_chain, else the default. 0 means unlimited. A key the config does not
// define resolves the default.
func (c *Config) EffectiveContinueMaxChain(projectKey string) int {
	if p, ok := c.Projects[projectKey]; ok && p.ContinueMaxChain != nil {
		return *p.ContinueMaxChain
	}
	return DefaultContinueMaxChain
}

// DefaultJobRecoverWindowSec is the RECOV-01 window applied when
// server.job_recover_window_sec is UNSET: how long a worker's in-flight jobs are
// held in `recovering` while the same worker process reconnects (e.g. a WSL /
// Docker / VPN blip). 120s covers a reconnect with exponential backoff plus a few
// retries; an explicit 0 disables recovery (Config.JobRecoverWindow returns 0).
const DefaultJobRecoverWindowSec = 120

const (
	DefaultPolicyRepushTimeoutSec  = 60
	DefaultPolicyRepushMaxAttempts = 3
)

// JobRecoverWindow resolves the RECOV-01 recovery window (design §一). Unset
// (nil) → DefaultJobRecoverWindowSec; an explicit value ≤ 0 → 0, meaning recovery
// is OFF and a worker disconnect fails its in-flight jobs immediately (the
// pre-RECOV-01 behaviour). It is the ONE resolver every consumer (hub, serve
// orphan reconciliation) reads, so the "unset vs 0" distinction lives in a single
// place instead of being re-derived from a raw int.
func (c *Config) JobRecoverWindow() time.Duration {
	if c == nil || c.Server.JobRecoverWindowSec == nil {
		return DefaultJobRecoverWindowSec * time.Second
	}
	if *c.Server.JobRecoverWindowSec <= 0 {
		return 0
	}
	return time.Duration(*c.Server.JobRecoverWindowSec) * time.Second
}

// PolicyRepush resolves the finite retry policy used by the worker hub.
func (c *Config) PolicyRepush() (time.Duration, int) {
	timeout := DefaultPolicyRepushTimeoutSec
	maxAttempts := DefaultPolicyRepushMaxAttempts
	if c != nil && c.Server.PolicyRepush != nil {
		if c.Server.PolicyRepush.TimeoutSec > 0 {
			timeout = c.Server.PolicyRepush.TimeoutSec
		}
		if c.Server.PolicyRepush.MaxAttempts > 0 {
			maxAttempts = c.Server.PolicyRepush.MaxAttempts
		}
	}
	return time.Duration(timeout) * time.Second, maxAttempts
}

// EffectiveMaxTimeoutSec resolves the ONE ceiling a job in projectKey is clamped
// against (bd h-aii-s9ck): the project's max_timeout_sec when set, else the
// server's max_job_timeout_sec, else DefaultMaxJobTimeoutSec. A project override
// is a REPLACEMENT rather than a tightening, so it may exceed the server value.
// Callers: the job submit clamp (and its "clamped" report) and serve's supervisor
// reconciler — both must see the same number, hence one resolver on *Config.
func (c *Config) EffectiveMaxTimeoutSec(projectKey string) int {
	sec, _ := c.EffectiveMaxTimeout(projectKey)
	return sec
}

// Sources of the job timeout ceiling (EffectiveMaxTimeout, job.timeout_limit_source).
const (
	TimeoutLimitProject = "project"
	TimeoutLimitServer  = "server"
)

// EffectiveMaxTimeout is EffectiveMaxTimeoutSec plus WHERE the number came from:
// "project" (projects.<key>.max_timeout_sec) or "server" (server.max_job_timeout_sec,
// including the built-in default when that is unset).
func (c *Config) EffectiveMaxTimeout(projectKey string) (sec int, source string) {
	if p, ok := c.Projects[projectKey]; ok && p.MaxTimeoutSec > 0 {
		return p.MaxTimeoutSec, TimeoutLimitProject
	}
	if c.Server.MaxJobTimeoutSec > 0 {
		return c.Server.MaxJobTimeoutSec, TimeoutLimitServer
	}
	return DefaultMaxJobTimeoutSec, TimeoutLimitServer
}

// TimeoutLimitKey names the config key behind a timeout limit source for a project.
func TimeoutLimitKey(source, projectKey string) string {
	switch source {
	case TimeoutLimitProject:
		return "projects." + projectKey + ".max_timeout_sec"
	case TimeoutLimitServer:
		return "server.max_job_timeout_sec"
	}
	return ""
}

// HasExplicitExchangeSubdir reports whether this project uses the old exchange-based
// layout because an exchange subdir was explicitly configured at either scope.
func (c *Config) HasExplicitExchangeSubdir(p ProjectConfig) bool {
	return p.ExchangeSubdir != "" || c != nil && c.Storage.DefaultExchangeSubdir != ""
}

// UsesDefaultResultPath reports whether result files use the new project-root layout.
// Any explicit storage/project path setting preserves the historical exchange-based path.
func (c *Config) UsesDefaultResultPath(p ProjectConfig) bool {
	if c == nil {
		return false
	}
	return c.Storage.Root == "" && !c.HasExplicitExchangeSubdir(p) &&
		p.ResultSubdir == "" && c.Storage.DefaultResultSubdir == ""
}

// ResolvedExchangeSubdir returns the effective exchange subdir for a project,
// falling back to the storage default (or the hard default) when unset.
func (c *Config) ResolvedExchangeSubdir(p ProjectConfig) string {
	if p.ExchangeSubdir != "" {
		return p.ExchangeSubdir
	}
	if c != nil && c.Storage.DefaultExchangeSubdir != "" {
		return c.Storage.DefaultExchangeSubdir
	}
	return DefaultExchangeSubdir
}

// ResolvedResultSubdir returns the effective result subdir shown by config/project
// commands. The new default is rooted at the project, while any explicit path setting
// keeps the historical result subdir spelling.
func (c *Config) ResolvedResultSubdir(p ProjectConfig) string {
	if p.ResultSubdir != "" {
		return p.ResultSubdir
	}
	if c != nil && c.Storage.DefaultResultSubdir != "" {
		return c.Storage.DefaultResultSubdir
	}
	if c != nil && c.HasExplicitExchangeSubdir(p) {
		return legacyResultSubdir
	}
	return DefaultResultSubdir
}

// WorkConfig is the top-level `work:` block (work items, design 2026-10-05).
type WorkConfig struct {
	// DigestTime is the local wall-clock time ("HH:MM") the daily `work.digest`
	// notification is sent at. Empty keeps DefaultWorkDigestTime.
	DigestTime string `yaml:"digest_time,omitempty"`
	// DigestEnabled switches the daily digest off with an explicit false. Pointer:
	// unset means ON.
	DigestEnabled *bool `yaml:"digest_enabled,omitempty"`

	// W2a passive tidy-up (design §14.2). SummarizerAgent is the cli-agent that runs the
	// one-shot, read-only, tool-less summarizer job (default DefaultWorkSummarizerAgent);
	// SummarizerArgs are its extra argv (default: a cheap-model preset for claude, see
	// SummarizerArgsOrDefault); SummarizerProject names the project the job runs in
	// (default: the work item's own project when it admits the agent and the local runner, else the built-in `default` project).
	SummarizerAgent   string   `yaml:"summarizer_agent,omitempty"`
	SummarizerArgs    []string `yaml:"summarizer_args,omitempty"`
	SummarizerProject string   `yaml:"summarizer_project,omitempty"`
	// SummarizerSessionMaxRuns / SummarizerSessionMaxAge rotate the summarizer's own
	// agent session: it serves at most this many tidy-ups (default 20) and is replaced
	// once it is older than the age (default 24h), so one long-lived session cannot grow
	// without bound and does not carry yesterday's work forever.
	SummarizerSessionMaxRuns int    `yaml:"summarizer_session_max_runs,omitempty"`
	SummarizerSessionMaxAge  string `yaml:"summarizer_session_max_age,omitempty"`
	// SummarizeEnabled switches the automatic tidy-up off with an explicit false
	// (pointer: unset = ON). The manual 「整理」 action stays available.
	SummarizeEnabled *bool `yaml:"summarize_enabled,omitempty"`
	// SummarizeIdleMin is how long a session must be idle before it is tidied up
	// (default 15). SummarizeMinIntervalMin is the minimum gap between two tidy-ups of
	// one session (default 30). SummarizeDailyLimit caps automatic runs per day
	// (default 50; a negative value means unlimited).
	SummarizeIdleMin        int `yaml:"summarize_idle_min,omitempty"`
	SummarizeMinIntervalMin int `yaml:"summarize_min_interval_min,omitempty"`
	SummarizeDailyLimit     int `yaml:"summarize_daily_limit,omitempty"`
	// AutoHandoff turns the automatic hand-over request (when a person parks an item or
	// marks it needs_onsite) off with an explicit false (pointer: unset = ON).
	AutoHandoff *bool `yaml:"auto_handoff,omitempty"`
	// RequestTimeoutMin is how long a report / hand-over request may stay unanswered
	// before it expires and the item is tidied up instead (default 30).
	RequestTimeoutMin int `yaml:"request_timeout_min,omitempty"`
	// NeedsMeNotify turns the `work.needs_me` notification on (pointer: unset = OFF —
	// unlike the digest it is chatty, so it is opt-in). NeedsMeThrottleMin is the
	// minimum gap between two such notifications for ONE work item (default 30).
	NeedsMeNotify      *bool `yaml:"needs_me_notify,omitempty"`
	NeedsMeThrottleMin int   `yaml:"needs_me_throttle_min,omitempty"`
	// StallAfter is how long an active work item / running plan may go without journal,
	// linked-job or session activity before the Today lane marks it stalled (N3 §3.2), as
	// a Go duration ("4h", "90m"). Empty = DefaultWorkStallAfter.
	StallAfter string `yaml:"stall_after,omitempty"`
}

// DefaultWorkStallAfter is the stall threshold when work.stall_after is unset.
const DefaultWorkStallAfter = 4 * time.Hour

// StallAfterDuration resolves work.stall_after; a malformed or non-positive value (which
// validate refuses on load) falls back to the default.
func (w WorkConfig) StallAfterDuration() time.Duration {
	if v := strings.TrimSpace(w.StallAfter); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			return d
		}
	}
	return DefaultWorkStallAfter
}

// W2a work defaults.
const (
	DefaultWorkSummarizerAgent    = "claude"
	DefaultWorkSummarizeIdleMin   = 15
	DefaultWorkSummarizeIntervalM = 30
	DefaultWorkSummarizeDaily     = 50
	DefaultWorkRequestTimeoutMin  = 30
	DefaultWorkNeedsMeThrottleMin = 30
	// DefaultWorkSummarizerSessionRuns / Age are how long one summarizer session is
	// reused before it is replaced by a fresh one.
	DefaultWorkSummarizerSessionRuns = 20
	DefaultWorkSummarizerSessionAge  = 24 * time.Hour
)

// SummarizerSessionRuns is the number of tidy-ups one summarizer session serves before
// it is rotated (0 unset = the default; a negative value means never rotate by count).
func (w WorkConfig) SummarizerSessionRuns() int {
	if w.SummarizerSessionMaxRuns < 0 {
		return 0
	}
	return posOr(w.SummarizerSessionMaxRuns, DefaultWorkSummarizerSessionRuns)
}

// SummarizerSessionAge is how long one summarizer session may be reused (a negative /
// malformed value falls back to the default; validate refuses it on load).
func (w WorkConfig) SummarizerSessionAge() time.Duration {
	if v := strings.TrimSpace(w.SummarizerSessionMaxAge); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d >= 0 {
			return d
		}
	}
	return DefaultWorkSummarizerSessionAge
}

// SummarizerAgentName is the configured summarizer agent or the default.
func (w WorkConfig) SummarizerAgentName() string {
	if a := strings.TrimSpace(w.SummarizerAgent); a != "" {
		return a
	}
	return DefaultWorkSummarizerAgent
}

// SummarizerArgsOrDefault returns the extra argv of the summarizer job: the configured
// list, or — for the default claude agent only — a cheap-model, no-tools preset that
// also leaves no session file behind. Any
// other agent without args gets none (the operator picks its model).
func (w WorkConfig) SummarizerArgsOrDefault() []string {
	if len(w.SummarizerArgs) > 0 {
		return append([]string(nil), w.SummarizerArgs...)
	}
	if w.SummarizerAgentName() == DefaultWorkSummarizerAgent {
		return []string{"--model", "haiku", "--tools", "", "--no-session-persistence"}
	}
	return nil
}

// SummarizeOn reports whether the automatic tidy-up is on (default true).
func (w WorkConfig) SummarizeOn() bool { return w.SummarizeEnabled == nil || *w.SummarizeEnabled }

// AutoHandoffOn reports whether parking / needs_onsite auto-requests a hand-over.
func (w WorkConfig) AutoHandoffOn() bool { return w.AutoHandoff == nil || *w.AutoHandoff }

func posOr(v, def int) int {
	if v > 0 {
		return v
	}
	return def
}

// SummarizeIdle is the idle threshold before a session is tidied up.
func (w WorkConfig) SummarizeIdle() time.Duration {
	return time.Duration(posOr(w.SummarizeIdleMin, DefaultWorkSummarizeIdleMin)) * time.Minute
}

// SummarizeMinInterval is the minimum gap between two tidy-ups of one session.
func (w WorkConfig) SummarizeMinInterval() time.Duration {
	return time.Duration(posOr(w.SummarizeMinIntervalMin, DefaultWorkSummarizeIntervalM)) * time.Minute
}

// SummarizeDaily is the cap of automatic tidy-ups per day; 0 = unlimited.
func (w WorkConfig) SummarizeDaily() int {
	switch {
	case w.SummarizeDailyLimit < 0:
		return 0
	case w.SummarizeDailyLimit == 0:
		return DefaultWorkSummarizeDaily
	}
	return w.SummarizeDailyLimit
}

// validate rejects values that cannot mean anything (a negative threshold). A negative
// summarize_daily_limit is the documented "unlimited" and stays legal.
func (w WorkConfig) validate() error {
	for name, v := range map[string]int{
		"work.summarize_idle_min": w.SummarizeIdleMin, "work.summarize_min_interval_min": w.SummarizeMinIntervalMin,
		"work.request_timeout_min": w.RequestTimeoutMin, "work.needs_me_throttle_min": w.NeedsMeThrottleMin,
	} {
		if v < 0 {
			return fmt.Errorf("%s must not be negative (got %d); leave it unset for the default", name, v)
		}
	}
	if a := strings.TrimSpace(w.SummarizerAgent); a != w.SummarizerAgent {
		return fmt.Errorf("work.summarizer_agent %q has surrounding whitespace", w.SummarizerAgent)
	}
	if v := strings.TrimSpace(w.StallAfter); v != "" {
		if d, err := time.ParseDuration(v); err != nil || d <= 0 {
			return fmt.Errorf("work.stall_after %q must be a positive duration such as 4h or 90m", w.StallAfter)
		}
	}
	if v := strings.TrimSpace(w.SummarizerSessionMaxAge); v != "" {
		if d, err := time.ParseDuration(v); err != nil || d <= 0 {
			return fmt.Errorf("work.summarizer_session_max_age %q must be a positive duration such as 24h or 90m", w.SummarizerSessionMaxAge)
		}
	}
	return nil
}

// NeedsMeNotifyOn reports whether work.needs_me notifications are on (default OFF).
func (w WorkConfig) NeedsMeNotifyOn() bool { return w.NeedsMeNotify != nil && *w.NeedsMeNotify }

// NeedsMeThrottle is the per-item minimum gap between two work.needs_me notifications.
func (w WorkConfig) NeedsMeThrottle() time.Duration {
	return time.Duration(posOr(w.NeedsMeThrottleMin, DefaultWorkNeedsMeThrottleMin)) * time.Minute
}

// RequestTimeout is how long a report / hand-over request may stay unanswered.
func (w WorkConfig) RequestTimeout() time.Duration {
	return time.Duration(posOr(w.RequestTimeoutMin, DefaultWorkRequestTimeoutMin)) * time.Minute
}

// DefaultWorkDigestTime is the daily digest time when work.digest_time is unset.
const DefaultWorkDigestTime = "09:00"

// WorkDigestEnabled reports whether the daily digest is on (default true).
func (w WorkConfig) WorkDigestEnabled() bool { return w.DigestEnabled == nil || *w.DigestEnabled }

// DigestClock resolves digest_time to (hour, minute); a malformed or empty value
// falls back to DefaultWorkDigestTime so a typo never silently disables the digest.
func (w WorkConfig) DigestClock() (hour, minute int) {
	for _, v := range []string{strings.TrimSpace(w.DigestTime), DefaultWorkDigestTime} {
		var h, m int
		if n, err := fmt.Sscanf(v, "%d:%d", &h, &m); err == nil && n == 2 && h >= 0 && h < 24 && m >= 0 && m < 60 {
			return h, m
		}
	}
	return 9, 0
}

// Scope-discipline modes of ProjectConfig.ScopeDiscipline (gofer-3nxa.3).
const (
	ScopeDisciplineAuto = "auto"
	ScopeDisciplineOn   = "on"
	ScopeDisciplineOff  = "off"
)

// EffectiveScopeDiscipline is the project's scope-discipline mode with the default
// (auto) applied to an unset value.
func (p ProjectConfig) EffectiveScopeDiscipline() string {
	if v := strings.ToLower(strings.TrimSpace(p.ScopeDiscipline)); v != "" {
		return v
	}
	return ScopeDisciplineAuto
}

// EffectiveKnowledgeCapture is the project's knowledge-capture mode (gofer-3nxa.2;
// the ScopeDiscipline* values) with the default (auto) applied to an unset value.
func (p ProjectConfig) EffectiveKnowledgeCapture() string {
	if v := strings.ToLower(strings.TrimSpace(p.KnowledgeCapture)); v != "" {
		return v
	}
	return ScopeDisciplineAuto
}

// Tracker-prime modes of ProjectConfig.TrackerPrime (gofer-krzy).
const (
	// TrackerPrimeRepo injects the tracker of the git repository the job's cwd
	// belongs to; the upward search stops at that repository's top.
	TrackerPrimeRepo = "repo"
	// TrackerPrimeNearest (the default) injects the nearest ancestor tracker,
	// whichever repository it sits in.
	TrackerPrimeNearest = "nearest"
	// TrackerPrimeOff injects no tracker-prime section at all.
	TrackerPrimeOff = "off"
)

// EffectiveTrackerPrime is the project's tracker-prime mode with the default
// (nearest) applied to an unset value.
func (p ProjectConfig) EffectiveTrackerPrime() string {
	if v := strings.ToLower(strings.TrimSpace(p.TrackerPrime)); v != "" {
		return v
	}
	return TrackerPrimeNearest
}

// AgentBudgetMap is how an agent takes the soft budget of a job (AgentConfig.AgentBudget).
// Each dimension is declared by an argv fragment (carrying the {{budget_tokens}} /
// {{budget_cost_usd}} placeholder) and/or the name of an environment variable the value
// is exported as. A cli-agent uses the argv fragment when present and the variable
// otherwise; an acp-agent has no per-job argv slot of its own, so it prefers the
// variable (its launch argv still takes the fragment when no variable is declared). A
// dimension with neither is not supported by the agent.
type AgentBudgetMap struct {
	TokensArgs []string `yaml:"tokens_args,omitempty"`
	CostArgs   []string `yaml:"cost_args,omitempty"`
	TokensEnv  string   `yaml:"tokens_env,omitempty"`
	CostEnv    string   `yaml:"cost_env,omitempty"`
}

// SupportsTokens reports whether the agent takes a token budget. Safe on nil.
func (m *AgentBudgetMap) SupportsTokens() bool {
	return m != nil && (len(m.TokensArgs) > 0 || m.TokensEnv != "")
}

// SupportsCost reports whether the agent takes a USD cost budget. Safe on nil.
func (m *AgentBudgetMap) SupportsCost() bool {
	return m != nil && (len(m.CostArgs) > 0 || m.CostEnv != "")
}
