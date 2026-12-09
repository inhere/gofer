package jobstore

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// Guest chat storage (design 2026-12-09-guest-chat-design.md). This file is the data layer only:
// rows, uniqueness and the atomic multi-row steps (a message and the files it carries, the
// per-group message sequence, the cascade of a deletion). Tokens, quotas, rate limits, lifecycle
// rules and notifications are internal/guest's.

// Guest group statuses.
const (
	GuestGroupOpen   = "open"
	GuestGroupClosed = "closed"
)

// Guest member statuses.
const (
	GuestMemberActive = "active"
	GuestMemberLeft   = "left"
	GuestMemberKicked = "kicked"
)

// Guest message directions: in = visitor to owner side, out = owner side to visitor, sys = a
// system line gofer wrote into the conversation (renewal).
const (
	GuestDirIn  = "in"
	GuestDirOut = "out"
	GuestDirSys = "sys"
)

// Errors of the guest storage layer.
var (
	ErrGuestNotFound    = errors.New("jobstore: guest row not found")
	ErrGuestNameTaken   = errors.New("jobstore: guest name already used in the group")
	ErrGuestFileInvalid = errors.New("jobstore: guest file cannot be attached")
)

// GuestGroup is one guest group. Times are unix seconds (0 = never / not set).
type GuestGroup struct {
	ID          string
	Title       string
	Project     string
	SessionID   string
	Owner       string
	InviteHash  string
	Status      string
	CloseReason string
	LimitsJSON  string
	CreatedAt   int64
	ExpiresAt   int64
	ClosedAt    int64
	// NoticeAt is when the owner was last told the bound session cannot take a letter.
	NoticeAt int64
}

// GuestMember is one visitor in a group.
type GuestMember struct {
	ID        string
	GroupID   string
	Name      string
	TokenHash string
	// ViewHash is the hash of the session token a visitor page got for this member in exchange for a
	// view ticket (empty: none); it authenticates like TokenHash but never replaces it.
	ViewHash   string
	Status     string
	ClientInfo string
	IP         string
	JoinedAt   int64
	LeftAt     int64
}

// GuestMessage is one entry of a visitor's conversation. ID is the sequence inside the group.
type GuestMessage struct {
	GroupID   string
	ID        int64
	MemberID  string
	Dir       string
	Body      string
	FilesJSON string
	Author    string
	SecretHit string
	Woken     bool
	CreatedAt int64
	ReadAt    int64
}

// GuestFile is one uploaded text file. MsgID 0 = not attached to a message yet.
type GuestFile struct {
	ID        string
	GroupID   string
	MemberID  string
	Name      string
	Size      int64
	MsgID     int64
	ByOwner   bool
	CreatedAt int64
}

// GuestEvent is one audit row of a group.
type GuestEvent struct {
	ID       int64
	GroupID  string
	MemberID string
	Kind     string
	Detail   string
	Actor    string
	IP       string
	At       int64
}

// GuestUsage is what a member (or a whole group) has stored.
type GuestUsage struct {
	Messages  int
	BodyBytes int64
	FileBytes int64
}

const guestGroupCols = `id, title, project, session_id, owner, invite_hash, status, close_reason, limits_json,
  created_at, expires_at, closed_at, notice_at`

func scanGuestGroup(sc rowScanner) (GuestGroup, error) {
	var g GuestGroup
	err := sc.Scan(&g.ID, &g.Title, &g.Project, &g.SessionID, &g.Owner, &g.InviteHash, &g.Status,
		&g.CloseReason, &g.LimitsJSON, &g.CreatedAt, &g.ExpiresAt, &g.ClosedAt, &g.NoticeAt)
	return g, err
}

// InsertGuestGroup stores a new group; CreatedAt 0 takes now.
func (s *Store) InsertGuestGroup(g GuestGroup) (GuestGroup, error) {
	if strings.TrimSpace(g.ID) == "" || g.ExpiresAt <= 0 {
		return GuestGroup{}, fmt.Errorf("jobstore: guest group needs an id and an expiry")
	}
	if g.CreatedAt == 0 {
		g.CreatedAt = s.unixNow()
	}
	if g.Status == "" {
		g.Status = GuestGroupOpen
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if _, err := s.db.Exec(`INSERT INTO guest_groups(`+guestGroupCols+`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		g.ID, g.Title, g.Project, g.SessionID, g.Owner, g.InviteHash, g.Status, g.CloseReason, g.LimitsJSON,
		g.CreatedAt, g.ExpiresAt, g.ClosedAt, g.NoticeAt); err != nil {
		return GuestGroup{}, fmt.Errorf("jobstore: insert guest group: %w", err)
	}
	return g, nil
}

// GetGuestGroup reads one group (ok=false: none).
func (s *Store) GetGuestGroup(id string) (GuestGroup, bool, error) {
	g, err := scanGuestGroup(s.db.QueryRow(`SELECT `+guestGroupCols+` FROM guest_groups WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return GuestGroup{}, false, nil
	}
	if err != nil {
		return GuestGroup{}, false, fmt.Errorf("jobstore: get guest group: %w", err)
	}
	return g, true, nil
}

// ListGuestGroups lists groups newest first; owner "" lists every owner.
func (s *Store) ListGuestGroups(owner string) ([]GuestGroup, error) {
	q, args := `SELECT `+guestGroupCols+` FROM guest_groups`, []any{}
	if owner != "" {
		q += ` WHERE owner=?`
		args = append(args, owner)
	}
	return s.queryGuestGroups(q+` ORDER BY created_at DESC, id`, args...)
}

// ListGuestGroupsDue lists the open groups whose expiry has passed.
func (s *Store) ListGuestGroupsDue(now int64) ([]GuestGroup, error) {
	return s.queryGuestGroups(`SELECT `+guestGroupCols+` FROM guest_groups WHERE status=? AND expires_at<=? ORDER BY id`,
		GuestGroupOpen, now)
}

// ListGuestGroupsEndedBefore lists the closed groups that were closed before ts.
func (s *Store) ListGuestGroupsEndedBefore(ts int64) ([]GuestGroup, error) {
	return s.queryGuestGroups(`SELECT `+guestGroupCols+` FROM guest_groups WHERE status=? AND closed_at>0 AND closed_at<? ORDER BY id`,
		GuestGroupClosed, ts)
}

// ListOpenGuestGroups lists every open group (the sweep's wake re-send scan).
func (s *Store) ListOpenGuestGroups() ([]GuestGroup, error) {
	return s.queryGuestGroups(`SELECT `+guestGroupCols+` FROM guest_groups WHERE status=? ORDER BY id`, GuestGroupOpen)
}

func (s *Store) queryGuestGroups(q string, args ...any) ([]GuestGroup, error) {
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, fmt.Errorf("jobstore: list guest groups: %w", err)
	}
	defer rows.Close()
	out := make([]GuestGroup, 0)
	for rows.Next() {
		g, err := scanGuestGroup(rows)
		if err != nil {
			return nil, fmt.Errorf("jobstore: scan guest group: %w", err)
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

func (s *Store) execGuest(what, q string, args ...any) (bool, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	res, err := s.db.Exec(q, args...)
	if err != nil {
		return false, fmt.Errorf("jobstore: %s: %w", what, err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// SetGuestGroupInvite replaces the invite token hash of an open group.
func (s *Store) SetGuestGroupInvite(id, hash string) (bool, error) {
	return s.execGuest("set guest invite", `UPDATE guest_groups SET invite_hash=? WHERE id=? AND status=?`, hash, id, GuestGroupOpen)
}

// SetGuestGroupExpiry moves the expiry of an open group.
func (s *Store) SetGuestGroupExpiry(id string, expiresAt int64) (bool, error) {
	return s.execGuest("set guest expiry", `UPDATE guest_groups SET expires_at=? WHERE id=? AND status=?`, expiresAt, id, GuestGroupOpen)
}

// SetGuestGroupSession rebinds an open group to another session.
func (s *Store) SetGuestGroupSession(id, sessionID string) (bool, error) {
	return s.execGuest("set guest session", `UPDATE guest_groups SET session_id=? WHERE id=? AND status=?`, sessionID, id, GuestGroupOpen)
}

// SetGuestGroupNotice stamps the time the owner was told the session is unreachable.
func (s *Store) SetGuestGroupNotice(id string, at int64) error {
	_, err := s.execGuest("set guest notice", `UPDATE guest_groups SET notice_at=? WHERE id=?`, at, id)
	return err
}

// CloseGuestGroup closes an open group (changed=false: it already was closed).
func (s *Store) CloseGuestGroup(id, reason string, at int64) (bool, error) {
	return s.execGuest("close guest group", `UPDATE guest_groups SET status=?, close_reason=?, closed_at=? WHERE id=? AND status=?`,
		GuestGroupClosed, reason, at, id, GuestGroupOpen)
}

const guestMemberCols = `id, group_id, name, token_hash, view_hash, status, client_info, ip, joined_at, left_at`

func scanGuestMember(sc rowScanner) (GuestMember, error) {
	var m GuestMember
	err := sc.Scan(&m.ID, &m.GroupID, &m.Name, &m.TokenHash, &m.ViewHash, &m.Status, &m.ClientInfo, &m.IP, &m.JoinedAt, &m.LeftAt)
	return m, err
}

// InsertGuestMember stores a member; the (group, lower-cased name) pair is unique for ever, so a
// name that was used by a member who has since left stays taken (ErrGuestNameTaken).
func (s *Store) InsertGuestMember(m GuestMember) (GuestMember, error) {
	if m.JoinedAt == 0 {
		m.JoinedAt = s.unixNow()
	}
	if m.Status == "" {
		m.Status = GuestMemberActive
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if _, err := s.db.Exec(`INSERT INTO guest_members(id, group_id, name, name_lc, token_hash, view_hash, status, client_info, ip, joined_at, left_at)
  VALUES (?,?,?,?,?,?,?,?,?,?,?)`, m.ID, m.GroupID, m.Name, strings.ToLower(m.Name), m.TokenHash, m.ViewHash, m.Status,
		m.ClientInfo, m.IP, m.JoinedAt, m.LeftAt); err != nil {
		if strings.Contains(err.Error(), "UNIQUE") && strings.Contains(err.Error(), "name_lc") {
			return GuestMember{}, ErrGuestNameTaken
		}
		return GuestMember{}, fmt.Errorf("jobstore: insert guest member: %w", err)
	}
	return m, nil
}

// GetGuestMember reads one member of a group.
func (s *Store) GetGuestMember(groupID, id string) (GuestMember, bool, error) {
	m, err := scanGuestMember(s.db.QueryRow(`SELECT `+guestMemberCols+` FROM guest_members WHERE group_id=? AND id=?`, groupID, id))
	if errors.Is(err, sql.ErrNoRows) {
		return GuestMember{}, false, nil
	}
	if err != nil {
		return GuestMember{}, false, fmt.Errorf("jobstore: get guest member: %w", err)
	}
	return m, true, nil
}

// GuestMemberByTokenHash finds the member holding the token (or the view session token) with
// that hash, in whatever group it is: the token alone names the (group, member) pair.
func (s *Store) GuestMemberByTokenHash(hash string) (GuestMember, bool, error) {
	m, err := scanGuestMember(s.db.QueryRow(`SELECT `+guestMemberCols+` FROM guest_members WHERE token_hash=? OR view_hash=?`, hash, hash))
	if errors.Is(err, sql.ErrNoRows) {
		return GuestMember{}, false, nil
	}
	if err != nil {
		return GuestMember{}, false, fmt.Errorf("jobstore: guest member by token: %w", err)
	}
	return m, true, nil
}

// SetGuestMemberViewHash stores the hash of a view session token (replacing the previous one).
func (s *Store) SetGuestMemberViewHash(groupID, id, hash string) (bool, error) {
	return s.execGuest("set guest view hash", `UPDATE guest_members SET view_hash=? WHERE group_id=? AND id=? AND status=?`,
		hash, groupID, id, GuestMemberActive)
}

// ListGuestMembers lists the members of a group in join order (every status).
func (s *Store) ListGuestMembers(groupID string) ([]GuestMember, error) {
	rows, err := s.db.Query(`SELECT `+guestMemberCols+` FROM guest_members WHERE group_id=? ORDER BY joined_at, id`, groupID)
	if err != nil {
		return nil, fmt.Errorf("jobstore: list guest members: %w", err)
	}
	defer rows.Close()
	out := make([]GuestMember, 0)
	for rows.Next() {
		m, err := scanGuestMember(rows)
		if err != nil {
			return nil, fmt.Errorf("jobstore: scan guest member: %w", err)
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// GuestNameTaken reports whether a name (any case) was ever used in the group.
func (s *Store) GuestNameTaken(groupID, name string) (bool, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(1) FROM guest_members WHERE group_id=? AND name_lc=?`, groupID, strings.ToLower(name)).Scan(&n)
	return n > 0, err
}

// SetGuestMemberStatus moves an active member to left / kicked (changed=false: it was not active).
func (s *Store) SetGuestMemberStatus(groupID, id, status string, at int64) (bool, error) {
	return s.execGuest("set guest member status", `UPDATE guest_members SET status=?, left_at=? WHERE group_id=? AND id=? AND status=?`,
		status, at, groupID, id, GuestMemberActive)
}

const guestMessageCols = `group_id, id, member_id, dir, body, files_json, author, secret_hit, woken, created_at, read_at`

func scanGuestMessage(sc rowScanner) (GuestMessage, error) {
	var m GuestMessage
	var woken int
	err := sc.Scan(&m.GroupID, &m.ID, &m.MemberID, &m.Dir, &m.Body, &m.FilesJSON, &m.Author, &m.SecretHit, &woken, &m.CreatedAt, &m.ReadAt)
	m.Woken = woken != 0
	return m, err
}

// AppendGuestMessage stores one message with the next sequence number of its group and attaches
// the files it carries, all in one transaction. A file may only be attached when it belongs to
// the same group and member, is not attached yet, and was uploaded by the same side as the
// message's direction (in = the visitor, out = the owner); anything else is ErrGuestFileInvalid
// and nothing is written. CreatedAt 0 takes now.
func (s *Store) AppendGuestMessage(m GuestMessage, fileIDs []string) (GuestMessage, error) {
	if m.CreatedAt == 0 {
		m.CreatedAt = s.unixNow()
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return GuestMessage{}, fmt.Errorf("jobstore: begin guest message: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var next int64
	if err := tx.QueryRow(`SELECT COALESCE(MAX(id),0)+1 FROM guest_messages WHERE group_id=?`, m.GroupID).Scan(&next); err != nil {
		return GuestMessage{}, fmt.Errorf("jobstore: next guest message id: %w", err)
	}
	m.ID = next
	if _, err := tx.Exec(`INSERT INTO guest_messages(`+guestMessageCols+`) VALUES (?,?,?,?,?,?,?,?,?,?,?)`,
		m.GroupID, m.ID, m.MemberID, m.Dir, m.Body, m.FilesJSON, m.Author, m.SecretHit, boolInt(m.Woken), m.CreatedAt, m.ReadAt); err != nil {
		return GuestMessage{}, fmt.Errorf("jobstore: insert guest message: %w", err)
	}
	for _, fid := range fileIDs {
		res, err := tx.Exec(`UPDATE guest_files SET msg_id=? WHERE id=? AND group_id=? AND member_id=? AND msg_id=0 AND by_owner=?`,
			m.ID, fid, m.GroupID, m.MemberID, boolInt(m.Dir == GuestDirOut))
		if err != nil {
			return GuestMessage{}, fmt.Errorf("jobstore: attach guest file: %w", err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return GuestMessage{}, ErrGuestFileInvalid
		}
	}
	if err := tx.Commit(); err != nil {
		return GuestMessage{}, fmt.Errorf("jobstore: commit guest message: %w", err)
	}
	return m, nil
}

// ListGuestMessages lists a group's messages with id > after, oldest first. member "" = every
// member; unreadByOwner keeps only the visitors' messages the owner side has not read.
func (s *Store) ListGuestMessages(groupID, memberID string, after int64, unreadByOwner bool, limit int) ([]GuestMessage, error) {
	q := `SELECT ` + guestMessageCols + ` FROM guest_messages WHERE group_id=? AND id>?`
	args := []any{groupID, after}
	if memberID != "" {
		q += ` AND member_id=?`
		args = append(args, memberID)
	}
	if unreadByOwner {
		q += ` AND dir=? AND read_at=0`
		args = append(args, GuestDirIn)
	}
	q += ` ORDER BY id`
	if limit > 0 {
		q += ` LIMIT ?`
		args = append(args, limit)
	}
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, fmt.Errorf("jobstore: list guest messages: %w", err)
	}
	defer rows.Close()
	out := make([]GuestMessage, 0)
	for rows.Next() {
		m, err := scanGuestMessage(rows)
		if err != nil {
			return nil, fmt.Errorf("jobstore: scan guest message: %w", err)
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// MarkGuestMessagesRead stamps the visitors' messages the owner side has read (id <= upTo; 0 =
// all). member "" = every member. It returns how many rows changed.
func (s *Store) MarkGuestMessagesRead(groupID, memberID string, upTo, at int64) (int64, error) {
	q := `UPDATE guest_messages SET read_at=? WHERE group_id=? AND dir=? AND read_at=0`
	args := []any{at, groupID, GuestDirIn}
	if memberID != "" {
		q += ` AND member_id=?`
		args = append(args, memberID)
	}
	if upTo > 0 {
		q += ` AND id<=?`
		args = append(args, upTo)
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	res, err := s.db.Exec(q, args...)
	if err != nil {
		return 0, fmt.Errorf("jobstore: mark guest read: %w", err)
	}
	return res.RowsAffected()
}

// SetGuestMessagesWoken marks the visitor's unwoken messages up to id upTo as covered by a wake
// letter (or by one already in flight).
func (s *Store) SetGuestMessagesWoken(groupID, memberID string, upTo int64) error {
	_, err := s.execGuest("set guest woken", `UPDATE guest_messages SET woken=1 WHERE group_id=? AND member_id=? AND dir=? AND id<=? AND woken=0`,
		groupID, memberID, GuestDirIn, upTo)
	return err
}

// GuestUnwokenMembers lists the active members of a group with a visitor message that is
// unread by the owner side and was never covered by a wake letter.
func (s *Store) GuestUnwokenMembers(groupID string) ([]string, error) {
	rows, err := s.db.Query(`SELECT DISTINCT m.member_id FROM guest_messages m JOIN guest_members u
  ON u.group_id=m.group_id AND u.id=m.member_id
  WHERE m.group_id=? AND m.dir=? AND m.woken=0 AND m.read_at=0 AND u.status=? ORDER BY m.member_id`,
		groupID, GuestDirIn, GuestMemberActive)
	if err != nil {
		return nil, fmt.Errorf("jobstore: guest unwoken members: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// GuestUsageOf sums what a member (memberID "" = the whole group) has stored: messages and body
// bytes, plus the bytes of the files it uploaded.
func (s *Store) GuestUsageOf(groupID, memberID string) (GuestUsage, error) {
	var u GuestUsage
	mq, fq := `SELECT COUNT(1), COALESCE(SUM(LENGTH(CAST(body AS BLOB))),0) FROM guest_messages WHERE group_id=? AND dir<>?`,
		`SELECT COALESCE(SUM(size),0) FROM guest_files WHERE group_id=?`
	margs, fargs := []any{groupID, GuestDirSys}, []any{groupID}
	if memberID != "" {
		mq += ` AND member_id=?`
		fq += ` AND member_id=?`
		margs, fargs = append(margs, memberID), append(fargs, memberID)
	}
	if err := s.db.QueryRow(mq, margs...).Scan(&u.Messages, &u.BodyBytes); err != nil {
		return u, fmt.Errorf("jobstore: guest usage: %w", err)
	}
	if err := s.db.QueryRow(fq, fargs...).Scan(&u.FileBytes); err != nil {
		return u, fmt.Errorf("jobstore: guest usage: %w", err)
	}
	return u, nil
}

// InsertGuestFile records one uploaded file (the bytes are on disk, in internal/guest's tree).
func (s *Store) InsertGuestFile(f GuestFile) (GuestFile, error) {
	if f.CreatedAt == 0 {
		f.CreatedAt = s.unixNow()
	}
	if _, err := s.execGuest("insert guest file", `INSERT INTO guest_files(id, group_id, member_id, name, size, msg_id, by_owner, created_at)
  VALUES (?,?,?,?,?,?,?,?)`, f.ID, f.GroupID, f.MemberID, f.Name, f.Size, f.MsgID, boolInt(f.ByOwner), f.CreatedAt); err != nil {
		return GuestFile{}, err
	}
	return f, nil
}

const guestFileCols = `id, group_id, member_id, name, size, msg_id, by_owner, created_at`

func scanGuestFile(sc rowScanner) (GuestFile, error) {
	var f GuestFile
	var byOwner int
	err := sc.Scan(&f.ID, &f.GroupID, &f.MemberID, &f.Name, &f.Size, &f.MsgID, &byOwner, &f.CreatedAt)
	f.ByOwner = byOwner != 0
	return f, err
}

// GetGuestFile reads one file row of a group.
func (s *Store) GetGuestFile(groupID, id string) (GuestFile, bool, error) {
	f, err := scanGuestFile(s.db.QueryRow(`SELECT `+guestFileCols+` FROM guest_files WHERE group_id=? AND id=?`, groupID, id))
	if errors.Is(err, sql.ErrNoRows) {
		return GuestFile{}, false, nil
	}
	if err != nil {
		return GuestFile{}, false, fmt.Errorf("jobstore: get guest file: %w", err)
	}
	return f, true, nil
}

// ListGuestOrphanFiles lists the files created before ts that no message carries.
func (s *Store) ListGuestOrphanFiles(ts int64) ([]GuestFile, error) {
	rows, err := s.db.Query(`SELECT `+guestFileCols+` FROM guest_files WHERE msg_id=0 AND created_at<? ORDER BY created_at`, ts)
	if err != nil {
		return nil, fmt.Errorf("jobstore: list guest orphan files: %w", err)
	}
	defer rows.Close()
	out := make([]GuestFile, 0)
	for rows.Next() {
		f, err := scanGuestFile(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// DeleteGuestFile removes one file row that no message carries (changed=false: it is attached or gone).
func (s *Store) DeleteGuestFile(groupID, id string) (bool, error) {
	return s.execGuest("delete guest file", `DELETE FROM guest_files WHERE group_id=? AND id=? AND msg_id=0`, groupID, id)
}

// AddGuestEvent appends one audit row; At 0 takes now.
func (s *Store) AddGuestEvent(e GuestEvent) error {
	if e.At == 0 {
		e.At = s.unixNow()
	}
	_, err := s.execGuest("add guest event", `INSERT INTO guest_events(group_id, member_id, kind, detail, actor, ip, at) VALUES (?,?,?,?,?,?,?)`,
		e.GroupID, e.MemberID, e.Kind, e.Detail, e.Actor, e.IP, e.At)
	return err
}

// ListGuestEvents lists a group's audit rows, oldest first.
func (s *Store) ListGuestEvents(groupID string) ([]GuestEvent, error) {
	rows, err := s.db.Query(`SELECT id, group_id, member_id, kind, detail, actor, ip, at FROM guest_events WHERE group_id=? ORDER BY id`, groupID)
	if err != nil {
		return nil, fmt.Errorf("jobstore: list guest events: %w", err)
	}
	defer rows.Close()
	out := make([]GuestEvent, 0)
	for rows.Next() {
		var e GuestEvent
		if err := rows.Scan(&e.ID, &e.GroupID, &e.MemberID, &e.Kind, &e.Detail, &e.Actor, &e.IP, &e.At); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// DeleteGuestGroup removes a group with its members, messages, file rows and events, and the
// wake letters / notices it left in the mailbox (from_kind guest, from_id "<group>/…") together
// with their text references. It reports whether the group existed.
func (s *Store) DeleteGuestGroup(id string) (bool, error) {
	defer s.emit(Change{Kind: ChangeMail})
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return false, fmt.Errorf("jobstore: begin delete guest group: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	prefix := id + "/"
	var mailIDs []int64
	rows, err := tx.Query(`SELECT id FROM mail WHERE from_kind=? AND substr(from_id,1,?)=?`, MailKindGuest, len(prefix), prefix)
	if err != nil {
		return false, fmt.Errorf("jobstore: find guest letters: %w", err)
	}
	for rows.Next() {
		var mid int64
		if err := rows.Scan(&mid); err != nil {
			rows.Close()
			return false, err
		}
		mailIDs = append(mailIDs, mid)
	}
	rows.Close()
	for _, mid := range mailIDs {
		if _, err := tx.Exec(`DELETE FROM refs WHERE src_kind='mail' AND src_id=?`, fmt.Sprint(mid)); err != nil {
			return false, fmt.Errorf("jobstore: delete guest letter refs: %w", err)
		}
		if _, err := tx.Exec(`DELETE FROM mail WHERE id=?`, mid); err != nil {
			return false, fmt.Errorf("jobstore: delete guest letter: %w", err)
		}
	}
	for _, t := range []string{"guest_events", "guest_files", "guest_messages", "guest_members"} {
		if _, err := tx.Exec(`DELETE FROM `+t+` WHERE group_id=?`, id); err != nil {
			return false, fmt.Errorf("jobstore: delete %s: %w", t, err)
		}
	}
	res, err := tx.Exec(`DELETE FROM guest_groups WHERE id=?`, id)
	if err != nil {
		return false, fmt.Errorf("jobstore: delete guest group: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("jobstore: commit delete guest group: %w", err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// GuestMailInFlight counts the letters of one guest sender (from_kind guest, from_id) that are
// still on their way: pending or being delivered. A wake letter that was delivered, held,
// expired or cancelled is no longer in flight.
func (s *Store) GuestMailInFlight(fromID string) (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(1) FROM mail WHERE from_kind=? AND from_id=? AND state IN (?,?)`,
		MailKindGuest, fromID, MailPending, MailDelivering).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("jobstore: guest mail in flight: %w", err)
	}
	return n, nil
}
