package inbox

import (
	"testing"

	"github.com/inhere/gofer/internal/delivery"
	"github.com/inhere/gofer/internal/today"
)

func TestDeliveryStateOf(t *testing.T) {
	cases := []struct{ kind, key, want string }{
		// A seat schedule card only exists while texts wait in the seat queue.
		{today.KindSeatSchedule, "seat_schedule:sch-1", delivery.Queued},
		// Team cards: only the members_offline fact is about queued letters.
		{today.KindTeam, "team:team-1", ""},
		{today.KindTeam, "team:team-1:missing_eval", ""},
		{today.KindTeam, "team:team-1:relay_handed", ""},
		{today.KindTeam, "team:team-1:members_offline", delivery.Queued},
		// A held letter provably did not reach anyone.
		{today.KindMailHeld, "mail_held:42", delivery.Failed},
		{today.KindChildWakeFailed, "job.child_wake_failed:j1", delivery.Failed},
		// Everything else says nothing about delivery.
		{today.KindInteraction, "interaction:j1", ""},
		{today.KindJobFailed, "job.failed:j1", ""},
		{"", "", ""},
	}
	for _, c := range cases {
		if got := DeliveryStateOf(c.kind, c.key); got != c.want {
			t.Errorf("DeliveryStateOf(%q, %q) = %q, want %q", c.kind, c.key, got, c.want)
		}
	}
}

// TestInboxItemCarriesDeliveryState: the projection must carry the mapped state, and a card
// without one must keep the field empty (never a guessed value).
func TestInboxItemCarriesDeliveryState(t *testing.T) {
	queued, ok := NewItem(today.Card{Key: "seat_schedule:sch-1", Kind: today.KindSeatSchedule, Title: "t"}, nil, State{})
	if !ok {
		t.Fatal("a seat schedule card is classified into a column")
	}
	if queued.DeliveryState != delivery.Queued {
		t.Errorf("seat schedule item delivery_state = %q, want %q", queued.DeliveryState, delivery.Queued)
	}
	plain, ok := NewItem(today.Card{Key: "job.failed:j1", Kind: today.KindJobFailed, Title: "t"}, nil, State{})
	if !ok {
		t.Fatal("a job.failed card is classified into a column")
	}
	if plain.DeliveryState != "" {
		t.Errorf("job.failed item delivery_state = %q, want empty", plain.DeliveryState)
	}
}
