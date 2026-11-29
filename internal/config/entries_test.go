package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	yaml "github.com/goccy/go-yaml"
)

const entriesBootFile = "server:\n  token: tok\n"

func writeEntriesFile(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func mustLoadMerged(t *testing.T, file string, entries []Entry) *Config {
	t.Helper()
	cfg, _, err := LoadMerged(file, entries)
	if err != nil {
		t.Fatalf("LoadMerged: %v", err)
	}
	return cfg
}

// DB entries are authored (they are what the operator stored); defaults stay out.
func TestLoadMerged_DBEntriesAreAuthoredDefaultsAreNot(t *testing.T) {
	p := writeEntriesFile(t, entriesBootFile)
	cfg := mustLoadMerged(t, p, []Entry{
		{Path: "projects.p1", ValueYAML: "host_path: /srv/p1\n"},
		{Path: "server.language", ValueYAML: "zh"},
		{Path: "agents.exe", ValueYAML: "type: exec\n"},
	})
	if cfg.Projects["p1"].HostPath != "/srv/p1" || cfg.Agents["exe"].Type != "exec" {
		t.Fatalf("entries not applied: %+v %+v", cfg.Projects, cfg.Agents)
	}
	a := cfg.authored
	if a.Projects["p1"].HostPath != "/srv/p1" || a.Agents["exe"].Type != "exec" {
		t.Errorf("authored lacks the stored entries: %+v %+v", a.Projects, a.Agents)
	}
	if a.Server.Addr != "" || a.Server.WebEnabled != nil || a.Log.MaxSizeMB != 0 {
		t.Errorf("authored leaked defaults: %+v", a.Server)
	}
	if cfg.Server.Addr != DefaultAddr {
		t.Errorf("effective config lost its defaults")
	}
	for path, want := range map[string]EntrySource{"projects.p1": EntrySourceDB, "server.language": EntrySourceDB} {
		if got := cfg.EntrySource(path); got != want {
			t.Errorf("EntrySource(%q) = %q, want %q", path, got, want)
		}
	}
}

// The file wins; the stored value is marked shadowed and not applied.
func TestApplyEntries_FileWinsAndShadows(t *testing.T) {
	p := writeEntriesFile(t, entriesBootFile+"projects:\n  p1:\n    host_path: /from/file\nserver:\n  token: tok\n")
	_ = p
	p = writeEntriesFile(t, "server:\n  token: tok\nprojects:\n  p1:\n    host_path: /from/file\n")
	cfg := mustLoadMerged(t, p, []Entry{
		{Path: "projects.p1", ValueYAML: "host_path: /from/db\n"},
		{Path: "projects.p2", ValueYAML: "host_path: /only/db\n"},
	})
	if got := cfg.Projects["p1"].HostPath; got != "/from/file" {
		t.Fatalf("file must win, got %q", got)
	}
	if got := cfg.EntrySource("projects.p1"); got != EntrySourceShadowed {
		t.Errorf("projects.p1 source = %q, want shadowed", got)
	}
	if got := cfg.EntrySource("projects.p2"); got != EntrySourceDB {
		t.Errorf("projects.p2 source = %q, want db", got)
	}
	// A file-only entry is "file".
	plain := mustLoadMerged(t, p, nil)
	if got := plain.EntrySource("projects.p1"); got != EntrySourceFile {
		t.Errorf("file entry source = %q, want file", got)
	}
}

// With the entry in the database, a file-only field still comes from the file, and a
// stored value for it is ignored with a warning.
func TestApplyEntries_FileOnlyFieldComesFromFile(t *testing.T) {
	p := writeEntriesFile(t, "server:\n  token: tok\n  metrics:\n    token: file-metrics-token\n")
	cfg := mustLoadMerged(t, p, []Entry{
		{Path: "server.metrics", ValueYAML: "enabled: true\ntoken: db-metrics-token\n"},
	})
	if got := cfg.Server.Metrics.Token; got != "file-metrics-token" {
		t.Fatalf("metrics.token = %q, want the file's", got)
	}
	if cfg.Server.Metrics.Enabled == nil || !*cfg.Server.Metrics.Enabled {
		t.Errorf("the stored enabled flag was not applied")
	}
	if got := cfg.EntrySource("server.metrics"); got != EntrySourceDB {
		t.Errorf("a stub holding only file-only fields must not count as the file declaring the entry; source = %q", got)
	}
	if !warnContains(cfg, "server.metrics", "token") {
		t.Errorf("no warning about the ignored stored token: %v", cfg.LoadWarnings())
	}
	// No such field in the file: the entry's value is empty.
	p2 := writeEntriesFile(t, entriesBootFile)
	cfg2 := mustLoadMerged(t, p2, []Entry{{Path: "server.metrics", ValueYAML: "token: db-only\n"}})
	if cfg2.Server.Metrics.Token != "" {
		t.Errorf("metrics.token = %q, want empty", cfg2.Server.Metrics.Token)
	}
	// Map entry: projects.*.secrets.
	p3 := writeEntriesFile(t, "server:\n  token: tok\nsecrets:\n  file-secret: {env: A}\n  db-secret: {env: B}\nprojects:\n  p1:\n    secrets: [file-secret]\n")
	cfg3 := mustLoadMerged(t, p3, []Entry{{Path: "projects.p1", ValueYAML: "host_path: /x\nsecrets: [db-secret]\n"}})
	pr := cfg3.Projects["p1"]
	if pr.HostPath != "/x" || len(pr.Secrets) != 1 || pr.Secrets[0] != "file-secret" {
		t.Errorf("project = %+v, want db host_path and the file's secrets", pr)
	}
}

func warnContains(cfg *Config, parts ...string) bool {
	for _, w := range cfg.LoadWarnings() {
		ok := true
		for _, p := range parts {
			ok = ok && strings.Contains(w, p)
		}
		if ok {
			return true
		}
	}
	return false
}

// Every file-only row of the placement table must be a direct child of an entry, or the
// merge could not honour it.
func TestFileOnlyRowsBelongToAnEntry(t *testing.T) {
	for p, fp := range fieldPlacements {
		if fp.Exception != ExceptionFileOnly {
			continue
		}
		cut := strings.LastIndex(p, ".")
		parent := p[:cut]
		var ref entryRef
		var err error
		if strings.HasSuffix(parent, ".*") {
			parent = strings.TrimSuffix(parent, ".*")
			// a concrete key stands for the wildcard
			ref, err = parseEntryPath(parent + ".k")
		} else {
			ref, err = parseEntryPath(parent)
		}
		if err != nil {
			t.Errorf("file-only row %q is not the direct child of an entry: %v", p, err)
			continue
		}
		if got := fileOnlyChildren(ref); !contains(got, p[cut+1:]) {
			t.Errorf("fileOnlyChildren(%s) = %v, missing %q", ref.path, got, p[cut+1:])
		}
	}
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// The granularity table and field_placement.go agree: every database-owned row of depth <= 2
// is an entry or a map parent, and every table entry is database-owned.
func TestEntryGranularityCoversPlacement(t *testing.T) {
	covered := map[string]bool{}
	for _, p := range entryWholePaths {
		covered[p] = true
		ref, err := parseEntryPath(p)
		if err != nil || !entryOwnedByDB(ref) {
			t.Errorf("whole entry %q is not database-owned in the placement table", p)
		}
		if _, ok := entryNavigate(reflectConfig(), ref.segs); !ok {
			t.Errorf("whole entry %q does not resolve to a Config field", p)
		}
	}
	for _, p := range entryMapParents {
		covered[p] = true
		ref, err := parseEntryPath(p + ".k")
		if err != nil || !entryOwnedByDB(ref) {
			t.Errorf("map parent %q is not database-owned", p)
		}
		v, ok := entryNavigate(reflectConfig(), ref.segs)
		if !ok || v.Kind().String() != "map" {
			t.Errorf("map parent %q does not resolve to a map field", p)
		}
	}
	for _, p := range FieldPlacementPaths() {
		if strings.Contains(p, "*") || strings.Count(p, ".") > 1 {
			continue
		}
		if cut := strings.LastIndex(p, "."); cut > 0 && covered[p[:cut]] {
			continue // a field inside an entry
		}
		fp, _, _ := FieldPlacementFor(p)
		switch fp.Owner {
		case OwnerDBHot, OwnerDBRestart, OwnerDBExec:
			if !covered[p] {
				t.Errorf("database-owned row %q is neither an entry nor a map parent", p)
			}
		}
	}
	// an entry never names a file-owned or users-table path
	for _, bad := range []string{"server.addr", "server.callers", "storage", "log", "tools", "secrets.x", "bogus"} {
		if err := (&Config{}).applyEntry(Entry{Path: bad, ValueYAML: "x: 1"}); err == nil {
			t.Errorf("entry %q must be refused", bad)
		}
	}
}

// A bad stored entry fails the load and names its path.
func TestApplyEntries_BadEntryNamesItsPath(t *testing.T) {
	p := writeEntriesFile(t, entriesBootFile)
	_, _, err := LoadMerged(p, []Entry{
		{Path: "agents.ok", ValueYAML: "type: exec\n"},
		{Path: "projects.broken", ValueYAML: "host_path: [not, a, string]\n"},
		{Path: "agents.typo", ValueYAML: "comand: x\n"},
		{Path: "server.addr", ValueYAML: "1.2.3.4:5"},
	})
	if err == nil {
		t.Fatal("expected an error")
	}
	for _, want := range []string{`"projects.broken"`, `"agents.typo"`, `"server.addr"`} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not name %s: %v", want, err)
		}
	}
	if strings.Contains(err.Error(), `"agents.ok"`) {
		t.Errorf("a valid entry was blamed: %v", err)
	}
	// A removed key in an entry is refused like in a file.
	_, _, err = LoadMerged(p, []Entry{{Path: "projects.x", ValueYAML: "host_path: /x\ninteractive_allowed_agents: [a]\n"}})
	if err == nil || !strings.Contains(err.Error(), "interactive_allowed_agents") {
		t.Errorf("removed key not rejected: %v", err)
	}
}

// refs off/on: a file with the store marker read WITHOUT entries is partial and must load;
// the merged load validates the references.
func TestValidateRefsSwitch(t *testing.T) {
	marked := "config_store:\n  id: 4f0a1f4e-1b73-4c3e-8b8e-2f6f4f5d9a10\nserver:\n  token: tok\nagents:\n  a:\n    type: exec\n    fallback_agents: [in-db]\nleader:\n  enabled: true\n  agent: in-db\n"
	p := writeEntriesFile(t, marked)
	if _, _, err := Load(p); err != nil {
		t.Fatalf("a marked file read without entries must load (refs off): %v", err)
	}
	if _, _, err := LoadMerged(p, []Entry{}); err == nil {
		t.Fatal("merged load with refs on must reject the dangling references")
	}
	cfg := mustLoadMerged(t, p, []Entry{{Path: "agents.in-db", ValueYAML: "type: cli-agent\ncommand: x\nargs: [\"{{prompt}}\"]\n"}})
	if _, ok := cfg.Agents["in-db"]; !ok {
		t.Fatal("stored agent missing")
	}
	// Without the marker the same file is the plain file mode: references are checked.
	plain := writeEntriesFile(t, strings.Replace(marked, "config_store:\n  id: 4f0a1f4e-1b73-4c3e-8b8e-2f6f4f5d9a10\n", "", 1))
	if _, _, err := Load(plain); err == nil {
		t.Fatal("file mode must keep checking references")
	}
	// The structural checks stay on without refs.
	bad := writeEntriesFile(t, "config_store:\n  id: x\nserver:\n  token: tok\nagents:\n  a:\n    type: exec\n    max_concurrent: -1\n")
	if _, _, err := Load(bad); err == nil {
		t.Fatal("a structural error must still fail with refs off")
	}
}

// An agent in the database may extend one declared in the file, and the other way round.
func TestLoadMerged_ExtendsAcrossFileAndDB(t *testing.T) {
	p := writeEntriesFile(t, `config_store:
  id: 4f0a1f4e-1b73-4c3e-8b8e-2f6f4f5d9a10
server:
  token: tok
agents:
  base:
    type: cli-agent
    command: base-cli
    args: [run, "{{prompt}}"]
  fromfile:
    extends: fromdb
    command: file-cli
`)
	cfg := mustLoadMerged(t, p, []Entry{
		{Path: "agents.fromdb", ValueYAML: "extends: base\ncommand: db-cli\n"},
	})
	if got := cfg.Agents["fromdb"]; got.Command != "db-cli" || got.Type != "cli-agent" || len(got.Args) != 2 {
		t.Errorf("fromdb = %+v", got)
	}
	if got := cfg.Agents["fromfile"]; got.Command != "file-cli" || got.Type != "cli-agent" {
		t.Errorf("fromfile = %+v", got)
	}
	// Read without entries: the missing base does not fail (deferred to the merge).
	if _, _, err := Load(p); err != nil {
		t.Errorf("marked file without entries: %v", err)
	}
	// With the entries present but the base still missing: the merged load fails.
	if _, _, err := LoadMerged(p, []Entry{{Path: "agents.other", ValueYAML: "type: exec\n"}}); err == nil {
		t.Error("a missing extends base must fail the merged load")
	}
}

// Clone copies the source map: mutating the clone leaves the original alone (and -race
// sees no shared writes).
func TestCloneCopiesEntrySources(t *testing.T) {
	p := writeEntriesFile(t, entriesBootFile)
	cfg := mustLoadMerged(t, p, []Entry{{Path: "projects.p1", ValueYAML: "host_path: /x\n"}})
	clone := cfg.Clone()
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		clone.entrySources["projects.zz"] = EntrySourceDB
		_ = clone.ApplyEntriesForTest()
	}()
	go func() {
		defer wg.Done()
		for range 100 {
			_ = cfg.EntrySource("projects.p1")
			_ = cfg.EntrySources()
		}
	}()
	wg.Wait()
	if cfg.EntrySource("projects.zz") != "" {
		t.Error("the clone shares its source map with the original")
	}
	if cfg.authored == nil || cfg.authored.EntrySource("projects.p1") != EntrySourceDB {
		t.Error("authored snapshot must carry the sources")
	}
}

// ApplyEntriesForTest exercises a clone-side write.
func (c *Config) ApplyEntriesForTest() error {
	return ApplyEntries(c, []Entry{{Path: "projects.p9", ValueYAML: "host_path: /y\n"}})
}

// split → apply rebuilds the same database-owned configuration.
func TestSplitForStore_RoundTrip(t *testing.T) {
	full := `server:
  token: tok
  addr: 127.0.0.1:9999
  language: zh
  audit_retention_days: 30
  notification:
    max_text_runes: 500
  metrics:
    enabled: true
    token: file-metrics
  runner_probe:
    interval_seconds: 45
  hold:
    default_timeout_sec: 60
log:
  max_size_mb: 7
secrets:
  file-only: {env: A}
agents:
  base:
    type: cli-agent
    command: base-cli
    args: [run, "{{prompt}}"]
  derived:
    extends: base
    command: derived-cli
projects:
  p1:
    host_path: /srv/p1
    secrets: [file-only]
    allowed_agents: [base]
runners:
  w:
    type: worker
    worker_id: w1
roles:
  r1:
    agent: base
wakeup:
  ttl_sec: 3600
pricing:
  gpt-4.1:
    input: 1
`
	cfg := mustLoadMerged(t, writeEntriesFile(t, full), nil)
	entries := SplitForStore(cfg)
	if len(entries) == 0 {
		t.Fatal("nothing split out")
	}
	paths := map[string]string{}
	for _, e := range entries {
		paths[e.Path] = e.ValueYAML
	}
	for _, want := range []string{"agents.base", "agents.derived", "projects.p1", "runners.w", "roles.r1", "wakeup", "server.language", "server.notification", "server.metrics", "pricing.gpt-4.1"} {
		if _, ok := paths[want]; !ok {
			t.Errorf("entry %q missing from %v", want, keys(paths))
		}
	}
	for _, never := range []string{"server.addr", "server.token", "log", "include"} {
		if _, ok := paths[never]; ok {
			t.Errorf("file-owned %q must not be split out", never)
		}
	}
	for _, e := range entries {
		if strings.Contains(e.ValueYAML, "file-only") || strings.Contains(e.ValueYAML, "file-metrics") || strings.Contains(e.ValueYAML, "interval_seconds") {
			t.Errorf("entry %q carries a file-only field: %s", e.Path, e.ValueYAML)
		}
	}
	// Rebuild from the boot part of the file (file-owned + file-only fields) plus the entries.
	boot := `server:
  token: tok
  addr: 127.0.0.1:9999
  metrics:
    token: file-metrics
  runner_probe:
    interval_seconds: 45
log:
  max_size_mb: 7
secrets:
  file-only: {env: A}
projects:
  p1:
    secrets: [file-only]
`
	merged := mustLoadMerged(t, writeEntriesFile(t, boot), entries)
	a, err := yaml.Marshal(CanonicalConfig(cfg))
	if err != nil {
		t.Fatal(err)
	}
	b, err := yaml.Marshal(CanonicalConfig(merged))
	if err != nil {
		t.Fatal(err)
	}
	if string(a) != string(b) {
		t.Fatalf("round trip differs:\n--- file ---\n%s\n--- split+apply ---\n%s", a, b)
	}
	// and the effective values agree
	if merged.Server.Metrics.Token != "file-metrics" || merged.Projects["p1"].Secrets[0] != "file-only" {
		t.Errorf("file-only fields lost: %+v", merged.Projects["p1"])
	}
	if merged.Agents["derived"].Type != "cli-agent" {
		t.Errorf("derived agent not re-expanded: %+v", merged.Agents["derived"])
	}
}

func keys(m map[string]string) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

// Example configs shipped with the repository survive split → apply.
func TestSplitForStore_ExampleConfigs(t *testing.T) {
	files, _ := filepath.Glob(filepath.Join("..", "..", "config", "*.example.yaml"))
	if len(files) == 0 {
		t.Skip("no example configs")
	}
	for _, f := range files {
		cfg, _, err := Load(f)
		if err != nil {
			continue // an example that needs extra files / env is not this test's concern
		}
		entries := SplitForStore(cfg)
		// An empty file as the base: only the entries give the database-owned part.
		merged, _, err := LoadMerged(writeEntriesFile(t, "server:\n  token: tok\n"), entries)
		if err != nil {
			t.Errorf("%s: apply(split) failed: %v", filepath.Base(f), err)
			continue
		}
		again := SplitForStore(merged)
		if len(again) != len(entries) {
			t.Errorf("%s: split is not stable: %d vs %d entries", filepath.Base(f), len(entries), len(again))
			continue
		}
		for i := range entries {
			if entries[i] != again[i] {
				t.Errorf("%s: entry %s changed over a round trip:\n%s\n---\n%s", filepath.Base(f), entries[i].Path, entries[i].ValueYAML, again[i].ValueYAML)
			}
		}
	}
}

func reflectConfig() reflect.Value { return reflect.ValueOf(&Config{}).Elem() }
