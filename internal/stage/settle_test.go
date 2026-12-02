package stage

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/inhere/gofer/internal/jobstore"
)

// closedIssue puts an issue into the server's tracker mirror with the given status.
func (f *fix) issue(id, status string) {
	f.t.Helper()
	body, _ := json.Marshal(map[string]any{"id": id, "title": id, "status": status})
	if err := f.store.UpsertTrackerIssue(jobstore.TrackerRecord{TrackerID: "t1", ID: id, Body: body, Rev: 1}); err != nil {
		f.t.Fatal(err)
	}
}

// The flow's own settle hook: reaching done tells the listener, which is what closes the work
// item once its issues are closed too (work.Service.AutoCloseStageDone).
func TestFlowDoneTellsTheSettleHook(t *testing.T) {
	f := newFix(t)
	var settled []string
	f.svc.settleFn = func(id string) { settled = append(settled, id) }
	id := f.item(TemplateSmall)
	f.stageAt(id, StepVerify)
	// A step that is not the last one settles nothing (this gate does not pass: no run yet).
	if res, err := f.svc.Done(id, "session:s"); err != nil || res.Advanced {
		t.Fatalf("done from verify = %+v %v", res, err)
	}
	if len(settled) != 0 {
		t.Fatalf("a move that does not finish the flow settled: %v", settled)
	}
	f.stageAt(id, StepDone)
	if _, err := f.svc.Done(id, "session:s"); err != nil {
		t.Fatalf("done from the last step: %v", err)
	}
	if len(settled) != 1 || settled[0] != id {
		t.Fatalf("settled = %v, want [%s]", settled, id)
	}
}

// Finish ends the flow where it stands, keeps the step in the journal and rejects a finished
// flow (as drop / approve do).
func TestFinishEndsTheFlowWhereItStands(t *testing.T) {
	f := newFix(t)
	var settled []string
	f.svc.settleFn = func(id string) { settled = append(settled, id) }
	id := f.item(TemplateFeature)
	f.stageAt(id, StepPlan)
	v, err := f.svc.Finish(id, "the issue was closed", "human:a")
	if err != nil {
		t.Fatalf("finish: %v", err)
	}
	if v.Status != jobstore.StageDone || v.Step != StepPlan {
		t.Fatalf("finished flow = %+v", v)
	}
	if len(settled) != 1 || settled[0] != id {
		t.Fatalf("settled = %v", settled)
	}
	line := ""
	entries, err := f.store.ListWorkJournal(id, 50, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Kind == jobstore.WorkJournalStage && strings.HasPrefix(e.Text, "stage finish:") {
			line = e.Text
		}
	}
	if !strings.Contains(line, StepPlan) || !strings.Contains(line, "the issue was closed") || !strings.Contains(line, "finished by a person") {
		t.Fatalf("finish journal line = %q", line)
	}
	if _, err := f.svc.Finish(id, "again", "human:a"); err == nil {
		t.Fatal("finishing a finished flow must fail")
	}
}

// An orphan flow — every linked issue closed while the flow stands in the middle — is a card, and
// drop / finish take it away.
func TestOrphanFlowWaitsForAPersonAndItsWaysOutClearIt(t *testing.T) {
	f := newFix(t)
	id := f.item(TemplateFeature) // linked to gofer-1
	f.issue("gofer-1", "open")
	f.stageAt(id, StepDesign)
	if got := waitingKinds(t, f, nil); len(got) != 0 {
		t.Fatalf("an open issue keeps the flow ordinary: %v", got)
	}
	f.issue("gofer-1", "closed")
	facts, err := f.svc.Waiting(nil)
	if err != nil || len(facts) != 1 {
		t.Fatalf("facts = %+v %v", facts, err)
	}
	fact := facts[0]
	if fact.Kind != WaitOrphan || fact.Step != StepDesign || len(fact.Issues) != 1 || fact.Issues[0] != "gofer-1" {
		t.Fatalf("orphan fact = %+v", fact)
	}
	if len(fact.Missing) == 0 || !strings.Contains(fact.Missing[0], "gofer-1") || !strings.Contains(fact.Missing[0], StepDesign) {
		t.Fatalf("the card must name the issue and the step: %+v", fact.Missing)
	}
	// The view carries the same fact for the console's flow bar.
	v, err := f.svc.Status(id)
	if err != nil || !v.IssuesClosed {
		t.Fatalf("status of the orphan flow = %+v %v", v, err)
	}

	// Dropping it clears the card.
	if _, err := f.svc.Drop(id, "", "human:a"); err != nil {
		t.Fatal(err)
	}
	if got := waitingKinds(t, f, nil); len(got) != 0 {
		t.Fatalf("after the drop: %v", got)
	}

	// A second flow of the same orphaned issue is finished instead: also gone.
	f.tick()
	if _, err := f.svc.Start(StartInput{WorkItemID: id, Template: TemplateFeature, By: "human:a"}); err != nil {
		t.Fatal(err)
	}
	if got := waitingKinds(t, f, nil); got[id] != WaitOrphan {
		t.Fatalf("the restarted flow is an orphan too: %v", got)
	}
	if _, err := f.svc.Finish(id, "issue closed", "human:a"); err != nil {
		t.Fatal(err)
	}
	if got := waitingKinds(t, f, nil); len(got) != 0 {
		t.Fatalf("after the finish: %v", got)
	}
}

// A blocked flow is the agent's own report and is left alone — unless its issue is closed, in
// which case a person is the only one who can end it.
func TestBlockedFlowIsNoCardUnlessItsIssueIsClosed(t *testing.T) {
	f := newFix(t)
	id := f.item(TemplateFeature)
	f.stageAt(id, StepDesign)
	if _, err := f.svc.Blocked(id, "waiting for the vendor", "session:s"); err != nil {
		t.Fatal(err)
	}
	if got := waitingKinds(t, f, nil); len(got) != 0 {
		t.Fatalf("a blocked flow is the agent's report: %v", got)
	}
	f.issue("gofer-1", "closed")
	if got := waitingKinds(t, f, nil); got[id] != WaitOrphan {
		t.Fatalf("a blocked flow whose issue is closed: %v", got)
	}
}

// A flow with no issue link is never an orphan: nothing says the work is over.
func TestFlowWithoutIssueIsNeverAnOrphan(t *testing.T) {
	f := newFix(t)
	w, err := f.store.CreateWorkItem(jobstore.WorkItemInput{Title: "no issue", ProjectKey: "p", Source: jobstore.WorkOriginHuman})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Start(StartInput{WorkItemID: w.ID, Template: TemplateFeature, By: "human:a"}); err != nil {
		t.Fatal(err)
	}
	v, err := f.svc.Status(w.ID)
	if err != nil || v.IssuesClosed {
		t.Fatalf("status = %+v %v", v, err)
	}
	if got := waitingKinds(t, f, nil); len(got) != 0 {
		t.Fatalf("no issue, no orphan card: %v", got)
	}
}
