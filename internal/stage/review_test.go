package stage

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/jobstore"
)

const designDoc = "docs/design/x.md"

// inReview starts a feature flow whose design doc is committed and linked, and moves it to
// the review step through `done` (which records review round 1). It returns the item id and
// the doc's commit.
func (f *fix) inReview() (id, commit string) {
	f.t.Helper()
	id = f.item(TemplateFeature)
	commit = f.commit(designDoc, "# gofer-1 design\n\n## 2.1 Storage\nthe store keeps rows\n")
	f.link(id, jobstore.WorkLinkDoc, designDoc, jobstore.WorkDocRoleDesign)
	f.tick()
	res, err := f.svc.Done(id, "human:a")
	if err != nil || !res.Advanced || res.Stage.Step != StepReview {
		f.t.Fatalf("done at design = %+v %v", res, err)
	}
	return id, commit
}

func (f *fix) annotate(id string, round int, kind, quote, body string) jobstore.DocAnnotation {
	f.t.Helper()
	a, err := f.store.CreateDocAnnotation(jobstore.DocAnnotation{
		Project: "p", Path: designDoc, Quote: quote, Kind: kind, Body: body, Replacement: body,
		Author: "human:a", WorkItemID: id, ReviewRound: round,
	})
	if err != nil {
		f.t.Fatal(err)
	}
	return a
}

func TestEnteringReviewRecordsARoundWithTheDocCommit(t *testing.T) {
	f := newFix(t)
	id, commit := f.inReview()
	rounds, err := f.svc.ReviewRounds(id)
	if err != nil || len(rounds) != 1 || rounds[0].Round != 1 || rounds[0].Docs[designDoc] != commit {
		t.Fatalf("rounds = %+v %v, want one round with %s at %s", rounds, err, designDoc, commit)
	}
	// Back to design and forward again is a second round at the new commit.
	f.tick()
	if _, err := f.svc.Back(id, "needs work", "human:a"); err != nil {
		t.Fatal(err)
	}
	next := f.commit(designDoc, "# gofer-1 design\n\nrewritten\n")
	f.tick()
	if res, err := f.svc.Done(id, "human:a"); err != nil || !res.Advanced {
		t.Fatalf("done = %+v %v", res, err)
	}
	rounds, _ = f.svc.ReviewRounds(id)
	if len(rounds) != 2 || rounds[1].Round != 2 || rounds[1].Docs[designDoc] != next {
		t.Fatalf("rounds after the second entry = %+v", rounds)
	}
}

func TestBackFromReviewCarriesTheOpenAnnotationsAndSendsThemToTheSession(t *testing.T) {
	f := newFix(t)
	k := &sink{}
	f.withDelivery(k)
	id, _ := f.inReview()
	f.attach(id, "s-1")
	f.annotate(id, 1, jobstore.AnnKindChange, "the store keeps rows", "a table")
	done := f.annotate(id, 1, jobstore.AnnKindQuestion, "design", "already answered")
	if _, err := f.store.SetDocAnnotationState(done.ID, jobstore.AnnResolved, "human:a"); err != nil {
		t.Fatal(err)
	}
	f.annotate(id, 0, jobstore.AnnKindComment, "design", "belongs to no round")

	v, err := f.svc.Back(id, "see the notes", "human:a")
	if err != nil || v.Step != StepDesign {
		t.Fatalf("back = %+v %v", v, err)
	}
	if !f.journalHas(id, jobstore.WorkJournalStage, "see the notes") ||
		!f.journalHas(id, jobstore.WorkJournalStage, "round 1, 1 items") {
		t.Fatal("the back journal lacks the typed reason or the round summary")
	}
	if f.journalHas(id, jobstore.WorkJournalStage, "already answered") || f.journalHas(id, jobstore.WorkJournalStage, "belongs to no round") {
		t.Fatal("a resolved annotation or one of no round must not be in the summary")
	}
	if !f.journalHas(id, jobstore.WorkJournalStage, "a table") {
		t.Fatal("the open change's replacement is missing from the journal")
	}
	if k.count() != 1 {
		t.Fatalf("deliveries = %d, want 1 (the annotation feedback)", k.count())
	}
	d := k.got[0]
	if d.SessionID != "s-1" || d.Step != StepDesign || !strings.Contains(d.Text, "[change]") || !strings.Contains(d.Text, "a table") || !strings.Contains(d.Text, `§"2.1 Storage"`) {
		t.Fatalf("delivery = %+v", d)
	}
	rounds, _ := f.svc.ReviewRounds(id)
	if rounds[0].Feedback != jobstore.FeedbackSession {
		t.Fatalf("feedback = %q, want session", rounds[0].Feedback)
	}
}

func TestBackNeedsAReasonUnlessAnnotationsSpeak(t *testing.T) {
	f := newFix(t)
	id, _ := f.inReview()
	if _, err := f.svc.Back(id, "  ", "human:a"); !errors.Is(err, jobstore.ErrWorkInvalid) {
		t.Fatalf("empty reason without annotations err = %v", err)
	}
	f.annotate(id, 1, jobstore.AnnKindComment, "design", "tighten this")
	v, err := f.svc.Back(id, "", "human:a")
	if err != nil || v.Step != StepDesign {
		t.Fatalf("back with annotations only = %+v %v", v, err)
	}
	if !f.journalHas(id, jobstore.WorkJournalStage, "tighten this") {
		t.Fatal("the summary is the reason when none was typed")
	}
}

func TestFeedbackNobodyTookWaitsForAPersonUntilReviewIsEnteredAgain(t *testing.T) {
	f := newFix(t)
	id, _ := f.inReview()
	f.annotate(id, 1, jobstore.AnnKindComment, "design", "tighten this")
	if _, err := f.svc.Back(id, "see notes", "human:a"); err != nil {
		t.Fatal(err)
	}
	if !f.journalHas(id, jobstore.WorkJournalStage, "nobody could take the review annotations") {
		t.Fatal("the journal must say the annotations found nobody")
	}
	waiting, err := f.svc.Waiting(nil)
	if err != nil || len(waiting) != 1 || waiting[0].Kind != WaitFeedback || waiting[0].WorkItemID != id {
		t.Fatalf("waiting = %+v %v", waiting, err)
	}
	f.tick()
	if res, err := f.svc.Done(id, "human:a"); err != nil || !res.Advanced {
		t.Fatalf("done = %+v %v", res, err)
	}
	waiting, _ = f.svc.Waiting(nil)
	for _, w := range waiting {
		if w.Kind == WaitFeedback {
			t.Fatalf("the feedback card must go once review is entered again: %+v", w)
		}
	}
}

func TestFeedbackGoesToTheReviewJobWhenThereIsNoSession(t *testing.T) {
	f := newFix(t)
	var spoke []string
	f.svc = New(Deps{
		Store: f.store, Config: func() *config.Config { return f.cfg }, Sync: true,
		Say: func(jobID, text string) error { spoke = append(spoke, jobID+"|"+text); return nil },
		Now: func() time.Time { return time.Unix(f.clock.Load(), 0) },
	})
	id, _ := f.inReview()
	f.reviewJob("job-r1", "")
	f.link(id, jobstore.WorkLinkJob, "job-r1", jobstore.WorkJobRoleReview)
	f.annotate(id, 1, jobstore.AnnKindComment, "design", "tighten this")
	if _, err := f.svc.Back(id, "see notes", "human:a"); err != nil {
		t.Fatal(err)
	}
	if len(spoke) != 1 || !strings.HasPrefix(spoke[0], "job-r1|") || !strings.Contains(spoke[0], "tighten this") {
		t.Fatalf("job was spoken to: %v", spoke)
	}
	rounds, _ := f.svc.ReviewRounds(id)
	if rounds[0].Feedback != jobstore.FeedbackJob {
		t.Fatalf("feedback = %q, want job", rounds[0].Feedback)
	}
	if w, _ := f.svc.Waiting(nil); len(w) != 0 {
		t.Fatalf("a delivered feedback must not raise a card: %+v", w)
	}
}

func TestStatusCountsTheRoundsAnnotations(t *testing.T) {
	f := newFix(t)
	id, _ := f.inReview()
	if v, _ := f.svc.Status(id); v.Annotations != nil {
		t.Fatalf("no annotations yet, got %+v", v.Annotations)
	}
	a := f.annotate(id, 1, jobstore.AnnKindComment, "design", "one")
	f.annotate(id, 1, jobstore.AnnKindComment, "design", "two")
	if _, err := f.store.SetDocAnnotationState(a.ID, jobstore.AnnResolved, "human:a"); err != nil {
		t.Fatal(err)
	}
	v, err := f.svc.Status(id)
	if err != nil || v.Annotations == nil || v.Annotations.Round != 1 || v.Annotations.Total != 2 || v.Annotations.Open != 1 {
		t.Fatalf("status annotations = %+v %v", v.Annotations, err)
	}
}
