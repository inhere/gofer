// Package sessionrelay is the session-relay domain service (SESS-01): terminal
// agent-CLI sessions (Claude Code / Codex) register themselves through their
// hooks, the web observes them, and while a session's relay switch is on the
// Stop hook posts the agent's last message as a "turn" and blocks until a human
// answers it on the web — the answer is injected back into the SAME terminal
// session via the hook's `decision: block` continuation.
//
// Turns are plan_decisions rows (kind='relay', session_id set) so the existing
// bell / decision card / lazy-expiry machinery serves them unchanged (design D3).
// The package depends only on jobstore (data layer) and is consumed by httpapi
// (entry layer), never the other way round (G022).
package sessionrelay

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/runner"
)

// Hook event names shared by Claude Code and Codex (the hook stdin
// `hook_event_name`). Notification / Interrupt are agent-specific.
const (
	EventSessionStart     = "SessionStart"
	EventUserPromptSubmit = "UserPromptSubmit"
	EventStop             = "Stop"
	EventSessionEnd       = "SessionEnd"
	EventNotification     = "Notification"
	EventInterrupt        = "Interrupt"
)

// Turn outcomes reported by WaitTurn.
const (
	TurnOpen     = "open"      // still waiting (the wait window elapsed)
	TurnAnswered = "answered"  // a human answered; Decision.Answer holds the reply
	TurnExpired  = "expired"   // decision timeout hit (lazy expiry)
	TurnRelayOff = "relay_off" // relay switched off while waiting → hook must release
)

// Sentinel errors mapped to HTTP statuses by the entry layer.
var (
	ErrUnknownSession        = errors.New("sessionrelay: unknown session")
	ErrSessionHeartbeatOwner = errors.New("sessionrelay: session heartbeat caller is not the registered owner")
	ErrUnknownTurn           = errors.New("sessionrelay: unknown turn")
	ErrNoOpenTurn            = errors.New("sessionrelay: session has no open turn")
	ErrRelayOff              = errors.New("sessionrelay: relay is off")
	ErrInvalidInput          = errors.New("sessionrelay: invalid input")
	// ErrNotHandedOff reports a release of a session that is not (or no longer)
	// taken over by a pty job: the takeover button is shown only while it is, so
	// this is a stale request rather than a no-op to hide.
	ErrNotHandedOff = errors.New("sessionrelay: session is not handed off")
)

// ReleaseByUserReturned tags a turn closed without an answer because the hook
// saw the human come back to the keyboard (SR-A5 idle auto-arm).
const ReleaseByUserReturned = "user_returned"

// ReleaseByAutoRule tags a turn closed because the auto rule that armed the wait
// stopped applying while the hook was blocked (readTurn reports relay_off).
const ReleaseByAutoRule = "auto_rule"

// ReleaseByInterrupted tags a turn closed because the terminal aborted the Stop
// hook that was blocking on it (Esc while "hook running"): nobody is waiting for
// the answer any more, whatever the relay switch says.
const ReleaseByInterrupted = "interrupted"

// Audit kinds of the relay switch: an automatic on → auto demotion (the human typed in
// the terminal) and an explicit set from the CLI / web. RelayDemotedAt compares them.
const (
	AuditRelayAutoDemoted = "session.relay_auto_demoted"
	AuditRelaySet         = "session.relay_set"
)

// RelayDemotedAt is when the session's `on` switch last fell back to `auto` because the
// human typed in the terminal, or 0 when that is not the current story: the mode is
// not auto, there was no demotion, or someone set the switch explicitly afterwards.
func (s *Service) RelayDemotedAt(a jobstore.AgentSession) int64 {
	if a.RelayMode != jobstore.RelayModeAuto {
		return 0
	}
	demoted, ok, err := s.store.LatestAuditEvent(AuditRelayAutoDemoted, a.SessionID)
	if err != nil || !ok {
		return 0
	}
	if set, ok, err := s.store.LatestAuditEvent(AuditRelaySet, a.SessionID); err == nil && ok && set.ID > demoted.ID {
		return 0
	}
	return demoted.At
}

// Wait reasons: why a Stop waits for a web reply, reported to the hook so it
// can log/pick its poll cadence (R2). "" = it does not wait at all.
const (
	// WaitModeOn is the human's explicit switch: every Stop waits.
	WaitModeOn = "mode_on"
	// WaitIdleProbe is the keyboard idle rule: the hook's system input reading
	// reached the threshold, and the wait is released when it drops back.
	WaitIdleProbe = "idle_probe"
	// WaitTurnAge is the fallback for a terminal that cannot be probed at all
	// (containers without X11): enough time passed since the last HUMAN input in
	// this session, and the wait is released by the next human-input event
	// (Esc / typing) rather than by a reading.
	WaitTurnAge = "turn_age"
)

// Notifier is the outbound-notification seam (OBS-07a). The relay knows WHEN a
// human is needed; it must not know about webhooks, IM adapters or config — the
// entry layer injects an implementation (job.Service). nil = no notification.
type Notifier interface {
	NotifySessionAttention(sessionID, projectKey, title, detail string)
	// NotifySessionHandedOff is path B (design §9.1 B): the session was taken over
	// by a pty job, so the conversation continues there — the human who was about
	// to answer on their phone needs the new address, not another reply box.
	NotifySessionHandedOff(sessionID, projectKey, title, jobID string)
	// NotifySessionTakeoverReleased is its DUAL (SUP-02 R1): the takeover job
	// reached a terminal state and the session is back with its original terminal.
	// reason says why the job ended ("job_done" / "job_failed" / …), so a human
	// who was told the conversation had moved learns it can come back.
	NotifySessionTakeoverReleased(sessionID, projectKey, title, jobID, reason string)
}

// WorkHook is the work-item seam (W1): the relay knows when a HUMAN typed a prompt in a
// session, the work service turns the first one into an auto draft work item. nil = no
// work items. It must not block or fail the hook call.
type WorkHook interface {
	OnHumanPrompt(a jobstore.AgentSession, prompt string)
	// OnSessionBeat reports an applied hook heartbeat: the store does not announce those,
	// yet a Stop / prompt beat changes whether the person is being waited for.
	OnSessionBeat(a jobstore.AgentSession)
}

// Service owns the relay rules on top of the store.
type Service struct {
	store    *jobstore.Store
	notifier Notifier
	workHook WorkHook
	// AutoOffOnPrompt drops an explicit `on` switch back to `auto` when the
	// human types in the terminal (UserPromptSubmit): they are back at the
	// keyboard (design D6, R1). A reply injected by the hook does NOT raise a
	// human UserPromptSubmit, so web replies never trip it. Default true.
	AutoOffOnPrompt bool
	// AutoArmIdleSec is the keyboard idle auto-arm threshold in seconds
	// (session.auto_relay_idle_sec, SR-A5): a session whose last reported system
	// input idle is at least this long behaves as if its relay switch were on,
	// even though the human never flipped it. 0 = this criterion disabled. Set
	// once at construction from config.
	AutoArmIdleSec int
	// AutoArmTurnSec is the turn-age fallback threshold in seconds
	// (session.auto_relay_turn_sec, R2): on a terminal where the idle probe does
	// not work at all (idle_sec stays -1 — a Linux container with no X11), a
	// session that has seen no HUMAN input for this long waits anyway. 0 = this
	// criterion disabled. Set once at construction from config.
	AutoArmTurnSec int
	// SkipWhenSupervising is the SUP-01 D gate
	// (session.auto_relay_skip_when_supervising): while the session's caller has
	// jobs in flight, `auto` does not arm the relay at all — the person behind
	// that caller is watching the job, and an armed Stop would block the hook (and
	// the job's completion notice) until they came back. False (the zero value)
	// keeps the pre-D behaviour; config turns it ON by default. `on`/`off` are
	// never affected. Set once at construction from config.
	SkipWhenSupervising bool
	// SupervisingWindowSec is how far back the gate looks for the caller's live
	// jobs (session.supervising_window_sec); 0 = no window. Set with
	// SkipWhenSupervising.
	SupervisingWindowSec int
	// StopJobWait is session.stop_job_wait (gofer-rhux): what a Stop hook does about
	// the session's WATCHED JOBS — away (default) / always / never. It is carried
	// here only to reach the hook: the hook decides (it owns the keyboard reading),
	// the field travels on every session response so a container hook with no config
	// file of its own still obeys the operator's setting. Set once at construction
	// from config, hot-reloaded through the same setter as the rest of the block.
	StopJobWait string
	// subagents tracks the running sub-agents per session (subagent.go);
	// waitOnSec / waitAutoSec are the Stop-wait budgets (atomic, hot-reloaded).
	subagents   subagentTracker
	waitOnSec   int64
	waitAutoSec int64
	// pollInterval is how often WaitTurn re-reads the decision while blocking.
	pollInterval time.Duration
	nowFn        func() time.Time
	// injector runs the internal exec jobs of path A (deliver.go, design §9.1 A).
	// nil = no executor wired: Deliver reports no_runner instead of pretending.
	injector Injector
	// takeoverer plans and submits path B's interactive resume jobs (deliver.go,
	// design §9.1 B). nil = no executor wired: a takeover reports no_runner.
	takeoverer Takeoverer
	// injectProbe reads an injection job's current state (deliver.go): a delivery that
	// outlived the synchronous wait window is written back when its job ends. nil = no
	// probe wired: such a delivery stays 「送达中」 (see InjectProbe).
	injectProbe InjectProbe
	// pendingDeliveries remembers which session's outbox a delivery job that outlived
	// the wait window belongs to, so the host's terminal hook can write the outcome
	// back (ReconcileDeliveryJob). Bounded — only timed-out deliveries land here, and
	// every entry is dropped when its job ends.
	pendingMu         sync.Mutex
	pendingDeliveries []pendingDelivery
	// injectCommands is the foreground-process whitelist of path A
	// (session.inject_commands); empty keeps DefaultInjectCommands.
	injectCommands []string
	// refusedMu / refusedLogged are the rate limit of the "a report was refused
	// because another caller owns this session" warning (gofer-eh53): a hook beats
	// on every event, so an unfixed token split would otherwise fill the server log.
	// Keyed by session + refused caller, one line per RefusedLogWindow.
	refusedMu     sync.Mutex
	refusedLogged map[string]time.Time
	// jobEnd is the bounded retry queue of job-end notices (notify_retry.go).
	jobEnd jobEndRetry
	// agentInject returns an agent's own inject_process names (nil = none wired).
	agentInject func(agentKey string) []string
	// agentGuard returns an agent's input-area recognition rules for the terminal
	// delivery guard (nil = no guard wired: nothing is captured before typing).
	agentGuard       func(agentKey string) InjectGuardRules
	deliverPlan      func(agentKey, sessionID, text string) CommandPlan
	takeoverAliveSec int
	// restricted reports whether this deployment gives any caller a ceiling (see
	// ceiling_origin.go). nil = nobody is restricted.
	restricted       func() bool
	messagingMu      sync.Mutex
	messagingLocks   map[string]*sync.Mutex
	messengerSlots   map[string]chan struct{}
	messenger        Messenger
	messagingEnabled bool
	messengerCommand string
	messengerTimeout time.Duration
	messengerIdle    time.Duration
	// languageFor answers the language of the text gofer generates for a session
	// of a project: the project's language, else the server's
	// (config.LanguageFor, design 2026-10-27-i18n-design.md §3). nil = the
	// DEPRECATED default, which is what a bare test service reads.
	languageFor func(project string) i18n.Lang
	// stateMu / stateSeen are the state memory behind session.state_changed
	// (log_events.go): the last state this process observed per session.
	stateMu   sync.Mutex
	stateSeen map[string]stateStamp
	// onLive is the came-back hook (live_hook.go): a session the store just moved out of
	// offline / ended, or that this process has never seen, can take a message again.
	onLive atomic.Pointer[liveHookFunc]
}

// SetLanguageFor injects the config's language resolution (config.LanguageFor):
// the language of every text this service sends into a session.
func (s *Service) SetLanguageFor(f func(project string) i18n.Lang) { s.languageFor = f }

// lang is the language of the text this service writes for a session of project.
func (s *Service) lang(project string) i18n.Lang {
	if s.languageFor == nil {
		return i18n.Default
	}
	return i18n.Resolve(s.languageFor(project))
}

// NewService builds the relay service over the shared job store.
func NewService(store *jobstore.Store) *Service {
	return &Service{
		store: store, AutoOffOnPrompt: true, pollInterval: 500 * time.Millisecond, nowFn: time.Now,
		StopJobWait:    config.StopJobWaitAway,
		injectCommands: DefaultInjectCommands(), messagingLocks: make(map[string]*sync.Mutex),
		messagingEnabled: true, messengerCommand: "claude", messengerTimeout: 90 * time.Second, messengerIdle: 10 * time.Minute,
		messengerSlots: make(map[string]chan struct{}),
	}
}

// RefusedLogWindow is how often one (session, refused caller) pair is reported on
// the server log. The refusal itself is recorded on the session every time — this
// only bounds the log noise while the operator fixes the token.
const RefusedLogWindow = 10 * time.Minute

// maxRefusedLogged bounds the rate-limit table, so a long-lived server cannot grow
// it with one entry per (session, wrong caller) pair forever.
const maxRefusedLogged = 512

// noteRefusedOwner warns (rate-limited) that a hook reported for a session that
// belongs to somebody else — the state the token split of gofer-eh53 leaves
// behind: the report is refused (correctly) and, without this line, nobody can
// tell why the session stopped moving. The refusal is on the row too
// (RefusedCallerID); this is what an operator reading the server log sees.
func (s *Service) noteRefusedOwner(a jobstore.AgentSession, caller string) {
	caller = strings.TrimSpace(caller)
	if a.SessionID == "" || caller == "" || caller == a.CallerID {
		return
	}
	now := s.now()
	key := a.SessionID + "\x00" + caller
	s.refusedMu.Lock()
	if s.refusedLogged == nil {
		s.refusedLogged = make(map[string]time.Time)
	}
	if last, ok := s.refusedLogged[key]; ok && now.Sub(last) < RefusedLogWindow {
		s.refusedMu.Unlock()
		return
	}
	if len(s.refusedLogged) >= maxRefusedLogged {
		for k, at := range s.refusedLogged {
			if now.Sub(at) >= RefusedLogWindow {
				delete(s.refusedLogged, k)
			}
		}
	}
	s.refusedLogged[key] = now
	s.refusedMu.Unlock()
	slog.Warn("sessionrelay: refused a session report from a caller that does not own it",
		"session_id", a.SessionID, "owner", a.CallerID, "refused_caller", caller,
		"hint", "an admin can hand the session over: gofer session owner <session> "+caller)
}

// SetSessionOwner hands a session to another authenticated caller (gofer-eh53):
// the admin's way out of the token split, where a terminal's hook now reports as a
// caller the session never belonged to. The entry layer decides WHO may do it; the
// store does the write atomically — the hand-over and the revoke of the session's own
// grants happen in ONE transaction (design §4). from names the previous owner
// ("" = ownerless); by names the caller performing the hand-over.
func (s *Service) SetSessionOwner(sid, callerID, by string) (a jobstore.AgentSession, from string, err error) {
	a, from, ok, err := s.store.TransferAgentSessionOwner(sid, callerID, by)
	if err != nil {
		return jobstore.AgentSession{}, "", err
	}
	if !ok {
		return jobstore.AgentSession{}, "", ErrUnknownSession
	}
	return a, from, nil
}

// SetWorkHook injects the work-item hook (see WorkHook). Safe to leave unset.
func (s *Service) SetWorkHook(h WorkHook) { s.workHook = h }

// SetNotifier injects the outbound notifier (see Notifier). Safe to leave unset:
// the relay then simply sends no notifications.
func (s *Service) SetNotifier(n Notifier) { s.notifier = n }

// SetPollInterval overrides the WaitTurn re-read cadence (tests).
func (s *Service) SetPollInterval(d time.Duration) {
	if d > 0 {
		s.pollInterval = d
	}
}

// WaitReason answers "does a Stop on this session wait for a web reply, and
// why" — the single place the relay's rules live (R1/R2). "" means it does not
// wait; otherwise the value is one of WaitModeOn / WaitIdleProbe / WaitTurnAge.
//
//   - `on`: the human's explicit switch, authoritative over every rule below.
//   - `off`: never.
//   - `auto`: nothing at all while the caller still has live jobs (SUP-01 D, see
//     SkipWhenSupervising); else the idle probe when it WORKED (idle >= 0) — a
//     machine where the human is demonstrably at the keyboard or away is not
//     second-guessed by the turn-age clock — else, on a terminal that cannot be
//     probed at all (containers without X11 keep reporting -1), the time since
//     the last HUMAN input in this session: last_human_at == 0 means no human was
//     ever seen and is not evidence of absence.
func (s *Service) WaitReason(a jobstore.AgentSession) string {
	reason, _ := s.waitDecision(a)
	return reason
}

// WaitDecision is WaitReason plus the one-line explanation of a NON-waiting
// session ("supervising 2 jobs"): the web shows it next to the relay switch, and
// the hook logs it, so "why did my Stop not wait" is answerable without reading
// the store. One lookup, so a caller that needs both does not count jobs twice.
func (s *Service) WaitDecision(a jobstore.AgentSession) (reason, detail string) {
	return s.waitDecision(a)
}

// PermissionWaitReason is WaitReason for a terminal PERMISSION prompt: the same rules
// minus the SUP-01 D supervising gate. That gate keeps a Stop from parking while the
// caller watches live jobs / sub-agents; a permission dialog already blocks the
// terminal whatever we decide, so mirroring it to the web (and waiting on it) costs
// the supervisor nothing and is the only way they can answer it while away. Used on
// every permission path: open, wait (readTurn) and the idle-probe release.
func (s *Service) PermissionWaitReason(a jobstore.AgentSession) string {
	reason, _ := s.waitDecisionGated(a, false)
	return reason
}

func (s *Service) waitDecision(a jobstore.AgentSession) (reason, detail string) {
	return s.waitDecisionGated(a, true)
}

// waitDecisionGated is the relay policy; supervising=false skips the SUP-01 D gate.
func (s *Service) waitDecisionGated(a jobstore.AgentSession, supervising bool) (reason, detail string) {
	// A handed-off session belongs to the takeover process (design §9.1 B): the
	// original terminal's relay is over — no switch, no idle rule, no turn-age
	// fallback may arm a Stop there again, or two processes would write one CLI
	// session.
	if a.State == jobstore.SessionHandedOff {
		return "", ""
	}
	switch a.RelayMode {
	case jobstore.RelayModeOn:
		return WaitModeOn, ""
	case jobstore.RelayModeOff:
		return "", ""
	}
	if supervising {
		if d, ok := s.supervisingDetail(a); ok {
			return "", d
		}
	}
	if s.AutoArmIdleSec > 0 && a.IdleSec >= 0 {
		if a.IdleSec >= int64(s.AutoArmIdleSec) {
			return WaitIdleProbe, ""
		}
		return "", ""
	}
	if s.AutoArmTurnSec > 0 && a.LastHumanAt > 0 {
		if s.nowFn().Unix()-a.LastHumanAt >= int64(s.AutoArmTurnSec) {
			return WaitTurnAge, ""
		}
	}
	return "", ""
}

// supervisingDetail applies the SUP-01 D gate (bd h-aii-s2v4): the caller behind
// this session still has jobs in flight, so the person (or supervisor agent)
// driving it is watching that work — an armed Stop would park the hook until they
// come back, and the job's completion notice would never reach them. ok=false
// means the gate does not apply (knob off, no caller to judge by, or nothing
// live), and the ordinary auto rules decide.
//
// A store failure is deliberately read as "not supervising": the gate exists to
// save the human a manual unblock, never to change what a Stop does on its own,
// so a broken lookup must fall back to the previous behaviour (logged, not
// silently swallowed).
func (s *Service) supervisingDetail(a jobstore.AgentSession) (string, bool) {
	if !s.SkipWhenSupervising {
		return "", false
	}
	// Running sub-agents (N1 §C) supervise on their own: no caller identity needed.
	// Watches are deliberately not part of this gate (Stop behaviour is unchanged).
	v := s.Supervision(a)
	n, subs := v.Jobs, v.Subagents
	switch {
	case n == 0 && subs == 0:
		return "", false
	case subs == 0:
		return fmt.Sprintf("supervising %d jobs", n), true
	case n == 0:
		return fmt.Sprintf("supervising %d subagents", subs), true
	}
	return fmt.Sprintf("supervising %d jobs, %d subagents", n, subs), true
}

// AutoArmed reports whether the KEYBOARD IDLE rule alone arms this session (the
// human has been away for >= AutoArmIdleSec, measured by the last reading the
// hook reported). It is the `auto_armed` the web renders as "auto (idle 12m)".
func (s *Service) AutoArmed(a jobstore.AgentSession) bool {
	return s.WaitReason(a) == WaitIdleProbe
}

// RegisterInput is the SessionStart / first-contact registration.
type RegisterInput struct {
	SessionID  string
	Agent      string
	ProjectKey string
	Runner     string
	Cwd        string
	Title      string
	Transcript string
	TmuxPane   string
	Event      string
	// CallerID is the authenticated caller the entry layer stamped on this
	// request (SUP-01 D / bd h-aii-esus): the session's owner. "" when the server
	// has no token configured. It is recorded on first contact and never
	// overwritten by a later registration or beat.
	CallerID       string
	PeerName       string
	PeerNameSource string
	PeerStatus     string
	PeerMessaging  bool
	// PeerSocket is the session's own messaging endpoint (the hook's
	// messagingSocketPath). The HTTP hook path validates it before storing
	// (RegisterForOwner); "" means no address, i.e. the name path.
	PeerSocket string
}

// Register upserts a session (see jobstore.UpsertAgentSession for the merge
// rules). Agent is required on first contact. A SessionStart stamps
// last_human_at: launching the agent is a human act, and it is the anchor the
// turn-age fallback measures from (R2).
func (s *Service) Register(in RegisterInput) (jobstore.AgentSession, error) {
	a, _, err := s.register(in, false)
	return a, err
}

// RegisterForOwner is the HTTP hook path: an existing non-empty owner can only
// refresh its own registration. The store performs this check atomically with
// the upsert so two first registrations cannot race to transfer a session.
func (s *Service) RegisterForOwner(in RegisterInput) (jobstore.AgentSession, bool, error) {
	in.PeerSocket = checkPeerSocket(in.SessionID, in.PeerSocket)
	return s.register(in, true)
}

func (s *Service) register(in RegisterInput, enforceOwner bool) (jobstore.AgentSession, bool, error) {
	if strings.TrimSpace(in.SessionID) == "" {
		return jobstore.AgentSession{}, false, fmt.Errorf("%w: session_id required", ErrInvalidInput)
	}
	agent := strings.ToLower(strings.TrimSpace(in.Agent))
	if agent == "" {
		if _, ok, _ := s.store.GetAgentSession(in.SessionID); !ok {
			return jobstore.AgentSession{}, false, fmt.Errorf("%w: agent required", ErrInvalidInput)
		}
	}
	humanAt := int64(0)
	if in.Event == EventSessionStart {
		humanAt = s.nowFn().Unix()
	}
	stored := jobstore.AgentSession{
		SessionID: in.SessionID, Agent: agent, ProjectKey: in.ProjectKey, Runner: in.Runner,
		Cwd: in.Cwd, Title: in.Title, Transcript: in.Transcript, TmuxPane: in.TmuxPane,
		LastEvent: in.Event, LastHumanAt: humanAt, CallerID: in.CallerID,
		PeerName: in.PeerName, PeerNameSource: in.PeerNameSource, PeerStatus: in.PeerStatus, PeerMessaging: in.PeerMessaging,
		PeerSocket: in.PeerSocket,
	}
	var a jobstore.AgentSession
	var allowed bool
	var err error
	// A registration is a session's own announcement that it is here: it is the canonical
	// "this terminal is up again" moment (a resumed CLI re-registers with SessionStart).
	// The state it is leaving is read before the write, because the store's upsert does not
	// report it back (live_hook.go).
	prior, priorSeen := s.cameBackBefore(in.SessionID, jobstore.SessionRunning)
	if enforceOwner {
		a, allowed, err = s.store.UpsertAgentSessionForOwner(stored)
	} else {
		a, err = s.store.UpsertAgentSession(stored)
		allowed = err == nil
	}
	if err != nil || !allowed {
		if err == nil {
			s.noteRefusedOwner(a, in.CallerID)
		}
		return a, allowed, err
	}
	// A hook that starts mid-session registers with the prompt that triggered it.
	if err == nil && s.workHook != nil && in.Event == EventUserPromptSubmit && strings.TrimSpace(in.Title) != "" {
		s.workHook.OnHumanPrompt(a, in.Title)
	}
	s.noteStateChange(a, in.Event)
	s.noteCameBack(in.SessionID, prior, a.State, priorSeen)
	return a, true, nil
}

// HeartbeatInput is a per-event update. State "" derives from Event via
// DefaultState; LastMessage is the agent's last assistant text (Stop).
type HeartbeatInput struct {
	Event       string
	State       string
	LastMessage string
	Title       string
	// Injected marks a UserPromptSubmit raised by gofer's own delivered text (a
	// system message, or a person's web reply the relay typed into the terminal):
	// it must NOT auto-off relay — the human is still on the web, not at the
	// keyboard.
	Injected bool
	// IdleSec is the hook's system input idle reading (SR-A5, -1 = unknown). nil
	// = this event carried none, so the stored reading stays.
	IdleSec *int64
	// CallerID is the authenticated caller of this beat. It FILLS an owner-less
	// session (registered by a hook that predates the column, or before a token
	// was configured) on the same write; a session that already has an owner keeps
	// it — ownership is decided at first contact, never taken over by a later beat.
	CallerID       string
	PeerName       string
	PeerNameSource string
	PeerStatus     string
	PeerMessaging  *bool
	// PeerSocket follows PeerMessaging: nil = this beat carried no address news,
	// a pointer to "" clears the stored address. Validated on the HTTP hook path.
	PeerSocket    *string
	ProgressText  string
	ProgressAt    int64
	ClearProgress bool
	// Cwd is the hook's current directory, recorded as last_cwd for display only.
	Cwd string
	// SubagentID / SubagentDelta ride SubagentStart (+1) / SubagentStop (-1)
	// beats: the sub-agent's id (dedupe key, may be empty) and the count change.
	SubagentID    string
	SubagentDelta int
	// UsageDelta is the token usage read from the transcript since the hook's last
	// report (N2 §A); it is ADDED to the session's total.
	UsageDelta *runner.SessionUsage
	// StopParkSec (gofer-fv6a) is how long the Stop hook is about to PARK, waiting on
	// this session's watched jobs: the hook announces the park it is entering (its
	// remaining --wait budget). nil = this beat says nothing about a park.
	StopParkSec *int
	// DeferPermissionAttentionFor lets PermissionRequest skip raising attention,
	// writing LastMessage and notifying while permission hooks decide it.
	DeferPermissionAttentionFor func(projectKey string) bool
}

// DefaultState maps a hook event to the session state it implies when the
// caller does not choose one. Unknown events keep the current state ("").
func DefaultState(event string) string {
	switch event {
	case EventSessionStart, EventUserPromptSubmit:
		return jobstore.SessionRunning
	case EventStop, EventInterrupt:
		return jobstore.SessionIdle
	case EventSessionEnd:
		return jobstore.SessionEnded
	case EventNotification, EventPermissionRequest:
		return jobstore.SessionNeedsAttention
	}
	return ""
}

// Heartbeat applies a hook event to the session and returns the updated row
// (its WaitReason is what the Stop hook keys on). A UserPromptSubmit typed by a
// HUMAN demotes an explicit `on` switch back to `auto` when AutoOffOnPrompt is
// set, and releases any wait the automatic rules had armed (R1/R2). Unknown
// session → ErrUnknownSession (the hook then registers and retries; hooks may
// start mid-session after an upgrade).
func (s *Service) Heartbeat(sid string, in HeartbeatInput) (jobstore.AgentSession, error) {
	return s.heartbeat(sid, in)
}

// HeartbeatForOwner is the authenticated HTTP hook path. It pins an ownerless
// legacy row before any event side effect, and rejects caller-less / foreign
// beats. Trusted in-process Heartbeat keeps its historical behavior.
func (s *Service) HeartbeatForOwner(sid string, in HeartbeatInput) (jobstore.AgentSession, error) {
	if strings.TrimSpace(in.CallerID) == "" {
		if _, ok, err := s.store.GetAgentSession(sid); err != nil {
			return jobstore.AgentSession{}, err
		} else if !ok {
			return jobstore.AgentSession{}, ErrUnknownSession
		}
		return jobstore.AgentSession{}, ErrSessionHeartbeatOwner
	}
	a, claimed, err := s.store.ClaimAgentSessionOwner(sid, in.CallerID)
	if err != nil {
		return jobstore.AgentSession{}, err
	}
	if a.SessionID == "" {
		return jobstore.AgentSession{}, ErrUnknownSession
	}
	if !claimed {
		s.noteRefusedOwner(a, in.CallerID)
		return jobstore.AgentSession{}, ErrSessionHeartbeatOwner
	}
	if in.PeerSocket != nil {
		socket := checkPeerSocket(sid, *in.PeerSocket)
		in.PeerSocket = &socket
	}
	return s.heartbeat(sid, in)
}

func (s *Service) heartbeat(sid string, in HeartbeatInput) (jobstore.AgentSession, error) {
	state := in.State
	if state == "" {
		state = DefaultState(in.Event)
	}
	// A prompt the human typed, or a terminal interrupt, PROVES they are back.
	// An injected prompt is our own continuation: the human is on the web, still
	// away, and nothing below may treat it as a return.
	human := in.Event == EventUserPromptSubmit && !in.Injected
	if human || in.Event == EventInterrupt {
		if human && s.AutoOffOnPrompt {
			if prev, ok, _ := s.store.GetAgentSession(sid); ok && prev.RelayMode == jobstore.RelayModeOn {
				if _, err := s.SetRelayMode(sid, jobstore.RelayModeAuto); err != nil && !errors.Is(err, ErrUnknownSession) {
					return jobstore.AgentSession{}, err
				} else if err == nil {
					// Leave a trace, so the CLI / web can say why `on` turned into `auto`.
					_, _ = s.store.AppendAuditEvent(AuditRelayAutoDemoted, sid, "hook", "{}")
				}
			}
		}
		if err := s.releaseAutoTurns(sid, in.Event == EventInterrupt); err != nil {
			return jobstore.AgentSession{}, err
		}
	}
	// The terminal moved on: a permission prompt still mirrored on the web is gone.
	if settlesPermissions(in.Event) {
		if _, err := s.releasePermissions(sid, "", ReleaseByTerminal); err != nil {
			return jobstore.AgentSession{}, err
		}
	}
	// The prompt summary ("需要授权：Bash `…`") came from the hook, which redacts; scrub it
	// again here so an old / third-party hook cannot store a credential either.
	if in.Event == EventPermissionRequest {
		in.LastMessage = redactPermissionText(in.LastMessage)
	}
	// A sub-agent beat is bookkeeping, not a session event: keep last_event.
	subagentBeat := in.Event == EventSubagentStart || in.Event == EventSubagentStop
	// Silent beats prove the CLI is alive but not that anybody is working: the idle
	// reminder Notification and the away summary's SubagentStop arrive AFTER a Stop and
	// refreshed last_seen_at, which postponed every idle wake by minutes (gofer-sera).
	silentBeat := in.Event == EventNotification || in.Event == EventSubagentStop
	touchEvent := in.Event
	if subagentBeat {
		touchEvent = ""
	}
	// Read the prior state only when this beat could raise attention, so the
	// common path (Stop / prompt) keeps its single write.
	prevState, prevMsg := "", ""
	if state == jobstore.SessionNeedsAttention {
		if prev, ok, _ := s.store.GetAgentSession(sid); ok {
			prevState, prevMsg = prev.State, prev.LastMessage
			// Claude Code follows a PermissionRequest with its generic "Claude needs
			// your permission" Notification a few seconds later: keep the precise
			// "需要授权：Bash `…`" message (and do not notify twice).
			if in.Event == EventNotification && prev.LastEvent == EventPermissionRequest &&
				prev.State == jobstore.SessionNeedsAttention {
				in.LastMessage = ""
			}
			if in.Event == EventPermissionRequest && in.DeferPermissionAttentionFor != nil &&
				in.DeferPermissionAttentionFor(prev.ProjectKey) {
				state, in.LastMessage = "", ""
			}
		}
	}
	// The state this beat is about to move the session OUT of: it decides whether the beat is a
	// comeback (live_hook.go), and the store's write does not report it back.
	cameBackPrior, cameBackSeen := s.cameBackBefore(sid, state)
	a, ok, err := s.store.TouchAgentSession(sid, jobstore.SessionHeartbeat{
		Event: touchEvent, State: state, LastMessage: in.LastMessage, Title: in.Title,
		IdleSec: in.IdleSec, HumanInput: human, CallerID: in.CallerID,
		PeerName: in.PeerName, PeerNameSource: in.PeerNameSource, PeerStatus: in.PeerStatus, PeerMessaging: in.PeerMessaging,
		PeerSocket:   in.PeerSocket,
		ProgressText: in.ProgressText, ProgressAt: in.ProgressAt, ClearProgress: in.ClearProgress,
		Cwd: in.Cwd, Silent: silentBeat,
		// gofer-fv6a: the Stop hook announces the park it is entering, and a human-input
		// event means the terminal is back at the person, so nothing is parked any more.
		StopParkUntil: stopParkUntil(s.now().Unix(), in, human || in.Event == EventInterrupt || in.Event == EventSessionEnd),
	})
	if err != nil {
		return jobstore.AgentSession{}, err
	}
	if !ok {
		return jobstore.AgentSession{}, ErrUnknownSession
	}
	if in.UsageDelta != nil && !in.UsageDelta.Empty() {
		// A usage failure must not fail the beat: the hook would retry and the session
		// state side effects above would repeat. Lose the delta, keep the heartbeat.
		if _, err := s.store.AddSessionUsage(sid, *in.UsageDelta); err != nil {
			slog.Warn("sessionrelay: add session usage failed", "session_id", sid, "err", err)
		} else if fresh, ok, err := s.store.GetAgentSession(sid); err == nil && ok {
			a = fresh
		}
	}
	if subagentBeat {
		// After the beat is known to land (an unknown session is retried by the hook
		// after registering, and must not be counted twice).
		if err := s.noteSubagent(sid, in); err != nil {
			return jobstore.AgentSession{}, err
		}
		if fresh, ok, err := s.store.GetAgentSession(sid); err == nil && ok {
			a = fresh
		}
	}
	if in.Event == EventSessionStart || in.Event == EventSessionEnd {
		s.subagents.clear(sid)
	}
	if clearsSubagentRelease(in.Event) {
		s.subagents.clearReleased(sid)
	}
	if in.Event == EventStop {
		s.ClaimSupervisedJobs(a)
	}
	if in.Event == EventSessionEnd {
		if err := s.store.ClearSessionJobWatches(sid); err != nil {
			return jobstore.AgentSession{}, err
		}
	}
	// The hook only sends a title on a prompt a human typed (never an injected one), so
	// a title here is "the person just asked something": the first one drafts a work item.
	if s.workHook != nil {
		if human && strings.TrimSpace(in.Title) != "" {
			s.workHook.OnHumanPrompt(a, in.Title)
		}
		s.workHook.OnSessionBeat(a)
	}
	// Needs attention while relayed: tell the human their session is blocked on a
	// terminal dialog. An agent re-raises the SAME notification while it waits, so
	// suppress identical repeats — but a different prompt raised while still
	// waiting is a new thing to know about, and must not be swallowed.
	if s.notifier != nil && s.WaitReason(a) != "" && a.State == jobstore.SessionNeedsAttention {
		fresh := prevState != jobstore.SessionNeedsAttention ||
			(in.LastMessage != "" && in.LastMessage != prevMsg)
		if fresh {
			s.notifier.NotifySessionAttention(sid, a.ProjectKey, a.Title, in.LastMessage)
		}
	}
	s.noteStateChange(a, in.Event)
	s.noteCameBack(sid, cameBackPrior, a.State, cameBackSeen)
	return a, nil
}

// stopParkUntil resolves the Stop-park deadline this beat carries (gofer-fv6a):
// the deadline the hook announced (now + StopParkSec), 0 when the beat proves the
// terminal is not parked any more (a human input, an interrupt, the session end),
// and nil when the beat says nothing about a park.
func stopParkUntil(now int64, in HeartbeatInput, cleared bool) *int64 {
	var until int64
	switch {
	case in.StopParkSec != nil:
		if sec := *in.StopParkSec; sec > 0 {
			until = now + int64(sec)
		}
	case cleared:
	default:
		return nil
	}
	return &until
}

// StopHookParked reports whether this session's Stop hook announced a park on its
// watched jobs that is still running at now (see jobstore.AgentSession.StopParkUntil).
// While it is, the hook — not the messenger — is the channel that reaches the agent.
func StopHookParked(a jobstore.AgentSession, now int64) bool {
	return a.StopParkUntil > now
}

// releaseAutoTurns closes the session's OPEN turns because a human-input event
// just arrived (R2): the turn-age fallback has no keyboard probe, so "the human
// typed / interrupted" IS the evidence they are back, and the blocked hook sees
// the turn settle and lets the agent stop. Turns of an EXPLICITLY switched-on
// session are left alone — only their owner ends those (the switch, or /off).
// The caller's beat moves the session out of waiting_reply (the event's own
// state, running or idle), so this only settles turns.
//
// interrupted is the one exception to "explicit on is left alone": the terminal
// aborted the blocked Stop hook itself, so its turn has no waiter at all and must
// be settled for every mode (the switch stays as it is).
func (s *Service) releaseAutoTurns(sid string, interrupted bool) error {
	a, ok, err := s.store.GetAgentSession(sid)
	if err != nil || !ok {
		return err // unknown session: reported by the beat that follows
	}
	reason := ReleaseByUserReturned
	if interrupted {
		reason = ReleaseByInterrupted
	} else if a.RelayMode == jobstore.RelayModeOn {
		return nil
	}
	open, err := s.store.ListSessionDecisions(sid, jobstore.DecisionOpen, 20, "")
	if err != nil {
		return err
	}
	for _, d := range open.Decisions {
		if _, err := s.store.ReleaseDecision(d.ID, reason); err != nil {
			return err
		}
	}
	return nil
}

// SetRelayModeBy is SetRelayMode for an explicit CLI / web request: it also records
// who set it, which ends any "fell back to auto" note (RelayDemotedAt).
func (s *Service) SetRelayModeBy(sid, mode, actor string) (jobstore.AgentSession, error) {
	a, err := s.SetRelayMode(sid, mode)
	if err != nil {
		return a, err
	}
	_, _ = s.store.AppendAuditEvent(AuditRelaySet, sid, actor, fmt.Sprintf(`{"mode":%q}`, mode))
	return a, nil
}

// AuditRelayFollowWeb records a session switched to the web because a person reached
// it from there (FollowWeb).
const AuditRelayFollowWeb = "session.relay_follow_web"

// FollowWeb moves the conversation to the web after a person's message from there
// reached the session: an `auto` session becomes `on`, so its next stops wait for the
// web instead of the terminal, until the person types in the terminal again (which
// drops `on` back to `auto`). An explicit `off` is the person's own choice and stays;
// `on` already waits. Best effort: a failure leaves the mode as it was.
func (s *Service) FollowWeb(sid, actor string) {
	a, ok, err := s.store.GetAgentSession(sid)
	if err != nil || !ok || a.RelayMode != jobstore.RelayModeAuto || a.State == jobstore.SessionEnded {
		return
	}
	if _, err := s.SetRelayMode(sid, jobstore.RelayModeOn); err != nil {
		return
	}
	_, _ = s.store.AppendAuditEvent(AuditRelayFollowWeb, sid, actor, `{"mode":"on"}`)
}

// SetRelayMode stores the session's three-state switch (auto | on | off, R1).
// A change that ends a wait — `off` (never waits), or dropping an explicit `on`
// back to `auto` — also expires any OPEN turn and moves a waiting session to
// idle, so a hook blocked on it releases.
func (s *Service) SetRelayMode(sid, mode string) (jobstore.AgentSession, error) {
	if !jobstore.ValidRelayMode(mode) {
		return jobstore.AgentSession{}, fmt.Errorf("%w: relay mode must be auto|on|off, got %q", ErrInvalidInput, mode)
	}
	prev, ok, err := s.store.GetAgentSession(sid)
	if err != nil {
		return jobstore.AgentSession{}, err
	}
	if !ok {
		return jobstore.AgentSession{}, ErrUnknownSession
	}
	// Order matters for a concurrently blocked WaitTurn: settle the session
	// state FIRST, then store the mode (which releases the waiter with
	// outcome relay_off, since the wait decision is now false), then expire the
	// turn — so whoever observes the release also sees idle, and sees relay_off
	// rather than expired.
	cancel := mode == jobstore.RelayModeOff ||
		(prev.RelayMode == jobstore.RelayModeOn && mode == jobstore.RelayModeAuto)
	if cancel && prev.State == jobstore.SessionWaitingReply {
		if _, err := s.store.SetSessionState(sid, jobstore.SessionIdle); err != nil {
			return jobstore.AgentSession{}, err
		}
	}
	changed, err := s.store.SetSessionRelayMode(sid, mode)
	if err != nil {
		return jobstore.AgentSession{}, err
	}
	if !changed {
		return jobstore.AgentSession{}, ErrUnknownSession
	}
	if cancel {
		if _, err := s.store.ExpireSessionDecisions(sid); err != nil {
			return jobstore.AgentSession{}, err
		}
	}
	a, ok, err := s.store.GetAgentSession(sid)
	if err != nil {
		return jobstore.AgentSession{}, err
	}
	if !ok {
		return jobstore.AgentSession{}, ErrUnknownSession
	}
	return a, nil
}

// maxTurnBody caps the relayed message (bytes); the hook truncates earlier.
const maxTurnBody = 16 * 1024

// OpenTurn posts the agent's last message as a relay turn: bumps turn_no,
// inserts an OPEN decision (kind=relay, free-text answer) and marks the session
// waiting_reply. timeoutSec is the hook's remaining budget (clamped by the
// store). The session must currently wait — explicitly (`on`), or through one of
// the auto rules (WaitReason) — else ErrRelayOff (the hook re-checks the switch
// through Heartbeat first, this guards the race).
func (s *Service) OpenTurn(sid, body string, timeoutSec int64, needsReply bool) (jobstore.PlanDecision, error) {
	a, ok, err := s.store.GetAgentSession(sid)
	if err != nil {
		return jobstore.PlanDecision{}, err
	}
	if !ok {
		return jobstore.PlanDecision{}, ErrUnknownSession
	}
	// Path B owns the session now: the original terminal must let its agent stop
	// instead of parking a turn nobody will answer there (design §9.1 B). WaitReason
	// already reports "" for it — this guards the race where the takeover landed
	// between the heartbeat and this call.
	if a.State == jobstore.SessionHandedOff {
		return jobstore.PlanDecision{}, fmt.Errorf("%w: the session was taken over by job %s",
			ErrRelayOff, a.HandedOffJobID)
	}
	if s.WaitReason(a) == "" {
		return jobstore.PlanDecision{}, ErrRelayOff
	}
	body = strings.TrimSpace(body)
	if body == "" {
		body = "(agent stopped without a message)"
	}
	if len(body) > maxTurnBody {
		body = cutOnRune(body, maxTurnBody)
	}
	// A previous turn still OPEN (hook died before consuming) must not linger:
	// the newest turn is the only one that can be answered.
	if _, err := s.store.ExpireSessionDecisions(sid); err != nil {
		return jobstore.PlanDecision{}, err
	}
	turn, _, err := s.store.IncrSessionTurn(sid)
	if err != nil {
		return jobstore.PlanDecision{}, err
	}
	d := jobstore.PlanDecision{
		Title:      fmt.Sprintf("%s · turn %d", sessionLabel(a), turn),
		Question:   body,
		TimeoutSec: timeoutSec,
		SessionID:  sid,
		Kind:       jobstore.DecisionKindRelay,
		NeedsReply: needsReply,
	}
	if err := s.store.InsertDecision(&d); err != nil {
		return jobstore.PlanDecision{}, err
	}
	if _, _, err := s.store.TouchAgentSession(sid, jobstore.SessionHeartbeat{
		Event: EventStop, State: jobstore.SessionWaitingReply, LastMessage: body,
	}); err != nil {
		return jobstore.PlanDecision{}, err
	}
	s.noteState(sid, jobstore.SessionWaitingReply, EventStop)
	// Telling the human is not done here: the turn only becomes 「等我」 once it has been open
	// past the grace period, unsupervised and marked as needing a reply, and the waiting-notice
	// scan (internal/waitnotice) sends the one notice from there.
	return d, nil
}

// sessionLabel is the short human label used in turn titles: the session title
// when set, else agent + short id.
func sessionLabel(a jobstore.AgentSession) string {
	if t := strings.TrimSpace(a.Title); t != "" {
		if len(t) > 40 {
			// Cut on a rune boundary: a byte cut split Chinese titles and the web
			// "会话等待回复" toast ended in replacement characters.
			return cutOnRune(t, 40) + "…"
		}
		return t
	}
	id := a.SessionID
	if len(id) > 8 {
		id = id[:8]
	}
	return a.Agent + " " + id
}

// TurnStatus is WaitTurn's answer: the current decision row, whether the
// session still waits (and why) and the derived Outcome.
type TurnStatus struct {
	Outcome string
	// Relay reports that the session currently waits for a reply (see WaitReason
	// for the vocabulary); Reason is WHY — it is how the hook picks its poll
	// cadence and what it logs. Detail explains a NON-waiting session (SUP-01 D:
	// "supervising 2 jobs"), so a hook released by the supervision gate can say so.
	Relay    bool
	Reason   string
	Detail   string
	Decision jobstore.PlanDecision
}

// WaitTurn blocks up to wait (0 = single read) until the turn is answered,
// expired, or the session's relay is switched off; it then reports the outcome.
// ctx cancellation ends the wait early with the last observed status.
func (s *Service) WaitTurn(ctx context.Context, sid, decisionID string, wait time.Duration) (TurnStatus, error) {
	deadline := s.nowFn().Add(wait)
	for {
		st, err := s.readTurn(sid, decisionID)
		if err != nil {
			return TurnStatus{}, err
		}
		if st.Outcome != TurnOpen || wait <= 0 || !s.nowFn().Before(deadline) {
			return st, nil
		}
		select {
		case <-ctx.Done():
			return st, nil
		case <-time.After(s.pollInterval):
		}
	}
}

// AckTurn marks one OPEN relay turn as read without answering it. The turn
// remains OPEN so the hook keeps waiting and Say can answer it later.
func (s *Service) AckTurn(sid, decisionID, by string) (jobstore.PlanDecision, error) {
	return s.AckTurnIf(sid, decisionID, by, "")
}

// AckTurnIf is AckTurn with the card's fingerprint: a turn whose row moved on since the card
// was read (a newer turn of the same session arrived, or this one was answered elsewhere) is
// refused with jobstore.ErrStaleCard and nothing is written. The condition is a pre-check;
// the write itself keeps its own state='OPEN' CAS.
func (s *Service) AckTurnIf(sid, decisionID, by, expect string) (jobstore.PlanDecision, error) {
	d, ok, err := s.store.GetDecision(decisionID)
	if err != nil {
		return jobstore.PlanDecision{}, err
	}
	if !ok || d.SessionID != sid || d.Kind != jobstore.DecisionKindRelay {
		return jobstore.PlanDecision{}, ErrUnknownTurn
	}
	// The fingerprint is checked BEFORE the state: a card whose turn was answered or expired in
	// between (its session's open set moved on) is a stale CARD, not a state error the caller
	// could act on by retrying the same request.
	if expect != "" {
		if err := s.checkRelayFingerprint(sid, expect); err != nil {
			return jobstore.PlanDecision{}, err
		}
	}
	if d.State != jobstore.DecisionOpen {
		return jobstore.PlanDecision{}, ErrNoOpenTurn
	}
	ok, err = s.store.AckDecision(decisionID, by)
	if err != nil {
		return jobstore.PlanDecision{}, err
	}
	if !ok {
		return jobstore.PlanDecision{}, ErrNoOpenTurn
	}
	d, _, err = s.store.GetDecision(decisionID)
	return d, err
}

// checkRelayFingerprint refuses a stale relay card: the session's unread turns must still be
// the set the card stood for. relayCardTurns is how many turns the card reads — the same bound
// the 「等我」 builder lists (today's relay card folds at most that many into one card).
func (s *Service) checkRelayFingerprint(sid, expect string) error {
	open, err := s.store.ListOpenSessionTurns(sid, relayCardTurns)
	if err != nil {
		return err
	}
	if jobstore.RelayFingerprint(open) != expect {
		return jobstore.ErrStaleCard
	}
	return nil
}

// relayCardTurns is the number of open turns a relay card reads (today builds its card from
// the sessions' open turns with the same bound).
const relayCardTurns = 20

func (s *Service) UnackTurn(sid, decisionID string) (jobstore.PlanDecision, error) {
	d, ok, err := s.store.GetDecision(decisionID)
	if err != nil {
		return jobstore.PlanDecision{}, err
	}
	if !ok || d.SessionID != sid || d.Kind != jobstore.DecisionKindRelay {
		return jobstore.PlanDecision{}, ErrUnknownTurn
	}
	if d.State != jobstore.DecisionOpen {
		return jobstore.PlanDecision{}, ErrNoOpenTurn
	}
	ok, err = s.store.UnackDecision(decisionID)
	if err != nil {
		return jobstore.PlanDecision{}, err
	}
	if !ok {
		return jobstore.PlanDecision{}, ErrNoOpenTurn
	}
	d, _, err = s.store.GetDecision(decisionID)
	return d, err
}

func (s *Service) readTurn(sid, decisionID string) (TurnStatus, error) {
	d, ok, err := s.store.GetDecision(decisionID)
	if err != nil {
		return TurnStatus{}, err
	}
	if !ok || d.SessionID != sid {
		return TurnStatus{}, ErrUnknownTurn
	}
	a, ok, err := s.store.GetAgentSession(sid)
	if err != nil {
		return TurnStatus{}, err
	}
	if !ok {
		return TurnStatus{}, ErrUnknownSession
	}
	reason, detail := s.WaitDecision(a)
	if d.Kind == jobstore.DecisionKindPermission {
		// The permission dialog blocks the terminal anyway: no supervising gate.
		reason, detail = s.PermissionWaitReason(a), ""
	}
	st := TurnStatus{Relay: reason != "", Reason: reason, Detail: detail, Decision: d}
	switch {
	case d.State == jobstore.DecisionAnswered:
		st.Outcome = TurnAnswered
		// The answer may have landed through the generic decision endpoint a
		// moment ago (or Say's OnAnswered may not have run yet): settle the
		// session state here too so whoever observes "answered" sees running.
		s.OnAnswered(d)
	case !st.Relay:
		st.Outcome = TurnRelayOff
		// The hook releases on relay_off, so nobody will deliver an answer to this
		// turn any more: close it, or the web keeps showing "waiting for reply",
		// accepts an answer and reports it delivered into a void. A late reply then
		// fails with "no open turn" and the sender falls back to the messenger.
		if d.State == jobstore.DecisionOpen {
			if released, err := s.store.ReleaseDecision(d.ID, ReleaseByAutoRule); err == nil && released {
				if a.State == jobstore.SessionWaitingReply {
					_, _ = s.store.SetSessionState(sid, jobstore.SessionIdle)
				}
				if fresh, ok, err := s.store.GetDecision(d.ID); err == nil && ok {
					st.Decision = fresh
				}
			}
		}
	case d.State == jobstore.DecisionExpired:
		st.Outcome = TurnExpired
		// Nobody answered within the hook's budget: the hook releases and the
		// agent stops normally, so the session is idle, not waiting.
		if a.State == jobstore.SessionWaitingReply {
			_, _ = s.store.SetSessionState(sid, jobstore.SessionIdle)
		}
	default:
		st.Outcome = TurnOpen
	}
	return st, nil
}

// ReleaseTurn closes an OPEN turn because the hook's FRESH idle reading shows
// the human is back at the keyboard (SR-A5 item 3): the wait was armed by the
// keyboard idle rule (WaitIdleProbe), not by an explicit switch, and the new
// reading is below the threshold. The turn ends EXPIRED tagged
// released_by=user_returned and the session goes idle, so the agent stops
// normally at its prompt. The turn-age fallback has no probe: its release
// arrives as a human-input event instead (see releaseAutoTurns).
//
// released=false means "keep waiting": still away (idle above the threshold or
// unreadable), an explicitly switched-on relay (that one is only ever turned
// off by the human — typing in the terminal or the web /off), or a turn that
// already settled (an answer that beat the release wins).
func (s *Service) ReleaseTurn(sid, turnID string, idleSec int64) (bool, error) {
	a, ok, err := s.store.GetAgentSession(sid)
	if err != nil {
		return false, err
	}
	if !ok {
		return false, ErrUnknownSession
	}
	d, ok, err := s.store.GetDecision(turnID)
	if err != nil {
		return false, err
	}
	if !ok || d.SessionID != sid {
		return false, ErrUnknownTurn
	}
	armed := s.AutoArmed(a)
	if d.Kind == jobstore.DecisionKindPermission {
		armed = s.PermissionWaitReason(a) == WaitIdleProbe
	}
	if !armed {
		return false, nil
	}
	if idleSec < 0 || idleSec >= int64(s.AutoArmIdleSec) {
		return false, nil
	}
	released, err := s.store.ReleaseDecision(turnID, ReleaseByUserReturned)
	if err != nil || !released {
		return false, err
	}
	if a.State == jobstore.SessionWaitingReply {
		if _, err := s.store.SetSessionState(sid, jobstore.SessionIdle); err == nil {
			s.noteState(sid, jobstore.SessionIdle, "turn_released")
		}
	}
	return true, nil
}

// Say answers the session's newest OPEN turn (the web input box / `gofer
// session say`). ErrNoOpenTurn when nothing is waiting.
func (s *Service) Say(sid, answer, by string) (jobstore.PlanDecision, error) {
	return s.SayIf(sid, answer, by, "")
}

// SayIf is Say with the relay card's fingerprint: the reply answers the newest open turn, so a
// card read before another turn arrived (or before this one was answered) no longer says what
// the person was looking at — it is refused with jobstore.ErrStaleCard and nothing is written.
// An empty expect is the CLI / bell behaviour, unchanged.
func (s *Service) SayIf(sid, answer, by, expect string) (jobstore.PlanDecision, error) {
	if strings.TrimSpace(answer) == "" {
		return jobstore.PlanDecision{}, fmt.Errorf("%w: empty answer", ErrInvalidInput)
	}
	if _, ok, err := s.store.GetAgentSession(sid); err != nil {
		return jobstore.PlanDecision{}, err
	} else if !ok {
		return jobstore.PlanDecision{}, ErrUnknownSession
	}
	// A pending permission prompt is not a turn: free text never answers it.
	open, err := s.store.ListOpenSessionTurns(sid, 1)
	if err != nil {
		return jobstore.PlanDecision{}, err
	}
	if len(open) == 0 {
		return jobstore.PlanDecision{}, ErrNoOpenTurn
	}
	// The card's fingerprint describes the session's whole unread set, so a reply taken from a
	// card that a newer turn (or another tab's answer) moved past is a stale CARD, refused before
	// anything is written. Checked before the answer so the caller gets stale_card, not the
	// "nothing waits" state error, when both apply.
	if expect != "" {
		if err := s.checkRelayFingerprint(sid, expect); err != nil {
			return jobstore.PlanDecision{}, err
		}
	}
	id := open[0].ID
	ok, err := s.store.AnswerDecision(id, answer, by)
	if err != nil {
		return jobstore.PlanDecision{}, err
	}
	if !ok {
		return jobstore.PlanDecision{}, ErrNoOpenTurn
	}
	d, _, err := s.store.GetDecision(id)
	if err != nil {
		return jobstore.PlanDecision{}, err
	}
	s.OnAnswered(d)
	return d, nil
}

// OnAnswered is the post-answer hook shared with the generic decision endpoint
// (POST /v1/decisions/{id}/answer answering a relay turn from the bell): a
// waiting session goes back to running. Non-relay decisions are ignored.
func (s *Service) OnAnswered(d jobstore.PlanDecision) {
	if d.SessionID == "" || d.State != jobstore.DecisionAnswered {
		return
	}
	if a, ok, _ := s.store.GetAgentSession(d.SessionID); ok && a.State == jobstore.SessionWaitingReply {
		if _, err := s.store.SetSessionState(d.SessionID, jobstore.SessionRunning); err == nil {
			s.noteState(d.SessionID, jobstore.SessionRunning, "answered")
		}
	}
}

// Detail is a session plus its recent turns (newest first).
type Detail struct {
	Session    jobstore.AgentSession
	Turns      []*jobstore.PlanDecision
	HasMore    bool
	NextBefore string
}

// Get returns one session with its recent turns.
func (s *Service) Get(sid string, turnLimit int, before string) (Detail, error) {
	a, ok, err := s.store.GetAgentSession(sid)
	if err != nil {
		return Detail{}, err
	}
	if !ok {
		return Detail{}, ErrUnknownSession
	}
	page, err := s.store.ListSessionDecisions(sid, "", turnLimit, before)
	if err != nil {
		return Detail{}, err
	}
	return Detail{Session: a, Turns: page.Decisions, HasMore: page.HasMore, NextBefore: page.NextBefore}, nil
}

// Session returns one session row without its turns. The entry layer needs it
// before dispatching to Say/Deliver/SetRelayMode: the owner check (SUP-01 D) is
// about WHO is calling, which only the entry layer knows, while the row itself
// is the domain service's to fetch.
func (s *Service) Session(sid string) (jobstore.AgentSession, error) {
	a, ok, err := s.store.GetAgentSession(sid)
	if err != nil {
		return jobstore.AgentSession{}, err
	}
	if !ok {
		return jobstore.AgentSession{}, ErrUnknownSession
	}
	return a, nil
}

// List lists sessions (see jobstore.ListSessionsOpts).
func (s *Service) List(opts jobstore.ListSessionsOpts) ([]jobstore.AgentSession, error) {
	return s.store.ListAgentSessions(opts)
}

// InternalSessions reports which of ids are gofer-internal sessions (the ones the list
// hides): the find path ranks sessions before the list's WHERE could drop them.
func (s *Service) InternalSessions(ids []string) (map[string]bool, error) {
	return s.store.InternalAgentSessions(ids)
}

// Resolve picks the session `gofer session relay on` (run without --session)
// means: the live sessions whose cwd equals or contains cwd, most recent first.
// The caller disambiguates when more than one comes back.
func (s *Service) Resolve(cwd string) ([]jobstore.AgentSession, error) {
	if strings.TrimSpace(cwd) == "" {
		return nil, fmt.Errorf("%w: cwd required", ErrInvalidInput)
	}
	return s.store.ListAgentSessions(jobstore.ListSessionsOpts{Cwd: cwd, Limit: 20})
}

// Delete removes the registration (turns stay for audit).
func (s *Service) Delete(sid string) error {
	ok, err := s.store.DeleteAgentSession(sid)
	if err != nil {
		return err
	}
	if !ok {
		return ErrUnknownSession
	}
	return nil
}

// AddJobWatch records a job emitted by this terminal session. The store keeps
// only the relation; job visibility is checked by the HTTP entry point.
func (s *Service) AddJobWatch(sid, jobID string) (jobstore.SessionJobWatch, error) {
	return s.store.AddSessionJobWatch(sid, jobID)
}

// JobWatches lists the jobs currently awaiting a Stop-hook completion notice.
func (s *Service) JobWatches(sid string) ([]jobstore.SessionJobWatch, error) {
	return s.store.ListSessionJobWatches(sid)
}

// RemoveJobWatch removes one completion notice after it has been injected.
func (s *Service) RemoveJobWatch(sid, jobID string) (bool, error) {
	return s.store.RemoveSessionJobWatch(sid, jobID)
}

// CompleteWatchedTurn settles the open relay turn before the hook injects a
// terminal-job notice. If a web answer won the race, it returns false and the
// hook must consume that answer instead.
func (s *Service) CompleteWatchedTurn(sid, turnID string, jobIDs []string) (bool, error) {
	d, ok, err := s.store.GetDecision(turnID)
	if err != nil {
		return false, err
	}
	if !ok || d.SessionID != sid {
		return false, ErrUnknownTurn
	}
	if len(jobIDs) == 0 {
		return false, fmt.Errorf("%w: no terminal jobs", ErrInvalidInput)
	}
	released, err := s.store.ReleaseDecision(turnID, "watched_job")
	if err != nil || !released {
		return false, err
	}
	for _, id := range jobIDs {
		if _, err := s.store.RemoveSessionJobWatch(sid, id); err != nil {
			return false, err
		}
	}
	if _, err := s.store.SetSessionState(sid, jobstore.SessionRunning); err != nil {
		return false, err
	}
	s.noteState(sid, jobstore.SessionRunning, "watched_job")
	return true, nil
}

// CompleteMailTurn is the Stop delivery of mailbox letters for a relay turn that is already
// open (design 「投递语义」: Stop 送达): in one arbitration it closes the turn AND takes the
// session's letters, so a concurrent web reply and the letters can never both win. The
// letters are claimed first, then the turn is closed by the same compare-and-set a web
// answer races on (ReleaseDecision); a lost race gives the claims back to pending and the
// hook consumes the web answer instead. Only after the turn is closed are the letters
// confirmed, so the hook injects confirmed letters only (at most once). completed=false with
// no letters means nothing was pending or the turn was no longer open; the turn is left
// untouched whenever there is nothing to deliver.
func (s *Service) CompleteMailTurn(sid, turnID string, opts jobstore.TakeMailOpts) (bool, []jobstore.TakenMail, error) {
	d, ok, err := s.store.GetDecision(turnID)
	if err != nil {
		return false, nil, err
	}
	if !ok || d.SessionID != sid {
		return false, nil, ErrUnknownTurn
	}
	taken, _, err := s.store.ClaimSessionMail(sid, opts)
	if err != nil || len(taken) == 0 {
		return false, nil, err
	}
	ids := make([]int64, 0, len(taken))
	for _, t := range taken {
		ids = append(ids, t.ID)
	}
	released, err := s.store.ReleaseDecision(turnID, "mail")
	if err != nil || !released {
		if rerr := s.store.ReleaseSessionMail(sid, ids); rerr != nil && err == nil {
			err = rerr
		}
		s.logMailClaimsReleased(sid, ids, "turn already answered")
		return false, nil, err
	}
	confirmed, err := s.store.ConfirmSessionMail(sid, ids)
	if err != nil {
		return false, nil, err
	}
	keep := make(map[int64]bool, len(confirmed))
	for _, m := range confirmed {
		keep[m.ID] = true
	}
	out := taken[:0:0]
	for _, t := range taken {
		if keep[t.ID] {
			out = append(out, t)
		}
	}
	if _, err := s.store.SetSessionState(sid, jobstore.SessionRunning); err != nil {
		return false, nil, err
	}
	s.noteState(sid, jobstore.SessionRunning, "mail_turn")
	return true, out, nil
}

// CompleteWatchedJobs marks terminal watched jobs as delivered WITHOUT a relay
// turn: the Stop hook of a session whose relay is off (or the UserPromptSubmit /
// SessionStart catch-up) is about to inject the completion notice itself. It
// returns true only when this call actually removed at least one watch row, so
// two concurrent hooks never both deliver the same notice.
func (s *Service) CompleteWatchedJobs(sid string, jobIDs []string) (bool, error) {
	if len(jobIDs) == 0 {
		return false, fmt.Errorf("%w: no terminal jobs", ErrInvalidInput)
	}
	removed := false
	for _, id := range jobIDs {
		ok, err := s.store.RemoveSessionJobWatch(sid, id)
		if err != nil {
			return false, err
		}
		removed = removed || ok
	}
	return removed, nil
}

// ClaimSupervisedJobs gives a Stop-ing session only its own source_session_id
// jobs (SUP-01 D gate) that match its authenticated owner and execution context.
// This supplies the completion channel for jobs submitted through MCP or other
// tools without allowing another session owned by the same caller to claim them.
func (s *Service) ClaimSupervisedJobs(a jobstore.AgentSession) {
	if !s.SkipWhenSupervising || a.CallerID == "" || a.RelayMode == jobstore.RelayModeOff {
		return
	}
	since := int64(0)
	if s.SupervisingWindowSec > 0 {
		since = s.nowFn().Unix() - int64(s.SupervisingWindowSec)
	}
	if _, err := s.store.ClaimUnwatchedSourceJobs(a.SessionID, since); err != nil {
		slog.Warn("sessionrelay: claim supervised jobs failed", "session_id", a.SessionID, "err", err)
	}
}

// ReleaseTakeover undoes path B's takeover (design §9.1 B): the takeover job is
// cancelled FIRST — while it runs, IT owns the CLI session, and releasing the
// original terminal into a session two processes are writing would diverge it —
// and only then does the session return to idle with handed_off_* cleared, so the
// terminal that registered it relays again.
//
// A cancel failure is reported rather than swallowed: the caller asked for the
// session back, and the one thing we must not do is pretend they have it while a
// live process continues to hold it.
func (s *Service) ReleaseTakeover(ctx context.Context, sid string) (jobstore.AgentSession, error) {
	a, ok, err := s.store.GetAgentSession(sid)
	if err != nil {
		return jobstore.AgentSession{}, err
	}
	if !ok {
		return jobstore.AgentSession{}, ErrUnknownSession
	}
	if a.State != jobstore.SessionHandedOff {
		return jobstore.AgentSession{}, fmt.Errorf("%w: session %s is %s", ErrNotHandedOff, sid, a.State)
	}
	return s.releaseTakeover(ctx, a, true)
}

// ReleaseTakeoverForJob is the AUTOMATIC release (SUP-02 R1): the pty job that
// holds a session reached a terminal state, so the session no longer has an owner
// and goes back to idle — the alternative is a session nobody can speak to, since
// new turns are refused while it is handed off and the process that held it is
// gone.
//
// Unlike the manual release this does NOT cancel the job (there is nothing left to
// stop — its row only supplies the reason code) and it is a silent no-op for every
// job that is not a takeover (false). Callers run it from the job service's
// terminal hook, where a failure is logged rather than surfaced: released reports
// whether a session was actually handed back.
func (s *Service) ReleaseTakeoverForJob(ctx context.Context, jobID string) (bool, error) {
	a, ok, err := s.store.GetSessionByHandedOffJob(jobID)
	if err != nil {
		return false, err
	}
	if !ok {
		return false, nil
	}
	released, err := s.releaseTakeover(ctx, a, false)
	if err != nil {
		return false, err
	}
	// Announced only after the release is durable: a notification claiming the
	// terminal can relay again must never precede the state that makes it true.
	if s.notifier != nil {
		s.notifier.NotifySessionTakeoverReleased(released.SessionID, released.ProjectKey,
			released.Title, jobID, "job_"+s.jobStatus(jobID))
	}
	return true, nil
}

// releaseTakeover is the shared body of both releases: cancel the takeover job
// (only when the caller is a LIVE release) and then clear the handoff.
func (s *Service) releaseTakeover(ctx context.Context, a jobstore.AgentSession, cancel bool) (jobstore.AgentSession, error) {
	if cancel && s.takeoverer != nil && a.HandedOffJobID != "" {
		if err := s.takeoverer.CancelTakeover(ctx, a.HandedOffJobID); err != nil {
			return jobstore.AgentSession{}, fmt.Errorf("cancel takeover job %s: %w", a.HandedOffJobID, err)
		}
	}
	released, err := s.store.ReleaseSessionHandedOff(a.SessionID)
	if err != nil {
		return jobstore.AgentSession{}, err
	}
	if !released {
		return jobstore.AgentSession{}, ErrUnknownSession
	}
	after, ok, err := s.store.GetAgentSession(a.SessionID)
	if err != nil {
		return jobstore.AgentSession{}, err
	}
	if !ok {
		return jobstore.AgentSession{}, ErrUnknownSession
	}
	s.noteStateChange(after, "takeover_released")
	return after, nil
}

// jobStatus reads the terminal status of the takeover job a release is reporting
// on ("job_done" / "job_failed" / …). The row is the authority, and it is already
// durable by the time the terminal hook runs; an unreadable one is reported as
// "unknown" rather than as an empty reason nobody can act on.
func (s *Service) jobStatus(jobID string) string {
	rec, ok, err := s.store.GetJob(jobID)
	if err != nil || !ok || strings.TrimSpace(rec.Status) == "" {
		return "unknown"
	}
	return rec.Status
}

// cutOnRune cuts s to at most n bytes without splitting a multi-byte character.
func cutOnRune(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// sessionLang is the language of the text stored on a session's messages: the session's
// project language (else the server's when the session or its project is unknown).
func (s *Service) sessionLang(sid string) i18n.Lang {
	if a, ok, err := s.store.GetAgentSession(sid); err == nil && ok {
		return s.lang(a.ProjectKey)
	}
	return s.lang("")
}
