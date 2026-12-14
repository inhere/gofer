package worker

import (
	"github.com/inhere/gofer/internal/agent"
	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/wsproto"
)

// ProjectPolicy projects a server Policy onto the worker's LOCAL config (T5-E). The
// project set is a COMPLETE-SNAPSHOT REPLACEMENT (E-B1): the returned cfg carries
// exactly the policy's projects (a shorter/empty policy revokes the missing ones —
// never a merge). A project whose host_path maps to no local root is REJECTED (never
// admitted with an empty HostPath, which filepath.Abs would resolve to the process
// CWD — verification 8). The `default` project is the exception: it is NODE-LOCAL
// (design 2026-12-14-default-project-node-local-design.md), so its local path is this
// node's own workspace and the pushed host_path is ignored (never mapped through
// roots — a server's workspace is not this machine's). Everything else is a straight
// structure map:
//
//   - AllowedRunners is ALWAYS ["local"] (a worker executes dispatches locally);
//   - AllowExec is the policy's AND the worker's exec guard (guards only tighten);
//   - AllowedAgents is passed through VERBATIM — no intersection with cfg.Agents, whose
//     empty-list-means-all semantics would silently open every agent (D6, verification 13);
//   - AllowInteractive is the resolved project switch AND the worker's interactive
//     guard (guards only tighten; a pre-AGT-02 server sends no switch and then the
//     deprecated wire list decides — policyAllowsInteractive). AGT-02 0.3 removed the
//     narrowing list, so the worker's local project carries ONLY this switch — there is
//     no second gate left to clear;
//   - MaxConcurrentJobs / CaptureDiff are passed through verbatim (H2: dropping them
//     would silently mean unlimited concurrency / diff-on, verification 14).
//
// container_path / default_agent / storage / exchange_subdir / result_subdir / agent
// definitions are deliberately NOT projected (§4.4): the worker's own WorkerConfigToConfig
// supplies them, and cfg.Agents is left to agent.Resolve inside core.ReloadWith.
func ProjectPolicy(wc *config.WorkerConfig, p wsproto.Policy) (*config.Config, []wsproto.AppliedRejection) {
	cfg := WorkerConfigToConfig(wc) // storage/agents/runners/db/defaults; Projects replaced below
	projects := make(map[string]config.ProjectConfig, len(p.Projects))
	var rejected []wsproto.AppliedRejection
	for _, pp := range p.Projects {
		host, reason := projectHostPath(wc, pp)
		if reason != "" {
			rejected = append(rejected, wsproto.AppliedRejection{Key: pp.Key, Reason: reason})
			continue // never admit an empty HostPath (verification 8)
		}
		projects[pp.Key] = config.ProjectConfig{
			HostPath:          host,
			AllowedRunners:    []string{"local"},
			AllowExec:         pp.AllowExec && wc.Guards.IsExecAllowed(),
			AllowedAgents:     pp.AllowedAgents,
			AllowInteractive:  policyAllowInteractive(pp, wc),
			MaxConcurrentJobs: pp.MaxConcurrentJobs,
			CaptureDiff:       pp.CaptureDiff,
			// The worker needs the original mode to check remaining dirty files
			// after an automatic continuation; it never owns review/resume.
			OnUncommitted:     pp.OnUncommitted,
			UncommittedIgnore: pp.UncommittedIgnore,
			// The server's RESOLVED job-timeout ceiling (bd h-aii-s9ck). Adopting it
			// makes the worker's own submit clamp a no-op on a dispatched job whose
			// timeout the server already admitted — the server stays the single source
			// of truth for a worker job's timeout. 0 (pre-change server) => the worker
			// keeps its own config ceiling.
			MaxTimeoutSec: pp.MaxTimeoutSec,
			// GATE-01: the acp-agent job runs HERE, so the approval gate must ride the
			// policy. The server already resolved the defaults; a pre-GATE server sends
			// nothing (nil) and the worker's own default (off) applies.
			Approval: approvalFromPolicy(pp.Approval),
		}
	}
	cfg.Projects = projects // COMPLETE snapshot replace (E-B1); empty policy ⇒ empty set
	return cfg, rejected
}

// projectHostPath resolves the LOCAL directory a policy project runs in on this node,
// or the reason it has none ("" = resolved).
//
//   - `default` is NODE-LOCAL (config.DefaultProjectKey): the executing node's own
//     workspace (config.WorkspaceDir(""), the directory the worker ensures at startup),
//     whatever host_path the server pushed. The server's host_path names a directory on
//     the SERVER's machine, so mapping it through this worker's roots could only ever
//     reject it — and it did, leaving a worker with two `default`s (2026-12-14 design).
//   - every other project is mapped through the worker's roots, unchanged.
//
// The returned path is this machine's own spelling (the same value the built-in
// injected `default` gets from config.WorkspaceDir), so a pushed `default` and an
// injected one name the project identically.
func projectHostPath(wc *config.WorkerConfig, pp wsproto.PolicyProject) (host, reason string) {
	if pp.Key == config.DefaultProjectKey {
		dir, err := config.WorkspaceDir("")
		if err != nil {
			return "", "workspace_unresolved" // no resolvable home: refuse rather than admit ""
		}
		return dir, ""
	}
	host, ok := wc.MapRoot(pp.HostPath)
	if !ok {
		return "", "path_outside_roots"
	}
	return host, ""
}

// approvalFromPolicy maps the pushed approval gate onto the worker's local project
// config (GATE-01 §1). A nil wire block (pre-GATE server) stays nil, so the worker's
// ProjectConfig.ApprovalPolicy resolves its own default; the kind lists are copied
// verbatim — nil means "unset" (defaults) while an explicitly empty list means "none",
// which is why the server forces empty lists to `[]` rather than null.
func approvalFromPolicy(ap *wsproto.ApprovalPolicy) *config.ApprovalConfig {
	if ap == nil {
		return nil
	}
	remember := ap.RememberAllowAlways
	return &config.ApprovalConfig{
		Mode:                ap.Mode,
		AutoAllowKinds:      ap.AutoAllowKinds,
		AskKinds:            ap.AskKinds,
		AutoAllowTools:      ap.AutoAllowTools,
		AskTools:            ap.AskTools,
		TimeoutSec:          ap.TimeoutSec,
		OnTimeout:           ap.OnTimeout,
		RememberAllowAlways: &remember,
	}
}

// policyAllowsInteractive reports whether the POLICY's project asks for interactive
// jobs, ignoring the worker guard: the server's resolved allow_interactive, absent
// meaning denied. (The pre-AGT-02 fallback that read the wire narrowing list was
// removed in v0.47 — G032.)
func policyAllowsInteractive(pp wsproto.PolicyProject) bool {
	return pp.AllowInteractive != nil && *pp.AllowInteractive
}

// policyAllowInteractive resolves the worker-side project switch: the server's ask
// AND the worker's own guard (a guard only ever tightens, so an explicit
// guards.allow_interactive:false denies regardless of the pushed policy). The result is
// always explicit, so the worker's local project never depends on the wire field again.
func policyAllowInteractive(pp wsproto.PolicyProject, wc *config.WorkerConfig) *bool {
	allowed := policyAllowsInteractive(pp) && wc.Guards.IsInteractiveAllowed()
	return &allowed
}

// DiagnosePolicy computes the READ-ONLY Applied.Degraded list: projects the worker
// applied but with a capability the policy asked for gated off (guards) or an allowed
// agent the host does not have. It runs AFTER ReloadWith on the applied cfg, so it
// never writes config — pure diagnostics for the Cluster page, never routing.
func DiagnosePolicy(cfg *config.Config, p wsproto.Policy, wc *config.WorkerConfig, detected map[string]agent.DetectResult) []wsproto.AppliedDegrade {
	var out []wsproto.AppliedDegrade
	for _, pp := range p.Projects {
		if _, ok := cfg.Projects[pp.Key]; !ok {
			continue // rejected (path_outside_roots); not applied, not degraded
		}
		if pp.AllowExec && !wc.Guards.IsExecAllowed() {
			out = append(out, wsproto.AppliedDegrade{Key: pp.Key, Gate: "exec"})
		}
		if policyAllowsInteractive(pp) && !wc.Guards.IsInteractiveAllowed() {
			out = append(out, wsproto.AppliedDegrade{Key: pp.Key, Gate: "interactive"})
		}
		for _, a := range pp.AllowedAgents {
			if !workerAgentAvailable(cfg, detected, a) {
				out = append(out, wsproto.AppliedDegrade{Key: pp.Key, Gate: "agent_unavailable:" + a})
			}
		}
	}
	return out
}

// workerAgentAvailable reports whether agent key resolves on this worker AND (when
// probed) its CLI was found. Unresolvable ⇒ unavailable; resolvable-but-unprobed ⇒
// assumed available (do not over-report a degrade for an agent we simply did not probe).
func workerAgentAvailable(cfg *config.Config, detected map[string]agent.DetectResult, key string) bool {
	if _, ok := agent.ResolveAgent(cfg, key); !ok {
		return false
	}
	if res, probed := detected[key]; probed {
		return res.Available
	}
	return true
}

// WorkerConfigToConfig maps a WorkerConfig onto the server-shaped config.Config
// so buildCore can assemble the worker's local job service. The worker has no
// server.workers / token / web console; its hub singleton stays idle (no worker
// runners are configured locally).
//
// It is a pure STRUCTURE mapping and must stay one: it does NOT detect agent CLIs and
// does NOT merge the built-in agent templates (P2 T0-B). That merge belongs to
// agent.Resolve, invoked exactly once per config snapshot by core.Build / core.ReloadWith,
// both of which every caller here runs immediately afterwards. Merging here as well
// would (a) probe the host twice per startup and (b) hand Build a config whose injected
// keys already exist — which Build would read as operator declarations and promote to
// un-gated escape hatches, leaving the detect gate effective only on the first pass.
func WorkerConfigToConfig(wc *config.WorkerConfig) *config.Config {
	cfg := &config.Config{
		Storage:  wc.Storage,
		Projects: wc.Projects,
		Agents:   wc.Agents,
		Runners:  wc.Runners,
		// CFG-16: the job service renders cfg.Tools into the prompt on whichever
		// machine runs the job, so the worker's own declaration lands here.
		Tools: wc.Tools,
	}
	// Pin the worker's metadata db to its id-namespaced path (<config-dir>/worker/
	// <worker-id>.db by default) so it never collides with a serve's gofer.db in a
	// shared config dir; an explicit db_path / root is honoured (ResolveWorkerDBPath).
	cfg.Storage.DBPath = cfg.ResolveWorkerDBPath(wc.WorkerID)
	// Defaults (result subdirs / nil maps) so the local store + registries behave
	// identically to a serve process.
	config.ApplyDefaults(cfg)
	return cfg
}
