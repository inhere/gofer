package guest

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/inhere/gofer/internal/jobstore"
)

var bg = context.Background()

func TestGuestTokenKindsAndPrefixes(t *testing.T) {
	e := newEnv(t)
	g, invite := e.open("t")
	if !strings.HasPrefix(invite, PrefixInvite) {
		t.Fatalf("invite token %q lacks %s", invite, PrefixInvite)
	}
	_, memberTok := e.join(g, invite, "tom")
	if !strings.HasPrefix(memberTok, PrefixMember) {
		t.Fatalf("member token %q lacks %s", memberTok, PrefixMember)
	}
	// Kinds are not interchangeable: a member token cannot join, an invite cannot authenticate.
	if _, _, err := e.svc.Join(bg, g.ID, memberTok, "x", "", "1.1.1.1"); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("join with a member token = %v, want ErrUnauthorized", err)
	}
	if _, _, err := e.svc.Authenticate(bg, g.ID, invite); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("authenticate with an invite token = %v, want ErrUnauthorized", err)
	}
	plain, hash := NewToken(PrefixTicket)
	if !strings.HasPrefix(plain, PrefixTicket) || hash != HashToken(plain) || strings.Contains(hash, plain) {
		t.Fatalf("ticket token %q / hash %q", plain, hash)
	}
	// Only the hash is stored.
	row, _, _ := e.store.GetGuestGroup(g.ID)
	if row.InviteHash != HashToken(invite) || strings.Contains(row.InviteHash, invite) {
		t.Fatalf("invite stored as %q", row.InviteHash)
	}
	// A prefix swap does not match even with the right bytes.
	if tokenMatches("gx_"+strings.TrimPrefix(invite, PrefixInvite), PrefixInvite, row.InviteHash) {
		t.Fatal("a token with the wrong prefix matched")
	}
}

func TestGuestTokenIsBoundToItsGroup(t *testing.T) {
	e := newEnv(t)
	g1, inv1 := e.open("one")
	g2, inv2 := e.open("two")
	_, tok1 := e.join(g1, inv1, "tom")
	_, tok2 := e.join(g2, inv2, "tom")
	if _, _, err := e.svc.Authenticate(bg, g2.ID, tok1); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("group 1 token on group 2 = %v, want ErrUnauthorized", err)
	}
	if _, _, err := e.svc.Authenticate(bg, g1.ID, tok2); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("group 2 token on group 1 = %v, want ErrUnauthorized", err)
	}
	if _, _, err := e.svc.Join(bg, g2.ID, inv1, "bob", "", "2.2.2.2"); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("group 1 invite on group 2 = %v, want ErrUnauthorized", err)
	}
	// An unknown group is the same answer as a wrong token.
	if _, _, err := e.svc.Join(bg, "gg-nope", inv1, "bob", "", "2.2.2.2"); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("unknown group = %v, want ErrUnauthorized", err)
	}
	gg, m, err := e.svc.Authenticate(bg, g1.ID, tok1)
	if err != nil || gg.ID != g1.ID || m.GroupID != g1.ID {
		t.Fatalf("own token = %+v %+v %v", gg, m, err)
	}
}

func TestGuestResetInviteVoidsTheOldOne(t *testing.T) {
	e := newEnv(t)
	g, invite := e.open("t")
	_, tom := e.join(g, invite, "tom")
	fresh, err := e.svc.ResetInvite(bg, g.ID, Actor{Caller: "alice"})
	if err != nil || fresh == invite || !strings.HasPrefix(fresh, PrefixInvite) {
		t.Fatalf("ResetInvite = %q %v", fresh, err)
	}
	if _, _, err := e.svc.Join(bg, g.ID, invite, "bob", "", "3.3.3.3"); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("old invite after reset = %v, want ErrUnauthorized", err)
	}
	if _, _, err := e.svc.Join(bg, g.ID, fresh, "bob", "", "3.3.3.3"); err != nil {
		t.Fatalf("new invite = %v", err)
	}
	// Members that joined before keep working.
	if _, _, err := e.svc.Authenticate(bg, g.ID, tom); err != nil {
		t.Fatalf("existing member after reset = %v", err)
	}
}

func TestGuestNameRulesAndPermanentUniqueness(t *testing.T) {
	e := newEnv(t)
	g, invite := e.open("t")
	for _, bad := range []string{"has space", "sl/ash", strings.Repeat("a", 33), "Gofer", "ADMIN", "system", "user", "owner", "名字"} {
		if _, _, err := e.svc.Join(bg, g.ID, invite, bad, "", "4.4.4.4"); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("name %q = %v, want ErrInvalidInput", bad, err)
		}
	}
	e.advance(61 * time.Second) // the attempts above count against the join limit
	a, tokA := e.join(g, invite, "tom")
	b, _ := e.join(g, invite, "TOM")
	c, _ := e.join(g, invite, "tom")
	if a.Name != "tom" || b.Name != "TOM-2" || c.Name != "tom-3" {
		t.Fatalf("names = %q %q %q, want tom TOM-2 tom-3", a.Name, b.Name, c.Name)
	}
	// A name stays taken after its member left or was kicked.
	ga, ma := e.auth(g, tokA)
	if err := e.svc.Leave(bg, ga, ma); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.Kick(bg, g.ID, b.ID, Actor{Caller: "alice"}); err != nil {
		t.Fatal(err)
	}
	d, _ := e.join(g, invite, "tom")
	e2, _ := e.join(g, invite, "TOM")
	if d.Name != "tom-4" || e2.Name != "TOM-5" {
		t.Fatalf("names after leave / kick = %q %q, want tom-4 TOM-5", d.Name, e2.Name)
	}
	if got := SanitizeName("my host.local!"); got != "my-host.local-" {
		t.Fatalf("SanitizeName = %q", got)
	}
	if SanitizeName("admin") != "guest" || SanitizeName("") != "guest" {
		t.Fatal("reserved / empty hostnames must become guest")
	}
}

func TestGuestMemberLimitAndJoinRate(t *testing.T) {
	e := newEnv(t)
	g, invite := e.open("t")
	small, smallInvite, err := e.svc.Open(bg, OpenInput{Owner: "alice", Project: "demo", SessionID: "sess-1", Title: "small",
		Limits: Limits{MaxMembers: 2, JoinsPerMinute: 3}})
	if err != nil {
		t.Fatal(err)
	}
	// Limits can only be lowered.
	big, _, err := e.svc.Open(bg, OpenInput{Owner: "alice", Project: "demo", SessionID: "sess-1", Limits: Limits{MaxMembers: 1000}})
	if err != nil || big.Limits.MaxMembers != DefaultLimits.MaxMembers {
		t.Fatalf("raising the limit = %+v %v", big.Limits, err)
	}
	for _, n := range []string{"a", "b"} {
		if _, _, err := e.svc.Join(bg, small.ID, smallInvite, "m"+n, "", "ip-"+n); err != nil {
			t.Fatalf("join %s: %v", n, err)
		}
	}
	if _, _, err := e.svc.Join(bg, small.ID, smallInvite, "mc", "", "ip-c"); !errors.Is(err, ErrQuota) {
		t.Fatalf("third member of a 2-member group = %v, want ErrQuota", err)
	}
	// Join attempts are limited per group per minute (3 here) whatever the outcome and whatever the
	// source address; the window passes with time.
	if _, _, err := e.svc.Join(bg, small.ID, smallInvite, "md", "", "ip-d"); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("fourth attempt in the minute = %v, want ErrRateLimited", err)
	}
	e.advance(61 * time.Second)
	if _, _, err := e.svc.Join(bg, small.ID, smallInvite, "md", "", "ip-d"); !errors.Is(err, ErrQuota) {
		t.Fatalf("after the window = %v, want ErrQuota (group still full)", err)
	}
	// The per-address limit holds across names and groups.
	for i := 0; i < DefaultLimits.JoinsPerMinute; i++ {
		if _, _, err := e.svc.Join(bg, g.ID, invite, "x"+string(rune('a'+i)), "", "same-ip"); err != nil {
			t.Fatalf("join %d: %v", i, err)
		}
	}
	if _, _, err := e.svc.Join(bg, g.ID, invite, "overflow", "", "same-ip"); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("same source address = %v, want ErrRateLimited", err)
	}
}

func TestGuestRenewRules(t *testing.T) {
	e := newEnv(t)
	g, invite := e.open("t")
	if g.ExpiresAt-g.CreatedAt != int64(DefaultTTL/time.Second) {
		t.Fatalf("default ttl = %ds", g.ExpiresAt-g.CreatedAt)
	}
	_, tokA := e.join(g, invite, "tom")
	_, tokB := e.join(g, invite, "bob")
	if _, err := e.svc.Renew(bg, g.ID, 8*24*time.Hour, Actor{}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("ttl over 7 days = %v, want ErrInvalidInput", err)
	}
	e.advance(23 * time.Hour)
	got, err := e.svc.Renew(bg, g.ID, 48*time.Hour, Actor{Caller: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	// Renewal sets the expiry to now + ttl; it does not add to the old one.
	if want := e.clock.Load() + int64(48*time.Hour/time.Second); got.ExpiresAt != want {
		t.Fatalf("ExpiresAt = %d, want %d", got.ExpiresAt, want)
	}
	// Every active member sees a system line in its own conversation.
	for _, tok := range []string{tokA, tokB} {
		gg, m := e.auth(g, tok)
		msgs, err := e.svc.List(bg, gg, m.ID, 0, false)
		if err != nil || len(msgs) != 1 || msgs[0].Dir != jobstore.GuestDirSys || !strings.Contains(msgs[0].Text, "2") {
			t.Fatalf("system line for %s = %+v %v", m.Name, msgs, err)
		}
	}
	// The group tells the bound session.
	if bodies := e.mailer.Bodies(); len(bodies) == 0 || !strings.Contains(bodies[len(bodies)-1], "t") {
		t.Fatalf("no renewal notice: %v", bodies)
	}
	// Default ttl (0) is 24h again from now.
	if got, err = e.svc.Renew(bg, g.ID, 0, Actor{}); err != nil || got.ExpiresAt != e.clock.Load()+int64(DefaultTTL/time.Second) {
		t.Fatalf("default renewal = %+v %v", got, err)
	}
	// A group that ended cannot be renewed back to life.
	e.advance(25 * time.Hour)
	if _, err := e.svc.Renew(bg, g.ID, time.Hour, Actor{}); !errors.Is(err, ErrGone) {
		t.Fatalf("renewing an expired group = %v, want ErrGone", err)
	}
	g2, _ := e.open("closed")
	if _, err := e.svc.Close(bg, g2.ID, "done", Actor{}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Renew(bg, g2.ID, time.Hour, Actor{}); !errors.Is(err, ErrGone) {
		t.Fatalf("renewing a closed group = %v, want ErrGone", err)
	}
}

func TestGuestRebind(t *testing.T) {
	e := newEnv(t)
	g, invite := e.open("t")
	e.join(g, invite, "tom")
	if _, err := e.svc.Rebind(bg, g.ID, "sess-other", Actor{Caller: "alice"}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("rebinding to a session the owner does not own = %v, want ErrForbidden", err)
	}
	e.owners.Allow("alice", "sess-2")
	got, err := e.svc.Rebind(bg, g.ID, "sess-2", Actor{Caller: "alice"})
	if err != nil || got.SessionID != "sess-2" {
		t.Fatalf("Rebind = %+v %v", got, err)
	}
	row, _, _ := e.store.GetGuestGroup(g.ID)
	if row.SessionID != "sess-2" {
		t.Fatalf("stored session = %q", row.SessionID)
	}
	// New letters go to the new session.
	_, tok := e.join(g, invite, "bob")
	gg, m := e.auth(g, tok)
	if _, err := e.svc.PostIn(bg, gg, m, "hi", nil); err != nil {
		t.Fatal(err)
	}
	wakes := e.mailer.Wakes()
	last := wakes[len(wakes)-1]
	if last.SessionID != "sess-2" {
		t.Fatalf("wake letter went to %q, want sess-2", last.SessionID)
	}
}

func TestGuestViewTicketIsOneTimeAndExpires(t *testing.T) {
	e := newEnv(t)
	g, invite := e.open("t")
	_, tok := e.join(g, invite, "tom")
	gg, m := e.auth(g, tok)
	ticket, err := e.svc.IssueViewTicket(bg, gg, m)
	if err != nil || !strings.HasPrefix(ticket, PrefixTicket) {
		t.Fatalf("IssueViewTicket = %q %v", ticket, err)
	}
	// The ticket is not a member token and the member token is not a ticket.
	if _, _, err := e.svc.Authenticate(bg, g.ID, ticket); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("a ticket used as a member token = %v", err)
	}
	if _, _, err := e.svc.RedeemViewTicket(bg, g.ID, tok); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("a member token used as a ticket = %v", err)
	}
	// A ticket of one group does not redeem in another.
	g2, _ := e.open("other")
	if _, _, err := e.svc.RedeemViewTicket(bg, g2.ID, ticket); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("redeeming in another group = %v", err)
	}
	// ... and that failed attempt consumed it, so the right group cannot use it either.
	if _, _, err := e.svc.RedeemViewTicket(bg, g.ID, ticket); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("redeeming a consumed ticket = %v", err)
	}
	ticket, _ = e.svc.IssueViewTicket(bg, gg, m)
	member, session, err := e.svc.RedeemViewTicket(bg, g.ID, ticket)
	if err != nil || member.ID != m.ID || session == tok || !strings.HasPrefix(session, PrefixMember) {
		t.Fatalf("RedeemViewTicket = %+v %q %v", member, session, err)
	}
	if _, _, err := e.svc.RedeemViewTicket(bg, g.ID, ticket); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("second redemption = %v, want ErrUnauthorized", err)
	}
	// The session token authenticates as the same member, the member token still works too.
	if _, am, err := e.svc.Authenticate(bg, g.ID, session); err != nil || am.ID != m.ID {
		t.Fatalf("session token = %+v %v", am, err)
	}
	if _, _, err := e.svc.Authenticate(bg, g.ID, tok); err != nil {
		t.Fatalf("member token after a redemption = %v", err)
	}
	// An unredeemed ticket dies after 60 seconds.
	ticket, _ = e.svc.IssueViewTicket(bg, gg, m)
	e.advance(61 * time.Second)
	if _, _, err := e.svc.RedeemViewTicket(bg, g.ID, ticket); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("expired ticket = %v, want ErrUnauthorized", err)
	}
}
