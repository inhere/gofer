package guest

import (
	"context"
	"encoding/json"
	"time"

	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/mail"
)

// Group is a guest group as the entry layers see it (times are unix seconds).
type Group struct {
	ID          string
	Title       string
	Project     string
	SessionID   string
	Owner       string
	Status      string
	CloseReason string
	Limits      Limits
	CreatedAt   int64
	ExpiresAt   int64
	ClosedAt    int64
}

// Open reports whether the group still takes traffic at now.
func (g Group) Open(now time.Time) bool {
	return g.Status == jobstore.GuestGroupOpen && now.Unix() < g.ExpiresAt
}

// Member is one visitor.
type Member struct {
	ID         string
	GroupID    string
	Name       string
	Status     string
	ClientInfo string
	IP         string
	JoinedAt   int64
	LeftAt     int64
}

// FileRef names a file carried by a message.
type FileRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Size int64  `json:"size"`
}

// Message is one entry of a member's conversation. Dir is jobstore.GuestDirIn / Out / Sys; SecretHit
// lists the rule names an incoming message matched (only the owner side shows it).
type Message struct {
	ID        int64
	MemberID  string
	Dir       string
	Text      string
	Files     []FileRef
	Author    string
	SecretHit []string
	CreatedAt int64
	ReadAt    int64
}

// Actor is who performed an owner-side action: the caller that is the group's owner (or root).
type Actor struct {
	Caller string
	// Session is the X-Gofer-Session-Id annotation (attribution only, never authorization).
	Session string
}

// OpenInput is what a group is opened with. TTL 0 = DefaultTTL; Limits may only lower the defaults.
type OpenInput struct {
	Owner     string
	Project   string
	SessionID string
	Title     string
	TTL       time.Duration
	Limits    Limits
}

// OwnerChecker is the judgement only the entry layer can make (G022: the entry layer implements
// it and injects it; this package never imports it).
type OwnerChecker interface {
	// CheckOwner reports nil when the owner is still a valid caller holding guest.manage for the
	// project and still owns the session; otherwise the error says why. A failure closes the group.
	CheckOwner(ctx context.Context, owner, project, sessionID string) error
	// SessionDeliverable reports whether the session can still receive a letter.
	SessionDeliverable(ctx context.Context, sessionID string) (bool, error)
}

// Mailer sends the wake letters and group notices into the mailbox. *mail.Service implements it.
type Mailer interface {
	SendGuestLetter(mail.GuestLetter) (jobstore.Mail, error)
}

// SecretScanner returns the names of the secret rules text matches (never the matched text).
type SecretScanner func(text string) []string

func groupOf(g jobstore.GuestGroup) Group {
	return Group{ID: g.ID, Title: g.Title, Project: g.Project, SessionID: g.SessionID, Owner: g.Owner,
		Status: g.Status, CloseReason: g.CloseReason, Limits: parseLimits(g.LimitsJSON),
		CreatedAt: g.CreatedAt, ExpiresAt: g.ExpiresAt, ClosedAt: g.ClosedAt}
}

func memberOf(m jobstore.GuestMember) Member {
	return Member{ID: m.ID, GroupID: m.GroupID, Name: m.Name, Status: m.Status, ClientInfo: m.ClientInfo,
		IP: m.IP, JoinedAt: m.JoinedAt, LeftAt: m.LeftAt}
}

func messageOf(m jobstore.GuestMessage) Message {
	out := Message{ID: m.ID, MemberID: m.MemberID, Dir: m.Dir, Text: m.Body, Author: m.Author,
		CreatedAt: m.CreatedAt, ReadAt: m.ReadAt}
	if m.FilesJSON != "" {
		_ = json.Unmarshal([]byte(m.FilesJSON), &out.Files)
	}
	if m.SecretHit != "" {
		_ = json.Unmarshal([]byte(m.SecretHit), &out.SecretHit)
	}
	return out
}
