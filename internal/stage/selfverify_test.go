package stage

import (
	"errors"
	"strings"
	"testing"

	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/jobstore"
)

// The small flow's own verification (projects.<key>.stage.small_self_verify, default on): a
// finished run of the verify template kept in the project's own repository counts, and the agent
// may finish the step with `--verified`; a feature flow and a project with the switch off keep
// the strict rule.

// selfVerifyNote is a note that says enough: MinSelfVerifyText characters.
const selfVerifyNote = "ran go test ./... on c1, all green"

// newFeatureVerifyWorld is a verifyWorld of the feature template: the flow reaches verify through
// stageAt, and the commit doing would have finished at is recorded the same way.
func newFeatureVerifyWorld(t *testing.T) *verifyWorld {
	t.Helper()
	f := newFix(t)
	w := &verifyWorld{fix: f}
	w.c0 = f.commit("a.txt", "0\n")
	w.id = f.item(TemplateFeature)
	w.c1 = f.commit("a.txt", "1\n")
	f.tick()
	f.stageAt(w.id, StepVerify)
	ws, _, err := f.store.GetWorkStage(w.id)
	if err != nil {
		t.Fatal(err)
	}
	sha := w.c1
	if ok, err := f.store.TransitionWorkStage(jobstore.StageTransition{
		WorkItemID: w.id, FromStep: ws.Step, ToStep: ws.Step, ToStatus: jobstore.StageActive,
		DoingDoneSHA: &sha, Journal: "test sha",
	}); err != nil || !ok {
		t.Fatalf("record the doing commit: %v %v", ok, err)
	}
	f.tick()
	w.c2 = f.commit("a.txt", "2\n")
	return w
}

func TestSmallFlowCountsTheRepositoryVerifyTemplate(t *testing.T) {
	w := newVerifyWorld(t) // small, the switch unset (on)
	w.tick()
	// The template lives in the project's own repository and ran its own command: a small flow
	// counts it (a feature flow does not — see the test below).
	w.runAt("wf-own", "verify", jobstore.WorkflowDone, w.c1, "make whatever", "", "project")
	if g := w.gate(w.id); !g.OK || g.NeedsHuman {
		t.Fatalf("a repository template run of a small flow: %+v", g)
	}
}

func TestSmallFlowRepositoryRunMustContainTheDoingCommit(t *testing.T) {
	w := newVerifyWorld(t)
	w.tick()
	w.runAt("wf-old", "verify", jobstore.WorkflowDone, w.c0, "true", "", "project")
	g := w.gate(w.id)
	if g.OK || g.NeedsHuman || !missingHas(g, "do not contain") || !missingHas(g, "--verified") {
		t.Fatalf("a repository run on an older commit must not pass and both routes are named: %+v", g)
	}
}

func TestSmallFlowVerifyGateNamesBothRoutes(t *testing.T) {
	w := newVerifyWorld(t)
	if g := w.gate(w.id); g.OK || g.NeedsHuman || !missingHas(g, "no finished run", "gofer wf run") || !missingHas(g, "--verified", "finish the step yourself") {
		t.Fatalf("no run at all: %+v", g)
	}
}

func TestSmallFlowDoneVerified(t *testing.T) {
	w := newVerifyWorld(t)
	w.tick()
	res, err := w.svc.DoneVerified(w.id, selfVerifyNote, "session:s-1")
	if err != nil {
		t.Fatal(err)
	}
	if !res.Advanced || res.Stage.Status != jobstore.StageDone || res.Stage.Step != StepDone {
		t.Fatalf("self verified done: %+v", res)
	}
	sv := res.Stage.SelfVerified
	if sv == nil || sv.Text != selfVerifyNote || sv.By != "session:s-1" || sv.At == 0 {
		t.Fatalf("self_verified of the result = %+v", sv)
	}
	// The journal keeps the note (the step line says how the step passed).
	var noted, stepLine bool
	lines, err := w.store.ListWorkJournal(w.id, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range lines {
		if e.Kind != jobstore.WorkJournalStage {
			continue
		}
		if strings.HasPrefix(e.Text, selfVerifiedHead) && strings.Contains(e.Text, selfVerifyNote) && e.By == "session:s-1" {
			noted = true
		}
		if strings.Contains(e.Text, "stage step: verify > done (self-verified)") {
			stepLine = true
		}
	}
	if !noted || !stepLine {
		t.Fatalf("journal: self_verified line %v, step line %v: %+v", noted, stepLine, lines)
	}
	// The finished flow still shows it.
	v, err := w.svc.Status(w.id)
	if err != nil || v.SelfVerified == nil || v.SelfVerified.Text != selfVerifyNote {
		t.Fatalf("status after the flow finished: %+v %v", v, err)
	}
}

func TestSmallFlowDoneVerifiedNeedsANote(t *testing.T) {
	w := newVerifyWorld(t)
	w.tick()
	if _, err := w.svc.DoneVerified(w.id, "  checked  ", "session:s-1"); !errors.Is(err, jobstore.ErrWorkInvalid) {
		t.Fatalf("a note shorter than %d characters: err = %v", MinSelfVerifyText, err)
	}
	ws, _, err := w.store.GetWorkStage(w.id)
	if err != nil || ws.StepName() != StepVerify || ws.Status != jobstore.StageActive {
		t.Fatalf("a refused note must not move the flow: %+v %v", ws, err)
	}
	// The same note passes on its verify step, which is where it belongs.
	if _, err := w.svc.DoneVerified(w.id, selfVerifyNote, "session:s-1"); err != nil {
		t.Fatalf("a long enough note: %v", err)
	}
}

func TestSmallFlowSelfVerifyOffKeepsTheStrictRule(t *testing.T) {
	w := newVerifyWorld(t)
	w.cfg.Projects["p"] = strictProject(w.repo, nil) // the switch off, and no check command
	w.tick()
	w.runAt("wf-own", "verify", jobstore.WorkflowDone, w.c1, "true", "", "project")
	if g := w.gate(w.id); g.OK || !g.NeedsHuman || !missingHas(g, "gofer stage approve") {
		t.Fatalf("with the switch off a repository run does not count and a person is needed: %+v", g)
	}
	if _, err := w.svc.DoneVerified(w.id, selfVerifyNote, "session:s-1"); !errors.Is(err, jobstore.ErrWorkInvalid) {
		t.Fatalf("--verified with the switch off: err = %v", err)
	}
}

func TestFeatureFlowKeepsTheStrictVerifyRule(t *testing.T) {
	w := newFeatureVerifyWorld(t)
	w.tick()
	w.runAt("wf-own", "verify", jobstore.WorkflowDone, w.c1, testVerifyCmd, "", "project")
	if g := w.gate(w.id); g.OK || g.NeedsHuman || !missingHas(g, "kept in the repository") {
		t.Fatalf("a feature flow must not count a repository template run: %+v", g)
	}
	if _, err := w.svc.DoneVerified(w.id, selfVerifyNote, "session:s-1"); !errors.Is(err, jobstore.ErrWorkInvalid) {
		t.Fatalf("--verified on a feature flow: err = %v", err)
	}
	if g := w.gate(w.id); g.OK {
		t.Fatalf("the refused call moved the flow: %+v", g)
	}
}

func TestDoneVerifiedOnlyOnTheVerifyStep(t *testing.T) {
	f := newFix(t)
	id := f.item(TemplateSmall) // at doing
	_, err := f.svc.DoneVerified(id, selfVerifyNote, "session:s-1")
	if !errors.Is(err, jobstore.ErrWorkInvalid) || !strings.Contains(err.Error(), StepVerify) {
		t.Fatalf("--verified at doing: err = %v", err)
	}
	if ws, _, _ := f.store.GetWorkStage(id); ws.StepName() != StepDoing {
		t.Fatalf("the flow moved: %+v", ws)
	}
}

// The per-turn reminder names the self verification only where it applies.
func TestBriefOffersSelfVerifyOnlyOnASmallFlowVerifyStep(t *testing.T) {
	f := newFix(t)
	f.commit("a.txt", "0\n")
	id := f.item(TemplateSmall)
	f.commit("a.txt", "1\n")
	f.tick()
	if _, err := f.svc.Done(id, "human:a"); err != nil { // doing -> verify
		t.Fatal(err)
	}
	v, err := f.svc.Status(id)
	if err != nil {
		t.Fatal(err)
	}
	if !f.svc.BriefOfFlow(v).SelfVerify {
		t.Fatal("the verify step of a small flow must offer the self verification")
	}
	// The switch off takes it away.
	f.cfg.Projects["p"] = strictProject(f.repo, nil)
	if v, err = f.svc.Status(id); err != nil {
		t.Fatal(err)
	}
	if f.svc.BriefOfFlow(v).SelfVerify {
		t.Fatal("small_self_verify: false must take the reminder away")
	}

	// A feature flow at its verify step never offers it.
	fw := newFeatureVerifyWorld(t)
	fv, err := fw.svc.Status(fw.id)
	if err != nil {
		t.Fatal(err)
	}
	if fw.svc.BriefOfFlow(fv).SelfVerify {
		t.Fatal("a feature flow must not offer the self verification")
	}
}

// and the reminder line itself carries the sentence.
func TestTurnNoteCarriesTheSelfVerifyRoute(t *testing.T) {
	f := newFix(t)
	f.commit("a.txt", "0\n")
	id := f.item(TemplateSmall)
	if err := f.store.AttachWorkSession(id, "s-1", "human:a"); err != nil {
		t.Fatal(err)
	}
	f.commit("a.txt", "1\n")
	f.tick()
	if _, err := f.svc.Done(id, "human:a"); err != nil {
		t.Fatal(err)
	}
	note := f.svc.TurnNote(i18n.EN, "s-1")
	if !strings.Contains(note, "--verified") || !strings.Contains(note, "verify") {
		t.Fatalf("per-turn note: %q", note)
	}

	// A feature flow keeps the plain reminder.
	fw := newFeatureVerifyWorld(t)
	if err := fw.store.AttachWorkSession(fw.id, "s-9", "human:a"); err != nil {
		t.Fatal(err)
	}
	if note := fw.svc.TurnNote(i18n.EN, "s-9"); strings.Contains(note, "--verified") {
		t.Fatalf("feature per-turn note: %q", note)
	}
}
