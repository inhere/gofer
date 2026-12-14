package core

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	yaml "github.com/goccy/go-yaml"

	"github.com/inhere/gofer/internal/agent"
	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/guest"
	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/job"
	"github.com/inhere/gofer/internal/job/driver"
	"github.com/inhere/gofer/internal/job/workflow"
	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/mail"
	"github.com/inhere/gofer/internal/project"
	"github.com/inhere/gofer/internal/ptyrelay"
	"github.com/inhere/gofer/internal/runner"
	acprunner "github.com/inhere/gofer/internal/runner/acp"
	localrunner "github.com/inhere/gofer/internal/runner/local"
	peerhttprunner "github.com/inhere/gofer/internal/runner/peerhttp"
	ptyrunner "github.com/inhere/gofer/internal/runner/pty"
	workerrunner "github.com/inhere/gofer/internal/runner/worker"
	"github.com/inhere/gofer/internal/sessionrelay"
	"github.com/inhere/gofer/internal/util"
	"github.com/inhere/gofer/internal/wshub"
	"github.com/inhere/gofer/internal/wsproto"
	"github.com/inhere/gofer/internal/xfer"
)

// Core bundles the runtime objects assembled from a loaded config: the
// project/agent registries, the runner set, the SQLite metadata store and the
// job service. Both `serve` (HTTP control plane) and `mcp` (stdio MCP server)
// wire the same Core so the MCP tools reuse the identical job.Service (plan §P8:
// "MCP 内部复用 job.Service", 不复制执行逻辑).
type Core struct {
	// snap holds the current (cfg, rev) generation behind a single atomic pointer
	// so any reader gets a self-consistent pair in ONE load (Snapshot/Config).
	// Replaces the old bare Cfg field (its unsynchronised concurrent reads were the
	// tools-cg4 data race). Written only under updateMu, in reloadLocked.
	snap atomic.Pointer[ConfigSnapshot]
	// updateMu serialises EVERY config write path (Update / Reload / ReloadWith):
	// clone → mut → save → reloadLocked all run under it so two concurrent writers
	// can never clone the same snapshot, lose an update, or mint two different
	// configs at the same Rev (B2). Network I/O (the policy broadcast) is
	// deliberately kept OUT of it — see flushPush (D-HIGH-5).
	updateMu sync.Mutex
	// startupRestart is the value each restart-class entry had when the process started
	// (restart_entries.go). Written once in Build, read under updateMu: a reload pins
	// those entries to it, so a stored value takes effect only after a restart.
	startupRestart map[string]config.StartupEntry
	// cfgPath is the file config.Save writes to inside the write transaction
	// (empty ⇒ resolved lazily to the user-level path, like the old registry).
	cfgPath string
	// pendingPush records the snapshot a completed write transaction still needs to
	// broadcast. reloadLocked stores it under updateMu; flushPush swaps it out and
	// does the actual PushPolicyAll AFTER the lock is released (never holding
	// updateMu across a network write).
	pendingPush atomic.Pointer[ConfigSnapshot]
	// pushHook, when non-nil, REPLACES the Hub broadcast in flushPush. It exists
	// only so a test can spy on / count the policy-broadcast decision without a live
	// worker connection (verification 4). Production leaves it nil and broadcasts
	// through the Hub.
	pushHook func()
	// onCommit, when non-nil, is called at the END of reloadLocked (UNDER updateMu),
	// exactly once per committed generation in commit order. Test-only: it lets a
	// concurrency test record every (rev, content) pair the serial transaction
	// produced and assert Rev is unique + strictly increasing (verification 5).
	// Production leaves it nil.
	onCommit func(ConfigSnapshot)
	// reloadHook runs after the atomic snapshot and component registries are
	// updated. Serve uses it for the small runtime policies that are intentionally
	// owned by httpapi (session relay and probe configuration).
	reloadHook func(*config.Config)

	Projects *project.Registry
	Agents   *agent.Registry
	Runners  map[string]runner.Runner
	Store    *jobstore.Store
	Jobs     *job.Service
	// Mail is the gofer 信箱's business layer (M2): sending a letter, resolving its
	// address and parking what cannot be delivered. It is built here because it needs no
	// process of its own — it reads and writes the same store and looks sessions up through
	// the relay's Find. Always non-nil after Build.
	Mail *mail.Service
	// Guest is the guest chat's domain service (design 2026-12-09-guest-chat). It is built here
	// over the same store and mailbox; the entry layer installs its OwnerChecker (SetOwners) —
	// until then the service fails closed. Always non-nil after Build.
	Guest *guest.Service
	// workflowEngine is the job-chain workflow engine bound to Jobs (layering design
	// §13). It is the WorkflowAdvancer injected into Jobs (finish→Advance) and the
	// handle serve/httpapi consume via Workflow() to drive workflow
	// submit/advance/query. Always non-nil after Build.
	workflowEngine *workflow.Engine
	// Hub is the ws-worker hub singleton (serve mounts it on /v1/workers/connect;
	// every type=worker runner references this one instance). Always non-nil.
	Hub            *wshub.Hub
	workerSelector *hubWorkerSelector
	// RelayNonces and PtyRelays are live-only serve-side PTY relay state shared by
	// worker dispatch, worker pty-connect (T5) and browser attach (T7).
	RelayNonces *ptyrelay.NonceStore
	PtyRelays   *ptyrelay.Registry
	// xferMgr is the XFER-01 transfer manager (staging area + journal + executors),
	// wired to the Hub's wire-level transfer call and the same metadata Store the jobs
	// use. Always non-nil after Build; read through Xfer().
	xferMgr *xfer.Manager
	// skillLib is the JOB-10 skill library: the store the four-level binding resolves
	// against plus the job seam that mounts/stages its files. Built once in Build and
	// always non-nil after it; read through Skills().
	skillLib *hubSkillLibrary
	// ruleLib is the JOB-06① rule library: the store the four-level binding resolves
	// against (the job seam injects the text into the prompt at submit). Built once in
	// Build and always non-nil after it; read through Rules().
	ruleLib *hubRuleLibrary
	// detector is the agent.Detector this Core resolved its config with. It is kept
	// so ReloadWith re-gates the built-in agent templates through the SAME seam the
	// process started with (a test's fake detector must not silently become the real
	// PATH probe on reload).
	detector agent.Detector
	// defaultProject: inject the built-in `default` project on Build and every
	// reload (WithBuiltinDefaultProject).
	defaultProject bool
}

// ConfigSnapshot is one atomic (config, revision) generation. Rev is the config
// generation counter — Build seeds it at 1 and every write transaction
// (reloadLocked) bumps it by 1, so a worker/consumer can drop any Policy whose
// Rev is not strictly newer than the one it already applied. A given Rev value
// therefore identifies exactly ONE config content (B2 verification 5).
type ConfigSnapshot struct {
	Cfg *config.Config
	Rev int64
}

// Snapshot returns the current (cfg, rev) generation in a SINGLE atomic load, so
// the caller never observes a cfg from one generation and a rev from another.
func (c *Core) Snapshot() ConfigSnapshot { return *c.snap.Load() }

// Config returns the current config pointer (= Snapshot().Cfg). It is the
// read-only accessor serve/etc use in place of the old bare Cfg field.
func (c *Core) Config() *config.Config { return c.snap.Load().Cfg }

// BuildOption customises Build.
type BuildOption func(*buildOptions)

type buildOptions struct {
	detector       agent.Detector
	cfgPath        string
	defaultProject bool
	// store, when set, REPLACES the metadata store Build would open: the caller has
	// already opened it and merged the stored callers into cfg (core.PrepareCallerStore),
	// because the merge has to happen before the components are assembled from cfg. The
	// Core takes the store over — its Close closes it (G051: the owner of a resource is the
	// one that closes it).
	store *jobstore.Store
}

// WithConfigPath tells the Core which file its write transaction (Core.Update)
// persists to. serve passes the discovered config path; when empty the save path
// is resolved lazily to the user-level config (config.UserConfigPath), matching
// the old registry write-back behaviour.
func WithConfigPath(path string) BuildOption {
	return func(o *buildOptions) { o.cfgPath = path }
}

// WithAgentDetector injects the agent.Detector that gates materialization of the
// built-in agent templates (agent.Resolve).
//
// Production callers omit it and get agent.DefaultDetector(). TESTS must inject
// agent.NoopDetector{} (or a fake): with the real probe, the resolved agent set — and
// therefore cfg.Agents, the caps report and any agent-name assertion — would depend on
// which CLIs happen to be installed on the machine running `go test`.
//
// The detector is remembered on the Core and reused by ReloadWith.
func WithAgentDetector(d agent.Detector) BuildOption {
	return func(o *buildOptions) { o.detector = d }
}

// WithBuiltinDefaultProject injects the built-in `default` project (the host's
// default workspace) when the config declares none. Every process that executes jobs
// opts in (serve, the MCP local backend, a worker): it is where gofer's own delivery
// jobs run when the session they serve belongs to no project (gofer-vin1), and a worker
// must therefore be able to run — and advertise — its OWN default workspace. The
// project is the machine's, so each machine derives it from its own config
// (WorkspaceDir); a server's `default` is never pushed to a worker (only projects naming
// a worker runner are). ReloadWith keeps the same choice, which is what re-adds it after
// a pushed Policy replaces the worker's project set.
func WithBuiltinDefaultProject() BuildOption {
	return func(o *buildOptions) { o.defaultProject = true }
}

// WithStore hands Build an already-open metadata store instead of letting it open (and
// create) one. It is what the serve process uses after core.PrepareCallerStore: the stored
// callers must be merged into cfg BEFORE the registries and the job service are built from
// it, so the store has to be open earlier than Build.
//
// A caller that does not pass it keeps the old behaviour (Build resolves the path and opens
// the store), which is the worker path: a worker never merges stored callers.
func WithStore(store *jobstore.Store) BuildOption {
	return func(o *buildOptions) { o.store = store }
}

// SetReloadHook installs a process-local observer for successful reloads. The
// callback must not perform network I/O; it runs in the serialized config
// transaction after the new snapshot is published.
func (c *Core) SetReloadHook(hook func(*config.Config)) { c.reloadHook = hook }

// Workflow returns the Core's workflow engine (the handle serve/httpapi consume to
// drive job-chain workflows). Always non-nil after Build.
func (c *Core) Workflow() *workflow.Engine { return c.workflowEngine }

// jobsShutdownTimeout bounds the job service's close protocol in Close, so a job that
// ignores cancellation cannot hold a stop (or a managed upgrade's restart) up.
const jobsShutdownTimeout = 10 * time.Second

// hubShutdownTimeout bounds how long Close waits for worker connections to close and
// record their jobs' recovering state.
const hubShutdownTimeout = 5 * time.Second

// Close releases the Core's owned resources — currently the SQLite metadata
// store. Callers (serve/mcp) defer it for graceful shutdown so WAL is
// checkpointed and the db handle closed cleanly (design §14).
//
// Worker connections close first (wshub.Hub.Shutdown waits until each dropped
// connection has put its jobs in `recovering` and persisted that). The job service
// shuts down next (job.Service.Shutdown: admission closed, the jobs
// this process runs cancelled and waited for, then their background work), so nothing
// still holds a connection when the store closes. The work / steward loops are not the
// Core's: they belong to the HTTP server, and serve stops them before this runs.
func (c *Core) Close() error {
	if c == nil || c.Store == nil {
		return nil
	}
	if c.Hub != nil {
		// Worker connections first: a dropped connection holds its jobs in
		// `recovering` and writes that to the store, which must still be open.
		ctx, cancel := context.WithTimeout(context.Background(), hubShutdownTimeout)
		if err := c.Hub.Shutdown(ctx); err != nil {
			slog.Warn("core.close: hub shutdown incomplete", "err", err)
		}
		cancel()
	}
	if c.xferMgr != nil {
		// Background deliveries write their outcome to the store.
		ctx, cancel := context.WithTimeout(context.Background(), hubShutdownTimeout)
		if err := c.xferMgr.Wait(ctx); err != nil {
			slog.Warn("core.close: xfer deliveries still running", "err", err)
		}
		cancel()
	}
	if c.Jobs != nil {
		ctx, cancel := context.WithTimeout(context.Background(), jobsShutdownTimeout)
		if err := c.Jobs.Shutdown(ctx); err != nil {
			slog.Warn("core.close: job shutdown incomplete", "err", err)
		}
		cancel()
	}
	return c.Store.Close()
}

// Build assembles the registries, runner set, metadata store and job service
// from cfg. It is the single wiring point shared by serve and mcp; peer-http
// runners declared in config are registered too (plan §11.1, P7). It opens the
// SQLite metadata db (design §11 ResolveDBPath) and returns an error if that
// fails, since the job service cannot operate without it.
func Build(cfg *config.Config, opts ...BuildOption) (*Core, error) {
	o := buildOptions{detector: agent.DefaultDetector()}
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}
	// THE single merge point (P2 T0-B): this is the only place a serve/mcp/worker
	// process detects the host's agent CLIs and materializes the built-in templates.
	// Every registry below is then wired from this one resolved snapshot, so the job
	// service, the caps report and `gofer agent list` cannot drift apart. Callers must
	// NOT pre-merge (see commands.workerConfigToConfig): a second merge would read the
	// already-injected keys as operator declarations and silently promote them to
	// un-gated escape hatches. Resolve is in-place, so a caller that derives its
	// capability report from the very cfg it passed here observes exactly what was applied.
	// The detect results of that one pass are cached on the agent registry (T5): every
	// availability READER (GET /v1/agents, the MCP ListAgents tool) then serves them
	// instead of re-probing per request.
	cfg, detected := agent.Resolve(cfg, o.detector)
	if o.defaultProject {
		config.InjectDefaultProject(cfg) // after Resolve: allowed_agents follows the detected agents
	}
	// Assemble the Core shell first so the project applier can close over it: every
	// project write (Registry.Add/Remove) is routed through THE single serial write
	// transaction c.Update (B2), which clones under updateMu, mutates only the
	// Projects map, saves the副本 and republishes. c's other fields are filled in
	// below and the initial snapshot is stored before Build returns — the applier is
	// only ever invoked at runtime, long after that.
	c := &Core{cfgPath: o.cfgPath, detector: o.detector, defaultProject: o.defaultProject}
	projects := project.NewRegistry(cfg, o.cfgPath, project.WithProjectApplier(
		func(mut func(map[string]config.ProjectConfig) error) error {
			return c.Update(func(next *config.Config) error {
				return next.MutateProjects(mut)
			})
		}))
	agents := agent.NewRegistryWith(cfg, detected)
	runners := map[string]runner.Runner{localrunner.Name: localrunner.New()}
	// ACP-01: the acp-agent runner is always available (no host backend needed — it
	// spawns the configured ACP server itself). Its key is the capability signal the
	// job service routes acp-agent jobs by (submit.go).
	runners[acprunner.Name] = acprunner.New()
	// WEB-03: register the pty runner variant ONLY when a pty backend is available
	// on this build/host. Its presence under key "pty" is the capability signal the
	// job service keys on to route interactive jobs (submit.go) — so job never
	// imports the pty packages (G022/G024). No pty backend ⇒ interactive jobs fall
	// through to their requested runner unchanged.
	if ptyrunner.Available() {
		runners[ptyrunner.Name] = ptyrunner.New()
	}

	// Build the ws-worker hub singleton ONCE (unlike peer-http, every worker
	// runner references the same hub instance). Its token→worker bindings come
	// from cfg.Server.Workers (review #1: worker_id is its own caller id).
	hub := wshub.New(workerBindings(cfg))
	hub.SetLanguageFn(func() i18n.Lang { return cfg.Language() })
	repushTimeout, repushAttempts := cfg.PolicyRepush()
	hub.SetPolicyRepush(repushTimeout, repushAttempts)
	// RECOV-01: hand the hub the worker reconnect window (server.job_recover_window_sec;
	// unset ⇒ 120s, explicit 0 ⇒ recovery disabled = pre-RECOV-01 behaviour). It is
	// resolved ONCE at assemble time, like the heartbeat timings: changing the window
	// is a restart-level setting, not a hot-reload one, so it never depends on which
	// config snapshot a later reload swaps in.
	hub.SetRecoverWindow(cfg.JobRecoverWindow())
	relayNonces := ptyrelay.NewNonceStore()
	ptyRelays := ptyrelay.NewRegistry()

	for name, rc := range cfg.Runners {
		switch rc.Type {
		case "peer-http":
			token := ""
			if rc.TokenEnv != "" {
				token = os.Getenv(rc.TokenEnv)
			}
			runners[name] = peerhttprunner.New(name, rc.BaseURL, token)
		case "worker":
			runners[name] = workerrunner.New(name, rc.WorkerID, hub,
				workerrunner.WithPtyRelay(relayNonces, ptyRelays),
				workerrunner.WithQueueMaxWait(workerQueueMaxWait(cfg)),
				workerrunner.WithLanguageFor(cfg.LanguageFor))
		}
	}
	store := o.store
	if store == nil {
		dbPath, err := cfg.ResolveDBPathChecked()
		if err != nil {
			return nil, err
		}
		opened, err := jobstore.Open(dbPath)
		if err != nil {
			return nil, fmt.Errorf("open metadata store: %w", err)
		}
		store = opened
	}
	if err := migrateLegacyCapabilities(cfg, store); err != nil {
		_ = store.Close()
		return nil, err
	}
	// Text the store writes (work journal lines, ...) is in the project's language; the
	// serve process replaces this with the live, reloadable resolution.
	store.SetLanguageFor(cfg.LanguageFor)
	if cfg.Storage.Root != "" {
		root, err := cfg.ResolveStorageRoot()
		if err != nil {
			_ = store.Close()
			return nil, err
		}
		store.SetSessionMessageLogRoot(root)
	}
	// Label-based worker auto-selection (P2/D3) reads live candidates from the hub
	// registry; allowed is the config-registered worker set so only in-册 ids are
	// ever considered.
	sel := &hubWorkerSelector{hub: hub, allowed: cfg.Server.Workers}
	jobs := job.NewService(cfg, projects, agents, runners, store, sel)
	// M2: the mailbox over the same store. Address resolution reuses sessionrelay.Find, so it
	// gets a relay service of its own — the relay is a pure store reader until a delivery seam
	// is wired, and this instance never delivers anything (the serve process's relay owns the
	// delivery ladder, the web messages and the outbox).
	c.Mail = mail.NewService(store, sessionrelay.NewService(store))
	// A letter to a job needs the job layer's word on whether that job can ever take one
	// (gofer-0n6r): a one-off run cannot, and neither can an ended job.
	c.Mail.SetSessionJobCheck(mail.SessionJobLookup(jobs.Get))
	c.Mail.SetLanguageFn(func() i18n.Lang { return cfg.Language() })
	c.Guest = guest.New(guest.Config{Store: store, Mailer: c.Mail, Dir: filepath.Dir(cfg.ResolveDBPath()),
		Retention: cfg.EffectiveGuest().Retention, Scan: guestSecretScan,
		Lang: func() i18n.Lang { return cfg.Language() }})
	// RECOV-01 R4: let the hub ADOPT the `recovering` jobs a PREVIOUS serve process left
	// in the store. The hub cannot see the store (it depends on wsproto only) and the
	// job service cannot see the wire, so the two are bridged here, at assemble time,
	// before any connection is accepted — the first worker to reconnect is already
	// reconciled.
	hub.SetAdopter(NewJobAdopter(hub, jobs))
	// Bind the workflow engine to the job service (layering design §13.4): the engine
	// reads/drives job-chain workflows over jobs, and is injected back as the
	// WorkflowAdvancer so finish() can advance a chain when a step-job reaches terminal.
	eng := workflow.NewEngine(jobs)
	jobs.SetWorkflow(eng)
	// The plan driver observes the job service's plan events (record level: it only
	// writes its own tables) and is injected back as the job.PlanDriver seam.
	jobs.SetPlanDriver(driver.NewEngine(jobs))
	c.Projects = projects
	c.Agents = agents
	c.Runners = runners
	c.Store = store
	c.Jobs = jobs
	c.workflowEngine = eng
	c.Hub = hub
	c.workerSelector = sel
	c.RelayNonces = relayNonces
	c.PtyRelays = ptyRelays
	// XFER-01: the transfer manager over the same metadata store, with both executors
	// wired (this process for `local`, the hub for a worker). Built AFTER c.Hub is set
	// because its local runner reads the config snapshot and its worker sender writes
	// through the hub; the runner is only ever invoked at runtime, long after the
	// snapshot is seeded below.
	xferMgr, err := buildXferManager(c, cfg, hub, store)
	if err != nil {
		return nil, fmt.Errorf("build xfer manager: %w", err)
	}
	c.xferMgr = xferMgr
	// XFER-01 X2: the job file seam over that manager — a local job's uploads are
	// placed from the staging area and a worker job's collected files are pulled back.
	// Wired here (after both pieces exist, before any job can run) exactly like the
	// transfer manager itself; job never imports xfer and xfer never imports job.
	jobs.SetXferBridge(hubJobXferFor(xferMgr))
	// JOB-10: the skill library the four-level binding resolves against, plus the
	// worker-side staging of its files over the transfer manager above. Wired here for
	// the same reason as the file seam: job never imports skill/xfer, and this is the
	// only place that knows all three.
	skillLib, err := buildSkillLibrary(cfg, store, xferMgr)
	if err != nil {
		return nil, fmt.Errorf("build skill library: %w", err)
	}
	jobs.SetSkillLibrary(skillLib)
	// Keep the same library on the Core so the HTTP surface (httpapi.SetSkills) and the
	// CLI read the one store rather than opening a second one over the same table.
	c.skillLib = skillLib
	// JOB-06①: the rule library the four-level binding (plus the project's
	// .gofer/RULES.md) resolves against. No transfer manager and no mounting: a rule is
	// TEXT injected into the prompt at submit, so this seam is a plain read.
	ruleLib, err := buildRuleLibrary(store)
	if err != nil {
		return nil, fmt.Errorf("build rule library: %w", err)
	}
	jobs.SetRuleLibrary(ruleLib)
	// Same store for the HTTP/CLI surface (httpapi.SetRules), exactly like skills.
	c.ruleLib = ruleLib
	// Seed generation 1 (verification 5: Build=Rev 1, every write +1). This is the
	// only snap.Store outside reloadLocked; it never re-resolves (the registries above
	// were already built from this resolved cfg).
	c.startupRestart = cfg.StartupRestartEntries()
	c.snap.Store(&ConfigSnapshot{Cfg: cfg, Rev: 1})
	// Wire the per-worker Policy computation seam (T3). Until now (T1) it was nil, so
	// PushPolicyAll was a no-op; from here the hub pushes whatever corePolicySource
	// computes from the current snapshot. Set once at assemble time (single-threaded,
	// before any connection): SetPolicySource only stores the pointer — no PolicyFor
	// runs until a real broadcast, by when snap is already seeded above.
	hub.SetPolicySource(&corePolicySource{core: c})
	return c, nil
}

// hubWorkerSelector adapts the ws-worker hub registry to job.WorkerSelector (P2):
// it walks the config-registered worker ids and emits a candidate for each one
// that currently has a live connection (hub.WorkerSnapshot ok), computing the
// heartbeat age from the snapshot's last-heartbeat timestamp. Offline workers are
// simply absent, so selectWorker only ever picks a connected worker.
type hubWorkerSelector struct {
	hub     *wshub.Hub
	mu      sync.RWMutex
	allowed map[string]config.WorkerAuthConfig
}

func (h *hubWorkerSelector) updateAllowed(allowed map[string]config.WorkerAuthConfig) {
	h.mu.Lock()
	h.allowed = allowed
	h.mu.Unlock()
}

// Candidates implements job.WorkerSelector.
func (h *hubWorkerSelector) Candidates() []job.WorkerCandidate {
	h.mu.RLock()
	allowed := h.allowed
	h.mu.RUnlock()
	out := make([]job.WorkerCandidate, 0, len(allowed))
	now := time.Now().Unix()
	for id := range allowed {
		ws, ok := h.hub.WorkerSnapshot(id) // ok only when the worker is connected
		if !ok {
			continue
		}
		out = append(out, workerCandidate(ws, now))
	}
	return out
}

// Candidate implements job.WorkerSelector exact lookup for explicit/D4 worker
// admission checks.
func (h *hubWorkerSelector) Candidate(workerID string) (job.WorkerCandidate, bool) {
	h.mu.RLock()
	_, allowed := h.allowed[workerID]
	h.mu.RUnlock()
	if !allowed {
		return job.WorkerCandidate{}, false
	}
	ws, ok := h.hub.WorkerSnapshot(workerID)
	if !ok {
		return job.WorkerCandidate{}, false
	}
	return workerCandidate(ws, time.Now().Unix()), true
}

func (h *hubWorkerSelector) SendSessionCommand(workerID, jobID, cmdID, action, prompt string) error {
	return h.hub.SendSessionCommand(workerID, jobID, cmdID, action, prompt)
}

func (h *hubWorkerSelector) SendSessionSay(workerID, jobID, cmdID, prompt string, images []runner.ImageInput) error {
	wire := make([]wsproto.SessionImage, 0, len(images))
	for _, img := range images {
		wire = append(wire, wsproto.SessionImage{Mime: img.Mime, Data: img.Data})
	}
	return h.hub.SendSessionSay(workerID, jobID, cmdID, prompt, wire)
}

func (h *hubWorkerSelector) IsWorkerOnline(workerID string) bool {
	return h.hub.IsOnline(workerID)
}

// workerCandidate projects a hub snapshot onto the neutral job.WorkerCandidate
// both selector methods hand to the job layer. Projects/Agents are the worker's
// reported capability keys (federation P2): the job layer validates/filters on
// them, so they must not be dropped here. The snapshot's slices are already
// per-call defensive copies (wshub.WorkerRegistry.WorkerSnapshot), so handing
// them over shares nothing with the live registry.
func workerCandidate(ws wshub.WorkerSnapshot, now int64) job.WorkerCandidate {
	return job.WorkerCandidate{
		WorkerID:            ws.WorkerID,
		Labels:              ws.Labels,
		Projects:            ws.Projects,
		Agents:              ws.Agents,
		AgentCaps:           agentBriefsFromSnapshot(ws),
		InteractiveProjects: append([]string(nil), ws.InteractiveProjects...),
		ProtocolVersion:     ws.ProtocolVersion,
		ProtocolKnown:       ws.ProtocolVersion > 0,
		InFlight:            ws.InFlight,
		PtyCapable:          ws.PtyCapable,
		Draining:            ws.Draining,
		HeartbeatAge:        time.Duration(now-ws.LastHeartbeat) * time.Second,
		// P3 T4: carry the policy-push diagnostic state through to the job admission gate
		// so a not-yet-applied worker gets a clearer error (policy_pending) — never a reject.
		PolicyPending: ws.PolicyPending,
		PolicyRev:     ws.PolicyRev,
		AppliedRev:    ws.AppliedRev,
		// gofer-l1kn: the projects the worker reported as REJECTED by its last policy apply
		// reach admission too, so a job for one is refused with the worker's own reason
		// instead of being dispatched to fail there.
		PolicyRejected: rejectedFromSnapshot(ws),
	}
}

// rejectedFromSnapshot converts the wshub snapshot's Applied receipts into job's local
// RejectedProject list — the same "range without naming wsproto.AppliedRejection" trick
// agentBriefsFromSnapshot uses, so job stays free of any wshub/wsproto import (G022).
func rejectedFromSnapshot(ws wshub.WorkerSnapshot) []job.RejectedProject {
	if len(ws.PolicyRejected) == 0 {
		return nil
	}
	out := make([]job.RejectedProject, 0, len(ws.PolicyRejected))
	for _, r := range ws.PolicyRejected {
		out = append(out, job.RejectedProject{Key: r.Key, Reason: r.Reason})
	}
	return out
}

// agentBriefsFromSnapshot converts the wshub snapshot's typed agent capabilities
// into job's local AgentBrief type (tools-c9v G2 interactive-only gate) — the same
// "range without naming wsproto.AgentBrief" trick serve.briefsFromSnapshot uses,
// so job stays free of any wshub/wsproto import (G022). Only Key/Interactive are
// carried: G2 gates on interactive-ness alone, unlike the display-only
// httpapi/serve copy which also keeps Type/Available/Version.
func agentBriefsFromSnapshot(ws wshub.WorkerSnapshot) []job.AgentBrief {
	if len(ws.AgentCaps) == 0 {
		return nil
	}
	out := make([]job.AgentBrief, 0, len(ws.AgentCaps))
	for _, c := range ws.AgentCaps {
		out = append(out, job.AgentBrief{Key: c.Key, Interactive: c.Interactive, Batch: c.Batch})
	}
	return out
}

// workerBindings builds the hub's worker_id → caller-id binding map from
// cfg.Server.Workers. The worker's own id IS its caller id (review #1): the
// presented token must resolve (via the server's caller table) to the same
// worker_id. A nil/empty map means no worker may register.
func workerBindings(cfg *config.Config) map[string]string {
	if len(cfg.Server.Workers) == 0 {
		return nil
	}
	out := make(map[string]string, len(cfg.Server.Workers))
	for workerID := range cfg.Server.Workers {
		out[workerID] = workerID
	}
	return out
}

// Update is THE single serial config write transaction (B2). It clones the
// current snapshot, applies mut to the clone (project whole-value add/remove
// ONLY, per the project applier contract), saves the副本 to disk, then swaps the
// new generation into every component and marks it for broadcast. The whole
// clone→mut→save→reload runs under updateMu, so two concurrent writers can never
// clone the same snapshot / lose an update / mint two configs at one Rev.
//
// Fail-safe: if mut or the save fails the OLD generation is untouched — nothing
// is swapped, disk is unchanged (save writes a副本, never the live config) and no
// broadcast happens. The policy broadcast is done by flushPush AFTER updateMu is
// released (never a network write under the lock, D-HIGH-5).
func (c *Core) Update(mut func(*config.Config) error) error {
	return c.UpdateBy("", mut)
}

// UpdateBy is Update for a caller that is known: actor (the audited caller id) is written
// on the audit lines of the entries the write stores in the database. A deployment in file
// mode has no use for it and behaves exactly as Update.
func (c *Core) UpdateBy(actor string, mut func(*config.Config) error) error {
	err := c.updateLockedBy(actor, mut)
	c.flushPush() // no-op unless updateLocked published a new generation
	return err
}

// updateLocked runs the write transaction under updateMu and returns without
// broadcasting (the caller's flushPush does that off-lock). Split out precisely
// so flushPush is NOT deferred alongside the unlock: a `defer flushPush()` would,
// by LIFO, run before the deferred Unlock and drag the broadcast back under the
// lock (G-H2). Here the unlock is this function's defer; flushPush is the
// caller's next statement.
func (c *Core) updateLocked(mut func(*config.Config) error) error {
	return c.updateLockedBy("", mut)
}

// UpdateExecBy is UpdateBy for the exec write path (config.exec.write, 配置入库 P3 T12): the
// high-risk entries and the command-running fields inside an entry. It exists only in store
// mode (a deployment whose configuration lives in the file edits the file) and writes only
// entries that live in the database; the plain Update refuses exactly what this accepts.
func (c *Core) UpdateExecBy(actor string, mut func(*config.Config) error) error {
	err := c.updateExecLockedBy(actor, mut)
	c.flushPush()
	return err
}

func (c *Core) updateExecLockedBy(actor string, mut func(*config.Config) error) error {
	c.updateMu.Lock()
	defer c.updateMu.Unlock()
	cur := c.snap.Load().Cfg
	if !cur.HasStoreMarker() {
		return ErrExecWriteNeedsStore
	}
	return c.updateStoreLockedMode(actor, cur, cur.Clone(), true, mut)
}

func (c *Core) updateLockedBy(actor string, mut func(*config.Config) error) error {
	c.updateMu.Lock()
	defer c.updateMu.Unlock()
	cur := c.snap.Load().Cfg
	next := cur.Clone()
	if next.HasStoreMarker() {
		return c.updateStoreLocked(actor, cur, next, mut)
	}
	if err := mut(next); err != nil {
		return err // old generation untouched: no save, no publish
	}
	if err := c.saveConfig(next); err != nil {
		return err // save failed: do NOT publish (disk/snapshot/registries stay old)
	}
	c.reloadLocked(next)
	return nil
}

// saveConfig persists cfg (a副本) to cfgPath, resolving the user-level path lazily
// (and caching it) when none was configured — mirroring the old registry save.
// Called only under updateMu.
func (c *Core) saveConfig(cfg *config.Config) error {
	if c.cfgPath == "" {
		p, err := config.UserConfigPath()
		if err != nil {
			return fmt.Errorf("resolve user config path: %w", err)
		}
		c.cfgPath = p
	}
	return config.Save(c.cfgPath, cfg)
}

// Reload re-loads the config from path and atomically swaps it into every
// component that holds a config snapshot — the project/agent registries and the
// job service (C3 SIGHUP hot-reload). It does NOT restart the process, touch
// in-flight jobs or reopen the jobstore.
//
// 🔴 It holds updateMu from the entry and reads the file INSIDE the lock
// (D-HIGH-4): a SIGHUP that read the file off-lock could load a stale file A,
// race a web Update that publishes B, then re-publish A as a newer Rev — disk B,
// memory A, the web edit lost. Locking the whole stat→load→overlay→reload closes
// that window.
//
// Fail-safe: if the new config fails to load/validate, the OLD generation is kept
// (nothing is swapped) and the error is returned so the caller can log and keep
// serving.
//
// LIMITATION: the runner instances in Core.Runners are built once at assemble
// time and are NOT rebuilt on reload. Swapping the config makes the peer-runner
// classification and every allowlist/validation observe the new config, but
// adding a brand-new runner TYPE (a new peer-http entry) still needs a restart to
// instantiate its runner. Reload covers adding/removing projects and agents and
// any config-derived validation.
func (c *Core) Reload(path string) error {
	_, err := c.ReloadDetailed(path)
	c.flushPush()
	return err
}

// ReloadDetailed is the reporting form of Reload. It keeps the legacy Reload
// error-only method available to embedders while exposing the generation and
// restart-only keys needed by HTTP and CLI callers.
func (c *Core) ReloadDetailed(path string) (config.ReloadResult, error) {
	result, err := c.reloadFromPathLocked(path)
	c.flushPush()
	return result, err
}

// ReloadWithReport is the worker-side apply form of ReloadDetailed. path is the
// worker.yaml path used for the receipt; the config has already been parsed and
// validated by the caller before entering this method.
func (c *Core) ReloadWithReport(cfg *config.Config, path string) (config.ReloadResult, error) {
	if cfg == nil {
		return config.ReloadResult{Path: path, Error: "reload config: nil config"}, fmt.Errorf("reload config: nil config")
	}
	oldCfg := c.snap.Load().Cfg
	result := reloadResult(oldCfg, cfg, path)
	c.reloadWithLocked(cfg)
	result.Rev = c.snap.Load().Rev
	c.flushPush()
	return result, nil
}

// ReloadConfigReport re-reads the config file this Core OWNS — the same path its write
// transaction saves to (WithConfigPath, or the lazily resolved user-level config when
// none was configured) — and hot-swaps it in, returning the same structured result as
// ReloadDetailed. It is the manual reload behind POST /v1/config/reload (WEB-04③ V1.1):
// Windows has no SIGHUP, so an operator who edited the file by hand has no other way to
// apply it short of a restart.
//
// The path resolution is deliberately the SAME code path as saveConfig, so "the file
// the console writes" and "the file a reload re-reads" can never be two different
// files (serve passes -c; a mismatch would make an edit vanish on the next reload).
func (c *Core) ReloadConfigReport() (config.ReloadResult, error) {
	c.updateMu.Lock()
	if c.cfgPath == "" {
		p, err := config.UserConfigPath()
		if err != nil {
			c.updateMu.Unlock()
			return config.ReloadResult{}, fmt.Errorf("resolve user config path: %w", err)
		}
		c.cfgPath = p
	}
	path := c.cfgPath
	// Reload takes updateMu itself (and reads the file INSIDE it) — release first.
	c.updateMu.Unlock()
	return c.ReloadDetailed(path)
}

func (c *Core) reloadFromPathLocked(path string) (config.ReloadResult, error) {
	c.updateMu.Lock()
	defer c.updateMu.Unlock()
	// Fail-safe for a deleted config file: config.Load returns a fresh EMPTY config
	// (no error) when the file is missing — fine on first run, but on a reload that
	// would silently wipe all projects/agents. When an explicit path was given and it
	// no longer exists, treat the reload as a failure and keep the old config
	// (path=="" is default-resolution mode and keeps prior behaviour).
	if path != "" {
		if _, err := os.Stat(path); err != nil {
			reloadErr := fmt.Errorf("reload config: %w", err)
			return config.ReloadResult{Rev: c.snap.Load().Rev, Path: path, Error: reloadErr.Error()}, reloadErr
		}
	}
	newCfg, _, err := config.Load(path)
	if err != nil {
		reloadErr := fmt.Errorf("reload config: %w", err)
		return config.ReloadResult{Rev: c.snap.Load().Rev, Path: path, Error: reloadErr.Error()}, reloadErr
	}
	// Store mode (the file carries the config_store marker): the stored entries are read
	// and merged on every reload. A failed read keeps the OLD snapshot — never "no entries".
	if newCfg.HasStoreMarker() {
		merged, mergeErr := c.mergeStoredEntries(path, newCfg)
		if mergeErr != nil {
			reloadErr := fmt.Errorf("reload config: %w", mergeErr)
			return config.ReloadResult{Rev: c.snap.Load().Rev, Path: path, Error: reloadErr.Error()}, reloadErr
		}
		newCfg = merged
	}
	// D6: reload merges overlays too. Fail-safe — overlay parse failures only warn
	// (returned slice), they never make the reload fail. On this runtime reload path
	// there is no console handle, so log each warn via slog instead of dropping it.
	for _, w := range config.ApplyProjectOverlays(newCfg) {
		slog.Warn("config reload: overlay warn", "detail", w)
	}
	// P1: the stored callers are merged into every reload, after the file was read and
	// before the new generation is published. Any failure (a bad stored row, a marked file,
	// a failed read) keeps the OLD snapshot: the reload answers an error and nothing is
	// swapped — and because this happens BEFORE reloadLocked, the orphan scan sees only a
	// complete caller set. It is not inside reloadLocked because a caller that owns no
	// database (a worker) reloads through ReloadWith and must not need a store.
	if c.Store != nil {
		if err := MergeStoredCallers(newCfg, c.Store, CallerMergeServer); err != nil {
			reloadErr := fmt.Errorf("reload config: %w", err)
			return config.ReloadResult{Rev: c.snap.Load().Rev, Path: path, Error: reloadErr.Error()}, reloadErr
		}
	}
	oldCfg := c.snap.Load().Cfg
	result := reloadResult(oldCfg, newCfg, path)
	snap := c.reloadLocked(newCfg)
	result.Rev = snap.Rev
	return result, nil
}

// ReloadWith swaps an ALREADY-BUILT config into every component that holds a
// config snapshot. It is the apply half of Reload, split out so a caller that
// obtains its config from somewhere other than a server config file (a worker
// builds one from worker.yaml) reuses the exact same apply path instead of
// re-implementing it.
//
// Error semantics: the component Reloads are plain atomic.Store calls and CANNOT
// fail. The only error ReloadWith can return is the nil-config precondition.
// "A bad config keeps the old one" is achieved by BUILDING the new config
// completely (load/parse/validate) BEFORE calling this, so a bad config never
// reaches the apply stage.
//
// The apply is safe against concurrent Submit: every consumer that needs more
// than one config-derived fact takes ONE snapshot and uses it throughout
// (job.Service.Submit resolves policy AND the agent argv from that one snapshot),
// so a submit racing this swap sees either the old config or the new one, never a
// mix. See Reload for the runner-instance limitation.
func (c *Core) ReloadWith(cfg *config.Config) error {
	if cfg == nil {
		return fmt.Errorf("reload config: nil config")
	}
	c.reloadWithLocked(cfg)
	c.flushPush()
	return nil
}

func (c *Core) reloadWithLocked(cfg *config.Config) {
	c.updateMu.Lock()
	defer c.updateMu.Unlock()
	c.reloadLocked(cfg)
}

// reloadLocked is the atomic换代: it ASSUMES updateMu is held. It runs the single
// agent resolve pass, bumps Rev by 1, stores the new (cfg, rev) snapshot in ONE
// atomic swap, repoints the component registries at the same cfg, then records
// the snapshot as pending-broadcast — it never touches the network (that is
// flushPush's job, off-lock, D-HIGH-5).
//
// The resolve pass is why a newly installed CLI shows up on SIGHUP / `worker
// reload` and an uninstalled one disappears; reusing c.detector keeps a test's
// fake from silently turning into the real PATH probe. Resolve is in-place on
// cfg, which — on the Update path — is a private Clone, so its delete/insert of
// injected agent keys never tears a running Submit's snapshot.
func (c *Core) reloadLocked(cfg *config.Config) *ConfigSnapshot {
	oldCfg := c.snap.Load().Cfg
	cfg, detected := agent.Resolve(cfg, c.detector)
	if c.defaultProject {
		config.InjectDefaultProject(cfg)
	}
	snap := &ConfigSnapshot{Cfg: cfg, Rev: c.snap.Load().Rev + 1}
	c.snap.Store(snap) // ★ one atomic换代
	c.Projects.Reload(cfg)
	c.Agents.ReloadWith(cfg, detected)
	c.reloadWorkerRunners(oldCfg, cfg)
	c.Jobs.Reload(cfg)
	if c.workerSelector != nil {
		c.workerSelector.updateAllowed(cfg.Server.Workers)
	}
	if c.Hub != nil {
		c.Hub.UpdateBindings(workerBindings(cfg))
	}
	if c.reloadHook != nil {
		c.reloadHook(cfg)
	}
	c.pendingPush.Store(snap) // ★ only mark for broadcast; do not write frames here
	if c.onCommit != nil {
		c.onCommit(*snap)
	}
	return snap
}

// workerQueueMaxWait resolves server.worker_queue_max_wait_sec into how long a dispatch
// may queue for a free slot on a worker at its max_concurrent (0 = no cap, gofer-y05q).
func workerQueueMaxWait(cfg *config.Config) time.Duration {
	return time.Duration(cfg.EffectiveWorkerQueueMaxWaitSec()) * time.Second
}

// reloadWorkerRunners refreshes only config-declared worker runners. Their
// transport is the already-live hub, so adding/removing one is safe during a
// reload. Peer-http and other runner types keep their startup instances and are
// reported as restart-required by reloadResult.
func (c *Core) reloadWorkerRunners(oldCfg, newCfg *config.Config) {
	if c.Jobs == nil {
		return
	}
	next := make(map[string]runner.Runner, util.CapSum(len(c.Runners), len(newCfg.Runners)))
	for name, r := range c.Runners {
		if oldRC, ok := oldCfg.Runners[name]; ok && oldRC.Type == "worker" {
			continue
		}
		next[name] = r
	}
	for name, rc := range newCfg.Runners {
		if rc.Type != "worker" {
			continue
		}
		oldRC, hadOld := oldCfg.Runners[name]
		if hadOld && oldRC.Type == "worker" && oldRC.WorkerID == rc.WorkerID {
			if existing, ok := c.Runners[name]; ok {
				next[name] = existing
				continue
			}
		}
		next[name] = workerrunner.New(name, rc.WorkerID, c.Hub,
			workerrunner.WithPtyRelay(c.RelayNonces, c.PtyRelays),
			workerrunner.WithQueueMaxWait(workerQueueMaxWait(newCfg)),
			workerrunner.WithLanguageFor(newCfg.LanguageFor))
	}
	c.Runners = next
	c.Jobs.ReloadRunners(next)
}

func reloadResult(oldCfg, newCfg *config.Config, path string) config.ReloadResult {
	changed, restart := diffConfig(oldCfg, newCfg)
	result := config.ReloadResult{Path: path, Changed: changed, RestartRequired: restart}
	if files := newCfg.SourceFiles(); len(files) > 1 {
		result.Files = files
	}
	return result
}

func diffConfig(oldCfg, newCfg *config.Config) ([]string, []string) {
	oldMap := configMap(oldCfg)
	newMap := configMap(newCfg)
	changedSet := map[string]bool{}
	restartSet := map[string]bool{}
	walkConfigDiff(oldMap, newMap, "", changedSet, restartSet)
	for _, path := range runnerRestartKeys(oldCfg, newCfg) {
		restartSet[path] = true
	}
	changed := make([]string, 0, len(changedSet))
	for p := range changedSet {
		changed = append(changed, p)
	}
	restart := make([]string, 0, len(restartSet))
	for p := range restartSet {
		restart = append(restart, p)
	}
	sort.Strings(changed)
	sort.Strings(restart)
	return changed, restart
}

func runnerRestartKeys(oldCfg, newCfg *config.Config) []string {
	seen := map[string]bool{}
	for name := range oldCfg.Runners {
		seen[name] = true
	}
	for name := range newCfg.Runners {
		seen[name] = true
	}
	keys := make([]string, 0)
	for name := range seen {
		oldRC, oldOK := oldCfg.Runners[name]
		newRC, newOK := newCfg.Runners[name]
		if oldOK && oldRC.Type == "worker" && newOK && newRC.Type == "worker" && oldRC.WorkerID == newRC.WorkerID {
			continue
		}
		if oldOK && oldRC.Type == "worker" && !newOK || newOK && newRC.Type == "worker" && !oldOK {
			continue
		}
		if !oldOK || !newOK || oldRC != newRC {
			keys = append(keys, "runners."+name)
		}
	}
	return keys
}

// configMap is the view the reload receipt diffs: the operator-owned config
// (runtime-injected agents and projects excluded) with defaults applied and agents
// resolved, so deleting a key that only restated a default, rewriting an agent with
// `extends`, or moving sections into `include` files is not reported as a change.
func configMap(cfg *config.Config) map[string]any {
	if cfg == nil {
		return nil
	}
	c := config.CanonicalConfig(cfg)
	config.ApplyDefaults(c)
	// Storage fields are compared as effective values, not as authored fields. The
	// loader intentionally leaves these empty so path resolution can distinguish an
	// explicit legacy layout from the new defaults; reload diffing must not report that
	// representation detail as a storage change.
	if c.Storage.DefaultExchangeSubdir == "" {
		c.Storage.DefaultExchangeSubdir = config.DefaultExchangeSubdir
	}
	if c.Storage.DefaultResultSubdir == "" {
		c.Storage.DefaultResultSubdir = config.DefaultResultSubdir
	}
	c.Include = nil
	c.Agents = agent.EffectiveAgents(c)
	for k, p := range c.Projects {
		p.ExchangeSubdir = c.ResolvedExchangeSubdir(p)
		p.ResultSubdir = c.ResolvedResultSubdir(p)
		c.Projects[k] = p
	}
	text, err := config.RenderYAML(c)
	if err != nil {
		return nil
	}
	var out map[string]any
	if err := yaml.Unmarshal([]byte(text), &out); err != nil {
		return nil
	}
	return out
}

func walkConfigDiff(oldValue, newValue any, path string, changed, restart map[string]bool) {
	if deepEqualYAML(oldValue, newValue) {
		return
	}
	if path != "" {
		if fp, ok := config.FieldPolicyFor(path); ok && fp.RestartRequired {
			restart[path] = true
			markChangedPartition(path, changed)
			return
		}
	}
	oldMap, oldOK := oldValue.(map[string]any)
	newMap, newOK := newValue.(map[string]any)
	if oldOK || newOK {
		keys := map[string]bool{}
		for k := range oldMap {
			keys[k] = true
		}
		for k := range newMap {
			keys[k] = true
		}
		for k := range keys {
			next := k
			if path != "" {
				next = path + "." + k
			}
			walkConfigDiff(oldMap[k], newMap[k], next, changed, restart)
		}
		return
	}
	markChangedPartition(path, changed)
}

func markChangedPartition(path string, changed map[string]bool) {
	if i := strings.IndexByte(path, '.'); i >= 0 {
		changed[path[:i]] = true
	} else if path != "" {
		changed[path] = true
	}
}

func deepEqualYAML(a, b any) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	am, aok := a.(map[string]any)
	bm, bok := b.(map[string]any)
	if aok || bok {
		if !aok || !bok || len(am) != len(bm) {
			return false
		}
		for k, av := range am {
			if !deepEqualYAML(av, bm[k]) {
				return false
			}
		}
		return true
	}
	return fmt.Sprint(a) == fmt.Sprint(b)
}

// flushPush broadcasts the latest published generation to worker connections
// AFTER updateMu is released. It is a no-op when nothing was published (mut/save
// failed, or no write happened), and harmless when the hub has no policy source
// wired yet (T1: PushPolicyAll is a no-op until T3 sets one).
func (c *Core) flushPush() {
	if s := c.pendingPush.Swap(nil); s != nil {
		if c.pushHook != nil {
			c.pushHook()
			return
		}
		c.Hub.PushPolicyAll()
	}
}
