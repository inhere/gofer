package tracker

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/inhere/gofer/internal/i18n"
)

// memoryViewOptions is the scene a memory list is rendered for.
type memoryViewOptions struct {
	CwdRel   string
	CwdKnown bool
	Now      time.Time
	// AgentName keeps the legacy `agent:<name>` full display of scoped memories.
	AgentName string
	// Stale holds the keys marked 「⚠ 可能过期」 (memory doctor, P3).
	Stale map[string]bool
	// Selection is the task the list is rendered FOR (gofer-11tz): the memories it hits
	// are ranked first in every index and marked （相关）. Zero value = the plain
	// cwd-scoped behaviour.
	Selection PrimeSelection
	Language  i18n.Lang
	// JobScene selects the reading a DISPATCHED JOB gets (gofer-ptgi): only a rule the
	// task hit, whose `when.paths` cover the job's cwd, or that is tagged for THIS agent
	// is injected in full; every other rule stays an index line. The session prime leaves
	// it false and keeps injecting every applicable rule in full.
	JobScene bool
}

// memoryView renders memories as prime segments: rules in full, the rest as a
// grouped one-line index, handoffs separately. shown records which keys were
// already written in full so the index does not repeat them.
type memoryView struct {
	opts  memoryViewOptions
	items []Memory
	shown map[string]bool
	// relevance is the Selection verdict per key, computed once (matching every memory
	// against the task text is the only non-trivial work here).
	relevance map[string]bool
}

func newMemoryView(items []Memory, opts memoryViewOptions) *memoryView {
	sorted := append([]Memory(nil), items...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Key < sorted[j].Key })
	v := &memoryView{opts: opts, items: sorted, shown: map[string]bool{}}
	if !opts.Selection.empty() {
		v.relevance = make(map[string]bool, len(sorted))
		for _, m := range sorted {
			v.relevance[m.Key] = MemoryMatchesSelection(m, opts.Selection)
		}
	}
	return v
}

// relevant reports whether the memory was matched by the task selection (gofer-11tz).
func (v *memoryView) relevant(m Memory) bool { return v.relevance[m.Key] }

// PathMatched reports whether the session cwd falls under the memory's when.paths.
func (v *memoryView) pathMatched(m Memory) bool {
	return v.opts.CwdKnown && MemoryMatchesPath(m.MemoryMeta, v.opts.CwdRel)
}

// wantsFull is the full-content rule (§2.3): kind=rule without `when`, or whose
// `when.paths` matches the cwd (keywords / commands are matched by hooks, P1b /
// P5); plus the legacy `agent:<name>` tag for the named agent.
//
// A rule the task selection HIT (gofer-11tz) is the exception: paths are then the only
// thing that can withhold it, so a hit rule that declares no `when.paths` — only
// trigger keywords — is injected in full like the ones without any `when` at all. A
// hit rule whose `when.paths` point elsewhere still stays an index line: the path is
// the author's statement about where the rule applies, and injecting it into a job in
// another subtree is how a rule becomes noise.
//
// A job scene (gofer-ptgi) drops the "no `when` = applies everywhere" half of that: what
// a dispatched job gets in full is only the rule that is STRONGLY about this task — the
// task selection hit it, its `when.paths` cover the job's cwd, or it is tagged for this
// agent. Everything else is an index line the job can read on demand, because the
// material of the main session (release flow, collaboration conventions…) is not the
// job's business. A job runs one task; the session that dispatches it carries the rest.
func (v *memoryView) wantsFull(m Memory) bool {
	if v.opts.AgentName != "" && hasTag(m.Tags, "agent:"+v.opts.AgentName) {
		return true
	}
	if m.EffectiveKind() != MemoryKindRule {
		return false
	}
	if v.opts.JobScene {
		// A hit rule whose `when.paths` point elsewhere stays an index line, exactly as in
		// the session scene: the path is the author's statement about where it applies.
		return v.pathMatched(m) || (v.relevant(m) && (m.When == nil || len(m.When.Paths) == 0))
	}
	if v.relevant(m) {
		return m.When == nil || len(m.When.Paths) == 0 || v.pathMatched(m)
	}
	return m.When.empty() || v.pathMatched(m)
}

// fullMemoryLine is one memory in full; a flagged one keeps its full text behind the
// 「⚠ 待复核（原因）」 prefix (one flag must not drop a rule).
func (v *memoryView) fullMemoryLine(m Memory) string {
	key := m.Key
	if flag := MemoryFlagPrefixIn(v.opts.Language, m.MemoryMeta); flag != "" {
		key = flag + " " + key
	}
	if v.opts.Stale[m.Key] {
		return fmt.Sprintf("- %s（%s）: %s\n", key, PrimeStaleMarkerIn(v.opts.Language), m.Content)
	}
	return fmt.Sprintf("- %s: %s\n", key, m.Content)
}

// rulesSegment writes full rules in key order within budget. Rules that do not
// fit drop to the index (marked 规则) with a note asking to trim them.
//
// The budget is spent in budgetOrder (gofer-11tz): a rule the task selection hit is
// written first, so what a tight budget truncates is the material for OTHER tasks.
func (v *memoryView) rulesSegment(budget int) primeSegment {
	seg := primeSegment{budget: -1}
	var lines []string
	used := 0
	skipped := 0
	lang := i18n.Resolve(v.opts.Language)
	note := func(n int) string { return primeText(lang, "memory.rules_over_budget", "n", n) + "\n" }
	reserve := len(note(99)) + len("\n## "+primeText(lang, "memory.rules_heading")+"\n") + len(memoryFlagHint(lang)) + 1
	for _, m := range v.budgetOrder() {
		if !v.wantsFull(m) {
			continue
		}
		line := v.fullMemoryLine(m)
		if budget >= 0 && used+len(line)+reserve > budget {
			skipped++
			continue
		}
		used += len(line)
		lines = append(lines, line)
		v.shown[m.Key] = true
	}
	if len(lines) == 0 && skipped == 0 {
		return seg
	}
	seg.title = primeText(lang, "memory.rules_heading")
	seg.lead = []string{memoryFlagHint(lang) + "\n"}
	seg.lines = lines
	seg.extra = skipped
	seg.more = func(n int) string { return note(n) }
	return seg
}

// MemoryIndexGroup is the index group of a memory: its first tag (ignoring the
// legacy `prime` and `agent:*` tags), else 其他.
func MemoryIndexGroup(tags []string) string { return MemoryIndexGroupIn(i18n.Default, tags) }

func MemoryIndexGroupIn(lang i18n.Lang, tags []string) string {
	for _, tag := range tags {
		if tag == "prime" || strings.HasPrefix(tag, "agent:") {
			continue
		}
		return tag
	}
	return primeText(lang, "memory.other_group")
}

func (v *memoryView) indexLine(m Memory, withGroup bool) string {
	var b strings.Builder
	b.WriteString("- ")
	if withGroup {
		b.WriteString("[" + MemoryIndexGroupIn(v.opts.Language, m.Tags) + "] ")
	}
	if flag := MemoryFlagPrefixIn(v.opts.Language, m.MemoryMeta); flag != "" {
		b.WriteString(flag + " ")
	}
	b.WriteString(m.Key)
	switch m.EffectiveKind() {
	case MemoryKindRule:
		b.WriteString(primeText(v.opts.Language, "memory.section_rule"))
	case MemoryKindHandoff:
		b.WriteString(primeText(v.opts.Language, "memory.section_handoff"))
	}
	if v.relevant(m) {
		b.WriteString(primeText(v.opts.Language, "memory.section_relevant"))
	}
	if headline := DisplayMemoryHeadline(m.MemoryMeta, m.Content); headline != "" {
		b.WriteString(" · " + headline)
	}
	if age := AgeTextIn(v.opts.Language, m.UpdatedAt, v.opts.Now); age != "" {
		b.WriteString(" · " + age)
	}
	if MemoryStale(m.MemoryMeta, m.Tags, m.UpdatedAt, v.opts.Now) {
		b.WriteString(primeText(v.opts.Language, "memory.section_stale"))
	}
	if v.opts.Stale[m.Key] {
		b.WriteString(" " + PrimeStaleMarkerIn(v.opts.Language))
	}
	if v.pathMatched(m) {
		b.WriteString(primeText(v.opts.Language, "memory.section_path"))
	}
	b.WriteString("\n")
	return b.String()
}

// budgetOrder lists the items in the order a byte budget must spend: the memories the
// task selection hit first (the material for THIS task is what is kept), key order
// inside each half — v.items is key-sorted, so the partition is stable (gofer-11tz).
func (v *memoryView) budgetOrder() []Memory {
	if len(v.relevance) == 0 {
		return v.items
	}
	out := make([]Memory, 0, len(v.items))
	for _, m := range v.items {
		if v.relevant(m) {
			out = append(out, m)
		}
	}
	for _, m := range v.items {
		if !v.relevant(m) {
			out = append(out, m)
		}
	}
	return out
}

// indexEntries orders the index (gofer-11tz): the memories the task selection hit come
// first (so a tight budget truncates the un-hit ones, never the relevant ones), then
// groups holding a cwd match, then groups by their newest entry (其他 last); inside a
// group matches first, then newest.
func (v *memoryView) indexEntries(include func(Memory) bool) []Memory {
	groups := map[string][]Memory{}
	for _, m := range v.items {
		if v.shown[m.Key] || !include(m) {
			continue
		}
		g := MemoryIndexGroupIn(v.opts.Language, m.Tags)
		groups[g] = append(groups[g], m)
	}
	type groupInfo struct {
		name            string
		relevant, match bool
		newest          string
	}
	infos := make([]groupInfo, 0, len(groups))
	for name, items := range groups {
		sort.SliceStable(items, func(i, j int) bool {
			ri, rj := v.relevant(items[i]), v.relevant(items[j])
			if ri != rj {
				return ri
			}
			mi, mj := v.pathMatched(items[i]), v.pathMatched(items[j])
			if mi != mj {
				return mi
			}
			if items[i].UpdatedAt != items[j].UpdatedAt {
				return items[i].UpdatedAt > items[j].UpdatedAt
			}
			return items[i].Key < items[j].Key
		})
		info := groupInfo{name: name, newest: items[0].UpdatedAt}
		for _, m := range items {
			info.match = info.match || v.pathMatched(m)
			info.relevant = info.relevant || v.relevant(m)
		}
		infos = append(infos, info)
	}
	sort.Slice(infos, func(i, j int) bool {
		a, b := infos[i], infos[j]
		if a.relevant != b.relevant {
			return a.relevant
		}
		if a.match != b.match {
			return a.match
		}
		if (a.name == primeText(v.opts.Language, "memory.other_group")) != (b.name == primeText(v.opts.Language, "memory.other_group")) {
			return b.name == primeText(v.opts.Language, "memory.other_group")
		}
		if a.newest != b.newest {
			return a.newest > b.newest
		}
		return a.name < b.name
	})
	out := make([]Memory, 0, len(v.items))
	for _, info := range infos {
		out = append(out, groups[info.name]...)
	}
	return out
}

// indexSegment is the grouped one-line index of everything not shown in full
// except handoffs. limit < 0 is unlimited (prime.memory_summary_limit).
func (v *memoryView) indexSegment(title string, limit, budget int) primeSegment {
	entries := v.indexEntries(func(m Memory) bool { return m.EffectiveKind() != MemoryKindHandoff })
	if len(entries) == 0 {
		return primeSegment{}
	}
	titleText := primeText(v.opts.Language, "layout.index_heading", "n", len(entries))
	seg := primeSegment{
		title:  titleText,
		budget: budget,
		more:   func(n int) string { return primeText(v.opts.Language, "layout.index_more", "n", n) + "\n" },
	}
	for i, m := range entries {
		if limit >= 0 && i >= limit {
			seg.extra = len(entries) - i
			break
		}
		seg.lines = append(seg.lines, v.indexLine(m, true))
	}
	return seg
}

// liveHandoffs are the unexpired handoffs, newest first (cwd matches first).
func (v *memoryView) liveHandoffs() []Memory {
	var out []Memory
	for _, m := range v.items {
		if v.shown[m.Key] || m.EffectiveKind() != MemoryKindHandoff || MemoryExpired(m.MemoryMeta, m.Tags, m.UpdatedAt, v.opts.Now) {
			continue
		}
		out = append(out, m)
	}
	sort.SliceStable(out, func(i, j int) bool {
		mi, mj := v.pathMatched(out[i]), v.pathMatched(out[j])
		if mi != mj {
			return mi
		}
		if out[i].UpdatedAt != out[j].UpdatedAt {
			return out[i].UpdatedAt > out[j].UpdatedAt
		}
		return out[i].Key < out[j].Key
	})
	return out
}

func (v *memoryView) handoffLine(m Memory) string {
	line := strings.TrimSuffix(v.indexLine(m, false), "\n")
	if at, ok := MemoryExpiresAt(m.MemoryMeta, m.Tags, m.UpdatedAt); ok {
		line += " · " + primeText(v.opts.Language, "layout.handoff_expiry", "n", ageDays(v.opts.Now, at))
	}
	return line + "\n"
}

// handoffSegment lists the newest unexpired handoff memories (§2.1). Expired
// ones stay out of prime; `memory ls` marks them 已过期.
func (v *memoryView) handoffSegment(budget int) primeSegment {
	live := v.liveHandoffs()
	if len(live) == 0 {
		return primeSegment{}
	}
	seg := primeSegment{
		title:  primeText(v.opts.Language, "layout.handoff_title", "n", primeHandoffLimit),
		budget: budget,
		more:   func(n int) string { return primeText(v.opts.Language, "layout.handoff_more", "n", n) + "\n" },
	}
	for i, m := range live {
		if i >= primeHandoffLimit {
			seg.extra = len(live) - i
			break
		}
		seg.lines = append(seg.lines, v.handoffLine(m))
	}
	return seg
}

// MemoryForAgent filters `agent:<name>` tagged memories: untagged memories are
// for every agent, tagged ones only for the named agents.
func MemoryForAgent(tags []string, agentName string) bool {
	matched := false
	for _, tag := range tags {
		if strings.HasPrefix(tag, "agent:") {
			matched = true
			if strings.TrimPrefix(tag, "agent:") == strings.TrimSpace(agentName) {
				return true
			}
		}
	}
	return !matched
}

// ScopedPrimeOptions renders a server global / project memory section.
type ScopedPrimeOptions struct {
	AgentName    string
	CwdRel       string
	CwdKnown     bool
	Now          time.Time
	SummaryLimit int
	Budget       int
	// LsHint is the `gofer memory ls …` command for the omitted-entries note.
	LsHint string
	// Selection is the task the section is rendered for (gofer-11tz): the scoped
	// memories it hits are ranked first and marked （相关）, exactly like the local ones.
	Selection PrimeSelection
	Language  i18n.Lang
	// JobScene tightens the section for a DISPATCHED JOB (gofer-ptgi) exactly like
	// memoryViewOptions.JobScene, and keeps main-session material (handoffs) out.
	JobScene bool
}

// RenderScopedPrimeSection applies the local memory rules to scoped memories in
// one budgeted section: full rules (and `agent:<name>` memories) first, then the
// grouped index with the newest unexpired handoffs.
func RenderScopedPrimeSection(title string, items []Memory, opts ScopedPrimeOptions) string {
	out, _ := RenderScopedPrimeSectionTruncated(title, items, opts)
	return out
}

// RenderScopedPrimeSectionTruncated is RenderScopedPrimeSection plus whether the budget
// left entries out. The session prime only shows the 「另有 N 条」 note; a dispatched job's
// tracker-prime says so explicitly (ScopedPrimeSectionCutMark).
func RenderScopedPrimeSectionTruncated(title string, items []Memory, opts ScopedPrimeOptions) (string, bool) {
	if opts.Now.IsZero() {
		opts.Now = time.Now()
	}
	visible := make([]Memory, 0, len(items))
	for _, m := range items {
		if MemoryForAgent(m.Tags, opts.AgentName) {
			visible = append(visible, m)
		}
	}
	view := newMemoryView(visible, memoryViewOptions{CwdRel: opts.CwdRel, CwdKnown: opts.CwdKnown, Now: opts.Now, AgentName: opts.AgentName, Selection: opts.Selection, Language: opts.Language, JobScene: opts.JobScene})
	hint := opts.LsHint
	if hint == "" {
		hint = "gofer memory ls"
	}
	seg := primeSegment{title: title, budget: opts.Budget, more: func(n int) string {
		return primeText(opts.Language, "memory.scoped_more", "n", n, "hint", hint) + "\n"
	}}
	for _, m := range view.items {
		if view.wantsFull(m) {
			seg.lines = append(seg.lines, view.fullMemoryLine(m))
			view.shown[m.Key] = true
		}
	}
	entries := view.indexEntries(func(m Memory) bool { return m.EffectiveKind() != MemoryKindHandoff })
	if len(entries) > 0 {
		if opts.JobScene {
			seg.lines = append(seg.lines, primeText(opts.Language, "memory.job_index_hint")+"\n")
		} else {
			seg.lines = append(seg.lines, primeText(opts.Language, "memory.scoped_index")+"\n")
		}
	}
	for i, m := range entries {
		if opts.SummaryLimit >= 0 && i >= opts.SummaryLimit {
			seg.extra += len(entries) - i
			break
		}
		seg.lines = append(seg.lines, view.indexLine(m, true))
	}
	live := view.liveHandoffs()
	if opts.JobScene {
		// A handoff is a note from the main session to itself; a dispatched job neither
		// reads nor leaves one, so the section carries none (gofer-ptgi).
		live = nil
	}
	for i, m := range live {
		if i >= primeHandoffLimit {
			seg.extra += len(live) - i
			break
		}
		seg.lines = append(seg.lines, view.handoffLine(m))
	}
	if len(seg.lines) == 0 {
		return "", false
	}
	var out strings.Builder
	truncated := seg.write(&out)
	return out.String(), truncated
}
