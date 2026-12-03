package config

import (
	"path/filepath"
	"strings"
	"testing"

	yaml "github.com/goccy/go-yaml"
)

// gofer-wxz1 — `leader.wake_on: all|exceptions`: the value that decides WHICH member
// endings wake a plan's leader. `all` (absent = all) is the historical behaviour;
// `exceptions` wakes only on an anomaly or on the plan's last item.

const wakeOnBaseConfig = `projects:
  demo:
    host_path: /tmp/demo
agents:
  lead:
    type: cli-agent
    command: lead
    args: ["{{prompt}}"]
`

// TestLeaderWakeOnAcceptedValues: absent reads as `all` (the documented default), both
// spellings load and resolve through the accessors.
func TestLeaderWakeOnAcceptedValues(t *testing.T) {
	p := filepath.Join(t.TempDir(), "cfg.yaml")
	write(t, p, wakeOnBaseConfig+"leader:\n  wake_on: exceptions\n")
	cfg, _, err := Load(p)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	l := cfg.LeaderConfig()
	if l == nil || l.WakeOn != LeaderWakeOnExceptions {
		t.Fatalf("leader = %+v, want wake_on=exceptions", l)
	}
	if got := l.WakeOnMode(); got != LeaderWakeOnExceptions {
		t.Fatalf("WakeOnMode() = %q, want %q", got, LeaderWakeOnExceptions)
	}
	if !l.WakeOnExceptions() {
		t.Fatal("WakeOnExceptions() = false, want true")
	}

	for name, tc := range map[string]struct {
		body string
		want string
	}{
		"absent reads as all": {"", LeaderWakeOnAll},
		"explicit all":        {"leader:\n  wake_on: all\n", LeaderWakeOnAll},
		"explicit exceptions": {"leader:\n  wake_on: exceptions\n", LeaderWakeOnExceptions},
	} {
		file := filepath.Join(t.TempDir(), "cfg.yaml")
		write(t, file, wakeOnBaseConfig+tc.body)
		cfg, _, err := Load(file)
		if err != nil {
			t.Fatalf("%s: Load: %v", name, err)
		}
		if got := cfg.LeaderConfig().WakeOnMode(); got != tc.want {
			t.Errorf("%s: WakeOnMode() = %q, want %q", name, got, tc.want)
		}
		if got := cfg.LeaderConfig().WakeOnExceptions(); got != (tc.want == LeaderWakeOnExceptions) {
			t.Errorf("%s: WakeOnExceptions() = %t", name, got)
		}
	}
}

// TestLeaderWakeOnRejectsUnknownValue: a typo must be refused at load time, not silently
// read as the default `all` (which would hide the operator's intent for weeks).
func TestLeaderWakeOnRejectsUnknownValue(t *testing.T) {
	p := filepath.Join(t.TempDir(), "cfg.yaml")
	write(t, p, wakeOnBaseConfig+"leader:\n  wake_on: exeptions\n")
	_, _, err := Load(p)
	if err == nil || !strings.Contains(err.Error(), "leader.wake_on") {
		t.Fatalf("err = %v, want it to name leader.wake_on", err)
	}
	if !strings.Contains(err.Error(), LeaderWakeOnAll) || !strings.Contains(err.Error(), LeaderWakeOnExceptions) {
		t.Fatalf("err = %v, want it to list the accepted values", err)
	}
}

// TestLeaderWakeOnYAMLRoundTrip: the value survives rendering a configuration back to
// yaml and reading it again (the file the console writes, a backup, an include).
func TestLeaderWakeOnYAMLRoundTrip(t *testing.T) {
	p := filepath.Join(t.TempDir(), "cfg.yaml")
	write(t, p, wakeOnBaseConfig+"leader:\n  wake_on: exceptions\n")
	cfg, _, err := Load(p)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	text, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	if !strings.Contains(string(text), "wake_on: exceptions") {
		t.Fatalf("rendered yaml lost wake_on:\n%s", text)
	}
	var back Config
	if err := yaml.Unmarshal(text, &back); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if got := back.LeaderConfig().WakeOnMode(); got != LeaderWakeOnExceptions {
		t.Fatalf("round trip WakeOnMode() = %q, want %q", got, LeaderWakeOnExceptions)
	}
}

// TestLeaderWakeOnStoreEntryRoundTrip: in store mode the leader block is ONE entry
// (config-into-db), so wake_on rides inside its yaml — read from the stored entry and
// written back as a change of that entry.
func TestLeaderWakeOnStoreEntryRoundTrip(t *testing.T) {
	cfg, _ := loadMergedForTest(t, "", []Entry{
		{Path: "leader", ValueYAML: "agent: lead\nwake_on: exceptions\n"},
	})
	if got := cfg.LeaderConfig().WakeOnMode(); got != LeaderWakeOnExceptions {
		t.Fatalf("stored entry WakeOnMode() = %q, want %q", got, LeaderWakeOnExceptions)
	}

	next := cfg.Clone()
	next.Leader.WakeOn = LeaderWakeOnAll
	var found bool
	for _, ch := range DiffEntries(cfg, next) {
		if ch.Path != "leader" {
			continue
		}
		found = true
		if ch.Source != EntrySourceDB || !ch.ToDB() {
			t.Errorf("leader change = %+v, want a stored-entry update", ch)
		}
		if !strings.Contains(ch.After, "wake_on: all") {
			t.Errorf("leader change after = %q, want it to carry wake_on: all", ch.After)
		}
	}
	if !found {
		t.Fatal("changing leader.wake_on produced no entry change for the leader entry")
	}
}
