package inbox

import (
	"strings"

	"github.com/inhere/gofer/internal/delivery"
	"github.com/inhere/gofer/internal/today"
)

// DeliveryStateOf is the delivery state a 「等我」 card stands for, decided from the card
// alone (design 2026-12-04-handoff-reliability-design.md §R2). Only the kinds that are ABOUT
// a text that did not reach its recipient carry one; anything else answers "" and the card
// keeps saying whatever its own source says.
//
// The evidence is the card's own existence:
//
//	seat_schedule   the schedule's last delivery found nobody (offline) AND texts still wait
//	                in the seat queue (inbox/seat_schedule.go:46-73) => queued
//	team            the members_offline fact: letters wait while every member seat is vacant
//	                or offline (inbox/team_cards.go:18-23)              => queued
//	mail_held       the letter was held: nothing could deliver it       => failed
//	job.child_wake_failed  a child's receipt could not be delivered at all => failed
//
// No card carries consumed: a person's inbox is about what still needs them, and a text the
// recipient already took up produces no card.
func DeliveryStateOf(kind, key string) string {
	switch kind {
	case today.KindSeatSchedule:
		return delivery.Queued
	case today.KindTeam:
		return delivery.FromTeamAttention(teamSubtypeOfKey(key))
	case today.KindMailHeld, today.KindChildWakeFailed:
		return delivery.Failed
	}
	return ""
}

// teamKeySeparator splits a team card key ("team:<id>:<subtype>", see inbox/team_cards.go)
// from its subtype.
const teamKeySeparator = ":"

// teamSubtypeOfKey returns the fact kind of a team card key, or "" for the shortest form
// (the missing-evaluation card keeps the two-part key).
func teamSubtypeOfKey(key string) string {
	rest, ok := strings.CutPrefix(key, today.KindTeam+teamKeySeparator)
	if !ok {
		return ""
	}
	if i := strings.LastIndex(rest, teamKeySeparator); i >= 0 {
		return rest[i+len(teamKeySeparator):]
	}
	return ""
}
