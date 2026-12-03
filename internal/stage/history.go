package stage

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/inhere/gofer/internal/jobstore"
)

// Kinds of a history event.
const (
	HistStart     = "start"
	HistStep      = "step"
	HistBack      = "back"
	HistApprove   = "approve"
	HistGate      = "gate"
	HistBlocked   = "blocked"
	HistDropped   = "dropped"
	HistFinished  = "finished"
	HistLevel     = "level"
	HistDocLinked = "doc_linked"
	HistFeedback  = "feedback"
	HistDispatch  = "dispatch"
	// HistOther is every line this reader cannot place; Text keeps it whole.
	HistOther = "other"
)

// HistoryEvent is one entry of a flow's timeline, read back from a `stage` journal line.
type HistoryEvent struct {
	At   int64  `json:"at"`
	Kind string `json:"kind"`
	// From / To are the two steps of a step change, a back, or the two levels of a level change
	// (a start: To is the first step). Step is the step the event happened at.
	From string `json:"from,omitempty"`
	To   string `json:"to,omitempty"`
	Step string `json:"step,omitempty"`
	By   string `json:"by,omitempty"`
	// Job / Session are what a dispatch event handed the step to (one of them).
	Job     string `json:"job,omitempty"`
	Session string `json:"session,omitempty"`
	Reason  string `json:"reason,omitempty"`
	// OK is set on a gate event only (always false: a pass is the step line itself).
	OK *bool `json:"ok,omitempty"`
	// Text is the line as written, except on a gate event: the missing items.
	Text string `json:"text,omitempty"`
}

// History is the answer of the flow's timeline: events oldest first.
type History struct {
	WorkItemID string         `json:"work_item_id"`
	Events     []HistoryEvent `json:"events"`
	// Run is the run the events belong to and Runs how many runs the flow has had.
	Run  int `json:"run"`
	Runs int `json:"runs"`
}

var (
	stepArrowRe = regexp.MustCompile(`^(\S+) > (\S+)`)
	atReasonRe  = regexp.MustCompile(`(?s)^ at (\S+?)(?:: (.*))?$`)
	backRe      = regexp.MustCompile(`(?s)^(\S+) > (\S+?)(?:: ?(.*))?$`)
	approveRe   = regexp.MustCompile(`^ ?(\S+) approved by`)
	finishRe    = regexp.MustCompile(`(?s)^ ?(\S+) finished by a person(?:: (.*))?$`)
	gateRe      = regexp.MustCompile(`(?s)^ at (\S+): (.*)$`)
	dispatchRe  = regexp.MustCompile(`^ ?(\S+) (job|session) (\S+)`)
	startRe     = regexp.MustCompile(`^ ?\S+ \[.*\] at (\S+)`)
)

// ParseHistoryLine reads one `stage` journal line as a timeline event; a line it cannot place
// is HistOther with the whole text.
func ParseHistoryLine(l jobstore.StageJournalLine) HistoryEvent {
	e := HistoryEvent{At: l.At, Kind: HistOther, By: l.By, Text: l.Text}
	t := l.Text
	switch {
	case strings.HasPrefix(t, prefixStart):
		if m := startRe.FindStringSubmatch(strings.TrimPrefix(t, prefixStart)); m != nil {
			e.Kind, e.To, e.Step = HistStart, m[1], m[1]
		}
	case strings.HasPrefix(t, prefixStep):
		if m := stepArrowRe.FindStringSubmatch(strings.TrimSpace(strings.TrimPrefix(t, prefixStep))); m != nil {
			e.Kind, e.From, e.To, e.Step = HistStep, m[1], m[2], m[1]
			if m[2] == StepDone {
				e.Kind = HistFinished
			}
		}
	case strings.HasPrefix(t, prefixBack):
		if m := backRe.FindStringSubmatch(strings.TrimSpace(strings.TrimPrefix(t, prefixBack))); m != nil {
			e.Kind, e.From, e.To, e.Step, e.Reason = HistBack, m[1], m[2], m[1], strings.TrimSpace(m[3])
		}
	case strings.HasPrefix(t, prefixApprove):
		if m := approveRe.FindStringSubmatch(strings.TrimPrefix(t, prefixApprove)); m != nil {
			e.Kind, e.Step = HistApprove, m[1]
		}
	case strings.HasPrefix(t, prefixBlocked):
		if m := atReasonRe.FindStringSubmatch(strings.TrimPrefix(t, prefixBlocked)); m != nil {
			e.Kind, e.Step, e.Reason = HistBlocked, m[1], m[2]
		}
	case strings.HasPrefix(t, prefixDropped):
		if m := atReasonRe.FindStringSubmatch(strings.TrimPrefix(t, prefixDropped)); m != nil {
			e.Kind, e.Step, e.Reason = HistDropped, m[1], m[2]
		}
	case strings.HasPrefix(t, prefixFinish):
		if m := finishRe.FindStringSubmatch(strings.TrimPrefix(t, prefixFinish)); m != nil {
			e.Kind, e.Step, e.Reason = HistFinished, m[1], m[2]
		}
	case strings.HasPrefix(t, prefixLevel):
		if m := stepArrowRe.FindStringSubmatch(strings.TrimSpace(strings.TrimPrefix(t, prefixLevel))); m != nil {
			e.Kind, e.From, e.To = HistLevel, m[1], m[2]
		}
	case strings.HasPrefix(t, prefixDispatch):
		if m := dispatchRe.FindStringSubmatch(strings.TrimPrefix(t, prefixDispatch)); m != nil {
			e.Kind, e.Step = HistDispatch, m[1]
			if m[2] == "job" {
				e.Job = m[3]
			} else {
				e.Session = m[3]
			}
		}
	case strings.HasPrefix(t, prefixFeedback):
		e.Kind = HistFeedback
	case strings.HasPrefix(t, prefixGateNot), strings.HasPrefix(t, prefixGateHuman):
		rest := strings.TrimPrefix(strings.TrimPrefix(t, prefixGateNot), prefixGateHuman)
		if m := gateRe.FindStringSubmatch(rest); m != nil {
			ok := false
			e.Kind, e.Step, e.OK, e.Text = HistGate, m[1], &ok, m[2]
		}
	case l.By == AutoLinkBy:
		e.Kind = HistDocLinked
	}
	return e
}

// History is the timeline of the flow of a work item, oldest first. A flow restarted after it
// finished starts over: only the lines from its latest start on belong to it. The first event
// is always the start (made from the flow's own start time when its line is missing).
//
// Since runs exist the timeline is the one of run `run` (<= 0 = the current run; an earlier run
// is read from the archive, ErrRunNotFound when there is none). A line that carries its
// structured event is read from it, an older line from its text (ParseHistoryLine). Lines
// written before runs existed belong to run 1, where the latest-start rule above still applies.
func (s *Service) History(id string, run int) (History, error) {
	id = strings.TrimSpace(id)
	cur, ok, err := s.store.GetWorkStage(id)
	if err != nil {
		return History{}, err
	}
	if !ok {
		return History{}, jobstore.ErrStageNotFound
	}
	ws := cur
	if run > 0 && run != cur.Run {
		var found bool
		if ws, found, err = s.store.GetWorkStageRun(id, run); err != nil {
			return History{}, err
		} else if !found {
			return History{}, fmt.Errorf("%w: run %d", ErrRunNotFound, run)
		}
	}
	lines, err := s.store.StageHistoryLines(id, ws.Run)
	if err != nil {
		return History{}, err
	}
	for i := len(lines) - 1; ws.Run == 1 && i >= 0; i-- {
		if strings.HasPrefix(lines[i].Text, prefixStart) {
			lines = lines[i:]
			break
		}
	}
	events := make([]HistoryEvent, 0, len(lines)+1)
	for _, l := range lines {
		if ev, ok := jobstore.DecodeStageEvent(l.Data); ok {
			events = append(events, historyEventOf(l, ev))
			continue
		}
		events = append(events, ParseHistoryLine(l))
	}
	if len(events) == 0 || events[0].Kind != HistStart {
		first := ""
		if len(ws.Steps) > 0 {
			first = ws.Steps[0]
		}
		events = append([]HistoryEvent{{At: ws.CreatedAt, Kind: HistStart, To: first, Step: first}}, events...)
	}
	return History{WorkItemID: id, Run: ws.Run, Runs: s.runCount(cur), Events: events}, nil
}
