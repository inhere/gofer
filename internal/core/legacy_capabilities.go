package core

import (
	"fmt"
	"log/slog"

	"github.com/inhere/gofer/internal/authz"
	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/jobstore"
)

// migrateLegacyCapabilities is the one-time upgrade conversion of the old capability bits
// and governance switches (issue gofer-rzd1): at the first start of the new code it writes
// what those keys used to derive as database grants, so no deployment's effective
// permissions change, and never reads them again (the store records that it ran).
//
// DEPRECATED(v0.231): remove in v0.234 together with the old keys.
func migrateLegacyCapabilities(cfg *config.Config, store *jobstore.Store) error {
	if cfg == nil || store == nil {
		return nil
	}
	grants := authz.LegacyCapabilityGrants(&cfg.Server)
	applied, err := store.ApplyLegacyCapabilityGrants(grants)
	if err != nil {
		return fmt.Errorf("convert the old capability keys into database grants: %w", err)
	}
	if applied {
		slog.Info("core: the old capability bits and governance switches were converted into database grants once; "+
			"they no longer take effect and can be removed from the configuration (grants are managed on the web)",
			"grants", len(grants))
	}
	return nil
}
