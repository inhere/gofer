package jobstore

import "testing"

func receiptStore(t *testing.T, alert int, typ string) *Store {
	t.Helper()
	s := openTest(t)
	if err := s.InsertSchedule(ScheduleRecord{ID: "s1", Name: "s1", ScheduleType: typ, CronExpr: "* * * * *", RequestJSON: "{}", Enabled: 1, MissingReceiptAlert: alert, CreatedAt: 1, UpdatedAt: 1}); err != nil {
		t.Fatal(err)
	}
	return s
}

// TestNoteScheduleReceipt: N runs without a receipt raise the alert once and reset the
// count; any receipt clears the alert; threshold 0 and once schedules never alert.
func TestNoteScheduleReceipt(t *testing.T) {
	s := receiptStore(t, 3, "cron")
	for i, want := range []bool{false, false, true, false} {
		alerted, _, _, ok, err := s.NoteScheduleReceipt("s1", true, int64(100+i))
		if err != nil || !ok || alerted != want {
			t.Fatalf("missing #%d: alerted=%v ok=%v err=%v, want alerted=%v", i+1, alerted, ok, err, want)
		}
	}
	rec, _, _ := s.GetSchedule("s1")
	if rec.ReceiptAlertAt != 102 || rec.MissingReceipts != 1 {
		t.Fatalf("row = alert_at %d streak %d, want 102 / 1 (the count restarts after the alert)", rec.ReceiptAlertAt, rec.MissingReceipts)
	}
	if _, _, _, _, err := s.NoteScheduleReceipt("s1", false, 200); err != nil {
		t.Fatal(err)
	}
	if rec, _, _ = s.GetSchedule("s1"); rec.ReceiptAlertAt != 0 || rec.MissingReceipts != 0 {
		t.Fatalf("after a receipt: alert_at %d streak %d, want cleared", rec.ReceiptAlertAt, rec.MissingReceipts)
	}

	off := receiptStore(t, 0, "cron")
	for i := 0; i < 5; i++ {
		if alerted, _, _, _, _ := off.NoteScheduleReceipt("s1", true, 1); alerted {
			t.Fatal("threshold 0 alerted")
		}
	}
	once := receiptStore(t, 1, "once")
	if _, _, _, ok, _ := once.NoteScheduleReceipt("s1", true, 1); ok {
		t.Fatal("a once schedule must not use the counters")
	}
}

// TestUpdateScheduleReceiptAlert: nil leaves the threshold, a value replaces it, 0 clears
// the open alert and the streak.
func TestUpdateScheduleReceiptAlert(t *testing.T) {
	s := receiptStore(t, 2, "cron")
	_, _, _, _, _ = s.NoteScheduleReceipt("s1", true, 1)
	_, _, _, _, _ = s.NoteScheduleReceipt("s1", true, 2) // alerts
	rec, _, _ := s.GetSchedule("s1")
	upd := ScheduleUpdate{Name: "s1", ScheduleType: "cron", CronExpr: "* * * * *", RequestJSON: "{}", Overlap: ScheduleOverlapAllow, Enabled: 1}
	if err := s.UpdateSchedule("s1", upd); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.GetSchedule("s1"); got.MissingReceiptAlert != 2 || got.ReceiptAlertAt != rec.ReceiptAlertAt || rec.ReceiptAlertAt == 0 {
		t.Fatalf("nil must leave the alert alone: %+v", got)
	}
	zero := 0
	upd.MissingReceiptAlert = &zero
	if err := s.UpdateSchedule("s1", upd); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.GetSchedule("s1"); got.MissingReceiptAlert != 0 || got.ReceiptAlertAt != 0 || got.MissingReceipts != 0 {
		t.Fatalf("turning the alert off must clear it: %+v", got)
	}
}
