package authz

import (
	"slices"
	"testing"

	"github.com/inhere/gofer/internal/config"
)

// grantsOf renders the conversion result as "subject permission" lines, sorted.
func grantsOf(gs []LegacyGrant) []string {
	out := make([]string, 0, len(gs))
	for _, g := range gs {
		out = append(out, g.Subject+" "+g.Permission)
	}
	slices.Sort(out)
	return out
}

func lines(subject string, perms ...string) []string {
	out := make([]string, 0, len(perms))
	for _, p := range perms {
		out = append(out, subject+" "+p)
	}
	return out
}

// TestLegacyCapabilityGrants pins the rule of the one-time conversion: a switch that is off
// or absent hands its group to `users`; a switch that is on hands nothing to `users` and the
// group to each declared caller holding the matching bit (the admin group has no bit).
func TestLegacyCapabilityGrants(t *testing.T) {
	t.Parallel()
	callers := []config.CallerConfig{
		{ID: "plain", Token: "t0"},
		{ID: "answ", Token: "t1", CanAnswer: true},
		{ID: "att", Token: "t2", CanAttach: true},
		{ID: "tun", Token: "t3", CanTunnel: true},
		{ID: "boss", Token: "t4", CanAdmin: true},
		{ID: "noid-token-less", CanAnswer: true},
	}
	cat := func(parts ...[]string) []string {
		var out []string
		for _, p := range parts {
			out = append(out, p...)
		}
		slices.Sort(out)
		return out
	}
	users := func(perms ...string) []string { return lines("users", perms...) }
	tests := []struct {
		name      string
		gov       config.GovernanceConfig
		callers   []config.CallerConfig
		want      []string
		wantEmpty bool
	}{
		{
			name: "all off, no callers: every group to users, no reply.others",
			want: cat(users(answerGroup...), users(attachGroup...), users(tunnelGroup...), users(adminGroup...)),
		},
		{
			name:    "all off with bit holders: bits are irrelevant",
			callers: callers,
			want:    cat(users(answerGroup...), users(attachGroup...), users(tunnelGroup...), users(adminGroup...)),
		},
		{
			name:    "answer on: users lose the group, can_answer callers get it plus reply.others",
			gov:     config.GovernanceConfig{RequireAnswerCapability: true},
			callers: callers,
			want: cat(users(attachGroup...), users(tunnelGroup...), users(adminGroup...),
				lines("caller:answ", append(slices.Clone(answerGroup), replyGroup...)...),
				lines("caller:noid-token-less", append(slices.Clone(answerGroup), replyGroup...)...)),
		},
		{
			name:    "attach on",
			gov:     config.GovernanceConfig{RequireAttachCapability: true},
			callers: callers,
			want: cat(users(answerGroup...), users(tunnelGroup...), users(adminGroup...),
				lines("caller:att", attachGroup...)),
		},
		{
			name:    "tunnel on",
			gov:     config.GovernanceConfig{RequireTunnelCapability: true},
			callers: callers,
			want: cat(users(answerGroup...), users(attachGroup...), users(adminGroup...),
				lines("caller:tun", tunnelGroup...)),
		},
		{
			name:    "admin on: nobody but the root keeps the admin group",
			gov:     config.GovernanceConfig{RequireAdminCapability: true},
			callers: callers,
			want:    cat(users(answerGroup...), users(attachGroup...), users(tunnelGroup...)),
		},
		{
			name: "all on, bit holders",
			gov: config.GovernanceConfig{RequireAnswerCapability: true, RequireAdminCapability: true,
				RequireAttachCapability: true, RequireTunnelCapability: true},
			callers: callers,
			want: cat(
				lines("caller:answ", append(slices.Clone(answerGroup), replyGroup...)...),
				lines("caller:noid-token-less", append(slices.Clone(answerGroup), replyGroup...)...),
				lines("caller:att", attachGroup...), lines("caller:tun", tunnelGroup...)),
		},
		{
			name: "all on, no bit holders: nothing at all",
			gov: config.GovernanceConfig{RequireAnswerCapability: true, RequireAdminCapability: true,
				RequireAttachCapability: true, RequireTunnelCapability: true},
			callers:   []config.CallerConfig{{ID: "boss", Token: "t", CanAdmin: true}, {ID: "plain", Token: "t2"}},
			wantEmpty: true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := grantsOf(LegacyCapabilityGrants(&config.ServerConfig{Governance: tc.gov, Callers: tc.callers}))
			if tc.wantEmpty {
				tc.want = []string{}
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("grants = %v\nwant     %v", got, tc.want)
			}
		})
	}
	if got := LegacyCapabilityGrants(nil); len(got) != 0 {
		t.Errorf("nil config converted to %v, want nothing", got)
	}
}
