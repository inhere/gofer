package stage

import (
	"errors"
	"sync"
	"testing"

	"github.com/inhere/gofer/internal/jobstore"
)

func fpOf(t *testing.T, f *fix, id string) string {
	t.Helper()
	v, err := f.svc.Status(id)
	if err != nil {
		t.Fatal(err)
	}
	if v.Fingerprint == "" {
		t.Fatal("the view has no fingerprint")
	}
	return v.Fingerprint
}

func isStale(err error) bool {
	var se *StaleError
	return errors.As(err, &se)
}

// A matching fingerprint executes like no fingerprint; every action kind.
func TestFingerprintMatchExecutes(t *testing.T) {
	f := newFix(t)
	id := f.item(TemplateSmall) // doing
	res, err := f.svc.DoneIf(id, "", "human:a", fpOf(t, f, id))
	if err != nil || !res.Advanced || res.Stage.Step != StepVerify {
		t.Fatalf("DoneIf = %+v %v", res, err)
	}
	if _, err := f.svc.BackIf(id, "again", "human:a", fpOf(t, f, id)); err != nil {
		t.Fatalf("BackIf: %v", err)
	}
	v, err := f.svc.DropIf(id, "", "human:a", fpOf(t, f, id))
	if err != nil || v.Status != jobstore.StageDropped {
		t.Fatalf("DropIf = %+v %v", v, err)
	}
}

// A stale fingerprint is refused for every action and the flow stays exactly as it was.
func TestFingerprintStaleRefusedStateUnchanged(t *testing.T) {
	f := newFix(t)
	id := f.item(TemplateSmall)
	old := fpOf(t, f, id)
	if _, err := f.svc.Blocked(id, "waiting", "human:a"); err != nil { // moves the revision
		t.Fatal(err)
	}
	cur := fpOf(t, f, id)
	if cur == old {
		t.Fatal("a status change did not change the fingerprint")
	}
	before, _, _ := f.store.GetWorkStage(id)

	if _, err := f.svc.DoneIf(id, "", "human:a", old); !isStale(err) {
		t.Fatalf("DoneIf = %v, want stale", err)
	}
	if _, err := f.svc.ApproveIf(id, "human:a", old); !isStale(err) {
		t.Fatalf("ApproveIf = %v, want stale", err)
	}
	if _, err := f.svc.BackIf(id, "x", "human:a", old); !isStale(err) {
		t.Fatalf("BackIf = %v, want stale", err)
	}
	if _, err := f.svc.DropIf(id, "", "human:a", old); !isStale(err) {
		t.Fatalf("DropIf = %v, want stale", err)
	}
	var se *StaleError
	_, err := f.svc.DoneIf(id, "", "human:a", old)
	if !errors.As(err, &se) || se.Fingerprint != cur || se.Status != jobstore.StageBlocked {
		t.Fatalf("the refusal does not describe the flow now: %+v", se)
	}
	after, _, _ := f.store.GetWorkStage(id)
	if after.Rev != before.Rev || after.Step != before.Step || after.Status != before.Status || after.ApprovedStep != before.ApprovedStep {
		t.Fatalf("the flow changed under refused actions: %+v -> %+v", before, after)
	}
}

// Without a fingerprint an action executes as before (the CLI path).
func TestFingerprintAbsentExecutes(t *testing.T) {
	f := newFix(t)
	id := f.item(TemplateSmall)
	if _, err := f.svc.Blocked(id, "waiting", "human:a"); err != nil {
		t.Fatal(err)
	}
	if res, err := f.svc.DoneIf(id, "", "human:a", ""); err != nil || !res.Advanced {
		t.Fatalf("DoneIf without expect = %+v %v", res, err)
	}
}

// Two approvals made from the same view: one takes effect, the other is refused as stale.
func TestFingerprintConcurrentApproveOnlyOneWins(t *testing.T) {
	f := newFix(t)
	id := f.item(TemplateSmall)
	fp := fpOf(t, f, id)
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = f.svc.ApproveIf(id, "human:a", fp)
		}()
	}
	wg.Wait()
	ok, stale := 0, 0
	for _, err := range errs {
		switch {
		case err == nil:
			ok++
		case isStale(err):
			stale++
		default:
			t.Fatalf("unexpected error: %v", err)
		}
	}
	if ok != 1 || stale != 1 {
		t.Fatalf("approve results ok=%d stale=%d (%v), want one each", ok, stale, errs)
	}
	ws, _, _ := f.store.GetWorkStage(id)
	if ws.StepName() != StepVerify {
		t.Fatalf("flow at %s, want advanced exactly once to verify", ws.StepName())
	}
}

// The waiting fact (and so the card) carries the fingerprint the actions are checked against.
func TestWaitingFactCarriesTheFingerprint(t *testing.T) {
	f := newFix(t)
	id := f.item(TemplateFeature)
	f.stageAt(id, StepReview)
	facts, err := f.svc.Waiting(nil)
	if err != nil || len(facts) != 1 {
		t.Fatalf("facts = %+v %v", facts, err)
	}
	if facts[0].Fingerprint == "" || facts[0].Fingerprint != fpOf(t, f, id) {
		t.Fatalf("fact fingerprint %q, flow %q", facts[0].Fingerprint, fpOf(t, f, id))
	}
	if _, err := f.svc.ApproveIf(id, "human:a", facts[0].Fingerprint); err != nil {
		t.Fatalf("approve with the card's fingerprint: %v", err)
	}
}

// Finishing an orphan flow from a card that went stale is refused like the other card actions,
// and the flow stays where it is.
func TestFinishIfRefusesAStaleFingerprint(t *testing.T) {
	f := newFix(t)
	id, _ := f.inReview()
	ws, _, _ := f.store.GetWorkStage(id)
	old := Fingerprint(ws)
	if _, err := f.svc.Back(id, "again", "human:a"); err != nil {
		t.Fatal(err)
	}
	f.svc.Drain()
	var stale *StaleError
	if _, err := f.svc.FinishIf(id, "", "human:a", old); !errors.As(err, &stale) {
		t.Fatalf("FinishIf(stale) = %v, want StaleError", err)
	}
	if cur, _, _ := f.store.GetWorkStage(id); cur.Status == jobstore.StageDone {
		t.Fatal("a stale finish must not end the flow")
	}
	cur, _, _ := f.store.GetWorkStage(id)
	if _, err := f.svc.FinishIf(id, "", "human:a", Fingerprint(cur)); err != nil {
		t.Fatalf("FinishIf(current) = %v", err)
	}
	if cur, _, _ := f.store.GetWorkStage(id); cur.Status != jobstore.StageDone {
		t.Fatalf("status = %s, want done", cur.Status)
	}
}
