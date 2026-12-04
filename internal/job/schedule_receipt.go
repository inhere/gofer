package job

import (
	"strings"

	"github.com/inhere/gofer/internal/jobstore"
)

// Receipts of scheduled runs (design 2026-12-04 R3): a patrol run says through
// gofer_submit_result whether it has something to tell a person. skip = nothing new:
// no end notification, no 「等我」, one line in the schedule's history. A run that reports
// nothing at all counts toward the 「巡检没有回执」 card. gofer never reads the report text
// to guess either one (HR-05): only the job's own submit_result counts.

const (
	// ScheduleSkipReceipt is the `reason` of a schedule.run_skipped written because the run
	// itself reported skip; the agent's own reason rides along as receipt_reason.
	ScheduleSkipReceipt = "receipt_skip"
	// EventScheduleReceiptMissing is recorded on the SCHEDULE's own scope when
	// missing_receipt_alert consecutive runs reported nothing: {schedule_id, runs,
	// last_job_id}. It is the history line behind the 「巡检没有回执」 card; it is not in the
	// default notification set.
	EventScheduleReceiptMissing = "schedule.receipt_missing"
	// receiptLineMax bounds GOFER_PREV_RECEIPT.
	receiptLineMax = 500
)

// IsSkippedScheduleRun reports whether r is a schedule-started job whose own report said
// skip: its end is not news for anyone.
func IsSkippedScheduleRun(r JobResult) bool {
	return r.ScheduleID != "" && r.ResultDecision == ResultSkip
}

// demoteSkip turns a skip reported by a job no schedule started into a pass and returns the
// line to record on the job; "" when nothing changed.
func (s *Service) demoteSkip(id string, in *SelfResultInput) string {
	if in.Decision != ResultSkip {
		return ""
	}
	if snap, ok := s.Get(id); ok && snap.ScheduleID != "" {
		return ""
	}
	in.Decision = ResultPass
	return "skip only applies to a scheduled run; recorded as pass"
}

// resultReportedDetail is the detail of job.result_reported.
func resultReportedDetail(in SelfResultInput, operator, note string) map[string]any {
	d := map[string]any{"decision": in.Decision, "reason": in.Reason, "operator": operator}
	if note != "" {
		d["note"] = note
	}
	return d
}

// prevReceiptLine is the previous run's submit_result on one line ("" when it reported none).
func prevReceiptLine(decision, reason string) string {
	if decision == "" {
		return ""
	}
	line := decision
	if r := strings.Join(strings.Fields(reason), " "); r != "" {
		line += ": " + r
	}
	return clipRunes(line, receiptLineMax)
}

func clipRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max])
}

// scheduleReceiptOutcome folds one finished schedule run into the history and the
// missing-receipt streak. Only a job that ended done counts (a failed run has its own
// failure streak; a delivery parked for review is judged when it ends). Only timer runs
// feed the streak; a skip is written to the history whoever started the run. Exec jobs
// never report, so they never count as missing. Best-effort: a write here never affects a job.
func (s *Service) scheduleReceiptOutcome(snap JobResult, resumePending bool) {
	if snap.ScheduleID == "" || resumePending || snap.Status != StatusDone || s.meta == nil {
		return
	}
	rec, found, err := s.meta.GetSchedule(snap.ScheduleID)
	if err != nil || !found {
		return
	}
	if snap.ResultDecision == ResultSkip {
		s.RecordScopedEvent(ScheduleEventScope(rec.ID), EventScheduleRunSkipped, rec.ProjectKey, map[string]any{
			"schedule_id": rec.ID, "reason": ScheduleSkipReceipt, "job_id": snap.ID, "receipt_reason": snap.ResultReason,
		})
	}
	if snap.ScheduleTrigger != jobstore.ScheduleTriggerTimer || rec.ScheduleType == "once" {
		return
	}
	missing := snap.ResultDecision == ""
	if missing && isExecCarrier(snap) {
		return
	}
	alerted, _, threshold, ok, err := s.meta.NoteScheduleReceipt(rec.ID, missing, s.nowFn().Unix())
	if err != nil || !ok || !alerted {
		return
	}
	s.RecordScopedEvent(ScheduleEventScope(rec.ID), EventScheduleReceiptMissing, rec.ProjectKey, map[string]any{
		"schedule_id": rec.ID, "runs": threshold, "last_job_id": snap.ID,
	})
}
