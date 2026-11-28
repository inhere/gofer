package team

import (
	"time"

	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/seat"
)

// AttentionFact is a team that needs a person. Every kind is derived from stored rows on each
// read, so a fact goes away by itself when its condition ends (or the team is archived).
type AttentionFact struct {
	TeamID     string
	Name       string
	ProjectKey string
	Kind       string
	// Since is when the condition began: the newest missing_eval, the handed relay, or the oldest
	// letter still waiting.
	Since int64
	// Count is kind specific: the letters waiting (members_offline), 0 otherwise.
	Count int
}

// Fact kinds.
const (
	// AttentionMissingEval: the leader ended MissingEvalLimit turns in a row without evaluating.
	AttentionMissingEval = "missing_eval"
	// AttentionRelayHanded: a relay between members was handed to the leader by the loop guard
	// and nothing has happened since.
	AttentionRelayHanded = "relay_handed"
	// AttentionMembersOffline: no member seat has a live session while letters wait for the
	// team's seats.
	AttentionMembersOffline = "members_offline"
)

// RelayHandedWindow is how long a handed relay stays a fact. After it the loop was either
// resolved by the leader or abandoned, and a card that nobody can clear would only be noise.
// The fact also ends earlier, when the leader records a real evaluation (anything but
// missing_eval) after the handed row: the leader took the redirected letter up.
const RelayHandedWindow = 24 * time.Hour

// Attention lists the facts of the active teams. allow narrows by project (nil = every
// project). A team yields its facts in the order missing_eval, members_offline, relay_handed.
func (s *Service) Attention(allow func(project string) bool) ([]AttentionFact, error) {
	teams, err := s.store.ListTeams(jobstore.TeamFilter{})
	if err != nil {
		return nil, err
	}
	var out []AttentionFact
	for _, t := range teams {
		if allow != nil && !allow(t.ProjectKey) {
			continue
		}
		fact := func(kind string, since int64, n int) AttentionFact {
			return AttentionFact{TeamID: t.ID, Name: t.Name, ProjectKey: t.ProjectKey, Kind: kind, Since: since, Count: n}
		}
		evs, err := s.store.ListTeamEvals(t.ID, MissingEvalLimit)
		if err != nil {
			return nil, err
		}
		if missingEvals(evs) {
			out = append(out, fact(AttentionMissingEval, evs[0].At, 0))
		}
		if n, since, err := s.membersOffline(t); err != nil {
			return nil, err
		} else if n > 0 {
			out = append(out, fact(AttentionMembersOffline, since, n))
		}
		if since, ok, err := s.relayHanded(t); err != nil {
			return nil, err
		} else if ok {
			out = append(out, fact(AttentionRelayHanded, since, 0))
		}
	}
	return out, nil
}

// missingEvals reports whether the newest MissingEvalLimit evaluations are all missing_eval.
func missingEvals(evs []jobstore.TeamEval) bool {
	if len(evs) < MissingEvalLimit {
		return false
	}
	for _, e := range evs {
		if e.Outcome != jobstore.TeamEvalMissing {
			return false
		}
	}
	return true
}

// membersOffline returns how many letters wait for the seats of the team and when the oldest
// was written, when no member seat has a live session (running / awaiting); 0 otherwise. The
// leader seat is not a member seat: a leader that stopped working is the missing_eval fact. A
// team without member seats has nobody to be offline. The roster read is skipped while no
// letter waits, which is the usual case.
func (s *Service) membersOffline(t jobstore.Team) (n int, since int64, err error) {
	if s.d.Seats == nil {
		return 0, 0, nil
	}
	n, since, err = s.store.TeamOpenMail(t.ID)
	if err != nil || n == 0 {
		return 0, 0, err
	}
	// An empty viewer skips the waiting lookup, which itself reads the attention facts.
	r, err := s.Roster("", t.ID)
	if err != nil {
		return 0, 0, err
	}
	members := 0
	for _, e := range r.Entries {
		if e.Role != RoleMember {
			continue
		}
		members++
		if e.Status.State == seat.StateRunning || e.Status.State == seat.StateAwaiting {
			return 0, 0, nil
		}
	}
	if members == 0 {
		return 0, 0, nil
	}
	return n, since, nil
}

// relayHanded returns when the newest relay handed to the leader was decided, if it is inside
// RelayHandedWindow and the leader has not recorded a real evaluation since.
func (s *Service) relayHanded(t jobstore.Team) (since int64, ok bool, err error) {
	row, found, err := s.store.LatestTeamRoute(t.ID, RuleRelay, jobstore.TeamOutcomeHandedToLeader)
	if err != nil || !found {
		return 0, false, err
	}
	if s.now().Unix()-row.DecidedAt > int64(RelayHandedWindow/time.Second) {
		return 0, false, nil
	}
	evs, err := s.store.ListTeamEvalsBefore(t.ID, 0, 0, 20)
	if err != nil {
		return 0, false, err
	}
	for _, e := range evs {
		if e.At <= row.DecidedAt {
			break
		}
		if e.Outcome != jobstore.TeamEvalMissing {
			return 0, false, nil
		}
	}
	return row.DecidedAt, true, nil
}
