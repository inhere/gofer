package jobstore

import (
	"errors"
	"path/filepath"
	"testing"
)

// The card fingerprints are opaque marks of the fields an action depends on plus the row's
// update stamp; each must change when the row does and stay put when a no-op write touches
// nothing the card is about.
func TestCardFingerprintsFollowTheirRows(t *testing.T) {
	s := openFingerprintStore(t)

	// A decision: answering it and acking it both move the mark.
	d := &PlanDecision{ID: "dec-1", Title: "p", Question: "q?", AskedAt: s.UnixNow()}
	if err := s.InsertDecision(d); err != nil {
		t.Fatal(err)
	}
	cur, _, _ := s.GetDecision("dec-1")
	open := DecisionFingerprint(cur)
	if ok, err := s.AckDecision("dec-1", "alice"); err != nil || !ok {
		t.Fatalf("ack: ok=%v err=%v", ok, err)
	}
	acked, _, _ := s.GetDecision("dec-1")
	if DecisionFingerprint(acked) == open {
		t.Fatal("acking a decision did not change its fingerprint")
	}
	if ok, err := s.AnswerDecision("dec-1", "A", "alice"); err != nil || !ok {
		t.Fatalf("answer: ok=%v err=%v", ok, err)
	}
	answered, _, _ := s.GetDecision("dec-1")
	if DecisionFingerprint(answered) == DecisionFingerprint(acked) {
		t.Fatal("answering a decision did not change its fingerprint")
	}

	// A schedule: enabling it changes the mark.
	rec := ScheduleRecord{ID: "sch-1", Name: "n", ScheduleType: "cron", CronExpr: "0 3 * * *",
		Enabled: 0, PausedReason: SchedulePausedFailures}
	if err := s.InsertSchedule(rec); err != nil {
		t.Fatal(err)
	}
	before, _, _ := s.GetSchedule("sch-1")
	if err := s.SetScheduleEnabled("sch-1", 1); err != nil {
		t.Fatal(err)
	}
	after, _, _ := s.GetSchedule("sch-1")
	if ScheduleFingerprint(before) == ScheduleFingerprint(after) {
		t.Fatal("enabling a schedule did not change its fingerprint")
	}
}

// The conditional writes refuse a stale mark and leave the row alone; an empty mark is never a
// condition, so the CLI's plain call keeps working.
func TestConditionalCardWritesRefuseAStaleMark(t *testing.T) {
	s := openFingerprintStore(t)

	// Decision: answer only while the row still matches.
	d := &PlanDecision{ID: "dec-2", Title: "p", Question: "q?", AskedAt: s.UnixNow()}
	if err := s.InsertDecision(d); err != nil {
		t.Fatal(err)
	}
	cur, _, _ := s.GetDecision("dec-2")
	fp := DecisionFingerprint(cur)
	// A newer read moved the mark (acked elsewhere).
	if ok, err := s.AckDecision("dec-2", "bob"); err != nil || !ok {
		t.Fatalf("ack: ok=%v err=%v", ok, err)
	}
	if _, err := s.AnswerDecisionIf("dec-2", "A", "alice", fp); !errors.Is(err, ErrStaleCard) {
		t.Fatalf("stale answer = %v, want ErrStaleCard", err)
	}
	if got, _, _ := s.GetDecision("dec-2"); got.State != DecisionOpen {
		t.Fatalf("a refused answer wrote: %+v", got)
	}
	// The mark as it is now answers it; an empty mark is no condition.
	nowFp := DecisionFingerprint(mustDecision(t, s, "dec-2"))
	if ok, err := s.AnswerDecisionIf("dec-2", "A", "alice", nowFp); err != nil || !ok {
		t.Fatalf("current answer: ok=%v err=%v", ok, err)
	}

	// Ack with a stale mark.
	d2 := &PlanDecision{ID: "dec-3", Title: "p", Question: "q?", AskedAt: s.UnixNow()}
	if err := s.InsertDecision(d2); err != nil {
		t.Fatal(err)
	}
	// Schedule: enable only while the row still matches.
	rec := ScheduleRecord{ID: "sch-2", Name: "n", ScheduleType: "cron", CronExpr: "0 3 * * *",
		Enabled: 0, PausedReason: SchedulePausedFailures}
	if err := s.InsertSchedule(rec); err != nil {
		t.Fatal(err)
	}
	cur2, _, _ := s.GetSchedule("sch-2")
	stale := ScheduleFingerprint(cur2)
	if err := s.SetScheduleEnabled("sch-2", 0); err != nil { // a write moved updated_at
		t.Fatal(err)
	}
	if err := s.SetScheduleEnabledIf("sch-2", 1, stale); !errors.Is(err, ErrStaleCard) {
		t.Fatalf("stale enable = %v, want ErrStaleCard", err)
	}
	if got, _, _ := s.GetSchedule("sch-2"); got.Enabled != 0 {
		t.Fatalf("a refused enable wrote: %+v", got)
	}
	nowRec, _, _ := s.GetSchedule("sch-2")
	if err := s.SetScheduleEnabledIf("sch-2", 1, ScheduleFingerprint(nowRec)); err != nil {
		t.Fatalf("current enable = %v", err)
	}
	// An empty mark keeps the old unconditional write.
	if err := s.SetScheduleEnabledIf("sch-2", 0, ""); err != nil {
		t.Fatalf("empty mark = %v", err)
	}
}

func openFingerprintStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "fingerprints.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func mustDecision(t *testing.T, s *Store, id string) PlanDecision {
	t.Helper()
	d, ok, err := s.GetDecision(id)
	if err != nil || !ok {
		t.Fatalf("get decision %q: ok=%v err=%v", id, ok, err)
	}
	return d
}
