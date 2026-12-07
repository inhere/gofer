// The one-time conversion of the old capability bits and governance switches into database
// grants (issue gofer-rzd1; G032: the keys themselves are kept only so this conversion can
// read them once).
//
// Before v0.231 four config switches (`server.governance.require_*_capability`) and three
// caller bits (`server.callers[].can_answer / can_attach / can_tunnel`) derived the
// permissions of four groups on every configuration load:
//
//   - switch off (the default): the group was granted to the `users` subject;
//   - switch on: only the declared callers holding the matching bit got the group.
//
// Those keys no longer decide anything. At the first start of the new code the state they
// described is written once as database grants (LegacyCapabilityGrants), so an upgrade
// changes nobody's effective permissions and the operator can revoke them on the web
// afterwards. The result is a pure function of the configuration; storing it atomically and
// only once is jobstore.ApplyLegacyCapabilityGrants.
package authz

import "github.com/inhere/gofer/internal/config"

// DEPRECATED(v0.231): remove in v0.234 — the groups below only exist for the one-time
// conversion of the old keys (LegacyCapabilityGrants).
var (
	// answerGroup is the「answer 组」of the old `require_answer_capability` switch.
	answerGroup = []string{PermJobReview, PermJobWakeOthers, PermInteractionAnswer}
	// replyGroup is `session.reply.others`: gated by the same switch, but with no `users`
	// grant at all — with the switch off nobody gained it (a non-owner was refused).
	replyGroup = []string{PermSessionReplyOthers}
	// attachGroup is `job.attach`: the old `require_attach_capability` switch.
	attachGroup = []string{PermJobAttach}
	// tunnelGroup is `tunnel.open`: the old `require_tunnel_capability` switch.
	tunnelGroup = []string{PermTunnelOpen}
	// adminGroup is the「admin 组」of the old `require_admin_capability` switch: with the
	// switch on nobody but the root administrator kept it, so no caller column exists.
	adminGroup = []string{
		PermConfigWrite, PermProjectWrite, PermRulesWrite, PermSkillsWrite,
		PermWorkerManage, PermWorkerUpgrade, PermWorkerUpgradeUpload, PermUpdateApply,
		PermTrackerDelete,
	}
)

// LegacyGrant is one database grant the conversion writes: a literal permission name for
// a subject (`users` or `caller:<id>`).
type LegacyGrant struct {
	Subject    string
	Permission string
}

// LegacyCapabilityGrants returns the grants that reproduce, as database rows, exactly what
// the old switches and bits derived from cfg. It reads the old keys here and nowhere else.
//
//   - switch off or absent: the group goes to the `users` subject (the root administrator
//     has everything anyway, and `session.reply.others` was never given to `users`);
//   - switch on: nothing goes to `users`; every DECLARED caller holding the matching bit
//     gets the group as `caller:<id>` (admin has no bit: nobody gets it).
//
// The order is stable (group order, then caller order of the configuration) and a nil cfg
// yields nothing.
func LegacyCapabilityGrants(cfg *config.ServerConfig) []LegacyGrant {
	if cfg == nil {
		return nil
	}
	g := cfg.Governance
	var out []LegacyGrant
	toUsers := func(perms []string) {
		for _, p := range perms {
			out = append(out, LegacyGrant{Subject: string(SubjectUsers), Permission: p})
		}
	}
	toCapable := func(perms []string, ok func(config.CallerConfig) bool) {
		for _, cc := range cfg.Callers {
			if cc.ID == "" || !ok(cc) {
				continue
			}
			for _, p := range perms {
				out = append(out, LegacyGrant{Subject: SubjectOf(SubjectCaller, cc.ID), Permission: p})
			}
		}
	}
	if g.RequireAnswerCapability {
		toCapable(answerGroup, func(cc config.CallerConfig) bool { return cc.CanAnswer })
		toCapable(replyGroup, func(cc config.CallerConfig) bool { return cc.CanAnswer })
	} else {
		toUsers(answerGroup)
	}
	if g.RequireAttachCapability {
		toCapable(attachGroup, func(cc config.CallerConfig) bool { return cc.CanAttach })
	} else {
		toUsers(attachGroup)
	}
	if g.RequireTunnelCapability {
		toCapable(tunnelGroup, func(cc config.CallerConfig) bool { return cc.CanTunnel })
	} else {
		toUsers(tunnelGroup)
	}
	if !g.RequireAdminCapability {
		toUsers(adminGroup)
	}
	return out
}
