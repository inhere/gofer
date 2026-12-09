package guest

import (
	"context"
	"log/slog"
	"strings"
	"unicode/utf8"

	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/mail"
)

// Wake letter sizes. The letter is a reminder with a short excerpt; the full text is read with
// gofer guest show. The whole body stays within mail.GuestLetterMaxBytes.
const (
	wakeExcerptRunes = 2000
	wakeExcerptBytes = 2200
	wakeFileNames    = 8
)

func (s *Service) text(key string, args ...any) string { return i18n.T(s.language(), key, args...) }

// notifyOwner sends a notice of the group (join, renewal, end, unreachable session) to the bound
// session. A failure is logged only: the notice is a courtesy and the group state is already
// changed.
func (s *Service) notifyOwner(g jobstore.GuestGroup, memberID, body string) {
	if s.mailer == nil || g.SessionID == "" {
		return
	}
	if len(body) > mail.GuestLetterMaxBytes {
		body = clip(body, mail.GuestLetterMaxBytes)
	}
	if _, err := s.mailer.SendGuestLetter(mail.GuestLetter{GroupID: g.ID, MemberID: memberID, Owner: g.Owner,
		Project: g.Project, SessionID: g.SessionID, Body: body}); err != nil {
		slog.Warn("guest: sending a group notice failed", "group", g.ID, "error", err)
	}
}

// noticeUnreachable tells the owner side the bound session cannot take letters, at most once per
// UnreachableNoticeEvery per group.
func (s *Service) noticeUnreachable(g jobstore.GuestGroup) {
	now := s.now()
	if g.NoticeAt > 0 && now.Sub(timeOf(g.NoticeAt)) < UnreachableNoticeEvery {
		return
	}
	if err := s.store.SetGuestGroupNotice(g.ID, now.Unix()); err != nil {
		slog.Warn("guest: stamping the unreachable notice failed", "group", g.ID, "error", err)
		return
	}
	s.notifyOwner(g, "", s.text("guest.notice.unreachable", "title", EscapeTags(g.Title), "group", g.ID))
}

// wake sends the reminder for a member's new message unless one is already on its way.
func (s *Service) wake(ctx context.Context, g jobstore.GuestGroup, memberID string, upTo int64) {
	unlock := s.locks.lock("w:" + g.ID + "|" + memberID)
	defer unlock()
	s.wakeLocked(ctx, g, memberID, upTo)
}

// wakeLocked: a member has at most one wake letter in flight (pending or being delivered). While
// one is, new messages only add to the unread count the visitor's next read shows; their wake
// state is "covered". A failed send leaves woken=0 for the sweep to retry.
func (s *Service) wakeLocked(ctx context.Context, g jobstore.GuestGroup, memberID string, upTo int64) {
	if s.mailer == nil {
		return
	}
	fromID := mail.GuestLetterID(g.ID, memberID)
	inflight, err := s.store.GuestMailInFlight(fromID)
	if err != nil {
		slog.Warn("guest: checking wake letters in flight failed", "group", g.ID, "member", memberID, "error", err)
		return
	}
	if inflight > 0 {
		if err := s.store.SetGuestMessagesWoken(g.ID, memberID, upTo); err != nil {
			slog.Warn("guest: marking messages woken failed", "group", g.ID, "error", err)
		}
		return
	}
	m, ok, err := s.store.GetGuestMember(g.ID, memberID)
	if err != nil || !ok {
		return
	}
	unread, err := s.store.ListGuestMessages(g.ID, memberID, 0, true, 0)
	if err != nil || len(unread) == 0 {
		return
	}
	last := unread[len(unread)-1]
	body := s.wakeBody(g, m, len(unread), last)
	if _, err := s.mailer.SendGuestLetter(mail.GuestLetter{GroupID: g.ID, MemberID: memberID, Owner: g.Owner,
		Project: g.Project, SessionID: g.SessionID, Body: body}); err != nil {
		slog.Warn("guest: sending the wake letter failed; the sweep retries", "group", g.ID, "member", memberID, "error", err)
		return
	}
	if err := s.store.SetGuestMessagesWoken(g.ID, memberID, last.ID); err != nil {
		slog.Warn("guest: marking messages woken failed", "group", g.ID, "error", err)
	}
}

// wakeBody renders the reminder. Everything a visitor chose (name, excerpt, attachment names) is
// escaped with EscapeTags; the group title too, as it is displayed next to them.
func (s *Service) wakeBody(g jobstore.GuestGroup, m jobstore.GuestMember, count int, last jobstore.GuestMessage) string {
	lang := s.language()
	ref := g.ID + "/" + m.Name
	var files []string
	for _, f := range messageOf(last).Files {
		if len(files) == wakeFileNames {
			break
		}
		files = append(files, EscapeTags(f.Name))
	}
	excerpt := excerptOf(last.Body, wakeExcerptRunes, wakeExcerptBytes)
	build := func(excerpt string) string {
		var b strings.Builder
		b.WriteString(i18n.T(lang, "guest.wake.notice"))
		b.WriteString("\n" + i18n.T(lang, "guest.wake.unread", "name", EscapeTags(m.Name), "title", EscapeTags(g.Title), "count", count))
		if excerpt != "" {
			b.WriteString("\n" + i18n.T(lang, "guest.wake.latest") + EscapeTags(excerpt))
		}
		if len(files) > 0 {
			b.WriteString("\n" + i18n.T(lang, "guest.wake.files", "names", strings.Join(files, ", ")))
		}
		b.WriteString("\n" + i18n.T(lang, "guest.wake.read", "ref", ref))
		b.WriteString("\n" + i18n.T(lang, "guest.wake.reply", "ref", ref))
		return b.String()
	}
	body := build(excerpt)
	for len(body) > mail.GuestLetterMaxBytes && excerpt != "" {
		excerpt = excerptOf(excerpt, utf8.RuneCountInString(excerpt)*8/10, len(excerpt)*8/10)
		body = build(excerpt)
	}
	if len(body) > mail.GuestLetterMaxBytes {
		body = clip(body, mail.GuestLetterMaxBytes)
	}
	return body
}

// excerptOf is the first maxRunes runes of text (and at most maxBytes bytes), on one line.
func excerptOf(text string, maxRunes, maxBytes int) string {
	text = strings.Join(strings.Fields(text), " ")
	if utf8.RuneCountInString(text) > maxRunes {
		text = string([]rune(text)[:maxRunes]) + "…"
	}
	if len(text) > maxBytes {
		text = clip(text, maxBytes) + "…"
	}
	return text
}
