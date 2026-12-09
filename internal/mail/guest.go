package mail

import (
	"fmt"
	"strings"

	"github.com/inhere/gofer/internal/jobstore"
)

// GuestLetterMaxBytes bounds the body of a guest's wake letter / group notice. It is the guest
// package's own ceiling (the letter is only a reminder with a short excerpt) and replaces the
// mailbox's single-letter limit for this one origin.
const GuestLetterMaxBytes = 4 * 1024

// GuestLetterID spells the from_id of a guest letter: "<group>/<member>", and "<group>/-" for a
// notice of the group itself (join, renewal, end).
func GuestLetterID(groupID, memberID string) string {
	if memberID == "" {
		memberID = "-"
	}
	return groupID + "/" + memberID
}

// GuestLetter is one letter the guest package hands the mailbox: a wake reminder or a group
// notice. The mailbox stamps it from_kind guest, from_caller = the owner who opened the group
// (so the caller ceiling is judged on the owner) and sends it to the bound session. The body is
// already escaped by the guest package (the mailbox does not know which words came from a visitor).
type GuestLetter struct {
	GroupID   string
	MemberID  string // "" for a notice of the group
	Owner     string
	Project   string
	SessionID string
	Body      string
}

// SendGuestLetter stores one guest letter for the bound session. It is not subject to the
// per-minute / per-hour send limits nor to the single-letter size limit (GuestLetterMaxBytes
// applies instead), and it does not count against any other sender's limits: the rows are
// counted per sender id, and a guest sender id is "<group>/<member>".
func (s *Service) SendGuestLetter(in GuestLetter) (jobstore.Mail, error) {
	if strings.TrimSpace(in.SessionID) == "" {
		return jobstore.Mail{}, fmt.Errorf("%w: guest letter needs the bound session", ErrInvalidAddress)
	}
	res, err := s.Send(SendInput{
		To: "session:" + strings.TrimSpace(in.SessionID), Body: in.Body, Project: in.Project,
		Origin: Origin{Kind: jobstore.MailKindGuest, ID: GuestLetterID(in.GroupID, in.MemberID), Caller: in.Owner},
	})
	if err != nil {
		return jobstore.Mail{}, err
	}
	return res.Mail, nil
}

// checkBodyOf is checkBody with the guest origin's own size ceiling.
func (s *Service) checkBodyOf(org Origin, body string) error {
	if org.Kind != jobstore.MailKindGuest {
		return s.checkBody(body)
	}
	if strings.TrimSpace(body) == "" {
		return ErrInvalidBody
	}
	if len(body) > GuestLetterMaxBytes {
		return fmt.Errorf("%w: %d bytes, at most %d for a guest letter", ErrMailTooLong, len(body), GuestLetterMaxBytes)
	}
	return nil
}
