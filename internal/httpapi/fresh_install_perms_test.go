package httpapi

import (
	"net/http"
	"slices"
	"testing"

	"github.com/inhere/gofer/internal/authz"
	"github.com/inhere/gofer/internal/config"
)

// whoamiPerms returns the permission names tok holds, sorted.
func whoamiPerms(t *testing.T, s *Server, tok string) []string {
	t.Helper()
	var who authWhoamiView
	decode(t, do(t, s, http.MethodGet, "/v1/auth/whoami", tok, nil), &who)
	var out []string
	for _, p := range who.Permissions {
		out = append(out, p.Name)
	}
	slices.Sort(out)
	return out
}

// TestFreshInstallPlainCallerPermissions pins, as a literal list, what a plain user-class
// caller of a brand-new deployment (new database, nothing configured) may do: the seeded
// catalog rows plus the answer / attach / tunnel / admin groups — the permissions a new
// deployment has always started with — and not session.reply.others nor any root-only one.
func TestFreshInstallPlainCallerPermissions(t *testing.T) {
	t.Parallel()
	s := newTestServerCfg(t, config.ServerConfig{Callers: []config.CallerConfig{
		{ID: "root", Token: "tok-root", CanAdmin: true},
		{ID: "alice", Token: "tok-alice"},
	}})
	var want []string
	for v := authz.SeedV1; v <= authz.SeedV3; v++ {
		for _, p := range authz.Seeded(v) {
			want = append(want, p.Name)
		}
	}
	want = append(want,
		"interaction.answer", "job.review", "job.wake.others", "job.attach", "tunnel.open",
		"config.write", "project.write", "rules.write", "skills.write",
		"worker.manage", "worker.upgrade", "worker.upgrade.upload", "update.apply", "tracker.delete")
	slices.Sort(want)
	if got := whoamiPerms(t, s, "tok-alice"); !slices.Equal(got, want) {
		t.Errorf("fresh install permissions of a plain caller\n got  %v\n want %v", got, want)
	}
}

// TestCloseGateTakesTheGroupBackFromUsers: the fixture state of a deployment whose administrator
// handed a group to named callers only.
func TestCloseGateTakesTheGroupBackFromUsers(t *testing.T) {
	t.Parallel()
	s := newTestServerCfg(t, config.ServerConfig{Callers: []config.CallerConfig{
		{ID: "root", Token: "tok-root", CanAdmin: true},
		{ID: "alice", Token: "tok-alice"},
		{ID: "bob", Token: "tok-bob"},
	}})
	closeGate(t, s, gateTunnel, "bob")
	if slices.Contains(whoamiPerms(t, s, "tok-alice"), authz.PermTunnelOpen) {
		t.Error("alice still holds tunnel.open after the group was taken back")
	}
	if !slices.Contains(whoamiPerms(t, s, "tok-bob"), authz.PermTunnelOpen) {
		t.Error("bob lost tunnel.open though the group was handed to him")
	}
}
