package guest

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/jobstore"
)

// Config assembles a Service. Store and Owners are required; Mailer nil sends no letters (tests,
// and a process that cannot reach the mailbox); Dir is the data directory the attachment tree
// <Dir>/guest/<group>/ lives under.
type Config struct {
	Store     *jobstore.Store
	Mailer    Mailer
	Owners    OwnerChecker
	Dir       string
	Retention time.Duration
	Scan      SecretScanner
	Lang      func() i18n.Lang
	Now       func() time.Time
}

// MaxTitleRunes is the longest group title.
const MaxTitleRunes = 100

// Service is the guest chat's domain service. Methods are safe for concurrent use.
type Service struct {
	store     *jobstore.Store
	mailer    Mailer
	owners    atomic.Pointer[OwnerChecker]
	dir       string
	retention atomic.Int64 // time.Duration
	scan      SecretScanner
	lang      func() i18n.Lang
	now       func() time.Time

	hub     *hub
	locks   *keyed
	rate    *limiter // messages per member
	joinRL  *limiter // joins per group / per source address
	tickets *tickets
}

// New builds the service.
func New(cfg Config) *Service {
	s := &Service{store: cfg.Store, mailer: cfg.Mailer, dir: cfg.Dir,
		scan: cfg.Scan, lang: cfg.Lang, now: cfg.Now,
		hub: newHub(), locks: newKeyed(), rate: newLimiter(time.Minute), joinRL: newLimiter(time.Minute)}
	s.SetOwners(cfg.Owners)
	s.SetRetention(cfg.Retention)
	if s.now == nil {
		s.now = time.Now
	}
	s.tickets = newTickets(s.now)
	return s
}

// SetOwners installs the entry layer's owner judgement (nil removes it). Until one is installed
// the service fails closed: nothing can be opened or posted, and the sweep leaves groups alone.
func (s *Service) SetOwners(o OwnerChecker) {
	if o == nil {
		s.owners.Store(nil)
		return
	}
	s.owners.Store(&o)
}

// SetRetention changes how long an ended group is kept (<= 0: the 30 day default).
func (s *Service) SetRetention(d time.Duration) {
	if d <= 0 {
		d = 30 * 24 * time.Hour
	}
	s.retention.Store(int64(d))
}

// ownerChecker is the installed checker, or one that refuses everything.
func (s *Service) ownerChecker() (OwnerChecker, bool) {
	if p := s.owners.Load(); p != nil {
		return *p, true
	}
	return unwiredOwners{}, false
}

type unwiredOwners struct{}

func (unwiredOwners) CheckOwner(context.Context, string, string, string) error {
	return errors.New("the owner checker is not wired")
}

func (unwiredOwners) SessionDeliverable(context.Context, string) (bool, error) { return false, nil }

func (s *Service) language() i18n.Lang {
	if s.lang != nil {
		return i18n.Resolve(s.lang())
	}
	return i18n.Default
}

func (s *Service) filesDir(groupID string) string { return filepath.Join(s.dir, "guest", groupID) }

func (s *Service) event(groupID, memberID, kind, detail, actor, ip string) {
	if err := s.store.AddGuestEvent(jobstore.GuestEvent{GroupID: groupID, MemberID: memberID, Kind: kind,
		Detail: detail, Actor: actor, IP: ip, At: s.now().Unix()}); err != nil {
		slog.Warn("guest: audit event failed", "group", groupID, "kind", kind, "error", err)
	}
}

// loadGroup reads a group by id (ErrNotFound when missing).
func (s *Service) loadGroup(id string) (jobstore.GuestGroup, error) {
	g, ok, err := s.store.GetGuestGroup(id)
	if err != nil {
		return jobstore.GuestGroup{}, err
	}
	if !ok {
		return jobstore.GuestGroup{}, ErrNotFound
	}
	return g, nil
}

// liveGroup is loadGroup that also requires the group to take traffic now (open, not expired):
// ErrGone otherwise.
func (s *Service) liveGroup(id string) (jobstore.GuestGroup, error) {
	g, err := s.loadGroup(id)
	if err != nil {
		return g, err
	}
	if g.Status != jobstore.GuestGroupOpen || s.now().Unix() >= g.ExpiresAt {
		return g, ErrGone
	}
	return g, nil
}

// liveMember is a group's member that is still active: ErrNotFound when missing, ErrGone when it
// left or was kicked.
func (s *Service) liveMember(groupID, memberID string) (jobstore.GuestMember, error) {
	m, ok, err := s.store.GetGuestMember(groupID, memberID)
	if err != nil {
		return m, err
	}
	if !ok {
		return m, ErrNotFound
	}
	if m.Status != jobstore.GuestMemberActive {
		return m, ErrGone
	}
	return m, nil
}

// Open creates a group bound to the owner's session and returns it with the invite token, which
// is shown once (ResetInvite issues a new one and voids this).
func (s *Service) Open(ctx context.Context, in OpenInput) (Group, string, error) {
	in.Title = strings.TrimSpace(in.Title)
	if in.Owner == "" || in.SessionID == "" || in.Project == "" {
		return Group{}, "", fmt.Errorf("%w: owner, project and session are required", ErrInvalidInput)
	}
	if utf8.RuneCountInString(in.Title) > MaxTitleRunes {
		return Group{}, "", fmt.Errorf("%w: title is at most %d characters", ErrInvalidInput, MaxTitleRunes)
	}
	if in.TTL < 0 || in.TTL > MaxTTL {
		return Group{}, "", fmt.Errorf("%w: ttl is at most %s", ErrInvalidInput, MaxTTL)
	}
	if in.TTL == 0 {
		in.TTL = DefaultTTL
	}
	if err := s.checkOwner(ctx, in.Owner, in.Project, in.SessionID); err != nil {
		return Group{}, "", fmt.Errorf("%w: %v", ErrForbidden, err)
	}
	plain, hash := NewToken(PrefixInvite)
	now := s.now().Unix()
	row, err := s.store.InsertGuestGroup(jobstore.GuestGroup{ID: newGroupID(), Title: in.Title, Project: in.Project,
		SessionID: in.SessionID, Owner: in.Owner, InviteHash: hash, Status: jobstore.GuestGroupOpen,
		LimitsJSON: in.Limits.Clamp().json(), CreatedAt: now, ExpiresAt: now + int64(in.TTL/time.Second)})
	if err != nil {
		return Group{}, "", err
	}
	s.event(row.ID, "", "open", "ttl="+in.TTL.String(), in.Owner, "")
	return groupOf(row), plain, nil
}

// GetGroup reads a group (any status).
func (s *Service) GetGroup(ctx context.Context, id string) (Group, error) {
	g, err := s.loadGroup(id)
	if err != nil {
		return Group{}, err
	}
	return groupOf(g), nil
}

// ListGroups lists the groups of an owner ("" = all), newest first.
func (s *Service) ListGroups(ctx context.Context, owner string) ([]Group, error) {
	rows, err := s.store.ListGuestGroups(owner)
	if err != nil {
		return nil, err
	}
	out := make([]Group, 0, len(rows))
	for _, r := range rows {
		out = append(out, groupOf(r))
	}
	return out, nil
}

// ListMembers lists a group's members in join order (every status).
func (s *Service) ListMembers(ctx context.Context, groupID string) ([]Member, error) {
	rows, err := s.store.ListGuestMembers(groupID)
	if err != nil {
		return nil, err
	}
	out := make([]Member, 0, len(rows))
	for _, r := range rows {
		out = append(out, memberOf(r))
	}
	return out, nil
}

// Join adds a visitor with the group's invite token. A wrong token and an unknown group are the
// same ErrUnauthorized; only a correct token learns the group is gone (ErrGone). ip is the
// connection's source address (RemoteAddr, never a forwarded header).
func (s *Service) Join(ctx context.Context, groupID, inviteToken, name, clientInfo, ip string) (Member, string, error) {
	now := s.now()
	g, err := s.loadGroup(groupID)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return Member{}, "", err
	}
	limits := parseLimits(g.LimitsJSON)
	if !s.joinRL.allow("g:"+groupID, limits.JoinsPerMinute, now) || !s.joinRL.allow("ip:"+ip, limits.JoinsPerMinute, now) {
		return Member{}, "", ErrRateLimited
	}
	// Compare even for a missing group so the two failures cost the same.
	if !tokenMatches(inviteToken, PrefixInvite, g.InviteHash) || err != nil {
		return Member{}, "", ErrUnauthorized
	}
	if name = strings.TrimSpace(name); name == "" {
		name = "guest"
	}
	if err := ValidName(name); err != nil {
		return Member{}, "", err
	}
	unlock := s.locks.lock("g:" + groupID)
	defer unlock()
	if g, err = s.liveGroup(groupID); err != nil {
		return Member{}, "", err
	}
	members, err := s.store.ListGuestMembers(groupID)
	if err != nil {
		return Member{}, "", err
	}
	active := 0
	for _, m := range members {
		if m.Status == jobstore.GuestMemberActive {
			active++
		}
	}
	if active >= limits.MaxMembers {
		return Member{}, "", fmt.Errorf("%w: the group has %d members", ErrQuota, limits.MaxMembers)
	}
	plain, hash := NewToken(PrefixMember)
	var row jobstore.GuestMember
	final := name
	for n := 2; ; n++ {
		row, err = s.store.InsertGuestMember(jobstore.GuestMember{ID: newMemberID(), GroupID: groupID, Name: final,
			TokenHash: hash, Status: jobstore.GuestMemberActive, ClientInfo: clip(clientInfo, 200), IP: ip, JoinedAt: now.Unix()})
		if !errors.Is(err, jobstore.ErrGuestNameTaken) {
			break
		}
		final = suffixedName(name, n)
	}
	if err != nil {
		return Member{}, "", err
	}
	s.event(groupID, row.ID, "join", "name="+row.Name, "", ip)
	s.notifyOwner(g, "", s.text("guest.notice.joined", "name", EscapeTags(row.Name), "title", EscapeTags(g.Title)))
	return memberOf(row), plain, nil
}

// Authenticate derives (group, member) from a member token alone and asserts the group is the
// one the request names. The route's group id and any name in the request body take no part in
// authorization. ErrUnauthorized for anything that does not match; ErrGone when the member left or
// was kicked, or the group ended.
func (s *Service) Authenticate(ctx context.Context, groupID, memberToken string) (Group, Member, error) {
	if !strings.HasPrefix(memberToken, PrefixMember) {
		return Group{}, Member{}, ErrUnauthorized
	}
	hash := HashToken(memberToken)
	row, ok, err := s.store.GuestMemberByTokenHash(hash)
	if err != nil {
		return Group{}, Member{}, err
	}
	if !ok || row.GroupID != groupID ||
		(!tokenMatches(memberToken, PrefixMember, row.TokenHash) && !tokenMatches(memberToken, PrefixMember, row.ViewHash)) {
		return Group{}, Member{}, ErrUnauthorized
	}
	g, err := s.liveGroup(row.GroupID)
	if err != nil {
		return Group{}, Member{}, err
	}
	if row.Status != jobstore.GuestMemberActive {
		return Group{}, Member{}, ErrGone
	}
	return groupOf(g), memberOf(row), nil
}

// Close ends a group: visitors get ErrGone, their connections return, and the bound session is
// told. The conversation is kept until retention runs out. It reports whether it changed anything.
func (s *Service) Close(ctx context.Context, groupID, reason string, by Actor) (bool, error) {
	g, err := s.loadGroup(groupID)
	if err != nil {
		return false, err
	}
	return s.closeGroup(g, reason, by.Caller)
}

func (s *Service) closeGroup(g jobstore.GuestGroup, reason, actor string) (bool, error) {
	unlock := s.locks.lock("g:" + g.ID)
	defer unlock()
	changed, err := s.store.CloseGuestGroup(g.ID, reason, s.now().Unix())
	if err != nil || !changed {
		return false, err
	}
	s.event(g.ID, "", "close", reason, actor, "")
	s.hub.notifyGroup(g.ID)
	s.notifyOwner(g, "", s.text("guest.notice.closed", "title", EscapeTags(g.Title), "reason", EscapeTags(reason)))
	return true, nil
}

// Delete removes a group for good: rows, attachment tree, and the letters it left in the mailbox.
func (s *Service) Delete(ctx context.Context, groupID string, by Actor) error {
	g, err := s.loadGroup(groupID)
	if err != nil {
		return err
	}
	unlock := s.locks.lock("g:" + g.ID)
	defer unlock()
	// End it first so no visitor can write while the rows go.
	if _, err := s.store.CloseGuestGroup(g.ID, "deleted", s.now().Unix()); err != nil {
		return err
	}
	s.hub.notifyGroup(g.ID)
	if _, err := s.store.DeleteGuestGroup(g.ID); err != nil {
		return err
	}
	if err := os.RemoveAll(s.filesDir(g.ID)); err != nil {
		slog.Warn("guest: removing the attachment tree failed", "group", g.ID, "error", err)
	}
	slog.Info("guest: group deleted", "group", g.ID, "by", by.Caller)
	return nil
}

// Kick removes a member: its token stops working and its connections return ErrGone. Its name is
// never reused in the group.
func (s *Service) Kick(ctx context.Context, groupID, memberID string, by Actor) error {
	return s.endMember(groupID, memberID, jobstore.GuestMemberKicked, "kick", by.Caller)
}

// Leave is the member's own exit.
func (s *Service) Leave(ctx context.Context, g Group, m Member) error {
	return s.endMember(g.ID, m.ID, jobstore.GuestMemberLeft, "leave", "")
}

func (s *Service) endMember(groupID, memberID, status, kind, actor string) error {
	unlock := s.locks.lock("m:" + groupID + "|" + memberID)
	defer unlock()
	changed, err := s.store.SetGuestMemberStatus(groupID, memberID, status, s.now().Unix())
	if err != nil {
		return err
	}
	if !changed {
		if _, ok, _ := s.store.GetGuestMember(groupID, memberID); !ok {
			return ErrNotFound
		}
		return nil
	}
	s.event(groupID, memberID, kind, "", actor, "")
	s.hub.notify(hubKey(groupID, memberID), hubKey(groupID, "*"))
	return nil
}

// Renew sets the expiry to now + ttl (default 24h, at most 7 days; an open, unexpired group only
// — a closed group is not revived) and tells each member in its conversation.
func (s *Service) Renew(ctx context.Context, groupID string, ttl time.Duration, by Actor) (Group, error) {
	if ttl < 0 || ttl > MaxTTL {
		return Group{}, fmt.Errorf("%w: ttl is at most %s", ErrInvalidInput, MaxTTL)
	}
	if ttl == 0 {
		ttl = DefaultTTL
	}
	unlock := s.locks.lock("g:" + groupID)
	defer unlock()
	g, err := s.liveGroup(groupID)
	if err != nil {
		return Group{}, err
	}
	until := s.now().Add(ttl)
	if _, err := s.store.SetGuestGroupExpiry(g.ID, until.Unix()); err != nil {
		return Group{}, err
	}
	g.ExpiresAt = until.Unix()
	s.event(g.ID, "", "renew", "until="+until.UTC().Format(time.RFC3339), by.Caller, "")
	members, err := s.store.ListGuestMembers(g.ID)
	if err != nil {
		return Group{}, err
	}
	line := i18n.T(s.language(), "guest.system.renewed", "until", until.UTC().Format("2006-01-02 15:04 MST"))
	for _, m := range members {
		if m.Status != jobstore.GuestMemberActive {
			continue
		}
		if _, err := s.store.AppendGuestMessage(jobstore.GuestMessage{GroupID: g.ID, MemberID: m.ID, Dir: jobstore.GuestDirSys,
			Body: line, Author: "gofer", Woken: true, CreatedAt: s.now().Unix()}, nil); err != nil {
			return Group{}, err
		}
		s.hub.notify(hubKey(g.ID, m.ID))
	}
	s.hub.notify(hubKey(g.ID, "*"))
	s.notifyOwner(g, "", s.text("guest.notice.renewed", "title", EscapeTags(g.Title), "until", until.UTC().Format("2006-01-02 15:04 MST")))
	return groupOf(g), nil
}

// Rebind points an open group at another session of the owner (a new conversation of the same
// agent has a new session id). The new session must pass the owner check.
func (s *Service) Rebind(ctx context.Context, groupID, sessionID string, by Actor) (Group, error) {
	if strings.TrimSpace(sessionID) == "" {
		return Group{}, fmt.Errorf("%w: session is required", ErrInvalidInput)
	}
	unlock := s.locks.lock("g:" + groupID)
	defer unlock()
	g, err := s.liveGroup(groupID)
	if err != nil {
		return Group{}, err
	}
	if err := s.checkOwner(ctx, g.Owner, g.Project, sessionID); err != nil {
		return Group{}, fmt.Errorf("%w: %v", ErrForbidden, err)
	}
	if _, err := s.store.SetGuestGroupSession(g.ID, sessionID); err != nil {
		return Group{}, err
	}
	g.SessionID = sessionID
	s.event(g.ID, "", "rebind", "session="+sessionID, by.Caller, "")
	return groupOf(g), nil
}

// ResetInvite issues a new invite token and voids the previous one at once; members that already
// joined are not affected. The token is shown once.
func (s *Service) ResetInvite(ctx context.Context, groupID string, by Actor) (string, error) {
	unlock := s.locks.lock("g:" + groupID)
	defer unlock()
	g, err := s.liveGroup(groupID)
	if err != nil {
		return "", err
	}
	plain, hash := NewToken(PrefixInvite)
	if _, err := s.store.SetGuestGroupInvite(g.ID, hash); err != nil {
		return "", err
	}
	s.event(g.ID, "", "reset_invite", "", by.Caller, "")
	return plain, nil
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

func (s *Service) checkOwner(ctx context.Context, owner, project, sessionID string) error {
	o, _ := s.ownerChecker()
	return o.CheckOwner(ctx, owner, project, sessionID)
}
