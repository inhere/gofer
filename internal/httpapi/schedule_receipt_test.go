package httpapi

import (
	"net/http"
	"testing"

	"github.com/inhere/gofer/internal/job"
)

// missing_receipt_alert: a new schedule defaults to 3, an explicit value (0 = off) is kept,
// a negative one is a 400, and PATCH edits it.
func TestScheduleMissingReceiptAlertField(t *testing.T) {
	t.Parallel()
	s := newTestServer(t, testToken, false)
	def := createHealthSchedule(t, s, healthScheduleReq("receipt-default", []string{"go", "version"}))
	if def.MissingReceiptAlert != 3 || def.MissingReceipts != 0 || def.ReceiptAlertAt != 0 {
		t.Fatalf("defaults = %+v", def)
	}
	off := 0
	req := healthScheduleReq("receipt-off", []string{"go", "version"})
	req.MissingReceiptAlert = &off
	if got := createHealthSchedule(t, s, req); got.MissingReceiptAlert != 0 {
		t.Fatalf("explicit 0 = %d", got.MissingReceiptAlert)
	}
	neg := -1
	bad := healthScheduleReq("receipt-bad", []string{"go", "version"})
	bad.MissingReceiptAlert = &neg
	resp := do(t, s, http.MethodPost, "/v1/schedules", testToken, bad)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("negative status=%d, want 400", resp.StatusCode)
	}
	resp.Body.Close()

	resp = do(t, s, http.MethodPatch, "/v1/schedules/"+def.ID, testToken, map[string]any{"missing_receipt_alert": 5})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("patch status=%d", resp.StatusCode)
	}
	var v scheduleView
	decode(t, resp, &v)
	if v.MissingReceiptAlert != 5 {
		t.Fatalf("patched = %d, want 5", v.MissingReceiptAlert)
	}
	resp = do(t, s, http.MethodPatch, "/v1/schedules/"+def.ID, testToken, map[string]any{"missing_receipt_alert": -2})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("patch negative status=%d, want 400", resp.StatusCode)
	}
	resp.Body.Close()
}

// A scheduled run that reported skip is not announced to the session that sent it.
func TestJobNotifyTargetSkipsQuietRuns(t *testing.T) {
	t.Parallel()
	r := job.JobResult{Notify: true, SourceSessionID: "sess-1", ScheduleID: "sch-1", ResultDecision: job.ResultSkip}
	if got := jobNotifyTarget(r); got != "" {
		t.Fatalf("skipped schedule run notify target = %q, want none", got)
	}
	r.ResultDecision = job.ResultPass
	if got := jobNotifyTarget(r); got != "sess-1" {
		t.Fatalf("passing run notify target = %q, want sess-1", got)
	}
}
