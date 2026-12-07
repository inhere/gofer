package jobstore

import (
	"testing"

	"github.com/gookit/goutil/x/assert"

	"github.com/inhere/gofer/internal/authz"
)

// TestApplyLegacyCapabilityGrantsOnceAndAtomic: the conversion writes its rows and the marker
// in one transaction, runs only once, never touches a row an administrator revoked afterwards,
// and a failing row leaves nothing behind (no marker either, so the next start retries).
func TestApplyLegacyCapabilityGrantsOnceAndAtomic(t *testing.T) {
	s := openTest(t)
	base, err := s.ListAuthGrants()
	assert.NoErr(t, err)
	verBefore, err := s.AuthGrantsVersion()
	assert.NoErr(t, err)

	// A failing conversion (the second row names an unknown subject kind) rolls back whole.
	bad := []authz.LegacyGrant{
		{Subject: "users", Permission: authz.PermJobAttach},
		{Subject: "worker:w1", Permission: authz.PermTunnelOpen},
	}
	applied, err := s.ApplyLegacyCapabilityGrants(bad)
	assert.Err(t, err)
	assert.False(t, applied)
	rows, err := s.ListAuthGrants()
	assert.NoErr(t, err)
	assert.Eq(t, len(base), len(rows))
	_, marked, err := authMetaValue(s.db, AuthMetaLegacyCapsMigrated)
	assert.NoErr(t, err)
	assert.False(t, marked)

	// The retry with good rows applies, bumps the grant-table generation and records itself.
	good := []authz.LegacyGrant{
		{Subject: "users", Permission: authz.PermJobAttach},
		{Subject: "caller:alice", Permission: authz.PermTunnelOpen},
	}
	applied, err = s.ApplyLegacyCapabilityGrants(good)
	assert.NoErr(t, err)
	assert.True(t, applied)
	rows, err = s.ListAuthGrants()
	assert.NoErr(t, err)
	assert.Eq(t, len(base)+2, len(rows))
	g, ok, err := s.GetAuthGrant("legacy-caps:caller:alice:" + authz.PermTunnelOpen)
	assert.NoErr(t, err)
	assert.True(t, ok)
	assert.Eq(t, "caller:alice", g.Subject)
	assert.Eq(t, authz.PermTunnelOpen, g.Pattern)
	assert.Eq(t, []string{authz.PermTunnelOpen}, g.ExpandSnapshot)
	verAfter, err := s.AuthGrantsVersion()
	assert.NoErr(t, err)
	assert.True(t, verAfter > verBefore)

	// An administrator revokes one; running the conversion again (with other rows, a
	// different config) neither restores it nor adds anything.
	_, ok, err = s.RevokeAuthGrant("legacy-caps:users:"+authz.PermJobAttach, "admin")
	assert.NoErr(t, err)
	assert.True(t, ok)
	applied, err = s.ApplyLegacyCapabilityGrants([]authz.LegacyGrant{{Subject: "users", Permission: authz.PermConfigWrite}})
	assert.NoErr(t, err)
	assert.False(t, applied)
	rows, err = s.ListAuthGrants()
	assert.NoErr(t, err)
	assert.Eq(t, len(base)+2, len(rows))
	g, _, err = s.GetAuthGrant("legacy-caps:users:" + authz.PermJobAttach)
	assert.NoErr(t, err)
	assert.True(t, g.RevokedAt != 0)
}
