package delivery

import "testing"

// TestFromSessionMessage pins the mapping of one outbox message. The consumed case is the
// one that matters: only the answer to the session's OWN open turn proves the recipient
// started on the text (HR-03).
func TestFromSessionMessage(t *testing.T) {
	cases := []struct {
		status, channel, want string
	}{
		{"queued", "", Queued},
		{"delivering", "tmux", Sent},
		{"delivering", "command", Sent},
		{"delivered", "turn", Consumed},
		{"delivered", "tmux", Sent},
		{"delivered", "command", Sent},
		{"delivered", "takeover", Sent},
		{"delivered", "messenger", Sent},
		{"undelivered", "", Failed},
		{"failed", "tmux", Failed},
		{"", "", Unknown},
		{"something else", "", Unknown},
	}
	for _, c := range cases {
		if got := FromSessionMessage(c.status, c.channel); got != c.want {
			t.Errorf("FromSessionMessage(%q, %q) = %q, want %q", c.status, c.channel, got, c.want)
		}
	}
}

func TestFromScheduleResult(t *testing.T) {
	cases := []struct{ in, want string }{
		{"delivered", Sent},
		{"restarted:job-1", Sent},
		{"offline", Queued},
		{"failed:no session", Failed},
		{"", ""},
		{"unknown-word", ""},
	}
	for _, c := range cases {
		if got := FromScheduleResult(c.in); got != c.want {
			t.Errorf("FromScheduleResult(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestFromSeatScheduleEvidence(t *testing.T) {
	// A queue with texts in it outranks anything the last delivery said.
	if got := FromSeatScheduleEvidence("delivered", 2); got != Queued {
		t.Errorf("queued texts: got %q, want %q", got, Queued)
	}
	if got := FromSeatScheduleEvidence("offline", 0); got != Queued {
		t.Errorf("offline, empty queue: got %q, want %q", got, Queued)
	}
	if got := FromSeatScheduleEvidence("failed:boom", 0); got != Failed {
		t.Errorf("failed: got %q, want %q", got, Failed)
	}
	if got := FromSeatScheduleEvidence("", 0); got != "" {
		t.Errorf("never delivered: got %q, want empty", got)
	}
}

func TestFromMailState(t *testing.T) {
	cases := []struct{ in, want string }{
		{"pending", Queued},
		{"delivering", Sent},
		{"delivered", Sent},
		{"answered", Consumed},
		{"held", Failed},
		{"expired", Failed},
		{"failed", Failed},
		{"cancelled", ""},
		{"", ""},
	}
	for _, c := range cases {
		if got := FromMailState(c.in); got != c.want {
			t.Errorf("FromMailState(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestFromTeamOutcome(t *testing.T) {
	cases := []struct{ in, want string }{
		{"pending", Queued},
		{"queued", Queued},
		{"delivered", Sent},
		{"merged", Sent},
		{"held", Failed},
		{"unknown", Unknown},
		{"dropped_self", ""},
		{"dup", ""},
		{"handed_to_leader", ""},
		{"", ""},
	}
	for _, c := range cases {
		if got := FromTeamOutcome(c.in); got != c.want {
			t.Errorf("FromTeamOutcome(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestFromTeamTimeline(t *testing.T) {
	// The letter's own state wins over the routing decision.
	if got := FromTeamTimeline("answered", "delivered"); got != Consumed {
		t.Errorf("answered letter: got %q, want %q", got, Consumed)
	}
	if got := FromTeamTimeline("delivered", "queued"); got != Sent {
		t.Errorf("delivered letter: got %q, want %q", got, Sent)
	}
	// A letterless ledger row carries only the outcome.
	if got := FromTeamTimeline("", "queued"); got != Queued {
		t.Errorf("ledger row: got %q, want %q", got, Queued)
	}
	if got := FromTeamTimeline("", ""); got != "" {
		t.Errorf("empty: got %q, want empty", got)
	}
}

func TestFromTeamAttention(t *testing.T) {
	if got := FromTeamAttention("members_offline"); got != Queued {
		t.Errorf("members_offline: got %q, want %q", got, Queued)
	}
	if got := FromTeamAttention("missing_eval"); got != "" {
		t.Errorf("missing_eval: got %q, want empty", got)
	}
}

func TestFromLeaderWakeState(t *testing.T) {
	cases := []struct{ in, want string }{
		{"pending", Queued},
		{"firing", Sent},
		{"fired", Sent},
		{"cancelled", ""},
		{"", ""},
	}
	for _, c := range cases {
		if got := FromLeaderWakeState(c.in); got != c.want {
			t.Errorf("FromLeaderWakeState(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// TestQueuedIsNeverConsumed is the HR-03 guard, one row per channel: a text that is only
// queued (or only handed to the transport) must never read as 「已送达对方」. The table is
// built from the evidence each channel really has, so mapping queued to consumed — or
// claiming consumed without a recipient-side proof — fails here.
func TestQueuedIsNeverConsumed(t *testing.T) {
	queuedEvidence := map[string]string{
		"outbox queued":    FromSessionMessage("queued", ""),
		"schedule offline": FromScheduleResult("offline"),
		"seat queue":       FromSeatScheduleEvidence("delivered", 3),
		"mail pending":     FromMailState("pending"),
		"team queued":      FromTeamOutcome("queued"),
		"team pending":     FromTeamOutcome("pending"),
		"leader armed":     FromLeaderWakeState("pending"),
	}
	for name, got := range queuedEvidence {
		if got != Queued {
			t.Errorf("%s maps to %q, want %q", name, got, Queued)
		}
		if got == Consumed {
			t.Errorf("%s reads as consumed: 已送达对方 is reserved for consumed", name)
		}
	}
	// consumed has exactly one source today: the session's own open turn was answered, or
	// the letter was answered. Nothing else may produce it.
	if got := FromSessionMessage("delivered", "turn"); got != Consumed {
		t.Errorf("own turn answered = %q, want %q", got, Consumed)
	}
	if got := FromSessionMessage("delivered", "tmux"); got == Consumed {
		t.Errorf("a tmux delivery reads as consumed")
	}
	if got := FromMailState("answered"); got != Consumed {
		t.Errorf("answered letter = %q, want %q", got, Consumed)
	}
}

func TestValidState(t *testing.T) {
	for _, s := range []string{"", Queued, Sent, Consumed, Unknown, Failed} {
		if !ValidState(s) {
			t.Errorf("ValidState(%q) = false, want true", s)
		}
	}
	for _, s := range []string{"delivered", "pending", "Delivered", "sent "} {
		if ValidState(s) {
			t.Errorf("ValidState(%q) = true, want false", s)
		}
	}
}
