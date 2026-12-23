package sessionrelay

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/util"
)

// truncateBytes cuts s to at most n bytes without splitting a UTF-8 rune.
func truncateBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// takeoverCheck runs path B's four preconditions and returns what the takeover
// job needs: the resume plan and the project-relative cwd. Each failure carries its
// own reason code (design §9.1 v0.5): the session is already taken over, no resume
// argv for this agent, a project that forbids interactive jobs, a cwd that cannot be
// expressed relative to the project root the runner sees.
//
// An `ended` session passes: a closed terminal is exactly what a takeover is for —
// `--resume <sid>` reopens the CLI conversation in a new process.
func (s *Service) takeoverCheck(lang i18n.Lang, a jobstore.AgentSession) (TakeoverPlan, CwdChoice, error) {
	if a.State == jobstore.SessionHandedOff {
		return TakeoverPlan{}, CwdChoice{}, undeliverable(HandedOffPrefix+a.HandedOffJobID, fmt.Errorf(
			"the session is already taken over by job %s", a.HandedOffJobID))
	}
	if strings.TrimSpace(a.Runner) == "" {
		return TakeoverPlan{}, CwdChoice{}, undeliverable(ReasonNoRunner, errors.New(
			"the session did not register an execution machine: the takeover process has to run where the session runs"))
	}
	if s.takeoverer == nil {
		return TakeoverPlan{}, CwdChoice{}, undeliverable(ReasonNoRunner, errors.New("no takeover executor is wired on this server"))
	}
	// Path B reopens the conversation with `--resume` IN THE SESSION'S OWN DIRECTORY, so it
	// needs a project root to express that directory against. A session that belongs to no
	// project has none: the host cannot plan it (no root to convert the cwd against), and
	// even if it did, the job would carry an empty project key. Report the reason a person
	// can act on (start the session inside a project) instead of claiming the agent has no
	// resume template — it surely has one, only the project is unknown (gofer-vin1).
	plan := s.takeoverer.PlanTakeover(a.Agent, a.ProjectKey, a.Runner, a.SessionID)
	if len(plan.Argv) == 0 {
		if strings.TrimSpace(a.ProjectKey) == "" {
			return TakeoverPlan{}, CwdChoice{}, undeliverable(ReasonNoProject, fmt.Errorf(
				"session %s belongs to no configured project (its cwd %q is outside every project): a takeover reopens the conversation with --resume in the session's own directory, so start it inside a project; terminal delivery (deliver_command / tmux) does not need one",
				shortSessionID(a.SessionID), a.Cwd))
		}
		return TakeoverPlan{}, CwdChoice{}, undeliverable(ReasonNoResumeTemplate, fmt.Errorf(
			"agent %q has no interactive resume template, so no new process could continue this session (start it inside tmux for path A)", a.Agent))
	}
	if !plan.AllowInteractive {
		return TakeoverPlan{}, CwdChoice{}, undeliverable(ReasonInteractiveNotAllowed, fmt.Errorf(
			"project %q does not allow interactive jobs (allow_interactive)", a.ProjectKey))
	}
	choice, ok := ChooseResumeCwdIn(lang, a, plan)
	if !ok {
		return TakeoverPlan{}, CwdChoice{}, undeliverable(ReasonCwdOutsideProject, fmt.Errorf(
			"session cwd %q is not under the project root %q as runner %q sees it", a.Cwd, plan.ExecRoot, a.Runner))
	}
	return plan, choice, nil
}

// deliverTakeover is path B: start a new interactive pty job that continues the
// session's CLI conversation and prime it with the reply (text may be empty for a
// plain wake-up: the new terminal then just opens on the resumed conversation).
func (s *Service) deliverTakeover(ctx context.Context, a jobstore.AgentSession, text, by, origin string) (DeliverResult, error) {
	plan, choice, err := s.takeoverCheck(s.lang(a.ProjectKey), a)
	if err != nil {
		return DeliverResult{}, err
	}
	initial := ""
	if strings.TrimSpace(text) != "" {
		// The reply is the new terminal's first input, carrying the same prefix path
		// A types (design D7) so the hook's UserPromptSubmit recognises it as gofer's
		// delivery and does not treat it as the human returning to the keyboard.
		initial = injectText(text, by) + "\r"
	}
	res, err := s.takeoverer.TakeoverSession(ctx, TakeoverRequest{
		ProjectKey: a.ProjectKey,
		Runner:     a.Runner,
		Cmd:        plan.Argv,
		Cwd:        choice.Rel,
		Title:      "relay takeover → " + shortSessionID(a.SessionID),
		Tags:       []string{TagRelayTakeover},
		Cols:       takeoverCols,
		Rows:       takeoverRows,
		TimeoutSec: takeoverTimeout,
		SessionID:  a.SessionID,
		// The exec carrier is authorised as the session's OWN agent (the same
		// exemption a job resume uses): the takeover runs the agent's resume argv,
		// it is not a new grant of exec.
		ResumeSourceAgent: a.Agent,
		InitialInput:      initial,
		CallerID:          by,
		OriginCaller:      origin,
	})
	if err != nil {
		// An attempted takeover that could not be submitted is a runner-side failure;
		// it shares path A's code for "we tried and the execution machine said no".
		return DeliverResult{}, undeliverable(InjectFailedPrefix+injectRunnerError, err)
	}

	// The session now belongs to the new process: from here its original terminal
	// stops relaying (WaitReason) and refuses new turns (OpenTurn).
	handed, herr := s.store.SetSessionHandedOff(a.SessionID, res.JobID)
	if herr != nil {
		return DeliverResult{}, herr
	}
	s.noteStateChange(handed, "handoff")
	d, err := s.recordTakeover(a, text, by, res.JobID)
	if err != nil {
		return DeliverResult{}, err
	}
	if s.notifier != nil {
		s.notifier.NotifySessionHandedOff(a.SessionID, a.ProjectKey, a.Title, res.JobID)
	}
	return DeliverResult{Path: PathTakeover, JobID: res.JobID, DecisionID: d.ID}, nil
}

// recordTakeover writes path B's audit row: as with an injection, nothing was
// WAITING, so the row records where the conversation went instead. question keeps
// the timeline readable — the agent side of this row says why there is no agent
// message.
func (s *Service) recordTakeover(a jobstore.AgentSession, text, by, jobID string) (jobstore.PlanDecision, error) {
	detail, err := json.Marshal(map[string]string{"path": PathTakeover, "job_id": jobID})
	if err != nil {
		return jobstore.PlanDecision{}, err
	}
	lang := s.lang(a.ProjectKey)
	d := jobstore.PlanDecision{
		Title:      fmt.Sprintf("%s · %s", sessionLabel(a), i18n.T(lang, "sessionrelay.decision.takeover_title")),
		Question:   i18n.T(lang, "sessionrelay.decision.takeover_question"),
		TimeoutSec: 60,
		SessionID:  a.SessionID,
		Kind:       jobstore.DecisionKindRelay,
		Detail:     string(detail),
	}
	if err := s.store.InsertDecision(&d); err != nil {
		return jobstore.PlanDecision{}, err
	}
	if strings.TrimSpace(text) == "" {
		text = i18n.T(lang, "sessionrelay.decision.wake_no_text")
	}
	answered, err := s.store.AnswerDecision(d.ID, text, by)
	if err != nil {
		return jobstore.PlanDecision{}, err
	}
	if !answered {
		return jobstore.PlanDecision{}, ErrUnknownTurn
	}
	stored, _, err := s.store.GetDecision(d.ID)
	return stored, err
}

// injectResultReason maps the injection job's exit code to the failure reason
// ("" = the text was typed into the pane).
func injectResultReason(res InjectResult) string {
	switch res.ExitCode {
	case 0:
		return ""
	case injectExitPaneMissing:
		return InjectFailedPrefix + injectPaneMissing
	case injectExitPaneBusy:
		return InjectFailedPrefix + paneBusyReason(res.Output)
	default:
		return InjectFailedPrefix + injectRunnerError
	}
}

// paneBusyReason reads the pane's foreground command out of the script's
// `pane_busy:<cmd>` line, so the human is told WHAT is holding the pane.
func paneBusyReason(output string) string {
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, injectPaneBusyPrefix) && len(line) > len(injectPaneBusyPrefix) {
			return truncateRunes(line, 64)
		}
	}
	return injectPaneBusyPrefix + "unknown"
}

// recordInject writes the audit row of an injection (design §9.1 A: the reply is
// not a turn — nothing was waiting — so the row records that it went to a
// terminal instead, with the job that typed it). question keeps the timeline
// readable: the agent side of this row says WHY there is no agent message.
func (s *Service) recordInject(a jobstore.AgentSession, text, by, jobID string) (jobstore.PlanDecision, error) {
	detail, err := json.Marshal(map[string]string{"path": PathTmux, "job_id": jobID})
	if err != nil {
		return jobstore.PlanDecision{}, err
	}
	lang := s.lang(a.ProjectKey)
	d := jobstore.PlanDecision{
		Title:      fmt.Sprintf("%s · %s", sessionLabel(a), i18n.T(lang, "sessionrelay.decision.inject_title")),
		Question:   i18n.T(lang, "sessionrelay.decision.inject_question"),
		TimeoutSec: 60,
		SessionID:  a.SessionID,
		Kind:       jobstore.DecisionKindRelay,
		Detail:     string(detail),
	}
	if err := s.store.InsertDecision(&d); err != nil {
		return jobstore.PlanDecision{}, err
	}
	answered, err := s.store.AnswerDecision(d.ID, text, by)
	if err != nil {
		return jobstore.PlanDecision{}, err
	}
	if !answered {
		return jobstore.PlanDecision{}, ErrUnknownTurn
	}
	stored, _, err := s.store.GetDecision(d.ID)
	return stored, err
}

// injectAllowList resolves the whitelist actually used by the script: the
// configured commands, kept only when they are plain shell words (anything else
// is DROPPED — an operator-supplied entry may narrow who can be typed into, never
// smuggle script into the command line), else the built-in list.
func (s *Service) injectAllowList() []string {
	out := make([]string, 0, len(s.injectCommands))
	for _, c := range s.injectCommands {
		if n := sanitizeCommandName(c); n != "" {
			out = append(out, n)
		}
	}
	if len(out) == 0 {
		return defaultInjectCommands
	}
	return out
}

// injectAllowListFor is injectAllowList plus the agent's own inject_process names (the
// union, de-duplicated, same plain-shell-word filter).
func (s *Service) injectAllowListFor(agentKey string) []string {
	base := s.injectAllowList()
	if s.agentInject == nil || strings.TrimSpace(agentKey) == "" {
		return base
	}
	extra := s.agentInject(agentKey)
	if len(extra) == 0 {
		return base
	}
	seen := make(map[string]bool, util.CapSum(len(base), len(extra)))
	out := make([]string, 0, util.CapSum(len(base), len(extra)))
	for _, c := range append(append([]string(nil), base...), extra...) {
		n := sanitizeCommandName(c)
		if n == "" || seen[n] {
			continue
		}
		seen[n] = true
		out = append(out, n)
	}
	return out
}

// sanitizeCommandName returns s when it is a plain shell word (what a command
// name is made of) and "" when it is not — an unusable entry is dropped, not
// mangled into a name that would silently never match.
func sanitizeCommandName(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.', r == '+':
		default:
			return ""
		}
	}
	return s
}

// injectScript builds the ONE POSIX shell script path A runs on the session's
// execution machine: confirm the pane still exists and is sitting in an agent CLI
// (the human may have that pane in an editor by now), then PASTE the whole message in
// at once and submit it with ONE Enter.
//
// One paste is the point (design 2026-10-22 D3): `load-buffer -` reads the text from
// the script's own stdin into a tmux buffer, `paste-buffer -p` hands it to the TUI as
// a bracketed paste (so a multi-line message stays ONE input instead of being
// submitted line by line), and a single Enter sends it. The text never appears on a
// command line: quotes, `$`, backticks and newlines are plain bytes of the buffer.
//
// The pane check reports its reason on stdout and by exit code (3 = gone, 4 = busy),
// which the caller turns into the failure reason.
func injectScript(pane, text string, allow []string) string {
	if len(allow) == 0 {
		allow = defaultInjectCommands
	}
	q := shQuote(pane)
	buf := shQuote(injectBufferName(pane))
	var b strings.Builder
	b.WriteString("cur=$(tmux display -p -t " + q + " '#{pane_current_command}' 2>/dev/null) || { echo " + injectPaneMissing + "; exit 3; }\n")
	b.WriteString(`[ -n "$cur" ] || { echo ` + injectPaneMissing + "; exit 3; }\n")
	b.WriteString("case \"$cur\" in\n")
	b.WriteString(strings.Join(allow, "|") + ") ;;\n")
	b.WriteString("*) echo \"" + injectPaneBusyPrefix + "$cur\"; exit 4 ;;\n")
	b.WriteString("esac\n")
	b.WriteString("printf '%s' " + shQuote(text) + " | tmux load-buffer -b " + buf + " - || exit 1\n")
	b.WriteString("tmux paste-buffer -p -d -b " + buf + " -t " + q + " || exit 1\n")
	b.WriteString("tmux send-keys -t " + q + " Enter || exit 1\n")
	return b.String()
}

// injectBufferName is the tmux buffer an injection carries its text in. It is
// derived from the pane so two deliveries into two panes of one tmux server never
// overwrite each other's text (the paste deletes the buffer right after).
func injectBufferName(pane string) string {
	var b strings.Builder
	b.WriteString("gofer-inject-")
	for _, r := range pane {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			b.WriteRune(r)
		}
	}
	return b.String()
}

// shQuote wraps s in single quotes for a POSIX shell: everything inside is
// literal (including $ and backticks), and a quote itself is closed, escaped and
// reopened.
func shQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// shortSessionID is the 8-char session prefix used in job titles.
func shortSessionID(sid string) string {
	if len(sid) > 8 {
		return sid[:8]
	}
	return sid
}

// truncateRunes caps s at n runes on one line (reason codes stay readable).
func truncateRunes(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if rs := []rune(s); len(rs) > n {
		return string(rs[:n]) + "…"
	}
	return s
}

// CheckDeliverable reports, without sending anything, whether SendMessage (the call behind
// the session drawer's web message) has a path to the session. It mirrors SendMessage's
// routing: an ended session or disabled messaging is refused; a session waiting for a
// reply is answered; a session with a Claude SendMessage address goes through the
// messenger (needs a project, a messenger executor and an execution machine); every other
// session takes the Deliver ladder (an open turn, the agent's deliver_command, or a tmux
// pane — never a takeover). The errors are the ones the real send would produce, so a
// caller can refuse BEFORE doing expensive work for the message (the workbench places
// attachment files first).
func (s *Service) CheckDeliverable(sid string) error {
	a, ok, err := s.store.GetAgentSession(sid)
	if err != nil {
		return err
	}
	if !ok {
		return ErrUnknownSession
	}
	if a.State == jobstore.SessionEnded {
		return undeliverable(ReasonEnded, errors.New("the session has ended"))
	}
	if !s.messagingEnabled {
		return fmt.Errorf("%w: session messaging disabled", ErrInvalidInput)
	}
	if a.State == jobstore.SessionWaitingReply {
		return nil
	}
	if strings.TrimSpace(a.PeerName) != "" && a.PeerMessaging {
		// A session that belongs to NO project is still deliverable: its messenger runs in
		// the execution machine's default workspace (the host resolves the empty project key,
		// gofer-vin1). Refusing here was the second half of that bug.
		switch {
		case s.messenger == nil:
			return undeliverable(ReasonNoMessenger, errors.New(i18n.T(s.lang(a.ProjectKey), "sessionrelay.reason.no_messenger")))
		case strings.TrimSpace(a.Runner) == "":
			return undeliverable(ReasonNoRunner, errors.New(i18n.T(s.lang(a.ProjectKey), "sessionrelay.reason.no_runner")))
		}
		return nil
	}
	if a.State == jobstore.SessionHandedOff {
		return undeliverable(HandedOffPrefix+a.HandedOffJobID, fmt.Errorf(
			"the session is already taken over by job %s; release the takeover to speak to this terminal again", a.HandedOffJobID))
	}
	if open, err := s.store.ListOpenSessionTurns(sid, 1); err != nil {
		return err
	} else if len(open) > 0 {
		return nil
	}
	if strings.TrimSpace(a.Runner) == "" {
		return undeliverable(ReasonNoRunner, errors.New(
			"the session did not register an execution machine: run a gofer worker where the session runs and point GOFER_HOOK_RUNNER at it"))
	}
	if s.injector == nil {
		return undeliverable(ReasonNoRunner, errors.New("no injection executor is wired on this server"))
	}
	if s.deliverPlan != nil && len(s.deliverPlan(a.Agent, a.SessionID, "x").Argv) > 0 {
		return nil
	}
	if strings.TrimSpace(a.TmuxPane) == "" {
		return undeliverable(ReasonNoTmux, errors.New(
			"the session is not running inside tmux (no pane registered); start it as `tmux new -A -s claude`"))
	}
	return nil
}
