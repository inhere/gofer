package tracker

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/inhere/gofer/internal/i18n"
)

// prime_job_scene_test.go is gofer-ptgi: what a DISPATCHED JOB is told in full versus what
// the session that dispatches it is told. The twelve-inch rule: a job gets the material of
// ITS task — a rule the task hits, one whose `when.paths` cover the job's cwd, one tagged
// for the agent running it — and reads anything else with `gofer memory show`. The session
// prime is untouched and still carries every lasting rule in full.

var jobSceneNow = time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

func jobSceneMemories() []Memory {
	return []Memory{
		// The main session's own material: a lasting rule with no `when` at all. It applies
		// to every session, not to a job that was dispatched to do one thing.
		{Key: "release-flow", Content: "RELEASE-FLOW-FULL", Tags: []string{"prime"}, UpdatedAt: "2026-11-01T00:00:00Z",
			MemoryMeta: MemoryMeta{Kind: MemoryKindRule}},
		// The rule THIS task is about: its when.keywords trigger appears in the title.
		{Key: "build-cache", Content: "BUILD-CACHE-FULL", UpdatedAt: "2026-11-02T00:00:00Z",
			MemoryMeta: MemoryMeta{Kind: MemoryKindRule, When: &MemoryWhen{Keywords: []string{"build"}}}},
		// A rule whose when.paths cover the job's cwd.
		{Key: "java-style", Content: "JAVA-STYLE-FULL", UpdatedAt: "2026-11-03T00:00:00Z",
			MemoryMeta: MemoryMeta{Kind: MemoryKindRule, When: &MemoryWhen{Paths: []string{"java/**"}}}},
		// Tagged for the agent running this job, and one tagged for another agent.
		{Key: "suga-rule", Content: "SUGA-FULL", Tags: []string{"agent:suga"}, UpdatedAt: "2026-11-04T00:00:00Z",
			MemoryMeta: MemoryMeta{Kind: MemoryKindRule}},
		{Key: "claude-rule", Content: "CLAUDE-FULL", Tags: []string{"agent:claude"}, UpdatedAt: "2026-11-05T00:00:00Z",
			MemoryMeta: MemoryMeta{Kind: MemoryKindRule}},
		// A handoff: the main session's progress note to itself.
		{Key: "session-handoff", Content: "HANDOFF-FULL", UpdatedAt: "2026-12-07T00:00:00Z",
			MemoryMeta: MemoryMeta{Kind: MemoryKindHandoff}},
		// A plain note stays an index line in both scenes.
		{Key: "plain-note", Content: "plain note body", UpdatedAt: "2026-12-01T00:00:00Z",
			MemoryMeta: MemoryMeta{Summary: "PLAIN-NOTE"}},
	}
}

// jobScene renders the job's tracker rules for a task titled `fix the build cache` in
// java/svc, run by the agent `suga`.
func jobScene(lang i18n.Lang) string {
	return renderPrimeRuleScene(primeRuleInput{
		lang: lang, policy: "POLICY", memories: jobSceneMemories(), rel: "java/svc", inRepo: true,
		sel: NewPrimeSelection(nil, "fix the build cache", ""), now: jobSceneNow, agentName: "suga", jobScene: true,
	})
}

// TestJobSceneInjectsOnlyMatchedRules: a rule that is not about THIS task stays an index
// line even though it has no `when` at all, while a hit rule, a cwd rule and an
// agent-tagged rule are injected in full, the hit one first.
func TestJobSceneInjectsOnlyMatchedRules(t *testing.T) {
	out := jobScene(i18n.ZhCN)
	for _, want := range []string{"规则（全文）：", "- build-cache: BUILD-CACHE-FULL", "- java-style: JAVA-STYLE-FULL", "- suga-rule: SUGA-FULL"} {
		if !strings.Contains(out, want) {
			t.Fatalf("job rules lack %q:\n%s", want, out)
		}
	}
	// Names only: the body must not leak the material of the main session.
	for _, unwanted := range []string{"- release-flow: ", "- claude-rule: "} {
		if strings.Contains(out, unwanted) {
			t.Fatalf("a rule that is not about this task was injected in full (%q):\n%s", unwanted, out)
		}
	}
	for _, want := range []string{"- release-flow（规则）", "- claude-rule（规则）", "- plain-note · PLAIN-NOTE"} {
		if !strings.Contains(out, want) {
			t.Fatalf("the index lacks %q:\n%s", want, out)
		}
	}
	// The hit rule is written first, so a tight budget cuts the material for OTHER tasks.
	if strings.Index(out, "- build-cache: ") > strings.Index(out, "- java-style: ") {
		t.Fatalf("the rule the task hit must come first:\n%s", out)
	}
	// The index says how to read a rule it only names (item 2 of gofer-ptgi).
	if !strings.Contains(out, primeText(i18n.ZhCN, "memory.job_index_hint")) || !strings.Contains(out, "gofer memory show <key>") {
		t.Fatalf("the job index carries no read-on-demand hint:\n%s", out)
	}
	// English jobs get the same hint, translated.
	if en := jobScene(i18n.EN); !strings.Contains(en, primeText(i18n.EN, "memory.job_index_hint")) || hanPrime.MatchString(primeText(i18n.EN, "memory.job_index_hint")) {
		t.Fatalf("the English job index has no (or a CJK) hint:\n%s", en)
	}
}

// TestJobSceneHasNoHandoff: a handoff belongs to the session that writes it; a dispatched
// job does not even see the index line (it is not a work item of this job).
func TestJobSceneHasNoHandoff(t *testing.T) {
	out := jobScene(i18n.ZhCN)
	if strings.Contains(out, "HANDOFF-FULL") || strings.Contains(out, "session-handoff") {
		t.Fatalf("a handoff reached the job's tracker rules:\n%s", out)
	}
	// The session scene, unchanged, lists it.
	session := renderPrimeRuleScene(primeRuleInput{lang: i18n.ZhCN, policy: "POLICY", memories: jobSceneMemories(),
		rel: "java/svc", inRepo: true, sel: NewPrimeSelection(nil, "fix the build cache", ""), now: jobSceneNow})
	if !strings.Contains(session, "- session-handoff（交接）") {
		t.Fatalf("the session scene must keep listing handoffs:\n%s", session)
	}
}

// TestJobSceneScopingNeedsNoRepo: outside any known repository the session scene keeps the
// legacy "inject every rule in full" fallback; the job scene must not, or the tightening
// disappears for every job whose cwd the store cannot place.
func TestJobSceneScopingNeedsNoRepo(t *testing.T) {
	in := primeRuleInput{lang: i18n.ZhCN, policy: "POLICY", memories: jobSceneMemories(), rel: "", inRepo: false,
		sel: NewPrimeSelection(nil, "fix the build cache", ""), now: jobSceneNow, agentName: "suga"}
	in.jobScene = true
	job := renderPrimeRuleScene(in)
	if strings.Contains(job, "- release-flow: ") || !strings.Contains(job, "- release-flow（规则）") {
		t.Fatalf("an unknown cwd must not put every rule back in full:\n%s", job)
	}
	in.jobScene = false
	if session := renderPrimeRuleScene(in); !strings.Contains(session, "- release-flow: RELEASE-FLOW-FULL") {
		t.Fatalf("the session scene keeps its unscoped fallback:\n%s", session)
	}
}

// TestSessionPrimeSceneGolden pins the bytes of the SESSION prime (what `gofer repo prime`
// and the SessionStart hook print, and what the dispatcher's own session reads): gofer-ptgi
// changed the job scene only. Regenerate with GOFER_UPDATE_GOLDEN=1 after an intended
// session-prime change.
func TestSessionPrimeSceneGolden(t *testing.T) {
	s := primeTestStore(t)
	issues := []Issue{
		{ID: "prime-1", Title: "Ship the release", Status: "in_progress", Priority: 1, UpdatedAt: "2026-12-06T00:00:00Z"},
		{ID: "prime-2", Title: "Next thing", Status: "open", Priority: 2, UpdatedAt: "2026-12-05T00:00:00Z"},
	}
	if err := s.WriteIssues(issues); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateMemories(func([]Memory) ([]Memory, error) { return jobSceneMemories(), nil }); err != nil {
		t.Fatal(err)
	}
	body, err := s.PrimeWith(PrimeOptions{Cwd: s.RepoRoot(), Now: jobSceneNow, Language: i18n.ZhCN, WorkHint: true})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join("testdata", "prime-session-scene.txt")
	if os.Getenv("GOFER_UPDATE_GOLDEN") != "" {
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if body != string(want) {
		t.Fatalf("session prime changed\n--- got ---\n%s\n--- want ---\n%s", body, want)
	}
}
