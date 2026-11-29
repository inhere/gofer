package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMaskEntryValueUsesSecretColumn(t *testing.T) {
	cases := []struct {
		path, in string
		hide     []string
		show     []string
	}{
		{"agents.a", "command: echo\nenv:\n  API_KEY: s3cret\n  OTHER: also-secret\n", []string{"s3cret", "also-secret"}, []string{"command: echo", "API_KEY"}},
		{"server.notification", "enabled: true\nwebhooks:\n- url: https://h.example/hook?token=zzz\n  events: [job.terminal]\n", []string{"zzz"}, []string{"job.terminal", "enabled: true"}},
		{"server.workers.w1", "token: wtok\nlabels: [a]\n", []string{"wtok"}, []string{"labels"}},
		{"mcp_servers.m", "url: https://u.example/x?k=1\nenv:\n  K: v1\nsecret_headers:\n  H: v2\ncommand: run\n", []string{"u.example", "v1", "v2"}, []string{"command: run"}},
		{"roles.r", "agent: a\nenv:\n  K: roleenv\n", []string{"roleenv"}, []string{"agent: a"}},
		{"http_proxy", "proxy_url: http://user:pw@proxy:1\n", []string{"pw@proxy"}, nil},
	}
	for _, c := range cases {
		got := MaskEntryValue(c.path, c.in)
		for _, h := range c.hide {
			if strings.Contains(got, h) {
				t.Errorf("%s: %q leaked in %q", c.path, h, got)
			}
		}
		for _, s := range c.show {
			if !strings.Contains(got, s) {
				t.Errorf("%s: %q missing from %q", c.path, s, got)
			}
		}
	}
	if got := MaskEntryValue("agents.a", "not: [valid"); got != MaskedValue {
		t.Errorf("unreadable text must be masked whole, got %q", got)
	}
	if got := MaskEntryValue("agents.a", ""); got != "" {
		t.Errorf("empty stays empty, got %q", got)
	}
}

// An entry text the load would reject must not be stored.
func TestCheckEntryText(t *testing.T) {
	if err := CheckEntryText("projects.p", "host_path: /srv/p\n"); err != nil {
		t.Fatal(err)
	}
	if err := CheckEntryText("projects.p", "max_concurrent_jobs: abc\n"); err == nil {
		t.Fatal("a mistyped value must be rejected")
	}
	if err := CheckEntryText("tools", "x: 1\n"); err == nil {
		t.Fatal("a file-owned path must be rejected")
	}
}

func TestStageWritesRestoreAndDiscard(t *testing.T) {
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a.yaml"), filepath.Join(dir, "new", "b.yaml")
	if err := os.WriteFile(a, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := StageWrites([]FileWrite{{Path: a, Data: []byte("A")}, {Path: b, Data: []byte("B")}})
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(a); string(got) != "old" {
		t.Fatalf("staging must not replace the target: %q", got)
	}
	if err := s.Commit(nil); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(a); string(got) != "A" {
		t.Fatalf("commit: %q", got)
	}
	if err := s.Restore(); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(a); string(got) != "old" {
		t.Fatalf("restore: %q", got)
	}
	if _, err := os.Stat(b); err == nil {
		t.Fatal("a file that did not exist must be removed again")
	}
	s.Discard()
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.Contains(e.Name(), ".tmp-") {
			t.Fatalf("temporary file left: %s", e.Name())
		}
	}
}

// DiffEntries names exactly the entries a mutation changed, and where they came from.
func TestDiffEntriesNamesOnlyChangedEntries(t *testing.T) {
	cfg, _ := loadMergedForTest(t, "projects:\n  fp:\n    host_path: /srv/fp\n", []Entry{{Path: "projects.sp", ValueYAML: "host_path: /srv/sp\n"}})
	next := cfg.Clone()
	p := next.Projects["sp"]
	p.MaxConcurrentJobs = 2
	next.Projects["sp"] = p
	next.Projects["np"] = ProjectConfig{HostPath: "/srv/np"}
	delete(next.Projects, "fp")
	got := DiffEntries(cfg, next)
	byPath := map[string]EntryChange{}
	for _, ch := range got {
		byPath[ch.Path] = ch
	}
	if len(byPath) != 3 {
		t.Fatalf("changes=%v", got)
	}
	if ch := byPath["projects.sp"]; ch.Source != EntrySourceDB || !ch.ToDB() || !strings.Contains(ch.After, "max_concurrent_jobs: 2") {
		t.Errorf("sp: %+v", ch)
	}
	if ch := byPath["projects.np"]; ch.Source != "" || !ch.ToDB() || ch.Before != "" {
		t.Errorf("np: %+v", ch)
	}
	if ch := byPath["projects.fp"]; ch.Source != EntrySourceFile || ch.ToDB() || ch.After != "" {
		t.Errorf("fp: %+v", ch)
	}
	if len(DiffEntries(cfg, cfg.Clone())) != 0 {
		t.Error("an untouched clone has no changes")
	}
}

// Saving a store-merged configuration renders only what the file owns.
func TestFileProjectionKeepsStoredEntriesOutOfTheFile(t *testing.T) {
	cfg, path := loadMergedForTest(t, "# keep me\nprojects:\n  fp:\n    host_path: /srv/fp\n", []Entry{
		{Path: "projects.sp", ValueYAML: "host_path: /srv/sp\n"},
		{Path: "server.language", ValueYAML: "zh"},
		{Path: "leader", ValueYAML: "wake_delay_sec: 5\n"},
	})
	writes, err := PrepareSave(path, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if len(writes) != 0 {
		t.Fatalf("saving an unchanged merged configuration must not touch the file: %v", writes)
	}
	next := cfg.Clone()
	next.Projects["np"] = ProjectConfig{HostPath: "/srv/np"}
	p := next.Projects["fp"]
	p.MaxConcurrentJobs = 2
	next.Projects["fp"] = p
	writes, err = PrepareSave(path, next)
	if err != nil {
		t.Fatal(err)
	}
	if len(writes) != 1 {
		t.Fatalf("writes=%v", writes)
	}
	out := string(writes[0].Data)
	for _, bad := range []string{"/srv/sp", "/srv/np", "language", "leader"} {
		if strings.Contains(out, bad) {
			t.Errorf("%q must not be in the file:\n%s", bad, out)
		}
	}
	if !strings.Contains(out, "# keep me") || !strings.Contains(out, "max_concurrent_jobs: 2") {
		t.Errorf("file edit lost:\n%s", out)
	}
}

// loadMergedForTest loads a marked file (body is added under the marker) merged with entries.
func loadMergedForTest(t *testing.T, body string, entries []Entry) (*Config, string) {
	t.Helper()
	dir := t.TempDir()
	text := "config_store:\n  id: 4f0a1f4e-1b73-4c3e-8b8e-2f6f4f5d9a10\nstorage:\n  root: " + filepath.ToSlash(dir) + "\nserver:\n  token: tok\n" + body
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return mustLoadMerged(t, path, entries), path
}
