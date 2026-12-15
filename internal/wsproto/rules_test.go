package wsproto

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestDispatchRulesFieldsWire (gofer-n6qr): the executor-local rule fields are additive
// and omitted when unset (an old worker sees a byte-identical frame); when set they ride
// the expected snake_case keys, and the protocol floor reports them as understood only
// from RulesProjectMinProtocolVersion.
func TestDispatchRulesFieldsWire(t *testing.T) {
	off, err := json.Marshal(Dispatch{JobID: "j1"})
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"rules_project_pending", "rules_max_bytes", `"rules"`} {
		if strings.Contains(string(off), key) {
			t.Fatalf("unset dispatch grew %s: %s", key, off)
		}
	}
	on, err := json.Marshal(Dispatch{
		JobID: "j1", RulesProjectPending: true, RulesMaxBytes: 8192,
		Rules: []RuleRef{{Name: "house-rules", SHA256: "abc", Bytes: 12}},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"rules_project_pending":true`, `"rules_max_bytes":8192`, `"rules":[{"name":"house-rules","sha256":"abc","bytes":12}]`} {
		if !strings.Contains(string(on), want) {
			t.Fatalf("dispatch missing %s: %s", want, on)
		}
	}
}

// TestOutcomeRulesWire: outcome.rules is additive (absent when empty) and carries the
// injected refs in order when the worker reports them.
func TestOutcomeRulesWire(t *testing.T) {
	off, _ := json.Marshal(Outcome{JobID: "j1"})
	if strings.Contains(string(off), `"rules"`) {
		t.Fatalf("empty outcome grew rules: %s", off)
	}
	on, _ := json.Marshal(Outcome{JobID: "j1", Rules: []RuleRef{{Name: "project:p", SHA256: "sha"}}})
	if !strings.Contains(string(on), `"rules":[{"name":"project:p","sha256":"sha"}]`) {
		t.Fatalf("outcome rules missing: %s", on)
	}
}

func TestSupportsRulesProject(t *testing.T) {
	if SupportsRulesProject(RulesProjectMinProtocolVersion - 1) {
		t.Fatal("protocol below the floor must not report SupportsRulesProject")
	}
	if !SupportsRulesProject(RulesProjectMinProtocolVersion) {
		t.Fatal("protocol at the floor must report SupportsRulesProject")
	}
	if CurrentProtocolVersion < RulesProjectMinProtocolVersion {
		t.Fatalf("CurrentProtocolVersion %d < RulesProjectMinProtocolVersion %d", CurrentProtocolVersion, RulesProjectMinProtocolVersion)
	}
}
