package team

import (
	"errors"
	"fmt"
	"strings"

	"github.com/inhere/gofer/internal/jobstore"
)

// The scoped send (gofer_team_send): a session that sits in a seat of a team may write to its
// own team's leader, the team, or one of its members — and to nobody else. The membership is
// read from the seat table at the moment of the call (a seat may be bound after the session
// started); the letter itself then goes through the ordinary mailbox and Decide, so the relay
// guard, hop and source tag stay exactly what they are for `seat:<name>` / `team:<name>`.

var (
	// ErrNotInTeam: the sender does not currently sit in a seat that belongs to an active team.
	ErrNotInTeam = errors.New("team: this session does not sit in a seat of a team, so it has no team to write to")
	// ErrNotTeamRecipient: the recipient is not the leader or a member of the sender's own team.
	ErrNotTeamRecipient = errors.New("team: the recipient is not the leader or a member of your own team")
	// ErrBadTeamRecipient: the recipient is empty, or names the sender itself / is meaningless for
	// the sender's role.
	ErrBadTeamRecipient = errors.New("team: invalid recipient")
)

// Recipient words of a scoped send.
const (
	RecipientLeader = "leader"
	RecipientTeam   = "team"
)

// ScopedAddress turns a scoped recipient (`leader`, `team` or a member seat name) of the sender
// into the mailbox address it stands for, after checking that the sender sits in a team and the
// recipient belongs to that same team. It writes nothing.
func (r *Router) ScopedAddress(o Party, recipient string) (string, jobstore.Team, error) {
	recipient = strings.TrimSpace(recipient)
	if recipient == "" {
		return "", jobstore.Team{}, fmt.Errorf("%w: recipient is required (leader, team or a member seat name)", ErrBadTeamRecipient)
	}
	snd, err := r.sender(o)
	if err != nil {
		return "", jobstore.Team{}, err
	}
	if !snd.inTeam {
		return "", jobstore.Team{}, ErrNotInTeam
	}
	t := snd.team
	switch strings.ToLower(recipient) {
	case RecipientTeam:
		if snd.leader() {
			return "", t, fmt.Errorf("%w: the leader writes to a member by seat name; team is for members", ErrBadTeamRecipient)
		}
		return "team:" + t.Name + "@" + t.ProjectKey, t, nil
	case RecipientLeader:
		if snd.leader() {
			return "", t, fmt.Errorf("%w: you are the leader of this team", ErrBadTeamRecipient)
		}
		x, err := r.leaderSeat(t)
		if err != nil {
			return "", t, err
		}
		return seatAddr(x), t, nil
	}
	members, err := r.store.ListTeamMembers(t.ID)
	if err != nil {
		return "", t, err
	}
	for _, m := range members {
		x, ok, err := r.store.GetSeat(m.SeatID)
		if err != nil {
			return "", t, err
		}
		if !ok || x.ArchivedAt != 0 || x.Name != recipient {
			continue
		}
		if x.ID == snd.seat.ID {
			return "", t, fmt.Errorf("%w: that is your own seat", ErrBadTeamRecipient)
		}
		return seatAddr(x), t, nil
	}
	if x, err := r.leaderSeat(t); err == nil && x.Name == recipient && !snd.leader() {
		return seatAddr(x), t, nil
	}
	return "", t, fmt.Errorf("%w: %q is not in team %s", ErrNotTeamRecipient, recipient, t.Name)
}

func seatAddr(x jobstore.Seat) string { return "seat:" + x.Name + "@" + x.ProjectKey }
