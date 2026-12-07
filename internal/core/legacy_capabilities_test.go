package core

import (
	"path/filepath"
	"testing"

	"github.com/gookit/goutil/x/assert"

	"github.com/inhere/gofer/internal/authz"
	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/jobstore"
)

// TestMigrateLegacyCapabilitiesReadsTheOldKeysOnce: the first start converts the state the old
// keys describe into database grants, and every later start — with the keys deleted, or even
// changed — leaves the table alone, so the old keys never decide anything again.
func TestMigrateLegacyCapabilitiesReadsTheOldKeysOnce(t *testing.T) {
	st, err := jobstore.Open(filepath.Join(t.TempDir(), "gofer.db"))
	assert.NoErr(t, err)
	t.Cleanup(func() { _ = st.Close() })

	cfg := &config.Config{Server: config.ServerConfig{
		Callers: []config.CallerConfig{
			{ID: "boss", Token: "t0", CanAdmin: true},
			{ID: "att", Token: "t1", CanAttach: true},
			{ID: "db-user", Token: "t2"},
		},
		Governance: config.GovernanceConfig{
			RequireAdminCapability: true, RequireAttachCapability: true, RequireTunnelCapability: true,
		},
	}}
	assert.NoErr(t, migrateLegacyCapabilities(cfg, st))
	rows, err := st.ListActiveAuthGrantsAll()
	assert.NoErr(t, err)
	has := func(subject, perm string) bool {
		for _, g := range rows {
			if g.Subject == subject && g.Pattern == perm {
				return true
			}
		}
		return false
	}
	assert.True(t, has("users", authz.PermInteractionAnswer))
	assert.True(t, has("caller:att", authz.PermJobAttach))
	assert.False(t, has("users", authz.PermJobAttach))
	assert.False(t, has("users", authz.PermConfigWrite))
	assert.False(t, has("users", authz.PermTunnelOpen))
	n := len(rows)

	// Second start: the keys are gone (and a different value would not matter either).
	assert.NoErr(t, migrateLegacyCapabilities(&config.Config{}, st))
	rows, err = st.ListActiveAuthGrantsAll()
	assert.NoErr(t, err)
	assert.Eq(t, n, len(rows))
	assert.NoErr(t, migrateLegacyCapabilities(nil, st))
}
