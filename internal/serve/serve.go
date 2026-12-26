// Package serve holds the serve process orchestration (BP2): it builds the
// runtime Core, starts the periodic sweepers / health probe / SIGHUP reload
// loops, wires the httpapi server and blocks until the server stops. The
// commands layer keeps only flag binding + a thin call into serve.Start, so the
// process编排 lives below the entry layer (D-B2/D-B3: serve depends on
// core/job/runner/httpapi/metrics/config, and is never imported back by them).
package serve

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/gookit/gcli/v3"
	"github.com/gookit/goutil/errorx"

	"github.com/inhere/gofer/internal/attachment"
	"github.com/inhere/gofer/internal/buildinfo"
	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/core"
	"github.com/inhere/gofer/internal/daemon"
	"github.com/inhere/gofer/internal/httpapi"
	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/job"
	"github.com/inhere/gofer/internal/job/workflow"
	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/mail"
	"github.com/inhere/gofer/internal/metrics"
	"github.com/inhere/gofer/internal/netproxy"
	"github.com/inhere/gofer/internal/notify/webpush"
	"github.com/inhere/gofer/internal/ptyrelay/castrec"
	"github.com/inhere/gofer/internal/pushhub"
	"github.com/inhere/gofer/internal/runner"
	ptyrunner "github.com/inhere/gofer/internal/runner/pty"
	"github.com/inhere/gofer/internal/servicemgr"
	"github.com/inhere/gofer/internal/settings"
	"github.com/inhere/gofer/internal/trigger"
	"github.com/inhere/gofer/internal/updatecheck"
	"github.com/inhere/gofer/internal/worker/upgrade"
)

// ExitErr is the process exit code used when serve fails to start or run. gcli
// derives the process exit code from errorx.ErrorCoder errors, so serve returns
// coded errors to guarantee a non-zero exit (plan §11: refuse to start without a
// token).
const ExitErr = 2

// Opts collects the serve flags + resolved config paths the commands layer
// passes into Start. The config itself is loaded by the caller (so it can print
// the discovered path and apply overlays before assembling Core); CfgPath is the
// path actually selected by config.Load (empty = defaults + discovery); the SIGHUP,
// Windows-event and HTTP reloads all re-read that same file.
type Opts struct {
	Addr          string
	Token         string
	AllowEmptyTok bool
	NoWeb         bool
	WebDir        string
	CfgPath       string
	Build         buildinfo.Info
}

// Start runs the serve process: assemble Core, start the sweeper / probe /
// reload loops, wire the httpapi server and block until it stops. It keeps the
// *gcli.Command so the c.Printf operator logging is byte-for-byte unchanged
// (zero behaviour change). cfg is the already-loaded config (the caller passes
// the discovered path via opts.CfgPath).
func Start(c *gcli.Command, cfg *config.Config, opts Opts) error {
	slog.Info("server.starting", "event", "server.starting", "component", "server")
	// Surface which config file serve actually loaded (or that it is running on
	// defaults + discovery), so an operator can tell at a glance whether the
	// expected config was picked up (P2/T2.1).
	if opts.CfgPath == "" {
		c.Printf("gofer: config: (none — defaults + discovery)\n")
	} else {
		c.Printf("gofer: config: %s\n", opts.CfgPath)
	}
	slog.Info("server.config_loaded", "event", "server.config_loaded", "component", "server", "path", opts.CfgPath)
	// P1: open the metadata store and merge the callers stored in it BEFORE the warnings are
	// printed (a stored caller can produce one) and before core.Build assembles anything from
	// cfg. A failure exits: a callers read that failed is never treated as "no stored
	// callers", and a configuration carrying the P2 store marker is refused here, before a
	// database is opened.
	// 配置入库 P2 T2: the database lock comes before the database is opened and is held
	// until this process exits (the deferred Release runs after the store is closed).
	dbLock, err := acquireDBLock(cfg)
	if err != nil {
		return errorx.Failf(ExitErr, "%v", err)
	}
	defer func() { _ = dbLock.Release() }()
	// 配置入库 P2 T3: in store mode (the file carries the config_store marker) this also
	// reads the stored entries and returns the MERGED configuration to run with; a missing
	// database, a store id that differs from the marker or an invalid entry stops the start.
	cfg, store, err := core.PrepareServerStore(cfg, opts.CfgPath)
	if err != nil {
		return errorx.Failf(ExitErr, "%v", err)
	}
	// Until core.Build takes the store over, an early refusal (web dir, token) closes it
	// here; it runs before the lock release above (G051).
	storeOwned := true
	defer func() {
		if storeOwned {
			_ = store.Close()
		}
	}()
	// Which language gofer writes the text it generates in (prompt sections, agent
	// guidance, delivery descriptions). An unset server.language reads as auto (the
	// system language, else en); say so once at startup, with the language picked
	// (design 2026-10-27-i18n-design.md §3).
	if cfg.LanguageUnset() {
		slog.Warn("server.language_not_set", "event", "server.language_not_set", "component", "server",
			"language", string(cfg.Language()), "source", cfg.LanguageSource(), "note", i18n.LanguageDefaultNote)
	} else {
		slog.Info("server.language", "event", "server.language", "component", "server", "language", string(cfg.Language()), "source", cfg.LanguageSource())
	}
	logLoadWarnings(c, cfg)
	logCallerCeilings(c, cfg)

	addr, allowEmpty := mergeServeOpts(cfg, opts)
	webDirField := "server.web_dir"
	if opts.WebDir != "" {
		webDirField = "--web-dir"
	}
	if _, err := config.ResolveLocalPath(webDirField, cfg.Server.WebDir); err != nil {
		return errorx.Failf(ExitErr, "%v", err)
	}

	// Merge per-project thin overlays (.gofer.project.yaml) into the loaded
	// config before assembling Core, so admission/result-dir decisions observe
	// the overlay (D6). Overlay parse failures only warn — never block start
	// (T1.1 fail-safe semantics).
	for _, w := range config.ApplyProjectOverlays(cfg) {
		c.Printf("gofer: overlay warn: %s\n", w)
	}

	ensureDefaultWorkspace()

	token, tokenSrc := config.ResolveServerToken(&cfg.Server, opts.Token, config.ProcessEnvView())
	if token == "" && !allowEmpty {
		// Refuse to start an unauthenticated server unless explicitly allowed
		// (plan §11). A coded error makes gcli exit non-zero.
		return errorx.Failf(ExitErr, "refusing to start without a token: set server.token / server.token_env / --token, or pass --allow-empty-token")
	}
	// gofer-t9md: say WHERE the token came from and its masked form (never the value).
	// A managed service does not inherit the registering terminal's environment, so a
	// token that came from THIS process's env is one the service will not have — the
	// one case worth naming at startup.
	slog.Info("server.token_source", "event", "server.token_source", "component", "server",
		"role", tokenSrc.Role, "kind", tokenSrc.Kind, "field", tokenSrc.Field, "env_var", tokenSrc.EnvVar,
		"env_file", tokenSrc.EnvFile, "scope", tokenSrc.Scope, "set", tokenSrc.Set,
		"length", tokenSrc.Length, "masked", tokenSrc.Masked)

	cr, err := core.Build(cfg, core.WithConfigPath(opts.CfgPath), core.WithBuiltinDefaultProject(), core.WithStore(store))
	if err != nil {
		// Build did not take the store over: close it here (G051).
		storeOwned = false
		_ = store.Close()
		return errorx.Failf(ExitErr, "%v", err)
	}
	storeOwned = false
	// Graceful shutdown: close the metadata store (WAL checkpoint) when serve
	// returns (design §14).
	defer func() { _ = cr.Close() }()
	// gofer-29gi: http_proxy — the server's outbound requests to the allowed sites go
	// through the configured proxy (read per request, so a reload applies at once).
	netproxy.Install(func() config.HTTPProxyConfig {
		if c := cr.Jobs.Config(); c != nil {
			return c.HTTPProxy
		}
		return config.HTTPProxyConfig{}
	})
	// A native manager injects the absolute managed spec path. This is the only
	// source of the instance name; an ordinary foreground serve has no bridge.
	var managedSpec *servicemgr.Spec
	if specPath := takeManagedSpecEnv(); specPath != "" {
		if !filepath.IsAbs(specPath) || filepath.Clean(specPath) != specPath {
			return errorx.Failf(ExitErr, "invalid managed spec path")
		}
		spec, specErr := servicemgr.LoadSpec(specPath)
		if specErr != nil {
			return errorx.Failf(ExitErr, "managed spec: %v", specErr)
		}
		manager, managerErr := servicemgr.NewManager(spec.ConfigDir, spec.Name)
		if managerErr != nil {
			return errorx.Failf(ExitErr, "managed spec: %v", managerErr)
		}
		configDir, dirErr := config.ConfigDir()
		self, selfErr := daemon.CurrentProcessIdentity()
		if dirErr != nil || selfErr != nil || manager.SpecPath() != specPath || configDir != spec.ConfigDir ||
			opts.CfgPath != spec.ConfigFile || !daemon.SameExecutable(self.Exe, spec.Exe) || self.Owner != spec.Owner {
			return errorx.Failf(ExitErr, "managed server startup identity does not match its spec")
		}
		stopUpgradeBridge := make(chan struct{})
		defer close(stopUpgradeBridge)
		if err := startUpgradeDrainBridge(cr.Jobs, manager, stopUpgradeBridge); err != nil {
			return errorx.Failf(ExitErr, "start managed upgrade bridge: %v", err)
		}
		managedSpec = &spec
	}

	// WEB-03 P3 cast recorder: resolve the recording factory from storage.cast at
	// serve start so a missing/short encryption key fails fast BEFORE the server
	// binds (never a half-recorded session). Recording is opt-in — disabled ⇒ nil
	// recorder ⇒ recording off (G023 zero-regression). Injected into the server via
	// SetCastRecorder below (after New).
	castRecorder, err := buildCastRecorder(cfg)
	if err != nil {
		return errorx.Failf(ExitErr, "%v", err)
	}
	// castEnabled also gates the prune loop (cast TTL sweep rides the same loop even
	// with no job/workflow retention configured, D-P3-6); castTTLSec is for logging.
	castEnabled := cfg.Storage.Cast.Enabled
	var castTTLSec int64
	if castEnabled {
		castTTLSec = int64(cfg.Storage.Cast.RetentionTTLHours) * 3600
	}

	// Periodic retention prune (design §13 SP5). Runs when storage.retention is
	// configured OR cast recording is enabled (the cast TTL sweep rides this loop);
	// stop is closed when serve returns so the goroutine exits cleanly with the rest
	// of the process.
	stopPrune := make(chan struct{})
	defer close(stopPrune)
	attachments := buildAttachments(cr)
	var attachPrune func() (int, error)
	if attachments != nil && cfg.Storage.AttachmentRetention() > 0 {
		attachPrune = attachments.Prune
	}
	// Daily memory synthesis run records: a run left `running` by the previous process can
	// never finish, so fail the timed-out ones now; finished records follow retain_days in
	// the prune loop. Both are no-ops on an empty table (the feature is off by default).
	recoverMemorySynthesisRuns(c, cr.Jobs, cfg.Memory.Synthesis, time.Now())
	startPruneLoop(c, cr.Jobs, cfg.Storage.Retention, castEnabled, castTTLSec, cfg.Storage.MailRetention(), attachPrune,
		memorySynthesisPrune(cr.Jobs, cfg.Memory.Synthesis), stopPrune)
	// The audit tables' retention sweep always runs (server.audit_retention_days).
	if meta := cr.Jobs.Meta(); meta != nil {
		startAuditPruneLoop(c, meta, func() int { return cr.Config().Server.EffectiveAuditRetentionDays() },
			cfg.Storage.Retention.PruneInterval(), stopPrune)
	}

	// E14 webhook delivery sweeper (design §5.6). Only started when notification is
	// configured (at least one webhook); with no config it does nothing (regression
	// same as before). stop is closed when serve returns so the goroutine exits.
	stopDelivery := make(chan struct{})
	defer close(stopDelivery)
	startDeliveryLoop(c, cr.Jobs, cfg.Server.Notification, stopDelivery)
	if n := len(cfg.Server.EventHooks); n > 0 {
		c.Printf("gofer: event hooks configured (hooks=%d; they run on the delivery sweep)\n", n)
	}

	// 工作流推进 sweeper（job 链，crash 兜底）：扫 running 工作流，对当前 step 已终态但
	// 未被 finish 钩子推进的补推（幂等，与钩子叠加安全）。始终启动（工作流是核心能力，
	// 开销低：无 running 工作流时空转）；stop 在 serve 返回时关闭，goroutine 干净退出。
	stopWorkflow := make(chan struct{})
	defer close(stopWorkflow)
	startWorkflowLoop(c, cr.Workflow(), stopWorkflow)

	// AUTO-02 cron schedule sweeper: advance due schedules first, then submit the
	// embedded job request. The stop channel follows the other serve-owned loops, and
	// every completed pass stamps the clock the health self-check's sweep probe reads.
	stopSchedule := make(chan struct{})
	defer close(stopSchedule)
	sweeps := &sweepClock{}
	startScheduleLoop(c, cr, sweeps, stopSchedule)

	// R2/AUTO-03 durable job retry: submit the retry rows a failed job's finish path
	// wrote — including the ones a PREVIOUS process left behind, which is the point of
	// persisting them. Always started (an idle tick is one cheap claim query). stop
	// closes when serve returns like every other sweeper.
	stopRetry := make(chan struct{})
	defer close(stopRetry)
	startRetryLoop(c, cr, stopRetry)

	// MCP-05 阶段 B leader rounds: start the leader job of every armed round whose
	// wake delay has lapsed (and the ones a previous process left due). Always started —
	// the gate (leader.enabled) is read inside the sweep, so switching the
	// feature on with a config edit needs no restart, and an idle tick is one cheap query.
	stopLeader := make(chan struct{})
	defer close(stopLeader)
	startLeaderLoop(c, cr, stopLeader)

	// Plan progress catch-up (plan R2): replay the plan_events rows a previous process left
	// and nudge every open plan once at startup and then every 60s. The goroutine is owned
	// by the job service, so Shutdown stops it and waits for it.
	cr.Jobs.StartPlanSweeper(0)

	// E25 crash-recovery backstop (复审 #4): a process that died mid-job never ran
	// finish()'s reconciliation, so its pending interactions are stuck. Sweep them
	// to cancelled once at startup before the answerer begins.
	if n, rerr := cr.Jobs.ReconcileOrphanInteractions(); rerr != nil {
		c.Errorf("gofer: reconcile orphan interactions failed: %v\n", rerr)
	} else if n > 0 {
		c.Printf("gofer: reconciled %d orphan pending interaction(s) from terminal jobs\n", n)
	}

	// Crash-recovery backstop for jobs: a serve that died / restarted mid-flight (or a
	// worker that restarted and was superseded on the hub, §5.5) leaves jobs stuck
	// "running"/"queued" in the store with no live orchestration to ever finish them.
	// A LOCAL job is failed at once (its in-process state is gone). A WORKER job is held
	// in `recovering` instead (RECOV-01): the worker process may still be running it, so
	// give it the reconnect window before ending it. Run before new work is accepted.
	if n, rerr := cr.Jobs.ReconcileOrphanJobs(); rerr != nil {
		c.Errorf("gofer: reconcile orphan jobs failed: %v\n", rerr)
	} else if n > 0 {
		c.Printf("gofer: reconciled %d orphan non-terminal job(s) left by a prior serve/worker\n", n)
	}
	// Child receipts left waiting by the previous process (design 2026-11-03 T9): the
	// receipt state is process-local, so the rows are read back from the store and
	// delivered (or reconciled) once here, before the schedule loop's first tick. It runs
	// after the orphan reconcile, so a parent that reconcile just ended is already
	// finished and its receipts are reported instead of being spoken to nobody.
	cr.Jobs.SweepPendingSays(time.Now())

	// Temporary `ref:` checkouts are removed when their job ends; a crash, a kill or a
	// directory a process still held (Windows) can leave one behind (design 2026-10-21
	// §一·3, gofer-bgkk). Run the same cleanup here for anything no live job owns, after the
	// orphan reconcile so a job that is about to be failed is already terminal (and its
	// checkout therefore not skipped) — then keep sweeping, so a removal that only failed
	// because of a transient lock completes without waiting for the next restart.
	stopTempSweep := make(chan struct{})
	defer close(stopTempSweep)
	startTempCheckoutSweepLoop(c, cr.Jobs, stopTempSweep)

	// gofer-9b1b hold expiry: cancel the held jobs whose deadline passed — once now
	// (holds that expired while serve was down end on boot), then every 30s. Started
	// after the orphan reconcile, which leaves awaiting_approval rows untouched.
	stopHold := make(chan struct{})
	defer close(stopHold)
	startHoldExpiryLoop(c, cr.Jobs, stopHold)

	// RECOV-01 expiry window for the jobs ReconcileOrphanJobs just held. Only when the
	// resolved window is > 0: 0 (recovery disabled) fails the held rows right away, the
	// pre-RECOV-01 behaviour. stop is closed when serve returns so the one-shot timer
	// exits cleanly and leaves the rows for the next serve instead of failing them.
	stopRecover := make(chan struct{})
	defer close(stopRecover)
	startRecoverExpiry(c, cr.Jobs, cfg.JobRecoverWindow(), stopRecover)

	// Config hot-reload (C3): SIGHUP re-loads the config from the serve path and
	// atomically swaps it into the registries + job service (no restart, no
	// effect on in-flight jobs). The goroutine stops cleanly when serve returns.
	stopReload := make(chan struct{})
	defer close(stopReload)
	startReloadLoop(c, cr, opts.CfgPath, stopReload)

	// ws-worker hub graceful shutdown (WP3 §5.6): when serve returns, stopHub
	// closes so the hub gracefully closes every live worker connection (going-away),
	// unblocking the per-connection read loops and stopping the heartbeat goroutines
	// — no goroutine/fd leak. Mirrors the prune/reload stop-channel pattern.
	stopHub := make(chan struct{})
	defer close(stopHub)
	cr.Hub.SetStop(stopHub)

	// C6/P4 peer-http active health probe: build a prober over the configured
	// peer-http runners (nil when none) and start its periodic loop. The loop
	// stops cleanly when serve returns (stopProbe). The prober's cache feeds the
	// /v1/runners endpoint; a nil prober renders peer-http rows `unknown`.
	prober := runner.NewPeerProber(cfg, cfg.Server.RunnerProbe.ProbeTimeout())
	stopProbe := make(chan struct{})
	defer close(stopProbe)
	startProbeLoop(c, prober, cfg.Server.RunnerProbe.ProbeInterval(), stopProbe)

	// C6/P4 worker observability: adapt the hub to httpapi's workerRegistry so the
	// /v1/runners endpoint reports each worker runner's connection / heartbeat /
	// in-flight / labels (D2 narrow interface). httpapi needs a typed-nil-safe
	// value: only wire the adapter when the hub is present.
	var workers = hubWorkerRegistry{hub: cr.Hub}

	webDir, err := config.ResolveLocalPath(webDirField, cfg.Server.WebDir)
	if err != nil {
		return errorx.Failf(ExitErr, "%v", err)
	}
	serverView := cfg.Server
	serverView.WebDir = webDir
	srv := httpapi.New(&serverView, token, allowEmpty, cr.Jobs, cr.Workflow(), cr.Projects, cr.Agents, cr.Hub, cfg.Runners, proberOrNil(prober), workers)
	// Extension settings (docs/design/2026-10-20-work-noise-and-db-settings-design.md): the
	// registry over the job store, one instance for the whole process — its cache refreshes
	// on this process's own writes and within 5s of another process's. Later consumers
	// (work-item drafting, the summarizer and the steward prompts) take it through
	// srv.Settings().
	srv.SetSettings(settings.NewService(cr.Store))
	// The server self-check (design 2026-11-14 §5): its four probes ride along with the
	// loops below and its results are served by /v1/health/checks, /health and
	// /v1/stats. Stopped and waited for before the store closes, like every other loop.
	stopHealth := make(chan struct{})
	healthDone := startHealthCheck(c, cr, sweeps, srv, stopHealth)
	defer func() {
		close(stopHealth)
		<-healthDone
	}()
	// The admin audit queue and the caller last-used stamps drain before the store closes (this defer runs first).
	defer srv.Drain()
	// The mailbox deliverer (plan M5): wakes idle sessions, sends letter bodies to suga
	// sessions and ACP session jobs, parks overdue letters. It sends through the server's
	// own relay, and stops (waiting for a sweep in flight) before the store closes.
	var mailDeliverer *mail.Deliverer
	if dl := startMailDeliverer(cr, srv, cfg); dl != nil {
		defer dl.Stop()
		mailDeliverer = dl
	}
	// The guest chat's housekeeping (expiry, wake re-sends, retention); stops before the store closes.
	if cr.Guest != nil {
		stopGuest := make(chan struct{})
		waitGuest := startGuestLoop(cr.Guest, guestSweepEvery, stopGuest)
		defer func() { close(stopGuest); waitGuest() }()
	}
	// The external-thread scheduler: dispatches queued thread events to their owner and
	// resumes pending ones after a restart; stops before the store closes.
	threadSched := startThreadScheduler(cr, srv.CallerHasPermission)
	defer threadSched.Stop()
	// Q2: the browser push hub (/v1/ws). Wire every notification source to it, and let a
	// timer expire due decisions so the bell hears about a deadline nobody read.
	live := srv.Live()
	// Worker self-enrollment: Service + sweeper + startup reconcile, and the hub
	// first-connect fallback fanned out from the single presence-observer slot.
	enroll, err := newEnrollment(cr.Store, enrollRegistrar{core: cr, hub: cr.Hub, jobs: cr.Jobs}, cr.Config)
	if err != nil {
		return errorx.Failf(ExitErr, "%v", err)
	}
	defer enroll.Close() // before cr.Close (LIFO): the sweeper must not outlive the store
	srv.SetWorkerEnrollment(enroll.svc)
	wireLivePush(live, cr.Store, cr.Jobs, cr.Hub, srv.Work(), enroll.collector.Observe, srv.NotePreviewPresence)
	wireWorkerReplaced(cr.Hub, cr.Jobs)
	// W1 work items: status follows the sessions (debounced on store changes), due
	// reminders and the daily digest are swept on a timer; the digest settings are read
	// per tick so a hot reload applies.
	if ws := srv.Work(); ws != nil {
		ws.SetConfigFn(func() config.WorkConfig { return cr.Config().Work })
		ws.SetBackgroundAgentsFn(func() config.BackgroundAgentsConfig { return cr.Config().Server.BackgroundAgents })
		// Noise reduction (design 2026-10-20 §总体方案 1) reads its thresholds and lists from
		// the extension settings: the same process-wide instance the HTTP API serves, so a
		// write through /v1/settings applies to the next prompt / tick.
		ws.SetSettings(srv.Settings())
		// The steward's role / review prompts are overridable the same way (plan K4): a write
		// applies to the next prime / review, no restart.
		if st := srv.Steward(); st != nil {
			st.SetSettings(srv.Settings())
		}
		stopWork := make(chan struct{})
		defer close(stopWork)
		go ws.Run(stopWork)
		// Stop the loop and wait for the background tasks (auto hand-over, tidy-ups)
		// before the store closes; defers run LIFO, so this precedes cr.Close.
		defer func() {
			if err := ws.Close(); err != nil {
				slog.Warn("serve.work_close", "event", "serve.work_close", "err", err)
			}
		}()
	}
	// W2b steward: reads its (and the work:) config per use so a settings change applies at
	// once; its loop reconciles the session with the config, runs the daily review and
	// notes events. It does nothing while steward.enabled is off.
	if st := srv.Steward(); st != nil {
		st.SetConfigFn(func() (config.StewardConfig, config.WorkConfig) {
			c := cr.Config()
			return c.Steward, c.Work
		})
		st.SetBackgroundAgentsFn(func() config.BackgroundAgentsConfig { return cr.Config().Server.BackgroundAgents })
		st.SetLanguageFn(func() i18n.Lang {
			c := cr.Config()
			return c.LanguageFor(c.Steward.Project)
		})
		stopSteward := make(chan struct{})
		defer close(stopSteward)
		go st.Run(stopSteward)
		defer func() { // before ws.Close (the steward drives the work service)
			if err := st.Close(); err != nil {
				slog.Warn("serve.steward_close", "event", "serve.steward_close", "err", err)
			}
		}()
	}
	stopDecisionExpiry := make(chan struct{})
	defer close(stopDecisionExpiry)
	startDecisionExpiryLoop(cr.Store, decisionExpirySweepEvery, stopDecisionExpiry)
	// Q5: a session whose agent process died never sends SessionEnd; mark it offline once
	// it has been silent longer than session.offline_after_sec (read per tick: hot reload).
	stopSessionOffline := make(chan struct{})
	defer close(stopSessionOffline)
	startSessionOfflineLoop(cr.Store, func() int { return cr.Config().EffectiveSessionOfflineAfterSec() },
		sessionOfflineSweepEvery, stopSessionOffline)
	// N2 §E: session nudges ride the web-message ladder from a server-side sweeper.
	stopNudge := make(chan struct{})
	defer close(stopNudge)
	srv.StartNudgeSweeper(stopNudge)
	// Daily memory synthesis (memory.synthesis.enabled, off by default): the built-in trigger
	// of the same engine the explicit run uses. Stopped and waited for before the store closes.
	if synthesis := srv.SynthesisEngine(); synthesis != nil {
		stopSynthesis := make(chan struct{})
		waitSynthesis := startMemorySynthesisLoop(c, cr.Jobs, synthesis, memorySynthesisTickEvery, stopSynthesis)
		defer func() { close(stopSynthesis); waitSynthesis() }()
	}
	// Small runtime policies are refreshed from the same Core reload transaction,
	// so session preferences and an existing peer prober never remain stuck at the
	// startup snapshot. Hub bindings and worker admission are updated by core.
	cr.SetReloadHook(func(next *config.Config) {
		applyMailSettings(cr.Mail, mailDeliverer, next)
		cr.Guest.SetRetention(next.EffectiveGuest().Retention)
		srv.SetServerConfig(&next.Server)
		srv.SetRunners(next.Runners)
		srv.SetSessionRelayPolicy(next.EffectiveAutoRelayIdleSec(), next.EffectiveAutoRelayTurnSec(),
			next.EffectiveAutoRelaySkipWhenSupervising(), next.EffectiveSessionSupervisingWindowSec())
		srv.SetSessionInjectCommands(next.Session.InjectCommands)
		srv.SetSessionWaitBudgets(next.EffectiveSessionRelayOnWaitSec(), next.EffectiveSessionRelayAutoWaitSec())
		srv.SetSessionTakeoverAliveSec(next.EffectiveSessionTakeoverAliveSec())
		srv.SetSessionStopJobWait(next.EffectiveSessionStopJobWait())
		live.Notify(pushhub.TopicMeta) // projects / agents / runners may all have changed
		live.Notify(pushhub.TopicRunners)
		if prober != nil {
			prober.Reload(next, next.Server.RunnerProbe.ProbeTimeout())
		}
	})
	// TRK-01 P4: the tracker mirror lives in the server's own store, so it is
	// wired unconditionally — repositories register themselves on first sync.
	srv.SetTrackerStore(cr.Store)
	// WEB-11 W2b: browser push is optional at assembly time. A config-dir failure
	// leaves its routes at 503 but never prevents the existing control plane from
	// starting. Once wired, the observer only enqueues; network work is asynchronous.
	if configDir, err := config.ConfigDir(); err != nil {
		slog.Warn("webpush unavailable", "error", err)
	} else {
		push, err := webpush.NewService(webpush.Options{
			Store: cr.Jobs.Meta(), Jobs: cr.Jobs, ConfigDir: configDir,
			Subject: cfg.Server.Push.VAPIDSubject,
			// The user list, the project visibility test and the action-button permission all
			// read the server's LIVE configuration snapshot (design §6「推送通知的用户列表在配置
			// 重载时刷新」): a caller the reload removed stops receiving notifications and an
			// action button it kept stops working, without a serve restart; a caller the reload
			// added starts receiving them.
			UserCallers: srv.UserCallerIDs,
			Visible: func(callerID, projectKey string) bool {
				if !slices.Contains(srv.UserCallerIDs(), callerID) {
					return false
				}
				_, err := cr.Projects.Get(projectKey)
				return err == nil
			},
			MayAct: srv.MayAnswerInteraction,
			// A push follows its job's project language, else the server's (live config).
			LanguageFor: func(project string) i18n.Lang { return cr.Config().LanguageFor(project) },
		})
		if err != nil {
			slog.Warn("webpush unavailable", "error", err)
		} else {
			srv.SetWebPush(push)
			cr.Jobs.AddEventObserver(push.ObserveEvent)
			defer push.Close()
		}
	}
	// WEB-04③ V1.1: the /v1/config write endpoints (agents + whitelisted server
	// fields) run through the core's serial write transaction — the same
	// clone→mutate→save→reload path the console's project writes use, so a config
	// edit is atomic w.r.t. every reader and cannot be half-applied.
	srv.SetConfigWriter(cr)
	// 配置入库 P1 T6: the caller-administration routes write auth_callers rows through the same
	// Core (the caller transaction + the merged snapshot); the CLI and the console never reach
	// the database directly.
	srv.SetCallers(cr)
	// SESS-01 R2: the session-relay auto-arm thresholds live in the top-level
	// `session:` block (legacy `server.session_auto_relay_idle_sec` is read as an
	// alias), and only the whole config can resolve them. SUP-01 D's supervision
	// gate rides along: it too is a `session:` preference.
	srv.SetSessionRelayPolicy(cfg.EffectiveAutoRelayIdleSec(), cfg.EffectiveAutoRelayTurnSec(),
		cfg.EffectiveAutoRelaySkipWhenSupervising(), cfg.EffectiveSessionSupervisingWindowSec())
	// §9.1 A: the commands a relay reply may be typed into (default list in the relay).
	srv.SetSessionInjectCommands(cfg.Session.InjectCommands)
	srv.SetSessionWaitBudgets(cfg.EffectiveSessionRelayOnWaitSec(), cfg.EffectiveSessionRelayAutoWaitSec())
	srv.SetSessionTakeoverAliveSec(cfg.EffectiveSessionTakeoverAliveSec())
	// gofer-rhux: what a Stop hook does about the session's watched jobs (away / always /
	// never). The hook decides — it owns the keyboard reading — and the value travels on
	// every session response, so a hook with no config file of its own obeys this one.
	srv.SetSessionStopJobWait(cfg.EffectiveSessionStopJobWait())
	srv.SetBuildInfo(opts.Build)
	// gofer-6x2n: the release check — periodic (server.update) and on demand from the
	// web console. The config is read per check, so a reload applies to the next one.
	updater := updatecheck.New(opts.Build.Version, func() config.UpdateConfig { return cr.Jobs.Config().Server.Update })
	updater.SetOnAvailable(func(st updatecheck.Status) {
		cr.Jobs.NotifyUpdateAvailable(st.Current, st.Latest, st.Description)
	})
	srv.SetUpdateChecker(updater)
	updateCtx, stopUpdate := context.WithCancel(context.Background())
	defer stopUpdate()
	go updater.Run(updateCtx)
	// gofer-29gi: the one-click update. Only a managed server can replace itself; the
	// new server finishes an apply that restarted it (the chosen workers).
	if configDir, err := config.ConfigDir(); err == nil {
		var managed httpapi.ManagedUpgradeFunc
		if managedSpec != nil {
			managed = managedUpgrade(*managedSpec, filepath.Join(configDir, "run", "update"))
		}
		srv.SetUpdateApply(filepath.Join(configDir, "run", "update"), managed)
		go srv.ResumeUpdateApply(updateCtx)
		// gofer-4uk5: a restart the previous process asked for is visible only from here
		// (the asking process exits during the handover).
		srv.ResumeServerRestart()
	}
	// POST /v1/workers/{id}/reload: adapt the same hub to the reload seam, which also
	// translates the hub's error taxonomy so httpapi keeps its no-wshub boundary.
	srv.SetWorkerReloader(hubWorkerReloader{hub: cr.Hub})
	srv.SetWorkerUpgrader(hubWorkerReloader{hub: cr.Hub})
	// Remote worker upgrade (U1): stage binaries under <run>/upgrade/ and let the hub
	// report handover outcomes into the same records the HTTP layer reads.
	upgrades := upgrade.New(config.RuntimeFilePath("run", "upgrade"))
	srv.SetWorkerUpgrades(upgrades)
	cr.Hub.SetUpgradeObserver(workerUpgradeObserver{m: upgrades, changed: func() { live.Notify(pushhub.TopicRunners) }})

	// XFER-01: mount the transfer surface. The manager is always present (core builds
	// it unconditionally), so the routes are mounted whenever the server runs — a
	// deployment with no worker still transfers to `server:` targets.
	srv.SetXfer(cr.Xfer())
	// The mailbox: the instance core assembled, so the HTTP routes and the delivery paths
	// share one service (one set of sender limits).
	srv.SetMail(cr.Mail)
	// The guest chat: its owner judgement (valid caller, guest.manage, session ownership) lives in
	// the HTTP layer, so the server installs it on core's service; the live `guest:` block is read
	// per request so a reload (enabled, base_url) applies at once.
	srv.SetGuest(cr.Guest, func() config.GuestSettings { return cr.Config().EffectiveGuest() })
	// Inbound triggers (P0): the engine is assembled over the live config and the owner's
	// effective permissions; no HTTP route reaches it yet. The loop settles interrupted
	// claims at startup and then prunes / reconciles receipts periodically.
	trig := trigger.NewServerEngine(cr.Config, cr.Jobs, srv.CallerHasPermission)
	trig.SetThreadQueue(threadSched)
	srv.SetTriggerEngine(trig)
	stopTrigger := make(chan struct{})
	defer close(stopTrigger)
	logTriggerStatuses(c, cfg)
	go trig.Run(triggerMaintainInterval, stopTrigger, func(err error) {
		slog.Warn("serve.trigger_maintain", "event", "serve.trigger_maintain", "err", err)
	})
	// Workbench image attachments: the same service the prune loop sweeps.
	srv.SetAttachments(attachments)
	// JOB-10: mount the skill library the CLI/web read from (list / show / import /
	// update / remove / export). The library core already built for the dispatch path
	// is the same store, so a skill imported here is the one the next job mounts.
	srv.SetSkills(cr.Skills())
	// JOB-06①: mount the rule library the same way — the store core already built for
	// the submit-time injection is the one the CLI/web manage.
	srv.SetRules(cr.Rules())
	// Staging-area TTL sweep. UNCONDITIONAL (unlike retention, which is opt-in): a
	// transfer's staging directory is transient by construction, so an expired one left
	// behind is leaked disk, not a policy choice. stop closes when serve returns.
	stopXfer := make(chan struct{})
	defer close(stopXfer)
	startXferPruneLoop(c, cr, stopXfer)

	// E16 Prometheus metrics: build the registry, inject the lifecycle-counter sink
	// into the job service, register the scrape-time GaugeFuncs (in-flight/queued/
	// running + workers connected/in-flight), then mount the /metrics endpoint +
	// the /v1 HTTP middleware on the server. The endpoint is gated by
	// metrics.enabled (default true) and an optional metrics.token (design §6.2).
	m := metrics.New()
	cr.Jobs.SetMetrics(m)
	m.RegisterRuntimeGauges(
		func() (int, int, int) {
			st := cr.Jobs.Stats()
			return st.InFlight, st.Queued, st.Running
		},
		func() (int, int) { return workerCounts(cr.Hub, cfg.Server.Workers) },
	)
	srv.SetMetrics(m, cfg.Server.Metrics.IsEnabled(), cfg.Server.Metrics.Token)

	srv.SetPtyRelay(cr.RelayNonces, cr.PtyRelays)
	// WEB-03 P3: inject the cast recorder (nil when recording is off) and the pty
	// session persistence seam (the metadata store satisfies PtySessionStore). Both
	// mount no routes, so they do not rebuild the router.
	srv.SetCastRecorder(castRecorder)
	srv.SetPtySessionStore(cr.Store)
	// TUN-03: the server-side forward presets live in the metadata store, so
	// `tun save`/`tun saved`/`tun forward -n` see the same presets from every machine
	// (and the console can edit them). The forwarder REGISTRY needs no injection — it is
	// in-memory and built by httpapi.New, with its TTL read from the live server config.
	srv.SetTunnelPresets(cr.Store)
	// TUN-05 + plan T1.5f: the Forwarder listener lives inside this server process and dials the
	// tunnel IN PROCESS too (design §6): httpapi.New wires that dial, so nothing is injected here
	// — no listen address, no server token. The starter of each hosted forwarder is the caller
	// that started it (autostart presets: the preset's updated_by), which is what the tunnel is
	// judged and registered as.
	srv.StartHostedAutostart()
	defer srv.StopHostedForwarders()
	// Notices of jobs that ended while the server was down or draining are re-armed from
	// their watch rows; the retry timers stop with the server (before cr.Close, LIFO).
	srv.RecoverJobEndNotices()
	defer srv.StopJobEndRetries()
	// PTY-01 §四: the transcript tail cap (pty.transcript_max_bytes) is resolved
	// from the same config snapshot as everything else here.
	srv.SetPtyTranscriptMaxBytes(cfg.EffectivePtyTranscriptMaxBytes())
	if pr, ok := cr.Runners[ptyrunner.Name].(*ptyrunner.PtyRunner); ok {
		pr.SetObserver(srv)
	}

	if token == "" {
		c.Printf("gofer: starting WITHOUT auth (allow_empty_token) on %s\n", addr)
	} else {
		c.Printf("gofer: starting on %s (token auth enabled)\n", addr)
		c.Printf("gofer: auth token: %s\n", tokenSrc.Summary())
		if tokenSrc.Kind == config.TokenSourceProcess {
			c.Printf("gofer: warning: the auth token comes from this process's environment; a service start will not see it — put %s=<token> in %s\n",
				tokenEnvName(&cfg.Server), config.ConfigDirDotenvPath())
		}
	}
	sess := daemon.SessionInfo()
	slog.Info("server.ready", "event", "server.ready", "component", "server", "addr", addr,
		"session", sess.ID, "interactive", sess.Interactive, "console", sess.Console)
	// SIGINT/SIGTERM (and on Windows the named stop event, see daemon.NotifyStop)
	// trigger a graceful shutdown: the http.Server stops accepting new connections
	// and drains in-flight ones, RunCtx returns nil, then every deferred cleanup
	// above (store close, stop-channel closes for the sweeper / reload / hub loops)
	// runs — unlike a default signal kill, which skips defers. `serve stop` /
	// daemon teardown reach us that way (c44). SIGHUP reload is a separate loop and
	// unaffected.
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(sig)
	daemon.NotifyStop(sig)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		select {
		case <-sig:
			cancel()
		case <-ctx.Done():
		}
	}()
	// Stored plaintext worker tokens are rewritten to their hash only after the server
	// has run for a while (core.WorkerTokenHashDelay): an upgrade rolled back before then
	// leaves a store the previous binary can read. Wait for it before the store closes.
	if cfg.StoreMerged() {
		hashDone := core.StartDeferredWorkerTokenHash(ctx, store, core.WorkerTokenHashDelay)
		defer func() { cancel(); <-hashDone }()
	}
	// RunCtx blocks until the server stops (signal-driven shutdown or bind
	// failure). The token is never printed (plan §11).
	if err := srv.RunCtxTLS(ctx, addr, cfg.Server.TLS); err != nil {
		shutdownResidentSessions(cr.Jobs)
		slog.Error("server.http_error", "event", "server.http_error", "component", "server", "error", err)
		return errorx.Failf(ExitErr, "%v", err)
	}
	shutdownResidentSessions(cr.Jobs)
	slog.Info("server.shutdown", "event", "server.shutdown", "component", "server")
	return nil
}

func shutdownResidentSessions(jobs *job.Service) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := jobs.ShutdownResidentSessions(ctx); err != nil {
		slog.Error("server.session_shutdown_failed", "error", err)
	}
}

// xferPruneInterval is the XFER-01 staging sweep cadence. It is independent of
// storage.retention (which is opt-in for JOBS): a transfer's staging directory is
// transient by construction, so its TTL sweep always runs. Ten minutes is frequent
// enough to keep an abandoned 256MB payload from sitting for a day, and cheap enough
// (one indexed SELECT + one directory walk) to be irrelevant to the process.
const xferPruneInterval = 10 * time.Minute

// triggerMaintainInterval is the cadence of the trigger receipt reconciler / pruner.
const triggerMaintainInterval = time.Minute

// logTriggerStatuses prints one line per enabled trigger that cannot work on this machine.
func logTriggerStatuses(c *gcli.Command, cfg *config.Config) {
	for _, st := range cfg.TriggerStatuses() {
		for _, is := range st.Issues {
			c.Printf("gofer: trigger %s is unavailable: %s %s\n", st.Name, is.Code, is.Arg)
		}
	}
}

// tempCheckoutSweepInterval is how often the stale `ref:` checkout sweeper runs. The
// finish path removes a job's own temporary checkout; this loop only catches what a
// crash, a kill or a locked directory left behind, so it is cheap and can be slow.
const tempCheckoutSweepInterval = 10 * time.Minute

// startTempCheckoutSweepLoop removes the leftover `ref:` temporary checkouts no live job
// owns (gofer-bgkk): once now — a restart can leave one behind (design 2026-10-21 §一·3)
// — and then on every tick, so a removal that failed only because a process still held the
// directory is retried while this server keeps running. stop is closed when serve returns.
func startTempCheckoutSweepLoop(c *gcli.Command, jobs *job.Service, stop <-chan struct{}) {
	sweep := func() {
		if n := jobs.SweepStaleTempCheckouts(context.Background()); n > 0 {
			c.Printf("gofer: removed %d stale temporary checkout(s) left by a prior serve\n", n)
		}
	}
	sweep()
	go func() {
		ticker := time.NewTicker(tempCheckoutSweepInterval)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				sweep()
			}
		}
	}()
}

// startXferPruneLoop launches the transfer staging-area sweeper: it expires the
// journal rows past their TTL, drops their staging directories and sweeps the orphan
// directories the journal never knew about (a crash between Create and Insert). It runs
// once at startup (clear a backlog left by a previous serve) and then on every tick,
// exiting when stop closes — the same lifecycle as the other serve loops.
//
// The manager's TTL is frozen at assembly (server.xfer.ttl_sec is a restart-level
// setting, like every other staged-directory policy); the loop itself is unconditional.
func startXferPruneLoop(c *gcli.Command, cr *core.Core, stop <-chan struct{}) {
	mgr := cr.Xfer()
	go func() {
		prune := func() {
			if n, err := mgr.Expire(time.Now()); err != nil {
				c.Errorf("gofer: xfer prune failed: %v\n", err)
			} else if n > 0 {
				c.Printf("gofer: expired %d transfer(s)\n", n)
			}
		}
		prune()
		ticker := time.NewTicker(xferPruneInterval)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				prune()
			}
		}
	}()
}

// startPruneLoop launches the periodic retention prune goroutine when retention
// is configured (storage.retention has MaxAgeDays>0 or MaxCount>0) or the mailbox
// needs its own sweep (storage.mail_retention_days, default 90 days) or cast
// recording is enabled, or the image attachments have a retention window
// (storage.attachment_retention_days, default 14; attachPrune is nil when negative / unwired).
// It prunes once immediately, then on every tick of the
// configured interval (default 60m). The goroutine exits when stop is closed
// (serve shutdown). With nothing to prune it does nothing (zero behaviour change).
//
// Reload scope (C3): the prune-loop ENABLE gate and the tick INTERVAL are frozen
// here at serve startup and are NOT re-read on SIGHUP. The retention THRESHOLDS
// (MaxAgeDays/MaxCount) DO take effect on reload because jobs.Prune reads the
// atomic cfg snapshot fresh each tick. Enabling retention from a disabled state,
// or changing the interval, needs a process restart.
func startPruneLoop(c *gcli.Command, jobs *job.Service, ret config.RetentionConfig, castEnabled bool, castTTLSec int64, mailRetention time.Duration, attachPrune func() (int, error), synthPrune func() (int64, error), stop <-chan struct{}) {
	// The loop runs when job/workflow retention is configured, cast recording is
	// enabled — the cast TTL sweep (jobs.Prune) rides this same loop (D-P3-6) — or
	// the mailbox has a retention window (M8: it defaults to 90 days, so the letter
	// sweep runs unless mail_retention_days says otherwise). With none of them
	// configured it does nothing (zero behaviour change, G023).
	if !ret.Enabled() && !castEnabled && mailRetention <= 0 && attachPrune == nil && synthPrune == nil {
		return
	}
	interval := ret.PruneInterval()
	c.Printf("gofer: retention prune enabled (interval=%s, max_age_days=%d, max_count=%d, cast=%t, cast_ttl_hours=%d, mail_retention_days=%d)\n",
		interval, ret.MaxAgeDays, ret.MaxCount, castEnabled, castTTLSec/3600, int(mailRetention.Hours()/24))

	go func() {
		prune := func() {
			if n, err := jobs.Prune(); err != nil {
				c.Errorf("gofer: prune failed: %v\n", err)
			} else if n > 0 {
				c.Printf("gofer: pruned %d terminal job(s)\n", n)
			}
			// M8: the mailbox's own 保存期. Terminal letters only (a held one is somebody's
			// to-do); pending / delivering letters are never old enough to matter anyway.
			if mailRetention > 0 && jobs.Meta() != nil {
				cut := time.Now().Add(-mailRetention).Unix()
				if n, err := jobs.Meta().PruneMail(cut); err != nil {
					c.Errorf("gofer: prune mail failed: %v\n", err)
				} else if n > 0 {
					c.Printf("gofer: pruned %d terminal letter(s)\n", n)
				}
			}
			// Daily memory synthesis run records past memory.synthesis.retain_days.
			if synthPrune != nil {
				if n, err := synthPrune(); err != nil {
					c.Errorf("gofer: prune memory synthesis runs failed: %v\n", err)
				} else if n > 0 {
					c.Printf("gofer: pruned %d memory synthesis run(s)\n", n)
				}
			}
			// Workbench image attachments past their expires_at (rows and files).
			if attachPrune != nil {
				if n, err := attachPrune(); err != nil {
					c.Errorf("gofer: prune attachments failed: %v\n", err)
				} else if n > 0 {
					c.Printf("gofer: pruned %d expired attachment(s)\n", n)
				}
			}
		}
		prune() // run once at startup so a backlog is trimmed without waiting a full interval
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				prune()
			}
		}
	}()
}

// recoverMemorySynthesisRuns fails the `running` synthesis records that outlived the
// configured timeout. Nothing in a freshly started process can still be executing them, and
// the design forbids silently resubmitting, so they just become failed ("server restart").
func recoverMemorySynthesisRuns(c *gcli.Command, jobs *job.Service, syn config.SynthesisConfig, now time.Time) {
	if jobs == nil || jobs.Meta() == nil {
		return
	}
	n, err := jobs.Meta().FailStaleMemorySynthesisRuns(now.Add(-syn.TimeoutDuration()).Unix(), now.Unix(), "server restart")
	if err != nil {
		c.Errorf("gofer: recover memory synthesis runs failed: %v\n", err)
	} else if n > 0 {
		c.Printf("gofer: failed %d memory synthesis run(s) left running by a restart\n", n)
	}
}

// memorySynthesisPrune returns the retention step for synthesis run records (nil without a store).
func memorySynthesisPrune(jobs *job.Service, syn config.SynthesisConfig) func() (int64, error) {
	if jobs == nil || jobs.Meta() == nil {
		return nil
	}
	return func() (int64, error) {
		return jobs.Meta().PruneMemorySynthesisRuns(time.Now().Add(-syn.RetentionDuration()).Unix())
	}
}

// buildCastRecorder resolves the WEB-03 P3 cast recording factory from cfg at serve
// start (D-P3-5 / H1). Recording is opt-in (storage.cast.enabled); disabled ⇒ a nil
// recorder ⇒ recording off with zero behaviour change (G023). When encryption is on
// the key is read from its env var and validated (decodes to >= 32 bytes) so a
// missing/short key returns an error and serve fails fast before binding (rather
// than half-recording). The key is never logged (SR403). Plaintext recording needs
// no key (nil secret), so the recorder is built without touching the env.
func buildCastRecorder(cfg *config.Config) (*castrec.Recorder, error) {
	if !cfg.Storage.Cast.Enabled {
		return nil, nil
	}
	var key []byte
	if cfg.Storage.Cast.Encryption.Enabled {
		k, err := cfg.Storage.Cast.ResolveCastSecret()
		if err != nil {
			return nil, err
		}
		key = k
	}
	return castrec.New(cfg.Storage.Cast, key)
}

// deliveryInterval is the E14 webhook delivery sweep cadence. A short tick keeps
// due deliveries (initially next_retry_at=now) prompt without busy-waiting; the
// backoff table spaces retries far wider than this.
const deliveryInterval = 15 * time.Second

func notificationInterval(nconf *config.NotificationConfig) time.Duration {
	if nconf == nil || nconf.IntervalSec <= 0 {
		return deliveryInterval
	}
	return time.Duration(nconf.IntervalSec) * time.Second
}

// startDeliveryLoop launches the E14 webhook delivery sweeper goroutine when
// notification is configured (at least one webhook). It mirrors startPruneLoop /
// startProbeLoop: sweep once immediately (so a freshly-enqueued delivery is not
// delayed a whole interval), then on every tick. The goroutine exits when stop is
// closed (serve shutdown); an in-flight sweep is cancelled via a ctx tied to stop
// so a POST does not outlive shutdown. With no notification config (nil/empty
// webhooks) it does nothing — zero behaviour change.
//
// Reload scope (C3): like prune/probe, the ENABLE gate and the tick interval are
// frozen at serve startup. The webhook targets / retry cap DO take effect on
// reload because DeliverDue reads the atomic cfg snapshot fresh each sweep.
// Enabling notification from a disabled state needs a process restart.
//
// The same sweep runs the AUTO-04 event hooks (target "hook:<name>"); they are read
// from the config snapshot on every sweep too, so adding a hook takes effect on reload.
func startDeliveryLoop(c *gcli.Command, jobs *job.Service, nconf *config.NotificationConfig, stop <-chan struct{}) {
	if nconf != nil && len(nconf.Webhooks) > 0 {
		c.Printf("gofer: webhook delivery enabled (interval=%s, webhooks=%d)\n", deliveryInterval, len(nconf.Webhooks))
	}

	go func() {
		ctx, cancel := context.WithCancel(context.Background())
		go func() {
			<-stop
			cancel()
		}()
		defer cancel()

		jobs.DeliverDue(ctx) // no-op while disabled; enabling takes effect on the next sweep
		timer := time.NewTimer(notificationInterval(jobs.Config().Server.Notification))
		defer timer.Stop()
		for {
			select {
			case <-stop:
				return
			case <-timer.C:
				jobs.DeliverDue(ctx)
				timer.Reset(notificationInterval(jobs.Config().Server.Notification))
			}
		}
	}()
}

// retrySweepInterval is the R2/AUTO-03 durable-retry sweep cadence. A short tick
// keeps a due retry (next_run_at = now + the policy's backoff) prompt without
// busy-waiting; the policy's own backoff table spaces the real attempts far wider
// than this.
const retrySweepInterval = 15 * time.Second

// retrySweepBatch / retrySweepLease bound one retry pass: at most 20 rows per tick,
// each leased for 60s — long enough that a slow Submit cannot have its row claimed
// by the next tick, short enough that a crash between claim and submit costs at most
// a minute (the lease lapses and the row is claimed again).
const (
	retrySweepBatch = 20
	retrySweepLease = 60
)

// startRetryLoop launches the durable job-retry sweeper (R2/AUTO-03, design §二.1).
// It submits the pending retry rows a failed job's finish path wrote — INCLUDING the
// ones a previous process left behind, which is what "the retry survives a restart"
// means. It sweeps once at startup (a retry that came due while serve was down runs
// immediately) and then on every tick; the claim is lease-based, so a crash between
// claim and submit delays a retry by one lease instead of losing it. The goroutine
// exits when stop closes (serve shutdown).
func startRetryLoop(c *gcli.Command, cr *core.Core, stop <-chan struct{}) {
	go func() {
		sweep := func() {
			started, failed, err := cr.Jobs.SweepDueRetries(time.Now().Unix(), retrySweepBatch, retrySweepLease)
			if err != nil {
				c.Errorf("gofer: retry sweep failed: %v\n", err)
				return
			}
			if started > 0 || failed > 0 {
				c.Printf("gofer: retry sweep submitted %d retry(ies), %d failed\n", started, failed)
			}
		}
		sweep() // startup: pick up the retries a prior serve (or a crash) left due
		ticker := time.NewTicker(retrySweepInterval)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				sweep()
			}
		}
	}()
}

// leaderSweepInterval is the MCP-05 阶段 B leader-round sweeper cadence: short enough
// that a round starts close to its wake_delay_sec (30s by default), long enough that an
// idle server pays almost nothing (one indexed query on an empty table).
const leaderSweepInterval = 10 * time.Second

// startLeaderLoop launches the leader-round sweeper (MCP-05 阶段 B, design §二.B): it
// turns every DUE wake row into the leader job it describes, which is what makes a
// pending round survive a restart — a process that came back up submits the rounds that
// came due while it was down. The feature gate is read inside SweepDueLeaderWakes, so an
// operator can turn the leader on/off with a config edit + SIGHUP. Exits when stop closes.
func startLeaderLoop(c *gcli.Command, cr *core.Core, stop <-chan struct{}) {
	go func() {
		sweep := func() {
			started, err := cr.Jobs.SweepDueLeaderWakes(time.Now().Unix())
			if err != nil {
				c.Errorf("gofer: leader sweep failed: %v\n", err)
				return
			}
			if started > 0 {
				c.Printf("gofer: leader sweep started %d leader job(s)\n", started)
			}
		}
		sweep() // startup: pick up the rounds a prior serve (or a crash) left due
		ticker := time.NewTicker(leaderSweepInterval)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				sweep()
			}
		}
	}()
}

// workflowInterval is the工作流推进 sweeper cadence (crash recovery). The finish
// hook推进 the common case promptly; this only catches workflows whose hook was
// lost (process crash mid-step), so a relaxed tick is fine.
const workflowInterval = 30 * time.Second

// scheduleSweepInterval is below cron's 1min granularity, so minute cron entries
// are picked up promptly without a hot loop.
const scheduleSweepInterval = 30 * time.Second

// sweepSchedules handles one AUTO-02 cron pass: every due schedule is first
// advanced with a compare-and-swap update, then its embedded job request is
// submitted. Submit failures are logged after advance so a bad request does not
// pin next_run_at forever.
func sweepSchedules(now int64, due []jobstore.ScheduleRecord, missGrace int64,
	nextOf func(expr string, after int64) (int64, error),
	advance func(id string, oldNext, newNext int64) (bool, error),
	submit func(r jobstore.ScheduleRecord) (string, error),
	setLast func(id, jobID string),
	setEnabled func(id string, enabled int),
	logf, errf func(string, ...any)) {
	for _, r := range due {
		oldNext := r.NextRunAt
		if r.ScheduleType == "once" {
			ok, err := advance(r.ID, oldNext, 0)
			if err != nil {
				errf("gofer: schedule %s advance failed: %v\n", r.ID, err)
				continue
			}
			if !ok {
				continue
			}
			jobID, err := submit(r)
			if err != nil {
				errf("gofer: schedule %s submit failed: %v\n", r.ID, err)
				setEnabled(r.ID, 0)
				continue
			}
			if jobID != "" {
				setLast(r.ID, jobID)
			}
			setEnabled(r.ID, 0)
			continue
		}
		newNext, err := nextOf(r.CronExpr, now)
		if err != nil {
			errf("gofer: schedule %s next cron failed: %v\n", r.ID, err)
			continue
		}
		ok, err := advance(r.ID, oldNext, newNext)
		if err != nil {
			errf("gofer: schedule %s advance failed: %v\n", r.ID, err)
			continue
		}
		if !ok {
			continue
		}
		if r.CatchUp == 0 && now-oldNext > missGrace {
			logf("gofer: schedule %s skipped missed run (miss=%ds, grace=%ds)\n", r.ID, now-oldNext, missGrace)
			continue
		}
		jobID, err := submit(r)
		if err != nil {
			errf("gofer: schedule %s submit failed: %v\n", r.ID, err)
			continue
		}
		if jobID != "" { // "" = the run was skipped (overlap, pre-run check)
			setLast(r.ID, jobID)
		}
	}
}

// submitDueSchedule submits one due schedule's stored request — the submit half of a
// sweepSchedules pass, kept as a named function so a refusal can be tested without
// running the sweeper goroutine.
//
// The ceiling owner of a due run is the schedule's CREATOR: nobody asked for this run,
// so it must stay bounded by whoever configured the timer (design 2026-10-18, 上限所有者).
// A schedule written before the column falls back to the caller id its stored request
// carries — the same person.
//
// A PERMANENT refusal (ErrCeilingDenied) is recorded on the schedule's own stream before
// the error goes back to the sweep: the run is lost, the schedule itself is KEPT (the
// sweep has already advanced its next instant — design §准入「定时运行同样终止并记录」).
func submitDueSchedule(jobs *job.Service, permit *job.AdmissionPermit, r jobstore.ScheduleRecord) (string, error) {
	return jobs.ScheduleDispatcher().FireTimer(permit, r)
}

// sweepDueWakeups handles one JOB-09 pass over the timer wakeups (design §五.2).
// It mirrors sweepSchedules: every due row is FIRST advanced with a compare-and-swap
// (so a concurrent tick or a disable can only ever fire one of them), then fired.
//
// Two kinds of row arrive here (see Store.DueWakeups): a timer that came due, and a
// wakeup whose TTL has passed. The expired ones are disabled instead of fired —
// expire before due, because a wakeup past its expiry has no business starting work.
//
// An `at` timer never repeats (next = 0) and a once-mode wakeup is consumed after its
// fire, so both are disabled; every/cron advance to their next instant and stay
// armed. A missed tick is never replayed: nextOf counts from `now`.
func sweepDueWakeups(now int64, due []jobstore.WakeupRecord,
	nextOf func(w jobstore.WakeupRecord, after int64) (int64, error),
	advance func(id string, oldNext, newNext int64) (bool, error),
	fire func(w jobstore.WakeupRecord, reason string),
	disable func(id string),
	expire func(id string),
	logf, errf func(string, ...any)) {
	for _, w := range due {
		if w.ExpiresAt > 0 && w.ExpiresAt <= now {
			expire(w.ID)
			continue
		}
		next := int64(0)
		if w.Kind != jobstore.WakeupKindAt {
			n, err := nextOf(w, now)
			if err != nil {
				errf("gofer: wakeup %s next run failed: %v\n", w.ID, err)
				continue
			}
			next = n
		}
		oldNext := w.NextRunAt
		ok, err := advance(w.ID, oldNext, next)
		if err != nil {
			errf("gofer: wakeup %s advance failed: %v\n", w.ID, err)
			continue
		}
		if !ok {
			continue // another tick (or a disable) already took this fire
		}
		fire(w, w.Kind)
		if w.Kind == jobstore.WakeupKindAt || w.Mode == jobstore.WakeupModeOnce {
			disable(w.ID)
			continue
		}
		logf("gofer: wakeup %s fired, next run at %d\n", w.ID, next)
	}
}

// scheduleSweepCadence resolves the AUTO-02 sweep interval: schedule.sweep_interval_sec
// when set, else scheduleSweepInterval. The schedule loop and the health self-check's
// sweep probe (which allows three of these) read the same number.
func scheduleSweepCadence(cfg *config.Config) time.Duration {
	if cfg != nil && cfg.Schedule.SweepIntervalSec > 0 {
		return time.Duration(cfg.Schedule.SweepIntervalSec) * time.Second
	}
	return scheduleSweepInterval
}

// startScheduleLoop launches the AUTO-02 cron schedule sweeper. It mirrors the
// other serve loops: sweep once at startup for crash recovery, then on every
// configured tick, and exit when stop closes.
func startScheduleLoop(c *gcli.Command, cr *core.Core, sweeps *sweepClock, stop <-chan struct{}) {
	sched := cr.Config().Schedule
	interval := scheduleSweepCadence(cr.Config())
	missGrace := int64(sched.MissGraceSec)
	if missGrace <= 0 {
		missGrace = 3600
	}
	c.Printf("gofer: schedule sweeper enabled (interval=%s, miss_grace=%ds)\n", interval, missGrace)

	go func() {
		run := func() {
			permit, admissionErr := cr.Jobs.BeginUpgradeWork()
			if admissionErr != nil {
				return
			}
			defer permit.Release()
			now := time.Now().Unix()
			due, err := cr.Store.DueSchedules(now)
			if err != nil {
				c.Errorf("gofer: schedule due query failed: %v\n", err)
				return
			}
			sweepSchedules(now, due, missGrace,
				func(expr string, after int64) (int64, error) {
					return jobstore.NextCronRun(expr, time.Unix(after, 0))
				},
				func(id string, oldNext, newNext int64) (bool, error) {
					return cr.Store.AdvanceSchedule(id, oldNext, newNext, now)
				},
				func(r jobstore.ScheduleRecord) (string, error) {
					return submitDueSchedule(cr.Jobs, permit, r)
				},
				func(id, jobID string) {
					if err := cr.Store.SetScheduleLastJob(id, jobID); err != nil {
						c.Errorf("gofer: schedule %s set last job failed: %v\n", id, err)
					}
				},
				func(id string, enabled int) {
					if err := cr.Store.SetScheduleEnabled(id, enabled); err != nil {
						c.Errorf("gofer: schedule %s set enabled failed: %v\n", id, err)
					}
				},
				func(f string, a ...any) { c.Printf(f, a...) },
				func(f string, a ...any) { c.Errorf(f, a...) },
			)
			// JOB-09: the wakeup timers ride the SAME tick as the schedules — one
			// sweeper, one cadence (design §五.2). The pass advances each due timer
			// with a compare-and-swap before firing it, so two overlapping ticks (or a
			// tick and a disable) can never double-fire.
			due2, werr := cr.Store.DueWakeups(now)
			if werr != nil {
				c.Errorf("gofer: wakeup due query failed: %v\n", werr)
				return
			}
			sweepDueWakeups(now, due2,
				func(w jobstore.WakeupRecord, after int64) (int64, error) {
					return job.WakeupNextRun(w, after)
				},
				func(id string, oldNext, newNext int64) (bool, error) {
					return cr.Store.AdvanceWakeup(id, oldNext, newNext, now)
				},
				func(w jobstore.WakeupRecord, reason string) {
					cr.Jobs.FireWakeupWithPermit(permit, w.ID, reason)
				},
				func(id string) {
					if err := cr.Store.SetWakeupEnabled(id, 0); err != nil {
						c.Errorf("gofer: wakeup %s disable failed: %v\n", id, err)
					}
				},
				func(id string) { cr.Jobs.ExpireWakeup(id) },
				func(f string, a ...any) { c.Printf(f, a...) },
				func(f string, a ...any) { c.Errorf(f, a...) },
			)
			// Child receipts (design 2026-11-03 T9): deliver what the receipt path left
			// waiting — the sentinels a previous process parked, the ones a rate window
			// held back — re-send a worker frame nothing confirmed, and reconcile the
			// automatic receipts whose child ended unobserved. The pass starts from the
			// DATABASE: the in-process receipt state is empty after a restart, so the idle
			// hooks alone would never see those rows.
			cr.Jobs.SweepPendingSays(time.Now())
			// The pass is complete: the health self-check's sweep probe measures how long
			// ago the loop last got this far, so a loop that stalls fails that item.
			sweeps.Mark(time.Now())
		}

		run()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				run()
			}
		}
	}()
}

// startWorkflowLoop launches the工作流推进 sweeper goroutine (job 链, crash 兜底).
// It mirrors startDeliveryLoop: sweep once at startup (re-drive any workflow whose
// step finished while the server was down), then on every tick. The goroutine
// exits when stop is closed (serve shutdown); an in-flight sweep is cancelled via
// a ctx tied to stop. Unlike prune/delivery it is ALWAYS started — workflows are a
// core capability, not opt-in config — and is a cheap no-op when none are running.
func startWorkflowLoop(c *gcli.Command, eng *workflow.Engine, stop <-chan struct{}) {
	c.Printf("gofer: workflow advance sweeper enabled (interval=%s)\n", workflowInterval)

	go func() {
		ctx, cancel := context.WithCancel(context.Background())
		go func() {
			<-stop
			cancel()
		}()
		defer cancel()

		eng.AdvanceRunning(ctx) // sweep once at startup (crash recovery)
		ticker := time.NewTicker(workflowInterval)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				eng.AdvanceRunning(ctx)
			}
		}
	}()
}

// proberOrNil returns the prober as an httpapi.runnerProber, or an UNTYPED nil
// when p is nil. Passing a typed nil (*peerProber)(nil) into the interface
// parameter would make httpapi's `s.prober == nil` check false (a non-nil
// interface wrapping a nil pointer), so the handler would call Snapshot on a nil
// receiver. Returning the plain interface value keeps the nil-safe contract.
func proberOrNil(p *runner.PeerProber) interface{ Snapshot() []runner.ProbeResult } {
	if p == nil {
		return nil
	}
	return p
}

// startProbeLoop launches the peer-http health-probe goroutine (C6/P4). It
// mirrors startPruneLoop: when there are peer-http targets it probes once
// immediately (so the first interval is not all-unknown), then on every tick of
// interval. The goroutine exits when stop is closed (serve shutdown) — no leak.
// With no peer-http runners (prober==nil) it does nothing (zero behaviour change).
//
// Probe targets are frozen at serve startup and NOT re-read on SIGHUP (runner
// instances are not rebuilt on reload either — overview §9.1 C3 / P4 §3.2):
// adding or removing a peer needs a restart.
func startProbeLoop(c *gcli.Command, prober *runner.PeerProber, interval time.Duration, stop <-chan struct{}) {
	if prober == nil {
		return
	}
	c.Printf("gofer: peer-http health probe enabled (interval=%s, targets=%d)\n", interval, prober.TargetCount())

	go func() {
		// Each probe round runs under a context cancelled when stop closes so an
		// in-flight probe does not outlive serve shutdown.
		ctx, cancel := context.WithCancel(context.Background())
		go func() {
			<-stop
			cancel()
		}()
		defer cancel()

		prober.ProbeOnce(ctx) // probe once at startup so the cache is not all-unknown
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				prober.ProbeOnce(ctx)
			}
		}
	}()
}

// startReloadLoop launches the SIGHUP config hot-reload goroutine (C3). On each
// SIGHUP it calls core.Reload(path) to re-load the config and atomically swap it
// into the registries + job service. A reload that fails to load/validate keeps
// the previous config (Core.Reload swaps nothing on error) and only logs.
//
// The goroutine shuts down cleanly when stop is closed (serve shutdown): it
// stops signal delivery (signal.Stop) so no further SIGHUP is queued, then
// returns. No goroutine leak. Mirrors startPruneLoop's shutdown style.
func startReloadLoop(c *gcli.Command, cr *core.Core, path string, stop <-chan struct{}) {
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGHUP)
	// Unix delivers SIGHUP directly. Windows maps its per-pid named event to the
	// same signal channel, so every reload source shares one serial path.
	daemon.NotifyReload(sig)
	go func() {
		defer signal.Stop(sig)
		for {
			select {
			case <-stop:
				return
			case <-sig:
				result, err := cr.ReloadDetailed(path)
				if err != nil {
					result.Error = err.Error()
					slog.Error("server.config_reload_failed", "event", "server.config_reload_failed", "path", result.Path, "rev", result.Rev, "changed", result.Changed, "restart_required", result.RestartRequired, "error", result.Error)
					c.Errorf("gofer: reload failed, keep old config: %s\n", formatReloadResult(result))
				} else {
					slog.Info("server.config_reloaded", "event", "server.config_reloaded", "path", result.Path, "rev", result.Rev, "changed", result.Changed, "restart_required", result.RestartRequired)
					c.Printf("gofer: %s\n", formatReloadResult(result))
					logLoadWarnings(c, cr.Config())
					logCallerCeilings(c, cr.Config())
				}
				if writeErr := config.WriteReloadResult(reloadResultPath(path), result); writeErr != nil {
					c.Errorf("gofer: write reload result failed: %v\n", writeErr)
				}
			}
		}
	}()
}

// logLoadWarnings prints the config's load-time warnings (retired sections that are
// ignored) at serve start and after each reload.
func logLoadWarnings(c *gcli.Command, cfg *config.Config) {
	for _, w := range cfg.LoadWarnings() {
		slog.Warn("server.config_warning", "event", "server.config_warning", "component", "server", "warning", w)
		c.Errorf("gofer: warning: %s\n", w)
	}
}

// logCallerCeilings reports how many callers the running configuration limits
// (`server.callers[].ceiling`), and which. A ceiling only ever subtracts, and an old binary
// would silently ignore it, so the operator has to be able to see that limits are in force
// before trusting them (design「观测」/「回滚」). One line, and nothing when no caller is
// limited.
func logCallerCeilings(c *gcli.Command, cfg *config.Config) {
	if cfg == nil {
		return
	}
	ids := cfg.Server.CeilingCallers()
	if len(ids) == 0 {
		return
	}
	slog.Info("server.caller_ceilings", "event", "server.caller_ceilings", "component", "server",
		"count", len(ids), "callers", strings.Join(ids, ","))
	c.Printf("gofer: caller ceilings: %d restricted caller(s): %s\n", len(ids), strings.Join(ids, ", "))
}

func reloadResultPath(path string) string {
	if path == "" {
		return config.RuntimeFilePath("run", "serve.reload.json")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return config.RuntimeFilePath("run", "serve.reload.json")
	}
	return filepath.Join(filepath.Dir(abs), "run", "serve.reload.json")
}

func formatReloadResult(result config.ReloadResult) string {
	if result.Error != "" {
		return fmt.Sprintf("config reload rev=%d path=%s changed=%s restart_required=%s error=%s", result.Rev, result.Path, strings.Join(result.Changed, ","), strings.Join(result.RestartRequired, ","), result.Error)
	}
	msg := fmt.Sprintf("config reloaded rev=%d path=%s changed=%s restart_required=%s", result.Rev, result.Path, strings.Join(result.Changed, ","), strings.Join(result.RestartRequired, ","))
	if len(result.Files) > 1 {
		msg += " files=" + strings.Join(result.Files, ",")
	}
	return msg
}

// mergeServeOpts folds the serve flags onto the loaded config and returns the two
// values Start needs directly (addr, allowEmpty). Every knob here is a CLI-OVERRIDES-
// CONFIG merge, never a blind assignment: an unset flag must leave the config value
// alone. web_dir learned that the hard way — it used to be assigned unconditionally,
// so a serve without --web-dir wiped the configured dir and silently fell back to the
// embedded dist, making server.web_dir a dead config key (tools-k0q).
func mergeServeOpts(cfg *config.Config, opts Opts) (addr string, allowEmpty bool) {
	before := cfg.Server
	// --addr overrides server.addr; config.Load already defaulted addr to
	// 0.0.0.0:8765 when unset (plan §11).
	addr = cfg.Server.Addr
	if opts.Addr != "" {
		addr = opts.Addr
	}

	// --allow-empty-token (flag) OR allow_empty_token (config) opts out of auth.
	allowEmpty = cfg.Server.AllowEmptyToken || opts.AllowEmptyTok

	// Web console is on by default (config web_enabled, default true); --no-web
	// force-disables it. Fold the final decision back onto cfg so httpapi.New
	// reads it via serverCfg.IsWebEnabled().
	webEnabled := cfg.Server.IsWebEnabled() && !opts.NoWeb
	cfg.Server.WebEnabled = &webEnabled

	// --web-dir overrides server.web_dir; empty on both sides = embedded dist.
	if opts.WebDir != "" {
		cfg.Server.WebDir = opts.WebDir
	}
	cfg.MarkServeRuntimeOverrides(before)
	return addr, allowEmpty
}

// tokenEnvName is the variable a deployment's token is expected to live in
// (server.token_env, else the name `gofer init` writes).
func tokenEnvName(sc *config.ServerConfig) string {
	if sc.TokenEnv != "" {
		return sc.TokenEnv
	}
	return config.EnvTokenDefault
}

// ensureDefaultWorkspace creates the default workspace directory when it is missing
// (an upgraded install never ran `gofer init`). Failure only warns: it must not
// stop the server from starting.
func ensureDefaultWorkspace() {
	dir, created, err := config.EnsureWorkspaceDir()
	switch {
	case err != nil:
		slog.Warn("workspace.ensure_failed", "event", "workspace.ensure_failed", "component", "server", "dir", dir, "err", err)
	case created:
		slog.Info("workspace.created", "event", "workspace.created", "component", "server", "dir", dir)
	}
}

// takeManagedSpecEnv reads the managed-spec bridge variable and removes it from the
// process environment. The managed server is the only reader; left in place, every
// job / agent / shell it spawns inherits it, and a `gofer serve` started from there
// (e.g. an isolated instance with its own GOFER_CONFIG_DIR) believed it was the
// managed server and failed the startup identity check.
func takeManagedSpecEnv() string {
	v := os.Getenv(servicemgr.EnvManagedSpec)
	if v != "" {
		_ = os.Unsetenv(servicemgr.EnvManagedSpec)
	}
	return v
}

// buildAttachments assembles the workbench image-attachment store under <config-dir>/attachments.
// The limits are read from the live config on every upload, so a reload applies at once. It
// returns nil (the routes then answer 503) when the config directory or the metadata store is
// unavailable.
func buildAttachments(cr *core.Core) *attachment.Service {
	if cr == nil || cr.Jobs == nil || cr.Jobs.Meta() == nil {
		return nil
	}
	dir, err := config.ConfigDir()
	if err != nil {
		return nil
	}
	return attachment.New(filepath.Join(dir, "attachments"), cr.Jobs.Meta(), func() attachment.Limits {
		cfg := cr.Jobs.Config()
		as := cfg.EffectiveAttachments()
		return attachment.Limits{MaxBytes: as.MaxBytes, HourlyPerCaller: as.HourlyPerCaller, Retention: cfg.Storage.AttachmentRetention()}
	})
}
