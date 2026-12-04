package stage

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/inhere/gofer/internal/jobstore"
)

// restart starts the flow of work item id again (it must be finished) and returns its view.
func (f *fix) restart(id, tpl string) View {
	f.t.Helper()
	f.tick()
	v, err := f.svc.Start(StartInput{WorkItemID: id, Template: tpl, By: "human:a"})
	if err != nil {
		f.t.Fatal(err)
	}
	f.tick()
	return v
}

// finish ends the open flow of id by a person's word.
func (f *fix) finish(id string) {
	f.t.Helper()
	f.tick()
	if _, err := f.svc.Finish(id, "done by hand", "human:a"); err != nil {
		f.t.Fatal(err)
	}
}

func countKind(h History, kind string) int {
	n := 0
	for _, e := range h.Events {
		if e.Kind == kind {
			n++
		}
	}
	return n
}

func TestRestartedFlowIsANewRunAndTimelinesStayApart(t *testing.T) {
	f := newFix(t)
	id := f.item(TemplateFeature)
	f.tick()
	if _, err := f.svc.Blocked(id, "waiting", "human:a"); err != nil {
		t.Fatal(err)
	}
	f.tick()
	if _, err := f.svc.Drop(id, "not now", "human:a"); err != nil {
		t.Fatal(err)
	}
	v := f.restart(id, TemplateSmall)
	if v.Run != 2 || v.Runs != 2 || v.Template != TemplateSmall {
		t.Fatalf("second start = run %d of %d (%s)", v.Run, v.Runs, v.Template)
	}
	f.tick()
	if _, err := f.svc.Blocked(id, "second wait", "human:a"); err != nil {
		t.Fatal(err)
	}

	h1, err := f.svc.History(id, 1)
	if err != nil {
		t.Fatal(err)
	}
	h2, err := f.svc.History(id, 0)
	if err != nil {
		t.Fatal(err)
	}
	if h1.Run != 1 || h2.Run != 2 || h1.Runs != 2 || h2.Runs != 2 {
		t.Fatalf("run/runs = %d/%d, %d/%d", h1.Run, h1.Runs, h2.Run, h2.Runs)
	}
	if countKind(h1, HistStart) != 1 || countKind(h1, HistDropped) != 1 || countKind(h1, HistBlocked) != 1 {
		t.Fatalf("run 1 timeline = %v", historyKinds(h1))
	}
	if countKind(h2, HistStart) != 1 || countKind(h2, HistDropped) != 0 || countKind(h2, HistBlocked) != 1 {
		t.Fatalf("run 2 timeline = %v", historyKinds(h2))
	}
	for _, e := range h2.Events {
		if strings.Contains(e.Reason, "waiting") && e.Reason != "second wait" {
			t.Fatalf("run 2 timeline holds a line of run 1: %+v", e)
		}
	}
	if _, err := f.svc.History(id, 3); !errors.Is(err, ErrRunNotFound) {
		t.Fatalf("history of run 3 = %v, want ErrRunNotFound", err)
	}

	// Run 1 reads as its archived row: dropped, first template, no gate.
	old, err := f.svc.StatusRun(id, 1)
	if err != nil {
		t.Fatal(err)
	}
	if old.Run != 1 || old.Status != jobstore.StageDropped || old.Template != TemplateFeature || old.Gate != nil || old.Runs != 2 {
		t.Fatalf("run 1 view = %+v", old)
	}
	if _, err := f.svc.StatusRun(id, 7); !errors.Is(err, ErrRunNotFound) {
		t.Fatalf("status of run 7 = %v", err)
	}
	runs, err := f.store.ListWorkStageRuns(id)
	if err != nil || len(runs) != 2 || runs[0].Run != 1 || runs[1].Run != 2 || runs[1].Rev <= runs[0].Rev {
		t.Fatalf("runs = %+v %v (rev must go on)", runs, err)
	}
}

func TestEarlierRunFingerprintIsStaleOnEveryWrite(t *testing.T) {
	f := newFix(t)
	id := f.item(TemplateFeature)
	v1, err := f.svc.Status(id)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(v1.Fingerprint, "r1.s0.") {
		t.Fatalf("fingerprint = %q, want the r<run>.s<step>.r<rev> form", v1.Fingerprint)
	}
	f.finish(id)
	f.restart(id, TemplateFeature)

	var stale *StaleError
	check := func(what string, err error) {
		t.Helper()
		if !errors.As(err, &stale) {
			t.Fatalf("%s with the run 1 fingerprint = %v, want a StaleError", what, err)
		}
	}
	for _, fp := range []string{v1.Fingerprint, "s0.r1"} { // the older form has no run prefix
		_, err = f.svc.ApproveIf(id, "human:a", fp)
		check("approve", err)
		_, err = f.svc.DoneIf(id, "", "human:a", fp)
		check("done", err)
		_, err = f.svc.BackIf(id, "why", "human:a", fp)
		check("back", err)
		_, err = f.svc.DropIf(id, "x", "human:a", fp)
		check("drop", err)
		_, err = f.svc.FinishIf(id, "x", "human:a", fp)
		check("finish", err)
	}
	cur, _ := f.svc.Status(id)
	if cur.Status != jobstore.StageActive || cur.Step != StepDesign {
		t.Fatalf("a stale write moved the flow: %+v", cur)
	}
	if !strings.HasPrefix(cur.Fingerprint, "r2.") {
		t.Fatalf("run 2 fingerprint = %q", cur.Fingerprint)
	}
}

func TestSecondRunNeedsItsOwnPlan(t *testing.T) {
	f := newFix(t)
	id := f.item(TemplateFeature)
	f.stageAt(id, StepDoing)
	if err := f.store.InsertPlan(jobstore.Plan{PlanID: "plan-00001", Title: "t", ProjectKey: "p"}); err != nil {
		t.Fatal(err)
	}
	if err := f.store.InsertTodo(jobstore.PlanTodo{TodoID: "todo-0001", PlanID: "plan-00001", Title: "a", Status: jobstore.TodoDone, Done: true}); err != nil {
		t.Fatal(err)
	}
	f.link(id, jobstore.WorkLinkPlan, "plan-00001", "")
	if g := f.gate(id); !g.OK {
		t.Fatalf("run 1 doing gate: %+v", g)
	}
	f.finish(id)
	f.restart(id, TemplateFeature)

	// Run 2 at the plan step: the plan of run 1 does not count.
	f.stageAt(id, StepPlan)
	if g := f.gate(id); g.OK || !missingHas(g, "link a gofer plan") || !missingHas(g, "run 2") {
		t.Fatalf("run 2 plan gate must not take run 1's plan: %+v", g)
	}
	// ... nor does the doing gate.
	f.stageAt(id, StepDoing)
	if g := f.gate(id); g.OK || !missingHas(g, "link a gofer plan") {
		t.Fatalf("run 2 doing gate must not take run 1's plan: %+v", g)
	}
	// Linking the same plan again moves it to this run.
	f.link(id, jobstore.WorkLinkPlan, "plan-00001", "")
	if g := f.gate(id); !g.OK {
		t.Fatalf("run 2 doing gate after the plan was linked again: %+v", g)
	}
	links, err := f.store.ListWorkLinksRole(id, jobstore.WorkLinkPlan)
	if err != nil || len(links) != 1 || links[0].StageRun != 2 {
		t.Fatalf("plan link = %+v %v, want stage_run 2", links, err)
	}
	// Briefs of run 2 list the plan only once it is linked in run 2.
	if sp, err := f.store.StagePlans([]string{id}); err != nil || sp[id].PlanID != "plan-00001" {
		t.Fatalf("stage plans = %+v %v", sp, err)
	}
}

func TestSecondRunReviewNeedsANewReviewAndKeepsCountingRounds(t *testing.T) {
	f := newFix(t)
	id, _ := f.inReview()
	a1 := f.annotate(id, 1, jobstore.AnnKindComment, "the store", "run one note")
	f.reviewJob("r1", "pass")
	f.link(id, jobstore.WorkLinkJob, "r1", jobstore.WorkJobRoleReview)
	if g := f.gate(id); !g.OK {
		t.Fatalf("run 1 review gate: %+v", g)
	}
	f.finish(id)
	f.restart(id, TemplateFeature)

	// Run 2 has no round yet: nothing of run 1's annotations shows.
	v, err := f.svc.Status(id)
	if err != nil || v.Annotations != nil {
		t.Fatalf("run 2 annotations = %+v %v", v.Annotations, err)
	}
	if n, err := f.svc.CurrentRound(id); err != nil || n != 0 {
		t.Fatalf("run 2 current round = %d %v, want 0 (none entered yet)", n, err)
	}
	f.tick()
	if res, err := f.svc.Done(id, "human:a"); err != nil || !res.Advanced || res.Stage.Step != StepReview {
		t.Fatalf("run 2 design done = %+v %v", res, err)
	}
	rounds, err := f.svc.ReviewRounds(id)
	if err != nil || len(rounds) != 2 || rounds[0].Run != 1 || rounds[1].Run != 2 || rounds[1].Round != 2 {
		t.Fatalf("rounds = %+v %v, want round 2 of run 2 after round 1 of run 1", rounds, err)
	}
	if n, _ := f.svc.CurrentRound(id); n != 2 {
		t.Fatalf("current round = %d, want 2", n)
	}
	// The pass of run 1 does not pass run 2's review.
	if g := f.gate(id); g.OK || !missingHas(g, "review job") {
		t.Fatalf("run 2 review gate took run 1's review: %+v", g)
	}
	f.tick()
	f.reviewJob("r2", "pass")
	f.link(id, jobstore.WorkLinkJob, "r2", jobstore.WorkJobRoleReview)
	if g := f.gate(id); !g.OK {
		t.Fatalf("run 2 review gate after its own review: %+v", g)
	}
	// An annotation of run 2 goes on round 2 and does not mix with run 1's.
	f.annotate(id, 2, jobstore.AnnKindComment, "the store", "run two note")
	v, _ = f.svc.Status(id)
	if v.Annotations == nil || v.Annotations.Round != 2 || v.Annotations.Total != 1 {
		t.Fatalf("run 2 annotations = %+v", v.Annotations)
	}
	if got, ok, _ := f.store.GetDocAnnotation(a1.ID); !ok || got.ReviewRound != 1 {
		t.Fatalf("run 1 annotation = %+v", got)
	}
}

// Every kind of event a flow writes carries a structured event that reads back the same as its
// text does.
func TestStageEventDataMatchesTheTextParse(t *testing.T) {
	f := newFix(t)
	id := f.item(TemplateFeature)
	f.tick()
	if res, err := f.svc.Done(id, "session:s"); err != nil || res.Advanced { // a gate that does not pass
		t.Fatalf("done = %+v %v", res, err)
	}
	f.stageAt(id, StepReview)
	f.tick()
	if _, err := f.svc.Approve(id, "human:a"); err != nil { // approve + step
		t.Fatal(err)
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
	if _, err := f.svc.Done(id, "session:s"); err != nil { // unblocks, then a gate line
		t.Fatal(err)
	}
	f.tick()
	if _, err := f.svc.SetLevel(id, jobstore.StageLevelRemind, "human:a"); err != nil {
		t.Fatal(err)
	}
	// The flow is at review here (back from plan): a job is only linked to the step it is at.
	if err := f.svc.RecordDispatchJob(id, StepReview, "j-1", "human:a"); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.RecordDispatchSession(id, StepDesign, "s-1", "human:a"); err != nil {
		t.Fatal(err)
	}
	f.svc.noteStage(id, "stage feedback: review annotations sent to session s-1", HistFeedback)
	f.svc.noteRemind(id, "stage remind: continue design sent to session s-1")
	f.tick()
	if _, err := f.svc.Drop(id, "not needed", "human:a"); err != nil {
		t.Fatal(err)
	}
	f.restart(id, TemplateSmall)
	f.tick()
	if _, err := f.svc.Finish(id, "by hand", "human:a"); err != nil {
		t.Fatal(err)
	}
	f.restart(id, TemplateSmall)
	f.tick()
	if _, err := f.svc.Drop(id, "", "human:a"); err != nil { // a drop without a reason
		t.Fatal(err)
	}

	seen := map[string]bool{}
	for run := 1; run <= 3; run++ {
		lines, err := f.store.StageHistoryLines(id, run)
		if err != nil || len(lines) == 0 {
			t.Fatalf("lines of run %d = %d %v", run, len(lines), err)
		}
		for _, l := range lines {
			if l.Text == "test move" { // the fixture's own direct move, written without an event
				continue
			}
			ev, ok := jobstore.DecodeStageEvent(l.Data)
			if !ok {
				t.Fatalf("run %d line %q carries no event", run, l.Text)
			}
			got, want := historyEventOf(l, ev), ParseHistoryLine(l)
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("line %q\n  data  %+v\n  text  %+v", l.Text, got, want)
			}
			seen[got.Kind] = true
		}
	}
	for _, k := range []string{HistStart, HistStep, HistBack, HistApprove, HistGate, HistBlocked, HistDropped,
		HistFinished, HistLevel, HistFeedback, HistDispatch, HistOther} {
		if !seen[k] {
			t.Errorf("no line of kind %q was written with an event (saw %v)", k, seen)
		}
	}
}

// A line written without an event (a database of an older binary) is still read from its text.
func TestHistoryReadsALineWithoutDataFromItsText(t *testing.T) {
	f := newFix(t)
	id := f.item(TemplateFeature)
	f.tick()
	if err := f.store.AppendStageJournal(id, "stage step: design > review (gate passed)", "human:a", jobstore.WorkLevelMilestone, jobstore.StageEvent{}); err != nil {
		t.Fatal(err)
	}
	if err := f.store.AppendStageJournal(id, "stage gate not passed at review: a; b", "human:a", jobstore.WorkLevelDetail, jobstore.StageEvent{}); err != nil {
		t.Fatal(err)
	}
	h, err := f.svc.History(id, 0)
	if err != nil {
		t.Fatal(err)
	}
	var step, gate *HistoryEvent
	for i := range h.Events {
		switch h.Events[i].Kind {
		case HistStep:
			step = &h.Events[i]
		case HistGate:
			gate = &h.Events[i]
		}
	}
	if step == nil || step.From != StepDesign || step.To != StepReview || gate == nil || gate.Text != "a; b" || gate.OK == nil || *gate.OK {
		t.Fatalf("text-parsed events = %+v / %+v", step, gate)
	}
}

func TestFlowListDoneIncludesEarlierRuns(t *testing.T) {
	f := newFix(t)
	id := f.item(TemplateSmall)
	f.finish(id)
	f.restart(id, TemplateSmall)
	f.tick()
	if _, err := f.svc.Drop(id, "x", "human:a"); err != nil {
		t.Fatal(err)
	}
	f.restart(id, TemplateSmall)

	open, err := f.svc.ListFlows(FlowQuery{})
	if err != nil || open.Total != 1 || len(open.Stages) != 1 || open.Stages[0].Run != 3 {
		t.Fatalf("open = %+v %v, want the run 3 only", open, err)
	}
	done, err := f.svc.ListFlows(FlowQuery{Status: jobstore.StageDone})
	if err != nil || done.Total != 1 || done.Stages[0].Run != 1 || done.Stages[0].Status != jobstore.StageDone || done.Stages[0].FinishedAt == 0 {
		t.Fatalf("done = %+v %v, want run 1", done, err)
	}
	dropped, err := f.svc.ListFlows(FlowQuery{Status: jobstore.StageDropped})
	if err != nil || dropped.Total != 1 || dropped.Stages[0].Run != 2 {
		t.Fatalf("dropped = %+v %v, want run 2", dropped, err)
	}
	all, err := f.svc.ListFlows(FlowQuery{Status: jobstore.StageListAll, Limit: 2})
	if err != nil || all.Total != 3 || len(all.Stages) != 2 {
		t.Fatalf("all = %+v %v, want total 3 with a page of 2", all, err)
	}
}
