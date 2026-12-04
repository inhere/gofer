package delivery

// Delivery-state vocabulary shared by every channel that hands a text to someone
// (design 2026-12-04-handoff-reliability-design.md §R2). The five values are read-only
// projections: no schema changes, each channel keeps its own words and the read layer maps
// them here, so the console can say the same thing about every channel.
//
// The rule is: a value is only reached with the evidence named next to it, and no channel
// claims more than it can prove.
//
//	queued   the text is written down and waits to be sent (nothing left gofer yet)
//	sent     the text was handed to the transport (a delivery path returned, a peer
//	         confirmed receipt) but nothing proves the recipient started on it
//	consumed the recipient really took it up: its own open turn was answered, its hook
//	         took the letter, or it replied to it
//	unknown  a send was attempted and no evidence came back either way
//	failed   provably not delivered (nothing to deliver to, expired, an error)
//
// "" means the channel has no delivery meaning for that row (a routing decision that was
// never a send attempt); the console then keeps showing the channel's own word.
const (
	// Queued: written down, waiting to be sent.
	Queued = "queued"
	// Sent: handed to the transport, no proof the recipient started.
	Sent = "sent"
	// Consumed: the recipient provably took the text up.
	Consumed = "consumed"
	// Unknown: attempted without evidence either way.
	Unknown = "unknown"
	// Failed: provably not delivered.
	Failed = "failed"
)

// ValidState reports whether s is one of the five delivery states ("" is always allowed and
// means "this channel has no delivery meaning here").
func ValidState(s string) bool {
	switch s {
	case "", Queued, Sent, Consumed, Unknown, Failed:
		return true
	}
	return false
}

// FromSessionMessage maps a session outbox message (jobstore.SessionMessage) to a delivery
// state. Evidence per status:
//
//	queued     appended to the outbox, nothing sent yet (sessionrelay message.go:131)
//	delivering handed to an internal delivery job that had begun (message.go:176-179)
//	delivered  a delivery path returned ok (message.go:155, 222, 330)
//	undelivered the ladder never started it (message.go:411)
//	failed     the path ran and failed; the text may or may not have arrived (failMessage)
//
// consumed needs the channel too: channel "turn" means the text answered the session's OWN
// open turn, i.e. the agent's blocked turn resumes with it — that is the recipient starting
// on the text. Every other channel (tmux, command, takeover, messenger) only proves the
// transport accepted it.
func FromSessionMessage(status, channel string) string {
	switch status {
	case "queued":
		return Queued
	case "delivering":
		return Sent
	case "delivered":
		if channel == "turn" {
			return Consumed
		}
		return Sent
	case "undelivered":
		return Failed
	case "failed":
		return Failed
	}
	return Unknown
}

// FromScheduleResult maps a seat schedule's last delivery (jobstore.ScheduleResult*) to a
// delivery state. Evidence per result:
//
//	delivered   the sitting session's transport accepted the text (seat deliverNow)
//	restarted   the ACP session was restarted and the text is its opening turn (a job was
//	            submitted; the table keeps its id after ":")
//	offline     nobody could take it; the text waits in the seat queue (queued)
//	failed      the send was tried and refused (the reason follows after ":")
//
// "" (never delivered) maps to "" : no attempt has been made.
func FromScheduleResult(lastResult string) string {
	switch resultKind(lastResult) {
	case "delivered":
		return Sent
	case "restarted":
		return Sent
	case "offline":
		return Queued
	case "failed":
		return Failed
	}
	return ""
}

// FromSeatScheduleEvidence is the seat-schedule card's view: the queue is the strongest
// evidence (texts still waiting), then the last delivery's own word.
func FromSeatScheduleEvidence(lastResult string, queuedCount int) string {
	if queuedCount > 0 {
		return Queued
	}
	return FromScheduleResult(lastResult)
}

// FromMailState maps a letter's state (jobstore.Mail*) to a delivery state. Evidence:
//
//	pending     written down, not claimed by a delivery path yet
//	delivering  a delivery path claimed it and is in flight
//	delivered   the path confirmed it / the recipient's hook took it (reading IS delivery)
//	answered    the recipient replied to it: it was certainly taken up
//	held        nothing to deliver it to; it waits in the capture box for a person
//	expired     past its delivery deadline without being delivered
//	failed      the delivery failed and is not retried
//	cancelled   withdrawn by its sender (no delivery meaning)
func FromMailState(state string) string {
	switch state {
	case "pending":
		return Queued
	case "delivering":
		return Sent
	case "delivered":
		return Sent
	case "answered":
		return Consumed
	case "held":
		return Failed
	case "expired":
		return Failed
	case "failed":
		return Failed
	}
	return ""
}

// FromTeamOutcome maps a team routing decision (jobstore.TeamOutcome*) to a delivery state.
// Evidence:
//
//	pending      the ledger row is written, the outcome is not settled (mail/team_route.go:281)
//	queued       the letter is stored and waits for a delivery path (outcomeOf, team_route.go:194)
//	delivered    the letter reached delivered, settled by the store (mail.go:578)
//	merged       the text was absorbed into the head letter's turn (deliverer.go:588)
//	held         the letter is held: nothing to deliver it to (team_route.go:198)
//	unknown      the row may not have reached the table, or it went stale (teams.go:628)
//	dropped_self the rule dropped it on purpose (own letter)      -> no delivery meaning
//	dup          a repeat of a route key, not sent again           -> no delivery meaning
//	handed_to_leader the relay was redirected to the leader seat; its own delivery is
//	                 settled later by the letter's state           -> no delivery meaning
func FromTeamOutcome(outcome string) string {
	switch outcome {
	case "pending":
		return Queued
	case "queued":
		return Queued
	case "delivered":
		return Sent
	case "merged":
		return Sent
	case "held":
		return Failed
	case "unknown":
		return Unknown
	}
	return ""
}

// FromTeamTimeline picks the state of a team timeline entry: the letter's state is the
// strongest evidence (it knows about answers), the routing outcome the fallback for the
// letterless ledger rows.
func FromTeamTimeline(state, outcome string) string {
	if s := FromMailState(state); s != "" {
		return s
	}
	return FromTeamOutcome(outcome)
}

// FromTeamAttention maps a team 「等我」 fact (team.Attention*) to a delivery state: letters
// wait while every member seat is vacant or offline — they are queued, and that is exactly
// what the card is about. The other facts (a missed evaluation, a relay handed to the
// leader) are not about a text that waits to go out.
func FromTeamAttention(kind string) string {
	if kind == "members_offline" {
		return Queued
	}
	return ""
}

// FromLeaderWakeState maps a plan leader wake (jobstore.LeaderWake*) to a delivery state.
// Evidence:
//
//	pending   armed, waiting for its due time
//	firing    a sweep claimed it and the leader job submit is in flight
//	fired     the leader job was submitted (leader_job_id holds it); nothing proves the
//	          leader's session actually started on it, so it stops at sent
//	cancelled a person spoke (or the plan was paused) before it fired
func FromLeaderWakeState(state string) string {
	switch state {
	case "pending":
		return Queued
	case "firing":
		return Sent
	case "fired":
		return Sent
	}
	return ""
}

// resultKind is the word before the optional ":<detail>" of a seat delivery result.
func resultKind(result string) string {
	for i := 0; i < len(result); i++ {
		if result[i] == ':' {
			return result[:i]
		}
	}
	return result
}
