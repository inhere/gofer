package httpapi

import (
	"testing"

	"github.com/inhere/gofer/internal/authz"
	"github.com/inhere/gofer/internal/jobstore"
)

// A new deployment grants four groups of permissions to every user-class caller (the fresh-
// install defaults, authz.FreshInstallUserGrants). A test that needs the other shape — a
// deployment whose administrator took a group back and handed it to named callers only —
// states it as database grants through closeGate, which is what that state is.

// gate names one of the four default groups.
type gate int

const (
	gateAnswer gate = iota // interaction answer / review / wake (+ session.reply.others for the capable)
	gateAttach             // job.attach
	gateTunnel             // tunnel.open
	gateAdmin              // configuration, project, rules, skills, worker, update, tracker delete
)

// gatePerms is the permissions of a group, as a fresh install grants them to `users`.
var gatePerms = map[gate][]string{
	gateAnswer: {authz.PermJobReview, authz.PermJobWakeOthers, authz.PermInteractionAnswer},
	gateAttach: {authz.PermJobAttach},
	gateTunnel: {authz.PermTunnelOpen},
	gateAdmin: {
		authz.PermConfigWrite, authz.PermProjectWrite, authz.PermRulesWrite, authz.PermSkillsWrite,
		authz.PermWorkerManage, authz.PermWorkerUpgrade, authz.PermWorkerUpgradeUpload, authz.PermUpdateApply,
		authz.PermTrackerDelete,
	},
}

// closeGate takes group g back from the `users` subject and grants it to the named callers
// only (the answer group also carries session.reply.others for them, as the old bit did).
// Call it right after the server is built and before the first request.
func closeGate(t *testing.T, s *Server, g gate, capable ...string) {
	t.Helper()
	st := s.jobs.Meta()
	rows, err := st.ListActiveAuthGrants("users")
	if err != nil {
		t.Fatalf("list the default grants: %v", err)
	}
	for _, row := range rows {
		for _, p := range gatePerms[g] {
			if row.Pattern == p {
				if _, _, err := st.RevokeAuthGrant(row.ID, "test"); err != nil {
					t.Fatalf("revoke %s: %v", row.Pattern, err)
				}
			}
		}
	}
	perms := gatePerms[g]
	if g == gateAnswer {
		perms = append(append([]string(nil), perms...), authz.PermSessionReplyOthers)
	}
	for _, id := range capable {
		for _, p := range perms {
			if _, err := st.CreateAuthGrant(jobstore.AuthGrant{
				ID: "gate:" + id + ":" + p, Subject: authz.SubjectOf(authz.SubjectCaller, id), Pattern: p, GrantedBy: "test",
			}); err != nil {
				t.Fatalf("grant %s to %s: %v", p, id, err)
			}
		}
	}
	s.invalidateDBGrants()
}
