package authz

// The grants a new deployment starts with, beyond the catalog's seeded rows.
//
// Four groups of permissions are held through database grants (Source `grant`) but are not
// seeded by a catalog seed version: a deployment that has not touched its permissions lets
// every user-class caller answer / review / wake, attach to a terminal, open a tunnel and
// edit the administrative configuration. A seed version (SeedVersion) would plant them in
// every existing database as well, including one whose administrator withdrew a group, so
// they have their own rule: a brand-new database gets them once, when its permission tables
// are created (jobstore seedAuthGrants); an existing database keeps exactly the grants it
// already has.
var (
	// answerGroup is the answer / review / wake group.
	answerGroup = []string{PermJobReview, PermJobWakeOthers, PermInteractionAnswer}
	// replyGroup is `session.reply.others`: it has no default `users` grant at all — nobody
	// but the root administrator (and an explicit grant) may answer for another's session.
	replyGroup = []string{PermSessionReplyOthers}
	// attachGroup is `job.attach`.
	attachGroup = []string{PermJobAttach}
	// tunnelGroup is `tunnel.open`.
	tunnelGroup = []string{PermTunnelOpen}
	// adminGroup is the administrative group (configuration, project, rules and skills
	// edits, worker management and upgrade, update apply, tracker delete).
	adminGroup = []string{
		PermConfigWrite, PermProjectWrite, PermRulesWrite, PermSkillsWrite,
		PermWorkerManage, PermWorkerUpgrade, PermWorkerUpgradeUpload, PermUpdateApply,
		PermTrackerDelete,
	}
)

// FreshInstallUserGrants returns the permissions a brand-new database grants to the `users`
// subject on top of the catalog's seeded rows, in a stable order (answer, attach, tunnel,
// admin group). A new slice each call.
func FreshInstallUserGrants() []string {
	var out []string
	for _, g := range [][]string{answerGroup, attachGroup, tunnelGroup, adminGroup} {
		out = append(out, g...)
	}
	return out
}
