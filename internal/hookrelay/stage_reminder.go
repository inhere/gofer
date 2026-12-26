package hookrelay

import (
	"strings"

	"github.com/inhere/gofer/internal/client"
	"github.com/inhere/gofer/internal/msgprefix"
	"github.com/inhere/gofer/internal/stage/note"
)

// stageTurnReminder appends the stage-flow line to the context of a UserPromptSubmit: the
// step the session's work item is on, and the commands that finish, roll back or block it.
// A session with no flow gets the one hint a document of its repository gives (a design / plan
// doc that names an issue nobody started a flow for) — at most once per document issue.
// It goes LAST (after the job notices, mail and memories) so it is the freshest thing the
// agent reads, and it is added for harness-generated prompts too — the flow does not pause
// while a job notice is being delivered. Nothing is added for a session with no flow in
// progress and no such document, or for an agent whose hook output does not reach the model.
//
// A prompt that IS a stage line (the remind level's "continue" turn) is left alone: the turn
// already says which step it is, and a second line would only repeat it.
func (r *runner) stageTurnReminder(res Result, a client.AgentSession) Result {
	if a.Stage == nil || !(a.Stage.InFlow() || a.Stage.DocHint != nil) || !CatchUpAgent(r.p.dialect()) {
		return res
	}
	if kind, _ := msgprefix.Classify(r.p.Prompt); kind == msgprefix.Stage {
		return res
	}
	return r.appendContext(res, stagenote.Line(r.lang(), *a.Stage))
}

// stageStartReminder appends the SessionStart stage line: the current step of a flow in
// progress, else — in a project with the flow on — the suggestion to start one before
// implementation work. A session in a seat gets it inside its seat block instead
// (seat.Section), so it is not said twice.
func (r *runner) stageStartReminder(res Result, a client.AgentSession) Result {
	if a.Seat != nil || !CatchUpAgent(r.p.dialect()) {
		return res
	}
	return r.appendContext(res, stagenote.SessionStartLine(r.lang(), a.Stage))
}

// appendContext adds one block after whatever the context already holds.
func (r *runner) appendContext(res Result, text string) Result {
	if text == "" {
		return res
	}
	if res.Context != "" {
		res.Context += "\n\n"
	}
	res.Context += text
	return res
}

// teamTurnReminder appends the leader protocol block the server returned for a session on a
// team's leader seat. It goes after the stage line: both are gofer speaking, and the team block
// ends with a blank line the context join already supplies. Nothing is added for any other
// session, or for an agent whose hook output does not reach the model.
func (r *runner) teamTurnReminder(res Result, a client.AgentSession) Result {
	if a.TeamNote == "" || !CatchUpAgent(r.p.dialect()) {
		return res
	}
	return r.appendContext(res, strings.TrimSpace(a.TeamNote))
}
