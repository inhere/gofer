package work

import (
	"log/slog"
	"strings"

	"github.com/inhere/gofer/internal/i18n"
	"github.com/inhere/gofer/internal/jobstore"
)

// Wrapping a work item up when its flow ends (plan 2026-12-02 batch 26 §0.1): a flow that has
// reached done and whose linked issues are all closed needs no person to close the item — gofer
// does it, and the journal says so as `system:stage`. An item whose status a person (or a
// session's own report) set is left alone, and so is one with no issue link: the flow only
// speaks for the item when the tracker says the work is over.

// stageCloseBy is the journal actor when gofer closes an item because its flow finished.
const stageCloseBy = "system:stage"

// AutoCloseStageDone applies the rule to one item whose flow has just finished (the stage
// service's settle hook). It never blocks the flow's own write: an error is logged.
func (s *Service) AutoCloseStageDone(id string) { s.closeIfFlowSettled(id) }

// closeIfFlowSettled closes an open, auto-status item when its flow is done and every issue it
// is linked to is closed. Anything else is not its business and nothing is written.
func (s *Service) closeIfFlowSettled(id string) {
	w, ok, err := s.store.GetWorkItem(id)
	if err != nil || !ok {
		return
	}
	if w.StatusSource != jobstore.WorkSourceAuto || jobstore.WorkStatusFinal(w.Status) || w.Status == jobstore.WorkCaptured || w.MergedInto != "" {
		return
	}
	ws, found, err := s.store.GetWorkStage(id)
	if err != nil || !found || ws.Status != jobstore.StageDone {
		return
	}
	done, ok := s.allIssuesClosed(id)
	if !ok {
		return
	}
	st, src := jobstore.WorkDone, jobstore.WorkSourceAuto
	p := jobstore.WorkItemPatch{Status: &st, StatusSource: &src, Quiet: true}
	if _, _, err := s.store.UpdateWorkItem(id, p, 0, stageCloseBy); err != nil {
		slog.Warn("work.stage_close_failed", "event", "work.stage_close_failed", "id", id, "err", err)
		return
	}
	lang := s.lang(w.ProjectKey)
	if _, err := s.store.AppendWorkJournal(id, jobstore.WorkJournalStatus,
		i18n.T(lang, "work.journal.stage_close", "done", joinLocalized(lang, "work.journal.completion_join", issueLines(lang, done)),
			"label", i18n.T(lang, "work.journal.completion_label_done")), stageCloseBy); err != nil {
		slog.Warn("work.journal_failed", "event", "work.journal_failed", "id", id, "err", err)
	}
}

// allIssuesClosed reports the item's linked issues and whether it has any and all of them are
// closed in the tracker mirror; ok=false when one is unknown there (its state is not "closed").
func (s *Service) allIssuesClosed(id string) (issues []string, ok bool) {
	links, err := s.store.ListWorkLinks(id)
	if err != nil {
		return nil, false
	}
	seen := make(map[string]bool, len(links))
	for _, l := range links {
		if l.Kind != jobstore.WorkLinkIssue || strings.TrimSpace(l.Ref) == "" || seen[l.Ref] {
			continue
		}
		seen[l.Ref] = true
		issues = append(issues, l.Ref)
	}
	if len(issues) == 0 {
		return nil, false
	}
	for _, issue := range issues {
		if closed, known := s.issueClosed(issue); !known || !closed {
			return nil, false
		}
	}
	return issues, true
}

// issueLines renders each issue as the journal says it ("issue <id> is closed").
func issueLines(lang i18n.Lang, issues []string) []string {
	out := make([]string, 0, len(issues))
	for _, issue := range issues {
		out = append(out, i18n.T(lang, "work.journal.completion_issue", "ref", issue))
	}
	return out
}
