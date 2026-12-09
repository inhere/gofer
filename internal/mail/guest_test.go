package mail

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/inhere/gofer/internal/jobstore"
)

// The guest origin (design 2026-12-09-guest-chat): a from-only kind for the wake letters and
// notices of a guest group. The tests below pin what makes it different from the other origins.

func (f *fixture) guestLetter(t *testing.T, member, body string) jobstore.Mail {
	t.Helper()
	m, err := f.svc.SendGuestLetter(GuestLetter{GroupID: "gg-1", MemberID: member, Owner: "carol", Project: "demo",
		SessionID: "sess-suga", Body: body})
	if err != nil {
		t.Fatalf("SendGuestLetter: %v", err)
	}
	return m
}

func TestGuestLetterIsStampedFromTheGuestOnBehalfOfTheOwner(t *testing.T) {
	f := newFixture(t)
	f.sessionSeenAt(t, "sess-suga", "suga", jobstore.SessionRunning, time.Minute)
	m := f.guestLetter(t, "gm-1", "tom has 1 unread")
	if m.FromKind != jobstore.MailKindGuest || m.FromID != "gg-1/gm-1" || m.FromCaller != "carol" ||
		m.ToKind != jobstore.MailKindSession || m.ToID != "sess-suga" || m.ToAddress != "session:sess-suga" || m.Urgent {
		t.Fatalf("guest letter = %+v", m)
	}
	notice := f.guestLetter(t, "", "group renewed")
	if notice.FromID != "gg-1/-" {
		t.Fatalf("a notice of the group is from %q, want gg-1/-", notice.FromID)
	}
	// It reads as a guest everywhere a sender is displayed or grouped.
	if got := OriginOf(m).Display(); !strings.Contains(got, "gg-1/gm-1") {
		t.Fatalf("display = %q", got)
	}
	if got := AddressOf(m.FromKind, m.FromID, m.FromCaller); got != "guest:gg-1/gm-1" {
		t.Fatalf("AddressOf = %q, want guest:gg-1/gm-1", got)
	}
}

// TestGuestIsNeverARecipient: guest is a from kind only — no address, no to_kind, no reply.
func TestGuestIsNeverARecipient(t *testing.T) {
	f := newFixture(t)
	for _, to := range []string{"guest:gg-1/gm-1", "GUEST:gg-1/gm-1", "guest:"} {
		if _, err := ParseAddress(to); !errors.Is(err, ErrInvalidAddress) || !strings.Contains(err.Error(), "gofer guest reply") {
			t.Errorf("ParseAddress(%q) = %v, want ErrInvalidAddress pointing at gofer guest reply", to, err)
		}
		if _, err := f.svc.Send(SendInput{To: to, Body: "x", Origin: callerOrigin()}); !errors.Is(err, ErrInvalidAddress) {
			t.Errorf("Send to %q = %v, want ErrInvalidAddress", to, err)
		}
	}
	// The store refuses a row addressed to a guest too.
	_, err := f.store.InsertMail(jobstore.MailInput{FromKind: jobstore.MailKindCaller, FromCaller: "alice",
		ToKind: jobstore.MailKindGuest, ToID: "gg-1/gm-1", Body: "x"})
	if !errors.Is(err, jobstore.ErrMailInvalid) {
		t.Fatalf("InsertMail to_kind guest = %v, want ErrMailInvalid", err)
	}
	// A guest sender needs its id and the owner behind it.
	for _, in := range []Origin{{Kind: jobstore.MailKindGuest, Caller: "carol"}, {Kind: jobstore.MailKindGuest, ID: "gg-1/gm-1"}} {
		if _, err := in.Validate(); !errors.Is(err, ErrInvalidOrigin) {
			t.Errorf("Origin %+v = %v, want ErrInvalidOrigin", in, err)
		}
	}
	if _, err := f.store.InsertMail(jobstore.MailInput{FromKind: jobstore.MailKindGuest, FromID: "gg-1/gm-1",
		ToKind: jobstore.MailKindSession, ToID: "sess-suga", Body: "x"}); !errors.Is(err, jobstore.ErrMailInvalid) {
		t.Fatalf("a guest letter without a caller = %v, want ErrMailInvalid", err)
	}
}

func TestReplyToAGuestLetterIsRefusedWithAHint(t *testing.T) {
	f := newFixture(t)
	f.sessionSeenAt(t, "sess-suga", "suga", jobstore.SessionRunning, time.Minute)
	m := f.guestLetter(t, "gm-1", "tom has 1 unread")
	_, err := f.svc.Reply(ReplyInput{ID: m.ID, Body: "ok", Origin: callerOrigin()})
	if !errors.Is(err, ErrNotAnswerable) || !strings.Contains(err.Error(), "gofer guest reply") {
		t.Fatalf("Reply = %v, want ErrNotAnswerable with the gofer guest reply hint", err)
	}
	// Nothing was written: the original is still unanswered and there is no answer row.
	if got := f.mailState(t, m.ID); got.State == jobstore.MailAnswered {
		t.Fatalf("the guest letter was marked answered: %+v", got)
	}
	if rows, _ := f.store.ListMail(jobstore.ListMailOpts{ReplyTo: m.ID}); len(rows) != 0 {
		t.Fatalf("answers = %+v", rows)
	}
}

// TestGuestLetterOverdueIsVoidedQuietly: a wake letter nobody read in time disappears — no
// capture-box item, no transition report to the observers, no bounce — because the visitor's
// messages are kept in the guest tables and the next read picks them up.
func TestGuestLetterOverdueIsVoidedQuietly(t *testing.T) {
	f := newFixture(t)
	f.sessionSeenAt(t, "sess-suga", "suga", jobstore.SessionOffline, time.Hour)
	var reported atomic.Int64
	f.store.SetMailStateHook(func(_, next jobstore.Mail) {
		if next.FromKind == jobstore.MailKindGuest {
			reported.Add(1)
		}
	})
	g := f.guestLetter(t, "gm-1", "tom has 1 unread")
	// An ordinary letter that expires in the same sweep still goes the usual way (held + capture).
	plain := f.send(t, "session:sess-suga", "ordinary", false)
	f.now = f.now.Add(25 * time.Hour)
	d, _, _ := newDeliverer(f)
	d.Tick(context.Background())

	got := f.mailState(t, g.ID)
	if got.State != jobstore.MailExpired || got.CaptureItemID != "" {
		t.Fatalf("guest letter after the deadline = %+v, want expired with no capture item", got)
	}
	if n := reported.Load(); n != 0 {
		t.Fatalf("%d transition reports for the guest letter, want none", n)
	}
	rows, err := f.store.ListMail(jobstore.ListMailOpts{FromKind: jobstore.MailKindGofer})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if strings.Contains(r.Body, "gg-1") || r.ToKind == jobstore.MailKindGuest {
			t.Fatalf("a bounce for the guest letter: %+v", r)
		}
	}
	if p := f.mailState(t, plain.ID); p.State != jobstore.MailHeld || p.CaptureItemID == "" {
		t.Fatalf("an ordinary overdue letter = %+v, want held with a capture item", p)
	}
}

func TestGuestLetterIsNeverBouncedNorCaptured(t *testing.T) {
	f := newFixture(t)
	f.sessionSeenAt(t, "sess-suga", "suga", jobstore.SessionRunning, time.Minute)
	m := f.guestLetter(t, "gm-1", "tom has 1 unread")
	if _, ok, err := f.svc.Bounce(m, "x", ""); err != nil || ok {
		t.Fatalf("Bounce(guest letter) = %v %v, want nothing written", ok, err)
	}
	held, ok, err := f.svc.HoldLetter(m.ID, "a hold")
	if err != nil || !ok || held.State != jobstore.MailHeld || held.CaptureItemID != "" {
		t.Fatalf("HoldLetter = %+v %v %v, want held without a capture item", held, ok, err)
	}
	if rows, _ := f.store.ListMail(jobstore.ListMailOpts{FromKind: jobstore.MailKindGofer}); len(rows) != 0 {
		t.Fatalf("a bounce was written: %+v", rows)
	}
}

// TestGuestLettersHaveTheirOwnSizeAndRateRules: not the mailbox's 10/minute and 32 KB, and not at
// the expense of anybody else's allowance.
func TestGuestLettersHaveTheirOwnSizeAndRateRules(t *testing.T) {
	f := newFixture(t)
	f.sessionSeenAt(t, "sess-suga", "suga", jobstore.SessionRunning, time.Minute)
	f.svc.Limits.MaxBodyBytes = 1024 // the guest ceiling replaces it for this origin
	for i := 0; i < 3*f.svc.Limits.PerMinute; i++ {
		f.guestLetter(t, "gm-1", "tom has unread")
	}
	if _, err := f.svc.SendGuestLetter(GuestLetter{GroupID: "gg-1", MemberID: "gm-1", Owner: "carol", SessionID: "sess-suga",
		Body: strings.Repeat("x", GuestLetterMaxBytes+1)}); !errors.Is(err, ErrMailTooLong) {
		t.Fatalf("a body over the guest ceiling = %v, want ErrMailTooLong", err)
	}
	f.guestLetter(t, "gm-1", strings.Repeat("x", 2000)) // over the mailbox's 1024 here, within the guest ceiling
	// The owner's own allowance as an ordinary sender is untouched by the guest letters sent for them.
	for i := 0; i < f.svc.Limits.PerMinute; i++ {
		if _, err := f.svc.Send(SendInput{To: "session:sess-suga", Body: "mine", Origin: Origin{Kind: jobstore.MailKindCaller, Caller: "carol"}}); err != nil {
			t.Fatalf("letter %d of carol: %v", i, err)
		}
	}
	if _, err := f.svc.Send(SendInput{To: "session:sess-suga", Body: "one more", Origin: Origin{Kind: jobstore.MailKindCaller, Caller: "carol"}}); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("carol's own limit = %v, want ErrRateLimited at the usual ceiling", err)
	}
}

// TestGuestLetterCarriesTheOwnerAsCeilingOwner: the delivery of a guest letter and its wake run
// for the caller that opened the group (from_caller), not for the session's owner and not for
// nobody — so a deployment that restricts callers can still deliver it (sessionrelay refuses a
// delivery without an owner while callers are restricted).
func TestGuestLetterCarriesTheOwnerAsCeilingOwner(t *testing.T) {
	f := newFixture(t) // sessions are owned by alice; the group's owner is carol
	f.sessionSeenAt(t, "sess-suga", "suga", jobstore.SessionRunning, time.Minute)
	f.guestLetter(t, "gm-1", "tom has 1 unread")
	d, snd, _ := newDeliverer(f)
	d.Tick(context.Background())
	if _, l := snd.counts(); l != 1 {
		t.Fatalf("letters=%d, want 1", l)
	}
	if len(snd.letterOrigins) != 1 || snd.letterOrigins[0] != "carol" {
		t.Fatalf("letter origins = %v, want [carol]", snd.letterOrigins)
	}

	f2 := newFixture(t)
	f2.sessionSeenAt(t, "sess-suga", "claude", jobstore.SessionIdle, 10*time.Minute)
	f2.guestLetter(t, "gm-1", "tom has 1 unread")
	d2, snd2, _ := newDeliverer(f2)
	d2.Tick(context.Background())
	if len(snd2.wakeOrigins) != 1 || snd2.wakeOrigins[0] != "carol" {
		t.Fatalf("wake origins = %v, want [carol]", snd2.wakeOrigins)
	}
	got := d2.letterOrigin(jobstore.Mail{FromKind: jobstore.MailKindGuest, FromID: "gg-1/gm-1", FromCaller: "carol"})
	if got != "carol" {
		t.Fatalf("letterOrigin = %q, want carol", got)
	}
}
