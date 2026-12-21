package commands

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inhere/gofer/internal/hookrelay"
)

func TestInitHooksAgyCLIDispatch(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("GOFER_CONFIG_DIR", t.TempDir())

	// User-level install writes ~/.gemini/config/hooks.json (not ~/.agents/hooks.json).
	app := NewApp("test")
	if code := app.Run([]string{"init", "hooks", "--agent", "agy"}); code != 0 {
		t.Fatalf("init hooks --agent agy exited %d", code)
	}
	globalPath := filepath.Join(home, ".gemini", "config", "hooks.json")
	if !hookrelay.HasRelayHooksAt(hookrelay.AgentAgy, globalPath) {
		t.Fatalf("relay hooks missing at %s", globalPath)
	}
	if !hookrelay.HasTrackerPrimeAt(hookrelay.AgentAgy, globalPath) {
		t.Fatalf("tracker prime missing at %s", globalPath)
	}
	if _, err := os.Stat(filepath.Join(home, ".agents", "hooks.json")); !os.IsNotExist(err) {
		t.Fatalf("user-level agy install must not write ~/.agents/hooks.json")
	}

	// Project-level -o writes <dir>/.agents/hooks.json.
	proj := t.TempDir()
	app2 := NewApp("test")
	if code := app2.Run([]string{"init", "hooks", "--agent", "agy", "-o", proj}); code != 0 {
		t.Fatalf("init hooks --agent agy -o proj exited %d", code)
	}
	projPath := filepath.Join(proj, ".agents", "hooks.json")
	if !hookrelay.HasRelayHooksAt(hookrelay.AgentAgy, projPath) || !hookrelay.HasTrackerPrimeAt(hookrelay.AgentAgy, projPath) {
		t.Fatalf("project-level hooks/prime missing at %s", projPath)
	}

	// --prime-only install and remove work without touching relay hooks.
	projPrime := t.TempDir()
	if code := NewApp("test").Run([]string{"init", "hooks", "--agent", "agy", "--prime-only", "-o", projPrime}); code != 0 {
		t.Fatalf("prime-only install exited %d", code)
	}
	primePath := filepath.Join(projPrime, ".agents", "hooks.json")
	if !hookrelay.HasTrackerPrimeAt(hookrelay.AgentAgy, primePath) || hookrelay.HasRelayHooksAt(hookrelay.AgentAgy, primePath) {
		t.Fatalf("prime-only state unexpected at %s", primePath)
	}
	if code := NewApp("test").Run([]string{"init", "hooks", "--agent", "agy", "--prime-only", "--remove", "-o", projPrime}); code != 0 {
		t.Fatalf("prime-only remove exited %d", code)
	}
	if hookrelay.HasTrackerPrimeAt(hookrelay.AgentAgy, primePath) {
		t.Fatalf("prime-only remove did not remove prime at %s", primePath)
	}

	// hookAgentDir anchors ~/.gemini/config/hooks.json to ~/.gemini so `-a all` detects fresh Antigravity dirs.
	gotDir := hookAgentDir(filepath.Join(home, ".gemini", "config", "hooks.json"))
	if !strings.EqualFold(gotDir, filepath.Join(home, ".gemini")) {
		t.Fatalf("hookAgentDir = %q, want %q", gotDir, filepath.Join(home, ".gemini"))
	}
}
