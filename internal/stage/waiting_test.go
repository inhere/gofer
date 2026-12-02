package stage

import (
	"slices"
	"strings"
	"testing"

	"github.com/inhere/gofer/internal/jobstore"
)

func waitingKinds(t *testing.T, f *fix, allow func(string) bool) map[string]string {
	t.Helper()
	facts, err := f.svc.Waiting(allow)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, w := range facts {
		out[w.WorkItemID] = w.Kind
	}
	return out
}

func TestWaitingReviewFactAppearsAndGoesWithTheApproval(t *testing.T) {
	f := newFix(t)
	id := f.item(TemplateFeature)
	if got := waitingKinds(t, f, nil); len(got) != 0 {
		t.Fatalf("design step waits for nobody: %v", got)
	}
	f.stageAt(id, StepReview)
	if got := waitingKinds(t, f, nil); got[id] != WaitReview {
		t.Fatalf("review step: %v", got)
	}
	// Out of the caller's project scope: not listed.
	if got := waitingKinds(t, f, func(string) bool { return false }); len(got) != 0 {
		t.Fatalf("scoped out: %v", got)
	}
	// The person approves: the flow leaves review, the fact is gone.
	if res, err := f.svc.Approve(id, "human:a"); err != nil || !res.Advanced {
		t.Fatalf("approve = %+v %v", res, err)
	}
	if got := waitingKinds(t, f, nil); len(got) != 0 {
		t.Fatalf("after the approval: %v", got)
	}
	// Sent back to review it waits again; sent back further, it does not.
	if _, err := f.svc.Back(id, "again", "human:a"); err != nil {
		t.Fatal(err)
	}
	if got := waitingKinds(t, f, nil); got[id] != WaitReview {
		t.Fatalf("back to review: %v", got)
	}
	if _, err := f.svc.Back(id, "redo the design", "human:a"); err != nil {
		t.Fatal(err)
	}
	if got := waitingKinds(t, f, nil); len(got) != 0 {
		t.Fatalf("back to design: %v", got)
	}
}

func TestWaitingNeedsHumanGate(t *testing.T) {
	f := newFix(t)
	id := f.item(TemplateSmall)
	f.stageAt(id, StepVerify) // no commit was recorded for doing: only a person can confirm
	facts, err := f.svc.Waiting(nil)
	if err != nil || len(facts) != 1 || facts[0].Kind != WaitNeedsHuman || facts[0].Step != StepVerify || len(facts[0].Missing) == 0 {
		t.Fatalf("facts = %+v %v", facts, err)
	}
	// A blocked flow is the agent's own report: no card.
	if _, err := f.svc.Blocked(id, "waiting", "session:s"); err != nil {
		t.Fatal(err)
	}
	if got := waitingKinds(t, f, nil); len(got) != 0 {
		t.Fatalf("blocked: %v", got)
	}
	// The person confirms: the flow is done and nothing waits.
	if _, err := f.svc.Done(id, "session:s"); err != nil { // unblocks
		t.Fatal(err)
	}
	if res, err := f.svc.Approve(id, "human:a"); err != nil || !res.Advanced {
		t.Fatalf("approve = %+v %v", res, err)
	}
	if got := waitingKinds(t, f, nil); len(got) != 0 {
		t.Fatalf("after the approval: %v", got)
	}
}

func TestWaitingVerifyFailedRun(t *testing.T) {
	w := newVerifyWorld(t)
	// Verify cannot be judged yet only because there is no run: nothing failed.
	if got := waitingKinds(t, w.fix, nil); got[w.id] == WaitVerifyFailed {
		t.Fatalf("no run yet: %v", got)
	}
	// A run before doing finished does not count.
	w.run("wf-early", "verify", jobstore.WorkflowFailed, w.c1)
	w.tick()
	if _, err := w.svc.Back(w.id, "again", "human:a"); err != nil {
		t.Fatal(err)
	}
	w.tick()
	if _, err := w.svc.Done(w.id, "human:a"); err != nil { // re-enter verify, after the run above
		t.Fatal(err)
	}
	if got := waitingKinds(t, w.fix, nil); got[w.id] == WaitVerifyFailed {
		t.Fatalf("a failed run from before doing finished: %v", got)
	}
	w.tick()
	// The flow went back and did more: doing finished again on c2, so a run on c1 is no longer
	// the one that verifies it.
	w.run("wf-failed", "verify", jobstore.WorkflowFailed, w.c2)
	facts, err := w.svc.Waiting(nil)
	if err != nil || len(facts) != 1 || facts[0].Kind != WaitVerifyFailed || len(facts[0].Missing) != 1 {
		t.Fatalf("after a failed run: %+v %v", facts, err)
	}
	// A newer passing run clears it (the newest run is what counts).
	w.tick()
	w.run("wf-ok", "verify", jobstore.WorkflowDone, w.c2)
	if got := waitingKinds(t, w.fix, nil); len(got) != 0 {
		t.Fatalf("after a passing run: %v", got)
	}
}

// TestWaitingVerifyFailedRunOnlyCardsTheFlowItRanOn: a verify run belongs to the flows whose
// doing commit its base contains (the verify gate's criterion). Of two flows standing on
// verify, the one that finished doing on a side branch the run never covered must not get the
// card (gofer-6h3h).
func TestWaitingVerifyFailedRunOnlyCardsTheFlowItRanOn(t *testing.T) {
	w := newVerifyWorld(t)
	// A second flow of the same project, doing finished on a side branch off c1: main's c2 does
	// not contain that commit, so the run below is not that flow's run.
	w.git("checkout", "-q", "-b", "side", w.c1)
	w.tick()
	side := w.fix.commit("a.txt", "side\n")
	v, err := w.svc.Start(StartInput{Issue: "gofer-2", Template: TemplateSmall, ProjectKey: "p", Title: "other", By: "human:a"})
	if err != nil {
		t.Fatal(err)
	}
	other := v.WorkItemID
	w.tick()
	if _, err := w.svc.Done(other, "human:a"); err != nil { // doing -> verify, records HEAD = side
		t.Fatal(err)
	}
	w.git("checkout", "-q", "main")
	ws, _, err := w.store.GetWorkStage(other)
	if err != nil || ws.StepName() != StepVerify || ws.DoingDoneSHA != side {
		t.Fatalf("setup: %s %q want %q (err %v)", ws.StepName(), ws.DoingDoneSHA, side, err)
	}
	w.tick()
	w.run("wf-failed", "verify", jobstore.WorkflowFailed, w.c2)
	facts, err := w.svc.Waiting(nil)
	if err != nil {
		t.Fatal(err)
	}
	var cards []string
	for _, f := range facts {
		if f.Kind == WaitVerifyFailed {
			cards = append(cards, f.WorkItemID)
		}
	}
	if len(cards) != 1 || cards[0] != w.id {
		t.Fatalf("verify_failed cards = %v, want only %s (facts %+v)", cards, w.id, facts)
	}
}

// TestWaitingVerifyFailedRunOfARepositoryTemplate: a template kept in the project's own
// repository is the small flow's own route (selfverify.go), so a failed run of it is the run the
// verify step waits on and the card appears — the gate counts the same run. A feature flow, and a
// small flow whose project turned the switch off, do not count it, so nothing failed there.
func TestWaitingVerifyFailedRunOfARepositoryTemplate(t *testing.T) {
	w := newVerifyWorld(t) // small, the switch unset (on)
	w.tick()
	w.runAt("wf-own", "verify", jobstore.WorkflowFailed, w.c1, "make whatever", "", "project")
	facts, err := w.svc.Waiting(nil)
	if err != nil || len(facts) != 1 || facts[0].Kind != WaitVerifyFailed || facts[0].Step != StepVerify || len(facts[0].Missing) != 1 {
		t.Fatalf("a failed run of a repository template: %+v %v", facts, err)
	}
	if !strings.Contains(facts[0].Missing[0], "wf-own") {
		t.Fatalf("the card must name the run: %+v", facts[0].Missing)
	}

	// The switch off puts the small flow back on the strict rule: the run is not the step's, so the
	// card is the gate's needs_human one, never verify_failed.
	w.cfg.Projects["p"] = strictProject(w.repo, nil)
	if got := waitingKinds(t, w.fix, nil); got[w.id] == WaitVerifyFailed {
		t.Fatalf("small_self_verify off: %v", got)
	}

	// The switch off puts the small flow back on the strict rule: the run is not the step's, so the
	// card is the gate's needs_human one, never verify_failed.
	w.cfg.Projects["p"] = strictProject(w.repo, nil)
	if got := waitingKinds(t, w.fix, nil); got[w.id] == WaitVerifyFailed {
		t.Fatalf("small_self_verify off: %v", got)
	}

	// A feature flow never counts it either.
	fw := newFeatureVerifyWorld(t)
	fw.tick()
	fw.runAt("wf-own", "verify", jobstore.WorkflowFailed, fw.c1, testVerifyCmd, "", "project")
	if got := waitingKinds(t, fw.fix, nil); got[fw.id] == WaitVerifyFailed {
		t.Fatalf("a feature flow: %v", got)
	}
}

func TestWaitingReviewFactNamesWhatIsToBeApproved(t *testing.T) {
	f := newFix(t)
	id := f.item(TemplateFeature)
	f.link(id, jobstore.WorkLinkDoc, "docs/design/a-design.md", StepDesign)
	f.link(id, jobstore.WorkLinkIssue, "demo-7", "")
	f.stageAt(id, StepReview)
	f.tick()
	f.reviewJob("job-r1", "")
	f.link(id, jobstore.WorkLinkJob, "job-r1", jobstore.WorkJobRoleReview)
	f.tick()
	f.reviewJob("job-r2", "")
	f.link(id, jobstore.WorkLinkJob, "job-r2", jobstore.WorkJobRoleReview)

	facts, err := f.svc.Waiting(nil)
	if err != nil || len(facts) != 1 || facts[0].Review == nil {
		t.Fatalf("facts = %+v %v", facts, err)
	}
	r := facts[0].Review
	if len(r.Docs) != 1 || r.Docs[0] != "design: docs/design/a-design.md" || !slices.Contains(r.Issues, "demo-7") || r.Round != 2 {
		t.Fatalf("review detail = %+v", r)
	}
}
