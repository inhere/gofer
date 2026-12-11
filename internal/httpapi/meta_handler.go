package httpapi

import (
	"log/slog"
	"net/http"
	"sort"

	"github.com/gookit/rux/v2"

	"github.com/inhere/gofer/internal/agent"
	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/settings"
	"github.com/inhere/gofer/internal/util"
)

// metaResp is the read-only form-options aggregate for the web console submit
// form (G4 / design §6.4). It bundles everything the NewJob form needs in one
// authed GET so the front-end does not fan out across /v1/projects, /v1/agents
// and /v1/runners. All data is read from the config snapshot + the same worker
// connected-state source as /v1/runners (WorkerStatus). Navigation preferences are
// read from the extension settings service.
type metaResp struct {
	Projects  []metaProject `json:"projects"`
	Agents    []metaAgent   `json:"agents"`
	Runners   []metaRunner  `json:"runners"`
	Workers   []metaWorker  `json:"workers"`
	NavHidden []string      `json:"nav_hidden"`
}

// metaProject carries the per-project allowlists the form uses to constrain the
// agent / runner dropdowns once a project is picked (plan P3-b). WorkerOnly marks
// a project that has NO host config and is defined only on an online worker
// (federation follow-up): it is surfaced so a worker-runner submit can target it,
// but consumers that cannot run it locally (workflows, baseline/local pickers)
// filter it out by this flag. Worker-only entries carry empty allowlists.
//
// AllowInteractive / AllowExec mirror the admission gates that are INDEPENDENT of
// AllowedAgents (job/config.go): an interactive job needs the project switch on, and an
// exec-type agent needs allow_exec on a LOCAL runner (worker/peer enforce their own).
// Without them the form cannot tell a selectable agent from one that is guaranteed to
// be rejected at submit. The AGT-02 narrowing list is NOT mirrored: 0.3 removed it, so
// the switch is the only interactive gate left on a project.
//
// AllowExec and AllowInteractive are emitted UNCONDITIONALLY (no omitempty): the web
// console is served from disk (--web-dir) while the binary ships separately, so a new
// console can run against an older server. The console distinguishes "gate says
// false" from "this server predates the field" by presence — omitting false would
// collapse the two and make the old server look like allow_exec/allow_interactive
// =false (hiding every exec / interactive agent).
type metaProject struct {
	Key              string   `json:"key"`
	AllowedAgents    []string `json:"allowed_agents"`
	AllowedRunners   []string `json:"allowed_runners"`
	AllowInteractive bool     `json:"allow_interactive"`
	AllowExec        bool     `json:"allow_exec"`
	DefaultAgent     string   `json:"default_agent,omitempty"`
	WorkerOnly       bool     `json:"worker_only,omitempty"`
	// Injected marks the built-in `default` project the operator did not declare.
	Injected bool `json:"injected,omitempty"`
	// HostPath / ContainerPath let a client node (whose local config has no
	// projects) match its working directory to a project key; the same values are
	// already public in GET /v1/projects/{key}.
	HostPath      string `json:"host_path,omitempty"`
	ContainerPath string `json:"container_path,omitempty"`
}

// metaAgent is one selectable agent: its key, type (cli-agent vs exec) which the
// form keys on to show a prompt textarea (cli-agent) or a command input (exec), and
// the interactive flag (P4) so the cascade can filter interactive agents. Type +
// interactive come from the RESOLVED agent registry (built-in exec included with
// type exec), not the raw cfg.Agents map (consistency with P1's worker report).
type metaAgent struct {
	Key         string `json:"key"`
	Type        string `json:"type"`
	Interactive bool   `json:"interactive,omitempty"`
	Batch       bool   `json:"batch"`
}

// metaRunner is one selectable runner: name + type (local / peer-http / worker).
// runner=worker drives the optional worker_id / worker_labels picker.
//
// WorkerID (type=worker only) is the worker this runner is PINNED to in config.
// The submit path already resolves it — an empty request worker_id falls back to
// it for both the capability gate (job.capabilitiesFor) and dispatch (D4) — so the
// form must see it too: without it the cascade cannot narrow agents/projects until
// the user redundantly re-picks the very worker the runner already names.
type metaRunner struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	WorkerID string `json:"worker_id,omitempty"`
}

// metaWorker is one registered worker the form may target explicitly: its id,
// advertised labels and live connection state. Connected/labels come from the
// same WorkerStatus snapshot /v1/runners uses (so the two views agree); a
// configured-but-disconnected worker reports connected=false with no labels.
type metaWorker struct {
	ID       string   `json:"id"`
	Labels   []string `json:"labels,omitempty"`
	Projects []string `json:"projects,omitempty"`
	// Agents stays the bare-key list (back-compat); AgentCaps carries the typed
	// detail (key/type/interactive) the P4 cascade narrows the agent dropdown by.
	Agents    []string     `json:"agents,omitempty"`
	AgentCaps []AgentBrief `json:"agent_caps,omitempty"`
	// Rejected lists the projects its policy push could NOT apply (e.g. path_outside_roots).
	// They are still advertised in Projects — the worker injects its built-in `default`
	// over a rejected `default` key — so `gofer worker ls` marks them instead of letting
	// the list read as "this worker runs that project" (gofer-l1kn).
	Rejected []PolicyRejection `json:"rejected,omitempty"`
	// ProtocolVersion is the wire version the online worker registered with; the
	// form uses it to grey out runners that cannot host a resident ACP session
	// (needs >= wsproto.SessionJobMinProtocolVersion). Absent = offline / unknown.
	ProtocolVersion int  `json:"protocol_version,omitempty"`
	Connected       bool `json:"connected"`
}

// handleMeta returns the aggregated form options (G4). Each group is always a
// non-nil array. projects/agents/runners come from the config snapshot (same
// sources as /v1/projects, /v1/agents, /v1/runners); workers are the configured
// worker ids resolved against the WorkerStatus snapshot for connected/labels.
func (s *Server) handleMeta(c *rux.Context) {
	workers := s.metaWorkers()
	projects := s.metaProjects(workers)
	if ceil := s.ceilingOf(c); ceil != nil {
		// gofer-7798 第二期 (计划决策 2): the project and worker lists are the form's universe, so a
		// restricted caller gets only what its ceiling's projects / workers dimensions admit. An
		// unrestricted caller (nil ceiling) keeps both lists exactly as they were.
		if len(ceil.Projects) > 0 {
			kept := make([]metaProject, 0, len(projects))
			for _, p := range projects {
				if ceilingAllowsProject(ceil, p.Key) {
					kept = append(kept, p)
				}
			}
			projects = kept
		}
		if len(ceil.Workers) > 0 {
			kept := make([]metaWorker, 0, len(workers))
			for _, w := range workers {
				if ceil.AllowsWorker(w.ID) {
					kept = append(kept, w)
				}
			}
			workers = kept
		}
	}
	runners := s.metaRunners()
	if ceil := s.ceilingOf(c); ceil != nil && len(ceil.Runners) > 0 {
		// The runner list is the submit form's universe too, so the ceiling's runners dimension
		// narrows it the same way the today status bar does (计划决策 2).
		kept := make([]metaRunner, 0, len(runners))
		for _, r := range runners {
			if ceil.AllowsRunner(r.Name) {
				kept = append(kept, r)
			}
		}
		runners = kept
	}
	navHidden := []string{}
	if s.settings != nil {
		var err error
		navHidden, err = s.settings.GetStrings(settings.KeyWebNavHidden)
		if err != nil {
			slog.Warn("web navigation settings unavailable; using default", "key", settings.KeyWebNavHidden, "err", err)
			navHidden = []string{}
		} else {
			navHidden = nonNil(navHidden)
		}
	}
	c.JSON(http.StatusOK, metaResp{
		Projects:  projects,
		Agents:    s.metaAgents(),
		Runners:   runners,
		Workers:   workers,
		NavHidden: navHidden,
	})
}

// metaProjects lists every project with its allowlists, sorted by key. Allowed
// lists are normalised to non-nil arrays so the front-end never sees JSON null.
//
// After the host projects it appends worker-only projects: keys reported by an
// ONLINE worker (from the already-built workers list, connected-gated like
// agent_caps) that the host has no config for. Each is synthesized once (dedup
// across workers) with WorkerOnly=true and empty allowlists — the host cannot run
// it locally; only a submit targeting that worker can. A project defined on BOTH
// host and worker stays the single host entry (WorkerOnly=false, host wins).
// Order is deterministic: host projects (Registry.List order) then worker-only
// keys sorted.
func (s *Server) metaProjects(workers []metaWorker) []metaProject {
	keys := s.projects.List() // already sorted (project.Registry.List)
	out := make([]metaProject, 0, len(keys))
	host := make(map[string]struct{}, len(keys))
	for _, k := range keys {
		p, err := s.projects.Get(k)
		if err != nil {
			continue
		}
		host[k] = struct{}{}
		out = append(out, metaProject{
			Key:              k,
			AllowedAgents:    nonNil(p.AllowedAgents),
			AllowedRunners:   nonNil(p.AllowedRunners),
			AllowInteractive: p.IsInteractiveAllowed(),
			AllowExec:        p.AllowExec,
			DefaultAgent:     p.DefaultAgent,
			Injected:         s.projects.Config().IsInjectedProject(k),
			HostPath:         p.HostPath,
			ContainerPath:    p.ContainerPath,
		})
	}
	// Union of online workers' reported project keys not already host-defined.
	// workers[].Projects is only populated for connected workers (metaWorkers gate).
	seen := make(map[string]struct{})
	extra := make([]string, 0)
	for _, w := range workers {
		if !w.Connected {
			continue
		}
		for _, pk := range w.Projects {
			if pk == "" {
				continue
			}
			if _, ok := host[pk]; ok {
				continue // defined on host too → single host entry wins
			}
			if _, ok := seen[pk]; ok {
				continue // dedup across workers
			}
			seen[pk] = struct{}{}
			extra = append(extra, pk)
		}
	}
	sort.Strings(extra)
	// Worker-only entries carry empty gates: the host never runs them, so its
	// allowlists / allow_exec / allow_interactive do not apply — the worker validates
	// with its own config on dispatch. (Interactive IS still host-gated and therefore
	// unavailable for a worker-only project; see job/config.go's workerOnlyProject,
	// which synthesizes the same switched-off interactive state.)
	for _, pk := range extra {
		out = append(out, metaProject{
			Key:            pk,
			AllowedAgents:  nonNil(nil),
			AllowedRunners: nonNil(nil),
			WorkerOnly:     true,
		})
	}
	return out
}

// metaAgents lists every configured agent (key+type), sorted by key. It does NOT
// run the availability probe (that is /v1/agents' job); the form only needs the
// type to pick the prompt-vs-command input.
func (s *Server) metaAgents() []metaAgent {
	list := s.agents.List()
	keys := make([]string, 0, len(list))
	for k := range list {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]metaAgent, 0, len(keys))
	for _, k := range keys {
		batch, interactive := agent.Modes(list[k])
		out = append(out, metaAgent{Key: k, Type: list[k].Type, Interactive: interactive, Batch: batch})
	}
	return out
}

// metaRunners lists the implicit local runner plus every configured runner
// (name+type), local first then by name — mirroring /v1/runners' ordering.
func (s *Server) metaRunners() []metaRunner {
	out := make([]metaRunner, 0, util.CapSum(len(s.runners), 1))
	out = append(out, metaRunner{Name: runnerTypeLocal, Type: runnerTypeLocal})
	for name, rc := range s.runners {
		if rc.Type == runnerTypeLocal || name == runnerTypeLocal {
			continue // would collide with the implicit local row
		}
		mr := metaRunner{Name: name, Type: rc.Type}
		if rc.Type == runnerTypeWorker {
			mr.WorkerID = rc.WorkerID // config-pinned target (may be empty → labels-only runner)
		}
		out = append(out, mr)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Type == runnerTypeLocal && out[j].Type != runnerTypeLocal {
			return true
		}
		if out[j].Type == runnerTypeLocal && out[i].Type != runnerTypeLocal {
			return false
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// metaWorkers lists every registered worker (cfg.Server.Workers) with its live
// connection state and labels, sorted by id. Connected/labels reuse the same
// WorkerStatus source as /v1/runners: a nil registry (not wired) or an
// offline/never-connected worker yields connected=false with no labels.
func (s *Server) metaWorkers() []metaWorker {
	ids := make([]string, 0, len(s.workerConfigs()))
	for id := range s.workerConfigs() {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := make([]metaWorker, 0, len(ids))
	for _, id := range ids {
		mw := metaWorker{ID: id}
		if s.workers != nil {
			if ws, ok := s.workers.WorkerStatus(id); ok && ws.Connected {
				mw.Connected = true
				mw.Labels = ws.Labels
				mw.Projects = ws.Projects
				mw.Agents = ws.Agents
				mw.AgentCaps = ws.AgentCaps
				mw.Rejected = ws.PolicyRejected
				mw.ProtocolVersion = ws.ProtocolVersion
			}
		}
		out = append(out, mw)
	}
	return out
}

// workerConfigs returns the configured worker auth set (the registered worker
// ids), nil-safe for a Server built without a ServerConfig.
func (s *Server) workerConfigs() map[string]config.WorkerAuthConfig {
	cfg := s.serverCfg()
	if cfg == nil {
		return nil
	}
	return cfg.Workers
}

// nonNil returns a non-nil slice so empty allowlists serialise as [] not null.
func nonNil(in []string) []string {
	if in == nil {
		return []string{}
	}
	return in
}
