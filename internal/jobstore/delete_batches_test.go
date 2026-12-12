package jobstore

import (
	"testing"
	"time"
)

// holdWriteMu locks writeMu from the test and returns the release func.
func holdWriteMu(t *testing.T, s *Store) func() {
	t.Helper()
	s.writeMu.Lock()
	var released bool
	return func() {
		if !released {
			released = true
			s.writeMu.Unlock()
		}
	}
}

func returnsWithin(d time.Duration, fn func()) bool {
	done := make(chan struct{})
	go func() { fn(); close(done) }()
	select {
	case <-done:
		return true
	case <-time.After(d):
		return false
	}
}

func TestExpireDueDecisionsSkipsWriteLockWhenNothingDue(t *testing.T) {
	s := openTest(t)
	release := holdWriteMu(t, s)
	defer release()
	if !returnsWithin(2*time.Second, func() { _ = s.ExpireDueDecisions() }) {
		t.Fatal("ExpireDueDecisions waited for writeMu although no decision is due")
	}
	if !returnsWithin(2*time.Second, func() { _, _ = s.MarkStaleSessionsOffline(time.Now().Unix()) }) {
		t.Fatal("MarkStaleSessionsOffline waited for writeMu with nothing stale")
	}
	if !returnsWithin(2*time.Second, func() { _ = s.FailStaleWorkSummaries(time.Now().Unix()) }) {
		t.Fatal("FailStaleWorkSummaries waited for writeMu with nothing stale")
	}
	if !returnsWithin(2*time.Second, func() { _, _ = s.PruneTriggerReceipts(time.Now().Unix()) }) {
		t.Fatal("PruneTriggerReceipts waited for writeMu with nothing to prune")
	}
	if !returnsWithin(2*time.Second, func() { _, _ = s.DeleteEndedWorkerEnrollmentsBefore(time.Now().Unix()) }) {
		t.Fatal("DeleteEndedWorkerEnrollmentsBefore waited for writeMu with nothing to prune")
	}
}

func TestExpireDueDecisionsStillExpiresWhenDue(t *testing.T) {
	s := openTest(t)
	now := time.Now().Unix()
	if _, err := s.db.Exec(`INSERT INTO plan_decisions(id, plan_id, title, question, state, asked_at, timeout_sec) VALUES('d1','p1','t','q','OPEN',?,10)`, now-100); err != nil {
		t.Fatal(err)
	}
	if err := s.ExpireDueDecisions(); err != nil {
		t.Fatal(err)
	}
	var state string
	var rel int64
	if err := s.db.QueryRow(`SELECT state, released_at FROM plan_decisions WHERE id='d1'`).Scan(&state, &rel); err != nil {
		t.Fatal(err)
	}
	if state != "EXPIRED" || rel != now-90 {
		t.Fatalf("state=%q released_at=%d, want EXPIRED %d", state, rel, now-90)
	}
}

func TestPruneTriggerReceiptsDeletesAcrossBatches(t *testing.T) {
	old := deleteBatchSize
	deleteBatchSize = 3
	defer func() { deleteBatchSize = old }()
	s := openTest(t)
	for i := 0; i < 8; i++ {
		if _, err := s.db.Exec(`INSERT INTO trigger_receipts(trigger_name, external_event_id, request_id, body_hash, received_at, status, expires_at) VALUES('t', ?, 'r', 'h', 1, 'done', ?)`,
			string(rune('a'+i)), int64(100+i)); err != nil {
			t.Fatal(err)
		}
	}
	n, err := s.PruneTriggerReceipts(105) // expires 100..105 -> 6 rows, 2 batches
	if err != nil || n != 6 {
		t.Fatalf("pruned %d err=%v, want 6", n, err)
	}
	var left int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM trigger_receipts`).Scan(&left)
	if left != 2 {
		t.Fatalf("left %d, want 2", left)
	}
}
