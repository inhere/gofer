// Package httpapi exposes the gofer control plane over HTTP using
// github.com/gookit/rux/v2. Handlers only parse params, enforce the auth
// context and encode responses; all business logic lives in the job service and
// the project/agent registries (plan §7).
//
// Error responses use a small uniform shape (NOT the company {status,code,
// message} envelope), because this is a local developer tool, not an internal
// business service (plan §7):
//
//	{"error":"unknown project","detail":"project_key other not found"}
package httpapi

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gookit/rux/v2"
	"golang.org/x/time/rate"

	"github.com/inhere/gofer/internal/agent"
	"github.com/inhere/gofer/internal/attachment"
	"github.com/inhere/gofer/internal/authz"
	"github.com/inhere/gofer/internal/buildinfo"
	"github.com/inhere/gofer/internal/castrec"
	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/desktop"
	"github.com/inhere/gofer/internal/guest"
	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/install"
	"github.com/inhere/gofer/internal/job"
	"github.com/inhere/gofer/internal/job/workflow"
	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/mail"
	"github.com/inhere/gofer/internal/memorysynthesis/engine"
	"github.com/inhere/gofer/internal/messenger"
	"github.com/inhere/gofer/internal/metrics"
	"github.com/inhere/gofer/internal/overview"
	"github.com/inhere/gofer/internal/preview"
	"github.com/inhere/gofer/internal/project"
	"github.com/inhere/gofer/internal/ptyrelay"
	"github.com/inhere/gofer/internal/pushhub"
	"github.com/inhere/gofer/internal/rule"
	"github.com/inhere/gofer/internal/sessionrelay"
	"github.com/inhere/gofer/internal/settings"
	"github.com/inhere/gofer/internal/skill"
	"github.com/inhere/gofer/internal/steward"
	"github.com/inhere/gofer/internal/today"
	"github.com/inhere/gofer/internal/trigger"
	"github.com/inhere/gofer/internal/tunnel"
	"github.com/inhere/gofer/internal/updatecheck"
	"github.com/inhere/gofer/internal/work"
	"github.com/inhere/gofer/internal/workbench"
	"github.com/inhere/gofer/internal/workerenroll"
	"github.com/inhere/gofer/internal/workerupgrade"
	"github.com/inhere/gofer/internal/wsproto"
	"github.com/inhere/gofer/internal/xfer"
)

// ctxCallerID is the rux context key under which authMiddleware stores the
// authenticated caller id for handlers to read (callerFromCtx). It is empty for
// the allow_empty_token pass-through path (no token configured).
const ctxCallerID = "caller_id"
const ctxCallerKind = "caller_kind"

const (
	callerKindUser   = "user"
	callerKindWorker = "worker"
	// callerKindJob is a request authenticated with a JOB's own credential (SEC-01):
	// the narrow token gofer mints for a job and injects as GOFER_JOB_TOKEN. It is
	// deliberately a separate kind rather than a user: the permission table in
	// jobcredential.go is keyed on it and denies by default, which is what stops a job
	// (or an agent inside it) from acting as the operator whose token it used to
	// inherit.
	callerKindJob = "job"
)

// callerEntry pairs a known bearer credential with the caller id stamped onto jobs
// that authenticate with it (C2). The token is held in memory only.
//
// A caller declared in the configuration FILE carries its plaintext token; a caller
// stored in the database (config.CallerSourceDB) carries only the sha256 of its token,
// which is all the database holds (design 2026-11-03 §token). Exactly one of the two
// fields is set, and the scan in lookupCallerIn honours both in constant time.
type callerEntry struct {
	id    string
	token string
	// tokenHash is the lowercase hex sha256 of the token, set for a stored caller.
	tokenHash string
	// fingerprint is what a long connection is recognised by (see tokenFingerprint):
	// resolved with the entry so a re-judgment never has to hash again.
	fingerprint string
	kind        string
	// expiresAt is when a stored caller's token stops authenticating (unix seconds, 0 = never).
	// The entry stays in the set after that so the request can be refused as token_expired.
	expiresAt int64
}

// callerFromCtx returns the authenticated caller id stored by authMiddleware,
// or "" when none was set (empty-token pass-through, or a non-string value).
func callerFromCtx(c *rux.Context) string {
	if v, ok := c.Get(ctxCallerID); ok {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return ""
}

func callerKindFromCtx(c *rux.Context) string {
	if v, ok := c.Get(ctxCallerKind); ok {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return callerKindUser
}

// ConfigWriter is the narrow write-transaction seam (D2/G022) for the WEB-04③ V1.1
// config write endpoints: the only two things this entry layer asks of the config
// owner are "run this mutation as one transaction" (clone → apply → validate → save
// → reload) and "re-read the file by hand". *core.Core satisfies it; serve injects
// the singleton via SetConfigWriter.
//
// A nil seam (mcp, most tests) leaves the routes mounted but answering 503 — the same
// degradation /v1/xfer uses — so the router never has to be rebuilt for it.
type ConfigWriter interface {
	Update(mut func(*config.Config) error) error
	ReloadConfigReport() (config.ReloadResult, error)
}

// PtySessionStore is the narrow persistence seam the WEB-03 P3 pty handlers use to
// record/read pty relay session metadata (design review 高1). It is defined here —
// rather than the Server holding a raw *jobstore.Store — so the entry layer keeps a
// minimal, intention-revealing surface; *jobstore.Store satisfies it. A nil
// PtySessionStore means "no persistence" (mcp / most tests) and handlers (T5/T6)
// must guard against it.
type PtySessionStore interface {
	UpsertPtySession(rec jobstore.PtySessionRecord) error
	GetPtySessionByJob(jobID string) (jobstore.PtySessionRecord, bool, error)
	ListPtySessionsByJob(jobID string) ([]jobstore.PtySessionRecord, error)
	ListRecentPtySessions(limit int) ([]jobstore.PtySessionRecord, error)
}

// workerHub is the consumer-side narrow interface (D2/G022) for the ws-worker hub:
// the only two things this entry layer asks of it are "take over this upgrade" and
// "is that worker live". Naming *wshub.Hub here instead would drag the whole hub
// package into httpapi's import graph — the boundary every worker-facing type in
// this package (AgentBrief, WorkerStatus, WorkerCaps) exists to keep. *wshub.Hub
// satisfies it; callers with no hub pass an untyped nil.
type workerHub interface {
	// Accept authenticates nothing (the caller already did) and upgrades the request
	// to the worker's WS connection.
	Accept(w http.ResponseWriter, req *http.Request, callerID string)
	// LiveInstance reports the current connection instance of a worker, ok=false
	// when it is offline.
	LiveInstance(workerID string) (string, bool)
	// WorkerProtocol reports the wire protocol version of a worker's LIVE
	// connection, ok=false when it is offline. The transfer paths use it to refuse
	// a runner that cannot speak the file-transfer frames BEFORE a payload is
	// streamed to it (bd h-aii-gnm3).
	WorkerProtocol(workerID string) (int, bool)
	OpenTunnel(workerID, tunnelID, network, target, relayNonce string) error
}

// Server holds the wired dependencies and the rux router. It is constructed once
// (New) and either started with Run or exposed as an http.Handler (Handler) for
// httptest.
type Server struct {
	jobs      *job.Service
	preview   *preview.Manager
	workflow  *workflow.Engine
	projects  *project.Registry
	agents    *agent.Registry
	router    *rux.Router
	build     buildinfo.Info
	startedAt time.Time

	// repoCache memoises GET /v1/projects/{key}/repos (the tree walk is slow).
	repoCache project.RepoCache
	// updater is the release checker (gofer-6x2n); nil = the update endpoints are 503.
	updater *updatecheck.Checker
	// One-click update (gofer-29gi): applyDir keeps downloads and the apply state,
	// managedUpgrade replaces a managed server (nil = plain serve), applyBusy guards
	// against a second apply. applyWaitCancel is the running wait-for-idle loop
	// (gofer-dzv3; nil when no apply is waiting): DELETE /v1/update/apply cancels it.
	applyMu         sync.Mutex
	applyDir        string
	managedUpgrade  ManagedUpgradeFunc
	applyBusy       bool
	applyWaitCancel context.CancelFunc

	// core is the config write transaction behind the WEB-04③ V1.1 routes (/v1/config
	// writes). Injected post-construction by SetConfigWriter so New's wide positional
	// signature and its many call sites stay untouched; nil (mcp/tests) makes those
	// routes answer 503. The type is the narrow ConfigWriter interface (G022), so this
	// entry layer never imports internal/core.
	core ConfigWriter

	// callers is the caller-administration seam behind the /v1/callers* routes (plan T6).
	// Injected post-construction by SetCallers, for the same reason as core; nil (mcp/tests)
	// makes those routes answer 503. The type is the narrow CallerAdmin interface (G022), so
	// this entry layer never imports internal/core.
	callers CallerAdmin

	// settings is the extension-settings service (prompts, thresholds, exclusion lists in
	// the database). Injected post-construction by SetSettings, for the same reason as
	// core; nil (mcp/tests) makes the /v1/settings routes answer 503.
	settings *settings.Service

	// token is the effective bearer token (already resolved from config/env/flag
	// by the caller). When empty, auth is only permitted if allowEmptyToken is
	// true; otherwise every /v1 request is rejected (defence in depth — the serve
	// command also refuses to start, see internal/commands/serve.go).
	token           string
	allowEmptyToken bool
	// snap is the immutable configuration projection of design §3「一致性」:
	// {cfg, callers, root administrators, config-derived grants} in ONE value, swapped by
	// a single atomic store, so a request never observes half of a config reload (the
	// replaced `cfg` + `callers` fields had exactly that window). Every reader takes one
	// snapshot per request through serverCfg / callerEntries / authzDerivation.
	snap atomic.Pointer[serverSnapshot]

	// dbGrant / dbGrantMu / grantCacheTTL are the database half of a caller's effective
	// permissions (design §2「有效权限」and §3「一致性」): the live grants of the subjects the
	// resolver reads, in one value swapped under the mutex. A write of this process drops it
	// (invalidateDBGrants) so the next request re-reads; another process's write is picked up
	// after grantCacheTTL (5s shipped, see defaultGrantCacheTTL; a test shrinks it). nil means
	// nothing was read yet, and a server with no store keeps only the config-derived grants.
	dbGrantMu     sync.Mutex
	dbGrant       *dbGrants
	grantCacheTTL time.Duration

	// liveConns is the long-connection table of design §6 (plan T2.3): every tunnel splice,
	// hosted forwarder, attach relay, SSE stream and browser push channel registers here so a
	// revoked or expired grant, a session that ended, or a configuration reload can re-judge and
	// drop it (authz_live_conn.go). The zero value is an empty table, so a server that never
	// opens a long connection pays nothing; connSweepEvery shrinks the periodic re-judgment for
	// a test (0 = defaultLiveConnSweepInterval).
	liveConns      liveConnRegistry
	connSweepEvery time.Duration

	// webEnabled mounts the embedded web console (static SPA) as the NotFound
	// fallback for GET requests. Resolved from serverCfg.IsWebEnabled() in New.
	webEnabled bool
	webDir     string
	// webPlaceholderOnce makes the「the console is only the placeholder page」WARN a
	// startup note printed once, however many times the router is rebuilt.
	webPlaceholderOnce sync.Once
	residentMessenger  interface {
		Status(runner string) string
		Snapshot(runner string) messenger.Snapshot
		ListAgents(ctx context.Context, runner, cwd string, command []string) (messenger.AgentList, error)
		Command() string
	}
	// msgr is the bridge the session relay and the runner messenger endpoints share
	// (nil when no job store is wired).
	msgr *sessionInjector
	// agentsCache memoizes the per-runner ListAgents answer (30s).
	agentsCache agentsCache

	// hub is the ws-worker hub; when non-nil the /v1/workers/connect WS route is
	// mounted (ws-worker). It is nil for callers that do not run the hub. Its type
	// is the narrow workerHub interface (not *wshub.Hub) so this entry layer keeps
	// no import of the hub package (D2/G022); serve passes the singleton.
	hub workerHub
	// reloader is the D2 seam for POST /v1/workers/{id}/reload (nil = not wired =>
	// 503). serve injects an adapter over the same hub.
	reloader workerReloader
	upgrader workerUpgrader
	// upgrades stages worker upgrade binaries and holds the latest upgrade record per
	// worker (nil = remote upgrade unavailable).
	upgrades *workerupgrade.Manager
	// relayNonces/ptyRelays are live-only WEB-03 PTY relay state. T4 only wires
	// them; T5/T7 mount handlers that consume the same instances.
	relayNonces *ptyrelay.NonceStore
	ptyRelays   *ptyrelay.Registry
	// attachTickets are short-lived one-time browser attach tickets. T6 issues
	// them via authenticated HTTP; T7 consumes them during the WS attach upgrade.
	attachTickets *AttachTicketStore
	// wsTickets are the one-time tickets of the browser push channel (POST /v1/ws-ticket
	// -> GET /v1/ws); a separate store instance, so an attach ticket can never open it.
	wsTickets *AttachTicketStore
	// live is the browser push hub behind /v1/ws; serve wires its sources via Live().
	live *pushhub.Hub

	// castRecorder is the WEB-03 P3 cast recording factory (nil = recording off,
	// the default). serve resolves it from storage.cast at startup and injects it
	// via SetCastRecorder; mcp/tests build httpapi.New directly and leave it nil so
	// recording is off with zero behaviour change (G023). The pty-connect handler
	// (T5) mints a per-session sink from it; the recording download gate (T6)
	// stream-decrypts encrypted casts through it.
	castRecorder *castrec.Recorder
	// ptyTranscriptMax is the pty text transcript tail cap (PTY-01 §四);
	// 0 = ptyrelay.DefaultTranscriptMaxBytes. Set by serve from pty.transcript_max_bytes.
	ptyTranscriptMax int

	// scheduleTriggerMu guards scheduleTriggerAt: the per-schedule last-webhook-trigger
	// times of the AUTO-02b rate limit. In-memory and per-process on purpose (see
	// allowScheduleTrigger) — a restart only ever costs one extra run.
	scheduleTriggerMu sync.Mutex
	scheduleTriggerAt map[string]time.Time

	// ptySessions persists pty relay session metadata (WEB-03 P3). It is the narrow
	// store seam the pty handlers write/read (D-P3, review 高1: the Server holds no
	// raw jobstore handle). nil-safe: nil means no persistence (mcp/tests) and the
	// handlers guard it.
	ptySessions PtySessionStore

	// runners is the configured runner set the C6/P4 GET /v1/runners endpoint
	// enumerates (name → type / base_url / worker_id). It is the top-level
	// config.Runners map (the Server otherwise only holds ServerConfig). nil/empty
	// => the endpoint reports only the implicit `local` runner.
	runners map[string]config.RunnerConfig
	// prober and workers feed the C6/P4 GET /v1/runners observability endpoint.
	// Both are nil-safe narrow interfaces (D2): a nil prober renders every
	// peer-http row `unknown`; a nil workers renders every worker row `unknown`.
	// serve injects the concrete adapters (peer-http probe cache + the hub); other
	// callers (most tests, mcp) pass nil.
	prober  runnerProber
	workers workerRegistry

	// health is the server self-check runner (nil = no checks wired, which every reader
	// treats as "anything is fine"). Set by serve through SetHealthChecks.
	health  healthChecker
	tunnels *tunnel.Registry

	// forwarders is the TUN-03 hub-side registry of online `gofer tun forward`
	// processes. Built in New (it needs no external dependency) so the routes are
	// always usable; its TTL is read through s.forwarderTTL, i.e. through the live
	// server config, so a hot edit of server.tunnel.forwarder_ttl_sec applies to the
	// next request. Tests replace it to shrink the TTL.
	forwarders *tunnel.ForwarderRegistry
	// hostedForwarders owns server-local listeners. It is injected after New so
	// serve can bind the callback to its own HTTP address without widening New.
	hostedForwarders *tunnel.HostedForwarderManager

	// tunnelPresets is the TUN-03 server-side preset store (the tunnel_presets
	// table). The narrow store seam (D2), injected post-construction by SetTunnelPresets
	// (serve passes the metadata store); nil (mcp, most tests) leaves the routes mounted
	// but answering 503, exactly like xfer/skills.
	tunnelPresets TunnelPresetStore

	// metrics is the E16 Prometheus instrumentation (nil = no /metrics endpoint,
	// no HTTP middleware). It is injected post-construction by SetMetrics (serve)
	// rather than via New so the existing positional constructor and its many call
	// sites stay untouched. metricsEnabled/metricsToken mirror serverCfg.Metrics
	// and gate the endpoint's mounting + optional Bearer check.
	metrics        *metrics.Metrics
	metricsEnabled bool
	metricsToken   string

	// audit is the asynchronous writer of admin_audit (admin_audit.go); created by New,
	// drained by CloseAudit.
	audit *auditRecorder
	// usage batches the last-used stamps of stored callers (caller_expiry.go); authClock is
	// the clock token expiry is judged by (nil = time.Now; a test pins it).
	usage     *callerUsage
	authClock func() time.Time

	// xfer is the XFER-01 transfer manager behind /v1/xfer*. Injected
	// post-construction by SetXfer (serve), like SetMetrics. The routes are
	// ALWAYS mounted (they answer 503 while it is nil), so this seam needs no
	// router rebuild; mcp/tests simply leave it nil.
	xfer *xfer.Manager

	// attachments is the workbench image-attachment store behind /v1/attachments*.
	// Injected by SetAttachments; the routes answer 503 while it is nil. attachmentAccess
	// optionally overrides the sent-attachment read rule (SetAttachmentThreadAccess).
	attachments      *attachment.Service
	attachmentAccess AttachmentThreadAccess

	// skills is the JOB-10 skill library behind /v1/skills*. Injected
	// post-construction by SetSkills (serve passes core's store). Exactly like xfer:
	// the routes are ALWAYS mounted and answer 503 while it is nil, so a server
	// without a library (mcp, most tests) keeps the identical router. The store owns
	// the name grammar, the import pipeline and the byte caps; this layer only
	// resolves params, gates the three writes on can_admin and encodes answers.
	skills *skill.Store

	// rules is the JOB-06① rule library behind /v1/rules*. Injected post-construction
	// by SetRules (serve passes core's store). Exactly like skills: the routes are
	// ALWAYS mounted and answer 503 while it is nil. The store owns the name grammar
	// and the file; this layer resolves params, gates the writes on can_admin and
	// encodes answers.
	rules *rule.Store

	// relay is the session-relay service (SESS-01) behind /v1/sessions/*. It only
	// needs the shared job store, so it is built in New and always mounted.
	relay *sessionrelay.Service
	// mail is the gofer 信箱 (internal/mail) behind /v1/mail*; built next to the relay (it
	// resolves topic: / path: addresses through it) and nil only for a store-less server.
	mail *mail.Service
	// guest is the guest chat's domain service (internal/guest) behind /g/* and /v1/guest-groups*;
	// nil without serve wiring (then both answer 404). guestCfg resolves the live `guest:` block.
	guest    *guest.Service
	guestCfg func() config.GuestSettings
	// triggers is the inbound trigger engine (P0: assembled and reachable in process, no
	// HTTP route yet).
	triggers *trigger.Engine
	// work is the work-item service (W1) behind /v1/work-items/*; built in New next to the
	// relay (it needs the same job store) and nil only for a store-less server.
	work *work.Service
	// steward is the W2b steward service (a resident ACP session that schedules and tidies
	// work items) behind /v1/steward*; built next to the work service, nil without a store.
	steward *steward.Service
	// workbench is WEB-11's conversation projection/dispatch owner. It is assembled
	// from the same jobs, metadata store and relay service; handlers only bind HTTP.
	workbench *workbench.Service
	// today is the N3 「今天」 decision-home aggregation (nil without a job store).
	today *today.Service
	// seatSvc is the seat roster service, built on first use (seat_handler.go).
	seatSvc seatHolder
	// teamSvc is the team service, built on first use (team_handler.go).
	teamSvc teamHolder
	// proto is the leader protocol engine, built on first use (team_protocol.go).
	proto protocolHolder
	// stageSvc is the stage flow service, built on first use (stage_handler.go).
	stageSvc stageHolder
	// afterStageDispatchSubmit is a test seam: called between a stage dispatch's job submit and
	// the write that links it to the flow, the window in which the flow can move on. nil in
	// production.
	afterStageDispatchSubmit func(workItemID string)
	// annotationSvc is the review annotation service, built on first use (annotation_handler.go).
	annotationSvc annotationHolder
	// waitNotices is the 「等我」 notice scanner, built on first use (waiting_notice.go).
	waitNotices waitNoticeHolder
	// waitingPush remembers the set the last 「等我」 scan judged, so the `waiting` push topic
	// is notified only when that set really changed (waiting_push.go).
	waitingPush waitingPushState
	// synthesis runs explicit daily memory syntheses (nil without a job store).
	synthesis *engine.Engine
	// overview is the dashboard statistics wall (GET /v1/stats/overview, cached).
	overview *overview.Service
	// push owns W2b browser subscriptions, encryption, dispatch and one-time
	// notification actions. Routes remain mounted when nil and return 503.
	push WebPushService
	// notifyDesktop / notifyPost are the two outbound seams behind POST /v1/notify/test
	// (gofer-x9mb): nil = the real platform popup / the validated signed webhook POST. A
	// handler test swaps them so no toast pops and no network call is made.
	notifyDesktop func(desktop.Notification) error
	notifyPost    func(ctx context.Context, kind, target, eventType string, body []byte, secretValue string, cfg config.NotificationConfig) error
	trackerStore  *jobstore.Store
	// enroll is the worker self-enrollment service (nil = feature not assembled).
	enroll *workerenroll.Service
	// trackerSyncCmd is the argv the TRK-05 sync job runs (nil = `gofer repo sync`).
	// A test points it at a helper so it never executes whatever gofer is on PATH
	// against a real server.
	trackerSyncCmd []string

	// limiters holds one token-bucket per caller for the E17 submit-rate limit
	// (design §7.3). Guarded by its OWN limMu (NOT s.mu, which lives in the job
	// service): the rate-limit path must not contend with job bookkeeping. The
	// limiter set is built lazily by limiterFor; its Limit/Burst are re-synced on
	// every request from the job service's CURRENT config (hot-reload真源), so this
	// map is pure per-caller state, never a copy of the throttle config itself.
	limiters map[string]*rate.Limiter
	limMu    sync.Mutex
}

// SetTrackerStore injects the server mirror store used by tracker sync routes.
func (s *Server) SetTrackerStore(store *jobstore.Store) {
	s.trackerStore = store
	if s.jobs != nil {
		s.jobs.SetIssueLinker(s)
	}
}

// SetWorkerEnrollment injects the worker self-enrollment service. The enrollment
// routes arrive with the CLI; this only hands the service to the server.
func (s *Server) SetWorkerEnrollment(svc *workerenroll.Service) { s.enroll = svc }

// SetMetrics injects the E16 Prometheus instrumentation and mounts the /metrics
// endpoint + the /v1 HTTP middleware (design §6.2). It MUST be called before the
// server starts serving (serve calls it right after New, before Run). enabled
// and token come from serverCfg.Metrics. Passing a nil m leaves metrics off.
//
// The router is rebuilt so the /metrics route + the metricsMiddleware on /v1 are
// registered (rux requires routes/middleware at build time). This is safe because
// SetMetrics runs single-threaded at assemble time, before any request is served.
func (s *Server) SetMetrics(m *metrics.Metrics, enabled bool, token string) {
	s.metrics = m
	s.metricsEnabled = enabled
	s.metricsToken = token
	s.router = s.buildRouter()
}

// SetPtyRelay injects the shared live-only PTY relay state for worker pty-connect
// and browser attach routes. It is a post-construction setter to avoid widening
// New's already-large positional constructor.
func (s *Server) SetPtyRelay(nonces *ptyrelay.NonceStore, relays *ptyrelay.Registry) {
	s.relayNonces = nonces
	s.ptyRelays = relays
	s.router = s.buildRouter()
}

// SetCastRecorder injects the WEB-03 P3 cast recording factory (nil = recording
// off, the zero-regression default). Like SetPtyRelay it is a post-construction
// setter so the wide positional New stays untouched; serve calls it at startup
// after resolving storage.cast and its encryption key. It mounts no routes, so —
// unlike SetMetrics/SetPtyRelay — it does NOT rebuild the router.
func (s *Server) SetCastRecorder(rec *castrec.Recorder) { s.castRecorder = rec }

// SetPtyTranscriptMaxBytes sets the pty text transcript's tail cap (PTY-01 §四,
// config key pty.transcript_max_bytes). serve injects ptyrelay.DefaultTranscript…
// resolved value at startup; hub-less callers (mcp/tests) leave it unset and get
// the default. <= 0 restores the default.
func (s *Server) SetPtyTranscriptMaxBytes(n int64) {
	if n > 0 {
		s.ptyTranscriptMax = int(n)
	}
}

func (s *Server) ptyTranscriptMaxBytes() int {
	if s == nil || s.ptyTranscriptMax <= 0 {
		return ptyrelay.DefaultTranscriptMaxBytes
	}
	return s.ptyTranscriptMax
}

// SetPtySessionStore injects the pty-session persistence seam (WEB-03 P3). serve
// passes the *jobstore.Store (which satisfies PtySessionStore); a nil store leaves
// pty session persistence off (mcp/tests). It mounts no routes → no router rebuild.
func (s *Server) SetPtySessionStore(store PtySessionStore) { s.ptySessions = store }

// SetConfigWriter injects the config write transaction (WEB-04③ V1.1) behind the
// /v1/config write routes. serve passes the *core.Core singleton (which satisfies the
// narrow interface); a nil writer leaves the routes mounted and answering 503, so —
// like SetXfer — it mounts nothing and needs no router rebuild.
func (s *Server) SetConfigWriter(cw ConfigWriter) { s.core = cw }

// SetCallers injects the caller-administration seam (plan T6): the same Core the config write
// surface uses, whose caller methods write the auth_callers rows and publish the merged
// snapshot without touching the configuration file.
func (s *Server) SetCallers(admin CallerAdmin) { s.callers = admin }

// SetSettings wires the extension-settings service (serve builds it over the job store).
// Without it the /v1/settings routes answer 503; the service is exposed through the same
// field to the later consumers (work-item drafting, summarizer and steward prompts), which
// serve hands out through Settings().
func (s *Server) SetSettings(svc *settings.Service) { s.settings = svc }

// Settings returns the extension-settings service, or nil when none is wired.
func (s *Server) Settings() *settings.Service { return s.settings }

// SetServerConfig swaps the live server policy used by auth and worker metadata
// handlers after a successful core reload. The router itself is unchanged; the whole
// immutable projection (caller tokens, server policy, root administrators, config-derived
// grants) is replaced by ONE atomic store, so a request never reads a half-swapped
// config (design §3「一致性」).
func (s *Server) SetServerConfig(cfg *config.ServerConfig) {
	if cfg == nil {
		return
	}
	s.snap.Store(newServerSnapshot(cfg, buildCallers(cfg, s.token), s.token != ""))
	// A reload can remove a caller — the `caller:<id>` grants that named it become orphans
	// (design §2) — and it always changes the config-derived floor, so the database half is
	// dropped as well and re-read on the next request.
	s.orphanUnknownCallerGrants()
	s.invalidateDBGrants()
	// The configuration also decides the long connections of design §6: a caller that is gone, a
	// changed token, a root that stopped being one, a capability bit that was removed — each of
	// them is a trigger to judge again, and a connection that still holds its permissions stays
	// (the config-derived grants have no stable id, so the whole caller is re-resolved).
	s.recheckLiveConns("configuration reloaded")
}

// serverSnapshot is the immutable configuration projection (design §3「一致性」): the
// server config, the caller set resolved from it, the root administrators, and the
// config-derived grants of the permission design. One value, one atomic store.
//
// The root set and the derived grants are what T1.4's route resolver reads: the root
// administrator holds every permission, every other user caller starts from the derived
// grants and gains database / session grants on top (design §2「有效权限」).
type serverSnapshot struct {
	cfg     *config.ServerConfig
	callers []callerEntry
	authz   *authz.Derivation
	// disabledCallers counts the configured callers that are switched off (a stored
	// caller an operator disabled). They authenticate nothing, so they are absent from
	// callers — but they are NOT evidence that this deployment runs without tokens: a
	// deployment whose only callers are disabled must answer 401, not fall back to the
	// anonymous caller (see callerSetEmpty).
	disabledCallers int
	// disabledCallerIDs are those callers by id, so a permission resolution can refuse
	// one without walking the caller list on every request.
	disabledCallerIDs map[string]bool
}

// newServerSnapshot projects a configuration and its resolved caller set into the
// immutable snapshot, and emits the operator-facing hints of design §3.
func newServerSnapshot(cfg *config.ServerConfig, callers []callerEntry, legacyToken bool) *serverSnapshot {
	derived := authz.Derive(cfg, legacyToken)
	logSnapshotHints(slog.Default(), derived)
	disabled, disabledIDs := countDisabledCallers(cfg)
	return &serverSnapshot{
		cfg: cfg, callers: callers, authz: derived,
		disabledCallers: disabled, disabledCallerIDs: disabledIDs,
	}
}

// countDisabledCallers reports how many configured callers are disabled, and which.
func countDisabledCallers(cfg *config.ServerConfig) (int, map[string]bool) {
	if cfg == nil {
		return 0, nil
	}
	var ids map[string]bool
	n := 0
	for _, cc := range cfg.Callers {
		if !cc.Disabled || cc.ID == "" {
			continue
		}
		n++
		if ids == nil {
			ids = make(map[string]bool, 1)
		}
		ids[cc.ID] = true
	}
	return n, ids
}

// logSnapshotHints writes the two hints of design §3「配置推出」 to log: a deployment
// without a root administrator (permissions can only be read there, nobody can manage
// grants), and a configuration that still uses the deprecated capability bits /
// governance switches of the old style (G032). It takes its logger as an argument so a
// test can capture the hints without touching the global logger.
func logSnapshotHints(log *slog.Logger, derived *authz.Derivation) {
	if len(derived.Roots()) == 0 {
		log.Warn("httpapi: this deployment has no root administrator, so permission grants cannot be managed",
			"hint", "give a caller `can_admin: true`, or keep the single server token")
	}
	for _, dep := range derived.Deprecations() {
		log.Warn("httpapi: this config key no longer takes effect: it was converted into database grants "+
			"at the first upgrade start and can be deleted (manage permissions on the web)",
			"key", dep.Key, "caller", dep.Caller, "remove_in", authz.DeprecatedRemoveIn)
	}
}

// serverCfg returns the live server configuration, or nil when the server has no
// snapshot at all (mcp / a bare test Server). It keeps the nil contract the old `cfg`
// field had for the not-yet-migrated readers.
func (s *Server) serverCfg() *config.ServerConfig {
	if snap := s.snap.Load(); snap != nil {
		return snap.cfg
	}
	return nil
}

// callerEntries returns the resolved auth caller set of the live snapshot (empty when
// there is none): the legacy token as caller id "default" plus every config.Callers
// entry with a non-empty token. authMiddleware constant-time compares the presented
// bearer against each.
func (s *Server) callerEntries() []callerEntry {
	if snap := s.snap.Load(); snap != nil {
		return snap.callers
	}
	return nil
}

// callerSetEmpty reports whether this deployment has NO caller at all — the state that
// decides whether an empty bearer may pass as the anonymous caller. A caller that is
// merely DISABLED still counts as a caller: the operator configured identities, it just
// switched them off, so the deployment must keep answering 401 instead of silently
// falling back to the anonymous caller (which allow_empty_token would otherwise admit).
func (s *Server) callerSetEmpty() bool {
	snap := s.snap.Load()
	if snap == nil {
		return true
	}
	return len(snap.callers) == 0 && snap.disabledCallers == 0
}

// callerDisabled reports whether callerID names a caller that is switched off.
func (s *Server) callerDisabled(callerID string) bool {
	snap := s.snap.Load()
	return snap != nil && snap.disabledCallerIDs[callerID]
}

// authzDerivation returns the config-derived grants and root administrators of the live
// snapshot (design §3), or nil when the server has no snapshot.
func (s *Server) authzDerivation() *authz.Derivation {
	if snap := s.snap.Load(); snap != nil {
		return snap.authz
	}
	return nil
}

// rootAdmin reports whether callerID is a root administrator of the live snapshot: it
// holds every permission, whatever the governance switches say.
func (s *Server) rootAdmin(callerID string) bool {
	d := s.authzDerivation()
	return d != nil && d.IsRoot(callerID)
}

// SetRunners refreshes the runner definitions rendered by GET /v1/runners.
// The serve hook calls this after Core has rebuilt dynamic worker runners;
// startup-only runner types remain in the concrete Core registry and are reported
// as restart-required by the reload result.
func (s *Server) SetRunners(runners map[string]config.RunnerConfig) {
	s.runners = runners
}

// SetMail replaces the mailbox with the one core assembled, so the routes, the delivery paths
// and the sender limits all work on exactly one mail.Service. New builds a default one so a
// server constructed without serve (tests, mcp) still has a mailbox.
func (s *Server) SetMail(m *mail.Service) {
	if m != nil {
		s.mail = m
		m.SetLeaderTurns(lazyProtocol{s})
	}
}

// SetGuest wires the guest chat: the domain service core built and the live `guest:` settings
// (read on every request, so a reload takes effect at once). The server installs its own owner
// judgement on the service (guestOwners: the owner is still a valid caller holding guest.manage
// and the bound session is still theirs); until this runs the service refuses everything and the
// guest routes answer 404.
func (s *Server) SetGuest(svc *guest.Service, settings func() config.GuestSettings) {
	s.guest, s.guestCfg = svc, settings
	if svc != nil {
		svc.SetOwners(guestOwners{s})
	}
}

// SetTriggerEngine installs the inbound trigger engine serve assembled.
func (s *Server) SetTriggerEngine(e *trigger.Engine) { s.triggers = e }

// TriggerEngine returns the inbound trigger engine (nil when none was installed).
func (s *Server) TriggerEngine() *trigger.Engine { return s.triggers }

// CallerHasPermission reports whether the user-class caller currently holds perm in the
// live effective-permission model (config-derived grants plus database grants). The
// trigger owner admission asks it on every invocation.
func (s *Server) CallerHasPermission(callerID, perm string) bool {
	return s.effective(callerID, "").Has(perm)
}

// Mail returns the mailbox the routes use (nil without a job store).
func (s *Server) Mail() *mail.Service { return s.mail }

// Relay returns the session relay the server delivers through (the mailbox deliverer wakes
// idle sessions and runs `suga send` over the same transports); nil without a job store.
func (s *Server) Relay() *sessionrelay.Service { return s.relay }

// SetXfer injects the XFER-01 transfer manager (serve passes core's). Unlike
// SetMetrics it needs no router rebuild: the /v1/xfer routes are always mounted
// and answer 503 while no manager is wired, so a server without transfers (mcp,
// most tests) keeps the identical router.
func (s *Server) SetXfer(m *xfer.Manager) {
	s.xfer = m
	s.wireWorkbenchAttachments()
}

// SetSkills injects the JOB-10 skill library (serve passes core's store for
// <config-dir>/skills). Like SetXfer it needs no router rebuild: the /v1/skills
// routes are always mounted and answer 503 while no library is wired, so a server
// without one (mcp, most tests) keeps the identical router.
func (s *Server) SetSkills(st *skill.Store) { s.skills = st }

// SetRules injects the JOB-06① rule library (serve passes core's store for
// <config-dir>/rules). Same contract as SetSkills: the /v1/rules routes are always
// mounted and answer 503 while it is nil.
func (s *Server) SetRules(st *rule.Store) { s.rules = st }

// SetSessionRelayPolicy injects the effective session-relay auto-arm policy
// (SESS-01 R2 + SUP-01 D): the keyboard idle threshold and the last-human-input
// fallback threshold, the supervision gate and its look-back window, all in
// seconds (see config.SessionConfig; 0 disables that criterion). serve calls it
// with the whole config's effective values — the `session:` block — while a Server
// built from a bare ServerConfig keeps New's shipped default. No-op without a relay
// service (a server with no job store).
func (s *Server) SetSessionRelayPolicy(idleSec, turnSec int, skipWhenSupervising bool, supervisingWindowSec int) {
	if s.relay == nil {
		return
	}
	s.relay.AutoArmIdleSec = idleSec
	s.relay.AutoArmTurnSec = turnSec
	s.relay.SkipWhenSupervising = skipWhenSupervising
	s.relay.SupervisingWindowSec = supervisingWindowSec
}

// SetSessionWaitBudgets injects the Stop-wait budgets (N1 §C): seconds a hook may
// block for a reply under an explicit `on` switch and under an auto-armed wait
// (0 = no server cap). Hot-reloaded with the rest of the `session:` block.
func (s *Server) SetSessionWaitBudgets(onSec, autoSec int) {
	if s.relay == nil {
		return
	}
	s.relay.SetWaitBudgets(onSec, autoSec)
}

// SetSessionInjectCommands injects the tmux-injection whitelist (SESS-01 §9.1 A,
// session.inject_commands): the CLI commands a reply may be typed into. Empty
// keeps the relay's built-in list. Like SetSessionRelayPolicy it is a no-op
// without a relay service.
func (s *Server) SetSessionInjectCommands(commands []string) {
	if s.relay == nil {
		return
	}
	s.relay.SetInjectCommands(commands)
}

// SetSessionStopJobWait injects session.stop_job_wait (gofer-rhux): what a Stop hook
// does about the session's watched jobs (away / always / never, see
// config.SessionConfig). The hook decides locally — it is the one holding the
// keyboard — so the server only carries the value on every session response, which is
// what lets a hook with no config file of its own (a container) obey the operator. No-op
// without a relay service.
func (s *Server) SetSessionStopJobWait(mode string) {
	if s.relay == nil {
		return
	}
	s.relay.StopJobWait = mode
}

// SetSessionTakeoverAliveSec injects session.takeover_alive_sec (the heartbeat window
// inside which a web takeover is refused as `session_alive`; <= 0 = guard off).
func (s *Server) SetSessionTakeoverAliveSec(sec int) {
	if s.relay == nil {
		return
	}
	s.relay.SetTakeoverAliveSec(sec)
}

// agentInjectGuard answers the input-area recognition rules of an agent (design
// 2026-10-22 D4): the agent's `inject_guard` block when it has one, else the built-in
// rules of a known agent. A LIST the config leaves empty keeps its built-in (a config
// that only teaches gofer a new `selecting` dialog must not lose the `empty` rule and
// turn `auto` into `hold`).
func (s *Server) agentInjectGuard(agentKey string) sessionrelay.InjectGuardRules {
	builtin := sessionrelay.DefaultInjectGuard(agentKey)
	if s.agents == nil {
		return builtin
	}
	ac, ok := s.agents.Get(agentKey)
	if !ok || ac.InjectGuard == nil {
		return builtin
	}
	cfg := ac.InjectGuard
	out := sessionrelay.InjectGuardRules{
		Empty:     sessionrelay.CompileInjectGuard(cfg.Empty),
		HasInput:  sessionrelay.CompileInjectGuard(cfg.HasInput),
		Selecting: sessionrelay.CompileInjectGuard(cfg.Selecting),
	}
	if len(out.Empty) == 0 {
		out.Empty = builtin.Empty
	}
	if len(out.HasInput) == 0 {
		out.HasInput = builtin.HasInput
	}
	if len(out.Selecting) == 0 {
		out.Selecting = builtin.Selecting
	}
	return out
}

// deliverPlan renders an agent's deliver_command for one web message (relay path C):
// the argv is appended to the agent's `command` (like session_resume) unless its first
// element is an absolute path, and the text rides argv ({{text}}) or stdin
// (deliver_stdin). An agent without one yields an empty plan.
func (s *Server) deliverPlan(agentKey, sessionID, text string) sessionrelay.CommandPlan {
	if s.agents == nil {
		return sessionrelay.CommandPlan{}
	}
	ac, ok := s.agents.Get(agentKey)
	if !ok || ac.Type != agent.TypeCLIAgent || len(ac.DeliverCommand) == 0 {
		return sessionrelay.CommandPlan{}
	}
	argv := agent.Render(ac.DeliverCommand, agent.Vars{SessionID: sessionID, Text: text})
	if !filepath.IsAbs(ac.DeliverCommand[0]) {
		argv = append(append([]string{ac.Command}, agent.GlobalArgs(ac)...), argv...)
	}
	plan := sessionrelay.CommandPlan{Argv: argv, ImageArgs: append([]string(nil), ac.DeliverImageArgs...)}
	if ac.DeliverOfflineMatch != "" {
		// An invalid pattern is rejected at config load; ignoring it here only matters
		// for a snapshot that bypassed validation.
		if re, err := regexp.Compile(ac.DeliverOfflineMatch); err == nil {
			plan.OfflineMatch = re
		}
	}
	if ac.DeliverStdin {
		plan.Stdin = text
	}
	return plan
}

// New builds a Server: it resolves the effective token, wires the rux router
// (routes + auth middleware) and returns it ready to Run or hand to httptest.
//
// token is the already-resolved effective token (serve resolves config.token /
// token_env / --token before calling New). allowEmptyToken mirrors the
// config/flag of the same name.
//
// runners is the configured runner set for the C6/P4 GET /v1/runners endpoint
// (nil/empty => only the implicit local row). prober and workers are the C6/P4
// observability sources (both nil-safe: a nil renders the corresponding runner
// rows `unknown`). serve injects them (config.Runners + the peer-http probe cache
// + a hub adapter); other callers pass nil.
//
// NOTE (D3, deferred): New is now a wide positional constructor. The plan flags a
// future functional-option / Deps-struct refactor as optional cleanup; it is
// intentionally NOT done here to keep the change backward-compatible and focused.
func New(serverCfg *config.ServerConfig, token string, allowEmptyToken bool, jobs *job.Service, wf *workflow.Engine, projects *project.Registry, agents *agent.Registry, hub workerHub, runners map[string]config.RunnerConfig, prober runnerProber, workers workerRegistry) *Server {
	s := &Server{
		jobs:            jobs,
		workflow:        wf,
		projects:        projects,
		agents:          agents,
		token:           token,
		allowEmptyToken: allowEmptyToken,
		webEnabled:      serverCfg.IsWebEnabled(),
		webDir:          serverCfg.WebDir,
		hub:             hub,
		runners:         runners,
		prober:          prober,
		workers:         workers,
		tunnels:         tunnel.NewRegistry(),
		limiters:        map[string]*rate.Limiter{},
		attachTickets:   NewAttachTicketStore(),
		wsTickets:       NewAttachTicketStore(),
		startedAt:       time.UnixMilli(nowMillis()),
	}
	if jobs != nil && jobs.Meta() != nil {
		s.preview = preview.New(jobs.Meta(), serverCfg.Preview)
		jobs.OnTerminal(func(r job.JobResult) { s.preview.CloseJob(r.ID) })
		if ph, ok := hub.(preview.WorkerHub); ok {
			s.preview.AttachWorkers(ph)
		}
	}
	s.snap.Store(newServerSnapshot(serverCfg, buildCallers(serverCfg, token), token != ""))
	// 权限设计第一批 (plan T1.4) + 第二批 T2.1: the database half of the effective permissions
	// is read through a versioned cache now (dbGrantsNow); warm it here so a broken reader is
	// logged at startup rather than on the first request, and mark the grants of callers this
	// configuration does not declare as orphans (design §2「孤儿授权」).
	//
	// A read failure is not fatal: nothing is enforced from it beyond the resolver, so it is
	// logged and the config-derived grants stand alone (fail closed — a hiccup must not widen
	// anybody's authority).
	s.dbGrant = s.loadDBGrants()
	s.orphanUnknownCallerGrants()
	// TUN-03: the forwarder registry resolves its TTL through the live server config on
	// every read/write, so a hot edit of server.tunnel.forwarder_ttl_sec applies to the
	// next request without rebuilding anything.
	s.forwarders = tunnel.NewForwarderRegistry(s.forwarderTTL)
	// TUN-05 + plan T1.5f: the hosted forwarders dial IN PROCESS (design §6「托管转发改为进程内
	// 拨号，不再借 server 自己的 token 走 tunnelConnect」) — the server opens the tunnel itself,
	// judged and registered as the forwarder's STARTER, instead of calling its own HTTP tunnel
	// endpoint with its own bearer token. SetHostedForwarderDial replaces the dial (tests inject a
	// fake); serve injects nothing.
	s.hostedForwarders = tunnel.NewHostedForwarderManager(context.Background(), s.forwarders, s.dialHostedTunnel)
	if jobs != nil && jobs.Meta() != nil {
		s.relay = sessionrelay.NewService(jobs.Meta())
		// The language of every text gofer writes INTO a session: the session's project
		// language, else the server's (design 2026-10-27-i18n-design.md §3).
		s.relay.SetLanguageFor(s.textLanguage)
		// A resident ACP session takes the stage-flow line in front of every turn (job cannot import stage).
		jobs.SetStageNotes(s.stages())
		// A session on a team's leader seat takes the leader protocol block too (job cannot import team).
		jobs.SetTeamNotes(lazyProtocol{s})
		// A plan decision a person answers tells the plan's supervisor session (gofer-rge0),
		// through the relay's session messenger (job cannot import sessionrelay).
		jobs.SetDecisionAnsweredSender(decisionAnsweredNotifier{relay: s.relay})
		// A schedule that targets a seat hands its text to the seat service (job cannot import seat).
		if d := jobs.ScheduleDispatcher(); d != nil {
			d.SetSeatDeliverer(seatScheduleDeliverer{s})
		}
		s.mail = mail.NewService(jobs.Meta(), s.relay)
		// Whether a job: address can take a letter is the job service's judgement (gofer-0n6r).
		s.mail.SetSessionJobCheck(mail.SessionJobLookup(jobs.Get))
		s.mail.SetLeaderTurns(lazyProtocol{s})
		// A member job that fails tells the team leader (team rule member_failed); s.mail is read
		// at call time because serve may replace the mailbox (SetMail).
		jobs.OnTerminal(func(r job.JobResult) {
			if m := s.mail; m != nil {
				if err := m.NoteJobEnded(r.ID, r.Status); err != nil {
					slog.Warn("team member failure notice failed", "job_id", r.ID, "err", err)
				}
			}
		})
		// The delivery jobs gofer runs on a caller's behalf (path A / B / C, the messenger) must
		// carry the ceiling owner of that caller, never the display label of the message; a
		// delivery that cannot name one is refused while this deployment restricts any caller
		// (sessionrelay/ceiling_origin.go).
		s.relay.SetRestrictedCallers(func() bool { return len(s.serverCfg().CeilingCallers()) > 0 })
		s.relay.SetDeliverPlanner(s.deliverPlan)
		s.relay.SetAgentInjectLookup(func(key string) []string {
			if s.agents == nil {
				return nil
			}
			if ac, ok := s.agents.Get(key); ok {
				return ac.InjectProcess
			}
			return nil
		})
		s.relay.SetAgentInjectGuard(s.agentInjectGuard)
		// Session-relay auto-arm thresholds. A Server built from a bare ServerConfig
		// has no `session:` block in hand, so it takes the shipped idle default;
		// serve, which holds the whole config, overrides both thresholds through
		// SetSessionRelayPolicy (R2).
		s.relay.AutoArmIdleSec = config.DefaultSessionAutoRelayIdleSec
		// The supervision gate (SUP-01 D) has no ServerConfig-visible key — the
		// `session:` block lives on the whole config — so a bare-ServerConfig
		// server takes the documented defaults (skip ON, 2h window) and serve
		// overrides both through SetSessionRelayPolicy.
		s.relay.SkipWhenSupervising = true
		s.relay.SupervisingWindowSec = config.DefaultSessionSupervisingWindowSec
		s.relay.SetWaitBudgets(config.DefaultSessionRelayOnWaitSec, config.DefaultSessionRelayAutoWaitSec)
		// job.Service is the outbound notifier (webhook queue + IM adapters).
		s.relay.SetNotifier(jobs)
		// job.Service also runs path A's internal injection jobs (§9.1 A) and path
		// B's interactive takeover jobs (§9.1 B): one adapter, because both are
		// "submit an internal job on the session's own runner".
		s.relay.SetInjector(sessionInjector{jobs: jobs, projects: projects, agents: agents})
		s.relay.SetTakeoverer(sessionInjector{jobs: jobs, projects: projects, agents: agents, workerProjectDir: s.workerProjectDir})
		messaging := serverCfg.EffectiveSessionMessaging()
		s.relay.ConfigureMessaging(*messaging.Enabled, messaging.MessengerCommand,
			time.Duration(messaging.MessengerTimeoutSec)*time.Second,
			time.Duration(messaging.MessengerIdleSec)*time.Second)
		resident := messenger.New(messaging.MessengerCommand, time.Duration(messaging.MessengerIdleSec)*time.Second)
		// gofer-li3t: bound the resident process's context — the next message after
		// messenger_max_messages / messenger_max_age_sec starts a fresh one.
		resident.SetRotation(messaging.MaxMessages(), messaging.MaxAge())
		resident.SetLanguage(func() i18n.Lang { return s.textLanguage("") })
		// gofer-6er0 fallback: a session that answers a web message with SendMessage
		// reaches this resident messenger; its verbatim text becomes the session's
		// reply unless the session's own hook already reported it (deduped).
		relay := s.relay
		resident.SetReplyHandler(func(runner string, r messenger.PeerReply) {
			if _, _, err := relay.RecordMessengerReply(runner, r.Name, r.From, r.Body); err != nil {
				slog.Info("messenger reply not attached to a session", "runner", runner, "peer", r.Name, "err", err)
			}
		})
		s.residentMessenger = resident
		bridge := sessionInjector{
			jobs: jobs, projects: projects, agents: agents, resident: resident,
			messengerTimeout: time.Duration(messaging.MessengerTimeoutSec) * time.Second,
			messengerIdle:    time.Duration(messaging.MessengerIdleSec) * time.Second,
		}
		s.msgr = &bridge
		s.relay.SetMessenger(bridge)
		// gofer-qzv5: a delivery that outlives the synchronous wait window is settled
		// later — the probe answers what the job behind a 「送达中」 message is doing now.
		s.relay.SetInjectProbe(bridge)
		// SUP-02 R1: a terminal path-B takeover job hands its session back. The relay
		// service and the job service are siblings, so the ASSEMBLY wires the two: the
		// job's terminal hook is filtered by the takeover tag (the cheap, positive
		// signal that this job could hold a session) and the release itself is a no-op
		// for every other job. Best-effort by design — a failed release is a session a
		// human can still free with `session release-takeover`, never a job failure.
		jobs.OnTerminal(func(r job.JobResult) {
			if !hasTag(r.Tags, sessionrelay.TagRelayTakeover) {
				return
			}
			if _, err := s.relay.ReleaseTakeoverForJob(context.Background(), r.ID); err != nil {
				slog.Warn("release session takeover on job end", "job_id", r.ID, "err", err)
			}
		})
		// gofer-qzv5: a delivery / injection job that outlived the wait window reports its
		// outcome here, so the outbox record moves off 「送达中」 the moment the text either
		// landed or failed. The relay holds the job→session link, so the hook only names
		// the job; a job nobody is waiting on is a no-op. Best-effort by design: the outbox
		// read path runs the same reconcile, so a missed event heals on the next look.
		jobs.OnTerminal(func(r job.JobResult) {
			if !hasTag(r.Tags, sessionrelay.TagRelayDeliver) && !hasTag(r.Tags, sessionrelay.TagRelayInject) &&
				!hasTag(r.Tags, job.MessengerJobTag) { // gofer-kx53: the one-shot messenger
				return
			}
			reconciled, err := s.relay.ReconcileDeliveryJob(r.ID)
			if err != nil {
				slog.Warn("session delivery write-back failed", "job_id", r.ID, "reconciled", reconciled, "err", err)
			}
		})
		// gofer-3db4: a job submitted with `--notify` / `notify` tells the session that
		// sent it through the session messenger, so the sender hears about the outcome
		// even while it is thinking, instead of only when its own Stop hook fires or a
		// later hook catches up. Same sibling-service wiring as above; the switch and the
		// target ride the job itself, and the notice is dispatched off the job's own
		// goroutine (OnJobEnded), so it can never delay a job's ending.
		jobs.OnJobEnded(func(r job.JobResult) {
			target := jobNotifyTarget(r)
			if target == "" {
				return
			}
			notice := sessionrelay.JobEndedNotice{
				TargetSession: target, JobID: r.ID, Title: r.Title, Status: r.Status,
				ExitCode: r.ExitCode, WrapUp: r.WrapUp, Duration: jobNotifyDuration(r),
				// 执行机：会话收到通知时要知道这个 job 在哪台机器上跑的（gofer-okz3 ④）。
				Runner:          config.RunnerDisplayName(r.Runner),
				FollowUpPending: jobs.PendingFollowUpCount(r.ID),
			}
			if err := s.relay.NotifyJobEnded(context.Background(), notice); err != nil {
				slog.Warn("job end notification failed", "job_id", r.ID, "session_id", target, "err", err)
			}
		})
		s.workbench = workbench.NewService(jobs.Meta(), jobs, s.relay)
		s.wireWorkbenchAttachments()
		// W1: work items sit on the same store; the relay tells the service when a human
		// typed a first prompt, job.Service sends its reminders / digest.
		s.work = work.New(jobs.Meta())
		s.work.SetLanguageFor(s.textLanguage)
		// The store writes work-item journal lines in the item's project language: the same
		// live resolution (a config reload applies to the next line).
		jobs.Meta().SetLanguageFor(s.textLanguage)
		s.work.SetNotifier(jobs)
		s.work.SetJobProbe(workJobProbe{jobs: jobs})
		s.work.SetMessenger(workMessenger{relay: s.relay})
		s.work.SetSessionSayer(jobs)
		s.work.SetOneShot(workOneShot{jobs: jobs, agents: agents, projects: projects})
		s.work.SetTranscriptSource(workTranscripts{s: s})
		s.relay.SetWorkHook(s.work)
		// A terminal that comes back (a resumed CLI registers, a silent session beats again) sends its
		// queued seat schedule texts immediately instead of at the next sweep; the relay only reports
		// the transition, the assembly knows about seats (G021–G024).
		s.relay.SetOnSessionLive(s.flushSeatOnSessionLive)
		s.steward = steward.New(jobs.Meta(), s.work, stewardHost{jobs: jobs, agents: agents, lang: func() i18n.Lang { return s.textLanguage("") }})
		s.work.SetDueHook(s.steward.NoteDue)
		s.overview = overview.New(jobs.Meta())
		s.today = today.New(today.Deps{
			Store: jobs.Meta(), Work: s.work, Steward: s.steward,
			Runners: s.todayRunners, Version: func() string { return s.build.DisplayVersion() },
			Language:   func() i18n.Lang { return s.textLanguage("") },
			Supervisor: s.relay,
		})
		s.synthesis = engine.New(engine.Deps{
			Store: jobs.Meta(), Doctor: s.today, OneShot: engine.JobOneShot{Jobs: jobs, Agents: agents},
			Config: func() *config.Config { return s.projects.Config() },
		})
		// N3 T4: a review also advises on the 「今天」 cards that have no advice yet.
		s.steward.SetTodayUnadvised(s.today.UnadvisedKeys)
		s.wireWorkJobOutcomes(jobs) // WORK-06: linked job outcomes on the work journal
		// An issue written closed in the tracker mirror (repo sync / a person on the server) lets
		// the items that link it settle at once, instead of at the next sweep.
		jobs.Meta().SetTrackerIssueClosedHook(s.work.AutoCloseOnIssueClosed)
	}
	s.live = s.newPushHub()
	s.audit = s.newAdminAuditRecorder()
	s.usage = s.newCallerUsage()
	s.router = s.buildRouter()
	return s
}

// SetHostedForwarderDial replaces the hosted forwarders' dial. New already wires the
// production one — the server dials its own process (s.dialHostedTunnel, plan T1.5f/design §6),
// which needs no listen address and no token — so this is the seam for tests that want an
// in-process fake or a dial that always fails.
func (s *Server) SetHostedForwarderDial(dial tunnel.HostedDial) {
	s.hostedForwarders = tunnel.NewHostedForwarderManager(context.Background(), s.forwarders, dial)
}

func (s *Server) HostedForwarders() *tunnel.HostedForwarderManager { return s.hostedForwarders }

func (s *Server) StopHostedForwarders() {
	if s.hostedForwarders != nil {
		s.hostedForwarders.StopAll()
	}
	// Nothing is running any more, so their long-connection registrations go too (a shutdown
	// must not leave a table that keeps re-judging listeners that are gone).
	s.forgetHostedLiveConns()
}

// StartHostedAutostart restores only stored presets explicitly marked autostart.
// Forwarder listeners bind immediately; worker dialing remains lazy inside the
// Forwarder, so a worker reconnect race cannot prevent server startup.
func (s *Server) StartHostedAutostart() {
	if s.hostedForwarders == nil || s.tunnelPresets == nil {
		return
	}
	recs, err := s.tunnelPresets.ListTunnelPresets()
	if err != nil {
		slog.Warn("tunnel.hosted_autostart_list_failed", "event", "tunnel.hosted_autostart_list_failed", "error", err)
		return
	}
	for _, rec := range recs {
		if !rec.Autostart {
			continue
		}
		specs, err := tunnelPresetSpecs(rec)
		if err != nil {
			slog.Warn("tunnel.hosted_autostart_failed", "event", "tunnel.hosted_autostart_failed", "preset", rec.Name, "error", err)
			continue
		}
		// The starter is the preset's updated_by, recorded exactly as written: when it is
		// not a live caller, no caller id equals it, so the stop rule's ownership
		// comparison sends the forwarder down its tunnel.manage.others branch, which only
		// a root administrator holds.
		starter := rec.UpdatedBy
		if _, err := s.hostedForwarders.Start(rec.Name, starter, rec.Worker, specs); err != nil {
			slog.Warn("tunnel.hosted_autostart_failed", "event", "tunnel.hosted_autostart_failed", "preset", rec.Name, "error", err)
			continue
		}
		// Design §6: an autostart forwarder is registered like any other, with the starter's
		// permissions and NO token — a legacy starter is 按根管理员处理 (the T1.5f rule), and a
		// live one is re-judged by 「autostart 预设只认启动者的调用方级授权」 exactly like a
		// forwarder started from the route.
		s.trackHostedForwarder(rec.Name, liveConnSpec{caller: starter})
	}
}

// hasTag reports whether a job carries a tag — the terminal hook's filter below.
// Tags are a small free-form list, so a linear scan IS the whole implementation.
func hasTag(tags []string, tag string) bool {
	for _, t := range tags {
		if t == tag {
			return true
		}
	}
	return false
}

// SetBuildInfo injects linker build metadata for runtime status endpoints.
func (s *Server) SetBuildInfo(info buildinfo.Info) {
	s.build = info
}

// SetWebPush injects W2b after server construction. All routes are registered
// unconditionally, so no router rebuild is necessary.
func (s *Server) SetWebPush(service WebPushService) { s.push = service }

// MayAnswerInteraction reports whether the user-class caller callerID may answer an
// interaction right now (`interaction.answer`, design §1). It is the caller-id form of s.can
// for the one decision path that has no request to hang an identity on: a browser
// notification's action buttons, which internal/webpush mints and redeems asynchronously
// (design §6「动作按钮在签发和兑现时都检查」).
//
// It reads the LIVE configuration snapshot (authzDerivation) and the live database grants, so
// a revoke or a config reload applies to the next button; the empty caller id of an
// allow_empty_token deployment resolves like any other caller id (the anonymous caller is
// 「default」 throughout webpush, see its normalizeCaller). A notification button is minted and
// redeemed outside any terminal session, so no session grant can apply to it.
func (s *Server) MayAnswerInteraction(callerID string) bool {
	return s.effective(callerID, "").Has(authz.PermInteractionAnswer)
}

// UserCallerIDs exposes the already-resolved auth identities to assembly without
// making webpush parse config tokens a second time.
func (s *Server) UserCallerIDs() []string {
	seen := make(map[string]struct{})
	out := make([]string, 0)
	for _, caller := range s.callerEntries() {
		if caller.kind != callerKindUser {
			continue
		}
		id := caller.id
		if id == "" {
			id = authz.DefaultCallerID
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	if len(out) == 0 && s.callerSetEmpty() && s.allowEmptyToken {
		out = append(out, authz.DefaultCallerID)
	}
	return out
}

// buildCallers resolves the multi-caller auth set once at startup: each
// config.Callers entry (token literal or token_env, empty tokens skipped) plus
// the legacy effective token as caller id "default" (only when non-empty). The
// legacy token is appended last so an explicit caller entry that happens to
// share the same token wins the id (first match in the constant-time scan).
//
// STORED callers (config.CallerSourceDB) are appended after all of those: they carry
// only the sha256 of their token, never the token itself, and a disabled one carries no
// credential at all (it is counted in the snapshot instead, see callerSetEmpty).
func buildCallers(serverCfg *config.ServerConfig, token string) []callerEntry {
	var out []callerEntry
	if serverCfg != nil {
		for _, cc := range serverCfg.Callers {
			if cc.IsStoredCaller() {
				continue // resolved below, after the file callers and the legacy token
			}
			tok := cc.Token
			if tok == "" && cc.TokenEnv != "" {
				tok = os.Getenv(cc.TokenEnv)
			}
			if tok == "" {
				continue // a caller with no resolvable token cannot authenticate
			}
			out = append(out, callerEntry{id: cc.ID, token: tok, fingerprint: tokenFingerprint(tok), kind: callerKindUser})
		}
		// ws-worker (review #1): each registered worker authenticates with its own
		// token; its caller id IS its worker_id, so lookupCaller returns worker_id
		// and hub.Accept can bind it directly. Appended before the legacy token so
		// a worker-specific token wins the id in the constant-time scan.
		for workerID, wc := range serverCfg.Workers {
			tok := wc.Token
			if tok == "" && wc.TokenEnv != "" {
				tok = os.Getenv(wc.TokenEnv)
			}
			if tok == "" {
				// A worker stored as a hash (store mode): compare on the sha256 of the
				// presented token, and fingerprint from the hash so a connected worker is
				// recognised across the switch (same value the plaintext would give).
				hash := strings.ToLower(strings.TrimSpace(wc.TokenHash))
				if hash == "" {
					continue
				}
				out = append(out, callerEntry{id: workerID, tokenHash: hash, fingerprint: tokenFingerprintOfHash(hash), kind: callerKindWorker})
				continue
			}
			out = append(out, callerEntry{id: workerID, token: tok, fingerprint: tokenFingerprint(tok), kind: callerKindWorker})
		}
	}
	if token != "" {
		out = append(out, callerEntry{id: authz.DefaultCallerID, token: token, fingerprint: tokenFingerprint(token), kind: callerKindUser})
	}
	if serverCfg != nil {
		for _, cc := range serverCfg.Callers {
			if !cc.IsStoredCaller() || cc.Disabled {
				continue
			}
			hash := strings.ToLower(strings.TrimSpace(cc.TokenHash))
			if hash == "" {
				continue // nothing to authenticate against (the merge refuses this row)
			}
			out = append(out, callerEntry{id: cc.ID, tokenHash: hash, fingerprint: tokenFingerprintOfHash(hash), kind: callerKindUser, expiresAt: cc.ExpiresAt})
		}
	}
	return out
}

// buildRouter registers the routes. /health is unauthenticated; everything under
// /v1 is guarded by the bearer-token middleware applied at group level (rux
// requires Use() before any route registration, so per-group middleware is the
// clean way to keep /health open — plan §7).
func (s *Server) buildRouter() *rux.Router {
	r := rux.New()
	// Slow-request observation runs OUTSIDE the error middleware so it still measures a
	// request whose handler panicked (httpErrorMiddleware recovers the panic below it).
	r.Use(s.httpSlowMiddleware)
	// The admin audit wraps the WHOLE chain (every group middleware and the route gate), so
	// a request refused by authentication, a credential whitelist or the rate limit is
	// recorded too. It sits outside httpErrorMiddleware to see the status of a recovered panic.
	r.Use(s.auditMiddleware)
	r.Use(s.httpErrorMiddleware)
	r.Use(s.requestLangMiddleware)

	r.GET("/health", s.handleHealth)

	// The one-line worker installer (/install.sh, /install.ps1, /install/manifest): public
	// and read-only, like /health — the machine running it has no gofer credential yet. The
	// scripts carry no secret and the manifest only names this server's version, its
	// download URL and its sha256 (internal/install).
	r.GET("/install.sh", s.handleInstallScript(install.ScriptSh))
	r.GET("/install.ps1", s.handleInstallScript(install.ScriptPS1))
	r.GET("/install/manifest", s.handleInstallManifest)

	// E16: Prometheus scrape endpoint. Sibling of /health, registered OUTSIDE the
	// /v1 authMiddleware group: scrapers rarely carry a Bearer token and the
	// intranet admission boundary guards it (SR202). An optional metrics.token
	// re-adds a Bearer check (handleMetrics). Mounted only when metrics is wired
	// AND enabled (serverCfg.metrics.enabled, default true).
	if s.metrics != nil && s.metricsEnabled {
		r.GET("/metrics", s.handleMetrics)
	}

	// ws-worker WS endpoint. Registered OUTSIDE the /v1 authMiddleware group: a WS
	// upgrade cannot use the JSON error envelope / web fallback — a rejected
	// handshake must be a bare 401 (not a {error,detail} body). It does its own
	// Bearer auth (reusing lookupCaller) then hands off to hub.Accept. Mounted only
	// when the hub is wired (serve); nil for hub-less callers (some tests).
	if s.hub != nil {
		r.GET("/v1/workers/connect", s.handleWorkerConnect)
		r.GET(tunnel.ConnectPath, s.handleTunnelConnect)
		r.GET(tunnel.WorkerConnectPath, s.handleWorkerTunnelConnect)
	}
	if s.hub != nil && s.preview != nil {
		r.GET(wsproto.PreviewConnectPath, s.handleWorkerPreviewConnect)
	}
	if s.hub != nil && s.relayNonces != nil && s.ptyRelays != nil {
		r.GET("/v1/workers/pty-connect", s.handlePtyConnect)
	}
	r.GET("/v1/jobs/{id}/attach", s.handleJobAttach)
	// Q2 browser push channel: outside the auth group for the same reason as attach (a WS
	// handshake gets a bare 401, and the one-time ticket from POST /v1/ws-ticket is the
	// credential). Mounted unconditionally; the hub always exists on a New()-built server.
	r.GET("/v1/ws", s.handleWS)
	// AUTO-02b schedule webhook: an EXTERNAL caller (some other system's automation)
	// has no gofer bearer, so the schedule's own trigger_token is the credential and
	// this route is registered OUTSIDE the /v1 auth group — exactly like the WS and
	// attach paths above. The handler does its own constant-time token check.
	r.POST("/v1/schedules/{id}/trigger", s.handleScheduleTrigger)
	// Inbound trigger (design 2026-10-28-trigger-design.md 3.3): the sender is some other
	// system's automation with no gofer bearer; the trigger's HMAC secret is the credential,
	// checked inside internal/trigger. Outside the /v1 auth group for the same reason.
	r.POST("/v1/triggers/{name}/invoke", s.handleTriggerInvoke)
	r.POST("/v1/push/actions", s.handlePushAction)
	s.registerGuestVisitorRoutes(r)
	// Worker self-enrollment: the applicant has no gofer credential yet, so these four routes
	// sit OUTSIDE the /v1 auth group like the schedule trigger above; the per-request enroll
	// secret (or, for the first one, nothing) is the credential and the handlers answer 404
	// while the feature is off.
	r.POST("/v1/worker-enroll", s.handleWorkerEnrollRequest)
	r.GET("/v1/worker-enroll/{id}", s.handleWorkerEnrollPoll)
	r.POST("/v1/worker-enroll/{id}/confirm", s.handleWorkerEnrollConfirm)
	r.POST("/v1/worker-enroll/{id}/cancel", s.handleWorkerEnrollCancel)

	r.Group("/v1", func() {
		// 权限授权管理（计划 T2.1，设计「接口」一节）：whoami / 权限目录 / 路由表是 Public ——
		// 一个调用方必须看得见自己到底有什么，才知道该找谁要；授权本身的增删与审计声明为
		// auth.manage（目录里唯一的「根」级权限，任何授权都匹配不到它），worker 与 job 凭据
		// 由各自的白名单与调用方类型检查拒之。
		r.GET("/auth/whoami", s.handleAuthWhoami)
		r.GET("/auth/catalog", s.handleAuthCatalog)
		r.GET("/auth/routes", s.handleAuthRoutes)
		r.GET("/auth/expand", s.handleAuthExpand)
		r.GET("/auth/grants", s.handleAuthListGrants)
		r.POST("/auth/grants", s.handleAuthCreateGrant)
		r.DELETE("/auth/grants/{id}", s.handleAuthRevokeGrant)
		r.POST("/auth/grants/{id}/activate", s.handleAuthActivateGrant)
		// 会话授权的续期（计划 T2.3）：只把仍然生效的会话授权往后挪，权限范围一点不变。
		r.POST("/auth/grants/{id}/renew", s.handleAuthRenewGrant)
		r.GET("/auth/audit", s.handleAuthAudit)
		// The admin audit trail (admin_audit.go): every write request, refusals included.
		r.GET("/audit", s.handleAdminAudit)

		// 用户管理（配置入库 P1，计划 T6）：callers 的新增 / 轮换 / 停用 / 启用 / 改上限 /
		// 改配额与审计。全部要求 auth.manage（只有根管理员持有），且每个 handler 先过
		// grantAdminOnly —— 路由门禁不管非 user 类调用方，job 凭据能读所有 GET，不能让它
		// 读到用户列表或审计。token 只在新增与轮换的响应里出现一次。
		r.GET("/callers", s.handleCallersList)
		r.POST("/callers", s.handleCallersAdd)
		r.GET("/callers/audit", s.handleCallerAudit)
		r.POST("/callers/{id}/rotate", s.handleCallerRotate)
		r.POST("/callers/{id}/disable", s.handleCallerDisable)
		r.POST("/callers/{id}/enable", s.handleCallerEnable)
		r.PUT("/callers/{id}/ceiling", s.handleCallerSetCeiling)
		r.PUT("/callers/{id}/limits", s.handleCallerSetLimits)

		r.GET("/config", s.handleGetConfig)
		// The server self-check items (design 2026-11-14 §5): a logged-in caller may read
		// them, and they name no project / carry no secret. /health publishes the single
		// degraded bit instead, since it stays public.
		r.GET("/health/checks", s.handleHealthChecks)
		// Extension settings (docs/design/2026-10-20-work-noise-and-db-settings-design.md):
		// the registry, one key, an export of the modified keys and an import with a dry-run
		// preview. `settings.read` is seeded to `users`, `settings.write` is not; both are
		// declared on the routes (authz_routes.go), and the ceiling gate refuses a restricted
		// caller's write to these server-global routes while its reads pass.
		r.GET("/settings", s.handleSettingsList)
		r.GET("/settings/export", s.handleSettingsExport)
		r.POST("/settings/import", s.handleSettingsImport)
		r.GET("/settings/{key}", s.handleSettingsGet)
		r.PUT("/settings/{key}", s.handleSettingsPut)
		r.DELETE("/settings/{key}", s.handleSettingsDelete)
		r.GET("/background-agents", s.handleBackgroundAgentsList)
		r.POST("/background-agents/{kind}/session/reset", s.handleBackgroundAgentSessionReset)
		// WEB-04③ V1.1: the config WRITE surface (agents + a whitelisted server slice).
		// Always mounted, can_admin-gated per handler; answer 503 without SetConfigWriter.
		// The field policy table (config.FieldPolicyFor) is the whitelist: a field it
		// does not call editable is refused with `field not editable: <path>`.
		r.PUT("/config/agents/{key}", s.handlePutConfigAgent)
		r.DELETE("/config/agents/{key}", s.handleDeleteConfigAgent)
		r.PUT("/config/server", s.handlePutConfigServer)
		r.PUT("/config/work", s.handlePutConfigWork)
		r.PUT("/config/steward", s.handlePutConfigSteward)
		r.PUT("/config/roles/{key}", s.handlePutConfigRole)
		r.DELETE("/config/roles/{key}", s.handleDeleteConfigRole)
		r.DELETE("/config/entries/*path", s.handleDeleteConfigEntry)
		// The high-risk configuration (config.exec.write): masked view, one value per path.
		r.GET("/config/exec", s.handleGetConfigExec)
		r.PUT("/config/exec/*path", s.handlePutConfigExec)
		r.DELETE("/config/exec/*path", s.handleDeleteConfigExec)
		// Configuration into the database (P2): the migration of a file-mode deployment and
		// the merged, masked export.
		r.POST("/config/migrate", s.handleConfigMigrate)
		r.GET("/config/export", s.handleConfigExport)
		r.GET("/steward", s.handleStewardStatus)
		r.POST("/steward/start", s.handleStewardStart)
		r.POST("/steward/stop", s.handleStewardStop)
		r.POST("/steward/restart", s.handleStewardRestart)
		r.POST("/steward/ask", s.handleStewardAsk)
		r.POST("/steward/review", s.handleStewardReview)
		r.GET("/steward/notes", s.handleStewardNotesGet)
		r.GET("/steward/observations", s.handleStewardObservations)
		r.PUT("/steward/notes", s.handleStewardNotesPut)
		r.POST("/steward/review-summary", s.handleStewardReviewSummary)
		// Dry run: the same classify→apply→validate chain, on a clone, without saving.
		r.POST("/config/validate", s.handleValidateConfig)
		// Manual reload (Windows has no SIGHUP): re-read the config file this server
		// owns, for edits made in a host editor.
		r.POST("/config/reload", s.handleReloadConfig)
		r.GET("/projects", s.handleListProjects)
		r.POST("/tracker/sync", s.handleTrackerSync)
		r.GET("/tracker/issues", s.handleTrackerIssues)
		r.GET("/tracker/repos", s.handleTrackerRepos)
		r.GET("/tracker/repos/{tracker_id}/clients", s.handleTrackerSyncClients)
		r.GET("/update", s.handleUpdateStatus)
		r.POST("/update/check", s.handleUpdateCheck)
		r.POST("/update/apply", s.handleUpdateApply)
		// gofer-dzv3: stop an update that is waiting for the server to go idle.
		r.DELETE("/update/apply", s.handleUpdateApplyCancel)
		// gofer-4uk5: restart the managed serve (the update's handover without a download).
		r.GET("/server/restart", s.handleServerRestartStatus)
		r.POST("/server/restart", s.handleServerRestart)
		r.DELETE("/server/restart", s.handleServerRestartCancel)
		r.POST("/tracker/repos/{tracker_id}/sync", s.handleTrackerRepoSync)
		r.POST("/tracker/repos/{tracker_id}/rename", s.handleTrackerRepoRename)
		r.POST("/tracker/repos/{tracker_id}/issues", s.handleTrackerIssueCreate)
		r.DELETE("/tracker/repos/{tracker_id}", s.handleTrackerRepoDelete)
		r.POST("/tracker/issues/batch", s.handleTrackerIssueBatch)
		r.GET("/tracker/issues/{id}", s.handleTrackerIssueGet)
		r.PUT("/tracker/issues/{id}", s.handleTrackerIssueEdit)
		r.POST("/tracker/issues/{id}/comments", s.handleTrackerIssueComment)
		r.GET("/tracker/memories", s.handleTrackerMemories)
		r.PUT("/tracker/memories/{id}", s.handleTrackerMemoryEdit)
		r.DELETE("/tracker/memories/{id}", s.handleTrackerMemoryDelete)
		r.POST("/tracker/memories/{id}/archive", s.handleTrackerMemoryArchive)
		r.DELETE("/tracker/memories/{id}/flag", s.handleTrackerMemoryUnflag)
		r.GET("/memories", s.handleScopedMemories)
		r.POST("/memories", s.handleScopedMemoryCreate)
		r.GET("/memories/{scope}/{scope_key}/{key}", s.handleScopedMemoryGet)
		r.PUT("/memories/{scope}/{scope_key}/{key}", s.handleScopedMemoryPut)
		r.DELETE("/memories/{scope}/{scope_key}/{key}", s.handleScopedMemoryDelete)
		r.POST("/memories/{scope}/{scope_key}/{key}/flag", s.handleScopedMemoryFlag)
		r.DELETE("/memories/{scope}/{scope_key}/{key}/flag", s.handleScopedMemoryUnflag)
		r.POST("/projects", s.handleCreateProject)
		r.GET("/projects/{key}", s.handleGetProject)
		r.PUT("/projects/{key}", s.handleUpdateProject)
		r.DELETE("/projects/{key}", s.handleDeleteProject)

		// Web 控制台 v2 只读层(design §7): 项目 git 状态(E20) / 子 git 发现(E32) /
		// 白名单关键文件读取(E32)。全只读、参数固定、SafeJoin+白名单+大小/二进制限制。
		r.GET("/projects/{key}/git", s.handleGetProjectGit)
		r.GET("/projects/{key}/repos", s.handleListRepos)
		r.GET("/projects/{key}/file", s.handleGetProjectFile)
		r.GET("/projects/{key}/doc", s.handleGetProjectDoc)
		r.GET("/projects/{key}/doc-diff", s.handleProjectDocDiff)
		r.GET("/projects/{key}/annotations", s.handleListAnnotations)
		r.POST("/projects/{key}/annotations", s.handleCreateAnnotation)
		r.POST("/projects/{key}/annotations/{id}/state", s.handleAnnotationState)
		r.DELETE("/projects/{key}/annotations/{id}", s.handleDeleteAnnotation)
		// SUP-01 P5: 任务书模板（只读）——项目 .gofer/templates 优先，随后全局
		// <config-dir>/templates。提交面不需要新端点：template/vars 就在 JobRequest 里。
		r.GET("/projects/{key}/templates", s.handleListProjectTemplates)
		r.GET("/projects/{key}/templates/{name}", s.handleGetProjectTemplate)

		r.GET("/agents", s.handleListAgents)
		// SUP-01 P3: 探针——用普通 job 提交路径验活一个 agent（`gofer agent probe`、
		// web Agents 页的按钮都走这里）。段名用 {id}（而非 {key}）：rux 的 radix 树要求
		// 同一位置只有一个参数名，/agents/{id}/... 同位置已有 {id}。
		r.POST("/agents/{id}/probe", s.handleProbeAgent)

		// JOB-10 §一: the skill library (list / read / import / update / remove /
		// export). Reads are open to any authenticated caller; the three writes are
		// can_admin-gated per handler, like the project and config writes. Always
		// mounted; answer 503 until serve injects the store (SetSkills). `import` is a
		// static segment, and the router tries static children before the param child,
		// so it is never swallowed by {name}.
		r.GET("/skills", s.handleListSkills)
		// MCP-06: the MCP server registry (read-only here; edits go through the config write API).
		r.GET("/mcp-servers", s.handleListMCPServers)
		r.GET("/mcp-servers/{name}", s.handleGetMCPServer)
		r.POST("/mcp-servers/{name}/test", s.handleTestMCPServer)
		// Guest chat, owner side (design 2026-12-09-guest-chat-design.md「接口」): user callers
		// only; a job credential is refused in the handlers.
		s.registerGuestOwnerRoutes(r)
		// Inbound triggers: redacted read views (trigger.read; a job credential is refused).
		r.GET("/triggers", s.handleTriggerList)
		r.GET("/triggers/{name}", s.handleTriggerGet)
		r.GET("/triggers/{name}/deliveries", s.handleTriggerDeliveries)
		// External threads: read-only views (thread.read; a job credential is refused).
		r.GET("/threads", s.handleListThreads)
		r.GET("/threads/{id}", s.handleGetThread)
		r.POST("/skills/import", s.handleImportSkill)
		r.GET("/skills/{name}", s.handleGetSkill)
		r.POST("/skills/{name}/update", s.handleUpdateSkill)
		r.DELETE("/skills/{name}", s.handleDeleteSkill)
		r.GET("/skills/{name}/export", s.handleExportSkill)

		// JOB-06① §一.1: the rule library (list / read / write / delete). Reads are
		// open to any authenticated caller; the two writes are can_admin-gated per
		// handler, like the skill writes. Always mounted; answer 503 until serve
		// injects the store (SetRules). The `{name}` shape has no static siblings, so
		// there is no ordering hazard like `/skills/import`.
		r.GET("/rules", s.handleListRules)
		r.GET("/rules/{name}", s.handleGetRule)
		r.PUT("/rules/{name}", s.handlePutRule)
		r.DELETE("/rules/{name}", s.handleDeleteRule)

		// C6/P4: remote-node observability — status of every configured runner
		// (local / peer-http probe / worker heartbeat). Normal authed JSON endpoint
		// (NOT the bare-401 WS path), list-style shape mirroring /v1/jobs.
		r.GET("/runners", s.handleListRunners)
		r.GET("/runners/{name}/messenger/agents", s.handleRunnerMessengerAgents)
		r.GET("/tunnels", s.handleListTunnels)
		// TUN-03: the forwarder registry (which `gofer tun forward` processes are
		// listening) and the server-side forward presets. Both are ordinary authed JSON
		// routes: reads for any authenticated caller, writes user-only (a job
		// credential is refused by SEC-01's default-deny gate, a worker token by the
		// handler). The preset routes answer 503 until serve injects the store.
		//
		// `forwarders` and `presets` are static segments, so rux prefers them over the
		// `/tunnels/{...}` shapes it would otherwise try — the same ordering /skills
		// relies on.
		r.GET("/tunnels/forwarders", s.handleListTunnelForwarders)
		r.POST("/tunnels/forwarders", s.handleRegisterTunnelForwarder)
		r.PUT("/tunnels/forwarders/{id}", s.handleHeartbeatTunnelForwarder)
		r.DELETE("/tunnels/forwarders/{id}", s.handleDeleteTunnelForwarder)
		r.POST("/tunnels/forwarders/{id}/stop", s.handleStopTunnelForwarder)
		r.POST("/tunnels/hosted/{name}", s.handleStartHostedForwarder)
		r.DELETE("/tunnels/hosted/{name}", s.handleStopHostedForwarder)
		r.GET("/tunnels/presets", s.handleListTunnelPresets)
		r.GET("/tunnels/local-presets", s.handleListLocalTunnelPresets)
		r.POST("/tunnels/local-presets/{name}", s.handleImportLocalTunnelPreset)
		r.GET("/tunnels/presets/{name}", s.handleGetTunnelPreset)
		r.PUT("/tunnels/presets/{name}", s.handlePutTunnelPreset)
		r.DELETE("/tunnels/presets/{name}", s.handleDeleteTunnelPreset)

		// XFER-01 file transfer (design §一.2). The payload always rides HTTP; the
		// WS carries only the instruction. `POST /v1/xfer` is the user surface
		// (multipart push / JSON pull), `GET|PUT .../content` is shared with the
		// executing worker (whose token may only touch transfers assigned to it).
		// Always mounted; 503 until serve injects the manager.
		r.POST("/xfer", s.handleXferCreate)
		// The precheck is a POST on a distinct path, so it never collides with the
		// {id} routes below (bd h-aii-gnm3).
		r.POST("/xfer/precheck", s.handleXferPrecheck)
		r.GET("/xfer", s.handleXferList)
		r.GET("/xfer/{id}", s.handleXferStatus)
		r.DELETE("/xfer/{id}", s.handleXferDelete)
		r.GET("/xfer/{id}/content", s.handleXferContentGet)
		r.PUT("/xfer/{id}/content", s.handleXferContentPut)

		// Worker config reload (authed JSON, unlike the bare-401 WS routes above):
		// ask one worker to re-read its own config and WAIT for its receipt, so a
		// config the worker refuses fails this request instead of vanishing into a
		// log. Always registered; answers 503 while no hub is wired.
		r.GET("/workers/{id}", s.handleWorkerView)
		r.GET("/workers/{id}/projects", s.handleWorkerProjects)
		r.POST("/workers/{id}/reload", s.handleWorkerReload)
		r.POST("/workers/{id}/upgrade", s.handleWorkerUpgrade)
		r.PUT("/workers/{id}/upgrade/file", s.handleWorkerUpgradeStage)
		r.GET("/workers/{id}/upgrade/file", s.handleWorkerUpgradeFile)
		r.POST("/workers", s.handleRegisterWorker)
		r.DELETE("/workers/{id}", s.handleRemoveWorker)

		// Worker self-enrollment, administrator side (the anonymous side is registered
		// outside this group).
		r.GET("/worker-enrollments", s.handleListWorkerEnrollments)
		r.POST("/worker-enrollments/{id}/accept", s.handleAcceptWorkerEnrollment)
		r.POST("/worker-enrollments/{id}/reject", s.handleRejectWorkerEnrollment)

		// CFG-05: what `gofer worker init` asks the server — the projects this worker
		// may run, plus the server/protocol version it is onboarding against. Read-only.
		r.GET("/workers/{id}/assignable", s.handleWorkerAssignable)

		// G4 (design §6.4): read-only form-options aggregate for the web console
		// submit form (projects/agents/runners/workers in one authed GET).
		r.GET("/meta", s.handleMeta)
		r.GET("/stats", s.handleStats)
		// gofer-yelm: the dashboard statistics wall and its per-job metrics backfill.
		r.GET("/stats/overview", s.handleStatsOverview)
		r.POST("/stats/backfill", s.handleStatsBackfill)

		// WEB-11 W1: conversation-first workbench projection and continuation. Reads
		// are available to every authenticated caller; SEC-01 default-denies both
		// writes for job credentials, and handlers additionally require a user caller.
		// N3 「今天」: the decision queue + digest + status bar, the action audit and the
		// 「已处理」 drawer. Reads are every person's; the audit write is a person's.
		r.GET("/seats", s.handleSeatList)
		r.POST("/seats", s.handleSeatCreate)
		r.GET("/sessions/{sid}/seat-candidates", s.handleSeatCandidates)
		r.GET("/seats/{id}", s.handleSeatGet)
		r.PATCH("/seats/{id}", s.handleSeatPatch)
		r.DELETE("/seats/{id}", s.handleSeatDelete)
		r.POST("/seats/{id}/bind", s.handleSeatBind)
		r.POST("/seats/{id}/unbind", s.handleSeatUnbind)
		r.GET("/seats/{id}/open-plan", s.handleSeatOpenPlan)
		r.GET("/seats/{id}/history", s.handleSeatHistory)
		r.POST("/seats/{id}/restart", s.handleSeatRestart)
		r.GET("/teams", s.handleTeamList)
		r.POST("/teams", s.handleTeamCreate)
		r.POST("/teams/eval", s.handleTeamEval)
		r.POST("/teams/send", s.handleTeamSend)
		r.GET("/teams/{id}", s.handleTeamGet)
		r.PATCH("/teams/{id}", s.handleTeamPatch)
		r.DELETE("/teams/{id}", s.handleTeamArchive)
		r.POST("/teams/{id}/members", s.handleTeamMemberAdd)
		r.DELETE("/teams/{id}/members/{seat}", s.handleTeamMemberRemove)
		r.GET("/teams/{id}/routes", s.handleTeamRoutes)
		r.GET("/teams/{id}/evals", s.handleTeamEvals)
		r.GET("/teams/{id}/timeline", s.handleTeamTimeline)
		r.GET("/inbox", s.handleInbox)
		r.GET("/inbox/rules", s.handleInboxRules)
		r.POST("/inbox/state", s.handleInboxState)
		r.GET("/today", s.handleToday)
		r.POST("/today/actions", s.handleTodayAction)
		r.POST("/today/advice", s.handleTodayAdvice) // N3 T4: steward / person advice
		r.GET("/today/handled", s.handleTodayHandled)
		r.POST("/today/snooze", s.handleTodaySnooze) // N3 T3 「稍后」
		r.DELETE("/today/snooze/{key:.+}", s.handleTodayUnsnooze)
		r.GET("/today/snoozed", s.handleTodaySnoozed)
		// P4 memory hygiene: server-side doctor over the tracker mirror.
		r.GET("/memory-findings", s.handleMemoryFindings)
		r.GET("/memory-syntheses", s.handleListMemorySyntheses)
		r.GET("/memory-syntheses/{id}", s.handleGetMemorySynthesis)
		r.POST("/memory-syntheses/run", s.handleRunMemorySynthesis)
		// gofer-3nxa.2: the 「## 可复用经验」 items of delivered jobs (accept / reject are a person's).
		r.GET("/memory-candidates", s.handleListMemoryCandidates)
		r.POST("/memory-candidates/{n}/accept", s.handleDecideMemoryCandidate(true))
		r.POST("/memory-candidates/{n}/reject", s.handleDecideMemoryCandidate(false))
		r.GET("/workbench/threads", s.handleListWorkbenchThreads)
		r.POST("/workbench/threads/seen-all", s.handleSeenAllWorkbenchThreads)
		r.GET("/workbench/threads/{id}/diff", s.handleGetWorkbenchThreadDiff)
		r.POST("/workbench/threads/{id}/review", s.handleReviewWorkbenchThread)
		r.PATCH("/workbench/threads/{id}", s.handlePatchWorkbenchThread)
		r.POST("/workbench/threads/{id}/turn", s.handleWorkbenchTurn)
		// Workbench image attachments: upload before sending, read (thumbnail with ?thumb=1),
		// delete while unsent. User-class callers only.
		r.POST("/attachments", s.handleAttachmentUpload)
		r.GET("/attachments/{id}", s.handleAttachmentGet)
		r.DELETE("/attachments/{id}", s.handleAttachmentDelete)
		r.GET("/workbench/layout", s.handleGetWorkbenchLayout)
		r.PUT("/workbench/layout", s.handlePutWorkbenchLayout)
		r.GET("/push/vapid-public-key", s.handlePushPublicKey)
		r.GET("/push/subscriptions", s.handleListPushSubscriptions)
		r.POST("/push/subscriptions", s.handleCreatePushSubscription)
		r.DELETE("/push/subscriptions", s.handleDeletePushSubscription)
		r.POST("/push/test", s.handleTestPush)
		// gofer-x9mb: the notification settings' event catalog and test-send. Writing the
		// targets themselves stays on PUT /v1/config/server.
		r.GET("/notify/events", s.handleNotifyEvents)
		r.POST("/notify/test", s.handleNotifyTest)

		r.POST("/jobs/{id}/previews", s.handleCreateJobPreview)
		r.GET("/jobs/{id}/previews", s.handleListJobPreviews)
		r.DELETE("/jobs/{id}/previews/{preview_id}", s.handleCloseJobPreview)
		r.POST("/jobs/{id}/previews/{preview_id}/renew", s.handleRenewJobPreview)
		r.POST("/jobs", s.handleCreateJob)
		r.POST("/jobs/secret-scan", s.handleSecretScan)
		r.GET("/jobs", s.handleListJobs)
		r.GET("/jobs/{id}", s.handleGetJob)
		r.GET("/jobs/{id}/diagnosis", s.handleGetJobDiagnosis)
		r.PATCH("/jobs/{id}", s.handlePatchJob)
		r.POST("/jobs/{id}/redact", s.handleRedactJob)
		r.DELETE("/jobs/{id}", s.handleDeleteJob)
		// E2 (P2-b): original JobRequest for re-submit/audit (request_json column).
		// Separate from get_job so the list/get responses stay lean (D1).
		r.GET("/jobs/{id}/request", s.handleGetJobRequest)
		r.GET("/jobs/{id}/logs/stdout", s.handleJobLogsStdout)
		r.GET("/jobs/{id}/logs/stderr", s.handleJobLogsStderr)
		r.GET("/jobs/{id}/transcript", s.handleJobTranscript)
		r.GET("/jobs/{id}/stream", s.handleJobStream)
		r.GET("/jobs/{id}/acp/stream", s.handleJobACPStream)

		// E13: append-only lifecycle event stream (?since=<seq> for incremental).
		r.GET("/jobs/{id}/events", s.handleListEvents)

		// E14: read-only webhook delivery status for a job (delivered/retry/failed).
		r.GET("/jobs/{id}/deliveries", s.handleListDeliveries)

		// MCP-05 阶段 A: a job's comment thread and the @-mention dispatch a USER's
		// comment performs (`gofer job comment` / the web thread / gofer_comment).
		// Reading is open to any authenticated caller; posting is user-only (a worker
		// token gets 403 — a comment can start work).
		r.POST("/jobs/{id}/comments", s.handlePostJobComment)
		// A reviewer files one of the job's out-of-scope findings as a tracker issue
		// (server mirror; reaches the repository on its next `repo sync`).
		r.POST("/jobs/{id}/findings/issue", s.handleFindingIssue)
		r.GET("/jobs/{id}/comments", s.handleListJobComments)

		// E1 产物回取(P2)：清单 + 下载。下载 {name:.+} 是 catch-all（rux 把
		// {name:.+}/{name:.*} 转成 *name 通配，匹配含 '/' 的子路径，如 sub/b.bin），
		// name 经 safeJoinUnder 做路径安全校验（拒 ../绝对/软链逃逸）。
		r.GET("/jobs/{id}/artifacts", s.handleListArtifacts)
		r.GET("/jobs/{id}/artifacts/{name:.+}", s.handleDownloadArtifact)

		// E12 diff 快照(P3)：默认回 --stat 摘要(库)，?full=1 回 changes.diff 全量。
		r.GET("/jobs/{id}/diff", s.handleGetDiff)

		// gofer-hjj1 审阅提示：删除热点 / 被删注释 / 汇报里的验证结果行，从
		// changes.diff 与 stdout 尾部现算（CLI job review 与 Web 汇报页共用）。
		r.GET("/jobs/{id}/review-hints", s.handleGetReviewHints)

		// WT-01 受管 worktree：GET 实时状态（分支/head/领先提交数/脏/是否已合并），
		// DELETE 移除（有未提交改动且无 ?force=1 → 409；?delete_branch=1 连带删分支）。
		r.GET("/jobs/{id}/worktree", s.handleGetJobWorktree)
		r.DELETE("/jobs/{id}/worktree", s.handleDeleteJobWorktree)
		r.POST("/jobs/{id}/worktree/merge", s.handleMergeJobWorktree)
		// GIT-02: deliver a done worktree job (merge / push / pull request) now.
		r.POST("/jobs/{id}/deliver", s.handleDeliverJob)

		// WEB-03 P3 (D-P3-7): download a job's recorded pty session (asciinema v2
		// cast). Same owner/admin gate as the browser attach path. The recording
		// gate does NOT do a remote-source 409 (unlike artifact download): a pty
		// cast is always written hub-side, so it is served regardless of where the
		// job ran. Encrypted casts are stream-decrypted.
		r.GET("/pty/sessions", s.handleRecentPtySessions)
		r.GET("/jobs/{id}/pty/recording", s.handlePtyRecording)
		r.GET("/jobs/{id}/pty/sessions", s.handlePtySessions)

		r.POST("/jobs/{id}/cancel", s.handleCancelJob)
		r.POST("/jobs/{id}/say", s.handleSessionJobSay)
		r.POST("/jobs/{id}/end", s.handleSessionJobEnd)
		// A job's own report of how its run ended (gofer_submit_result): own credential only.
		r.POST("/jobs/{id}/result", s.handleSubmitJobResult)

		// GATE-01 S3 人工验收：accept/reject 是人对交付物的裁决（agent 永远不能 accept
		// 自己的工作）。仅 user caller（worker 403）；governance.require_answer_capability
		// 开启时需 can_answer。reject {note,resume?} 可带 resume 以 note 为 prompt 续投。
		r.POST("/jobs/{id}/accept", s.handleAcceptJob)
		r.POST("/jobs/{id}/reject", s.handleRejectJob)
		// gofer-9b1b 待批 job：批准是人的动作（同 accept 的调用方规则；job 凭据一律 403）。
		// 拒绝复用 /reject，服务端按状态分派（待批时理由可选，body 接受 note 或 reason）。
		r.POST("/jobs/{id}/approve", s.handleApproveJob)

		// session-capture(P2)：用源 job 的 SessionID 续接底层 agent 会话，起一个新
		// exec job（同 runner）。body {prompt, runner?}；校验失败 4xx/404(resumeStatus)。
		r.POST("/jobs/{id}/resume", s.handleResumeJob)

		r.POST("/jobs/{id}/follow-ups", s.handleQueueFollowUp)
		r.GET("/jobs/{id}/follow-ups", s.handleListFollowUps)
		r.DELETE("/jobs/{id}/follow-ups/{follow_up_id}", s.handleDropFollowUp)
		// P5: rebuild a NEW job from a source job's request + edits (env stays server-side).
		// rerun = empty-body rebuild. 校验失败 4xx/404(rebuildStatus)。
		r.POST("/jobs/{id}/rebuild", s.handleRebuildJob)

		// JOB-09 wakeups: register an event subscription / timer on a job that starts a
		// CONTINUATION of it (resume, or a rebuild with the instruction appended) when
		// it fires. POST {kind,at|every_sec|cron|event_types|…} is a user-caller
		// surface (worker 403, like resume's other human-only siblings); the per-wakeup
		// routes manage an already registered one. 校验失败 4xx/404(wakeupStatus)。
		r.POST("/jobs/{id}/wakeups", s.handleCreateWakeup)
		r.GET("/jobs/{id}/wakeups", s.handleListWakeups)
		r.GET("/wakeups/{wid}", s.handleGetWakeup)
		r.PATCH("/wakeups/{wid}", s.handleUpdateWakeup)
		r.DELETE("/wakeups/{wid}", s.handleDeleteWakeup)

		// AUTO-03 可靠重试：失败 job 的耐久重试链（读，未重试的 job 返回空列表）+ 取消
		// 一条还没跑的重试（`gofer job retry cancel <retry-id>`）。重试由 hub 侧 sweeper
		// 提交，所以取消只对 pending/claimed 有意义；未知 job 404，取消失败 404（服务端原文）。
		r.GET("/jobs/{id}/retries", s.handleListRetries)
		r.DELETE("/retries/{rid}", s.handleCancelRetry)

		// 工作流(job 链)：提交/列表/详情(含 step 链)/取消。详情附每步 {step_index,
		// name,job_id,status}，列表 ?status= 过滤；提交校验失败复用 submitStatus(404/400)。
		r.POST("/workflows", s.handleCreateWorkflow)
		r.GET("/workflow-templates", s.handleListWorkflowTemplates)
		r.GET("/workflow-templates/{name}", s.handleListWorkflowTemplates)
		r.POST("/workflow-templates/{name}/render", s.handleRenderWorkflowTemplate)
		// D7: template source view + global / project template writes. A builtin template is
		// read-only (409); a project template lands in the project workspace as an uncommitted
		// change and the response says how to commit it.
		r.GET("/workflow-templates/{name}/source", s.handleWorkflowTemplateSource)
		r.PUT("/workflow-templates/{name}", s.handleSaveWorkflowTemplate)
		r.DELETE("/workflow-templates/{name}", s.handleDeleteWorkflowTemplate)
		r.GET("/workflows", s.handleListWorkflows)
		r.GET("/workflows/{id}", s.handleGetWorkflow)
		// P1: workflow 级 append-only 事件流（?since=<seq> 增量）。
		r.GET("/workflows/{id}/events", s.handleListWorkflowEvents)
		// P4(T4.1): 导出 WorkflowSpec(从 spec_json，剥离 secret，可再导入复现)。
		r.GET("/workflows/{id}/export", s.handleExportWorkflow)
		r.POST("/workflows/{id}/cancel", s.handleCancelWorkflow)
		r.POST("/workflows/{id}/pick", s.handlePickWorkflow)
		// S4 (design §一·7): rerun a finished workflow as a NEW one — only its failed
		// steps (`mode: failed`) or from a step on (`mode: from`), recording rerun_of.
		r.POST("/workflows/{id}/rerun", s.handleRerunWorkflow)
		// D7: save a finished workflow's exported spec as a named template (same validation
		// and scopes as an authored template).
		r.POST("/workflows/{id}/save-as-template", s.handleSaveWorkflowAsTemplate)

		// plan 编排：纯归组容器。jobs.plan_id 支持提交即归组；attach 补挂已有 job。
		r.POST("/plans", s.handleCreatePlan)
		r.GET("/plans", s.handleListPlans)
		r.GET("/plans/{id}", s.handleGetPlan)
		r.GET("/plans/{id}/handoff", s.handleGetPlanHandoff)
		r.PUT("/plans/{id}/handoff", s.handlePutPlanHandoff)
		r.GET("/plans/{id}/handoff/history", s.handleListPlanHandoffHistory)
		r.PATCH("/plans/{id}", s.handleUpdatePlan)
		// LEAD-02: the plan's own event stream (plan:<id> scope), newest first with a
		// `before` cursor — the plan page's event area.
		r.GET("/plans/{id}/events", s.handleListPlanEvents)
		r.POST("/plans/{id}/jobs", s.handleAttachPlanJob)
		r.POST("/plans/{id}/todos", s.handleAddPlanTodo)
		// MCP-05 阶段 A: plan-level and todo-level comment threads. The nested form
		// checks that the todo belongs to that plan; the id-only /todos/{todo_id}/comments
		// form is what a caller holding just a todo id (CLI/MCP) uses.
		r.POST("/plans/{id}/comments", s.handlePostPlanComment)
		r.GET("/plans/{id}/comments", s.handleListPlanComments)
		r.POST("/plans/{id}/todos/{todo_id}/comments", s.handlePostPlanTodoComment)
		r.GET("/plans/{id}/todos/{todo_id}/comments", s.handleListPlanTodoComments)
		// PLAN-03 chain control: run starts the ready work (and releases pause/block),
		// pause holds the automatic advance, resume releases both and advances.
		r.POST("/plans/{id}/run", s.handleRunPlan)
		r.POST("/plans/{id}/pause", s.handlePausePlan)
		r.POST("/plans/{id}/resume", s.handleResumePlan)
		// plan driver (design 2026-11-16 §1, R4): the persisted autonomy state of one plan —
		// on at a level with a budget, off, and the read the plan page shows. This batch
		// accepts the `record` level only; the job layer refuses the rest with a 400.
		r.PUT("/plans/{id}/driver", s.handleSetPlanDriver)
		r.DELETE("/plans/{id}/driver", s.handleDeletePlanDriver)
		r.GET("/plans/{id}/driver", s.handleGetPlanDriver)
		r.GET("/plans/{id}/driver/report", s.handleGetPlanDriverReport)
		r.PATCH("/todos/{todo_id}", s.handleUpdateTodo)
		// PLAN-02 P2: explicit dispatch of an assigned item (ignores its status).
		r.POST("/todos/{todo_id}/dispatch", s.handleDispatchTodo)
		// R1 打回改派 (design 2026-12-04-handoff-reliability §R1): send a done/doing item
		// back and put its replacements in its place.
		r.POST("/todos/{todo_id}/reject", s.handleRejectTodo)
		// MCP-05 阶段 A: a checklist item's comment thread, addressed by todo id alone.
		r.POST("/todos/{todo_id}/comments", s.handlePostTodoComment)
		r.GET("/todos/{todo_id}/comments", s.handleListTodoComments)
		// Read one item by id alone (a web @todo-… reference resolves its plan from it).
		r.GET("/todos/{todo_id}", s.handleGetTodo)

		// 决策通道 (decision channel, Part C §C3): agent raises a blocking question
		// (MCP gofer_ask_human), a human answers here. D1: single ask entry with
		// optional plan_id in the body; list/get serve the bell + MCP polling.
		// 会话中继 (session relay, SESS-01): terminal agent-CLI sessions register via
		// their hooks; the Stop hook posts a turn and long-polls for the human reply
		// the web gives, then injects it back into the same terminal session.
		r.POST("/sessions", s.handleRegisterSession)
		r.GET("/sessions", s.handleListSessions)
		r.GET("/sessions/{sid}", s.handleGetSession)
		r.PATCH("/sessions/{sid}", s.handlePatchSession)
		r.GET("/sessions/{sid}/messages", s.handleSessionMessages)
		r.POST("/sessions/{sid}/messages", s.handleSendSessionMessage)
		r.GET("/sessions/{sid}/outbox", s.handleSessionOutbox)
		r.DELETE("/sessions/{sid}", s.handleDeleteSession)
		r.POST("/sessions/{sid}/heartbeat", s.handleSessionHeartbeat)
		r.POST("/sessions/{sid}/replies", s.handleSessionReply)
		// The admin hand-over (gofer-eh53): the way out of a token split, where the
		// hook of this terminal now reports as a caller the session does not belong to.
		r.POST("/sessions/{sid}/owner", s.handleSetSessionOwner)
		r.POST("/sessions/{sid}/watches", s.handleAddSessionWatch)
		r.GET("/sessions/{sid}/watches", s.handleListSessionWatches)
		// 会话焦点 (gofer-o53s): what this session was supervising before its context
		// was compacted / the session resumed; `repo prime` appends it after a compact.
		r.GET("/sessions/{sid}/focus", s.handleSessionFocus)
		r.POST("/sessions/{sid}/watches/complete", s.handleCompleteWatchedJobs)
		r.DELETE("/sessions/{sid}/watches/{job_id}", s.handleRemoveSessionWatch)
		r.POST("/sessions/{sid}/relay", s.handleSetSessionRelay)
		r.POST("/sessions/{sid}/inject-mode", s.handleSetSessionInjectMode)
		r.POST("/sessions/{sid}/held/send", s.handleSendHeldSession)
		r.POST("/sessions/{sid}/turns", s.handleOpenTurn)
		r.GET("/sessions/{sid}/turns/{id}", s.handleWaitTurn)
		r.POST("/sessions/{sid}/turns/{id}/ack", s.handleAckTurn)
		r.DELETE("/sessions/{sid}/turns/{id}/ack", s.handleUnackTurn)
		r.POST("/sessions/{sid}/turns/{id}/release", s.handleReleaseTurn)
		r.POST("/sessions/{sid}/turns/{id}/complete-watches", s.handleCompleteWatchedTurn)
		// The hook's mail take: claim → confirm → inject, and the Stop path that closes a relay turn.
		r.POST("/sessions/{sid}/mail/pause", s.handlePauseSessionMail)
		r.POST("/sessions/{sid}/mail/resume", s.handleResumeSessionMail)
		r.POST("/sessions/{sid}/mail/claim", s.handleClaimSessionMail)
		r.POST("/sessions/{sid}/mail/confirm", s.handleConfirmSessionMail)
		r.POST("/sessions/{sid}/turns/{id}/complete-mail", s.handleCompleteMailTurn)
		r.GET("/sessions/{sid}/tail", s.handleSessionTail)
		// gofer-f8ik: the read side an agent needs to orchestrate another session —
		// block until it is idle / waiting / gone, and read what it currently shows.
		r.GET("/sessions/{sid}/wait", s.handleWaitSession)
		r.GET("/sessions/{sid}/screen", s.handleSessionScreen)
		r.POST("/sessions/{sid}/say", s.handleSessionSay)
		// Terminal permission prompts (Claude Code PermissionRequest) answered on the web.
		r.POST("/sessions/{sid}/permissions", s.handleOpenSessionPermission)
		r.POST("/sessions/{sid}/permissions/resolve", s.handleResolveSessionPermission)
		r.POST("/sessions/{sid}/permissions/{id}/answer", s.handleAnswerSessionPermission)
		// §9.1 A: deliver to a session that is NOT waiting — tmux send-keys.
		r.POST("/sessions/{sid}/deliver", s.handleSessionDeliver)
		r.GET("/sessions/{sid}/takeover-plan", s.handleSessionTakeoverPlan)
		r.POST("/sessions/{sid}/resume", s.handleSessionResume)
		// §9.1 B: give a taken-over session (`--resume` pty job) back to its terminal.
		r.POST("/sessions/{sid}/release-takeover", s.handleSessionReleaseTakeover)
		// N2 §E: session nudges (timed reminders sent through the web-message ladder).
		r.POST("/sessions/{sid}/nudges", s.handleCreateSessionNudge)
		r.GET("/sessions/{sid}/nudges", s.handleListSessionNudges)
		r.GET("/nudges", s.handleListAllNudges)
		r.PATCH("/nudges/{id}", s.handlePatchNudge)
		r.DELETE("/nudges/{id}", s.handleDeleteNudge)

		// X2: "带话" to a running session, and the read-only issue views over the mirror.
		r.POST("/session-ask", s.handleSessionAsk)
		// The gofer mailbox (设计「二、gofer 信箱」): letters between sessions, jobs and callers.
		r.POST("/mail", s.handleMailSend)
		r.GET("/mail", s.handleMailList)
		// Plan M1: the caller's letters grouped into conversations (static route before /mail/{id}).
		r.GET("/mail/conversations", s.handleMailConversations)
		// The `agent:` addresses (设计 2026-10-22 mail-agent-address): what names can be written and
		// the resident sessions serving them. Static, so before /mail/{id}.
		r.GET("/mail/agents", s.handleMailAgents)
		r.POST("/mail/agents/{name}/end", s.handleMailAgentEnd)
		r.GET("/mail/{id}", s.handleMailGet)
		r.POST("/mail/{id}/reply", s.handleMailReply)
		r.POST("/mail/{id}/ack", s.handleMailAck)
		r.POST("/mail/{id}/cancel", s.handleMailCancel)
		r.POST("/mail/{id}/readdress", s.handleMailReaddress)
		// M8: erase secrets from a letter (and from the collection-box summaries quoting it).
		r.POST("/mail/{id}/redact", s.handleMailRedact)
		r.GET("/refs", s.handleListRefs)
		r.GET("/issues", s.handleIssueList)
		r.GET("/issues/{id}", s.handleIssueGet)

		// W1 work items: the human's "things in flight", above terminal sessions. The static
		// /digest routes are registered before the {id} ones.
		r.GET("/work-items", s.handleListWorkItems)
		r.POST("/work-items", s.handleCreateWorkItem)
		r.POST("/work-items/delete", s.handleDeleteWorkItems)
		r.POST("/work-items/capture", s.handleCaptureWorkItem)
		r.POST("/work-items/report", s.handleReportBySession)
		r.POST("/work-items/archive-auto", s.handleArchiveAutoWorkItems)
		r.GET("/work-items/requests", s.handleListAllWorkRequests)
		r.GET("/work-items/merge-suggestions", s.handleListMergeSuggestions)
		r.POST("/work-items/merge-suggestions/{n}/accept", s.handleAcceptMergeSuggestion)
		r.POST("/work-items/merge-suggestions/{n}/dismiss", s.handleDismissMergeSuggestion)
		r.GET("/work-items/summarizer", s.handleWorkSummarizerStatus)
		r.GET("/work-items/digest", s.handleWorkDigestPreview)
		r.POST("/work-items/digest", s.handleWorkDigestSend)
		r.GET("/work-items/{id}", s.handleGetWorkItem)
		r.PATCH("/work-items/{id}", s.handlePatchWorkItem)
		r.DELETE("/work-items/{id}", s.handleDeleteWorkItem)
		r.GET("/work-items/{id}/journal", s.handleListWorkJournal)
		r.POST("/work-items/{id}/journal", s.handleAddWorkJournal)
		r.GET("/work-items/{id}/sessions", s.handleListWorkSessions)
		r.POST("/work-items/{id}/sessions", s.handleAttachWorkSession)
		r.DELETE("/work-items/{id}/sessions/{sid}", s.handleDetachWorkSession)
		r.GET("/work-items/{id}/links", s.handleListWorkLinks)
		r.POST("/work-items/{id}/links", s.handleAddWorkLink)
		r.DELETE("/work-items/{id}/links", s.handleRemoveWorkLink)
		r.POST("/work-items/{id}/to-todo", s.handleWorkToTodo)
		r.GET("/work-items/{id}/dispatch-targets", s.handleWorkDispatchTargets)
		r.POST("/work-items/{id}/dispatch", s.handleWorkDispatch)
		r.POST("/work-items/{id}/merge", s.handleMergeWorkItems)
		r.POST("/work-items/{id}/split", s.handleSplitWorkItem)
		r.POST("/work-items/{id}/report", s.handleReportWorkItem)
		r.POST("/work-items/{id}/report-request", s.handleWorkReportRequest)
		r.GET("/work-items/{id}/requests", s.handleListWorkRequests)
		r.POST("/work-items/{id}/summarize", s.handleWorkSummarize)
		r.POST("/work-items/{id}/merge-suggestions", s.handleAddMergeSuggestion)
		r.POST("/work-items/{id}/suggestions/{field}/accept", s.handleAcceptWorkSuggestion)
		r.POST("/work-items/{id}/suggestions/{field}/dismiss", s.handleDismissWorkSuggestion)
		r.GET("/work-items/{id}/stage", s.handleGetStage)
		r.GET("/work-items/stages", s.handleListStages)
		r.POST("/work-items/{id}/stage", s.handleStartStage)
		r.POST("/work-items/stage", s.handleStartStageByIssue)
		r.POST("/work-items/{id}/stage/done", s.handleStageDone)
		r.POST("/work-items/{id}/stage/back", s.handleStageBack)
		r.POST("/work-items/{id}/stage/blocked", s.handleStageBlocked)
		r.POST("/work-items/{id}/stage/approve", s.handleStageApprove)
		r.POST("/work-items/{id}/stage/finish", s.handleStageFinish)
		r.POST("/work-items/{id}/stage/drop", s.handleStageDrop)
		r.POST("/work-items/{id}/stage/level", s.handleStageLevel)
		r.GET("/work-items/{id}/stage/report", s.handleStageReport)
		r.GET("/work-items/{id}/stage/history", s.handleStageHistory)
		r.GET("/work-items/{id}/stage/brief", s.handleStageBrief)
		r.POST("/work-items/{id}/stage/dispatch", s.handleStageDispatch)
		r.GET("/work-items/stages/report", s.handleStagesReport)
		r.GET("/work-items/{id}/annotations", s.handleItemAnnotations)
		r.GET("/work-items/{id}/review-rounds", s.handleReviewRounds)
		r.GET("/work-items/{id}/doc-diff", s.handleItemDocDiff)
		r.POST("/work-items/{id}/review-feedback", s.handleStageFeedback)

		r.POST("/decisions", s.handleAskDecision)
		r.GET("/decisions", s.handleListDecisions)
		r.GET("/decisions/{id}", s.handleGetDecision)
		r.POST("/decisions/{id}/answer", s.handleAnswerDecision)

		// P9 running-job two-way interactions.
		r.POST("/jobs/{id}/attach-ticket", s.handleAttachTicket)
		r.POST("/ws-ticket", s.handleWSTicket)
		r.POST("/jobs/{id}/interactions", s.handleCreateInteraction)
		r.GET("/jobs/{id}/interactions", s.handleListInteractions)
		r.POST("/jobs/{id}/interactions/{interaction_id}/answer", s.handleAnswerInteraction)
		// y5wt: 通用 sup marks a pending interaction needs_human (高危/拿不准 → 留给人).
		r.POST("/jobs/{id}/interactions/{interaction_id}/punt", s.handlePuntInteraction)
		// E25: cross-job pending interactions (supervisor discovery). Always mounted
		// (reads job.Service, no extra wiring); ?status=pending (default).
		r.GET("/interactions", s.handleListPendingInteractions)

		// AUTO-02 cron schedules: store a prepared JobRequest behind a cron expr.
		r.POST("/schedules", s.handleCreateSchedule)
		// The editor's cron trial run: the next few run times of an expression, nothing stored.
		r.POST("/schedules/cron-preview", s.handleCronPreview)
		r.GET("/schedules", s.handleListSchedules)
		r.GET("/schedules/{id}", s.handleGetSchedule)
		// PATCH edits the schedule in place (cron/at, title, params, enabled, timeout_sec);
		// the command / agent / runner / project are refused there on purpose (§D4).
		r.PATCH("/schedules/{id}", s.handlePatchSchedule)
		// The schedule's own event stream (schedule.run_failed…), newest first — the same
		// shape as /v1/plans/{id}/events.
		r.GET("/schedules/{id}/events", s.handleListScheduleEvents)
		r.DELETE("/schedules/{id}", s.handleDeleteSchedule)
		r.POST("/schedules/{id}/enable", s.handleEnableSchedule)
		r.POST("/schedules/{id}/disable", s.handleDisableSchedule)
		r.POST("/schedules/{id}/run-now", s.handleRunSchedule)
		// AUTO-02b: rotate the webhook secret (authenticated; enabling a schedule's
		// webhook for the first time is the same call).
		r.POST("/schedules/{id}/rotate-token", s.handleRotateScheduleToken)

		// Middleware chain order (rux runs group middlewares left-to-right, see
		// internal/core/router.go applyGroup + context.Next):
		//   1. metricsMiddleware — runs first / records LAST (it wraps c.Next), so even
		//      a 401-rejected OR 429-rate-limited request is counted in
		//      gofer_http_requests_total (E16). It does not read the caller id.
		//   2. authMiddleware — sets caller_id in the rux ctx (or aborts 401).
		//   3. workerCredentialMiddleware (gofer-hxld) — for a `worker` caller only, applies
		//      the worker whitelist of workercredential.go (or 403).
		//   4. jobCredentialMiddleware (SEC-01) — for a `job` caller only, applies the
		//      deny-by-default permission table of jobcredential.go (or 403).
		//   5. rateLimitMiddleware (E17) — MUST run AFTER auth because it keys the
		//      token-bucket on the auth-set caller_id (callerFromCtx). Only writes
		//      POST /v1/jobs|/workflows are gated (isSubmitPath); over-rate → 429.
	}, s.metricsMiddleware, s.authMiddleware, s.workerCredentialMiddleware, s.jobCredentialMiddleware, s.rateLimitMiddleware)

	// 权限设计第一批 (plan T1.4): bind every route to its declaration in authz_routes.go,
	// per route — a group middleware cannot see which route was matched. It runs after
	// authMiddleware (a route gate needs the resolved caller kind) and before the
	// handler; a route that is in neither the declaration table nor the 待迁移 list makes
	// this fail closed (see wrapRoutes).
	s.wrapRoutes(r)

	// Unmatched requests land in rux's NotFound. Anything under /v1/ is an API path:
	// it answers 404 with the API's JSON error body and never the web console, so a
	// client calling a removed or mistyped endpoint gets an error it can parse
	// instead of index.html with status 200.
	//
	// The embedded web console (static SPA shell, no auth) is the fallback for the
	// remaining paths: any other GET/HEAD falls through to it so client-side routes
	// (e.g. /board) resolve to index.html. Other unmatched requests return 404 (rux
	// routes method mismatches to NotFound too, see plan/T4 notes).
	var spa http.Handler
	if s.webEnabled {
		spa = s.resolveWebConsole(slog.Default())
	}
	r.NotFound(func(c *rux.Context) {
		if p := c.Req.URL.Path; p == "/v1" || strings.HasPrefix(p, "/v1/") {
			writeError(c, http.StatusNotFound, "not found", "no such API route: "+c.Req.Method+" "+p)
			return
		}
		// HEAD rides the GET handler (S1, 2026-09-23): a reverse proxy's
		// method probe / health check / CDN warm-up must read the same status
		// and Cache-Control a browser would get — 404ing the HEAD while GET
		// returns 200 says "this route does not exist". No body is written for
		// HEAD: net/http drops whatever the handler writes, and http.FileServer
		// skips the copy itself. Other methods stay 404.
		if m := c.Req.Method; spa == nil || (m != http.MethodGet && m != http.MethodHead) {
			http.NotFound(c.Resp, c.Req)
			return
		}
		spa.ServeHTTP(c.Resp, c.Req)
	})

	return r
}

// handleWorkerConnect authenticates the WS upgrade with the same Bearer scheme
// as /v1 but rejects with a BARE 401 (no JSON envelope, no web fallback) since a
// failed handshake is a raw HTTP rejection, then hands the upgrade to hub.Accept
// with the resolved caller id (= the token-bound worker_id). The
// allow_empty_token mode does NOT waive worker auth: a worker with no resolvable
// caller is rejected here, and even a matched empty caller is later rejected by
// hub.Accept's binding check (per-worker token is mandatory, review #1).
func (s *Server) handleWorkerConnect(c *rux.Context) {
	got, ok := bearerToken(c.Req.Header.Get("Authorization"))
	callerID, matched := "", false
	if ok {
		callerID, matched = s.lookupCaller(got)
	}
	if !matched {
		// Worker presented no/unknown bearer token: it never reaches the hub
		// register handshake. Log so a token mismatch is visible (the worker side
		// only sees the WS close).
		slog.Warn("worker auth rejected at hub upgrade", "remote", c.Req.RemoteAddr,
			"reason", "missing or unknown bearer token")
		c.Resp.WriteHeader(http.StatusUnauthorized) // bare 401, no body
		return
	}
	s.hub.Accept(c.Resp, c.Req, callerID)
}

// Handler exposes the rux router as an http.Handler (rux.Router implements
// ServeHTTP), used by httptest and by Run.
func (s *Server) Handler() http.Handler { return s.router }

// shutdownGrace bounds the graceful-shutdown drain so a stuck connection cannot
// hang the process forever (preStop / `serve stop` expect a bounded stop).
const shutdownGrace = 10 * time.Second

// RunCtx starts the HTTP server on addr and blocks until ctx is cancelled — then
// it gracefully shuts down (stop accepting new conns, drain in-flight up to
// shutdownGrace) and returns nil — or until the listener fails. http.ErrServerClosed
// from a graceful Shutdown is expected and mapped to nil. The address is logged;
// the token is never logged (plan §11).
func (s *Server) RunCtx(ctx context.Context, addr string) error {
	return s.runCtx(ctx, addr, nil)
}

// RunCtxTLS serves the same router on the historical HTTP listener and, when
// configured, an additional HTTPS listener. The HTTP endpoint remains available
// for workers and CLI clients.
func (s *Server) RunCtxTLS(ctx context.Context, addr string, tlsCfg *config.TLSConfig) error {
	return s.runCtx(ctx, addr, tlsCfg)
}

// serverReadHeaderTimeout is how long a connection may take to send its request headers: the
// guest routes face strangers, and a slow-header connection must not hold a slot forever. Bodies
// and long-lived streams are not limited by it.
const serverReadHeaderTimeout = 10 * time.Second

// newHTTPServer is the http.Server both listeners run.
func (s *Server) newHTTPServer(addr string) *http.Server {
	return &http.Server{Addr: addr, Handler: s.router, ReadHeaderTimeout: serverReadHeaderTimeout}
}

func (s *Server) runCtx(ctx context.Context, addr string, tlsCfg *config.TLSConfig) error {
	s.startedAt = time.UnixMilli(nowMillis())
	srv := s.newHTTPServer(addr)
	httpLn, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	servers := []*http.Server{srv}
	listeners := []net.Listener{httpLn}
	if tlsCfg != nil {
		if tlsCfg.Addr == "" || tlsCfg.CertFile == "" || tlsCfg.KeyFile == "" {
			_ = httpLn.Close()
			return errors.New("server.tls requires addr, cert_file and key_file")
		}
		certFile, certPathErr := config.ResolveLocalPath("server.tls.cert_file", tlsCfg.CertFile)
		if certPathErr != nil {
			_ = httpLn.Close()
			return certPathErr
		}
		keyFile, keyPathErr := config.ResolveLocalPath("server.tls.key_file", tlsCfg.KeyFile)
		if keyPathErr != nil {
			_ = httpLn.Close()
			return keyPathErr
		}
		cert, err := tls.LoadX509KeyPair(certFile, keyFile)
		if err != nil {
			_ = httpLn.Close()
			return fmt.Errorf("load server.tls certificate: %w", err)
		}
		tlsLn, err := net.Listen("tcp", tlsCfg.Addr)
		if err != nil {
			_ = httpLn.Close()
			return fmt.Errorf("listen server.tls: %w", err)
		}
		listeners = append(listeners, tls.NewListener(tlsLn, &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{cert}}))
		servers = append(servers, s.newHTTPServer(tlsCfg.Addr))
	}
	go func() {
		<-ctx.Done()
		// Hijacked WS connections are invisible to Shutdown: close the push channel first.
		if s.live != nil {
			s.live.CloseAll()
		}
		// Use a fresh (non-cancelled) ctx so Shutdown itself gets its grace window.
		shutCtx, cancel := context.WithTimeout(context.Background(), shutdownGrace)
		defer cancel()
		for _, server := range servers {
			_ = server.Shutdown(shutCtx)
		}
	}()
	fmt.Printf("gofer: listening on %s\n", addr)
	if tlsCfg != nil {
		fmt.Printf("gofer: listening on https://%s\n", tlsCfg.Addr)
	}
	errCh := make(chan error, len(servers))
	for i, server := range servers {
		ln := listeners[i]
		go func(server *http.Server, ln net.Listener) {
			errCh <- server.Serve(ln)
		}(server, ln)
	}
	err = <-errCh
	if !errors.Is(err, http.ErrServerClosed) && err != nil {
		shutCtx, cancel := context.WithTimeout(context.Background(), shutdownGrace)
		defer cancel()
		for _, server := range servers {
			_ = server.Shutdown(shutCtx)
		}
		return err
	}
	return nil
}

// Run starts the HTTP server on addr and blocks until the listener fails, with
// no graceful-shutdown signal. Retained for callers that do not manage a context.
func (s *Server) Run(addr string) error {
	return s.RunCtx(context.Background(), addr)
}
