package authz

import (
	"slices"
	"testing"

	"github.com/inhere/gofer/internal/config"
)

// TestDeriveRoots pins the root-administrator rule of design §2/§3 across the three
// deployment shapes: declared can_admin callers, a single-token deployment (implicit
// `default`), and an anonymous allow_empty_token deployment (no root at all).
func TestDeriveRoots(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		cfg         *config.ServerConfig
		legacyToken bool
		want        []string
	}{
		{name: "nil config", cfg: nil, want: nil},
		{
			name: "single token deployment: default is root",
			cfg:  &config.ServerConfig{Token: "t"}, legacyToken: true,
			want: []string{DefaultCallerID},
		},
		{
			name: "no token at all: no root",
			cfg:  &config.ServerConfig{},
		},
		{
			name: "anonymous deployment: no root",
			cfg:  &config.ServerConfig{AllowEmptyToken: true},
		},
		{
			name: "declared can_admin caller is root",
			cfg: &config.ServerConfig{Callers: []config.CallerConfig{
				{ID: "human", Token: "tok-human"},
				{ID: "boss", Token: "tok-boss", CanAdmin: true},
			}},
			legacyToken: true,
			want:        []string{"boss"},
		},
		{
			name: "callers without can_admin: no root",
			cfg: &config.ServerConfig{Callers: []config.CallerConfig{
				{ID: "agent-dev", Token: "tok-agent"},
			}},
			legacyToken: true,
		},
		{
			name: "legacy token plus declared callers: default is not root",
			cfg: &config.ServerConfig{Callers: []config.CallerConfig{
				{ID: "agent-dev", Token: "tok-agent"},
			}},
			legacyToken: true,
		},
		{
			name: "declared can_admin keeps root even with allow_empty_token",
			cfg: &config.ServerConfig{AllowEmptyToken: true, Callers: []config.CallerConfig{
				{ID: "boss", Token: "tok-boss", CanAdmin: true},
			}},
			want: []string{"boss"},
		},
		{
			name: "two roots, sorted",
			cfg: &config.ServerConfig{Callers: []config.CallerConfig{
				{ID: "zed", Token: "tok-z", CanAdmin: true},
				{ID: "amy", Token: "tok-a", CanAdmin: true},
				// A tokenless declaration names the legacy token's id: it is a root too.
				{ID: "default", CanAdmin: true},
			}},
			legacyToken: true,
			want:        []string{"amy", "default", "zed"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := Derive(tc.cfg, tc.legacyToken)
			if got := d.Roots(); !slices.Equal(got, tc.want) {
				t.Errorf("roots = %v, want %v", got, tc.want)
			}
			for _, id := range []string{"", "default", "unknown"} {
				wantRoot := slices.Contains(tc.want, id) && id != ""
				if got := d.IsRoot(id); got != wantRoot {
					t.Errorf("IsRoot(%q) = %v, want %v", id, got, wantRoot)
				}
			}
		})
	}
}

// TestDeriveRootHasEveryPermission: the root administrator holds the whole catalog,
// auth.manage included, whatever the switches say (design decision 4).
func TestDeriveRootHasEveryPermission(t *testing.T) {
	t.Parallel()
	cfg := &config.ServerConfig{
		Callers: []config.CallerConfig{{ID: "boss", Token: "tok", CanAdmin: true}, {ID: "bob", Token: "tok2"}},
	}
	d := Derive(cfg, true)
	want := make([]string, 0, len(catalog))
	for _, p := range catalog {
		want = append(want, p.Name)
	}
	if got := d.Effective("boss"); !slices.Equal(got, want) {
		t.Errorf("root effective = %v, want the whole catalog %v", got, want)
	}
	// The configuration gives bob nothing: what he holds comes from database grants only.
	if got := d.Effective("bob"); len(got) != 0 {
		t.Errorf("bob effective = %v, want none from the configuration", got)
	}
}

// TestCatalogGroupsCoverEveryConfigPermission is the invariant behind the derivation: the
// `config`-source permissions of the catalog are exactly the gate groups, and the
// `root`-source ones are exactly the strict group — so a new catalog row must be placed
// in design §3 before it can be derived.
func TestCatalogGroupsCoverEveryConfigPermission(t *testing.T) {
	t.Parallel()
	grouped := make(map[string]int)
	for _, group := range [][]string{answerGroup, replyGroup, attachGroup, tunnelGroup, adminGroup} {
		for _, name := range group {
			grouped[name]++
		}
	}
	for _, p := range catalog {
		switch p.Source {
		case SourceGrant:
			if grouped[p.Name] != 1 {
				t.Errorf("grant-source permission %s is in %d gate groups, want exactly 1", p.Name, grouped[p.Name])
			}
		case SourceRoot:
			if p.Name == PermAuthManage {
				continue
			}
			if !slices.Contains(rootOnlyGroup(), p.Name) {
				t.Errorf("root-source permission %s is missing from the strict group", p.Name)
			}
		}
	}
	for name := range grouped {
		p, ok := Lookup(name)
		if !ok {
			t.Errorf("gate group names unknown permission %s", name)
			continue
		}
		if p.Source != SourceGrant {
			t.Errorf("gate group holds %s, whose catalog source is %s, want grant", name, p.Source)
		}
	}
}

// TestFreshInstallUserGrants pins what a brand-new deployment grants to `users` beyond the
// catalog's seeded rows: the answer, attach, tunnel and admin groups (14 permissions) and
// nothing else — in particular not `session.reply.others`, and no permission twice or
// already seeded.
func TestFreshInstallUserGrants(t *testing.T) {
	t.Parallel()
	got := FreshInstallUserGrants()
	want := []string{
		PermJobReview, PermJobWakeOthers, PermInteractionAnswer,
		PermJobAttach,
		PermTunnelOpen,
		PermConfigWrite, PermProjectWrite, PermRulesWrite, PermSkillsWrite,
		PermWorkerManage, PermWorkerUpgrade, PermWorkerUpgradeUpload, PermUpdateApply,
		PermTrackerDelete,
	}
	if !slices.Equal(got, want) {
		t.Fatalf("FreshInstallUserGrants = %v, want %v", got, want)
	}
	seen := map[string]bool{}
	for _, name := range got {
		if seen[name] {
			t.Errorf("%s listed twice", name)
		}
		seen[name] = true
		p, ok := Lookup(name)
		if !ok {
			t.Errorf("%s is not in the catalog", name)
			continue
		}
		if p.SeedVersion != NotSeeded {
			t.Errorf("%s is already planted by seed version %d", name, p.SeedVersion)
		}
		if p.Source != SourceGrant {
			t.Errorf("%s has source %s, want grant", name, p.Source)
		}
	}
	if seen[PermSessionReplyOthers] {
		t.Errorf("%s must not be a default grant", PermSessionReplyOthers)
	}
}
