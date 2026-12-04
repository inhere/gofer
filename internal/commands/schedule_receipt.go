package commands

import (
	"fmt"

	"github.com/gookit/gcli/v3"

	"github.com/inhere/gofer/internal/client"
)

// bindScheduleReceiptFlag binds --missing-receipt-alert of `schedule add` / `schedule edit`
// (design 2026-12-04 R3).
func bindScheduleReceiptFlag(c *gcli.Command) {
	c.StrOpt(&scheduleOpts.missingReceiptAlert, "missing-receipt-alert", "", "", "raise the patrol-without-receipt card after this many consecutive runs that never called gofer_submit_result (default 3 for new schedules, 0 = off)")
}

// scheduleReceiptAlertFromFlag reads --missing-receipt-alert; nil when it was not given.
func scheduleReceiptAlertFromFlag() (*int, error) {
	return optionalCount("--missing-receipt-alert", scheduleOpts.missingReceiptAlert)
}

// scheduleReceiptText is "streak / threshold" ("off" when the alert is off).
func scheduleReceiptText(s client.Schedule) string {
	if s.Type == "once" {
		return "-"
	}
	if s.MissingReceiptAlert <= 0 {
		return "alert off"
	}
	return fmt.Sprintf("%d runs without a result (alerts at %d)", s.MissingReceipts, s.MissingReceiptAlert)
}
