package inbox

import (
	"testing"

	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/today"
)

// TestScheduleReceiptCards: only an enabled schedule with an open receipt alert becomes a
// card; it carries a fingerprint that moves with each new alert, files under the attention
// class, and takes no advice.
func TestScheduleReceiptCards(t *testing.T) {
	src := fakeScheduleSource{list: []jobstore.ScheduleRecord{
		{ID: "quiet", Name: "patrol", ProjectKey: "self", Enabled: 1, MissingReceiptAlert: 3, ReceiptAlertAt: 700},
		{ID: "no-alert", Name: "a", ProjectKey: "self", Enabled: 1, MissingReceiptAlert: 3},
		{ID: "off", Name: "b", ProjectKey: "self", Enabled: 1, MissingReceiptAlert: 0, ReceiptAlertAt: 700},
		{ID: "disabled", Name: "c", ProjectKey: "self", Enabled: 0, MissingReceiptAlert: 3, ReceiptAlertAt: 700},
		{ID: "hidden", Name: "d", ProjectKey: "other", Enabled: 1, MissingReceiptAlert: 3, ReceiptAlertAt: 700},
	}}
	cards, err := ScheduleReceiptCards(src, i18n.ZhCN, func(p string) bool { return p == "self" })
	if err != nil {
		t.Fatal(err)
	}
	if len(cards) != 1 {
		t.Fatalf("cards = %+v, want exactly the open alert in scope", cards)
	}
	c := cards[0]
	if c.Key != "schedule.receipt_missing:quiet" || c.Kind != today.KindScheduleReceipt || c.Refs.ScheduleID != "quiet" {
		t.Fatalf("card = %+v", c)
	}
	if c.Fingerprint != jobstore.ScheduleReceiptFingerprint(src.list[0]) || c.Fingerprint == "" {
		t.Fatalf("fingerprint = %q", c.Fingerprint)
	}
	again := src.list[0]
	again.ReceiptAlertAt = 900
	if jobstore.ScheduleReceiptFingerprint(again) == c.Fingerprint {
		t.Fatal("a new alert must change the card's fingerprint")
	}
	if today.CanAdvise(c.Kind) {
		t.Fatal("advice must not be writable for this card")
	}
	if w := Waiting(i18n.ZhCN, cards); len(w) != 1 || w[0].Waiting != string(CatAttention) {
		t.Fatalf("waiting = %+v, want one entry in the attention class", w)
	}
}
