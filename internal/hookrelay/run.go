package hookrelay

import (
	"crypto/sha1"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/inhere/gofer/internal/client"
	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/msgprefix"
	"github.com/inhere/gofer/internal/needsreply"
)

// API is the hub surface the runner needs; *client.Client satisfies it.
type API interface {
	RegisterSession(in client.SessionRegister) (client.AgentSession, error)
	HeartbeatSession(sid string, hb client.SessionHeartbeat) (client.AgentSession, error)
	OpenSessionTurn(sid, msg string, timeoutSec int64, needsReply bool) (client.Decision, error)
	WaitSessionTurn(sid, decisionID string, waitSec int) (client.TurnStatus, error)
	ReleaseSessionTurn(sid, decisionID string, idleSec int64) (bool, error)
	SetSessionRelayMode(sid, mode string) (client.AgentSession, error)
	AddSessionJobWatch(sid, jobID string) (client.SessionJobWatch, error)
	ListSessionWatches(sid string) (client.SessionWatches, error)
	RemoveSessionJobWatch(sid, jobID string) error
	CompleteSessionWatchTurn(sid, turnID string, jobIDs []string) (bool, error)
	CompleteSessionWatches(sid string, jobIDs []string) (bool, error)
	OpenSessionPermission(sid string, p client.SessionPermission) (client.Decision, error)
	ResolveSessionPermission(sid, fp string) (int, error)
	PostSessionReply(sid, text, to string) (client.SessionMessage, error)
}

// Options tunes one hook invocation. Zero values pick the defaults below.
type Options struct {
	// Runner labels where the session lives (server | <worker-id>).
	Runner string
	// ProjectKey overrides the server's cwd→project match (env GOFER_PROJECT).
	ProjectKey string
	// TmuxPane is $TMUX_PANE when the session runs inside tmux (optional).
	TmuxPane string
	// Wait is the Stop hook's total blocking budget (the hook's own timeout
	// minus a margin). Default 540s (the Claude default hook timeout is 600s).
	Wait time.Duration
	// PollSec is the per-request long-poll window (server caps at 25). An
	// idle-armed wait caps it at autoArmPollSec instead, so the human's return
	// is noticed promptly.
	PollSec int
	// MaxMessage caps the relayed last message (bytes). Default 64 KiB.
	MaxMessage int
	// CurrentFile, when set, receives the session id on SessionStart so the CLI
	// can resolve "the session in this directory" offline.
	CurrentFile string
	// PeerSessionsDir overrides ~/.claude/sessions for tests and isolated
	// runners. Empty uses the host user's normal Claude directory.
	PeerSessionsDir string
	// Log receives one line per notable step (nil = discard). Never stderr:
	// Claude Code shows hook stderr to the user.
	Log io.Writer
	// ProgressInterval throttles PostToolUse progress reports. A non-positive
	// value disables progress reporting. ProgressStateDir stores only local
	// timestamps, one file per session, so the hook remains fast and stateless.
	ProgressInterval time.Duration
	ProgressStateDir string
	// UsageStateDir holds the per-session transcript read offsets of terminal-session
	// usage collection (N2 §A); empty disables collection. UsageReadBudget overrides
	// the per-invocation read cap in bytes (tests; 0 = default).
	UsageStateDir   string
	UsageReadBudget int64
	// PromptMemories loads the memories a human UserPromptSubmit may match by
	// when.keywords (design 2026-10-09 §2.9, P1b); nil disables the injection.
	// MemoryStateDir keeps the per-session record of injected memories (one file
	// per session, pruned after MemoryStateTTL); MemoryBudget caps the injected
	// bytes per prompt (default 2 KiB).
	PromptMemories MemoryLoader
	MemoryStateDir string
	MemoryStateTTL time.Duration
	MemoryBudget   int
	// CommandMemories loads the memories a shell PreToolUse may match by
	// when.commands (§2.9, P5); nil disables it. It shares MemoryStateDir (one
	// injected set per session for prompt and command injection) and
	// MemoryBudget. CommandDeadline is the hard budget of that path (default
	// DefaultCommandMemoryDeadline): past it the hook injects nothing.
	CommandMemories MemoryLoader
	CommandDeadline time.Duration
	// PermissionStateDir holds the "prompt pending on the web" markers of
	// PermissionRequest waits (one empty file per tool call; permission.go).
	PermissionStateDir string
	// RefusedStateDir holds one timestamp file per session for the REPORT REFUSED
	// line (logHubRefusal): the hub answered 403 because a different caller owns
	// this session. The hook beats on every event, so the line is printed once per
	// RefusedLogWindow per session — one file of local timestamps keeps that
	// process-stateless. Empty = no throttling (the line then repeats).
	RefusedStateDir string
	// MailStateDir holds one "next urgent-mail check" timestamp file per session (the
	// PreToolUse throttle, mail_inject.go). Empty = a directory under the system temp dir.
	MailStateDir string
	// MailUrgentDeadline bounds the PreToolUse urgent-mail take (0 = MailUrgentDeadline).
	// Only tests raise it: under a loaded machine the stub hub may answer later than the
	// production bound, which would read as "no letter" rather than as slowness.
	MailUrgentDeadline time.Duration
	// StopJobWait is session.stop_job_wait as THIS machine's config wrote it ("" =
	// unset, see config.ConfiguredSessionStopJobWait): what a Stop does about the
	// session's watched jobs — away (default) / always / never. An unset value lets
	// the server's setting win (it rides the session object), so a container hook
	// with no config file of its own obeys the operator.
	StopJobWait string
	// AutoRelayIdleSec is session.auto_relay_idle_sec on this machine (the same
	// threshold the relay uses): the "away" reading of StopJobWait. <= 0 disables the
	// keyboard-idle criterion, which then never counts as away.
	AutoRelayIdleSec int

	now   func() time.Time
	sleep func(time.Duration)
}

// Result is what the hook must do after Run: when Blocked, print the
// `{"decision":"block","reason":Reason}` continuation and exit 0. Notice is a
// one-line message the SERVER wants the person at this terminal to see (session
// relay §9.1 B: the session was taken over on the web) — the caller prints it on
// stderr, which is the only channel the human at the keyboard reads.
type Result struct {
	Blocked bool
	Reason  string
	Notice  string
	// Context is extra context for the agent on SessionStart / UserPromptSubmit
	// (undelivered "[gofer · job 完成]" notices, caught up after a missed Stop) and
	// on PreToolUse (when.commands-matched memories). The
	// caller prints it as hookSpecificOutput.additionalContext.
	Context string
	// Permission is the web answer to a PermissionRequest (nil = no decision:
	// the terminal dialog stays). The caller prints PermissionJSON(*Permission).
	Permission *PermissionDecision
	// PreTool is a PreToolUse verdict with a rewritten tool input — the web answers
	// to an AskUserQuestion (gofer-02fu). The caller prints PreToolJSON(*PreTool).
	PreTool *PreToolDecision
}

// webReplyLine is the text the Stop hook hands the agent when a person answered
// its relay turn: the web-reply prefix with the speaker's name. It is built from
// the ONE table (msgprefix), the same entry the relay's terminal paths use, so a
// prompt gofer typed into a terminal and one it blocked on can never drift apart.
func webReplyLine(user, reply string) string {
	return msgprefix.Format(msgprefix.WebReply, user, reply)
}

// JobDoneTag opens every watched-job completion notice (formatWatchedJobCompletion).
// The notice is fed back to the agent as its next input, so the following
// UserPromptSubmit carries it and must not count as a human prompt.
//
// It is the relay's constant, not a copy: the message the SESSION MESSENGER
// delivers when a job ends (sessionrelay.NotifyJobEnded, gofer-3db4) opens with
// the same tag, and a session treats both as the same notice.
const JobDoneTag = msgprefix.JobDoneOpen

// OffCommand typed as the web reply switches relay off and lets the agent
// stop normally (the human is back at the keyboard).
const OffCommand = "/off"

const (
	defaultWait       = 540 * time.Second
	defaultPollSec    = 25
	defaultMaxMessage = 64 * 1024
	// transientRetries is how many consecutive transport failures the Stop wait
	// loop tolerates before giving up (never blocking the terminal on a dead hub).
	transientRetries = 5
	transientBackoff = 2 * time.Second
	// autoArmPollSec caps a poll round on an idle-armed wait: the human's return
	// is only visible at a poll boundary, so the wait checks more often than the
	// 25s a switched-on relay uses.
	autoArmPollSec = 5
)

// noMessageFallback is relayed when the last assistant text cannot be read.
//
// It is a function of the language: the text is the session's own last message on
// the web, and gofer writes it in the language it speaks to that session.
func noMessageFallback(lang i18n.Lang) string {
	return i18n.T(lang, "hook.result.no_message")
}

// Run executes one hook event. Network failures never surface as errors — the
// terminal must never be blocked by a dead hub — they are logged and the hook
// exits quietly. The returned error is reserved for programmer/IO faults the
// caller may report on stderr (exit 1, non-blocking for the CLI).
func Run(api API, p Payload, opts Options) (Result, error) {
	opts = opts.withDefaults()
	log := func(format string, args ...any) {
		if opts.Log != nil {
			v := reflect.ValueOf(opts.Log)
			if (v.Kind() == reflect.Ptr || v.Kind() == reflect.Interface || v.Kind() == reflect.Map || v.Kind() == reflect.Func || v.Kind() == reflect.Slice) && v.IsNil() {
				return
			}
			fmt.Fprintf(opts.Log, "%s %s %s %s "+format+"\n",
				append([]any{opts.now().Format(time.RFC3339), p.Agent, shortID(p.SessionID), p.Event}, args...)...)
		}
	}
	r := &runner{api: api, p: p, opts: opts, log: log}
	switch p.Event {
	case "SessionStart":
		a, err := r.sessionStart()
		if err != nil {
			return Result{}, nil // logged; the next event re-registers
		}
		return r.needsReplyReminder(r.stageStartReminder(r.seatReminder(r.topicReminder(r.catchUp(Result{}, a), a), a), a), a), nil
	case "UserPromptSubmit":
		// Only a prompt a HUMAN typed means "back at the keyboard" (auto-off).
		// Claude Code also raises UserPromptSubmit for harness-generated turns:
		// a gofer system message (a job-end notice, a hint), a reply path A typed
		// into the terminal (§9.1 A — it arrives with NO turn behind it), background-task
		// notifications, system reminders... Those are reported as injected so
		// the server keeps relay on.
		if isHarnessInput(p) {
			log("harness prompt %q → injected", head(p.Prompt, 60))
			a := r.beatAndLog(client.SessionHeartbeat{Event: p.Event, Injected: true})
			return r.teamTurnReminder(r.stageTurnReminder(r.catchUp(noticeResult(a), a), a), a), nil
		}
		log("human prompt %q", head(p.Prompt, 60))
		a := r.beatAndLog(client.SessionHeartbeat{Event: p.Event, Title: makeTitle(p.Cwd, p.Prompt)})
		return r.teamTurnReminder(r.stageTurnReminder(r.injectPromptMemories(r.catchUp(noticeResult(a), a)), a), a), nil
	case "Stop":
		return r.stop(), nil
	case "PostToolUse":
		return r.postToolUse(), nil
	case "PreToolUse":
		return r.preToolUse(), nil
	case EventPermissionRequest:
		return r.permissionRequest(), nil
	case "SubagentStart", "SubagentStop":
		// Sub-agent bookkeeping (N1 §C): the server counts the session's running
		// sub-agents; a Stop that arrives while any run is not armed, and the last
		// SubagentStop releases an already-blocked wait. Nothing to print.
		delta := 1
		if p.Event == "SubagentStop" {
			delta = -1
		}
		log("subagent id=%q type=%q delta=%d", p.AgentID, p.AgentType, delta)
		r.beatAndLog(client.SessionHeartbeat{Event: p.Event, SubagentID: p.AgentID, SubagentDelta: delta})
		return Result{}, nil
	case "SessionEnd", "Interrupt":
		r.beatAndLog(client.SessionHeartbeat{Event: p.Event})
		return Result{}, nil
	case "Notification":
		hb := client.SessionHeartbeat{Event: p.Event, LastMessage: strings.TrimSpace(p.Message)}
		if p.NotificationType == "idle_prompt" {
			hb.State = "idle"
			// The agent is sitting at an idle prompt: report how long the machine
			// has been untouched, which is exactly the auto-arm evidence.
			hb.IdleSec = idleSecPtr()
		}
		r.beatAndLog(hb)
		return Result{}, nil
	default:
		log("ignored")
		return Result{}, nil
	}
}

// ReportInterrupt is what a Stop hook does when the terminal kills it while it
// blocks for a web reply (Esc on "hook running": Claude Code aborts the hook
// with a signal, and nothing else runs afterwards). It tells the hub the wait is
// over — an Interrupt beat, which settles the OPEN turn whatever the relay
// switch says and moves the session back to idle — so the web stops offering a
// reply box that no process listens to. The switch is left alone: the next stop
// is relayed again. Best effort, like every hook→hub call.
func ReportInterrupt(api API, p Payload, opts Options) {
	opts = opts.withDefaults()
	log := func(format string, args ...any) {
		if opts.Log != nil {
			fmt.Fprintf(opts.Log, "%s %s %s %s "+format+"\n",
				append([]any{opts.now().Format(time.RFC3339), p.Agent, shortID(p.SessionID), p.Event}, args...)...)
		}
	}
	r := &runner{api: api, p: p, opts: opts, log: log}
	log("interrupted by the terminal while waiting, releasing the turn")
	r.beatAndLog(client.SessionHeartbeat{Event: "Interrupt"})
}

func (r *runner) postToolUse() Result {
	r.resolvePendingPermission()
	r.reportWebReply()
	if r.opts.ProgressInterval > 0 && strings.TrimSpace(r.p.TranscriptPath) != "" && r.p.dialect() != DialectGeneric && r.progressDue() {
		text, err := LastAssistantTextForDialectIn(r.lang(), r.p.dialect(), r.p.TranscriptPath, r.opts.MaxMessage)
		if err == nil && strings.TrimSpace(text) != "" {
			r.usageOnBeat = true
			if _, ok := r.heartbeat(client.SessionHeartbeat{
				Event: "PostToolUse", ProgressText: text, ProgressAt: r.opts.now().Unix(),
			}); ok {
				r.markProgressReported()
			}
		}
	}
	for _, jobID := range extractJobWatchCandidates(r.p.ToolName, r.p.ToolOutput) {
		if _, err := r.api.AddSessionJobWatch(r.p.SessionID, jobID); err != nil {
			r.log("register job watch %s failed: %v", jobID, err)
		}
	}
	return Result{}
}

func (r *runner) progressStatePath() string {
	dir := strings.TrimSpace(r.opts.ProgressStateDir)
	if dir == "" {
		dir = filepath.Join(os.TempDir(), "gofer-session-progress")
	}
	hash := sha1.Sum([]byte(r.p.SessionID))
	return filepath.Join(dir, fmt.Sprintf("%x.ts", hash[:]))
}

func (r *runner) progressDue() bool {
	path := r.progressStatePath()
	b, err := os.ReadFile(path)
	if err != nil {
		return true
	}
	var last int64
	if _, err := fmt.Sscan(strings.TrimSpace(string(b)), &last); err != nil {
		return true
	}
	return r.opts.now().Sub(time.Unix(last, 0)) >= r.opts.ProgressInterval
}

func (r *runner) markProgressReported() {
	path := r.progressStatePath()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return
	}
	_ = os.WriteFile(path, []byte(fmt.Sprintf("%d\n", r.opts.now().Unix())), 0o600)
}

// RefusedLogWindow is how often the hook repeats the REPORT REFUSED line for one
// session (logHubRefusal): a wrong-token terminal beats on every event, and the
// fix is one admin command, not a log to page through.
const RefusedLogWindow = 10 * time.Minute

func (r *runner) refusedStatePath() string {
	dir := strings.TrimSpace(r.opts.RefusedStateDir)
	if dir == "" {
		dir = filepath.Join(os.TempDir(), "gofer-hook-refused")
	}
	hash := sha1.Sum([]byte(r.p.SessionID))
	return filepath.Join(dir, fmt.Sprintf("%x.refused", hash[:]))
}

func (r *runner) refusedLogDue() bool {
	if strings.TrimSpace(r.opts.RefusedStateDir) == "" {
		return true
	}
	b, err := os.ReadFile(r.refusedStatePath())
	if err != nil {
		return true
	}
	var last int64
	if _, err := fmt.Sscan(strings.TrimSpace(string(b)), &last); err != nil {
		return true
	}
	return r.opts.now().Sub(time.Unix(last, 0)) >= RefusedLogWindow
}

func (r *runner) markRefusedLogged() {
	path := r.refusedStatePath()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return
	}
	_ = os.WriteFile(path, []byte(fmt.Sprintf("%d\n", r.opts.now().Unix())), 0o600)
}

// logHubRefusal adds one extra line when the hub refused a report because this
// session belongs to another caller (403): the token the hook authenticates with
// is not the one that registered the session, so the web has stopped updating it
// and — unlike every other failure — nothing the person at the terminal sees says
// so. The ordinary "heartbeat failed" line still follows; this one names the fix
// (`gofer session owner <sid> <caller>` on the server, or the web 会话 page), at
// most once per RefusedLogWindow so a broken token cannot fill the log.
func (r *runner) logHubRefusal(err error) {
	if client.StatusOf(err) != http.StatusForbidden {
		return
	}
	if !r.refusedLogDue() {
		return
	}
	r.markRefusedLogged()
	r.log("report REFUSED (403): %v — this session belongs to another caller (the hook runs under a different token); ask an admin to hand it over: gofer session owner %s <caller>, or the web Sessions page", err, r.p.SessionID)
}

func (o Options) withDefaults() Options {
	if o.Wait <= 0 {
		o.Wait = defaultWait
	}
	if o.PollSec <= 0 {
		o.PollSec = defaultPollSec
	}
	if o.MaxMessage <= 0 {
		o.MaxMessage = defaultMaxMessage
	}
	if o.MemoryBudget <= 0 {
		o.MemoryBudget = DefaultPromptMemoryBudget
	}
	if o.MemoryStateTTL <= 0 {
		o.MemoryStateTTL = DefaultPromptMemoryStateTTL
	}
	if o.MailUrgentDeadline <= 0 {
		o.MailUrgentDeadline = MailUrgentDeadline
	}
	if o.now == nil {
		o.now = time.Now
	}
	if o.sleep == nil {
		o.sleep = time.Sleep
	}
	return o
}

type runner struct {
	api  API
	p    Payload
	opts Options
	log  func(string, ...any)
	// usageOnBeat lets a non-usage event's beat carry the usage delta: the throttled
	// PostToolUse progress beat, so a long turn's usage reaches the hub (and the plan
	// it is attributed to) before the turn's Stop.
	usageOnBeat bool
	// sessionLang is the language the server names for this session (its project's
	// language, else the server's; design 2026-10-27-i18n §3). The hook has no config
	// of its own, so this — carried on every session response — is where its text's
	// language comes from. Empty until the first successful register / beat.
	sessionLang i18n.Lang
}

// lang is the language of the text this hook injects into the session: the one the
// server named (see sessionLang), else GOFER_LANG (a hook run by hand, or a server
// too old to name one), else the DEPRECATED default.
func (r *runner) lang() i18n.Lang {
	if r.sessionLang != "" {
		return r.sessionLang
	}
	if l := i18n.FromEnvVar(); l != "" {
		return l
	}
	return i18n.Auto()
}

// learnLanguage takes the language the server named for the session (an older
// server sends none: then lang() falls back).
func (r *runner) learnLanguage(a client.AgentSession) {
	if l, ok := i18n.Normalize(a.Language); ok {
		r.sessionLang = l
	}
}

func (r *runner) register(event string) (client.AgentSession, error) {
	peer, detail := r.peerIdentity()
	if detail != "" {
		r.log("peer identity unavailable: %s", detail)
	}
	a, err := r.api.RegisterSession(client.SessionRegister{
		SessionID: r.p.SessionID, Agent: r.p.Agent, ProjectKey: r.opts.ProjectKey,
		Runner: r.opts.Runner, Cwd: r.p.Cwd, Transcript: r.p.TranscriptPath,
		TmuxPane: r.opts.TmuxPane, Event: event, Source: r.p.Source, PeerName: peer.Name,
		PeerStatus: peer.Status, PeerMessaging: peer.Messaging, PeerNameSource: peer.NameSource,
		PeerSocket: peer.Socket,
	})
	if err != nil {
		r.logHubRefusal(err)
		r.log("register failed: %v", err)
	}
	r.learnLanguage(a)
	return a, err
}

// peerIdentity reads Claude Code's own session bookkeeping; generic / agy have none.
func (r *runner) peerIdentity() (peerIdentity, string) {
	if r.p.dialect() == DialectGeneric || r.p.dialect() == AgentAgy {
		return peerIdentity{}, ""
	}
	return readPeerIdentity(r.p.SessionID, r.opts.PeerSessionsDir)
}

func (r *runner) sessionStart() (client.AgentSession, error) {
	a, err := r.register(r.p.Event)
	if err != nil {
		return a, err // logged; the next event re-registers
	}
	if r.opts.CurrentFile != "" {
		if err := os.MkdirAll(filepath.Dir(r.opts.CurrentFile), 0o755); err == nil {
			_ = os.WriteFile(r.opts.CurrentFile, []byte(r.p.SessionID+"\n"), 0o644)
		}
	}
	r.log("registered")
	return a, nil
}

// heartbeat reports an event; an unknown session (hooks installed mid-session,
// or hub restarted with a fresh db) is registered first and the beat retried.
// ok is false when the hub could not be reached.
func (r *runner) heartbeat(hb client.SessionHeartbeat) (a client.AgentSession, ok bool) {
	peer, detail := r.peerIdentity()
	if detail != "" {
		r.log("peer identity unavailable: %s", detail)
	}
	hb.PeerName, hb.PeerNameSource, hb.PeerStatus = peer.Name, peer.NameSource, peer.Status
	hb.PeerMessaging = &peer.Messaging
	// The address follows the same rule as the flag: a beat always carries this
	// process's current value, so an address Claude Code dropped is cleared rather
	// than kept alive by a stale row.
	hb.PeerSocket = &peer.Socket
	// Terminal-session usage (N2 §A): read the transcript's new bytes on Stop /
	// SubagentStop / SessionEnd. The offset is only saved once the hub took the beat.
	var commitUsage func(bool)
	if hb.UsageDelta == nil {
		hb.UsageDelta, commitUsage = r.collectUsage()
	}
	if commitUsage != nil {
		sent := hb.UsageDelta != nil
		defer func() { commitUsage(ok || !sent) }()
	}
	// The hook's own cwd rides every beat: the web shows it as the session's
	// "current directory" (display only — registration keeps its own cwd).
	if hb.Cwd == "" {
		hb.Cwd = r.p.Cwd
	}
	a, err := r.api.HeartbeatSession(r.p.SessionID, hb)
	if err != nil && client.StatusOf(err) == 404 {
		if _, rerr := r.register(hb.Event); rerr == nil {
			a, err = r.api.HeartbeatSession(r.p.SessionID, hb)
		}
	}
	if err != nil {
		r.logHubRefusal(err)
		r.log("heartbeat failed: %v", err)
		return client.AgentSession{}, false
	}
	r.learnLanguage(a)
	return a, true
}

// beatAndLog is heartbeat plus a one-line trace of the resulting state. It
// returns the server's view of the session (zero when the beat failed) so a
// caller can act on what the server said — see noticeResult.
func (r *runner) beatAndLog(hb client.SessionHeartbeat) client.AgentSession {
	a, ok := r.heartbeat(hb)
	if !ok {
		return client.AgentSession{}
	}
	r.log("state=%s relay=%s wait=%s wait_detail=%s", a.State, a.RelayMode, a.WaitReason, a.WaitReasonDetail)
	return a
}

// noticeResult turns the server's `notice` into the hook's result: a session that
// was taken over on the web (§9.1 B) is announced to the person at THIS terminal,
// and nothing is blocked (the takeover process owns the conversation now).
func noticeResult(a client.AgentSession) Result {
	if a.Notice == "" {
		return Result{}
	}
	return Result{Notice: a.Notice}
}

// stop is the relay main path (design §7): while the server says this session
// waits — the human's explicit switch, the keyboard idle rule, or (on a
// terminal that cannot be probed at all) the time since their last input (R2) —
// the agent's last message becomes a turn and the hook blocks here until the
// human answers on the web.
func (r *runner) stop() Result {
	last, needsReply := r.lastMessage()
	if ObserveOnly(r.p.dialect()) {
		// The agent runs this hook detached: report the stop (state + last message)
		// and return — there is nothing to block and no way to inject a reply.
		r.beatAndLog(client.SessionHeartbeat{Event: r.p.Event, LastMessage: last, ClearProgress: true})
		return Result{}
	}
	// One keyboard reading, two uses (gofer-rhux): it is reported to the hub AND it is
	// what tells the job-wait decision whether the person is here.
	idle := idleSeconds()
	a, ok := r.heartbeat(client.SessionHeartbeat{
		Event: r.p.Event, LastMessage: last, IdleSec: &idle, ClearProgress: true,
	})
	if !ok {
		return Result{}
	}
	// The session belongs to a takeover job now (§9.1 B): say so at this terminal
	// and let the agent stop. Checked BEFORE the wait rules — this is not a wait,
	// it is a handoff.
	if a.Notice != "" {
		r.log("session handed off: %s", a.Notice)
		return Result{Notice: a.Notice}
	}
	reason := a.WaitReason
	if reason == "" {
		// Letters already waiting are delivered first when the person is away (mailbox
		// design: Stop 送达), independent of stop_job_wait; no turn is open here.
		if r.mayBlockForMail(a, idle) {
			if res, ok := r.stopMailBlock(); ok {
				return res
			}
		}
		// Not a relay wait (switch off, SUP-01 D supervision gate, or the auto rules
		// did not arm). The web-input relay stays off, but pending job watches still
		// need a delivery channel: once the Stop returns and the session idles,
		// nothing else could push a job-completion event in.
		if a.WatchCount > 0 {
			mode := r.stopJobWaitMode(a)
			if r.mayBlockForJobs(mode, a, idle) {
				return r.waitJobsOnly(a)
			}
			// gofer-rhux: the person is at the keyboard (or the setting says never), so
			// this Stop is released NOW instead of parking the terminal for the length
			// of a job. The notice is not lost: the next SessionStart /
			// UserPromptSubmit catch-up injects it (catchUp).
			r.log("relay not waiting and stop_job_wait=%s keeps the terminal free: %d watched job(s) wait for the next catch-up",
				mode, a.WatchCount)
		}
		if a.WaitReasonDetail != "" {
			r.log("relay off, released: %s but no watched job to wait for", a.WaitReasonDetail)
		} else {
			r.log("relay off, released")
		}
		return Result{}
	}
	// probeArmed marks the wait that exists only because the human is away AND
	// that the hook itself can end: it re-reads the keyboard every poll and lets
	// the server release the turn. An explicit switch is the human's to turn off
	// (typing in the terminal, or /off), and the turn-age fallback has no reading
	// to re-probe — its release arrives as a human-input event instead (Esc /
	// typing, handled server-side on UserPromptSubmit / Interrupt).
	probeArmed := reason == client.WaitIdleProbe
	// The server may cap the wait (wait_budget_sec: session.relay_on_wait_sec for
	// `on`, relay_auto_wait_sec for an auto-armed wait); an older server sends none.
	wait := r.opts.Wait
	if a.WaitBudgetSec > 0 {
		if budget := time.Duration(a.WaitBudgetSec) * time.Second; budget < wait {
			r.log("wait capped by server budget: %s (--wait %s)", budget, wait)
			wait = budget
		}
	}
	turn, err := r.api.OpenSessionTurn(r.p.SessionID, last, int64(wait/time.Second), needsReply)
	if err != nil {
		r.log("open turn failed: %v", err) // 409 = relay flipped off in between
		return Result{}
	}
	watched := []WatchedJob(nil)
	if a.WatchCount > 0 {
		watched = r.watchedJobs()
		if completed := r.releaseWatchedJobs(turn.ID, watched); len(completed) > 0 {
			return Result{Blocked: true, Reason: mergeWatchedTerminals(completed, r.lang())}
		}
	}
	// Letters already waiting go out now: the server closes this turn and takes them in one
	// operation, so a web reply and a letter cannot both win (a lost race falls through to
	// the wait loop, which then consumes the web answer).
	if a.MailPending > 0 && CatchUpAgent(r.p.dialect()) {
		if res, ok := r.stopMailTurn(turn.ID); ok {
			return res
		}
	}
	pollSec := r.opts.PollSec
	if len(watched) > 0 && pollSec > 5 {
		pollSec = 5
	}
	if probeArmed && pollSec > autoArmPollSec {
		// The human's return can only be noticed at a poll boundary, so an
		// idle-armed wait re-reads the keyboard more often than a switched-on one.
		pollSec = autoArmPollSec
	}
	r.log("turn %s open (reason=%s), waiting up to %s", turn.ID, reason, wait)
	deadline := r.opts.now().Add(wait)
	failures := 0
	for {
		remaining := time.Until(deadline)
		if r.opts.now().After(deadline) || remaining <= 0 {
			break
		}
		wait := pollSec
		if rs := int(remaining / time.Second); rs < wait {
			wait = rs
		}
		if wait < 1 {
			wait = 1
		}
		st, err := r.api.WaitSessionTurn(r.p.SessionID, turn.ID, wait)
		if err != nil {
			failures++
			r.log("wait failed (%d/%d): %v", failures, transientRetries, err)
			if failures >= transientRetries || client.StatusOf(err) == 404 {
				return Result{}
			}
			r.opts.sleep(transientBackoff)
			continue
		}
		failures = 0
		// Re-read the watches on every poll instead of trusting the count taken when the
		// Stop began: a watch added meanwhile (a held job parked, a job approved from
		// elsewhere) must be honoured, not only the ones that existed at Stop time.
		watched = r.watchedJobs()
		if completed := r.releaseWatchedJobs(turn.ID, watched); len(completed) > 0 {
			return Result{Blocked: true, Reason: mergeWatchedTerminals(completed, r.lang())}
		}
		switch st.Outcome {
		case "answered":
			reply := strings.TrimSpace(st.Decision.Answer)
			if strings.EqualFold(reply, OffCommand) {
				// /off means "stop waiting altogether", i.e. the explicit off mode (not
				// the automatic rules) — the legacy boolean form said the same thing.
				if _, err := r.api.SetSessionRelayMode(r.p.SessionID, client.RelayModeOff); err != nil {
					r.log("relay off failed: %v", err)
				}
				r.log("answered /off, released")
				return Result{}
			}
			r.log("answered (%d bytes), continuing", len(reply))
			return Result{Blocked: true, Reason: webReplyContinuation(reply, st.Decision.AnsweredBy)}
		case "relay_off":
			// The auto rules stopped arming mid-wait (typically: an approved job started
			// running, which makes the caller "supervising"). Releasing silently would
			// leave the session idle with the job's end notice undelivered, so a session
			// that still has watched jobs keeps waiting for job events only.
			if len(watched) > 0 && r.stopJobWaitMode(a) != config.StopJobWaitNever {
				r.log("turn %s, relay off but %d watched job(s) pending, waiting for job events only", st.Outcome, len(watched))
				a.WatchCount = len(watched)
				return r.waitJobsOnly(a)
			}
			r.log("turn %s, released", st.Outcome)
			return Result{}
		case "expired":
			r.log("turn %s, released", st.Outcome)
			return Result{}
		}
		if probeArmed && r.releasedOnUserReturn(turn.ID) {
			return Result{}
		}
	}
	r.log("wait budget exhausted, released")
	_, _ = r.api.HeartbeatSession(r.p.SessionID, client.SessionHeartbeat{Event: r.p.Event, State: "idle"})
	return Result{}
}

// stopJobWaitMode resolves what this Stop should do about the session's watched jobs
// (session.stop_job_wait, gofer-rhux). This machine's own config wins when it sets the
// key; otherwise the SERVER's setting (carried on the session) decides, so a hook in a
// container with no config file of its own still obeys the operator; otherwise the
// shipped default (`away`).
func (r *runner) stopJobWaitMode(a client.AgentSession) string {
	if oneOfStopJobWait(r.opts.StopJobWait) {
		return r.opts.StopJobWait
	}
	if oneOfStopJobWait(a.StopJobWait) {
		return a.StopJobWait
	}
	return config.StopJobWaitAway
}

// oneOfStopJobWait reports whether v is one of the three spellings. An empty value (the
// key is unset) or a typo is not: both fall through to the next source, and finally to
// `away`, never to the old "block on every pending job".
func oneOfStopJobWait(v string) bool {
	switch v {
	case config.StopJobWaitAway, config.StopJobWaitAlways, config.StopJobWaitNever:
		return true
	}
	return false
}

// mayBlockForJobs decides whether this Stop may park the terminal on a.pending jobs.
// The knob means what it says:
//
//   - `always` — yes (the behaviour before the knob: any pending watched job blocks);
//   - `never` — no: the notice is caught up by the next SessionStart / UserPromptSubmit;
//   - `away` (default) — only when the person is away, by the SAME reading the relay
//     itself uses: the explicit switch (`on`), or `auto` with a keyboard idle of at
//     least auto_relay_idle_sec. An UNKNOWN reading (-1: no desktop to probe) is not
//     evidence of absence and counts as "the person is here", and so does an explicit
//     `off` — whoever turned the relay off chose to sit at this terminal.
//
// In practice `away` blocks in the one case the relay's own rules leave to the hook: a
// session whose auto-arm is gated by SUP-01 D (its caller has live jobs) but whose
// person has demonstrably walked away. Somebody at the keyboard keeps their terminal.
func (r *runner) mayBlockForJobs(mode string, a client.AgentSession, idle int64) bool {
	switch mode {
	case config.StopJobWaitAlways:
		return true
	case config.StopJobWaitNever:
		return false
	}
	switch a.RelayMode {
	case client.RelayModeOn:
		return true
	case client.RelayModeAuto:
		return idle >= 0 && r.opts.AutoRelayIdleSec > 0 && idle >= int64(r.opts.AutoRelayIdleSec)
	}
	return false
}

// waitJobsOnly is the Stop path of a session that does NOT relay web input but
// still has pending job watches: block (within the --wait budget) until a watched
// job reaches a terminal state, then hand its "[gofer · job 完成]" notice to the
// agent as the block reason. No turn is opened, so nothing reaches the web and a
// web reply is never injected. Released when every watch is gone (delivered or
// removed) or the budget runs out; a still-pending watch is then caught up by
// the next SessionStart / UserPromptSubmit. A wait that began while the session
// had sub-agents running ALSO ends as soon as they are all done (gofer-7lac).
func (r *runner) waitJobsOnly(a client.AgentSession) Result {
	r.log("relay not waiting (mode=%s) but %d watched job(s) pending (%s), waiting up to %s for job events only",
		a.RelayMode, a.WatchCount, strings.TrimSpace(a.WaitReasonDetail), r.opts.Wait)
	// gofer-fv6a: tell the hub this Stop is PARKING on the watched jobs. Nothing else
	// would let it know the terminal is sitting in this wait loop instead of having
	// returned, and until it knows, a job-end notice is claimed away and handed to the
	// messenger — whose peer message cannot reach an agent blocked here, so it waited
	// for the next human prompt. With the park announced the hub leaves the notice to
	// the watch this loop polls (sessionrelay.NotifyJobEnded).
	if secs := int(r.opts.Wait / time.Second); secs > 0 {
		r.heartbeat(client.SessionHeartbeat{StopParkSec: &secs})
		defer func() {
			secs := 0
			r.heartbeat(client.SessionHeartbeat{StopParkSec: &secs})
		}()
	}
	// gofer-7lac: this wait covers the session's sub-agents too. Claude Code raises
	// SubagentStop when one finishes and hands the main agent a turn carrying its
	// result, but that turn cannot arrive while the terminal is parked here — and
	// the server's own sub-agent release (sessionrelay.noteSubagent) only settles
	// relay turns. So a wait entered with sub-agents running lets go as soon as
	// none is left. A wait entered without them keeps the old behaviour.
	awaitSubagents := a.SubagentCount > 0
	if awaitSubagents {
		r.log("%d sub-agent(s) running, also releasing when the last one finishes", a.SubagentCount)
	}
	pollSec := r.opts.PollSec
	if pollSec > autoArmPollSec {
		pollSec = autoArmPollSec
	}
	deadline := r.opts.now().Add(r.opts.Wait)
	failures := 0
	for {
		list, err := r.api.ListSessionWatches(r.p.SessionID)
		if err != nil {
			failures++
			r.log("list job watches failed (%d/%d): %v", failures, transientRetries, err)
			if failures >= transientRetries || client.StatusOf(err) == 404 {
				return Result{}
			}
		} else {
			failures = 0
			jobs := watchedFromRows(list.Watches)
			// A watched job's notice wins over the sub-agent release: the main agent is
			// woken with its result either way, and the job's own notice is the one the
			// catch-up could not have delivered.
			if done := r.deliverTerminal(jobs); len(done) > 0 {
				r.log("watched job(s) finished while relay off, delivering %d notice(s)", len(done))
				return Result{Blocked: true, Reason: mergeWatchedTerminals(done, r.lang())}
			}
			if len(jobs) == 0 {
				r.log("no watched jobs left, released")
				return Result{}
			}
			if awaitSubagents && list.SubagentCount == 0 {
				r.log("sub-agent(s) finished, released so the agent can read their results")
				return Result{}
			}
		}
		remaining := deadline.Sub(r.opts.now())
		if remaining <= 0 {
			break
		}
		step := time.Duration(pollSec) * time.Second
		if remaining < step {
			step = remaining
		}
		r.opts.sleep(step)
		if !r.opts.now().Before(deadline) {
			break
		}
	}
	r.log("wait budget exhausted with watched jobs still pending, released")
	return Result{}
}

// catchUp injects the notices of watched jobs that already finished but were never
// delivered (the Stop that should have carried them was released, or the session
// was idle when they ended) as additional context on SessionStart /
// UserPromptSubmit. Only for agents whose hook output reaches the model (claude,
// codex): omp's extension discards it and jcode runs detached, so consuming the
// watch there would lose the notice.
func (r *runner) catchUp(res Result, a client.AgentSession) Result {
	return r.catchUpMail(r.catchUpJobs(res, a), a)
}

// catchUpJobs is catchUp's job-notice half.
func (r *runner) catchUpJobs(res Result, a client.AgentSession) Result {
	if a.WatchCount == 0 || !CatchUpAgent(r.p.dialect()) {
		return res
	}
	listed, err := r.api.ListSessionWatches(r.p.SessionID)
	if err != nil {
		r.log("catch-up list job watches failed: %v", err)
		return res
	}
	done := r.deliverTerminal(watchedFromRows(listed.Watches))
	if len(done) == 0 {
		return res
	}
	r.log("catch-up: injecting %d undelivered job notice(s)", len(done))
	res.Context = mergeWatchedTerminals(done, r.lang())
	return res
}

// TopicReminder is the one line SessionStart adds to additionalContext while the session has no
// topic of its own. It is context for the agent, not a prompt a person typed, so it wears the
// generic hint prefix.
var TopicReminder = msgprefix.Format(msgprefix.Hint, "", "This session has no topic recorded yet. When you know the task, run: "+
	"gofer session topic \"<one-sentence topic>\" --scope <sub-path>  (so other sessions and the person can find who works on what).")

// topicReminder appends TopicReminder to the SessionStart context when the register answer
// shows no topic of its own (empty, or only the server's inferred one). It is appended after
// whatever catch-up already put there, never in place of it, and only for agents whose hook
// output reaches the model.
func (r *runner) topicReminder(res Result, a client.AgentSession) Result {
	if !CatchUpAgent(r.p.dialect()) || (a.Topic != "" && a.TopicSource != "inferred") {
		return res
	}
	if res.Context != "" {
		res.Context += "\n\n"
	}
	res.Context += TopicReminder
	return res
}

// CatchUpAgent reports whether the agent's SessionStart / UserPromptSubmit hook
// output (hookSpecificOutput.additionalContext) is fed to the model.
func CatchUpAgent(dialect string) bool {
	return dialect == AgentClaude || dialect == AgentCodex || dialect == AgentAgy || dialect == DialectGeneric
}

// deliverTerminal acks the terminal jobs among jobs (no relay turn involved) and
// returns them when this hook won the delivery.
func (r *runner) deliverTerminal(jobs []WatchedJob) []WatchedJob {
	term := make([]WatchedJob, 0, len(jobs))
	ids := make([]string, 0, len(jobs))
	for _, j := range jobs {
		if isTerminalStatus(j.Status) {
			term = append(term, j)
			ids = append(ids, j.ID)
		}
	}
	if len(term) == 0 {
		return nil
	}
	ok, err := r.api.CompleteSessionWatches(r.p.SessionID, ids)
	if err != nil || !ok {
		r.log("ack watched jobs failed: completed=%v err=%v", ok, err)
		return nil
	}
	return term
}

func watchedFromRows(rows []client.SessionJobWatch) []WatchedJob {
	out := make([]WatchedJob, 0, len(rows))
	for _, row := range rows {
		out = append(out, WatchedJob{ID: row.JobID, Title: row.Title, Status: row.Status,
			ExitCode: row.ExitCode, StartedAt: row.StartedAt, EndedAt: row.EndedAt,
			Duration: time.Duration(row.Duration) * time.Second, Error: row.Error})
	}
	return out
}

func (r *runner) watchedJobs() []WatchedJob {
	listed, err := r.api.ListSessionWatches(r.p.SessionID)
	if err != nil {
		r.log("list job watches failed: %v", err)
		return nil
	}
	out := make([]WatchedJob, 0, len(listed.Watches))
	for _, row := range listed.Watches {
		out = append(out, WatchedJob{ID: row.JobID, Title: row.Title, Status: row.Status,
			ExitCode: row.ExitCode, StartedAt: row.StartedAt, EndedAt: row.EndedAt,
			Duration: time.Duration(row.Duration) * time.Second, Error: row.Error})
	}
	return out
}

func (r *runner) releaseWatchedJobs(turnID string, jobs []WatchedJob) []WatchedJob {
	term := make([]WatchedJob, 0, len(jobs))
	for _, item := range jobs {
		if !isTerminalStatus(item.Status) {
			continue
		}
		term = append(term, item)
	}
	if len(term) == 0 {
		return nil
	}
	ids := make([]string, 0, len(term))
	for _, item := range term {
		ids = append(ids, item.ID)
	}
	completed, err := r.api.CompleteSessionWatchTurn(r.p.SessionID, turnID, ids)
	if err != nil || !completed {
		r.log("complete watched turn failed: completed=%v err=%v", completed, err)
		return nil
	}
	return term
}

// isTerminalStatus is "the watched job needs the supervisor now": a terminal status,
// or needs_review — the agent has finished and the job waits for the supervisor's
// verdict, so waiting on for a terminal status would park the session until a human
// happened to type.
func isTerminalStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "done", "failed", "cancelled", "canceled", "timeout", "rejected", "expired", "needs_review":
		return true
	default:
		return false
	}
}

// releasedOnUserReturn reports this round's keyboard reading to the server,
// which owns the threshold and decides whether it means "the human is back"
// (then it closes the turn with released_by=user_returned). A hub that cannot
// answer is simply ignored: the wait continues.
func (r *runner) releasedOnUserReturn(turnID string) bool {
	sec := idleSeconds()
	released, err := r.api.ReleaseSessionTurn(r.p.SessionID, turnID, sec)
	if err != nil {
		r.log("release probe failed: %v", err)
		return false
	}
	if released {
		r.log("user returned (idle %ds), release confirmed", sec)
	}
	return released
}

// lastMessage picks the agent's last assistant text: Codex hands it over on
// stdin, Claude keeps it in the transcript. The needs-reply marker is judged on
// the FULL text and stripped before truncation (a long reply would otherwise lose
// its last line, which is where the marker sits), so what is relayed never
// carries the marker.
func (r *runner) lastMessage() (msg string, needsReply bool) {
	full := strings.TrimSpace(r.p.LastAssistantMessage)
	if full == "" && r.p.TranscriptPath != "" && r.p.dialect() != DialectGeneric {
		// maxBytes 0 = no truncation here; truncate happens after the marker split.
		text, err := LastAssistantTextForDialectIn(r.lang(), r.p.dialect(), r.p.TranscriptPath, 0)
		if err != nil {
			r.log("transcript read failed: %v", err)
		} else {
			full = text
		}
	}
	if full == "" {
		return noMessageFallback(r.lang()), false
	}
	body, needs := needsreply.Split(full)
	if strings.TrimSpace(body) == "" {
		return noMessageFallback(r.lang()), needs
	}
	return truncate(r.lang(), body, r.opts.MaxMessage), needs
}

// webReplyContinuation is what the Stop hands the agent when its relay turn was
// answered: a person's reply wears the web-reply prefix with the speaker's name.
// A gofer system message that reached the session as a turn answer (a job-end
// notice sent to a WAITING session goes through Say) keeps its own line instead —
// it is machine text that must not read as a web reply (gofer-11gk).
func webReplyContinuation(reply, user string) string {
	if msgprefix.IsSystem(reply) {
		return reply
	}
	return webReplyLine(user, reply)
}

// isHarnessInput is the single verdict for "this UserPromptSubmit is not a
// human typing": the agent flagged it injected (generic hook), the prompt text
// looks harness-generated (IsHarnessPrompt), or it is a person's web reply that
// GOFER typed into this terminal (path A / the Stop continuation) — a person at
// the keyboard does not write the web prefix, so relay must stay on.
func isHarnessInput(p Payload) bool {
	return p.Injected || IsHarnessPrompt(p.Prompt) || isDeliveredPersonReply(p.Prompt)
}

// isDeliveredPersonReply reports whether a prompt is a person's message that
// gofer delivered into this terminal (it wears a person's prefix). It is NOT part
// of IsHarnessPrompt: that function answers "did the harness write this text",
// while this one answers "did gofer type a person's words here".
func isDeliveredPersonReply(prompt string) bool {
	kind, person := msgprefix.Classify(prompt)
	return person && (kind == msgprefix.WebReply || kind == msgprefix.WebMessage)
}

// IsHarnessPrompt reports whether a UserPromptSubmit prompt was generated by
// the agent harness rather than typed by a human: empty, a gofer system message
// (msgprefix's "[gofer · …]" prefixes — the job-end lines of the Stop wait and
// its catch-up, a hint), or tagged system content (`<task-notification>`,
// `<system-reminder>`, anything starting with an XML-ish tag).
//
// A person's message ("[来自 web…]") is NOT harness text: see
// isDeliveredPersonReply for the "gofer typed it here" half.
func IsHarnessPrompt(prompt string) bool {
	t := strings.TrimSpace(prompt)
	switch {
	case t == "":
		return true
	case msgprefix.IsSystem(t):
		return true
	case isMailInjection(t):
		return true // gofer mailbox injection (<gofer-mail …> / <gofer-mail-wake/>), see mail_tags.go
	case len(t) > 1 && t[0] == '<' && (t[1] == '/' || (t[1] >= 'a' && t[1] <= 'z') || (t[1] >= 'A' && t[1] <= 'Z')):
		return true // XML-ish tag such as <task-notification> / <system-reminder>
	case strings.Contains(t, "<task-notification>"), strings.Contains(t, "<system-reminder>"):
		return true
	}
	return false
}

// head returns the first n runes of s on one line (log helper).
func head(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if rs := []rune(s); len(rs) > n {
		return string(rs[:n]) + "…"
	}
	return s
}

// makeTitle names a session from its cwd and the first prompt:
// "<cwd base>: <first line of prompt, ≤40 runes>".
func makeTitle(cwd, prompt string) string {
	base := filepath.Base(strings.TrimRight(cwd, "/\\"))
	if base == "." || base == "" || base == string(filepath.Separator) {
		base = cwd
	}
	line := strings.TrimSpace(prompt)
	if i := strings.IndexAny(line, "\r\n"); i >= 0 {
		line = strings.TrimSpace(line[:i])
	}
	if utf8.RuneCountInString(line) > 40 {
		rs := []rune(line)
		line = string(rs[:40]) + "…"
	}
	if line == "" {
		return base
	}
	return base + ": " + line
}

func shortID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

// BlockJSON renders the Stop-hook continuation both Claude Code and Codex
// understand (legacy `decision` form): the reason becomes the next prompt.
func BlockJSON(reason string) []byte {
	b, _ := json.Marshal(map[string]string{"decision": "block", "reason": reason})
	return b
}
