package job

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inhere/gofer/internal/tracker"
)

// rules_job_scene_test.go is gofer-ptgi on the injection side: the tracker-prime a job
// carries is written in the JOB scene — a rule the task hits, one whose `when.paths` cover
// the job's cwd or one tagged for the running agent is injected in full; every other rule
// (the main session's own discipline) is only a name in the index — and the sections that
// exist for a session (handoffs, in-progress issues, ready issues, focus, takeover hint)
// are not written at all.

// jobSceneTracker is a project with the material of a session: a lasting rule that has
// nothing to do with the task, a rule the task hit, a rule scoped to the job's subtree and
// a handoff.
func jobSceneTracker(t *testing.T, root string) {
	t.Helper()
	project := filepath.Join(root, "work")
	if err := os.MkdirAll(filepath.Join(project, "java", "svc"), 0o755); err != nil {
		t.Fatal(err)
	}
	store, _, err := tracker.Init(project, "sample", true)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpdateMemories(func(_ []tracker.Memory) ([]tracker.Memory, error) {
		return []tracker.Memory{
			{Key: "release-flow", Content: "RELEASE-MATERIAL-TEXT", UpdatedAt: tracker.Now(),
				MemoryMeta: tracker.MemoryMeta{Kind: tracker.MemoryKindRule}},
			{Key: "build-context", Content: "BUILD-CONTEXT-TEXT", UpdatedAt: tracker.Now(),
				MemoryMeta: tracker.MemoryMeta{Kind: tracker.MemoryKindRule, When: &tracker.MemoryWhen{Keywords: []string{"build"}}}},
			{Key: "java-rule", Content: "JAVA-RULE-TEXT", UpdatedAt: tracker.Now(),
				MemoryMeta: tracker.MemoryMeta{Kind: tracker.MemoryKindRule, When: &tracker.MemoryWhen{Paths: []string{"java/**"}}}},
			{Key: "progress-handoff", Content: "HANDOFF-PROGRESS-TEXT", UpdatedAt: tracker.Now(),
				MemoryMeta: tracker.MemoryMeta{Kind: tracker.MemoryKindHandoff}},
		}, nil
	}); err != nil {
		t.Fatal(err)
	}
}

// TestJobTrackerPrimeJobScene: only the task's own rules are injected in full, the rest is
// an index line with a pointer at `gofer memory show`, and no main-session section appears.
func TestJobTrackerPrimeJobScene(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	jobSceneTracker(t, root)
	s, _ := newRuleService(t, root, nil, map[string]string{"house-rules": "HOUSE-RULE"})
	final := submitAndWait(t, s, JobRequest{
		ProjectKey: "self", Agent: "ok", Runner: "local", Cwd: "java/svc",
		Title: "fix the build cache", Prompt: "x", TimeoutSec: 30, Rules: []string{"house-rules"},
	})
	if final.Status != StatusDone {
		t.Fatalf("job status=%s err=%s", final.Status, final.Error)
	}
	prompt := promptOf(t, final)
	body := trackerPrimeBody(t, prompt)
	// The hit rule and the cwd rule, in full; the hit one first.
	for _, want := range []string{"- build-context: BUILD-CONTEXT-TEXT", "- java-rule: JAVA-RULE-TEXT"} {
		if !strings.Contains(body, want) {
			t.Fatalf("job rules lack %q:\n%s", want, body)
		}
	}
	if strings.Index(body, "- build-context: ") > strings.Index(body, "- java-rule: ") {
		t.Fatalf("the rule the task hit must be written first:\n%s", body)
	}
	// The main session's lasting rule: name + summary only.
	if strings.Contains(body, "- release-flow: ") || !strings.Contains(body, "- release-flow（规则）") {
		t.Fatalf("a rule that is not about this task must stay an index line:\n%s", body)
	}
	// The index says how to read what it only names.
	if !strings.Contains(body, "规则未全文展开") || !strings.Contains(body, "gofer memory show <key>") {
		t.Fatalf("the job index carries no read-on-demand hint:\n%s", body)
	}
	// A handoff belongs to the session: not even an index line here.
	if strings.Contains(body, "progress-handoff") || strings.Contains(body, "HANDOFF-PROGRESS-TEXT") {
		t.Fatalf("a handoff reached the job's tracker rules:\n%s", body)
	}
	// None of the session-only sections: in-progress issues, ready issues, focus, takeover.
	for _, unwanted := range []string{"## 进行中 issue", "## ready 前", "## 当前重点", "接手：issue 用", "## 交接"} {
		if strings.Contains(body, unwanted) {
			t.Fatalf("the job's tracker rules carry the session section %q:\n%s", unwanted, body)
		}
	}
}
