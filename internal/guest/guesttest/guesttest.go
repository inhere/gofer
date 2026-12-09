// Package guesttest holds the test doubles of the guest package's seams, shared by its own tests
// and the entry layers' (httpapi, serve).
package guesttest

import (
	"context"
	"errors"
	"strings"
	"sync"

	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/mail"
)

// Owners is an OwnerChecker whose answers a test sets. A (owner, session) pair is valid only when
// Allow was called for it; Dead lists the sessions that cannot take a letter.
type Owners struct {
	mu    sync.Mutex
	allow map[string]bool
	dead  map[string]bool
}

func key(owner, session string) string { return owner + "\x00" + session }

// NewOwners returns an empty checker (nobody owns anything).
func NewOwners() *Owners { return &Owners{allow: map[string]bool{}, dead: map[string]bool{}} }

// Allow records that owner owns session.
func (o *Owners) Allow(owner, session string) *Owners {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.allow[key(owner, session)] = true
	return o
}

// Revoke withdraws the right of owner over session.
func (o *Owners) Revoke(owner, session string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	delete(o.allow, key(owner, session))
}

// SetDead marks the session as ended (or alive again).
func (o *Owners) SetDead(session string, dead bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.dead[session] = dead
}

// CheckOwner implements guest.OwnerChecker.
func (o *Owners) CheckOwner(_ context.Context, owner, _ string, session string) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.allow[key(owner, session)] {
		return errors.New("owner does not own the session")
	}
	return nil
}

// SessionDeliverable implements guest.OwnerChecker.
func (o *Owners) SessionDeliverable(_ context.Context, session string) (bool, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return !o.dead[session], nil
}

// Mailer is a guest.Mailer that records the letters (and can be told to fail). Without Store the
// letters are only recorded; with Store they are also written as pending mail rows from a guest
// sender, which is what the in-flight rule looks at.
type Mailer struct {
	mu      sync.Mutex
	Store   *jobstore.Store
	Sent    []mail.GuestLetter
	Fail    error
	Letters []jobstore.Mail
}

// SendGuestLetter implements guest.Mailer.
func (m *Mailer) SendGuestLetter(l mail.GuestLetter) (jobstore.Mail, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Fail != nil {
		return jobstore.Mail{}, m.Fail
	}
	m.Sent = append(m.Sent, l)
	if m.Store == nil {
		return jobstore.Mail{}, nil
	}
	row, err := m.Store.InsertMail(jobstore.MailInput{FromKind: jobstore.MailKindGuest, FromID: mail.GuestLetterID(l.GroupID, l.MemberID),
		FromCaller: l.Owner, ToAddress: "session:" + l.SessionID, ToKind: jobstore.MailKindSession, ToID: l.SessionID, Body: l.Body})
	if err == nil {
		m.Letters = append(m.Letters, row)
	}
	return row, err
}

// Bodies returns the bodies of the letters sent so far.
func (m *Mailer) Bodies() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]string, len(m.Sent))
	for i, l := range m.Sent {
		out[i] = l.Body
	}
	return out
}

// Wakes returns the wake letters sent so far (the ones about a member), leaving out the notices of
// the group itself (join, renewal, end).
func (m *Mailer) Wakes() []mail.GuestLetter {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []mail.GuestLetter
	for _, l := range m.Sent {
		if l.MemberID != "" {
			out = append(out, l)
		}
	}
	return out
}

// WakeRows returns the stored mail rows of the wake letters (only with a Store).
func (m *Mailer) WakeRows() []jobstore.Mail {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []jobstore.Mail
	for _, r := range m.Letters {
		if !strings.HasSuffix(r.FromID, "/-") {
			out = append(out, r)
		}
	}
	return out
}
