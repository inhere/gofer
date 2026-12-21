package hookrelay

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inhere/gofer/internal/i18n"
)

func TestAgyInstallMergeRemoveAndPrimeAt(t *testing.T) {
	home := t.TempDir()
	proj := t.TempDir()

	globalPath, err := GlobalConfigFileFor(AgentAgy, home)
	if err != nil || !strings.HasSuffix(filepath.ToSlash(globalPath), "/.gemini/config/hooks.json") {
		t.Fatalf("GlobalConfigFileFor(agy) = %q, err=%v", globalPath, err)
	}
	projPath, err := ConfigFileFor(AgentAgy, proj)
	if err != nil || !strings.HasSuffix(filepath.ToSlash(projPath), "/.agents/hooks.json") {
		t.Fatalf("ConfigFileFor(agy) = %q, err=%v", projPath, err)
	}

	// Pre-populate a foreign named hook group that must survive every operation.
	if err := os.MkdirAll(filepath.Dir(globalPath), 0o755); err != nil {
		t.Fatal(err)
	}
	foreign := `{"other-tool":{"Stop":[{"type":"command","command":"other-stop"}]}}` + "\n"
	if err := os.WriteFile(globalPath, []byte(foreign), 0o644); err != nil {
		t.Fatal(err)
	}

	res, err := Install(AgentAgy, globalPath, false, false)
	if err != nil || res.Added == 0 {
		t.Fatalf("Install(agy): res=%+v err=%v", res, err)
	}
	changed, err := InstallTrackerPrimeAt(AgentAgy, globalPath)
	if err != nil || !changed {
		t.Fatalf("InstallTrackerPrimeAt: changed=%v err=%v", changed, err)
	}
	if !HasRelayHooksAt(AgentAgy, globalPath) || !HasTrackerPrimeAt(AgentAgy, globalPath) {
		t.Fatalf("expected both relay and prime hooks present at %s", globalPath)
	}
	if !SessionRelayInstalled("", home) {
		t.Fatal("SessionRelayInstalled(home) must detect agy global hooks")
	}

	// Verify exact top-level structure: "other-tool" intact, "gofer" has flat SessionStart/PreInvocation/Stop and grouped PostToolUse.
	raw, err := os.ReadFile(globalPath)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("invalid json: %v\n%s", err, raw)
	}
	if doc["other-tool"] == nil {
		t.Fatalf("foreign top-level hook group lost:\n%s", raw)
	}
	group, ok := doc["gofer"].(map[string]any)
	if !ok {
		t.Fatalf("missing gofer group:\n%s", raw)
	}
	ss, _ := group["SessionStart"].([]any)
	if len(ss) != 2 {
		t.Fatalf("SessionStart entries = %d, want 2 (prime + hook):\n%s", len(ss), raw)
	}
	firstCmd, _ := ss[0].(map[string]any)["command"].(string)
	if firstCmd != "gofer repo prime --hook-json --agent agy" {
		t.Fatalf("SessionStart[0].command = %q", firstCmd)
	}
	ptu, _ := group["PostToolUse"].([]any)
	if len(ptu) != 1 || ptu[0].(map[string]any)["matcher"] != "run_command" {
		t.Fatalf("PostToolUse = %#v, want grouped run_command matcher", ptu)
	}

	// Idempotent re-install + prime.
	res2, err := Install(AgentAgy, globalPath, false, false)
	if err != nil || res2.Replaced == 0 {
		t.Fatalf("re-install res=%+v err=%v", res2, err)
	}
	if changed2, err := InstallTrackerPrimeAt(AgentAgy, globalPath); err != nil || changed2 {
		t.Fatalf("repeat prime should be idempotent: changed=%v err=%v", changed2, err)
	}

	// Remove prime only keeps relay hooks and foreign group.
	if removed, err := RemoveTrackerPrimeAt(AgentAgy, globalPath); err != nil || !removed {
		t.Fatalf("RemoveTrackerPrimeAt: removed=%v err=%v", removed, err)
	}
	if HasTrackerPrimeAt(AgentAgy, globalPath) || !HasRelayHooksAt(AgentAgy, globalPath) {
		t.Fatal("prime removal must keep relay hooks")
	}

	// Remove relay hooks drops "gofer" group and keeps "other-tool".
	resRm, err := Install(AgentAgy, globalPath, true, false)
	if err != nil || resRm.Removed == 0 {
		t.Fatalf("remove res=%+v err=%v", resRm, err)
	}
	if HasRelayHooksAt(AgentAgy, globalPath) {
		t.Fatal("relay hooks still detected after remove")
	}
	raw, _ = os.ReadFile(globalPath)
	doc = nil
	_ = json.Unmarshal(raw, &doc)
	if doc["gofer"] != nil || doc["other-tool"] == nil {
		t.Fatalf("after remove: %s", raw)
	}

	// PostInstallNotesIn returns notes in both zh-CN and en.
	for _, lang := range []i18n.Lang{i18n.ZhCN, i18n.EN} {
		notes := PostInstallNotesIn(lang, AgentAgy)
		if len(notes) < 2 {
			t.Errorf("PostInstallNotesIn(%s, agy) = %v, want >=2 notes", lang, notes)
		}
	}
}
