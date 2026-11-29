package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// T1 (config-into-db P2/P3) safety net: these tests pin what config.Load OBSERVABLY
// does today — the decode → extends → defaults (authored snapshot) → validate order —
// so the later move to a LoadMerged that splits those steps keeps the same results.
// They assert returned values, never the call order of private functions.

func writeLoadOrderFile(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// authored holds what the operator wrote: defaults filled by ApplyDefaults are in the
// effective config but not in the authored snapshot.
func TestLoadOrder_AuthoredExcludesDefaults(t *testing.T) {
	p := writeLoadOrderFile(t, "server:\n  token: tok\n")
	cfg, path, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if path != p {
		t.Fatalf("path = %q, want %q", path, p)
	}
	// Effective config carries the defaults.
	if cfg.Server.Addr != DefaultAddr {
		t.Errorf("effective addr = %q, want default %q", cfg.Server.Addr, DefaultAddr)
	}
	if cfg.Server.WebEnabled == nil || !*cfg.Server.WebEnabled {
		t.Errorf("effective web_enabled = %v, want true", cfg.Server.WebEnabled)
	}
	if cfg.Log.MaxSizeMB != 50 || cfg.Log.MaxAgeDays != 14 || cfg.Log.MaxBackups != 10 {
		t.Errorf("effective log defaults = %+v", cfg.Log)
	}
	if cfg.Projects == nil || cfg.Agents == nil || cfg.Runners == nil || cfg.Roles == nil {
		t.Error("effective maps must be non-nil after ApplyDefaults")
	}
	// The authored snapshot has none of them.
	a := cfg.authored
	if a == nil {
		t.Fatal("authored snapshot missing")
	}
	if a.Server.Token != "tok" {
		t.Errorf("authored token = %q, want the written value", a.Server.Token)
	}
	if a.Server.Addr != "" || a.Server.WebEnabled != nil {
		t.Errorf("authored server leaked defaults: addr=%q web_enabled=%v", a.Server.Addr, a.Server.WebEnabled)
	}
	if a.Log.MaxSizeMB != 0 || a.Log.MaxAgeDays != 0 || a.Log.MaxBackups != 0 {
		t.Errorf("authored log leaked defaults: %+v", a.Log)
	}
	if a.Projects != nil || a.Agents != nil || a.Runners != nil || a.Roles != nil {
		t.Errorf("authored maps must stay nil: projects=%v agents=%v runners=%v roles=%v", a.Projects, a.Agents, a.Runners, a.Roles)
	}
}

// A value the operator wrote that equals the default IS authored (it is not erased).
func TestLoadOrder_ExplicitDefaultValueIsAuthored(t *testing.T) {
	p := writeLoadOrderFile(t, "server:\n  addr: "+DefaultAddr+"\n  web_enabled: true\nlog:\n  max_size_mb: 50\n")
	cfg, _, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	a := cfg.authored
	if a.Server.Addr != DefaultAddr {
		t.Errorf("authored addr = %q, want %q", a.Server.Addr, DefaultAddr)
	}
	if a.Server.WebEnabled == nil || !*a.Server.WebEnabled {
		t.Errorf("authored web_enabled = %v, want true", a.Server.WebEnabled)
	}
	if a.Log.MaxSizeMB != 50 {
		t.Errorf("authored max_size_mb = %d, want 50", a.Log.MaxSizeMB)
	}
}

// The snapshot is taken on the FIRST ApplyDefaults only; later calls do not refresh it.
func TestLoadOrder_AuthoredIsNotRefreshedByLaterDefaults(t *testing.T) {
	p := writeLoadOrderFile(t, "server:\n  token: tok\n")
	cfg, _, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	first := cfg.authored
	cfg.Server.Token = "changed-after-load"
	ApplyDefaults(cfg)
	if cfg.authored != first {
		t.Error("ApplyDefaults replaced an existing authored snapshot")
	}
	if cfg.authored.Server.Token != "tok" {
		t.Errorf("authored token = %q, want the loaded value", cfg.authored.Server.Token)
	}
}

// extends is merged BEFORE the authored snapshot is taken: the snapshot holds the merged
// agent (the derived values), not the bare `extends` stub.
func TestLoadOrder_AuthoredHoldsExtendsMergedValues(t *testing.T) {
	p := writeLoadOrderFile(t, `server:
  token: tok
agents:
  base:
    type: cli-agent
    command: base-cli
    args: [run, "{{prompt}}"]
  derived:
    extends: base
    command: derived-cli
`)
	cfg, _, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	for name, got := range map[string]AgentConfig{"effective": cfg.Agents["derived"], "authored": cfg.authored.Agents["derived"]} {
		if got.Command != "derived-cli" {
			t.Errorf("%s derived.command = %q, want the override", name, got.Command)
		}
		if got.Type != "cli-agent" {
			t.Errorf("%s derived.type = %q, want inherited cli-agent", name, got.Type)
		}
		if len(got.Args) != 2 || got.Args[1] != "{{prompt}}" {
			t.Errorf("%s derived.args = %v, want inherited from base", name, got.Args)
		}
	}
	if cfg.authored.Agents["derived"].Extends != cfg.Agents["derived"].Extends {
		t.Errorf("authored and effective extends differ: %q vs %q", cfg.authored.Agents["derived"].Extends, cfg.Agents["derived"].Extends)
	}
}

// validate runs after extends: a rule violation that exists only in the MERGED agent is
// rejected, and the error names the file.
func TestLoadOrder_ValidateSeesExtendsMergedAgent(t *testing.T) {
	p := writeLoadOrderFile(t, `server:
  token: tok
agents:
  base:
    type: cli-agent
    command: base-cli
    args: [run, "{{prompt}}"]
  derived:
    extends: base
    interactive: true
`)
	_, path, err := Load(p)
	if err == nil {
		t.Fatal("Load accepted an interactive agent whose inherited args contain {{prompt}}")
	}
	if !strings.Contains(err.Error(), "invalid config "+p) || !strings.Contains(err.Error(), `agent "derived"`) {
		t.Errorf("error = %v", err)
	}
	if path != p {
		t.Errorf("path on error = %q, want %q", path, p)
	}
}

func TestLoadOrder_ValidateRejectsTypicalMistakes(t *testing.T) {
	cases := []struct {
		name, body, want string
	}{
		{"interactive args with prompt", "agents:\n  a:\n    type: cli-agent\n    command: x\n    interactive_args: [\"{{prompt}}\"]\n", "interactive_args must not contain {{prompt}}"},
		{"reserved runner name", "runners:\n  server:\n    type: worker\n", "server"},
		{"caller id equals worker id", "server:\n  callers:\n    - id: dup\n      token: t1\n  workers:\n    dup:\n      token: t2\n", "also a server.workers id"},
		{"workers share a token", "server:\n  workers:\n    w1:\n      token: same\n    w2:\n      token: same\n", "resolve to the same token"},
		{"unknown extends base", "agents:\n  a:\n    extends: nope-not-there\n", "nope-not-there"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := writeLoadOrderFile(t, tc.body)
			_, _, err := Load(p)
			if err == nil {
				t.Fatal("Load accepted the config")
			}
			if !strings.Contains(err.Error(), "invalid config") || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %v, want invalid config ... %q", err, tc.want)
			}
		})
	}
}

// A decode failure is reported with the path and never reaches the defaults step.
func TestLoadOrder_DecodeErrorReturnsPathAndNoConfig(t *testing.T) {
	p := writeLoadOrderFile(t, "server: [this is not a mapping\n")
	cfg, path, err := Load(p)
	if err == nil {
		t.Fatal("Load accepted malformed yaml")
	}
	if cfg != nil {
		t.Errorf("cfg = %+v on a decode error, want nil", cfg)
	}
	if path != p {
		t.Errorf("path = %q, want %q", path, p)
	}
}

// An explicit path that does not exist yet yields a defaulted empty config (the file a
// later `project add` creates), with the path kept.
func TestLoadOrder_MissingExplicitFileIsDefaultedEmpty(t *testing.T) {
	p := filepath.Join(t.TempDir(), "absent.yaml")
	cfg, path, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if path != p {
		t.Errorf("path = %q, want %q", path, p)
	}
	if cfg.Server.Addr != DefaultAddr || cfg.Log.MaxSizeMB != 50 {
		t.Errorf("defaults not applied: addr=%q log=%+v", cfg.Server.Addr, cfg.Log)
	}
	if cfg.authored == nil || cfg.authored.Server.Addr != "" {
		t.Errorf("authored must be the empty pre-default snapshot, got %+v", cfg.authored)
	}
}

// With include, every fragment's sections are authored just like a single file's.
func TestLoadOrder_IncludeSectionsAreAuthored(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"config.yaml":            splitMain,
		"config.d/agents.yaml":   splitAgents,
		"config.d/projects.yaml": splitProjects,
	})
	cfg, _, err := Load(filepath.Join(dir, "config.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := cfg.authored.Agents["myagent"]; !ok {
		t.Error("included agent is missing from authored")
	}
	if _, ok := cfg.authored.Projects["p"]; !ok {
		t.Error("included project is missing from authored")
	}
	if cfg.authored.Server.Addr != "" {
		t.Errorf("authored addr = %q, want empty (default not authored)", cfg.authored.Server.Addr)
	}
}
