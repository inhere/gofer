package httpapi

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/inhere/gofer/internal/jobstore"
)

func teamSendCall(t *testing.T, s *Server, token, sid string, body any, want int) mailSendView {
	t.Helper()
	status, resp := seatReq(t, s, token, sid, http.MethodPost, "/v1/teams/send", body)
	if status != want {
		t.Fatalf("POST /v1/teams/send = %d, want %d: %s", status, want, resp)
	}
	var v mailSendView
	if want == http.StatusOK {
		if err := json.Unmarshal([]byte(resp), &v); err != nil {
			t.Fatalf("decode %q: %v", resp, err)
		}
	}
	return v
}

// A member writes to its leader and the leader writes to a member: both go through team routing
// (the source tag, hop and rule come from the router, not from the tool).
func TestTeamSendRoutesThroughTeamRouting(t *testing.T) {
	t.Parallel()
	s, leadTok, memberTok, _ := leaderWorld(t)

	up := teamSendCall(t, s, memberTok, "", map[string]any{"recipient": "leader", "text": "done: A"}, 200)
	if !strings.HasPrefix(up.Mail.Body, "[team core · from a · hop 1]\n") || !strings.Contains(up.Mail.Body, "done: A") {
		t.Fatalf("member -> leader letter = %q, want the team source tag", up.Mail.Body)
	}
	if up.Mail.TeamID == "" {
		t.Fatalf("member -> leader letter carries no team id: %+v", up.Mail)
	}

	down := teamSendCall(t, s, leadTok, "", map[string]any{"recipient": "a", "text": "please do B"}, 200)
	if !strings.HasPrefix(down.Mail.Body, "[team core · from lead · hop 1]\n") || !strings.Contains(down.Mail.Body, "please do B") {
		t.Fatalf("leader -> member letter = %q, want the team source tag", down.Mail.Body)
	}

	// `team` is the member's way to the leader through the team address.
	viaTeam := teamSendCall(t, s, memberTok, "", map[string]any{"recipient": "team", "text": "fyi"}, 200)
	if !strings.Contains(viaTeam.Mail.Body, "fyi") || viaTeam.Mail.TeamID == "" {
		t.Fatalf("member -> team letter = %+v", viaTeam.Mail)
	}
}

// The scope is decided at call time from the seat table: a job in no seat, a recipient of another
// team, a person's token and a recipient that is not a member are all refused with 403, and the
// leader / member specific misuse is a 400.
func TestTeamSendScope(t *testing.T) {
	t.Parallel()
	s, leadTok, memberTok, otherTok := leaderWorld(t)
	ok := map[string]any{"recipient": "leader", "text": "x"}

	teamSendCall(t, s, otherTok, "", ok, 403)                                                  // a job outside any team
	teamSendCall(t, s, memberTok, "", map[string]any{"recipient": "b", "text": "x"}, 403)      // a member of another team
	teamSendCall(t, s, memberTok, "", map[string]any{"recipient": "lead2", "text": "x"}, 403)  // another team's leader
	teamSendCall(t, s, leadTok, "", map[string]any{"recipient": "nobody", "text": "x"}, 403)   // not in the team at all
	teamSendCall(t, s, ceilTokPlain, "sess-b", ok, 403)                                        // a person's token naming a session
	teamSendCall(t, s, ceilTokPlain, "", ok, 403)                                              // a person's token alone
	teamSendCall(t, s, leadTok, "", map[string]any{"recipient": "leader", "text": "x"}, 400)   // the leader to itself
	teamSendCall(t, s, leadTok, "", map[string]any{"recipient": "team", "text": "x"}, 400)     // the leader to the team address
	teamSendCall(t, s, memberTok, "", map[string]any{"recipient": "a", "text": "x"}, 400)      // a member to itself
	teamSendCall(t, s, memberTok, "", map[string]any{"recipient": "", "text": "x"}, 400)       // no recipient
	teamSendCall(t, s, memberTok, "", map[string]any{"recipient": "leader", "text": " "}, 400) // no text
}

// A seat bound AFTER the job started counts: the team is read at the call, not at job start.
func TestTeamSendSeatBoundLate(t *testing.T) {
	t.Parallel()
	s, _, _, otherTok := leaderWorld(t)
	teamSendCall(t, s, otherTok, "", map[string]any{"recipient": "leader", "text": "x"}, 403)

	seats, err := s.jobs.Meta().ListSeats(jobstore.SeatFilter{ProjectKey: "p1"})
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range seats {
		if x.Name == "a" {
			if _, err := s.jobs.Meta().UnbindSeat(x.ID, "user"); err != nil {
				t.Fatal(err)
			}
			if _, err := s.jobs.Meta().BindSeat(x.ID, "job-x", false, "user"); err != nil {
				t.Fatal(err)
			}
		}
	}
	teamSendCall(t, s, otherTok, "", map[string]any{"recipient": "leader", "text": "now seated"}, 200)
}

// gofer_team_eval is the existing endpoint: a member's credential is refused.
func TestTeamEvalFromMemberIs403(t *testing.T) {
	t.Parallel()
	s, _, memberTok, _ := leaderWorld(t)
	evalCall(t, s, memberTok, "", map[string]any{"outcome": "dispatched"}, 403)
}
