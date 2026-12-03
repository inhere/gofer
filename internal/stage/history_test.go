package stage

import (
	"errors"
	"reflect"
	"testing"

	"github.com/inhere/gofer/internal/jobstore"
)

func historyKinds(h History) []string {
	out := make([]string, 0, len(h.Events))
	for _, e := range h.Events {
		out = append(out, e.Kind)
	}
	return out
}

func TestHistoryFullSequence(t *testing.T) {
	f := newFix(t)
	id := f.item(TemplateFeature)
	f.tick()
	// A gate that does not pass (no design doc yet).
	if res, err := f.svc.Done(id, "session:s"); err != nil || res.Advanced {
		t.Fatalf("done = %+v %v", res, err)
	}
	f.tick()
	f.stageAt(id, StepReview)
	if res, err := f.svc.Approve(id, "human:a"); err != nil || !res.Advanced {
		t.Fatalf("approve = %+v %v", res, err)
	}
	f.tick()
	if _, err := f.svc.Back(id, "the design changed", "human:a"); err != nil {
		t.Fatal(err)
	}
	f.tick()
	if _, err := f.svc.Blocked(id, "waiting for the reviewer", "session:s"); err != nil {
		t.Fatal(err)
	}
	f.tick()
	if _, err := f.svc.SetLevel(id, jobstore.StageLevelRemind, "human:a"); err != nil {
		t.Fatal(err)
	}
	f.tick()
	if _, err := f.svc.Drop(id, "not needed", "human:a"); err != nil {
		t.Fatal(err)
	}

	h, err := f.svc.History(id, 0)
	if err != nil {
		t.Fatal(err)
	}
	if h.WorkItemID != id {
		t.Fatalf("work item id = %q", h.WorkItemID)
	}
	ev := map[string]HistoryEvent{}
	for _, e := range h.Events {
		if _, dup := ev[e.Kind]; !dup {
			ev[e.Kind] = e
		}
	}
	if h.Events[0].Kind != HistStart || h.Events[0].To != StepDesign {
		t.Fatalf("first event = %+v, want the start at design", h.Events[0])
	}
	if g := ev[HistGate]; g.Step != StepDesign || g.OK == nil || *g.OK || g.Text == "" || g.By != "session:s" {
		t.Fatalf("gate = %+v", g)
	}
	if a := ev[HistApprove]; a.Step != StepReview || a.By != "human:a" {
		t.Fatalf("approve = %+v", a)
	}
	if s := ev[HistStep]; s.From != StepReview || s.To != StepPlan || s.Step != StepReview {
		t.Fatalf("step = %+v", s)
	}
	if b := ev[HistBack]; b.From != StepPlan || b.To != StepReview || b.Reason != "the design changed" || b.By != "human:a" {
		t.Fatalf("back = %+v", b)
	}
	if b := ev[HistBlocked]; b.Step != StepReview || b.Reason != "waiting for the reviewer" {
		t.Fatalf("blocked = %+v", b)
	}
	if l := ev[HistLevel]; l.From != jobstore.StageLevelRecord || l.To != jobstore.StageLevelRemind {
		t.Fatalf("level = %+v", l)
	}
	last := h.Events[len(h.Events)-1]
	if last.Kind != HistDropped || last.Step != StepReview || last.Reason != "not needed" {
		t.Fatalf("last = %+v", last)
	}
	for i := 1; i < len(h.Events); i++ {
		if h.Events[i].At < h.Events[i-1].At {
			t.Fatalf("events out of order at %d: %v", i, historyKinds(h))
		}
	}
	// The test's own raw move (a "test move" line) is not lost, it reads as other with its text.
	found := false
	for _, e := range h.Events {
		if e.Kind == HistOther && e.Text == "test move" {
			found = true
		}
	}
	if !found {
		t.Fatalf("the unparsed line is missing: %v", historyKinds(h))
	}
}

func TestHistoryFinishedByLastStepAndByAPerson(t *testing.T) {
	f := newFix(t)
	f.commit("a.txt", "0\n")
	id := f.item(TemplateSmall)
	head := f.commit("a.txt", "1\n")
	f.tick()
	if _, err := f.svc.Done(id, "session:s"); err != nil {
		t.Fatal(err)
	}
	w := &verifyWorld{fix: f, id: id, c1: head}
	f.tick()
	w.run("wf-1", "verify", jobstore.WorkflowDone, head)
	if res, err := f.svc.Done(id, "session:s"); err != nil || !res.Advanced {
		t.Fatalf("verify done = %+v %v", res, err)
	}
	h, err := f.svc.History(id, 0)
	if err != nil {
		t.Fatal(err)
	}
	last := h.Events[len(h.Events)-1]
	if last.Kind != HistFinished || last.From != StepVerify || last.To != StepDone {
		t.Fatalf("last = %+v, want finished verify > done", last)
	}

	id2 := f.flow("gofer-h2", "second", TemplateSmall)
	if _, err := f.svc.Finish(id2, "issue closed", "human:a"); err != nil {
		t.Fatal(err)
	}
	h, _ = f.svc.History(id2, 0)
	last = h.Events[len(h.Events)-1]
	if last.Kind != HistFinished || last.Step != StepDoing || last.Reason != "issue closed" || last.By != "human:a" {
		t.Fatalf("finish = %+v", last)
	}
}

func TestHistoryRestartedFlowStartsOver(t *testing.T) {
	f := newFix(t)
	id := f.item(TemplateSmall)
	if _, err := f.svc.Drop(id, "first try", "human:a"); err != nil {
		t.Fatal(err)
	}
	f.tick()
	if _, err := f.svc.Start(StartInput{WorkItemID: id, Template: TemplateSmall, By: "human:a"}); err != nil {
		t.Fatal(err)
	}
	h, err := f.svc.History(id, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got := historyKinds(h); !reflect.DeepEqual(got, []string{HistStart}) {
		t.Fatalf("restarted history = %v, want only the new start", got)
	}
}

func TestHistoryNoFlow(t *testing.T) {
	f := newFix(t)
	if _, err := f.svc.History("w-nope", 0); !errors.Is(err, jobstore.ErrStageNotFound) {
		t.Fatalf("no flow err = %v", err)
	}
}

func TestParseHistoryLine(t *testing.T) {
	cases := []struct {
		text string
		by   string
		want HistoryEvent
	}{
		{"stage start: feature [design > review > plan > doing > verify > done] at design", "human:a", HistoryEvent{Kind: HistStart, To: "design", Step: "design", By: "human:a"}},
		{"stage step: design > review (gate passed)", "session:s", HistoryEvent{Kind: HistStep, From: "design", To: "review", Step: "design", By: "session:s"}},
		{"stage step: doing > verify (self-verified)", "session:s", HistoryEvent{Kind: HistStep, From: "doing", To: "verify", Step: "doing", By: "session:s"}},
		{"stage back: review > design: needs more\ndetail: yes", "human:a", HistoryEvent{Kind: HistBack, From: "review", To: "design", Step: "review", Reason: "needs more\ndetail: yes", By: "human:a"}},
		{"stage approve: review approved by human:a", "human:a", HistoryEvent{Kind: HistApprove, Step: "review", By: "human:a"}},
		{"stage blocked at doing: no db", "session:s", HistoryEvent{Kind: HistBlocked, Step: "doing", Reason: "no db", By: "session:s"}},
		{"stage dropped at plan", "human:a", HistoryEvent{Kind: HistDropped, Step: "plan", By: "human:a"}},
		{"stage level: record > remind", "human:a", HistoryEvent{Kind: HistLevel, From: "record", To: "remind", By: "human:a"}},
		{"stage feedback: round 2 unresolved annotations sent to session s", "system:stage", HistoryEvent{Kind: HistFeedback, By: "system:stage"}},
		{"stage gate needs a person at verify: confirm it by hand", "session:s", HistoryEvent{Kind: HistGate, Step: "verify", Text: "confirm it by hand", By: "session:s"}},
		{"linked design doc docs/x.md", AutoLinkBy, HistoryEvent{Kind: HistDocLinked, By: AutoLinkBy}},
		{"stage unblocked at doing", "session:s", HistoryEvent{Kind: HistOther, By: "session:s"}},
		{"stage remind: continue doing sent", "system:stage-x", HistoryEvent{Kind: HistOther, By: "system:stage-x"}},
		{"stage step: garbage", "x", HistoryEvent{Kind: HistOther, By: "x"}},
	}
	for _, c := range cases {
		got := ParseHistoryLine(jobstore.StageJournalLine{Text: c.text, By: c.by, At: 7})
		c.want.At = 7
		if c.want.Text == "" {
			c.want.Text = c.text
		}
		if c.want.Kind == HistGate {
			ok := false
			c.want.OK = &ok
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%q:\n got  %+v\n want %+v", c.text, got, c.want)
		}
	}
}
