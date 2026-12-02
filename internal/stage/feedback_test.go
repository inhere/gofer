package stage

import (
	"errors"
	"strings"
	"testing"

	"github.com/inhere/gofer/internal/jobstore"
)

// Sending the round's annotations on demand (plan 2026-12-02 batch 25, §0 item 3) is `back`
// without the step change: same summary, same delivery order, same journal lines.

func TestSendFeedbackGoesToTheCurrentSessionAndKeepsTheStep(t *testing.T) {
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
	before, err := f.svc.Status(id)
	if err != nil {
		t.Fatal(err)
	}

	res, err := f.svc.SendFeedback(id, "human:a")
	if err != nil {
		t.Fatalf("send feedback = %v", err)
	}
	if res.SentTo != SentToSession || res.Target != jobstore.SessionLabel("s-1") || res.Count != 1 || res.Round != 1 {
		t.Fatalf("result = %+v, want the one open annotation of round 1 sent to session s-1", res)
	}
	if res.Step != StepReview || res.StepIndex != before.StepIndex {
		t.Fatalf("result step = %s/%d, want review/%d (sending moves nothing)", res.Step, res.StepIndex, before.StepIndex)
	}

	// The delivery is the one `back` makes: the same text, to the step the flow is on.
	if k.count() != 1 {
		t.Fatalf("deliveries = %d, want 1", k.count())
	}
	d := k.got[0]
	if d.SessionID != "s-1" || d.Step != StepReview || !strings.Contains(d.Text, "[change]") || !strings.Contains(d.Text, "a table") {
		t.Fatalf("delivery = %+v", d)
	}
	if strings.Contains(d.Text, "already answered") {
		t.Fatal("a resolved annotation must not be sent")
	}
	if !f.journalHas(id, jobstore.WorkJournalStage, "stage feedback: round 1 unresolved annotations sent to session") {
		t.Fatal("the journal must say the annotations went out")
	}

	// The flow sits where it was, on the same round, and its step never re-entered review.
	after, err := f.svc.Status(id)
	if err != nil {
		t.Fatal(err)
	}
	if after.Step != before.Step || after.StepIndex != before.StepIndex || after.Status != before.Status {
		t.Fatalf("after = %s/%d/%s, want %s/%d/%s", after.Step, after.StepIndex, after.Status,
			before.Step, before.StepIndex, before.Status)
	}
	rounds, err := f.svc.ReviewRounds(id)
	if err != nil || len(rounds) != 1 || rounds[0].Feedback != jobstore.FeedbackSession {
		t.Fatalf("rounds = %+v %v, want one round whose feedback went to the session", rounds, err)
	}
}

func TestSendFeedbackWithoutAnUnresolvedAnnotationIsRefused(t *testing.T) {
	f := newFix(t)
	k := &sink{}
	f.withDelivery(k)
	id, _ := f.inReview()
	f.attach(id, "s-1")
	if _, err := f.svc.SendFeedback(id, "human:a"); !errors.Is(err, ErrNoFeedback) {
		t.Fatalf("no annotations err = %v, want ErrNoFeedback", err)
	}
	// An annotation that is already resolved is not one to send either.
	a := f.annotate(id, 1, jobstore.AnnKindComment, "design", "done")
	if _, err := f.store.SetDocAnnotationState(a.ID, jobstore.AnnResolved, "human:a"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.SendFeedback(id, "human:a"); !errors.Is(err, ErrNoFeedback) {
		t.Fatalf("resolved-only err = %v, want ErrNoFeedback", err)
	}
	if k.count() != 0 {
		t.Fatalf("deliveries = %d, want none", k.count())
	}
	if f.journalHas(id, jobstore.WorkJournalStage, "stage feedback: round") {
		t.Fatal("a refused send must not journal a delivery")
	}
}

// A flow whose `back` found nobody (the feedback card) can have the same annotations pushed
// again once a session is there; the card goes away with the delivery.
func TestSendFeedbackClearsTheWaitingCardItDelivers(t *testing.T) {
	f := newFix(t)
	id, _ := f.inReview()
	f.annotate(id, 1, jobstore.AnnKindComment, "design", "tighten this")
	if _, err := f.svc.Back(id, "see notes", "human:a"); err != nil {
		t.Fatal(err)
	}
	f.svc.Drain() // back delivers the annotations asynchronously: the card exists once that write is done
	if w, _ := f.svc.Waiting(nil); len(w) != 1 || w[0].Kind != WaitFeedback {
		t.Fatalf("waiting = %+v, want the feedback card", w)
	}

	k := &sink{}
	f.withDelivery(k)
	f.attach(id, "s-1")
	res, err := f.svc.SendFeedback(id, "human:a")
	if err != nil || res.SentTo != SentToSession || res.Step != StepDesign {
		t.Fatalf("send feedback = %+v %v", res, err)
	}
	if k.count() != 1 || k.got[0].Step != StepDesign {
		t.Fatalf("deliveries = %+v, want one on the design step", k.got)
	}
	f.svc.Drain()
	if w, _ := f.svc.Waiting(nil); len(w) != 0 {
		t.Fatalf("waiting = %+v, want the card gone once the annotations reached the session", w)
	}
}

// Nothing can take the annotations: the answer says so and the round remembers it, which is
// what raises the 「等我」 card.
func TestSendFeedbackSaysWhenNobodyTookIt(t *testing.T) {
	f := newFix(t)
	id, _ := f.inReview()
	f.annotate(id, 1, jobstore.AnnKindComment, "design", "tighten this")
	res, err := f.svc.SendFeedback(id, "human:a")
	if err != nil || res.SentTo != SentToCard || res.Target != "" || res.Count != 1 {
		t.Fatalf("result = %+v %v, want the card", res, err)
	}
	if !f.journalHas(id, jobstore.WorkJournalStage, "nobody could take the review annotations") {
		t.Fatal("the journal must say nobody took them")
	}
}
