package team

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/inhere/gofer/internal/jobstore"
)

// teamFx is a team of a leader and two members with a settable clock.
type teamFx struct {
	*env
	tm         jobstore.Team
	lead, a, b jobstore.Seat
	at         time.Time
}

func newTeamFx(t *testing.T) *teamFx {
	t.Helper()
	e := newEnv(t)
	x := &teamFx{env: e, at: time.Unix(1_700_000_000, 0)}
	x.lead, x.a, x.b = e.seatOf(t, "proj", "lead"), e.seatOf(t, "proj", "a"), e.seatOf(t, "proj", "b")
	tm, err := e.svc.Create(CreateInput{CallerID: "u1", ProjectKey: "proj", Name: "core", Leader: "lead", Members: []string{"a", "b"}})
	if err != nil {
		t.Fatal(err)
	}
	x.tm = tm
	e.st.SetClock(func() time.Time { return x.at })
	e.svc.now = func() time.Time { return x.at }
	return x
}

func (x *teamFx) tick(d time.Duration) { x.at = x.at.Add(d) }

func (x *teamFx) sit(t *testing.T, s jobstore.Seat, ref string) {
	t.Helper()
	if _, err := x.st.UpsertAgentSession(jobstore.AgentSession{SessionID: ref, Agent: "claude", ProjectKey: "proj", Runner: "server", CallerID: "u1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := x.seat.Bind(s.ID, ref, false, "user"); err != nil {
		t.Fatal(err)
	}
}

func (x *teamFx) letter(t *testing.T, in jobstore.MailInput) jobstore.Mail {
	t.Helper()
	in.TeamID = x.tm.ID
	m, err := x.st.InsertMail(in)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func (x *teamFx) route(t *testing.T, r jobstore.TeamRoute) jobstore.TeamRoute {
	t.Helper()
	r.TeamID, r.DecidedAt = x.tm.ID, x.at.Unix()
	got, err := x.svc.RecordRoute(r)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func (x *teamFx) eval(t *testing.T, outcome string) {
	t.Helper()
	if _, err := x.svc.RecordEval(jobstore.TeamEval{TeamID: x.tm.ID, Outcome: outcome, At: x.at.Unix()}); err != nil {
		t.Fatal(err)
	}
}

func keys(p TimelinePage) []string {
	out := make([]string, 0, len(p.Items))
	for _, it := range p.Items {
		out = append(out, it.Key)
	}
	return out
}

func TestTimelineMergesAndPages(t *testing.T) {
	x := newTeamFx(t)
	x.sit(t, x.a, "sess-a")
	// t0: a member letter to the leader (vacant) with its route; t0+1: an eval; t0+2 a dup row
	// and a system letter of gofer; t0+3 a letter of ANOTHER team that must not show.
	m1 := x.letter(t, jobstore.MailInput{FromKind: jobstore.MailKindSession, FromID: "sess-a", ToAddress: "seat:lead", Body: "first " + strings.Repeat("x", 400), Hop: 1})
	x.route(t, jobstore.TeamRoute{MailID: m1.ID, Rule: RuleMemberResult, Outcome: jobstore.TeamOutcomeQueued, ToSeatIDs: []string{x.lead.ID}, Hop: 1})
	x.tick(time.Second)
	x.eval(t, jobstore.TeamEvalDispatched)
	x.tick(time.Second)
	dup := x.route(t, jobstore.TeamRoute{MailID: m1.ID, Rule: RuleMemberResult, Outcome: jobstore.TeamOutcomeDup})
	m2 := x.letter(t, jobstore.MailInput{FromKind: jobstore.MailKindGofer, ToKind: jobstore.MailKindCaller, ToCaller: "u1", ToAddress: "caller:u1", Body: "failed", SystemKind: SystemMemberFailed})
	x.tick(time.Second)
	if _, err := x.st.InsertMail(jobstore.MailInput{FromKind: jobstore.MailKindCaller, FromCaller: "u1", ToAddress: "seat:a", Body: "other team"}); err != nil {
		t.Fatal(err)
	}

	p, err := x.svc.Timeline("u1", x.tm.ID, TimelineQuery{})
	if err != nil || p.Next != "" {
		t.Fatalf("page = %+v %v", p, err)
	}
	// newest first: at t0+2 the letter, then the ledger row; t0+1 eval; t0: letter
	want := []string{"letter:" + itoa(m2.ID), "ledger:" + itoa(dup.ID), "eval:1", "letter:" + itoa(m1.ID)}
	if got := keys(p); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("keys = %v, want %v", got, want)
	}
	first := p.Items[3]
	if first.Rule != RuleMemberResult || first.Outcome != jobstore.TeamOutcomeQueued || first.Hop != 1 ||
		first.From.SeatName != "a" || first.From.Role != RoleMember || first.From.ThreadID != "r:sess-a" ||
		first.To.SeatName != "lead" || first.To.Role != RoleLeader || len([]rune(first.Preview)) > PreviewRunes+1 {
		t.Fatalf("letter item = %+v", first)
	}
	if sys := p.Items[0]; sys.SystemKind != SystemMemberFailed || sys.From.Kind != jobstore.MailKindGofer || sys.To.Kind != jobstore.MailKindCaller || sys.To.Ref != "u1" {
		t.Fatalf("system letter = %+v", sys)
	}
	if led := p.Items[1]; led.Outcome != jobstore.TeamOutcomeDup || led.MailID != m1.ID {
		t.Fatalf("ledger item = %+v", led)
	}
	if ev := p.Items[2]; ev.EvalOutcome != jobstore.TeamEvalDispatched {
		t.Fatalf("eval item = %+v", ev)
	}

	// paging: one item per page walks the same order, no repeats, ends with an empty cursor
	var walked []string
	cur := ""
	for i := 0; i < 10; i++ {
		pg, err := x.svc.Timeline("u1", x.tm.ID, TimelineQuery{Limit: 1, Before: cur})
		if err != nil || len(pg.Items) != 1 {
			t.Fatalf("page %d = %+v %v", i, pg, err)
		}
		walked = append(walked, pg.Items[0].Key)
		if cur = pg.Next; cur == "" {
			break
		}
	}
	if strings.Join(walked, ",") != strings.Join(want, ",") {
		t.Fatalf("walked = %v, want %v", walked, want)
	}
	if _, err := x.svc.Timeline("u1", x.tm.ID, TimelineQuery{Before: "junk"}); err == nil {
		t.Fatal("a bad cursor was accepted")
	}
}

// Rows of one second from three sources page without loss or repeat.
func TestTimelineTiedSecondsPage(t *testing.T) {
	x := newTeamFx(t)
	var all []string
	for i := 0; i < 3; i++ {
		m := x.letter(t, jobstore.MailInput{FromKind: jobstore.MailKindCaller, FromCaller: "u1", ToAddress: "seat:lead", Body: "b"})
		r := x.route(t, jobstore.TeamRoute{MailID: 0, Rule: RuleSelf, Outcome: jobstore.TeamOutcomeDroppedSelf})
		x.eval(t, jobstore.TeamEvalIdle)
		all = append(all, "letter:"+itoa(m.ID), "ledger:"+itoa(r.ID))
	}
	seen := map[string]bool{}
	cur, n := "", 0
	for {
		pg, err := x.svc.Timeline("u1", x.tm.ID, TimelineQuery{Limit: 2, Before: cur})
		if err != nil {
			t.Fatal(err)
		}
		for _, it := range pg.Items {
			if seen[it.Key] {
				t.Fatalf("%s repeated", it.Key)
			}
			seen[it.Key] = true
			n++
		}
		if cur = pg.Next; cur == "" {
			break
		}
	}
	if n != 9 {
		t.Fatalf("walked %d items, want 9 (seen %v, letters/ledger %v)", n, seen, all)
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func TestAttentionRelayHanded(t *testing.T) {
	x := newTeamFx(t)
	facts := func() []AttentionFact {
		t.Helper()
		got, err := x.svc.Attention(nil)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if len(facts()) != 0 {
		t.Fatalf("fresh team has facts: %+v", facts())
	}
	// other outcomes / rules do not count
	x.route(t, jobstore.TeamRoute{Rule: RuleRelay, Outcome: jobstore.TeamOutcomeDelivered})
	x.route(t, jobstore.TeamRoute{Rule: RuleMemberResult, Outcome: jobstore.TeamOutcomeHandedToLeader})
	if len(facts()) != 0 {
		t.Fatalf("non handed rows raised: %+v", facts())
	}
	handedAt := x.at.Unix()
	x.route(t, jobstore.TeamRoute{Rule: RuleRelay, Outcome: jobstore.TeamOutcomeHandedToLeader})
	if got := facts(); len(got) != 1 || got[0].Kind != AttentionRelayHanded || got[0].Since != handedAt {
		t.Fatalf("handed relay = %+v", got)
	}
	// a missing_eval after it does not clear it
	x.tick(time.Minute)
	x.eval(t, jobstore.TeamEvalMissing)
	if got := facts(); len(got) != 1 {
		t.Fatalf("missing eval cleared the fact: %+v", got)
	}
	// a real evaluation later does
	x.tick(time.Minute)
	x.eval(t, jobstore.TeamEvalDispatched)
	if got := facts(); len(got) != 0 {
		t.Fatalf("real eval left the fact: %+v", got)
	}
}

func TestAttentionRelayHandedExpires(t *testing.T) {
	x := newTeamFx(t)
	x.route(t, jobstore.TeamRoute{Rule: RuleRelay, Outcome: jobstore.TeamOutcomeHandedToLeader})
	x.tick(RelayHandedWindow - time.Minute)
	if got, _ := x.svc.Attention(nil); len(got) != 1 {
		t.Fatalf("inside the window: %+v", got)
	}
	x.tick(2 * time.Minute)
	if got, _ := x.svc.Attention(nil); len(got) != 0 {
		t.Fatalf("past the window: %+v", got)
	}
}

func TestAttentionMembersOffline(t *testing.T) {
	x := newTeamFx(t)
	facts := func() []AttentionFact {
		t.Helper()
		got, err := x.svc.Attention(nil)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	// no waiting letter: nothing, even with every seat vacant
	if len(facts()) != 0 {
		t.Fatalf("vacant seats alone raised: %+v", facts())
	}
	// a letter to the creator's box does not count
	x.letter(t, jobstore.MailInput{FromKind: jobstore.MailKindGofer, ToKind: jobstore.MailKindCaller, ToCaller: "u1", ToAddress: "caller:u1", Body: "end", SystemKind: SystemChainEnd})
	if len(facts()) != 0 {
		t.Fatalf("a letter to the caller raised: %+v", facts())
	}
	waitSince := x.at.Unix()
	m := x.letter(t, jobstore.MailInput{FromKind: jobstore.MailKindCaller, FromCaller: "u1", ToAddress: "seat:a", Body: "do it"})
	x.tick(time.Minute)
	x.letter(t, jobstore.MailInput{FromKind: jobstore.MailKindCaller, FromCaller: "u1", ToAddress: "seat:b", Body: "and this"})
	got := facts()
	if len(got) != 1 || got[0].Kind != AttentionMembersOffline || got[0].Count != 2 || got[0].Since != waitSince {
		t.Fatalf("members offline = %+v", got)
	}
	// a member session that is live ends it
	x.sit(t, x.b, "sess-b")
	if got := facts(); len(got) != 0 {
		t.Fatalf("a live member left the fact: %+v", got)
	}
	// ... and an unbound seat brings it back; cancelling the letters empties the queue
	if _, err := x.seat.Unbind(x.b.ID, "user"); err != nil {
		t.Fatal(err)
	}
	if len(facts()) != 1 {
		t.Fatalf("unbound again: %+v", facts())
	}
	for _, id := range []int64{m.ID, m.ID + 1} {
		if _, ok, err := x.st.CancelMail(id, "test"); err != nil || !ok {
			t.Fatalf("cancel %d: %v %v", id, ok, err)
		}
	}
	if got := facts(); len(got) != 0 {
		t.Fatalf("empty queue left the fact: %+v", got)
	}
}
