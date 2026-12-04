package jobstore

import (
	"database/sql"
	"errors"
	"fmt"
)

// DefaultMissingReceiptAlert is the missing-receipt threshold of a new schedule: this many
// consecutive runs without any submit_result raise the 「巡检没有回执」 card.
const DefaultMissingReceiptAlert = 3

// receiptOffArg is the SQL argument that tells UpdateSchedule the threshold was set to 0
// (clear the streak and the card): -1 when the update leaves the threshold alone.
func receiptOffArg(p *int) int {
	if p == nil {
		return -1
	}
	return *p
}

// NoteScheduleReceipt folds one finished run of a schedule into its receipt streak, in one
// statement. missing=false (the run reported any decision, skip included) clears the streak
// and the card. missing=true adds one; when the streak reaches the schedule's
// missing_receipt_alert it resets to zero, the card is stamped with now, and alerted is
// true. ok is false for a gone or `once` schedule. The decision is only ever read from the
// job's own submit_result, never inferred from its report text.
func (s *Store) NoteScheduleReceipt(id string, missing bool, now int64) (alerted bool, streak, threshold int, ok bool, err error) {
	defer s.emit(Change{Kind: ChangeSchedule})
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if !missing {
		_, err = s.db.Exec(`UPDATE schedules SET missing_receipts = 0, receipt_alert_at = 0, updated_at = ?
  WHERE id = ? AND COALESCE(schedule_type,'cron') <> 'once' AND (missing_receipts <> 0 OR receipt_alert_at <> 0)`, now, id)
		if err != nil {
			return false, 0, 0, false, fmt.Errorf("jobstore: clear schedule %q receipt streak: %w", id, err)
		}
		return false, 0, 0, true, nil
	}
	err = s.db.QueryRow(`UPDATE schedules SET
  missing_receipts = CASE WHEN missing_receipt_alert <= 0 OR missing_receipts + 1 >= missing_receipt_alert THEN 0 ELSE missing_receipts + 1 END,
  receipt_alert_at = CASE WHEN missing_receipt_alert > 0 AND missing_receipts + 1 >= missing_receipt_alert THEN ? ELSE receipt_alert_at END,
  updated_at = ?
  WHERE id = ? AND COALESCE(schedule_type,'cron') <> 'once'
  RETURNING missing_receipts, missing_receipt_alert`, now, now, id).Scan(&streak, &threshold)
	if errors.Is(err, sql.ErrNoRows) {
		return false, 0, 0, false, nil
	}
	if err != nil {
		return false, 0, 0, false, fmt.Errorf("jobstore: note schedule %q missing receipt: %w", id, err)
	}
	return threshold > 0 && streak == 0, streak, threshold, true, nil
}

// ScheduleReceiptFingerprint is the version of the 「巡检没有回执」 card: it changes each
// time the card is raised again.
func ScheduleReceiptFingerprint(r ScheduleRecord) string {
	return fmt.Sprintf("receipt|%s|%d", r.ID, r.ReceiptAlertAt)
}
