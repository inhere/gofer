package job

// plan_handoff.go is the 「上游交接」 section of a dispatched plan item's task book
// (gofer-5xuf): what each DIRECT predecessor already concluded and where its output
// lives. It exists because a chain of items (`plan add-todo --after`) used to hand the
// next agent nothing but the plan and its own item, so the agent re-explored work that
// was already finished. The section carries references and conclusions only — never
// the predecessor's text — the way a hand-off between two people works.
//
// Everything here is read from the STORE (the item, its direct predecessors, their
// finished jobs): no file is read and no git command runs, so building the prompt stays
// cheap and works on a machine that never checked the predecessor's work out.
//
// The section is appended in normalTodoRequest, which is where BOTH task-book paths
// meet: a todo without a task book gets its prompt written there, and a todo WITH one
// contributes it as the request's --prompt half, which Submit appends after the
// rendered task book — so the section closes the task book either way.

import (
	"path/filepath"
	"strings"

	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/jobstore"
	"github.com/inhere/gofer/internal/store"
)

const (
	// handoffSummaryRunes caps one predecessor's conclusion: a hand-off carries "how it
	// went", not the report. A longer reason is cut and says so.
	handoffSummaryRunes = 600
	// handoffJobScanLimit bounds the jobs read per predecessor when looking for its
	// finished run. The runs are newest-first, so the window only has to cover the
	// retries / rework attempts stacked on top of it.
	handoffJobScanLimit = 20
	// handoffCommitLimit caps how many of a predecessor's commits are quoted; the rest
	// are counted.
	handoffCommitLimit = 3
)

// todoHandoffUpstream renders the upstream part of the section for todo's direct predecessors, or "" when
// there is nothing to hand over: no dependency at all, or not one of them has a
// finished job yet (an item whose chain has not produced anything must not receive an
// empty heading). Predecessors without a finished job still get their own subsection —
// "this one has not run yet" is part of the hand-off — but only when at least one of
// them did run.
func (s *Service) todoHandoffUpstream(lang i18n.Lang, todo jobstore.PlanTodo) string {
	if s.meta == nil || len(todo.After) == 0 {
		return ""
	}
	blocks := make([]string, 0, len(todo.After))
	anyDone := false
	for _, predID := range todo.After {
		if predID == "" || predID == todo.TodoID {
			continue
		}
		pred, ok, err := s.meta.GetTodo(predID)
		if err != nil || !ok {
			// A predecessor this store cannot read (deleted between the write and the
			// dispatch) says nothing; the item itself still names it.
			continue
		}
		rec, done := s.handoffFinishedJob(predID)
		anyDone = anyDone || done
		blocks = append(blocks, handoffBlock(lang, pred, rec, done))
	}
	if !anyDone || len(blocks) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("## " + i18n.T(lang, "job.plan.handoff_heading"))
	b.WriteString("\n\n" + i18n.T(lang, "job.plan.handoff_intro"))
	for _, block := range blocks {
		b.WriteString("\n\n" + block)
	}
	return b.String()
}

// handoffFinishedJob returns the newest job of todoID that finished successfully — the
// run whose outcome the successor continues from. A failed / cancelled run is not a
// conclusion to hand over; the item's own status still shows on its line.
func (s *Service) handoffFinishedJob(todoID string) (jobstore.JobRecord, bool) {
	recs, err := s.meta.ListJobsByTodo(todoID, handoffJobScanLimit)
	if err != nil {
		// Best-effort, like every read of the checklist: a prompt without a hand-off is
		// worse than one with it, but far better than a dispatch that fails.
		return jobstore.JobRecord{}, false
	}
	for _, rec := range recs {
		if rec.Status == StatusDone {
			return rec, true
		}
	}
	return jobstore.JobRecord{}, false
}

// handoffBlock renders one predecessor: its title and status, the conclusion of its
// finished run and where that run left its work.
func handoffBlock(lang i18n.Lang, pred jobstore.PlanTodo, rec jobstore.JobRecord, done bool) string {
	title := firstNonEmptyString(strings.TrimSpace(pred.Title), pred.TodoID)
	var b strings.Builder
	b.WriteString("### " + i18n.T(lang, "job.plan.handoff_item", "title", title, "status", pred.Status))
	summary := ""
	if done {
		summary = handoffSummary(lang, rec.ResultReason)
	}
	if summary == "" {
		summary = i18n.T(lang, "job.plan.handoff_no_record")
	}
	b.WriteString("\n- " + i18n.T(lang, "job.plan.handoff_conclusion", "text", summary))
	if done {
		b.WriteString("\n- " + i18n.T(lang, "job.plan.handoff_where", "text", handoffWhere(lang, rec)))
	}
	return b.String()
}

// handoffSummary is the conclusion of one finished run: the reason the agent reported
// about itself (`gofer_submit_result`), which is the job's own summary field. It is
// folded to one line — the section is a hand-off, not a report — and cut at
// handoffSummaryRunes with a note.
//
// Folding is also what keeps the text inert: a `<delivery-check>` block only counts
// when its tag sits alone on a line (check_blocks.go), so a predecessor's report cannot
// smuggle a delivery requirement into the successor's job.
func handoffSummary(lang i18n.Lang, reason string) string {
	text := strings.Join(strings.Fields(reason), " ")
	if text == "" {
		return ""
	}
	runes := []rune(text)
	if len(runes) <= handoffSummaryRunes {
		return text
	}
	return string(runes[:handoffSummaryRunes]) + i18n.T(lang, "job.plan.handoff_truncated", "n", len(runes))
}

// handoffWhere lists what the finished run left behind, from the stored row only: the
// job id, the worktree branch it committed to, the commits it captured, its delivery
// outcome and the report file under the result dir.
func handoffWhere(lang i18n.Lang, rec jobstore.JobRecord) string {
	parts := make([]string, 0, 5)
	parts = append(parts, i18n.T(lang, "job.plan.handoff_where_job", "job", rec.ID))
	if branch := strings.TrimSpace(rec.WorktreeBranch); branch != "" {
		parts = append(parts, i18n.T(lang, "job.plan.handoff_where_branch", "branch", branch))
	}
	commits := unmarshalCommits(rec.CommitsJSON)
	for i, c := range commits {
		if i == handoffCommitLimit {
			parts = append(parts, i18n.T(lang, "job.plan.handoff_where_more_commits", "n", len(commits)-i))
			break
		}
		parts = append(parts, i18n.T(lang, "job.plan.handoff_where_commit",
			"sha", c.SHA, "subject", strings.TrimSpace(c.Subject)))
	}
	if d := DeliveryFromJSON(rec.DeliveryJSON); d != nil && d.State != "" {
		parts = append(parts, i18n.T(lang, "job.plan.handoff_where_delivery", "state", d.State))
	}
	if dir := strings.TrimSpace(rec.ResultDir); dir != "" {
		parts = append(parts, i18n.T(lang, "job.plan.handoff_where_report",
			"path", filepath.Join(dir, store.StdoutFile)))
	}
	return strings.Join(parts, i18n.T(lang, "job.plan.handoff_where_sep"))
}
