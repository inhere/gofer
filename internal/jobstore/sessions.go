package jobstore

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/inhere/gofer/internal/authz"
	"github.com/inhere/gofer/internal/i18n"
)

// Agent-session states (session relay, design SESS-01 §5). A session is
// registered by the agent CLI's hooks (SessionStart) and moves between states
// as hook events arrive:
//
//	running ─Stop(relay off)─▶ idle ─UserPromptSubmit─▶ running
//	running ─Stop(relay on)──▶ waiting_reply ─answer─▶ running
//	running ─Notification────▶ needs_attention (display only)
//	*       ─SessionEnd──────▶ ended
//	*       ─silent too long─▶ offline ─any register/heartbeat─▶ running (or the event's state)
//
// handed_off is path B's state (design §9.1 B): a pty job started with
// `--resume` continues THIS session, so the terminal that registered it stops
// relaying (its stops no longer open turns) until the takeover is released.
const (
	SessionRunning        = "running"
	SessionIdle           = "idle"
	SessionWaitingReply   = "waiting_reply"
	SessionNeedsAttention = "needs_attention"
	SessionHandedOff      = "handed_off"
	SessionEnded          = "ended"
	// SessionOffline is set by the staleness sweep (MarkStaleSessionsOffline): the
	// session stopped heart-beating without a SessionEnd, so its process may well be
	// dead. Unlike ended it is a guess — any later register/heartbeat revives it.
	SessionOffline = "offline"
)

// Relay modes (SESS-01 R1): the per-session switch that decides whether a Stop
// waits for a web reply. `on` waits on every Stop (the human flipped it on),
// `off` never waits, and `auto` (the default) leaves the decision to the
// server's rules — the keyboard idle probe, or the last-human-input fallback
// for a terminal that cannot be probed at all.
const (
	RelayModeAuto = "auto"
	RelayModeOn   = "on"
	RelayModeOff  = "off"
)

// ValidRelayMode reports whether m is one of the relay modes.
func ValidRelayMode(m string) bool {
	switch m {
	case RelayModeAuto, RelayModeOn, RelayModeOff:
		return true
	}
	return false
}

// ValidSessionState reports whether s is one of the agent-session states.
func ValidSessionState(s string) bool {
	switch s {
	case SessionRunning, SessionIdle, SessionWaitingReply, SessionNeedsAttention, SessionHandedOff, SessionEnded, SessionOffline:
		return true
	}
	return false
}

// maxSessionLastMessage caps the stored last assistant message (bytes). The
// hook already truncates; this is the store-side guard so a runaway payload
// cannot bloat the row.
const maxSessionLastMessage = 64 * 1024
const maxSessionMessageLog = 1 << 20
const maxSessionOutbox = 1 << 20

// truncatedMessageSuffix is the marker appended to a stored session message cut at the cap:
// a newline and the catalog's marker (jobstore.session.truncated) in the store's language.
func (s *Store) truncatedMessageSuffix(sid string) string {
	var project string
	_ = s.db.QueryRow(`SELECT COALESCE(project_key,'') FROM agent_sessions WHERE session_id = ?`, sid).Scan(&project)
	return "\n" + i18n.T(s.textLang(project), "jobstore.session.truncated")
}

func (s *Store) capSessionMessage(sid, msg string) string {
	if len(msg) <= maxSessionLastMessage {
		return msg
	}
	suffix := s.truncatedMessageSuffix(sid)
	limit := maxSessionLastMessage - len(suffix)
	for limit > 0 && !utf8.RuneStart(msg[limit]) {
		limit--
	}
	return msg[:limit] + suffix
}

// SetSessionMessageLogRoot selects storage.root independently of a custom db_path.
func (s *Store) SetSessionMessageLogRoot(root string) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	s.sessionMessageLogRoot = root
}

func (s *Store) sessionMessageLogPath(sid string) (string, error) {
	if sid == "" || sid == "." || sid == ".." || strings.ContainsAny(sid, "/\\:\x00") {
		return "", fmt.Errorf("jobstore: invalid session id for message log")
	}
	return filepath.Join(s.sessionMessageLogRoot, "sessions", sid+".md"), nil
}

// ReadSessionMessageLog returns the bounded plain Markdown history for a session.
func (s *Store) ReadSessionMessageLog(sid string) ([]byte, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	path, err := s.sessionMessageLogPath(sid)
	if err != nil {
		return nil, err
	}
	return os.ReadFile(path)
}

// SessionMessage is one immutable state record in a web-to-agent outbox.
// Readers collapse records with the same ID to the newest status.
type SessionMessage struct {
	ID        string `json:"id"`
	SessionID string `json:"session_id"`
	Text      string `json:"text"`
	Operator  string `json:"operator,omitempty"`
	Status    string `json:"status"`
	Channel   string `json:"channel,omitempty"`
	JobID     string `json:"job_id,omitempty"`
	// DecisionID is the relay turn this message answered (channel turn) or the audit row a
	// deliver-ladder path recorded; "" for the messenger and for messages from before it was kept.
	DecisionID string `json:"decision_id,omitempty"`
	Error      string `json:"error,omitempty"`
	CreatedAt  int64  `json:"created_at"`
	UpdatedAt  int64  `json:"updated_at"`
	// Direction is "" for a web-to-session message and SessionMessageReply for the
	// session's own answer to one (gofer-6er0). Source / Peer / ReplyTo only apply
	// to replies: who reported it (SessionReplySource*), the Claude Code address it
	// was sent to (or the peer name it came from), and the web message it follows.
	Direction string `json:"direction,omitempty"`
	Source    string `json:"source,omitempty"`
	Peer      string `json:"peer,omitempty"`
	ReplyTo   string `json:"reply_to,omitempty"`
}

// SessionMessageReply is the Direction of a session's reply to a web message.
const SessionMessageReply = "reply"

// Reply sources: the target session's own hook (its SendMessage, captured
// verbatim) or the resident messenger that received that SendMessage.
const (
	SessionReplySourceSession   = "session"
	SessionReplySourceMessenger = "messenger"
)

const (
	SessionMessageQueued    = "queued"
	SessionMessageDelivered = "delivered"
	SessionMessageFailed    = "failed"
	// SessionMessageDelivering is a message handed to an internal delivery job that had
	// BEGUN but had not finished when gofer's wait window elapsed (an update waiting for
	// idle can hold such a job for minutes): it is on its way, and the record is written
	// back to delivered / failed when the job ends (gofer-qzv5).
	SessionMessageDelivering = "delivering"
	// SessionMessageUndelivered is a message whose delivery provably never happened
	// (the ladder never started it, or its job was cancelled before it ran), so
	// resending it cannot deliver the text twice — the web offers a retry for exactly
	// this state and for no other failure.
	SessionMessageUndelivered = "undelivered"
)

func (s *Store) sessionOutboxPath(sid string) (string, error) {
	if sid == "" || sid == "." || sid == ".." || strings.ContainsAny(sid, "/\\:\x00") {
		return "", fmt.Errorf("jobstore: invalid session id for outbox")
	}
	return filepath.Join(s.sessionMessageLogRoot, "sessions", sid+".outbox.jsonl"), nil
}

// AppendSessionOutbox appends one immutable message state record.
func (s *Store) AppendSessionOutbox(m SessionMessage) error {
	defer s.emit(Change{Kind: ChangeSession})
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	path, err := s.sessionOutboxPath(m.SessionID)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write(append(b, '\n'))
	return err
}

// ReadSessionOutbox returns the latest state for each message in send order.
func (s *Store) ReadSessionOutbox(sid string) ([]SessionMessage, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	path, err := s.sessionOutboxPath(sid)
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return []SessionMessage{}, nil
	}
	if err != nil {
		return nil, err
	}
	if len(b) > maxSessionOutbox {
		b = b[len(b)-maxSessionOutbox:]
		if i := bytes.IndexByte(b, '\n'); i >= 0 {
			b = b[i+1:]
		}
	}
	latest := make(map[string]SessionMessage)
	order := make([]string, 0)
	for _, line := range bytes.Split(b, []byte{'\n'}) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var m SessionMessage
		if json.Unmarshal(line, &m) != nil || m.ID == "" {
			continue
		}
		if _, ok := latest[m.ID]; !ok {
			order = append(order, m.ID)
		}
		latest[m.ID] = m
	}
	out := make([]SessionMessage, 0, len(order))
	for _, id := range order {
		out = append(out, latest[id])
	}
	return out, nil
}

func (s *Store) appendSessionMessageLogLocked(sid, event, msg string, now int64) error {
	path, err := s.sessionMessageLogPath(sid)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("jobstore: create session log dir: %w", err)
	}
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("jobstore: read session log: %w", err)
	}
	event = strings.Join(strings.Fields(event), " ")
	entry := fmt.Sprintf("## %s · %s\n\n%s\n\n", time.Unix(now, 0).UTC().Format(time.RFC3339), event, msg)
	data = append(data, entry...)
	if len(data) > maxSessionMessageLog {
		cut := len(data) / 2
		if next := bytes.Index(data[cut:], []byte("\n## ")); next >= 0 {
			cut += next + 1
		} else {
			for cut < len(data) && !utf8.RuneStart(data[cut]) {
				cut++
			}
		}
		data = data[cut:]
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return fmt.Errorf("jobstore: write session log: %w", err)
	}
	return nil
}

// AgentSession is a terminal agent CLI session (Claude Code / Codex) registered
// with the hub so the web can observe it and relay replies into it. SessionID is
// the CLI's own session id (the hook stdin `session_id`). Timestamps are unix
// seconds.
type AgentSession struct {
	SessionID  string
	Agent      string
	ProjectKey string
	Runner     string
	Cwd        string
	Title      string
	Transcript string
	TmuxPane   string
	// CallerID is the AUTHENTICATED caller that registered this session (the
	// bearer token's id, server-stamped — never client-supplied). It is the
	// session's owner: SUP-01 D uses it to (a) refuse a reply from anybody else
	// and (b) know whose live jobs mean the human is supervising rather than
	// away. "" for a session registered before this column existed, or by a hook
	// on a server with no tokens configured — there is nobody to compare against.
	CallerID string
	State    string
	// RelayMode is the switch itself (auto | on | off) and the source of truth
	// for the relay rules (see RelayModeAuto).
	RelayMode string
	// InjectMode is how a message that has to be TYPED into the terminal is handled
	// (design 2026-10-22 D5): auto = only when the input area is confirmed empty,
	// hold = never type (the message waits for the session's next hook), force = type
	// without looking (the pre-guard behaviour). "" reads back as auto.
	InjectMode  string
	TurnNo      int64
	LastMessage string
	LastEvent   string
	LastSeenAt  int64
	// LastActivityAt (gofer-sera) is when a human or the agent last did something REAL
	// (unix seconds), as opposed to LastSeenAt, which EVERY hook beat stamps — a
	// Notification (Claude Code's idle reminder, its generic permission notice) or the
	// away summary's SubagentStop included. The idle rules measure a session's silence
	// from ActivityAt, so those beats cannot postpone a wake. 0 = never recorded (a row
	// from before the column existed); ActivityAt then falls back to LastSeenAt.
	LastActivityAt int64
	StartedAt      int64
	EndedAt        int64
	// IdleSec is the system input idle time (seconds) the hook reported last;
	// -1 = unknown / never reported. The relay service derives its idle auto-arm
	// from this value (it is NOT the session's own idle time).
	IdleSec int64
	// LastHumanAt is when a HUMAN last acted in this session (unix seconds):
	// SessionStart / a UserPromptSubmit that was not injected. 0 = never seen.
	// Where no keyboard probe exists (containers without X11), the relay's
	// turn-age fallback anchors on this instead of IdleSec.
	LastHumanAt int64
	// HandedOffJobID / HandedOffAt describe path B's takeover (design §9.1 B):
	// the interactive pty job that continues this session, and when the handoff
	// happened. Both zero unless State is handed_off (cleared on release).
	HandedOffJobID string
	HandedOffAt    int64
	PeerName       string
	PeerNameSource string
	PeerStatus     string
	PeerMessaging  bool
	// PeerSocket is the session's own Claude Code messaging endpoint (Linux:
	// /…/cc-socks/<pid>.sock, Windows: \\.\pipe\LOCAL\cc-msg-<hex>). The server
	// validates it before storing; "" means "no address" and keeps the name path.
	// One address belongs to one row per runner (see clearPeerSocketOthersTx).
	PeerSocket   string
	ProgressText string
	ProgressAt   int64
	// LastCwd is the directory the hook reported on its most recent heartbeat — for
	// DISPLAY only ("current directory"). It never replaces Cwd (the registered
	// directory) and takes no part in the wake-up directory decision.
	LastCwd string
	// UsageJSON is the session's accumulated token usage (N2 §A) as the marshalled
	// runner.SessionUsage, "" when none was ever reported. Written only by
	// AddSessionUsage (additive), never by the upsert/touch paths.
	UsageJSON string
	// UsageAt is when AddSessionUsage last grew the usage (unix seconds; 0 = never). It
	// is one of the "last progress" signals the session nudge's stall check reads (N2 §E).
	UsageAt int64
	// RefusedCallerID / RefusedAt record the most recent hook report REFUSED because
	// it came from a caller that is not this session's owner (gofer-eh53): after a
	// token split the terminal keeps beating as the new identity, the owner check
	// rightly refuses it, and — without these two columns — nothing anywhere said
	// so (the state, the last message and the progress just froze). "" / 0 = nobody
	// was ever refused. The owner's own successful report clears them, and so does
	// an admin hand-over (TransferAgentSessionOwner).
	RefusedCallerID string
	RefusedAt       int64
	// Topic / Scope / TopicSource / TopicAt are the session's declared topic: one
	// sentence on what it works on, the project-relative sub-paths it owns, who set
	// them (SessionTopicSelf | SessionTopicHuman) and when (unix seconds). Written only
	// by SetSessionTopic — never by the register / heartbeat paths — and never holding
	// an inferred value (that one is derived at read time).
	Topic       string
	Scope       []string
	TopicSource string
	TopicAt     int64
	// HumanPrompts counts the HUMAN prompts this session saw (design 2026-10-20 §总体方案 1):
	// the short-session
	// rule reads it. It is only grown by IncrementSessionHumanPrompts; 0 = never counted
	// (a row written before the column existed).
	HumanPrompts int
	// StopParkUntil (gofer-fv6a) is the unix second until which this session's Stop
	// hook is parked, waiting on its watched jobs (the hook announces it on a
	// heartbeat, since nothing else tells the server that a Stop is sitting in its
	// wait loop instead of having returned). 0 = no park announced. A job-end notice
	// must not be claimed away from a parked hook: the messenger's peer message
	// cannot reach an agent that is blocked in its own Stop hook.
	StopParkUntil int64
	// MailPaused keeps letters queued while suppressing every delivery path.
	MailPaused bool
}

// Who set a session's topic (AgentSession.TopicSource). The read view adds a third
// value, "inferred", for a session with no topic of its own; it is never stored.
const (
	SessionTopicSelf  = "self"
	SessionTopicHuman = "human"
)

const selectSessionCols = `SELECT session_id, COALESCE(agent,''), COALESCE(project_key,''),
  COALESCE(runner,''), COALESCE(cwd,''), COALESCE(title,''), COALESCE(transcript,''),
  COALESCE(tmux_pane,''), COALESCE(caller_id,''), state, COALESCE(relay_mode,'auto'),
  COALESCE(idle_sec,-1), COALESCE(last_human_at,0), turn_no,
  COALESCE(last_message,''),
  COALESCE(last_event,''), last_seen_at, COALESCE(last_activity_at,0), started_at, COALESCE(ended_at,0),
  COALESCE(handed_off_job_id,''), COALESCE(handed_off_at,0), COALESCE(peer_name,''),
  COALESCE(peer_name_source,''), COALESCE(peer_status,''), COALESCE(peer_messaging,0), COALESCE(peer_socket,''), COALESCE(progress_text,''), COALESCE(progress_at,0),
  COALESCE(last_cwd,''), COALESCE(usage_json,''), COALESCE(usage_at,0),
  COALESCE(refused_caller_id,''), COALESCE(refused_at,0),
  COALESCE(topic,''), COALESCE(scope_json,''), COALESCE(topic_source,''), COALESCE(topic_at,0),
  COALESCE(human_prompts,0), COALESCE(stop_park_until,0), COALESCE(inject_mode,'auto'), COALESCE(mail_paused,0)
  FROM agent_sessions`

func scanSession(sc rowScanner) (AgentSession, error) {
	var a AgentSession
	var scopeJSON string
	err := sc.Scan(&a.SessionID, &a.Agent, &a.ProjectKey, &a.Runner, &a.Cwd, &a.Title,
		&a.Transcript, &a.TmuxPane, &a.CallerID, &a.State, &a.RelayMode,
		&a.IdleSec, &a.LastHumanAt, &a.TurnNo, &a.LastMessage,
		&a.LastEvent, &a.LastSeenAt, &a.LastActivityAt, &a.StartedAt, &a.EndedAt,
		&a.HandedOffJobID, &a.HandedOffAt, &a.PeerName, &a.PeerNameSource, &a.PeerStatus, &a.PeerMessaging, &a.PeerSocket,
		&a.ProgressText, &a.ProgressAt, &a.LastCwd, &a.UsageJSON, &a.UsageAt,
		&a.RefusedCallerID, &a.RefusedAt, &a.Topic, &scopeJSON, &a.TopicSource, &a.TopicAt, &a.HumanPrompts,
		&a.StopParkUntil, &a.InjectMode, &a.MailPaused)
	if err == nil && scopeJSON != "" {
		// A malformed value reads back as no scope rather than failing the whole row.
		_ = json.Unmarshal([]byte(scopeJSON), &a.Scope)
	}
	return a, err
}

// SetMailPaused pauses or resumes all mailbox delivery paths for one session. Letters remain pending
// and are delivered in their existing FIFO order when resumed.
func (s *Store) SetMailPaused(sid string, paused bool) (AgentSession, bool, error) {
	sid = strings.TrimSpace(sid)
	if sid == "" {
		return AgentSession{}, false, nil
	}
	defer s.emit(Change{Kind: ChangeSession})
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	res, err := s.db.Exec(`UPDATE agent_sessions SET mail_paused=? WHERE session_id=?`, boolInt(paused), sid)
	if err != nil {
		return AgentSession{}, false, fmt.Errorf("jobstore: set mail paused %q: %w", sid, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return AgentSession{}, false, err
	}
	a, ok, err := s.getSessionLocked(sid)
	return a, n > 0 && ok, err
}

// UpsertAgentSession registers a session or refreshes an existing one. On
// insert the row starts `running` (unless in.State is given) with started_at =
// now and relay_mode `auto` (unless in.RelayMode is given). On update only
// NON-EMPTY descriptive fields overwrite the stored ones
// (agent/project/runner/cwd/title/transcript/tmux_pane), last_seen_at is
// refreshed, and an `ended` session comes back to `running` (a resumed CLI
// session re-registers under the same id). in.LastHumanAt > 0 stamps
// last_human_at (see RegisterInput.Event == SessionStart); relay_mode and
// turn_no are never touched here. It returns the stored row.
func (s *Store) UpsertAgentSession(in AgentSession) (AgentSession, error) {
	a, _, err := s.upsertAgentSession(in, false)
	return a, err
}

// UpsertAgentSessionForOwner atomically rejects a re-registration when an
// existing non-empty caller_id belongs to another authenticated principal.
// Ordinary internal UpsertAgentSession retains its prior merge behavior.
func (s *Store) UpsertAgentSessionForOwner(in AgentSession) (AgentSession, bool, error) {
	return s.upsertAgentSession(in, true)
}

// ClaimAgentSessionOwner atomically pins an authenticated heartbeat to an
// ownerless legacy session. Existing owners are never replaced, and an empty
// caller cannot claim the row. A beat whose caller is NOT the stored owner is
// refused and noted on the row (RefusedCallerID / RefusedAt) so the web can say
// what is happening instead of showing a session that silently stopped moving;
// the owner's own beat clears that note.
func (s *Store) ClaimAgentSessionOwner(sessionID, callerID string) (AgentSession, bool, error) {
	sessionID, callerID = strings.TrimSpace(sessionID), strings.TrimSpace(callerID)
	if sessionID == "" || callerID == "" {
		return AgentSession{}, false, nil
	}
	now := s.unixNow()
	s.writeMu.Lock()
	res, err := s.db.Exec(`UPDATE agent_sessions SET caller_id=? WHERE session_id=? AND COALESCE(caller_id,'')=''`, callerID, sessionID)
	if err != nil {
		s.writeMu.Unlock()
		return AgentSession{}, false, fmt.Errorf("jobstore: claim owner for agent session %q: %w", sessionID, err)
	}
	changed, err := res.RowsAffected()
	if err != nil {
		s.writeMu.Unlock()
		return AgentSession{}, false, err
	}
	a, ok, readErr := s.getSessionLocked(sessionID)
	if readErr != nil {
		s.writeMu.Unlock()
		return AgentSession{}, false, readErr
	}
	if !ok || a.CallerID != callerID {
		if ok {
			s.noteSessionRefusalLocked(sessionID, callerID, now)
			// Return what is stored: the refusal note belongs in the answer too (the
			// caller of this method surfaced it nowhere else).
			if fresh, exists, ferr := s.getSessionLocked(sessionID); ferr == nil && exists {
				a = fresh
			}
		}
		s.writeMu.Unlock()
		return a, false, nil
	}
	if changed != 0 || a.RefusedCallerID != "" {
		s.clearSessionRefusalLocked(sessionID)
		s.emit(Change{Kind: ChangeSession})
	}
	s.writeMu.Unlock()
	return a, true, nil
}

// TransferAgentSessionOwner hands a session to another authenticated caller —
// the admin action behind `gofer session owner` / POST /v1/sessions/{sid}/owner
// (gofer-eh53). It is a single dedicated statement rather than a read-then-upsert:
// the row keeps its state, its turns and its watches, only the owner changes, and
// the refusal note goes away because it described the ownership that just ended.
// from is the owner it had (may be ""). ok is false when the session is unknown.
//
// The hand-over also REVOKES the session's own grants, in the same transaction
// (设计 §4: 「归属转移时，撤销授权与改 owner 在同一事务里完成」). Ownership is one of
// the conditions a session grant is judged by, so a grant of the previous owner stops
// applying the moment the owner changes anyway; revoking it says so in the row and in
// the audit trail instead of leaving a grant that looks live but never is. `by` names
// the caller that performed the hand-over (the revoked_by of those rows).
func (s *Store) TransferAgentSessionOwner(sessionID, callerID, by string) (a AgentSession, from string, ok bool, err error) {
	sessionID, callerID = strings.TrimSpace(sessionID), strings.TrimSpace(callerID)
	if sessionID == "" || callerID == "" {
		return AgentSession{}, "", false, nil
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	prev, exists, err := s.getSessionLocked(sessionID)
	if err != nil {
		return AgentSession{}, "", false, err
	}
	if !exists {
		return AgentSession{}, "", false, nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return AgentSession{}, "", false, fmt.Errorf("jobstore: begin transfer agent session %q: %w", sessionID, err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err = tx.Exec(`UPDATE agent_sessions SET caller_id=?, refused_caller_id=NULL, refused_at=0
  WHERE session_id=?`, callerID, sessionID); err != nil {
		return AgentSession{}, "", false, fmt.Errorf("jobstore: transfer agent session %q: %w", sessionID, err)
	}
	res, err := tx.Exec(`UPDATE auth_grants SET revoked_at=?, revoked_by=?
  WHERE subject=? AND revoked_at IS NULL`, s.unixNow(), by, authz.SubjectOf(authz.SubjectSession, sessionID))
	if err != nil {
		return AgentSession{}, "", false, fmt.Errorf("jobstore: revoke the grants of session %q: %w", sessionID, err)
	}
	if n, _ := res.RowsAffected(); n > 0 {
		if _, err := bumpAuthGrantsVersion(tx); err != nil {
			return AgentSession{}, "", false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return AgentSession{}, "", false, fmt.Errorf("jobstore: commit transfer agent session %q: %w", sessionID, err)
	}
	a, err = s.getSession(sessionID)
	if err != nil {
		return AgentSession{}, "", false, err
	}
	s.emit(Change{Kind: ChangeSession})
	return a, prev.CallerID, true, nil
}

// noteSessionRefusalLocked records (on the session itself) that callerID tried to
// report for a row somebody else owns, so "the hook quietly stopped updating"
// becomes something a human can see and fix. A caller-less report is not noted:
// there is no identity to show. The caller must hold writeMu. A note that cannot
// be written never fails the refusal it describes.
func (s *Store) noteSessionRefusalLocked(sessionID, callerID string, now int64) {
	if strings.TrimSpace(callerID) == "" {
		return
	}
	res, err := s.db.Exec(`UPDATE agent_sessions SET refused_caller_id=?, refused_at=?
  WHERE session_id=? AND COALESCE(caller_id,'')<>'' AND COALESCE(caller_id,'')<>?`, callerID, now, sessionID, callerID)
	if err != nil {
		slog.Warn("jobstore: record refused session owner failed", "session_id", sessionID, "caller_id", callerID, "err", err)
		return
	}
	if n, _ := res.RowsAffected(); n > 0 {
		s.emit(Change{Kind: ChangeSession})
	}
}

// clearSessionRefusalLocked drops the refusal note: the owner's own report landed,
// or an admin moved the session to the caller that kept being refused. The caller
// must hold writeMu.
func (s *Store) clearSessionRefusalLocked(sessionID string) {
	if _, err := s.db.Exec(`UPDATE agent_sessions SET refused_caller_id=NULL, refused_at=0
  WHERE session_id=? AND (COALESCE(refused_caller_id,'')<>'' OR COALESCE(refused_at,0)<>0)`, sessionID); err != nil {
		slog.Warn("jobstore: clear refused session owner failed", "session_id", sessionID, "err", err)
	}
}

func (s *Store) upsertAgentSession(in AgentSession, requireOwner bool) (AgentSession, bool, error) {
	notifyChange := !requireOwner
	defer func() {
		if notifyChange {
			s.emit(Change{Kind: ChangeSession})
		}
	}()
	sid := strings.TrimSpace(in.SessionID)
	if sid == "" {
		return AgentSession{}, false, errors.New("jobstore: UpsertAgentSession: empty session_id")
	}
	if in.State != "" && !ValidSessionState(in.State) {
		return AgentSession{}, false, fmt.Errorf("jobstore: UpsertAgentSession: invalid state %q", in.State)
	}
	now := s.unixNow()
	s.writeMu.Lock()
	existing, ok, err := s.getSessionLocked(sid)
	if err != nil {
		s.writeMu.Unlock()
		return AgentSession{}, false, err
	}
	if requireOwner && ok && existing.CallerID != "" && existing.CallerID != in.CallerID {
		s.noteSessionRefusalLocked(sid, in.CallerID, now)
		if fresh, exists, ferr := s.getSessionLocked(sid); ferr == nil && exists {
			existing = fresh
		}
		s.writeMu.Unlock()
		return existing, false, nil
	}
	if !ok {
		state := in.State
		if state == "" {
			state = SessionRunning
		}
		// A brand-new session starts `auto`: nobody has flipped the switch, so
		// the server's idle rules decide (R1).
		relayMode := in.RelayMode
		if relayMode == "" {
			relayMode = RelayModeAuto
		}
		// A brand-new session is a brand-new incarnation (design §4: 「会话每次新建……生成一个新的
		// 随机值」), minted by the database so it cannot collide with the value a rotation wrote.
		const q = `INSERT INTO agent_sessions
  (session_id, agent, project_key, runner, cwd, title, transcript, tmux_pane, caller_id, state,
	   relay_mode, turn_no, last_message, last_event, last_seen_at, last_activity_at, started_at, last_human_at, ended_at,
	   peer_name, peer_status, peer_messaging, peer_name_source, peer_socket, incarnation)
	  VALUES (?,?,?,?,?,?,?,?,?,?,?,0,NULL,?,?,?,?,?,NULL,?,?,?,?,?, lower(hex(randomblob(8))))`
		_, err = s.writeSessionRow(sid, in.PeerSocket, in.Runner, q, []any{sid, in.Agent, in.ProjectKey, in.Runner, in.Cwd, in.Title,
			in.Transcript, in.TmuxPane, in.CallerID, state, relayMode, in.LastEvent, now, now, now, in.LastHumanAt,
			in.PeerName, in.PeerStatus, in.PeerMessaging, in.PeerNameSource, in.PeerSocket})
		if err == nil {
			notifyChange = true
		}
		s.writeMu.Unlock()
		if err != nil {
			return AgentSession{}, false, fmt.Errorf("jobstore: insert agent session %q: %w", sid, err)
		}
		a, err := s.getSession(sid)
		return a, err == nil, err
	}
	pick := func(newV, oldV string) string {
		if strings.TrimSpace(newV) != "" {
			return newV
		}
		return oldV
	}
	state := existing.State
	if in.State != "" {
		state = in.State
	} else if state == SessionEnded || state == SessionOffline {
		state = SessionRunning
	}
	// last_human_at only ever moves FORWARD through an explicit stamp (>0);
	// a re-registration without one (a hook retrying mid-session) keeps the
	// stored evidence instead of clearing it.
	humanAt := existing.LastHumanAt
	if in.LastHumanAt > 0 {
		humanAt = in.LastHumanAt
	}
	peerName, peerStatus, peerMessaging, peerNameSource, peerSocket := existing.PeerName, existing.PeerStatus, existing.PeerMessaging, existing.PeerNameSource, existing.PeerSocket
	// reportedSocket is the address THIS report carried: only such a write may take
	// the address away from the other rows (writing the stored value back must not).
	reportedSocket := ""
	if strings.TrimSpace(in.PeerName) != "" || strings.TrimSpace(in.PeerStatus) != "" || in.PeerMessaging {
		peerName, peerStatus, peerMessaging, peerNameSource, peerSocket = in.PeerName, in.PeerStatus, in.PeerMessaging, in.PeerNameSource, in.PeerSocket
		reportedSocket = in.PeerSocket
	}
	// The runner this write leaves on the row: the label the peer-socket clean-up
	// compares against (an address is unique per runner).
	runner := pick(in.Runner, existing.Runner)
	// An ended session re-registering under the same id comes back to `running` — and gets a new
	// incarnation, so the grants of the life that ended stop applying (design §4).
	q := `UPDATE agent_sessions SET agent=?, project_key=?, runner=?, cwd=?, title=?,
	  transcript=?, tmux_pane=?, caller_id=?, state=?, last_event=?, last_human_at=?, last_seen_at=?, last_activity_at=?, ended_at=NULL,
	  peer_name=?, peer_status=?, peer_messaging=?, peer_name_source=?, peer_socket=?, ` + rotateIncarnationOnRevive
	if in.CallerID != "" && (existing.CallerID == "" || existing.CallerID == in.CallerID) {
		// The owner reported: whatever an earlier wrong-identity beat left behind is
		// stale and must not keep the session flagged in the web.
		q += `, refused_caller_id=NULL, refused_at=0`
	}
	q += ` WHERE session_id=?`
	_, err = s.writeSessionRow(sid, reportedSocket, runner, q, []any{pick(in.Agent, existing.Agent), pick(in.ProjectKey, existing.ProjectKey),
		runner, pick(in.Cwd, existing.Cwd), pick(in.Title, existing.Title),
		pick(in.Transcript, existing.Transcript), pick(in.TmuxPane, existing.TmuxPane),
		pick(in.CallerID, existing.CallerID),
		state, pick(in.LastEvent, existing.LastEvent), humanAt, now, now,
		peerName, peerStatus, peerMessaging, peerNameSource, peerSocket, state, sid})
	if err == nil {
		notifyChange = true
	}
	s.writeMu.Unlock()
	if err != nil {
		return AgentSession{}, false, fmt.Errorf("jobstore: update agent session %q: %w", sid, err)
	}
	a, err := s.getSession(sid)
	return a, err == nil, err
}

// rotateIncarnationOnRevive is the rule of design §4「化身轮换」 written once: a write that takes
// a session OUT of `ended` gives it a new incarnation, and every write that does not leaves it
// alone. It is appended to the SET clause of every statement that can move `state`, so no path
// can revive a session while a session grant of the previous life still names its incarnation.
//
// Because a `?` argument is not usable inside the CASE's second branch, the new state is passed
// in: `incarnation=CASE WHEN state='ended' AND ?<>'ended' THEN lower(hex(randomblob(8))) ELSE
// incarnation END`. The `state` the case reads is the row's OLD value (SQLite evaluates every SET
// expression against the original row), which is exactly the test design §4 asks for. The random
// value comes from SQLite — the same expression the migration backfill uses — so a rotation
// cannot be confused with a Go-side id, and a new session (an INSERT, or a row a rolled-back
// binary wrote) is given one by the same expression.
const rotateIncarnationOnRevive = `incarnation=CASE WHEN state='ended' AND ?<>'ended'
	  THEN lower(hex(randomblob(8))) ELSE incarnation END`

// SessionHeartbeat is the per-event update carried by TouchAgentSession. Empty
// fields are left unchanged; Title only fills an EMPTY stored title (the first
// user prompt names the session, later prompts do not rename it).
type SessionHeartbeat struct {
	Event       string
	State       string
	LastMessage string
	Title       string
	// IdleSec is the hook's system input idle reading. nil = this event carried
	// none, so the stored value stays (a beat must never clear evidence the
	// human is away, nor invent it).
	IdleSec *int64
	// HumanInput marks an event that PROVES a human acted in this session (a
	// non-injected UserPromptSubmit, or the SessionStart registration): it stamps
	// last_human_at = now, the anchor of the relay's turn-age fallback.
	HumanInput bool
	// CallerID fills an EMPTY caller_id (SUP-01 D): a session registered before
	// the column existed, or by a hook that did not authenticate, gets its owner
	// at the first beat that does. An owner already recorded is never replaced.
	CallerID       string
	PeerName       string
	PeerNameSource string
	PeerStatus     string
	PeerMessaging  *bool
	// PeerSocket follows PeerMessaging's three-state rule: nil = this beat carried
	// no address news (the stored one stays), non-nil = store this value, so &""
	// clears the address.
	PeerSocket    *string
	ProgressText  string
	ProgressAt    int64
	ClearProgress bool
	// Cwd is the hook's current directory (display only → last_cwd). "" leaves the
	// stored value alone.
	Cwd string
	// StopParkUntil is the deadline of the Stop hook's park on this session's
	// watched jobs (gofer-fv6a), unix seconds; nil leaves the stored value alone.
	// 0 clears it (the hook is no longer in its wait loop).
	StopParkUntil *int64
	// Silent marks a beat that proves the process is ALIVE but proves nobody and no
	// agent did anything (gofer-sera): Claude Code's Notification idle reminder, the
	// away summary's SubagentStop. It still stamps last_seen_at (presence, ordering)
	// but leaves last_activity_at alone, so the idle rules keep measuring silence
	// from the last real activity instead of from the reminder.
	Silent bool
}

// ActivityAt is the moment the idle rules measure a session's silence from (unix
// seconds): the last REAL activity, NOT the last hook beat. A Claude Code session keeps
// beating after its Stop — the idle-prompt Notification, the away summary's SubagentStop —
// and anchoring a wake (mail's WakeDue) on those beats postponed it by minutes while
// nobody was working (gofer-sera). Rows written before last_activity_at existed read back
// 0 and fall back to LastSeenAt, i.e. their previous behaviour.
func (a AgentSession) ActivityAt() int64 {
	if a.LastActivityAt > 0 {
		return a.LastActivityAt
	}
	return a.LastSeenAt
}

// TouchAgentSession applies a hook heartbeat: refreshes last_seen_at and
// last_event, optionally moves state, stores the latest assistant message and
// records the hook's input-idle reading (IdleSec nil = leave it). State `ended`
// also stamps ended_at. ok is false when the session is unknown.
func (s *Store) TouchAgentSession(sid string, hb SessionHeartbeat) (AgentSession, bool, error) {
	if hb.State != "" && !ValidSessionState(hb.State) {
		return AgentSession{}, false, fmt.Errorf("jobstore: TouchAgentSession: invalid state %q", hb.State)
	}
	msg := s.capSessionMessage(sid, hb.LastMessage)
	now := s.unixNow()
	sets := []string{"last_seen_at=?"}
	args := []any{now}
	if !hb.Silent {
		// A beat that carries no real activity (Silent) still proves the process is alive
		// (last_seen_at), but it must not push the idle clock later: see LastActivityAt.
		sets = append(sets, "last_activity_at=?")
		args = append(args, now)
	}
	if hb.Event != "" {
		sets = append(sets, "last_event=?")
		args = append(args, hb.Event)
	}
	if hb.State != "" {
		// A handed-off session's state belongs to the takeover (design §9.1 B): the
		// ORIGINAL terminal keeps beating (its agent still stops, prompts, quits),
		// and every one of those beats would otherwise rewrite the state — Stop and
		// Notification to idle, UserPromptSubmit to running, SessionEnd to ended —
		// silently un-taking-over a session that a live pty job is still driving.
		// Only an explicit release clears it (ReleaseSessionHandedOff).
		sets = append(sets, "state=CASE WHEN state='handed_off' THEN state ELSE ? END")
		args = append(args, hb.State)
		// A beat that revives an ended session (a resumed CLI re-registering) rotates the
		// incarnation: the grants of the session that ended must not come back with it.
		sets = append(sets, rotateIncarnationOnRevive)
		args = append(args, hb.State)
		if hb.State == SessionEnded {
			// Same reasoning for the terminal stamp: a session that is still held by
			// the takeover has not ended.
			sets = append(sets, "ended_at=CASE WHEN state='handed_off' THEN ended_at ELSE ? END")
			args = append(args, now)
		}
	}
	if hb.State == "" {
		// A beat that implies no state still proves the process is alive: an offline
		// session comes back (to running; the next state-carrying event refines it).
		sets = append(sets, "state=CASE WHEN state='offline' THEN 'running' ELSE state END")
	}
	if msg != "" {
		sets = append(sets, "last_message=?")
		args = append(args, msg)
	}
	if hb.ClearProgress {
		sets = append(sets, "progress_text=?", "progress_at=?")
		args = append(args, "", 0)
	} else if strings.TrimSpace(hb.ProgressText) != "" {
		progressAt := hb.ProgressAt
		if progressAt <= 0 {
			progressAt = now
		}
		sets = append(sets, "progress_text=?", "progress_at=?")
		args = append(args, s.capSessionMessage(sid, hb.ProgressText), progressAt)
	}
	if strings.TrimSpace(hb.Title) != "" {
		// The hook only sends a title on a HUMAN prompt (makeTitle in hookrelay),
		// so a non-empty title here means "the person just asked something new":
		// the latest ask is what the web list should show, not the first one the
		// session ever registered with.
		sets = append(sets, "title=?")
		args = append(args, hb.Title)
	}
	if hb.IdleSec != nil {
		sets = append(sets, "idle_sec=?")
		args = append(args, *hb.IdleSec)
	}
	if hb.HumanInput {
		sets = append(sets, "last_human_at=?")
		args = append(args, now)
	}
	if hb.CallerID != "" {
		// Fill-only: a session owned by caller A must never be re-owned by whoever
		// happens to beat next (the hook may authenticate as a different identity
		// after a config change, and the web's answer gate keys on this).
		sets = append(sets, "caller_id=CASE WHEN COALESCE(caller_id,'')='' THEN ? ELSE caller_id END")
		args = append(args, hb.CallerID)
	}
	if c := strings.TrimSpace(hb.Cwd); c != "" {
		sets = append(sets, "last_cwd=?")
		args = append(args, c)
	}
	if hb.StopParkUntil != nil {
		sets = append(sets, "stop_park_until=?")
		args = append(args, *hb.StopParkUntil)
	}
	if hb.PeerName != "" {
		sets = append(sets, "peer_name=?")
		args = append(args, hb.PeerName)
		// the source describes the name it came with: rewrite it together (a rename
		// by the user flips auto -> user even if the text is the same shape)
		sets = append(sets, "peer_name_source=?")
		args = append(args, hb.PeerNameSource)
	}
	if hb.PeerStatus != "" {
		sets = append(sets, "peer_status=?")
		args = append(args, hb.PeerStatus)
	}
	if hb.PeerMessaging != nil {
		sets = append(sets, "peer_messaging=?")
		args = append(args, *hb.PeerMessaging)
	}
	if hb.PeerSocket != nil {
		sets = append(sets, "peer_socket=?")
		args = append(args, *hb.PeerSocket)
	}
	args = append(args, sid)
	q := "UPDATE agent_sessions SET " + strings.Join(sets, ", ") + " WHERE session_id=?"
	s.writeMu.Lock()
	var n int64
	var err error
	if hb.PeerSocket != nil && *hb.PeerSocket != "" {
		// A beat that stores an address also clears it from the other rows of the
		// same runner, in ONE transaction (the row's stored runner is read there:
		// a beat carries no runner).
		n, err = s.touchPeerSocketLocked(sid, *hb.PeerSocket, q, args)
	} else if res, xerr := s.db.Exec(q, args...); xerr != nil {
		err = xerr
	} else {
		n, _ = res.RowsAffected()
	}
	if err != nil {
		s.writeMu.Unlock()
		return AgentSession{}, false, fmt.Errorf("jobstore: touch agent session %q: %w", sid, err)
	}
	if n == 0 {
		s.writeMu.Unlock()
		return AgentSession{}, false, nil
	}
	if hb.Event == "Stop" && msg != "" {
		if err := s.appendSessionMessageLogLocked(sid, hb.Event, msg, now); err != nil {
			s.writeMu.Unlock()
			return AgentSession{}, false, err
		}
	}
	s.writeMu.Unlock()
	a, err := s.getSession(sid)
	return a, err == nil, err
}

// GetAgentSession returns one session; ok is false with nil error when absent.
func (s *Store) GetAgentSession(sid string) (AgentSession, bool, error) {
	a, err := scanSession(s.db.QueryRow(selectSessionCols+" WHERE session_id = ?", sid))
	if errors.Is(err, sql.ErrNoRows) {
		return AgentSession{}, false, nil
	}
	if err != nil {
		return AgentSession{}, false, fmt.Errorf("jobstore: get agent session %q: %w", sid, err)
	}
	return a, true, nil
}

// FindAgentSessionsByPrefix lists the sessions (ended included) whose id starts with
// prefix, at most limit of them (<= 0 means 20), ordered by id. It is the one prefix
// lookup behind a short session id typed by a person.
func (s *Store) FindAgentSessionsByPrefix(prefix string, limit int) ([]AgentSession, error) {
	if limit <= 0 {
		limit = 20
	}
	rows, err := s.db.Query(selectSessionCols+" WHERE substr(session_id, 1, ?) = ? ORDER BY session_id ASC LIMIT ?",
		len(prefix), prefix, limit)
	if err != nil {
		return nil, fmt.Errorf("jobstore: find agent sessions by prefix: %w", err)
	}
	defer rows.Close()
	out := make([]AgentSession, 0)
	for rows.Next() {
		a, scanErr := scanSession(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("jobstore: scan agent session: %w", scanErr)
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("jobstore: find agent sessions by prefix rows: %w", err)
	}
	return out, nil
}

// GetSessionByHandedOffJob finds the session path B's takeover job HOLDS (SUP-02
// R1): the job continues that CLI conversation, so a job id names at most one
// session and only while it is actually handed off. A job that is not a takeover
// (or one whose session a human already released) answers ok=false — the caller
// then does nothing, which is the common case for every other finished job.
func (s *Store) GetSessionByHandedOffJob(jobID string) (AgentSession, bool, error) {
	if strings.TrimSpace(jobID) == "" {
		return AgentSession{}, false, nil
	}
	a, err := scanSession(s.db.QueryRow(
		selectSessionCols+" WHERE handed_off_job_id = ? AND state = ?", jobID, SessionHandedOff))
	if errors.Is(err, sql.ErrNoRows) {
		return AgentSession{}, false, nil
	}
	if err != nil {
		return AgentSession{}, false, fmt.Errorf("jobstore: get session held by job %q: %w", jobID, err)
	}
	return a, true, nil
}

func (s *Store) getSession(sid string) (AgentSession, error) {
	a, ok, err := s.GetAgentSession(sid)
	if err != nil {
		return AgentSession{}, err
	}
	if !ok {
		return AgentSession{}, fmt.Errorf("jobstore: agent session %q vanished", sid)
	}
	return a, nil
}

// getSessionLocked is GetAgentSession for callers already holding writeMu
// (reads do not take the lock, so this is just a naming aid for the invariant).
func (s *Store) getSessionLocked(sid string) (AgentSession, bool, error) {
	return s.GetAgentSession(sid)
}

// ListSessionsOpts filters ListAgentSessions. Cwd matches sessions whose cwd
// equals the given path OR is an ancestor of it (so `gofer session relay on`
// run from a sub-directory still finds the session started at the repo root).
// Ended sessions are excluded unless IncludeEnded. Limit <= 0 means 200.
type ListSessionsOpts struct {
	Project      string
	State        string
	Agent        string
	Cwd          string
	IncludeEnded bool
	// IncludeInternal also lists the sessions gofer's own jobs left behind (the work
	// summarizer's, gofer-ayu0). They are hidden by default; `session ls --all` and the
	// sessions API's all=1 set it, so the escape hatch stays one flag.
	IncludeInternal bool
	Limit           int
	// Offset skips that many rows of the same ordering (paging a list that can be longer than
	// one page; the order is total, last_seen_at then session_id).
	Offset int
}

// summarizerTagSQL matches the jobs the work summarizer submits (the tag is the
// stable marker: it is on every run, including the ones from before the session was
// pinned and the internal_exec column existed).
const summarizerTagSQL = `j.tags_json LIKE '%"work-summarizer"%'`

// internalSessionSQL hides the sessions a gofer-internal job produced (gofer-ayu0). The
// work summarizer runs one cli-agent job per tidy-up, and a run leaves an agent session
// behind that is nobody's conversation. A session counts as internal when
//
//   - a work-summarizer job carries its id (runs pin the session, so this is the normal
//     case), or
//   - it was registered while such a job of the same agent ran in the same project and the
//     row is empty (no title, no last message) - that is how the older, unpinned runs left
//     their sessions behind (an agent that registers itself from inside the job keeps its
//     own id instead of the one gofer injected). The job's cwd is relative to the project
//     root while a session's is absolute, so the project key is what they share.
//
// The window is written as "j.started_at <= session start + 10" (the same bound as a
// BETWEEN) so idx_jobs_agent_started can range-scan it; idx_jobs_session_id serves the
// first branch.
//
// agent_sessions must be the table's own name in the query (it is in selectSessionCols).
const internalSessionSQL = `NOT (
  EXISTS (SELECT 1 FROM jobs j WHERE j.session_id = agent_sessions.session_id
    AND j.session_id <> '' AND ` + summarizerTagSQL + `)
  OR EXISTS (SELECT 1 FROM jobs j WHERE ` + summarizerTagSQL + `
    AND j.agent = agent_sessions.agent
    AND COALESCE(j.project_key,'') = COALESCE(agent_sessions.project_key,'')
    AND COALESCE(agent_sessions.title,'') = '' AND COALESCE(agent_sessions.last_message,'') = ''
    AND j.started_at <= agent_sessions.started_at + 10
    AND agent_sessions.started_at <= COALESCE(NULLIF(j.ended_at,0), j.started_at) + 10)
)`

// InternalAgentSessions reports which of ids are gofer-internal sessions (the ones
// internalSessionSQL hides). The find path ranks sessions before the list's WHERE can
// drop them, so it asks afterwards instead.
func (s *Store) InternalAgentSessions(ids []string) (map[string]bool, error) {
	out := make(map[string]bool, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	args := make([]any, 0, len(ids))
	ph := make([]string, 0, len(ids))
	for _, id := range ids {
		args = append(args, id)
		ph = append(ph, "?")
	}
	q := "SELECT session_id FROM agent_sessions WHERE session_id IN (" + strings.Join(ph, ",") +
		") AND NOT " + internalSessionSQL
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, fmt.Errorf("jobstore: internal agent sessions: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("jobstore: scan internal agent session: %w", err)
		}
		out[id] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("jobstore: internal agent sessions rows: %w", err)
	}
	return out, nil
}

// ListAgentSessions lists sessions, waiting_reply / needs_attention first, then
// most recently seen first.
func (s *Store) ListAgentSessions(opts ListSessionsOpts) ([]AgentSession, error) {
	if opts.State != "" && !ValidSessionState(opts.State) {
		return nil, fmt.Errorf("jobstore: list agent sessions: invalid state %q", opts.State)
	}
	var where []string
	var args []any
	if opts.Project != "" {
		where = append(where, "project_key = ?")
		args = append(args, opts.Project)
	}
	if opts.Agent != "" {
		where = append(where, "agent = ?")
		args = append(args, opts.Agent)
	}
	if opts.State != "" {
		where = append(where, "state = ?")
		args = append(args, opts.State)
		if opts.State == SessionWaitingReply {
			where = append(where, `EXISTS (
  SELECT 1 FROM plan_decisions d
  WHERE d.session_id = agent_sessions.session_id AND d.kind = 'relay'
    AND d.state = 'OPEN' AND COALESCE(d.acked_at,0) = 0
)`)
		}
	} else if !opts.IncludeEnded {
		where = append(where, "state <> 'ended'")
	}
	if cwd := strings.TrimRight(strings.TrimSpace(opts.Cwd), "/\\"); cwd != "" {
		where = append(where, "(COALESCE(cwd,'') <> '' AND (cwd = ? OR ? LIKE cwd || '/%' OR ? LIKE cwd || '\\%'))")
		args = append(args, cwd, cwd, cwd)
	}
	if !opts.IncludeInternal {
		where = append(where, internalSessionSQL)
	}
	q := selectSessionCols
	if len(where) > 0 {
		q += " WHERE " + strings.Join(where, " AND ")
	}
	q += ` ORDER BY CASE state WHEN 'waiting_reply' THEN 0 WHEN 'needs_attention' THEN 1 ELSE 2 END,
  last_seen_at DESC, session_id ASC`
	limit := opts.Limit
	if limit <= 0 {
		limit = DefaultListLimit
	}
	q += " LIMIT ?"
	args = append(args, limit)
	if opts.Offset > 0 {
		q += " OFFSET ?"
		args = append(args, opts.Offset)
	}
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, fmt.Errorf("jobstore: list agent sessions: %w", err)
	}
	defer rows.Close()
	out := make([]AgentSession, 0)
	for rows.Next() {
		a, scanErr := scanSession(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("jobstore: scan agent session: %w", scanErr)
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("jobstore: list agent sessions rows: %w", err)
	}
	return out, nil
}

// SetSessionTopic stores the session's topic and scope (the PATCH /v1/sessions/{sid} write).
// topic / scope nil leave that part as it was; source is SessionTopicSelf or SessionTopicHuman.
// ok is false for an unknown session; ended is true (nothing written) when the session has
// ended — a finished session is no longer a delivery target, so its topic is not edited. The
// returned row is the stored one.
func (s *Store) SetSessionTopic(sid string, topic *string, scope *[]string, source string) (a AgentSession, ok, ended bool, err error) {
	if topic == nil && scope == nil {
		return AgentSession{}, false, false, fmt.Errorf("jobstore: set session topic: nothing to set")
	}
	if source != SessionTopicSelf && source != SessionTopicHuman {
		return AgentSession{}, false, false, fmt.Errorf("jobstore: set session topic: invalid source %q", source)
	}
	defer s.emit(Change{Kind: ChangeSession})
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	cur, found, err := s.getSessionLocked(sid)
	if err != nil || !found {
		return AgentSession{}, false, false, err
	}
	if cur.State == SessionEnded {
		return cur, true, true, nil
	}
	sets := []string{"topic_source=?", "topic_at=?"}
	args := []any{source, time.Now().Unix()}
	if topic != nil {
		sets = append(sets, "topic=?")
		args = append(args, *topic)
	}
	if scope != nil {
		raw := ""
		if len(*scope) > 0 {
			b, mErr := json.Marshal(*scope)
			if mErr != nil {
				return AgentSession{}, true, false, mErr
			}
			raw = string(b)
		}
		sets = append(sets, "scope_json=?")
		args = append(args, raw)
	}
	args = append(args, sid)
	if _, err = s.db.Exec("UPDATE agent_sessions SET "+strings.Join(sets, ", ")+" WHERE session_id=?", args...); err != nil {
		return AgentSession{}, true, false, fmt.Errorf("jobstore: set session topic: %w", err)
	}
	a, _, err = s.getSessionLocked(sid)
	return a, true, false, err
}

// SetSessionRelayMode stores the relay switch (auto | on | off). ok is false when
// the session is unknown.
func (s *Store) SetSessionRelayMode(sid, mode string) (bool, error) {
	defer s.emit(Change{Kind: ChangeSession})
	if !ValidRelayMode(mode) {
		return false, fmt.Errorf("jobstore: SetSessionRelayMode: invalid mode %q", mode)
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	res, err := s.db.Exec(`UPDATE agent_sessions SET relay_mode=? WHERE session_id=?`, mode, sid)
	if err != nil {
		return false, fmt.Errorf("jobstore: set relay mode %q: %w", sid, err)
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// Delivery modes of a message that would be typed into the terminal (design 2026-10-22
// D5, AgentSession.InjectMode).
const (
	// InjectModeAuto types only when the input area is confirmed empty; a pane that
	// has content, a dialog, or an unrecognised screen leaves the message waiting
	// for the session's next hook.
	InjectModeAuto = "auto"
	// InjectModeHold never types: every message waits for the hook.
	InjectModeHold = "hold"
	// InjectModeForce types without looking at the pane (a terminal nobody is using).
	InjectModeForce = "force"
)

// ValidInjectMode reports whether m is one of the delivery modes.
func ValidInjectMode(m string) bool {
	switch m {
	case InjectModeAuto, InjectModeHold, InjectModeForce:
		return true
	}
	return false
}

// SetSessionInjectMode stores the session's delivery mode (auto | hold | force). ok
// is false when the session is unknown.
func (s *Store) SetSessionInjectMode(sid, mode string) (bool, error) {
	defer s.emit(Change{Kind: ChangeSession})
	if !ValidInjectMode(mode) {
		return false, fmt.Errorf("jobstore: SetSessionInjectMode: invalid mode %q", mode)
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	res, err := s.db.Exec(`UPDATE agent_sessions SET inject_mode=? WHERE session_id=?`, mode, sid)
	if err != nil {
		return false, fmt.Errorf("jobstore: set inject mode %q: %w", sid, err)
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// SetSessionState moves a session to state (no other field changes besides
// ended_at for `ended`). ok is false when the session is unknown.
func (s *Store) SetSessionState(sid, state string) (bool, error) {
	defer s.emit(Change{Kind: ChangeSession})
	if !ValidSessionState(state) {
		return false, fmt.Errorf("jobstore: SetSessionState: invalid state %q", state)
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	q := `UPDATE agent_sessions SET state=?, ` + rotateIncarnationOnRevive + ` WHERE session_id=?`
	args := []any{state, state, sid}
	if state == SessionEnded {
		q = `UPDATE agent_sessions SET state=?, ended_at=?, ` + rotateIncarnationOnRevive + ` WHERE session_id=?`
		args = []any{state, s.unixNow(), state, sid}
	}
	res, err := s.db.Exec(q, args...)
	if err != nil {
		return false, fmt.Errorf("jobstore: set session state %q: %w", sid, err)
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// IncrSessionTurn increments turn_no and returns the new value. ok is false
// when the session is unknown.
func (s *Store) IncrSessionTurn(sid string) (int64, bool, error) {
	defer s.emit(Change{Kind: ChangeSession})
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	res, err := s.db.Exec(`UPDATE agent_sessions SET turn_no = turn_no + 1 WHERE session_id=?`, sid)
	if err != nil {
		return 0, false, fmt.Errorf("jobstore: incr turn %q: %w", sid, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return 0, false, nil
	}
	var turn int64
	if err := s.db.QueryRow(`SELECT turn_no FROM agent_sessions WHERE session_id=?`, sid).Scan(&turn); err != nil {
		return 0, false, fmt.Errorf("jobstore: read turn %q: %w", sid, err)
	}
	return turn, true, nil
}

// DeleteAgentSession removes a session registration (its relay decisions stay
// for audit). ok is false when the session is unknown.
func (s *Store) DeleteAgentSession(sid string) (bool, error) {
	defer s.emit(Change{Kind: ChangeSession})
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if _, err := s.db.Exec("DELETE FROM session_job_watches WHERE session_id=?", sid); err != nil {
		return false, fmt.Errorf("jobstore: clear session watches %q: %w", sid, err)
	}
	if _, err := s.db.Exec("DELETE FROM session_nudges WHERE session_id=?", sid); err != nil {
		return false, fmt.Errorf("jobstore: clear session nudges %q: %w", sid, err)
	}
	if err := s.clearSeatRefLocked(sid, SeatActionSessionDeleted); err != nil {
		return false, err
	}
	res, err := s.db.Exec("DELETE FROM agent_sessions WHERE session_id=?", sid)
	if err != nil {
		return false, fmt.Errorf("jobstore: delete agent session %q: %w", sid, err)
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// SetSessionHandedOff records path B's takeover (design §9.1 B): the interactive
// pty job that now continues this session takes it over, so the state moves to
// handed_off with the job and the moment stored — that is what the web links to,
// what the original terminal is told, and what a release must undo.
func (s *Store) SetSessionHandedOff(sid, jobID string) (AgentSession, error) {
	defer s.emit(Change{Kind: ChangeSession})
	now := s.unixNow()
	s.writeMu.Lock()
	// A takeover can revive an ENDED session (design §4: 「任何把状态从 ended 改成别的状态的写操作
	// 都换新，含接管」): the pty job continues the conversation, so it is a new life — and the
	// grants of the previous one must not apply to it.
	res, err := s.db.Exec(
		`UPDATE agent_sessions SET state=?, handed_off_job_id=?, handed_off_at=?, `+rotateIncarnationOnRevive+
			` WHERE session_id=?`,
		SessionHandedOff, jobID, now, SessionHandedOff, sid)
	s.writeMu.Unlock()
	if err != nil {
		return AgentSession{}, fmt.Errorf("jobstore: set session %q handed off: %w", sid, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return AgentSession{}, fmt.Errorf("jobstore: set session %q handed off: unknown session", sid)
	}
	return s.getSession(sid)
}

// ReleaseSessionHandedOff undoes that: the takeover columns are cleared and the
// session returns to idle, so the terminal that registered it relays again — or to
// ended when it had ended before the takeover (a woken-up closed terminal: ended_at
// is still set, and a re-registration, which clears it, is what makes a session
// live again). ok is false when the session is unknown.
func (s *Store) ReleaseSessionHandedOff(sid string) (bool, error) {
	defer s.emit(Change{Kind: ChangeSession})
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	res, err := s.db.Exec(
		`UPDATE agent_sessions SET state=CASE WHEN COALESCE(ended_at,0) > 0 THEN ? ELSE ? END,
		  handed_off_job_id=NULL, handed_off_at=NULL, `+rotateIncarnationOnRevive+` WHERE session_id=?`,
		SessionEnded, SessionIdle, SessionIdle, sid)
	if err != nil {
		return false, fmt.Errorf("jobstore: release session %q takeover: %w", sid, err)
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// MarkStaleSessionsOffline moves sessions that have been silent since before cutoff
// (unix seconds) to `offline` and returns how many it changed. Excluded: ended and
// already-offline rows, handed_off (a live pty job drives it), and any session with an
// OPEN decision whose deadline is still later than cutoff — a Stop hook parked on a
// relay turn sends no heartbeat while it waits, so its silence is measured from the
// turn's deadline instead of its last beat.
func (s *Store) MarkStaleSessionsOffline(cutoff int64) (int64, error) {
	const staleWhere = ` WHERE state NOT IN ('ended','offline','handed_off')
    AND COALESCE(last_seen_at,0) < ?
    AND NOT EXISTS (SELECT 1 FROM plan_decisions d
      WHERE d.session_id = agent_sessions.session_id AND d.state='OPEN' AND d.asked_at + d.timeout_sec > ?)`
	// Probe without the write lock: the sweep runs on a timer and usually finds nothing.
	var one int
	switch perr := s.db.QueryRow(`SELECT 1 FROM agent_sessions`+staleWhere+` LIMIT 1`, cutoff, cutoff).Scan(&one); {
	case errors.Is(perr, sql.ErrNoRows):
		return 0, nil
	case perr != nil:
		return 0, fmt.Errorf("jobstore: probe stale sessions: %w", perr)
	}
	s.writeMu.Lock()
	res, err := s.db.Exec(`UPDATE agent_sessions SET state='offline'`+staleWhere, cutoff, cutoff)
	s.writeMu.Unlock()
	if err != nil {
		return 0, fmt.Errorf("jobstore: mark stale sessions offline: %w", err)
	}
	n, _ := res.RowsAffected()
	if n > 0 {
		s.emit(Change{Kind: ChangeSession})
	}
	return n, nil
}
