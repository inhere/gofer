package stage

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/inhere/gofer/internal/jobstore"
)

// A small flow may verify itself (projects.<key>.stage.small_self_verify, default on): its verify
// step also passes on a finished run of a verify template kept in the project's own repository,
// and on the agent's own word — `gofer stage done --verified "<what it ran, how it went>"` — which
// is recorded in the journal and shown as the flow's self_verified field. A `feature` flow never
// takes this route: its verify step stays a check the agent under check cannot move.
//
// The switch is read from the server configuration only. The repository's .gofer/stage.yaml
// declares a command, never this: the agent under check can edit that file.

const (
	// MinSelfVerifyText is the shortest note the server takes for a self verification (characters
	// after trimming): "done" is not a report of what ran.
	MinSelfVerifyText = 10
	// selfVerifiedHead starts the journal line that records a self verification; the note follows
	// it, so the line reads well and can be read back.
	selfVerifiedHead = "stage.self_verified: "
)

// SelfVerified is an agent's own verification of a flow's verify step, as the view shows it.
type SelfVerified struct {
	By   string `json:"by"`
	Text string `json:"text"`
	At   int64  `json:"at"`
}

// selfVerifiedLine is the journal line of a self verification.
func selfVerifiedLine(text string) string { return selfVerifiedHead + text }

// selfVerifiedOf reads the flow's newest self verification (nil when it has none).
func (s *Service) selfVerifiedOf(id string, run int) (*SelfVerified, error) {
	e, ok, err := s.store.LatestWorkJournalLike(id, jobstore.WorkJournalStage, selfVerifiedHead, run)
	if err != nil || !ok {
		return nil, err
	}
	return &SelfVerified{By: e.By, Text: strings.TrimPrefix(e.Text, selfVerifiedHead), At: e.At}, nil
}

// selfVerifyGate judges `stage done --verified`: a small flow of a project that lets the agent
// finish the step itself, standing on its verify step, with a note that says what was run. It
// judges nothing else — the agent's own word replaces the run the gate would look for.
func (s *Service) selfVerifyGate(ws jobstore.WorkStage, item jobstore.WorkItem, text string) (Gate, error) {
	g := Gate{Step: ws.StepName(), Missing: []string{}}
	in, err := s.evalInputOf(ws, item)
	if err != nil {
		return Gate{}, err
	}
	switch {
	case ws.Template != TemplateSmall || !in.selfVerify:
		return Gate{}, fmt.Errorf("%w: --verified does not apply here: only a small flow whose project has stage.small_self_verify on may finish its verify step itself (this flow is a %s one, or the project turned it off)", jobstore.ErrWorkInvalid, ws.Template)
	case ws.StepName() != StepVerify:
		return Gate{}, fmt.Errorf("%w: --verified finishes the verify step only (the flow is at %s)", jobstore.ErrWorkInvalid, ws.StepName())
	case utf8.RuneCountInString(text) < MinSelfVerifyText:
		return Gate{}, fmt.Errorf("%w: --verified needs at least %d characters saying what you ran and how it went (got %d)", jobstore.ErrWorkInvalid, MinSelfVerifyText, utf8.RuneCountInString(text))
	}
	return g.finish(), nil
}

// selfVerifyHint is the route a small flow's verify gate names next to the workflow one.
func selfVerifyHint() string {
	return fmt.Sprintf("or finish the step yourself once you have run the checks: gofer stage done --verified \"<what you ran, how it went>\" (at least %d characters)", MinSelfVerifyText)
}

// noVerifyCmdSelfVerifyMessage is noVerifyCmdMessage for a small flow that may finish the step
// itself: without a check command no run of the built-in template is counted, so the agent's own
// verification is the route that is left.
func noVerifyCmdSelfVerifyMessage(ws jobstore.WorkStage) string {
	msg := "this project has no check command (declare verify_cmd in the code repository's " + repoStageFile +
		" and commit it before the flow starts, or set projects.<key>.stage.verify_cmd on the server), so no run of the built-in verify template is counted: " + selfVerifyHint()
	if ws.StartSHA == "" {
		msg += "; the flow recorded no start commit (started by an older version, or git was not readable then), so the repository's file was not read: restart the flow to use it"
	}
	return msg
}

// verifyCounts is what a verify gate found among the finished runs it looked at: runs it could not
// match to the doing commit, runs of the built-in template that ran another command or in another
// repository, and runs on commits that do not contain the doing commit.
type verifyCounts struct{ undecided, otherCmd, otherRepo, after int }

// selfVerifyUnmet is the verify gate's answer for a small flow that may finish the step itself:
// none of the ways it does not pass needs a person, so each stays an ordinary "not yet" and the
// two routes the agent has — a verify workflow run, or its own word — are named.
func (g Gate) selfVerifyUnmet(in evalInput, want, short string, c verifyCounts) Gate {
	if in.verifyCmd == "" && onlyBuiltinVerify(in.verifyTemplates) {
		return g.fail(noVerifyCmdSelfVerifyMessage(in.ws))
	}
	if c.undecided > 0 {
		g = g.fail(fmt.Sprintf("%d finished run(s) of workflow template(s) [%s] could not be matched to commit %s (no recorded base commit, or git cannot compare it here)", c.undecided, want, short))
	}
	if c.otherCmd > 0 {
		g = g.fail(fmt.Sprintf("%d finished run(s) of the built-in verify template did not run the project's check command (from %s): run `gofer wf run --template verify` without --var cmd", c.otherCmd, in.verifyCmdSource))
	}
	if c.otherRepo > 0 {
		g = g.fail(fmt.Sprintf("%d finished run(s) of the built-in verify template checked out another repository than the flow's code repository (%s): run `gofer wf run --template verify --var repo=%s`", c.otherRepo, in.codeRepoLabel(), in.codeRel))
	}
	switch {
	case c.after > 0:
		g = g.fail(fmt.Sprintf("%d finished run(s) of [%s] ran on commits that do not contain %s (where doing finished): run it again on the current HEAD", c.after, want, short))
	case c.undecided == 0 && c.otherCmd == 0 && c.otherRepo == 0:
		g = g.fail(fmt.Sprintf("no finished run of workflow template(s) [%s] started after doing finished: run one on the commit that contains %s (gofer wf run --template <name>)", want, short))
	}
	return g.fail(selfVerifyHint())
}
