package config

import (
	"path/filepath"
	"testing"

	yaml "github.com/goccy/go-yaml"
)

// setExpandHomeHome points os.UserHomeDir() at home on both platforms (HOME on unix,
// USERPROFILE on Windows).
func setExpandHomeHome(t *testing.T, home string) {
	t.Helper()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
}

// TestExpandHome pins the tilde forms a worker owner actually types: `~`, `~/…` and
// the Windows `~\…`. `~user` is NOT supported and must survive verbatim — expanding
// it would silently point a root at the wrong tree.
func TestExpandHome(t *testing.T) {
	home := t.TempDir()
	setExpandHomeHome(t, home)

	cases := []struct {
		in   string
		want string
	}{
		{"~", home},
		{"~/proj", filepath.Join(home, "proj")},
		{"~/work/deep/proj", filepath.Join(home, "work", "deep", "proj")},
		{`~\proj`, filepath.Join(home, "proj")},
		{"/abs/proj", "/abs/proj"},
		{"", ""},
		{"~/", home},
		{"~user/proj", "~user/proj"},
		{"a~/b", "a~/b"},
	}
	for _, c := range cases {
		if got := ExpandHome(c.in); got != c.want {
			t.Errorf("ExpandHome(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// TestExpandHomeUnresolvableHome proves an unresolved home leaves the path as the
// operator wrote it (the doctor then reports THAT spelling, not a broken one).
func TestExpandHomeUnresolvableHome(t *testing.T) {
	if got := expandHomeIn("~/proj", ""); got != "~/proj" {
		t.Fatalf("expandHomeIn with no home = %q, want the original", got)
	}
}

// TestDecodeWorkerConfigExpandsRootHome pins the load-time expansion: roots[].to is
// resolved in memory (so MapRoot / doctor / validate agree) while `from` stays a
// server-side logical prefix.
func TestDecodeWorkerConfigExpandsRootHome(t *testing.T) {
	home := t.TempDir()
	setExpandHomeHome(t, home)

	src := `
worker_id: w1
roots:
  - from: /srv/work
    to: ~/work
  - from: /srv/other
    to: /abs/other
  - from: /srv/third
    to: ~stranger/third
`
	wc, err := DecodeWorkerConfig("worker.yaml", []byte(src))
	if err != nil {
		t.Fatalf("decode worker config: %v", err)
	}
	if want := filepath.Join(home, "work"); wc.Roots[0].To != want {
		t.Errorf("roots[0].to = %q, want %q", wc.Roots[0].To, want)
	}
	if wc.Roots[0].From != "/srv/work" {
		t.Errorf("roots[0].from = %q, want the logical prefix unchanged", wc.Roots[0].From)
	}
	if wc.Roots[1].To != "/abs/other" {
		t.Errorf("roots[1].to = %q, want a plain path unchanged", wc.Roots[1].To)
	}
	if wc.Roots[2].To != "~stranger/third" {
		t.Errorf("roots[2].to = %q, want ~user kept verbatim", wc.Roots[2].To)
	}
}

// TestMapRootResolvesExpandedHomeRoot proves the expansion reaches the resolver that
// every dispatch goes through: a root declared as `~/work` maps a logical path onto
// the real home tree.
func TestMapRootResolvesExpandedHomeRoot(t *testing.T) {
	home := t.TempDir()
	setExpandHomeHome(t, home)

	var wc WorkerConfig
	if err := yaml.Unmarshal([]byte("roots:\n  - from: /srv/work\n    to: ~/work\n"), &wc); err != nil {
		t.Fatalf("decode: %v", err)
	}
	wc.ExpandRootHomes()
	host, ok := wc.MapRoot("/srv/work/proj-a")
	if !ok {
		t.Fatalf("MapRoot(%q) missed the expanded root %+v", "/srv/work/proj-a", wc.Roots)
	}
	if want := filepath.ToSlash(filepath.Join(home, "work", "proj-a")); host != want {
		t.Fatalf("MapRoot = %q, want %q", host, want)
	}
}
