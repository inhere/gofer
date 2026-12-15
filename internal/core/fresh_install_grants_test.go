package core

import (
	"bytes"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/gookit/goutil/x/assert"

	"github.com/inhere/gofer/internal/authz"
	"github.com/inhere/gofer/internal/config"
)

// TestFreshInstallStartsWithTheDefaultGrantsAndSaysNothingAboutOldKeys: the first start of a
// brand-new deployment (empty database, no old keys anywhere) holds exactly the catalog's
// seeded rows plus the default groups for `users` — and does not log that old keys were
// converted, because there was nothing to convert.
func TestFreshInstallStartsWithTheDefaultGrantsAndSaysNothingAboutOldKeys(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })

	cfg := &config.Config{Storage: config.StorageConfig{Root: t.TempDir()}}
	config.ApplyDefaults(cfg)
	cr, err := Build(cfg)
	assert.NoErr(t, err)
	t.Cleanup(func() { _ = cr.Close() })

	assert.False(t, strings.Contains(buf.String(), "converted into database grants"), buf.String())
	assert.False(t, strings.Contains(strings.ToLower(buf.String()), "capability"), buf.String())

	rows, err := cr.Store.ListActiveAuthGrantsAll()
	assert.NoErr(t, err)
	var got []string
	for _, g := range rows {
		assert.Eq(t, "users", g.Subject)
		got = append(got, g.Pattern)
	}
	var want []string
	for v := authz.SeedV1; v <= authz.SeedV3; v++ {
		for _, p := range authz.Seeded(v) {
			want = append(want, p.Name)
		}
	}
	want = append(want, authz.FreshInstallUserGrants()...)
	slices.Sort(got)
	slices.Sort(want)
	assert.Eq(t, want, got)
	assert.Eq(t, 14, len(authz.FreshInstallUserGrants()))
}
