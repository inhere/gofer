package authz

import (
	"slices"

	"github.com/inhere/gofer/internal/config"
)

// Deprecated is one old capability key the configuration still sets. Caller names the
// caller that sets it for the per-caller bits, and is empty for the governance switches.
type Deprecated struct {
	Key    string
	Caller string
}

// DeprecatedIn / DeprecatedRemoveIn are the release markers of the old keys (G032: a
// compatibility path carries `DEPRECATED(v<in>): remove in v<in+3>` and a startup hint).
const (
	DeprecatedIn       = "v0.231"
	DeprecatedRemoveIn = "v0.234"
)

// deprecatedKeys reports the capability bits and governance switches of the old style that
// this configuration still sets, so the startup hint can tell the operator they no longer
// do anything. can_admin is NOT one of them: it names the root administrator.
func deprecatedKeys(cfg *config.ServerConfig) []Deprecated {
	var out []Deprecated
	bits := []struct {
		key string
		set func(config.CallerConfig) bool
	}{
		{"server.callers[].can_answer", func(cc config.CallerConfig) bool { return cc.CanAnswer }},
		{"server.callers[].can_attach", func(cc config.CallerConfig) bool { return cc.CanAttach }},
		{"server.callers[].can_tunnel", func(cc config.CallerConfig) bool { return cc.CanTunnel }},
	}
	for _, bit := range bits {
		for _, cc := range cfg.Callers {
			if bit.set(cc) {
				out = append(out, Deprecated{Key: bit.key, Caller: cc.ID})
			}
		}
	}
	gates := []struct {
		key string
		on  bool
	}{
		{"server.governance.require_answer_capability", cfg.Governance.RequireAnswerCapability},
		{"server.governance.require_admin_capability", cfg.Governance.RequireAdminCapability},
		{"server.governance.require_attach_capability", cfg.Governance.RequireAttachCapability},
		{"server.governance.require_tunnel_capability", cfg.Governance.RequireTunnelCapability},
	}
	for _, gate := range gates {
		if gate.on {
			out = append(out, Deprecated{Key: gate.key})
		}
	}
	return out
}

// Deprecations returns the old capability keys the configuration still sets (hint list, in
// a stable order).
func (d *Derivation) Deprecations() []Deprecated {
	if d == nil {
		return nil
	}
	return slices.Clone(d.deprecated)
}
