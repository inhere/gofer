package guest

import (
	"context"
	"sync"
	"time"
)

// tickets are the one-time view tickets (gv_): a visitor CLI trades its member token for a ticket
// that is valid for ViewTicketTTL, and the visitor page redeems it once for a session token of its
// own — so the member token itself never goes into a browser address. They live in memory: a
// restart only means the visitor asks for a new one.
type tickets struct {
	mu  sync.Mutex
	now func() time.Time
	m   map[string]ticket // by hash
}

type ticket struct {
	group, member string
	until         time.Time
}

func newTickets(now func() time.Time) *tickets { return &tickets{now: now, m: map[string]ticket{}} }

func (t *tickets) issue(group, member string) string {
	plain, hash := NewToken(PrefixTicket)
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()
	for k, v := range t.m {
		if now.After(v.until) {
			delete(t.m, k)
		}
	}
	t.m[hash] = ticket{group: group, member: member, until: now.Add(ViewTicketTTL)}
	return plain
}

// redeem consumes a ticket: it works once, within its lifetime, for the named group only.
func (t *tickets) redeem(group, plain string) (member string, ok bool) {
	hash := HashToken(plain)
	t.mu.Lock()
	defer t.mu.Unlock()
	v, found := t.m[hash]
	if !found {
		return "", false
	}
	delete(t.m, hash)
	if t.now().After(v.until) || v.group != group {
		return "", false
	}
	return v.member, true
}

// IssueViewTicket returns a 60-second, one-time ticket for the authenticated member.
func (s *Service) IssueViewTicket(ctx context.Context, g Group, m Member) (string, error) {
	if _, err := s.liveGroup(g.ID); err != nil {
		return "", err
	}
	if _, err := s.liveMember(g.ID, m.ID); err != nil {
		return "", err
	}
	return s.tickets.issue(g.ID, m.ID), nil
}

// RedeemViewTicket exchanges a ticket for a session token of the member (prefix gm_, accepted by
// Authenticate like the member token and replaced by the next redemption; the member token itself
// is untouched). A ticket works once.
func (s *Service) RedeemViewTicket(ctx context.Context, groupID, ticket string) (Member, string, error) {
	memberID, ok := s.tickets.redeem(groupID, ticket)
	if !ok || len(ticket) < len(PrefixTicket) || ticket[:len(PrefixTicket)] != PrefixTicket {
		return Member{}, "", ErrUnauthorized
	}
	if _, err := s.liveGroup(groupID); err != nil {
		return Member{}, "", err
	}
	row, err := s.liveMember(groupID, memberID)
	if err != nil {
		return Member{}, "", err
	}
	plain, hash := NewToken(PrefixMember)
	if _, err := s.store.SetGuestMemberViewHash(groupID, row.ID, hash); err != nil {
		return Member{}, "", err
	}
	s.event(groupID, row.ID, "view_session", "", "", "")
	return memberOf(row), plain, nil
}
