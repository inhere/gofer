package httpapi

import (
	"fmt"
	"slices"
	"testing"

	"github.com/inhere/gofer/internal/authz"
	"github.com/inhere/gofer/internal/config"
)

// The four permission groups the old switches governed, written out literally (not read from
// the authz group variables) so this file is an independent oracle of the old behaviour.
var (
	oldAnswerPerms = []string{authz.PermJobReview, authz.PermJobWakeOthers, authz.PermInteractionAnswer}
	oldReplyPerms  = []string{authz.PermSessionReplyOthers}
	oldAttachPerms = []string{authz.PermJobAttach}
	oldTunnelPerms = []string{authz.PermTunnelOpen}
	oldAdminPerms  = []string{
		authz.PermConfigWrite, authz.PermProjectWrite, authz.PermRulesWrite, authz.PermSkillsWrite,
		authz.PermWorkerManage, authz.PermWorkerUpgrade, authz.PermWorkerUpgradeUpload, authz.PermUpdateApply,
		authz.PermTrackerDelete,
	}
)

// groupPerms is every permission one of the four old groups ever carried.
func groupPerms() []string {
	var out []string
	for _, g := range [][]string{oldAnswerPerms, oldReplyPerms, oldAttachPerms, oldTunnelPerms, oldAdminPerms} {
		out = append(out, g...)
	}
	return out
}

// oldGroupPerms is what the pre-v0.231 derivation gave a NON-root caller of the four groups
// (the `users` floor plus the caller's own bits), restated from the old rules:
//
//   - switch off: the group went to every caller (`session.reply.others` to nobody);
//   - switch on: only a declared caller holding the matching bit got it (admin: nobody).
func oldGroupPerms(cfg *config.ServerConfig, caller string) []string {
	var bits config.CallerConfig
	for _, cc := range cfg.Callers {
		if cc.ID == caller {
			bits = cc
		}
	}
	var out []string
	g := cfg.Governance
	if !g.RequireAnswerCapability {
		out = append(out, oldAnswerPerms...)
	} else if bits.CanAnswer {
		out = append(out, oldAnswerPerms...)
		out = append(out, oldReplyPerms...)
	}
	if !g.RequireAttachCapability || bits.CanAttach {
		out = append(out, oldAttachPerms...)
	}
	if !g.RequireTunnelCapability || bits.CanTunnel {
		out = append(out, oldTunnelPerms...)
	}
	if !g.RequireAdminCapability {
		out = append(out, oldAdminPerms...)
	}
	slices.Sort(out)
	return out
}

// heldGroupPerms is what the live resolver says a caller holds among the four groups.
func heldGroupPerms(s *Server, caller string) []string {
	d := s.effective(caller, "")
	var out []string
	for _, p := range groupPerms() {
		if d.Has(p) {
			out = append(out, p)
		}
	}
	slices.Sort(out)
	return out
}

// stripOldKeys is the configuration an operator ends up with after deleting the old keys, as
// the production deployment does after the upgrade: the same callers (and root), none of the
// switches or bits.
func stripOldKeys(sc config.ServerConfig) config.ServerConfig {
	sc.Governance.RequireAnswerCapability = false
	sc.Governance.RequireAdminCapability = false
	sc.Governance.RequireAttachCapability = false
	sc.Governance.RequireTunnelCapability = false
	callers := slices.Clone(sc.Callers)
	for i := range callers {
		callers[i].CanAnswer, callers[i].CanAttach, callers[i].CanTunnel = false, false, false
	}
	sc.Callers = callers
	return sc
}

// TestLegacyCapabilityConversionKeepsEffectivePermissions is the equivalence of the upgrade
// conversion (gofer-rzd1): for every combination of the four switches (on / off) and for
// callers with every bit and none, the permissions the resolver reports after the one-time
// conversion are exactly what the old derivation gave — and they stay the same after the old
// keys are deleted from the configuration and it is reloaded, and after the conversion runs a
// second time.
func TestLegacyCapabilityConversionKeepsEffectivePermissions(t *testing.T) {
	t.Parallel()
	callers := []config.CallerConfig{
		{ID: "root", Token: "tok-root", CanAdmin: true},
		{ID: "answ", Token: "tok-answ", CanAnswer: true},
		{ID: "att", Token: "tok-att", CanAttach: true},
		{ID: "tun", Token: "tok-tun", CanTunnel: true},
		{ID: "all", Token: "tok-all", CanAnswer: true, CanAttach: true, CanTunnel: true},
		// A caller that lives in the database has no bits at all.
		{ID: "stored", Token: "tok-stored"},
	}
	for mask := 0; mask < 16; mask++ {
		gov := config.GovernanceConfig{
			RequireAnswerCapability: mask&1 != 0,
			RequireAdminCapability:  mask&2 != 0,
			RequireAttachCapability: mask&4 != 0,
			RequireTunnelCapability: mask&8 != 0,
		}
		for _, withCallers := range []bool{true, false} {
			name := fmt.Sprintf("answer=%v admin=%v attach=%v tunnel=%v callers=%v",
				gov.RequireAnswerCapability, gov.RequireAdminCapability, gov.RequireAttachCapability,
				gov.RequireTunnelCapability, withCallers)
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				sc := config.ServerConfig{Token: "legacy", Governance: gov}
				if withCallers {
					sc.Callers = callers
				}
				// newTestServerCfg runs the conversion (applyLegacyCaps) with the old keys set.
				s := newTestServerCfg(t, sc)
				ids := []string{"stored", "unlisted"}
				for _, cc := range sc.Callers {
					ids = append(ids, cc.ID)
				}
				check := func(stage string, cfg config.ServerConfig) {
					t.Helper()
					for _, id := range ids {
						if s.effective(id, "").Root() {
							continue
						}
						if got, want := heldGroupPerms(s, id), oldGroupPerms(&sc, id); !slices.Equal(got, want) {
							t.Errorf("%s: caller %s holds %v, want %v (the old derivation)", stage, id, got, want)
						}
					}
				}
				check("after the conversion", sc)

				// The conversion is recorded: running it again changes nothing.
				st := s.jobs.Meta()
				before, err := st.ListAuthGrants()
				if err != nil {
					t.Fatal(err)
				}
				applied, err := st.ApplyLegacyCapabilityGrants(authz.LegacyCapabilityGrants(&sc))
				if err != nil || applied {
					t.Fatalf("second conversion: applied=%v err=%v, want a recorded no-op", applied, err)
				}
				after, err := st.ListAuthGrants()
				if err != nil {
					t.Fatal(err)
				}
				if len(after) != len(before) {
					t.Fatalf("second conversion changed the grant table: %d -> %d rows", len(before), len(after))
				}

				// The operator deletes the old keys and the configuration reloads.
				stripped := stripOldKeys(sc)
				s.SetServerConfig(&stripped)
				check("after the old keys were deleted", stripped)
			})
		}
	}
}

// TestLegacyConversionProductionShape is the regression case of the deployment this change
// was made for: a root administrator in the file, other callers in the database, and the
// admin / attach / tunnel switches all on. After the upgrade conversion — and again after the
// old keys are deleted — none of the database callers holds the admin group, job.attach or
// tunnel.open, and the root still holds everything.
func TestLegacyConversionProductionShape(t *testing.T) {
	t.Parallel()
	sc := config.ServerConfig{
		Callers: []config.CallerConfig{
			{ID: "default", Token: "tok-default", CanAdmin: true},
			{ID: "db-a", Token: "tok-a"},
			{ID: "db-b", Token: "tok-b"},
		},
		Governance: config.GovernanceConfig{
			RequireAdminCapability: true, RequireAttachCapability: true, RequireTunnelCapability: true,
		},
	}
	s := newTestServerCfg(t, sc)
	denied := append(slices.Clone(oldAdminPerms), authz.PermJobAttach, authz.PermTunnelOpen)
	check := func(stage string) {
		t.Helper()
		for _, id := range []string{"db-a", "db-b"} {
			d := s.effective(id, "")
			for _, p := range denied {
				if d.Has(p) {
					t.Errorf("%s: database caller %s holds %s", stage, id, p)
				}
			}
			// The switch that was off keeps its group for everybody.
			if !d.Has(authz.PermInteractionAnswer) {
				t.Errorf("%s: database caller %s lost interaction.answer (its switch was off)", stage, id)
			}
		}
		if d := s.effective("default", ""); !d.Root() || !d.Has(authz.PermConfigWrite) || !d.Has(authz.PermTunnelOpen) {
			t.Errorf("%s: the root administrator lost permissions", stage)
		}
	}
	check("after the conversion")
	stripped := stripOldKeys(sc)
	s.SetServerConfig(&stripped)
	check("after the old keys were deleted")
}
