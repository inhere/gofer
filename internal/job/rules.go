package job

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/inhere/gofer/internal/agent"
	"github.com/inhere/gofer/internal/config"
	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/tracker"
	"github.com/inhere/gofer/internal/util"
)

// rules.go is JOB-06①'s job-side half: a rule is a short, MANDATORY piece of
// discipline the server owns and injects at the top of the job's prompt — unlike a
// skill (skills.go), which is optional reading material the agent may open.
//
//   - Resolution happens ONCE, in Submit, from the same config snapshot as every
//     other admitted value (the four-level union + the project's `.gofer/RULES.md`).
//   - The TEXT is injected into req.Prompt here, at submit, so it rides request_json
//     (auditable: "what exactly was this agent told to obey?"), the Forward and the
//     executing machine alike — no new wire field, and every agent (claude, codex,
//     omp, acp…) sees the same section in the same place (design 决策 1: not
//     SystemInject, which only two agents have).
//   - The section is rendered by the SUBMITTING machine for every job, including a
//     remote one: the receiving gofer keeps a prompt that already carries the section
//     (hasRulesSection) and never re-decides it. A rerun (RebuildJob) drops the stale
//     section so the CURRENT rules are re-read.
//   - The skills manifest is inserted AFTER this section, never above it: rules are
//     the frame, the skills list is content (see insertSkillsManifest).
//
// The library itself lives behind RuleLibrary — this package never imports
// internal/rule (G022).

const (
	// rulesPromptHeader opens the injected section. It is a fixed literal because the
	// machine that later inserts the skills manifest recognises it STRUCTURALLY (a
	// prefix match, no markdown parsing) — and because a human reading request_json
	// should see at a glance where gofer's rules start.
	rulesPromptHeader = "## 必须遵守的规则（gofer 注入，优先于本任务的其它说明）"
	// rulesPromptEnd closes the section. It is an HTML comment so it renders as
	// nothing in every markdown viewer while staying a line we can find byte-exactly.
	rulesPromptEnd = "<!-- gofer:rules-end -->"
	// projectRulesFile is the repository-local rule file (design §一.2): a project's
	// own discipline travels with the checkout (reviewed in the same PR as the code it
	// constrains) and needs no registration. It is read from THIS machine's view of the
	// project root (G002).
	projectRulesFile     = ".gofer/RULES.md"
	trackerPrimeRuleName = "tracker-prime"
	// ProjectRulePrefix names that auto-included rule: `project:<key>`.
	ProjectRulePrefix = "project:"
	// ruleUnreachable is the job.rules_skipped reason for a project file this machine
	// could not read (a worker's tree from the hub's point of view, a permissions
	// problem). The job still runs: a rule this machine cannot see is not a reason to
	// refuse work it can do.
	ruleUnreachable = "project_file_unreachable"
	// rulesLargestShown is how many offenders the over-limit error names. Three is
	// enough to point at the problem rule without turning the 400 into a wall of text.
	rulesLargestShown = 3
)

// RuleRef is one rule as a job RECORDS it: the name plus the sha256 of the text that
// was injected. It is what `job show` / the web detail prints and what makes "which
// version of house-rules did this run carry?" answerable after the library changed.
type RuleRef struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256,omitempty"`
}

// RuleInfo is what the job package needs to know about one library entry: the digest
// the row records. The text is fetched separately (RuleLibrary.Body) because only the
// resolving machine needs the bytes.
type RuleInfo struct {
	Name        string
	Description string
	SHA256      string
	Size        int64
}

// RuleLibrary is the server's rule asset library as this package needs it.
// *rule.Store-backed adapter is wired at assemble time (core.Build).
type RuleLibrary interface {
	// Get returns one entry's metadata; ok=false means the name is unknown (a submit
	// naming it is rejected rather than run without its rules).
	Get(name string) (RuleInfo, bool)
	// Body returns the text to INJECT: the rule file with its frontmatter stripped.
	Body(name string) (string, error)
}

// SetRuleLibrary installs the rule-library seam. Without one, a job that binds a rule
// fails validation with an explanation instead of running without it.
func (s *Service) SetRuleLibrary(l RuleLibrary) { s.rules = l }

// resolveRules expands the binding levels into the job's final rule set, IN PLACE on
// the request: the union (config.EffectiveRules), the project's `.gofer/RULES.md`,
// the size cap, and the rendered section prepended to req.Prompt.
//
// It runs in Submit BEFORE validate, so an unknown rule name or an over-limit set is
// a rejected submit that creates nothing.
func (s *Service) resolveRules(cfg *config.Config, req *JobRequest, _ bool) error {
	if req.RulesResolved {
		// A resume (the session already carries the rules) or a job re-entering from
		// the machine the hub dispatched to (its prompt already carries the section):
		// nothing to decide here.
		return nil
	}
	if hasRulesSection(req.Prompt) {
		// The prompt already opens with an injected section but this request names no
		// rules of its own: it came from another gofer that already decided (a
		// peer-http re-submit of this hub's own prompt). Keep that decision — replacing
		// it would drop the discipline the submitting side chose.
		if len(req.Rules) == 0 {
			return nil
		}
		// A rerun of a persisted request DOES carry its names: drop the stale section
		// (RebuildJob also strips it) and render the current rules below.
		req.Prompt = stripRulesSection(req.Prompt)
	}

	agentType := ""
	if ac, ok := agent.ResolveAgent(cfg, req.Agent); ok {
		agentType = ac.Type
	}
	names := cfg.EffectiveRules(req.ProjectKey, req.Agent, req.Rules, req.NoRules, agentType)
	if len(names) > 0 && s.rules == nil {
		return fmt.Errorf("%w: rules are not available on this server", ErrInvalidRequest)
	}

	refs := make([]RuleRef, 0, util.CapSum(len(names), 1))
	bodies := make(map[string]string, util.CapSum(len(names), 1))
	var total int64
	for _, name := range names {
		info, ok := s.rules.Get(name)
		if !ok {
			return fmt.Errorf("%w: unknown rule %q", ErrInvalidRequest, name)
		}
		body, err := s.rules.Body(name)
		if err != nil {
			return fmt.Errorf("%w: read rule %q: %s", ErrInvalidRequest, name, err.Error())
		}
		refs = append(refs, RuleRef{Name: name, SHA256: info.SHA256})
		bodies[name] = body
		total += int64(len(body))
	}

	// The repository's own file, AFTER the bound rules (design §一.2). It is one more
	// rule, named `project:<key>`; a directory without one contributes nothing (the
	// common case), and a file this machine cannot read is skipped with an event
	// rather than failing a job that can still run.
	if proj, ok := cfg.Projects[req.ProjectKey]; ok && strings.TrimSpace(req.ProjectKey) != "" {
		projectRoot := cfg.ExecPath(proj)
		p := filepath.Join(projectRoot, filepath.FromSlash(projectRulesFile))
		data, err := os.ReadFile(p)
		switch {
		case err == nil && len(bytes.TrimSpace(data)) > 0:
			name := ProjectRulePrefix + req.ProjectKey
			body := ruleBodyOf(data)
			sum := sha256.Sum256(data)
			refs = append(refs, RuleRef{Name: name, SHA256: hex.EncodeToString(sum[:])})
			bodies[name] = body
			total += int64(len(body))
		case err != nil && !errors.Is(err, os.ErrNotExist):
			req.rulesSkipped = ruleUnreachable
		}
		if !req.NoRules && agentType != "exec" {
			cwd := filepath.Join(projectRoot, req.Cwd)
			if filepath.IsAbs(req.Cwd) {
				cwd = req.Cwd
			}
			// gofer-krzy: which tracker the injected rules speak for is a project decision
			// (projects.<key>.tracker_prime), and inside it the memories are selected by the
			// job's cwd.
			// gofer-11tz: on top of the cwd they are ranked by the TASK — the dispatcher's
			// --prime-keywords plus the job's own title and prompt head.
			sel := tracker.NewPrimeSelection(req.PrimeKeywords, req.Title, req.Prompt)
			body, ok := s.trackerPrime(proj, req.ProjectKey, req.Agent, cwd, sel, i18n.Resolve(i18n.Lang(req.Language)))
			if ok {
				sum := sha256.Sum256([]byte(body))
				refs = append(refs, RuleRef{Name: trackerPrimeRuleName, SHA256: hex.EncodeToString(sum[:])})
				bodies[trackerPrimeRuleName] = body
				total += int64(len(body))
			}
		}
	}
	if len(refs) == 0 {
		return nil
	}

	limit := int64(cfg.EffectiveRulesMaxBytes())
	if total > limit {
		return fmt.Errorf("%w: rules total %d bytes, over server.rules_max_bytes (%d); largest: %s",
			ErrInvalidRequest, total, limit, largestRules(bodies))
	}

	req.Prompt = renderRulesSectionHinted(promptLanguage(cfg, req), selfResultHintKey(*req), req.ScheduleID != "", refs, bodies) + req.Prompt
	req.ruleRefs = refs
	req.ruleBytes = int(total)
	return nil
}

// renderRulesSection renders the fixed section: the header, one `### <name>` per
// rule with its body, and the end marker. bodies is keyed by name because the
// project file's name (project:<key>) is derived here rather than resolved from the
// library.
func renderRulesSection(refs []RuleRef, bodies map[string]string) string {
	return renderRulesSectionIn(i18n.Default, refs, bodies)
}

func renderRulesSectionIn(lang i18n.Lang, refs []RuleRef, bodies map[string]string) string {
	return renderRulesSectionHinted(lang, selfResultHintBoth, false, refs, bodies)
}

// The two self-report hints: gofer's MCP tool (where gofer injects a surface carrying
// gofer_submit_result) and both ways (every other job — see selfResultHintKey).
const (
	selfResultHintBoth = "prime.rules.result_hint"
	selfResultHintMCP  = "prime.rules.result_hint_mcp"
	// selfResultHintSkip follows either hint on a schedule-started job: the general hint
	// lists only the four decisions every job may report, and an agent without the gofer
	// MCP surface never sees gofer_submit_result's own description of skip.
	selfResultHintSkip = "prime.rules.result_hint_skip"
)

// selfResultHintKey picks the self-report hint for req, or "" for no hint at all.
//
// gofer knows which of its OWN job shapes carry gofer_submit_result: the steward's
// narrowed MCP surface and its default-deny credential have neither the tool nor the
// POST route, while a resident ACP session (gofer_ask) and the mailbox session get the
// tool. Every other job is told both ways: gofer itself injects no gofer MCP into an
// ordinary job (the registry name is reserved), yet the agent's own CLI config may
// already declare one — and `gofer job result` works either way, since it authenticates
// with the job's own credential, which every job's environment carries. (An exec job
// never reaches here: it gets no rules section at all.)
func selfResultHintKey(req JobRequest) string {
	switch {
	case req.Steward:
		// Neither way exists: the steward's MCP surface has no gofer_submit_result and its
		// credential is not allowed POST /v1/jobs/{id}/result. It is told nothing rather
		// than something it cannot do.
		return ""
	case req.MailResident, wantsGoferAsk(req):
		return selfResultHintMCP
	}
	return selfResultHintBoth
}

// renderRulesSectionHinted renders the section with the given self-report hint key;
// an empty key leaves the hint out. scheduled adds the skip line after the hint.
func renderRulesSectionHinted(lang i18n.Lang, hintKey string, scheduled bool, refs []RuleRef, bodies map[string]string) string {
	var b strings.Builder
	b.WriteString(i18n.T(lang, "prime.rules.header"))
	b.WriteString("\n")
	// The job-only injection carries the self-report hint; it sits outside the
	// tracker-prime budget on purpose.
	if hintKey != "" {
		b.WriteString(i18n.T(lang, hintKey))
		b.WriteString("\n")
		if scheduled {
			b.WriteString(i18n.T(lang, selfResultHintSkip))
			b.WriteString("\n")
		}
	}
	// Nor may a job end processes by NAME (gofer-opre): `taskkill /IM gofer.exe` or
	// `pkill gofer` kills whatever gofer processes the machine happens to run — the
	// server, a worker, other jobs' runners — not just the one a job meant.
	b.WriteString(i18n.T(lang, "prime.rules.process_hint"))
	b.WriteString("\n\n")
	for _, ref := range refs {
		b.WriteString("### ")
		b.WriteString(ref.Name)
		b.WriteString("\n")
		b.WriteString(bodies[ref.Name])
		b.WriteString("\n\n")
	}
	b.WriteString(rulesPromptEnd)
	b.WriteString("\n\n")
	return b.String()
}

// trackerPrime renders the `tracker-prime` rule for a job running in cwd, for the task
// described by sel: the commit policy, the rules and the memory index of the tracker the
// project's tracker_prime mode points at, scoped to that cwd and ranked by the task (see
// tracker.PrimeRule), then the memories that belong to the whole project and to the
// machine (the project / global scopes), which used to reach sessions only (gofer-opv5).
//
// The body is rendered in the JOB scene (gofer-ptgi): only a rule the task hits, that
// covers the job's cwd or that is tagged for this agent is injected in full — the rest is
// an index line the job can read with `gofer memory show`, because the main session's own
// material (release flow, collaboration conventions…) is not what this job was dispatched
// to follow.
//
// ok=false means "this job gets no tracker-prime section": the mode is off, no
// applicable tracker was found (the default repo mode stops at the job repository's
// top, so a nested checkout is not fed the outer workspace's memories), or the
// tracker cannot be read. A half-initialised tracker (a stray .gofer/tracker without
// its config) is skipped like an unreadable project rules file: the job can still run,
// so it must not be rejected.
func (s *Service) trackerPrime(proj config.ProjectConfig, projectKey, agentName, cwd string, sel tracker.PrimeSelection, lang i18n.Lang) (string, bool) {
	mode := proj.EffectiveTrackerPrime()
	if mode == config.TrackerPrimeOff {
		return "", false
	}
	find := tracker.DiscoverWithinRepo
	if mode == config.TrackerPrimeNearest {
		find = tracker.Discover
	}
	store, err := find(cwd, "")
	if err != nil {
		return "", false
	}
	body, err := store.PrimeRuleWith(tracker.PrimeRuleOptions{Language: lang, Cwd: cwd, Selection: sel, AgentName: agentName, JobScene: true})
	if err != nil {
		return "", false
	}
	return s.appendScopedPrime(store, body, projectKey, agentName, cwd, sel, lang), true
}

// appendScopedPrime adds the 「项目记忆」 and 「全局记忆」 sections to a job's tracker-prime
// body: the server's scoped memories, read from the jobstore directly (a job is
// dispatched by the server, so no HTTP is involved), selected and budgeted exactly like
// the session-opening prime (rule full, the rest as an index, cwd / when.paths and the
// task keywords decide what is worth showing). Best effort: they belong to no tracker, so
// a config that turns prime.scoped_memory off, a service without a metadata store or a
// read failure simply leaves the section out — never a reason to fail a job.
func (s *Service) appendScopedPrime(store *tracker.Store, base, projectKey, agentName, cwd string, sel tracker.PrimeSelection, lang i18n.Lang) string {
	if s.meta == nil {
		return base
	}
	cfg, err := store.ReadConfig()
	if err != nil || !cfg.Prime.ScopedMemoryEnabled() {
		return base
	}
	rel, inRepo := store.CwdRel(cwd)
	opts := tracker.ScopedPrimeOptions{AgentName: agentName, CwdRel: rel, CwdKnown: inRepo, Now: time.Now(),
		SummaryLimit: cfg.Prime.SummaryLimit(), Selection: sel, Language: lang, JobScene: true}
	// The project's own memories first: they are the more specific material, so a tight
	// budget must cut the machine-wide ones instead.
	sections := make([]tracker.ScopedPrimeSection, 0, 2)
	if key := strings.TrimSpace(projectKey); key != "" {
		if rows, err := s.meta.ListScopedMemories(jobstore.ScopedMemoryProject, key, "", nil); err == nil {
			sections = append(sections, tracker.ScopedPrimeSection{Title: i18n.T(lang, "prime.memory.scoped_project_title"), Items: scopedTrackerMemories(rows), LsHint: "gofer memory ls --project " + key})
		}
	}
	if rows, err := s.meta.ListScopedMemories(jobstore.ScopedMemoryGlobal, "", "", nil); err == nil {
		sections = append(sections, tracker.ScopedPrimeSection{Title: i18n.T(lang, "prime.memory.scoped_global_title"), Items: scopedTrackerMemories(rows), LsHint: "gofer memory ls --global"})
	}
	return tracker.AppendScopedPrimeSections(base, opts, sections...)
}

// scopedTrackerMemories converts server-scoped rows to the memory type the prime renderer
// works on. A soft-deleted row is not injected.
func scopedTrackerMemories(rows []jobstore.ScopedMemory) []tracker.Memory {
	out := make([]tracker.Memory, 0, len(rows))
	for _, row := range rows {
		if row.Deleted {
			continue
		}
		out = append(out, tracker.Memory{Key: row.Key, Content: row.Content, Tags: row.Tags,
			UpdatedAt: row.UpdatedAt, By: row.UpdatedBy, MemoryMeta: row.MemoryMeta})
	}
	return out
}

// ruleBodyOf strips an optional frontmatter head from a project rule file, matching
// template.SplitFrontmatter (which the rule package's BodyOf uses) byte for byte: a
// leading `---` block is metadata, everything after it is the rule text. The job
// package must not import internal/rule (G022), so the split lives on both sides.
func ruleBodyOf(raw []byte) string {
	s := strings.TrimLeft(string(raw), " \t\r\n")
	if !strings.HasPrefix(s, "---") {
		return strings.TrimSpace(string(raw))
	}
	s = s[3:]
	i := strings.Index(s, "\n---")
	if i < 0 {
		return strings.TrimSpace(string(raw))
	}
	rest := s[i+4:]
	if j := strings.IndexByte(rest, '\n'); j >= 0 {
		rest = rest[j+1:]
	} else {
		rest = ""
	}
	return strings.TrimSpace(rest)
}

// hasRulesSection reports whether a prompt already opens with an injected rules
// section. It requires BOTH the header and the end marker, so a prompt that merely
// quotes the header (a caller discussing gofer's rules) is not mistaken for one the
// server injected.
func hasRulesSection(prompt string) bool {
	return (strings.HasPrefix(prompt, rulesPromptHeader) || strings.HasPrefix(prompt, i18n.T(i18n.EN, "prime.rules.header"))) && strings.Contains(prompt, rulesPromptEnd)
}

// stripRulesSection removes a leading injected section, returning the prompt the
// caller actually wrote. It is used by a rerun, which must re-read the current rules
// rather than replay the text a previous submit froze into request_json.
func stripRulesSection(prompt string) string {
	body, _ := SplitInjectedRules(prompt)
	return body
}

// SplitInjectedRules separates the section the server injected from the text the
// caller actually wrote: body is the prompt with the section removed, injected is
// the removed section (empty when the prompt carries none).
//
// It exists for the read paths that must show a caller WHAT WAS SENT without
// drowning it in the rules frame (job detail 消息 list, gofer-chd9): the stripped
// body is the caller's own words, and the injected text stays available so the UI
// can offer the full injected text behind a toggle instead of dropping it. Both halves are
// returned byte for byte, so concatenating them reproduces the prompt (modulo the
// newline stripRulesSection trims).
func SplitInjectedRules(prompt string) (body, injected string) {
	if !hasRulesSection(prompt) {
		return prompt, ""
	}
	i := strings.Index(prompt, rulesPromptEnd)
	end := i + len(rulesPromptEnd)
	return strings.TrimLeft(prompt[end:], "\n"), prompt[:end]
}

// insertSkillsManifest places the mounted-skills list (followed by the declared-tools
// section, CFG-16) in the prompt: after the injected rules section when there is one,
// at the very top otherwise. Rules are the frame ("what you must obey"), skills and
// tools are content ("what you may read / use"), so the frame stays first even though
// the manifest is assembled later, by the machine that runs the job
// (skillsPromptPrefix, toolsPromptSection).
func insertSkillsManifest(prompt, manifest string) string {
	if manifest == "" {
		return prompt
	}
	if !hasRulesSection(prompt) {
		return manifest + prompt
	}
	i := strings.Index(prompt, rulesPromptEnd)
	end := i + len(rulesPromptEnd)
	rest := strings.TrimLeft(prompt[end:], "\n")
	return prompt[:end] + "\n\n" + manifest + rest
}

// largestRules names the biggest rules in an over-limit set, largest first (ties
// broken by name), with their byte counts — the operator needs to know WHICH rule to
// shorten, not just that the total was too long.
func largestRules(bodies map[string]string) string {
	type entry struct {
		name string
		size int
	}
	all := make([]entry, 0, len(bodies))
	for name, body := range bodies {
		all = append(all, entry{name: name, size: len(body)})
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].size != all[j].size {
			return all[i].size > all[j].size
		}
		return all[i].name < all[j].name
	})
	if len(all) > rulesLargestShown {
		all = all[:rulesLargestShown]
	}
	parts := make([]string, 0, len(all))
	for _, e := range all {
		parts = append(parts, fmt.Sprintf("%s (%d bytes)", e.name, e.size))
	}
	return strings.Join(parts, ", ")
}
