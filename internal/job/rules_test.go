package job

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inhere/gofer/internal/agent"
	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/tracker"
)

// TestRulesSectionCarriesProcessHint: the injected rules section tells every job, in
// both languages, not to end processes by NAME (gofer-opre): `taskkill /IM gofer.exe`
// or `pkill gofer` also kills the server, workers and other jobs' runners.
func TestRulesSectionCarriesProcessHint(t *testing.T) {
	t.Parallel()
	refs := []RuleRef{{Name: "r"}}
	bodies := map[string]string{"r": "body"}
	for _, lang := range []i18n.Lang{i18n.EN, i18n.ZhCN} {
		got := renderRulesSectionIn(lang, refs, bodies)
		for _, want := range []string{"taskkill /IM", "pkill", "pid"} {
			if !strings.Contains(got, want) {
				t.Fatalf("%s rules section lacks %q:\n%s", lang, want, got)
			}
		}
	}
}

// TestJobSkipsBrokenTrackerPrime: a stray .gofer/tracker without its config used
// to reject every agent job submitted from that directory ("tracker prime: open
// .../config.yaml"). The job runs and simply carries no tracker prime.
func TestJobSkipsBrokenTrackerPrime(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	project := filepath.Join(root, "work")
	if err := os.MkdirAll(filepath.Join(project, ".gofer", "tracker"), 0o755); err != nil {
		t.Fatal(err)
	}
	s, _ := newRuleService(t, root, nil, map[string]string{"house-rules": "HOUSE-RULE"})
	final := submitAndWait(t, s, JobRequest{ProjectKey: "self", Agent: "ok", Runner: "local", Cwd: ".", Prompt: "x", TimeoutSec: 30, Rules: []string{"house-rules"}})
	if final.Status != StatusDone {
		t.Fatalf("job status=%s err=%s", final.Status, final.Error)
	}
	for _, ref := range final.Rules {
		if ref.Name == "tracker-prime" {
			t.Fatalf("broken tracker still injected: %+v", final.Rules)
		}
	}
}

func TestJobInjectsTrackerPrime(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	project := filepath.Join(root, "work")
	if err := os.MkdirAll(project, 0o755); err != nil {
		t.Fatal(err)
	}
	store, _, err := tracker.Init(project, "sample", true)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpdateMemories(func(_ []tracker.Memory) ([]tracker.Memory, error) {
		return []tracker.Memory{
			{Key: "build-rule", Content: "SYNTHETIC-MEMORY", UpdatedAt: tracker.Now(), MemoryMeta: tracker.MemoryMeta{Kind: tracker.MemoryKindRule}},
			{Key: "side-note", Content: "NOTE-SUMMARY. NOTE-TAIL", UpdatedAt: tracker.Now()},
		}, nil
	}); err != nil {
		t.Fatal(err)
	}
	s, _ := newRuleService(t, root, nil, map[string]string{"house-rules": "HOUSE-RULE"})
	// gofer-ptgi: a job is injected in full only with the rules of ITS task — the keywords
	// its dispatcher names are what selects build-rule here.
	final := submitAndWait(t, s, JobRequest{ProjectKey: "self", Agent: "ok", Runner: "local", Cwd: ".", Prompt: "x", PrimeKeywords: []string{"build-rule"}, TimeoutSec: 30, Rules: []string{"house-rules"}})
	if final.Status != StatusDone {
		t.Fatalf("job status=%s err=%s", final.Status, final.Error)
	}
	prompt := promptOf(t, final)
	// Rules in full, other memories as an index line only.
	if !strings.Contains(prompt, "### tracker-prime") || !strings.Contains(prompt, "- build-rule: SYNTHETIC-MEMORY") || !strings.Contains(prompt, "按功能点本地提交") ||
		!strings.Contains(prompt, "- side-note · NOTE-SUMMARY.") || strings.Contains(prompt, "NOTE-TAIL") {
		t.Fatalf("tracker prime absent from job prompt: %s", prompt)
	}
	var found bool
	for _, ref := range final.Rules {
		if ref.Name == "tracker-prime" {
			found = len(ref.SHA256) == 64
		}
	}
	if !found {
		t.Fatalf("tracker-prime name/sha absent: %+v", final.Rules)
	}
}

// TestJobTrackerPrimeRespectsRepoBoundary (gofer-krzy): by default (nearest) a nested
// checkout — its own `.git`, no tracker of its own — uses the workspace tracker,
// because a workspace's projects share it. `tracker_prime: repo` isolates such a
// checkout (no outer rules and memories) and `off` injects nothing; bound rules and
// the project's own `.gofer/RULES.md` are unaffected.
func TestJobTrackerPrimeRespectsRepoBoundary(t *testing.T) {

	t.Parallel()
	root := t.TempDir()
	project := filepath.Join(root, "work")
	if err := os.MkdirAll(filepath.Join(project, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	// The nested, independent service checkout: its own .git, no tracker of its own.
	if err := os.MkdirAll(filepath.Join(project, "svc", "java", ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	store, _, err := tracker.Init(project, "sample", true)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpdateMemories(func(_ []tracker.Memory) ([]tracker.Memory, error) {
		return []tracker.Memory{
			{Key: "outer-rule", Content: "OUTER-MEMORY", UpdatedAt: tracker.Now(), MemoryMeta: tracker.MemoryMeta{Kind: tracker.MemoryKindRule}},
		}, nil
	}); err != nil {
		t.Fatal(err)
	}

	// One service, three project keys over the SAME checkout: the key only selects the
	// tracker_prime mode, so the three cases are comparable without three stores.
	s, _ := newRuleService(t, root, func(cfg *config.Config) {
		base := cfg.Projects["self"]
		repo := base
		repo.TrackerPrime = config.TrackerPrimeRepo
		cfg.Projects["repo"] = repo
		off := base
		off.TrackerPrime = config.TrackerPrimeOff
		cfg.Projects["off"] = off
	}, map[string]string{"house-rules": "HOUSE-RULE"})
	submit := func(projectKey, cwd string) string {
		t.Helper()
		final := submitAndWait(t, s, JobRequest{ProjectKey: projectKey, Agent: "ok", Runner: "local", Cwd: cwd, Prompt: "x", TimeoutSec: 30, Rules: []string{"house-rules"}})
		if final.Status != StatusDone {
			t.Fatalf("job status=%s err=%s", final.Status, final.Error)
		}
		return promptOf(t, final)
	}

	// Default (nearest): the nested service repo has no tracker of its own, so it
	// uses the workspace's.
	if near := submit("self", "svc/java"); !strings.Contains(near, "OUTER-MEMORY") {
		t.Fatalf("by default a nested repo must use the workspace tracker prime:\n%s", near)
	}

	// repo: the nested service repo has no tracker → no tracker-prime at all, while
	// the bound rules keep flowing.
	nested := submit("repo", "svc/java")
	if strings.Contains(nested, "OUTER-MEMORY") || strings.Contains(nested, "### tracker-prime") {
		t.Fatalf("a nested repo must not inherit the outer tracker prime:\n%s", nested)
	}
	if !strings.Contains(nested, "HOUSE-RULE") {
		t.Fatalf("bound rules must still be injected:\n%s", nested)
	}

	// repo, cwd inside the project's own repository: the ordinary case, unchanged.
	if inner := submit("repo", "svc"); !strings.Contains(inner, "OUTER-MEMORY") {
		t.Fatalf("a cwd inside the project repository must keep the tracker prime:\n%s", inner)
	}

	// off: no tracker-prime section at all (the explicit command `gofer repo prime`
	// keeps working; this only stops the INJECTION).
	if off := submit("off", "."); strings.Contains(off, "OUTER-MEMORY") || strings.Contains(off, "### tracker-prime") {
		t.Fatalf("tracker_prime: off must inject no tracker prime:\n%s", off)
	}
}

// TestJobTrackerPrimeScopesMemoriesByCwd (gofer-krzy): the injected rules carry only
// the memories that apply to the job's cwd — a rule scoped to another subtree is
// neither injected in full nor even listed in the index.
func TestJobTrackerPrimeScopesMemoriesByCwd(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	project := filepath.Join(root, "work")
	if err := os.MkdirAll(filepath.Join(project, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(project, "java", "svc"), 0o755); err != nil {
		t.Fatal(err)
	}
	store, _, err := tracker.Init(project, "sample", true)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpdateMemories(func(_ []tracker.Memory) ([]tracker.Memory, error) {
		return []tracker.Memory{
			{Key: "java-rule", Content: "JAVA-RULE-TEXT", UpdatedAt: tracker.Now(),
				MemoryMeta: tracker.MemoryMeta{Kind: tracker.MemoryKindRule, When: &tracker.MemoryWhen{Paths: []string{"java/**"}}}},
			{Key: "go-rule", Content: "GO-RULE-TEXT", UpdatedAt: tracker.Now(),
				MemoryMeta: tracker.MemoryMeta{Kind: tracker.MemoryKindRule, When: &tracker.MemoryWhen{Paths: []string{"go/**"}}}},
			{Key: "shared-rule", Content: "SHARED-RULE-TEXT", UpdatedAt: tracker.Now(), MemoryMeta: tracker.MemoryMeta{Kind: tracker.MemoryKindRule}},
			{Key: "go-note", Content: "go note body", UpdatedAt: tracker.Now(),
				MemoryMeta: tracker.MemoryMeta{Summary: "GO-NOTE-SUMMARY", When: &tracker.MemoryWhen{Paths: []string{"go/**"}}}},
			{Key: "shared-note", Content: "shared note body", UpdatedAt: tracker.Now(), MemoryMeta: tracker.MemoryMeta{Summary: "SHARED-NOTE-SUMMARY"}},
		}, nil
	}); err != nil {
		t.Fatal(err)
	}

	s, _ := newRuleService(t, root, nil, map[string]string{"house-rules": "HOUSE-RULE"})
	final := submitAndWait(t, s, JobRequest{ProjectKey: "self", Agent: "ok", Runner: "local", Cwd: "java/svc", Prompt: "x", TimeoutSec: 30})
	if final.Status != StatusDone {
		t.Fatalf("job status=%s err=%s", final.Status, final.Error)
	}
	prompt := promptOf(t, final)
	// The rule scoped to this job's subtree is injected in full; one that applies everywhere
	// but is not about the task is only named (gofer-ptgi).
	for _, want := range []string{"- java-rule: JAVA-RULE-TEXT", "- shared-rule（规则） · SHARED-RULE-TEXT", "- shared-note · SHARED-NOTE-SUMMARY"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("tracker prime lacks %q:\n%s", want, prompt)
		}
	}
	for _, unwanted := range []string{"GO-RULE-TEXT", "go-rule", "GO-NOTE-SUMMARY"} {
		if strings.Contains(prompt, unwanted) {
			t.Fatalf("another subsystem's memory (%q) reached this job:\n%s", unwanted, prompt)
		}
	}
}

// TestJobTrackerPrimeScopedMemories (gofer-opv5): a dispatched job sees the memories of
// its project and of the machine — the scopes that used to reach sessions only — read
// straight from the server's store and selected / budgeted like the session-opening
// prime: rules in full, the rest as an index, a project memory whose when.paths do not
// cover the job's cwd not injected in full, and a section cut by the budget says so.
func TestJobTrackerPrimeScopedMemories(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	project := filepath.Join(root, "work")
	if err := os.MkdirAll(filepath.Join(project, "java", "svc"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, _, err := tracker.Init(project, "sample", true); err != nil {
		t.Fatal(err)
	}
	s, _ := newRuleService(t, root, nil, map[string]string{"house-rules": "HOUSE-RULE"})
	put := func(scope, key, content, kind, summary string, when []string) {
		t.Helper()
		scopeKey := "self"
		if scope == jobstore.ScopedMemoryGlobal {
			scopeKey = ""
		}
		meta := jobstore.ScopedMemoryMetaPatch{Kind: &kind}
		if summary != "" {
			meta.Summary = &summary
		}
		if len(when) > 0 {
			meta.When = &tracker.MemoryWhen{Paths: when}
		}
		if _, err := s.Meta().PutScopedMemoryPatch(scope, scopeKey, key, content, nil, meta, "alice"); err != nil {
			t.Fatalf("put %s/%s: %v", scope, key, err)
		}
	}
	put(jobstore.ScopedMemoryProject, "proj-rule", "PROJECT-RULE-TEXT", tracker.MemoryKindRule, "", []string{"java/**"})
	put(jobstore.ScopedMemoryProject, "proj-other-rule", "PROJECT-OTHER-RULE-TEXT", tracker.MemoryKindRule, "PROJ-OTHER-SUMMARY", nil)
	put(jobstore.ScopedMemoryProject, "java-note", "project note body", tracker.MemoryKindNote, "JAVA-NOTE-SUMMARY", []string{"java/**"})
	put(jobstore.ScopedMemoryProject, "go-rule", "GO-PROJECT-RULE-TEXT", tracker.MemoryKindRule, "GO-RULE-SUMMARY", []string{"go/**"})
	put(jobstore.ScopedMemoryGlobal, "global-rule", "GLOBAL-RULE-TEXT", tracker.MemoryKindRule, "", []string{"java/**"})
	put(jobstore.ScopedMemoryGlobal, "global-other-rule", "GLOBAL-OTHER-RULE-TEXT", tracker.MemoryKindRule, "GLOBAL-OTHER-SUMMARY", nil)
	run := func() string {
		t.Helper()
		final := submitAndWait(t, s, JobRequest{ProjectKey: "self", Agent: "ok", Runner: "local", Cwd: "java/svc", Prompt: "x", TimeoutSec: 30, Rules: []string{"house-rules"}})
		if final.Status != StatusDone {
			t.Fatalf("job status=%s err=%s", final.Status, final.Error)
		}
		return promptOf(t, final)
	}

	prompt := run()
	for _, want := range []string{"## 项目记忆", "- proj-rule: PROJECT-RULE-TEXT", "## 全局记忆", "- global-rule: GLOBAL-RULE-TEXT", "JAVA-NOTE-SUMMARY"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("job prompt is missing %q:\n%s", want, prompt)
		}
	}
	// gofer-ptgi: a scoped rule that is not about this task (no when.paths, no keyword hit)
	// is only named in the index — in both scopes.
	for _, want := range []string{"- [其他] proj-other-rule（规则） · PROJ-OTHER-SUMMARY", "- [其他] global-other-rule（规则） · GLOBAL-OTHER-SUMMARY"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("job prompt is missing the index line %q:\n%s", want, prompt)
		}
	}
	for _, unwanted := range []string{"- proj-other-rule: ", "- global-other-rule: "} {
		if strings.Contains(prompt, unwanted) {
			t.Fatalf("an un-related scoped rule was injected in full (%q):\n%s", unwanted, prompt)
		}
	}
	// A project memory scoped to another subtree is listed (with its summary), never
	// injected in full.
	if strings.Contains(prompt, "GO-PROJECT-RULE-TEXT") || !strings.Contains(prompt, "go-rule（规则） · GO-RULE-SUMMARY") {
		t.Fatalf("a project rule outside the job's cwd must stay an index line:\n%s", prompt)
	}
	// The project's own memories come before the machine-wide ones.
	if strings.Index(prompt, "## 项目记忆") > strings.Index(prompt, "## 全局记忆") {
		t.Fatalf("the project section must precede the global one:\n%s", prompt)
	}

	// A project section that cannot fit the shared budget is cut and says so; the
	// tracker-prime body itself stays inside its limit.
	for i := range 40 {
		put(jobstore.ScopedMemoryProject, fmt.Sprintf("big-%02d", i), strings.Repeat("P", 400), tracker.MemoryKindRule, "", []string{"java/**"})
	}
	prompt = run()
	if !strings.Contains(prompt, "[项目记忆已截断]") {
		t.Fatalf("a project section cut by the budget must say so:\n%s", prompt)
	}
	// The machine-wide section has no room left at all, and says so instead of vanishing.
	if !strings.Contains(prompt, "[全局记忆已截断]") {
		t.Fatalf("a section with no budget left must still be marked:\n%s", prompt)
	}
	if body := trackerPrimeBody(t, prompt); len([]byte(body)) > tracker.PrimeMaxBytes {
		t.Fatalf("tracker-prime body is %d bytes, over the %d budget", len(body), tracker.PrimeMaxBytes)
	}
}

// trackerPrimeBody is the `### tracker-prime` body of an injected job prompt.
func trackerPrimeBody(t *testing.T, prompt string) string {
	t.Helper()
	const head = "### tracker-prime\n"
	start := strings.Index(prompt, head)
	if start < 0 {
		t.Fatalf("no tracker-prime section in the prompt:\n%s", prompt)
	}
	body := prompt[start+len(head):]
	if end := strings.Index(body, rulesPromptEnd); end >= 0 {
		body = body[:end]
	}
	return strings.TrimRight(body, "\n")
}

// stubRules is the job-side rule-library seam: fixed bodies plus the digest the real
// store computes over them, so the injected prompt, the row's sha256 and the size
// check are all assertable without a library on disk.
type stubRules struct{ bodies map[string]string }

func newStubRules(bodies map[string]string) *stubRules { return &stubRules{bodies: bodies} }

// ruleSHA is the sha256 of one rule's stored bytes, spelled the way rule.Store does
// (the digest of the file verbatim).
func ruleSHA(body string) string {
	sum := sha256.Sum256([]byte(body))
	return hex.EncodeToString(sum[:])
}

func (l *stubRules) Get(name string) (RuleInfo, bool) {
	b, ok := l.bodies[name]
	if !ok {
		return RuleInfo{}, false
	}
	return RuleInfo{Name: name, SHA256: ruleSHA(b), Size: int64(len(b))}, true
}

func (l *stubRules) Body(name string) (string, error) {
	b, ok := l.bodies[name]
	if !ok {
		return "", fmt.Errorf("no rule %q", name)
	}
	return b, nil
}

// newRuleService is the skills harness (one cli-agent that echoes its argv, project
// "self", a temp checkout) plus the rule library, so a rule test can drive the real
// Submit → inject → persist path. skillNames are the skills the (separate) skill
// library knows; the rule bodies are the rule library's.
func newRuleService(t *testing.T, root string, cfgMut func(*config.Config), rules map[string]string, skillNames ...string) (*Service, *stubRules) {
	t.Helper()
	s, _ := newSkillService(t, root, cfgMut, skillNames...)
	lib := newStubRules(rules)
	s.SetRuleLibrary(lib)
	return s, lib
}

// TestProjectRulesFileAutoIncluded: a checkout's own `.gofer/RULES.md` becomes the
// rule `project:<key>` AFTER the bound rules (design §一.2) — no registration, it
// travels with the repository — and a checkout without one contributes nothing (the
// common case, which must not add an empty section).
func TestProjectRulesFileAutoIncluded(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	s, _ := newRuleService(t, root, nil, map[string]string{"house-rules": "HOUSE-RULE-TEXT"})

	projDir := filepath.Join(root, "work")
	repoRule := "---\ndescription: repo conventions\n---\n\nREPO-RULE-TEXT\n"
	if err := os.MkdirAll(filepath.Join(projDir, ".gofer"), 0o755); err != nil {
		t.Fatalf("mkdir .gofer: %v", err)
	}
	if err := os.WriteFile(filepath.Join(projDir, filepath.FromSlash(projectRulesFile)), []byte(repoRule), 0o644); err != nil {
		t.Fatalf("write RULES.md: %v", err)
	}

	final := submitAndWait(t, s, JobRequest{
		ProjectKey: "self", Agent: "ok", Runner: "local",
		Cwd: ".", Prompt: "do the thing", TimeoutSec: 30,
		Rules: []string{"house-rules"},
	})
	if final.Status != StatusDone {
		t.Fatalf("job status = %s (err=%s)", final.Status, final.Error)
	}
	prompt := promptOf(t, final)
	if !strings.Contains(prompt, "### house-rules") || !strings.Contains(prompt, "HOUSE-RULE-TEXT") {
		t.Fatalf("the injected section is missing the bound rule:\n%s", prompt)
	}
	if !strings.Contains(prompt, "### project:self") || !strings.Contains(prompt, "REPO-RULE-TEXT") {
		t.Fatalf("the project's .gofer/RULES.md was not auto-included:\n%s", prompt)
	}
	// The project rule comes AFTER the bound ones (broadest first) and its
	// frontmatter is metadata, never injected text.
	if strings.Index(prompt, "### house-rules") > strings.Index(prompt, "### project:self") {
		t.Fatalf("project rule must follow the bound rules:\n%s", prompt)
	}
	if strings.Contains(prompt, "repo conventions") {
		t.Fatalf("the rule frontmatter leaked into the prompt:\n%s", prompt)
	}
	// The row records it with the sha256 of the FILE (what the row can be compared
	// against later), so `job show` names the version that ran.
	var repoRef *RuleRef
	for i, ref := range final.Rules {
		if ref.Name == "project:self" {
			repoRef = &final.Rules[i]
		}
	}
	if repoRef == nil {
		t.Fatalf("row rules = %+v, want a project:self entry", final.Rules)
	}
	if repoRef.SHA256 != ruleSHA(repoRule) {
		t.Fatalf("project:self sha256 = %q, want the file digest %q", repoRef.SHA256, ruleSHA(repoRule))
	}

	// A checkout without the file adds no rule at all: no empty `### project:self`
	// header, and no `project:` entry on the row.
	if err := os.Remove(filepath.Join(projDir, filepath.FromSlash(projectRulesFile))); err != nil {
		t.Fatalf("remove RULES.md: %v", err)
	}
	bare := submitAndWait(t, s, JobRequest{
		ProjectKey: "self", Agent: "ok", Runner: "local",
		Cwd: ".", Prompt: "do the thing", TimeoutSec: 30,
		Rules: []string{"house-rules"},
	})
	if bare.Status != StatusDone {
		t.Fatalf("second job status = %s (err=%s)", bare.Status, bare.Error)
	}
	if p := promptOf(t, bare); strings.Contains(p, "project:self") {
		t.Fatalf("a checkout with no .gofer/RULES.md must add no rule:\n%s", p)
	}
	for _, ref := range bare.Rules {
		if strings.HasPrefix(ref.Name, ProjectRulePrefix) {
			t.Fatalf("row rules = %+v, want no project entry", bare.Rules)
		}
	}
}

// TestRulesInjectedAtPromptTop: the final prompt the AGENT receives opens with the
// MANDATORY rules section, then the skills list, then the caller's own text (rules
// are the frame, the skills list is content). The section is part of request_json
// (that is the auditable record of what the agent was told to obey), unlike the
// skills list, which the executing machine renders from its own paths.
func TestRulesInjectedAtPromptTop(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	s, _ := newRuleService(t, root, nil, map[string]string{"house-rules": "NEVER push."}, "house-rules")

	const body = "ORIGINAL-PROMPT-BODY"
	final := submitAndWait(t, s, JobRequest{
		ProjectKey: "self", Agent: "ok", Runner: "local",
		Cwd: ".", Prompt: body, TimeoutSec: 30,
		Rules:  []string{"house-rules"},
		Skills: []string{"house-rules"},
	})
	if final.Status != StatusDone {
		t.Fatalf("job status = %s (err=%s)", final.Status, final.Error)
	}
	prompt := executedPromptOf(t, final)
	if !strings.HasPrefix(prompt, rulesPromptHeader) {
		t.Fatalf("the executed prompt does not start with the rules section:\n%s", prompt)
	}
	rulesAt := strings.Index(prompt, rulesPromptHeader)
	skillsAt := strings.Index(prompt, skillsPromptHeader(i18n.ZhCN))
	bodyAt := strings.Index(prompt, body)
	if skillsAt < 0 {
		t.Fatalf("the skills list is missing from the executed prompt:\n%s", prompt)
	}
	if !(rulesAt < skillsAt && skillsAt < bodyAt) {
		t.Fatalf("prompt order must be rules → skills → body (rules@%d skills@%d body@%d):\n%s",
			rulesAt, skillsAt, bodyAt, prompt)
	}
	if !strings.Contains(prompt, "### house-rules") || !strings.Contains(prompt, "NEVER push.") {
		t.Fatalf("the rules section is missing the rule's text:\n%s", prompt)
	}
	// gofer-s2er: the caller's text still follows the caller's own text untouched, and
	// gofer adds only its own deadline line after it.
	if !strings.HasSuffix(strings.TrimRight(strings.Split(prompt, deadlineLinePrefix)[0], " \t\r\n"), body) {
		t.Fatalf("the caller's prompt must follow the sections untouched:\n%s", prompt)
	}
	// request_json carries the section (the audit trail) but NOT the skills list,
	// which belongs to the executing machine's result dir.
	stored := promptOf(t, final)
	if !strings.HasPrefix(stored, rulesPromptHeader) || !strings.Contains(stored, "NEVER push.") {
		t.Fatalf("request_json prompt must carry the injected rules:\n%s", stored)
	}
	if strings.Contains(stored, skillsPromptHeader(i18n.ZhCN)) {
		t.Fatalf("request_json must not carry the machine-rendered skills list:\n%s", stored)
	}
}

// TestRulesSizeLimitRejects: rules are short and hard, so a set over
// server.rules_max_bytes is a rejected submit that names the biggest offenders with
// their byte counts — the operator needs to know WHICH rule to shorten.
func TestRulesSizeLimitRejects(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	big := strings.Repeat("x", 200)
	small := "tiny"
	s, _ := newRuleService(t, root, func(c *config.Config) {
		c.Server.RulesMaxBytes = 64
	}, map[string]string{"house-rules": big, "gofer-repo": small})

	_, err := s.Submit(JobRequest{
		ProjectKey: "self", Agent: "ok", Runner: "local",
		Cwd: ".", Prompt: "x", TimeoutSec: 30,
		Rules: []string{"house-rules", "gofer-repo"},
	})
	if err == nil {
		t.Fatal("a submit over server.rules_max_bytes must be rejected")
	}
	msg := err.Error()
	for _, want := range []string{"rules_max_bytes", "64", "house-rules", "200 bytes"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("rejection %q must mention %q", msg, want)
		}
	}

	// The same rules under the default 16KiB cap are admitted: the limit is the
	// configured number, not a hard-coded one.
	s2, _ := newRuleService(t, t.TempDir(), nil, map[string]string{"house-rules": big, "gofer-repo": small})
	final := submitAndWait(t, s2, JobRequest{
		ProjectKey: "self", Agent: "ok", Runner: "local",
		Cwd: ".", Prompt: "x", TimeoutSec: 30,
		Rules: []string{"house-rules"},
	})
	if final.Status != StatusDone {
		t.Fatalf("under the default cap the job must run, status = %s (err=%s)", final.Status, final.Error)
	}
}

// TestRulesRecordedWithSha: the job ROW records each injected rule with the sha256 of
// the text that went into its prompt (jobs.rules_json), and the timeline carries the
// job.rules_injected receipt — the pair that answers "which discipline, which version"
// after the library has moved on.
func TestRulesRecordedWithSha(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	body := "NEVER push."
	s, _ := newRuleService(t, root, nil, map[string]string{"house-rules": body})

	final := submitAndWait(t, s, JobRequest{
		ProjectKey: "self", Agent: "ok", Runner: "local",
		Cwd: ".", Prompt: "x", TimeoutSec: 30,
		Rules: []string{"house-rules"},
	})
	if final.Status != StatusDone {
		t.Fatalf("job status = %s (err=%s)", final.Status, final.Error)
	}
	if len(final.Rules) != 1 || final.Rules[0].Name != "house-rules" || final.Rules[0].SHA256 != ruleSHA(body) {
		t.Fatalf("result rules = %+v, want house-rules@%s", final.Rules, ruleSHA(body))
	}

	rec, ok, err := s.meta.GetJob(final.ID)
	if err != nil || !ok {
		t.Fatalf("GetJob(%s): ok=%v err=%v", final.ID, ok, err)
	}
	row := fromRecord(rec)
	if len(row.Rules) != 1 || row.Rules[0].Name != "house-rules" || row.Rules[0].SHA256 != ruleSHA(body) {
		t.Fatalf("row rules = %+v, want house-rules@%s", row.Rules, ruleSHA(body))
	}
	// An old/empty row must not read back as one that injected rules.
	if got := fromRecord(jobstore.JobRecord{}).Rules; len(got) != 0 {
		t.Fatalf("empty row rules = %+v, want none", got)
	}

	events, err := s.ListJobEvents(final.ID, 0)
	if err != nil {
		t.Fatalf("ListJobEvents: %v", err)
	}
	var found bool
	for _, e := range events {
		if e.Type != EventJobRulesInjected {
			continue
		}
		found = true
		if !strings.Contains(string(e.Detail), "house-rules") {
			t.Fatalf("job.rules_injected detail = %s, want the rule names", e.Detail)
		}
		if !strings.Contains(string(e.Detail), fmt.Sprintf("%d", len(body))) {
			t.Fatalf("job.rules_injected detail = %s, want the byte count %d", e.Detail, len(body))
		}
	}
	if !found {
		t.Fatalf("no %s event on the job timeline (%d events)", EventJobRulesInjected, len(events))
	}
}

// TestResumeDoesNotReinjectRules: a continuation is NOT given the rules again — the
// session it continues already carries them (design §一.3) — so neither the resumed
// request nor its argv/template contains the section.
func TestResumeDoesNotReinjectRules(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	s := newRuleResumeService(t, root, map[string]string{"house-rules": "NEVER push."})

	src := submitSourceCancel(t, s, JobRequest{
		ProjectKey: "self", Agent: "claude", Runner: "local",
		Prompt: "remember 42", Cwd: ".", TimeoutSec: 30,
	})
	if !strings.Contains(promptOf(t, src), rulesPromptHeader) {
		t.Fatalf("setup: the source job carries no injected rules:\n%s", promptOf(t, src))
	}
	if src.SessionID == "" {
		t.Fatal("setup: the claude source has no session id to resume")
	}

	resumed, err := s.ResumeJob(src.ID, "what number", "", "caller-7")
	if err != nil {
		t.Fatalf("ResumeJob: %v", err)
	}
	t.Cleanup(func() { _ = s.Cancel(resumed.ID); s.Wait(resumed.ID) })
	if strings.Contains(resumed.RequestJSON, rulesPromptHeader) ||
		strings.Contains(resumed.RequestJSON, rulesPromptEnd) {
		t.Fatalf("the resumed request must not be re-injected with rules:\n%s", resumed.RequestJSON)
	}
}

// TestRerunReresolvesRules: a rerun re-reads the CURRENT rules — the version recorded
// on the source row is not replayed — so editing a rule changes what the next run is
// told to obey (design §一.3).
func TestRerunReresolvesRules(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	lib := map[string]string{"house-rules": "FIRST-VERSION"}
	s, _ := newRuleService(t, root, nil, lib)

	src := submitAndWait(t, s, JobRequest{
		ProjectKey: "self", Agent: "ok", Runner: "local",
		Cwd: ".", Prompt: "x", TimeoutSec: 30, Rules: []string{"house-rules"},
	})
	if src.Status != StatusDone {
		t.Fatalf("source status = %s (err=%s)", src.Status, src.Error)
	}
	if !strings.Contains(promptOf(t, src), "FIRST-VERSION") {
		t.Fatalf("setup: source prompt:\n%s", promptOf(t, src))
	}

	lib["house-rules"] = "SECOND-VERSION"
	rerun, err := s.RebuildJob(src.ID, RebuildOverrides{}, "caller-1", "127.0.0.1")
	if err != nil {
		t.Fatalf("RebuildJob: %v", err)
	}
	t.Cleanup(func() { _ = s.Cancel(rerun.ID); s.Wait(rerun.ID) })
	rec, ok, err := s.meta.GetJob(rerun.ID)
	if err != nil || !ok {
		t.Fatalf("GetJob(%s): ok=%v err=%v", rerun.ID, ok, err)
	}
	row := fromRecord(rec)
	if strings.Contains(row.RequestJSON, "FIRST-VERSION") {
		t.Fatalf("the rerun replayed the OLD rules text:\n%s", row.RequestJSON)
	}
	if !strings.Contains(row.RequestJSON, "SECOND-VERSION") {
		t.Fatalf("the rerun did not re-read the rule:\n%s", row.RequestJSON)
	}
	if len(row.Rules) != 1 || row.Rules[0].SHA256 != ruleSHA("SECOND-VERSION") {
		t.Fatalf("rerun row rules = %+v, want house-rules@%s", row.Rules, ruleSHA("SECOND-VERSION"))
	}
}

// newRuleResumeService is the resume harness (newResumeRunnableService, resume_test.go)
// plus a rule library and a deployment-wide binding, so a continuation's injected (or
// deliberately NOT injected) rules are assertable.
func newRuleResumeService(t *testing.T, root string, rules map[string]string) *Service {
	t.Helper()
	cfg := &config.Config{
		Server:  config.ServerConfig{Rules: []string{"house-rules"}},
		Storage: config.StorageConfig{Root: filepath.Join(root, "data")},
		Projects: map[string]config.ProjectConfig{
			"self": {
				HostPath:       root,
				AllowedAgents:  []string{"claude", agent.ExecAgentKey},
				AllowedRunners: []string{"local"},
				AllowExec:      true, // resume submits an exec job
			},
		},
		Agents: map[string]config.AgentConfig{
			// The command stays literal ("claude") so the resumed argv keeps its real
			// shape; the source job is cancelled before it could ever execute.
			"claude": {Type: agent.TypeCLIAgent, Command: "claude", Args: []string{"-p", "{{prompt}}"}},
		},
	}
	s := newServiceFromCfg(t, root, cfg)
	s.SetRuleLibrary(newStubRules(rules))
	return s
}
