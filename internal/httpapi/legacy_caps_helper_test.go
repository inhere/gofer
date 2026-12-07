package httpapi

import (
	"testing"

	"github.com/inhere/gofer/internal/authz"
	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/jobstore"
)

// applyLegacyCaps does for a test fixture what core.New does at the first start of a
// deployment: the old capability bits and governance switches of sc are converted, once,
// into database grants (authz.LegacyCapabilityGrants). The old keys decide nothing at
// request time any more, so a fixture that sets them must go through this to get the
// permissions they used to derive.
func applyLegacyCaps(t *testing.T, st *jobstore.Store, sc *config.ServerConfig) {
	t.Helper()
	if _, err := st.ApplyLegacyCapabilityGrants(authz.LegacyCapabilityGrants(sc)); err != nil {
		t.Fatalf("convert the old capability keys: %v", err)
	}
}
