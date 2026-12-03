package stage

import (
	"errors"
	"strings"
	"testing"

	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/jobstore"
)

// briefText has the text of the current step's brief and fails the test on an error.
func (f *fix) briefText(id string, lang i18n.Lang) Brief {
	f.t.Helper()
	b, err := f.svc.Brief(id, "", lang)
	if err != nil {
		f.t.Fatalf("brief: %v", err)
	}
	return b
}

// TestBriefOfEveryStep: each step's task book names that step, spells out every gate item the
// flow still waits for (the gate's own words, not a rewrite) and says how to finish it.
func TestBriefOfEveryStep(t *testing.T) {
	f := newFix(t)
	id := f.item(TemplateFeature)
	for _, step := range []string{StepDesign, StepReview, StepPlan, StepDoing} {
		f.stageAt(id, step)
		b := f.briefText(id, i18n.EN)
		if b.Step != step {
			t.Fatalf("brief step = %q, want %q", b.Step, step)
		}
		if !strings.Contains(b.Text, `Step `) || !strings.Contains(b.Text, `"`+step+`"`) {
			t.Fatalf("%s brief does not name the step:\n%s", step, b.Text)
		}
		if b.Gate.OK || len(b.Gate.Missing) == 0 {
			t.Fatalf("%s: the fixture flow is unmet, gate = %+v", step, b.Gate)
		}
		for _, m := range b.Gate.Missing {
			if !strings.Contains(b.Text, m) {
				t.Errorf("%s brief lacks the gate item %q:\n%s", step, m, b.Text)
			}
		}
		if step == StepReview {
			if !strings.Contains(b.Text, "decision=pass") {
				t.Errorf("the review brief must ask for a structured result:\n%s", b.Text)
			}
			if strings.Contains(b.Text, "gofer stage done") {
				t.Errorf("a review job must not be told to run stage done:\n%s", b.Text)
			}
			continue
		}
		if !strings.Contains(b.Text, "gofer stage done "+id) {
			t.Errorf("%s brief lacks the finish command:\n%s", step, b.Text)
		}
	}
}

// TestBriefVerifyStepMatchesTheGate: the verify brief's workflow block is the run the gate
// counts — a run started with exactly those variables passes the gate.
func TestBriefVerifyStepMatchesTheGate(t *testing.T) {
	w := newVerifyWorld(t)
	b := w.briefText(w.id, i18n.EN)
	if b.Workflow == nil || b.Workflow.Template != builtinVerifyTemplate {
		t.Fatalf("verify brief workflow = %+v", b.Workflow)
	}
	if b.Gate.OK || len(b.Gate.Missing) == 0 {
		t.Fatalf("the flow has no run yet, gate = %+v", b.Gate)
	}
	for _, m := range b.Gate.Missing {
		if !strings.Contains(b.Text, m) {
			t.Errorf("the verify brief lacks the gate item %q:\n%s", m, b.Text)
		}
	}
	if !strings.Contains(b.Text, "gofer stage done "+w.id) {
		t.Errorf("the verify brief lacks the finish command:\n%s", b.Text)
	}
	if got, want := b.Workflow.Vars["cmd"], testVerifyCmd; got != want {
		t.Fatalf("cmd = %q, want the project's check command %q", got, want)
	}
	if b.Workflow.Vars["project"] != "p" || b.Workflow.Vars["commit"] == "" || b.Workflow.Vars["repo"] != "" {
		t.Fatalf("vars = %+v", b.Workflow.Vars)
	}
	if !strings.Contains(b.Text, b.Workflow.Template) || !strings.Contains(b.Text, testVerifyCmd) {
		t.Fatalf("the text must carry the run it asks for:\n%s", b.Text)
	}
	// A run with those variables is the one the gate counts.
	w.tick()
	w.runCmd("wf-brief", b.Workflow.Template, jobstore.WorkflowDone, b.Workflow.Vars["commit"], b.Workflow.Vars["cmd"])
	if g := w.gate(w.id); !g.OK {
		t.Fatalf("the run the brief asked for does not pass the gate: %+v", g)
	}
	// No workflow block outside the verify step.
	f := newFix(t)
	id := f.item(TemplateFeature)
	if got := f.briefText(id, i18n.EN); got.Workflow != nil {
		t.Fatalf("the design step suggests a workflow run: %+v", got.Workflow)
	}
}

// TestBriefCarriesTheBackReasonAndAnnotations: a brief taken after a review sent the flow back
// carries that reason and the round's annotation count.
func TestBriefCarriesTheBackReasonAndAnnotations(t *testing.T) {
	f := newFix(t)
	id, _ := f.inReview()
	f.annotate(id, 1, jobstore.AnnKindComment, "design", "tighten this")
	if _, err := f.svc.Back(id, "the design is thin", "human:a"); err != nil {
		t.Fatal(err)
	}
	b := f.briefText(id, i18n.EN)
	if b.Step != StepDesign {
		t.Fatalf("step = %q", b.Step)
	}
	if !strings.Contains(b.Text, "the design is thin") {
		t.Fatalf("the back reason is missing:\n%s", b.Text)
	}
	if !strings.Contains(b.Text, "1 annotation(s)") {
		t.Fatalf("the annotation count is missing:\n%s", b.Text)
	}
	// Back at review the annotations to address are spelled out, the same summary `back` sends.
	f3 := newFix(t)
	id3, _ := f3.inReview()
	f3.annotate(id3, 1, jobstore.AnnKindChange, "the store keeps rows", "a table")
	if got := f3.briefText(id3, i18n.EN); !strings.Contains(got.Text, "The annotations of round 1") || !strings.Contains(got.Text, "a table") {
		t.Fatalf("the review brief lacks the round's annotations:\n%s", got.Text)
	}
	// A flow that never went back has no such section.
	f2 := newFix(t)
	if got := f2.briefText(f2.item(TemplateFeature), i18n.EN); strings.Contains(got.Text, "Why the flow was sent back") {
		t.Fatalf("a fresh flow carries a back section:\n%s", got.Text)
	}
}

// TestBriefChineseCoversTheSameFacts: the catalog has the text in both languages — the Chinese
// brief is not an English fallback.
func TestBriefChineseCoversTheSameFacts(t *testing.T) {
	f := newFix(t)
	id := f.item(TemplateFeature)
	zh := f.briefText(id, i18n.ZhCN)
	for _, want := range []string{"工作项 ", id, "门禁还缺什么", "收尾", "gofer stage done " + id} {
		if !strings.Contains(zh.Text, want) {
			t.Errorf("the zh brief lacks %q:\n%s", want, zh.Text)
		}
	}
	if strings.Contains(zh.Text, "What this step delivers") {
		t.Errorf("the zh brief fell back to English:\n%s", zh.Text)
	}
}

// TestBriefRefusesAnotherStepAndAFinishedFlow: a task book is only made for the step the flow
// stands on, and never for a flow that ended.
func TestBriefRefusesAnotherStepAndAFinishedFlow(t *testing.T) {
	f := newFix(t)
	id := f.item(TemplateFeature)
	if _, err := f.svc.Brief(id, StepDoing, i18n.EN); !errors.Is(err, ErrNotCurrentStep) {
		t.Fatalf("another step err = %v, want ErrNotCurrentStep", err)
	}
	// The current step named explicitly is fine.
	if _, err := f.svc.Brief(id, StepDesign, i18n.EN); err != nil {
		t.Fatalf("the current step: %v", err)
	}
	if _, err := f.svc.Drop(id, "", "human:a"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Brief(id, "", i18n.EN); !errors.Is(err, jobstore.ErrStageClosed) {
		t.Fatalf("a finished flow err = %v, want ErrStageClosed", err)
	}
}
