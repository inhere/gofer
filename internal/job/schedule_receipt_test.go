package job

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/store"
)

// receiptSchedule stores an agent-job ("fake" agent) schedule with the missing-receipt
// threshold set.
func receiptSchedule(t *testing.T, s *Service, id string, alert int) jobstore.ScheduleRecord {
	t.Helper()
	raw, err := json.Marshal(JobRequest{ProjectKey: "self", Agent: "fake", Prompt: "patrol", Runner: "local", Cwd: ".", TimeoutSec: 60, Language: "en"})
	if err != nil {
		t.Fatal(err)
	}
	rec := jobstore.ScheduleRecord{
		ID: id, Name: id, ScheduleType: "cron", CronExpr: "* * * * *", RequestJSON: string(raw),
		Enabled: 1, NextRunAt: 100, ProjectKey: "self", Overlap: jobstore.ScheduleOverlapAllow,
		Context: jobstore.ScheduleContextOn, MissingReceiptAlert: alert, CreatedAt: 1, UpdatedAt: 1,
	}
	if err := s.meta.InsertSchedule(rec); err != nil {
		t.Fatal(err)
	}
	return rec
}

// reportSkipAndFold reports skip for a finished run and folds it into the schedule the way
// the job's end does (the fake agent cannot call the tool while it runs).
func reportSkipAndFold(t *testing.T, s *Service, final JobResult, reason string) JobResult {
	t.Helper()
	got, err := s.SubmitSelfResult(final.ID, SelfResultInput{Decision: ResultSkip, Reason: reason}, final.ID)
	if err != nil {
		t.Fatalf("SubmitSelfResult skip: %v", err)
	}
	s.scheduleReceiptOutcome(got, false)
	return got
}

// TestScheduleSkipRunsAreQuiet: two skip rounds in a row leave a history line each with the
// agent's own reason, raise no card and no missing-receipt event, and the skipped runs are
// recognised as not worth a notification.
func TestScheduleSkipRunsAreQuiet(t *testing.T) {
	s, _ := newTemplateService(t)
	rec := receiptSchedule(t, s, "sch-skip", 3)
	for i, reason := range []string{"checked up to commit aaa", "checked up to commit bbb"} {
		got := reportSkipAndFold(t, s, fireTimerAndWait(t, s, rec), reason)
		if got.ResultDecision != ResultSkip || !IsSkippedScheduleRun(got) {
			t.Fatalf("round %d: decision = %q skipped=%v, want a skipped schedule run", i, got.ResultDecision, IsSkippedScheduleRun(got))
		}
	}
	evs, err := s.meta.ListJobEvents(ScheduleEventScope(rec.ID), 0)
	if err != nil {
		t.Fatal(err)
	}
	var skips []string
	for _, ev := range evs {
		if ev.Type == EventScheduleReceiptMissing {
			t.Fatalf("a skipping patrol must not raise the missing-receipt event: %s", ev.Detail)
		}
		if ev.Type == EventScheduleRunSkipped {
			var d map[string]any
			_ = json.Unmarshal([]byte(ev.Detail), &d)
			if d["reason"] != ScheduleSkipReceipt {
				t.Fatalf("skip event reason = %v", d["reason"])
			}
			skips = append(skips, d["receipt_reason"].(string))
		}
	}
	if len(skips) != 2 || skips[0] != "checked up to commit aaa" || skips[1] != "checked up to commit bbb" {
		t.Fatalf("history skip reasons = %v, want both rounds with their reasons", skips)
	}
	if row := getSchedule(t, s, rec.ID); row.ReceiptAlertAt != 0 || row.MissingReceipts != 0 {
		t.Fatalf("row after two skips = streak %d alert_at %d, want none", row.MissingReceipts, row.ReceiptAlertAt)
	}
}

// TestScheduleMissingReceiptRaisesOneCard: three timer runs that never reported anything
// raise the card once and reset the count; a later run that reports anything clears it.
func TestScheduleMissingReceiptRaisesOneCard(t *testing.T) {
	s, _ := newTemplateService(t)
	rec := receiptSchedule(t, s, "sch-miss", 3)
	for i := 0; i < 2; i++ {
		fireTimerAndWait(t, s, rec)
	}
	if row := getSchedule(t, s, rec.ID); row.MissingReceipts != 2 || row.ReceiptAlertAt != 0 {
		t.Fatalf("after 2 runs: streak %d alert_at %d, want 2 / none", row.MissingReceipts, row.ReceiptAlertAt)
	}
	fireTimerAndWait(t, s, rec)
	row := getSchedule(t, s, rec.ID)
	if row.ReceiptAlertAt == 0 || row.MissingReceipts != 0 {
		t.Fatalf("after 3 runs: streak %d alert_at %d, want the card raised and the count reset", row.MissingReceipts, row.ReceiptAlertAt)
	}
	if n := countType(scheduleEventTypes(t, s, rec.ID), EventScheduleReceiptMissing); n != 1 {
		t.Fatalf("missing-receipt events = %d, want exactly 1", n)
	}
	// Any report clears the card.
	reportSkipAndFold(t, s, fireTimerAndWait(t, s, rec), "nothing new")
	if row := getSchedule(t, s, rec.ID); row.ReceiptAlertAt != 0 {
		t.Fatalf("alert_at = %d after a run that reported, want the card cleared", row.ReceiptAlertAt)
	}
}

// TestScheduleMissingReceiptIgnoresReportText (HR-05): a run whose reply says "nothing new"
// but that never called submit_result still counts as a run without a receipt.
func TestScheduleMissingReceiptIgnoresReportText(t *testing.T) {
	s, _ := newTemplateService(t)
	rec := receiptSchedule(t, s, "sch-text", 3)
	for i := 0; i < 3; i++ {
		final := fireTimerAndWait(t, s, rec)
		// The reply says "nothing new" in so many words; only the report tool counts.
		if err := os.WriteFile(filepath.Join(final.ResultDir, store.TurnsFile), []byte(`{"role":"assistant","text":"无新内容 / nothing new, skipping this round"}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if final.ResultDecision != "" {
			t.Fatalf("run %d has decision %q, want none", i, final.ResultDecision)
		}
	}
	if row := getSchedule(t, s, rec.ID); row.ReceiptAlertAt == 0 {
		t.Fatal("three runs without submit_result must raise the card whatever their reply says")
	}
}

// TestScheduleMissingReceiptOffAndExec: threshold 0 never alerts, and an exec job (which
// cannot report) never counts.
func TestScheduleMissingReceiptOffAndExec(t *testing.T) {
	s, _ := newTemplateService(t)
	off := receiptSchedule(t, s, "sch-off", 0)
	for i := 0; i < 4; i++ {
		fireTimerAndWait(t, s, off)
	}
	if row := getSchedule(t, s, off.ID); row.ReceiptAlertAt != 0 || row.MissingReceipts != 0 {
		t.Fatalf("alert off: streak %d alert_at %d", row.MissingReceipts, row.ReceiptAlertAt)
	}
	es := newTestService(t, t.TempDir())
	ex := healthSchedule(t, es, "sch-exec", []string{"go", "version"}, func(r *jobstore.ScheduleRecord) { r.MissingReceiptAlert = 1 })
	fireTimerAndWait(t, es, ex)
	if row := getSchedule(t, es, ex.ID); row.ReceiptAlertAt != 0 || row.MissingReceipts != 0 {
		t.Fatalf("exec job counted as missing: streak %d alert_at %d", row.MissingReceipts, row.ReceiptAlertAt)
	}
}

// TestSubmitSelfResultSkip: HR-04 (skip without a reason is refused) and a skip from a job
// no schedule started is recorded as pass with a note on the job.
func TestSubmitSelfResultSkip(t *testing.T) {
	s, _ := newTemplateService(t)
	rec := receiptSchedule(t, s, "sch-hr04", 3)
	final := fireTimerAndWait(t, s, rec)
	for _, reason := range []string{"", "   "} {
		if _, err := s.SubmitSelfResult(final.ID, SelfResultInput{Decision: ResultSkip, Reason: reason}, final.ID); !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("skip with reason %q: err = %v, want ErrInvalidRequest", reason, err)
		}
	}
	if row, _, _ := s.meta.GetJob(final.ID); row.ResultDecision != "" {
		t.Fatalf("a refused skip left decision %q", row.ResultDecision)
	}

	plain := submitAndWait(t, s, JobRequest{ProjectKey: "self", Agent: "fake", Prompt: "x", Runner: "local", Cwd: ".", TimeoutSec: 30})
	got, err := s.SubmitSelfResult(plain.ID, SelfResultInput{Decision: ResultSkip, Reason: "nothing new"}, plain.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.ResultDecision != ResultPass {
		t.Fatalf("skip of a non-schedule job = %q, want pass", got.ResultDecision)
	}
	evs, _ := s.meta.ListJobEvents(plain.ID, 0)
	noted := false
	for _, ev := range evs {
		if ev.Type == EventJobResultReported && strings.Contains(ev.Detail, "recorded as pass") {
			noted = true
		}
	}
	if !noted {
		t.Fatal("the job carries no note that its skip was recorded as pass")
	}
}

// TestSchedulePrevReceiptEnv: the next run is told the previous run's receipt on one line.
func TestSchedulePrevReceiptEnv(t *testing.T) {
	s, _ := newTemplateService(t)
	rec := receiptSchedule(t, s, "sch-prev", 3)
	first := fireTimerAndWait(t, s, rec)
	if req := templateRequest(t, first); req.Env[EnvSchedulePrevReceipt] != "" {
		t.Fatalf("first run PREV_RECEIPT = %q, want empty", req.Env[EnvSchedulePrevReceipt])
	}
	reportSkipAndFold(t, s, first, "checked up to\ncommit abc")
	second := fireTimerAndWait(t, s, rec)
	if got := templateRequest(t, second).Env[EnvSchedulePrevReceipt]; got != "skip: checked up to commit abc" {
		t.Fatalf("PREV_RECEIPT = %q, want one line %q", got, "skip: checked up to commit abc")
	}
}
