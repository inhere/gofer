package stage

import (
	"errors"
	"fmt"
	"strings"

	"github.com/inhere/gofer/internal/jobstore"
)

// Runs of a flow (design 2026-12-03-stage-runs): starting a flow again after it finished is a
// new run; the earlier runs stay readable, read only.

// ErrRunNotFound is the answer for a run the work item's flow never had.
var ErrRunNotFound = errors.New("work item has no such stage run")

// gateEvent is the structured form of the journal line of a gate that did not let the step go.
func gateEvent(g Gate) jobstore.StageEvent {
	return jobstore.StageEvent{Kind: HistGate, Step: g.Step, Missing: g.Missing}
}

// stepEvent is the structured form of a step change (a change onto done finishes the flow).
func stepEvent(from, to string) jobstore.StageEvent {
	kind := HistStep
	if to == StepDone {
		kind = HistFinished
	}
	return jobstore.StageEvent{Kind: kind, From: from, To: to, Step: from}
}

// runCount is how many runs the flow of ws's work item has had.
func (s *Service) runCount(ws jobstore.WorkStage) int {
	runs, err := s.store.ListWorkStageRuns(ws.WorkItemID)
	if err != nil || len(runs) == 0 {
		return ws.Run
	}
	return len(runs)
}

// StatusRun is Status for run `run` of the flow: run <= 0 or the current run is Status itself;
// an earlier run is its archived row as a read-only view (no gate, and a fingerprint no write
// accepts). ErrRunNotFound when the work item has no such run, jobstore.ErrStageNotFound
// when it has no flow at all.
func (s *Service) StatusRun(id string, run int) (View, error) {
	cur, _, err := s.load(id)
	if err != nil {
		return View{}, err
	}
	if run <= 0 || run == cur.Run {
		return s.Status(id)
	}
	ws, ok, err := s.store.GetWorkStageRun(id, run)
	if err != nil {
		return View{}, err
	}
	if !ok {
		return View{}, fmt.Errorf("%w: run %d", ErrRunNotFound, run)
	}
	item, _, err := s.store.GetWorkItem(ws.WorkItemID)
	if err != nil {
		return View{}, err
	}
	v := s.viewOf(ws, item.ProjectKey)
	v.Runs = s.runCount(cur)
	if sv, err := s.selfVerifiedOf(ws.WorkItemID, ws.Run); err == nil {
		v.SelfVerified = sv
	}
	return v, nil
}

// historyEventOf is the timeline event of a line that carries its structured event.
func historyEventOf(l jobstore.StageJournalLine, ev jobstore.StageEvent) HistoryEvent {
	e := HistoryEvent{
		At: l.At, Kind: ev.Kind, From: ev.From, To: ev.To, Step: ev.Step, By: l.By,
		Job: ev.Job, Session: ev.Session, Reason: ev.Reason, Text: l.Text,
	}
	if ev.Kind == HistGate {
		ok := ev.OK
		e.OK, e.Text = &ok, strings.Join(ev.Missing, "; ")
	}
	return e
}
