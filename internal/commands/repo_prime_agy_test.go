package commands

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inhere/gofer/internal/tracker"
)

func runRepoPrimeAgyCLI(t *testing.T, workdir, stdinBody string) (string, int) {
	t.Helper()
	prevWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(workdir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(prevWD) })

	inR, inW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	_, _ = inW.WriteString(stdinBody)
	_ = inW.Close()

	prevIn := os.Stdin
	os.Stdin = inR
	t.Cleanup(func() {
		os.Stdin = prevIn
		_ = inR.Close()
	})

	var code int
	out := captureOutput(t, func() {
		code = NewApp("test").Run([]string{"repo", "prime", "--hook-json", "--agent", "agy"})
	})
	os.Stdin = prevIn
	return strings.TrimSpace(out), code
}

func TestRepoPrimeAgyFromNonProjectCwdAndJobBypass(t *testing.T) {
	t.Setenv("GOFER_JOB_ID", "")
	t.Setenv("GOFER_MESSENGER", "")
	t.Setenv("GOFER_CONFIG_DIR", t.TempDir())
	t.Setenv("GOFER_SERVER_ADDR", "")

	// Repo with tracker lives in repoDir; hook process runs in unrelated hookDir (simulating ~/.gemini/config).
	repoDir := t.TempDir()
	hookDir := t.TempDir()
	s, _, err := tracker.InitWith(repoDir, tracker.InitOptions{Prefix: "demo", NoAgentsMD: true})
	if err != nil {
		t.Fatalf("tracker.InitWith: %v", err)
	}
	if err := s.UpdateMemories(func(_ []tracker.Memory) ([]tracker.Memory, error) {
		return []tracker.Memory{{Key: "demo-mem", Content: "remember this agy rule", Tags: []string{"prime"}, UpdatedAt: "2026-12-21T00:00:00Z"}}, nil
	}); err != nil {
		t.Fatalf("UpdateMemories: %v", err)
	}

	stdin := `{"conversationId":"cid-9","cwd":` + mustJSONString(repoDir) + `,"hookEventName":"SessionStart"}`
	out, code := runRepoPrimeAgyCLI(t, hookDir, stdin)
	if code != 0 {
		t.Fatalf("code=%d out=%q", code, out)
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("invalid json %q: %v", out, err)
	}
	if len(doc) != 1 || doc["injectSteps"] == nil {
		t.Fatalf("expected strict injectSteps-only JSON, got %q", out)
	}
	if !strings.Contains(out, "demo-mem") {
		t.Fatalf("prime output did not discover tracker from stdin cwd (%s): %q", filepath.Base(repoDir), out)
	}

	// Inside a gofer job: emit {} immediately to avoid duplicate injection.
	t.Setenv("GOFER_JOB_ID", "job-123")
	out2, code2 := runRepoPrimeAgyCLI(t, hookDir, stdin)
	if code2 != 0 || out2 != "{}" {
		t.Fatalf("job bypass: code=%d out=%q, want 0 and {}", code2, out2)
	}
}
