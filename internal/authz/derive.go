// Derivation of the root administrator set (design §2「根管理员」 of
// docs/design/2026-10-14-db-capabilities-and-session-grants-design.md).
//
// The capability bits and governance switches of the old style no longer derive any
// permission: a user-class caller's permissions come from the root administrator (all of
// them) and from database grants (the `users` and `caller:<id>` subjects, plus session
// grants). The one-time conversion of the old keys into database grants lives in
// legacy_caps.go.
//
// Only a user-class caller has permissions: worker and job credentials are confined by
// their own route tables (workercredential.go / jobcredential.go) and never consult a
// Derivation.
package authz

import (
	"slices"

	"github.com/inhere/gofer/internal/config"
)

// DefaultCallerID is the caller id of the legacy single server token (httpapi
// buildCallers): a deployment that declares no `server.callers` has exactly this one
// authenticating caller, and design §2 makes it the root administrator.
const DefaultCallerID = "default"

// rootOnlyGroup is design §3's「严格检查的那组」: the permissions only the root
// administrator has, whatever the switches say. It is read off the catalog's
// `SourceRoot` rows (auth.manage is source=root too, but it is the grant-management
// permission itself, never a route grant), so the list has exactly one definition. The
// derivation never grants any of them: only the root administrator has them, which is
// the `Effective(root)` branch plus the truth-table test's strict-action cells.
func rootOnlyGroup() []string {
	var out []string
	for _, p := range catalog {
		if p.Source == SourceRoot && p.Name != PermAuthManage {
			out = append(out, p.Name)
		}
	}
	return out
}

// Derivation is the permission set one configuration derives, plus the root
// administrators of that configuration. It is immutable after Derive returns, and it is
// one half of the httpapi configuration snapshot (design §3「一致性」).
type Derivation struct {
	roots      []string            // root administrator caller ids, sorted
	rootSet    map[string]struct{} // the same ids, for lookup
	deprecated []Deprecated        // old capability keys still set (hint only)
}

// Derive computes the root administrators and the config-derived grants of cfg (design
// §2 / §3).
//
// legacyToken reports whether the deployment's single server token is live — the httpapi
// entry layer passes the effective token it authenticates with, which may come from the
// config, the environment or a flag and is therefore invisible to cfg. It only matters
// for a deployment that declares no callers at all: that `default` caller is the root
// administrator (design §2). Which deployments have a root at all is
// config.ServerConfig.HasRootAdmin — an allow_empty_token deployment that declares no
// callers has none, so the id is not invented for it.
//
// A nil cfg yields an empty derivation: no root, no grant.
func Derive(cfg *config.ServerConfig, legacyToken bool) *Derivation {
	d := &Derivation{rootSet: map[string]struct{}{}}
	if cfg == nil {
		return d
	}
	if cfg.HasRootAdmin() {
		if ids := cfg.RootAdminCallers(); len(ids) > 0 {
			d.roots = append(d.roots, ids...)
		} else if legacyToken {
			// The single-token deployment (design §2): `default` is the root.
			d.roots = append(d.roots, DefaultCallerID)
		}
		slices.Sort(d.roots)
		for _, id := range d.roots {
			d.rootSet[id] = struct{}{}
		}
	}
	d.deprecated = deprecatedKeys(cfg)
	return d
}

// Roots returns the caller ids of the root administrators, sorted. Empty means the
// deployment has none (design: the permission page is read-only then).
func (d *Derivation) Roots() []string { return slices.Clone(d.roots) }

// IsRoot reports whether callerID is a root administrator, which holds every permission
// and is the only subject that may manage grants.
func (d *Derivation) IsRoot(callerID string) bool {
	if d == nil || callerID == "" {
		return false
	}
	_, ok := d.rootSet[callerID]
	return ok
}

// Effective returns the permissions the configuration itself gives callerID: every
// permission for a root administrator and nothing for anybody else — every other
// permission comes from a database grant (design §2) and is folded in by the entry layer.
func (d *Derivation) Effective(callerID string) []string {
	if d == nil || !d.IsRoot(callerID) {
		return nil
	}
	out := make([]string, 0, len(catalog))
	for _, p := range catalog {
		out = append(out, p.Name)
	}
	return out
}
