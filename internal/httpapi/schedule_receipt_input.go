package httpapi

import (
	"fmt"

	"github.com/inhere/gofer/internal/jobstore"
)

// scheduleReceiptAlertInput validates the missing_receipt_alert field: omitted = the
// new-schedule default (3), 0 = off, negative is refused.
func scheduleReceiptAlertInput(v *int) (int, error) {
	if v == nil {
		return jobstore.DefaultMissingReceiptAlert, nil
	}
	if *v < 0 {
		return 0, fmt.Errorf("missing_receipt_alert must be >= 0 (0 turns the alert off)")
	}
	return *v, nil
}
