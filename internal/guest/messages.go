package guest

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/inhere/gofer/internal/jobstore"
)

// PostIn stores a visitor's message and wakes the bound session. The message is persisted before
// anything that can fail afterwards (the wake letter): a failed wake is retried by the sweep and
// never costs the visitor their message.
//
// The files must be uploads of this member that no message carries yet; nothing is stored when
// one of them is not (ErrFileInvalid).
func (s *Service) PostIn(ctx context.Context, g Group, m Member, text string, fileIDs []string) (Message, error) {
	if strings.TrimSpace(text) == "" && len(fileIDs) == 0 {
		return Message{}, fmt.Errorf("%w: a message needs text or a file", ErrInvalidInput)
	}
	unlock := s.locks.lock("m:" + g.ID + "|" + m.ID)
	defer unlock()
	row, err := s.liveGroup(g.ID)
	if err != nil {
		return Message{}, err
	}
	if _, err := s.liveMember(g.ID, m.ID); err != nil {
		return Message{}, err
	}
	g = groupOf(row)
	if len(text) > g.Limits.MaxBody {
		return Message{}, fmt.Errorf("%w: a message is at most %d bytes", ErrQuota, g.Limits.MaxBody)
	}
	if !s.rate.allow(g.ID+"|"+m.ID, g.Limits.PerMinute, s.now()) {
		return Message{}, ErrRateLimited
	}
	if err := s.checkMessageQuota(g, m.ID, len(text)); err != nil {
		return Message{}, err
	}
	// The owner and the bound session are judged on every message: a revoked owner or a session
	// that moved away closes the group; a session that ended is a 409 for the visitor.
	if err := s.checkOwner(ctx, g.Owner, g.Project, g.SessionID); err != nil {
		if _, cerr := s.closeGroup(row, "owner_invalid: "+err.Error(), ""); cerr != nil {
			slog.Warn("guest: closing a group of an invalid owner failed", "group", g.ID, "error", cerr)
		}
		return Message{}, ErrGone
	}
	if ok, err := s.sessionDeliverable(ctx, g.SessionID); err != nil {
		return Message{}, err
	} else if !ok {
		s.noticeUnreachable(row)
		return Message{}, ErrSessionUnavailable
	}
	refs, err := s.fileRefs(g.ID, m.ID, false, fileIDs)
	if err != nil {
		return Message{}, err
	}
	hits := s.scanAll(g.ID, text, refs)
	stored, err := s.store.AppendGuestMessage(jobstore.GuestMessage{GroupID: g.ID, MemberID: m.ID, Dir: jobstore.GuestDirIn,
		Body: text, FilesJSON: marshalJSON(refs), Author: m.Name, SecretHit: marshalJSON(hits), CreatedAt: s.now().Unix()}, fileIDs)
	if err != nil {
		if err == jobstore.ErrGuestFileInvalid {
			return Message{}, ErrFileInvalid
		}
		return Message{}, err
	}
	s.hub.notify(hubKey(g.ID, m.ID), hubKey(g.ID, "*"))
	s.wake(ctx, row, m.ID, stored.ID)
	return messageOf(stored), nil
}

func (s *Service) checkMessageQuota(g Group, memberID string, add int) error {
	mu, err := s.store.GuestUsageOf(g.ID, memberID)
	if err != nil {
		return err
	}
	if mu.Messages >= g.Limits.MaxMsgsPerMember || mu.BodyBytes+int64(add) > g.Limits.MaxBodyPerMember {
		return fmt.Errorf("%w: the member's message quota is used up", ErrQuota)
	}
	gu, err := s.store.GuestUsageOf(g.ID, "")
	if err != nil {
		return err
	}
	if gu.BodyBytes+int64(add) > g.Limits.MaxBodyPerGroup {
		return fmt.Errorf("%w: the group's message quota is used up", ErrQuota)
	}
	return nil
}

// PostOut stores the owner side's reply to one member. The text and the attached files are scanned
// for secrets and a match refuses the reply (*SecretError, rule names only) — there is no way to
// force it through; a person rewrites the text. The member must still be active.
func (s *Service) PostOut(ctx context.Context, g Group, memberID, text string, fileIDs []string, by Actor) (Message, error) {
	if strings.TrimSpace(text) == "" && len(fileIDs) == 0 {
		return Message{}, fmt.Errorf("%w: a reply needs text or a file", ErrInvalidInput)
	}
	unlock := s.locks.lock("m:" + g.ID + "|" + memberID)
	defer unlock()
	row, err := s.liveGroup(g.ID)
	if err != nil {
		return Message{}, err
	}
	if _, err := s.liveMember(g.ID, memberID); err != nil {
		return Message{}, err
	}
	g = groupOf(row)
	if len(text) > g.Limits.MaxBody {
		return Message{}, fmt.Errorf("%w: a message is at most %d bytes", ErrQuota, g.Limits.MaxBody)
	}
	if err := s.checkMessageQuota(g, memberID, len(text)); err != nil {
		return Message{}, err
	}
	refs, err := s.fileRefs(g.ID, memberID, true, fileIDs)
	if err != nil {
		return Message{}, err
	}
	if hits := s.scanAll(g.ID, text, refs); len(hits) > 0 {
		s.event(g.ID, memberID, "secret_refused", strings.Join(hits, ","), by.Caller, "")
		return Message{}, &SecretError{Rules: hits}
	}
	stored, err := s.store.AppendGuestMessage(jobstore.GuestMessage{GroupID: g.ID, MemberID: memberID, Dir: jobstore.GuestDirOut,
		Body: text, FilesJSON: marshalJSON(refs), Author: by.Caller, Woken: true, CreatedAt: s.now().Unix()}, fileIDs)
	if err != nil {
		if err == jobstore.ErrGuestFileInvalid {
			return Message{}, ErrFileInvalid
		}
		return Message{}, err
	}
	s.event(g.ID, memberID, "reply", fmt.Sprintf("msg=%d", stored.ID), by.Caller, "")
	s.hub.notify(hubKey(g.ID, memberID), hubKey(g.ID, "*"))
	return messageOf(stored), nil
}

// maxList is the most messages one List / Wait call returns.
const maxList = 200

// List returns a member's conversation after the message id `after`, oldest first. memberID "" is
// the owner side reading every member; unreadOnly keeps the visitors' messages the owner side
// has not read. Visitors call it with their own member id and never get another's.
func (s *Service) List(ctx context.Context, g Group, memberID string, after int64, unreadOnly bool) ([]Message, error) {
	rows, err := s.store.ListGuestMessages(g.ID, memberID, after, unreadOnly, maxList)
	if err != nil {
		return nil, err
	}
	out := make([]Message, 0, len(rows))
	for _, r := range rows {
		out = append(out, messageOf(r))
	}
	return out, nil
}

// MarkRead stamps the visitors' messages up to id upTo (0 = all) of one member (or every member
// when memberID is "") as read by the owner side. It returns how many it stamped.
func (s *Service) MarkRead(ctx context.Context, g Group, memberID string, upTo int64) (int64, error) {
	n, err := s.store.MarkGuestMessagesRead(g.ID, memberID, upTo, s.now().Unix())
	if err == nil && n > 0 {
		s.hub.notify(hubKey(g.ID, "*"))
	}
	return n, err
}

// Wait is the visitor's long poll: it returns the member's messages after `after` as soon as there
// are any, waiting up to d (at most MaxWait) for them. State is checked before every return, so a
// closed group, a kicked or departed member ends the wait with ErrGone. It holds one of the
// member's poll slots while it waits (ErrRateLimited above the quota).
func (s *Service) Wait(ctx context.Context, g Group, memberID string, after int64, d time.Duration) ([]Message, error) {
	release, err := s.hub.acquire(g.ID, memberID, ConnPoll, g.Limits)
	if err != nil {
		return nil, err
	}
	defer release()
	return s.wait(ctx, g, memberID, after, d)
}

// WaitOwner is the owner side's long poll over one member's conversation (memberID != "") or the
// whole group (""): new messages in either direction. The slot quota is per caller per group.
func (s *Service) WaitOwner(ctx context.Context, g Group, caller, memberID string, after int64, unreadOnly bool, d time.Duration) ([]Message, error) {
	release, err := s.hub.acquireOwner(g.ID, caller, g.Limits.OwnerPollsPerGroup)
	if err != nil {
		return nil, err
	}
	defer release()
	key := "*"
	if memberID != "" {
		key = memberID
	}
	return s.waitKey(ctx, g.ID, memberID, key, after, unreadOnly, d)
}

func (s *Service) wait(ctx context.Context, g Group, memberID string, after int64, d time.Duration) ([]Message, error) {
	return s.waitKey(ctx, g.ID, memberID, memberID, after, false, d)
}

func (s *Service) waitKey(ctx context.Context, groupID, memberID, key string, after int64, unreadOnly bool, d time.Duration) ([]Message, error) {
	if d > MaxWait {
		d = MaxWait
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	for {
		// Take the channel before looking, so a message stored in between still wakes us.
		ch := s.hub.watch(hubKey(groupID, key))
		if _, err := s.liveGroup(groupID); err != nil {
			return nil, err
		}
		if memberID != "" {
			if _, err := s.liveMember(groupID, memberID); err != nil {
				return nil, err
			}
		}
		rows, err := s.store.ListGuestMessages(groupID, memberID, after, unreadOnly, maxList)
		if err != nil {
			return nil, err
		}
		if len(rows) > 0 {
			out := make([]Message, 0, len(rows))
			for _, r := range rows {
				out = append(out, messageOf(r))
			}
			return out, nil
		}
		select {
		case <-ch:
		case <-timer.C:
			return []Message{}, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// Socket is a visitor's push connection (the CLI's websocket): it holds the member's one socket
// slot until Close. Next blocks until there are messages after `after`, the context ends, or the
// group / member is gone (ErrGone).
type Socket struct {
	s       *Service
	g       Group
	member  string
	release func()
}

// OpenSocket takes the member's websocket slot.
func (s *Service) OpenSocket(ctx context.Context, g Group, memberID string) (*Socket, error) {
	release, err := s.hub.acquire(g.ID, memberID, ConnSocket, g.Limits)
	if err != nil {
		return nil, err
	}
	return &Socket{s: s, g: g, member: memberID, release: release}, nil
}

// Next returns the next messages after id `after` (waiting as long as it takes).
func (k *Socket) Next(ctx context.Context, after int64) ([]Message, error) {
	for {
		msgs, err := k.s.wait(ctx, k.g, k.member, after, MaxWait)
		if err != nil || len(msgs) > 0 {
			return msgs, err
		}
	}
}

// Close releases the slot.
func (k *Socket) Close() { k.release() }

func marshalJSON(v any) string {
	switch x := v.(type) {
	case []FileRef:
		if len(x) == 0 {
			return ""
		}
	case []string:
		if len(x) == 0 {
			return ""
		}
	}
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return string(b)
}

// scanAll runs the secret scanner over the text and the stored bytes of the attached files and
// returns the distinct rule names that matched (empty without a scanner).
func (s *Service) scanAll(groupID, text string, refs []FileRef) []string {
	if s.scan == nil {
		return nil
	}
	seen := map[string]bool{}
	var hits []string
	add := func(rules []string) {
		for _, r := range rules {
			if !seen[r] {
				seen[r] = true
				hits = append(hits, r)
			}
		}
	}
	add(s.scan(text))
	for _, f := range refs {
		if b, err := s.readFile(groupID, f.ID); err == nil && utf8.Valid(b) {
			add(s.scan(string(b)))
		}
	}
	return hits
}

func (s *Service) sessionDeliverable(ctx context.Context, sessionID string) (bool, error) {
	o, _ := s.ownerChecker()
	return o.SessionDeliverable(ctx, sessionID)
}
