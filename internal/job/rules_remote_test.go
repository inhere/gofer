package job

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/runner"
	"github.com/inhere/gofer/internal/tracker"
)

// newRemoteRuleService is the rule harness with a configured ws-worker runner
// ("remote-w1") whose execution is the given stub — enough to drive Submit through the
// remote branch and inspect the Forward it hands over.
func newRemoteRuleService(t *testing.T, root string, cfgMut func(*config.Config), rules map[string]string, stub *stubWorkerRunner) *Service {
	t.Helper()
	extra := map[string]runner.Runner{"remote-w1": stub}
	s, _ := newSkillServiceRunners(t, root, func(cfg *config.Config) {
		cfg.Runners = map[string]config.RunnerConfig{"remote-w1": {Type: "worker", WorkerID: "w1"}}
		p := cfg.Projects["self"]
		p.AllowedRunners = []string{"local", "remote-w1"}
		cfg.Projects["self"] = p
		if cfgMut != nil {
			cfgMut(cfg)
		}
		cfg.Server.Language = "zh-CN"
	}, extra)
	s.SetRuleLibrary(newStubRules(rules))
	return s
}

// TestRemoteWorkerRulesRenderLibraryOnlyOnHub (gofer-n6qr): a job dispatched to a
// ws-worker must NOT have the hub read its OWN project checkout's `.gofer/RULES.md` or
// tracker prime into the prompt — those belong to the worker's checkout. The hub renders
// the rule-library binding only and marks the Forward so the worker adds its local
// sources (v35). Before this change the hub read its own files and the Forward carried
// no pending marker.
func TestRemoteWorkerRulesRenderLibraryOnlyOnHub(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	projDir := filepath.Join(root, "work")
	if err := os.MkdirAll(filepath.Join(projDir, ".gofer"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projDir, filepath.FromSlash(projectRulesFile)), []byte("SERVER-RULES-TEXT\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	store, _, err := tracker.Init(projDir, "sample", true)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpdateMemories(func(_ []tracker.Memory) ([]tracker.Memory, error) {
		return []tracker.Memory{
			{Key: "server-mem", Content: "SERVER-TRACKER-MEMORY", UpdatedAt: tracker.Now(), MemoryMeta: tracker.MemoryMeta{Kind: tracker.MemoryKindRule}},
		}, nil
	}); err != nil {
		t.Fatal(err)
	}

	stub := &stubWorkerRunner{}
	s := newRemoteRuleService(t, root, nil, map[string]string{"house-rules": "HOUSE-RULE-TEXT"}, stub)
	final := submitAndWait(t, s, JobRequest{
		ProjectKey: "self", Agent: "ok", Runner: "remote-w1",
		Cwd: ".", Prompt: "do the thing", TimeoutSec: 30,
		Rules:         []string{"house-rules"},
		PrimeKeywords: []string{"server-mem"},
	})
	if final.Status != StatusDone {
		t.Fatalf("job status = %s (err=%s)", final.Status, final.Error)
	}
	fwd := stub.gotForward
	if fwd == nil {
		t.Fatal("the stub worker runner received no Forward")
	}
	for _, leaked := range []string{"SERVER-RULES-TEXT", "SERVER-TRACKER-MEMORY", "### project:self", "### tracker-prime"} {
		if strings.Contains(fwd.Prompt, leaked) {
			t.Fatalf("the hub leaked its own checkout's rules (%q) into the worker Forward:\n%s", leaked, fwd.Prompt)
		}
	}
	if !strings.Contains(fwd.Prompt, "HOUSE-RULE-TEXT") {
		t.Fatalf("the hub did not render the library rule into the Forward prompt:\n%s", fwd.Prompt)
	}
	for _, leaked := range []string{"SERVER-RULES-TEXT", "SERVER-TRACKER-MEMORY"} {
		if strings.Contains(promptOf(t, final), leaked) {
			t.Fatalf("the hub stored its own checkout's rules (%q) in request_json:\n%s", leaked, promptOf(t, final))
		}
	}
	if !fwd.RulesProjectPending {
		t.Fatal("Forward.RulesProjectPending = false, want the worker to read its own project rules")
	}
	if fwd.RulesMaxBytes != s.config().EffectiveRulesMaxBytes() {
		t.Fatalf("Forward.RulesMaxBytes = %d, want %d", fwd.RulesMaxBytes, s.config().EffectiveRulesMaxBytes())
	}
	if len(fwd.Rules) != 1 || fwd.Rules[0].Name != "house-rules" || fwd.Rules[0].Bytes != len("HOUSE-RULE-TEXT") {
		t.Fatalf("Forward.Rules = %+v, want house-rules with its byte count", fwd.Rules)
	}
	if len(final.Rules) != 1 || final.Rules[0].Name != "house-rules" {
		t.Fatalf("hub row rules = %+v, want the library rule until the worker reports", final.Rules)
	}
}

// TestRemoteWorkerRulesNoLibraryStillPending: with no bound library rule the hub renders
// no section at all, yet still marks the Forward pending so the worker can render one
// from its own `.gofer/RULES.md` / tracker.
func TestRemoteWorkerRulesNoLibraryStillPending(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	stub := &stubWorkerRunner{}
	s := newRemoteRuleService(t, root, nil, nil, stub)
	final := submitAndWait(t, s, JobRequest{
		ProjectKey: "self", Agent: "ok", Runner: "remote-w1",
		Cwd: ".", Prompt: "do the thing", TimeoutSec: 30,
	})
	if final.Status != StatusDone {
		t.Fatalf("job status = %s (err=%s)", final.Status, final.Error)
	}
	fwd := stub.gotForward
	if fwd == nil {
		t.Fatal("the stub worker runner received no Forward")
	}
	if !fwd.RulesProjectPending {
		t.Fatal("Forward.RulesProjectPending = false with no library rule, want true")
	}
	if len(fwd.Rules) != 0 {
		t.Fatalf("Forward.Rules = %+v, want none", fwd.Rules)
	}
	if hasRulesSection(fwd.Prompt) {
		t.Fatalf("hub rendered a rules section with no library rule:\n%s", fwd.Prompt)
	}
}

// workerPendingRuleRequest builds the request a v35 worker receives from the hub: the
// library rules already rendered into the prompt, the library refs + cap beside them,
// and RulesResolved so the hub-composed sections are not appended twice.
func workerPendingRuleRequest(prompt string, lib map[string]string, names []string, maxBytes int) JobRequest {
	refs := make([]RuleRef, 0, len(names))
	bodies := make(map[string]string, len(names))
	for _, name := range names {
		body := lib[name]
		refs = append(refs, RuleRef{Name: name, SHA256: ruleSHA(body), Bytes: len(body)})
		bodies[name] = body
	}
	lang := i18n.ZhCN
	if len(refs) > 0 {
		prompt = renderRulesSectionHinted(lang, selfResultHintBoth, false, refs, bodies) + prompt
	}
	return JobRequest{
		ProjectKey: "self", Agent: "ok", Runner: "local",
		Cwd: ".", Prompt: prompt, TimeoutSec: 30,
		RulesResolved:       true,
		RulesProjectPending: true,
		RulesBase:           refs,
		RulesMaxBytes:       maxBytes,
	}
}

// TestWorkerPendingRulesReadsOwnCheckout (gofer-n6qr): on the WORKER side the pending
// dispatch adds the worker's OWN `.gofer/RULES.md` and its OWN tracker prime into the
// same rules section, after the library rules and in the order a local job uses.
func TestWorkerPendingRulesReadsOwnCheckout(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	projDir := filepath.Join(root, "work")
	if err := os.MkdirAll(filepath.Join(projDir, ".gofer"), 0o755); err != nil {
		t.Fatal(err)
	}
	repoRule := "---\ndescription: worker conventions\n---\n\nWORKER-RULES-TEXT\n"
	if err := os.WriteFile(filepath.Join(projDir, filepath.FromSlash(projectRulesFile)), []byte(repoRule), 0o644); err != nil {
		t.Fatal(err)
	}
	store, _, err := tracker.Init(projDir, "sample", true)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpdateMemories(func(_ []tracker.Memory) ([]tracker.Memory, error) {
		return []tracker.Memory{
			{Key: "worker-mem", Content: "WORKER-TRACKER-MEMORY", UpdatedAt: tracker.Now(), MemoryMeta: tracker.MemoryMeta{Kind: tracker.MemoryKindRule}},
		}, nil
	}); err != nil {
		t.Fatal(err)
	}
	lib := map[string]string{"house-rules": "HOUSE-RULE-TEXT"}
	s, _ := newRuleService(t, root, func(c *config.Config) { c.Server.Language = "zh-CN" }, lib)

	req := workerPendingRuleRequest("do the thing", lib, []string{"house-rules"}, 16384)
	req.PrimeKeywords = []string{"worker-mem"}
	final := submitAndWait(t, s, req)
	if final.Status != StatusDone {
		t.Fatalf("job status = %s (err=%s)", final.Status, final.Error)
	}
	executed := executedPromptOf(t, final)
	if got := strings.Count(executed, rulesPromptHeader); got != 1 {
		t.Fatalf("prompt has %d rules headers, want exactly one merged section:\n%s", got, executed)
	}
	for _, want := range []string{"HOUSE-RULE-TEXT", "WORKER-RULES-TEXT", "WORKER-TRACKER-MEMORY", "### house-rules", "### project:self", "### tracker-prime"} {
		if !strings.Contains(executed, want) {
			t.Fatalf("worker prompt is missing %q:\n%s", want, executed)
		}
	}
	libAt := strings.Index(executed, "### house-rules")
	projAt := strings.Index(executed, "### project:self")
	trackAt := strings.Index(executed, "### tracker-prime")
	endAt := strings.Index(executed, rulesPromptEnd)
	if !(libAt >= 0 && libAt < projAt && projAt < trackAt && trackAt < endAt) {
		t.Fatalf("rule order must be library → project → tracker prime (lib@%d proj@%d track@%d end@%d):\n%s",
			libAt, projAt, trackAt, endAt, executed)
	}
	if strings.Contains(executed, "worker conventions") {
		t.Fatalf("project rule frontmatter leaked into the prompt:\n%s", executed)
	}
	// The row records the full injected set: library rule (from the dispatch), the
	// worker's project file (its own sha256) and the tracker prime.
	if len(final.Rules) != 3 {
		t.Fatalf("row rules = %+v, want house-rules + project:self + tracker-prime", final.Rules)
	}
	if final.Rules[0].Name != "house-rules" || final.Rules[0].SHA256 != ruleSHA("HOUSE-RULE-TEXT") {
		t.Fatalf("row rules[0] = %+v, want the hub library rule", final.Rules[0])
	}
	if final.Rules[1].Name != "project:self" || final.Rules[1].SHA256 != ruleSHA(repoRule) {
		t.Fatalf("row rules[1] = %+v, want project:self@%s", final.Rules[1], ruleSHA(repoRule))
	}
	if final.Rules[2].Name != "tracker-prime" || len(final.Rules[2].SHA256) != 64 {
		t.Fatalf("row rules[2] = %+v, want tracker-prime@sha", final.Rules[2])
	}
	if row := fromRecord(mustJobRecord(t, s, final.ID)); len(row.Rules) != 3 || row.Rules[0].Bytes != 0 {
		t.Fatalf("persisted row rules = %+v, want the 3 refs without Bytes", row.Rules)
	}
}

// TestWorkerPendingRulesWithoutLibrarySection: the hub rendered no library section (no
// bound rule), so with no rulesBase the worker renders the WHOLE section from its local
// rules — same header/hints as a local job.
func TestWorkerPendingRulesWithoutLibrarySection(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	projDir := filepath.Join(root, "work")
	if err := os.MkdirAll(filepath.Join(projDir, ".gofer"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projDir, filepath.FromSlash(projectRulesFile)), []byte("WORKER-ONLY-RULE\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s, _ := newRuleService(t, root, func(c *config.Config) { c.Server.Language = "zh-CN" }, nil)
	final := submitAndWait(t, s, workerPendingRuleRequest("do the thing", nil, nil, 16384))
	if final.Status != StatusDone {
		t.Fatalf("job status = %s (err=%s)", final.Status, final.Error)
	}
	executed := executedPromptOf(t, final)
	if !strings.HasPrefix(executed, rulesPromptHeader) || !strings.Contains(executed, "### project:self") || !strings.Contains(executed, "WORKER-ONLY-RULE") {
		t.Fatalf("worker did not render its local rules section:\n%s", executed)
	}
	if len(final.Rules) != 1 || final.Rules[0].Name != "project:self" {
		t.Fatalf("row rules = %+v, want only project:self", final.Rules)
	}
}

// TestWorkerPendingRulesDefaultProjectUsesWorkerWorkspace: a dispatch for the node-local
// `default` project must read the WORKER's workspace checkout, not any server path.
func TestWorkerPendingRulesDefaultProjectUsesWorkerWorkspace(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	workspace := filepath.Join(root, "worker-workspace")
	if err := os.MkdirAll(filepath.Join(workspace, ".gofer"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workspace, filepath.FromSlash(projectRulesFile)), []byte("WORKSPACE-RULES-TEXT\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfgMut := func(cfg *config.Config) {
		cfg.Server.Language = "zh-CN"
		cfg.Projects[config.DefaultProjectKey] = config.ProjectConfig{
			HostPath:       workspace,
			AllowedAgents:  []string{"ok"},
			AllowedRunners: []string{"local"},
		}
	}
	s, _ := newRuleService(t, root, cfgMut, nil)
	req := workerPendingRuleRequest("do the thing", nil, nil, 16384)
	req.ProjectKey = config.DefaultProjectKey
	final := submitAndWait(t, s, req)
	if final.Status != StatusDone {
		t.Fatalf("job status = %s (err=%s)", final.Status, final.Error)
	}
	executed := executedPromptOf(t, final)
	if !strings.Contains(executed, "### project:default") || !strings.Contains(executed, "WORKSPACE-RULES-TEXT") {
		t.Fatalf("default project dispatch did not read the worker workspace rules:\n%s", executed)
	}
}

// TestWorkerPendingRulesMatchesLocalSection: the merged section is byte-for-byte the one
// a local job of the same checkout gets (same header/hints, same order, same bodies).
func TestWorkerPendingRulesMatchesLocalSection(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	projDir := filepath.Join(root, "work")
	if err := os.MkdirAll(filepath.Join(projDir, ".gofer"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projDir, filepath.FromSlash(projectRulesFile)), []byte("LOCAL-PROJECT-RULE\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	store, _, err := tracker.Init(projDir, "sample", true)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpdateMemories(func(_ []tracker.Memory) ([]tracker.Memory, error) {
		return []tracker.Memory{
			{Key: "local-mem", Content: "LOCAL-TRACKER-MEMORY", UpdatedAt: tracker.Now(), MemoryMeta: tracker.MemoryMeta{Kind: tracker.MemoryKindRule}},
		}, nil
	}); err != nil {
		t.Fatal(err)
	}
	lib := map[string]string{"house-rules": "HOUSE-RULE-TEXT"}
	s, _ := newRuleService(t, root, func(c *config.Config) { c.Server.Language = "zh-CN" }, lib)

	// Local job: the same service resolves library + project + tracker itself.
	local := submitAndWait(t, s, JobRequest{
		ProjectKey: "self", Agent: "ok", Runner: "local",
		Cwd: ".", Prompt: "do the thing", TimeoutSec: 30,
		Rules:         []string{"house-rules"},
		PrimeKeywords: []string{"local-mem"},
	})
	if local.Status != StatusDone {
		t.Fatalf("local job status = %s (err=%s)", local.Status, local.Error)
	}
	// Worker pending job: the library section comes from the hub, the worker adds the
	// local sources.
	req := workerPendingRuleRequest("do the thing", lib, []string{"house-rules"}, 16384)
	req.PrimeKeywords = []string{"local-mem"}
	pending := submitAndWait(t, s, req)
	if pending.Status != StatusDone {
		t.Fatalf("pending job status = %s (err=%s)", pending.Status, pending.Error)
	}
	localPrompt := executedPromptOf(t, local)
	pendingPrompt := executedPromptOf(t, pending)
	sectionOf := func(prompt string) string {
		end := strings.Index(prompt, rulesPromptEnd)
		if end < 0 {
			t.Fatalf("no rules end marker in:\n%s", prompt)
		}
		return prompt[:end+len(rulesPromptEnd)]
	}
	if got, want := sectionOf(pendingPrompt), sectionOf(localPrompt); got != want {
		t.Fatalf("worker-merged rules section differs from the local one:\n--- worker ---\n%s\n--- local ---\n%s", got, want)
	}
}

// TestWorkerPendingRulesShareTheHubCap: the total cap the hub sent (server.rules_max_bytes)
// covers library rules + the worker's local ones; over it the worker's Submit is rejected
// naming the limit and the largest rule, exactly like a local over-limit submit.
func TestWorkerPendingRulesShareTheHubCap(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	projDir := filepath.Join(root, "work")
	if err := os.MkdirAll(filepath.Join(projDir, ".gofer"), 0o755); err != nil {
		t.Fatal(err)
	}
	// 40 bytes of project rule; the hub sends a 64-byte cap with a 40-byte library rule.
	if err := os.WriteFile(filepath.Join(projDir, filepath.FromSlash(projectRulesFile)), []byte(strings.Repeat("p", 40)), 0o644); err != nil {
		t.Fatal(err)
	}
	lib := map[string]string{"house-rules": strings.Repeat("h", 40)}
	s, _ := newRuleService(t, root, func(c *config.Config) { c.Server.Language = "zh-CN" }, lib)

	req := workerPendingRuleRequest("do the thing", lib, []string{"house-rules"}, 64)
	_, err := s.Submit(req)
	if err == nil {
		t.Fatal("a worker rule set over the hub's cap must be rejected")
	}
	msg := err.Error()
	for _, want := range []string{"rules_max_bytes", "64", "80", "house-rules", "40 bytes", "project:self"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("rejection %q must mention %q", msg, want)
		}
	}
	// Under a cap that fits (the worker's own config default applies when the dispatch
	// carries none) the same request runs.
	req.RulesMaxBytes = 0
	final := submitAndWait(t, s, req)
	if final.Status != StatusDone {
		t.Fatalf("under the default cap the job must run, status = %s (err=%s)", final.Status, final.Error)
	}
}

// TestDefaultProjectDispatchedToWorkerReadsWorkerWorkspace (gofer-n6qr): the node-local
// `default` project is forwarded to the worker, whose workspace checkout supplies the
// `.gofer/RULES.md` — the hub's own workspace file never reaches the job.
func TestDefaultProjectDispatchedToWorkerReadsWorkerWorkspace(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	hubWorkspace := filepath.Join(root, "hub-workspace")
	workerWorkspace := filepath.Join(root, "worker-workspace")
	for _, d := range []struct{ dir, body string }{
		{hubWorkspace, "SERVER-WORKSPACE-RULE\n"},
		{workerWorkspace, "WORKER-WORKSPACE-RULE\n"},
	} {
		if err := os.MkdirAll(filepath.Join(d.dir, ".gofer"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d.dir, filepath.FromSlash(projectRulesFile)), []byte(d.body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	stub := &stubWorkerRunner{}
	hubSvc := newRemoteRuleService(t, root, func(cfg *config.Config) {
		cfg.Projects[config.DefaultProjectKey] = config.ProjectConfig{
			HostPath:       hubWorkspace,
			AllowedAgents:  []string{"ok"},
			AllowedRunners: []string{"remote-w1"},
		}
	}, nil, stub)
	res, err := hubSvc.Submit(JobRequest{
		ProjectKey: config.DefaultProjectKey, Agent: "ok", Runner: "remote-w1",
		Cwd: ".", Prompt: "do the thing", TimeoutSec: 30,
	})
	if err != nil {
		t.Fatalf("hub Submit: %v", err)
	}
	if _, ok := hubSvc.Wait(res.ID); !ok {
		t.Fatal("hub job not found")
	}
	fwd := stub.gotForward
	if fwd == nil || !fwd.RulesProjectPending {
		t.Fatalf("Forward = %+v, want RulesProjectPending", fwd)
	}
	if strings.Contains(fwd.Prompt, "SERVER-WORKSPACE-RULE") {
		t.Fatalf("hub sent its own workspace rules to the worker:\n%s", fwd.Prompt)
	}

	workerSvc, _ := newRuleService(t, t.TempDir(), func(cfg *config.Config) {
		cfg.Server.Language = "zh-CN"
		cfg.Projects[config.DefaultProjectKey] = config.ProjectConfig{
			HostPath:       workerWorkspace,
			AllowedAgents:  []string{"ok"},
			AllowedRunners: []string{"local"},
		}
	}, nil)
	final := submitAndWait(t, workerSvc, JobRequest{
		ProjectKey: config.DefaultProjectKey, Agent: "ok", Runner: "local",
		Cwd: ".", Prompt: fwd.Prompt, TimeoutSec: 30,
		RulesResolved:       true,
		RulesProjectPending: fwd.RulesProjectPending,
		RulesBase:           RuleRefsFromWire(fwd.Rules),
		RulesMaxBytes:       fwd.RulesMaxBytes,
	})
	if final.Status != StatusDone {
		t.Fatalf("worker job status = %s (err=%s)", final.Status, final.Error)
	}
	executed := executedPromptOf(t, final)
	if !strings.Contains(executed, "WORKER-WORKSPACE-RULE") || !strings.Contains(executed, "### project:default") {
		t.Fatalf("worker did not read its workspace default project rules:\n%s", executed)
	}
	if strings.Contains(executed, "SERVER-WORKSPACE-RULE") {
		t.Fatalf("hub workspace rules leaked into the worker prompt:\n%s", executed)
	}
}

// TestLocalRulesUnchanged: a local job still reads its own checkout's `.gofer/RULES.md`
// AND tracker prime, and its Forward-free path is unchanged by the worker split.
func TestLocalRulesUnchanged(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	projDir := filepath.Join(root, "work")
	if err := os.MkdirAll(filepath.Join(projDir, ".gofer"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projDir, filepath.FromSlash(projectRulesFile)), []byte("LOCAL-RULES-TEXT\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s, _ := newRuleService(t, root, func(c *config.Config) { c.Server.Language = "zh-CN" }, map[string]string{"house-rules": "HOUSE-RULE-TEXT"})
	final := submitAndWait(t, s, JobRequest{
		ProjectKey: "self", Agent: "ok", Runner: "local",
		Cwd: ".", Prompt: "do the thing", TimeoutSec: 30,
		Rules: []string{"house-rules"},
	})
	if final.Status != StatusDone {
		t.Fatalf("job status = %s (err=%s)", final.Status, final.Error)
	}
	prompt := executedPromptOf(t, final)
	for _, want := range []string{"### house-rules", "### project:self", "LOCAL-RULES-TEXT"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("local job prompt is missing %q:\n%s", want, prompt)
		}
	}
	if len(final.Rules) < 2 || final.Rules[0].Name != "house-rules" || final.Rules[1].Name != "project:self" {
		t.Fatalf("local row rules = %+v, want library then project", final.Rules)
	}
}

// mustJobRecord loads a job's persisted record for a view-level assertion.
func mustJobRecord(t *testing.T, s *Service, id string) jobstore.JobRecord {
	t.Helper()
	rec, ok, err := s.meta.GetJob(id)
	if err != nil || !ok {
		t.Fatalf("GetJob(%s): ok=%v err=%v", id, ok, err)
	}
	return rec
}
